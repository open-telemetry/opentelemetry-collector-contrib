// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewrite

import (
	"math"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/prometheus/common/model"
	"github.com/prometheus/otlptranslator"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/prompb"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/testdata"
)

func TestAddResourceTargetInfoV2(t *testing.T) {
	resourceAttrMap := map[string]any{
		"service.name":        "service-name",
		"service.namespace":   "service-namespace",
		"service.instance.id": "service-instance-id",
	}
	resourceWithServiceAttrs := pcommon.NewResource()
	require.NoError(t, resourceWithServiceAttrs.Attributes().FromRaw(resourceAttrMap))
	resourceWithServiceAttrs.Attributes().PutStr("resource_attr", "resource-attr-val-1")
	resourceWithOnlyServiceAttrs := pcommon.NewResource()
	require.NoError(t, resourceWithOnlyServiceAttrs.Attributes().FromRaw(resourceAttrMap))
	// service.name is an identifying resource attribute.
	resourceWithOnlyServiceName := pcommon.NewResource()
	resourceWithOnlyServiceName.Attributes().PutStr("service.name", "service-name")
	resourceWithOnlyServiceName.Attributes().PutStr("resource_attr", "resource-attr-val-1")
	// service.instance.id is an identifying resource attribute.
	resourceWithOnlyServiceID := pcommon.NewResource()
	resourceWithOnlyServiceID.Attributes().PutStr("service.instance.id", "service-instance-id")
	resourceWithOnlyServiceID.Attributes().PutStr("resource_attr", "resource-attr-val-1")
	for _, tc := range []struct {
		desc           string
		resource       pcommon.Resource
		settings       Settings
		timestamp      pcommon.Timestamp
		wantLabels     []prompb.Label
		wantLabelsRefs []uint32
		wantHelpRef    uint32
	}{
		{
			desc:     "empty resource",
			resource: pcommon.NewResource(),
		},
		{
			desc:      "empty resource with external job label",
			resource:  pcommon.NewResource(),
			timestamp: testdata.TestMetricStartTimestamp,
			settings:  Settings{ExternalLabels: map[string]string{"job": "ext-job"}},
		},
		{
			desc:     "disable target info metric",
			resource: resourceWithOnlyServiceName,
			settings: Settings{DisableTargetInfo: true},
		},
		{
			desc:      "with resource missing both service.name and service.instance.id resource attributes",
			resource:  testdata.GenerateMetricsNoLibraries().ResourceMetrics().At(0).Resource(),
			timestamp: testdata.TestMetricStartTimestamp,
		},
		{
			desc:      "with resource including service.instance.id, and missing service.name resource attribute",
			resource:  resourceWithOnlyServiceID,
			timestamp: testdata.TestMetricStartTimestamp,
			wantLabels: []prompb.Label{
				{Name: model.MetricNameLabel, Value: "target_info"},
				{Name: model.InstanceLabel, Value: "service-instance-id"},
				{Name: "resource_attr", Value: "resource-attr-val-1"},
				{Name: "service_instance_id", Value: "service-instance-id"},
			},
			wantLabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 4},
			wantHelpRef:    8,
		},
		{
			desc:      "with resource including service.name, and missing service.instance.id resource attribute",
			resource:  resourceWithOnlyServiceName,
			timestamp: testdata.TestMetricStartTimestamp,
			wantLabels: []prompb.Label{
				{Name: model.MetricNameLabel, Value: "target_info"},
				{Name: model.JobLabel, Value: "service-name"},
				{Name: "resource_attr", Value: "resource-attr-val-1"},
				{Name: "service_name", Value: "service-name"},
			},
			wantLabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 4},
			wantHelpRef:    8,
		},
		{
			desc:      "with valid resource, with namespace",
			resource:  resourceWithOnlyServiceName,
			timestamp: testdata.TestMetricStartTimestamp,
			settings:  Settings{Namespace: "foo"},
			wantLabels: []prompb.Label{
				{Name: model.MetricNameLabel, Value: "foo_target_info"},
				{Name: model.JobLabel, Value: "service-name"},
				{Name: "resource_attr", Value: "resource-attr-val-1"},
				{Name: "service_name", Value: "service-name"},
			},
			wantLabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 4},
			wantHelpRef:    8,
		},
		{
			desc:      "with resource, with service attributes",
			resource:  resourceWithServiceAttrs,
			timestamp: testdata.TestMetricStartTimestamp,
			wantLabels: []prompb.Label{
				{Name: model.MetricNameLabel, Value: "target_info"},
				{Name: model.InstanceLabel, Value: "service-instance-id"},
				{Name: model.JobLabel, Value: "service-namespace/service-name"},
				{Name: "resource_attr", Value: "resource-attr-val-1"},
				{Name: "service_instance_id", Value: "service-instance-id"},
				{Name: "service_name", Value: "service-name"},
				{Name: "service_namespace", Value: "service-namespace"},
			},
			wantLabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 4, 10, 11, 12, 13},
			wantHelpRef:    14,
		},
		{
			desc:      "with resource, with only service attributes",
			resource:  resourceWithOnlyServiceAttrs,
			timestamp: testdata.TestMetricStartTimestamp,
			wantLabels: []prompb.Label{
				{Name: model.MetricNameLabel, Value: "target_info"},
				{Name: model.InstanceLabel, Value: "service-instance-id"},
				{Name: model.JobLabel, Value: "service-namespace/service-name"},
				{Name: "service_instance_id", Value: "service-instance-id"},
				{Name: "service_name", Value: "service-name"},
				{Name: "service_namespace", Value: "service-namespace"},
			},
			wantLabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 4, 8, 9, 10, 11},
			wantHelpRef:    12,
		},
		{
			// If there's no timestamp, target_info shouldn't be generated, since we don't know when the write is from.
			desc:      "with resource, with service attributes, without timestamp",
			resource:  resourceWithServiceAttrs,
			timestamp: 0,
		},
		{
			desc: "preserve leading and consecutive underscores in target_info labels",
			resource: func() pcommon.Resource {
				r := pcommon.NewResource()
				r.Attributes().PutStr("service.name", "my_service")
				r.Attributes().PutStr("_foo", "leading")
				r.Attributes().PutStr("app__component", "backend")
				return r
			}(),
			timestamp: testdata.TestMetricStartTimestamp,
			wantLabels: []prompb.Label{
				{Name: model.MetricNameLabel, Value: "target_info"},
				{Name: "_foo", Value: "leading"},
				{Name: "app__component", Value: "backend"},
				{Name: model.JobLabel, Value: "my_service"},
				{Name: "service_name", Value: "my_service"},
			},
			wantLabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 8},
			wantHelpRef:    10,
		},
		{
			desc: "with resource, NoTranslation strategy preserves dots in attribute names",
			resource: func() pcommon.Resource {
				r := pcommon.NewResource()
				r.Attributes().PutStr("service.name", "my_service")
				r.Attributes().PutStr("service.instance.id", "my_id")
				r.Attributes().PutStr("server.address", "oteljob")
				r.Attributes().PutStr("server.port", "9464")
				return r
			}(),
			timestamp: testdata.TestMetricStartTimestamp,
			settings:  Settings{TranslationStrategy: "NoTranslation"},
			wantLabels: []prompb.Label{
				{Name: model.MetricNameLabel, Value: "target_info"},
				{Name: model.InstanceLabel, Value: "my_id"},
				{Name: model.JobLabel, Value: "my_service"},
				{Name: "server.address", Value: "oteljob"},
				{Name: "server.port", Value: "9464"},
				{Name: "service.instance.id", Value: "my_id"},
				{Name: "service.name", Value: "my_service"},
			},
			wantLabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 4, 12, 6},
			wantHelpRef:    13,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			converter := newPrometheusConverterV2(tc.settings)

			err := converter.addResourceTargetInfoV2(tc.resource, tc.settings, tc.timestamp)
			require.NoError(t, err)

			if len(tc.wantLabels) == 0 || tc.settings.DisableTargetInfo {
				assert.Empty(t, converter.timeSeries())
				return
			}

			expected := map[uint64]*writev2.TimeSeries{
				timeSeriesSignature(tc.wantLabels): {
					LabelsRefs: tc.wantLabelsRefs,
					Samples: []writev2.Sample{
						{
							Value:     1,
							Timestamp: 1581452772000,
						},
					},
					Metadata: writev2.Metadata{
						Type:    writev2.Metadata_METRIC_TYPE_GAUGE,
						HelpRef: tc.wantHelpRef,
						UnitRef: 0,
					},
				},
			}
			assert.Exactly(t, expected, converter.unique)
			assert.Empty(t, converter.conflicts)
		})
	}
}

