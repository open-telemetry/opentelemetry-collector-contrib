// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package deltatorateprocessor

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/deltatorateprocessor/internal/metadata"
)

type testMetric struct {
	metricNames     []string
	metricValues    [][]float64
	metricIntValues [][]int64
	isDelta         []bool
	deltaSecond     int
	metricUnit      string
}

type deltaToRateTest struct {
	name       string
	metrics    []string
	inMetrics  pmetric.Metrics
	outMetrics pmetric.Metrics
}

var testCases = []deltaToRateTest{
	{
		name:    "delta_to_rate_expect_same",
		metrics: nil,
		inMetrics: generateSumMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{100}, {4}},
			isDelta:      []bool{true, true},
			deltaSecond:  120,
		}),
		outMetrics: generateSumMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{100}, {4}},
			isDelta:      []bool{true, true},
			deltaSecond:  120,
		}),
	},
	{
		name:    "delta_to_rate_one_positive",
		metrics: []string{"metric_1", "metric_2"},
		inMetrics: generateSumMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{120, 240, 360}, {360}},
			isDelta:      []bool{true, true},
			deltaSecond:  120,
		}),
		outMetrics: generateGaugeMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{1, 2, 3}, {3}},
		}),
	},
	{
		name:    "delta_to_rate_with_cumulative",
		metrics: []string{"metric_1", "metric_2"},
		inMetrics: generateSumMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{100}, {4}},
			isDelta:      []bool{false, false},
			deltaSecond:  120,
		}),
		outMetrics: generateSumMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{100}, {4}},
			isDelta:      []bool{false, false},
			deltaSecond:  120,
		}),
	},
	{
		name:    "delta_to_rate_expect_zero",
		metrics: []string{"metric_1", "metric_2"},
		inMetrics: generateSumMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{120, 240, 360}, {360}},
			isDelta:      []bool{true, true},
			deltaSecond:  0,
		}),
		outMetrics: generateGaugeMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{0, 0, 0}, {0}},
		}),
	},
	{
		name:    "int64-delta_to_rate_one_positive",
		metrics: []string{"metric_1", "metric_2"},
		inMetrics: generateSumMetrics(testMetric{
			metricNames:     []string{"metric_1", "metric_2"},
			metricIntValues: [][]int64{{120, 240, 360}, {360}},
			isDelta:         []bool{true, true},
			deltaSecond:     120,
		}),
		outMetrics: generateGaugeMetrics(testMetric{
			metricNames:  []string{"metric_1", "metric_2"},
			metricValues: [][]float64{{1, 2, 3}, {3}},
		}),
	},
	{
		name:    "delta_to_rate_with_unit",
		metrics: []string{"metric_1"},
		inMetrics: generateSumMetrics(testMetric{
			metricNames:  []string{"metric_1"},
			metricValues: [][]float64{{120}},
			isDelta:      []bool{true},
			deltaSecond:  120,
			metricUnit:   "By",
		}),
		outMetrics: generateGaugeMetrics(testMetric{
			metricNames:  []string{"metric_1"},
			metricValues: [][]float64{{1}},
			metricUnit:   "By/s",
		}),
	},
}

func TestCumulativeToDeltaProcessor(t *testing.T) {
	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			// next stores the results of the filter metric processor
			next := new(consumertest.MetricsSink)
			cfg := &Config{
				Metrics: test.metrics,
			}
			factory := NewFactory()
			mgp, err := factory.CreateMetrics(
				t.Context(),
				processortest.NewNopSettings(metadata.Type),
				cfg,
				next,
			)
			assert.NotNil(t, mgp)
			assert.NoError(t, err)

			caps := mgp.Capabilities()
			assert.True(t, caps.MutatesData)
			ctx := t.Context()
			require.NoError(t, mgp.Start(ctx, componenttest.NewNopHost()))

			cErr := mgp.ConsumeMetrics(t.Context(), test.inMetrics)
			assert.NoError(t, cErr)
			got := next.AllMetrics()

			require.Len(t, got, 1)
			require.Equal(t, test.outMetrics.ResourceMetrics().Len(), got[0].ResourceMetrics().Len())

			expectedMetrics := test.outMetrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
			actualMetrics := got[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()

			require.Equal(t, expectedMetrics.Len(), actualMetrics.Len())

			for i := 0; i < expectedMetrics.Len(); i++ {
				eM := expectedMetrics.At(i)
				aM := actualMetrics.At(i)

				require.Equal(t, eM.Name(), aM.Name())
				require.Equal(t, eM.Unit(), aM.Unit())

				if eM.Type() == pmetric.MetricTypeGauge {
					eDataPoints := eM.Gauge().DataPoints()
					aDataPoints := aM.Gauge().DataPoints()
					require.Equal(t, eDataPoints.Len(), aDataPoints.Len())

					for j := 0; j < eDataPoints.Len(); j++ {
						require.Equal(t, eDataPoints.At(j).DoubleValue(), aDataPoints.At(j).DoubleValue())
					}
				}

				if eM.Type() == pmetric.MetricTypeSum {
					eDataPoints := eM.Sum().DataPoints()
					aDataPoints := aM.Sum().DataPoints()

					require.Equal(t, eDataPoints.Len(), aDataPoints.Len())
					require.Equal(t, eM.Sum().AggregationTemporality(), aM.Sum().AggregationTemporality())

					for j := 0; j < eDataPoints.Len(); j++ {
						require.Equal(t, eDataPoints.At(j).DoubleValue(), aDataPoints.At(j).DoubleValue())
					}
				}
			}

			require.NoError(t, mgp.Shutdown(ctx))
		})
	}
}

