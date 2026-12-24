// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sumconnector

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
)

func TestIncrementOncePerRecord(t *testing.T) {
	for _, dimensions := range []int{0, 1, 2, 5} {
		t.Run(fmt.Sprintf("dimensions_%d", dimensions), func(t *testing.T) {
			summer := newSummer[struct{}](nil)
			attrs := pcommon.NewMap()
			for i := range dimensions {
				attrs.PutStr(fmt.Sprintf("dim%d", i), "value")
			}
			require.NoError(t, summer.increment("sum", 10, attrs))
			require.NoError(t, summer.increment("sum", -3.5, attrs))
			require.Len(t, summer.sums["sum"], 1)
			for _, group := range summer.sums["sum"] {
				require.Equal(t, 6.5, group.sum)
				require.Equal(t, dimensions, group.attrs.Len())
			}
		})
	}
}

func TestIncrementKeepsGroupsSeparate(t *testing.T) {
	summer := newSummer[struct{}](nil)
	a := pcommon.NewMap()
	a.PutStr("first", "a")
	a.PutStr("second", "x")
	b := pcommon.NewMap()
	b.PutStr("first", "b")
	b.PutStr("second", "x")
	require.NoError(t, summer.increment("sum", 2, a))
	require.NoError(t, summer.increment("sum", 3, b))
	require.Len(t, summer.sums["sum"], 2)
	values := make(map[string]float64)
	for _, group := range summer.sums["sum"] {
		value, ok := group.attrs.Get("first")
		require.True(t, ok)
		values[value.Str()] = group.sum
	}
	require.Equal(t, map[string]float64{"a": 2, "b": 3}, values)
}

func TestUpdateRejectsMissingDimensionsAndUsesDefaults(t *testing.T) {
	summer := newSummer(map[string]metricDef[struct{}]{
		"sum": {sourceAttr: "amount", attrs: []AttributeConfig{{Key: "first"}, {Key: "second", DefaultValue: "default"}}},
	})
	valid := pcommon.NewMap()
	valid.PutInt("amount", 10)
	valid.PutStr("first", "a")
	require.NoError(t, summer.update(t.Context(), valid, struct{}{}))
	rejected := pcommon.NewMap()
	rejected.PutDouble("amount", 100)
	rejected.PutStr("second", "default")
	require.NoError(t, summer.update(t.Context(), rejected, struct{}{}))
	more := pcommon.NewMap()
	more.PutDouble("amount", -2.5)
	more.PutStr("first", "a")
	more.PutStr("second", "default")
	require.NoError(t, summer.update(t.Context(), more, struct{}{}))
	require.Len(t, summer.sums["sum"], 1)
	for _, group := range summer.sums["sum"] {
		require.Equal(t, 7.5, group.sum)
	}
}
