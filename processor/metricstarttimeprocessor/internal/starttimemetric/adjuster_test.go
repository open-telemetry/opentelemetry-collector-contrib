// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package starttimemetric

import (
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/metricstarttimeprocessor/internal/testhelper"
)

var (
	tUnknown = testhelper.TimestampFromMs(0)
	t1       = testhelper.TimestampFromMs(1)
	t2       = testhelper.TimestampFromMs(2)
	t3       = testhelper.TimestampFromMs(3)
	t4       = testhelper.TimestampFromMs(4)
	t5       = testhelper.TimestampFromMs(5)

	bounds0  = []float64{1, 2, 4}
	percent0 = []float64{10, 50, 90}

	sum1                  = "sum1"
	sum2                  = "sum2"
	gauge1                = "gauge1"
	histogram1            = "histogram1"
	summary1              = "summary1"
	exponentialHistogram1 = "exponentialHistogram1"

	k1v1k2v2 = []*testhelper.KV{
		{Key: "k1", Value: "v1"},
		{Key: "k2", Value: "v2"},
	}
)

func TestStartTimeMetricMatch(t *testing.T) {
	startTime := tUnknown
	const currentTime = pcommon.Timestamp(126 * 1e9)
	const collectorStartTime = pcommon.Timestamp(129 * 1e9)
	const matchBuilderStartTime = 124

	tests := []struct {
		name                 string
		inputs               pmetric.Metrics
		startTimeMetricRegex *regexp.Regexp
		expectedStartTime    pcommon.Timestamp
	}{
		{
			name: "regexp_match_sum_metric",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("test_sum_metric", testhelper.DoublePoint(nil, startTime, currentTime, 16)),
				testhelper.HistogramMetric("test_histogram_metric", testhelper.HistogramPoint(nil, startTime, currentTime, []float64{1, 2}, []uint64{2, 3, 4})),
				testhelper.SummaryMetric("test_summary_metric", testhelper.SummaryPoint(nil, startTime, currentTime, 10, 100, []float64{10, 50, 90}, []float64{9, 15, 48})),
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.SumMetric("process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime+1)),
				testhelper.ExponentialHistogramMetric("test_exponential_histogram_metric", testhelper.ExponentialHistogramPointSimplified(nil, startTime, currentTime, 3, 1, -5, 3)),
			),
			startTimeMetricRegex: regexp.MustCompile("^.*_process_start_time_seconds$"),
			expectedStartTime:    timestampFromFloat64(matchBuilderStartTime),
		},
		{
			name: "match_default_sum_start_time_metric",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("test_sum_metric", testhelper.DoublePoint(nil, startTime, currentTime, 16)),
				testhelper.HistogramMetric("test_histogram_metric", testhelper.HistogramPoint(nil, startTime, currentTime, []float64{1, 2}, []uint64{2, 3, 4})),
				testhelper.SummaryMetric("test_summary_metric", testhelper.SummaryPoint(nil, startTime, currentTime, 10, 100, []float64{10, 50, 90}, []float64{9, 15, 48})),
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.SumMetric("process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime+1)),
				testhelper.ExponentialHistogramMetric("test_exponential_histogram_metric", testhelper.ExponentialHistogramPointSimplified(nil, startTime, currentTime, 3, 1, -5, 3)),
			),
			expectedStartTime: timestampFromFloat64(matchBuilderStartTime + 1),
		},
		{
			name: "regexp_match_gauge_metric",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("test_sum_metric", testhelper.DoublePoint(nil, startTime, currentTime, 16)),
				testhelper.HistogramMetric("test_histogram_metric", testhelper.HistogramPoint(nil, startTime, currentTime, []float64{1, 2}, []uint64{2, 3, 4})),
				testhelper.SummaryMetric("test_summary_metric", testhelper.SummaryPoint(nil, startTime, currentTime, 10, 100, []float64{10, 50, 90}, []float64{9, 15, 48})),
				testhelper.GaugeMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric("process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime+1)),
			),
			startTimeMetricRegex: regexp.MustCompile("^.*_process_start_time_seconds$"),
			expectedStartTime:    timestampFromFloat64(matchBuilderStartTime),
		},
		{
			name: "match_default_gauge_start_time_metric",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("test_sum_metric", testhelper.DoublePoint(nil, startTime, currentTime, 16)),
				testhelper.HistogramMetric("test_histogram_metric", testhelper.HistogramPoint(nil, startTime, currentTime, []float64{1, 2}, []uint64{2, 3, 4})),
				testhelper.SummaryMetric("test_summary_metric", testhelper.SummaryPoint(nil, startTime, currentTime, 10, 100, []float64{10, 50, 90}, []float64{9, 15, 48})),
				testhelper.GaugeMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric("process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime+1)),
			),
			expectedStartTime: timestampFromFloat64(matchBuilderStartTime + 1),
		},
		{
			name: "start time already set",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("test_sum_metric", testhelper.DoublePoint(nil, t1, currentTime, 16)),
				testhelper.HistogramMetric("test_histogram_metric", testhelper.HistogramPoint(nil, t1, currentTime, []float64{1, 2}, []uint64{2, 3, 4})),
				testhelper.SummaryMetric("test_summary_metric", testhelper.SummaryPoint(nil, t1, currentTime, 10, 100, []float64{10, 50, 90}, []float64{9, 15, 48})),
				testhelper.GaugeMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric("process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime+1)),
			),
			expectedStartTime: t1,
		},
		{
			name: "empty gauge start time metrics",
			inputs: testhelper.Metrics(
				testhelper.GaugeMetric("process_start_time_seconds"),
			),
			expectedStartTime: collectorStartTime,
		},
		{
			name: "empty sum start time metrics",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("process_start_time_seconds"),
			),
			expectedStartTime: collectorStartTime,
		},
		{
			name: "unsupported type start time metric",
			inputs: testhelper.Metrics(
				testhelper.HistogramMetric("process_start_time_seconds"),
			),
			expectedStartTime: collectorStartTime,
		},
		{
			name: "regexp_nomatch",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("subprocess_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
			),
			startTimeMetricRegex: regexp.MustCompile("^.+_process_start_time_seconds$"),
			expectedStartTime:    collectorStartTime,
		},
		{
			name: "nomatch_default_start_time_metric",
			inputs: testhelper.Metrics(
				testhelper.GaugeMetric("subprocess_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
			),
			expectedStartTime: collectorStartTime,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// To test that the adjuster is using the fallback correctly, override the fallback time to use
			// directly.
			approximateCollectorStartTime = collectorStartTime.AsTime()

			stma := NewAdjuster(componenttest.NewNopTelemetrySettings(), tt.startTimeMetricRegex, time.Minute)

			// We need to make sure the job and instance labels are set before the adjuster is used.
			pmetrics := tt.inputs
			pmetrics.ResourceMetrics().At(0).Resource().Attributes().PutStr("service.instance.id", "0")
			pmetrics.ResourceMetrics().At(0).Resource().Attributes().PutStr("service.name", "job")
			_, err := stma.AdjustMetrics(t.Context(), tt.inputs)
			assert.NoError(t, err)
			for i := 0; i < tt.inputs.ResourceMetrics().Len(); i++ {
				rm := tt.inputs.ResourceMetrics().At(i)
				for j := 0; j < rm.ScopeMetrics().Len(); j++ {
					ilm := rm.ScopeMetrics().At(j)
					for k := 0; k < ilm.Metrics().Len(); k++ {
						metric := ilm.Metrics().At(k)
						switch metric.Type() {
						case pmetric.MetricTypeSum:
							dps := metric.Sum().DataPoints()
							for l := 0; l < dps.Len(); l++ {
								assert.Equal(t, tt.expectedStartTime, dps.At(l).StartTimestamp())
							}
						case pmetric.MetricTypeSummary:
							dps := metric.Summary().DataPoints()
							for l := 0; l < dps.Len(); l++ {
								assert.Equal(t, tt.expectedStartTime, dps.At(l).StartTimestamp())
							}
						case pmetric.MetricTypeHistogram:
							dps := metric.Histogram().DataPoints()
							for l := 0; l < dps.Len(); l++ {
								assert.Equal(t, tt.expectedStartTime, dps.At(l).StartTimestamp())
							}
						case pmetric.MetricTypeExponentialHistogram:
							dps := metric.ExponentialHistogram().DataPoints()
							for l := 0; l < dps.Len(); l++ {
								assert.Equal(t, tt.expectedStartTime, dps.At(l).StartTimestamp())
							}
						case pmetric.MetricTypeEmpty, pmetric.MetricTypeGauge:
						}
					}
				}
			}
		})
	}
}

