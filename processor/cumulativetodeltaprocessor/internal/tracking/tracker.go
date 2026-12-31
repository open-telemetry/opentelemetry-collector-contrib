// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package tracking // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/cumulativetodeltaprocessor/internal/tracking"

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/zap"
)

// Allocate a minimum of 64 bytes to the builder initially
const initialBytes = 64

// Reason constants surfaced by Convert. The Initial and BucketMismatch values
// match the processor's metadata.yaml `reason` attribute on the
// `cumulativetodelta_datapoints_dropped` metric. Reset is reported on every
// reset detection — sum and exponential-histogram resets drop the point and
// the reason is recorded on the dropped metric, while histogram resets pass
// the point through with the full cumulative value (see
// processor_telemetry_test.go for the case).
const (
	ReasonReset          = "reset"
	ReasonInitial        = "initial"
	ReasonBucketMismatch = "bucket_mismatch"
)

type InitialValue int

const (
	InitialValueAuto InitialValue = iota
	InitialValueKeep
	InitialValueDrop
)

func (i *InitialValue) String() string {
	switch *i {
	case InitialValueAuto:
		return "auto"
	case InitialValueKeep:
		return "keep"
	case InitialValueDrop:
		return "drop"
	}
	return "unknown"
}

func (i *InitialValue) UnmarshalText(text []byte) error {
	switch string(text) {
	case "auto":
		*i = InitialValueAuto
	case "keep":
		*i = InitialValueKeep
	case "drop":
		*i = InitialValueDrop
	default:
		return fmt.Errorf("unknown initial_value: %s", text)
	}
	return nil
}

var identityBufferPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, initialBytes))
	},
}

type state struct {
	sync.Mutex
	prevPoint ValuePoint
}

type DeltaValue struct {
	StartTimestamp            pcommon.Timestamp
	FloatValue                float64
	IntValue                  int64
	HistogramValue            *HistogramPoint
	ExponentialHistogramPoint *ExponentialHistogramPoint
}

func NewMetricTracker(ctx context.Context, logger *zap.Logger, maxStaleness time.Duration, initialValue InitialValue) *MetricTracker {
	t := &MetricTracker{
		logger:       logger,
		maxStaleness: maxStaleness,
		initialValue: initialValue,
		startTime:    pcommon.NewTimestampFromTime(time.Now()),
	}
	if maxStaleness > 0 {
		go t.sweeper(ctx, t.removeStale)
	}
	return t
}

type MetricTracker struct {
	logger       *zap.Logger
	maxStaleness time.Duration
	states       sync.Map
	streams      atomic.Int64
	initialValue InitialValue
	startTime    pcommon.Timestamp
}

// Streams returns the number of metric streams currently tracked.
func (t *MetricTracker) Streams() int64 {
	return t.streams.Load()
}

// isMonotonicHistogram reports if a histogram is monotonic.
// A histogram is not monotonic when there is a drop in the total count or a bucket count.
func isMonotonicHistogram(value, prevValue *HistogramPoint) bool {
	if value.Count < prevValue.Count {
		return false
	}

	for index, prevBucket := range prevValue.BucketCounts {
		if value.BucketCounts[index] < prevBucket {
			return false
		}
	}

	return true
}