func TestPrometheusConverterV2_AddSummaryDataPoints(t *testing.T) {
	ts := pcommon.Timestamp(time.Now().UnixNano())
	startTs := ts - pcommon.Timestamp(time.Hour)
	tests := []struct {
		name   string
		metric func() pmetric.Metric
		want   func() map[uint64]*writev2.TimeSeries
	}{
		{
			name: "summary with start time",
			metric: func() pmetric.Metric {
				metric := pmetric.NewMetric()
				metric.SetName("test_summary")
				metric.SetEmptySummary()

				dp := metric.Summary().DataPoints().AppendEmpty()
				dp.SetTimestamp(ts)
				dp.SetStartTimestamp(startTs)
				qt := dp.QuantileValues().AppendEmpty()
				qt.SetQuantile(0.5)
				qt.SetValue(1)

				return metric
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary" + countStr},
				}
				sumLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary" + sumStr},
				}
				quantileLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary"},
					{Name: model.QuantileLabel, Value: "0.5"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 3},
						Samples: []writev2.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts), StartTimestamp: convertTimeStamp(startTs)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_SUMMARY,
							HelpRef: 0,
						},
					},
					timeSeriesSignature(sumLabels): {
						LabelsRefs: []uint32{1, 2},
						Samples: []writev2.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts), StartTimestamp: convertTimeStamp(startTs)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_SUMMARY,
							HelpRef: 0,
						},
					},
					timeSeriesSignature(quantileLabels): {
						LabelsRefs: []uint32{1, 4, 5, 6},
						Samples: []writev2.Sample{
							{Value: 1, Timestamp: convertTimeStamp(ts), StartTimestamp: convertTimeStamp(startTs)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_SUMMARY,
							HelpRef: 0,
						},
					},
				}
			},
		},
		{
			name: "summary without start time",
			metric: func() pmetric.Metric {
				metric := pmetric.NewMetric()
				metric.SetName("test_summary")
				metric.SetEmptySummary()

				dp := metric.Summary().DataPoints().AppendEmpty()
				dp.SetTimestamp(ts)

				return metric
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary" + countStr},
				}
				sumLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary" + sumStr},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 3},
						Samples: []writev2.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_SUMMARY,
							HelpRef: 0,
						},
					},
					timeSeriesSignature(sumLabels): {
						LabelsRefs: []uint32{1, 2},
						Samples: []writev2.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_SUMMARY,
							HelpRef: 0,
						},
					},
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metric := tt.metric()
			converter := newPrometheusConverterV2(Settings{})

			unitNamer := otlptranslator.UnitNamer{}
			m := metadata{
				Type: otelMetricTypeToPromMetricTypeV2(metric),
				Help: metric.Description(),
				Unit: unitNamer.Build(metric.Unit()),
			}

			err := converter.addSummaryDataPoints(
				metric.Summary().DataPoints(),
				pcommon.NewResource(),
				pcommon.NewInstrumentationScope(),
				"",
				Settings{},
				metric.Name(),
				m,
			)
			require.NoError(t, err)
			assert.Equal(t, tt.want(), converter.unique)
			assert.Empty(t, converter.conflicts)
		})
	}
}

