// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sampling

import (
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/pkg/samplingpolicy"
)

func TestNumericTagFilter(t *testing.T) {
	empty := map[string]any{}
	minVal := int64(math.MinInt32)
	maxVal := int64(math.MaxInt32)
	filter := NewNumericAttributeFilter(componenttest.NewNopTelemetrySettings(), "example", &minVal, &maxVal, false)

	resAttr := map[string]any{}
	resAttr["example"] = 8

	cases := []struct {
		Desc     string
		Trace    *samplingpolicy.TraceData
		Decision samplingpolicy.Decision
	}{
		{
			Desc:     "nonmatching span attribute",
			Trace:    newTraceIntAttrs(empty, "non_matching", math.MinInt32),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "span attribute at the lower limit",
			Trace:    newTraceIntAttrs(empty, "example", math.MinInt32),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "resource attribute at the lower limit",
			Trace:    newTraceIntAttrs(map[string]any{"example": math.MinInt32}, "non_matching", math.MinInt32),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "span attribute at the upper limit",
			Trace:    newTraceIntAttrs(empty, "example", math.MaxInt32),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "resource attribute at the upper limit",
			Trace:    newTraceIntAttrs(map[string]any{"example": math.MaxInt32}, "non_matching", math.MaxInt),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "span attribute below min limit",
			Trace:    newTraceIntAttrs(empty, "example", math.MinInt32-1),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "resource attribute below min limit",
			Trace:    newTraceIntAttrs(map[string]any{"example": math.MinInt32 - 1}, "non_matching", math.MinInt32),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "span attribute above max limit",
			Trace:    newTraceIntAttrs(empty, "example", math.MaxInt32+1),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "resource attribute above max limit",
			Trace:    newTraceIntAttrs(map[string]any{"example": math.MaxInt32 + 1}, "non_matching", math.MaxInt32),
			Decision: samplingpolicy.NotSampled,
		},
	}

	for _, c := range cases {
		t.Run(c.Desc, func(t *testing.T) {
			u, _ := uuid.NewRandom()
			decision, err := filter.Evaluate(t.Context(), pcommon.TraceID(u), c.Trace)
			assert.NoError(t, err)
			assert.Equal(t, decision, c.Decision)
		})
	}
}

func TestNumericTagFilterInverted(t *testing.T) {
	empty := map[string]any{}
	minVal := int64(math.MinInt32)
	maxVal := int64(math.MaxInt32)
	filter := NewNumericAttributeFilter(componenttest.NewNopTelemetrySettings(), "example", &minVal, &maxVal, true)

	resAttr := map[string]any{}
	resAttr["example"] = 8

	cases := []struct {
		Desc     string
		Trace    *samplingpolicy.TraceData
		Decision samplingpolicy.Decision
	}{
		{
			Desc:     "nonmatching span attribute",
			Trace:    newTraceIntAttrs(empty, "non_matching", math.MinInt32),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "span attribute at the lower limit",
			Trace:    newTraceIntAttrs(empty, "example", math.MinInt32),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "resource attribute at the lower limit",
			Trace:    newTraceIntAttrs(map[string]any{"example": math.MinInt32}, "non_matching", math.MinInt32),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "span attribute at the upper limit",
			Trace:    newTraceIntAttrs(empty, "example", math.MaxInt32),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "resource attribute at the upper limit",
			Trace:    newTraceIntAttrs(map[string]any{"example": math.MaxInt32}, "non_matching", math.MaxInt32),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "span attribute below min limit",
			Trace:    newTraceIntAttrs(empty, "example", math.MinInt32-1),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "resource attribute below min limit",
			Trace:    newTraceIntAttrs(map[string]any{"example": math.MinInt32 - 1}, "non_matching", math.MinInt32),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "span attribute above max limit",
			Trace:    newTraceIntAttrs(empty, "example", math.MaxInt32+1),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "resource attribute above max limit",
			Trace:    newTraceIntAttrs(map[string]any{"example": math.MaxInt32 + 1}, "non_matching", math.MaxInt32+1),
			Decision: samplingpolicy.Sampled,
		},
	}

	for _, c := range cases {
		t.Run(c.Desc, func(t *testing.T) {
			u, _ := uuid.NewRandom()
			decision, err := filter.Evaluate(t.Context(), pcommon.TraceID(u), c.Trace)
			assert.NoError(t, err)
			assert.Equal(t, decision, c.Decision)
		})
	}
}

