// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package servicegraphconnector

import (
	"context"
	"crypto/rand"
	"errors"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/connector/connectortest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/servicegraphconnector/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/servicegraphconnector/internal/metadatatest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
)

func TestConnectorStart(t *testing.T) {
	// Create servicegraph connector
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)

	procCreationParams := connectortest.NewNopSettings(metadata.Type)
	traceConnector, err := factory.CreateTracesToMetrics(t.Context(), procCreationParams, cfg, consumertest.NewNop())
	require.NoError(t, err)

	// Test
	smp := traceConnector.(*serviceGraphConnector)
	err = smp.Start(t.Context(), componenttest.NewNopHost())
	defer require.NoError(t, smp.Shutdown(t.Context()))

	// Verify
	assert.NoError(t, err)
}

func TestConnectorShutdown(t *testing.T) {
	// Prepare
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	// Exponential histogram metrics are built even without data.
	cfg.ExponentialHistogramMaxSize = 160

	// Test
	next := new(consumertest.MetricsSink)
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t)
	p, err := newConnector(set, cfg, next)
	require.NoError(t, err)
	assert.NoError(t, p.Shutdown(t.Context()))
	assert.Empty(t, next.AllMetrics(), "nothing may be exported when Start was never called")
}

func TestShutdownFlushesMetrics(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.Dimensions = []string{"some-attribute", "non-existing-attribute"}
	cfg.MetricsFlushInterval = ptr(time.Hour)

	sink := new(consumertest.MetricsSink)
	p, err := newConnector(componenttest.NewNopTelemetrySettings(), cfg, sink)
	require.NoError(t, err)
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, p.ConsumeTraces(t.Context(), buildSampleTrace(t, "val")))
	require.Empty(t, sink.AllMetrics())

	require.NoError(t, p.Shutdown(t.Context()))

	require.Len(t, sink.AllMetrics(), 1)
	verifyHappyCaseMetricsWithDuration(2, 1)(t, sink.AllMetrics()[0])
}

func TestShutdownCancelsInFlightFlush(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.MetricsFlushInterval = ptr(time.Millisecond)

	inFlight := make(chan struct{})
	var once sync.Once
	sink := new(consumertest.MetricsSink)
	next, err := consumer.NewMetrics(func(ctx context.Context, md pmetric.Metrics) error {
		once.Do(func() {
			close(inFlight)
			<-ctx.Done()
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return sink.ConsumeMetrics(ctx, md)
	})
	require.NoError(t, err)

	p, err := newConnector(componenttest.NewNopTelemetrySettings(), cfg, next)
	require.NoError(t, err)
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, p.ConsumeTraces(t.Context(), buildSampleTrace(t, "val")))
	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for the periodic flush")
	}

	require.NoError(t, p.Shutdown(t.Context()))
	require.Len(t, sink.AllMetrics(), 1)
}

func TestShutdownReturnsFlushError(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.MetricsFlushInterval = ptr(time.Hour)

	errExport := errors.New("export failed")
	p, err := newConnector(componenttest.NewNopTelemetrySettings(), cfg, consumertest.NewErr(errExport))
	require.NoError(t, err)
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, p.ConsumeTraces(t.Context(), buildSampleTrace(t, "val")))

	require.ErrorIs(t, p.Shutdown(t.Context()), errExport)
}

func TestShutdownWaitsForStoreExpiration(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.MetricsFlushInterval = ptr(time.Hour)
	cfg.Store.TTL = time.Nanosecond
	cfg.StoreExpirationLoop = time.Millisecond

	expiring := make(chan struct{})
	release := make(chan struct{})
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t, zaptest.WrapOptions(zap.Hooks(func(e zapcore.Entry) error {
		if e.Message == "edge expired" {
			close(expiring)
			<-release
		}
		return nil
	})))

	sink := new(consumertest.MetricsSink)
	p, err := newConnector(set, cfg, sink)
	require.NoError(t, err)
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))

	td, err := golden.ReadTraces("testdata/virtual-node-label-server-trace.yaml")
	require.NoError(t, err)
	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	select {
	case <-expiring:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for the edge to expire")
	}

	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- p.Shutdown(t.Context()) }()
	assert.Never(t, func() bool { return len(shutdownErr) > 0 }, 100*time.Millisecond, 10*time.Millisecond,
		"Shutdown must wait for the expiration in progress")
	close(release)

	require.NoError(t, <-shutdownErr)
	require.Len(t, sink.AllMetrics(), 1)
}

