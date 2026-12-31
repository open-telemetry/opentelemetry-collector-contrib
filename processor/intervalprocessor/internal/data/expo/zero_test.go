// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package expo_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/intervalprocessor/internal/data/expo"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/intervalprocessor/internal/data/expo/expotest"
)

type hist = expotest.Histogram

var (
	sum125 = 1.25
	sum175 = 1.75
)

func TestWidenZero(t *testing.T) {
	cases := []struct {
		name string
		hist hist
		want hist
		min  float64
	}{{
		// -3            -2          -1       0      1      2      3       4
		// (0.125,0.25], (0.25,0.5], (0.5,1], (1,2], (2,4], (4,8], (8,16], (16,32]
		//
		//                      -3 -2 -1 0  1  2  3  4
		hist: hist{PosNeg: bins{ø, ø, ø, ø, ø, ø, ø, ø}.Into(), Zt: 0, Zc: 0},
		want: hist{PosNeg: bins{ø, ø, ø, ø, ø, ø, ø, ø}.Into(), Zt: 0, Zc: 0},
	}, {
		// zt=2 is upper boundary of bucket 0. keep buckets [1:n]
		hist: hist{PosNeg: bins{ø, ø, 1, 2, 3, 4, 5, ø}.Into(), Zt: 0, Zc: 2},
		want: hist{PosNeg: bins{ø, ø, ø, ø, 3, 4, 5, ø}.Into(), Zt: 2, Zc: 2 + 2*(1+2)},
	}, {
		// zt=3 is within bucket 1. keep buckets [2:n]
		// set zt=4 because it must cover full buckets
		hist: hist{PosNeg: bins{ø, ø, 1, 2, 3, 4, 5, ø}.Into(), Zt: 0, Zc: 2},
		min:  3,
		want: hist{PosNeg: bins{ø, ø, ø, ø, ø, 4, 5, ø}.Into(), Zt: 4, Zc: 2 + 2*(1+2+3)},
	}, {
		// zt=2 is higher, but no change expected as no buckets in this range are populated
		hist: hist{PosNeg: bins{ø, ø, ø, ø, ø, ø, 1, 1}.Into(), Zt: 1.0, Zc: 2},
		want: hist{PosNeg: bins{ø, ø, ø, ø, ø, ø, 1, 1}.Into(), Zt: 2.0, Zc: 2},
	}}

	for _, cs := range cases {
		name := fmt.Sprintf("%.2f->%.2f", cs.hist.Zt, cs.want.Zt)
		t.Run(name, func(t *testing.T) {
			hist := cs.hist.Into()
			want := cs.want.Into()

			zt := cs.min
			if zt == 0 {
				zt = want.ZeroThreshold()
			}
			expo.WidenZero(hist, zt)
			assert.Equal(t, want, hist)
		})
	}

	t.Run("panics", func(t *testing.T) {
		assert.PanicsWithValue(t, "min must be larger than current threshold (1.500000)", func() {
			hist := hist{Zt: 1.5}.Into()
			expo.WidenZero(hist, 0.5)
		})
	})
}

func TestSlice(t *testing.T) {
	cases := []struct {
		bins bins
		want bins
	}{{
		//        -3 -2 -1  0  1  2  3  4
		bins: bins{ø, ø, ø, ø, ø, ø, ø, ø},
		want: bins{ø, ø, ø, ø, ø, ø, ø, ø},
	}, {
		bins: bins{1, 2, 3, 4, 5, 6, 7, 8},
		want: bins{1, 2, 3, 4, 5, 6, 7, 8},
	}, {
		bins: bins{ø, 2, 3, 4, 5, 6, 7, ø},
		want: bins{ø, ø, 3, 4, 5, ø, ø, ø},
	}}

	for _, cs := range cases {
		from, to := 0, len(cs.want)
		for i := range len(cs.want) {
			if cs.want[i] != ø {
				from += i
				break
			}
		}
		for i := from; i < len(cs.want); i++ {
			if cs.want[i] == ø {
				to = i
				break
			}
		}
		from -= 3
		to -= 3

		t.Run(fmt.Sprintf("[%d:%d]", from, to), func(t *testing.T) {
			bins := cs.bins.Into()
			want := cs.want.Into()

			expo.Abs(bins).Slice(from, to)
			assert.Equal(t, want, bins)
		})
	}

	t.Run("panics", func(t *testing.T) {
		data := expo.Abs(bins{1, 2, 3, 4, 5, 6, 7, 8}.Into())
		assert.PanicsWithValue(t, "bad bounds: must be from<=to (got 8<=4)", func() {
			data.Slice(8, 4)
		})
		assert.PanicsWithValue(t, "-6:12 is out of bounds for -3:5", func() {
			data.Slice(-6, 12)
		})
	})
}

