// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewrite

import (
	"fmt"
	"maps"
	"math"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/prometheus/common/model"
	"github.com/prometheus/otlptranslator"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/timestamp"
	"github.com/prometheus/prometheus/prompb"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/testdata"
	prometheustranslator "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus"
)

func Test_isValidAggregationTemporality(t *testing.T) {
	l := pcommon.NewMap()

	tests := []struct {
		name   string
		metric pmetric.Metric
		want   bool
	}{
		{
			name: "summary",
			metric: func() pmetric.Metric {
				quantiles := pmetric.NewSummaryDataPointValueAtQuantileSlice()
				quantiles.AppendEmpty().SetValue(1)
				return getSummaryMetric("", l, 0, 0, 0, quantiles)
			}(),
			want: true,
		},
		{
			name:   "gauge",
			metric: getIntGaugeMetric("", l, 0, 0),
			want:   true,
		},
		{
			name:   "cumulative sum",
			metric: getIntSumMetric("", l, pmetric.AggregationTemporalityCumulative, 0, 0),
			want:   true,
		},
		{
			name: "cumulative histogram",
			metric: getHistogramMetric(
				"", l, pmetric.AggregationTemporalityCumulative, 0, 0, 0, []float64{}, []uint64{},
			),
			want: true,
		},
		{
			name: "cumulative exponential histogram",
			metric: func() pmetric.Metric {
				metric := pmetric.NewMetric()
				h := metric.SetEmptyExponentialHistogram()
				h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				return metric
			}(),
			want: true,
		},
		{
			name:   "missing type",
			metric: pmetric.NewMetric(),
			want:   false,
		},
		{
			name:   "unspecified sum temporality",
			metric: getIntSumMetric("", l, pmetric.AggregationTemporalityUnspecified, 0, 0),
			want:   false,
		},
		{
			name:   "delta sum",
			metric: getIntSumMetric("", l, pmetric.AggregationTemporalityDelta, 0, 0),
			want:   false,
		},
		{
			name: "delta histogram",
			metric: getHistogramMetric(
				"", l, pmetric.AggregationTemporalityDelta, 0, 0, 0, []float64{}, []uint64{},
			),
			want: false,
		},
		{
			name: "delta exponential histogram",
			metric: func() pmetric.Metric {
				metric := pmetric.NewMetric()
				h := metric.SetEmptyExponentialHistogram()
				h.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
				return metric
			}(),
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isValidAggregationTemporality(tt.metric)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestPrometheusConverter_addSample verifies that prometheusConverter.addSample adds the sample to the correct time series.
func TestPrometheusConverter_addSample(t *testing.T) {
	type testCase struct {
		metric pmetric.Metric
		sample prompb.Sample
		labels []prompb.Label
	}

	t.Run("empty_case", func(t *testing.T) {
		converter := newPrometheusConverter(Settings{})
		converter.addSample(nil, nil)
		assert.Empty(t, converter.unique)
		assert.Empty(t, converter.conflicts)
	})

	tests := []struct {
		name     string
		testCase []testCase
		want     map[uint64]*prompb.TimeSeries
	}{
		{
			name: "two_points_same_ts_same_metric",
			testCase: []testCase{
				{
					metric: validMetrics1[validDoubleGauge],
					sample: getSample(floatVal1, msTime1),
					labels: promLbs1,
				},
				{
					metric: validMetrics1[validDoubleGauge],
					sample: getSample(floatVal2, msTime2),
					labels: promLbs1,
				},
			},
			want: twoPointsSameTs(),
		},
		{
			name: "two_points_different_ts_same_metric",
			testCase: []testCase{
				{
					sample: getSample(float64(intVal1), msTime1),
					labels: promLbs1,
				},
				{
					sample: getSample(float64(intVal1), msTime2),
					labels: promLbs2,
				},
			},
			want: twoPointsDifferentTs(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			converter := newPrometheusConverter(Settings{})
			converter.addSample(&tt.testCase[0].sample, tt.testCase[0].labels)
			converter.addSample(&tt.testCase[1].sample, tt.testCase[1].labels)
			assert.Exactly(t, tt.want, converter.unique)
			assert.Empty(t, converter.conflicts)
		})
	}
}

// Test_timeSeriesSignature checks that timeSeriesSignature returns consistent and unique signatures for a distinct label set.
func Test_timeSeriesSignature(t *testing.T) {
	var oneKBLabels []prompb.Label
	for range 100 {
		const name = "12345"
		const value = "12345"
		oneKBLabels = append(oneKBLabels, prompb.Label{Name: name, Value: value})
	}

	tests := []struct {
		name   string
		lbs    []prompb.Label
		metric pmetric.Metric
	}{
		{
			"int64_signature",
			promLbs1,
			validMetrics1[validIntGauge],
		},
		{
			"histogram_signature",
			promLbs2,
			validMetrics1[validHistogram],
		},
		{
			"unordered_signature",
			getPromLabels(label22, value22, label21, value21),
			validMetrics1[validHistogram],
		},
		// descriptor type cannot be nil, as checked by validateAggregationTemporality
		{
			"nil_case",
			nil,
			validMetrics1[validHistogram],
		},
		{
			// Case that triggers optimized logic when exceeding 1 kb
			"greater_than_1kb_signature",
			oneKBLabels,
			validMetrics1[validIntGauge],
		},
	}

	calcSig := func(labels []prompb.Label) uint64 {
		sort.Sort(ByLabelName(labels))

		h := xxhash.New()
		for _, l := range labels {
			_, err := h.WriteString(l.Name)
			require.NoError(t, err)
			_, err = h.Write(seps)
			require.NoError(t, err)
			_, err = h.WriteString(l.Value)
			require.NoError(t, err)
			_, err = h.Write(seps)
			require.NoError(t, err)
		}

		return h.Sum64()
	}

	// run tests
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exp := calcSig(tt.lbs)
			sig := timeSeriesSignature(tt.lbs)
			assert.Equal(t, exp, sig)
		})
	}
}

