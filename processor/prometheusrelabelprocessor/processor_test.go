// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusrelabelprocessor

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func testMetric() (pmetric.Metrics, pmetric.Metric) {
	input := pmetric.NewMetrics()
	rm := input.ResourceMetrics().AppendEmpty()
	rm.SetSchemaUrl("resource-schema")
	rm.Resource().Attributes().PutStr("service.name", "example")
	sm := rm.ScopeMetrics().AppendEmpty()
	sm.SetSchemaUrl("scope-schema")
	sm.Scope().SetName("instrumentation")
	m := sm.Metrics().AppendEmpty()
	m.SetName("source.metric")
	m.SetDescription("metric description")
	return input, m
}

func TestScalarPrecisionAndMetadata(t *testing.T) {
	input, m := testMetric()
	m.SetUnit("By")
	m.Metadata().PutStr("metadata", "kept")
	p := m.SetEmptyGauge().DataPoints().AppendEmpty()
	p.SetIntValue(1<<53 + 1)
	p.SetTimestamp(7)
	p.SetStartTimestamp(2)
	p.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
	p.Attributes().PutInt("keep.typed", math.MinInt64)
	p.Attributes().PutBool("old", true)
	p.Attributes().PutEmptyBytes("empty")
	p.Exemplars().AppendEmpty().SetIntValue(math.MaxInt64)
	rules, err := compileRules([]map[string]any{
		{"source_labels": []string{"old"}, "target_label": "__tmp_capture"},
		{"source_labels": []string{"__tmp_capture"}, "target_label": "new"},
		{"action": "labeldrop", "regex": "old"},
		{"source_labels": []string{"__name__"}, "target_label": "__name__", "regex": "source_metric_bytes", "replacement": "renamed"},
	})
	require.NoError(t, err)
	out, drops, err := relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{}, drops)
	require.Equal(t, "resource-schema", out.ResourceMetrics().At(0).SchemaUrl())
	scope := out.ResourceMetrics().At(0).ScopeMetrics().At(0)
	require.Equal(t, "scope-schema", scope.SchemaUrl())
	o := scope.Metrics().At(0)
	require.Equal(t, "renamed", o.Name())
	require.Equal(t, m.Unit(), o.Unit())
	require.Equal(t, m.Metadata().AsRaw(), o.Metadata().AsRaw())
	q := o.Gauge().DataPoints().At(0)
	require.Equal(t, p.IntValue(), q.IntValue())
	require.Equal(t, p.Flags(), q.Flags())
	require.Equal(t, p.Timestamp(), q.Timestamp())
	require.Equal(t, p.StartTimestamp(), q.StartTimestamp())
	require.Equal(t, p.Exemplars().At(0).IntValue(), q.Exemplars().At(0).IntValue())
	require.Equal(t, map[string]any{"keep.typed": int64(math.MinInt64), "new": "true", "empty": []byte(nil)}, q.Attributes().AsRaw())
	require.Equal(t, "source.metric", m.Name())
	require.True(t, p.Attributes().AsRaw()["old"].(bool))
}

func TestIncompleteHistogramAndAbsentSum(t *testing.T) {
	input, m := testMetric()
	h := m.SetEmptyHistogram()
	h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	p := h.DataPoints().AppendEmpty()
	p.ExplicitBounds().FromRaw([]float64{.2})
	p.BucketCounts().FromRaw([]uint64{0, 1})
	p.SetCount(1)
	for _, tc := range []struct {
		pattern string
		drops   dropCounts
		want    int
	}{
		{"source_metric_count", dropCounts{incompleteFamily: 1}, 0},
		{"source_metric_sum", dropCounts{}, 1},
		{"source_metric_.*", dropCounts{ruleDrop: 1}, 0},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			rules, err := compileRules([]map[string]any{{"source_labels": []string{"__name__"}, "regex": tc.pattern, "action": "drop"}})
			require.NoError(t, err)
			out, drops, err := relabelMetrics(t.Context(), input, rules, false)
			require.NoError(t, err)
			require.Equal(t, tc.drops, drops)
			require.Equal(t, tc.want, out.DataPointCount())
		})
	}
	require.False(t, p.HasSum())
}