func TestWidenBoth(t *testing.T) {
	// one observation in bucket (1,2] each, zero thresholds 0 and 1.5:
	// both sides take the wider threshold widened to its bucket boundary
	// (2), what the wider side counted below it joins the zero bucket,
	// whichever order the merge asks them in (#52258)
	a := hist{Pos: expotest.Observe0(1.25), Zt: 0, Zc: 0, Count: 1, Sum: &sum125}.Into()
	b := hist{Pos: expotest.Observe0(1.75), Zt: 1.5, Zc: 0, Count: 1, Sum: &sum175}.Into()

	expo.WidenBoth(a, b)
	assert.Equal(t, float64(2), a.ZeroThreshold())
	assert.Equal(t, float64(2), b.ZeroThreshold())
	assert.Equal(t, uint64(1), a.ZeroCount())
	assert.Equal(t, uint64(1), b.ZeroCount())
	assert.Empty(t, a.Positive().BucketCounts().AsRaw())
	assert.Empty(t, b.Positive().BucketCounts().AsRaw())

	// and the other order
	a2 := hist{Pos: expotest.Observe0(1.25), Zt: 0, Zc: 0, Count: 1, Sum: &sum125}.Into()
	b2 := hist{Pos: expotest.Observe0(1.75), Zt: 1.5, Zc: 0, Count: 1, Sum: &sum175}.Into()
	expo.WidenBoth(b2, a2)
	assert.Equal(t, float64(2), a2.ZeroThreshold())
	assert.Equal(t, float64(2), b2.ZeroThreshold())
	assert.Equal(t, uint64(1), a2.ZeroCount())
	assert.Equal(t, uint64(1), b2.ZeroCount())
}

func TestWidenBothEmptyInterval(t *testing.T) {
	// the wider threshold cuts no populated bucket: it stands as it is,
	// raised nowhere — raising it to the bucket boundary would move later
	// merges' observations into the zero bucket unasked (#52258)
	sum225, sum375 := 2.25, 3.75
	a := hist{Pos: expotest.Observe0(2.25), Zt: 0, Zc: 0, Count: 1, Sum: &sum225}.Into()   // bucket (2,4]
	b := hist{Pos: expotest.Observe0(3.75), Zt: 1.5, Zc: 0, Count: 1, Sum: &sum375}.Into() // bucket (2,4]

	expo.WidenBoth(a, b)
	assert.Equal(t, float64(1.5), a.ZeroThreshold())
	assert.Equal(t, float64(1.5), b.ZeroThreshold())
	assert.Equal(t, uint64(0), a.ZeroCount())
	assert.Equal(t, uint64(0), b.ZeroCount())
	assert.Equal(t, []uint64{1}, a.Positive().BucketCounts().AsRaw())
	assert.Equal(t, []uint64{0, 1}, b.Positive().BucketCounts().AsRaw())

	// and the other order
	a2 := hist{Pos: expotest.Observe0(2.25), Zt: 0, Zc: 0, Count: 1, Sum: &sum225}.Into()
	b2 := hist{Pos: expotest.Observe0(3.75), Zt: 1.5, Zc: 0, Count: 1, Sum: &sum375}.Into()
	expo.WidenBoth(b2, a2)
	assert.Equal(t, float64(1.5), a2.ZeroThreshold())
	assert.Equal(t, float64(1.5), b2.ZeroThreshold())
	assert.Equal(t, uint64(0), a2.ZeroCount())
	assert.Equal(t, []uint64{1}, a2.Positive().BucketCounts().AsRaw())
	assert.Equal(t, []uint64{0, 1}, b2.Positive().BucketCounts().AsRaw())
}

func TestWidenBothExclusiveUpper(t *testing.T) {
	// the wider threshold's bucket index is exactly the lower side's
	// exclusive upper bound: it holds no observation there and cuts
	// nothing, reading it would walk past the one stored bucket
	// (#52258 review, round 2)
	sum125, sum5 := 1.25, 5.0
	a := hist{Pos: expotest.Observe0(1.25), Zt: 0, Zc: 0, Count: 1, Sum: &sum125}.Into() // bucket (1,2], index 0
	b := hist{Pos: expotest.Observe0(5.0), Zt: 3, Zc: 0, Count: 1, Sum: &sum5}.Into()    // bucket (4,8], index 2

	expo.WidenBoth(a, b)
	assert.Equal(t, float64(3), a.ZeroThreshold())
	assert.Equal(t, float64(3), b.ZeroThreshold())
	// the lower side's one bucket (1,2] lies below the wider threshold's
	// bucket (2,4]: WidenZero absorbs it into the zero count and leaves
	// the bucket counts empty; the higher side keeps its single bucket
	assert.Equal(t, uint64(1), a.ZeroCount())
	assert.Equal(t, uint64(0), b.ZeroCount())
	assert.Empty(t, a.Positive().BucketCounts().AsRaw())
	assert.Equal(t, []uint64{0, 0, 1}, b.Positive().BucketCounts().AsRaw())
}
