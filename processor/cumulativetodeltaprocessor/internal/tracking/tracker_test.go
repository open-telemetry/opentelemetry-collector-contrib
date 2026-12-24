// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package tracking

import (
	"context"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/zap"
)

func TestMetricTracker_Convert(t *testing.T) {
	miSum := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeSum,
		MetricIsMonotonic:      true,
		MetricName:             "",
		MetricUnit:             "",
		Attributes:             pcommon.NewMap(),
	}
	miIntSum := miSum
	miIntSum.MetricValueType = pmetric.NumberDataPointValueTypeInt
	miSum.MetricValueType = pmetric.NumberDataPointValueTypeDouble

	type subTest struct {
		name       string
		value      ValuePoint
		wantOut    DeltaValue
		noOut      bool
		wantReason string
	}

	future := time.Now().Add(1 * time.Hour)

	keepSubsequentTest := subTest{
		name: "keep subsequent value",
		value: ValuePoint{
			ObservedTimestamp: pcommon.NewTimestampFromTime(future.Add(time.Minute)),
			FloatValue:        225,
			IntValue:          225,
		},
		wantOut: DeltaValue{
			StartTimestamp: pcommon.NewTimestampFromTime(future),
			FloatValue:     125,
			IntValue:       125,
		},
	}

	tests := []struct {
		initValue       InitialValue
		metricStartTime pcommon.Timestamp
		tests           []subTest
	}{
		{
			initValue:       InitialValueKeep,
			metricStartTime: pcommon.NewTimestampFromTime(future.Add(-time.Minute)),
			tests: []subTest{
				{
					name: "keep initial value",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future),
						FloatValue:        100,
						IntValue:          100,
					},
					wantOut: DeltaValue{
						FloatValue: 100,
						IntValue:   100,
					},
				},
				keepSubsequentTest,
			},
		},
		{
			initValue: InitialValueDrop,
			tests: []subTest{
				{
					name: "drop initial value",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future),
						FloatValue:        100,
						IntValue:          100,
					},
					noOut:      true,
					wantReason: ReasonInitial,
				},
				keepSubsequentTest,
			},
		},
		{
			initValue: InitialValueAuto,
			tests: []subTest{
				{
					name: "drop on unset start time",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future),
						FloatValue:        100,
						IntValue:          100,
					},
					noOut:      true,
					wantReason: ReasonInitial,
				},
				keepSubsequentTest,
			},
		},
		{
			initValue:       InitialValueAuto,
			metricStartTime: pcommon.NewTimestampFromTime(future),
			tests: []subTest{
				{
					name: "drop on equal start and observed time",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future),
						FloatValue:        100,
						IntValue:          100,
					},
					noOut:      true,
					wantReason: ReasonInitial,
				},
				keepSubsequentTest,
			},
		},
		{
			initValue:       InitialValueAuto,
			metricStartTime: pcommon.NewTimestampFromTime(future),
			tests: []subTest{
				{
					name: "keep on observed after start",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future.Add(time.Minute)),
						FloatValue:        100.0,
						IntValue:          100,
					},
					wantOut: DeltaValue{
						StartTimestamp: pcommon.NewTimestampFromTime(future),
						FloatValue:     100.0,
						IntValue:       100,
					},
				},
				{
					name: "higher value converted",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future.Add(2 * time.Minute)),
						FloatValue:        225.0,
						IntValue:          225,
					},
					wantOut: DeltaValue{
						StartTimestamp: pcommon.NewTimestampFromTime(future.Add(time.Minute)),
						FloatValue:     125.0,
						IntValue:       125,
					},
				},
				{
					name: "lower value not converted - restart",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future.Add(3 * time.Minute)),
						FloatValue:        75.0,
						IntValue:          75,
					},
					noOut:      true,
					wantReason: ReasonReset,
				},
				{
					name: "Convert delta above previous not Converted Value",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future.Add(4 * time.Minute)),
						FloatValue:        300.0,
						IntValue:          300,
					},
					wantOut: DeltaValue{
						StartTimestamp: pcommon.NewTimestampFromTime(future.Add(3 * time.Minute)),
						FloatValue:     225.0,
						IntValue:       225,
					},
				},
				{
					name: "higher value converted - previous offset recorded",
					value: ValuePoint{
						ObservedTimestamp: pcommon.NewTimestampFromTime(future.Add(5 * time.Minute)),
						FloatValue:        325.0,
						IntValue:          325,
					},
					wantOut: DeltaValue{
						StartTimestamp: pcommon.NewTimestampFromTime(future.Add(4 * time.Minute)),
						FloatValue:     25.0,
						IntValue:       25,
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.initValue.String(), func(t *testing.T) {
			m := NewMetricTracker(t.Context(), zap.NewNop(), 0, tt.initValue)

			miSum := miSum
			miSum.StartTimestamp = tt.metricStartTime
			miIntSum := miIntSum
			miIntSum.StartTimestamp = tt.metricStartTime

			for _, ttt := range tt.tests {
				t.Run(ttt.name, func(t *testing.T) {
					floatPoint := MetricPoint{
						Identity: miSum,
						Value:    ttt.value,
					}
					intPoint := MetricPoint{
						Identity: miIntSum,
						Value:    ttt.value,
					}

					gotOut, valid, reason := m.Convert(floatPoint)
					assert.Equal(t, ttt.wantReason, reason)
					if !ttt.noOut {
						require.True(t, valid)
						assert.Equal(t, ttt.wantOut.StartTimestamp, gotOut.StartTimestamp)
						assert.Equal(t, ttt.wantOut.FloatValue, gotOut.FloatValue)
					}

					gotOut, valid, reason = m.Convert(intPoint)
					assert.Equal(t, ttt.wantReason, reason)
					if !ttt.noOut {
						require.True(t, valid)
						assert.Equal(t, ttt.wantOut.StartTimestamp, gotOut.StartTimestamp)
						assert.Equal(t, ttt.wantOut.IntValue, gotOut.IntValue)
					}
				})
			}
		})
	}

	t.Run("Invalid metric identity", func(t *testing.T) {
		m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueAuto)
		invalidID := miIntSum
		invalidID.MetricType = pmetric.MetricTypeGauge
		_, valid, reason := m.Convert(MetricPoint{
			Identity: invalidID,
			Value: ValuePoint{
				ObservedTimestamp: 0,
				FloatValue:        100.0,
				IntValue:          100,
			},
		})
		assert.False(t, valid, "Expected invalid for non cumulative metric")
		assert.Empty(t, reason, "Expected no reason for non cumulative metric")
	})

	t.Run("NaN float value", func(t *testing.T) {
		m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueAuto)
		_, valid, reason := m.Convert(MetricPoint{
			Identity: miSum,
			Value: ValuePoint{
				ObservedTimestamp: pcommon.NewTimestampFromTime(future),
				FloatValue:        math.NaN(),
			},
		})
		assert.False(t, valid, "Expected invalid for NaN float value")
		assert.Empty(t, reason, "Expected no reason for NaN float value")
	})
}

