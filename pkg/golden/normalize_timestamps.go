// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package golden // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"

import (
	"slices"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/xpdata/xhash"
)

func normalizeTimestamps(metrics pmetric.Metrics) {
	rms := metrics.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		for j := 0; j < rms.At(i).ScopeMetrics().Len(); j++ {
			for k := 0; k < rms.At(i).ScopeMetrics().At(j).Metrics().Len(); k++ {
				m := rms.At(i).ScopeMetrics().At(j).Metrics().At(k)
				//exhaustive:enforce
				switch m.Type() {
				case pmetric.MetricTypeGauge:
					normalizeDataPointSlice(dataPointSlice[pmetric.NumberDataPoint](m.Gauge().DataPoints()))
				case pmetric.MetricTypeSum:
					normalizeDataPointSlice(dataPointSlice[pmetric.NumberDataPoint](m.Sum().DataPoints()))
				case pmetric.MetricTypeHistogram:
					normalizeDataPointSlice(dataPointSlice[pmetric.HistogramDataPoint](m.Histogram().DataPoints()))
				case pmetric.MetricTypeExponentialHistogram:
					normalizeDataPointSlice(dataPointSlice[pmetric.ExponentialHistogramDataPoint](m.ExponentialHistogram().DataPoints()))
				case pmetric.MetricTypeSummary:
					normalizeDataPointSlice(dataPointSlice[pmetric.SummaryDataPoint](m.Summary().DataPoints()))
				}
			}
		}
	}
}

// returns a map of the original timestamps with their corresponding normalized values.
// normalization entails setting nonunique subsequent timestamps to the same value while incrementing unique timestamps by a set value of 1,000,000 ns
func normalizeTimeSeries(timeSeries []pcommon.Timestamp) map[pcommon.Timestamp]pcommon.Timestamp {
	slices.Sort(timeSeries)

	// normalize values
	normalizedTs := make(map[pcommon.Timestamp]pcommon.Timestamp)
	count := 0
	for _, v := range timeSeries {
		if v == 0 {
			continue
		}
		if _, ok := normalizedTs[v]; !ok {
			normalizedTs[v] = normalTime(count)
			count++
		}
	}

	return normalizedTs
}

func normalTime(timeSeriesIndex int) pcommon.Timestamp {
	return pcommon.NewTimestampFromTime(time.Unix(0, 0).Add(time.Duration(timeSeriesIndex+1) * 1000000 * time.Nanosecond))
}

type dataPointSlice[T dataPoint] interface {
	Len() int
	At(i int) T
}

type dataPoint interface {
	pmetric.NumberDataPoint | pmetric.HistogramDataPoint | pmetric.ExponentialHistogramDataPoint | pmetric.SummaryDataPoint
	Attributes() pcommon.Map
	StartTimestamp() pcommon.Timestamp
	SetStartTimestamp(pcommon.Timestamp)
	Timestamp() pcommon.Timestamp
	SetTimestamp(pcommon.Timestamp)
}

func normalizeDataPointSlice[T dataPoint](dps dataPointSlice[T]) {
	series := make(map[[16]byte][]T)
	for i := 0; i < dps.Len(); i++ {
		dp := dps.At(i)
		key := xhash.MapHash(dp.Attributes())
		series[key] = append(series[key], dp)
	}
	for _, points := range series {
		timestamps := make([]pcommon.Timestamp, 0, 2*len(points))
		for _, dp := range points {
			timestamps = append(timestamps, dp.StartTimestamp(), dp.Timestamp())
		}
		normalized := normalizeTimeSeries(timestamps)
		for _, dp := range points {
			dp.SetStartTimestamp(normalized[dp.StartTimestamp()])
			dp.SetTimestamp(normalized[dp.Timestamp()])
		}
	}
}