func TestStartTimeMetricFallback(t *testing.T) {
	startTime := tUnknown
	const currentTime = pcommon.Timestamp(126 * 1e9)
	mockStartTime := time.Now().Add(-10 * time.Hour)
	mockStartTimeSeconds := float64(mockStartTime.Unix())
	processStartTime := mockStartTime.Add(-10 * time.Hour)
	processStartTimeSeconds := float64(processStartTime.Unix())

	tests := []struct {
		name                 string
		inputs               pmetric.Metrics
		startTimeMetricRegex *regexp.Regexp
		expectedStartTime    pcommon.Timestamp
	}{
		{
			name: "regexp_match_metric_no_fallback",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("test_sum_metric", testhelper.DoublePoint(nil, startTime, currentTime, 16)),
				testhelper.HistogramMetric("test_histogram_metric", testhelper.HistogramPoint(nil, startTime, currentTime, []float64{1, 2}, []uint64{2, 3, 4})),
				testhelper.SummaryMetric("test_summary_metric", testhelper.SummaryPoint(nil, startTime, currentTime, 10, 100, []float64{10, 50, 90}, []float64{9, 15, 48})),
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, processStartTimeSeconds)),
				testhelper.SumMetric("process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, processStartTimeSeconds)),
				testhelper.ExponentialHistogramMetric("test_exponential_histogram_metric", testhelper.ExponentialHistogramPointSimplified(nil, startTime, currentTime, 3, 1, -5, 3)),
			),
			startTimeMetricRegex: regexp.MustCompile("^.*_process_start_time_seconds$"),
			expectedStartTime:    timestampFromFloat64(processStartTimeSeconds),
		},
		{
			name: "regexp_no_regex_match_metric_fallback",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("test_sum_metric", testhelper.DoublePoint(nil, startTime, currentTime, 16)),
				testhelper.HistogramMetric("test_histogram_metric", testhelper.HistogramPoint(nil, startTime, currentTime, []float64{1, 2}, []uint64{2, 3, 4})),
				testhelper.SummaryMetric("test_summary_metric", testhelper.SummaryPoint(nil, startTime, currentTime, 10, 100, []float64{10, 50, 90}, []float64{9, 15, 48})),
			),
			startTimeMetricRegex: regexp.MustCompile("^.*_process_start_time_seconds$"),
			expectedStartTime:    timestampFromFloat64(mockStartTimeSeconds),
		},
		{
			name: "match_no_match_metric_fallback",
			inputs: testhelper.Metrics(
				testhelper.SumMetric("test_sum_metric", testhelper.DoublePoint(nil, startTime, currentTime, 16)),
				testhelper.HistogramMetric("test_histogram_metric", testhelper.HistogramPoint(nil, startTime, currentTime, []float64{1, 2}, []uint64{2, 3, 4})),
				testhelper.SummaryMetric("test_summary_metric", testhelper.SummaryPoint(nil, startTime, currentTime, 10, 100, []float64{10, 50, 90}, []float64{9, 15, 48})),
			),
			expectedStartTime: timestampFromFloat64(mockStartTimeSeconds),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stma := NewAdjuster(componenttest.NewNopTelemetrySettings(), tt.startTimeMetricRegex, time.Minute)

			// To test that the adjuster is using the fallback correctly, override the fallback time to use
			// directly.
			approximateCollectorStartTime = mockStartTime

			// We need to make sure the job and instance labels are set before the adjuster is used.
			pmetrics := tt.inputs
			pmetrics.ResourceMetrics().At(0).Resource().Attributes().PutStr("service.instance.id", "0")
			pmetrics.ResourceMetrics().At(0).Resource().Attributes().PutStr("service.name", "job")
			_, err := stma.AdjustMetrics(t.Context(), tt.inputs)
			assert.NoError(t, err, tt.inputs)
			for i := 0; i < tt.inputs.ResourceMetrics().Len(); i++ {
				rm := tt.inputs.ResourceMetrics().At(i)
				for j := 0; j < rm.ScopeMetrics().Len(); j++ {
					ilm := rm.ScopeMetrics().At(j)
					for k := 0; k < ilm.Metrics().Len(); k++ {
						metric := ilm.Metrics().At(k)
						switch metric.Type() {
						case pmetric.MetricTypeSum:
							dps := metric.Sum().DataPoints()
							for l := 0; l < dps.Len(); l++ {
								assert.Equal(t, tt.expectedStartTime, dps.At(l).StartTimestamp())
							}
						case pmetric.MetricTypeSummary:
							dps := metric.Summary().DataPoints()
							for l := 0; l < dps.Len(); l++ {
								assert.Equal(t, tt.expectedStartTime, dps.At(l).StartTimestamp())
							}
						case pmetric.MetricTypeHistogram:
							dps := metric.Histogram().DataPoints()
							for l := 0; l < dps.Len(); l++ {
								assert.Equal(t, tt.expectedStartTime, dps.At(l).StartTimestamp())
							}
						case pmetric.MetricTypeExponentialHistogram:
							dps := metric.ExponentialHistogram().DataPoints()
							for l := 0; l < dps.Len(); l++ {
								assert.Equal(t, tt.expectedStartTime, dps.At(l).StartTimestamp())
							}
						case pmetric.MetricTypeEmpty, pmetric.MetricTypeGauge:
						}
					}
				}
			}
		})
	}
}

