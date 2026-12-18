// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package datapoints // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/datapoints"

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/elasticsearch"
)

func TestExponentialHistogramValidate(t *testing.T) {
	for _, tc := range []struct {
		name          string
		hm            HistogramMapping
		at            pmetric.AggregationTemporality
		expectedError bool
	}{
		{
			name:          "Validate returns no error when exponential_histogram has cumulative temporality and mapping is exponential_histogram",
			hm:            HistogramMappingExponential,
			at:            pmetric.AggregationTemporalityCumulative,
			expectedError: false,
		},
		{
			name:          "Validate returns error when exponential_histogram has cumulative temporality and mapping is not exponential_histogram",
			hm:            HistogramMappingRaw,
			at:            pmetric.AggregationTemporalityCumulative,
			expectedError: true,
		},
		{
			name:          "Validate returns error when exponential_histogram has cumulative temporality and mapping is TDigest",
			hm:            HistogramMappingTDigest,
			at:            pmetric.AggregationTemporalityCumulative,
			expectedError: true,
		},
		{
			name:          "Validate returns error when exponential_histogram has cumulative temporality and mapping is double",
			hm:            HistogramMappingAggregateMetricDouble,
			at:            pmetric.AggregationTemporalityCumulative,
			expectedError: true,
		},
		{
			name: "Validate returns nil when exponential_histogram mapping is TDigest and has delta temporality",
			hm:   HistogramMappingTDigest,
			at:   pmetric.AggregationTemporalityDelta,
		},
		{
			name: "Validate returns nil when exponential_histogram mapping is raw and has delta temporality",
			hm:   HistogramMappingRaw,
			at:   pmetric.AggregationTemporalityDelta,
		},
		{
			name: "Validate returns nil when exponential_histogram mapping is exponential and has delta temporality",
			hm:   HistogramMappingExponential,
			at:   pmetric.AggregationTemporalityDelta,
		},
		{
			name: "Validate returns nil when exponential_histogram mapping is double and has delta temporality",
			hm:   HistogramMappingAggregateMetricDouble,
			at:   pmetric.AggregationTemporalityDelta,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("test")
			dp := pmetric.NewExponentialHistogramDataPoint()
			dp.SetScale(0)
			dp.Positive().SetOffset(3)
			dp.Positive().BucketCounts().FromRaw([]uint64{1, 4, 6, 15})
			dp.SetSum(14513)
			dp.SetMin(8)
			dp.SetMax(1024)
			dp.MoveTo(m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty())
			m.ExponentialHistogram().SetAggregationTemporality(tc.at)

			esHist := NewExponentialHistogram(m, m.ExponentialHistogram().DataPoints().At(0), tc.hm)

			err := esHist.Validate()
			if tc.expectedError {
				assert.ErrorContains(t, err, "cumulative temporality exponential histogram \"test\" is only supported when stored as exponential_histogram")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestExponentialHistogramValue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dp       pmetric.ExponentialHistogramDataPoint
		hm       HistogramMapping
		expected map[string]any
	}{
		{
			name: "Native exponential_histogram",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetScale(0)
				dp.Positive().SetOffset(3)
				dp.Positive().BucketCounts().FromRaw([]uint64{1, 4, 6, 15})
				dp.SetSum(14513)
				dp.SetMin(8)
				dp.SetMax(1024)

				return dp
			}(),
			hm: HistogramMappingExponential,
			expected: map[string]any{
				"scale":    0,
				"sum":      14513.0,
				"min":      8.0,
				"max":      1024.0,
				"positive": map[string]any{"indices": []any{3, 4, 5, 6}, "counts": []any{1, 4, 6, 15}},
			},
		},
		{
			name: "default returns t-digest histogram",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetScale(0)
				dp.Positive().SetOffset(3)
				dp.Positive().BucketCounts().FromRaw([]uint64{1, 4, 6, 15})
				dp.Negative().BucketCounts().FromRaw([]uint64{3, 4, 8, 20})

				return dp
			}(),
			hm: HistogramMappingTDigest,
			expected: map[string]any{
				"counts": []any{20, 8, 4, 3, 1, 4, 6, 15},
				"values": []any{-12.0, -6.0, -3.0, -1.5, 12.0, 24.0, 48.0, 96.0},
			},
		},
		{
			name: "raw hint returns raw histogram",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetScale(0)
				dp.Positive().SetOffset(3)
				dp.Positive().BucketCounts().FromRaw([]uint64{1, 4, 6, 15})
				dp.Negative().BucketCounts().FromRaw([]uint64{3, 4, 8, 20})
				setMappingHint(dp.Attributes(), elasticsearch.HintHistogramRaw)

				return dp
			}(),
			hm: HistogramMappingRaw,
			expected: map[string]any{
				"counts": []any{20, 8, 4, 3, 1, 4, 6, 15},
				"values": []any{-8.0, -4.0, -2.0, -1.0, 16.0, 32.0, 64.0, 128.0},
			},
		},
		{
			name: "Aggregate metric double returns sum",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				setMappingHint(dp.Attributes(), elasticsearch.HintAggregateMetricDouble)

				return dp
			}(),
			hm: HistogramMappingAggregateMetricDouble,
			expected: map[string]any{
				"sum":         123.0,
				"value_count": 3,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("test")
			tc.dp.MoveTo(m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty())

			esHist := NewExponentialHistogram(m, m.ExponentialHistogram().DataPoints().At(0), tc.hm)
			actual, err := esHist.Value()
			require.NoError(t, err)

			expected := pcommon.NewValueMap()
			require.NoError(t, expected.FromRaw(tc.expected))
			assert.True(t, expected.Equal(actual))
		})
	}
}