func TestConnectorConsume(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cfg           *Config
		sampleTraces  ptrace.Traces
		verifyMetrics func(t *testing.T, md pmetric.Metrics)
	}{
		{
			name: "complete traces with client and server span",
			cfg: &Config{
				Dimensions: []string{"some-attribute", "non-existing-attribute"},
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces:  buildSampleTrace(t, "val"),
			verifyMetrics: verifyHappyCaseMetricsWithDuration(2, 1),
		},
		{
			name: "messaging traces with producer span before consumer span",
			cfg: &Config{
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces: buildSampleMessagingTrace(t, true),
			verifyMetrics: verifyMessagingMetricsWithDuration(
				"producer-service",
				"consumer-service",
				2,
				1,
			),
		},
		{
			name: "messaging traces with consumer span before producer span",
			cfg: &Config{
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces: buildSampleMessagingTrace(t, false),
			verifyMetrics: verifyMessagingMetricsWithDuration(
				"producer-service",
				"consumer-service",
				2,
				1,
			),
		},
		{
			name: "messaging traces with consumer span and no links fallback to parent span",
			cfg: &Config{
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces: buildSampleLegacyFallbackTrace(t),
			verifyMetrics: verifyMessagingMetricsWithDuration(
				"producer-service",
				"consumer-service",
				2,
				1,
			),
		},
		{
			name: "messaging traces with fan-out producer first",
			cfg: &Config{
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces:  buildSampleFanOutTrace(t, true),
			verifyMetrics: verifyRequestTotalDataPoints(3),
		},
		{
			name: "messaging traces with fan-out consumers first",
			cfg: &Config{
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces:  buildSampleFanOutTrace(t, false),
			verifyMetrics: verifyRequestTotalDataPoints(3),
		},
		{
			name: "test fix failed label not work",
			cfg: &Config{
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces: getGoldenTraces(t, "testdata/failed-label-not-work-simple-trace.yaml"),
			verifyMetrics: func(t *testing.T, actualMetrics pmetric.Metrics) {
				expectedMetrics, err := golden.ReadMetrics("testdata/failed-label-not-work-expect-metrics.yaml")
				assert.NoError(t, err)

				err = pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
					pmetrictest.IgnoreMetricsOrder(),
					pmetrictest.IgnoreMetricDataPointsOrder(),
					pmetrictest.IgnoreStartTimestamp(),
					pmetrictest.IgnoreTimestamp(),
					pmetrictest.IgnoreDatapointAttributesOrder(),
				)
				require.NoError(t, err)
			},
		},
		{
			name: "incomplete traces with virtual server span",
			cfg: &Config{
				Dimensions: []string{"some-attribute", "non-existing-attribute"},
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces: incompleteClientTraces(),
			verifyMetrics: func(t *testing.T, md pmetric.Metrics) {
				v, ok := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes().Get("server")
				assert.True(t, ok)
				assert.Equal(t, "AuthTokenCache", v.Str())
			},
		},
		{
			name: "incomplete traces with virtual client span",
			cfg: &Config{
				Dimensions: []string{"some-attribute", "non-existing-attribute"},
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces: incompleteServerTraces(false),
			verifyMetrics: func(t *testing.T, md pmetric.Metrics) {
				v, ok := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).Attributes().Get("client")
				assert.True(t, ok)
				assert.Equal(t, "user", v.Str())
			},
		},
		{
			name: "incomplete traces with client span lost",
			cfg: &Config{
				Dimensions: []string{"some-attribute", "non-existing-attribute"},
				Store: StoreConfig{
					MaxItems: 10,
					TTL:      time.Nanosecond,
				},
			},
			sampleTraces: incompleteServerTraces(true),
			verifyMetrics: func(t *testing.T, md pmetric.Metrics) {
				assert.Equal(t, 0, md.MetricCount())
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Prepare
			set := componenttest.NewNopTelemetrySettings()
			set.Logger = zaptest.NewLogger(t)
			conn, err := newConnector(set, tc.cfg, newMockMetricsExporter())
			require.NoError(t, err)
			assert.NoError(t, conn.Start(t.Context(), componenttest.NewNopHost()))

			// Send spans to the connector
			assert.NoError(t, conn.ConsumeTraces(t.Context(), tc.sampleTraces))

			// Force collection
			if runtime.GOOS == "windows" {
				// On Windows timing doesn't tick forward quickly for the store data to expire, force a wait before expiring.
				time.Sleep(time.Second)
			}
			conn.store.Expire()
			md, err := conn.buildMetrics()
			assert.NoError(t, err)
			tc.verifyMetrics(t, md)

			// Shutdown the connector
			assert.NoError(t, conn.Shutdown(t.Context()))
		})
	}
}

func getGoldenTraces(t *testing.T, file string) ptrace.Traces {
	td, err := golden.ReadTraces(file)
	assert.NoError(t, err)
	return td
}

func verifyHappyCaseMetricsWithDuration(serverDurationSum, clientDurationSum float64) func(t *testing.T, md pmetric.Metrics) {
	return func(t *testing.T, md pmetric.Metrics) {
		assert.Equal(t, 3, md.MetricCount())

		rms := md.ResourceMetrics()
		assert.Equal(t, 1, rms.Len())

		sms := rms.At(0).ScopeMetrics()
		assert.Equal(t, 1, sms.Len())

		ms := sms.At(0).Metrics()
		assert.Equal(t, 3, ms.Len())

		mCount := ms.At(0)
		verifyCount(t, mCount)

		mServerDuration := ms.At(1)
		assert.Equal(t, "traces_service_graph_request_server", mServerDuration.Name())
		verifyDuration(t, mServerDuration, serverDurationSum, []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0})

		mClientDuration := ms.At(2)
		assert.Equal(t, "traces_service_graph_request_client", mClientDuration.Name())
		verifyDuration(t, mClientDuration, clientDurationSum, []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	}
}

func verifyMessagingMetricsWithDuration(producerService, consumerService string, serverDurationSum, clientDurationSum float64) func(t *testing.T, md pmetric.Metrics) {
	return func(t *testing.T, md pmetric.Metrics) {
		assert.Equal(t, 3, md.MetricCount())

		rms := md.ResourceMetrics()
		assert.Equal(t, 1, rms.Len())

		sms := rms.At(0).ScopeMetrics()
		assert.Equal(t, 1, sms.Len())

		ms := sms.At(0).Metrics()
		assert.Equal(t, 3, ms.Len())

		mCount := ms.At(0)
		verifyMessagingCount(t, mCount, producerService, consumerService)

		mServerDuration := ms.At(1)
		assert.Equal(t, "traces_service_graph_request_server", mServerDuration.Name())
		verifyMessagingDuration(t, mServerDuration, serverDurationSum, producerService, consumerService, []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0})

		mClientDuration := ms.At(2)
		assert.Equal(t, "traces_service_graph_request_client", mClientDuration.Name())
		verifyMessagingDuration(t, mClientDuration, clientDurationSum, producerService, consumerService, []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	}
}

func verifyMessagingCount(t *testing.T, m pmetric.Metric, producerService, consumerService string) {
	assert.Equal(t, "traces_service_graph_request_total", m.Name())

	assert.Equal(t, pmetric.MetricTypeSum, m.Type())
	dps := m.Sum().DataPoints()
	assert.Equal(t, 1, dps.Len())

	dp := dps.At(0)
	assert.Equal(t, pmetric.NumberDataPointValueTypeInt, dp.ValueType())
	assert.Equal(t, int64(1), dp.IntValue())

	attributes := dp.Attributes()
	assert.Equal(t, 4, attributes.Len())
	verifyAttr(t, attributes, "client", producerService)
	verifyAttr(t, attributes, "server", consumerService)
	verifyAttr(t, attributes, "connection_type", "messaging_system")
	verifyAttr(t, attributes, "failed", "false")
}

func verifyMessagingDuration(t *testing.T, m pmetric.Metric, durationSum float64, producerService, consumerService string, bs []uint64) {
	assert.Equal(t, pmetric.MetricTypeHistogram, m.Type())
	dps := m.Histogram().DataPoints()
	assert.Equal(t, 1, dps.Len())

	dp := dps.At(0)
	assert.Equal(t, durationSum, dp.Sum())
	assert.Equal(t, uint64(1), dp.Count())
	buckets := pcommon.NewUInt64Slice()
	buckets.FromRaw(bs)
	assert.Equal(t, buckets, dp.BucketCounts())

	attributes := dp.Attributes()
	assert.Equal(t, 4, attributes.Len())
	verifyAttr(t, attributes, "client", producerService)
	verifyAttr(t, attributes, "server", consumerService)
	verifyAttr(t, attributes, "connection_type", "messaging_system")
	verifyAttr(t, attributes, "failed", "false")
}

func verifyRequestTotalDataPoints(expectedCount int) func(t *testing.T, md pmetric.Metrics) {
	return func(t *testing.T, md pmetric.Metrics) {
		assert.Equal(t, 3, md.MetricCount())

		metrics := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
		assert.Equal(t, 3, metrics.Len())

		requestTotal := metrics.At(0)
		assert.Equal(t, "traces_service_graph_request_total", requestTotal.Name())
		assert.Equal(t, pmetric.MetricTypeSum, requestTotal.Type())
		dps := requestTotal.Sum().DataPoints()
		assert.Equal(t, 1, dps.Len())
		assert.Equal(t, int64(expectedCount), dps.At(0).IntValue())
	}
}

func verifyCount(t *testing.T, m pmetric.Metric) {
	assert.Equal(t, "traces_service_graph_request_total", m.Name())

	assert.Equal(t, pmetric.MetricTypeSum, m.Type())
	dps := m.Sum().DataPoints()
	assert.Equal(t, 1, dps.Len())

	dp := dps.At(0)
	assert.Equal(t, pmetric.NumberDataPointValueTypeInt, dp.ValueType())
	assert.Equal(t, int64(1), dp.IntValue())

	attributes := dp.Attributes()
	assert.Equal(t, 5, attributes.Len())
	verifyAttr(t, attributes, "client", "some-service")
	verifyAttr(t, attributes, "server", "some-service")
	verifyAttr(t, attributes, "connection_type", "")
	verifyAttr(t, attributes, "failed", "false")
	verifyAttr(t, attributes, "client_some-attribute", "val")
}

func verifyDuration(t *testing.T, m pmetric.Metric, durationSum float64, bs []uint64) {
	assert.Equal(t, pmetric.MetricTypeHistogram, m.Type())
	dps := m.Histogram().DataPoints()
	assert.Equal(t, 1, dps.Len())

	dp := dps.At(0)
	assert.Equal(t, durationSum, dp.Sum()) // Duration: client is 1sec, server is 2sec
	assert.Equal(t, uint64(1), dp.Count())
	buckets := pcommon.NewUInt64Slice()
	buckets.FromRaw(bs)
	assert.Equal(t, buckets, dp.BucketCounts())

	attributes := dp.Attributes()
	assert.Equal(t, 5, attributes.Len())
	verifyAttr(t, attributes, "client", "some-service")
	verifyAttr(t, attributes, "server", "some-service")
	verifyAttr(t, attributes, "connection_type", "")
	verifyAttr(t, attributes, "client_some-attribute", "val")
}

func verifyAttr(t *testing.T, attrs pcommon.Map, k, expected string) {
	v, ok := attrs.Get(k)
	assert.True(t, ok)
	assert.Equal(t, expected, v.AsString())
}

func buildSampleTrace(t *testing.T, attrValue string) ptrace.Traces {
	tStart := time.Date(2022, 1, 2, 3, 4, 5, 6, time.UTC)
	// client: 1s
	cEnd := time.Date(2022, 1, 2, 3, 4, 6, 6, time.UTC)
	// server: 2s
	sEnd := time.Date(2022, 1, 2, 3, 4, 7, 6, time.UTC)

	traces := ptrace.NewTraces()

	resourceSpans := traces.ResourceSpans().AppendEmpty()
	resourceSpans.Resource().Attributes().PutStr("service.name", "some-service")

	scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()

	var traceID pcommon.TraceID
	_, err := rand.Read(traceID[:])
	assert.NoError(t, err)

	var clientSpanID, serverSpanID pcommon.SpanID
	_, err = rand.Read(clientSpanID[:])
	assert.NoError(t, err)
	_, err = rand.Read(serverSpanID[:])
	assert.NoError(t, err)

	clientSpan := scopeSpans.Spans().AppendEmpty()
	clientSpan.SetName("client span")
	clientSpan.SetSpanID(clientSpanID)
	clientSpan.SetTraceID(traceID)
	clientSpan.SetKind(ptrace.SpanKindClient)
	clientSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
	clientSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(cEnd))
	clientSpan.Attributes().PutStr("some-attribute", attrValue) // Attribute selected as dimension for metrics
	serverSpan := scopeSpans.Spans().AppendEmpty()
	serverSpan.SetName("server span")
	serverSpan.SetSpanID(serverSpanID)
	serverSpan.SetTraceID(traceID)
	serverSpan.SetParentSpanID(clientSpanID)
	serverSpan.SetKind(ptrace.SpanKindServer)
	serverSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
	serverSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(sEnd))

	return traces
}

func buildSampleMessagingTrace(t *testing.T, producerFirst bool) ptrace.Traces {
	tStart := time.Date(2022, 1, 2, 3, 4, 5, 6, time.UTC)
	producerEnd := time.Date(2022, 1, 2, 3, 4, 6, 6, time.UTC)
	consumerEnd := time.Date(2022, 1, 2, 3, 4, 7, 6, time.UTC)

	traces := ptrace.NewTraces()

	var producerTraceID, consumerTraceID pcommon.TraceID
	_, err := rand.Read(producerTraceID[:])
	require.NoError(t, err)
	_, err = rand.Read(consumerTraceID[:])
	require.NoError(t, err)

	var producerSpanID, consumerSpanID pcommon.SpanID
	_, err = rand.Read(producerSpanID[:])
	require.NoError(t, err)
	_, err = rand.Read(consumerSpanID[:])
	require.NoError(t, err)

	addProducerSpan := func() {
		resourceSpans := traces.ResourceSpans().AppendEmpty()
		resourceSpans.Resource().Attributes().PutStr("service.name", "producer-service")
		scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()

		producerSpan := scopeSpans.Spans().AppendEmpty()
		producerSpan.SetName("producer span")
		producerSpan.SetSpanID(producerSpanID)
		producerSpan.SetTraceID(producerTraceID)
		producerSpan.SetKind(ptrace.SpanKindProducer)
		producerSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
		producerSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(producerEnd))
	}

	addConsumerSpan := func() {
		resourceSpans := traces.ResourceSpans().AppendEmpty()
		resourceSpans.Resource().Attributes().PutStr("service.name", "consumer-service")
		scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()

		consumerSpan := scopeSpans.Spans().AppendEmpty()
		consumerSpan.SetName("consumer span")
		consumerSpan.SetSpanID(consumerSpanID)
		consumerSpan.SetTraceID(consumerTraceID)
		consumerSpan.SetKind(ptrace.SpanKindConsumer)
		consumerSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
		consumerSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(consumerEnd))

		link := consumerSpan.Links().AppendEmpty()
		link.SetTraceID(producerTraceID)
		link.SetSpanID(producerSpanID)
	}

	if producerFirst {
		addProducerSpan()
		addConsumerSpan()
		return traces
	}

	addConsumerSpan()
	addProducerSpan()

	return traces
}

func buildSampleLegacyFallbackTrace(t *testing.T) ptrace.Traces {
	tStart := time.Date(2022, 1, 2, 3, 4, 5, 6, time.UTC)
	producerEnd := time.Date(2022, 1, 2, 3, 4, 6, 6, time.UTC)
	consumerEnd := time.Date(2022, 1, 2, 3, 4, 7, 6, time.UTC)

	traces := ptrace.NewTraces()

	var traceID pcommon.TraceID
	_, err := rand.Read(traceID[:])
	require.NoError(t, err)

	var producerSpanID, consumerSpanID pcommon.SpanID
	_, err = rand.Read(producerSpanID[:])
	require.NoError(t, err)
	_, err = rand.Read(consumerSpanID[:])
	require.NoError(t, err)

	producerResourceSpans := traces.ResourceSpans().AppendEmpty()
	producerResourceSpans.Resource().Attributes().PutStr("service.name", "producer-service")
	producerScopeSpans := producerResourceSpans.ScopeSpans().AppendEmpty()
	producerSpan := producerScopeSpans.Spans().AppendEmpty()
	producerSpan.SetName("producer span")
	producerSpan.SetSpanID(producerSpanID)
	producerSpan.SetTraceID(traceID)
	producerSpan.SetKind(ptrace.SpanKindProducer)
	producerSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
	producerSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(producerEnd))

	consumerResourceSpans := traces.ResourceSpans().AppendEmpty()
	consumerResourceSpans.Resource().Attributes().PutStr("service.name", "consumer-service")
	consumerScopeSpans := consumerResourceSpans.ScopeSpans().AppendEmpty()
	consumerSpan := consumerScopeSpans.Spans().AppendEmpty()
	consumerSpan.SetName("consumer span")
	consumerSpan.SetSpanID(consumerSpanID)
	consumerSpan.SetTraceID(traceID)
	consumerSpan.SetParentSpanID(producerSpanID)
	consumerSpan.SetKind(ptrace.SpanKindConsumer)
	consumerSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
	consumerSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(consumerEnd))

	return traces
}

