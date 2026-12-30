// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sampling

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/pkg/samplingpolicy"
)

func TestEvaluate_Latency(t *testing.T) {
	filter := NewLatency(componenttest.NewNopTelemetrySettings(), 5000, 0)

	traceID := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	now := time.Now()

	cases := []struct {
		Desc     string
		Spans    []spanWithTimeAndDuration
		Decision samplingpolicy.Decision
	}{
		{
			"trace duration shorter than threshold",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  4500 * time.Millisecond,
				},
			},
			samplingpolicy.NotSampled,
		},
		{
			"trace duration is equal to threshold",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  5000 * time.Millisecond,
				},
			},
			samplingpolicy.NotSampled,
		},
		{
			"total trace duration is longer than threshold but every single span is shorter",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  3000 * time.Millisecond,
				},
				{
					StartTime: now.Add(2500 * time.Millisecond),
					Duration:  3000 * time.Millisecond,
				},
			},
			samplingpolicy.Sampled,
		},
	}

	for _, c := range cases {
		t.Run(c.Desc, func(t *testing.T) {
			decision, err := filter.Evaluate(t.Context(), traceID, newTraceWithSpans(c.Spans))

			assert.NoError(t, err)
			assert.Equal(t, decision, c.Decision)
		})
	}
}

func TestEvaluate_Latency_ZeroStartTimestamp(t *testing.T) {
	filter := NewLatency(componenttest.NewNopTelemetrySettings(), 5000, 0)

	traceID := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	now := time.Now()

	cases := []struct {
		name  string
		spans []struct {
			start pcommon.Timestamp
			end   pcommon.Timestamp
		}
	}{
		{
			name: "zero start span arrives first",
			spans: []struct {
				start pcommon.Timestamp
				end   pcommon.Timestamp
			}{
				{0, pcommon.Timestamp(5 * time.Millisecond)},
				{
					pcommon.NewTimestampFromTime(now),
					pcommon.NewTimestampFromTime(now.Add(10 * time.Millisecond)),
				},
			},
		},
		{
			name: "zero start span arrives last",
			spans: []struct {
				start pcommon.Timestamp
				end   pcommon.Timestamp
			}{
				{
					pcommon.NewTimestampFromTime(now),
					pcommon.NewTimestampFromTime(now.Add(10 * time.Millisecond)),
				},
				{0, pcommon.Timestamp(5 * time.Millisecond)},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			traces := ptrace.NewTraces()
			ils := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()

			for i, s := range c.spans {
				span := ils.Spans().AppendEmpty()
				span.SetTraceID(traceID)
				span.SetSpanID([8]byte{byte(i + 1)})
				span.SetStartTimestamp(s.start)
				span.SetEndTimestamp(s.end)
			}

			traceData := &samplingpolicy.TraceData{
				ReceivedBatches: traces,
			}

			decision, err := filter.Evaluate(t.Context(), traceID, traceData)

			assert.NoError(t, err)
			assert.Equal(t, samplingpolicy.NotSampled, decision)
		})
	}
}

func TestEvaluate_Latency_ZeroStartTimestamp_OrderIndependent(t *testing.T) {
	now := time.Now()

	type testSpan struct {
		start pcommon.Timestamp
		end   pcommon.Timestamp
	}

	s1 := testSpan{
		start: pcommon.NewTimestampFromTime(now),
		end:   pcommon.NewTimestampFromTime(now.Add(time.Second)),
	}
	s2 := testSpan{
		start: 0,
		end:   0,
	}
	s3 := testSpan{
		start: pcommon.NewTimestampFromTime(now.Add(4 * time.Second)),
		end:   pcommon.NewTimestampFromTime(now.Add(6 * time.Second)),
	}

	cases := []struct {
		name  string
		spans []testSpan
	}{
		{"S1, S2, S3", []testSpan{s1, s2, s3}},
		{"S1, S3, S2", []testSpan{s1, s3, s2}},
		{"S2, S1, S3", []testSpan{s2, s1, s3}},
		{"S2, S3, S1", []testSpan{s2, s3, s1}},
		{"S3, S1, S2", []testSpan{s3, s1, s2}},
		{"S3, S2, S1", []testSpan{s3, s2, s1}},
	}

	filter := NewLatency(componenttest.NewNopTelemetrySettings(), 5000, 10000)
	traceID := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			traces := ptrace.NewTraces()
			ils := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()

			for i, s := range c.spans {
				span := ils.Spans().AppendEmpty()
				span.SetTraceID(traceID)
				span.SetSpanID([8]byte{byte(i + 1)})
				span.SetStartTimestamp(s.start)
				span.SetEndTimestamp(s.end)
			}

			traceData := &samplingpolicy.TraceData{
				ReceivedBatches: traces,
			}

			decision, err := filter.Evaluate(t.Context(), traceID, traceData)

			assert.NoError(t, err)
			assert.Equal(t, samplingpolicy.Sampled, decision)
		})
	}
}