// Test_createLabelSet checks resultant label names are sanitized and label in extra overrides label in labels if
// collision happens. It does not check whether labels are not sorted
func Test_createLabelSet(t *testing.T) {
	tests := []struct {
		name           string
		resource       pcommon.Resource
		orig           pcommon.Map
		externalLabels map[string]string
		extras         []string
		want           []prompb.Label
		expectErr      bool
	}{
		{
			name:           "labels_clean",
			resource:       pcommon.NewResource(),
			orig:           lbs1,
			externalLabels: map[string]string{},
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(label11, value11, label12, value12, label31, value31, label32, value32),
		},
		{
			name: "labels_with_resource",
			resource: func() pcommon.Resource {
				res := pcommon.NewResource()
				res.Attributes().PutStr("service.name", "prometheus")
				res.Attributes().PutStr("service.instance.id", "127.0.0.1:8080")
				return res
			}(),
			orig:           lbs1,
			externalLabels: map[string]string{},
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(label11, value11, label12, value12, label31, value31, label32, value32, "job", "prometheus", "instance", "127.0.0.1:8080"),
		},
		{
			name: "labels_with_nonstring_resource",
			resource: func() pcommon.Resource {
				res := pcommon.NewResource()
				res.Attributes().PutInt("service.name", 12345)
				res.Attributes().PutBool("service.instance.id", true)
				return res
			}(),
			orig:           lbs1,
			externalLabels: map[string]string{},
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(label11, value11, label12, value12, label31, value31, label32, value32, "job", "12345", "instance", "true"),
		},
		{
			name:           "labels_duplicate_in_extras",
			resource:       pcommon.NewResource(),
			orig:           lbs1,
			externalLabels: map[string]string{},
			extras:         []string{label11, value31},
			want:           getPromLabels(label11, value31, label12, value12),
		},
		{
			name:           "labels_dirty",
			resource:       pcommon.NewResource(),
			orig:           lbs1Dirty,
			externalLabels: map[string]string{},
			extras:         []string{label31 + dirty1, value31, label32, value32},
			want:           getPromLabels(label11+"_", value11, "_"+label12, value12, label31+"_", value31, label32, value32),
		},
		{
			name:           "no_original_case",
			resource:       pcommon.NewResource(),
			orig:           pcommon.NewMap(),
			externalLabels: map[string]string{},
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(label31, value31, label32, value32),
		},
		{
			name:           "empty_extra_case",
			resource:       pcommon.NewResource(),
			orig:           lbs1,
			externalLabels: map[string]string{},
			extras:         []string{"", ""},
			want:           getPromLabels(label11, value11, label12, value12, "", ""),
			expectErr:      true,
		},
		{
			name:           "single_left_over_case",
			resource:       pcommon.NewResource(),
			orig:           lbs1,
			externalLabels: map[string]string{},
			extras:         []string{label31, value31, label32},
			want:           getPromLabels(label11, value11, label12, value12, label31, value31),
		},
		{
			name:           "valid_external_labels",
			resource:       pcommon.NewResource(),
			orig:           lbs1,
			externalLabels: exlbs1,
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(label11, value11, label12, value12, label41, value41, label31, value31, label32, value32),
		},
		{
			name:           "overwritten_external_labels",
			resource:       pcommon.NewResource(),
			orig:           lbs1,
			externalLabels: exlbs2,
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(label11, value11, label12, value12, label31, value31, label32, value32),
		},
		{
			name:           "colliding attributes",
			resource:       pcommon.NewResource(),
			orig:           lbsColliding,
			externalLabels: nil,
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(collidingSanitized, value11+";"+value12, label31, value31, label32, value32),
		},
		{
			name:           "existing_attribute_value_is_the_same_as_the_new_label_value",
			resource:       pcommon.NewResource(),
			orig:           lbsCollidingSameValue,
			externalLabels: nil,
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(collidingSanitized, value11, label31, value31, label32, value32),
		},
		{
			name:           "sanitize_labels_starts_with_underscore",
			resource:       pcommon.NewResource(),
			orig:           lbs3,
			externalLabels: exlbs1,
			extras:         []string{label31, value31, label32, value32},
			want:           getPromLabels(label11, value11, label12, value12, label51, value51, label41, value41, label31, value31, label32, value32),
		},
		{
			name: "empty_attribute_value_excluded",
			resource: func() pcommon.Resource {
				res := pcommon.NewResource()
				res.Attributes().PutStr("resource.attr", "")
				return res
			}(),
			orig: func() pcommon.Map {
				m := pcommon.NewMap()
				m.PutStr(label11, value11)
				m.PutStr(label12, "")
				return m
			}(),
			externalLabels: map[string]string{},
			extras:         []string{label31, value31},
			want:           getPromLabels(label11, value11, label31, value31),
		},
		{
			name: "empty_service_name_excluded",
			resource: func() pcommon.Resource {
				res := pcommon.NewResource()
				res.Attributes().PutStr("service.name", "")
				res.Attributes().PutStr("service.instance.id", "")
				return res
			}(),
			orig:           lbs1,
			externalLabels: map[string]string{},
			want:           getPromLabels(label11, value11, label12, value12),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			labelNamer := otlptranslator.LabelNamer{PreserveMultipleUnderscores: true}
			got, err := createAttributes(tt.resource, tt.orig, pcommon.NewInstrumentationScope(), "", tt.externalLabels, nil, true, labelNamer, false, tt.extras...)
			if tt.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

func BenchmarkCreateAttributes(b *testing.B) {
	r := pcommon.NewResource()
	ext := map[string]string{}

	m := pcommon.NewMap()
	m.PutStr("test-string-key2", "test-value-2")
	m.PutStr("test-string-key1", "test-value-1")
	m.PutInt("test-int-key", 123)
	m.PutBool("test-bool-key", true)

	b.ReportAllocs()

	for b.Loop() {
		//nolint:errcheck
		createAttributes(r, m, pcommon.NewInstrumentationScope(), "", ext, nil, true, otlptranslator.LabelNamer{}, false)
	}
}

// TestPrometheusConverter_addExemplars verifies that prometheusConverter.addExemplars adds exemplars correctly given bucket bounds data.
func TestPrometheusConverter_addExemplars(t *testing.T) {
	ts1 := getTimeSeries(
		getPromLabels(label11, value11, label12, value12),
		getSample(float64(intVal1), msTime1),
	)
	ts2 := getTimeSeries(
		getPromLabels(label11, value11, label12, value12),
		getSample(float64(intVal1), msTime1),
	)
	tsMap1 := tsWithoutSampleAndExemplar()
	tests := []struct {
		name         string
		orig         map[uint64]*prompb.TimeSeries
		dataPoint    pmetric.HistogramDataPoint
		bucketBounds []bucketBoundsData
		want         map[uint64]*prompb.TimeSeries
	}{
		{
			name:      "timeSeries_is_empty",
			orig:      map[uint64]*prompb.TimeSeries{},
			dataPoint: getHistogramDataPointWithExemplars(t, time.UnixMilli(msTime1), float64(intVal1), traceIDValue1, "", "", ""),
			bucketBounds: getBucketBoundsData(
				[]float64{1, 2, 3},
				getTimeSeries(getPromLabels(label11, value11, label12, value12), getSample(float64(intVal1), msTime1)),
			),
			want: map[uint64]*prompb.TimeSeries{},
		},
		{
			name:         "timeSeries_without_sample",
			orig:         tsMap1,
			dataPoint:    getHistogramDataPointWithExemplars(t, time.UnixMilli(msTime1), float64(intVal1), traceIDValue1, "", "", ""),
			bucketBounds: getBucketBoundsData([]float64{1, 2, 3}, tsMap1[lb1Sig]),
			want:         tsWithoutSampleAndExemplar(),
		},
		{
			name: "exemplar_value_less_than_bucket_bound",
			orig: map[uint64]*prompb.TimeSeries{
				lb1Sig: ts1,
			},
			dataPoint:    getHistogramDataPointWithExemplars(t, time.UnixMilli(msTime1), floatVal2, traceIDValue1, "", "", ""),
			bucketBounds: getBucketBoundsData([]float64{1, 2, 3}, ts1),
			want:         tsWithSamplesAndExemplars(),
		},
		{
			name: "infinite_bucket_bound",
			orig: map[uint64]*prompb.TimeSeries{
				lb1Sig: ts2,
			},
			dataPoint:    getHistogramDataPointWithExemplars(t, time.UnixMilli(msTime1), math.MaxFloat64, traceIDValue1, "", "", ""),
			bucketBounds: getBucketBoundsData([]float64{1, math.Inf(1)}, ts2),
			want:         tsWithInfiniteBoundExemplarValue(),
		},
	}
	// run tests
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			converter := &prometheusConverter{
				unique: tt.orig,
			}
			converter.addExemplars(tt.dataPoint, tt.bucketBounds)
			assert.Exactly(t, tt.want, converter.unique)
		})
	}
}

