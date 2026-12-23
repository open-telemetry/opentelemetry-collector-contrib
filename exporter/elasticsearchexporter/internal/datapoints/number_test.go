// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package datapoints // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/datapoints"

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func TestNumberTemporality(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(pmetric.Metric)
		expected string
	}{
		{
			name:     "gauge has no temporality",
			setup:    func(m pmetric.Metric) { m.SetEmptyGauge() },
			expected: "",
		},
		{
			name:     "metric without type has no temporality",
			setup:    func(pmetric.Metric) {},
			expected: "",
		},
		{
			name: "sum with unspecified temporality",
			setup: func(m pmetric.Metric) {
				m.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityUnspecified)
			},
			expected: "",
		},
		{
			name: "sum with cumulative temporality",
			setup: func(m pmetric.Metric) {
				m.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			},
			expected: "cumulative",
		},
		{
			name: "sum with delta temporality",
			setup: func(m pmetric.Metric) {
				m.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
			},
			expected: "delta",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("test")
			tc.setup(m)

			dp := pmetric.NewNumberDataPoint()
			dp.SetDoubleValue(30.0)

			assert.Equal(t, tc.expected, NewNumber(m, dp).Temporality())
		})
	}
}

func TestDynamicTemplate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		build    func() (pmetric.Metric, DataPoint)
		expected string
	}{
		{
			name: "Monotonic sum returns counter_double for delta temporality",
			build: func() (pmetric.Metric, DataPoint) {
				m := pmetric.NewMetric()
				m.SetName("test_delta")
				m.SetEmptySum().SetIsMonotonic(true)
				m.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				dp := m.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(10)

				return m, NewNumber(m, dp)
			},
			expected: "counter_double",
		},
		{
			name: "Monotonic sum returns counter_double for cumulative temporality",
			build: func() (pmetric.Metric, DataPoint) {
				m := pmetric.NewMetric()
				m.SetName("test_cumulative")
				m.SetEmptySum().SetIsMonotonic(true)
				m.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := m.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(10)

				return m, NewNumber(m, dp)
			},
			expected: "counter_double",
		},
		{
			name: "Monotonic sum returns counter_long for delta temporality",
			build: func() (pmetric.Metric, DataPoint) {
				m := pmetric.NewMetric()
				m.SetName("test_delta")
				m.SetEmptySum().SetIsMonotonic(true)
				m.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				dp := m.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(10)

				return m, NewNumber(m, dp)
			},
			expected: "counter_long",
		},
		{
			name: "Monotonic sum returns counter_long for cumulative temporality",
			build: func() (pmetric.Metric, DataPoint) {
				m := pmetric.NewMetric()
				m.SetName("test_cumulative")
				m.SetEmptySum().SetIsMonotonic(true)
				m.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := m.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(10)

				return m, NewNumber(m, dp)
			},
			expected: "counter_long",
		},
		{
			name: "Nonmonotonic sum returns gauge_double for delta temporality",
			build: func() (pmetric.Metric, DataPoint) {
				m := pmetric.NewMetric()
				m.SetName("test_cumulative")
				m.SetEmptySum().SetIsMonotonic(false)
				m.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				dp := m.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(10)

				return m, NewNumber(m, dp)
			},
			expected: "gauge_double",
		},
		{
			name: "Gauge returns gauge_double for double gauge",
			build: func() (pmetric.Metric, DataPoint) {
				m := pmetric.NewMetric()
				m.SetName("test_gauge")
				m.SetEmptyGauge()
				dp := m.Gauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(10)

				return m, NewNumber(m, dp)
			},
			expected: "gauge_double",
		},
		{
			name: "Gauge returns gauge_long for integer gauge",
			build: func() (pmetric.Metric, DataPoint) {
				m := pmetric.NewMetric()
				m.SetName("test_gauge")
				m.SetEmptyGauge()
				dp := m.Gauge().DataPoints().AppendEmpty()
				dp.SetIntValue(10)

				return m, NewNumber(m, dp)
			},
			expected: "gauge_long",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, n := tc.build()

			actual := n.DynamicTemplate(m, DynamicTemplateModeOTel)

			assert.Equal(t, tc.expected, actual)
		})
	}
}

