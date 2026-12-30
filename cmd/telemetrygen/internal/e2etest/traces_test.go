// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package e2etest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/otlpreceiver"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/pkg/traces"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
)

func TestGenerateTraces(t *testing.T) {
	f := otlpreceiver.NewFactory()
	sink := &consumertest.TracesSink{}
	rCfg := f.CreateDefaultConfig()
	endpoint := testutil.GetAvailableLocalAddress(t)
	getOrInsertDefault(t, &rCfg.(*otlpreceiver.Config).Protocols.GRPC).NetAddr.Endpoint = endpoint
	r, err := f.CreateTraces(t.Context(), receivertest.NewNopSettings(f.Type()), rCfg, sink)
	require.NoError(t, err)
	err = r.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	defer func() {
		require.NoError(t, r.Shutdown(t.Context()))
	}()
	cfg := traces.NewConfig()
	cfg.WorkerCount = 10
	cfg.Rate = 10
	cfg.ReportingInterval = 10
	cfg.CustomEndpoint = endpoint
	cfg.Insecure = true
	cfg.SkipSettingGRPCLogger = true
	cfg.NumTraces = 2

	// Start returns once every worker is done, so none can outlive the receiver and send to another test's.
	require.NoError(t, traces.Start(cfg))
	// each trace has 1 + NumChildSpans spans
	assert.Equal(t, cfg.WorkerCount*cfg.NumTraces*(1+cfg.NumChildSpans), sink.SpanCount())
}
