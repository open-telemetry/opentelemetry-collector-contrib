// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusexporter

import (
	"log"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestAccumulateMetrics(t *testing.T) {
	tests := []struct {
		name   string
		metric func(time.Time, float64, pmetric.MetricSlice)
	}{
		{
			name: "IntGauge",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetIntValue(int64(v))
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "Gauge",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(v)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "IntSum",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				metric.SetEmptySum().SetIsMonotonic(false)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(int64(v))
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "Sum",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				metric.SetEmptySum().SetIsMonotonic(false)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(v)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "MonotonicIntSum",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				metric.SetEmptySum().SetIsMonotonic(true)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(int64(v))
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "MonotonicSum",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetEmptySum().SetIsMonotonic(true)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.SetDescription("test description")
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(v)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "Histogram",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.SetDescription("test description")
				dp := metric.Histogram().DataPoints().AppendEmpty()
				dp.BucketCounts().FromRaw([]uint64{5, 2})
				dp.SetCount(7)
				dp.ExplicitBounds().FromRaw([]float64{3.5, 10.0})
				dp.SetSum(v)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "Summary",
			metric: func(ts time.Time, _ float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				dp := metric.SetEmptySummary().DataPoints().AppendEmpty()
				dp.SetCount(10)
				dp.SetSum(0.012)
				dp.SetCount(10)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				fillQuantileValue := func(pN, value float64, dest pmetric.SummaryDataPointValueAtQuantile) {
					dest.SetQuantile(pN)
					dest.SetValue(value)
				}
				fillQuantileValue(0.50, 190, dp.QuantileValues().AppendEmpty())
				fillQuantileValue(0.99, 817, dp.QuantileValues().AppendEmpty())
			},
		},
		{
			name: "StalenessMarkerGauge",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(v)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
			},
		},
		{
			name: "StalenessMarkerSum",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				metric.SetEmptySum().SetIsMonotonic(false)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(v)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
			},
		},
		{
			name: "StalenessMarkerHistogram",
			metric: func(ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.SetDescription("test description")
				dp := metric.Histogram().DataPoints().AppendEmpty()
				dp.BucketCounts().FromRaw([]uint64{5, 2})
				dp.SetCount(7)
				dp.ExplicitBounds().FromRaw([]float64{3.5, 10.0})
				dp.SetSum(v)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
			},
		},
		{
			name: "StalenessMarkerSummary",
			metric: func(ts time.Time, _ float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				dp := metric.SetEmptySummary().DataPoints().AppendEmpty()
				dp.SetCount(10)
				dp.SetSum(0.012)
				dp.SetCount(10)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
				fillQuantileValue := func(pN, value float64, dest pmetric.SummaryDataPointValueAtQuantile) {
					dest.SetQuantile(pN)
					dest.SetValue(value)
				}
				fillQuantileValue(0.50, 190, dp.QuantileValues().AppendEmpty())
				fillQuantileValue(0.99, 817, dp.QuantileValues().AppendEmpty())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts1 := time.Now().Add(-3 * time.Second)
			ts2 := time.Now().Add(-2 * time.Second)
			ts3 := time.Now().Add(-1 * time.Second)

			resourceMetrics2 := pmetric.NewResourceMetrics()
			ilm2 := resourceMetrics2.ScopeMetrics().AppendEmpty()
			ilm2.Scope().SetName("test")
			tt.metric(ts2, 21, ilm2.Metrics())

			tt.metric(ts1, 13, ilm2.Metrics())

			a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)

			// 2 metric arrived
			n := a.Accumulate(resourceMetrics2)
			if strings.HasPrefix(tt.name, "StalenessMarker") {
				require.Equal(t, 0, n)
				return
			}
			require.Equal(t, 1, n)

			m2Labels, _, m2Value, m2Temporality, m2IsMonotonic := getMetricProperties(ilm2.Metrics().At(0))

			signature := timeseriesSignature(ilm2.Scope().Name(), ilm2.Scope().Version(), ilm2.SchemaUrl(), ilm2.Scope().Attributes(), ilm2.Metrics().At(0), m2Labels, pcommon.NewMap())
			m, ok := a.registeredMetrics.Load(signature)
			require.True(t, ok)

			v := m.(*accumulatedValue)
			vLabels, vTS, vValue, vTemporality, vIsMonotonic := getMetricProperties(ilm2.Metrics().At(0))

			require.Equal(t, "test", v.scopeName)
			require.Equal(t, v.value.Type(), ilm2.Metrics().At(0).Type())
			for k, v := range vLabels.All() {
				r, _ := m2Labels.Get(k)
				require.Equal(t, r, v)
			}
			require.Equal(t, m2Labels.Len(), vLabels.Len())
			require.Equal(t, m2Value, vValue)
			require.Equal(t, ts2.Unix(), vTS.Unix())
			require.Greater(t, v.updated.Unix(), vTS.Unix())
			require.Equal(t, m2Temporality, vTemporality)
			require.Equal(t, m2IsMonotonic, vIsMonotonic)

			// 3 metrics arrived
			resourceMetrics3 := pmetric.NewResourceMetrics()
			ilm3 := resourceMetrics3.ScopeMetrics().AppendEmpty()
			ilm3.Scope().SetName("test")
			tt.metric(ts2, 21, ilm3.Metrics())
			tt.metric(ts3, 34, ilm3.Metrics())
			tt.metric(ts1, 13, ilm3.Metrics())

			_, _, m3Value, _, _ := getMetricProperties(ilm3.Metrics().At(1))

			n = a.Accumulate(resourceMetrics3)
			require.Equal(t, 2, n)

			m, ok = a.registeredMetrics.Load(signature)
			require.True(t, ok)
			v = m.(*accumulatedValue)
			_, vTS, vValue, _, _ = getMetricProperties(v.value)

			require.Equal(t, m3Value, vValue)
			require.Equal(t, ts3.Unix(), vTS.Unix())
		})
	}
}

func TestAccumulateDeltaToCumulative(t *testing.T) {
	tests := []struct {
		name   string
		metric func(time.Time, time.Time, float64, pmetric.MetricSlice)
	}{
		{
			name: "MonotonicDeltaIntSum",
			metric: func(startTimestamp, ts time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				metric.SetEmptySum().SetIsMonotonic(true)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(int64(v))
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetStartTimestamp(pcommon.NewTimestampFromTime(startTimestamp))
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "MonotonicDeltaSum",
			metric: func(startTimestamp, timestamp time.Time, v float64, metrics pmetric.MetricSlice) {
				metric := metrics.AppendEmpty()
				metric.SetName("test_metric")
				metric.SetEmptySum().SetIsMonotonic(true)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				metric.SetDescription("test description")
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(v)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetStartTimestamp(pcommon.NewTimestampFromTime(startTimestamp))
				dp.SetTimestamp(pcommon.NewTimestampFromTime(timestamp))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts1 := time.Now().Add(-3 * time.Second)
			ts2 := time.Now().Add(-2 * time.Second)
			ts3 := time.Now().Add(-1 * time.Second)

			resourceMetrics := pmetric.NewResourceMetrics()
			ilm := resourceMetrics.ScopeMetrics().AppendEmpty()
			ilm.Scope().SetName("test")
			a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)

			dataPointValue1 := float64(11)
			dataPointValue2 := float64(32)

			// The first point arrived
			tt.metric(ts1, ts2, dataPointValue1, ilm.Metrics())
			n := a.Accumulate(resourceMetrics)

			require.Equal(t, 1, n)

			// The next point arrived
			tt.metric(ts2, ts3, dataPointValue2, ilm.Metrics())
			n = a.Accumulate(resourceMetrics)

			require.Equal(t, 2, n)

			mLabels, _, mValue, _, _ := getMetricProperties(ilm.Metrics().At(1))
			signature := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), mLabels, pcommon.NewMap())
			m, ok := a.registeredMetrics.Load(signature)
			require.True(t, ok)

			v := m.(*accumulatedValue)
			vLabels, vTS, vValue, vTemporality, vIsMonotonic := getMetricProperties(v.value)

			require.Equal(t, "test", v.scopeName)
			require.Equal(t, v.value.Type(), ilm.Metrics().At(0).Type())
			require.Equal(t, v.value.Type(), ilm.Metrics().At(1).Type())

			for k, v := range vLabels.All() {
				r, _ := mLabels.Get(k)
				require.Equal(t, r, v)
			}
			require.Equal(t, mLabels.Len(), vLabels.Len())
			require.Equal(t, mValue, vValue)
			require.Equal(t, dataPointValue1+dataPointValue2, vValue)
			require.Equal(t, pmetric.AggregationTemporalityCumulative, vTemporality)
			require.True(t, vIsMonotonic)

			require.Equal(t, ts3.Unix(), vTS.Unix())
		})
	}
}

