// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package translator // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/datadogreceiver"

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"testing"

	pb "github.com/DataDog/datadog-agent/pkg/proto/pbgo/trace"
	ddsampler "github.com/DataDog/datadog-agent/pkg/trace/sampler"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	vmsgp "github.com/vmihailenco/msgpack/v5"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/datadogreceiver/internal/translator/header"
)

var data = [2]any{
	0: []string{
		0:  "baggage",
		1:  "item",
		2:  "elasticsearch.version",
		3:  "7.0",
		4:  "my-name",
		5:  "numeric_attribute",
		6:  "my-service",
		7:  "my-resource",
		8:  "_sampling_priority_v1",
		9:  "value whatever",
		10: "sql",
		11: "service.name",
		12: "1.0.1",
		13: "version",
		14: "_dd.span_links",
		15: `[{"attributes":{"attr1":"val1","attr2":"val2"},"span_id":"70666bf9dee4a3fe","trace_id":"0eacdb57bebc935038bf5b4802ccabd5","tracestate":"dd=k:v"}]`,
	},
	1: [][][12]any{
		{
			{
				6,
				4,
				7,
				uint64(12345678901234561234),
				uint64(2),
				uint64(3),
				int64(123),
				int64(456),
				1,
				map[any]any{
					8:  9,
					0:  1,
					2:  3,
					11: 6,
					13: 12,
					14: 15,
				},
				map[any]float64{
					5: 1.2,
					8: 1,
				},
				10,
			},
		},
	},
}

func getTraces(t *testing.T) (traces pb.Traces) {
	payload, err := vmsgp.Marshal(&data)
	assert.NoError(t, err)
	if err2 := traces.UnmarshalMsgDictionary(payload); err2 != nil {
		t.Fatal(err)
	}
	return traces
}

func TestTracePayloadV05Unmarshalling(t *testing.T) {
	var traces pb.Traces

	payload, err := vmsgp.Marshal(&data)
	assert.NoError(t, err)

	require.NoError(t, traces.UnmarshalMsgDictionary(payload), "Must not error when marshaling content")
	req, _ := http.NewRequest(http.MethodPost, "/v0.5/traces", io.NopCloser(bytes.NewReader(payload)))

	payloads, _ := HandleTracesPayload(req)
	tracePayloads := payloads.Legacy
	assert.Len(t, tracePayloads, 1, "Expected one translated payload")
	tracePayload := tracePayloads[0]
	translated, _ := ToTraces(zap.NewNop(), tracePayload, req, nil)
	assert.Equal(t, 1, translated.SpanCount(), "Span Count wrong")
	span := translated.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	assert.NotNil(t, span)
	assert.Equal(t, "my-name", span.Name())
	assert.Equal(t, 10, span.Attributes().Len(), "missing attributes")
	value, exists := span.Attributes().Get("service.name")
	assert.True(t, exists, "service.name missing")
	assert.Equal(t, "my-service", value.AsString(), "service.name attribute value incorrect")
	serviceVersionValue, _ := span.Attributes().Get("service.version")
	assert.Equal(t, "1.0.1", serviceVersionValue.AsString())
	spanResource, _ := span.Attributes().Get("dd.span.Resource")
	assert.Equal(t, "my-resource", spanResource.Str())
	spanResource1, _ := span.Attributes().Get("sampling.priority")
	assert.Equal(t, fmt.Sprintf("%f", 1.0), spanResource1.Str())
	numericAttributeValue, _ := span.Attributes().Get("numeric_attribute")
	numericAttributeFloat, _ := strconv.ParseFloat(numericAttributeValue.AsString(), 64)
	assert.Equal(t, 1.2, numericAttributeFloat)

	spanLink := span.Links().At(0)
	assert.Equal(t, "70666bf9dee4a3fe", spanLink.SpanID().String())
	assert.Equal(t, "0eacdb57bebc935038bf5b4802ccabd5", spanLink.TraceID().String())
	assert.Equal(t, "dd=k:v", spanLink.TraceState().AsRaw())
	spanLinkAttrVal, _ := spanLink.Attributes().Get("attr1")
	assert.Equal(t, "val1", spanLinkAttrVal.Str())
}

func TestTracePayloadV07Unmarshalling(t *testing.T) {
	traces := getTraces(t)
	apiPayload := pb.TracerPayload{
		LanguageName:    "1",
		LanguageVersion: "1",
		Chunks:          traceChunksFromTraces(traces),
		TracerVersion:   "1",
	}
	var reqBytes []byte
	bytez, _ := apiPayload.MarshalMsg(reqBytes)
	req, _ := http.NewRequest(http.MethodPost, "/v0.7/traces", io.NopCloser(bytes.NewReader(bytez)))

	payloads, _ := HandleTracesPayload(req)
	translatedPayloads := payloads.Legacy
	assert.Len(t, translatedPayloads, 1, "Expected one translated payload")
	translated := translatedPayloads[0]
	span := translated.GetChunks()[0].GetSpans()[0]
	assert.NotNil(t, span)
	assert.Len(t, span.GetMeta(), 6, "missing attributes")
	value, exists := span.GetMeta()["service.name"]
	assert.True(t, exists, "service.name missing")
	assert.Equal(t, "my-service", value, "service.name attribute value incorrect")
	assert.Equal(t, "my-name", span.GetName())
	assert.Equal(t, "my-resource", span.GetResource())
}

