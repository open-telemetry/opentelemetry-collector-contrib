// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package zipkinv2

import (
	"errors"
	"math"
	"testing"

	zipkinmodel "github.com/openzipkin/zipkin-go/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/goldendataset"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/testdata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/tracetranslator"
)

func TestZipkinEndpointFromTagsPrefersV1ServicePeerName(t *testing.T) {
	redundantKeys := make(map[string]bool)
	zTags := map[string]string{
		"peer.service":      "legacy-peer",
		"service.peer.name": "v1-peer",
	}

	endpoint := zipkinEndpointFromTags(zTags, "local-service", true, redundantKeys)
	assert.NotNil(t, endpoint)
	assert.Equal(t, "v1-peer", endpoint.ServiceName)
	assert.True(t, redundantKeys["service.peer.name"])
	assert.False(t, redundantKeys["peer.service"])
}

func TestResourceToZipkinEndpointServiceNameAndAttributeMapCloudResourceConventionsMigration(t *testing.T) {
	cases := []struct {
		name       string
		emitV1     bool
		dontEmitV0 bool
		expectsV0  bool
		expectsV1  bool
	}{
		{name: "v0 only", emitV1: false, dontEmitV0: false, expectsV0: true, expectsV1: false},
		{name: "double publish", emitV1: true, dontEmitV0: false, expectsV0: true, expectsV1: true},
		{name: "v1 only", emitV1: true, dontEmitV0: true, expectsV0: false, expectsV1: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := featuregate.GlobalRegistry().Set("pkg.translator.zipkin.EmitV1CloudResourceConventions", tc.emitV1)
			assert.NoError(t, err)
			err = featuregate.GlobalRegistry().Set("pkg.translator.zipkin.DontEmitV0CloudResourceConventions", tc.dontEmitV0)
			assert.NoError(t, err)
			t.Cleanup(func() {
				assert.NoError(t, featuregate.GlobalRegistry().Set("pkg.translator.zipkin.DontEmitV0CloudResourceConventions", true))
				assert.NoError(t, featuregate.GlobalRegistry().Set("pkg.translator.zipkin.EmitV1CloudResourceConventions", true))
			})

			resource := pcommon.NewResource()
			resource.Attributes().PutStr("faas.id", "my-faas")

			_, zTags := resourceToZipkinEndpointServiceNameAndAttributeMap(resource)

			_, hasV0 := zTags["faas.id"]
			_, hasV1 := zTags["cloud.resource_id"]
			assert.Equal(t, tc.expectsV0, hasV0)
			assert.Equal(t, tc.expectsV1, hasV1)
		})
	}
}

func TestInternalTracesToZipkinSpans(t *testing.T) {
	tests := []struct {
		name string
		td   ptrace.Traces
		zs   []*zipkinmodel.SpanModel
		err  error
	}{
		{
			name: "empty",
			td:   ptrace.NewTraces(),
			err:  nil,
		},
		{
			name: "oneEmpty",
			td:   testdata.GenerateTracesOneEmptyResourceSpans(),
			zs:   []*zipkinmodel.SpanModel{},
			err:  nil,
		},
		{
			name: "noLibs",
			td:   testdata.GenerateTracesNoLibraries(),
			zs:   []*zipkinmodel.SpanModel{},
			err:  nil,
		},
		{
			name: "oneEmptyLib",
			td:   testdata.GenerateTracesOneEmptyInstrumentationLibrary(),
			zs:   []*zipkinmodel.SpanModel{},
			err:  nil,
		},
		{
			name: "oneSpanNoResource",
			td:   testdata.GenerateTracesOneSpanNoResource(),
			zs:   []*zipkinmodel.SpanModel{},
			err:  errors.New("TraceID is invalid"),
		},
		{
			name: "oneSpanOk",
			td:   generateTraceOneSpanOneTraceID(ptrace.StatusCodeOk),
			zs:   []*zipkinmodel.SpanModel{zipkinOneSpan(ptrace.StatusCodeOk)},
			err:  nil,
		},
		{
			name: "oneSpanError",
			td:   generateTraceOneSpanOneTraceID(ptrace.StatusCodeError),
			zs:   []*zipkinmodel.SpanModel{zipkinOneSpan(ptrace.StatusCodeError)},
			err:  nil,
		},
		{
			name: "oneSpanUnset",
			td:   generateTraceOneSpanOneTraceID(ptrace.StatusCodeUnset),
			zs:   []*zipkinmodel.SpanModel{zipkinOneSpan(ptrace.StatusCodeUnset)},
			err:  nil,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spans, err := FromTranslator{}.FromTraces(test.td)
			assert.Equal(t, test.err, err)
			if test.name == "empty" {
				assert.Nil(t, spans)
			} else {
				assert.Len(t, spans, len(test.zs))
				assert.Equal(t, test.zs, spans)
			}
		})
	}
}