func TestAccumulateDeltaToCumulativeHistogram(t *testing.T) {
	appendDeltaHistogram := func(startTs, ts time.Time, count uint64, sum float64, counts []uint64, bounds []float64, metrics pmetric.MetricSlice) {
		metric := metrics.AppendEmpty()
		metric.SetName("test_metric")
		metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		metric.SetDescription("test description")
		dp := metric.Histogram().DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw(bounds)
		dp.BucketCounts().FromRaw(counts)
		dp.SetCount(count)
		dp.SetSum(sum)
		dp.Attributes().PutStr("label_1", "1")
		dp.Attributes().PutStr("label_2", "2")
		dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(startTs))
	}

	t.Run("AccumulateHappyPath", func(t *testing.T) {
		startTs := time.Now().Add(-5 * time.Second)
		ts1 := time.Now().Add(-4 * time.Second)
		ts2 := time.Now().Add(-3 * time.Second)
		resourceMetrics := pmetric.NewResourceMetrics()
		ilm := resourceMetrics.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")
		appendDeltaHistogram(startTs, ts1, 5, 2.5, []uint64{1, 3, 1, 0, 0}, []float64{0.1, 0.5, 1, 10}, ilm.Metrics())
		appendDeltaHistogram(ts1, ts2, 4, 8.3, []uint64{1, 1, 2, 0, 0}, []float64{0.1, 0.5, 1, 10}, ilm.Metrics())

		m1 := ilm.Metrics().At(0).Histogram().DataPoints().At(0)
		m2 := ilm.Metrics().At(1).Histogram().DataPoints().At(0)
		signature := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.Attributes(), pcommon.NewMap())

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(resourceMetrics)
		require.Equal(t, 2, n)

		m, ok := a.registeredMetrics.Load(signature)
		v := m.(*accumulatedValue).value.Histogram().DataPoints().At(0)
		require.True(t, ok)

		require.Equal(t, m1.Sum()+m2.Sum(), v.Sum())
		require.Equal(t, m1.Count()+m2.Count(), v.Count())

		for i := 0; i < v.BucketCounts().Len(); i++ {
			require.Equal(t, m1.BucketCounts().At(i)+m2.BucketCounts().At(i), v.BucketCounts().At(i))
		}

		for i := 0; i < v.ExplicitBounds().Len(); i++ {
			require.Equal(t, m2.ExplicitBounds().At(i), v.ExplicitBounds().At(i))
		}
	})
	t.Run("ResetBuckets/Ignore", func(t *testing.T) {
		startTs := time.Now().Add(-5 * time.Second)
		ts1 := time.Now().Add(-3 * time.Second)
		ts2 := time.Now().Add(-4 * time.Second)
		resourceMetrics := pmetric.NewResourceMetrics()
		ilm := resourceMetrics.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")
		appendDeltaHistogram(startTs, ts1, 5, 2.5, []uint64{1, 3, 1, 0, 0}, []float64{0.1, 0.5, 1, 10}, ilm.Metrics())
		appendDeltaHistogram(startTs, ts2, 7, 5, []uint64{3, 1, 1, 0, 0}, []float64{0.1, 0.2, 1, 10}, ilm.Metrics())

		m1 := ilm.Metrics().At(0).Histogram().DataPoints().At(0)
		m2 := ilm.Metrics().At(1).Histogram().DataPoints().At(0)
		signature := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.Attributes(), pcommon.NewMap())

		// should ignore metric with different buckets from the past
		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(resourceMetrics)
		require.Equal(t, 1, n)

		m, ok := a.registeredMetrics.Load(signature)
		v := m.(*accumulatedValue).value.Histogram().DataPoints().At(0)
		require.True(t, ok)

		require.Equal(t, m1.Sum(), v.Sum())
		require.Equal(t, m1.Count(), v.Count())

		for i := 0; i < v.BucketCounts().Len(); i++ {
			require.Equal(t, m1.BucketCounts().At(i), v.BucketCounts().At(i))
		}

		for i := 0; i < v.ExplicitBounds().Len(); i++ {
			require.Equal(t, m1.ExplicitBounds().At(i), v.ExplicitBounds().At(i))
		}
	})
	t.Run("ResetBuckets/Perform", func(t *testing.T) {
		// should reset when different buckets arrive
		startTs := time.Now().Add(-5 * time.Second)
		ts1 := time.Now().Add(-3 * time.Second)
		ts2 := time.Now().Add(-2 * time.Second)
		resourceMetrics := pmetric.NewResourceMetrics()
		ilm := resourceMetrics.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")
		appendDeltaHistogram(startTs, ts1, 5, 2.5, []uint64{1, 3, 1, 0, 0}, []float64{0.1, 0.5, 1, 10}, ilm.Metrics())
		appendDeltaHistogram(ts1, ts2, 7, 5, []uint64{3, 1, 1, 0, 0}, []float64{0.1, 0.2, 1, 10}, ilm.Metrics())

		m2 := ilm.Metrics().At(1).Histogram().DataPoints().At(0)
		signature := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.Attributes(), pcommon.NewMap())

		// should ignore metric with different buckets from the past
		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(resourceMetrics)
		require.Equal(t, 2, n)

		m, ok := a.registeredMetrics.Load(signature)
		v := m.(*accumulatedValue).value.Histogram().DataPoints().At(0)
		require.True(t, ok)

		require.Equal(t, m2.Sum(), v.Sum())
		require.Equal(t, m2.Count(), v.Count())

		for i := 0; i < v.BucketCounts().Len(); i++ {
			require.Equal(t, m2.BucketCounts().At(i), v.BucketCounts().At(i))
		}

		for i := 0; i < v.ExplicitBounds().Len(); i++ {
			require.Equal(t, m2.ExplicitBounds().At(i), v.ExplicitBounds().At(i))
		}
	})
	t.Run("MisalignedTimestamps/Drop", func(t *testing.T) {
		// should drop data points with different start time that's before latest timestamp
		startTs1 := time.Now().Add(-5 * time.Second)
		startTs2 := time.Now().Add(-4 * time.Second)
		ts1 := time.Now().Add(-3 * time.Second)
		ts2 := time.Now().Add(-2 * time.Second)
		resourceMetrics := pmetric.NewResourceMetrics()
		ilm := resourceMetrics.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")
		appendDeltaHistogram(startTs1, ts1, 5, 2.5, []uint64{1, 3, 1, 0, 0}, []float64{0.1, 0.5, 1, 10}, ilm.Metrics())
		appendDeltaHistogram(startTs2, ts2, 7, 5, []uint64{3, 1, 1, 0, 0}, []float64{0.1, 0.2, 1, 10}, ilm.Metrics())

		m1 := ilm.Metrics().At(0).Histogram().DataPoints().At(0)
		signature := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m1.Attributes(), pcommon.NewMap())

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(resourceMetrics)
		require.Equal(t, 1, n)

		m, ok := a.registeredMetrics.Load(signature)
		v := m.(*accumulatedValue).value.Histogram().DataPoints().At(0)
		require.True(t, ok)

		require.Equal(t, m1.Sum(), v.Sum())
		require.Equal(t, m1.Count(), v.Count())

		for i := 0; i < v.BucketCounts().Len(); i++ {
			require.Equal(t, m1.BucketCounts().At(i), v.BucketCounts().At(i))
		}

		for i := 0; i < v.ExplicitBounds().Len(); i++ {
			require.Equal(t, m1.ExplicitBounds().At(i), v.ExplicitBounds().At(i))
		}
	})
	t.Run("MisalignedTimestamps/Reset", func(t *testing.T) {
		// reset when start timestamp skips ahead
		startTs1 := time.Now().Add(-5 * time.Second)
		startTs2 := time.Now().Add(-2 * time.Second)
		ts1 := time.Now().Add(-3 * time.Second)
		ts2 := time.Now().Add(-1 * time.Second)
		resourceMetrics := pmetric.NewResourceMetrics()
		ilm := resourceMetrics.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")
		appendDeltaHistogram(startTs1, ts1, 5, 2.5, []uint64{1, 3, 1, 0, 0}, []float64{0.1, 0.5, 1, 10}, ilm.Metrics())
		appendDeltaHistogram(startTs2, ts2, 7, 5, []uint64{3, 1, 1, 0, 0}, []float64{0.1, 0.2, 1, 10}, ilm.Metrics())

		m2 := ilm.Metrics().At(1).Histogram().DataPoints().At(0)
		signature := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.Attributes(), pcommon.NewMap())

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(resourceMetrics)
		require.Equal(t, 2, n)

		m, ok := a.registeredMetrics.Load(signature)
		v := m.(*accumulatedValue).value.Histogram().DataPoints().At(0)
		require.True(t, ok)

		require.Equal(t, m2.Sum(), v.Sum())
		require.Equal(t, m2.Count(), v.Count())

		for i := 0; i < v.BucketCounts().Len(); i++ {
			require.Equal(t, m2.BucketCounts().At(i), v.BucketCounts().At(i))
		}

		for i := 0; i < v.ExplicitBounds().Len(); i++ {
			require.Equal(t, m2.ExplicitBounds().At(i), v.ExplicitBounds().At(i))
		}
	})
	t.Run("BucketCountsLengthMismatch", func(t *testing.T) {
		for _, tt := range []struct {
			name           string
			bounds         []float64
			counts1        []uint64
			counts2        []uint64
			expectedCounts []uint64
		}{
			{
				name:           "NoBucketsThenSingleBucket",
				counts2:        []uint64{4},
				expectedCounts: []uint64{4},
			},
			{
				name:           "SingleBucketThenNoBuckets",
				counts1:        []uint64{5},
				expectedCounts: []uint64{5},
			},
			{
				name:           "FewerCountsThenMoreCounts",
				bounds:         []float64{1, 5},
				counts1:        []uint64{5},
				counts2:        []uint64{1, 2, 1},
				expectedCounts: []uint64{6, 2, 1},
			},
			{
				name:           "MoreCountsThenFewerCounts",
				bounds:         []float64{1, 5},
				counts1:        []uint64{1, 3, 1},
				counts2:        []uint64{4},
				expectedCounts: []uint64{5, 3, 1},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				startTs := time.Now().Add(-5 * time.Second)
				ts1 := time.Now().Add(-4 * time.Second)
				ts2 := time.Now().Add(-3 * time.Second)
				resourceMetrics := pmetric.NewResourceMetrics()
				ilm := resourceMetrics.ScopeMetrics().AppendEmpty()
				ilm.Scope().SetName("test")
				appendDeltaHistogram(startTs, ts1, 5, 2.5, tt.counts1, tt.bounds, ilm.Metrics())
				appendDeltaHistogram(ts1, ts2, 4, 8.3, tt.counts2, tt.bounds, ilm.Metrics())

				m1 := ilm.Metrics().At(0).Histogram().DataPoints().At(0)
				m2 := ilm.Metrics().At(1).Histogram().DataPoints().At(0)
				signature := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.Attributes(), pcommon.NewMap())

				a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
				n := a.Accumulate(resourceMetrics)
				require.Equal(t, 2, n)

				m, ok := a.registeredMetrics.Load(signature)
				require.True(t, ok)
				v := m.(*accumulatedValue).value.Histogram().DataPoints().At(0)

				require.Equal(t, m1.Sum()+m2.Sum(), v.Sum())
				require.Equal(t, m1.Count()+m2.Count(), v.Count())
				require.Equal(t, tt.expectedCounts, v.BucketCounts().AsRaw())
				require.Equal(t, m2.ExplicitBounds().AsRaw(), v.ExplicitBounds().AsRaw())
			})
		}
	})
}