func TestPrometheusConverterV2_AddHistogramDataPoints(t *testing.T) {
	ts := pcommon.Timestamp(time.Now().UnixNano())
	startTs := ts - pcommon.Timestamp(time.Hour)
	tests := []struct {
		name     string
		metric   func() pmetric.Metric
		settings Settings
		want     func() map[uint64]*writev2.TimeSeries
		wantErr  bool
		check    func(t *testing.T, converter *prometheusConverterV2)
	}{
		{
			name: "histogram with start time",
			metric: func() pmetric.Metric {
				metric := pmetric.NewMetric()
				metric.SetName("test_hist")
				metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				pt := metric.Histogram().DataPoints().AppendEmpty()
				pt.SetTimestamp(ts)
				pt.SetStartTimestamp(startTs)

				return metric
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_hist" + countStr},
				}
				infLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_hist_bucket"},
					{Name: model.BucketLabel, Value: "+Inf"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(infLabels): {
						LabelsRefs: []uint32{1, 3, 4, 5},
						Samples: []writev2.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts), StartTimestamp: convertTimeStamp(startTs)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_HISTOGRAM,
							HelpRef: 0,
						},
					},
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 2},
						Samples: []writev2.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts), StartTimestamp: convertTimeStamp(startTs)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_HISTOGRAM,
							HelpRef: 0,
						},
					},
				}
			},
		},
		{
			name: "histogram without start time",
			metric: func() pmetric.Metric {
				metric := pmetric.NewMetric()
				metric.SetName("test_hist")
				metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				pt := metric.Histogram().DataPoints().AppendEmpty()
				pt.SetTimestamp(ts)

				return metric
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_hist" + countStr},
				}
				infLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_hist_bucket"},
					{Name: model.BucketLabel, Value: "+Inf"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(infLabels): {
						LabelsRefs: []uint32{1, 3, 4, 5},
						Samples: []writev2.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_HISTOGRAM,
							HelpRef: 0,
						},
					},
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 2},
						Samples: []writev2.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_HISTOGRAM,
							HelpRef: 0,
						},
					},
				}
			},
		},
		{
			name:     "NHCB only",
			metric:   newTestExplicitHistogram,
			settings: Settings{ConvertExplicitHistogramsToNHCB: true},
			check: func(t *testing.T, converter *prometheusConverterV2) {
				require.Len(t, converter.unique, 1, "NHCB-only emits a single native series")
				for _, series := range converter.unique {
					require.Len(t, series.Histograms, 1)
					assert.Empty(t, series.Samples, "no classic samples in NHCB-only mode")
					assert.Equal(t, histogram.CustomBucketsSchema, series.Histograms[0].Schema)
				}
				require.NotNil(t, v2SeriesByName(t, converter, "test_hist"), "native series uses the base metric name")
			},
		},
		{
			name:     "NHCB with classic kept",
			metric:   newTestExplicitHistogram,
			settings: Settings{ConvertExplicitHistogramsToNHCB: true, KeepClassicHistograms: true},
			check: func(t *testing.T, converter *prometheusConverterV2) {
				var nativeSeries, classicSamples int
				for _, series := range converter.unique {
					nativeSeries += len(series.Histograms)
					classicSamples += len(series.Samples)
				}
				assert.Equal(t, 1, nativeSeries, "one NHCB datapoint emitted alongside classic")
				assert.Positive(t, classicSamples, "classic _bucket/_sum/_count still emitted")
				require.NotNil(t, v2SeriesByName(t, converter, "test_hist"), "native series present under base name")
				require.NotNil(t, v2SeriesByName(t, converter, "test_hist_bucket"), "classic _bucket series present")
				require.NotNil(t, v2SeriesByName(t, converter, "test_hist_count"), "classic _count series present")
			},
		},
		{
			name: "NHCB carries exemplars",
			metric: func() pmetric.Metric {
				metric := newTestExplicitHistogram()
				ex := metric.Histogram().DataPoints().At(0).Exemplars().AppendEmpty()
				ex.SetTimestamp(testHistTimestamp)
				ex.SetDoubleValue(7)
				return metric
			},
			settings: Settings{ConvertExplicitHistogramsToNHCB: true},
			check: func(t *testing.T, converter *prometheusConverterV2) {
				nativeTS := v2SeriesByName(t, converter, "test_hist")
				require.NotNil(t, nativeTS)
				require.Len(t, nativeTS.Exemplars, 1, "exemplar carried onto the NHCB series")
				assert.Equal(t, 7.0, nativeTS.Exemplars[0].Value)
			},
		},
		{
			name:     "classic mode does not emit the bare metric name",
			metric:   newTestExplicitHistogram,
			settings: Settings{},
			check: func(t *testing.T, converter *prometheusConverterV2) {
				for _, series := range converter.unique {
					assert.Empty(t, series.Histograms, "no native histograms when conversion is off")
				}
				assert.Nil(t, v2SeriesByName(t, converter, "test_hist"),
					"classic mode emits only _bucket/_sum/_count, never the bare name")
			},
		},
		{
			name: "NHCB drops data point without sum",
			metric: func() pmetric.Metric {
				metric := newTestExplicitHistogram()
				metric.Histogram().DataPoints().At(0).RemoveSum()
				return metric
			},
			settings: Settings{ConvertExplicitHistogramsToNHCB: true},
			wantErr:  true,
			check: func(t *testing.T, converter *prometheusConverterV2) {
				assert.Empty(t, converter.unique, "no series emitted for a data point without sum")
			},
		},
		{
			name: "classic mode carries exemplars on matching bucket series",
			metric: func() pmetric.Metric {
				metric := newTestExplicitHistogram()
				ex1 := metric.Histogram().DataPoints().At(0).Exemplars().AppendEmpty()
				ex1.SetTimestamp(testHistTimestamp)
				ex1.SetDoubleValue(1.5)
				ex2 := metric.Histogram().DataPoints().At(0).Exemplars().AppendEmpty()
				ex2.SetTimestamp(testHistTimestamp)
				ex2.SetDoubleValue(7)
				return metric
			},
			settings: Settings{},
			check: func(t *testing.T, converter *prometheusConverterV2) {
				symbols := converter.symbolTable.Symbols()
				var b labels.ScratchBuilder
				exemplarByBucket := map[string][]writev2.Exemplar{}
				for _, series := range converter.unique {
					lbls, err := series.ToLabels(&b, symbols)
					require.NoError(t, err)
					if lbls.Get(model.MetricNameLabel) == "test_hist_bucket" {
						exemplarByBucket[lbls.Get(model.BucketLabel)] = series.Exemplars
					} else {
						assert.Empty(t, series.Exemplars)
					}
				}
				assert.Empty(t, exemplarByBucket["1"])
				require.Len(t, exemplarByBucket["2"], 1)
				assert.Equal(t, 1.5, exemplarByBucket["2"][0].Value)
				assert.Empty(t, exemplarByBucket["3"])
				require.Len(t, exemplarByBucket["+Inf"], 1)
				assert.Equal(t, 7.0, exemplarByBucket["+Inf"][0].Value)
			},
		},
		{
			name: "NHCB conversion error keeps classic",
			metric: func() pmetric.Metric {
				metric := newTestExplicitHistogram()
				metric.Histogram().DataPoints().At(0).ExplicitBounds().FromRaw([]float64{1, math.NaN(), 3})
				return metric
			},
			settings: Settings{ConvertExplicitHistogramsToNHCB: true, KeepClassicHistograms: true},
			wantErr:  true,
			check: func(t *testing.T, converter *prometheusConverterV2) {
				if nativeTS := v2SeriesByName(t, converter, "test_hist"); nativeTS != nil {
					assert.Empty(t, nativeTS.Histograms, "no native histogram appended on conversion error")
				}
				require.NotNil(t, v2SeriesByName(t, converter, "test_hist_count"), "classic series still emitted on NHCB error")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metric := tt.metric()
			converter := newPrometheusConverterV2(tt.settings)
			unitNamer := otlptranslator.UnitNamer{}
			m := metadata{
				Type: otelMetricTypeToPromMetricTypeV2(metric),
				Help: metric.Description(),
				Unit: unitNamer.Build(metric.Unit()),
			}
			err := converter.addHistogramDataPoints(
				metric.Histogram().DataPoints(),
				pcommon.NewResource(),
				pcommon.NewInstrumentationScope(),
				"",
				tt.settings,
				metric.Name(),
				m,
			)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if tt.want != nil {
				assert.Equal(t, tt.want(), converter.unique)
				assert.Empty(t, converter.conflicts)
			}
			if tt.check != nil {
				tt.check(t, converter)
			}
		})
	}
}

