// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package aggregateutil // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/aggregateutil"

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func CopyMetricDetails(from, to pmetric.Metric) {
	to.SetName(from.Name())
	to.SetUnit(from.Unit())
	to.SetDescription(from.Description())
	//exhaustive:enforce
	switch from.Type() {
	case pmetric.MetricTypeGauge:
		to.SetEmptyGauge()
	case pmetric.MetricTypeSum:
		to.SetEmptySum().SetAggregationTemporality(from.Sum().AggregationTemporality())
		to.Sum().SetIsMonotonic(from.Sum().IsMonotonic())
	case pmetric.MetricTypeHistogram:
		to.SetEmptyHistogram().SetAggregationTemporality(from.Histogram().AggregationTemporality())
	case pmetric.MetricTypeExponentialHistogram:
		to.SetEmptyExponentialHistogram().SetAggregationTemporality(from.ExponentialHistogram().AggregationTemporality())
	case pmetric.MetricTypeSummary:
		to.SetEmptySummary()
	}
}

func FilterAttrs(metric pmetric.Metric, filterAttrKeys []string) {
	// filterAttrKeys being nil means the filter is to be skipped.
	if filterAttrKeys == nil {
		return
	}
	// filterAttrKeys being empty means it is explicitly expected to filter
	// against an empty label set, which is functionally the same as removing
	// all attributes.
	if len(filterAttrKeys) == 0 {
		RangeDataPointAttributes(metric, func(attrs pcommon.Map) bool {
			attrs.Clear()
			return true
		})
	}
	// filterAttrKeys having provided attributes means the filter continues
	// as normal.
	RangeDataPointAttributes(metric, func(attrs pcommon.Map) bool {
		attrs.RemoveIf(func(k string, _ pcommon.Value) bool {
			return !slices.Contains(filterAttrKeys, k)
		})
		return true
	})
}

func GroupDataPoints(metric pmetric.Metric, ag *AggGroups) {
	switch metric.Type() {
	case pmetric.MetricTypeGauge:
		if ag.gauge == nil {
			ag.gauge = map[string]pmetric.NumberDataPointSlice{}
		}
		groupNumberDataPoints(metric.Gauge().DataPoints(), false, ag.gauge)
	case pmetric.MetricTypeSum:
		if ag.sum == nil {
			ag.sum = map[string]pmetric.NumberDataPointSlice{}
		}
		groupByStartTime := metric.Sum().AggregationTemporality() == pmetric.AggregationTemporalityDelta
		groupNumberDataPoints(metric.Sum().DataPoints(), groupByStartTime, ag.sum)
	case pmetric.MetricTypeHistogram:
		if ag.histogram == nil {
			ag.histogram = map[string]pmetric.HistogramDataPointSlice{}
		}
		groupByStartTime := metric.Histogram().AggregationTemporality() == pmetric.AggregationTemporalityDelta
		groupHistogramDataPoints(metric.Histogram().DataPoints(), groupByStartTime, ag.histogram)
	case pmetric.MetricTypeExponentialHistogram:
		if ag.expHistogram == nil {
			ag.expHistogram = map[string]pmetric.ExponentialHistogramDataPointSlice{}
		}
		groupByStartTime := metric.ExponentialHistogram().AggregationTemporality() == pmetric.AggregationTemporalityDelta
		groupExponentialHistogramDataPoints(metric.ExponentialHistogram().DataPoints(), groupByStartTime, ag.expHistogram)
	}
}

// MergeDataPoints merges the groups into to. If exponential histogram
// aggregation cannot be represented within its bucket budget, neither to nor
// the groups are modified.
func MergeDataPoints(to pmetric.Metric, aggType AggregationType, ag AggGroups) error {
	switch to.Type() {
	case pmetric.MetricTypeGauge:
		mergeNumberDataPoints(ag.gauge, aggType, to.Gauge().DataPoints())
	case pmetric.MetricTypeSum:
		mergeNumberDataPoints(ag.sum, aggType, to.Sum().DataPoints())
	case pmetric.MetricTypeHistogram:
		mergeHistogramDataPoints(ag.histogram, to.Histogram().DataPoints())
	case pmetric.MetricTypeExponentialHistogram:
		for _, dps := range ag.expHistogram {
			if err := preflightExponentialHistogram(dps); err != nil {
				return err
			}
		}
		mergeExponentialHistogramDataPoints(ag.expHistogram, to.ExponentialHistogram().DataPoints())
	}
	return nil
}