// TestTraceNativeLinksAndEventsRoundTrip verifies that the msgpack v0.7 decoder populates the native
// span_links/span_events proto fields from the wire and that they translate into OTel span links and
// events end-to-end (HandleTracesPayload -> ToTraces).
func TestTraceNativeLinksAndEventsRoundTrip(t *testing.T) {
	payload := pb.TracerPayload{
		Chunks: []*pb.TraceChunk{{Spans: []*pb.Span{{
			Service: "svc", Name: "op", Resource: "res", TraceID: 1, SpanID: 2,
			SpanLinks: []*pb.SpanLink{{
				TraceID: 0x1d99f09757cf199d, TraceIDHigh: 0xf233b7e1421e8bde,
				SpanID: 0x5ab19b8ebe922796, Tracestate: "dd=s:1", Flags: 1,
				Attributes: map[string]string{"link.reason": "batch"},
			}},
			SpanEvents: []*pb.SpanEvent{{
				TimeUnixNano: 111, Name: "exception",
				Attributes: map[string]*pb.AttributeAnyValue{
					"exception.message": {Type: pb.AttributeAnyValue_STRING_VALUE, StringValue: "boom"},
				},
			}},
		}}}},
	}
	var buf []byte
	bytez, err := payload.MarshalMsg(buf)
	require.NoError(t, err)
	req, _ := http.NewRequest(http.MethodPost, "/v0.7/traces", io.NopCloser(bytes.NewReader(bytez)))

	payloads, err := HandleTracesPayload(req)
	tracerPayloads := payloads.Legacy
	require.NoError(t, err)
	require.Len(t, tracerPayloads, 1)

	traces, err := ToTraces(zap.NewNop(), tracerPayloads[0], req, nil)
	require.NoError(t, err)
	span := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)

	require.Equal(t, 1, span.Links().Len())
	assert.Equal(t, "f233b7e1421e8bde1d99f09757cf199d", span.Links().At(0).TraceID().String())
	assert.Equal(t, "5ab19b8ebe922796", span.Links().At(0).SpanID().String())

	require.Equal(t, 1, span.Events().Len())
	assert.Equal(t, "exception", span.Events().At(0).Name())
	msg, ok := span.Events().At(0).Attributes().Get("exception.message")
	require.True(t, ok)
	assert.Equal(t, "boom", msg.Str())
}

func BenchmarkTranslatorv05(b *testing.B) {
	for b.Loop() {
		TestTracePayloadV05Unmarshalling(&testing.T{})
	}
	b.StopTimer()
}

func BenchmarkTranslatorv07(b *testing.B) {
	for b.Loop() {
		TestTracePayloadV07Unmarshalling(&testing.T{})
	}
	b.StopTimer()
}

func TestTracePayloadApiV02Unmarshalling(t *testing.T) {
	traces := getTraces(t)
	agentPayload := agentPayloadFromTraces(&traces)

	bytez, _ := proto.Marshal(&agentPayload)
	req, _ := http.NewRequest(http.MethodPost, "/api/v0.2/traces", io.NopCloser(bytes.NewReader(bytez)))

	payloads, _ := HandleTracesPayload(req)
	translatedPayloads := payloads.Legacy
	assert.Len(t, translatedPayloads, 2, "Expected two translated payload")
	for _, translated := range translatedPayloads {
		assert.NotNil(t, translated)
		assert.Len(t, translated.Chunks, 1)
		assert.Len(t, translated.Chunks[0].Spans, 1)
		span := translated.Chunks[0].Spans[0]

		assert.NotNil(t, span)
		assert.Len(t, span.Meta, 6, "missing attributes")
		assert.Equal(t, "my-service", span.Meta["service.name"])
		assert.Equal(t, "my-name", span.Name)
		assert.Equal(t, "my-resource", span.Resource)
	}
}

func agentPayloadFromTraces(traces *pb.Traces) (agentPayload pb.AgentPayload) {
	numberOfTraces := 2
	var tracerPayloads []*pb.TracerPayload
	for i := range numberOfTraces {
		payload := &pb.TracerPayload{
			LanguageName:    strconv.Itoa(i),
			LanguageVersion: strconv.Itoa(i),
			ContainerID:     strconv.Itoa(i),
			Chunks:          traceChunksFromTraces(*traces),
			TracerVersion:   strconv.Itoa(i),
		}
		tracerPayloads = append(tracerPayloads, payload)
	}

	return pb.AgentPayload{
		TracerPayloads: tracerPayloads,
	}
}

func TestUpsertHeadersAttributes(t *testing.T) {
	// Test case 1: Datadog-Meta-Tracer-Version is present in headers
	req1, _ := http.NewRequest(http.MethodGet, "http://example.com", http.NoBody)
	req1.Header.Set(header.TracerVersion, "1.2.3")
	attrs1 := pcommon.NewMap()
	upsertHeadersAttributes(req1, attrs1)
	val, ok := attrs1.Get("telemetry.sdk.version")
	assert.True(t, ok)
	assert.Equal(t, "Datadog-1.2.3", val.Str())

	// Test case 2: Datadog-Meta-Lang is present in headers with ".NET"
	req2, _ := http.NewRequest(http.MethodGet, "http://example.com", http.NoBody)
	req2.Header.Set(header.Lang, ".NET")
	attrs2 := pcommon.NewMap()
	upsertHeadersAttributes(req2, attrs2)
	val, ok = attrs2.Get("telemetry.sdk.language")
	assert.True(t, ok)
	assert.Equal(t, "dotnet", val.Str())
}

func TestToTraces64to128bits(t *testing.T) {
	// Test that we properly reconstruct a 128 bits TraceID from Datadog spans.
	// This is necessary when a datadog instrumented service has been called by an OTel instrumented one as Datadog will
	// split the TraceID into two different values:
	// * TraceID holds the lower 64 bits
	// * `_dd.p.tid` holds the upper 64 bits
	expectedTraceID128 := "f233b7e1421e8bde1d99f09757cf199d"
	expectedTraceID64 := "00000000000000001d99f09757cf199d"
	spanIDParentOtel, _ := strconv.ParseUint("6b953724b399048a", 16, 32)
	spanIDParentDD, _ := strconv.ParseUint("039f8ec65ed09993", 16, 32)
	spanIDChildDD, _ := strconv.ParseUint("5ab19b8ebe922796", 16, 32)

	spans := []pb.Span{
		{
			TraceID:  2133000431340558749,
			SpanID:   spanIDParentDD,
			ParentID: spanIDParentOtel,
			Meta: map[string]string{
				"_dd.p.tid": "f233b7e1421e8bde",
			},
		},
		{
			TraceID:  2133000431340558749,
			SpanID:   spanIDChildDD,
			ParentID: spanIDParentDD,
		},
	}
	payload := &pb.TracerPayload{
		Chunks: traceChunksFromSpans(spans),
	}

	req := &http.Request{
		Header: http.Header{},
	}
	req.Header.Set(header.Lang, "go")

	// Test 1: We reconstructed the 128 bits trace id on both spans
	cache, _ := lru.NewWithEvict(2, func(_ uint64, _ pcommon.TraceID) {})

	traces, _ := ToTraces(zap.NewNop(), payload, req, cache)
	assert.Equal(t, 2, traces.SpanCount(), "Expected 2 spans")

	for _, rs := range traces.ResourceSpans().All() {
		for _, ss := range rs.ScopeSpans().All() {
			for _, span := range ss.Spans().All() {
				assert.Equal(t, expectedTraceID128, span.TraceID().String())
			}
		}
	}

	// Test 2: TraceID is reconstructed only with the lower 64 bits (previous behavior)
	traces, _ = ToTraces(zap.NewNop(), payload, req, nil)
	assert.Equal(t, 2, traces.SpanCount(), "Expected 2 spans")

	for _, rs := range traces.ResourceSpans().All() {
		for _, ss := range rs.ScopeSpans().All() {
			for _, span := range ss.Spans().All() {
				assert.Equal(t, expectedTraceID64, span.TraceID().String())
			}
		}
	}
}

