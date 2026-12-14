// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package genainormalizerprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/genainormalizerprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/genainormalizerprocessor/internal/openinference"
)

// newNormalizer builds a single-source sourceNormalizer from a fixture lookup
// table so machinery tests do not depend on the populated built-in tables.
func newNormalizer(lookup map[string]string, removeOriginals, overwrite bool) sourceNormalizer {
	return sourceNormalizer{
		lookupTable:     lookup,
		removeOriginals: removeOriginals,
		overwrite:       overwrite,
	}
}

func newSpan() (ptrace.Traces, ptrace.Span) {
	td := ptrace.NewTraces()
	span := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	return td, span
}

func TestNormalizeAttributes(t *testing.T) {
	tests := []struct {
		name            string
		lookup          map[string]string
		transformValue  valueTransformer
		removeOriginals bool
		overwrite       bool
		setup           func(pcommon.Map)
		verify          func(*testing.T, pcommon.Map)
	}{
		{
			name:            "string rename, remove_originals=true",
			lookup:          map[string]string{"src.model": "dst.model"},
			removeOriginals: true,
			setup: func(attrs pcommon.Map) {
				attrs.PutStr("src.model", "m")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("dst.model")
				require.True(t, ok)
				assert.Equal(t, "m", v.Str())
				_, ok = attrs.Get("src.model")
				assert.False(t, ok)
			},
		},
		{
			name:   "int rename",
			lookup: map[string]string{"src.count": "dst.count"},
			setup: func(attrs pcommon.Map) {
				attrs.PutInt("src.count", 42)
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("dst.count")
				require.True(t, ok)
				assert.Equal(t, int64(42), v.Int())
			},
		},
		{
			name:   "double rename",
			lookup: map[string]string{"src.ratio": "dst.ratio"},
			setup: func(attrs pcommon.Map) {
				attrs.PutDouble("src.ratio", 0.7)
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("dst.ratio")
				require.True(t, ok)
				assert.Equal(t, 0.7, v.Double())
			},
		},
		{
			name:   "bool rename",
			lookup: map[string]string{"src.flag": "dst.flag"},
			setup: func(attrs pcommon.Map) {
				attrs.PutBool("src.flag", true)
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("dst.flag")
				require.True(t, ok)
				assert.True(t, v.Bool())
			},
		},
		{
			name:   "slice rename snapshots source before write",
			lookup: map[string]string{"src.list": "dst.list"},
			setup: func(attrs pcommon.Map) {
				s := attrs.PutEmptySlice("src.list")
				s.AppendEmpty().SetStr("a")
				s.AppendEmpty().SetStr("b")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("dst.list")
				require.True(t, ok)
				require.Equal(t, pcommon.ValueTypeSlice, v.Type())
				require.Equal(t, 2, v.Slice().Len())
				assert.Equal(t, "a", v.Slice().At(0).Str())
				assert.Equal(t, "b", v.Slice().At(1).Str())
			},
		},
		{
			name:   "map rename snapshots source before write",
			lookup: map[string]string{"src.obj": "dst.obj"},
			setup: func(attrs pcommon.Map) {
				m := attrs.PutEmptyMap("src.obj")
				m.PutStr("k", "v")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("dst.obj")
				require.True(t, ok)
				require.Equal(t, pcommon.ValueTypeMap, v.Type())
				inner, ok := v.Map().Get("k")
				require.True(t, ok)
				assert.Equal(t, "v", inner.Str())
			},
		},
		{
			name:   "bytes rename snapshots source before write",
			lookup: map[string]string{"src.bytes": "dst.bytes"},
			setup: func(attrs pcommon.Map) {
				attrs.PutEmptyBytes("src.bytes").FromRaw([]byte{0x01, 0x02})
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("dst.bytes")
				require.True(t, ok)
				require.Equal(t, pcommon.ValueTypeBytes, v.Type())
				assert.Equal(t, []byte{0x01, 0x02}, v.Bytes().AsRaw())
			},
		},
		{
			name:            "remove_originals=false keeps source",
			lookup:          map[string]string{"src.model": "dst.model"},
			removeOriginals: false,
			setup: func(attrs pcommon.Map) {
				attrs.PutStr("src.model", "m")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				_, ok := attrs.Get("src.model")
				assert.True(t, ok)
			},
		},
		{
			name:            "overwrite=false skips when target exists",
			lookup:          map[string]string{"src.model": "dst.model"},
			removeOriginals: true,
			overwrite:       false,
			setup: func(attrs pcommon.Map) {
				attrs.PutStr("src.model", "new")
				attrs.PutStr("dst.model", "existing")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, _ := attrs.Get("dst.model")
				assert.Equal(t, "existing", v.Str())
			},
		},
		{
			name:            "overwrite=true replaces when target exists",
			lookup:          map[string]string{"src.model": "dst.model"},
			removeOriginals: true,
			overwrite:       true,
			setup: func(attrs pcommon.Map) {
				attrs.PutStr("src.model", "new")
				attrs.PutStr("dst.model", "existing")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, _ := attrs.Get("dst.model")
				assert.Equal(t, "new", v.Str())
			},
		},
		{
			name:            "no match is a no-op",
			lookup:          map[string]string{"src.model": "dst.model"},
			removeOriginals: true,
			setup: func(attrs pcommon.Map) {
				attrs.PutStr("http.method", "GET")
				attrs.PutInt("http.status_code", 200)
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				assert.Equal(t, 2, attrs.Len())
			},
		},
		{
			name: "multiple renames in one pass",
			lookup: map[string]string{
				"src.a": "dst.a",
				"src.b": "dst.b",
			},
			removeOriginals: true,
			setup: func(attrs pcommon.Map) {
				attrs.PutStr("src.a", "va")
				attrs.PutStr("src.b", "vb")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				va, _ := attrs.Get("dst.a")
				vb, _ := attrs.Get("dst.b")
				assert.Equal(t, "va", va.Str())
				assert.Equal(t, "vb", vb.Str())
			},
		},
		{
			name:           "string target routed through transformValue",
			lookup:         map[string]string{"src.op": "gen_ai.operation.name"},
			transformValue: openinference.Transform,
			setup: func(attrs pcommon.Map) {
				attrs.PutStr("src.op", "LLM")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("gen_ai.operation.name")
				require.True(t, ok)
				assert.Equal(t, "chat", v.Str())
			},
		},
		{
			name:   "nil transformValue passes string through unchanged",
			lookup: map[string]string{"src.op": "gen_ai.operation.name"},
			setup: func(attrs pcommon.Map) {
				attrs.PutStr("src.op", "LLM")
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("gen_ai.operation.name")
				require.True(t, ok)
				assert.Equal(t, "LLM", v.Str())
			},
		},
		{
			name:            "coerce failure does not create target",
			lookup:          map[string]string{"src.tokens": "gen_ai.usage.input_tokens"},
			removeOriginals: true,
			setup: func(attrs pcommon.Map) {
				attrs.PutEmptyBytes("src.tokens").FromRaw([]byte{0x01, 0x02})
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				_, ok := attrs.Get("gen_ai.usage.input_tokens")
				assert.False(t, ok)
				_, ok = attrs.Get("src.tokens")
				assert.True(t, ok)
			},
		},
		{
			name:      "coerce failure preserves existing target under overwrite",
			lookup:    map[string]string{"src.tokens": "gen_ai.usage.input_tokens"},
			overwrite: true,
			setup: func(attrs pcommon.Map) {
				attrs.PutEmptyBytes("src.tokens").FromRaw([]byte{0x01, 0x02})
				attrs.PutInt("gen_ai.usage.input_tokens", 99)
			},
			verify: func(t *testing.T, attrs pcommon.Map) {
				v, ok := attrs.Get("gen_ai.usage.input_tokens")
				require.True(t, ok)
				assert.Equal(t, int64(99), v.Int())
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, span := newSpan()
			tt.setup(span.Attributes())
			sn := newNormalizer(tt.lookup, tt.removeOriginals, tt.overwrite)
			sn.transformValue = tt.transformValue
			sn.normalizeAttributes(span.Attributes())
			tt.verify(t, span.Attributes())
		})
	}
}

