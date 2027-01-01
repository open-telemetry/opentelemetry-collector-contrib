// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package parser

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/libhoneyreceiver/internal/libhoneyevent"
)

func TestGetDatasetFromRequest(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		want        string
		wantErr     bool
		errContains string
	}{
		{
			name:        "empty path",
			path:        "",
			want:        "",
			wantErr:     true,
			errContains: "missing dataset name",
		},
		{
			name: "simple path",
			path: "mydataset",
			want: "mydataset",
		},
		{
			name: "encoded path",
			path: "my%20dataset",
			want: "my dataset",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetDatasetFromRequest(tt.path)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestToPdata(t *testing.T) {
	logger := zap.NewNop()
	now := time.Now()

	// Create test trace and span IDs
	traceID := make([]byte, 16)
	spanID := make([]byte, 8)
	_, err := hex.Decode(traceID, []byte("1234567890abcdef1234567890abcdef"))
	require.NoError(t, err)
	_, err = hex.Decode(spanID, []byte("1234567890abcdef"))
	require.NoError(t, err)

	testCfg := libhoneyevent.FieldMapConfig{
		Attributes: libhoneyevent.AttributesConfig{
			Name:           "name",
			TraceID:        "trace.trace_id",
			SpanID:         "trace.span_id",
			ParentID:       "trace.parent_id",
			Error:          "error",
			SpanKind:       "kind",
			DurationFields: []string{"duration_ms"},
		},
		Resources: libhoneyevent.ResourcesConfig{
			ServiceName: "service.name",
		},
		Scopes: libhoneyevent.ScopesConfig{
			LibraryName:    "library.name",
			LibraryVersion: "library.version",
		},
	}

	tests := []struct {
		name      string
		dataset   string
		events    []libhoneyevent.LibhoneyEvent
		cfg       libhoneyevent.FieldMapConfig
		wantLogs  int
		wantSpans int
	}{
		{
			name:      "empty events",
			dataset:   "test-dataset",
			events:    []libhoneyevent.LibhoneyEvent{},
			cfg:       testCfg,
			wantLogs:  0,
			wantSpans: 0,
		},
		{
			name:    "single span",
			dataset: "test-dataset",
			events: []libhoneyevent.LibhoneyEvent{
				{
					Data: map[string]any{
						"meta.signal_type": "trace",
						"trace.trace_id":   hex.EncodeToString(traceID),
						"trace.span_id":    hex.EncodeToString(spanID),
						"name":             "test-span",
						"duration_ms":      100.1,
						"error":            true,
						"status_message":   "error message",
						"kind":             "server",
					},
					MsgPackTimestamp: &now,
					Samplerate:       1,
				},
			},
			cfg:       testCfg,
			wantLogs:  0,
			wantSpans: 1,
		},
		{
			name:    "single log",
			dataset: "test-dataset",
			events: []libhoneyevent.LibhoneyEvent{
				{
					Data: map[string]any{
						"meta.signal_type": "log",
						"message":          "test log message",
					},
					MsgPackTimestamp: &now,
				},
			},
			cfg:       testCfg,
			wantLogs:  1,
			wantSpans: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs, traces, _, _ := ToPdata(tt.dataset, tt.events, tt.cfg, *logger)
			assert.Equal(t, tt.wantSpans, traces.SpanCount())
			assert.Equal(t, tt.wantLogs, logs.LogRecordCount())
		})
	}
}

// A span ID that is not 8 bytes of hex is converted to a span ID, so the trace.parent_id of a child span, span event
// or span link that holds the same value must be converted the same way to point to that span.
func TestToPdataParentIDMatchesSpanID(t *testing.T) {
	logger := zap.NewNop()
	now := time.Now()
	cfg := libhoneyevent.FieldMapConfig{
		Attributes: libhoneyevent.AttributesConfig{
			Name:           "name",
			TraceID:        "trace.trace_id",
			SpanID:         "trace.span_id",
			ParentID:       "trace.parent_id",
			Error:          "error",
			SpanKind:       "kind",
			DurationFields: []string{"duration_ms"},
		},
		Resources: libhoneyevent.ResourcesConfig{ServiceName: "service.name"},
		Scopes:    libhoneyevent.ScopesConfig{LibraryName: "library.name", LibraryVersion: "library.version"},
	}
	const traceID = "854b46f148a643a2ed4075f240556292"

	for name, parentSpanID := range map[string]string{
		"8 bytes of hex":          "b8d1d0affba3d6c2",
		"UUID":                    "5e1c4a1f-3d2b-4c8a-9e7f-0a1b2c3d4e5f",
		"12 bytes of hex":         "0123456789abcdef01234567",
		"20 bytes of hex":         "0123456789abcdef0123456789abcdef01234567",
		"not hex, with a dash":    "parent-span",
		"not hex, without a dash": "parentspan",
	} {
		t.Run(name, func(t *testing.T) {
			event := func(data map[string]any) libhoneyevent.LibhoneyEvent {
				data["service.name"] = "svc"
				data["trace.trace_id"] = traceID
				return libhoneyevent.LibhoneyEvent{Data: data, MsgPackTimestamp: &now, Samplerate: 1}
			}
			events := []libhoneyevent.LibhoneyEvent{
				event(map[string]any{"meta.signal_type": "trace", "name": "parent", "trace.span_id": parentSpanID}),
				event(map[string]any{"meta.signal_type": "trace", "name": "child", "trace.span_id": "cccccccccccccccc", "trace.parent_id": parentSpanID}),
				event(map[string]any{"meta.signal_type": "trace", "meta.annotation_type": "span_event", "name": "event", "trace.parent_id": parentSpanID}),
				event(map[string]any{
					"meta.signal_type": "trace", "meta.annotation_type": "link", "trace.parent_id": parentSpanID,
					"trace.link.trace_id": traceID, "trace.link.span_id": "dddddddddddddddd",
				}),
			}

			_, traces, _, _ := ToPdata("dataset", events, cfg, *logger)

			spans := map[string]ptrace.Span{}
			for _, rs := range traces.ResourceSpans().All() {
				for _, ss := range rs.ScopeSpans().All() {
					for _, sp := range ss.Spans().All() {
						spans[sp.Name()] = sp
					}
				}
			}
			require.Contains(t, spans, "parent")
			require.Contains(t, spans, "child")
			parent, child := spans["parent"], spans["child"]
			assert.Equal(t, parent.SpanID(), child.ParentSpanID(), "the child points to its parent")
			assert.Equal(t, 1, parent.Events().Len(), "the span event is attached to its span")
			assert.Equal(t, 1, parent.Links().Len(), "the span link is attached to its span")
		})
	}
}

// Helper function to verify attributes
func verifyAttributes(t *testing.T, expected, actual pcommon.Map) {
	for k, v := range expected.All() {
		got, ok := actual.Get(k)
		assert.True(t, ok, "missing attribute %s", k)
		assert.Equal(t, v.Type(), got.Type(), "wrong type for attribute %s", k)
		assert.Equal(t, v, got, "wrong value for attribute %s", k)
	}
}

func TestAddSpanEventsToSpan(t *testing.T) {
	logger := zap.NewNop()
	now := time.Now()
	s := ptrace.NewSpan()
	s.SetName("test-span")
	s.SetSpanID([8]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})
	s.SetTraceID([16]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef, 0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})
	s.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
	s.SetEndTimestamp(pcommon.NewTimestampFromTime(now.Add(100 * time.Millisecond)))
	s.Status().SetCode(ptrace.StatusCodeError)
	s.Status().SetMessage("error message")
	s.SetKind(ptrace.SpanKindServer)
	s.Attributes().PutStr("string_attr", "value")
	s.Attributes().PutInt("int_attr", 42)
	s.Attributes().PutBool("bool_attr", true)

	events := []libhoneyevent.LibhoneyEvent{
		{
			Data: map[string]any{
				"name":   "event1",
				"string": "value",
				"int":    42,
				"float":  3.14,
				"bool":   true,
			},
			MsgPackTimestamp: &now,
		},
	}

	addSpanEventsToSpan(s, events, []string{}, logger)

	assert.Equal(t, 1, s.Events().Len())
	event := s.Events().At(0)
	assert.Equal(t, "event1", event.Name())
	assert.Equal(t, pcommon.Timestamp(now.UnixNano()), event.Timestamp())

	attrs := event.Attributes()
	verifyAttributes(t, attrs, event.Attributes())
}

