// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver/internal/metadata"
)

func TestNewFactory(t *testing.T) {
	f := NewFactory()

	assert.NotNil(t, f)
}

func TestCreateTraces(t *testing.T) {
	f := NewFactory()
	ctx := t.Context()
	params := receivertest.NewNopSettings(metadata.Type)
	receiver, err := f.CreateTraces(ctx, params, getConfig(), consumertest.NewNop())

	require.NoError(t, err)
	assert.NotNil(t, receiver)
}

func TestCreateLogs(t *testing.T) {
	f := NewFactory()
	ctx := t.Context()
	params := receivertest.NewNopSettings(metadata.Type)
	receiver, err := f.CreateLogs(ctx, params, getConfig(), consumertest.NewNop())

	require.NoError(t, err)
	assert.NotNil(t, receiver)
}

func TestTracesAndLogsReceiversAreSame(t *testing.T) {
	f := NewFactory()
	ctx := t.Context()
	params := receivertest.NewNopSettings(metadata.Type)
	config := getConfig()
	logsReceiver, err := f.CreateLogs(ctx, params, config, consumertest.NewNop())
	require.NoError(t, err)

	tracesReceiver, err := f.CreateTraces(ctx, params, config, consumertest.NewNop())
	require.NoError(t, err)

	assert.Equal(t, logsReceiver, tracesReceiver)
}

func getConfig() component.Config {
	return &Config{
		Authentication:   "connection_string",
		ConnectionString: goodConnectionString,
		Logs:             LogsConfig{ContainerName: logsContainerName, Encoding: EncodingOTLPJSON},
		Traces:           TracesConfig{ContainerName: tracesContainerName, Encoding: EncodingOTLPJSON},
	}
}

func TestCreateAfterFailedCreate(t *testing.T) {
	f := NewFactory()
	cfg := f.CreateDefaultConfig().(*Config)
	cfg.ConnectionString = "invalid"
	set := receivertest.NewNopSettings(metadata.Type)

	_, err := f.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
	require.Error(t, err)
	// The failed creation is cached, so the second signal gets no receiver.
	_, err = f.CreateTraces(t.Context(), set, cfg, consumertest.NewNop())
	require.ErrorContains(t, err, "unexpected receiver type")
	_, err = f.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
	require.ErrorContains(t, err, "unexpected receiver type")
}