func buildSampleFanOutTrace(t *testing.T, producerFirst bool) ptrace.Traces {
	tStart := time.Date(2022, 1, 2, 3, 4, 5, 6, time.UTC)
	producerEnd := time.Date(2022, 1, 2, 3, 4, 6, 6, time.UTC)
	consumerEnd := time.Date(2022, 1, 2, 3, 4, 7, 6, time.UTC)

	traces := ptrace.NewTraces()

	var producerTraceID pcommon.TraceID
	_, err := rand.Read(producerTraceID[:])
	require.NoError(t, err)

	var producerSpanID pcommon.SpanID
	_, err = rand.Read(producerSpanID[:])
	require.NoError(t, err)

	appendProducerSpan := func() {
		resourceSpans := traces.ResourceSpans().AppendEmpty()
		resourceSpans.Resource().Attributes().PutStr("service.name", "producer-service")
		scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()

		producerSpan := scopeSpans.Spans().AppendEmpty()
		producerSpan.SetName("producer span")
		producerSpan.SetSpanID(producerSpanID)
		producerSpan.SetTraceID(producerTraceID)
		producerSpan.SetKind(ptrace.SpanKindProducer)
		producerSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
		producerSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(producerEnd))
	}

	appendConsumerSpan := func(idx int) {
		resourceSpans := traces.ResourceSpans().AppendEmpty()
		resourceSpans.Resource().Attributes().PutStr("service.name", "consumer-service")
		scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()

		var consumerTraceID pcommon.TraceID
		_, err := rand.Read(consumerTraceID[:])
		require.NoError(t, err)

		var consumerSpanID pcommon.SpanID
		_, err = rand.Read(consumerSpanID[:])
		require.NoError(t, err)

		consumerSpan := scopeSpans.Spans().AppendEmpty()
		consumerSpan.SetName("consumer span " + strconv.Itoa(idx))
		consumerSpan.SetSpanID(consumerSpanID)
		consumerSpan.SetTraceID(consumerTraceID)
		consumerSpan.SetKind(ptrace.SpanKindConsumer)
		consumerSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
		consumerSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(consumerEnd))

		link := consumerSpan.Links().AppendEmpty()
		link.SetTraceID(producerTraceID)
		link.SetSpanID(producerSpanID)
	}

	if producerFirst {
		appendProducerSpan()
		appendConsumerSpan(1)
		appendConsumerSpan(2)
		appendConsumerSpan(3)
		return traces
	}

	appendConsumerSpan(1)
	appendConsumerSpan(2)
	appendConsumerSpan(3)
	appendProducerSpan()

	return traces
}