// AggregateMetric applies prepare to the input before grouping and merging its
// points. Exponential histogram inputs are copied so a rejected aggregation
// preserves the original metric, including its attributes.
func AggregateMetric(metric pmetric.Metric, aggType AggregationType, prepare func(pmetric.Metric)) error {
	input := metric
	if metric.Type() == pmetric.MetricTypeExponentialHistogram {
		input = pmetric.NewMetric()
		metric.CopyTo(input)
	}
	prepare(input)
	var ag AggGroups
	GroupDataPoints(input, &ag)
	out := pmetric.NewMetric()
	CopyMetricDetails(input, out)
	if err := MergeDataPoints(out, aggType, ag); err != nil {
		return err
	}
	out.MoveTo(metric)
	return nil
}

// RangeDataPointAttributes calls f sequentially on attributes of every metric data point.
// The iteration terminates if f returns false.
func RangeDataPointAttributes(metric pmetric.Metric, f func(pcommon.Map) bool) {
	//exhaustive:enforce
	switch metric.Type() {
	case pmetric.MetricTypeGauge:
		for i := 0; i < metric.Gauge().DataPoints().Len(); i++ {
			dp := metric.Gauge().DataPoints().At(i)
			if !f(dp.Attributes()) {
				return
			}
		}
	case pmetric.MetricTypeSum:
		for i := 0; i < metric.Sum().DataPoints().Len(); i++ {
			dp := metric.Sum().DataPoints().At(i)
			if !f(dp.Attributes()) {
				return
			}
		}
	case pmetric.MetricTypeHistogram:
		for i := 0; i < metric.Histogram().DataPoints().Len(); i++ {
			dp := metric.Histogram().DataPoints().At(i)
			if !f(dp.Attributes()) {
				return
			}
		}
	case pmetric.MetricTypeExponentialHistogram:
		for i := 0; i < metric.ExponentialHistogram().DataPoints().Len(); i++ {
			dp := metric.ExponentialHistogram().DataPoints().At(i)
			if !f(dp.Attributes()) {
				return
			}
		}
	case pmetric.MetricTypeSummary:
		for i := 0; i < metric.Summary().DataPoints().Len(); i++ {
			dp := metric.Summary().DataPoints().At(i)
			if !f(dp.Attributes()) {
				return
			}
		}
	}
}

func mergeNumberDataPoints(dpsMap map[string]pmetric.NumberDataPointSlice, agg AggregationType, to pmetric.NumberDataPointSlice) {
	for _, dps := range dpsMap {
		dp := to.AppendEmpty()
		dps.At(0).MoveTo(dp)
		switch dp.ValueType() {
		case pmetric.NumberDataPointValueTypeDouble:
			medianNumbers := []float64{dp.DoubleValue()}
			for i := 1; i < dps.Len(); i++ {
				switch agg {
				case Sum, Mean:
					dp.SetDoubleValue(dp.DoubleValue() + doubleVal(dps.At(i)))
				case Max:
					dp.SetDoubleValue(math.Max(dp.DoubleValue(), doubleVal(dps.At(i))))
				case Min:
					dp.SetDoubleValue(math.Min(dp.DoubleValue(), doubleVal(dps.At(i))))
				case Median:
					medianNumbers = append(medianNumbers, doubleVal(dps.At(i)))
				case Count:
					dp.SetDoubleValue(float64(dps.Len()))
				}
				if dps.At(i).StartTimestamp() < dp.StartTimestamp() {
					dp.SetStartTimestamp(dps.At(i).StartTimestamp())
				}
			}
			if agg == Mean {
				dp.SetDoubleValue(dp.DoubleValue() / float64(dps.Len()))
			}
			if agg == Median {
				if len(medianNumbers) == 1 {
					dp.SetDoubleValue(medianNumbers[0])
				} else {
					sort.Float64s(medianNumbers)
					mNumber := len(medianNumbers) / 2
					if math.Mod(float64(len(medianNumbers)), 2) != 0 {
						dp.SetDoubleValue(medianNumbers[mNumber])
					} else {
						dp.SetDoubleValue((medianNumbers[mNumber-1] + medianNumbers[mNumber]) / 2)
					}
				}
			}
		case pmetric.NumberDataPointValueTypeInt:
			medianNumbers := []int64{dp.IntValue()}
			for i := 1; i < dps.Len(); i++ {
				switch agg {
				case Sum, Mean:
					dp.SetIntValue(dp.IntValue() + intVal(dps.At(i)))
				case Max:
					if dp.IntValue() < intVal(dps.At(i)) {
						dp.SetIntValue(intVal(dps.At(i)))
					}
				case Min:
					if dp.IntValue() > intVal(dps.At(i)) {
						dp.SetIntValue(intVal(dps.At(i)))
					}
				case Median:
					medianNumbers = append(medianNumbers, intVal(dps.At(i)))
				case Count:
					dp.SetIntValue(int64(dps.Len()))
				}
				if dps.At(i).StartTimestamp() < dp.StartTimestamp() {
					dp.SetStartTimestamp(dps.At(i).StartTimestamp())
				}
			}
			if agg == Median {
				if len(medianNumbers) == 1 {
					dp.SetIntValue(medianNumbers[0])
				} else {
					slices.Sort(medianNumbers)
					mNumber := len(medianNumbers) / 2
					if math.Mod(float64(len(medianNumbers)), 2) != 0 {
						dp.SetIntValue(medianNumbers[mNumber])
					} else {
						dp.SetIntValue((medianNumbers[mNumber-1] + medianNumbers[mNumber]) / 2)
					}
				}
			}
			if agg == Mean {
				dp.SetIntValue(dp.IntValue() / int64(dps.Len()))
			}
		}
	}
}