func TestExponentialHistogramDynamicTemplateParams(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dp       pmetric.ExponentialHistogramDataPoint
		hm       HistogramMapping
		mode     DynamicTemplateMode
		expected DynamicTemplateParam
		unit     string
	}{
		{
			name: "ESC mode returns nil",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			hm:       HistogramMappingExponential,
			mode:     DynamicTemplateModeECS,
			expected: nil,
		},
		{
			name: "OTel mode with unit returns dynamic template with unit",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			hm:       HistogramMappingExponential,
			mode:     DynamicTemplateModeOTel,
			unit:     "ms",
			expected: map[string]string{"unit": "ms"},
		},
		{
			name: "OTel mode without unit returns nil",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			hm:       HistogramMappingExponential,
			mode:     DynamicTemplateModeOTel,
			expected: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("test")
			m.SetUnit(tc.unit)
			tc.dp.MoveTo(m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty())

			esHist := NewExponentialHistogram(m, m.ExponentialHistogram().DataPoints().At(0), tc.hm)

			_, err := esHist.Value()
			require.NoError(t, err)

			actual := esHist.DynamicTemplateParams(m, tc.mode)
			if tc.expected != nil {
				assert.Equal(t, tc.expected, actual)
				return
			}
			assert.Nil(t, actual)
		})
	}
}

func TestExponentialHistogramDynamicTemplate(t *testing.T) {
	dynamicTemplateTests := []struct {
		name     string
		dp       pmetric.ExponentialHistogramDataPoint
		hm       HistogramMapping
		mode     DynamicTemplateMode
		expected string
	}{
		{
			name: "ecs_mode returns summary_metrics when hint has aggregate double",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				setMappingHint(dp.Attributes(), elasticsearch.HintAggregateMetricDouble)
				return dp
			}(),
			hm:       HistogramMappingTDigest,
			mode:     DynamicTemplateModeECS,
			expected: "summary_metrics",
		},
		{
			name: "ecs_mode returns histogram_metrics when no hint is supplied",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			hm:       HistogramMappingTDigest,
			mode:     DynamicTemplateModeECS,
			expected: "histogram_metrics",
		},
		{
			name: "ecs_mode ignores exponential hint",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			hm:       HistogramMappingTDigest,
			mode:     DynamicTemplateModeECS,
			expected: "histogram_metrics",
		},
		{
			name: "otel_mode returns `summary` when hint is aggregate metric double",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				setMappingHint(dp.Attributes(), elasticsearch.HintAggregateMetricDouble)
				return dp
			}(),
			hm:       HistogramMappingTDigest,
			mode:     DynamicTemplateModeOTel,
			expected: "summary",
		},
		{
			name: "otel_mode returns `exponential_histogram` when default histogram mapping is exponential_histogram",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			hm:       HistogramMappingExponential,
			mode:     DynamicTemplateModeOTel,
			expected: "exponential_histogram",
		},
		{
			name: "otel_mode returns `histogram` when no hint is supplied",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			hm:       HistogramMappingTDigest,
			mode:     DynamicTemplateModeOTel,
			expected: "histogram",
		},
		{
			name: "otel_mode returns `histogram` when histogram:raw hint is supplied",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				setMappingHint(dp.Attributes(), elasticsearch.HintHistogramRaw)
				return dp
			}(),
			hm:       HistogramMappingTDigest,
			mode:     DynamicTemplateModeOTel,
			expected: "histogram",
		},
	}
	for _, tc := range dynamicTemplateTests {
		t.Run(tc.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("test")
			tc.dp.MoveTo(m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty())

			esHist := NewExponentialHistogram(m, m.ExponentialHistogram().DataPoints().At(0), tc.hm)
			_, err := esHist.Value()
			require.NoError(t, err)

			val := esHist.DynamicTemplate(m, tc.mode)
			assert.Equal(t, tc.expected, val)
		})
	}
}

