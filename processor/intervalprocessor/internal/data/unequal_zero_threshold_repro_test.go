// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package data

import (
	"testing"

	"go.opentelemetry.io/collector/pdata/pmetric"
)

func TestUnequalZeroThresholds(t *testing.T) {
	point := func(value, threshold float64) pmetric.ExponentialHistogramDataPoint {
		p := pmetric.NewExponentialHistogramDataPoint()
		p.SetStartTimestamp(1)
		p.SetTimestamp(2)
		p.SetScale(0)
		p.SetZeroThreshold(threshold)
		p.SetCount(1)
		p.SetSum(value)
		p.Positive().SetOffset(0) // (1, 2] at scale 0
		p.Positive().BucketCounts().Append(1)
		return p
	}
	for _, order := range []string{"a+b", "b+a"} {
		t.Run(order, func(t *testing.T) {
			a, b := point(1.25, 0), point(1.75, 1.5)
			if order == "b+a" {
				a, b = b, a
			}
			Adder{}.Exponential(a, b)
			var regular uint64
			for _, n := range a.Positive().BucketCounts().AsRaw() {
				regular += n
			}
			t.Logf("threshold=%g zero_count=%d positive=%v count=%d sum=%g",
				a.ZeroThreshold(), a.ZeroCount(), a.Positive().BucketCounts().AsRaw(), a.Count(), a.Sum())
			if a.ZeroThreshold() != 2 || a.ZeroCount() != 2 || regular != 0 || a.Count() != 2 || a.Sum() != 3 {
				t.Error("want threshold=2 zero_count=2 positive_count=0 count=2 sum=3")
			}
		})
	}
}
