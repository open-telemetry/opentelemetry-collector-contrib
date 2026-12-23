// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package expo // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/intervalprocessor/internal/data/expo"

import (
	"cmp"
	"fmt"
)

// WidenZero widens the zero-bucket to span at least [-width,width], possibly wider
// if min falls in the middle of a bucket.
//
// Both buckets counts MUST be of same scale.
func WidenZero(dp DataPoint, width float64) {
	switch {
	case width == dp.ZeroThreshold():
		return
	case width < dp.ZeroThreshold():
		panic(fmt.Sprintf("min must be larger than current threshold (%f)", dp.ZeroThreshold()))
	}

	scale := Scale(dp.Scale())
	zero := scale.Idx(width) // the largest bucket index inside the zero width

	widen := func(bs Buckets) {
		abs := Abs(bs)
		for i := abs.Lower(); i <= zero; i++ {
			dp.SetZeroCount(dp.ZeroCount() + abs.Abs(i))
		}

		// right next to the new zero bucket, constrained to slice range
		lo := clamp(zero+1, abs.Lower(), abs.Upper())
		abs.Slice(lo, abs.Upper())
	}

	widen(dp.Positive())
	widen(dp.Negative())

	_, maxVal := scale.Bounds(zero)
	dp.SetZeroThreshold(maxVal)
}

// Slice drops data outside the range from <= i < to from the bucket counts. It behaves the same as Go's [a:b]
//
// Limitations:
//   - due to a limitation of the pcommon package, slicing cannot happen in-place and allocates
//   - in consequence, data outside the range is garbage collected
func (a Absolute) Slice(from, to int) {
	lo, up := a.Lower(), a.Upper()
	switch {
	case from > to:
		panic(fmt.Sprintf("bad bounds: must be from<=to (got %d<=%d)", from, to))
	case from < lo || to > up:
		panic(fmt.Sprintf("%d:%d is out of bounds for %d:%d", from, to, lo, up))
	}

	first := from - lo
	last := to - lo

	a.BucketCounts().FromRaw(a.BucketCounts().AsRaw()[first:last])
	a.SetOffset(int32(from))
}

// clamp constraints v to the range up..=lo
func clamp[N cmp.Ordered](v, lo, up N) N {
	return max(lo, min(v, up))
}

// WidenBoth widens both zero buckets to span the wider of the two
// thresholds, widened to its bucket boundary as WidenZero does. Points of
// one histogram must share a zero threshold; merging two that don't left
// the merged counts straddling a threshold that depended on the merge
// order (#52258): the lower-threshold side absorbed into its zero bucket
// what the other still counted in its buckets, and the merged point kept
// the higher side's threshold whatever fell below it.
//
// Both buckets MUST be of the same scale.
func WidenBoth(a, b DataPoint) {
	hi, lo := HiLo(a, b, DataPoint.ZeroThreshold)
	if hi.ZeroThreshold() == lo.ZeroThreshold() {
		return
	}
	scale := Scale(hi.Scale())
	zero := scale.Idx(hi.ZeroThreshold())
	// the wider threshold cuts a populated bucket on some side only then
	// does it need widening to its bucket boundary and absorbing what the
	// sides count below it; cut into nothing, the wider threshold stands
	// as it is, raised nowhere (#52258 review: raising it anyway would
	// move later merges' observations into the zero bucket unasked)
	cut := false
	for _, dp := range []DataPoint{hi, lo} {
		for _, bs := range []Buckets{dp.Positive(), dp.Negative()} {
			if bs.BucketCounts().Len() == 0 {
				continue
			}
			abs := Abs(bs)
			// Upper is exclusive, zero must fall within the stored
			// buckets and hold an observation of its own
			if zero >= abs.Lower() && zero < abs.Upper() && abs.Abs(zero) > 0 {
				cut = true
			}
		}
	}
	if !cut {
		// nothing cut by the wider threshold's own bucket: still widen
		// the lower side, which may fold buckets wholly below the wider
		// threshold into its zero count, and take the wider threshold as
		// it is, raised to no boundary
		WidenZero(lo, hi.ZeroThreshold())
		lo.SetZeroThreshold(hi.ZeroThreshold())
		return
	}
	WidenZero(lo, hi.ZeroThreshold())
	move := func(dp DataPoint) {
		for _, bs := range []Buckets{dp.Positive(), dp.Negative()} {
			if bs.BucketCounts().Len() == 0 {
				continue
			}
			abs := Abs(bs)
			// Upper is exclusive: buckets up to and including zero's
			// index move into the zero bucket, [up, Upper) stays
			if zero < abs.Lower() {
				continue
			}
			up := min(zero+1, abs.Upper())
			var sum uint64
			for i := abs.Lower(); i < up; i++ {
				sum += abs.Abs(i)
			}
			if sum == 0 {
				continue
			}
			dp.SetZeroCount(dp.ZeroCount() + sum)
			lo2 := clamp(up, abs.Lower(), abs.Upper())
			abs.Slice(lo2, abs.Upper())
		}
	}
	move(hi)
	move(lo)
	// both sides now take the wider threshold, its bucket boundary
	_, maxVal := scale.Bounds(zero)
	hi.SetZeroThreshold(maxVal)
	lo.SetZeroThreshold(maxVal)
}