func TestExponentialHistogramTemporality(t *testing.T) {
	for _, tc := range []struct {
		name                string
		temporality         pmetric.AggregationTemporality
		expectedTemporality string
	}{
		{
			name:                "Cumulative aggregation temporality returns `Cumulative`",
			temporality:         pmetric.AggregationTemporalityCumulative,
			expectedTemporality: "cumulative",
		},
		{
			name:                "Delta aggregation temporality returns `Delta`",
			temporality:         pmetric.AggregationTemporalityDelta,
			expectedTemporality: "delta",
		},
		{
			name:                "Unspecified aggregation temporality returns empty string",
			temporality:         pmetric.AggregationTemporalityUnspecified,
			expectedTemporality: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("test")
			dp := pmetric.NewExponentialHistogramDataPoint()
			dp.SetScale(0)
			dp.Positive().SetOffset(3)
			dp.Positive().BucketCounts().FromRaw([]uint64{1, 4, 6, 15})
			dp.SetSum(14513)
			dp.SetMin(8)
			dp.SetMax(1024)
			dp.MoveTo(m.SetEmptyExponentialHistogram().DataPoints().AppendEmpty())

			m.ExponentialHistogram().SetAggregationTemporality(tc.temporality)

			esHist := NewExponentialHistogram(m, m.ExponentialHistogram().DataPoints().At(0), HistogramMappingExponential)

			actual := esHist.Temporality()
			assert.Equal(t, tc.expectedTemporality, actual)
		})
	}
}

func TestExponentialHistogramExemplars(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dp       pmetric.ExponentialHistogramDataPoint
		expected []any
	}{
		{
			name: "returns double",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()

				e := dp.Exemplars().AppendEmpty()
				e.SetDoubleValue(20)
				return dp
			}(),
			expected: []any{20.0},
		},
		{
			name: "returns int",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()

				e := dp.Exemplars().AppendEmpty()
				e.SetIntValue(10)
				return dp
			}(),
			expected: []any{int64(10)},
		},
		{
			name: "returns trace and span ID",
			dp: func() pmetric.ExponentialHistogramDataPoint {
				dp := pmetric.NewExponentialHistogramDataPoint()

				e := dp.Exemplars().AppendEmpty()
				e.SetDoubleValue(10)
				e.SetTraceID(pcommon.TraceID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10})
				e.SetSpanID(pcommon.SpanID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
				e.FilteredAttributes().PutInt("thread.id", 42)
				return dp
			}(),
			expected: []any{
				pcommon.TraceID{0x1, 0x2, 0x3, 0x4, 0x5, 0x6, 0x7, 0x8, 0x9, 0xa, 0xb, 0xc, 0xd, 0xe, 0xf, 0x10},
				pcommon.SpanID{0x1, 0x2, 0x3, 0x4, 0x5, 0x6, 0x7, 0x8},
				10.0,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("test")

			esHist := NewExponentialHistogram(m, tc.dp, HistogramMappingExponential)
			actual := esHist.Exemplars()
			assert.Equal(t, tc.expected, exemplarValues(t, actual))
		})
	}
}