func TestAccumulateDroppedMetrics(t *testing.T) {
	tests := []struct {
		name       string
		fillMetric func(time.Time, pmetric.Metric)
	}{
		{
			name: "NonMonotonicIntSum",
			fillMetric: func(ts time.Time, metric pmetric.Metric) {
				metric.SetName("test_metric")
				metric.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				metric.Sum().SetIsMonotonic(false)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "NonMonotonicSum",
			fillMetric: func(ts time.Time, metric pmetric.Metric) {
				metric.SetName("test_metric")
				metric.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				metric.Sum().SetIsMonotonic(false)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(42.42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "UnspecifiedIntSum",
			fillMetric: func(ts time.Time, metric pmetric.Metric) {
				metric.SetName("test_metric")
				metric.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityUnspecified)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
		{
			name: "UnspecifiedSum",
			fillMetric: func(ts time.Time, metric pmetric.Metric) {
				metric.SetName("test_metric")
				metric.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityUnspecified)
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(42.42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resourceMetrics := pmetric.NewResourceMetrics()
			ilm := resourceMetrics.ScopeMetrics().AppendEmpty()
			ilm.Scope().SetName("test")
			tt.fillMetric(time.Now(), ilm.Metrics().AppendEmpty())

			a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
			n := a.Accumulate(resourceMetrics)
			require.Equal(t, 0, n)

			signature := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), pcommon.NewMap(), pcommon.NewMap())
			v, ok := a.registeredMetrics.Load(signature)
			require.False(t, ok)
			require.Nil(t, v)
		})
	}
}

func TestAccumulateDeltaToCumulativeExponentialHistogram(t *testing.T) {
	appendDeltaNative := func(startTs, ts time.Time, scale, posOff int32, pos []uint64, negOff int32, neg []uint64,
		zeroCount, count uint64, sum float64, minSet bool, minim float64, maxSet bool, maxim float64, metrics pmetric.MetricSlice,
	) pmetric.Metric {
		metric := metrics.AppendEmpty()
		metric.SetName("test_native_hist")
		metric.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := metric.ExponentialHistogram().DataPoints().AppendEmpty()
		dp.SetScale(scale)
		dp.Positive().SetOffset(posOff)
		dp.Positive().BucketCounts().FromRaw(pos)
		dp.Negative().SetOffset(negOff)
		dp.Negative().BucketCounts().FromRaw(neg)
		dp.SetZeroCount(zeroCount)
		dp.SetCount(count)
		dp.SetZeroThreshold(0)
		if minSet {
			dp.SetMin(minim)
		}
		if maxSet {
			dp.SetMax(maxim)
		}
		dp.SetSum(sum)
		dp.Attributes().PutStr("label_1", "1")
		dp.Attributes().PutStr("label_2", "2")
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(startTs))
		dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
		return metric
	}

	t.Run("AccumulateAlignedMergesAndDownscales", func(t *testing.T) {
		// Two aligned deltas with different scales; verify downscale to min scale and merge.
		startTs := time.Now().Add(-6 * time.Second)
		ts1 := time.Now().Add(-5 * time.Second)
		ts2 := time.Now().Add(-4 * time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		// First delta: scale=2, positive offset -2 counts [1,2,3]; negative offset 0 counts [4]
		m1 := appendDeltaNative(startTs, ts1, 2, -2, []uint64{1, 2, 3}, 0, []uint64{4}, 1, 6, 3.5, true, 0.9, true, 9.0, ilm.Metrics())
		_ = m1
		// Second delta: scale=1, positive offset -1 counts [4,5]; negative offset 0 counts [1,1]
		m2 := appendDeltaNative(ts1, ts2, 1, -1, []uint64{4, 5}, 0, []uint64{1, 1}, 2, 7, 4.5, true, 0.5, false, 0, ilm.Metrics())

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(rm)
		require.Equal(t, 2, n)

		// Build signature using attributes of second metric
		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.ExponentialHistogram().DataPoints().At(0).Attributes(), pcommon.NewMap())
		got, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		// Expect scale = min(2,1) = 1
		require.Equal(t, int32(1), dp.Scale())

		// Positive buckets: prev downscales by factor 2 -> offset -1, counts [-2,-1,0] => [1+2, 3] => [3,3]; merge with current [-1:4,0:5] => [-1:7, 0:8]
		require.Equal(t, int32(-1), dp.Positive().Offset())
		require.Equal(t, 2, dp.Positive().BucketCounts().Len())
		require.Equal(t, uint64(7), dp.Positive().BucketCounts().At(0))
		require.Equal(t, uint64(8), dp.Positive().BucketCounts().At(1))

		// Negative buckets: prev scale=2 offset 0 counts [4] downscale to scale 1 with factor 2 -> offset 0, counts [4]; merge with current offset 0 counts [1,1] -> [5,1]
		require.Equal(t, int32(0), dp.Negative().Offset())
		require.Equal(t, 2, dp.Negative().BucketCounts().Len())
		require.Equal(t, uint64(5), dp.Negative().BucketCounts().At(0))
		require.Equal(t, uint64(1), dp.Negative().BucketCounts().At(1))

		// Count, ZeroCount, Sum, Min, Max
		require.Equal(t, uint64(6+7), dp.Count())
		require.Equal(t, uint64(1+2), dp.ZeroCount())
		require.InDelta(t, 3.5+4.5, dp.Sum(), 1e-12)
		require.True(t, dp.HasMin())
		require.InDelta(t, 0.5, dp.Min(), 1e-12) // min of 0.9 and 0.5
		require.True(t, dp.HasMax())
		require.InDelta(t, 9.0, dp.Max(), 1e-12) // max from first since second had no max
		require.Equal(t, ts2.Unix(), dp.Timestamp().AsTime().Unix())
	})

	for _, tt := range []struct {
		name             string
		prevScale, scale int32
	}{
		{name: "DownscalePreviousUnalignedBuckets", prevScale: 20, scale: 18},
		{name: "DownscaleCurrentUnalignedBuckets", prevScale: 18, scale: 20},
	} {
		t.Run(tt.name, func(t *testing.T) {
			startTs := time.Now().Add(-3 * time.Second)
			ts1 := startTs.Add(time.Second)
			ts2 := ts1.Add(time.Second)
			counts := []uint64{3, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
			rm := pmetric.NewResourceMetrics()
			ilm := rm.ScopeMetrics().AppendEmpty()
			appendDeltaNative(startTs, ts1, tt.prevScale, -6, slices.Clone(counts), -6, slices.Clone(counts), 0, 116, 0, false, 0, false, 0, ilm.Metrics())
			m2 := appendDeltaNative(ts1, ts2, tt.scale, -6, slices.Clone(counts), -6, slices.Clone(counts), 0, 116, 0, false, 0, false, 0, ilm.Metrics())

			a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
			require.Equal(t, 2, a.Accumulate(rm))
			sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), m2, m2.ExponentialHistogram().DataPoints().At(0).Attributes(), pcommon.NewMap())
			got, ok := a.registeredMetrics.Load(sig)
			require.True(t, ok)
			dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

			require.Equal(t, int32(18), dp.Scale())
			// The higher-scale buckets downscale to offset -2 with counts [4, 14, 30, 10].
			want := []uint64{3, 1, 2, 3, 8, 19, 36, 17, 8, 9, 10}
			require.Equal(t, int32(-6), dp.Positive().Offset())
			require.Equal(t, want, dp.Positive().BucketCounts().AsRaw())
			require.Equal(t, int32(-6), dp.Negative().Offset())
			require.Equal(t, want, dp.Negative().BucketCounts().AsRaw())
			require.Equal(t, uint64(232), dp.Count())
			population := dp.ZeroCount()
			for _, buckets := range [][]uint64{dp.Positive().BucketCounts().AsRaw(), dp.Negative().BucketCounts().AsRaw()} {
				for _, count := range buckets {
					population += count
				}
			}
			require.Equal(t, dp.Count(), population)
		})
	}

	t.Run("DownscaleScalesFarApart", func(t *testing.T) {
		startTs := time.Now().Add(-3 * time.Second)
		ts1 := startTs.Add(time.Second)
		ts2 := ts1.Add(time.Second)
		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		appendDeltaNative(startTs, ts1, 2000000000, 0, []uint64{5}, -3, []uint64{1, 2, 3, 4}, 0, 15, 0, false, 0, false, 0, ilm.Metrics())
		m2 := appendDeltaNative(ts1, ts2, -2000000000, 0, []uint64{5}, -1, []uint64{1, 1}, 0, 7, 0, false, 0, false, 0, ilm.Metrics())

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))
		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), m2, m2.ExponentialHistogram().DataPoints().At(0).Attributes(), pcommon.NewMap())
		got, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		require.Equal(t, int32(-2000000000), dp.Scale())
		require.Equal(t, int32(0), dp.Positive().Offset())
		require.Equal(t, []uint64{10}, dp.Positive().BucketCounts().AsRaw())
		// The higher-scale buckets downscale to offset -1 with counts [6, 4].
		require.Equal(t, int32(-1), dp.Negative().Offset())
		require.Equal(t, []uint64{7, 5}, dp.Negative().BucketCounts().AsRaw())
		require.Equal(t, uint64(22), dp.Count())
	})

	t.Run("CumulativeKeepLatest", func(t *testing.T) {
		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		metric := ilm.Metrics().AppendEmpty()
		metric.SetName("test_native_hist")
		metric.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp1 := metric.ExponentialHistogram().DataPoints().AppendEmpty()
		dp1.SetScale(1)
		dp1.Positive().SetOffset(0)
		dp1.Positive().BucketCounts().FromRaw([]uint64{1, 2})
		dp1.Negative().SetOffset(0)
		dp1.Negative().BucketCounts().FromRaw([]uint64{0})
		dp1.SetCount(3)
		dp1.SetZeroCount(0)
		dp1.SetSum(10)
		dp1.SetTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(-3 * time.Second)))
		dp1.Attributes().PutStr("label_1", "1")

		dp2 := metric.ExponentialHistogram().DataPoints().AppendEmpty()
		dp2.SetScale(1)
		dp2.Positive().SetOffset(0)
		dp2.Positive().BucketCounts().FromRaw([]uint64{4, 5})
		dp2.Negative().SetOffset(0)
		dp2.Negative().BucketCounts().FromRaw([]uint64{0})
		dp2.SetCount(9)
		dp2.SetZeroCount(0)
		dp2.SetSum(20)
		now := time.Now().Add(-2 * time.Second)
		dp2.SetTimestamp(pcommon.NewTimestampFromTime(now))
		dp2.Attributes().PutStr("label_1", "1")

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(rm)
		require.Equal(t, 2, n)

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), metric, dp2.Attributes(), pcommon.NewMap())
		got, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)
		require.Equal(t, uint64(9), dp.Count())
		require.Equal(t, uint64(0), dp.ZeroCount())
		require.InDelta(t, 20.0, dp.Sum(), 1e-12)
		require.Equal(t, now.Unix(), dp.Timestamp().AsTime().Unix())
		require.Equal(t, uint64(4), dp.Positive().BucketCounts().At(0))
		require.Equal(t, uint64(5), dp.Positive().BucketCounts().At(1))
	})

	t.Run("DeltaMisalignedDropOrReset", func(t *testing.T) {
		// First: ts1; Second: start before prev end -> drop; Third: start after prev end -> reset
		start1 := time.Now().Add(-6 * time.Second)
		ts1 := time.Now().Add(-5 * time.Second)
		start2 := time.Now().Add(-6 * time.Second) // not equal to prev end; and NOT after prev end -> drop
		ts2 := time.Now().Add(-4 * time.Second)
		start3 := time.Now().Add(-3 * time.Second) // strictly after prev end -> reset
		ts3 := time.Now().Add(-2 * time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")
		m1 := appendDeltaNative(start1, ts1, 1, 0, []uint64{1}, 0, nil, 0, 1, 1.0, false, 0, false, 0, ilm.Metrics())
		_ = m1
		m2 := appendDeltaNative(start2, ts2, 1, 0, []uint64{2}, 0, nil, 0, 2, 2.0, false, 0, false, 0, ilm.Metrics())
		m3 := appendDeltaNative(start3, ts3, 1, 0, []uint64{3}, 0, nil, 0, 3, 3.0, false, 0, false, 0, ilm.Metrics())
		_ = m2
		_ = m3

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(rm)
		// First stored, second dropped, third reset and stored: total 2
		require.Equal(t, 2, n)

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m3.ExponentialHistogram().DataPoints().At(0).Attributes(), pcommon.NewMap())
		got, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)
		require.Equal(t, uint64(3), dp.Count())
		require.InDelta(t, 3.0, dp.Sum(), 1e-12)
		require.Equal(t, uint64(3), dp.Positive().BucketCounts().At(0))
		require.Equal(t, ts3.Unix(), dp.Timestamp().AsTime().Unix())
	})
}