func TestNumericTagFilterOptionalBounds(t *testing.T) {
	tests := []struct {
		name        string
		min         *int64
		max         *int64
		value       int64
		invertMatch bool
		want        samplingpolicy.Decision
	}{
		{
			name:  "only min set - value above min",
			min:   new(int64(100)),
			max:   nil,
			value: 200,
			want:  samplingpolicy.Sampled,
		},
		{
			name:  "only min set - value below min",
			min:   new(int64(100)),
			max:   nil,
			value: 50,
			want:  samplingpolicy.NotSampled,
		},
		{
			name:  "only max set - value below max",
			min:   nil,
			max:   new(int64(100)),
			value: 50,
			want:  samplingpolicy.Sampled,
		},
		{
			name:  "only max set - value above max",
			min:   nil,
			max:   new(int64(100)),
			value: 200,
			want:  samplingpolicy.NotSampled,
		},
		{
			name:  "both set - value in range",
			min:   new(int64(100)),
			max:   new(int64(200)),
			value: 150,
			want:  samplingpolicy.Sampled,
		},
		{
			name:  "both set - value out of range",
			min:   new(int64(100)),
			max:   new(int64(200)),
			value: 50,
			want:  samplingpolicy.NotSampled,
		},
		{
			name:        "inverted match - only min set - value above min",
			min:         new(int64(100)),
			max:         nil,
			value:       200,
			invertMatch: true,
			want:        samplingpolicy.NotSampled,
		},
		{
			name:        "inverted match - only max set - value below max",
			min:         nil,
			max:         new(int64(100)),
			value:       50,
			invertMatch: true,
			want:        samplingpolicy.NotSampled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := NewNumericAttributeFilter(componenttest.NewNopTelemetrySettings(), "example", tt.min, tt.max, tt.invertMatch)
			require.NotNil(t, filter, "filter should not be nil")

			trace := newTraceIntAttrs(map[string]any{}, "example", tt.value)
			decision, err := filter.Evaluate(t.Context(), pcommon.TraceID{}, trace)
			assert.NoError(t, err)
			assert.Equal(t, tt.want, decision)
		})
	}
}

func TestNumericTagFilterNilBounds(t *testing.T) {
	settings := componenttest.NewNopTelemetrySettings()
	filter := NewNumericAttributeFilter(settings, "example", nil, nil, false)
	assert.Nil(t, filter, "filter should be nil when both bounds are nil")

	// Test that the filter is created successfully when at least one bound is set
	minBound := int64(100)
	filter = NewNumericAttributeFilter(settings, "example", &minBound, nil, false)
	assert.NotNil(t, filter, "filter should not be nil when min is set")

	maxBound := int64(200)
	filter = NewNumericAttributeFilter(settings, "example", nil, &maxBound, false)
	assert.NotNil(t, filter, "filter should not be nil when max is set")

	filter = NewNumericAttributeFilter(settings, "example", &minBound, &maxBound, false)
	assert.NotNil(t, filter, "filter should not be nil when both bounds are set")
}

func newTraceIntAttrs(nodeAttrs map[string]any, spanAttrKey string, spanAttrValue int64) *samplingpolicy.TraceData {
	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	//nolint:errcheck
	rs.Resource().Attributes().FromRaw(nodeAttrs)
	ils := rs.ScopeSpans().AppendEmpty()
	span := ils.Spans().AppendEmpty()
	span.SetTraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	span.SetSpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8})
	span.Attributes().PutInt(spanAttrKey, spanAttrValue)
	return &samplingpolicy.TraceData{
		ReceivedBatches: traces,
	}
}

