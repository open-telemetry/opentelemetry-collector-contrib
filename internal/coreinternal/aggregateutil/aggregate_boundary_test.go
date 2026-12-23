// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package aggregateutil

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func TestExponentialHistogramRejectsHugeSpan(t *testing.T) {
	for _, negative := range []bool{false, true} {
		for _, reverse := range []bool{false, true} {
			in := pmetric.NewMetric()
			points := in.SetEmptyExponentialHistogram().DataPoints()
			offsets := []int32{-1, math.MaxInt32}
			if reverse {
				offsets[0], offsets[1] = offsets[1], offsets[0]
			}
			for _, offset := range offsets {
				p := points.AppendEmpty()
				p.SetScale(22)
				p.SetCount(1)
				p.Attributes().PutInt("offset", int64(offset))
				side := p.Positive()
				if negative {
					side = p.Negative()
				}
				side.SetOffset(offset)
				side.BucketCounts().Append(1)
			}
			before := pmetric.NewMetric()
			in.CopyTo(before)
			err := AggregateMetric(in, Sum, func(input pmetric.Metric) {
				FilterAttrs(input, []string{})
			})
			require.ErrorContains(t, err, "exceeds budget")
			require.Equal(t, before, in, "negative=%v reverse=%v", negative, reverse)
		}
	}
}

func TestExponentialHistogramRejectsUnrepresentableIndex(t *testing.T) {
	in := pmetric.NewMetric()
	p := in.SetEmptyExponentialHistogram().DataPoints().AppendEmpty()
	p.SetCount(1)
	p.SetScale(22)
	side := p.Positive()
	side.SetOffset(math.MaxInt32)
	side.BucketCounts().Append(0, 1)
	// The trim helper must not wrap the offset even when passed this
	// non-recommended encoding directly.
	trimBuckets(side)
	require.Equal(t, int32(math.MaxInt32), side.Offset())
	require.Equal(t, []uint64{0, 1}, side.BucketCounts().AsRaw())
	before := pmetric.NewMetric()
	in.CopyTo(before)
	require.ErrorContains(t, AggregateMetric(in, Sum, func(pmetric.Metric) {}), "index exceeds int32")
	require.Equal(t, before, in)
}

func TestExponentialHistogramLimitAndOverflow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		offsets [2]int32
		counts  [2]uint64
		wantErr string
	}{
		{"exact budget", [2]int32{0, exponentialHistogramBucketBudget - 1}, [2]uint64{1, 1}, ""},
		{"over budget", [2]int32{0, exponentialHistogramBucketBudget}, [2]uint64{1, 1}, "exceeds budget"},
		{"upper boundary", [2]int32{math.MaxInt32 - 1, math.MaxInt32}, [2]uint64{1, 1}, ""},
		{"lower boundary", [2]int32{math.MinInt32, math.MinInt32 + 1}, [2]uint64{1, 1}, ""},
		{"count overflow", [2]int32{0, 0}, [2]uint64{math.MaxUint64, 1}, "count overflow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := pmetric.NewMetric()
			pts := in.SetEmptyExponentialHistogram().DataPoints()
			for i, offset := range tc.offsets {
				dp := pts.AppendEmpty()
				dp.SetCount(tc.counts[i])
				dp.SetScale(22)
				dp.Positive().SetOffset(offset)
				dp.Positive().BucketCounts().Append(tc.counts[i])
			}
			before := pmetric.NewMetric()
			in.CopyTo(before)
			err := AggregateMetric(in, Sum, func(pmetric.Metric) {})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Equal(t, before, in)
				return
			}
			require.NoError(t, err)
			pts = in.ExponentialHistogram().DataPoints()
			require.Equal(t, 1, pts.Len())
			dp := pts.At(0)
			require.Equal(t, uint64(2), dp.Count())
			require.Equal(t, tc.offsets[0], dp.Positive().Offset())
			buckets := dp.Positive().BucketCounts()
			require.Equal(t, int(int64(tc.offsets[1])-int64(tc.offsets[0])+1), buckets.Len())
			require.Equal(t, uint64(1), buckets.At(0))
			require.Equal(t, uint64(1), buckets.At(buckets.Len()-1))
		})
	}
}

func TestExponentialHistogramPreflightIsTransactional(t *testing.T) {
	in := pmetric.NewMetric()
	pts := in.SetEmptyExponentialHistogram().DataPoints()
	for _, offset := range []int32{0, 1, math.MaxInt32} {
		dp := pts.AppendEmpty()
		dp.SetScale(22)
		dp.SetCount(1)
		dp.Positive().SetOffset(offset)
		dp.Positive().BucketCounts().Append(1)
		if offset == 1 {
			dp.Attributes().PutStr("group", "valid")
		}
	}
	var groups AggGroups
	GroupDataPoints(in, &groups)
	beforeGroups := AggGroups{expHistogram: map[string]pmetric.ExponentialHistogramDataPointSlice{}}
	for k, v := range groups.expHistogram {
		c := pmetric.NewExponentialHistogramDataPointSlice()
		v.CopyTo(c)
		beforeGroups.expHistogram[k] = c
	}
	out := pmetric.NewMetric()
	out.SetEmptyExponentialHistogram().DataPoints().AppendEmpty().SetCount(3)
	before := pmetric.NewMetric()
	out.CopyTo(before)
	require.ErrorContains(t, MergeDataPoints(out, Sum, groups), "exceeds budget")
	require.Equal(t, before, out)
	require.Equal(t, beforeGroups, groups)
}