func TestDownscaleBucketSide(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		offset      int32
		counts      []uint64
		fromScale   int32
		targetScale int32
		wantOffset  int32
		wantCounts  []uint64
	}{
		{
			name: "negative unaligned offset", offset: -1, counts: []uint64{100, 7, 3, 2000}, fromScale: 20, targetScale: 18,
			wantOffset: -1, wantCounts: []uint64{100, 2010},
		},
		{
			name: "positive unaligned offset", offset: 1, counts: []uint64{100, 7, 3, 2000}, fromScale: 20, targetScale: 18,
			wantOffset: 0, wantCounts: []uint64{110, 2000},
		},
		{
			name: "negative aligned offset", offset: -4, counts: []uint64{100, 7, 3, 2000, 5}, fromScale: 20, targetScale: 18,
			wantOffset: -1, wantCounts: []uint64{2110, 5},
		},
		{
			name: "positive aligned offset", offset: 4, counts: []uint64{100, 7, 3, 2000, 5}, fromScale: 20, targetScale: 18,
			wantOffset: 1, wantCounts: []uint64{2110, 5},
		},
		{
			name: "single unaligned bucket", offset: -1, counts: []uint64{100}, fromScale: 20, targetScale: 18,
			wantOffset: -1, wantCounts: []uint64{100},
		},
		{
			name: "empty buckets", offset: -1, fromScale: 20, targetScale: 18,
			wantOffset: -1,
		},
		{
			name: "same scale", offset: -1, counts: []uint64{100, 7, 3, 2000}, fromScale: 20, targetScale: 20,
			wantOffset: -1, wantCounts: []uint64{100, 7, 3, 2000},
		},
		{
			name: "higher target scale", offset: -1, counts: []uint64{100, 7, 3, 2000}, fromScale: 20, targetScale: 21,
			wantOffset: -1, wantCounts: []uint64{100, 7, 3, 2000},
		},
		{
			name: "scale difference of 31", offset: -2, counts: []uint64{1, 2, 3, 4}, fromScale: 20, targetScale: -11,
			wantOffset: -1, wantCounts: []uint64{3, 7},
		},
		{
			name: "scale difference larger than int32", offset: -2, counts: []uint64{1, 2, 3, 4}, fromScale: math.MaxInt32, targetScale: math.MinInt32,
			wantOffset: -1, wantCounts: []uint64{3, 7},
		},
		{
			name: "last index larger than int32", offset: math.MaxInt32, counts: []uint64{1, 2, 3, 4}, fromScale: 1, targetScale: 0,
			wantOffset: math.MaxInt32 / 2, wantCounts: []uint64{1, 5, 4},
		},
		{
			name: "lowest offset", offset: math.MinInt32, counts: []uint64{1, 2, 3}, fromScale: 1, targetScale: 0,
			wantOffset: math.MinInt32 / 2, wantCounts: []uint64{3, 3},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			original := slices.Clone(tt.counts)
			offset, counts := downscaleBucketSide(tt.offset, tt.counts, tt.fromScale, tt.targetScale)
			require.Equal(t, tt.wantOffset, offset)
			require.Equal(t, tt.wantCounts, counts)
			require.Equal(t, original, tt.counts, "downscaling must not mutate input buckets")
		})
	}
}

func TestMergeBuckets(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		offsetA    int32
		countsA    []uint64
		offsetB    int32
		countsB    []uint64
		wantOffset int32
		wantCounts []uint64
	}{
		{
			name: "overlapping", offsetA: -1, countsA: []uint64{1, 2, 3}, offsetB: 1, countsB: []uint64{4, 5},
			wantOffset: -1, wantCounts: []uint64{1, 2, 7, 5},
		},
		{
			name: "one side empty", offsetA: 3, offsetB: 1, countsB: []uint64{4, 5},
			wantOffset: 1, wantCounts: []uint64{4, 5},
		},
		{
			name: "last index larger than int32", offsetA: math.MaxInt32, countsA: []uint64{1, 2}, offsetB: math.MaxInt32 - 2, countsB: []uint64{3},
			wantOffset: math.MaxInt32 - 2, wantCounts: []uint64{3, 0, 1, 2},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			offset, counts := mergeBuckets(tt.offsetA, tt.countsA, tt.offsetB, tt.countsB)
			require.Equal(t, tt.wantOffset, offset)
			require.Equal(t, tt.wantCounts, counts)
		})
	}
}

func TestAccumulateExponentialHistogramValuesBucketLimit(t *testing.T) {
	t.Parallel()
	start := time.Unix(1, 0)
	point := func(ts time.Time, scale, posOffset int32, pos []uint64, negOffset int32, neg []uint64) pmetric.ExponentialHistogramDataPoint {
		dp := pmetric.NewExponentialHistogramDataPoint()
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts.Add(-time.Second)))
		dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
		dp.SetScale(scale)
		dp.Positive().SetOffset(posOffset)
		dp.Positive().BucketCounts().FromRaw(pos)
		dp.Negative().SetOffset(negOffset)
		dp.Negative().BucketCounts().FromRaw(neg)
		for _, counts := range [][]uint64{pos, neg} {
			for _, c := range counts {
				dp.SetCount(dp.Count() + c)
			}
		}
		return dp
	}
	ones := func(n int) []uint64 {
		counts := make([]uint64, n)
		for i := range counts {
			counts[i] = 1
		}
		return counts
	}
	total := func(buckets pmetric.ExponentialHistogramDataPointBuckets) (n uint64) {
		for _, c := range buckets.BucketCounts().All() {
			n += c
		}
		return n
	}

	for _, tt := range []struct {
		name          string
		prev, current pmetric.ExponentialHistogramDataPoint
		wantScale     int32
		wantPosOffset int32
		wantPosLen    int
		wantNegOffset int32
		wantNegLen    int
	}{
		{
			name:      "range fits at the lower input scale",
			prev:      point(start, 3, -5, []uint64{1, 2}, 0, nil),
			current:   point(start.Add(time.Second), 3, 150, []uint64{3}, 0, nil),
			wantScale: 3, wantPosOffset: -5, wantPosLen: 156,
		},
		{
			name:      "positive buckets far apart",
			prev:      point(start, 20, 0, []uint64{1}, 0, nil),
			current:   point(start.Add(time.Second), 20, 10449882, []uint64{2}, 0, nil),
			wantScale: 4, wantPosOffset: 0, wantPosLen: 160,
		},
		{
			name:      "negative buckets far apart at different scales",
			prev:      point(start, 20, 0, nil, -10449883, []uint64{1}),
			current:   point(start.Add(time.Second), 12, 0, nil, 40000, []uint64{2}),
			wantScale: 3, wantNegOffset: -80, wantNegLen: 159,
		},
		{
			name:      "input wider than the default limit keeps its resolution",
			prev:      point(start, 3, 0, ones(1000), 0, nil),
			current:   point(start.Add(time.Second), 3, 999, []uint64{1}, 0, nil),
			wantScale: 3, wantPosOffset: 0, wantPosLen: 1000,
		},
		{
			name:      "input wider than the default limit is downscaled when the range grows",
			prev:      point(start, 3, 0, ones(1000), 0, nil),
			current:   point(start.Add(time.Second), 3, 1000, []uint64{1}, 0, nil),
			wantScale: 2, wantPosOffset: 0, wantPosLen: 501,
		},
		{
			name:      "no scale is low enough, the newer point is kept",
			prev:      point(start, math.MinInt32, math.MinInt32, []uint64{1}, 0, nil),
			current:   point(start.Add(time.Second), math.MinInt32, math.MaxInt32, []uint64{2}, 0, nil),
			wantScale: math.MinInt32, wantPosOffset: math.MaxInt32, wantPosLen: 1,
		},
		{
			name:      "side past the largest index would be downscaled, the newer point is kept",
			prev:      point(start, 0, math.MaxInt32, ones(100), 0, []uint64{1}),
			current:   point(start.Add(time.Second), 0, 0, nil, 10000, []uint64{1}),
			wantScale: 0, wantNegOffset: 10000, wantNegLen: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dest := pmetric.NewExponentialHistogramDataPoint()
			accumulateExponentialHistogramValues(tt.prev, tt.current, dest)

			require.Equal(t, tt.wantScale, dest.Scale())
			require.Equal(t, tt.wantPosOffset, dest.Positive().Offset())
			require.Equal(t, tt.wantPosLen, dest.Positive().BucketCounts().Len())
			require.Equal(t, tt.wantNegOffset, dest.Negative().Offset())
			require.Equal(t, tt.wantNegLen, dest.Negative().BucketCounts().Len())
			require.Equal(t, dest.Count(), dest.ZeroCount()+total(dest.Positive())+total(dest.Negative()))
		})
	}
}