// TestToTraces128BitTraceIDSpanOrdering verifies that the 128-bit TraceID is reconstructed for
// every span of a trace regardless of the order spans appear in a chunk or how they are split
// across chunks. Only the chunk-local root span carries _dd.p.tid, and Datadog does not order
// spans root-first, so reconstructing per span in iteration order leaves spans that precede the
// root with a 64-bit (zero-padded) TraceID that no longer correlates with the rest of the trace.
func TestToTraces128BitTraceIDSpanOrdering(t *testing.T) {
	const (
		traceIDLower    = uint64(2133000431340558749)
		tidHex          = "f233b7e1421e8bde"
		expectedTraceID = "f233b7e1421e8bde1d99f09757cf199d"
	)

	rootSpan := func() *pb.Span {
		return &pb.Span{TraceID: traceIDLower, SpanID: 1, ParentID: 0, Meta: map[string]string{"_dd.p.tid": tidHex}}
	}
	childSpan := func() *pb.Span {
		return &pb.Span{TraceID: traceIDLower, SpanID: 2, ParentID: 1}
	}

	tests := []struct {
		name   string
		chunks []*pb.TraceChunk
	}{
		{
			name:   "child before root in same chunk",
			chunks: []*pb.TraceChunk{{Spans: []*pb.Span{childSpan(), rootSpan()}}},
		},
		{
			name: "child and root in separate chunks, root last",
			chunks: []*pb.TraceChunk{
				{Spans: []*pb.Span{childSpan()}},
				{Spans: []*pb.Span{rootSpan()}},
			},
		},
	}

	req := &http.Request{Header: http.Header{}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache, _ := lru.New[uint64, pcommon.TraceID](100)
			traces, err := ToTraces(zap.NewNop(), &pb.TracerPayload{Chunks: tt.chunks}, req, cache)
			require.NoError(t, err)

			var count int
			for _, rs := range traces.ResourceSpans().All() {
				for _, ss := range rs.ScopeSpans().All() {
					for _, span := range ss.Spans().All() {
						count++
						assert.Equal(t, expectedTraceID, span.TraceID().String(),
							"span %s should carry the reconstructed 128-bit trace ID", span.SpanID().String())
					}
				}
			}
			assert.Equal(t, 2, count, "expected 2 spans")
		})
	}
}

// TestToTraces128BitTraceIDMatchesLogs guards trace<->log correlation: a span's reconstructed
// 128-bit TraceID must be byte-identical to the one the logs translator derives from the same
// dd.trace_id + _dd.p.tid, otherwise logs and spans of the same trace would not join.
func TestToTraces128BitTraceIDMatchesLogs(t *testing.T) {
	const (
		traceIDLower = uint64(2133000431340558749)
		tidHex       = "f233b7e1421e8bde"
	)

	cache, _ := lru.New[uint64, pcommon.TraceID](100)
	payload := &pb.TracerPayload{Chunks: []*pb.TraceChunk{
		{Spans: []*pb.Span{{TraceID: traceIDLower, SpanID: 1, Meta: map[string]string{"_dd.p.tid": tidHex}}}},
	}}
	traces, err := ToTraces(zap.NewNop(), payload, &http.Request{Header: http.Header{}}, cache)
	require.NoError(t, err)

	logTraceID, ok := parseDatadogTraceID(strconv.FormatUint(traceIDLower, 10), tidHex)
	require.True(t, ok)

	spanTraceID := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).TraceID()
	assert.Equal(t, logTraceID, spanTraceID)
}

func TestToTracesSamplingPriority(t *testing.T) {
	newPayload := func(priority ddsampler.SamplingPriority, rootMetrics map[string]float64) *pb.TracerPayload {
		return &pb.TracerPayload{
			Chunks: []*pb.TraceChunk{
				{
					Priority: int32(priority),
					Spans: []*pb.Span{
						{
							TraceID:  1,
							SpanID:   1,
							Service:  "svc",
							Name:     "root",
							Resource: "/root",
							Metrics:  rootMetrics,
						},
						{
							TraceID:  1,
							SpanID:   2,
							ParentID: 1,
							Service:  "svc",
							Name:     "child",
							Resource: "/child",
						},
					},
				},
			},
		}
	}

	testCases := []struct {
		name             string
		payload          *pb.TracerPayload
		expectPresent    bool
		expectedPriority string
	}{
		{
			name: "propagates from span metric",
			payload: newPayload(ddsampler.PriorityNone, map[string]float64{
				"_sampling_priority_v1": float64(ddsampler.PriorityUserKeep),
			}),
			expectPresent:    true,
			expectedPriority: fmt.Sprintf("%f", float64(ddsampler.PriorityUserKeep)),
		},
		{
			name:             "propagates from chunk priority",
			payload:          newPayload(ddsampler.PriorityUserKeep, nil),
			expectPresent:    true,
			expectedPriority: fmt.Sprintf("%f", float64(ddsampler.PriorityUserKeep)),
		},
		{
			name:          "absent when unset",
			payload:       newPayload(ddsampler.PriorityNone, nil),
			expectPresent: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			traces, err := ToTraces(zap.NewNop(), tc.payload, &http.Request{Header: http.Header{}}, nil)
			require.NoError(t, err)
			require.Equal(t, 2, traces.SpanCount())

			for _, rs := range traces.ResourceSpans().All() {
				for _, ss := range rs.ScopeSpans().All() {
					for _, span := range ss.Spans().All() {
						samplingPriority, ok := span.Attributes().Get("sampling.priority")
						assert.Equal(t, tc.expectPresent, ok, "unexpected sampling.priority presence on span %s", span.Name())
						if tc.expectPresent {
							assert.Equal(t, tc.expectedPriority, samplingPriority.Str())
						}
					}
				}
			}
		})
	}
}