func TestNormalizeAttributes_ReportsWrote(t *testing.T) {
	lookup := map[string]string{"src.model": "dst.model"}

	t.Run("returns true on write", func(t *testing.T) {
		_, span := newSpan()
		span.Attributes().PutStr("src.model", "m")
		sn := newNormalizer(lookup, true, false)
		assert.True(t, sn.normalizeAttributes(span.Attributes()))
	})

	t.Run("returns false when no match", func(t *testing.T) {
		_, span := newSpan()
		span.Attributes().PutStr("http.method", "GET")
		sn := newNormalizer(lookup, true, false)
		assert.False(t, sn.normalizeAttributes(span.Attributes()))
	})

	t.Run("returns false when overwrite=false and target exists", func(t *testing.T) {
		_, span := newSpan()
		span.Attributes().PutStr("src.model", "new")
		span.Attributes().PutStr("dst.model", "existing")
		sn := newNormalizer(lookup, true, false)
		assert.False(t, sn.normalizeAttributes(span.Attributes()))
	})
}

func TestNormalizeAttributes_AggregatorRunsBeforeRenames(t *testing.T) {
	_, span := newSpan()
	attrs := span.Attributes()
	attrs.PutStr("llm.input_messages.0.message.role", "user")
	attrs.PutStr("llm.input_messages.0.message.content", "hello")
	attrs.PutStr("llm.model_name", "gpt-4")

	sn := sourceNormalizer{
		lookupTable:     openinference.LookupTable,
		transformValue:  openinference.Transform,
		aggregators:     []attributeAggregator{openinference.MessageAggregator{}},
		removeOriginals: true,
		overwrite:       false,
	}

	wrote := sn.normalizeAttributes(attrs)
	require.True(t, wrote)

	v, ok := attrs.Get("gen_ai.input.messages")
	require.True(t, ok)
	assert.Contains(t, v.AsString(), `"role":"user"`)

	_, ok = attrs.Get("llm.input_messages.0.message.role")
	assert.False(t, ok)

	model, ok := attrs.Get("gen_ai.request.model")
	require.True(t, ok)
	assert.Equal(t, "gpt-4", model.Str())
}