// Test_getPromExemplars checks if exemplars is not nul and return the prometheus exemplars.
func Test_getPromExemplars(t *testing.T) {
	tnow := time.Now()
	tests := []struct {
		name      string
		histogram pmetric.HistogramDataPoint
		expected  []prompb.Exemplar
	}{
		{
			"with_exemplars",
			getHistogramDataPointWithExemplars(t, tnow, floatVal1, traceIDValue1, spanIDValue1, label11, value11),
			[]prompb.Exemplar{
				{
					Value:     floatVal1,
					Timestamp: timestamp.FromTime(tnow),
					Labels:    []prompb.Label{getLabel(otlptranslator.ExemplarTraceIDKey, traceIDValue1), getLabel(otlptranslator.ExemplarSpanIDKey, spanIDValue1), getLabel(label11, value11)},
				},
			},
		},
		{
			"with_exemplars_without_trace_or_span",
			getHistogramDataPointWithExemplars(t, tnow, floatVal1, "", "", label11, value11),
			[]prompb.Exemplar{
				{
					Value:     floatVal1,
					Timestamp: timestamp.FromTime(tnow),
					Labels:    []prompb.Label{getLabel(label11, value11)},
				},
			},
		},
		{
			"with_exemplars_int_value",
			getHistogramDataPointWithExemplars(t, tnow, intVal2, traceIDValue1, spanIDValue1, label11, value11),
			[]prompb.Exemplar{
				{
					Value:     float64(intVal2),
					Timestamp: timestamp.FromTime(tnow),
					Labels:    []prompb.Label{getLabel(otlptranslator.ExemplarTraceIDKey, traceIDValue1), getLabel(otlptranslator.ExemplarSpanIDKey, spanIDValue1), getLabel(label11, value11)},
				},
			},
		},
		{
			"duplicate_trace_id_dropped",
			getHistogramDataPointWithExemplars(t, tnow, floatVal1, traceIDValue1, spanIDValue1, otlptranslator.ExemplarTraceIDKey, "duplicate_val"),
			[]prompb.Exemplar{
				{
					Value:     floatVal1,
					Timestamp: timestamp.FromTime(tnow),
					Labels:    []prompb.Label{getLabel(otlptranslator.ExemplarTraceIDKey, traceIDValue1), getLabel(otlptranslator.ExemplarSpanIDKey, spanIDValue1)},
				},
			},
		},
		{
			"duplicate_span_id_dropped",
			getHistogramDataPointWithExemplars(t, tnow, floatVal1, traceIDValue1, spanIDValue1, otlptranslator.ExemplarSpanIDKey, "duplicate_val"),
			[]prompb.Exemplar{
				{
					Value:     floatVal1,
					Timestamp: timestamp.FromTime(tnow),
					Labels:    []prompb.Label{getLabel(otlptranslator.ExemplarTraceIDKey, traceIDValue1), getLabel(otlptranslator.ExemplarSpanIDKey, spanIDValue1)},
				},
			},
		},
		{
			"too_many_runes_drops_labels",
			getHistogramDataPointWithExemplars(t, tnow, floatVal1, "", "", keyWith129Runes, ""),
			[]prompb.Exemplar{
				{
					Value:     floatVal1,
					Timestamp: timestamp.FromTime(tnow),
				},
			},
		},
		{
			"runes_at_limit_bytes_over_keeps_labels",
			getHistogramDataPointWithExemplars(t, tnow, floatVal1, "", "", keyWith128Runes, ""),
			[]prompb.Exemplar{
				{
					Value:     floatVal1,
					Timestamp: timestamp.FromTime(tnow),
					Labels:    []prompb.Label{getLabel(keyWith128Runes, "")},
				},
			},
		},
		{
			"too_many_runes_with_exemplar_drops_attrs_keeps_exemplar",
			getHistogramDataPointWithExemplars(t, tnow, floatVal1, traceIDValue1, spanIDValue1, keyWith64Runes, ""),
			[]prompb.Exemplar{
				{
					Value:     floatVal1,
					Timestamp: timestamp.FromTime(tnow),
					Labels:    []prompb.Label{getLabel(otlptranslator.ExemplarTraceIDKey, traceIDValue1), getLabel(otlptranslator.ExemplarSpanIDKey, spanIDValue1)},
				},
			},
		},
		{
			"without_exemplar",
			pmetric.NewHistogramDataPoint(),
			[]prompb.Exemplar{},
		},
	}
	// run tests
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requests := getPromExemplars(tt.histogram)
			assert.Exactly(t, tt.expected, requests)
		})
	}
}

func Test_getPromExemplarsV2(t *testing.T) {
	tnow := time.Now()
	tests := []struct {
		name            string
		histogram       pmetric.HistogramDataPoint
		expected        []writev2.Exemplar
		expectedStrings []string
	}{
		{
			name:      "with_exemplars_double_value",
			histogram: getHistogramDataPointWithExemplars(t, tnow, floatVal1, traceIDValue1, spanIDValue1, label11, value11),
			expected: []writev2.Exemplar{
				{
					Value:      floatVal1,
					Timestamp:  timestamp.FromTime(tnow),
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
				},
			},
			expectedStrings: []string{otlptranslator.ExemplarSpanIDKey, spanIDValue1, label11, value11, otlptranslator.ExemplarTraceIDKey, traceIDValue1},
		},
		{
			name:      "with_exemplars_int_value",
			histogram: getHistogramDataPointWithExemplars(t, tnow, intVal2, traceIDValue1, spanIDValue1, label11, value11),
			expected: []writev2.Exemplar{
				{
					Value:      float64(intVal2),
					Timestamp:  timestamp.FromTime(tnow),
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
				},
			},
			expectedStrings: []string{otlptranslator.ExemplarSpanIDKey, spanIDValue1, label11, value11, otlptranslator.ExemplarTraceIDKey, traceIDValue1},
		},
		{
			name:      "with_exemplars_without_trace_or_span",
			histogram: getHistogramDataPointWithExemplars(t, tnow, floatVal1, "", "", label11, value11),
			expected: []writev2.Exemplar{
				{
					Value:      floatVal1,
					Timestamp:  timestamp.FromTime(tnow),
					LabelsRefs: []uint32{1, 2},
				},
			},
			expectedStrings: []string{label11, value11},
		},
		{
			name:      "duplicate_trace_id_dropped",
			histogram: getHistogramDataPointWithExemplars(t, tnow, floatVal1, traceIDValue1, spanIDValue1, otlptranslator.ExemplarTraceIDKey, "duplicate_val"),
			expected: []writev2.Exemplar{
				{
					Value:      floatVal1,
					Timestamp:  timestamp.FromTime(tnow),
					LabelsRefs: []uint32{1, 2, 3, 4},
				},
			},
			expectedStrings: []string{otlptranslator.ExemplarSpanIDKey, spanIDValue1, otlptranslator.ExemplarTraceIDKey, traceIDValue1},
		},
		{
			name:      "duplicate_span_id_dropped",
			histogram: getHistogramDataPointWithExemplars(t, tnow, floatVal1, traceIDValue1, spanIDValue1, otlptranslator.ExemplarSpanIDKey, "duplicate_val"),
			expected: []writev2.Exemplar{
				{
					Value:      floatVal1,
					Timestamp:  timestamp.FromTime(tnow),
					LabelsRefs: []uint32{1, 2, 3, 4},
				},
			},
			expectedStrings: []string{otlptranslator.ExemplarSpanIDKey, spanIDValue1, otlptranslator.ExemplarTraceIDKey, traceIDValue1},
		},
		{
			name:      "too_many_runes_drops_labels",
			histogram: getHistogramDataPointWithExemplars(t, tnow, floatVal1, "", "", keyWith129Runes, ""),
			expected: []writev2.Exemplar{
				{
					Value:      floatVal1,
					Timestamp:  timestamp.FromTime(tnow),
					LabelsRefs: nil,
				},
			},
			expectedStrings: nil,
		},
		{
			name:      "runes_at_limit_bytes_over_keeps_labels",
			histogram: getHistogramDataPointWithExemplars(t, tnow, floatVal1, "", "", keyWith128Runes, ""),
			expected: []writev2.Exemplar{
				{
					Value:      floatVal1,
					Timestamp:  timestamp.FromTime(tnow),
					LabelsRefs: []uint32{1, 2},
				},
			},
			expectedStrings: []string{keyWith128Runes, ""},
		},
		{
			name:      "too_many_runes_with_exemplar_drops_attrs_keeps_exemplar",
			histogram: getHistogramDataPointWithExemplars(t, tnow, floatVal1, traceIDValue1, spanIDValue1, keyWith64Runes, ""),
			expected: []writev2.Exemplar{
				{
					Value:      floatVal1,
					Timestamp:  timestamp.FromTime(tnow),
					LabelsRefs: []uint32{1, 2, 3, 4},
				},
			},
			expectedStrings: []string{otlptranslator.ExemplarSpanIDKey, spanIDValue1, otlptranslator.ExemplarTraceIDKey, traceIDValue1},
		},
		{
			name:            "without_exemplar",
			histogram:       pmetric.NewHistogramDataPoint(),
			expected:        []writev2.Exemplar{},
			expectedStrings: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			symbols := make(map[string]uint32)
			var counter uint32
			var recordedStrings []string
			symbolize := func(s string) uint32 {
				recordedStrings = append(recordedStrings, s)
				if id, ok := symbols[s]; ok {
					return id
				}
				counter++
				symbols[s] = counter
				return counter
			}
			requests := getPromExemplarsV2(tt.histogram, symbolize)
			assert.Exactly(t, tt.expected, requests)
			assert.Equal(t, tt.expectedStrings, recordedStrings)
		})
	}
}