func TestToTracesServiceName(t *testing.T) {
	cases := []struct {
		name                string
		expectedServiceName string
		expectedSpanName    string
		spans               []pb.Span
	}{
		{
			name:                "check-base-service",
			expectedServiceName: "my-service",
			expectedSpanName:    "postgresql",
			spans: []pb.Span{
				{
					Name: "postgresql",
					Meta: map[string]string{
						"_dd.base_service": "my-service",
					},
				},
			},
		},
		{
			name:                "check-newspan-has-postprocessing",
			expectedServiceName: "my-service",
			expectedSpanName:    "POST",
			spans: []pb.Span{
				{
					Name: "servlet.request",
					Meta: map[string]string{
						"http.method":      "POST",
						"_dd.base_service": "my-service",
					},
				},
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			payload := &pb.TracerPayload{
				Chunks: traceChunksFromSpans(tt.spans),
			}

			req := &http.Request{
				Header: http.Header{},
			}

			traces, _ := ToTraces(zap.NewNop(), payload, req, nil)
			for _, rs := range traces.ResourceSpans().All() {
				actualServiceName, _ := rs.Resource().Attributes().Get("service.name")
				assert.Equal(t, tt.expectedServiceName, actualServiceName.AsString())
				for _, ss := range rs.ScopeSpans().All() {
					for _, span := range ss.Spans().All() {
						assert.Equal(t, tt.expectedSpanName, span.Name())
					}
				}
			}
		})
	}
}

// TestToTracesBaseServicePreservesPerSpanServiceName verifies the DD→OTEL→DD
// roundtrip path for spans that have a dedicated per-span service name (e.g.,
// database child spans like "defaultdb" or "postgresql") together with a
// _dd.base_service override. Without the fix, the original per-span service
// name is lost because span.Service is overwritten by _dd.base_service and
// nothing preserves the original value as a span attribute.
func TestToTracesBaseServicePreservesPerSpanServiceName(t *testing.T) {
	cases := []struct {
		name                        string
		spans                       []pb.Span
		expectedResourceServiceName string
		// expectedSpanServiceNames maps span name → expected span-level service.name attribute.
		// This is the value the DD exporter uses to recover the original per-span service.
		expectedSpanServiceNames map[string]string
	}{
		{
			name: "postgresql-child-with-dedicated-service",
			spans: []pb.Span{
				{
					Name:     "web.request",
					Service:  "my-app",
					TraceID:  1,
					SpanID:   1,
					ParentID: 0,
					Meta: map[string]string{
						"http.method": "GET",
						"http.route":  "/api/users",
					},
				},
				{
					Name:     "postgresql.query",
					Service:  "defaultdb",
					TraceID:  1,
					SpanID:   2,
					ParentID: 1,
					Meta: map[string]string{
						"_dd.base_service": "my-app",
						"db.type":          "postgresql",
						"db.operation":     "select",
						"db.instance":      "pg_users",
						"span.kind":        "client",
					},
				},
			},
			expectedResourceServiceName: "my-app",
			expectedSpanServiceNames: map[string]string{
				"select pg_users": "defaultdb",
			},
		},
		{
			name: "postgresql-child-with-insert-operation",
			spans: []pb.Span{
				{
					Name:     "web.request",
					Service:  "my-app",
					TraceID:  2,
					SpanID:   10,
					ParentID: 0,
					Meta: map[string]string{
						"http.method": "POST",
						"http.route":  "/api/orders",
					},
				},
				{
					Name:     "postgresql.query",
					Service:  "orders-db",
					TraceID:  2,
					SpanID:   11,
					ParentID: 10,
					Meta: map[string]string{
						"_dd.base_service": "my-app",
						"db.type":          "postgresql",
						"db.operation":     "insert",
						"db.instance":      "orders",
						"span.kind":        "client",
					},
				},
			},
			expectedResourceServiceName: "my-app",
			expectedSpanServiceNames: map[string]string{
				"insert orders": "orders-db",
			},
		},
		{
			name: "multiple-db-children-different-services",
			spans: []pb.Span{
				{
					Name:     "web.request",
					Service:  "my-app",
					TraceID:  3,
					SpanID:   100,
					ParentID: 0,
					Meta: map[string]string{
						"http.method": "GET",
						"http.route":  "/dashboard",
					},
				},
				{
					Name:     "postgresql.query",
					Service:  "defaultdb",
					TraceID:  3,
					SpanID:   101,
					ParentID: 100,
					Meta: map[string]string{
						"_dd.base_service": "my-app",
						"db.type":          "postgresql",
						"db.operation":     "select",
						"db.instance":      "analytics",
						"span.kind":        "client",
					},
				},
				{
					Name:     "redis.query",
					Service:  "redis-cache",
					TraceID:  3,
					SpanID:   102,
					ParentID: 100,
					Meta: map[string]string{
						"_dd.base_service": "my-app",
						"db.type":          "redis",
						"span.kind":        "client",
					},
				},
			},
			expectedResourceServiceName: "my-app",
			expectedSpanServiceNames: map[string]string{
				"select analytics": "defaultdb",
				"redis":            "redis-cache",
			},
		},
		{
			name: "span-without-base-service-has-no-span-level-service-name",
			spans: []pb.Span{
				{
					Name:     "web.request",
					Service:  "my-app",
					TraceID:  4,
					SpanID:   200,
					ParentID: 0,
					Meta: map[string]string{
						"http.method": "GET",
						"http.route":  "/health",
					},
				},
			},
			expectedResourceServiceName: "my-app",
			// No span should have a span-level service.name injected
			expectedSpanServiceNames: map[string]string{},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			payload := &pb.TracerPayload{
				LanguageName:    "go",
				LanguageVersion: "1.20",
				TracerVersion:   "v1",
				Chunks:          traceChunksFromSpans(tt.spans),
			}

			req := &http.Request{
				Header: http.Header{},
			}
			req.Header.Set(header.Lang, "go")

			traces, err := ToTraces(zap.NewNop(), payload, req, nil)
			require.NoError(t, err)

			for _, rs := range traces.ResourceSpans().All() {
				actualServiceName, ok := rs.Resource().Attributes().Get("service.name")
				assert.True(t, ok, "resource should have service.name")
				assert.Equal(t, tt.expectedResourceServiceName, actualServiceName.AsString())

				for _, ss := range rs.ScopeSpans().All() {
					for _, span := range ss.Spans().All() {
						expectedPerSpanSvc, shouldHaveAttr := tt.expectedSpanServiceNames[span.Name()]
						val, exists := span.Attributes().Get("service.name")
						if shouldHaveAttr {
							if assert.True(t, exists, "span %q should have span-level service.name attribute", span.Name()) {
								assert.Equal(t, expectedPerSpanSvc, val.AsString(),
									"span %q: per-span service.name should preserve the original dedicated service name", span.Name())
							}
						} else {
							assert.False(t, exists, "span %q should not have a span-level service.name attribute", span.Name())
						}
					}
				}
			}
		})
	}
}