func TestAddSpanEventsToSpan_IntegerTypeHandling(t *testing.T) {
	logger := zap.NewNop()
	now := time.Now()

	tests := []struct {
		name      string
		events    []libhoneyevent.LibhoneyEvent
		checkFunc func(t *testing.T, s ptrace.Span)
	}{
		{
			name: "int64 attribute in span event",
			events: []libhoneyevent.LibhoneyEvent{
				{
					Data: map[string]any{
						"name":     "event1",
						"int_attr": int64(42),
					},
					MsgPackTimestamp: &now,
				},
			},
			checkFunc: func(t *testing.T, s ptrace.Span) {
				assert.Equal(t, 1, s.Events().Len())
				event := s.Events().At(0)
				val, ok := event.Attributes().Get("int_attr")
				assert.True(t, ok, "int_attr should exist")
				assert.Equal(t, int64(42), val.Int())
			},
		},
		{
			name: "uint64 attribute in span event",
			events: []libhoneyevent.LibhoneyEvent{
				{
					Data: map[string]any{
						"name":      "event1",
						"uint_attr": uint64(42),
					},
					MsgPackTimestamp: &now,
				},
			},
			checkFunc: func(t *testing.T, s ptrace.Span) {
				assert.Equal(t, 1, s.Events().Len())
				event := s.Events().At(0)
				val, ok := event.Attributes().Get("uint_attr")
				assert.True(t, ok, "uint_attr should exist")
				assert.Equal(t, int64(42), val.Int())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := ptrace.NewSpan()
			s.SetName("test-span")
			s.SetSpanID([8]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})
			s.SetTraceID([16]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef, 0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})

			addSpanEventsToSpan(s, tt.events, []string{}, logger)
			tt.checkFunc(t, s)
		})
	}
}