func doubleVal(dp pmetric.NumberDataPoint) float64 {
	switch dp.ValueType() {
	case pmetric.NumberDataPointValueTypeDouble:
		return dp.DoubleValue()
	case pmetric.NumberDataPointValueTypeInt:
		return float64(dp.IntValue())
	}
	return 0
}

func intVal(dp pmetric.NumberDataPoint) int64 {
	switch dp.ValueType() {
	case pmetric.NumberDataPointValueTypeDouble:
		return int64(dp.DoubleValue())
	case pmetric.NumberDataPointValueTypeInt:
		return dp.IntValue()
	}
	return 0
}

func mergeHistogramDataPoints(dpsMap map[string]pmetric.HistogramDataPointSlice, to pmetric.HistogramDataPointSlice) {
	for _, dps := range dpsMap {
		dp := to.AppendEmpty()
		dps.At(0).MoveTo(dp)
		counts := dp.BucketCounts()
		for i := 1; i < dps.Len(); i++ {
			if dps.At(i).Count() == 0 {
				continue
			}
			dp.SetCount(dp.Count() + dps.At(i).Count())
			// Sum is optional: only keep an aggregate sum while every merged
			// datapoint carries one. Once any contributor lacks a sum the total
			// is unknowable, so drop it rather than treating absent as zero.
			if dp.HasSum() && dps.At(i).HasSum() {
				dp.SetSum(dp.Sum() + dps.At(i).Sum())
			} else {
				dp.RemoveSum()
			}
			if dp.HasMin() && dp.Min() > dps.At(i).Min() {
				dp.SetMin(dps.At(i).Min())
			}
			if dp.HasMax() && dp.Max() < dps.At(i).Max() {
				dp.SetMax(dps.At(i).Max())
			}
			for b := 0; b < dps.At(i).BucketCounts().Len(); b++ {
				counts.SetAt(b, counts.At(b)+dps.At(i).BucketCounts().At(b))
			}
			dps.At(i).Exemplars().MoveAndAppendTo(dp.Exemplars())
			if dps.At(i).StartTimestamp() < dp.StartTimestamp() {
				dp.SetStartTimestamp(dps.At(i).StartTimestamp())
			}
		}
	}
}

func mergeExponentialHistogramDataPoints(dpsMap map[string]pmetric.ExponentialHistogramDataPointSlice,
	to pmetric.ExponentialHistogramDataPointSlice,
) {
	for _, dps := range dpsMap {
		dp := to.AppendEmpty()
		dps.At(0).MoveTo(dp)

		for i := 1; i < dps.Len(); i++ {
			if dps.At(i).Count() == 0 {
				continue
			}
			dp.SetCount(dp.Count() + dps.At(i).Count())
			// Sum is optional on histogram datapoints. Keep the aggregated sum only
			// while every merged datapoint carries one; if any is missing a sum, the
			// total would be incomplete, so drop it entirely.
			if dp.HasSum() && dps.At(i).HasSum() {
				dp.SetSum(dp.Sum() + dps.At(i).Sum())
			} else {
				dp.RemoveSum()
			}
			dp.SetZeroCount(dp.ZeroCount() + dps.At(i).ZeroCount())
			if dp.HasMin() && dp.Min() > dps.At(i).Min() {
				dp.SetMin(dps.At(i).Min())
			}
			if dp.HasMax() && dp.Max() < dps.At(i).Max() {
				dp.SetMax(dps.At(i).Max())
			}

			mergeExponentialHistogramSide(dp.Negative(), dps.At(i).Negative())
			mergeExponentialHistogramSide(dp.Positive(), dps.At(i).Positive())

			dps.At(i).Exemplars().MoveAndAppendTo(dp.Exemplars())
			if dps.At(i).StartTimestamp() < dp.StartTimestamp() {
				dp.SetStartTimestamp(dps.At(i).StartTimestamp())
			}
		}
	}
}