// TestExtractScopeTags covers the default behavior with the Scope semconv gates
// at their Beta stage, where the translator emits the v1 otel.scope.* attributes.
func TestExtractScopeTags(t *testing.T) {
	tests := []struct {
		name     string
		scopeCfg func(pcommon.InstrumentationScope)
		res      map[string]string
	}{
		{
			name:     "empty scope",
			scopeCfg: func(_ pcommon.InstrumentationScope) {},
			res:      map[string]string{},
		},
		{
			name: "with attributes and name/version",
			scopeCfg: func(il pcommon.InstrumentationScope) {
				il.SetName("otel-lib")
				il.SetVersion("v1.2.3")
				il.Attributes().PutStr("custom.key", "custom.val")
			},
			res: map[string]string{
				"custom.key":         "custom.val",
				"otel.scope.name":    "otel-lib",
				"otel.scope.version": "v1.2.3",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			il := pcommon.NewInstrumentationScope()
			tt.scopeCfg(il)

			zTags := map[string]string{}
			extractScopeTags(il, zTags)

			assert.Equal(t, tt.res, zTags)
		})
	}
}

// TestExtractScopeTagsV0 covers the deprecated v0 otel.library.* output emitted
// when the Scope semconv gates are disabled. Remove this test once the gates are
// promoted to stable and the v0 attributes are no longer emitted.
func TestExtractScopeTagsV0(t *testing.T) {
	require.NoError(t, featuregate.GlobalRegistry().Set("pkg.translator.zipkin.DontEmitV0ScopeConventions", false))
	require.NoError(t, featuregate.GlobalRegistry().Set("pkg.translator.zipkin.EmitV1ScopeConventions", false))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set("pkg.translator.zipkin.DontEmitV0ScopeConventions", true))
		require.NoError(t, featuregate.GlobalRegistry().Set("pkg.translator.zipkin.EmitV1ScopeConventions", true))
	})

	il := pcommon.NewInstrumentationScope()
	il.SetName("otel-lib")
	il.SetVersion("v1.2.3")
	il.Attributes().PutStr("custom.key", "custom.val")

	zTags := map[string]string{}
	extractScopeTags(il, zTags)

	assert.Equal(t, map[string]string{
		"custom.key":           "custom.val",
		"otel.library.name":    "otel-lib",
		"otel.library.version": "v1.2.3",
	}, zTags)
}

func TestInternalTracesToZipkinSpansAndBack(t *testing.T) {
	tds, err := goldendataset.GenerateTraces(
		"../../../../internal/coreinternal/goldendataset/testdata/generated_pict_pairs_traces.txt",
		"../../../../internal/coreinternal/goldendataset/testdata/generated_pict_pairs_spans.txt",
	)
	assert.NoError(t, err)
	for _, td := range tds {
		zipkinSpans, err := FromTranslator{}.FromTraces(td)
		assert.NoError(t, err)
		assert.Len(t, zipkinSpans, td.SpanCount())
		tdFromZS, zErr := ToTranslator{}.ToTraces(zipkinSpans)
		assert.NoError(t, zErr, "%+v", zipkinSpans)
		assert.NotNil(t, tdFromZS)
		assert.Equal(t, td.SpanCount(), tdFromZS.SpanCount())

		// check that all timestamps converted back and forth without change
		for i := 0; i < td.ResourceSpans().Len(); i++ {
			instSpans := td.ResourceSpans().At(i).ScopeSpans()
			for j := 0; j < instSpans.Len(); j++ {
				spans := instSpans.At(j).Spans()
				for k := 0; k < spans.Len(); k++ {
					span := spans.At(k)

					// search for the span with the same id to compare to
					spanFromZS := findSpanByID(tdFromZS.ResourceSpans(), span.SpanID())

					assert.Equal(t, span.StartTimestamp().AsTime().UnixNano(), spanFromZS.StartTimestamp().AsTime().UnixNano())
					assert.Equal(t, span.EndTimestamp().AsTime().UnixNano(), spanFromZS.EndTimestamp().AsTime().UnixNano())
				}
			}
		}
	}
}