func TestNormalizeAttributes_AggregatorReportsWrote(t *testing.T) {
	t.Run("returns true when aggregator writes", func(t *testing.T) {
		_, span := newSpan()
		attrs := span.Attributes()
		attrs.PutStr("llm.input_messages.0.message.role", "user")
		attrs.PutStr("llm.input_messages.0.message.content", "hi")

		sn := sourceNormalizer{
			aggregators:     []attributeAggregator{openinference.MessageAggregator{}},
			lookupTable:     map[string]string{},
			removeOriginals: true,
		}
		assert.True(t, sn.normalizeAttributes(attrs))
	})

	t.Run("returns false when aggregator has nothing to do", func(t *testing.T) {
		_, span := newSpan()
		span.Attributes().PutStr("http.method", "GET")

		sn := sourceNormalizer{
			aggregators:     []attributeAggregator{openinference.MessageAggregator{}},
			lookupTable:     map[string]string{},
			removeOriginals: true,
		}
		assert.False(t, sn.normalizeAttributes(span.Attributes()))
	})
}

func TestProcessTraces_AppliesToSpans(t *testing.T) {
	p := &genaiNormalizerProcessor{
		sources: []sourceNormalizer{
			newNormalizer(map[string]string{"src.model": "dst.model"}, true, false),
		},
	}

	td, span := newSpan()
	span.Attributes().PutStr("src.model", "m")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	v, ok := span.Attributes().Get("dst.model")
	require.True(t, ok)
	assert.Equal(t, "m", v.Str())
}

func TestProcessTraces_StampsSchemaURLWhenMappingFires(t *testing.T) {
	p := &genaiNormalizerProcessor{
		sources: []sourceNormalizer{
			newNormalizer(map[string]string{"src.model": "dst.model"}, true, false),
		},
	}

	td, span := newSpan()
	span.Attributes().PutStr("src.model", "m")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	ss := td.ResourceSpans().At(0).ScopeSpans().At(0)
	assert.Equal(t, "https://opentelemetry.io/schemas/1.40.0", ss.SchemaUrl())
}

func TestProcessTraces_StampsSchemaURLWhenAggregatorFires(t *testing.T) {
	p := &genaiNormalizerProcessor{
		sources: []sourceNormalizer{{
			lookupTable:     openinference.LookupTable,
			transformValue:  openinference.Transform,
			aggregators:     []attributeAggregator{openinference.MessageAggregator{}},
			removeOriginals: true,
		}},
	}

	td, span := newSpan()
	span.Attributes().PutStr("llm.input_messages.0.message.role", "user")
	span.Attributes().PutStr("llm.input_messages.0.message.content", "hi")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	ss := td.ResourceSpans().At(0).ScopeSpans().At(0)
	assert.Equal(t, "https://opentelemetry.io/schemas/1.40.0", ss.SchemaUrl())
}

func TestProcessTraces_LeavesSchemaURLWhenNoMappingFires(t *testing.T) {
	p := &genaiNormalizerProcessor{
		sources: []sourceNormalizer{
			newNormalizer(map[string]string{"src.model": "dst.model"}, true, false),
		},
	}

	td, span := newSpan()
	span.Attributes().PutStr("http.method", "GET")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	ss := td.ResourceSpans().At(0).ScopeSpans().At(0)
	assert.Empty(t, ss.SchemaUrl(), "schema_url must not be set when no mapping fires")
}

