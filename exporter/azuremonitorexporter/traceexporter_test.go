// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorexporter

import (
	"fmt"
	"testing"
	"time"

	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/azuremonitorexporter/internal/metadata"
)

var defaultConfig = createDefaultConfig().(*Config)

// Tests the export onTraceData callback with no Spans
func TestExporterTraceDataCallbackNoSpans(t *testing.T) {
	mockTransportChannel := getMockTransportChannel()
	exporter := getExporter(defaultConfig, mockTransportChannel)

	traces := ptrace.NewTraces()

	assert.NoError(t, exporter.consumeTraces(t.Context(), traces))

	mockTransportChannel.AssertNumberOfCalls(t, "Send", 0)
	mockTransportChannel.AssertNumberOfCalls(t, "Flush", 0)
}

// Tests the export onTraceData callback with a single Span
func TestExporterTraceDataCallbackSingleSpan(t *testing.T) {
	mockTransportChannel := getMockTransportChannel()
	exporter := getExporter(defaultConfig, mockTransportChannel)

	// re-use some test generation method(s) from trace_to_envelope_test
	resource := getResource()
	scope := getScope()
	span := getDefaultHTTPServerSpan()

	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	r := rs.Resource()
	resource.CopyTo(r)
	ilss := rs.ScopeSpans().AppendEmpty()
	scope.CopyTo(ilss.Scope())
	span.CopyTo(ilss.Spans().AppendEmpty())

	assert.NoError(t, exporter.consumeTraces(t.Context(), traces))

	mockTransportChannel.AssertNumberOfCalls(t, "Send", 1)
	mockTransportChannel.AssertNumberOfCalls(t, "Flush", 1)
}

func TestExporterTraceDataCallbackMixedSpanKinds(t *testing.T) {
	channel := getMockTransportChannel()
	exporter := getExporter(defaultConfig, channel)
	traces := ptrace.NewTraces()
	spans := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
	getDefaultHTTPServerSpan().CopyTo(spans.AppendEmpty())
	span := spans.AppendEmpty()
	getDefaultInternalSpan().CopyTo(span)
	span.SetKind(99)
	getDefaultRPCClientSpan().CopyTo(spans.AppendEmpty())

	require.NoError(t, exporter.consumeTraces(t.Context(), traces))
	channel.AssertNumberOfCalls(t, "Send", 3)
	channel.AssertNumberOfCalls(t, "Flush", 1)
}

// Tests the export onTraceData callback calls exporter flush only once for 8 spans
func TestExporterTraceDataCallbackCallFlushOnce(t *testing.T) {
	mockTransportChannel := getMockTransportChannel()
	exporter := getExporter(defaultConfig, mockTransportChannel)

	resource := getResource()
	scope := getScope()
	span := getDefaultHTTPServerSpan()

	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	r := rs.Resource()
	resource.CopyTo(r)
	ilss := rs.ScopeSpans().AppendEmpty()
	scope.CopyTo(ilss.Scope())

	span.CopyTo(ilss.Spans().AppendEmpty())
	span.CopyTo(ilss.Spans().AppendEmpty())
	ilss.CopyTo(rs.ScopeSpans().AppendEmpty())
	rs.CopyTo(traces.ResourceSpans().AppendEmpty())

	assert.NoError(t, exporter.consumeTraces(t.Context(), traces))

	mockTransportChannel.AssertNumberOfCalls(t, "Send", 8)
	mockTransportChannel.AssertNumberOfCalls(t, "Flush", 1)
}

// Tests the export onTraceData callback with a single Span with SpanEvents
func TestExporterTraceDataCallbackSingleSpanWithSpanEvents(t *testing.T) {
	mockTransportChannel := getMockTransportChannel()
	config := createDefaultConfig().(*Config)
	config.SpanEventsEnabled = true
	exporter := getExporter(config, mockTransportChannel)

	// re-use some test generation method(s) from trace_to_envelope_test
	resource := getResource()
	scope := getScope()
	span := getDefaultHTTPServerSpan()

	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	r := rs.Resource()
	resource.CopyTo(r)
	ilss := rs.ScopeSpans().AppendEmpty()
	scope.CopyTo(ilss.Scope())

	spanEvent1 := getSpanEvent("foo", map[string]any{"foo": "bar"})
	spanEvent1.CopyTo(span.Events().AppendEmpty())

	spanEvent2 := getSpanEvent("bar", map[string]any{"bar": "baz"})
	spanEvent2.CopyTo(span.Events().AppendEmpty())

	span.CopyTo(ilss.Spans().AppendEmpty())

	assert.NoError(t, exporter.consumeTraces(t.Context(), traces))

	mockTransportChannel.AssertNumberOfCalls(t, "Send", 3)
	mockTransportChannel.AssertNumberOfCalls(t, "Flush", 1)
}