func incompleteClientTraces() ptrace.Traces {
	tStart := time.Date(2022, 1, 2, 3, 4, 5, 6, time.UTC)
	tEnd := time.Date(2022, 1, 2, 3, 4, 6, 6, time.UTC)

	traces := ptrace.NewTraces()

	resourceSpans := traces.ResourceSpans().AppendEmpty()
	resourceSpans.Resource().Attributes().PutStr("service.name", "some-client-service")

	scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()
	anotherTraceID := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	anotherClientSpanID := pcommon.SpanID([8]byte{1, 2, 3, 4, 4, 3, 2, 1})
	clientSpanNoServerSpan := scopeSpans.Spans().AppendEmpty()
	clientSpanNoServerSpan.SetName("client span")
	clientSpanNoServerSpan.SetSpanID(anotherClientSpanID)
	clientSpanNoServerSpan.SetTraceID(anotherTraceID)
	clientSpanNoServerSpan.SetKind(ptrace.SpanKindClient)
	clientSpanNoServerSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
	clientSpanNoServerSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(tEnd))
	clientSpanNoServerSpan.Attributes().PutStr("peer.service.name", "AuthTokenCache") // Attribute selected as dimension for metrics

	return traces
}

func incompleteServerTraces(withParentSpan bool) ptrace.Traces {
	tStart := time.Date(2022, 1, 2, 3, 4, 5, 6, time.UTC)
	tEnd := time.Date(2022, 1, 2, 3, 4, 6, 6, time.UTC)

	traces := ptrace.NewTraces()

	resourceSpans := traces.ResourceSpans().AppendEmpty()
	resourceSpans.Resource().Attributes().PutStr("service.name", "some-server-service")
	scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()
	anotherTraceID := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 8, 7, 6, 5, 4, 3, 2, 1})
	serverSpanNoClientSpan := scopeSpans.Spans().AppendEmpty()
	serverSpanNoClientSpan.SetName("server span")
	serverSpanNoClientSpan.SetSpanID([8]byte{0x19, 0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26})
	if withParentSpan {
		serverSpanNoClientSpan.SetParentSpanID([8]byte{0x27, 0x28, 0x29, 0x30, 0x31, 0x32, 0x33, 0x34})
	}
	serverSpanNoClientSpan.SetTraceID(anotherTraceID)
	serverSpanNoClientSpan.SetKind(ptrace.SpanKindServer)
	serverSpanNoClientSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(tStart))
	serverSpanNoClientSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(tEnd))
	return traces
}

var _ exporter.Metrics = (*mockMetricsExporter)(nil)

func newMockMetricsExporter() *mockMetricsExporter {
	return &mockMetricsExporter{}
}

type mockMetricsExporter struct {
	mtx sync.Mutex
	md  []pmetric.Metrics
}

func (*mockMetricsExporter) Start(context.Context, component.Host) error { return nil }

func (*mockMetricsExporter) Shutdown(context.Context) error { return nil }

func (*mockMetricsExporter) Capabilities() consumer.Capabilities { return consumer.Capabilities{} }