func TestProcessTraces_LeavesExistingSchemaURLWhenOverwriteEnabledButNoMappingFires(t *testing.T) {
	p := &genaiNormalizerProcessor{
		overwriteSchemaURL: true,
		sources: []sourceNormalizer{
			newNormalizer(map[string]string{"src.model": "dst.model"}, true, false),
		},
	}

	td, span := newSpan()
	td.ResourceSpans().At(0).ScopeSpans().At(0).SetSchemaUrl("https://opentelemetry.io/schemas/1.38.0")
	span.Attributes().PutStr("http.method", "GET")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	ss := td.ResourceSpans().At(0).ScopeSpans().At(0)
	assert.Equal(t, "https://opentelemetry.io/schemas/1.38.0", ss.SchemaUrl())
}

func TestProcessTraces_PreservesExistingSchemaURL(t *testing.T) {
	// Existing schema_url must not be overridden. Other attributes on the
	// scope may still follow the original semantic conventions, and
	// normalizing only the GenAI attributes while rewriting the schema_url
	// would misrepresent those.
	p := &genaiNormalizerProcessor{
		sources: []sourceNormalizer{
			newNormalizer(map[string]string{"src.model": "dst.model"}, true, false),
		},
	}

	td, span := newSpan()
	td.ResourceSpans().At(0).ScopeSpans().At(0).SetSchemaUrl("https://opentelemetry.io/schemas/1.38.0")
	span.Attributes().PutStr("src.model", "m")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	ss := td.ResourceSpans().At(0).ScopeSpans().At(0)
	assert.Equal(t, "https://opentelemetry.io/schemas/1.38.0", ss.SchemaUrl())
}

func TestProcessTraces_OverwritesExistingSchemaURLWhenEnabled(t *testing.T) {
	p := newGenaiNormalizerProcessor(&Config{
		OverwriteSchemaURL: true,
		Sources: []Source{{
			Name:            "test",
			RemoveOriginals: true,
			Mappings:        map[string]string{"src.model": "dst.model"},
		}},
	})

	td, span := newSpan()
	td.ResourceSpans().At(0).ScopeSpans().At(0).SetSchemaUrl("https://opentelemetry.io/schemas/1.38.0")
	span.Attributes().PutStr("src.model", "m")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	ss := td.ResourceSpans().At(0).ScopeSpans().At(0)
	assert.Equal(t, "https://opentelemetry.io/schemas/1.40.0", ss.SchemaUrl())
}

func TestProcessTraces_DoesNotModifyResourceSchemaURL(t *testing.T) {
	p := &genaiNormalizerProcessor{
		overwriteSchemaURL: true,
		sources: []sourceNormalizer{
			newNormalizer(map[string]string{"src.model": "dst.model"}, true, false),
		},
	}

	td, span := newSpan()
	td.ResourceSpans().At(0).SetSchemaUrl("https://opentelemetry.io/schemas/1.38.0")
	span.Attributes().PutStr("src.model", "m")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	assert.Equal(
		t,
		"https://opentelemetry.io/schemas/1.38.0",
		td.ResourceSpans().At(0).SchemaUrl(),
		"resource schema_url must not be modified",
	)
}

func TestProcessTraces_IgnoresSpanEvents(t *testing.T) {
	p := &genaiNormalizerProcessor{
		sources: []sourceNormalizer{
			newNormalizer(map[string]string{"src.model": "dst.model"}, true, false),
		},
	}

	td, span := newSpan()
	evt := span.Events().AppendEmpty()
	evt.Attributes().PutStr("src.model", "m")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	evtAttrs := span.Events().At(0).Attributes()
	_, ok := evtAttrs.Get("dst.model")
	assert.False(t, ok, "span event attributes must not be modified")
	v, ok := evtAttrs.Get("src.model")
	require.True(t, ok)
	assert.Equal(t, "m", v.Str())
}

func TestProcessTraces_AppliesSourcesInSliceOrder(t *testing.T) {
	// Two sources targeting the same destination; overwrite=true on both.
	// The second source's write wins, confirming iteration order is honored.
	p := &genaiNormalizerProcessor{
		sources: []sourceNormalizer{
			newNormalizer(map[string]string{"src.a": "dst.model"}, true, true),
			newNormalizer(map[string]string{"src.b": "dst.model"}, true, true),
		},
	}

	td, span := newSpan()
	span.Attributes().PutStr("src.a", "from-a")
	span.Attributes().PutStr("src.b", "from-b")

	_, err := p.processTraces(t.Context(), td)
	require.NoError(t, err)

	v, ok := span.Attributes().Get("dst.model")
	require.True(t, ok)
	assert.Equal(t, "from-b", v.Str())
}