func TestAccumulateExponentialHistogramZeroThresholds(t *testing.T) {
	appendDeltaNativeWithZeroThreshold := func(startTs, ts time.Time, scale, posOff int32, pos []uint64, negOff int32, neg []uint64,
		zeroCount, count uint64, sum, zeroThreshold float64, metrics pmetric.MetricSlice,
	) pmetric.Metric {
		metric := metrics.AppendEmpty()
		metric.SetName("test_native_hist_zero_threshold")
		metric.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := metric.ExponentialHistogram().DataPoints().AppendEmpty()
		dp.SetScale(scale)
		dp.Positive().SetOffset(posOff)
		dp.Positive().BucketCounts().FromRaw(pos)
		dp.Negative().SetOffset(negOff)
		dp.Negative().BucketCounts().FromRaw(neg)
		dp.SetZeroCount(zeroCount)
		dp.SetCount(count)
		dp.SetZeroThreshold(zeroThreshold)
		dp.SetSum(sum)
		dp.Attributes().PutStr("label_1", "1")
		dp.Attributes().PutStr("label_2", "2")
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(startTs))
		dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
		return metric
	}

	t.Run("MergeWithHigherZeroThreshold", func(t *testing.T) {
		// Test merging two histograms where one has a higher zero threshold
		// Some buckets from the histogram with lower threshold should be moved to zero count
		startTs := time.Now().Add(-6 * time.Second)
		ts1 := time.Now().Add(-5 * time.Second)
		ts2 := time.Now().Add(-4 * time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		// First histogram: scale=0, offset=0, zeroThreshold=0.5, buckets representing ranges [1,2), [2,4), [4,8)
		// Bucket 0: [2^0, 2^1) = [1,2), count=2
		// Bucket 1: [2^1, 2^2) = [2,4), count=3
		// Bucket 2: [2^2, 2^3) = [4,8), count=1
		appendDeltaNativeWithZeroThreshold(startTs, ts1, 0, 0, []uint64{2, 3, 1}, 0, nil, 1, 7, 15.0, 0.5, ilm.Metrics())

		// Second histogram: scale=0, offset=0, zeroThreshold=3.0, buckets representing same ranges
		// With new zero threshold of 3.0, bucket 0 [1,2) should be moved to zero count
		// Only buckets [2,4) and [4,8) should remain
		m2 := appendDeltaNativeWithZeroThreshold(ts1, ts2, 0, 0, []uint64{1, 2, 4}, 0, nil, 2, 9, 20.0, 3.0, ilm.Metrics())

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(rm)
		require.Equal(t, 2, n)

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.ExponentialHistogram().DataPoints().At(0).Attributes(), pcommon.NewMap())
		got, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		// Expect zero threshold to be the maximum (3.0)
		require.InDelta(t, 3.0, dp.ZeroThreshold(), 1e-12)

		// Zero count should include original zero counts plus bucket 0 from first histogram
		// Original zero counts: 1 + 2 = 3, plus bucket 0 from first histogram: 2
		require.Equal(t, uint64(3+2), dp.ZeroCount())

		// After filtering first histogram: offset=1, counts=[3,1] (bucket 0 removed)
		// Second histogram: offset=0, counts=[1,2,4]
		// Merged result: offset=0, counts=[1, 3+2, 1+4] = [1, 5, 5]
		require.Equal(t, int32(0), dp.Positive().Offset())
		require.Equal(t, 3, dp.Positive().BucketCounts().Len())
		require.Equal(t, uint64(1), dp.Positive().BucketCounts().At(0)) // bucket 0: [1,2) from second histogram
		require.Equal(t, uint64(5), dp.Positive().BucketCounts().At(1)) // bucket 1: [2,4) = 3+2
		require.Equal(t, uint64(5), dp.Positive().BucketCounts().At(2)) // bucket 2: [4,8) = 1+4

		// Total count should remain the same
		require.Equal(t, uint64(16), dp.Count())

		// Sum should be sum of both histograms
		require.InDelta(t, 35.0, dp.Sum(), 1e-12)
	})

	t.Run("MergeSameZeroThreshold", func(t *testing.T) {
		// Test merging two histograms with the same zero threshold
		// No buckets should be moved to zero count
		startTs := time.Now().Add(-6 * time.Second)
		ts1 := time.Now().Add(-5 * time.Second)
		ts2 := time.Now().Add(-4 * time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		appendDeltaNativeWithZeroThreshold(startTs, ts1, 0, 0, []uint64{2, 3}, 0, nil, 1, 6, 10.0, 1.0, ilm.Metrics())
		m2 := appendDeltaNativeWithZeroThreshold(ts1, ts2, 0, 0, []uint64{1, 2}, 0, nil, 2, 5, 8.0, 1.0, ilm.Metrics())

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(rm)
		require.Equal(t, 2, n)

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.ExponentialHistogram().DataPoints().At(0).Attributes(), pcommon.NewMap())
		got, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		// Zero threshold should remain 1.0
		require.InDelta(t, 1.0, dp.ZeroThreshold(), 1e-12)

		// Zero count should just be the sum of original zero counts
		require.Equal(t, uint64(1+2), dp.ZeroCount())

		// Positive buckets should be merged normally
		require.Equal(t, int32(0), dp.Positive().Offset())
		require.Equal(t, 2, dp.Positive().BucketCounts().Len())
		require.Equal(t, uint64(3), dp.Positive().BucketCounts().At(0)) // 2+1
		require.Equal(t, uint64(5), dp.Positive().BucketCounts().At(1)) // 3+2

		// Total count
		require.Equal(t, uint64(11), dp.Count())

		// Sum
		require.InDelta(t, 18.0, dp.Sum(), 1e-12)
	})

	t.Run("AllBucketsMovedToZeroCount", func(t *testing.T) {
		// Test case where all buckets from one histogram get moved to zero count
		startTs := time.Now().Add(-6 * time.Second)
		ts1 := time.Now().Add(-5 * time.Second)
		ts2 := time.Now().Add(-4 * time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		// First histogram: small buckets, zero threshold = 0.1
		// Buckets: [1,2), [2,4) with counts [3, 2]
		appendDeltaNativeWithZeroThreshold(startTs, ts1, 0, 0, []uint64{3, 2}, 0, nil, 1, 6, 5.0, 0.1, ilm.Metrics())

		// Second histogram: higher zero threshold = 10.0, which is greater than all bucket upper bounds from first histogram
		// Buckets: [4,8), [8,16) with counts [1, 1]
		m2 := appendDeltaNativeWithZeroThreshold(ts1, ts2, 0, 2, []uint64{1, 1}, 0, nil, 5, 7, 12.0, 10.0, ilm.Metrics())

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(rm)
		require.Equal(t, 2, n)

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.ExponentialHistogram().DataPoints().At(0).Attributes(), pcommon.NewMap())
		got, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		// Zero threshold should be 10.0
		require.InDelta(t, 10.0, dp.ZeroThreshold(), 1e-12)

		// Zero count should include all buckets from first histogram plus original zero counts
		// Original zero counts: 1 + 5 = 6, plus all buckets from first histogram: 3 + 2 = 5
		require.Equal(t, uint64(6+5), dp.ZeroCount())

		// Positive buckets should only include buckets from second histogram that weren't filtered
		require.Equal(t, int32(2), dp.Positive().Offset())
		require.Equal(t, 2, dp.Positive().BucketCounts().Len())
		require.Equal(t, uint64(1), dp.Positive().BucketCounts().At(0)) // bucket 2: [4,8)
		require.Equal(t, uint64(1), dp.Positive().BucketCounts().At(1)) // bucket 3: [8,16)

		// Total count
		require.Equal(t, uint64(13), dp.Count())

		// Sum
		require.InDelta(t, 17.0, dp.Sum(), 1e-12)
	})

	t.Run("LowerZeroThresholdHasNoBuckets", func(t *testing.T) {
		// Test edge case where histogram with lower zero threshold has no positive buckets
		startTs := time.Now().Add(-6 * time.Second)
		ts1 := time.Now().Add(-5 * time.Second)
		ts2 := time.Now().Add(-4 * time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		// First histogram: only zero count, no positive buckets
		appendDeltaNativeWithZeroThreshold(startTs, ts1, 0, 0, nil, 0, nil, 5, 5, 0.0, 0.1, ilm.Metrics())

		// Second histogram: has buckets, higher zero threshold
		m2 := appendDeltaNativeWithZeroThreshold(ts1, ts2, 0, 1, []uint64{2, 3}, 0, nil, 3, 8, 15.0, 2.0, ilm.Metrics())

		a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)
		n := a.Accumulate(rm)
		require.Equal(t, 2, n)

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), m2.ExponentialHistogram().DataPoints().At(0).Attributes(), pcommon.NewMap())
		got, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		dp := got.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		// Zero threshold should be 2.0
		require.InDelta(t, 2.0, dp.ZeroThreshold(), 1e-12)

		// Zero count should be sum of original zero counts
		require.Equal(t, uint64(5+3), dp.ZeroCount())

		// Positive buckets should be from second histogram only
		require.Equal(t, int32(1), dp.Positive().Offset())
		require.Equal(t, 2, dp.Positive().BucketCounts().Len())
		require.Equal(t, uint64(2), dp.Positive().BucketCounts().At(0))
		require.Equal(t, uint64(3), dp.Positive().BucketCounts().At(1))

		// Total count
		require.Equal(t, uint64(13), dp.Count())

		// Sum
		require.InDelta(t, 15.0, dp.Sum(), 1e-12)
	})
}

func TestTimeseriesSignatureNotMutating(t *testing.T) {
	attrs := pcommon.NewMap()
	attrs.PutStr("label_2", "2")
	attrs.PutStr("label_1", "1")
	origAttrs := pcommon.NewMap()
	attrs.CopyTo(origAttrs)
	timeseriesSignature("test_il", "1.0.0", "http://test.com", attrs, pmetric.NewMetric(), attrs, pcommon.NewMap())
	require.Equal(t, origAttrs, attrs) // make sure attrs are not mutated
}