func TestMultiMetrics(t *testing.T) {
	startTime := tUnknown
	const currentTime = pcommon.Timestamp(126 * 1e9)
	const matchBuilderStartTime = 124
	matchedStartTimeStamp := timestampFromFloat64(matchBuilderStartTime)
	script := []*testhelper.MetricsAdjusterTest{
		{
			Description: "MultiMetrics: round 1 - combined round 1 of individual metrics",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric(gauge1, testhelper.DoublePoint(k1v1k2v2, t1, t1, 44)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, t1, t1, 44)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, t1, t1, 44)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, t1, t1, bounds0, []uint64{4, 2, 3, 7})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, t1, t1, 3, 1, 0, []uint64{}, -2, []uint64{4, 2, 3, 7})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, t1, t1, 10, 40, percent0, []float64{1, 5, 8})),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, matchedStartTimeStamp, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric(gauge1, testhelper.DoublePoint(k1v1k2v2, t1, t1, 44)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, matchedStartTimeStamp, t1, 44)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, matchedStartTimeStamp, t1, 44)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, matchedStartTimeStamp, t1, bounds0, []uint64{4, 2, 3, 7})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, matchedStartTimeStamp, t1, 3, 1, 0, []uint64{}, -2, []uint64{4, 2, 3, 7})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, matchedStartTimeStamp, t1, 10, 40, percent0, []float64{1, 5, 8})),
			),
		},
		{
			Description: "MultiMetrics: round 2 - combined round 2 of individual metrics",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric(gauge1, testhelper.DoublePoint(k1v1k2v2, t2, t2, 66)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, t2, t2, 66)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, t2, t2, 66)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, t2, t2, bounds0, []uint64{6, 3, 4, 8})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, t2, t2, 3, 1, 0, []uint64{}, -2, []uint64{6, 2, 3, 7})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, t2, t2, 15, 70, percent0, []float64{7, 44, 9})),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, matchedStartTimeStamp, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric(gauge1, testhelper.DoublePoint(k1v1k2v2, t2, t2, 66)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, matchedStartTimeStamp, t2, 66)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, matchedStartTimeStamp, t2, 66)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, matchedStartTimeStamp, t2, bounds0, []uint64{6, 3, 4, 8})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, matchedStartTimeStamp, t2, 3, 1, 0, []uint64{}, -2, []uint64{6, 2, 3, 7})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, matchedStartTimeStamp, t2, 15, 70, percent0, []float64{7, 44, 9})),
			),
		},
		{
			Description: "MultiMetrics: round 3 - combined round 3 of individual metrics (reset)",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric(gauge1, testhelper.DoublePoint(k1v1k2v2, t3, t3, 55)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, t3, t3, 55)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, t3, t3, 55)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, t3, t3, bounds0, []uint64{5, 3, 2, 7})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, t3, t3, 3, 1, 0, []uint64{}, -2, []uint64{5, 1, 2, 6})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, t3, t3, 12, 66, percent0, []float64{3, 22, 5})),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, matchedStartTimeStamp, currentTime, matchBuilderStartTime)),
				testhelper.GaugeMetric(gauge1, testhelper.DoublePoint(k1v1k2v2, t3, t3, 55)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, t2, t3, 55)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, t2, t3, 55)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, t2, t3, bounds0, []uint64{5, 3, 2, 7})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, t2, t3, 3, 1, 0, []uint64{}, -2, []uint64{5, 1, 2, 6})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, t2, t3, 12, 66, percent0, []float64{3, 22, 5})),
			),
		},
		{
			Description: "MultiMetrics: round 4 - combined round 4 of individual metrics (after reset)",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, t4, t4, 72)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, t4, t4, 72)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, t4, t4, bounds0, []uint64{7, 4, 2, 12})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, t4, t4, 3, 1, 0, []uint64{}, -2, []uint64{6, 2, 3, 7})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, t4, t4, 14, 96, percent0, []float64{9, 47, 8})),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, matchedStartTimeStamp, currentTime, matchBuilderStartTime)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, t2, t4, 72)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, t2, t4, 72)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, t2, t4, bounds0, []uint64{7, 4, 2, 12})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, t2, t4, 3, 1, 0, []uint64{}, -2, []uint64{6, 2, 3, 7})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, t2, t4, 14, 96, percent0, []float64{9, 47, 8})),
			),
		},
		{
			Description: "MultiMetrics: round 5 - combined round 5 of individual metrics (after reset again)",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, startTime, currentTime, matchBuilderStartTime)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, t5, t5, 71)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, t5, t5, 71)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, t5, t5, bounds0, []uint64{7, 4, 20, 11})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, t5, t5, 3, 1, 0, []uint64{}, -2, []uint64{6, 2, 3, 6})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, t5, t5, 14, 95, percent0, []float64{9, 47, 8})),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric("example_process_start_time_seconds", testhelper.DoublePoint(nil, matchedStartTimeStamp, currentTime, matchBuilderStartTime)),
				testhelper.SumMetric(sum1, testhelper.DoublePoint(k1v1k2v2, t4, t5, 71)),
				testhelper.SumMetric(sum2, testhelper.IntPoint(k1v1k2v2, t4, t5, 71)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, t4, t5, bounds0, []uint64{7, 4, 20, 11})),
				testhelper.ExponentialHistogramMetric(exponentialHistogram1, testhelper.ExponentialHistogramPoint(k1v1k2v2, t4, t5, 3, 1, 0, []uint64{}, -2, []uint64{6, 2, 3, 6})),
				testhelper.SummaryMetric(summary1, testhelper.SummaryPoint(k1v1k2v2, t4, t5, 14, 95, percent0, []float64{9, 47, 8})),
			),
		},
	}
	testhelper.RunScript(t, NewAdjuster(componenttest.NewNopTelemetrySettings(), regexp.MustCompile("^.*_process_start_time_seconds$"), time.Minute), script)
}