func TestProcessTraces_EmptyTraces(t *testing.T) {
	p := &genaiNormalizerProcessor{sources: []sourceNormalizer{
		newNormalizer(map[string]string{"src.a": "dst.a"}, true, false),
	}}
	_, err := p.processTraces(t.Context(), ptrace.NewTraces())
	require.NoError(t, err)
}

func TestCreateTracesProcessor_RejectsInvalidConfig(t *testing.T) {
	_, err := createTracesProcessor(
		t.Context(),
		processortest.NewNopSettings(metadata.Type),
		&Config{Sources: []Source{{Name: "bogus"}}},
		new(consumertest.TracesSink),
	)
	require.Error(t, err)
}

// TestNormalize_OpenInferenceEndToEnd exercises the real OpenInference
// mapping table end-to-end through createTracesProcessor.
func TestNormalize_OpenInferenceEndToEnd(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{Name: SourceOpenInference, RemoveOriginals: true}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutInt("llm.token_count.prompt", 100)
	span.Attributes().PutInt("llm.token_count.completion", 200)
	span.Attributes().PutStr("llm.model_name", "claude-sonnet-4")
	span.Attributes().PutStr("llm.provider", "anthropic")
	span.Attributes().PutStr("openinference.span.kind", "LLM")
	span.Attributes().PutStr("agent.name", "research-agent")
	span.Attributes().PutStr("session.id", "sess-123")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	for _, exp := range []struct {
		key  string
		want any
	}{
		{"gen_ai.usage.input_tokens", int64(100)},
		{"gen_ai.usage.output_tokens", int64(200)},
		{"gen_ai.request.model", "claude-sonnet-4"},
		{"gen_ai.provider.name", "anthropic"},
		{"gen_ai.operation.name", "chat"},
		{"gen_ai.agent.name", "research-agent"},
		{"gen_ai.conversation.id", "sess-123"},
	} {
		v, ok := out.Get(exp.key)
		require.True(t, ok, "missing %s", exp.key)
		switch want := exp.want.(type) {
		case int64:
			assert.Equal(t, want, v.Int(), exp.key)
		case string:
			assert.Equal(t, want, v.Str(), exp.key)
		}
	}

	// Originals removed.
	for _, k := range []string{
		"llm.token_count.prompt", "llm.token_count.completion", "llm.model_name",
		"llm.provider", "openinference.span.kind", "agent.name", "session.id",
	} {
		_, ok := out.Get(k)
		assert.False(t, ok, "expected %s to be removed", k)
	}
}

// TestNormalize_OpenLLMetry_FinishReasonWrapsToSlice asserts that OpenLLMetry's
// string-valued llm.response.finish_reason is wrapped into a single-element
// string[] at gen_ai.response.finish_reasons, which the OTel GenAI semantic
// conventions define as string[].
func TestNormalize_OpenLLMetry_FinishReasonWrapsToSlice(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{Name: SourceOpenLLMetry, RemoveOriginals: true}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("llm.response.finish_reason", "stop")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.response.finish_reasons")
	require.True(t, ok, "gen_ai.response.finish_reasons must be set")
	require.Equal(t, pcommon.ValueTypeSlice, v.Type(), "must be a slice")
	require.Equal(t, 1, v.Slice().Len())
	assert.Equal(t, "stop", v.Slice().At(0).Str())

	_, ok = out.Get("llm.response.finish_reason")
	assert.False(t, ok, "original must be removed")
}

// TestNormalize_OpenLLMetry_OperationNameFolding asserts that OpenLLMetry's
// traceloop.span.kind value is folded onto the OTel GenAI operation-name enum
// (workflow -> invoke_workflow) end-to-end through ConsumeTraces.
func TestNormalize_OpenLLMetry_OperationNameFolding(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{Name: SourceOpenLLMetry, RemoveOriginals: true}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("traceloop.span.kind", "workflow")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.operation.name")
	require.True(t, ok, "gen_ai.operation.name must be set")
	require.Equal(t, pcommon.ValueTypeStr, v.Type())
	assert.Equal(t, "invoke_workflow", v.Str())

	_, ok = out.Get("traceloop.span.kind")
	assert.False(t, ok, "original must be removed")
}