func (t *MetricTracker) Convert(in MetricPoint) (out DeltaValue, valid bool, reason string) {
	metricID := in.Identity
	metricPoint := in.Value
	if !metricID.IsSupportedMetricType() {
		return out, valid, reason
	}

	// NaN is used to signal "stale" metrics.
	// These are ignored for now.
	// https://github.com/open-telemetry/opentelemetry-collector/pull/3423
	if metricID.IsFloatVal() && math.IsNaN(metricPoint.FloatValue) {
		return out, valid, reason
	}

	b := identityBufferPool.Get().(*bytes.Buffer)
	b.Reset()
	metricID.Write(b)
	hashableID := b.String()
	identityBufferPool.Put(b)

	s, ok := t.states.Load(hashableID)
	if !ok {
		newS := &state{
			prevPoint: metricPoint,
		}
		// Lock newS before publishing it to t.states so a concurrent
		// removeStale sweep cannot evict it and decrement t.streams before
		// t.streams.Add(1) completes, and so a concurrent Convert cannot
		// mutate prevPoint before we finish cloning the initial value.
		newS.Lock()
		s, ok = t.states.LoadOrStore(hashableID, newS)
		if !ok {
			defer newS.Unlock()
			t.streams.Add(1)
			switch metricID.MetricType {
			case pmetric.MetricTypeHistogram:
				val := metricPoint.HistogramValue.Clone()
				out.HistogramValue = &val
			case pmetric.MetricTypeExponentialHistogram:
				val := metricPoint.ExponentialHistogramValue.Clone()
				out.ExponentialHistogramPoint = &val
			case pmetric.MetricTypeSum:
				out.IntValue = metricPoint.IntValue
				out.FloatValue = metricPoint.FloatValue
			case pmetric.MetricTypeEmpty, pmetric.MetricTypeGauge, pmetric.MetricTypeSummary:
			}
			switch t.initialValue {
			case InitialValueAuto:
				if metricID.StartTimestamp < t.startTime || metricPoint.ObservedTimestamp == metricID.StartTimestamp {
					reason = ReasonInitial
					return out, valid, reason
				}
				out.StartTimestamp = metricID.StartTimestamp
				valid = true
			case InitialValueKeep:
				valid = true
			case InitialValueDrop:
				reason = ReasonInitial
			}
			return out, valid, reason
		}
		newS.Unlock()
	}

	valid = true

	state := s.(*state)
	state.Lock()
	defer state.Unlock()

	out.StartTimestamp = state.prevPoint.ObservedTimestamp

	switch metricID.MetricType {
	case pmetric.MetricTypeHistogram:
		value := metricPoint.HistogramValue
		prevValue := state.prevPoint.HistogramValue

		if len(value.BucketCounts) != len(prevValue.BucketCounts) {
			valid = false
			reason = ReasonBucketMismatch
			t.logger.Warn("Points in histogram series have different numbers of buckets; some data will be dropped")
		} else if !slices.Equal(value.BucketBounds, prevValue.BucketBounds) {
			valid = false
			reason = ReasonBucketMismatch
			t.logger.Warn("Points in histogram series have different bucket boundaries; some data will be dropped")
		}

		delta := value.Clone()

		// Calculate deltas unless there was a reset.
		if valid {
			// Reset check runs before any NaN substitution so that a reset frame
			// with NaN Sum is stored as-is (preserving NaN in the new baseline)
			// rather than carrying forward the pre-reset Sum.
			if !isMonotonicHistogram(&delta, prevValue) {
				state.prevPoint = metricPoint
				return out, false, ReasonReset
			}
			delta.Count -= prevValue.Count
			delta.Sum -= prevValue.Sum
			if math.IsNaN(delta.Sum) {
				// NaN delta arises when the current point's Sum is NaN (unset).
				// Emit zero for the delta and carry the previous Sum forward in
				// the stored baseline so that subsequent non-NaN points still
				// compute correct deltas.
				delta.Sum = 0
				if math.IsNaN(value.Sum) {
					histCopy := value.Clone()
					histCopy.Sum = prevValue.Sum
					metricPoint.HistogramValue = &histCopy
				}
			}
			for index, prevBucket := range prevValue.BucketCounts {
				delta.BucketCounts[index] -= prevBucket
			}
		}

		out.HistogramValue = &delta

	case pmetric.MetricTypeExponentialHistogram:
		value := metricPoint.ExponentialHistogramValue
		prevValue := state.prevPoint.ExponentialHistogramValue

		// Count and ZeroThreshold should only increase when merging, and Scale should only decrease.
		if value.Count < prevValue.Count || value.ZeroThreshold < prevValue.ZeroThreshold || value.Scale > prevValue.Scale {
			state.prevPoint = metricPoint
			return out, false, ReasonReset
		}

		delta := value.Clone()
		delta.Count -= prevValue.Count
		delta.Sum -= prevValue.Sum

		if value.ZeroThreshold > prevValue.ZeroThreshold {
			// Coarsen previous histogram zero bucket to match the new histogram.
			// Find the bucket the threshold falls into, i.e.
			// the greatest i such that 2**(2**(-scale) * index) < threshold
			scaleFactor := math.Ldexp(math.Log2E, int(prevValue.Scale))
			thresholdBucket := int32(math.Ceil(math.Log(value.ZeroThreshold)*scaleFactor) - 1)
			// If the bucket the threshold falls into is populated in the old histogram,
			// then it must also be populated in the new histogram, which has ill-defined semantics,
			// so we will assume this doesn't happen instead of adjusting the threshold as recommended in the spec.
			prevValue.ZeroCount += prevValue.Positive.TrimZeros(thresholdBucket)
			prevValue.ZeroCount += prevValue.Negative.TrimZeros(thresholdBucket)
		}
		// ZeroCount should only increase, so a decrease means the stream was reset.
		if value.ZeroCount < prevValue.ZeroCount {
			state.prevPoint = metricPoint
			return out, false, ReasonReset
		}
		delta.ZeroCount -= prevValue.ZeroCount

		if value.Scale < prevValue.Scale {
			// Coarsen previous histogram buckets to match the new histogram.
			bitsLost := prevValue.Scale - value.Scale
			prevValue.Scale = value.Scale
			prevValue.Positive = prevValue.Positive.Coarsen(bitsLost)
			prevValue.Negative = prevValue.Negative.Coarsen(bitsLost)
		}
		var reset bool
		delta.Positive, reset = value.Positive.Diff(&prevValue.Positive)
		if reset {
			state.prevPoint = metricPoint
			return out, false, ReasonReset
		}
		delta.Negative, reset = value.Negative.Diff(&prevValue.Negative)
		if reset {
			state.prevPoint = metricPoint
			return out, false, ReasonReset
		}

		// Same NaN Sum handling as for regular histograms. It runs after the reset checks so that
		// a reset frame with NaN Sum is stored as-is rather than carrying forward the pre-reset Sum.
		if math.IsNaN(delta.Sum) {
			delta.Sum = 0
			if math.IsNaN(value.Sum) {
				expHistCopy := value.Clone()
				expHistCopy.Sum = prevValue.Sum
				metricPoint.ExponentialHistogramValue = &expHistCopy
			}
		}

		out.ExponentialHistogramPoint = &delta

	case pmetric.MetricTypeSum:
		if metricID.IsFloatVal() {
			value := metricPoint.FloatValue
			prevValue := state.prevPoint.FloatValue
			delta := value - prevValue

			// Detect reset (non-monotonic sums are not converted)
			if value < prevValue {
				valid = false
				reason = ReasonReset
			}

			out.FloatValue = delta
		} else {
			value := metricPoint.IntValue
			prevValue := state.prevPoint.IntValue
			delta := value - prevValue

			// Detect reset (non-monotonic sums are not converted)
			if value < prevValue {
				valid = false
				reason = ReasonReset
			}

			out.IntValue = delta
		}
	case pmetric.MetricTypeEmpty, pmetric.MetricTypeGauge, pmetric.MetricTypeSummary:
	}

	state.prevPoint = metricPoint
	return out, valid, reason
}

