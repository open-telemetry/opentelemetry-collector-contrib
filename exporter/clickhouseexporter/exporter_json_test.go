// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouseexporter

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
)

func putNonFiniteAttrs(attrs pcommon.Map) {
	attrs.PutDouble("nan_val", math.NaN())
	attrs.PutDouble("pos_inf", math.Inf(1))
	attrs.PutDouble("neg_inf", math.Inf(-1))
	attrs.PutDouble("normal", 1.5)

	nested := attrs.PutEmptyMap("nested")
	nested.PutDouble("inner_nan", math.NaN())

	slice := attrs.PutEmptySlice("slice")
	slice.AppendEmpty().SetDouble(math.Inf(1))
	slice.AppendEmpty().SetDouble(math.Inf(-1))
	slice.AppendEmpty().SetDouble(2.25)
}

func assertNonFiniteJSON(t *testing.T, raw any) {
	t.Helper()
	b, ok := raw.([]byte)
	if !ok {
		s, sok := raw.(string)
		require.True(t, sok, "expected []byte or string, got %T", raw)
		b = []byte(s)
	}
	s := string(b)
	require.Contains(t, s, `"nan_val":"NaN"`)
	require.Contains(t, s, `"pos_inf":"Infinity"`)
	require.Contains(t, s, `"neg_inf":"-Infinity"`)
	require.Contains(t, s, `"normal":1.5`)
	require.Contains(t, s, `"inner_nan":"NaN"`)
	require.Contains(t, s, `["Infinity","-Infinity",2.25]`)
}

func TestLogsJSONExporter_NonFiniteFloats(t *testing.T) {
	batch := &recordingBatch{}
	exporter := newLogsJSONExporter(zap.NewNop(), withDefaultConfig())
	exporter.db = recordingConn{batch: batch}
	require.NoError(t, exporter.renderInsertLogsJSONSQL())

	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	putNonFiniteAttrs(rl.Resource().Attributes())
	sl := rl.ScopeLogs().AppendEmpty()
	putNonFiniteAttrs(sl.Scope().Attributes())

	lr1 := sl.LogRecords().AppendEmpty()
	putNonFiniteAttrs(lr1.Attributes())
	lr2 := sl.LogRecords().AppendEmpty()
	lr2.Attributes().PutStr("ok", "yes")

	require.NoError(t, exporter.pushLogsData(t.Context(), logs))
	require.Len(t, batch.rows, 2)
	// Row 0: ResourceAttributes(9), ScopeAttributes(13), LogAttributes(14)
	assertNonFiniteJSON(t, batch.rows[0][9])
	assertNonFiniteJSON(t, batch.rows[0][13])
	assertNonFiniteJSON(t, batch.rows[0][14])
}

func TestTracesJSONExporter_NonFiniteFloats(t *testing.T) {
	batch := &recordingBatch{}
	exporter := newTracesJSONExporter(zap.NewNop(), withDefaultConfig())
	exporter.db = recordingConn{batch: batch}
	exporter.renderInsertTracesJSONSQL()

	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	putNonFiniteAttrs(rs.Resource().Attributes())
	ss := rs.ScopeSpans().AppendEmpty()

	span := ss.Spans().AppendEmpty()
	span.SetName("test-span")
	putNonFiniteAttrs(span.Attributes())

	ev := span.Events().AppendEmpty()
	ev.SetName("test-event")
	putNonFiniteAttrs(ev.Attributes())

	lnk := span.Links().AppendEmpty()
	putNonFiniteAttrs(lnk.Attributes())

	require.NoError(t, exporter.pushTraceData(t.Context(), traces))
	require.Len(t, batch.rows, 1)
	// Row 0: ResourceAttributes(8), SpanAttributes(11), Events.Attributes(17), Links.Attributes(21)
	assertNonFiniteJSON(t, batch.rows[0][8])
	assertNonFiniteJSON(t, batch.rows[0][11])
	eventAttrs, ok := batch.rows[0][17].([]string)
	require.True(t, ok)
	require.Len(t, eventAttrs, 1)
	assertNonFiniteJSON(t, eventAttrs[0])
	linkAttrs, ok := batch.rows[0][21].([]string)
	require.True(t, ok)
	require.Len(t, linkAttrs, 1)
	assertNonFiniteJSON(t, linkAttrs[0])
}