func TestDeltaToRateNoRecordedValue(t *testing.T) {
	proc := newDeltaToRateProcessor(&Config{Metrics: []string{"requests"}}, zap.NewNop())
	md := pmetric.NewMetrics()
	metric := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("requests")
	sum := metric.SetEmptySum()
	sum.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)

	missing := sum.DataPoints().AppendEmpty()
	missing.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
	missing.SetTimestamp(42)
	missing.Attributes().PutStr("instance", "old")

	active := sum.DataPoints().AppendEmpty()
	active.SetStartTimestamp(42)
	active.SetTimestamp(42 + pcommon.Timestamp(2*time.Second))
	active.SetIntValue(10)

	_, err := proc.processMetrics(t.Context(), md)
	require.NoError(t, err)
	require.Equal(t, pmetric.MetricTypeGauge, metric.Type())
	points := metric.Gauge().DataPoints()
	require.Equal(t, 2, points.Len())
	assert.True(t, points.At(0).Flags().NoRecordedValue())
	assert.Equal(t, pmetric.NumberDataPointValueTypeEmpty, points.At(0).ValueType())
	assert.Equal(t, pcommon.Timestamp(42), points.At(0).Timestamp())
	assert.Equal(t, map[string]any{"instance": "old"}, points.At(0).Attributes().AsRaw())
	assert.InDelta(t, 5.0, points.At(1).DoubleValue(), 1e-9)
}

func TestDeltaToRateEmptyValueWithoutFlag(t *testing.T) {
	proc := newDeltaToRateProcessor(&Config{Metrics: []string{"requests"}}, zap.NewNop())
	md := generateSumMetrics(testMetric{metricNames: []string{"requests"}, isDelta: []bool{true}})
	md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().AppendEmpty()

	_, err := proc.processMetrics(t.Context(), md)
	require.Error(t, err)
	assert.True(t, consumererror.IsPermanent(err))
}

func generateSumMetrics(tm testMetric) pmetric.Metrics {
	md := pmetric.NewMetrics()
	now := time.Now()
	delta := time.Duration(tm.deltaSecond)

	rm := md.ResourceMetrics().AppendEmpty()
	ms := rm.ScopeMetrics().AppendEmpty().Metrics()
	for i, name := range tm.metricNames {
		m := ms.AppendEmpty()
		m.SetName(name)
		m.SetUnit(tm.metricUnit)
		sum := m.SetEmptySum()
		sum.SetIsMonotonic(true)

		if tm.isDelta[i] {
			sum.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		} else {
			sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		}

		if i < len(tm.metricValues) {
			for _, value := range tm.metricValues[i] {
				dp := m.Sum().DataPoints().AppendEmpty()
				dp.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
				dp.SetTimestamp(pcommon.NewTimestampFromTime(now.Add(delta * time.Second)))
				dp.SetDoubleValue(value)
			}
		}
		if i < len(tm.metricIntValues) {
			for _, value := range tm.metricIntValues[i] {
				dp := m.Sum().DataPoints().AppendEmpty()
				dp.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
				dp.SetTimestamp(pcommon.NewTimestampFromTime(now.Add(delta * time.Second)))
				dp.SetIntValue(value)
			}
		}
	}

	return md
}

func generateGaugeMetrics(tm testMetric) pmetric.Metrics {
	md := pmetric.NewMetrics()
	now := time.Now()

	rm := md.ResourceMetrics().AppendEmpty()
	ms := rm.ScopeMetrics().AppendEmpty().Metrics()
	for i, name := range tm.metricNames {
		m := ms.AppendEmpty()
		m.SetName(name)
		m.SetUnit(tm.metricUnit)
		dps := m.SetEmptyGauge().DataPoints()
		if i < len(tm.metricValues) {
			for _, value := range tm.metricValues[i] {
				dp := dps.AppendEmpty()
				dp.SetTimestamp(pcommon.NewTimestampFromTime(now.Add(120 * time.Second)))
				dp.SetDoubleValue(value)
			}
		}
		if i < len(tm.metricIntValues) {
			for _, value := range tm.metricIntValues[i] {
				dp := dps.AppendEmpty()
				dp.SetTimestamp(pcommon.NewTimestampFromTime(now.Add(120 * time.Second)))
				dp.SetIntValue(value)
			}
		}
	}

	return md
}