func (t *MetricTracker) removeStale(staleBefore pcommon.Timestamp) {
	t.states.Range(func(key, value any) bool {
		s := value.(*state)

		// Hold s.Lock() across the staleness check and CompareAndDelete so:
		//  * We never evict a state that Convert just refreshed to a newer
		//    ObservedTimestamp, or a newly inserted state before its
		//    t.streams.Add(1) completes.
		//  * t.streams.Add(-1) runs only when CompareAndDelete actually
		//    removes this exact *state entry, preventing double-decrements.
		//
		// A Convert goroutine that loaded s from t.states before
		// CompareAndDelete may still acquire s.Lock() after eviction and diff
		// once against the evicted state; its update to the detached *state is
		// discarded and the next observation initializes a fresh entry.
		// Lock ordering is strictly s.Mutex -> sync.Map everywhere.
		s.Lock()
		removed := s.prevPoint.ObservedTimestamp < staleBefore && t.states.CompareAndDelete(key, s)
		if removed {
			t.streams.Add(-1)
		}
		s.Unlock()
		if removed {
			t.logger.Debug("removing stale state key", zap.String("key", key.(string)))
		}
		return true
	})
}

func (t *MetricTracker) sweeper(ctx context.Context, remove func(pcommon.Timestamp)) {
	ticker := time.NewTicker(t.maxStaleness)
	for {
		select {
		case currentTime := <-ticker.C:
			staleBefore := pcommon.NewTimestampFromTime(currentTime.Add(-t.maxStaleness))
			remove(staleBefore)
		case <-ctx.Done():
			ticker.Stop()
			return
		}
	}
}