func TestAddSpanLinksToSpan(t *testing.T) {
	logger := zap.NewNop()

	now := time.Now()
	s := ptrace.NewSpan()
	s.SetName("test-span")
	s.SetSpanID([8]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})
	s.SetTraceID([16]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef, 0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})
	s.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
	s.SetEndTimestamp(pcommon.NewTimestampFromTime(now.Add(100 * time.Millisecond)))
	s.Status().SetCode(ptrace.StatusCodeError)
	s.Status().SetMessage("error message")
	s.SetKind(ptrace.SpanKindServer)
	s.Attributes().PutStr("string_attr", "value")
	s.Attributes().PutInt("int_attr", 42)
	s.Attributes().PutBool("bool_attr", true)

	// Create test trace and span IDs for the link
	linkTraceIDHex := make([]byte, 16)
	linkSpanIDHex := make([]byte, 8)
	_, err := hex.Decode(linkTraceIDHex, []byte("abcdef1234567890abcdef1234567890"))
	require.NoError(t, err)
	_, err = hex.Decode(linkSpanIDHex, []byte("abcdef1234567890"))
	require.NoError(t, err)
	linkTraceID := pcommon.TraceID(linkTraceIDHex)
	linkSpanID := pcommon.SpanID(linkSpanIDHex)

	links := []libhoneyevent.LibhoneyEvent{
		{
			Data: map[string]any{
				"trace.link.trace_id": hex.EncodeToString(linkTraceIDHex),
				"trace.link.span_id":  hex.EncodeToString(linkSpanIDHex),
				"trace.trace_id":      "1234567890abcdef1234567890abcdef",
				"trace.span_id":       "1234567890abcdef",
				"attribute1":          "stringval",
				"attribute2":          4,
			},
		},
	}

	addSpanLinksToSpan(s, links, []string{}, logger)

	assert.Equal(t, 1, s.Links().Len())
	link := s.Links().At(0)

	// Verify trace and span IDs
	assert.Equal(t, linkTraceID, link.TraceID())
	assert.Equal(t, linkSpanID, link.SpanID())

	// Verify attributes
	attrs := link.Attributes()
	verifyAttributes(t, attrs, link.Attributes())
}