func TestBucketlessHistogram(t *testing.T) {
	input, m := testMetric()
	h := m.SetEmptyHistogram()
	h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	p := h.DataPoints().AppendEmpty()
	p.SetTimestamp(17)
	p.SetStartTimestamp(3)
	p.SetCount(4)
	p.SetSum(9)
	p.Exemplars().AppendEmpty().SetIntValue(5)

	// Match the projected implicit bucket while preserving the same edit on
	// the sum and count constituents, which have no le label.
	rules, err := compileRules([]map[string]any{
		{"source_labels": []string{"le"}, "regex": "(?:\\+Inf)?", "target_label": "cluster", "replacement": "dev"},
	})
	require.NoError(t, err)

	out, drops, err := relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{}, drops)
	require.Equal(t, 1, out.DataPointCount())
	got := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Histogram().DataPoints().At(0)
	require.Empty(t, got.ExplicitBounds().AsRaw())
	require.Empty(t, got.BucketCounts().AsRaw())
	require.Equal(t, p.Count(), got.Count())
	require.True(t, got.HasSum())
	require.Equal(t, p.Sum(), got.Sum())
	require.Equal(t, p.StartTimestamp(), got.StartTimestamp())
	require.Equal(t, p.Timestamp(), got.Timestamp())
	require.Equal(t, int64(5), got.Exemplars().At(0).IntValue())
	require.Equal(t, map[string]any{"cluster": "dev"}, got.Attributes().AsRaw())
	require.Zero(t, p.Attributes().Len())

	p.ExplicitBounds().Append(1)
	out, drops, err = relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{invalidInput: 1}, drops)
	require.Zero(t, out.DataPointCount())
}

func TestLabelRemovalCannotMergeIndependentStreams(t *testing.T) {
	input, m := testMetric()
	points := m.SetEmptyGauge().DataPoints()
	for _, item := range []struct {
		label string
		ts    uint64
	}{{"a", 1}, {"b", 2}, {"a", 3}} {
		pt := points.AppendEmpty()
		pt.Attributes().PutStr("stream", item.label)
		pt.SetTimestamp(pcommon.Timestamp(item.ts))
	}
	rules, err := compileRules([]map[string]any{{"action": "labeldrop", "regex": "stream"}})
	require.NoError(t, err)
	out, drops, err := relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Zero(t, out.DataPointCount())
	require.Equal(t, dropCounts{identityCollision: 3}, drops)
}

func TestUnsupportedMetrics(t *testing.T) {
	input, m := testMetric()
	m.SetName("gauge")
	m.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(3)
	metrics := input.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	nonMonotonic := metrics.AppendEmpty()
	nonMonotonic.SetName("non_monotonic")
	nonMonotonic.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	nonMonotonic.Sum().DataPoints().AppendEmpty().SetIntValue(7)
	deltaSum := metrics.AppendEmpty()
	deltaSum.SetName("delta_sum")
	deltaSum.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	deltaSum.Sum().SetIsMonotonic(true)
	deltaSum.Sum().DataPoints().AppendEmpty().SetIntValue(11)
	deltaHistogram := metrics.AppendEmpty()
	deltaHistogram.SetName("delta_histogram")
	deltaHistogram.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	deltaHistogram.Histogram().DataPoints().AppendEmpty().SetCount(13)
	expHistogram := metrics.AppendEmpty()
	expHistogram.SetName("exp_histogram")
	expHistogram.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	expHistogram.ExponentialHistogram().DataPoints().AppendEmpty().SetCount(17)

	out, drops, err := relabelMetrics(t.Context(), input, nil, true)
	require.NoError(t, err)
	require.Equal(t, dropCounts{}, drops)
	require.Equal(t, input, out)

	nonmatching, err := compileRules([]map[string]any{
		{"source_labels": []string{"__name__"}, "regex": "absent", "action": "drop"},
	})
	require.NoError(t, err)
	out, drops, err = relabelMetrics(t.Context(), input, nonmatching, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{}, drops)
	require.Equal(t, input, out)

	rename, err := compileRules([]map[string]any{
		{"source_labels": []string{"__name__"}, "regex": "gauge", "target_label": "__name__", "replacement": "renamed"},
	})
	require.NoError(t, err)
	out, drops, err = relabelMetrics(t.Context(), input, rename, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{}, drops)
	want := pmetric.NewMetrics()
	input.CopyTo(want)
	want.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).SetName("renamed")
	marshaler := &pmetric.ProtoMarshaler{}
	wantWire, err := marshaler.MarshalMetrics(want)
	require.NoError(t, err)
	outWire, err := marshaler.MarshalMetrics(out)
	require.NoError(t, err)
	require.Equal(t, wantWire, outWire)
	require.Equal(t, "gauge", m.Name())

	out, drops, err = relabelMetrics(t.Context(), input, rename, true)
	require.NoError(t, err)
	require.Equal(t, dropCounts{unsupportedType: 2, unsupportedTemporality: 2}, drops)
	require.Equal(t, 1, out.DataPointCount())
	require.Equal(t, "renamed", out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Name())
}

func TestRenameCannotDisplaceUnsupportedMetric(t *testing.T) {
	input, m := testMetric()
	m.SetName("source")
	m.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(3)
	untouched := input.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().AppendEmpty()
	untouched.SetName("occupied")
	untouched.SetEmptyExponentialHistogram().DataPoints().AppendEmpty().SetCount(7)
	rules, err := compileRules([]map[string]any{
		{"source_labels": []string{"__name__"}, "regex": "source", "target_label": "__name__", "replacement": "occupied"},
	})
	require.NoError(t, err)

	out, drops, err := relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{identityCollision: 1}, drops)
	got := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	require.Equal(t, 1, got.Len())
	require.Equal(t, "occupied", got.At(0).Name())
	require.EqualValues(t, 7, got.At(0).ExponentialHistogram().DataPoints().At(0).Count())
}