// TestNormalize_BuiltInKindGates ensures generic steps do not become agent
// invocations or inference calls, even when originals are removed.
func TestNormalize_BuiltInKindGates(t *testing.T) {
	cases := []struct {
		name          string
		source        SourceName
		sourceKey     string
		kind          string
		operationName string
		agentName     bool
	}{
		{"openinference chain", SourceOpenInference, "openinference.span.kind", "CHAIN", "", false},
		{"openinference prompt", SourceOpenInference, "openinference.span.kind", "PROMPT", "", false},
		{"openinference llm", SourceOpenInference, "openinference.span.kind", "LLM", "chat", false},
		{"openinference agent", SourceOpenInference, "openinference.span.kind", "AGENT", "invoke_agent", false},
		{"openllmetry task", SourceOpenLLMetry, "traceloop.span.kind", "task", "", false},
		{"openllmetry tool", SourceOpenLLMetry, "traceloop.span.kind", "tool", "execute_tool", false},
		{"openllmetry workflow", SourceOpenLLMetry, "traceloop.span.kind", "workflow", "invoke_workflow", true},
		{"openllmetry agent", SourceOpenLLMetry, "traceloop.span.kind", "agent", "invoke_agent", true},
		{"openllmetry unknown", SourceOpenLLMetry, "traceloop.span.kind", "custom-step", "", false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			p := newGenaiNormalizerProcessor(&Config{
				Sources: []Source{{Name: tt.source, RemoveOriginals: true}},
			})
			td, span := newSpan()
			span.Attributes().PutStr(tt.sourceKey, tt.kind)
			if tt.source == SourceOpenLLMetry {
				span.Attributes().PutStr("traceloop.entity.name", "step-name")
			}
			out, err := p.processTraces(t.Context(), td)
			require.NoError(t, err)
			attrs := out.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

			gotOperation, ok := attrs.Get("gen_ai.operation.name")
			if tt.operationName == "" {
				assert.False(t, ok, "non-operation must not create gen_ai.operation.name")
				original, exists := attrs.Get(tt.sourceKey)
				require.True(t, exists, "unmapped source kind must be preserved")
				assert.Equal(t, tt.kind, original.Str())
			} else {
				require.True(t, ok)
				assert.Equal(t, tt.operationName, gotOperation.Str())
				_, exists := attrs.Get(tt.sourceKey)
				assert.False(t, exists, "mapped source kind should be removed")
			}

			if tt.source == SourceOpenLLMetry {
				gotAgent, hasAgent := attrs.Get("gen_ai.agent.name")
				assert.Equal(t, tt.agentName, hasAgent)
				if hasAgent {
					assert.Equal(t, "step-name", gotAgent.Str())
					_, exists := attrs.Get("traceloop.entity.name")
					assert.False(t, exists)
				} else {
					original, exists := attrs.Get("traceloop.entity.name")
					require.True(t, exists)
					assert.Equal(t, "step-name", original.Str())
				}
			}
		})
	}
}

// TestNormalize_Custom_RenamesUserDefinedAttribute exercises a custom
// rename for a key that no built-in source covers, end-to-end through
// ConsumeTraces.
func TestNormalize_Custom_RenamesUserDefinedAttribute(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{
			Name:            "my_vendor",
			RemoveOriginals: true,
			Mappings: map[string]string{
				"my_vendor.model": "gen_ai.request.model",
			},
		}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("my_vendor.model", "claude-sonnet-4")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.request.model")
	require.True(t, ok, "gen_ai.request.model must be set")
	assert.Equal(t, "claude-sonnet-4", v.Str())

	_, ok = out.Get("my_vendor.model")
	assert.False(t, ok, "original must be removed")
}

// TestNormalize_Custom_CoercesOntoTypedTarget asserts that a custom
// rename onto a typed gen_ai.* target runs the same Coerce path as
// built-in sources, e.g. string-form numeric -> int64.
func TestNormalize_Custom_CoercesOntoTypedTarget(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{
			Name:            "my_vendor",
			RemoveOriginals: true,
			Mappings: map[string]string{
				"my_vendor.tokens.in": "gen_ai.usage.input_tokens",
			},
		}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("my_vendor.tokens.in", "100")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.usage.input_tokens")
	require.True(t, ok)
	require.Equal(t, pcommon.ValueTypeInt, v.Type())
	assert.Equal(t, int64(100), v.Int())
}

// TestNormalize_Custom_PassesThroughOnNonGenAITarget asserts that a custom
// rename onto a target outside the gen_ai.* namespace bypasses Coerce's
// typed enforcement and passes the source value through verbatim.
func TestNormalize_Custom_PassesThroughOnNonGenAITarget(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{
			Name:            "my_vendor",
			RemoveOriginals: true,
			Mappings: map[string]string{
				"my_vendor.cost": "internal.cost",
			},
		}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutDouble("my_vendor.cost", 0.42)

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("internal.cost")
	require.True(t, ok)
	require.Equal(t, pcommon.ValueTypeDouble, v.Type())
	assert.Equal(t, 0.42, v.Double())
}

