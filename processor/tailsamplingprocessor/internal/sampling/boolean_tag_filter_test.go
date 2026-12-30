// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sampling

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor/pkg/samplingpolicy"
)

func TestBooleanTagFilter(t *testing.T) {
	empty := map[string]any{}
	filter := NewBooleanAttributeFilter(componenttest.NewNopTelemetrySettings(), "example", true, false)

	resAttr := map[string]any{}
	resAttr["example"] = 8

	cases := []struct {
		Desc     string
		Trace    *samplingpolicy.TraceData
		Decision samplingpolicy.Decision
	}{
		{
			Desc:     "non-matching span attribute",
			Trace:    newTraceBoolAttrs(empty, "non_matching", true),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "span attribute with unwanted boolean value",
			Trace:    newTraceBoolAttrs(empty, "example", false),
			Decision: samplingpolicy.NotSampled,
		},
		{
			Desc:     "span attribute with wanted boolean value",
			Trace:    newTraceBoolAttrs(empty, "example", true),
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

func TestBooleanTagFilterInverted(t *testing.T) {
	empty := map[string]any{}
	filter := NewBooleanAttributeFilter(componenttest.NewNopTelemetrySettings(), "example", true, true)

	resAttr := map[string]any{}
	resAttr["example"] = 8

	cases := []struct {
		Desc     string
		Trace    *samplingpolicy.TraceData
		Decision samplingpolicy.Decision
	}{
		{
			Desc:     "non-matching span attribute",
			Trace:    newTraceBoolAttrs(empty, "non_matching", true),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "span attribute with non matching boolean value",
			Trace:    newTraceBoolAttrs(empty, "example", false),
			Decision: samplingpolicy.Sampled,
		},
		{
			Desc:     "span attribute with matching boolean value",
			Trace:    newTraceBoolAttrs(empty, "example", true),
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

func newTraceBoolAttrs(nodeAttrs map[string]any, spanAttrKey string, spanAttrValue bool) *samplingpolicy.TraceData {
	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	//nolint:errcheck
	rs.Resource().Attributes().FromRaw(nodeAttrs)
	ils := rs.ScopeSpans().AppendEmpty()
	span := ils.Spans().AppendEmpty()
	span.SetTraceID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	span.SetSpanID([8]byte{1, 2, 3, 4, 5, 6, 7, 8})
	span.Attributes().PutBool(spanAttrKey, spanAttrValue)
	return &samplingpolicy.TraceData{
		ReceivedBatches: traces,
	}
}

func TestBooleanTagFilterAttributeTypes(t *testing.T) {
	tests := []struct {
		name        string
		value       bool
		invertMatch bool
		resource    map[string]any
		span        map[string]any
		want        samplingpolicy.Decision
	}{
		{
			name:  "bool span attribute matches",
			value: false,
			span:  map[string]any{"example": false},
			want:  samplingpolicy.Sampled,
		},
		{
			name:     "bool resource attribute matches",
			value:    true,
			resource: map[string]any{"example": true},
			want:     samplingpolicy.Sampled,
		},
		{
			name:  "string span attribute does not match false",
			value: false,
			span:  map[string]any{"example": "true"},
			want:  samplingpolicy.NotSampled,
		},
		{
			name:     "string resource attribute does not match false",
			value:    false,
			resource: map[string]any{"example": "true"},
			want:     samplingpolicy.NotSampled,
		},
		{
			name:  "int span attribute does not match false",
			value: false,
			span:  map[string]any{"example": 1},
			want:  samplingpolicy.NotSampled,
		},
		{
			name:  "double span attribute does not match false",
			value: false,
			span:  map[string]any{"example": 1.5},
			want:  samplingpolicy.NotSampled,
		},
		{
			name:  "string span attribute does not match true",
			value: true,
			span:  map[string]any{"example": "true"},
			want:  samplingpolicy.NotSampled,
		},
		{
			name:        "inverted match - string span attribute is treated as absent",
			value:       false,
			invertMatch: true,
			span:        map[string]any{"example": "true"},
			want:        samplingpolicy.Sampled,
		},
		{
			name:        "inverted match - bool span attribute equal to value",
			value:       false,
			invertMatch: true,
			span:        map[string]any{"example": false},
			want:        samplingpolicy.NotSampled,
		},
		{
			name:        "inverted match - bool span attribute different from value",
			value:       false,
			invertMatch: true,
			span:        map[string]any{"example": true},
			want:        samplingpolicy.Sampled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := NewBooleanAttributeFilter(componenttest.NewNopTelemetrySettings(), "example", tt.value, tt.invertMatch)

			decision, err := filter.Evaluate(t.Context(), pcommon.TraceID{}, newTraceWithAttrs(tt.resource, tt.span))
			assert.NoError(t, err)
			assert.Equal(t, tt.want, decision)
		})
	}
}