func TestToTraces(t *testing.T) {
	cases := []struct {
		name                   string
		ddSpan                 pb.Span
		expectedSpanName       string
		expectedSpanAttributes map[string]string
	}{
		{
			"db-query-summary",
			pb.Span{
				Name: "postgresql.query",
				Meta: map[string]string{
					"db.query.summary": "select customers",
					"db.statement":     "select * from customers",
					"db.operation":     "select",
					"db.instance":      "pg_customers",
					"db.sql.table":     "customers",
					"db.type":          "postgresql",
					"peer.hostname":    "localhost",
				},
			},
			"select customers",
			map[string]string{
				"db.query.summary":   "select customers",
				"db.query.text":      "select * from customers",
				"db.operation.name":  "select",
				"db.collection.name": "customers",
				"db.namespace":       "pg_customers",
			},
		},
		{
			"db-operation-instance",
			pb.Span{
				Name: "postgresql.query",
				Meta: map[string]string{
					"db.operation":  "select",
					"db.instance":   "pg_customers",
					"db.type":       "postgresql",
					"db.namespace":  "namespace",
					"peer.hostname": "localhost",
				},
			},
			"select pg_customers",
			map[string]string{},
		},
		{
			"db-operation-namespace",
			pb.Span{
				Name: "postgresql.query",
				Meta: map[string]string{
					"db.operation":  "select",
					"db.type":       "postgresql",
					"db.namespace":  "pg_customers",
					"peer.hostname": "localhost",
				},
			},
			"select pg_customers",
			map[string]string{},
		},
		{
			"db-operation-hostname",
			pb.Span{
				Name: "postgresql.query",
				Meta: map[string]string{
					"db.operation":  "select",
					"db.type":       "postgresql",
					"peer.hostname": "localhost",
				},
			},
			"select localhost",
			map[string]string{},
		},
		{
			"db-operation",
			pb.Span{
				Name: "postgresql.query",
				Meta: map[string]string{
					"db.operation": "select",
					"db.type":      "postgresql",
				},
			},
			"select",
			map[string]string{},
		},
		{
			"db-type",
			pb.Span{
				Name: "postgresql.query",
				Meta: map[string]string{
					"db.instance":   "instance",
					"db.type":       "postgresql",
					"db.namespace":  "namespace",
					"peer.hostname": "localhost",
				},
			},
			"postgresql",
			map[string]string{},
		},
		{
			"db-redis",
			pb.Span{
				Name: "redis.query",
				Meta: map[string]string{
					"db.type": "redis",
				},
			},
			"redis",
			map[string]string{},
		},
		{
			"internal-spring-handler",
			pb.Span{
				Name:     "spring.handler",
				Resource: "ShippingController.shipOrder",
			},
			"ShippingController.shipOrder",
			map[string]string{},
		},
		{
			"http-request-request-with-route",
			pb.Span{
				Name: "http.request",
				Meta: map[string]string{
					"http.method": "POST",
					"http.route":  "/api/order",
				},
			},
			"POST /api/order",
			map[string]string{
				"http.request.method": "POST",
				"http.route":          "/api/order",
			},
		},
		{
			"web-request-request-withut-route",
			pb.Span{
				Name: "web.request",
				Meta: map[string]string{
					"http.method": "POST",
				},
			},
			"POST",
			map[string]string{
				"http.request.method": "POST",
			},
		},
		{
			"http-servlet-request-no-route",
			pb.Span{
				Name: "servlet.request",
				Meta: map[string]string{
					"http.method": "POST",
				},
			},
			"POST",
			map[string]string{
				"http.request.method": "POST",
			},
		},
		{
			"http-servlet-request-with-route",
			pb.Span{
				Name: "servlet.request",
				Meta: map[string]string{
					"http.method": "POST",
					"http.route":  "/route",
				},
			},
			"POST /route",
			map[string]string{
				"http.request.method": "POST",
				"http.route":          "/route",
			},
		},
		{
			"rpc.client-ok-with-method-and-service",
			pb.Span{
				Name: "grpc.client",
				Meta: map[string]string{
					"rpc.grpc.full_method": "/mydomain.MyDomainService/MyMethod",
					"grpc.code":            "OK",
					"rpc.system":           "grpc",
				},
				Error: 0,
			},
			"mydomain.MyDomainService/MyMethod",
			map[string]string{
				"rpc.service":              "mydomain.MyDomainService",
				"rpc.method":               "MyMethod",
				"rpc.response.status_code": "0",
			},
		},
		{
			"rpc.client-ok-dd-trace-java-style",
			pb.Span{
				Name:     "grpc.client",
				Resource: "/mydomain.MyDomainService/MyMethod",
				Meta: map[string]string{
					"grpc.code": "OK",
				},
				Error: 0,
			},
			"mydomain.MyDomainService/MyMethod",
			map[string]string{
				"rpc.service":              "mydomain.MyDomainService",
				"rpc.method":               "MyMethod",
				"rpc.response.status_code": "0",
				"rpc.system.name":          "grpc",
			},
		},
		{
			"rpc.client-error-with-method-and-service",
			pb.Span{
				Name: "grpc.client",
				Meta: map[string]string{
					"rpc.grpc.full_method": "/mydomain.MyDomainService/MyMethod",
					"grpc.code":            "UNKNOWN",
					"rpc.system":           "grpc",
				},
				Error: 2,
			},
			"mydomain.MyDomainService/MyMethod",
			map[string]string{
				"rpc.service":              "mydomain.MyDomainService",
				"rpc.method":               "MyMethod",
				"rpc.response.status_code": "2",
			},
		},
		{
			"rpc.client-ok-with-unexpected-full-method-format-missing-method",
			pb.Span{
				Name: "grpc.client",
				Meta: map[string]string{
					"rpc.grpc.full_method": "/mydomain.MyDomainService/",
					"grpc.code":            "OK",
					"rpc.system":           "grpc",
				},
				Error: 0,
			},
			"mydomain.MyDomainService",
			map[string]string{
				"rpc.service":              "mydomain.MyDomainService",
				"rpc.response.status_code": "0",
			},
		},
		{
			"rpc.client-ok-with-unexpected-full-method-format-missing-slash",
			pb.Span{
				Name: "grpc.client",
				Meta: map[string]string{
					"rpc.grpc.full_method": "mydomain.MyDomainService/MyMethod",
					"grpc.code":            "OK",
					"rpc.system":           "grpc",
				},
				Error: 0,
			},
			"mydomain.MyDomainService/MyMethod",
			map[string]string{
				"rpc.service":              "mydomain.MyDomainService",
				"rpc.method":               "MyMethod",
				"rpc.response.status_code": "0",
			},
		},
		{
			"rpc.server-ok-with-method-and-service",
			pb.Span{
				Name: "grpc.server",
				Meta: map[string]string{
					"rpc.grpc.full_method": "/mydomain.MyDomainService/MyMethod",
					"grpc.code":            "OK",
					"rpc.system":           "grpc",
				},
				Error: 0,
			},
			"mydomain.MyDomainService/MyMethod",
			map[string]string{
				"rpc.service":              "mydomain.MyDomainService",
				"rpc.method":               "MyMethod",
				"rpc.response.status_code": "0",
			},
		},
		{
			"aws-s3-headObject",
			pb.Span{
				Name: "aws.request",
				Meta: map[string]string{
					"aws.service":             "S3",
					"aws.operation":           "headObject",
					"aws.s3.bucket_name":      "my-bucket",
					"aws.response.request_id": "1234567890",
				},
			},
			"S3/headObject",
			map[string]string{
				"rpc.system.name": "aws-api",
				"rpc.service":     "S3",
				"rpc.method":      "headObject",
				"aws.s3.bucket":   "my-bucket",
				"aws.request_id":  "1234567890",
			},
		},
	}

	//nolint:govet
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			payload := &pb.TracerPayload{
				LanguageName:    "go",
				LanguageVersion: "1.20",
				TracerVersion:   "v1",
				ContainerID:     "container-123",
				Chunks: []*pb.TraceChunk{
					{
						Priority: 0,
						Spans:    []*pb.Span{&tt.ddSpan},
					},
				},
			}
			logger, _ := zap.NewDevelopment()
			traceIDCache, _ := lru.New[uint64, pcommon.TraceID](100)
			req, _ := http.NewRequest(http.MethodPost, "/v0.5/traces", http.NoBody)

			got, err := ToTraces(logger, payload, req, traceIDCache)
			assert.NoError(t, err)
			assert.Equal(t, 1, got.SpanCount())
			gotSpan := got.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
			assert.Equal(t, tt.expectedSpanName, gotSpan.Name())
			for k, want := range tt.expectedSpanAttributes {
				val, ok := gotSpan.Attributes().Get(k)
				assert.True(t, ok, "attribute %s missing", k)
				assert.Equal(t, want, val.AsString(), "attribute %s value mismatch", k)
			}
		})
	}
}