// v2SeriesByName resolves each RW2 time series' labels through the symbol table and
// returns the one whose __name__ equals name, or nil.
func v2SeriesByName(t *testing.T, c *prometheusConverterV2, name string) *writev2.TimeSeries {
	t.Helper()
	symbols := c.symbolTable.Symbols()
	all := c.timeSeries()
	var b labels.ScratchBuilder
	for i := range all {
		lbls, err := all[i].ToLabels(&b, symbols)
		require.NoError(t, err)
		if lbls.Get(model.MetricNameLabel) == name {
			return &all[i]
		}
	}
	return nil
}

func TestPrometheusConverterV2_addExemplars(t *testing.T) {
	newTSWithSample := func() *writev2.TimeSeries {
		return &writev2.TimeSeries{
			Samples: []writev2.Sample{{Value: float64(intVal1), Timestamp: msTime1}},
		}
	}
	getBucketBoundsDataV2 := func(values []float64, timeSeries *writev2.TimeSeries) []bucketBoundsDataV2 {
		b := make([]bucketBoundsDataV2, len(values))
		for i, value := range values {
			b[i] = bucketBoundsDataV2{ts: timeSeries, bound: value}
		}
		return b
	}

	ts1 := newTSWithSample()
	ts2 := newTSWithSample()
	tsNoSample := &writev2.TimeSeries{}

	tests := []struct {
		name         string
		orig         map[uint64]*writev2.TimeSeries
		dataPoint    pmetric.HistogramDataPoint
		bucketBounds []bucketBoundsDataV2
		want         map[uint64]*writev2.TimeSeries
	}{
		{
			name:      "timeSeries_is_empty",
			orig:      map[uint64]*writev2.TimeSeries{},
			dataPoint: getHistogramDataPointWithExemplars(t, time.UnixMilli(msTime1), float64(intVal1), traceIDValue1, "", "", ""),
			bucketBounds: getBucketBoundsDataV2(
				[]float64{1, 2, 3},
				newTSWithSample(),
			),
			want: map[uint64]*writev2.TimeSeries{},
		},
		{
			name: "timeSeries_without_sample",
			orig: map[uint64]*writev2.TimeSeries{
				lb1Sig: tsNoSample,
			},
			dataPoint:    getHistogramDataPointWithExemplars(t, time.UnixMilli(msTime1), float64(intVal1), traceIDValue1, "", "", ""),
			bucketBounds: getBucketBoundsDataV2([]float64{1, 2, 3}, tsNoSample),
			want: map[uint64]*writev2.TimeSeries{
				lb1Sig: {},
			},
		},
		{
			name: "exemplar_value_less_than_bucket_bound",
			orig: map[uint64]*writev2.TimeSeries{
				lb1Sig: ts1,
			},
			dataPoint:    getHistogramDataPointWithExemplars(t, time.UnixMilli(msTime1), floatVal2, traceIDValue1, "", "", ""),
			bucketBounds: getBucketBoundsDataV2([]float64{1, 2, 3}, ts1),
			want: map[uint64]*writev2.TimeSeries{
				lb1Sig: {
					Samples: []writev2.Sample{{Value: float64(intVal1), Timestamp: msTime1}},
					Exemplars: []writev2.Exemplar{
						{
							Value:      floatVal2,
							Timestamp:  msTime1,
							LabelsRefs: []uint32{1, 2},
						},
					},
				},
			},
		},
		{
			name: "infinite_bucket_bound",
			orig: map[uint64]*writev2.TimeSeries{
				lb1Sig: ts2,
			},
			dataPoint:    getHistogramDataPointWithExemplars(t, time.UnixMilli(msTime1), math.MaxFloat64, traceIDValue1, "", "", ""),
			bucketBounds: getBucketBoundsDataV2([]float64{1, math.Inf(1)}, ts2),
			want: map[uint64]*writev2.TimeSeries{
				lb1Sig: {
					Samples: []writev2.Sample{{Value: float64(intVal1), Timestamp: msTime1}},
					Exemplars: []writev2.Exemplar{
						{
							Value:      math.MaxFloat64,
							Timestamp:  msTime1,
							LabelsRefs: []uint32{1, 2},
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			converter := newPrometheusConverterV2(Settings{})
			converter.unique = tt.orig
			converter.addExemplars(tt.dataPoint, tt.bucketBounds)
			assert.Exactly(t, tt.want, converter.unique)
		})
	}
}

func TestPrometheusConverterV2_AddHistogramDataPointsFloatLeLabels(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
		want    []string
	}{
		{
			name: "gate disabled",
			want: []string{"0", "0.00001", "0.5", "1", "10", "250", "+Inf"},
		},
		{
			name:    "gate enabled",
			enabled: true,
			want:    []string{"0.0", "1e-05", "0.5", "1.0", "10.0", "250.0", "+Inf"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setOpenMetricsFloatLabels(t, tt.enabled)
			ts := pcommon.Timestamp(time.Now().UnixNano())
			metric := pmetric.NewMetric()
			metric.SetName("test_hist")
			metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

			pt := metric.Histogram().DataPoints().AppendEmpty()
			pt.SetTimestamp(ts)
			pt.ExplicitBounds().FromRaw([]float64{0, 0.00001, 0.5, 1, 10, 250})
			pt.BucketCounts().FromRaw([]uint64{1, 1, 1, 1, 2, 3, 4})

			converter := newPrometheusConverterV2(Settings{})
			unitNamer := otlptranslator.UnitNamer{}
			m := metadata{
				Type: otelMetricTypeToPromMetricTypeV2(metric),
				Help: metric.Description(),
				Unit: unitNamer.Build(metric.Unit()),
			}
			err := converter.addHistogramDataPoints(
				metric.Histogram().DataPoints(),
				pcommon.NewResource(),
				pcommon.NewInstrumentationScope(),
				"",
				Settings{},
				metric.Name(),
				m,
			)
			require.NoError(t, err)

			assert.ElementsMatch(t, tt.want, labelValuesV2(converter, model.BucketLabel))
			assert.Empty(t, converter.conflicts)
		})
	}
}

func TestPrometheusConverterV2_AddSummaryDataPointsFloatQuantileLabels(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
		want    []string
	}{
		{
			name: "gate disabled",
			want: []string{"0", "0.00001", "0.5", "0.99", "1"},
		},
		{
			name:    "gate enabled",
			enabled: true,
			want:    []string{"0.0", "1e-05", "0.5", "0.99", "1.0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setOpenMetricsFloatLabels(t, tt.enabled)
			ts := pcommon.Timestamp(time.Now().UnixNano())
			metric := pmetric.NewMetric()
			metric.SetName("test_summary")
			pt := metric.SetEmptySummary().DataPoints().AppendEmpty()
			pt.SetTimestamp(ts)
			for _, q := range []float64{0, 0.00001, 0.5, 0.99, 1} {
				qv := pt.QuantileValues().AppendEmpty()
				qv.SetQuantile(q)
				qv.SetValue(1)
			}

			converter := newPrometheusConverterV2(Settings{})
			unitNamer := otlptranslator.UnitNamer{}
			m := metadata{
				Type: otelMetricTypeToPromMetricTypeV2(metric),
				Help: metric.Description(),
				Unit: unitNamer.Build(metric.Unit()),
			}
			err := converter.addSummaryDataPoints(
				metric.Summary().DataPoints(),
				pcommon.NewResource(),
				pcommon.NewInstrumentationScope(),
				"",
				Settings{},
				metric.Name(),
				m,
			)
			require.NoError(t, err)

			assert.ElementsMatch(t, tt.want, labelValuesV2(converter, model.QuantileLabel))
			assert.Empty(t, converter.conflicts)
		})
	}
}

// labelValuesV2 returns the values of the label called name across all
// series held by the v2 converter.
func labelValuesV2(converter *prometheusConverterV2, name string) []string {
	symbols := converter.symbolTable.Symbols()
	var values []string
	for _, series := range converter.unique {
		for i := 0; i+1 < len(series.LabelsRefs); i += 2 {
			if symbols[series.LabelsRefs[i]] == name {
				values = append(values, symbols[series.LabelsRefs[i+1]])
			}
		}
	}
	return values
}

func TestPrometheusConverterV2_AddSampleWithLabels(t *testing.T) {
	tests := []struct {
		name            string
		sampleValue     float64
		timestamp       int64
		startTimestamp  int64
		noRecordedValue bool
		baseName        string
		baseLabels      []prompb.Label
		labelName       string
		labelValue      string
		metadata        metadata
		want            func() map[uint64]*writev2.TimeSeries
	}{
		{
			name:        "normal sample with additional label",
			sampleValue: 42.5,
			timestamp:   1234567890000,
			baseName:    "test_metric",
			baseLabels: []prompb.Label{
				{Name: "base_label", Value: "base_value"},
			},
			labelName:  "extra_label",
			labelValue: "extra_value",
			metadata: metadata{
				Type: writev2.Metadata_METRIC_TYPE_GAUGE,
				Help: "Test metric",
				Unit: "bytes",
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: "base_label", Value: "base_value"},
					{Name: "extra_label", Value: "extra_value"},
					{Name: model.MetricNameLabel, Value: "test_metric"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Samples: []writev2.Sample{
							{Value: 42.5, Timestamp: 1234567890000},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_GAUGE,
							HelpRef: 7,
							UnitRef: 8,
						},
					},
				}
			},
		},
		{
			name:        "normal sample without additional label",
			sampleValue: 100.0,
			timestamp:   1234567890000,
			baseName:    "test_metric_no_extra",
			baseLabels: []prompb.Label{
				{Name: "base_label", Value: "base_value"},
			},
			labelName:  "",
			labelValue: "",
			metadata: metadata{
				Type: writev2.Metadata_METRIC_TYPE_COUNTER,
				Help: "Test counter",
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: "base_label", Value: "base_value"},
					{Name: model.MetricNameLabel, Value: "test_metric_no_extra"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 2, 3, 4},
						Samples: []writev2.Sample{
							{Value: 100.0, Timestamp: 1234567890000},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_COUNTER,
							HelpRef: 5,
							UnitRef: 0,
						},
					},
				}
			},
		},
		{
			name:           "sample with start timestamp",
			sampleValue:    7.0,
			timestamp:      1234567890000,
			startTimestamp: 1234567880000,
			baseName:       "test_metric_with_start",
			baseLabels: []prompb.Label{
				{Name: "base_label", Value: "base_value"},
			},
			metadata: metadata{
				Type: writev2.Metadata_METRIC_TYPE_COUNTER,
				Help: "Test counter",
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: "base_label", Value: "base_value"},
					{Name: model.MetricNameLabel, Value: "test_metric_with_start"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 2, 3, 4},
						Samples: []writev2.Sample{
							{Value: 7.0, Timestamp: 1234567890000, StartTimestamp: 1234567880000},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_COUNTER,
							HelpRef: 5,
							UnitRef: 0,
						},
					},
				}
			},
		},
		{
			name:            "stale sample with noRecordedValue true",
			sampleValue:     50.0,
			timestamp:       1234567890000,
			noRecordedValue: true,
			baseName:        "test_stale_metric",
			baseLabels: []prompb.Label{
				{Name: "instance", Value: "localhost:8080"},
			},
			labelName:  "job",
			labelValue: "test_job",
			metadata: metadata{
				Type: writev2.Metadata_METRIC_TYPE_GAUGE,
				Help: "Test stale metric",
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: "instance", Value: "localhost:8080"},
					{Name: "job", Value: "test_job"},
					{Name: model.MetricNameLabel, Value: "test_stale_metric"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Samples: []writev2.Sample{
							{Value: math.Float64frombits(value.StaleNaN), Timestamp: 1234567890000},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_GAUGE,
							HelpRef: 7,
							UnitRef: 0,
						},
					},
				}
			},
		},
		{
			name:        "empty base labels",
			sampleValue: 15.0,
			timestamp:   1234567890000,
			baseName:    "simple_metric",
			baseLabels:  []prompb.Label{},
			labelName:   "service",
			labelValue:  "my_service",
			metadata: metadata{
				Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
				Help: "Simple histogram",
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: "service", Value: "my_service"},
					{Name: model.MetricNameLabel, Value: "simple_metric"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 2, 3, 4},
						Samples: []writev2.Sample{
							{Value: 15.0, Timestamp: 1234567890000},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_HISTOGRAM,
							HelpRef: 5,
							UnitRef: 0,
						},
					},
				}
			},
		},
		{
			name:        "partial label name only",
			sampleValue: 25.5,
			timestamp:   1234567890000,
			baseName:    "partial_metric",
			baseLabels: []prompb.Label{
				{Name: "region", Value: "us-west-1"},
			},
			labelName:  "environment",
			labelValue: "", // empty value should not add the label
			metadata: metadata{
				Type: writev2.Metadata_METRIC_TYPE_SUMMARY,
				Help: "Partial label test",
			},
			want: func() map[uint64]*writev2.TimeSeries {
				labels := []prompb.Label{
					{Name: "region", Value: "us-west-1"},
					{Name: model.MetricNameLabel, Value: "partial_metric"},
				}
				return map[uint64]*writev2.TimeSeries{
					timeSeriesSignature(labels): {
						LabelsRefs: []uint32{1, 2, 3, 4},
						Samples: []writev2.Sample{
							{Value: 25.5, Timestamp: 1234567890000},
						},
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_SUMMARY,
							HelpRef: 5,
							UnitRef: 0,
						},
					},
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			converter := newPrometheusConverterV2(Settings{})

			converter.addSampleWithLabels(
				tt.sampleValue,
				tt.timestamp,
				tt.startTimestamp,
				tt.noRecordedValue,
				tt.baseName,
				tt.baseLabels,
				tt.labelName,
				tt.labelValue,
				tt.metadata,
			)

			w := tt.want()
			diff := cmp.Diff(w, converter.unique, cmpopts.EquateNaNs())
			assert.Empty(t, diff)
			assert.Empty(t, converter.conflicts)
		})
	}
}