func TestExponentialHistogramDownscaleAndZeroThreshold(t *testing.T) {
	startTime := tUnknown
	const startTimeMetricName = "example_process_start_time_seconds"
	matchedStartTime := pcommon.Timestamp(10 * 1e9)
	const matchStartTimeSec = float64(10)

	t1 := pcommon.Timestamp(101 * 1e9)
	t2 := pcommon.Timestamp(102 * 1e9)
	t3 := pcommon.Timestamp(103 * 1e9)
	t4 := pcommon.Timestamp(104 * 1e9)
	t5 := pcommon.Timestamp(105 * 1e9)
	resetStartTime := pcommon.NewTimestampFromTime(t4.AsTime().Add(-1 * time.Millisecond))

	script := []*testhelper.MetricsAdjusterTest{
		{
			Description: "Initial exponential histogram gets process start time",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t1, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, startTime, t1, 2, 0, 1, 11, 50, 0, []uint64{1, 2, 3, 2}, -2, []uint64{1, 1}),
				),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t1, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, matchedStartTime, t1, 2, 0, 1, 11, 50, 0, []uint64{1, 2, 3, 2}, -2, []uint64{1, 1}),
				),
			),
		},
		{
			Description: "Downscale from scale 2 to scale 1 does not reset start time",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t2, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, startTime, t2, 1, 0, 1, 16, 60, 0, []uint64{3, 7, 1}, -1, []uint64{2, 2}),
				),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t2, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, matchedStartTime, t2, 1, 0, 1, 16, 60, 0, []uint64{3, 7, 1}, -1, []uint64{2, 2}),
				),
			),
		},
		{
			Description: "ZeroThreshold increase at scale 1 does not reset start time",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t3, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					// At scale 1, ZeroThreshold 2.0 covers buckets <= 1. Positive buckets 0,1 (3+7=10)
					// and negative buckets -1,0 (2+2=4) move into ZeroCount (1 + 10 + 4 = 15).
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, startTime, t3, 1, 2.0, 15, 18, 65, 2, []uint64{2}, 0, []uint64{}),
				),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t3, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, matchedStartTime, t3, 1, 2.0, 15, 18, 65, 2, []uint64{2}, 0, []uint64{}),
				),
			),
		},
		{
			Description: "Scale increase from 1 to 2 triggers reset to timestamp",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t4, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, startTime, t4, 2, 2.0, 15, 20, 70, 2, []uint64{4, 1}, 0, []uint64{}),
				),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t4, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, resetStartTime, t4, 2, 2.0, 15, 20, 70, 2, []uint64{4, 1}, 0, []uint64{}),
				),
			),
		},
		{
			Description: "Subsequent point at new scale 2 preserves reset start time",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t5, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, startTime, t5, 2, 2.0, 15, 22, 75, 2, []uint64{5, 2}, 0, []uint64{}),
				),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t5, matchStartTimeSec)),
				testhelper.ExponentialHistogramMetric(
					"eh_metric",
					testhelper.ExponentialHistogramPointWithThreshold(k1v1k2v2, resetStartTime, t5, 2, 2.0, 15, 22, 75, 2, []uint64{5, 2}, 0, []uint64{}),
				),
			),
		},
	}
	testhelper.RunScript(t, NewAdjuster(componenttest.NewNopTelemetrySettings(), regexp.MustCompile("^.*_process_start_time_seconds$"), time.Minute), script)
}