// Tests the export onTraceData callback with a single Span that fails to produce an envelope
func TestExporterTraceDataCallbackSingleSpanNoEnvelope(t *testing.T) {
	mockTransportChannel := getMockTransportChannel()
	exporter := getExporter(defaultConfig, mockTransportChannel)

	// re-use some test generation method(s) from trace_to_envelope_test
	resource := getResource()
	scope := getScope()
	span := getDefaultInternalSpan()

	// Make this a FaaS span, which will trigger an error, because conversion
	// of them is currently not supported.
	span.Attributes().PutStr("faas.trigger", "http")

	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	r := rs.Resource()
	resource.CopyTo(r)
	ilss := rs.ScopeSpans().AppendEmpty()
	scope.CopyTo(ilss.Scope())
	span.CopyTo(ilss.Spans().AppendEmpty())

	err := exporter.consumeTraces(t.Context(), traces)
	assert.Error(t, err)
	assert.True(t, consumererror.IsPermanent(err), "error should be permanent")

	mockTransportChannel.AssertNumberOfCalls(t, "Send", 0)
	mockTransportChannel.AssertNumberOfCalls(t, "Flush", 0)
}

// Tests that a Span that fails to produce an envelope doesn't stop the other
// Spans in the same request from being sent
func TestExporterTraceDataCallbackSpanNoEnvelopeKeepsOtherSpans(t *testing.T) {
	mockTransportChannel := getMockTransportChannel()
	exporter := getExporter(defaultConfig, mockTransportChannel)

	traces := ptrace.NewTraces()
	spans := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
	faasSpan := spans.AppendEmpty()
	getDefaultInternalSpan().CopyTo(faasSpan)
	faasSpan.Attributes().PutStr("faas.trigger", "timer")
	getDefaultInternalSpan().CopyTo(spans.AppendEmpty())

	err := exporter.consumeTraces(t.Context(), traces)
	assert.ErrorIs(t, err, errUnsupportedSpanType)
	assert.True(t, consumererror.IsPermanent(err), "error should be permanent")

	mockTransportChannel.AssertNumberOfCalls(t, "Send", 1)
	mockTransportChannel.AssertNumberOfCalls(t, "Flush", 1)
}

// Tests that, with batching, a Span that fails to produce an envelope doesn't
// drop the Spans of an unrelated request merged into the same batch
func TestTracesBatchingSpanNoEnvelopeKeepsOtherRequests(t *testing.T) {
	for _, batching := range []bool{false, true} {
		t.Run(fmt.Sprintf("batching=%v", batching), func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			queue := cfg.QueueSettings.Get()
			// One consumer and a long flush timeout make the batcher merge
			// the two requests below, in order.
			queue.NumConsumers = 1
			if batching {
				require.True(t, queue.Batch.HasValue(), "batching should be enabled by default")
				queue.Batch.Get().FlushTimeout = time.Minute
			} else {
				queue.Batch = configoptional.None[exporterhelper.BatchConfig]()
			}
			mockTransportChannel := getMockTransportChannel()
			exporter := getExporter(cfg, mockTransportChannel)
			traces, err := exporterhelper.NewTraces(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg, exporter.consumeTraces, exporterhelper.WithQueue(cfg.QueueSettings))
			require.NoError(t, err)
			require.NoError(t, traces.Start(t.Context(), componenttest.NewNopHost()))

			faas := ptrace.NewTraces()
			faasSpan := faas.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
			getDefaultInternalSpan().CopyTo(faasSpan)
			faasSpan.Attributes().PutStr("faas.trigger", "timer")
			healthy := ptrace.NewTraces()
			getDefaultInternalSpan().CopyTo(healthy.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty())

			require.NoError(t, traces.ConsumeTraces(t.Context(), faas))
			require.NoError(t, traces.ConsumeTraces(t.Context(), healthy))
			require.NoError(t, traces.Shutdown(t.Context()))

			mockTransportChannel.AssertNumberOfCalls(t, "Send", 1)
		})
	}
}

func getMockTransportChannel() *mockTransportChannel {
	transportChannelMock := mockTransportChannel{}
	transportChannelMock.On("Send", mock.Anything)
	transportChannelMock.On("Flush", mock.Anything)
	return &transportChannelMock
}

func getExporter(config *Config, transportChannel appinsights.TelemetryChannel) *azureMonitorExporter {
	return &azureMonitorExporter{
		config:           config,
		transportChannel: transportChannel,
		settings:         exportertest.NewNopSettings(metadata.Type).TelemetrySettings,
		logger:           zap.NewNop(),
		packer:           newMetricPacker(zap.NewNop(), nil),
	}
}
