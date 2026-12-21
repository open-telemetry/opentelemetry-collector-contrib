// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package stefreceiver

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/stefexporter"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/stefreceiver/internal/metadata"
)

func genMetrics() pmetric.Metrics {
	data := pmetric.NewMetrics()
	metricPoint := data.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metricPoint.SetName("foo")
	gauge := metricPoint.SetEmptyGauge()
	dp := gauge.DataPoints().AppendEmpty()
	dp.SetIntValue(1)
	dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	return data
}

func createReceiver(t *testing.T, endpoint string) (receiver.Metrics, *consumertest.MetricsSink) {
	sink := &consumertest.MetricsSink{}
	return createReceiverWithConsumer(t, endpoint, sink), sink
}

func createReceiverWithConsumer(t *testing.T, endpoint string, next consumer.Metrics) receiver.Metrics {
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger, _ = zap.NewDevelopment()
	rcvCfg := createDefaultConfig()
	rcvCfg.(*Config).ServerConfig.NetAddr.Endpoint = endpoint
	m, err := NewFactory().CreateMetrics(t.Context(), settings, rcvCfg, next)
	require.NoError(t, m.Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, err)
	return m
}

func createExporter(t *testing.T, endpoint string) exporter.Metrics {
	cfg := stefexporter.NewFactory().CreateDefaultConfig().(*stefexporter.Config)
	cfg.ClientConfig.Endpoint = endpoint
	cfg.ClientConfig.TLS.Insecure = true
	settings := exportertest.NewNopSettings(metadata.Type)
	settings.Logger, _ = zap.NewDevelopment()
	exp, err := stefexporter.NewFactory().CreateMetrics(t.Context(), settings, cfg)
	require.NoError(t, err)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
	return exp
}

func TestRoundtrip(t *testing.T) {
	endpoint := testutil.GetAvailableLocalAddress(t)
	m, sink := createReceiver(t, endpoint)
	t.Cleanup(func() { require.NoError(t, m.Shutdown(t.Context())) })

	exporter := createExporter(t, endpoint)

	err := exporter.ConsumeMetrics(t.Context(), genMetrics())
	require.NoError(t, err)
	assert.EventuallyWithT(t, func(tt *assert.CollectT) {
		assert.Len(tt, sink.AllMetrics(), 1)
	}, 1*time.Minute, 10*time.Millisecond)

	err = exporter.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestShutdownWhenConnected(t *testing.T) {
	endpoint := testutil.GetAvailableLocalAddress(t)
	receiver, sink := createReceiver(t, endpoint)
	exporter := createExporter(t, endpoint)

	require.NoError(t, exporter.ConsumeMetrics(t.Context(), genMetrics()))

	assert.EventuallyWithT(
		t, func(tt *assert.CollectT) {
			assert.Len(tt, sink.AllMetrics(), 1)
		}, 1*time.Minute, 10*time.Millisecond,
	)

	// Try shutdown receiver before shutting down exporter.
	// This means there is an active connection at the receiver.
	// Previously we had a bug causing the receiver Shutdown to hang forever
	// in this situation.
	require.NoError(t, receiver.Shutdown(t.Context()))

	require.NoError(t, exporter.Shutdown(t.Context()))
}

func TestPermanentConsumerError(t *testing.T) {
	endpoint := testutil.GetAvailableLocalAddress(t)

	// The first batch is rejected permanently, the rest are accepted.
	sink := &consumertest.MetricsSink{}
	var rejected atomic.Bool
	next, err := consumer.NewMetrics(
		func(ctx context.Context, md pmetric.Metrics) error {
			if rejected.CompareAndSwap(false, true) {
				return consumererror.NewPermanent(errors.New("bad data"))
			}
			return sink.ConsumeMetrics(ctx, md)
		},
	)
	require.NoError(t, err)

	m := createReceiverWithConsumer(t, endpoint, next)
	t.Cleanup(func() { require.NoError(t, m.Shutdown(t.Context())) })

	exporter := createExporter(t, endpoint)

	// The rejected batch is reported to the client in a bad data response.
	require.NoError(t, exporter.ConsumeMetrics(t.Context(), genMetrics()))
	assert.Eventually(t, rejected.Load, 1*time.Minute, 10*time.Millisecond)

	// The receiver must continue receiving data after the bad data response.
	require.NoError(t, exporter.ConsumeMetrics(t.Context(), genMetrics()))
	assert.EventuallyWithT(t, func(tt *assert.CollectT) {
		assert.Len(tt, sink.AllMetrics(), 1)
	}, 1*time.Minute, 10*time.Millisecond)

	require.NoError(t, exporter.Shutdown(t.Context()))
}
