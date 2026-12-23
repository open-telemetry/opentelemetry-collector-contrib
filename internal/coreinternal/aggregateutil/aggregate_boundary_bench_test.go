// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package aggregateutil

import (
	"testing"

	"go.opentelemetry.io/collector/pdata/pmetric"
)

func BenchmarkExponentialHistogramAggregation(b *testing.B) {
	input := pmetric.NewMetric()
	points := input.SetEmptyExponentialHistogram().DataPoints()
	for i := range 4 {
		dp := points.AppendEmpty()
		dp.SetScale(6)
		dp.SetCount(320)
		for _, side := range []pmetric.ExponentialHistogramDataPointBuckets{dp.Positive(), dp.Negative()} {
			side.SetOffset(int32(i * 20))
			counts := make([]uint64, 160)
			for j := range counts {
				counts[j] = 1
			}
			side.BucketCounts().FromRaw(counts)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		m := pmetric.NewMetric()
		input.CopyTo(m)
		var ag AggGroups
		GroupDataPoints(m, &ag)
		out := pmetric.NewMetric()
		out.SetEmptyExponentialHistogram()
		if err := MergeDataPoints(out, Sum, ag); err != nil {
			b.Fatal(err)
		}
	}
}