func TestExponentialHistogramReference(t *testing.T) {
	rng := rand.New(rand.NewPCG(52196, 53347))
	orders := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	type side struct {
		offset int32
		counts []uint64
	}
	type point struct {
		positive, negative side
		zero               uint64
	}
	for iteration := range 2000 {
		var points [3]point
		want := [2]map[int64]uint64{{}, {}}
		var wantCount, wantZero uint64
		makeSide := func(ref map[int64]uint64) side {
			s := side{offset: int32(rng.IntN(41) - 20), counts: make([]uint64, rng.IntN(9))}
			for j := range s.counts {
				n := uint64(rng.IntN(4))
				s.counts[j] = n
				if n != 0 {
					ref[int64(s.offset)+int64(j)] += n
					wantCount += n
				}
			}
			return s
		}
		for i := range points {
			z := uint64(rng.IntN(3) + 1)
			wantZero += z
			wantCount += z
			points[i] = point{makeSide(want[0]), makeSide(want[1]), z}
		}
		for _, order := range orders {
			m := pmetric.NewMetric()
			dps := m.SetEmptyExponentialHistogram().DataPoints()
			for _, idx := range order {
				p := points[idx]
				d := dps.AppendEmpty()
				d.SetZeroCount(p.zero)
				count := p.zero
				for j, s := range []side{p.positive, p.negative} {
					dest := d.Positive()
					if j == 1 {
						dest = d.Negative()
					}
					dest.SetOffset(s.offset)
					dest.BucketCounts().FromRaw(s.counts)
					for _, n := range s.counts {
						count += n
					}
				}
				d.SetCount(count)
			}
			require.NoError(t, AggregateMetric(m, Sum, func(pmetric.Metric) {}))
			dps = m.ExponentialHistogram().DataPoints()
			require.Equal(t, 1, dps.Len())
			dp := dps.At(0)
			require.Equal(t, wantCount, dp.Count())
			require.Equal(t, wantZero, dp.ZeroCount())
			for j, s := range []pmetric.ExponentialHistogramDataPointBuckets{dp.Positive(), dp.Negative()} {
				got := map[int64]uint64{}
				for k, n := range s.BucketCounts().AsRaw() {
					if n != 0 {
						got[int64(s.Offset())+int64(k)] = n
					}
				}
				require.Equal(t, want[j], got, "iteration=%d order=%v side=%d", iteration, order, j)
			}
		}
	}
}

func TestExponentialHistogramEmptyExtremeOffsets(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		m := pmetric.NewMetric()
		dps := m.SetEmptyExponentialHistogram().DataPoints()
		empty, populated := dps.AppendEmpty(), dps.AppendEmpty()
		if reverse {
			empty, populated = populated, empty
		}
		empty.SetCount(1)
		empty.SetZeroCount(1)
		empty.Positive().SetOffset(math.MinInt32)
		populated.SetCount(1)
		populated.Positive().SetOffset(math.MaxInt32)
		populated.Positive().BucketCounts().Append(1)
		require.NoError(t, AggregateMetric(m, Sum, func(pmetric.Metric) {}))
		dp := m.ExponentialHistogram().DataPoints().At(0)
		require.Equal(t, uint64(2), dp.Count())
		require.Equal(t, uint64(1), dp.ZeroCount())
		require.Equal(t, int32(math.MaxInt32), dp.Positive().Offset())
		require.Equal(t, []uint64{1}, dp.Positive().BucketCounts().AsRaw())
	}
}

func TestExponentialHistogramObservationOverflow(t *testing.T) {
	for _, zeroCount := range []bool{false, true} {
		m := pmetric.NewMetric()
		dps := m.SetEmptyExponentialHistogram().DataPoints()
		for _, n := range []uint64{math.MaxUint64, 1} {
			dp := dps.AppendEmpty()
			// Deliberately inconsistent count to exercise the independent check.
			dp.SetCount(1)
			if zeroCount {
				dp.SetZeroCount(n)
			} else {
				dp.Positive().BucketCounts().Append(n)
			}
		}
		before := pmetric.NewMetric()
		m.CopyTo(before)
		require.ErrorContains(t, AggregateMetric(m, Sum, func(pmetric.Metric) {}), "observation count overflow")
		require.Equal(t, before, m)
	}
}

func TestExponentialHistogramExistingLargeRange(t *testing.T) {
	m := pmetric.NewMetric()
	dps := m.SetEmptyExponentialHistogram().DataPoints()
	large := dps.AppendEmpty()
	counts := make([]uint64, exponentialHistogramBucketBudget+1)
	counts[0], counts[len(counts)-1] = 1, 1
	large.Positive().BucketCounts().FromRaw(counts)
	large.SetCount(2)
	small := dps.AppendEmpty()
	small.Positive().SetOffset(int32(len(counts) - 1))
	small.Positive().BucketCounts().Append(1)
	small.SetCount(1)
	require.NoError(t, AggregateMetric(m, Sum, func(pmetric.Metric) {}))
	dp := m.ExponentialHistogram().DataPoints().At(0)
	require.Equal(t, uint64(3), dp.Count())
	require.Equal(t, len(counts), dp.Positive().BucketCounts().Len())
	require.Equal(t, uint64(2), dp.Positive().BucketCounts().At(len(counts)-1))
}