func TestUpdateEscapedAttribute(t *testing.T) {
	for _, original := range []string{"", "east"} {
		t.Run("initial="+original, func(t *testing.T) {
			input, m := testMetric()
			p := m.SetEmptyGauge().DataPoints().AppendEmpty()
			p.SetIntValue(1)
			p.Attributes().PutStr("zone.id", original)
			rules, err := compileRules([]map[string]any{{"target_label": "zone_id", "replacement": "west"}})
			require.NoError(t, err)

			out, drops, err := relabelMetrics(t.Context(), input, rules, false)
			require.NoError(t, err)
			require.Equal(t, dropCounts{}, drops)
			got := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
			require.Equal(t, map[string]any{"zone.id": "west"}, got.Attributes().AsRaw())
			require.Equal(t, map[string]any{"zone.id": original}, p.Attributes().AsRaw())

			repeated, drops, err := relabelMetrics(t.Context(), out, rules, false)
			require.NoError(t, err)
			require.Equal(t, dropCounts{}, drops)
			require.Equal(t, out, repeated)
		})
	}
}

func TestRejectUnprojectableAttribute(t *testing.T) {
	input, m := testMetric()
	m.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
	rules, err := compileRules([]map[string]any{{"target_label": "_", "replacement": "value"}})
	require.NoError(t, err)

	out, drops, err := relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{invalidOutput: 1}, drops)
	require.Zero(t, out.DataPointCount())
}

func TestSchemaURLsDoNotDistinguishStreams(t *testing.T) {
	input := pmetric.NewMetrics()
	for i, version := range []string{"1.24.0", "1.25.0"} {
		rm := input.ResourceMetrics().AppendEmpty()
		rm.SetSchemaUrl("https://opentelemetry.io/schemas/" + version)
		rm.Resource().Attributes().PutStr("service.name", "api")
		sm := rm.ScopeMetrics().AppendEmpty()
		sm.SetSchemaUrl("https://opentelemetry.io/schemas/" + version)
		sm.Scope().SetName("instrumentation")
		m := sm.Metrics().AppendEmpty()
		m.SetName("temperature")
		p := m.SetEmptyGauge().DataPoints().AppendEmpty()
		p.SetIntValue(int64(i + 1))
		p.SetTimestamp(1)
		p.Attributes().PutStr("zone", version)
	}
	rules, err := compileRules([]map[string]any{{"regex": "zone", "action": "labeldrop"}})
	require.NoError(t, err)

	out, drops, err := relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{identityCollision: 2}, drops)
	require.Zero(t, out.DataPointCount())
}

func TestMetricDescriptionsAndMetadataDoNotDistinguishStreams(t *testing.T) {
	input := pmetric.NewMetrics()
	metrics := input.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	for _, description := range []string{"short", "a longer description", "middle"} {
		m := metrics.AppendEmpty()
		m.SetName("temperature")
		m.SetDescription(description)
		m.Metadata().PutStr("stable", "value")
		m.Metadata().PutStr("conflicting", description)
		m.Metadata().PutStr(description, "unique")
		pt := m.SetEmptyGauge().DataPoints().AppendEmpty()
		pt.SetIntValue(1)
		pt.SetTimestamp(1)
		pt.Attributes().PutStr("zone", description)
	}
	rules, err := compileRules([]map[string]any{{"target_label": "label", "replacement": "added"}})
	require.NoError(t, err)

	out, drops, err := relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{}, drops)
	got := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	require.Equal(t, 1, got.Len())
	require.Equal(t, 3, got.At(0).Gauge().DataPoints().Len())
	require.Equal(t, "a longer description", got.At(0).Description())
	require.Equal(t, map[string]any{"stable": "value", "short": "unique", "a longer description": "unique", "middle": "unique"}, got.At(0).Metadata().AsRaw())
}

func TestRenameRejectsIncompatibleMetricDescriptors(t *testing.T) {
	input := pmetric.NewMetrics()
	metrics := input.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
	for _, unit := range []string{"s", "By"} {
		m := metrics.AppendEmpty()
		m.SetName(unit)
		m.SetUnit(unit)
		pt := m.SetEmptyGauge().DataPoints().AppendEmpty()
		pt.SetIntValue(1)
		pt.Attributes().PutStr("source_unit", unit)
	}
	rules, err := compileRules([]map[string]any{{"target_label": "__name__", "replacement": "merged"}})
	require.NoError(t, err)

	out, drops, err := relabelMetrics(t.Context(), input, rules, false)
	require.NoError(t, err)
	require.Equal(t, dropCounts{identityCollision: 2}, drops)
	require.Zero(t, out.DataPointCount())
}