func TestTimeseriesSignatureUnambiguous(t *testing.T) {
	type series struct {
		name                             string
		metricType                       pmetric.MetricType
		scopeName, scopeVersion          string
		scopeAttrs, attrs, resourceAttrs map[string]any
	}
	signature := func(t *testing.T, s series) string {
		metric := pmetric.NewMetric()
		metric.SetName(s.name)
		switch s.metricType {
		case pmetric.MetricTypeSum:
			metric.SetEmptySum()
		default:
			metric.SetEmptyGauge()
		}
		scopeAttrs, attrs, resourceAttrs := pcommon.NewMap(), pcommon.NewMap(), pcommon.NewMap()
		require.NoError(t, scopeAttrs.FromRaw(s.scopeAttrs))
		require.NoError(t, attrs.FromRaw(s.attrs))
		require.NoError(t, resourceAttrs.FromRaw(s.resourceAttrs))
		return timeseriesSignature(s.scopeName, s.scopeVersion, "", scopeAttrs, metric, attrs, resourceAttrs)
	}

	tests := []struct {
		name string
		a, b series
	}{
		{
			name: "metric name and attribute value spanning the type",
			a:    series{name: "a", metricType: pmetric.MetricTypeGauge, scopeName: "s", scopeVersion: "v", attrs: map[string]any{"k": "v*Sum*s*v*"}},
			b:    series{name: "a*Gauge*s*v**k*v", metricType: pmetric.MetricTypeSum, scopeName: "s", scopeVersion: "v"},
		},
		{
			name: "scope name and scope version",
			a:    series{name: "a", scopeName: "s*v"},
			b:    series{name: "a", scopeName: "s", scopeVersion: "v*"},
		},
		{
			name: "attribute key and value containing the separator",
			a:    series{name: "a", attrs: map[string]any{"k*1": "2"}},
			b:    series{name: "a", attrs: map[string]any{"k": "1*2"}},
		},
		{
			name: "attribute key and value boundary",
			a:    series{name: "a", attrs: map[string]any{"ab": "c"}},
			b:    series{name: "a", attrs: map[string]any{"a": "bc"}},
		},
		{
			name: "one attribute and two attributes",
			a:    series{name: "a", attrs: map[string]any{"k1": "1*k2*2"}},
			b:    series{name: "a", attrs: map[string]any{"k1": "1", "k2": "2"}},
		},
		{
			name: "scope attribute and metric attribute",
			a:    series{name: "a", scopeAttrs: map[string]any{"k": "1"}},
			b:    series{name: "a", attrs: map[string]any{"k": "1"}},
		},
		{
			name: "job label and instance label",
			a:    series{name: "a", resourceAttrs: map[string]any{"service.name": "j*instance*i"}},
			b:    series{name: "a", resourceAttrs: map[string]any{"service.name": "j", "service.instance.id": "i"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NotEqual(t, signature(t, tt.a), signature(t, tt.b))
		})
	}

	t.Run("attribute order does not matter", func(t *testing.T) {
		metric := pmetric.NewMetric()
		metric.SetName("a")
		metric.SetEmptyGauge()
		forward, reverse := pcommon.NewMap(), pcommon.NewMap()
		forward.PutStr("k1", "1")
		forward.PutStr("k2", "2")
		reverse.PutStr("k2", "2")
		reverse.PutStr("k1", "1")
		require.Equal(t,
			timeseriesSignature("s", "v", "", pcommon.NewMap(), metric, forward, pcommon.NewMap()),
			timeseriesSignature("s", "v", "", pcommon.NewMap(), metric, reverse, pcommon.NewMap()))
	})
}

func TestAccumulateSeparatorInMetricName(t *testing.T) {
	tests := []struct {
		metricType pmetric.MetricType
		fill       func(pmetric.Metric, pcommon.Timestamp)
	}{
		{
			metricType: pmetric.MetricTypeSum,
			fill: func(m pmetric.Metric, ts pcommon.Timestamp) {
				sum := m.SetEmptySum()
				sum.SetIsMonotonic(true)
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := sum.DataPoints().AppendEmpty()
				dp.SetIntValue(1)
				dp.SetTimestamp(ts)
			},
		},
		{
			metricType: pmetric.MetricTypeHistogram,
			fill: func(m pmetric.Metric, ts pcommon.Timestamp) {
				h := m.SetEmptyHistogram()
				h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := h.DataPoints().AppendEmpty()
				dp.SetCount(1)
				dp.SetTimestamp(ts)
			},
		},
		{
			metricType: pmetric.MetricTypeExponentialHistogram,
			fill: func(m pmetric.Metric, ts pcommon.Timestamp) {
				h := m.SetEmptyExponentialHistogram()
				h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := h.DataPoints().AppendEmpty()
				dp.SetCount(1)
				dp.SetTimestamp(ts)
			},
		},
		{
			metricType: pmetric.MetricTypeSummary,
			fill: func(m pmetric.Metric, ts pcommon.Timestamp) {
				dp := m.SetEmptySummary().DataPoints().AppendEmpty()
				dp.SetCount(1)
				dp.SetTimestamp(ts)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.metricType.String(), func(t *testing.T) {
			ts := pcommon.NewTimestampFromTime(time.Now())
			rm := pmetric.NewResourceMetrics()
			sm := rm.ScopeMetrics().AppendEmpty()
			sm.Scope().SetName("s")
			sm.Scope().SetVersion("v")

			// A gauge and a metric of another type whose name and attribute
			// values contain "*" are still two different time series.
			gauge := sm.Metrics().AppendEmpty()
			gauge.SetName("a")
			gaugeDP := gauge.SetEmptyGauge().DataPoints().AppendEmpty()
			gaugeDP.SetIntValue(1)
			gaugeDP.SetTimestamp(ts)
			gaugeDP.Attributes().PutStr("k", "v*"+tt.metricType.String()+"*s*v*")

			other := sm.Metrics().AppendEmpty()
			other.SetName("a*Gauge*s*v**k*v")
			tt.fill(other, ts)

			a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
			require.Equal(t, 2, a.Accumulate(rm))

			metrics, _, _, _, _, _, _ := a.Collect()
			require.Len(t, metrics, 2)
		})
	}
}

func TestAccumulateSeparatorInAttributeValue(t *testing.T) {
	ts := pcommon.NewTimestampFromTime(time.Now())
	rm := pmetric.NewResourceMetrics()
	gauge := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	gauge.SetName("a")
	dps := gauge.SetEmptyGauge().DataPoints()

	one := dps.AppendEmpty()
	one.SetIntValue(1)
	one.SetTimestamp(ts)
	one.Attributes().PutStr("k1", "1*k2*2")

	two := dps.AppendEmpty()
	two.SetIntValue(2)
	two.SetTimestamp(ts)
	two.Attributes().PutStr("k1", "1")
	two.Attributes().PutStr("k2", "2")

	a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
	require.Equal(t, 2, a.Accumulate(rm))

	metrics, _, _, _, _, _, _ := a.Collect()
	require.Len(t, metrics, 2)
}

func getMetricProperties(metric pmetric.Metric) (
	attributes pcommon.Map,
	ts time.Time,
	value float64,
	temporality pmetric.AggregationTemporality,
	isMonotonic bool,
) {
	switch metric.Type() {
	case pmetric.MetricTypeGauge:
		attributes = metric.Gauge().DataPoints().At(0).Attributes()
		ts = metric.Gauge().DataPoints().At(0).Timestamp().AsTime()
		dp := metric.Gauge().DataPoints().At(0)
		switch dp.ValueType() {
		case pmetric.NumberDataPointValueTypeInt:
			value = float64(dp.IntValue())
		case pmetric.NumberDataPointValueTypeDouble:
			value = dp.DoubleValue()
		}
		temporality = pmetric.AggregationTemporalityUnspecified
		isMonotonic = false
	case pmetric.MetricTypeSum:
		attributes = metric.Sum().DataPoints().At(0).Attributes()
		ts = metric.Sum().DataPoints().At(0).Timestamp().AsTime()
		dp := metric.Sum().DataPoints().At(0)
		switch dp.ValueType() {
		case pmetric.NumberDataPointValueTypeInt:
			value = float64(dp.IntValue())
		case pmetric.NumberDataPointValueTypeDouble:
			value = dp.DoubleValue()
		}
		temporality = metric.Sum().AggregationTemporality()
		isMonotonic = metric.Sum().IsMonotonic()
	case pmetric.MetricTypeHistogram:
		attributes = metric.Histogram().DataPoints().At(0).Attributes()
		ts = metric.Histogram().DataPoints().At(0).Timestamp().AsTime()
		value = metric.Histogram().DataPoints().At(0).Sum()
		temporality = metric.Histogram().AggregationTemporality()
		isMonotonic = true
	case pmetric.MetricTypeSummary:
		attributes = metric.Summary().DataPoints().At(0).Attributes()
		ts = metric.Summary().DataPoints().At(0).Timestamp().AsTime()
		value = metric.Summary().DataPoints().At(0).Sum()
	default:
		log.Panicf("Invalid data type %s", metric.Type().String())
	}

	return attributes, ts, value, temporality, isMonotonic
}

func TestAccumulateSum_RefusedNonMonotonicDelta_Logging(t *testing.T) {
	// Setup logger to capture log entries
	observedZapCore, observedLogs := observer.New(zap.DebugLevel)
	logger := zap.New(observedZapCore)

	accumulator := &lastValueAccumulator{
		logger:           logger,
		metricExpiration: 5 * time.Minute,
	}

	// Create non-monotonic delta sum (will be refused)
	metric := pmetric.NewMetric()
	metric.SetName("test_refused_metric")
	sum := metric.SetEmptySum()
	sum.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	sum.SetIsMonotonic(false)

	// Add 2 data points
	for range 2 {
		dp := sum.DataPoints().AppendEmpty()
		dp.SetDoubleValue(42.0)
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	}

	// Call accumulateSum - should refuse and log
	result := accumulator.accumulateSum(metric, "test", "", "", pcommon.NewMap(), pcommon.NewMap(), time.Now(), 0)
	require.Equal(t, 0, result)

	// Verify debug log was written
	logs := observedLogs.All()
	require.Len(t, logs, 1, "Expected exactly one debug log entry")

	logEntry := logs[0]
	require.Equal(t, zap.DebugLevel, logEntry.Level)
	require.Equal(t, "refusing non-monotonic delta sum metric", logEntry.Message)

	// Verify log fields
	fields := logEntry.Context
	require.Len(t, fields, 3, "Expected 3 log fields")

	fieldMap := make(map[string]any)
	for _, field := range fields {
		switch field.Type {
		case zapcore.StringType:
			fieldMap[field.Key] = field.String
		case zapcore.Int64Type:
			fieldMap[field.Key] = field.Integer
		default:
			fieldMap[field.Key] = field.Interface
		}
	}

	require.Equal(t, "test_refused_metric", fieldMap["metric_name"])
	require.Equal(t, "non-monotonic sum with delta aggregation temporality is not supported", fieldMap["reason"])
	require.Equal(t, int64(2), fieldMap["data_points_refused"])
}

// A scrape that drops several series of one metric sends a staleness marker
// for each of them in the same batch. Every marker has to remove its own
// series, and the live points of the same metric have to be stored whatever
// their position relative to the markers.
func TestAccumulateStalenessMarkersAmongSeveralPoints(t *testing.T) {
	stale := pmetric.DefaultDataPointFlags.WithNoRecordedValue(true)
	tests := []struct {
		name   string
		metric func(pmetric.MetricSlice) pmetric.Metric
		point  func(m pmetric.Metric, series string, ts time.Time, isStale bool)
	}{
		{
			name: "Gauge",
			metric: func(ms pmetric.MetricSlice) pmetric.Metric {
				m := ms.AppendEmpty()
				m.SetName("test_metric")
				m.SetEmptyGauge()
				return m
			},
			point: func(m pmetric.Metric, series string, ts time.Time, isStale bool) {
				dp := m.Gauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(1)
				dp.Attributes().PutStr("series", series)
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if isStale {
					dp.SetFlags(stale)
				}
			},
		},
		{
			name: "Sum",
			metric: func(ms pmetric.MetricSlice) pmetric.Metric {
				m := ms.AppendEmpty()
				m.SetName("test_metric")
				m.SetEmptySum().SetIsMonotonic(true)
				m.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				return m
			},
			point: func(m pmetric.Metric, series string, ts time.Time, isStale bool) {
				dp := m.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(1)
				dp.Attributes().PutStr("series", series)
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if isStale {
					dp.SetFlags(stale)
				}
			},
		},
		{
			name: "Summary",
			metric: func(ms pmetric.MetricSlice) pmetric.Metric {
				m := ms.AppendEmpty()
				m.SetName("test_metric")
				m.SetEmptySummary()
				return m
			},
			point: func(m pmetric.Metric, series string, ts time.Time, isStale bool) {
				dp := m.Summary().DataPoints().AppendEmpty()
				dp.SetCount(1)
				dp.SetSum(1)
				dp.Attributes().PutStr("series", series)
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if isStale {
					dp.SetFlags(stale)
				}
			},
		},
		{
			name: "Histogram",
			metric: func(ms pmetric.MetricSlice) pmetric.Metric {
				m := ms.AppendEmpty()
				m.SetName("test_metric")
				m.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				return m
			},
			point: func(m pmetric.Metric, series string, ts time.Time, isStale bool) {
				dp := m.Histogram().DataPoints().AppendEmpty()
				dp.BucketCounts().FromRaw([]uint64{1, 0})
				dp.ExplicitBounds().FromRaw([]float64{1})
				dp.SetCount(1)
				dp.SetSum(1)
				dp.Attributes().PutStr("series", series)
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if isStale {
					dp.SetFlags(stale)
				}
			},
		},
		{
			name: "ExponentialHistogram",
			metric: func(ms pmetric.MetricSlice) pmetric.Metric {
				m := ms.AppendEmpty()
				m.SetName("test_metric")
				m.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				return m
			},
			point: func(m pmetric.Metric, series string, ts time.Time, isStale bool) {
				dp := m.ExponentialHistogram().DataPoints().AppendEmpty()
				dp.SetScale(0)
				dp.SetCount(1)
				dp.SetSum(1)
				dp.Positive().BucketCounts().FromRaw([]uint64{1})
				dp.Attributes().PutStr("series", series)
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if isStale {
					dp.SetFlags(stale)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts1 := time.Now().Add(-2 * time.Second)
			ts2 := time.Now().Add(-1 * time.Second)
			a := newAccumulator(zap.NewNop(), 1*time.Hour).(*lastValueAccumulator)

			first := pmetric.NewResourceMetrics()
			m := tt.metric(first.ScopeMetrics().AppendEmpty().Metrics())
			for _, series := range []string{"a", "b", "c"} {
				tt.point(m, series, ts1, false)
			}
			require.Equal(t, 3, a.Accumulate(first))

			// a and b disappeared from the target, c is still there. The two
			// markers come first, which is where a loop that stops at the first
			// marker loses both the second marker and the live point.
			second := pmetric.NewResourceMetrics()
			m = tt.metric(second.ScopeMetrics().AppendEmpty().Metrics())
			tt.point(m, "a", ts2, true)
			tt.point(m, "b", ts2, true)
			tt.point(m, "c", ts2, false)
			require.Equal(t, 1, a.Accumulate(second))

			kept := map[string]time.Time{}
			a.registeredMetrics.Range(func(_, value any) bool {
				labels, ts := firstPoint(value.(*accumulatedValue).value)
				series, _ := labels.Get("series")
				kept[series.Str()] = ts
				return true
			})
			require.Len(t, kept, 1, "only the live series is kept: %v", kept)
			require.Equal(t, ts2.UnixNano(), kept["c"].UnixNano())
		})
	}
}

// The attributes and timestamp of an accumulated metric, which holds a single
// data point whatever its type.
func firstPoint(m pmetric.Metric) (pcommon.Map, time.Time) {
	switch m.Type() {
	case pmetric.MetricTypeGauge:
		dp := m.Gauge().DataPoints().At(0)
		return dp.Attributes(), dp.Timestamp().AsTime()
	case pmetric.MetricTypeSum:
		dp := m.Sum().DataPoints().At(0)
		return dp.Attributes(), dp.Timestamp().AsTime()
	case pmetric.MetricTypeSummary:
		dp := m.Summary().DataPoints().At(0)
		return dp.Attributes(), dp.Timestamp().AsTime()
	case pmetric.MetricTypeHistogram:
		dp := m.Histogram().DataPoints().At(0)
		return dp.Attributes(), dp.Timestamp().AsTime()
	case pmetric.MetricTypeExponentialHistogram:
		dp := m.ExponentialHistogram().DataPoints().At(0)
		return dp.Attributes(), dp.Timestamp().AsTime()
	}
	panic("unexpected metric type " + m.Type().String())
}

func testTraceID(b byte) pcommon.TraceID {
	var id pcommon.TraceID
	id[15] = b
	return id
}

func testSpanID(b byte) pcommon.SpanID {
	var id pcommon.SpanID
	id[7] = b
	return id
}

func appendDoubleExemplar(slice pmetric.ExemplarSlice, ts time.Time, val float64, id byte, attrVal string) {
	ex := slice.AppendEmpty()
	ex.SetTimestamp(pcommon.NewTimestampFromTime(ts))
	ex.SetDoubleValue(val)
	ex.SetTraceID(testTraceID(id))
	ex.SetSpanID(testSpanID(id))
	if attrVal != "" {
		ex.FilteredAttributes().PutStr("k", attrVal)
	}
}

func appendIntExemplar(slice pmetric.ExemplarSlice, ts time.Time, val int64, id byte, attrVal string) {
	ex := slice.AppendEmpty()
	ex.SetTimestamp(pcommon.NewTimestampFromTime(ts))
	ex.SetIntValue(val)
	ex.SetTraceID(testTraceID(id))
	ex.SetSpanID(testSpanID(id))
	if attrVal != "" {
		ex.FilteredAttributes().PutStr("k", attrVal)
	}
}

func TestAccumulateDeltaToCumulativeHistogramExemplars(t *testing.T) {
	newDeltaHistogram := func(startTs, ts time.Time, bounds []float64, counts []uint64, metrics pmetric.MetricSlice) pmetric.HistogramDataPoint {
		metric := metrics.AppendEmpty()
		metric.SetName("test_hist_exemplars")
		metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := metric.Histogram().DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw(bounds)
		dp.BucketCounts().FromRaw(counts)
		var total uint64
		for _, c := range counts {
			total += c
		}
		dp.SetCount(total)
		dp.SetSum(10.0)
		dp.Attributes().PutStr("label_1", "1")
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(startTs))
		dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
		return dp
	}

	t.Run("AlignedMergeRetainsLatestPerBucket", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0 := base
		t1 := base.Add(time.Second)
		t2 := base.Add(2 * time.Second)
		bounds := []float64{0.1, 0.5, 1.0, 10.0}

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaHistogram(t0, t1, bounds, []uint64{1, 1, 1, 0, 0}, ilm.Metrics())
		// Bucket 0 (<=0.1): will be replaced by newer exemplar in dp2
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 0.05, 1, "b0-old")
		// Bucket 1 ((0.1, 0.5]): inclusive upper bound 0.5, preserved because dp2 has none in bucket 1
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(200*time.Millisecond), 0.5, 2, "b1-kept")
		// Bucket 2 ((0.5, 1.0]): int exemplar, preserved because dp2 has none in bucket 2
		appendIntExemplar(dp1.Exemplars(), t0.Add(300*time.Millisecond), 1, 3, "b2-int")

		dp2 := newDeltaHistogram(t1, t2, bounds, []uint64{1, 0, 0, 0, 1}, ilm.Metrics())
		// Bucket 0 (<=0.1): later timestamp replaces dp1's bucket 0 exemplar
		appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), 0.08, 4, "b0-new")
		// +Inf bucket (>10.0): added from dp2
		appendDoubleExemplar(dp2.Exemplars(), t1.Add(200*time.Millisecond), 15.0, 5, "inf-new")

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, 4, got.Exemplars().Len())

		// Bucket 0: dp2's exemplar replaced dp1's
		ex0 := got.Exemplars().At(0)
		require.Equal(t, pmetric.ExemplarValueTypeDouble, ex0.ValueType())
		require.Equal(t, 0.08, ex0.DoubleValue())
		require.Equal(t, testTraceID(4), ex0.TraceID())
		require.Equal(t, testSpanID(4), ex0.SpanID())
		require.Equal(t, pcommon.NewTimestampFromTime(t1.Add(100*time.Millisecond)), ex0.Timestamp())
		attr0, ok := ex0.FilteredAttributes().Get("k")
		require.True(t, ok)
		require.Equal(t, "b0-new", attr0.Str())

		// Bucket 1: dp1's exemplar preserved on inclusive upper bound
		ex1 := got.Exemplars().At(1)
		require.Equal(t, 0.5, ex1.DoubleValue())
		require.Equal(t, testTraceID(2), ex1.TraceID())
		attr1, ok := ex1.FilteredAttributes().Get("k")
		require.True(t, ok)
		require.Equal(t, "b1-kept", attr1.Str())

		// Bucket 2: dp1's int exemplar preserved with IntValue type
		ex2 := got.Exemplars().At(2)
		require.Equal(t, pmetric.ExemplarValueTypeInt, ex2.ValueType())
		require.Equal(t, int64(1), ex2.IntValue())
		require.Equal(t, testTraceID(3), ex2.TraceID())

		// +Inf bucket: dp2's exemplar
		ex3 := got.Exemplars().At(3)
		require.Equal(t, 15.0, ex3.DoubleValue())
		require.Equal(t, testTraceID(5), ex3.TraceID())

		// Input datapoints must remain untouched
		require.Equal(t, 3, dp1.Exemplars().Len())
		require.Equal(t, 2, dp2.Exemplars().Len())
	})

	t.Run("AlignedMergeRespectsExemplarTimestampOrderAndTies", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)
		bounds := []float64{1.0, 5.0}

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaHistogram(t0, t1, bounds, []uint64{1, 1, 0}, ilm.Metrics())
		// Bucket 0: dp1 has a LATER exemplar timestamp than dp2
		appendDoubleExemplar(dp1.Exemplars(), t1.Add(500*time.Millisecond), 0.2, 1, "later-from-dp1")
		// Bucket 1: equal timestamp with dp2 -> dp2 (newer) should win
		tieTs := t1.Add(200 * time.Millisecond)
		appendDoubleExemplar(dp1.Exemplars(), tieTs, 2.0, 2, "tie-from-dp1")

		dp2 := newDeltaHistogram(t1, t2, bounds, []uint64{1, 1, 0}, ilm.Metrics())
		appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), 0.3, 3, "earlier-from-dp2")
		appendDoubleExemplar(dp2.Exemplars(), tieTs, 3.0, 4, "tie-from-dp2")

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, 2, got.Exemplars().Len())
		require.Equal(t, testTraceID(1), got.Exemplars().At(0).TraceID())
		require.Equal(t, testTraceID(4), got.Exemplars().At(1).TraceID())
	})

	t.Run("AlignedMergePreservesOlderWhenNewerHasNoExemplars", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)
		bounds := []float64{1.0, 5.0}

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaHistogram(t0, t1, bounds, []uint64{1, 0, 1}, ilm.Metrics())
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 0.5, 1, "")
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(200*time.Millisecond), 9.0, 2, "")

		dp2 := newDeltaHistogram(t1, t2, bounds, []uint64{1, 0, 0}, ilm.Metrics())

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, 2, got.Exemplars().Len())
		require.Equal(t, testTraceID(1), got.Exemplars().At(0).TraceID())
		require.Equal(t, testTraceID(2), got.Exemplars().At(1).TraceID())
	})

	t.Run("AlignedMergeBoundedAcrossManyMerges", func(t *testing.T) {
		base := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
		bounds := []float64{0.1, 0.5, 1.0, 10.0}
		vals := []float64{0.05, 0.3, 0.8, 5.0, 20.0}

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		const merges = 25
		var lastDP pmetric.HistogramDataPoint
		for i := range merges {
			start := base.Add(time.Duration(i) * time.Second)
			end := start.Add(time.Second)
			dp := newDeltaHistogram(start, end, bounds, []uint64{1, 1, 1, 1, 1}, ilm.Metrics())
			for j, v := range vals {
				appendDoubleExemplar(dp.Exemplars(), start.Add(time.Duration(j+1)*time.Millisecond), v, byte(i+1), "")
			}
			lastDP = dp
		}

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, merges, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), lastDP.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, len(bounds)+1, got.Exemplars().Len())
		for i := range len(bounds) + 1 {
			require.Equal(t, testTraceID(merges), got.Exemplars().At(i).TraceID())
		}
	})

	t.Run("AlignedMergeEmptyExplicitBounds", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaHistogram(t0, t1, nil, []uint64{1}, ilm.Metrics())
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 3.0, 1, "")
		dp2 := newDeltaHistogram(t1, t2, nil, []uint64{1}, ilm.Metrics())
		appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), 7.0, 2, "")

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, 1, got.Exemplars().Len())
		require.Equal(t, 7.0, got.Exemplars().At(0).DoubleValue())
		require.Equal(t, testTraceID(2), got.Exemplars().At(0).TraceID())
	})

	t.Run("AlignedMergeUnsortedExplicitBoundsDoesNotMutateInput", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)
		unsorted := []float64{10.0, 0.5, 1.0}

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaHistogram(t0, t1, slices.Clone(unsorted), []uint64{1, 1, 1, 0}, ilm.Metrics())
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 0.2, 1, "")
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(200*time.Millisecond), 0.8, 2, "")

		dp2 := newDeltaHistogram(t1, t2, slices.Clone(unsorted), []uint64{1, 0, 0, 0}, ilm.Metrics())
		appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), 0.4, 3, "")

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		// Must not mutate input explicit bounds order
		require.Equal(t, unsorted, dp2.ExplicitBounds().AsRaw())

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, 2, got.Exemplars().Len())
		require.Equal(t, testTraceID(3), got.Exemplars().At(0).TraceID())
		require.Equal(t, testTraceID(2), got.Exemplars().At(1).TraceID())
	})

	t.Run("AlignedMergeBoundsChangedCopiesOnlyNewer", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaHistogram(t0, t1, []float64{0.1, 0.5, 1.0}, []uint64{1, 1, 0, 0}, ilm.Metrics())
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 0.05, 1, "")
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(200*time.Millisecond), 0.4, 2, "")

		dp2 := newDeltaHistogram(t1, t2, []float64{0.1, 0.2, 1.0}, []uint64{1, 0, 0, 0}, ilm.Metrics())
		appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), 0.15, 3, "new-bounds")

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, 1, got.Exemplars().Len())
		require.Equal(t, 0.15, got.Exemplars().At(0).DoubleValue())
		require.Equal(t, testTraceID(3), got.Exemplars().At(0).TraceID())
	})

	t.Run("AlignedMergeBoundsChangedDiscardsOlderWhenNewerEmpty", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaHistogram(t0, t1, []float64{0.1, 0.5}, []uint64{1, 0, 0}, ilm.Metrics())
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 0.05, 1, "")

		dp2 := newDeltaHistogram(t1, t2, []float64{0.1, 0.2}, []uint64{1, 0, 0}, ilm.Metrics())

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, 0, got.Exemplars().Len())
	})

	t.Run("AlignedMergeSkipsNaNExemplars", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)
		bounds := []float64{1.0, 5.0}

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaHistogram(t0, t1, bounds, []uint64{0, 0, 1}, ilm.Metrics())
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 10.0, 1, "valid-inf")

		dp2 := newDeltaHistogram(t1, t2, bounds, []uint64{1, 0, 0}, ilm.Metrics())
		appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), math.NaN(), 2, "nan-exemplar")

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.Histogram().DataPoints().At(0)

		require.Equal(t, 1, got.Exemplars().Len())
		require.Equal(t, 10.0, got.Exemplars().At(0).DoubleValue())
		require.Equal(t, testTraceID(1), got.Exemplars().At(0).TraceID())
	})
}