func TestMetricTracker_ConvertHistogramReset(t *testing.T) {
	miHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeHistogram,
		MetricName:             "hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64, buckets []uint64) MetricPoint {
		return MetricPoint{
			Identity: miHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				HistogramValue: &HistogramPoint{
					Count:        count,
					Sum:          sum,
					BucketBounds: []float64{1, 2},
					BucketCounts: buckets,
				},
			},
		}
	}

	// Setup tracker and initial point.
	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)
	out, valid, _ := m.Convert(point(10, 5, []uint64{4, 6}))
	require.True(t, valid)
	assert.Equal(t, []uint64{4, 6}, out.HistogramValue.BucketCounts)

	// Bucket count drops.
	_, valid, reason := m.Convert(point(11, 6, []uint64{2, 9}))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// Setup tracker and initial point.
	m = NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)
	out, valid, _ = m.Convert(point(10, 5, []uint64{4, 6}))
	require.True(t, valid)
	assert.Equal(t, []uint64{4, 6}, out.HistogramValue.BucketCounts)

	// Monotonic increase.
	out, valid, _ = m.Convert(point(15, 10, []uint64{4, 11}))
	require.True(t, valid)
	assert.Equal(t, uint64(5), out.HistogramValue.Count)
	assert.Equal(t, []uint64{0, 5}, out.HistogramValue.BucketCounts)
}