func TestAddResourceTargetInfo(t *testing.T) {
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
		desc       string
		resource   pcommon.Resource
		settings   Settings
		timestamp  pcommon.Timestamp
		wantLabels []prompb.Label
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
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			converter := newPrometheusConverter(tc.settings)

			err := converter.addResourceTargetInfo(tc.resource, tc.settings, tc.timestamp)
			require.NoError(t, err)

			if len(tc.wantLabels) == 0 || tc.settings.DisableTargetInfo {
				assert.Empty(t, converter.timeSeries())
				return
			}

			expected := map[uint64]*prompb.TimeSeries{
				timeSeriesSignature(tc.wantLabels): {
					Labels: tc.wantLabels,
					Samples: []prompb.Sample{
						{
							Value:     1,
							Timestamp: 1581452772000,
						},
					},
				},
			}
			assert.Exactly(t, expected, converter.unique)
			assert.Empty(t, converter.conflicts)
		})
	}
}

func TestTargetInfoIdentifyingResourceAttributes(t *testing.T) {
	require.True(t, prometheustranslator.KeepIdentifyingResourceAttributesGate.IsEnabled())
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			gate := prometheustranslator.KeepIdentifyingResourceAttributesGate
			previous := gate.IsEnabled()
			require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
			t.Cleanup(func() {
				require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), previous))
			})
			for _, strategy := range []string{"UnderscoreEscapingWithSuffixes", "NoTranslation"} {
				for _, tc := range []struct {
					name       string
					attributes map[string]any
					want       map[string]string
				}{
					{
						name:       "all_service_attributes",
						attributes: map[string]any{"service.name": "api", "service.namespace": "shop", "service.instance.id": "replica-1", "region": "west"},
						want:       map[string]string{"job": "shop/api", "instance": "replica-1", "region": "west"},
					},
					{
						name:       "only_service_name",
						attributes: map[string]any{"service.name": "api"},
						want:       map[string]string{"job": "api"},
					},
					{
						name:       "only_service_instance_id",
						attributes: map[string]any{"service.instance.id": "replica-1"},
						want:       map[string]string{"instance": "replica-1"},
					},
					{
						name:       "no_identifier",
						attributes: map[string]any{"service.namespace": "shop", "region": "west"},
					},
				} {
					t.Run(strategy+"/"+tc.name, func(t *testing.T) {
						md := pmetric.NewMetrics()
						rm := md.ResourceMetrics().AppendEmpty()
						require.NoError(t, rm.Resource().Attributes().FromRaw(tc.attributes))
						metric := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
						metric.SetName("requests")
						metric.SetEmptyGauge().DataPoints().AppendEmpty().SetTimestamp(1_000_000_000)
						settings := Settings{TranslationStrategy: strategy}
						v1, err := FromMetrics(md, settings)
						require.NoError(t, err)
						v2, table, err := FromMetricsV2(md, settings)
						require.NoError(t, err)
						labelsByVersion := map[string][]map[string]string{"v1": {}, "v2": {}}
						for _, ts := range v1 {
							labels := map[string]string{}
							for _, label := range ts.Labels {
								labels[label.Name] = label.Value
							}
							labelsByVersion["v1"] = append(labelsByVersion["v1"], labels)
						}
						symbols := table.Symbols()
						for _, ts := range v2 {
							labels := map[string]string{}
							for i := 0; i < len(ts.LabelsRefs); i += 2 {
								labels[symbols[ts.LabelsRefs[i]]] = symbols[ts.LabelsRefs[i+1]]
							}
							labelsByVersion["v2"] = append(labelsByVersion["v2"], labels)
						}
						for version, series := range labelsByVersion {
							t.Run(version, func(t *testing.T) {
								wantTarget := tc.want != nil && (enabled || tc.name == "all_service_attributes")
								var target map[string]string
								for _, labels := range series {
									if labels["__name__"] == "target_info" {
										target = labels
										continue
									}
									// Service attributes must not be added to ordinary metrics.
									for key := range tc.attributes {
										if strings.HasPrefix(key, "service.") {
											require.NotContains(t, labels, key)
											require.NotContains(t, labels, strings.ReplaceAll(key, ".", "_"))
										}
									}
								}
								if !wantTarget {
									require.Nil(t, target)
									return
								}
								want := maps.Clone(tc.want)
								want["__name__"] = "target_info"
								if enabled {
									for key, value := range tc.attributes {
										if strings.HasPrefix(key, "service.") {
											if strategy != "NoTranslation" {
												key = strings.ReplaceAll(key, ".", "_")
											}
											want[key] = value.(string)
										}
									}
								}
								require.Equal(t, want, target)
							})
						}
						require.Equal(t, tc.attributes, rm.Resource().Attributes().AsRaw())
					})
				}
			}
		})
	}
}