// A dense output may grow to this many buckets per side, or the largest
// already-allocated input on that side if larger. This bounds newly introduced
// allocation without rejecting an existing large histogram solely for its size.
const exponentialHistogramBucketBudget = 16384

type exponentialHistogramRange struct {
	low, high   int64
	maxInputLen int64
	present     bool
}

func (r *exponentialHistogramRange) add(side pmetric.ExponentialHistogramDataPointBuckets) error {
	n := int64(side.BucketCounts().Len())
	if n == 0 {
		return nil
	}
	low := int64(side.Offset())
	if n-1 > math.MaxInt32-low {
		return errors.New("exponential histogram bucket index exceeds int32")
	}
	high := low + n - 1
	if !r.present {
		r.low, r.high, r.present = low, high, true
	} else {
		r.low, r.high = min(r.low, low), max(r.high, high)
	}
	r.maxInputLen = max(r.maxInputLen, n)
	return nil
}

func (r exponentialHistogramRange) check() error {
	budget := max(int64(exponentialHistogramBucketBudget), r.maxInputLen)
	if r.present && r.high-r.low+1 > budget {
		return fmt.Errorf("exponential histogram bucket span %d exceeds budget %d", r.high-r.low+1, budget)
	}
	return nil
}

// Check every group before mutating any group or allocating a dense output.
// Count and total represented observations are checked independently; the
// latter also prevents bucket addition overflow on inconsistent inputs.
func preflightExponentialHistogram(dps pmetric.ExponentialHistogramDataPointSlice) error {
	var positive, negative exponentialHistogramRange
	var count, observations uint64
	for i := 0; i < dps.Len(); i++ {
		dp := dps.At(i)
		if i > 0 && dp.Count() == 0 {
			continue
		}
		if dp.Count() > math.MaxUint64-count {
			return errors.New("exponential histogram count overflow")
		}
		count += dp.Count()
		if dp.ZeroCount() > math.MaxUint64-observations {
			return errors.New("exponential histogram observation count overflow")
		}
		observations += dp.ZeroCount()
		for _, pair := range []struct {
			side pmetric.ExponentialHistogramDataPointBuckets
			span *exponentialHistogramRange
		}{{dp.Positive(), &positive}, {dp.Negative(), &negative}} {
			if err := pair.span.add(pair.side); err != nil {
				return err
			}
			buckets := pair.side.BucketCounts()
			for j := 0; j < buckets.Len(); j++ {
				n := buckets.At(j)
				if n > math.MaxUint64-observations {
					return errors.New("exponential histogram observation count overflow")
				}
				observations += n
			}
		}
	}
	if err := positive.check(); err != nil {
		return err
	}
	return negative.check()
}

func mergeExponentialHistogramSide(tgt, src pmetric.ExponentialHistogramDataPointBuckets) {
	if src.BucketCounts().Len() == 0 {
		return
	}
	differentOffsets := tgt.Offset() != src.Offset()
	if tgt.BucketCounts().Len() == 0 {
		src.BucketCounts().CopyTo(tgt.BucketCounts())
		tgt.SetOffset(src.Offset())
	} else {
		mergeExponentialHistogramBuckets(tgt.BucketCounts(), src.BucketCounts(), tgt.Offset(), src.Offset())
		tgt.SetOffset(min(tgt.Offset(), src.Offset()))
	}
	if differentOffsets {
		trimBuckets(tgt)
	}
}

// The complete group must pass preflightExponentialHistogram before merging.
func mergeExponentialHistogramBuckets(tgt, src pcommon.UInt64Slice, tgtOff, srcOff int32) {
	// Both data points have the same offset - simple element-wise addition
	if tgtOff == srcOff {
		for b := 0; b < src.Len(); b++ {
			if b < tgt.Len() {
				tgt.SetAt(b, tgt.At(b)+src.At(b))
			} else {
				tgt.Append(src.At(b))
			}
		}
		return
	}

	// Start with the lower-offset buckets so the same index calculation works in either order.
	if srcOff < tgtOff {
		if src.Len() == 0 {
			return
		}
		higher := pcommon.NewUInt64Slice()
		tgt.MoveTo(higher)
		src.CopyTo(tgt)
		src = higher
		tgtOff, srcOff = srcOff, tgtOff
	}

	// Source offset is greater than target offset - source data point covers higher values
	for b := 0; b < src.Len(); b++ {
		count := src.At(b)
		if count == 0 {
			continue
		}

		idx := int(int64(b) + int64(srcOff) - int64(tgtOff))
		if idx >= 0 {
			if idx < tgt.Len() {
				tgt.SetAt(idx, tgt.At(idx)+count)
			} else {
				for tgt.Len() <= idx {
					tgt.Append(0)
				}
				tgt.SetAt(idx, tgt.At(idx)+count)
			}
		}
	}
}

