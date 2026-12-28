// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package tracking

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExponentialBuckets_Diff(t *testing.T) {
	tests := []struct {
		name    string
		current ExponentialBuckets
		old     ExponentialBuckets
		want    ExponentialBuckets
		reset   bool
	}{
		{
			name: "sparse buckets without previous",
			current: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{1, 0, 2, 0, 3},
			},
			old: ExponentialBuckets{
				Offset:       0,
				BucketCounts: nil,
			},
			want: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{1, 0, 2, 0, 3},
			},
		},
		{
			name: "leading zeros and non-zero offset",
			current: ExponentialBuckets{
				Offset:       5,
				BucketCounts: []uint64{0, 4, 0, 2},
			},
			old: ExponentialBuckets{
				Offset:       5,
				BucketCounts: nil,
			},
			want: ExponentialBuckets{
				Offset:       6,
				BucketCounts: []uint64{4, 0, 2},
			},
		},
		{
			name: "subtract previous counts on overlapping buckets",
			current: ExponentialBuckets{
				Offset:       2,
				BucketCounts: []uint64{5, 7, 9, 1},
			},
			old: ExponentialBuckets{
				Offset:       1,
				BucketCounts: []uint64{0, 0, 6, 1, 1},
			},
			want: ExponentialBuckets{
				Offset:       2,
				BucketCounts: []uint64{5, 1, 8},
			},
		},
		{
			name: "reset when non-zero old bucket precedes current offset",
			current: ExponentialBuckets{
				Offset:       1,
				BucketCounts: []uint64{3, 8},
			},
			old: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{5, 3, 8}, // bucket 0 (count=5) is below current.Offset=1
			},
			reset: true,
		},
		{
			name: "monotonicity failure means a reset",
			current: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{1, 2, 1, 5},
			},
			old: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{1, 3, 2, 3},
			},
			reset: true,
		},
		{
			name: "reset when all buckets are non-increasing",
			current: ExponentialBuckets{
				Offset:       10,
				BucketCounts: []uint64{0, 1},
			},
			old: ExponentialBuckets{
				Offset:       10,
				BucketCounts: []uint64{0, 2},
			},
			reset: true,
		},
		{
			name: "negative offsets",
			current: ExponentialBuckets{
				Offset:       -3,
				BucketCounts: []uint64{2, 4, 4},
			},
			old: ExponentialBuckets{
				Offset:       -4,
				BucketCounts: []uint64{0, 1, 3, 1},
			},
			want: ExponentialBuckets{
				Offset:       -3,
				BucketCounts: []uint64{1, 1, 3},
			},
		},
		{
			name: "first non-zero bucket sets output offset",
			current: ExponentialBuckets{
				Offset:       100,
				BucketCounts: []uint64{0, 0, 9},
			},
			old: ExponentialBuckets{
				Offset:       0,
				BucketCounts: nil,
			},
			want: ExponentialBuckets{
				Offset:       102,
				BucketCounts: []uint64{9},
			},
		},
		{
			name: "reset when non-zero old bucket drops to zero within current range",
			current: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{5, 0, 9},
			},
			old: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{5, 3, 8},
			},
			reset: true,
		},
		{
			name: "reset when non-zero old bucket follows current range",
			current: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{6, 3},
			},
			old: ExponentialBuckets{
				Offset:       0,
				BucketCounts: []uint64{5, 3, 8},
			},
			reset: true,
		},
		// The offsets of the next three cases are more than math.MaxInt32 apart.
		{
			name: "reset when non-zero old bucket precedes current offset by more than MaxInt32",
			current: ExponentialBuckets{
				Offset:       1_070_000_000,
				BucketCounts: []uint64{1},
			},
			old: ExponentialBuckets{
				Offset:       -1_100_000_000,
				BucketCounts: []uint64{1},
			},
			reset: true,
		},
		{
			name: "empty old buckets with an offset more than MaxInt32 below current offset",
			current: ExponentialBuckets{
				Offset:       1_070_000_000,
				BucketCounts: []uint64{1},
			},
			old: ExponentialBuckets{
				Offset:       -1_100_000_000,
				BucketCounts: nil,
			},
			want: ExponentialBuckets{
				Offset:       1_070_000_000,
				BucketCounts: []uint64{1},
			},
		},
		{
			name: "reset when non-zero old bucket follows current range by more than MaxInt32",
			current: ExponentialBuckets{
				Offset:       -1_100_000_000,
				BucketCounts: []uint64{1},
			},
			old: ExponentialBuckets{
				Offset:       1_070_000_000,
				BucketCounts: []uint64{1},
			},
			reset: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, reset := tc.current.Diff(&tc.old)
			assert.Equal(t, tc.reset, reset)
			if !reset {
				assert.Equal(t, tc.want, got)
			}
		})
	}
}
