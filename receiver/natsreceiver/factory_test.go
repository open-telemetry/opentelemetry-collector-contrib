// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package natsreceiver

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
)

func TestCreateDefaultConfig(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig()
	require.NotNil(t, cfg)
	assert.NoError(t, confmap.Validate(cfg))
}

func TestCreateReceivers(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	cfg.(*Config).ClientConfig.Endpoint = runServer(t)
	set := receivertest.NewNopSettings(factory.Type())
	host := componenttest.NewNopHost()

	lr, err := factory.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, lr.Start(t.Context(), host))
	require.NoError(t, lr.Shutdown(t.Context()))

	mr, err := factory.CreateMetrics(t.Context(), set, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, mr.Start(t.Context(), host))
	require.NoError(t, mr.Shutdown(t.Context()))

	tr, err := factory.CreateTraces(t.Context(), set, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, tr.Start(t.Context(), host))
	require.NoError(t, tr.Shutdown(t.Context()))
}

func TestCreateReceiversShareInstance(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	set := receivertest.NewNopSettings(factory.Type())
	mustGet := func(cfg component.Config) *sharedcomponent.SharedComponent {
		t.Helper()
		sc, _, err := getOrCreateReceiver(set, cfg)
		require.NoError(t, err)
		return sc
	}
	logs, metrics, traces := consumertest.NewNop(), consumertest.NewNop(), consumertest.NewNop()

	lr, err := factory.CreateLogs(t.Context(), set, cfg, logs)
	require.NoError(t, err)
	mr, err := factory.CreateMetrics(t.Context(), set, cfg, metrics)
	require.NoError(t, err)
	tr, err := factory.CreateTraces(t.Context(), set, cfg, traces)
	require.NoError(t, err)
	assert.Same(t, lr, mr)
	assert.Same(t, lr, tr)

	// Each signal's consumer is registered on the shared instance.
	r := mustGet(cfg).Unwrap().(*natsReceiver)
	assert.Same(t, logs, r.nextLogs)
	assert.Same(t, metrics, r.nextMetrics)
	assert.Same(t, traces, r.nextTraces)

	// A different config gets its own instance.
	otherSC := mustGet(factory.CreateDefaultConfig())
	assert.NotSame(t, r, otherSC.Unwrap())
	require.NoError(t, otherSC.Shutdown(t.Context()))

	// Shutdown releases the cached instance.
	require.NoError(t, lr.Shutdown(t.Context()))
	assert.NotSame(t, r, mustGet(cfg).Unwrap())
}

func TestUnexpectedSharedReceiver(t *testing.T) {
	original := receivers
	receivers = sharedcomponent.NewSharedComponents()
	t.Cleanup(func() { receivers = original })
	cfg := NewFactory().CreateDefaultConfig()
	receivers.GetOrAdd(cfg, func() component.Component { return (*natsReceiver)(nil) })

	_, _, err := getOrCreateReceiver(receivertest.NewNopSettings(NewFactory().Type()), cfg)
	assert.ErrorContains(t, err, "unexpected shared")
}