func trimBuckets(side pmetric.ExponentialHistogramDataPointBuckets) {
	buckets := side.BucketCounts()
	zeroCount := 0
	for i := 0; i < buckets.Len() && buckets.At(i) == 0; i++ {
		zeroCount++
	}

	if zeroCount == 0 {
		return
	}
	offset := int64(side.Offset()) + int64(zeroCount)
	if offset > math.MaxInt32 {
		if zeroCount != buckets.Len() {
			// The original encoded range retains the populated index; an
			// int32 offset cannot represent it after trimming.
			return
		}
		// Empty buckets have no meaningful offset.
		offset = math.MaxInt32
	}

	newBuckets := make([]uint64, buckets.Len()-zeroCount)
	for i := zeroCount; i < buckets.Len(); i++ {
		newBuckets[i-zeroCount] = buckets.At(i)
	}
	buckets.FromRaw(newBuckets)
	side.SetOffset(int32(offset))
}

func groupNumberDataPoints(dps pmetric.NumberDataPointSlice, useStartTime bool,
	dpsByAttrsAndTs map[string]pmetric.NumberDataPointSlice,
) {
	var keyHashParts []any
	for i := 0; i < dps.Len(); i++ {
		if useStartTime {
			keyHashParts = []any{dps.At(i).StartTimestamp().String()}
		}
		key := dataPointHashKey(dps.At(i).Attributes(), dps.At(i).Timestamp(), keyHashParts...)
		if _, ok := dpsByAttrsAndTs[key]; !ok {
			dpsByAttrsAndTs[key] = pmetric.NewNumberDataPointSlice()
		}
		dps.At(i).MoveTo(dpsByAttrsAndTs[key].AppendEmpty())
	}
}

func groupHistogramDataPoints(dps pmetric.HistogramDataPointSlice, useStartTime bool,
	dpsByAttrsAndTs map[string]pmetric.HistogramDataPointSlice,
) {
	for i := 0; i < dps.Len(); i++ {
		dp := dps.At(i)
		keyHashParts := make([]any, 0, dp.ExplicitBounds().Len()+4)
		for b := 0; b < dp.ExplicitBounds().Len(); b++ {
			keyHashParts = append(keyHashParts, dp.ExplicitBounds().At(b))
		}
		if useStartTime {
			keyHashParts = append(keyHashParts, dp.StartTimestamp().String())
		}

		keyHashParts = append(keyHashParts, dp.HasMin(), dp.HasMax(), uint32(dp.Flags()))
		key := dataPointHashKey(dps.At(i).Attributes(), dp.Timestamp(), keyHashParts...)
		if _, ok := dpsByAttrsAndTs[key]; !ok {
			dpsByAttrsAndTs[key] = pmetric.NewHistogramDataPointSlice()
		}
		dp.MoveTo(dpsByAttrsAndTs[key].AppendEmpty())
	}
}

func groupExponentialHistogramDataPoints(dps pmetric.ExponentialHistogramDataPointSlice, useStartTime bool,
	dpsByAttrsAndTs map[string]pmetric.ExponentialHistogramDataPointSlice,
) {
	for i := 0; i < dps.Len(); i++ {
		dp := dps.At(i)
		keyHashParts := make([]any, 0, 4)
		keyHashParts = append(keyHashParts, dp.Scale(), dp.HasMin(), dp.HasMax(), uint32(dp.Flags()))
		if useStartTime {
			keyHashParts = append(keyHashParts, dp.StartTimestamp().String())
		}
		key := dataPointHashKey(dps.At(i).Attributes(), dp.Timestamp(), keyHashParts...)
		if _, ok := dpsByAttrsAndTs[key]; !ok {
			dpsByAttrsAndTs[key] = pmetric.NewExponentialHistogramDataPointSlice()
		}
		dp.MoveTo(dpsByAttrsAndTs[key].AppendEmpty())
	}
}

func dataPointHashKey(atts pcommon.Map, ts pcommon.Timestamp, other ...any) string {
	hashParts := []any{atts.AsRaw(), ts.String()}
	jsonStr, _ := json.Marshal(append(hashParts, other...))
	return string(jsonStr)
}