func TestToTracesServerAddress(t *testing.T) {
	cases := []struct {
		name                  string
		expectedServerAddress string
		spans                 []pb.Span
	}{
		{
			name:                  "client-server-address-already-set",
			expectedServerAddress: "serverAddress",
			spans: []pb.Span{
				{
					Name: "span",
					Meta: map[string]string{
						"span.kind":      "client",
						"server.address": "serverAddress",
						"peer.hostname":  "peerHostname",
					},
				},
			},
		},
		{
			name:                  "client-no-server-address",
			expectedServerAddress: "peerHostname",
			spans: []pb.Span{
				{
					Name: "span",
					Meta: map[string]string{
						"span.kind":     "client",
						"peer.hostname": "peerHostname",
					},
				},
			},
		},
		{
			name:                  "consumer",
			expectedServerAddress: "peerHostname",
			spans: []pb.Span{
				{
					Name: "span",
					Meta: map[string]string{
						"span.kind":     "consumer",
						"peer.hostname": "peerHostname",
					},
				},
			},
		},
		{
			name:                  "producer",
			expectedServerAddress: "peerHostname",
			spans: []pb.Span{
				{
					Name: "span",
					Meta: map[string]string{
						"span.kind":     "consumer",
						"peer.hostname": "peerHostname",
					},
				},
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			payload := &pb.TracerPayload{
				Chunks: traceChunksFromSpans(tt.spans),
			}

			req := &http.Request{
				Header: http.Header{},
			}

			traces, _ := ToTraces(zap.NewNop(), payload, req, nil)
			for _, rs := range traces.ResourceSpans().All() {
				for _, ss := range rs.ScopeSpans().All() {
					for _, span := range ss.Spans().All() {
						val, _ := span.Attributes().Get("server.address")
						assert.Equal(t, tt.expectedServerAddress, val.Str())
					}
				}
			}
		})
	}
}

// translateSingleSpan runs a single Datadog span through ToTraces and returns the resulting OTel span.
func translateSingleSpan(t *testing.T, span *pb.Span) ptrace.Span {
	t.Helper()
	span.Service = "svc"
	span.Name = "op"
	payload := &pb.TracerPayload{Chunks: []*pb.TraceChunk{{Spans: []*pb.Span{span}}}}
	traces, err := ToTraces(zap.NewNop(), payload, &http.Request{Header: http.Header{}}, nil)
	require.NoError(t, err)
	require.Equal(t, 1, traces.SpanCount())
	return traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
}