func TestMetricTracker_ConvertHistogramResetRecovery(t *testing.T) {
	miHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeHistogram,
		MetricName:             "hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64, buckets []uint64) MetricPoint {
		return MetricPoint{
			Identity: miHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				HistogramValue: &HistogramPoint{
					Count:        count,
					Sum:          sum,
					BucketBounds: []float64{1, 2},
					BucketCounts: buckets,
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	// Initial baseline.
	m.Convert(point(10, 100, []uint64{4, 6}))

	// Normal increase.
	m.Convert(point(20, 200, []uint64{8, 12}))

	// Reset: bucket count drops; point must be dropped and stored as new baseline.
	_, valid, reason := m.Convert(point(5, 50, []uint64{2, 3}))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// Post-reset growth: must be diffed against the reset point, not the pre-reset baseline.
	out, valid, _ := m.Convert(point(8, 80, []uint64{3, 5}))
	require.True(t, valid)
	assert.Equal(t, uint64(3), out.HistogramValue.Count)
	assert.InDelta(t, 30.0, out.HistogramValue.Sum, 1e-9)
	assert.Equal(t, []uint64{1, 2}, out.HistogramValue.BucketCounts)
}

func TestMetricTracker_ConvertExponentialHistogramResetRecovery(t *testing.T) {
	miExpHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeExponentialHistogram,
		MetricName:             "exp_hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64) MetricPoint {
		return MetricPoint{
			Identity: miExpHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				ExponentialHistogramValue: &ExponentialHistogramPoint{
					Count: count,
					Sum:   sum,
					Scale: 0,
					Positive: ExponentialBuckets{
						Offset:       0,
						BucketCounts: []uint64{count},
					},
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	// Initial baseline.
	m.Convert(point(100, 1000))

	// Normal increase.
	m.Convert(point(150, 1500))

	// Reset: count drops; point must be dropped and stored as new baseline.
	_, valid, reason := m.Convert(point(10, 100))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// Post-reset growth: must be diffed against the reset point, not the pre-reset baseline.
	out, valid, _ := m.Convert(point(25, 250))
	require.True(t, valid)
	assert.Equal(t, uint64(15), out.ExponentialHistogramPoint.Count)
	assert.InDelta(t, 150.0, out.ExponentialHistogramPoint.Sum, 1e-9)
}

func TestMetricTracker_ConvertExponentialHistogramNaNSum(t *testing.T) {
	miExpHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeExponentialHistogram,
		MetricName:             "exp_hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64) MetricPoint {
		return MetricPoint{
			Identity: miExpHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				ExponentialHistogramValue: &ExponentialHistogramPoint{
					Count: count,
					Sum:   sum,
					Scale: 0,
					Positive: ExponentialBuckets{
						Offset:       0,
						BucketCounts: []uint64{count},
					},
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	for _, tc := range []struct {
		name          string
		count         uint64
		sum           float64
		expectedCount uint64
		expectedSum   float64
	}{
		{name: "initial point", count: 10, sum: 1000, expectedCount: 10, expectedSum: 1000},
		{name: "NaN sum gives a zero delta sum", count: 20, sum: math.NaN(), expectedCount: 10, expectedSum: 0},
		{name: "next sum is diffed against the sum before the NaN", count: 30, sum: 1200, expectedCount: 10, expectedSum: 200},
		{name: "following sum is diffed as usual", count: 40, sum: 1300, expectedCount: 10, expectedSum: 100},
	} {
		out, valid, _ := m.Convert(point(tc.count, tc.sum))
		require.True(t, valid, tc.name)
		assert.Equal(t, tc.expectedCount, out.ExponentialHistogramPoint.Count, tc.name)
		assert.InDelta(t, tc.expectedSum, out.ExponentialHistogramPoint.Sum, 1e-9, tc.name)
	}
}

func TestMetricTracker_ConvertExponentialHistogramResetRecoveryNaNSum(t *testing.T) {
	miExpHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeExponentialHistogram,
		MetricName:             "exp_hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64) MetricPoint {
		return MetricPoint{
			Identity: miExpHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				ExponentialHistogramValue: &ExponentialHistogramPoint{
					Count: count,
					Sum:   sum,
					Scale: 0,
					Positive: ExponentialBuckets{
						Offset:       0,
						BucketCounts: []uint64{count},
					},
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	m.Convert(point(100, 1000))
	m.Convert(point(150, 1500))

	// Reset frame omits Sum (NaN). It becomes the new baseline as-is.
	_, valid, reason := m.Convert(point(10, math.NaN()))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// The baseline Sum is NaN, so there is nothing to diff against: the Sum delta is zero
	// rather than the negative value a carried-forward pre-reset Sum would give.
	out, valid, _ := m.Convert(point(25, 250))
	require.True(t, valid)
	assert.Equal(t, uint64(15), out.ExponentialHistogramPoint.Count)
	assert.InDelta(t, 0.0, out.ExponentialHistogramPoint.Sum, 1e-9)

	// The valid Sum is now the baseline, so the following delta is exact.
	out, valid, _ = m.Convert(point(40, 400))
	require.True(t, valid)
	assert.InDelta(t, 150.0, out.ExponentialHistogramPoint.Sum, 1e-9)
}

func TestMetricTracker_ConvertHistogramResetRecoveryNaNSum(t *testing.T) {
	miHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeHistogram,
		MetricName:             "hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64, buckets []uint64) MetricPoint {
		return MetricPoint{
			Identity: miHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				HistogramValue: &HistogramPoint{
					Count:        count,
					Sum:          sum,
					BucketBounds: []float64{1, 2},
					BucketCounts: buckets,
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	m.Convert(point(10, 100, []uint64{4, 6}))
	m.Convert(point(20, 200, []uint64{8, 12}))

	// Reset frame omits Sum (NaN). It becomes the new baseline.
	_, valid, reason := m.Convert(point(5, math.NaN(), []uint64{2, 3}))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// Post-reset growth. The Sum delta must never be negative for a monotonic
	// histogram; a NaN reset frame must not leave the pre-reset Sum as the baseline.
	out, valid, _ := m.Convert(point(8, 80, []uint64{3, 5}))
	require.True(t, valid)
	assert.GreaterOrEqual(t, out.HistogramValue.Sum, 0.0)
}

func TestMetricTracker_ConvertHistogramBucketDropResetRecovery(t *testing.T) {
	miHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeHistogram,
		MetricName:             "hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64, buckets []uint64) MetricPoint {
		return MetricPoint{
			Identity: miHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				HistogramValue: &HistogramPoint{
					Count:        count,
					Sum:          sum,
					BucketBounds: []float64{1, 2},
					BucketCounts: buckets,
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	// Initial baseline.
	m.Convert(point(10, 100, []uint64{4, 6}))

	// Reset: total count grows but bucket[1] drops; must be stored as new baseline.
	_, valid, reason := m.Convert(point(12, 120, []uint64{5, 5}))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// Post-reset growth: must be diffed against the reset point, not the pre-reset baseline.
	out, valid, _ := m.Convert(point(14, 140, []uint64{7, 6}))
	require.True(t, valid)
	assert.Equal(t, uint64(2), out.HistogramValue.Count)
	assert.InDelta(t, 20.0, out.HistogramValue.Sum, 1e-9)
	assert.Equal(t, []uint64{2, 1}, out.HistogramValue.BucketCounts)
}

func TestMetricTracker_ConvertExponentialHistogramPositiveBucketResetRecovery(t *testing.T) {
	miExpHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeExponentialHistogram,
		MetricName:             "exp_hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64, posCounts []uint64) MetricPoint {
		return MetricPoint{
			Identity: miExpHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				ExponentialHistogramValue: &ExponentialHistogramPoint{
					Count: count,
					Sum:   sum,
					Scale: 0,
					Positive: ExponentialBuckets{
						Offset:       0,
						BucketCounts: posCounts,
					},
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	// Initial baseline.
	m.Convert(point(8, 80, []uint64{5, 3}))

	// Reset: count grows but a positive bucket shrinks; stored as new baseline.
	_, valid, reason := m.Convert(point(9, 90, []uint64{4, 3}))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// Post-reset growth: must be diffed against the reset point, not the pre-reset baseline.
	out, valid, _ := m.Convert(point(11, 110, []uint64{6, 4}))
	require.True(t, valid)
	assert.Equal(t, uint64(2), out.ExponentialHistogramPoint.Count)
	assert.InDelta(t, 20.0, out.ExponentialHistogramPoint.Sum, 1e-9)
}

func TestMetricTracker_ConvertExponentialHistogramZeroCountResetRecovery(t *testing.T) {
	miExpHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeExponentialHistogram,
		MetricName:             "exp_hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count, zeroCount uint64, posCounts []uint64) MetricPoint {
		return MetricPoint{
			Identity: miExpHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				ExponentialHistogramValue: &ExponentialHistogramPoint{
					Count:     count,
					ZeroCount: zeroCount,
					Scale:     0,
					Positive: ExponentialBuckets{
						Offset:       0,
						BucketCounts: posCounts,
					},
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	// Initial baseline.
	m.Convert(point(100, 90, []uint64{10}))

	// Reset: count and buckets grow but zero count shrinks; stored as new baseline.
	_, valid, reason := m.Convert(point(110, 10, []uint64{100}))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// Post-reset growth: must be diffed against the reset point, not the pre-reset baseline.
	out, valid, _ := m.Convert(point(120, 15, []uint64{105}))
	require.True(t, valid)
	assert.Equal(t, uint64(10), out.ExponentialHistogramPoint.Count)
	assert.Equal(t, uint64(5), out.ExponentialHistogramPoint.ZeroCount)
	assert.Equal(t, []uint64{5}, out.ExponentialHistogramPoint.Positive.BucketCounts)
}

func TestMetricTracker_ConvertExponentialHistogramZeroCountWithThresholdIncrease(t *testing.T) {
	miExpHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeExponentialHistogram,
		MetricName:             "exp_hist",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count, zeroCount uint64, zeroThreshold float64, offset int32, posCounts []uint64) MetricPoint {
		return MetricPoint{
			Identity: miExpHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				ExponentialHistogramValue: &ExponentialHistogramPoint{
					Count:         count,
					ZeroCount:     zeroCount,
					ZeroThreshold: zeroThreshold,
					Scale:         0,
					Positive: ExponentialBuckets{
						Offset:       offset,
						BucketCounts: posCounts,
					},
				},
			},
		}
	}

	// Baseline has zero count 2 and buckets (1,2]=3, (2,4]=4. Raising the zero threshold
	// to 2 folds the (1,2] bucket into the zero bucket, so the comparable zero count is 5.
	baseline := func() MetricPoint { return point(9, 2, 0, 0, []uint64{3, 4}) }

	t.Run("increase after folding is not a reset", func(t *testing.T) {
		m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)
		m.Convert(baseline())

		out, valid, _ := m.Convert(point(11, 6, 2, 1, []uint64{5}))
		require.True(t, valid)
		assert.Equal(t, uint64(2), out.ExponentialHistogramPoint.Count)
		assert.Equal(t, uint64(1), out.ExponentialHistogramPoint.ZeroCount)
		assert.Equal(t, []uint64{1}, out.ExponentialHistogramPoint.Positive.BucketCounts)
	})

	t.Run("decrease below folded zero count is a reset", func(t *testing.T) {
		m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)
		m.Convert(baseline())

		_, valid, reason := m.Convert(point(10, 4, 2, 1, []uint64{6}))
		require.False(t, valid)
		assert.Equal(t, ReasonReset, reason)
	})
}

func TestMetricTracker_ConvertExponentialHistogramNegativeBucketResetRecovery(t *testing.T) {
	miExpHist := MetricIdentity{
		Resource:               pcommon.NewResource(),
		InstrumentationLibrary: pcommon.NewInstrumentationScope(),
		MetricType:             pmetric.MetricTypeExponentialHistogram,
		MetricName:             "exp_hist_neg",
		Attributes:             pcommon.NewMap(),
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	point := func(count uint64, sum float64, negCounts []uint64) MetricPoint {
		return MetricPoint{
			Identity: miExpHist,
			Value: ValuePoint{
				ObservedTimestamp: now,
				ExponentialHistogramValue: &ExponentialHistogramPoint{
					Count: count,
					Sum:   sum,
					Scale: 0,
					Positive: ExponentialBuckets{
						Offset:       0,
						BucketCounts: []uint64{2, 1},
					},
					Negative: ExponentialBuckets{
						Offset:       0,
						BucketCounts: negCounts,
					},
				},
			},
		}
	}

	m := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)

	// Initial baseline.
	m.Convert(point(8, 80, []uint64{5, 3}))

	// Reset: count grows but a negative bucket shrinks; stored as new baseline.
	_, valid, reason := m.Convert(point(9, 90, []uint64{4, 3}))
	require.False(t, valid)
	assert.Equal(t, ReasonReset, reason)

	// Post-reset growth: must be diffed against the reset point, not the pre-reset baseline.
	out, valid, _ := m.Convert(point(11, 110, []uint64{6, 4}))
	require.True(t, valid)
	assert.Equal(t, uint64(2), out.ExponentialHistogramPoint.Count)
	assert.InDelta(t, 20.0, out.ExponentialHistogramPoint.Sum, 1e-9)
	assert.Equal(t, []uint64{2, 1}, out.ExponentialHistogramPoint.Negative.BucketCounts)
}

func Test_metricTracker_removeStale(t *testing.T) {
	currentTime := pcommon.Timestamp(100)
	freshPoint := ValuePoint{
		ObservedTimestamp: currentTime,
	}
	stalePoint := ValuePoint{
		ObservedTimestamp: currentTime - 1,
	}

	type fields struct {
		MaxStaleness time.Duration
		States       map[string]*state
	}
	tests := []struct {
		name    string
		fields  fields
		wantOut map[string]*state
	}{
		{
			name: "Removes stale entry, leaves fresh entry",
			fields: fields{
				MaxStaleness: 0, // This logic isn't tested here
				States: map[string]*state{
					"stale": {
						prevPoint: stalePoint,
					},
					"fresh": {
						prevPoint: freshPoint,
					},
				},
			},
			wantOut: map[string]*state{
				"fresh": {
					prevPoint: freshPoint,
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := &MetricTracker{
				logger:       zap.NewNop(),
				maxStaleness: tt.fields.MaxStaleness,
			}
			for k, v := range tt.fields.States {
				tr.states.Store(k, v)
			}
			tr.removeStale(currentTime)

			gotOut := make(map[string]*state)
			tr.states.Range(func(key, value any) bool {
				gotOut[key.(string)] = value.(*state)
				return true
			})
			assert.Equal(t, tt.wantOut, gotOut)
		})
	}
}

func Test_metricTracker_sweeper(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	sweepEvent := make(chan pcommon.Timestamp)
	closed := &atomic.Bool{}

	onSweep := func(staleBefore pcommon.Timestamp) {
		sweepEvent <- staleBefore
	}

	tr := &MetricTracker{
		logger:       zap.NewNop(),
		maxStaleness: 1 * time.Millisecond,
	}

	start := time.Now()
	go func() {
		tr.sweeper(ctx, onSweep)
		closed.Store(true)
		close(sweepEvent)
	}()

	for i := 1; i <= 2; i++ {
		staleBefore := <-sweepEvent
		tickTime := time.Since(start) + tr.maxStaleness*time.Duration(i)
		require.False(t, closed.Load())
		assert.LessOrEqual(t, tr.maxStaleness, tickTime)
		assert.LessOrEqual(t, tr.maxStaleness, time.Since(staleBefore.AsTime()))
	}
	cancel()
	for range sweepEvent {
	}
	assert.True(t, closed.Load(), "Sweeper did not terminate.")
}

func TestMetricTracker_ConcurrentConvertAndRemoveStale(t *testing.T) {
	tr := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)
	now := time.Now()
	staleTS := pcommon.NewTimestampFromTime(now)
	staleBefore := pcommon.NewTimestampFromTime(now.Add(time.Minute))

	const numSeries = 64
	sumIDs := make([]MetricIdentity, numSeries)
	expIDs := make([]MetricIdentity, numSeries)
	for i := range numSeries {
		attrs := pcommon.NewMap()
		attrs.PutInt("series", int64(i))
		sumIDs[i] = MetricIdentity{
			Resource:               pcommon.NewResource(),
			InstrumentationLibrary: pcommon.NewInstrumentationScope(),
			MetricType:             pmetric.MetricTypeSum,
			MetricIsMonotonic:      true,
			MetricName:             fmt.Sprintf("sum_%d", i),
			Attributes:             attrs,
			MetricValueType:        pmetric.NumberDataPointValueTypeInt,
		}
		expIDs[i] = MetricIdentity{
			Resource:               pcommon.NewResource(),
			InstrumentationLibrary: pcommon.NewInstrumentationScope(),
			MetricType:             pmetric.MetricTypeExponentialHistogram,
			MetricName:             fmt.Sprintf("exp_%d", i),
			Attributes:             attrs,
		}
	}

	var negSeen atomic.Bool
	stop := make(chan struct{})
	var sweeperWG sync.WaitGroup
	sweeperWG.Go(func() {
		for {
			tr.removeStale(staleBefore)
			if tr.Streams() < 0 {
				negSeen.Store(true)
			}
			select {
			case <-stop:
				return
			default:
			}
		}
	})

	var workerWG sync.WaitGroup
	for w := range 4 {
		workerWG.Go(func() {
			for iter := range 400 {
				s := (iter + w*7) % numSeries
				tr.Convert(MetricPoint{
					Identity: sumIDs[s],
					Value: ValuePoint{
						ObservedTimestamp: staleTS,
						IntValue:          int64(iter + 1),
					},
				})
				// Exercise ExponentialHistogram initial Clone concurrently with
				// subsequent scale/zero-threshold coarsening on the same key.
				tr.Convert(MetricPoint{
					Identity: expIDs[s],
					Value: ValuePoint{
						ObservedTimestamp: staleTS,
						ExponentialHistogramValue: &ExponentialHistogramPoint{
							Count:         uint64(iter + 1),
							Sum:           float64(iter + 1),
							Scale:         int32(2 - (iter % 3)),
							ZeroThreshold: float64(iter % 3),
							Positive: ExponentialBuckets{
								Offset:       0,
								BucketCounts: []uint64{uint64(iter + 1)},
							},
						},
					},
				})
				if tr.Streams() < 0 {
					negSeen.Store(true)
				}
			}
		})
	}

	workerWG.Wait()
	close(stop)
	sweeperWG.Wait()

	assert.False(t, negSeen.Load(), "Streams() must never go negative under concurrent Convert and removeStale")

	tr.removeStale(pcommon.NewTimestampFromTime(now.Add(time.Hour)))
	assert.Equal(t, int64(0), tr.Streams())

	remaining := 0
	tr.states.Range(func(_, _ any) bool {
		remaining++
		return true
	})
	assert.Equal(t, 0, remaining)
}

func TestMetricTracker_RemoveStaleConcurrentSweeps(t *testing.T) {
	tr := NewMetricTracker(t.Context(), zap.NewNop(), 0, InitialValueKeep)
	now := time.Now()
	staleTS := pcommon.NewTimestampFromTime(now)
	freshTS := pcommon.NewTimestampFromTime(now.Add(2 * time.Minute))
	staleBefore := pcommon.NewTimestampFromTime(now.Add(time.Minute))

	const numStale = 200
	const numFresh = 50
	for i := range numStale + numFresh {
		attrs := pcommon.NewMap()
		attrs.PutInt("i", int64(i))
		ts := staleTS
		if i >= numStale {
			ts = freshTS
		}
		tr.Convert(MetricPoint{
			Identity: MetricIdentity{
				Resource:               pcommon.NewResource(),
				InstrumentationLibrary: pcommon.NewInstrumentationScope(),
				MetricType:             pmetric.MetricTypeSum,
				MetricIsMonotonic:      true,
				MetricName:             "req_total",
				Attributes:             attrs,
				MetricValueType:        pmetric.NumberDataPointValueTypeInt,
			},
			Value: ValuePoint{
				ObservedTimestamp: ts,
				IntValue:          10,
			},
		})
	}
	require.Equal(t, int64(numStale+numFresh), tr.Streams())

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			<-start
			tr.removeStale(staleBefore)
		})
	}
	close(start)
	wg.Wait()

	assert.Equal(t, int64(numFresh), tr.Streams(), "overlapping removeStale sweeps must not double-decrement Streams()")
}
