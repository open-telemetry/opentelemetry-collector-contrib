// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sampling // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/internal/sampling"

import (
	"context"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/pkg/samplingpolicy"
)

type latency struct {
	logger           *zap.Logger
	thresholdMs      int64
	upperThresholdMs int64
}

var _ samplingpolicy.Evaluator = (*latency)(nil)

// NewLatency creates a policy evaluator sampling traces with a duration greater than a configured threshold
func NewLatency(settings component.TelemetrySettings, thresholdMs, upperThresholdMs int64) samplingpolicy.Evaluator {
	return &latency{
		logger:           settings.Logger,
		thresholdMs:      thresholdMs,
		upperThresholdMs: upperThresholdMs,
	}
}

// Evaluate looks at the trace data and returns a corresponding SamplingDecision.
func (l *latency) Evaluate(_ context.Context, _ pcommon.TraceID, traceData *samplingpolicy.TraceData) (samplingpolicy.Decision, error) {
	l.logger.Debug("Evaluating spans in latency filter")

	batches := traceData.ReceivedBatches

	var minTime pcommon.Timestamp
	var maxTime pcommon.Timestamp

	return hasSpanWithCondition(batches, func(span ptrace.Span) bool {
		startTime := span.StartTimestamp()
		if startTime != 0 && (minTime == 0 || startTime < minTime) {
			minTime = startTime
		}
		if maxTime == 0 || span.EndTimestamp() > maxTime {
			maxTime = span.EndTimestamp()
		}

		if minTime == 0 {
			return false
		}

		// Timestamps are already nanoseconds since epoch. Subtracting them
		// and dividing by a millisecond is the same truncation as
		// time.Duration.Milliseconds, without converting each value to time.Time.
		ms := int64(maxTime-minTime) / int64(time.Millisecond)
		if l.upperThresholdMs == 0 {
			return ms > l.thresholdMs
		}
		return l.thresholdMs < ms && ms <= l.upperThresholdMs
	}), nil
}

// IsStateful determines if an evaluator can be used for ingest time decisions.
// In the case of a latency evaluator that is only possible if no upper
// threshold is set as a trace can always get longer in duration and become
// NotSampled.
func (l *latency) IsStateful() bool {
	return l.upperThresholdMs > 0
}