func TestAddSpanLinksToSpan_IntegerTypeHandling(t *testing.T) {
	logger := zap.NewNop()

	// Create test trace and span IDs for the link
	linkTraceIDHex := make([]byte, 16)
	linkSpanIDHex := make([]byte, 8)
	_, err := hex.Decode(linkTraceIDHex, []byte("abcdef1234567890abcdef1234567890"))
	require.NoError(t, err)
	_, err = hex.Decode(linkSpanIDHex, []byte("abcdef1234567890"))
	require.NoError(t, err)

	tests := []struct {
		name      string
		links     []libhoneyevent.LibhoneyEvent
		checkFunc func(t *testing.T, s ptrace.Span)
	}{
		{
			name: "int64 attribute in span link",
			links: []libhoneyevent.LibhoneyEvent{
				{
					Data: map[string]any{
						"trace.link.trace_id": hex.EncodeToString(linkTraceIDHex),
						"trace.link.span_id":  hex.EncodeToString(linkSpanIDHex),
						"int_attr":            int64(42),
					},
				},
			},
			checkFunc: func(t *testing.T, s ptrace.Span) {
				assert.Equal(t, 1, s.Links().Len())
				link := s.Links().At(0)
				val, ok := link.Attributes().Get("int_attr")
				assert.True(t, ok, "int_attr should exist")
				assert.Equal(t, int64(42), val.Int())
			},
		},
		{
			name: "uint64 attribute in span link",
			links: []libhoneyevent.LibhoneyEvent{
				{
					Data: map[string]any{
						"trace.link.trace_id": hex.EncodeToString(linkTraceIDHex),
						"trace.link.span_id":  hex.EncodeToString(linkSpanIDHex),
						"uint_attr":           uint64(42),
					},
				},
			},
			checkFunc: func(t *testing.T, s ptrace.Span) {
				assert.Equal(t, 1, s.Links().Len())
				link := s.Links().At(0)
				val, ok := link.Attributes().Get("uint_attr")
				assert.True(t, ok, "uint_attr should exist")
				assert.Equal(t, int64(42), val.Int())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := ptrace.NewSpan()
			s.SetName("test-span")
			s.SetSpanID([8]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})
			s.SetTraceID([16]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef, 0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})

			addSpanLinksToSpan(s, tt.links, []string{}, logger)
			tt.checkFunc(t, s)
		})
	}
}

func TestAddSpanEventsAndLinks_UnexpectedFieldTypes(t *testing.T) {
	logger := zap.NewNop()
	now := time.Now()

	s := ptrace.NewSpan()
	s.SetName("test-span")
	s.SetSpanID([8]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})
	s.SetTraceID([16]byte{0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef, 0x12, 0x34, 0x56, 0x78, 0x90, 0xab, 0xcd, 0xef})

	events := []libhoneyevent.LibhoneyEvent{
		{
			// span event without a name
			Data:             map[string]any{"attr": "value"},
			MsgPackTimestamp: &now,
		},
		{
			// span event with a non-string name
			Data:             map[string]any{"name": int64(7)},
			MsgPackTimestamp: &now,
		},
	}
	links := []libhoneyevent.LibhoneyEvent{
		{
			Data: map[string]any{
				"trace.link.trace_id": int64(1),
				"trace.link.span_id":  int64(2),
			},
		},
	}

	require.NotPanics(t, func() {
		addSpanEventsToSpan(s, events, []string{}, logger)
		addSpanLinksToSpan(s, links, []string{}, logger)
	})

	require.Equal(t, 2, s.Events().Len())
	assert.Empty(t, s.Events().At(0).Name())
	assert.Empty(t, s.Events().At(1).Name())
}