func TestTargetInfoConflictResolution(t *testing.T) {
	appendRM := func(md pmetric.Metrics, job, instance, env, metricName string, ts pcommon.Timestamp) {
		rm := md.ResourceMetrics().AppendEmpty()
		attrs := rm.Resource().Attributes()
		attrs.PutStr("service.name", job)
		attrs.PutStr("service.instance.id", instance)
		if env != "" {
			attrs.PutStr("deployment.environment.name", env)
		}
		m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		m.SetName(metricName)
		dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
		dp.SetDoubleValue(1)
		dp.SetTimestamp(ts)
	}

	tsOld := pcommon.Timestamp(1_000_000_000)
	tsNew := pcommon.Timestamp(2_000_000_000)

	tests := []struct {
		name              string
		build             func() pmetric.Metrics
		wantEnv           string
		wantTimestampMs   int64
		wantTargetInfoCnt int
	}{
		{
			name: "second resource has newer timestamp",
			build: func() pmetric.Metrics {
				md := pmetric.NewMetrics()
				appendRM(md, "api", "replica-1", "staging", "metric_a", tsOld)
				appendRM(md, "api", "replica-1", "prod", "metric_b", tsNew)
				return md
			},
			wantEnv:           "prod",
			wantTimestampMs:   convertTimeStamp(tsNew),
			wantTargetInfoCnt: 1,
		},
		{
			name: "first resource has newer timestamp",
			build: func() pmetric.Metrics {
				md := pmetric.NewMetrics()
				appendRM(md, "api", "replica-1", "prod", "metric_a", tsNew)
				appendRM(md, "api", "replica-1", "staging", "metric_b", tsOld)
				return md
			},
			wantEnv:           "prod",
			wantTimestampMs:   convertTimeStamp(tsNew),
			wantTargetInfoCnt: 1,
		},
		{
			name: "equal timestamps keeps last-seen resource",
			build: func() pmetric.Metrics {
				md := pmetric.NewMetrics()
				appendRM(md, "api", "replica-1", "first", "metric_a", tsOld)
				appendRM(md, "api", "replica-1", "second", "metric_b", tsOld)
				return md
			},
			wantEnv:           "second",
			wantTimestampMs:   convertTimeStamp(tsOld),
			wantTargetInfoCnt: 1,
		},
		{
			name: "identical resource attributes exports single target_info sample with latest timestamp",
			build: func() pmetric.Metrics {
				md := pmetric.NewMetrics()
				appendRM(md, "api", "replica-1", "prod", "metric_a", tsNew)
				appendRM(md, "api", "replica-1", "prod", "metric_b", tsOld)
				return md
			},
			wantEnv:           "prod",
			wantTimestampMs:   convertTimeStamp(tsNew),
			wantTargetInfoCnt: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			md := tt.build()

			v1, err := FromMetrics(md, Settings{})
			require.NoError(t, err)

			var v1Targets []*prompb.TimeSeries
			for _, ts := range v1 {
				for _, l := range ts.Labels {
					if l.Name == model.MetricNameLabel && l.Value == "target_info" {
						v1Targets = append(v1Targets, ts)
					}
				}
			}
			require.Len(t, v1Targets, tt.wantTargetInfoCnt)
			require.Len(t, v1Targets[0].Samples, 1)
			require.Equal(t, tt.wantTimestampMs, v1Targets[0].Samples[0].Timestamp)
			v1Labels := map[string]string{}
			for _, l := range v1Targets[0].Labels {
				v1Labels[l.Name] = l.Value
			}
			require.Equal(t, map[string]string{
				"__name__":                    "target_info",
				"job":                         "api",
				"instance":                    "replica-1",
				"deployment_environment_name": tt.wantEnv,
				"service_instance_id":         "replica-1",
				"service_name":                "api",
			}, v1Labels)

			v2, table, err := FromMetricsV2(md, Settings{})
			require.NoError(t, err)
			symbols := table.Symbols()

			var v2Targets []*writev2.TimeSeries
			var v2Labels map[string]string
			for _, ts := range v2 {
				labels := map[string]string{}
				for i := 0; i < len(ts.LabelsRefs); i += 2 {
					labels[symbols[ts.LabelsRefs[i]]] = symbols[ts.LabelsRefs[i+1]]
				}
				if labels[model.MetricNameLabel] == "target_info" {
					v2Targets = append(v2Targets, ts)
					v2Labels = labels
				}
			}
			require.Len(t, v2Targets, tt.wantTargetInfoCnt)
			require.Len(t, v2Targets[0].Samples, 1)
			require.Equal(t, tt.wantTimestampMs, v2Targets[0].Samples[0].Timestamp)
			require.Equal(t, map[string]string{
				"__name__":                    "target_info",
				"job":                         "api",
				"instance":                    "replica-1",
				"deployment_environment_name": tt.wantEnv,
				"service_instance_id":         "replica-1",
				"service_name":                "api",
			}, v2Labels)
		})
	}

	collectTargets := func(t *testing.T, md pmetric.Metrics, settings Settings, expectErr bool) ([]map[string]string, []map[string]string) {
		t.Helper()
		v1, err := FromMetrics(md, settings)
		if expectErr {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		var v1Out []map[string]string
		for _, ts := range v1 {
			labels := map[string]string{}
			for _, l := range ts.Labels {
				labels[l.Name] = l.Value
			}
			if labels[model.MetricNameLabel] == "target_info" {
				v1Out = append(v1Out, labels)
			}
		}

		v2, table, err := FromMetricsV2(md, settings)
		if expectErr {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		symbols := table.Symbols()
		var v2Out []map[string]string
		for _, ts := range v2 {
			labels := map[string]string{}
			for i := 0; i < len(ts.LabelsRefs); i += 2 {
				labels[symbols[ts.LabelsRefs[i]]] = symbols[ts.LabelsRefs[i+1]]
			}
			if labels[model.MetricNameLabel] == "target_info" {
				v2Out = append(v2Out, labels)
			}
		}
		return v1Out, v2Out
	}

	t.Run("service.namespace composes job and deduplicates matching job/instance", func(t *testing.T) {
		md := pmetric.NewMetrics()
		appendRM(md, "api", "replica-1", "old", "metric_a", tsOld)
		md.ResourceMetrics().At(0).Resource().Attributes().PutStr("service.namespace", "shop")
		appendRM(md, "api", "replica-1", "new", "metric_b", tsNew)
		md.ResourceMetrics().At(1).Resource().Attributes().PutStr("service.namespace", "shop")

		want := []map[string]string{{
			"__name__":                    "target_info",
			"job":                         "shop/api",
			"instance":                    "replica-1",
			"deployment_environment_name": "new",
			"service_instance_id":         "replica-1",
			"service_name":                "api",
			"service_namespace":           "shop",
		}}
		v1, v2 := collectTargets(t, md, Settings{}, false)
		require.Equal(t, want, v1)
		require.Equal(t, want, v2)
	})

	t.Run("raw job/instance resource attributes and ExternalLabels fallbacks", func(t *testing.T) {
		md := pmetric.NewMetrics()
		for _, tc := range []struct {
			env    string
			metric string
			ts     pcommon.Timestamp
		}{
			{env: "old", metric: "metric_a", ts: tsOld},
			{env: "new", metric: "metric_b", ts: tsNew},
		} {
			rm := md.ResourceMetrics().AppendEmpty()
			rm.Resource().Attributes().PutStr("job", "raw-job")
			rm.Resource().Attributes().PutStr("deployment.environment.name", tc.env)
			m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
			m.SetName(tc.metric)
			dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
			dp.SetDoubleValue(1)
			dp.SetTimestamp(tc.ts)
		}

		settings := Settings{ExternalLabels: map[string]string{"instance": "ext-inst"}}
		want := []map[string]string{{
			"__name__":                    "target_info",
			"job":                         "raw-job",
			"instance":                    "ext-inst",
			"deployment_environment_name": "new",
		}}
		v1, v2 := collectTargets(t, md, settings, false)
		require.Equal(t, want, v1)
		require.Equal(t, want, v2)
	})

	t.Run("partial identifier (job-only) deduplicates and distinct targets are preserved", func(t *testing.T) {
		md := pmetric.NewMetrics()
		rm1 := md.ResourceMetrics().AppendEmpty()
		rm1.Resource().Attributes().PutStr("service.name", "api")
		rm1.Resource().Attributes().PutStr("deployment.environment.name", "old")
		m1 := rm1.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		m1.SetName("metric_a")
		dp1 := m1.SetEmptyGauge().DataPoints().AppendEmpty()
		dp1.SetDoubleValue(1)
		dp1.SetTimestamp(tsOld)

		rm2 := md.ResourceMetrics().AppendEmpty()
		rm2.Resource().Attributes().PutStr("service.name", "api")
		rm2.Resource().Attributes().PutStr("deployment.environment.name", "new")
		m2 := rm2.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		m2.SetName("metric_b")
		dp2 := m2.SetEmptyGauge().DataPoints().AppendEmpty()
		dp2.SetDoubleValue(1)
		dp2.SetTimestamp(tsNew)

		appendRM(md, "worker", "replica-2", "prod", "metric_c", tsOld)

		want := []map[string]string{
			{
				"__name__":                    "target_info",
				"job":                         "api",
				"deployment_environment_name": "new",
				"service_name":                "api",
			},
			{
				"__name__":                    "target_info",
				"job":                         "worker",
				"instance":                    "replica-2",
				"deployment_environment_name": "prod",
				"service_instance_id":         "replica-2",
				"service_name":                "worker",
			},
		}
		v1, v2 := collectTargets(t, md, Settings{}, false)
		require.ElementsMatch(t, want, v1)
		require.ElementsMatch(t, want, v2)
	})

	t.Run("rejected metric with higher timestamp does not hijack target_info", func(t *testing.T) {
		md := pmetric.NewMetrics()
		appendRM(md, "api", "replica-1", "valid-env", "metric_a", tsOld)

		// Second resource has only a Delta Sum (invalid temporality for PRW) with newer timestamp.
		badRM := md.ResourceMetrics().AppendEmpty()
		badRM.Resource().Attributes().PutStr("service.name", "api")
		badRM.Resource().Attributes().PutStr("service.instance.id", "replica-1")
		badRM.Resource().Attributes().PutStr("deployment.environment.name", "rejected-env")
		bm := badRM.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		bm.SetName("delta_sum")
		sum := bm.SetEmptySum()
		sum.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		sum.SetIsMonotonic(true)
		dp := sum.DataPoints().AppendEmpty()
		dp.SetDoubleValue(1)
		dp.SetTimestamp(tsNew)

		want := []map[string]string{{
			"__name__":                    "target_info",
			"job":                         "api",
			"instance":                    "replica-1",
			"deployment_environment_name": "valid-env",
			"service_instance_id":         "replica-1",
			"service_name":                "api",
		}}
		v1, v2 := collectTargets(t, md, Settings{}, true)
		require.Equal(t, want, v1)
		require.Equal(t, want, v2)
	})
}

func TestMostRecentTimestampInMetric(t *testing.T) {
	laterTimestamp := pcommon.NewTimestampFromTime(testdata.TestMetricTime.Add(1 * time.Minute))
	metricMultipleTimestamps := testdata.GenerateMetricsOneMetric().ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	// the first datapoint timestamp is at testdata.TestMetricTime
	metricMultipleTimestamps.Sum().DataPoints().At(1).SetTimestamp(laterTimestamp)
	for _, tc := range []struct {
		desc     string
		input    pmetric.Metric
		expected pcommon.Timestamp
	}{
		{
			desc:     "empty",
			input:    pmetric.NewMetric(),
			expected: pcommon.Timestamp(0),
		},
		{
			desc:     "multiple timestamps",
			input:    metricMultipleTimestamps,
			expected: laterTimestamp,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			got := mostRecentTimestampInMetric(tc.input)
			assert.Exactly(t, tc.expected, got)
		})
	}
}