func TestHistogramBoundsChangeUpdatesCachedBounds(t *testing.T) {
	const startTimeMetricName = "example_process_start_time_seconds"
	const matchStartTimeSec = 100
	matchedStartTime := timestampFromFloat64(matchStartTimeSec)
	resetStartTime := pcommon.NewTimestampFromTime(t2.AsTime().Add(-1 * time.Millisecond))
	newBounds := []float64{1, 2, 4, 8}

	script := []*testhelper.MetricsAdjusterTest{
		{
			Description: "round 1: initial bounds use matched start time",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, tUnknown, t1, matchStartTimeSec)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, tUnknown, t1, bounds0, []uint64{4, 2, 3, 7})),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t1, matchStartTimeSec)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, matchedStartTime, t1, bounds0, []uint64{4, 2, 3, 7})),
			),
		},
		{
			Description: "round 2: changed bounds trigger reset to t2 - 1ms",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, tUnknown, t2, matchStartTimeSec)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, tUnknown, t2, newBounds, []uint64{4, 2, 3, 7, 1})),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t2, matchStartTimeSec)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, resetStartTime, t2, newBounds, []uint64{4, 2, 3, 7, 1})),
			),
		},
		{
			Description: "round 3: monotonic increase at new bounds preserves reset start time",
			Metrics: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, tUnknown, t3, matchStartTimeSec)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, tUnknown, t3, newBounds, []uint64{5, 2, 3, 7, 2})),
			),
			Adjusted: testhelper.Metrics(
				testhelper.SumMetric(startTimeMetricName, testhelper.DoublePoint(nil, matchedStartTime, t3, matchStartTimeSec)),
				testhelper.HistogramMetric(histogram1, testhelper.HistogramPoint(k1v1k2v2, resetStartTime, t3, newBounds, []uint64{5, 2, 3, 7, 2})),
			),
		},
	}
	testhelper.RunScript(t, NewAdjuster(componenttest.NewNopTelemetrySettings(), regexp.MustCompile("^.*_process_start_time_seconds$"), time.Minute), script)
}