// TestNormalize_Custom_ComposesWithBuiltIn asserts that built-in and
// custom sources fire in config order on the same span.
func TestNormalize_Custom_ComposesWithBuiltIn(t *testing.T) {
	cfg := &Config{
		Sources: []Source{
			{Name: SourceOpenInference, RemoveOriginals: true},
			{
				Name:            "my_vendor",
				RemoveOriginals: true,
				Mappings: map[string]string{
					"my_vendor.cost": "internal.cost",
				},
			},
		},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("llm.model_name", "claude-sonnet-4")
	span.Attributes().PutDouble("my_vendor.cost", 0.42)

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	model, ok := out.Get("gen_ai.request.model")
	require.True(t, ok)
	assert.Equal(t, "claude-sonnet-4", model.Str())

	cost, ok := out.Get("internal.cost")
	require.True(t, ok)
	assert.Equal(t, 0.42, cost.Double())

	_, ok = out.Get("llm.model_name")
	assert.False(t, ok)
	_, ok = out.Get("my_vendor.cost")
	assert.False(t, ok)
}

// TestNormalize_Custom_TwoBlocksAppliedInOrder asserts that two custom
// source blocks targeting the same destination apply in config order;
// the second block with overwrite=true wins.
func TestNormalize_Custom_TwoBlocksAppliedInOrder(t *testing.T) {
	cfg := &Config{
		Sources: []Source{
			{
				Name:            "vendor_a",
				RemoveOriginals: true,
				Mappings:        map[string]string{"vendor_a.model": "gen_ai.request.model"},
			},
			{
				Name:            "vendor_b",
				RemoveOriginals: true,
				Overwrite:       true,
				Mappings:        map[string]string{"vendor_b.model": "gen_ai.request.model"},
			},
		},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("vendor_a.model", "from-a")
	span.Attributes().PutStr("vendor_b.model", "from-b")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.request.model")
	require.True(t, ok)
	assert.Equal(t, "from-b", v.Str())
}

// TestNormalize_Custom_OverwriteFalseSkipsExistingTarget asserts that the
// shared overwrite=false semantics apply to custom sources too.
func TestNormalize_Custom_OverwriteFalseSkipsExistingTarget(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{
			Name:            "my_vendor",
			RemoveOriginals: true,
			Mappings:        map[string]string{"my_vendor.model": "gen_ai.request.model"},
		}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("my_vendor.model", "new")
	span.Attributes().PutStr("gen_ai.request.model", "existing")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.request.model")
	require.True(t, ok)
	assert.Equal(t, "existing", v.Str())
}

// TestNormalize_Custom_ValueMappingFoldsEnum asserts that a custom
// rename plus a value_mappings rule keyed on the post-rename target
// folds the source value onto the configured enum value.
func TestNormalize_Custom_ValueMappingFoldsEnum(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{
			Name:            "my_vendor",
			RemoveOriginals: true,
			Mappings:        map[string]string{"my_vendor.op": "gen_ai.operation.name"},
			ValueMappings: map[string]map[string]string{
				"gen_ai.operation.name": {"chat_completion": "chat"},
			},
		}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("my_vendor.op", "chat_completion")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.operation.name")
	require.True(t, ok)
	assert.Equal(t, "chat", v.Str())

	_, ok = out.Get("my_vendor.op")
	assert.False(t, ok)
}

// TestNormalize_Custom_ValueMappingMissPassesThrough asserts that a
// source value not covered by value_mappings is renamed but copied
// verbatim.
func TestNormalize_Custom_ValueMappingMissPassesThrough(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{
			Name:            "my_vendor",
			RemoveOriginals: true,
			Mappings:        map[string]string{"my_vendor.op": "gen_ai.operation.name"},
			ValueMappings: map[string]map[string]string{
				"gen_ai.operation.name": {"chat_completion": "chat"},
			},
		}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	span.Attributes().PutStr("my_vendor.op", "something_else")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.operation.name")
	require.True(t, ok)
	assert.Equal(t, "something_else", v.Str())
}

// TestNormalize_OpenLLMetry_StructuredMessagesPassThrough asserts that a
// structured (slice-of-maps) source value renamed to gen_ai.input.messages
// passes through verbatim. The OTel GenAI semconv defines this target as
// "any"; the processor does not invent shape on the user's behalf.
func TestNormalize_OpenLLMetry_StructuredMessagesPassThrough(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{Name: SourceOpenLLMetry, RemoveOriginals: true}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	s := span.Attributes().PutEmptySlice("traceloop.entity.input")
	m := s.AppendEmpty().SetEmptyMap()
	m.PutStr("role", "user")
	m.PutStr("content", "hi")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	v, ok := out.Get("gen_ai.input.messages")
	require.True(t, ok, "gen_ai.input.messages must be set")
	require.Equal(t, pcommon.ValueTypeSlice, v.Type(), "structured input must pass through as slice")
	require.Equal(t, 1, v.Slice().Len())
	mv := v.Slice().At(0).Map()
	role, _ := mv.Get("role")
	content, _ := mv.Get("content")
	assert.Equal(t, "user", role.Str())
	assert.Equal(t, "hi", content.Str())
}

// TestNormalize_SpringAI_ChatSpan feeds a chat span shaped like Spring AI's
// Micrometer bridge output, where every value is a string.
func TestNormalize_SpringAI_ChatSpan(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{Name: SourceSpringAI}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	attrs := span.Attributes()
	attrs.PutStr("gen_ai.operation.name", "chat")
	attrs.PutStr("gen_ai.system", "anthropic")
	attrs.PutStr("gen_ai.request.model", "claude-sonnet-4-5")
	attrs.PutStr("gen_ai.request.max_tokens", "4096")
	attrs.PutStr("gen_ai.request.temperature", "0.7")
	attrs.PutStr("gen_ai.response.finish_reasons", `["tool_use"]`)
	attrs.PutStr("gen_ai.usage.input_tokens", "758")
	attrs.PutStr("gen_ai.usage.output_tokens", "43")
	attrs.PutStr("gen_ai.usage.cache_read.input_tokens", "200")
	attrs.PutStr("gen_ai.usage.cache_creation.input_tokens", "0")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	assert.Equal(t, map[string]any{
		"gen_ai.operation.name":                    "chat",
		"gen_ai.system":                            "anthropic",
		"gen_ai.provider.name":                     "anthropic",
		"gen_ai.request.model":                     "claude-sonnet-4-5",
		"gen_ai.request.max_tokens":                int64(4096),
		"gen_ai.request.temperature":               0.7,
		"gen_ai.response.finish_reasons":           []any{"tool_use"},
		"gen_ai.usage.input_tokens":                int64(958),
		"gen_ai.usage.output_tokens":               int64(43),
		"gen_ai.usage.cache_read.input_tokens":     int64(200),
		"gen_ai.usage.cache_creation.input_tokens": int64(0),
	}, out.AsRaw())
}

// TestNormalize_SpringAI_ToolSpan asserts that spring.ai.tool.* keys land on
// their gen_ai.tool.* targets and that Spring AI's own gen_ai.system value
// does not become a provider name.
func TestNormalize_SpringAI_ToolSpan(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{Name: SourceSpringAI, RemoveOriginals: true}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	attrs := span.Attributes()
	attrs.PutStr("gen_ai.operation.name", "execute_tool")
	attrs.PutStr("gen_ai.system", "spring_ai")
	attrs.PutStr("spring.ai.kind", "tool_call")
	attrs.PutStr("spring.ai.tool.type", "function")
	attrs.PutStr("spring.ai.tool.definition.name", "get_weather")
	attrs.PutStr("spring.ai.tool.definition.description", "Current weather for a city.")
	attrs.PutStr("spring.ai.tool.call.id", "call_1")
	attrs.PutStr("spring.ai.tool.call.arguments", `{"city":"Berlin"}`)
	attrs.PutStr("spring.ai.tool.call.result", `{"celsius":12}`)

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	assert.Equal(t, map[string]any{
		"gen_ai.operation.name":      "execute_tool",
		"gen_ai.system":              "spring_ai",
		"spring.ai.kind":             "tool_call",
		"gen_ai.tool.type":           "function",
		"gen_ai.tool.name":           "get_weather",
		"gen_ai.tool.description":    "Current weather for a city.",
		"gen_ai.tool.call.id":        "call_1",
		"gen_ai.tool.call.arguments": `{"city":"Berlin"}`,
		"gen_ai.tool.call.result":    `{"celsius":12}`,
	}, out.AsRaw())
}

// TestNormalize_SpringAI_EmbeddingSpan asserts that Spring AI's embedding
// dimensions land on the semconv key as an int.
func TestNormalize_SpringAI_EmbeddingSpan(t *testing.T) {
	cfg := &Config{
		Sources: []Source{{Name: SourceSpringAI, RemoveOriginals: true}},
	}
	sink := new(consumertest.TracesSink)
	p, err := createTracesProcessor(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	td, span := newSpan()
	attrs := span.Attributes()
	attrs.PutStr("gen_ai.operation.name", "embedding")
	attrs.PutStr("gen_ai.request.embedding.dimensions", "1536")

	require.NoError(t, p.ConsumeTraces(t.Context(), td))
	out := sink.AllTraces()[0].ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()

	assert.Equal(t, map[string]any{
		"gen_ai.operation.name":             "embeddings",
		"gen_ai.embeddings.dimension.count": int64(1536),
	}, out.AsRaw())
}
