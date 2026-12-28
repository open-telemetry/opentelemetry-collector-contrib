// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package datasetexporter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
)

// pcommon.Map.AsRaw() returns []byte for bytes values. It must be stored as a
// leaf wherever it is nested, and never be treated as a []any.
func TestUpdateWithPrefixedValuesBytes(t *testing.T) {
	m := pcommon.NewMap()
	require.NoError(t, m.FromRaw(map[string]any{
		"top":    []byte("a"),
		"empty":  []byte{},
		"nilraw": []byte(nil),
		"map":    map[string]any{"in_map": []byte("b"), "deeper": map[string]any{"b": []byte("c")}},
		"slice":  []any{[]byte("d"), []any{[]byte("e")}, map[string]any{"s": []byte("f")}},
	}))

	target := map[string]any{}
	assert.NotPanics(t, func() {
		updateWithPrefixedValues(target, "", ".", "_", m.AsRaw(), 0)
	})

	assert.Equal(t, []byte("a"), target["top"])
	assert.Contains(t, target, "empty")
	assert.Empty(t, target["empty"])
	assert.Contains(t, target, "nilraw")
	assert.Equal(t, []byte("b"), target["map.in_map"])
	assert.Equal(t, []byte("c"), target["map.deeper.b"])
	assert.Equal(t, []byte("d"), target["slice.0"])
	assert.Equal(t, []byte("e"), target["slice.1.0"])
	assert.Equal(t, []byte("f"), target["slice.2.s"])
	assert.Len(t, target, 8)
}

func TestUpdateWithPrefixedValuesBytesCollision(t *testing.T) {
	target := map[string]any{"k": "existing"}
	updateWithPrefixedValues(target, "k", ".", "_", []byte("x"), 0)
	assert.Equal(t, "existing", target["k"])
	assert.Equal(t, []byte("x"), target["k_"])
}

func TestBuildBodyMapWithBytes(t *testing.T) {
	body := pcommon.NewValueMap()
	require.NoError(t, body.FromRaw(map[string]any{
		"raw":    []byte("a"),
		"nested": map[string]any{"raw": []byte("b")},
		"list":   []any{[]byte("c")},
	}))
	settings := newDefaultLogsSettings()
	settings.DecomposeComplexMessageField = true

	attrs := map[string]any{}
	assert.NotPanics(t, func() { _ = buildBody(settings, attrs, body) })
	prefix := settings.DecomposedComplexMessagePrefix
	assert.Equal(t, []byte("a"), attrs[prefix+"raw"])
	assert.Equal(t, []byte("b"), attrs[prefix+"nested"+settings.ExportSeparator+"raw"])
	assert.Equal(t, []byte("c"), attrs[prefix+"list"+settings.ExportSeparator+"0"])
}

func TestBuildEventFromLogWithBytesAttributes(t *testing.T) {
	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutEmptyBytes("res").FromRaw([]byte("r"))
	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().Attributes().PutEmptyBytes("scope").FromRaw([]byte("s"))
	lr := sl.LogRecords().AppendEmpty()
	lr.Attributes().PutEmptyBytes("log").FromRaw([]byte("l"))
	lr.Attributes().PutEmptySlice("list").AppendEmpty().SetEmptyBytes().FromRaw([]byte("n"))
	lr.Attributes().PutEmptyMap("map").PutEmptyBytes("in").FromRaw([]byte("m"))

	settings := newDefaultLogsSettings()
	settings.ExportResourceInfo = true
	settings.ExportScopeInfo = true
	var attrs map[string]any
	require.NotPanics(t, func() {
		attrs = buildEventFromLog(lr, rl.Resource(), sl.Scope(), "host", settings).Event.Attrs
	})
	assert.Equal(t, []byte("r"), attrs[settings.ExportResourcePrefix+"res"])
	assert.Equal(t, []byte("s"), attrs[settings.ExportScopePrefix+"scope"])
	assert.Equal(t, []byte("l"), attrs["log"])
	assert.Equal(t, []byte("n"), attrs["list"+settings.ExportSeparator+"0"])
	assert.Equal(t, []byte("m"), attrs["map"+settings.ExportSeparator+"in"])
}