func (m *mockMetricsExporter) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.md = append(m.md, md)
	return nil
}

// GetMetrics is the race-condition-safe way to get the metrics that have been consumed by the exporter.
func (m *mockMetricsExporter) GetMetrics() []pmetric.Metrics {
	m.mtx.Lock()
	defer m.mtx.Unlock()

	// Create a copy of m.md to avoid returning a reference to the original slice
	mdCopy := make([]pmetric.Metrics, len(m.md))
	copy(mdCopy, m.md)

	return mdCopy
}

func TestUpdateDurationMetrics(t *testing.T) {
	p := serviceGraphConnector{
		reqTotal:                             make(map[string]int64),
		reqFailedTotal:                       make(map[string]int64),
		reqServerDurationSecondsSum:          make(map[string]float64),
		reqServerDurationSecondsCount:        make(map[string]uint64),
		reqServerDurationSecondsBucketCounts: make(map[string][]uint64),
		reqClientDurationSecondsSum:          make(map[string]float64),
		reqClientDurationSecondsCount:        make(map[string]uint64),
		reqClientDurationSecondsBucketCounts: make(map[string][]uint64),
		reqDurationBounds:                    defaultLatencyHistogramBuckets,
		keyToMetric:                          make(map[string]metricSeries),
		config: &Config{
			Dimensions: []string{},
		},
	}
	metricKey := p.buildMetricKey("foo", "bar", "", "false", map[string]string{})

	testCases := []struct {
		caseStr  string
		duration float64
	}{
		{
			caseStr:  "index 0 latency",
			duration: 0,
		},
		{
			caseStr:  "out-of-range latency 1",
			duration: 25_000,
		},
		{
			caseStr:  "out-of-range latency 2",
			duration: 125_000,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.caseStr, func(*testing.T) {
			p.updateDurationMetrics(metricKey, tc.duration, tc.duration)
		})
	}
}

func TestStaleSeriesCleanup(t *testing.T) {
	// Prepare
	cfg := &Config{
		Dimensions: []string{"some-attribute", "non-existing-attribute"},
		Store: StoreConfig{
			MaxItems: 10,
			TTL:      time.Second,
		},
	}
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t)
	mockMetricsExporter := newMockMetricsExporter()

	verifyCacheEmpty := func(t *testing.T, p *serviceGraphConnector) {
		assert.Empty(t, p.keyToMetric)
		assert.Empty(t, p.reqTotal)
		assert.Empty(t, p.reqFailedTotal)
		assert.Empty(t, p.reqClientDurationSecondsCount)
		assert.Empty(t, p.reqClientDurationSecondsSum)
		assert.Empty(t, p.reqClientDurationSecondsBucketCounts)
		assert.Empty(t, p.reqServerDurationSecondsCount)
		assert.Empty(t, p.reqServerDurationSecondsBucketCounts)
		assert.Empty(t, p.reqServerDurationSecondsSum)
		assert.Empty(t, p.reqServerDurationExpHistogram)
		assert.Empty(t, p.reqClientDurationExpHistogram)
	}

	t.Run("use explicit histogram", func(t *testing.T) {
		p, err := newConnector(set, cfg, mockMetricsExporter)
		require.NoError(t, err)
		assert.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))

		// ConsumeTraces
		td := buildSampleTrace(t, "first")
		assert.NoError(t, p.ConsumeTraces(t.Context(), td))

		// Make series stale and force a cache cleanup
		for key, metric := range p.keyToMetric {
			metric.lastUpdated = 0
			p.keyToMetric[key] = metric
		}
		p.cleanCache()
		verifyCacheEmpty(t, p)

		// Shutdown the connector
		assert.NoError(t, p.Shutdown(t.Context()))
	})
	t.Run("use exponential histogram", func(t *testing.T) {
		cfg2 := cfg
		cfg.ExponentialHistogramMaxSize = 160
		p, err := newConnector(set, cfg2, mockMetricsExporter)
		require.NoError(t, err)
		assert.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))

		// ConsumeTraces
		td := buildSampleTrace(t, "first")
		assert.NoError(t, p.ConsumeTraces(t.Context(), td))

		// Make series stale and force a cache cleanup
		for key, metric := range p.keyToMetric {
			metric.lastUpdated = 0
			p.keyToMetric[key] = metric
		}
		p.cleanCache()
		verifyCacheEmpty(t, p)

		// Shutdown the connector
		assert.NoError(t, p.Shutdown(t.Context()))
	})
}

func TestMapsAreConsistentDuringCleanup(t *testing.T) {
	// Prepare
	cfg := &Config{
		Dimensions: []string{"some-attribute", "non-existing-attribute"},
		Store: StoreConfig{
			MaxItems: 10,
			TTL:      time.Second,
		},
	}

	mockMetricsExporter := newMockMetricsExporter()

	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t)
	p, err := newConnector(set, cfg, mockMetricsExporter)
	require.NoError(t, err)
	assert.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))

	// ConsumeTraces
	td := buildSampleTrace(t, "first")
	assert.NoError(t, p.ConsumeTraces(t.Context(), td))

	// Make series stale and force a cache cleanup
	for key, metric := range p.keyToMetric {
		metric.lastUpdated = 0
		p.keyToMetric[key] = metric
	}

	// Start cleanup, but use locks to pretend that we are:
	// - currently collecting metrics (so seriesMutex is locked)
	// - currently getting dimensions for that series (so metricMutex is locked)
	p.seriesMutex.Lock()
	p.metricMutex.RLock()
	go p.cleanCache()

	// Since everything is locked, nothing has happened, so both should still have length 1
	assert.Len(t, p.reqTotal, 1)
	assert.Len(t, p.keyToMetric, 1)

	// Now we pretend that we have stopped collecting metrics, by unlocking seriesMutex
	p.seriesMutex.Unlock()

	// Make sure cleanupCache has continued to the next mutex
	time.Sleep(time.Millisecond)
	p.seriesMutex.Lock()

	// The expired series should have been removed. The metrics collector now won't look
	// for dimensions from that series. It's important that it happens this way around,
	// instead of deleting it from `keyToMetric`, otherwise the metrics collector will try
	// and fail to find dimensions for a series that is about to be removed.
	assert.Empty(t, p.reqTotal)
	assert.Len(t, p.keyToMetric, 1)

	p.metricMutex.RUnlock()
	p.seriesMutex.Unlock()

	// Shutdown the connector
	assert.NoError(t, p.Shutdown(t.Context()))
}

