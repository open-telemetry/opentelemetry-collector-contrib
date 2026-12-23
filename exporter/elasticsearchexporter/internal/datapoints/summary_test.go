// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package datapoints // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/datapoints"

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func TestSummaryTemporality(t *testing.T) {
	m := pmetric.NewMetric()
	m.SetName("test")

	dp := pmetric.NewSummaryDataPoint()
	dp.SetCount(10)

	esSummary := NewSummary(m, dp)

	actual := esSummary.Temporality()
	assert.Empty(t, actual, "summary doesn't have a temporality")
}

// Summary doesn't contain Exemplars so here we are verifying its empty
func TestSummaryExemplars(t *testing.T) {
	m := pmetric.NewMetric()
	m.SetName("test")

	dp := pmetric.NewSummaryDataPoint()
	dp.SetCount(10)

	esHist := NewSummary(m, dp)
	actual := esHist.Exemplars()
	assert.Equal(t, 0, actual.Len())
}

func TestSummaryDynamicTemplateParams(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dp       pmetric.SummaryDataPoint
		hm       HistogramMapping
		mode     DynamicTemplateMode
		expected DynamicTemplateParam
		unit     string
	}{
		{
			name: "ESC mode returns nil",
			dp: func() pmetric.SummaryDataPoint {
				dp := pmetric.NewSummaryDataPoint()
				dp.SetSum(10)
				return dp
			}(),
			mode:     DynamicTemplateModeECS,
			expected: nil,
		},
		{
			name: "OTel mode with unit returns dynamic template with unit",
			dp: func() pmetric.SummaryDataPoint {
				dp := pmetric.NewSummaryDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			mode:     DynamicTemplateModeOTel,
			unit:     "ms",
			expected: map[string]string{"unit": "ms"},
		},
		{
			name: "OTel mode without unit returns nil",
			dp: func() pmetric.SummaryDataPoint {
				dp := pmetric.NewSummaryDataPoint()
				dp.SetSum(123)
				dp.SetCount(3)
				return dp
			}(),
			mode:     DynamicTemplateModeOTel,
			expected: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pmetric.NewMetric()
			m.SetName("test")
			m.SetUnit(tc.unit)
			tc.dp.MoveTo(m.SetEmptySummary().DataPoints().AppendEmpty())

			esSummary := NewSummary(m, tc.dp)

			_, err := esSummary.Value()
			require.NoError(t, err)

			actual := esSummary.DynamicTemplateParams(m, tc.mode)
			if tc.expected != nil {
				assert.Equal(t, tc.expected, actual)
				return
			}
			assert.Nil(t, actual)
		})
	}
}