func TestEvaluate_Bounded_Latency(t *testing.T) {
	filter := NewLatency(componenttest.NewNopTelemetrySettings(), 5000, 10000)

	traceID := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	now := time.Now()

	cases := []struct {
		Desc     string
		Spans    []spanWithTimeAndDuration
		Decision samplingpolicy.Decision
	}{
		{
			"trace duration shorter than lower bound",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  4500 * time.Millisecond,
				},
			},
			samplingpolicy.NotSampled,
		},
		{
			"trace duration is equal to lower bound",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  5000 * time.Millisecond,
				},
			},
			samplingpolicy.NotSampled,
		},
		{
			"trace duration is within lower and upper bounds",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  5001 * time.Millisecond,
				},
			},
			samplingpolicy.Sampled,
		},
		{
			"trace duration is above upper bound",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  10001 * time.Millisecond,
				},
			},
			samplingpolicy.NotSampled,
		},
		{
			"trace duration equals upper bound",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  10000 * time.Millisecond,
				},
			},
			samplingpolicy.Sampled,
		},
		{
			"total trace duration is longer than threshold but every single span is shorter",
			[]spanWithTimeAndDuration{
				{
					StartTime: now,
					Duration:  3000 * time.Millisecond,
				},
				{
					StartTime: now.Add(2500 * time.Millisecond),
					Duration:  3000 * time.Millisecond,
				},
			},
			samplingpolicy.Sampled,
		},
	}

	for _, c := range cases {
		t.Run(c.Desc, func(t *testing.T) {
			decision, err := filter.Evaluate(t.Context(), traceID, newTraceWithSpans(c.Spans))

			assert.NoError(t, err)
			assert.Equal(t, decision, c.Decision)
		})
	}
}

func BenchmarkLatencyEvaluate(b *testing.B) {
	filter := NewLatency(componenttest.NewNopTelemetrySettings(), 5000, 0)
	traceID := pcommon.TraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	now := time.Now()

	spans := make([]spanWithTimeAndDuration, 64)
	for i := range spans {
		spans[i] = spanWithTimeAndDuration{
			StartTime: now.Add(time.Duration(i) * time.Millisecond),
			Duration:  100 * time.Millisecond,
		}
	}
	td := newTraceWithSpans(spans)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = filter.Evaluate(b.Context(), traceID, td)
	}
}

func TestLatency_IsStateful(t *testing.T) {
	withoutUpperThreshold := NewLatency(componenttest.NewNopTelemetrySettings(), 5000, 0)
	assert.False(t, withoutUpperThreshold.IsStateful())

	withUpperThreshold := NewLatency(componenttest.NewNopTelemetrySettings(), 5000, 10000)
	assert.True(t, withUpperThreshold.IsStateful())
}

type spanWithTimeAndDuration struct {
	StartTime time.Time
	Duration  time.Duration
}

func newTraceWithSpans(spans []spanWithTimeAndDuration) *samplingpolicy.TraceData {
	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	ils := rs.ScopeSpans().AppendEmpty()

	for _, s := range spans {
		span := ils.Spans().AppendEmpty()
		span.SetTraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
		span.SetSpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8})
		span.SetStartTimestamp(pcommon.NewTimestampFromTime(s.StartTime))
		span.SetEndTimestamp(pcommon.NewTimestampFromTime(s.StartTime.Add(s.Duration)))
	}

	return &samplingpolicy.TraceData{
		ReceivedBatches: traces,
	}
}