func TestValidateOwnTelemetry(t *testing.T) {
	cfg := &Config{
		Dimensions: []string{"some-attribute", "non-existing-attribute"},
		Store: StoreConfig{
			MaxItems: 10,
			TTL:      time.Second,
		},
	}

	mockMetricsExporter := newMockMetricsExporter()
	tel := componenttest.NewTelemetry()
	p, err := newConnector(tel.NewTelemetrySettings(), cfg, mockMetricsExporter)
	require.NoError(t, err)
	assert.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))

	// ConsumeTraces
	td := buildSampleTrace(t, "first")
	assert.NoError(t, p.ConsumeTraces(t.Context(), td))

	// Make series stale and force a cache cleanup
	for key, metric := range p.keyToMetric {
		metric.lastUpdated = 0
		p.keyToMetric[key] = metric
	}
	p.cleanCache()
	assert.Empty(t, p.keyToMetric)

	// ConsumeTraces with a trace with different attribute value
	td = buildSampleTrace(t, "second")
	assert.NoError(t, p.ConsumeTraces(t.Context(), td))

	// Shutdown the connector
	assert.NoError(t, p.Shutdown(t.Context()))
	metadatatest.AssertEqualConnectorServicegraphTotalEdges(t, tel, []metricdata.DataPoint[int64]{
		{Value: 2},
	}, metricdatatest.IgnoreTimestamp())
	require.NoError(t, tel.Shutdown(t.Context()))
}

func TestExtraDimensionsLabels(t *testing.T) {
	t.Skip("https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/39210")
	extraDimensions := []string{"db.system", "messaging.system"}
	cfg := &Config{
		Dimensions:              extraDimensions,
		LatencyHistogramBuckets: []time.Duration{time.Duration(0.1 * float64(time.Second)), time.Duration(1 * float64(time.Second)), time.Duration(10 * float64(time.Second))},
		Store:                   StoreConfig{MaxItems: 10},
		MetricsFlushInterval:    ptr(0 * time.Millisecond),
	}

	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t)
	conn, err := newConnector(set, cfg, newMockMetricsExporter())
	assert.NoError(t, err)

	assert.NoError(t, conn.Start(t.Context(), componenttest.NewNopHost()))
	defer require.NoError(t, conn.Shutdown(t.Context()))

	td, err := golden.ReadTraces("testdata/extra-dimensions-queue-db-trace.yaml")
	assert.NoError(t, err)
	assert.NoError(t, conn.ConsumeTraces(t.Context(), td))

	conn.store.Expire()

	metrics := conn.metricsConsumer.(*mockMetricsExporter).GetMetrics()
	require.Len(t, metrics, 1)

	expectedMetrics, err := golden.ReadMetrics("testdata/extra-dimensions-queue-db-expected-metrics.yaml")
	assert.NoError(t, err)

	err = pmetrictest.CompareMetrics(expectedMetrics, metrics[0],
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreTimestamp(),
	)
	require.NoError(t, err)
}

func TestVirtualNodeServerLabels(t *testing.T) {
	virtualNodeDimensions := []string{"peer.service.name", "db.system", "messaging.system"}
	cfg := &Config{
		Dimensions:                virtualNodeDimensions,
		LatencyHistogramBuckets:   []time.Duration{time.Duration(0.1 * float64(time.Second)), time.Duration(1 * float64(time.Second)), time.Duration(10 * float64(time.Second))},
		Store:                     StoreConfig{MaxItems: 10},
		VirtualNodePeerAttributes: virtualNodeDimensions,
		VirtualNodeExtraLabel:     true,
		MetricsFlushInterval:      ptr(time.Millisecond),
	}

	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t)

	trace := "testdata/virtual-node-label-server-trace.yaml"
	expected := "testdata/virtual-node-label-server-expected-metrics.yaml"

	conn, err := newConnector(set, cfg, newMockMetricsExporter())
	assert.NoError(t, err)
	assert.NoError(t, conn.Start(t.Context(), componenttest.NewNopHost()))

	td, err := golden.ReadTraces(trace)
	assert.NoError(t, err)
	assert.NoError(t, conn.ConsumeTraces(t.Context(), td))

	conn.store.Expire()
	// Wait for metrics to be generated with timeout
	var metrics []pmetric.Metrics
	assert.Eventually(t, func() bool {
		metrics = conn.metricsConsumer.(*mockMetricsExporter).GetMetrics()
		return len(metrics) > 0
	}, 5*time.Second, 10*time.Millisecond)

	require.NotEmpty(t, metrics, "no metrics generated within timeout")
	require.NoError(t, conn.Shutdown(t.Context()))

	expectedMetrics, err := golden.ReadMetrics(expected)
	assert.NoError(t, err)

	err = pmetrictest.CompareMetrics(expectedMetrics, metrics[0],
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreScopeMetricsOrder(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(),
	)
	require.NoError(t, err)
}

func TestVirtualNodeClientLabels(t *testing.T) {
	virtualNodeDimensions := []string{"peer.service.name", "db.system", "messaging.system"}
	cfg := &Config{
		Dimensions:                virtualNodeDimensions,
		LatencyHistogramBuckets:   []time.Duration{time.Duration(0.1 * float64(time.Second)), time.Duration(1 * float64(time.Second)), time.Duration(10 * float64(time.Second))},
		Store:                     StoreConfig{MaxItems: 10},
		VirtualNodePeerAttributes: virtualNodeDimensions,
		VirtualNodeExtraLabel:     true,
		MetricsFlushInterval:      ptr(time.Millisecond),
	}

	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t)

	trace := "testdata/virtual-node-label-client-trace.yaml"
	expected := "testdata/virtual-node-label-client-expected-metrics.yaml"

	conn, err := newConnector(set, cfg, newMockMetricsExporter())
	assert.NoError(t, err)
	assert.NoError(t, conn.Start(t.Context(), componenttest.NewNopHost()))

	td, err := golden.ReadTraces(trace)
	assert.NoError(t, err)
	assert.NoError(t, conn.ConsumeTraces(t.Context(), td))

	conn.store.Expire()
	// Wait for metrics to be generated with timeout
	var metrics []pmetric.Metrics
	assert.Eventually(t, func() bool {
		metrics = conn.metricsConsumer.(*mockMetricsExporter).GetMetrics()
		return len(metrics) > 0
	}, 5*time.Second, 10*time.Millisecond)

	require.NotEmpty(t, metrics, "no metrics generated within timeout")
	require.NoError(t, conn.Shutdown(t.Context()))

	expectedMetrics, err := golden.ReadMetrics(expected)
	assert.NoError(t, err)

	err = pmetrictest.CompareMetrics(expectedMetrics, metrics[0],
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreTimestamp(),
	)
	require.NoError(t, err)
}