func TestAccumulateDeltaToCumulativeExponentialHistogramExemplars(t *testing.T) {
	newDeltaExpHistogram := func(startTs, ts time.Time, scale int32, metrics pmetric.MetricSlice) pmetric.ExponentialHistogramDataPoint {
		metric := metrics.AppendEmpty()
		metric.SetName("test_exp_hist_exemplars")
		metric.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := metric.ExponentialHistogram().DataPoints().AppendEmpty()
		dp.SetScale(scale)
		dp.Positive().SetOffset(0)
		dp.Positive().BucketCounts().FromRaw([]uint64{1})
		dp.SetCount(1)
		dp.SetSum(1.5)
		dp.Attributes().PutStr("label_1", "1")
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(startTs))
		dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
		return dp
	}

	t.Run("AlignedMergePreservesBothUnderCap", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		dp1 := newDeltaExpHistogram(t0, t1, 2, ilm.Metrics())
		appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 1.5, 1, "e1")
		appendIntExemplar(dp1.Exemplars(), t0.Add(200*time.Millisecond), 2, 2, "e2")

		dp2 := newDeltaExpHistogram(t1, t2, 1, ilm.Metrics())
		appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), 3.5, 3, "e3")

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		require.Equal(t, 3, got.Exemplars().Len())
		require.Equal(t, testTraceID(1), got.Exemplars().At(0).TraceID())
		require.Equal(t, pmetric.ExemplarValueTypeInt, got.Exemplars().At(1).ValueType())
		require.Equal(t, int64(2), got.Exemplars().At(1).IntValue())
		require.Equal(t, testTraceID(3), got.Exemplars().At(2).TraceID())
		attr2, ok := got.Exemplars().At(2).FilteredAttributes().Get("k")
		require.True(t, ok)
		require.Equal(t, "e3", attr2.Str())
	})

	t.Run("AlignedMergePreservesOneSidedExemplars", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			onFirst     bool
			onSecond    bool
			wantTraceID byte
		}{
			{name: "OlderOnly", onFirst: true, onSecond: false, wantTraceID: 1},
			{name: "NewerOnly", onFirst: false, onSecond: true, wantTraceID: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
				t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)

				rm := pmetric.NewResourceMetrics()
				ilm := rm.ScopeMetrics().AppendEmpty()
				ilm.Scope().SetName("test")

				dp1 := newDeltaExpHistogram(t0, t1, 1, ilm.Metrics())
				if tc.onFirst {
					appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 1.2, 1, "")
				}
				dp2 := newDeltaExpHistogram(t1, t2, 1, ilm.Metrics())
				if tc.onSecond {
					appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), 2.4, 2, "")
				}

				a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
				require.Equal(t, 2, a.Accumulate(rm))

				sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
				raw, ok := a.registeredMetrics.Load(sig)
				require.True(t, ok)
				got := raw.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

				require.Equal(t, 1, got.Exemplars().Len())
				require.Equal(t, testTraceID(tc.wantTraceID), got.Exemplars().At(0).TraceID())
			})
		}
	})

	t.Run("AlignedMergeCapsAtMaxKeepingLatest", func(t *testing.T) {
		base := time.Now().Add(-time.Minute).Truncate(time.Millisecond)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		const (
			merges    = 6
			perMerge  = 4
			totalSent = merges * perMerge
		)
		var lastDP pmetric.ExponentialHistogramDataPoint
		seq := byte(0)
		for i := range merges {
			start := base.Add(time.Duration(i) * time.Second)
			end := start.Add(time.Second)
			dp := newDeltaExpHistogram(start, end, 1, ilm.Metrics())
			for j := range perMerge {
				seq++
				appendDoubleExemplar(dp.Exemplars(), start.Add(time.Duration(j+1)*100*time.Millisecond), float64(seq), seq, "")
			}
			lastDP = dp
		}

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, merges, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), lastDP.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		require.Equal(t, maxExponentialHistogramExemplars, got.Exemplars().Len())
		firstKept := byte(totalSent - maxExponentialHistogramExemplars + 1)
		for i := range maxExponentialHistogramExemplars {
			require.Equal(t, testTraceID(firstKept+byte(i)), got.Exemplars().At(i).TraceID())
		}
	})

	t.Run("AlignedMergeCapPrefersNewerOnTiedAndOutOfOrderTimestamps", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
		t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)

		rm := pmetric.NewResourceMetrics()
		ilm := rm.ScopeMetrics().AppendEmpty()
		ilm.Scope().SetName("test")

		tieTs := t1.Add(50 * time.Millisecond)
		dp1 := newDeltaExpHistogram(t0, t1, 1, ilm.Metrics())
		// 1 very late exemplar from dp1 (must survive) + 7 at tieTs
		appendDoubleExemplar(dp1.Exemplars(), t2.Add(500*time.Millisecond), 99.0, 100, "")
		for i := range 7 {
			appendDoubleExemplar(dp1.Exemplars(), tieTs, float64(i+1), byte(i+1), "")
		}

		dp2 := newDeltaExpHistogram(t1, t2, 1, ilm.Metrics())
		// 5 exemplars at tieTs from dp2 (newer -> must beat earlier dp1 ties)
		for i := range 5 {
			appendDoubleExemplar(dp2.Exemplars(), tieTs, float64(50+i), byte(50+i), "")
		}

		a := newAccumulator(zap.NewNop(), time.Hour).(*lastValueAccumulator)
		require.Equal(t, 2, a.Accumulate(rm))

		sig := timeseriesSignature(ilm.Scope().Name(), ilm.Scope().Version(), ilm.SchemaUrl(), ilm.Scope().Attributes(), ilm.Metrics().At(0), dp2.Attributes(), pcommon.NewMap())
		raw, ok := a.registeredMetrics.Load(sig)
		require.True(t, ok)
		got := raw.(*accumulatedValue).value.ExponentialHistogram().DataPoints().At(0)

		require.Equal(t, maxExponentialHistogramExemplars, got.Exemplars().Len())
		// 13 total: 12 at tieTs (dp1: 1..7, dp2: 50..54), 1 at t2+500ms (id 100).
		// Drop 3 oldest ties (dp1: 1, 2, 3), keep dp1: 4..7, dp2: 50..54, then id 100.
		wantIDs := []byte{4, 5, 6, 7, 50, 51, 52, 53, 54, 100}
		for i, wantID := range wantIDs {
			require.Equal(t, testTraceID(wantID), got.Exemplars().At(i).TraceID())
		}
	})
}