func TestSetSpanLinks(t *testing.T) {
	// A 128-bit linked trace id split as Datadog stores it, so it can be reassembled either from the
	// native trace_id_high field or from the decimal _dd.span_links meta form.
	const (
		linkLow      = uint64(0x1d99f09757cf199d) // 2133000431340558749
		linkHigh     = uint64(0xf233b7e1421e8bde) // 17452495159095626718
		linkSpan     = uint64(0x5ab19b8ebe922796) // 6535175571676211094
		wantTraceID  = "f233b7e1421e8bde1d99f09757cf199d"
		wantSpanID   = "5ab19b8ebe922796"
		decimalLinks = `[{"trace_id":2133000431340558749,"trace_id_high":17452495159095626718,"span_id":6535175571676211094,"attributes":{"link.reason":"batch"},"tracestate":"dd=s:1","flags":1}]`
		hexLinks     = `[{"trace_id":"f233b7e1421e8bde1d99f09757cf199d","span_id":"5ab19b8ebe922796","tracestate":"dd=s:1","attributes":{"link.reason":"batch"}}]`
	)

	assertLink := func(t *testing.T, span ptrace.Span, wantFlags uint32) {
		require.Equal(t, 1, span.Links().Len())
		link := span.Links().At(0)
		assert.Equal(t, wantTraceID, link.TraceID().String())
		assert.Equal(t, wantSpanID, link.SpanID().String())
		assert.Equal(t, "dd=s:1", link.TraceState().AsRaw())
		assert.Equal(t, wantFlags, link.Flags())
		attr, ok := link.Attributes().Get("link.reason")
		require.True(t, ok)
		assert.Equal(t, "batch", attr.Str())
		// The meta form must never surface as a raw span attribute.
		_, leaked := span.Attributes().Get("_dd.span_links")
		assert.False(t, leaked, "_dd.span_links leaked as a span attribute")
	}

	t.Run("native span_links", func(t *testing.T) {
		span := translateSingleSpan(t, &pb.Span{
			TraceID: 1, SpanID: 1,
			SpanLinks: []*pb.SpanLink{{
				TraceID: linkLow, TraceIDHigh: linkHigh, SpanID: linkSpan,
				Tracestate: "dd=s:1", Flags: 1,
				Attributes: map[string]string{"link.reason": "batch"},
			}},
			// Native links take precedence over a meta copy; the meta copy must not add a duplicate.
			Meta: map[string]string{"_dd.span_links": `[{"trace_id":42,"span_id":42}]`},
		})
		assertLink(t, span, 1)
	})

	t.Run("meta _dd.span_links decimal (dd-trace)", func(t *testing.T) {
		span := translateSingleSpan(t, &pb.Span{
			TraceID: 1, SpanID: 1,
			Meta: map[string]string{"_dd.span_links": decimalLinks},
		})
		assertLink(t, span, 1)
	})

	t.Run("meta _dd.span_links hex (agent OTLP)", func(t *testing.T) {
		span := translateSingleSpan(t, &pb.Span{
			TraceID: 1, SpanID: 1,
			Meta: map[string]string{"_dd.span_links": hexLinks},
		})
		assertLink(t, span, 0)
	})
}

func TestSetSpanEvents(t *testing.T) {
	assertEvents := func(t *testing.T, span ptrace.Span) {
		require.Equal(t, 2, span.Events().Len())

		custom := span.Events().At(0)
		assert.Equal(t, "custom.checkpoint", custom.Name())
		assert.Equal(t, pcommon.Timestamp(111), custom.Timestamp())
		stage, ok := custom.Attributes().Get("stage")
		require.True(t, ok)
		assert.Equal(t, "validate", stage.Str())
		ok2, ok := custom.Attributes().Get("ok")
		require.True(t, ok)
		assert.True(t, ok2.Bool())

		exc := span.Events().At(1)
		assert.Equal(t, "exception", exc.Name())
		msg, ok := exc.Attributes().Get("exception.message")
		require.True(t, ok)
		assert.Equal(t, "connection refused", msg.Str())

		// Event meta keys must never surface as raw span attributes.
		_, leaked := span.Attributes().Get("events")
		assert.False(t, leaked, "events leaked as a span attribute")
		_, leaked = span.Attributes().Get("_dd.span_events.has_exception")
		assert.False(t, leaked)
	}

	t.Run("native span_events", func(t *testing.T) {
		span := translateSingleSpan(t, &pb.Span{
			TraceID: 1, SpanID: 1,
			SpanEvents: []*pb.SpanEvent{
				{TimeUnixNano: 111, Name: "custom.checkpoint", Attributes: map[string]*pb.AttributeAnyValue{
					"stage": {Type: pb.AttributeAnyValue_STRING_VALUE, StringValue: "validate"},
					"ok":    {Type: pb.AttributeAnyValue_BOOL_VALUE, BoolValue: true},
				}},
				{TimeUnixNano: 222, Name: "exception", Attributes: map[string]*pb.AttributeAnyValue{
					"exception.message": {Type: pb.AttributeAnyValue_STRING_VALUE, StringValue: "connection refused"},
				}},
			},
			// Native events take precedence over the meta copy.
			Meta: map[string]string{"events": `[{"name":"ignored"}]`, "_dd.span_events.has_exception": "true"},
		})
		assertEvents(t, span)
	})

	t.Run("meta events fallback", func(t *testing.T) {
		span := translateSingleSpan(t, &pb.Span{
			TraceID: 1, SpanID: 1,
			Meta: map[string]string{
				"events":                        `[{"name":"custom.checkpoint","time_unix_nano":111,"attributes":{"stage":"validate","ok":true}},{"name":"exception","time_unix_nano":222,"attributes":{"exception.message":"connection refused"}}]`,
				"_dd.span_events.has_exception": "true",
			},
		})
		assertEvents(t, span)
	})

	t.Run("native span_events typed attributes", func(t *testing.T) {
		span := translateSingleSpan(t, &pb.Span{
			TraceID: 1, SpanID: 1,
			SpanEvents: []*pb.SpanEvent{{TimeUnixNano: 1, Name: "typed", Attributes: map[string]*pb.AttributeAnyValue{
				"i": {Type: pb.AttributeAnyValue_INT_VALUE, IntValue: 7},
				"d": {Type: pb.AttributeAnyValue_DOUBLE_VALUE, DoubleValue: 2.5},
				"arr": {Type: pb.AttributeAnyValue_ARRAY_VALUE, ArrayValue: &pb.AttributeArray{Values: []*pb.AttributeArrayValue{
					{Type: pb.AttributeArrayValue_STRING_VALUE, StringValue: "a"},
					{Type: pb.AttributeArrayValue_STRING_VALUE, StringValue: "b"},
				}}},
			}}},
		})
		require.Equal(t, 1, span.Events().Len())
		attrs := span.Events().At(0).Attributes()
		i, ok := attrs.Get("i")
		require.True(t, ok)
		assert.Equal(t, int64(7), i.Int())
		d, ok := attrs.Get("d")
		require.True(t, ok)
		assert.Equal(t, 2.5, d.Double())
		arr, ok := attrs.Get("arr")
		require.True(t, ok)
		require.Equal(t, 2, arr.Slice().Len())
		assert.Equal(t, "a", arr.Slice().At(0).Str())
		assert.Equal(t, "b", arr.Slice().At(1).Str())
	})
}