func TestExponentialHistogram(t *testing.T) {
	// Prepare
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t)

	cfg := &Config{
		Dimensions: []string{"some-attribute", "non-existing-attribute"},
		Store: StoreConfig{
			MaxItems: 10,
			TTL:      time.Nanosecond,
		},
		ExponentialHistogramMaxSize: 4,
	}
	conn, err := newConnector(set, cfg, newMockMetricsExporter())
	require.NoError(t, err)
	assert.NoError(t, conn.Start(t.Context(), componenttest.NewNopHost()))

	// Send spans to the connector
	assert.NoError(t, conn.ConsumeTraces(t.Context(), buildSampleTrace(t, "val")))

	// Force collection
	if runtime.GOOS == "windows" {
		// On Windows timing doesn't tick forward quickly for the store data to expire, force a wait before expiring.
		time.Sleep(time.Second)
	}
	conn.store.Expire()
	md, err := conn.buildMetrics()
	assert.NoError(t, err)

	assert.Equal(t, 3, md.MetricCount())

	rms := md.ResourceMetrics()
	assert.Equal(t, 1, rms.Len())

	sms := rms.At(0).ScopeMetrics()
	assert.Equal(t, 1, sms.Len())

	ms := sms.At(0).Metrics()
	assert.Equal(t, 3, ms.Len())

	mCount := ms.At(0)
	verifyCount(t, mCount)

	expectAttributes := pcommon.NewMap()
	expectAttributes.PutStr("client", "some-service")
	expectAttributes.PutStr("server", "some-service")
	expectAttributes.PutStr("connection_type", "")
	expectAttributes.PutBool("failed", false)
	expectAttributes.PutStr("client_some-attribute", "val")

	mServerDuration := ms.At(1)
	assert.Equal(t, "traces_service_graph_request_server", mServerDuration.Name())
	expectServerDp := pmetric.NewExponentialHistogramDataPoint()
	expectServerDp.SetCount(1)
	expectServerDp.SetSum(2)
	expectServerDp.SetMin(2)
	expectServerDp.SetMax(2)
	expectServerDp.SetZeroCount(0)
	expectServerDp.SetScale(20)
	expectServerDp.Positive().SetOffset(1048575)
	expectServerDp.Positive().BucketCounts().FromRaw([]uint64{1})
	expectAttributes.CopyTo(expectServerDp.Attributes())
	verifyExpDuration(t, mServerDuration, expectServerDp)

	mClientDuration := ms.At(2)
	assert.Equal(t, "traces_service_graph_request_client", mClientDuration.Name())
	expectClientDp := pmetric.NewExponentialHistogramDataPoint()
	expectClientDp.SetCount(1)
	expectClientDp.SetSum(1)
	expectClientDp.SetMin(1)
	expectClientDp.SetMax(1)
	expectClientDp.SetZeroCount(0)
	expectClientDp.SetScale(20)
	expectClientDp.Positive().SetOffset(-1)
	expectClientDp.Positive().BucketCounts().FromRaw([]uint64{1})
	expectAttributes.CopyTo(expectClientDp.Attributes())
	verifyExpDuration(t, mClientDuration, expectClientDp)

	assert.NoError(t, conn.Shutdown(t.Context()))
}

func verifyExpDuration(t *testing.T, m pmetric.Metric, expectedDp pmetric.ExponentialHistogramDataPoint) {
	assert.Equal(t, pmetric.MetricTypeExponentialHistogram, m.Type())
	dps := m.ExponentialHistogram().DataPoints()
	assert.Equal(t, 1, dps.Len())
	dp := dps.At(0)

	assert.NotZero(t, dp.Timestamp(), "timestamp must be set")
	assert.NotZero(t, dp.StartTimestamp(), "start timestamp must be set")

	// ignore time
	dp.SetTimestamp(pcommon.Timestamp(0))
	dp.SetStartTimestamp(pcommon.Timestamp(0))
	assert.Equal(t, expectedDp, dp)
}

// ptr returns a pointer to the given value.
func ptr[T any](value T) *T {
	return new(value)
}

func TestConnectorConsume_InterleavedFanOut(t *testing.T) {
	cfg := &Config{
		Store: StoreConfig{MaxItems: 10, TTL: time.Minute},
	}
	p, err := newConnector(componenttest.NewNopTelemetrySettings(), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, p.Shutdown(t.Context())) }()

	traceID := pcommon.TraceID([16]byte{1})
	producerSpanID := pcommon.SpanID([8]byte{1})

	buildTrace := func(spanID pcommon.SpanID, kind ptrace.SpanKind, linkedProducer *pcommon.SpanID) ptrace.Traces {
		traces := ptrace.NewTraces()
		rs := traces.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("service.name", "test-service")
		span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		span.SetTraceID(traceID)
		span.SetSpanID(spanID)
		span.SetKind(kind)
		span.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
		span.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

		if linkedProducer != nil {
			link := span.Links().AppendEmpty()
			link.SetTraceID(traceID)
			link.SetSpanID(*linkedProducer)
		}
		return traces
	}

	require.NoError(t, p.ConsumeTraces(t.Context(), buildTrace(pcommon.SpanID([8]byte{2}), ptrace.SpanKindConsumer, &producerSpanID)))
	require.NoError(t, p.ConsumeTraces(t.Context(), buildTrace(producerSpanID, ptrace.SpanKindProducer, nil)))
	require.NoError(t, p.ConsumeTraces(t.Context(), buildTrace(pcommon.SpanID([8]byte{3}), ptrace.SpanKindConsumer, &producerSpanID)))

	md, err := p.buildMetrics()
	require.NoError(t, err)

	foundEdges := false
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		for j := 0; j < md.ResourceMetrics().At(i).ScopeMetrics().Len(); j++ {
			for k := 0; k < md.ResourceMetrics().At(i).ScopeMetrics().At(j).Metrics().Len(); k++ {
				metric := md.ResourceMetrics().At(i).ScopeMetrics().At(j).Metrics().At(k)
				if metric.Name() == "traces_service_graph_request_total" {
					assert.Equal(t, int64(2), metric.Sum().DataPoints().At(0).IntValue(), "Should generate 2 edges for 2 consumers")
					foundEdges = true
				}
			}
		}
	}
	assert.True(t, foundEdges, "Expected to find traces_service_graph_request_total metric")
}

func TestConnectorConsume_BatchConsumer_ConsumerFirst(t *testing.T) {
	cfg := &Config{
		Store: StoreConfig{MaxItems: 10, TTL: time.Minute},
	}
	p, err := newConnector(componenttest.NewNopTelemetrySettings(), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, p.Shutdown(t.Context())) }()

	traceID := pcommon.TraceID([16]byte{1})
	producer1SpanID := pcommon.SpanID([8]byte{1})
	producer2SpanID := pcommon.SpanID([8]byte{2})

	tracesProd := ptrace.NewTraces()
	rs := tracesProd.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "producer-service")
	span1 := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span1.SetTraceID(traceID)
	span1.SetSpanID(producer1SpanID)
	span1.SetKind(ptrace.SpanKindProducer)
	span1.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	span1.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	span2 := rs.ScopeSpans().At(0).Spans().AppendEmpty()
	span2.SetTraceID(traceID)
	span2.SetSpanID(producer2SpanID)
	span2.SetKind(ptrace.SpanKindProducer)
	span2.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	span2.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	tracesCons := ptrace.NewTraces()
	rsCons := tracesCons.ResourceSpans().AppendEmpty()
	rsCons.Resource().Attributes().PutStr("service.name", "consumer-service")
	consSpan := rsCons.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	consSpan.SetTraceID(traceID)
	consSpan.SetSpanID(pcommon.SpanID([8]byte{9}))
	consSpan.SetKind(ptrace.SpanKindConsumer)
	consSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	consSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	link1 := consSpan.Links().AppendEmpty()
	link1.SetTraceID(traceID)
	link1.SetSpanID(producer1SpanID)

	link2 := consSpan.Links().AppendEmpty()
	link2.SetTraceID(traceID)
	link2.SetSpanID(producer2SpanID)

	require.NoError(t, p.ConsumeTraces(t.Context(), tracesCons))
	require.NoError(t, p.ConsumeTraces(t.Context(), tracesProd))

	md, err := p.buildMetrics()
	require.NoError(t, err)

	foundEdges := false
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		for j := 0; j < md.ResourceMetrics().At(i).ScopeMetrics().Len(); j++ {
			for k := 0; k < md.ResourceMetrics().At(i).ScopeMetrics().At(j).Metrics().Len(); k++ {
				metric := md.ResourceMetrics().At(i).ScopeMetrics().At(j).Metrics().At(k)
				if metric.Name() == "traces_service_graph_request_total" {
					assert.Equal(t, int64(2), metric.Sum().DataPoints().At(0).IntValue(), "Should generate 2 edges for 1 consumer with 2 links")
					foundEdges = true
				}
			}
		}
	}
	assert.True(t, foundEdges, "Expected to find traces_service_graph_request_total metric")
}