func TestNumericTagFilterAttributeTypes(t *testing.T) {
	tests := []struct {
		name        string
		min         *int64
		max         *int64
		invertMatch bool
		resource    map[string]any
		span        map[string]any
		want        samplingpolicy.Decision
	}{
		{
			name: "double span attribute in range",
			min:  new(int64(1000)),
			span: map[string]any{"example": 1500.5},
			want: samplingpolicy.Sampled,
		},
		{
			name: "double span attribute below min",
			min:  new(int64(1000)),
			span: map[string]any{"example": 999.5},
			want: samplingpolicy.NotSampled,
		},
		{
			name: "double span attribute above max",
			max:  new(int64(100)),
			span: map[string]any{"example": 100.5},
			want: samplingpolicy.NotSampled,
		},
		{
			name:     "double resource attribute in range",
			min:      new(int64(10)),
			max:      new(int64(20)),
			resource: map[string]any{"example": 15.25},
			want:     samplingpolicy.Sampled,
		},
		{
			name: "double span attribute equal to a bound",
			min:  new(int64(50)),
			max:  new(int64(100)),
			span: map[string]any{"example": 100.0},
			want: samplingpolicy.Sampled,
		},
		{
			name: "NaN span attribute",
			min:  new(int64(0)),
			max:  new(int64(100)),
			span: map[string]any{"example": math.NaN()},
			want: samplingpolicy.NotSampled,
		},
		{
			name: "infinite span attribute",
			max:  new(int64(math.MaxInt64)),
			span: map[string]any{"example": math.Inf(1)},
			want: samplingpolicy.NotSampled,
		},
		{
			name: "string span attribute with only max set",
			max:  new(int64(399)),
			span: map[string]any{"example": "500"},
			want: samplingpolicy.NotSampled,
		},
		{
			name: "string span attribute with a range containing zero",
			min:  new(int64(0)),
			max:  new(int64(100)),
			span: map[string]any{"example": "500"},
			want: samplingpolicy.NotSampled,
		},
		{
			name:     "string resource attribute with a range containing zero",
			min:      new(int64(-10)),
			max:      new(int64(10)),
			resource: map[string]any{"example": "5"},
			want:     samplingpolicy.NotSampled,
		},
		{
			name: "bool span attribute with only max set",
			max:  new(int64(10)),
			span: map[string]any{"example": false},
			want: samplingpolicy.NotSampled,
		},
		{
			name: "bytes span attribute with only max set",
			max:  new(int64(10)),
			span: map[string]any{"example": []byte{1}},
			want: samplingpolicy.NotSampled,
		},
		{
			name:        "inverted match - string span attribute is treated as absent",
			min:         new(int64(0)),
			max:         new(int64(100)),
			invertMatch: true,
			span:        map[string]any{"example": "50"},
			want:        samplingpolicy.Sampled,
		},
		{
			name:        "inverted match - double span attribute in range",
			min:         new(int64(0)),
			max:         new(int64(100)),
			invertMatch: true,
			span:        map[string]any{"example": 50.5},
			want:        samplingpolicy.NotSampled,
		},
		{
			name:        "inverted match - double span attribute out of range",
			min:         new(int64(0)),
			max:         new(int64(100)),
			invertMatch: true,
			span:        map[string]any{"example": 150.5},
			want:        samplingpolicy.Sampled,
		},
		{
			name: "int span attribute in range",
			min:  new(int64(0)),
			max:  new(int64(100)),
			span: map[string]any{"example": 50},
			want: samplingpolicy.Sampled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := NewNumericAttributeFilter(componenttest.NewNopTelemetrySettings(), "example", tt.min, tt.max, tt.invertMatch)
			require.NotNil(t, filter)

			decision, err := filter.Evaluate(t.Context(), pcommon.TraceID{}, newTraceWithAttrs(tt.resource, tt.span))
			require.NoError(t, err)
			assert.Equal(t, tt.want, decision)
		})
	}
}

func newTraceWithAttrs(resourceAttrs, spanAttrs map[string]any) *samplingpolicy.TraceData {
	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	//nolint:errcheck
	rs.Resource().Attributes().FromRaw(resourceAttrs)
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetTraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	span.SetSpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8})
	//nolint:errcheck
	span.Attributes().FromRaw(spanAttrs)
	return &samplingpolicy.TraceData{
		ReceivedBatches: traces,
	}
}
