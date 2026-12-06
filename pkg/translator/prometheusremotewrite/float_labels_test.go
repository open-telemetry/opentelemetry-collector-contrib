// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewrite

import (
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	internalmetadata "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheusremotewrite/internal/metadata"
)

func setOpenMetricsFloatLabels(t *testing.T, enabled bool) {
	t.Helper()
	gate := internalmetadata.PkgPrometheusremotewriteOpenMetricsFloatLabelsFeatureGate
	prev := gate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), prev))
	})
}

func floatLabelsMetrics() pmetric.Metrics {
	ts := pcommon.NewTimestampFromTime(time.Now())
	md := pmetric.NewMetrics()
	sm := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()

	h := sm.Metrics().AppendEmpty()
	h.SetName("test_hist")
	hist := h.SetEmptyHistogram()
	hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	hdp := hist.DataPoints().AppendEmpty()
	hdp.SetTimestamp(ts)
	hdp.ExplicitBounds().FromRaw([]float64{0.00001, 0.5, 1, 10, 250})
	hdp.BucketCounts().FromRaw([]uint64{1, 1, 1, 2, 3, 4})
	hdp.SetCount(10)

	s := sm.Metrics().AppendEmpty()
	s.SetName("test_summary")
	sdp := s.SetEmptySummary().DataPoints().AppendEmpty()
	sdp.SetTimestamp(ts)
	for _, q := range []float64{0.5, 1} {
		qv := sdp.QuantileValues().AppendEmpty()
		qv.SetQuantile(q)
		qv.SetValue(1)
	}
	return md
}

func TestFloatLabelsFormat(t *testing.T) {
	tests := []struct {
		name          string
		enabled       bool
		wantLe        []string
		wantQuantiles []string
	}{
		{
			name:          "gate disabled keeps previous format",
			wantLe:        []string{"0.00001", "0.5", "1", "10", "250", "+Inf"},
			wantQuantiles: []string{"0.5", "1"},
		},
		{
			name:          "gate enabled uses OpenMetrics format",
			enabled:       true,
			wantLe:        []string{"1e-05", "0.5", "1.0", "10.0", "250.0", "+Inf"},
			wantQuantiles: []string{"0.5", "1.0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setOpenMetricsFloatLabels(t, tt.enabled)
			settings := Settings{DisableTargetInfo: true, DisableScopeInfo: true}

			t.Run("v1", func(t *testing.T) {
				series, err := FromMetrics(floatLabelsMetrics(), settings)
				require.NoError(t, err)
				var le, quantiles []string
				for _, s := range series {
					for _, l := range s.Labels {
						switch l.Name {
						case model.BucketLabel:
							le = append(le, l.Value)
						case model.QuantileLabel:
							quantiles = append(quantiles, l.Value)
						}
					}
				}
				assert.ElementsMatch(t, tt.wantLe, le)
				assert.ElementsMatch(t, tt.wantQuantiles, quantiles)
			})

			t.Run("v2", func(t *testing.T) {
				series, table, err := FromMetricsV2(floatLabelsMetrics(), settings)
				require.NoError(t, err)
				var le, quantiles []string
				var b labels.ScratchBuilder
				for _, s := range series {
					lbls, err := s.ToLabels(&b, table.Symbols())
					require.NoError(t, err)
					if v := lbls.Get(model.BucketLabel); v != "" {
						le = append(le, v)
					}
					if v := lbls.Get(model.QuantileLabel); v != "" {
						quantiles = append(quantiles, v)
					}
				}
				assert.ElementsMatch(t, tt.wantLe, le)
				assert.ElementsMatch(t, tt.wantQuantiles, quantiles)
			})
		})
	}
}