func findSpanByID(rs ptrace.ResourceSpansSlice, spanID pcommon.SpanID) ptrace.Span {
	for i := 0; i < rs.Len(); i++ {
		instSpans := rs.At(i).ScopeSpans()
		for j := 0; j < instSpans.Len(); j++ {
			spans := instSpans.At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				span := spans.At(k)
				if span.SpanID() == spanID {
					return span
				}
			}
		}
	}
	return ptrace.Span{}
}

func generateTraceOneSpanOneTraceID(status ptrace.StatusCode) ptrace.Traces {
	td := testdata.GenerateTracesOneSpan()
	span := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	span.SetTraceID([16]byte{
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10,
	})
	span.SetSpanID([8]byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
	switch status {
	case ptrace.StatusCodeError:
		span.Status().SetCode(ptrace.StatusCodeError)
		span.Status().SetMessage("error message")
	case ptrace.StatusCodeOk:
		span.Status().SetCode(ptrace.StatusCodeOk)
		span.Status().SetMessage("")
	default:
		span.Status().SetCode(ptrace.StatusCodeUnset)
		span.Status().SetMessage("")
	}
	return td
}

func zipkinOneSpan(status ptrace.StatusCode) *zipkinmodel.SpanModel {
	trueBool := true

	var spanErr error
	spanTags := map[string]string{
		"resource-attr": "resource-attr-val-1",
	}

	switch status {
	case ptrace.StatusCodeOk:
		spanTags["otel.status_code"] = "STATUS_CODE_OK"
	case ptrace.StatusCodeError:
		spanTags["otel.status_code"] = "STATUS_CODE_ERROR"
		spanTags["otel.status_description"] = "error message"
		spanTags[tracetranslator.TagError] = "true"
		spanErr = errors.New("error message")
	}

	return &zipkinmodel.SpanModel{
		SpanContext: zipkinmodel.SpanContext{
			TraceID:  zipkinmodel.TraceID{High: 72623859790382856, Low: 651345242494996240},
			ID:       72623859790382856,
			ParentID: nil,
			Debug:    false,
			Sampled:  &trueBool,
			Err:      spanErr,
		},
		LocalEndpoint: &zipkinmodel.Endpoint{
			ServiceName: "OTLPResourceNoServiceName",
		},
		RemoteEndpoint: nil,
		Annotations: []zipkinmodel.Annotation{
			{
				Timestamp: testdata.TestSpanEventTime,
				Value:     "event-with-attr|{\"span-event-attr\":\"span-event-attr-val\"}|2",
			},
			{
				Timestamp: testdata.TestSpanEventTime,
				Value:     "event|{}|2",
			},
		},
		Tags:      spanTags,
		Name:      "operationA",
		Timestamp: testdata.TestSpanStartTime,
		Duration:  1000000468,
		Shared:    false,
	}
}

func TestFromTracesNonFiniteEventAndLinkAttributes(t *testing.T) {
	traces := ptrace.NewTraces()
	otlpSpans := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
	valid := otlpSpans.AppendEmpty()
	valid.SetName("valid")
	valid.SetTraceID(pcommon.TraceID{1})
	valid.SetSpanID(pcommon.SpanID{3})
	span := otlpSpans.AppendEmpty()
	span.SetTraceID(pcommon.TraceID{1})
	span.SetSpanID(pcommon.SpanID{1})

	putAttributes := func(attrs pcommon.Map) {
		attrs.PutDouble("nan", math.NaN())
		attrs.PutDouble("finite", 1.5)
		nested := attrs.PutEmptySlice("slice")
		nested.AppendEmpty().SetDouble(math.Inf(1))
		nested.AppendEmpty().SetEmptyMap().PutDouble("negative", math.Inf(-1))
	}
	event := span.Events().AppendEmpty()
	event.SetName("event")
	putAttributes(event.Attributes())
	link := span.Links().AppendEmpty()
	link.SetTraceID(pcommon.TraceID{2})
	link.SetSpanID(pcommon.SpanID{2})
	putAttributes(link.Attributes())

	spans, err := FromTranslator{}.FromTraces(traces)
	require.NoError(t, err)
	require.Len(t, spans, 2)
	assert.Equal(t, "valid", spans[0].Name)

	const want = `{"finite":1.5,"nan":"NaN","slice":["Infinity",{"negative":"-Infinity"}]}`
	require.Len(t, spans[1].Annotations, 1)
	assert.Contains(t, spans[1].Annotations[0].Value, want)
	assert.Contains(t, spans[1].Tags["otlp.link.0"], want)
}
