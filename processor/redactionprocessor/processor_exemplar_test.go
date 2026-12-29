// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package redactionprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

// TestRedactExemplarFilteredAttributes validates that the processor applies
// its rules to the filtered attributes of metric exemplars: a key that is
// not in the allowed keys list is removed from the exemplar, and a blocked
// value in an allowed key is masked there, exactly as on the datapoint's
// own attributes (which are the control in each case).
func TestRedactExemplarFilteredAttributes(t *testing.T) {
	cfg := &Config{
		AllowedKeys:   []string{"id"},
		BlockedValues: []string{"4[0-9]{12}(?:[0-9]{3})?"},
	}

	build := func(metricType pmetric.MetricType) pmetric.Metrics {
		inBatch := pmetric.NewMetrics()
		rl := inBatch.ResourceMetrics().AppendEmpty()
		ils := rl.ScopeMetrics().AppendEmpty()
		metric := ils.Metrics().AppendEmpty()

		var dpAttrs pcommon.Map
		var exemplars pmetric.ExemplarSlice
		switch metricType {
		case pmetric.MetricTypeGauge:
			dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
			dpAttrs = dp.Attributes()
			exemplars = dp.Exemplars()
		case pmetric.MetricTypeSum:
			dp := metric.SetEmptySum().DataPoints().AppendEmpty()
			dpAttrs = dp.Attributes()
			exemplars = dp.Exemplars()
		case pmetric.MetricTypeHistogram:
			dp := metric.SetEmptyHistogram().DataPoints().AppendEmpty()
			dpAttrs = dp.Attributes()
			exemplars = dp.Exemplars()
		case pmetric.MetricTypeExponentialHistogram:
			dp := metric.SetEmptyExponentialHistogram().DataPoints().AppendEmpty()
			dpAttrs = dp.Attributes()
			exemplars = dp.Exemplars()
		}

		// Control: the datapoint's own attributes.
		dpAttrs.PutStr("id", "placeholder 4111111111111111")
		dpAttrs.PutStr("credit_card", "4111111111111111")
		// The exemplar's filtered attributes carry the same data.
		exemplar := exemplars.AppendEmpty()
		exemplar.FilteredAttributes().PutStr("id", "placeholder 4111111111111111")
		exemplar.FilteredAttributes().PutStr("credit_card", "4111111111111111")
		return inBatch
	}

	exemplarAttrs := func(t *testing.T, out pmetric.Metrics, metricType pmetric.MetricType) pcommon.Map {
		t.Helper()
		metric := out.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
		switch metricType {
		case pmetric.MetricTypeGauge:
			return metric.Gauge().DataPoints().At(0).Exemplars().At(0).FilteredAttributes()
		case pmetric.MetricTypeSum:
			return metric.Sum().DataPoints().At(0).Exemplars().At(0).FilteredAttributes()
		case pmetric.MetricTypeHistogram:
			return metric.Histogram().DataPoints().At(0).Exemplars().At(0).FilteredAttributes()
		case pmetric.MetricTypeExponentialHistogram:
			return metric.ExponentialHistogram().DataPoints().At(0).Exemplars().At(0).FilteredAttributes()
		}
		return pcommon.NewMap()
	}

	for _, metricType := range []pmetric.MetricType{
		pmetric.MetricTypeGauge,
		pmetric.MetricTypeSum,
		pmetric.MetricTypeHistogram,
		pmetric.MetricTypeExponentialHistogram,
	} {
		t.Run(metricType.String(), func(t *testing.T) {
			ctx := t.Context()
			processor, err := newRedaction(ctx, cfg, newTestTelemetrySettings(t))
			require.NoError(t, err)
			outBatch, err := processor.processMetrics(ctx, build(metricType))
			require.NoError(t, err)

			attrs := exemplarAttrs(t, outBatch, metricType)
			_, ok := attrs.Get("credit_card")
			assert.False(t, ok, "exemplar key outside allowed_keys must be removed")
			idValue, ok := attrs.Get("id")
			require.True(t, ok)
			assert.NotContains(t, idValue.Str(), "4111111111111111", "blocked value in an allowed exemplar key must be masked")
		})
	}
}