func TestConnectorConsume_BatchConsumer(t *testing.T) {
	cfg := &Config{
		Store: StoreConfig{MaxItems: 10, TTL: time.Minute},
	}
	p, err := newConnector(componenttest.NewNopTelemetrySettings(), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, p.Shutdown(t.Context())) }()

	traceID := pcommon.TraceID([16]byte{1})
	producer1SpanID := pcommon.SpanID([8]byte{1})
	producer2SpanID := pcommon.SpanID([8]byte{2})

	tracesProd := ptrace.NewTraces()
	rs := tracesProd.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "producer-service")
	span1 := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span1.SetTraceID(traceID)
	span1.SetSpanID(producer1SpanID)
	span1.SetKind(ptrace.SpanKindProducer)
	span1.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	span1.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	span2 := rs.ScopeSpans().At(0).Spans().AppendEmpty()
	span2.SetTraceID(traceID)
	span2.SetSpanID(producer2SpanID)
	span2.SetKind(ptrace.SpanKindProducer)
	span2.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	span2.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	require.NoError(t, p.ConsumeTraces(t.Context(), tracesProd))

	tracesCons := ptrace.NewTraces()
	rsCons := tracesCons.ResourceSpans().AppendEmpty()
	rsCons.Resource().Attributes().PutStr("service.name", "consumer-service")
	consSpan := rsCons.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	consSpan.SetTraceID(traceID)
	consSpan.SetSpanID(pcommon.SpanID([8]byte{9}))
	consSpan.SetKind(ptrace.SpanKindConsumer)
	consSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	consSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	link1 := consSpan.Links().AppendEmpty()
	link1.SetTraceID(traceID)
	link1.SetSpanID(producer1SpanID)

	link2 := consSpan.Links().AppendEmpty()
	link2.SetTraceID(traceID)
	link2.SetSpanID(producer2SpanID)

	require.NoError(t, p.ConsumeTraces(t.Context(), tracesCons))

	md, err := p.buildMetrics()
	require.NoError(t, err)

	foundEdges := false
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		for j := 0; j < md.ResourceMetrics().At(i).ScopeMetrics().Len(); j++ {
			for k := 0; k < md.ResourceMetrics().At(i).ScopeMetrics().At(j).Metrics().Len(); k++ {
				metric := md.ResourceMetrics().At(i).ScopeMetrics().At(j).Metrics().At(k)
				if metric.Name() == "traces_service_graph_request_total" {
					assert.Equal(t, int64(2), metric.Sum().DataPoints().At(0).IntValue(), "Should generate 2 edges for 1 consumer with 2 links")
					foundEdges = true
				}
			}
		}
	}
	assert.True(t, foundEdges, "Expected to find traces_service_graph_request_total metric")
}

func TestConnectorConsume_BatchConsumerDifferentTraceSameSpanID(t *testing.T) {
	cfg := &Config{
		Store: StoreConfig{MaxItems: 10, TTL: time.Minute},
	}
	p, err := newConnector(componenttest.NewNopTelemetrySettings(), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, p.Shutdown(t.Context())) }()

	sharedSpanID := pcommon.SpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8})

	traceID1 := pcommon.TraceID([16]byte{1})
	traceID2 := pcommon.TraceID([16]byte{2})

	tracesProd := ptrace.NewTraces()
	rs := tracesProd.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "producer-service")

	span1 := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span1.SetTraceID(traceID1)
	span1.SetSpanID(sharedSpanID)
	span1.SetKind(ptrace.SpanKindProducer)
	span1.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	span1.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	span2 := rs.ScopeSpans().At(0).Spans().AppendEmpty()
	span2.SetTraceID(traceID2)
	span2.SetSpanID(sharedSpanID)
	span2.SetKind(ptrace.SpanKindProducer)
	span2.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	span2.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	tracesCons := ptrace.NewTraces()
	rsCons := tracesCons.ResourceSpans().AppendEmpty()
	rsCons.Resource().Attributes().PutStr("service.name", "consumer-service")
	consSpan := rsCons.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	consSpan.SetTraceID(pcommon.TraceID([16]byte{9}))
	consSpan.SetSpanID(pcommon.SpanID([8]byte{9, 9, 9, 9, 9, 9, 9, 9}))
	consSpan.SetKind(ptrace.SpanKindConsumer)
	consSpan.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	consSpan.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(time.Second)))

	link1 := consSpan.Links().AppendEmpty()
	link1.SetTraceID(traceID1)
	link1.SetSpanID(sharedSpanID)

	link2 := consSpan.Links().AppendEmpty()
	link2.SetTraceID(traceID2)
	link2.SetSpanID(sharedSpanID)

	require.NoError(t, p.ConsumeTraces(t.Context(), tracesCons))
	require.NoError(t, p.ConsumeTraces(t.Context(), tracesProd))

	md, err := p.buildMetrics()
	require.NoError(t, err)

	foundEdges := false
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		for j := 0; j < md.ResourceMetrics().At(i).ScopeMetrics().Len(); j++ {
			for k := 0; k < md.ResourceMetrics().At(i).ScopeMetrics().At(j).Metrics().Len(); k++ {
				metric := md.ResourceMetrics().At(i).ScopeMetrics().At(j).Metrics().At(k)
				if metric.Name() == "traces_service_graph_request_total" {
					assert.Equal(t, int64(2), metric.Sum().DataPoints().At(0).IntValue(), "Should generate 2 distinct edges even when SpanIDs match across different traces")
					foundEdges = true
				}
			}
		}
	}
	assert.True(t, foundEdges, "Expected to find traces_service_graph_request_total metric")
}