func TestPrometheusConverter_AddSummaryDataPoints(t *testing.T) {
	ts := pcommon.Timestamp(time.Now().UnixNano())
	tests := []struct {
		name   string
		metric func() pmetric.Metric
		want   func() map[uint64]*prompb.TimeSeries
	}{
		{
			name: "summary with start time",
			metric: func() pmetric.Metric {
				metric := pmetric.NewMetric()
				metric.SetName("test_summary")
				metric.SetEmptySummary()

				dp := metric.Summary().DataPoints().AppendEmpty()
				dp.SetTimestamp(ts)
				dp.SetStartTimestamp(ts)

				return metric
			},
			want: func() map[uint64]*prompb.TimeSeries {
				labels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary" + countStr},
				}
				sumLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary" + sumStr},
				}
				return map[uint64]*prompb.TimeSeries{
					timeSeriesSignature(labels): {
						Labels: labels,
						Samples: []prompb.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
					},
					timeSeriesSignature(sumLabels): {
						Labels: sumLabels,
						Samples: []prompb.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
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
			want: func() map[uint64]*prompb.TimeSeries {
				labels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary" + countStr},
				}
				sumLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_summary" + sumStr},
				}
				return map[uint64]*prompb.TimeSeries{
					timeSeriesSignature(labels): {
						Labels: labels,
						Samples: []prompb.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
					},
					timeSeriesSignature(sumLabels): {
						Labels: sumLabels,
						Samples: []prompb.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
					},
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metric := tt.metric()
			converter := newPrometheusConverter(Settings{})

			err := converter.addSummaryDataPoints(
				metric.Summary().DataPoints(),
				pcommon.NewResource(),
				pcommon.NewInstrumentationScope(),
				"",
				Settings{},
				metric.Name(),
			)
			require.NoError(t, err)

			assert.Equal(t, tt.want(), converter.unique)
			assert.Empty(t, converter.conflicts)
		})
	}
}