func TestSetMetaStruct(t *testing.T) {
	// The value of every meta_struct entry is itself a msgpack document, as dd-trace tracers encode it.
	encode := func(t *testing.T, v any) []byte {
		b, err := vmsgp.Marshal(v)
		require.NoError(t, err)
		return b
	}
	// An IAST report as dd-trace-py 4.x sends it with DD_IAST_ENABLED=true.
	iastReport := map[string]any{
		"vulnerabilities": []any{
			map[string]any{
				"type": "SQL_INJECTION",
				"evidence": map[string]any{"valueParts": []any{
					map[string]any{"value": "select * from t where n = '"},
					map[string]any{"redacted": true, "source": 0, "pattern": "abc"},
					map[string]any{"value": "'"},
				}},
				"location": map[string]any{"spanId": uint64(42), "path": "app.py", "line": 6, "method": "sqli", "stackId": "1"},
				"hash":     651293933,
			},
			map[string]any{
				"type":     "WEAK_HASH",
				"evidence": map[string]any{"value": "md5"},
				"location": map[string]any{"path": "crypto.py", "line": 12},
				"hash":     1234,
			},
		},
		"sources": []any{
			map[string]any{"origin": "http.request.parameter", "name": "n", "redacted": true, "pattern": "abc"},
		},
	}

	tests := []struct {
		name       string
		metaStruct map[string][]byte
		check      func(t *testing.T, span ptrace.Span)
	}{
		{
			name:       "iast vulnerabilities become span events",
			metaStruct: map[string][]byte{"iast": encode(t, iastReport)},
			check: func(t *testing.T, span ptrace.Span) {
				require.Equal(t, 2, span.Events().Len())

				sqli := span.Events().At(0)
				assert.Equal(t, "iast.vulnerability", sqli.Name())
				assert.Equal(t, span.StartTimestamp(), sqli.Timestamp())
				assert.Equal(t, map[string]any{
					"iast.type":          "SQL_INJECTION",
					"iast.hash":          int64(651293933),
					"iast.evidence":      "select * from t where n = '[redacted]'",
					"iast.sources":       []any{"http.request.parameter:n"},
					"iast.span_id":       "42",
					"iast.stack_id":      "1",
					"code.file.path":     "app.py",
					"code.line.number":   int64(6),
					"code.function.name": "sqli",
				}, sqli.Attributes().AsRaw())

				weak := span.Events().At(1)
				assert.Equal(t, "iast.vulnerability", weak.Name())
				assert.Equal(t, map[string]any{
					"iast.type":        "WEAK_HASH",
					"iast.hash":        int64(1234),
					"iast.evidence":    "md5",
					"code.file.path":   "crypto.py",
					"code.line.number": int64(12),
				}, weak.Attributes().AsRaw())

				_, leaked := span.Attributes().Get("dd.meta_struct.iast")
				assert.False(t, leaked, "translated iast report must not also surface as an attribute")
			},
		},
		{
			name:       "other keys are kept as a JSON attribute",
			metaStruct: map[string][]byte{"_dd.stack": encode(t, map[string]any{"vulnerability": []any{map[string]any{"id": "1", "frames": []any{map[string]any{"file": "app.py", "line": 6}}}}})},
			check: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, 0, span.Events().Len())
				v, ok := span.Attributes().Get("dd.meta_struct._dd.stack")
				require.True(t, ok)
				assert.JSONEq(t, `{"vulnerability":[{"id":"1","frames":[{"file":"app.py","line":6}]}]}`, v.Str())
			},
		},
		{
			name:       "iast of an unknown shape falls back to a JSON attribute",
			metaStruct: map[string][]byte{"iast": encode(t, "not a report")},
			check: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, 0, span.Events().Len())
				v, ok := span.Attributes().Get("dd.meta_struct.iast")
				require.True(t, ok)
				assert.Equal(t, `"not a report"`, v.Str())
			},
		},
		{
			name:       "iast without vulnerabilities falls back to a JSON attribute",
			metaStruct: map[string][]byte{"iast": encode(t, map[string]any{"unexpected": "shape"})},
			check: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, 0, span.Events().Len())
				v, ok := span.Attributes().Get("dd.meta_struct.iast")
				require.True(t, ok)
				assert.JSONEq(t, `{"unexpected":"shape"}`, v.Str())
			},
		},
		{
			name: "evidence referencing a missing source is skipped",
			metaStruct: map[string][]byte{"iast": encode(t, map[string]any{
				"vulnerabilities": []any{map[string]any{
					"type":     "SSRF",
					"evidence": map[string]any{"valueParts": []any{map[string]any{"source": 0}, map[string]any{"source": 1}, map[string]any{"source": 5}, map[string]any{"source": -1}}},
					"location": map[string]any{"path": "net.py", "line": 3, "method": ""},
					"hash":     7,
				}},
				"sources": []any{map[string]any{"origin": "http.request.body", "name": "url"}},
			})},
			check: func(t *testing.T, span ptrace.Span) {
				require.Equal(t, 1, span.Events().Len())
				attrs := span.Events().At(0).Attributes()
				sources, ok := attrs.Get("iast.sources")
				require.True(t, ok)
				require.Equal(t, 1, sources.Slice().Len())
				assert.Equal(t, "http.request.body:url", sources.Slice().At(0).Str())
				// Empty evidence and an empty location field are not rendered as attributes.
				_, ok = attrs.Get("iast.evidence")
				assert.False(t, ok)
				_, ok = attrs.Get("code.function.name")
				assert.False(t, ok)
			},
		},
		{
			name:       "undecodable values are dropped",
			metaStruct: map[string][]byte{"iast": {0xc1}, "other": {}},
			check: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, 0, span.Events().Len())
				_, ok := span.Attributes().Get("dd.meta_struct.iast")
				assert.False(t, ok)
				_, ok = span.Attributes().Get("dd.meta_struct.other")
				assert.False(t, ok)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.check(t, translateSingleSpan(t, &pb.Span{TraceID: 1, SpanID: 1, Start: 1000, Duration: 10, MetaStruct: tt.metaStruct}))
		})
	}
}