func TestNumberDynamicTemplateParams(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dp       pmetric.NumberDataPoint
		hm       HistogramMapping
		mode     DynamicTemplateMode
		expected DynamicTemplateParam
		unit     string
	}{
		{
			name: "ESC mode returns nil",
			dp: func() pmetric.NumberDataPoint {
				dp := pmetric.NewNumberDataPoint()
				dp.SetDoubleValue(10)
				return dp
			}(),
			hm:       HistogramMappingExponential,
			mode:     DynamicTemplateModeECS,
			expected: nil,
		},
		{
			name: "OTel mode with unit returns dynamic template with unit",
			dp: func() pmetric.NumberDataPoint {
				dp := pmetric.NewNumberDataPoint()
				dp.SetDoubleValue(10)
				return dp
			}(),
			hm:       HistogramMappingExponential,
			mode:     DynamicTemplateModeOTel,
			unit:     "1",
			expected: map[string]string{"unit": "1"},
		},
		{
			name: "OTel mode without unit returns nil",
			dp: func() pmetric.NumberDataPoint {
				dp := pmetric.NewNumberDataPoint()
				dp.SetDoubleValue(10)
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
			tc.dp.MoveTo(m.SetEmptySum().DataPoints().AppendEmpty())

			esNumber := NewNumber(m, m.Sum().DataPoints().At(0))

			_, err := esNumber.Value()
			require.NoError(t, err)

			actual := esNumber.DynamicTemplateParams(m, tc.mode)
			if tc.expected != nil {
				assert.Equal(t, tc.expected, actual)
				return
			}
			assert.Nil(t, actual)
		})
	}
}

func TestNumberExemplars(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dp       pmetric.NumberDataPoint
		expected []any
	}{
		{
			name: "returns double",
			dp: func() pmetric.NumberDataPoint {
				dp := pmetric.NewNumberDataPoint()
				dp.SetDoubleValue(10)
				dp.Exemplars().AppendEmpty().SetDoubleValue(10)
				dp.Exemplars().AppendEmpty().SetDoubleValue(20)
				return dp
			}(),
			expected: []any{10.0, 20.0},
		},
		{
			name: "returns int",
			dp: func() pmetric.NumberDataPoint {
				dp := pmetric.NewNumberDataPoint()
				dp.SetDoubleValue(10)
				dp.Exemplars().AppendEmpty().SetIntValue(10)
				dp.Exemplars().AppendEmpty().SetIntValue(20)
				return dp
			}(),
			expected: []any{int64(10), int64(20)},
		},
		{
			name: "returns trace and span ID",
			dp: func() pmetric.NumberDataPoint {
				dp := pmetric.NewNumberDataPoint()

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

			esHist := NewNumber(m, tc.dp)
			actual := esHist.Exemplars()
			assert.Equal(t, tc.expected, exemplarValues(t, actual))
		})
	}
}

func TestNumberValidate(t *testing.T) {
	for _, tc := range []struct {
		name            string
		n               Number
		err             bool
		expectedErrType string
	}{
		{
			name: "Double type returns no error",
			n: func() Number {
				m := pmetric.NewMetric()
				m.SetName("test")

				dp := pmetric.NewNumberDataPoint()
				dp.SetDoubleValue(10)

				return NewNumber(m, dp)
			}(),
		},
		{
			name: "Int type returns no error",
			n: func() Number {
				m := pmetric.NewMetric()
				m.SetName("test")

				dp := pmetric.NewNumberDataPoint()
				dp.SetIntValue(10)

				return NewNumber(m, dp)
			}(),
		},
		{
			name: "Empty number returns `empty number` and err",
			n: func() Number {
				m := pmetric.NewMetric()
				m.SetName("test")

				dp := pmetric.NewNumberDataPoint()

				return NewNumber(m, dp)
			}(),
			expectedErrType: "number_value_missing",
		},
		{
			name: "No error is returned",
			n: func() Number {
				m := pmetric.NewMetric()
				m.SetName("test")

				dp := pmetric.NewNumberDataPoint()
				dp.SetDoubleValue(10)

				return NewNumber(m, dp)
			}(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sum := tc.n
			err := sum.Validate()

			if tc.expectedErrType != "" {
				assert.Equal(t, tc.expectedErrType, ErrorType(err))
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}