func TestPrometheusConverter_AddHistogramDataPoints(t *testing.T) {
	ts := pcommon.Timestamp(time.Now().UnixNano())
	tests := []struct {
		name     string
		metric   func() pmetric.Metric
		settings Settings
		want     func() map[uint64]*prompb.TimeSeries
		wantErr  bool
		check    func(t *testing.T, converter *prometheusConverter)
	}{
		{
			name: "histogram with start time",
			metric: func() pmetric.Metric {
				metric := pmetric.NewMetric()
				metric.SetName("test_hist")
				metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				pt := metric.Histogram().DataPoints().AppendEmpty()
				pt.SetTimestamp(ts)
				pt.SetStartTimestamp(ts)

				return metric
			},
			want: func() map[uint64]*prompb.TimeSeries {
				labels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_hist" + countStr},
				}
				infLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_hist_bucket"},
					{Name: model.BucketLabel, Value: "+Inf"},
				}
				return map[uint64]*prompb.TimeSeries{
					timeSeriesSignature(infLabels): {
						Labels: infLabels,
						Samples: []prompb.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
					},
					timeSeriesSignature(labels): {
						Labels: labels,
						Samples: []prompb.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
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
			want: func() map[uint64]*prompb.TimeSeries {
				labels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_hist" + countStr},
				}
				infLabels := []prompb.Label{
					{Name: model.MetricNameLabel, Value: "test_hist_bucket"},
					{Name: model.BucketLabel, Value: "+Inf"},
				}
				return map[uint64]*prompb.TimeSeries{
					timeSeriesSignature(infLabels): {
						Labels: infLabels,
						Samples: []prompb.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
					},
					timeSeriesSignature(labels): {
						Labels: labels,
						Samples: []prompb.Sample{
							{Value: 0, Timestamp: convertTimeStamp(ts)},
						},
					},
				}
			},
		},
		{
			name:     "NHCB only",
			metric:   newTestExplicitHistogram,
			settings: Settings{ConvertExplicitHistogramsToNHCB: true},
			check: func(t *testing.T, converter *prometheusConverter) {
				require.Len(t, converter.unique, 1, "NHCB-only emits a single native series")
				for _, series := range converter.unique {
					require.Len(t, series.Histograms, 1)
					assert.Empty(t, series.Samples, "no classic samples in NHCB-only mode")
					assert.Equal(t, histogram.CustomBucketsSchema, series.Histograms[0].Schema)
				}
				require.NotNil(t, findSeriesTS(converter, "test_hist"), "native series uses the base metric name")
			},
		},
		{
			name:     "NHCB with classic kept",
			metric:   newTestExplicitHistogram,
			settings: Settings{ConvertExplicitHistogramsToNHCB: true, KeepClassicHistograms: true},
			check: func(t *testing.T, converter *prometheusConverter) {
				var nativeSeries, classicSamples int
				for _, series := range converter.unique {
					nativeSeries += len(series.Histograms)
					classicSamples += len(series.Samples)
				}
				assert.Equal(t, 1, nativeSeries, "one NHCB datapoint emitted alongside classic")
				assert.Positive(t, classicSamples, "classic _bucket/_sum/_count still emitted")
				require.NotNil(t, findSeriesTS(converter, "test_hist"), "native series present under base name")
				require.NotNil(t, findSeriesTS(converter, "test_hist_bucket"), "classic _bucket series present")
				require.NotNil(t, findSeriesTS(converter, "test_hist_count"), "classic _count series present")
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
			check: func(t *testing.T, converter *prometheusConverter) {
				nativeTS := findSeriesTS(converter, "test_hist")
				require.NotNil(t, nativeTS)
				require.Len(t, nativeTS.Exemplars, 1, "exemplar carried onto the NHCB series")
				assert.Equal(t, 7.0, nativeTS.Exemplars[0].Value)
			},
		},
		{
			name:     "classic mode does not emit the bare metric name",
			metric:   newTestExplicitHistogram,
			settings: Settings{},
			check: func(t *testing.T, converter *prometheusConverter) {
				for _, series := range converter.unique {
					assert.Empty(t, series.Histograms, "no native histograms when conversion is off")
				}
				assert.Nil(t, findSeriesTS(converter, "test_hist"),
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
			check: func(t *testing.T, converter *prometheusConverter) {
				assert.Empty(t, converter.unique, "no series emitted for a data point without sum")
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
			check: func(t *testing.T, converter *prometheusConverter) {
				if ts := findSeriesTS(converter, "test_hist"); ts != nil {
					assert.Empty(t, ts.Histograms, "no native histogram appended on conversion error")
				}
				require.NotNil(t, findSeriesTS(converter, "test_hist_count"), "classic series still emitted on NHCB error")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metric := tt.metric()
			converter := newPrometheusConverter(tt.settings)

			err := converter.addHistogramDataPoints(
				metric.Histogram().DataPoints(),
				pcommon.NewResource(),
				pcommon.NewInstrumentationScope(),
				"",
				tt.settings,
				metric.Name(),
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

// findSeriesTS returns the unique RW1 time series whose __name__ label equals name, or nil.
func findSeriesTS(c *prometheusConverter, name string) *prompb.TimeSeries {
	for _, ts := range c.unique {
		for _, l := range ts.Labels {
			if l.Name == model.MetricNameLabel && l.Value == name {
				return ts
			}
		}
	}
	return nil
}

func TestPrometheusConverter_AddHistogramDataPointsFloatLeLabels(t *testing.T) {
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

			converter := newPrometheusConverter(Settings{})
			err := converter.addHistogramDataPoints(
				metric.Histogram().DataPoints(),
				pcommon.NewResource(),
				pcommon.NewInstrumentationScope(),
				"",
				Settings{},
				metric.Name(),
			)
			require.NoError(t, err)

			var leValues []string
			for _, series := range converter.unique {
				for _, label := range series.Labels {
					if label.Name == model.BucketLabel {
						leValues = append(leValues, label.Value)
					}
				}
			}
			assert.ElementsMatch(t, tt.want, leValues)
			assert.Empty(t, converter.conflicts)
		})
	}
}

func TestPrometheusConverter_AddSummaryDataPointsFloatQuantileLabels(t *testing.T) {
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

			converter := newPrometheusConverter(Settings{})
			err := converter.addSummaryDataPoints(
				metric.Summary().DataPoints(),
				pcommon.NewResource(),
				pcommon.NewInstrumentationScope(),
				"",
				Settings{},
				metric.Name(),
			)
			require.NoError(t, err)

			var quantiles []string
			for _, series := range converter.unique {
				for _, label := range series.Labels {
					if label.Name == model.QuantileLabel {
						quantiles = append(quantiles, label.Value)
					}
				}
			}
			assert.ElementsMatch(t, tt.want, quantiles)
			assert.Empty(t, converter.conflicts)
		})
	}
}

func TestPrometheusConverter_getOrCreateTimeSeries(t *testing.T) {
	converter := newPrometheusConverter(Settings{})
	lbls := []prompb.Label{
		{
			Name:  "key1",
			Value: "value1",
		},
		{
			Name:  "key2",
			Value: "value2",
		},
	}
	ts, created := converter.getOrCreateTimeSeries(lbls)
	require.NotNil(t, ts)
	require.True(t, created)

	// Now, get (not create) the unique time series
	gotTS, created := converter.getOrCreateTimeSeries(ts.Labels)
	require.Same(t, ts, gotTS)
	require.False(t, created)

	var keys []uint64
	for k := range converter.unique {
		keys = append(keys, k)
	}
	require.Len(t, keys, 1)
	h := keys[0]

	// Make sure that state is correctly set
	require.Equal(t, map[uint64]*prompb.TimeSeries{
		h: ts,
	}, converter.unique)
	require.Empty(t, converter.conflicts)

	// Fake a hash collision, by making this not equal to the next series with the same hash
	ts.Labels = append(ts.Labels, prompb.Label{Name: "key3", Value: "value3"})

	// Make the first hash collision
	cTS1, created := converter.getOrCreateTimeSeries(lbls)
	require.NotNil(t, cTS1)
	require.True(t, created)
	require.Equal(t, map[uint64][]*prompb.TimeSeries{
		h: {cTS1},
	}, converter.conflicts)

	// Fake a hash collision, by making this not equal to the next series with the same hash
	cTS1.Labels = append(cTS1.Labels, prompb.Label{Name: "key3", Value: "value3"})

	// Make the second hash collision
	cTS2, created := converter.getOrCreateTimeSeries(lbls)
	require.NotNil(t, cTS2)
	require.True(t, created)
	require.Equal(t, map[uint64][]*prompb.TimeSeries{
		h: {cTS1, cTS2},
	}, converter.conflicts)

	// Now, get (not create) the second colliding time series
	gotCTS2, created := converter.getOrCreateTimeSeries(lbls)
	require.Same(t, cTS2, gotCTS2)
	require.False(t, created)
	require.Equal(t, map[uint64][]*prompb.TimeSeries{
		h: {cTS1, cTS2},
	}, converter.conflicts)

	require.Equal(t, map[uint64]*prompb.TimeSeries{
		h: ts,
	}, converter.unique)
}

func TestCreateLabels(t *testing.T) {
	testCases := []struct {
		name       string
		metricName string
		baseLabels []prompb.Label
		extras     []string
		expected   []prompb.Label
	}{
		{
			name:       "no base labels, no extras",
			metricName: "test",
			baseLabels: nil,
			expected: []prompb.Label{
				{Name: model.MetricNameLabel, Value: "test"},
			},
		},
		{
			name:       "base labels, no extras",
			metricName: "test",
			baseLabels: []prompb.Label{
				{Name: "base1", Value: "value1"},
				{Name: "base2", Value: "value2"},
			},
			expected: []prompb.Label{
				{Name: "base1", Value: "value1"},
				{Name: "base2", Value: "value2"},
				{Name: model.MetricNameLabel, Value: "test"},
			},
		},
		{
			name:       "base labels, 1 extra",
			metricName: "test",
			baseLabels: []prompb.Label{
				{Name: "base1", Value: "value1"},
				{Name: "base2", Value: "value2"},
			},
			extras: []string{"extra1", "extraValue1"},
			expected: []prompb.Label{
				{Name: "base1", Value: "value1"},
				{Name: "base2", Value: "value2"},
				{Name: "extra1", Value: "extraValue1"},
				{Name: model.MetricNameLabel, Value: "test"},
			},
		},
		{
			name:       "base labels, 2 extras",
			metricName: "test",
			baseLabels: []prompb.Label{
				{Name: "base1", Value: "value1"},
				{Name: "base2", Value: "value2"},
			},
			extras: []string{"extra1", "extraValue1", "extra2", "extraValue2"},
			expected: []prompb.Label{
				{Name: "base1", Value: "value1"},
				{Name: "base2", Value: "value2"},
				{Name: "extra1", Value: "extraValue1"},
				{Name: "extra2", Value: "extraValue2"},
				{Name: model.MetricNameLabel, Value: "test"},
			},
		},
		{
			name:       "base labels, unpaired extra",
			metricName: "test",
			baseLabels: []prompb.Label{
				{Name: "base1", Value: "value1"},
				{Name: "base2", Value: "value2"},
			},
			extras: []string{"extra1", "extraValue1", "extra2"},
			expected: []prompb.Label{
				{Name: "base1", Value: "value1"},
				{Name: "base2", Value: "value2"},
				{Name: "extra1", Value: "extraValue1"},
				{Name: model.MetricNameLabel, Value: "test"},
			},
		},
		{
			name:       "no base labels, 1 extra",
			metricName: "test",
			baseLabels: nil,
			extras:     []string{"extra1", "extraValue1"},
			expected: []prompb.Label{
				{Name: "extra1", Value: "extraValue1"},
				{Name: model.MetricNameLabel, Value: "test"},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			lbls := createLabels(tc.metricName, tc.baseLabels, tc.extras...)
			assert.Equal(t, tc.expected, lbls)
		})
	}
}

func TestScopeAttributesExported(t *testing.T) {
	// Create a metric with scope attributes
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	// Set resource attributes just to be sure
	rm.Resource().Attributes().PutStr("service.name", "test-service")

	sm := rm.ScopeMetrics().AppendEmpty()
	sm.SetSchemaUrl("https://opentelemetry.io/schemas/1.7.0")
	scope := sm.Scope()
	scope.SetName("test-scope")
	scope.SetVersion("1.0.0")
	scope.Attributes().PutStr("scope.attr", "scope-value")

	m := sm.Metrics().AppendEmpty()
	m.SetName("test_metric")
	m.SetEmptyGauge()
	dp := m.Gauge().DataPoints().AppendEmpty()
	dp.SetTimestamp(pcommon.Timestamp(time.Now().UnixNano()))
	dp.SetIntValue(1)

	// Convert to Prometheus Remote Write format
	tsMap, err := FromMetrics(md, Settings{})
	require.NoError(t, err)
	require.NotEmpty(t, tsMap)

	// Verify labels: expect test_metric and target_info
	require.Len(t, tsMap, 2)

	labels := findTimeSeriesLabelsByName(t, tsMap, "test_metric")

	// Check for scope attributes
	assert.Equal(t, "test-scope", labels["otel_scope_name"], "otel_scope_name should be present")
	assert.Equal(t, "1.0.0", labels["otel_scope_version"], "otel_scope_version should be present")
	assert.Equal(t, "https://opentelemetry.io/schemas/1.7.0", labels["otel_scope_schema_url"], "otel_scope_schema_url should be present")
	assert.Equal(t, "scope-value", labels["otel_scope_scope_attr"], "scope attribute should be present with prefix")
}

func TestDisableScopeInfo(t *testing.T) {
	// Create a metric with scope attributes
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	// Set resource attributes just to be sure
	rm.Resource().Attributes().PutStr("service.name", "test-service")

	sm := rm.ScopeMetrics().AppendEmpty()
	sm.SetSchemaUrl("https://opentelemetry.io/schemas/1.7.0")
	scope := sm.Scope()
	scope.SetName("test-scope")
	scope.SetVersion("1.0.0")
	scope.Attributes().PutStr("scope.attr", "scope-value")

	m := sm.Metrics().AppendEmpty()
	m.SetName("test_metric")
	m.SetEmptyGauge()
	dp := m.Gauge().DataPoints().AppendEmpty()
	dp.SetTimestamp(pcommon.Timestamp(time.Now().UnixNano()))
	dp.SetIntValue(1)

	// Convert to Prometheus Remote Write format with DisableScopeInfo = true
	tsMap, err := FromMetrics(md, Settings{DisableScopeInfo: true})
	require.NoError(t, err)
	require.NotEmpty(t, tsMap)

	// Verify labels: expect test_metric and target_info
	require.Len(t, tsMap, 2)

	labels := findTimeSeriesLabelsByName(t, tsMap, "test_metric")

	// Check that scope attributes are NOT present
	assert.NotContains(t, labels, "otel_scope_name")
	assert.NotContains(t, labels, "otel_scope_version")
	assert.NotContains(t, labels, "otel_scope_schema_url")
	assert.NotContains(t, labels, "otel_scope_scope_attr")
}

func TestConflictingScopeAttributesDropped(t *testing.T) {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "test-service")

	sm := rm.ScopeMetrics().AppendEmpty()
	scope := sm.Scope()
	scope.SetName("test-scope")
	scope.SetVersion("1.0.0")
	scope.Attributes().PutStr("name", "dropped-name")
	scope.Attributes().PutStr("version", "dropped-version")
	scope.Attributes().PutStr("schema_url", "dropped-schema-url")
	scope.Attributes().PutStr("schema.url", "dropped-sanitized-schema-url")
	scope.Attributes().PutStr("a_b", "val2")
	scope.Attributes().PutStr("a.b", "val1")
	scope.Attributes().PutStr("empty_attr", "")
	scope.Attributes().PutStr("valid_attr", "valid-value")

	m := sm.Metrics().AppendEmpty()
	m.SetName("test_metric")
	m.SetEmptyGauge()
	dp := m.Gauge().DataPoints().AppendEmpty()
	dp.SetTimestamp(pcommon.Timestamp(time.Now().UnixNano()))
	dp.SetIntValue(1)

	tsMap, err := FromMetrics(md, Settings{})
	require.NoError(t, err)
	require.NotEmpty(t, tsMap)
	require.Len(t, tsMap, 2)

	labels := findTimeSeriesLabelsByName(t, tsMap, "test_metric")

	assert.Equal(t, "test-scope", labels["otel_scope_name"], "otel_scope_name should come from scope.Name(), not attribute")
	assert.Equal(t, "1.0.0", labels["otel_scope_version"], "otel_scope_version should come from scope.Version(), not attribute")
	assert.NotContains(t, labels, "otel_scope_schema_url", "schema_url and schema.url should not be exported as scope attribute when SchemaUrl() is empty")
	assert.Equal(t, "val1;val2", labels["otel_scope_a_b"], "colliding scope attributes should be concatenated in lexicographical order of original keys")
	assert.NotContains(t, labels, "otel_scope_empty_attr", "empty scope attribute value should be omitted")
	assert.Equal(t, "valid-value", labels["otel_scope_valid_attr"], "valid scope attribute should be present")
}

func findTimeSeriesLabelsByName(t *testing.T, tsMap map[string]*prompb.TimeSeries, metricName string) map[string]string {
	t.Helper()
	for _, ts := range tsMap {
		labels := make(map[string]string, len(ts.Labels))
		for _, l := range ts.Labels {
			labels[l.Name] = l.Value
		}
		if labels[model.MetricNameLabel] == metricName {
			return labels
		}
	}
	require.Failf(t, "metric not found", "expected time series with __name__=%q", metricName)
	return nil
}
