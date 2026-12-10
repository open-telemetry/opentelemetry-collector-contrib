// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusexporter

import (
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/prometheus/otlptranslator"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	prometheustranslator "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus"
)

type mockAccumulator struct {
	metrics            []pmetric.Metric
	resourceAttributes pcommon.Map // Same attributes for all metrics.
	scopeNames         []string
	scopeVersions      []string
	scopeSchemaURLs    []string
	scopeAttributes    []pcommon.Map
}

func (*mockAccumulator) Accumulate(pmetric.ResourceMetrics) (n int) {
	return 0
}

func (*mockAccumulator) cleanupExpired() {}

func (a *mockAccumulator) Collect() ([]pmetric.Metric, []pcommon.Map, []string, []string, []string, []pcommon.Map, []pcommon.Map) {
	rAttrs := make([]pcommon.Map, len(a.metrics))
	scopeNames := make([]string, len(a.metrics))
	scopeVersions := make([]string, len(a.metrics))
	scopeSchemaURLs := make([]string, len(a.metrics))
	scopeAttributes := make([]pcommon.Map, len(a.metrics))
	for i := range rAttrs {
		rAttrs[i] = a.resourceAttributes
		scopeNames[i] = a.scopeNames[i]
		scopeVersions[i] = a.scopeVersions[i]
		scopeSchemaURLs[i] = a.scopeSchemaURLs[i]
		scopeAttributes[i] = a.scopeAttributes[i]
	}
	var targetInfos []pcommon.Map
	if len(a.metrics) > 0 {
		targetInfos = []pcommon.Map{a.resourceAttributes}
	}

	return a.metrics, rAttrs, scopeNames, scopeVersions, scopeSchemaURLs, scopeAttributes, targetInfos
}

func TestConvertInvalidDataType(t *testing.T) {
	metric := pmetric.NewMetric()
	c := newCollector(&Config{}, zap.NewNop())
	c.accumulator = &mockAccumulator{
		[]pmetric.Metric{metric},
		pcommon.NewMap(),
		[]string{"test"},
		[]string{"1.0.0"},
		[]string{"http://test.com"},
		[]pcommon.Map{pcommon.NewMap()},
	}

	_, err := c.convertMetric(metric, pcommon.NewMap(), "test", "1.0.0", "http://test.com", pcommon.NewMap())
	require.Equal(t, errUnknownMetricType, err)

	ch := make(chan prometheus.Metric, 1)
	go func() {
		c.Collect(ch)
		close(ch)
	}()

	j := 0
	for range ch {
		require.Fail(t, "Expected no reported metrics")
		j++
	}
}

func TestConvertMetric(t *testing.T) {
	tests := []struct {
		description string
		mName       string
		mType       pmetric.MetricType
		mapVals     map[string]metricFamily
		err         bool
	}{
		{
			description: "invalid histogram metric",
			mType:       pmetric.MetricTypeHistogram,
			err:         true,
		},
		{
			description: "invalid sum metric",
			mType:       pmetric.MetricTypeSum,
			err:         true,
		},
		{
			description: "invalid gauge metric",
			mType:       pmetric.MetricTypeGauge,
			err:         true,
		},
		{
			description: "metric type conflict",
			mName:       "testgauge",
			mType:       pmetric.MetricTypeGauge,
			mapVals: map[string]metricFamily{
				"testgauge": {
					mf: &io_prometheus_client.MetricFamily{
						Name: new("testgauge"),
						Type: io_prometheus_client.MetricType_COUNTER.Enum(),
					},
				},
			},
			err: true,
		},
		{
			description: "metric description conflict",
			mName:       "testgauge",
			mType:       pmetric.MetricTypeGauge,
			mapVals: map[string]metricFamily{
				"testgauge": {
					mf: &io_prometheus_client.MetricFamily{
						Name: new("testgauge"),
						Type: io_prometheus_client.MetricType_GAUGE.Enum(),
						Help: new("test help value"),
					},
				},
			},
			err: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			metric := pmetric.NewMetric()
			metric.SetName(tt.mName)
			switch tt.mType {
			case pmetric.MetricTypeGauge:
				metric.SetEmptyGauge().DataPoints().AppendEmpty()
			case pmetric.MetricTypeSum:
				metric.SetEmptySum().DataPoints().AppendEmpty()
			case pmetric.MetricTypeHistogram:
				metric.SetEmptyHistogram().DataPoints().AppendEmpty()
			}
			c := newCollector(&Config{}, zap.NewNop())
			for k, v := range tt.mapVals {
				c.metricFamilies.Store(k, v)
			}

			_, err := c.convertMetric(metric, pcommon.NewMap(), "test", "1.0.0", "http://test.com", pcommon.NewMap())
			if tt.err {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func setUpTestExemplar(exemplar pmetric.Exemplar) {
	var tBytes [16]byte
	testTraceID, _ := hex.DecodeString("641d68e314a58152cc2581e7663435d1")
	copy(tBytes[:], testTraceID)
	traceID := pcommon.TraceID(tBytes)
	exemplar.SetTraceID(traceID)

	var sBytes [8]byte
	testSpanID, _ := hex.DecodeString("7436d6ac76178623")
	copy(sBytes[:], testSpanID)
	spanID := pcommon.SpanID(sBytes)
	exemplar.SetSpanID(spanID)

	exemplarTs, _ := time.Parse("unix", "Mon Jan _2 15:04:05 MST 2006")
	exemplar.SetTimestamp(pcommon.NewTimestampFromTime(exemplarTs))
}

func setTestExemplarWithDoubleValue(exemplar pmetric.Exemplar, value float64) {
	setUpTestExemplar(exemplar)
	exemplar.SetDoubleValue(value)
}

func setTextExemplarWithIntValue(exemplar pmetric.Exemplar, value int64) {
	setUpTestExemplar(exemplar)
	exemplar.SetIntValue(value)
}

func exemplarsEqual(t *testing.T, otelExemplar pmetric.Exemplar, promExemplar *io_prometheus_client.Exemplar) {
	var givenValue float64
	switch otelExemplar.ValueType() {
	case pmetric.ExemplarValueTypeDouble:
		givenValue = otelExemplar.DoubleValue()
	case pmetric.ExemplarValueTypeInt:
		givenValue = float64(otelExemplar.IntValue())
	default:
		t.Error("Unexpected value type for OTel exemplar", otelExemplar.ValueType())
	}

	require.Equal(t, givenValue, promExemplar.GetValue())
	require.Len(t, promExemplar.GetLabel(), 2)
	ml := make(map[string]string)
	for _, l := range promExemplar.GetLabel() {
		ml[l.GetName()] = l.GetValue()
	}
	traceID := otelExemplar.TraceID()
	spanID := otelExemplar.SpanID()
	require.Equal(t, hex.EncodeToString(traceID[:]), ml["trace_id"])
	require.Equal(t, hex.EncodeToString(spanID[:]), ml["span_id"])
}

func TestConvertDoubleHistogramExemplar(t *testing.T) {
	// initialize empty histogram
	metric := pmetric.NewMetric()
	metric.SetName("test_metric")
	metric.SetDescription("this is test metric")
	metric.SetUnit("T")

	// initialize empty datapoint
	histogramDataPoint := metric.SetEmptyHistogram().DataPoints().AppendEmpty()

	histogramDataPoint.ExplicitBounds().FromRaw([]float64{5, 25, 90})
	histogramDataPoint.BucketCounts().FromRaw([]uint64{2, 35, 70})

	// add test exemplar values to the metric
	promExporterExemplars := histogramDataPoint.Exemplars().AppendEmpty()
	setTestExemplarWithDoubleValue(promExporterExemplars, 3.0)

	pMap := pcommon.NewMap()

	c := newCollector(&Config{}, zap.NewNop())
	c.accumulator = &mockAccumulator{
		metrics:            []pmetric.Metric{metric},
		resourceAttributes: pMap,
	}

	pbMetric, _ := c.convertDoubleHistogram(metric, pMap, "test", "1.0.0", "http://test.com", pcommon.NewMap())
	m := io_prometheus_client.Metric{}
	err := pbMetric.Write(&m)
	if err != nil {
		return
	}

	buckets := m.GetHistogram().GetBucket()

	require.Len(t, buckets, 3)

	require.Equal(t, 3.0, buckets[0].GetExemplar().GetValue())
	exemplarsEqual(t, promExporterExemplars, buckets[0].GetExemplar())
}

func TestConvertDoubleHistogramEmptyBucketCounts(t *testing.T) {
	metric := pmetric.NewMetric()
	metric.SetName("test_metric")
	metric.SetDescription("this is test metric")
	metric.SetUnit("T")

	histogramDataPoint := metric.SetEmptyHistogram().DataPoints().AppendEmpty()
	histogramDataPoint.ExplicitBounds().FromRaw([]float64{5, 25, 90})

	pMap := pcommon.NewMap()

	c := newCollector(&Config{}, zap.NewNop())
	c.accumulator = &mockAccumulator{
		metrics:            []pmetric.Metric{metric},
		resourceAttributes: pMap,
	}

	// Should not panic
	_, err := c.convertDoubleHistogram(metric, pMap, "test", "1.0.0", "http://test.com", pcommon.NewMap())
	require.NoError(t, err)
}

func TestConvertMonotonicSumExemplar(t *testing.T) {
	// initialize empty metric
	metric := pmetric.NewMetric()
	metric.SetName("test_monotonic_sum")
	metric.SetDescription("this is test monotonic sum metric")
	metric.SetUnit("T")

	sum := metric.SetEmptySum()
	sum.SetIsMonotonic(true)

	dataPoint := sum.DataPoints().AppendEmpty()
	dataPoint.SetIntValue(1)

	exemplar := dataPoint.Exemplars().AppendEmpty()
	setTextExemplarWithIntValue(exemplar, 1)

	pMap := pcommon.NewMap()

	c := newCollector(&Config{}, zap.NewNop())
	c.accumulator = &mockAccumulator{
		metrics:            []pmetric.Metric{metric},
		resourceAttributes: pMap,
	}

	promMetric, _ := c.convertSum(metric, pMap, "test", "1.0.0", "http://test.com", pcommon.NewMap())
	outMetric := io_prometheus_client.Metric{}
	err := promMetric.Write(&outMetric)
	if err != nil {
		t.Error("Unable to write metric to prometheus output form:", err)
	}

	promCounter := outMetric.GetCounter()
	require.Equal(t, 1.0, promCounter.GetValue())
	exemplarsEqual(t, exemplar, promCounter.GetExemplar())
}

func TestConvertExponentialHistogramExemplar(t *testing.T) {
	metric := pmetric.NewMetric()
	metric.SetName("test_metric")
	metric.SetDescription("this is test metric")
	metric.SetUnit("T")

	expHist := metric.SetEmptyExponentialHistogram()
	expHist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

	expDP := expHist.DataPoints().AppendEmpty()
	expDP.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
	expDP.SetCount(7)
	expDP.SetSum(1)
	expDP.SetScale(0)
	expDP.SetZeroThreshold(1)
	expDP.SetZeroCount(1)
	expDP.Positive().SetOffset(-1)
	expDP.Positive().BucketCounts().FromRaw([]uint64{2, 4})
	expDP.Attributes().PutStr("foo", "bar")

	ex := expDP.Exemplars().AppendEmpty()
	setTestExemplarWithDoubleValue(ex, 3.0)

	pMap := pcommon.NewMap()
	c := newCollector(&Config{}, zap.NewNop())
	c.accumulator = &mockAccumulator{
		metrics:            []pmetric.Metric{metric},
		resourceAttributes: pMap,
	}

	pbMetric, err := c.convertExponentialHistogram(metric, pMap, "test", "1.0.0", "http://test.com", pcommon.NewMap())
	require.NoError(t, err)

	m := io_prometheus_client.Metric{}
	require.NoError(t, pbMetric.Write(&m))

	h := m.GetHistogram()
	require.NotNil(t, h)
	require.Len(t, h.GetExemplars(), 1)
	exemplarsEqual(t, ex, h.GetExemplars()[0])
}

func exemplarLabelsMap(t *testing.T, promExemplar *io_prometheus_client.Exemplar) map[string]string {
	t.Helper()
	require.NotNil(t, promExemplar)
	got := make(map[string]string, len(promExemplar.GetLabel()))
	for _, l := range promExemplar.GetLabel() {
		got[l.GetName()] = l.GetValue()
	}
	return got
}

func TestConvertExemplarFilteredAttributes(t *testing.T) {
	const (
		traceIDHex = "641d68e314a58152cc2581e7663435d1"
		spanIDHex  = "7436d6ac76178623"
	)

	makeCounterWithExemplar := func(setup func(pmetric.Exemplar)) pmetric.Metric {
		metric := pmetric.NewMetric()
		metric.SetName("test_counter")
		sum := metric.SetEmptySum()
		sum.SetIsMonotonic(true)
		sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := sum.DataPoints().AppendEmpty()
		dp.SetIntValue(1)
		ex := dp.Exemplars().AppendEmpty()
		ex.SetIntValue(1)
		ex.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(1700000000, 0)))
		setup(ex)
		return metric
	}

	setTraceAndSpan := func(ex pmetric.Exemplar) {
		var tBytes [16]byte
		tb, _ := hex.DecodeString(traceIDHex)
		copy(tBytes[:], tb)
		ex.SetTraceID(pcommon.TraceID(tBytes))

		var sBytes [8]byte
		sb, _ := hex.DecodeString(spanIDHex)
		copy(sBytes[:], sb)
		ex.SetSpanID(pcommon.SpanID(sBytes))
	}

	tests := []struct {
		name       string
		strategy   translationStrategy
		setup      func(pmetric.Exemplar)
		wantLabels map[string]string
	}{
		{
			name: "converts and normalizes filtered attributes with trace and span IDs",
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				ex.FilteredAttributes().PutStr("http.method", "GET")
				ex.FilteredAttributes().PutInt("http.status_code", 200)
				ex.FilteredAttributes().PutBool("123retry", true)
			},
			wantLabels: map[string]string{
				"trace_id":         traceIDHex,
				"span_id":          spanIDHex,
				"http_method":      "GET",
				"http_status_code": "200",
				"key_123retry":     "true",
			},
		},
		{
			name:     "preserves UTF-8 attribute keys under NoTranslation",
			strategy: noTranslation,
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				ex.FilteredAttributes().PutStr("http.method", "GET")
				ex.FilteredAttributes().PutStr("..foo", "bar")
				ex.FilteredAttributes().PutStr("trace.id", "kept_utf8")
				ex.FilteredAttributes().PutStr("trace_id", "overridden")
			},
			wantLabels: map[string]string{
				"trace_id":    traceIDHex,
				"span_id":     spanIDHex,
				"http.method": "GET",
				"..foo":       "bar",
				"trace.id":    "kept_utf8",
			},
		},
		{
			name:     "preserves UTF-8 attribute keys under NoUTF8EscapingWithSuffixes",
			strategy: noUTF8EscapingWithSuffixes,
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				ex.FilteredAttributes().PutStr("http.method", "POST")
			},
			wantLabels: map[string]string{
				"trace_id":    traceIDHex,
				"span_id":     spanIDHex,
				"http.method": "POST",
			},
		},
		{
			name: "resolves colliding normalized keys in original key lexicographical order",
			setup: func(ex pmetric.Exemplar) {
				// '.' (46) > '-' (45), inserted in reverse lexicographical order.
				ex.FilteredAttributes().PutStr("a.b", "dot")
				ex.FilteredAttributes().PutStr("a-b", "dash")
			},
			wantLabels: map[string]string{
				"a_b": "dash;dot",
			},
		},
		{
			name: "concatenates equal values on colliding normalized keys",
			setup: func(ex pmetric.Exemplar) {
				ex.FilteredAttributes().PutStr("a.b", "same")
				ex.FilteredAttributes().PutStr("a-b", "same")
			},
			wantLabels: map[string]string{
				"a_b": "same;same",
			},
		},
		{
			name: "concatenates repeated values across 4-way key collision in original key order",
			setup: func(ex pmetric.Exemplar) {
				// Lexicographical order: a-b (45), a.b (46), a/b (47), a:b (58).
				ex.FilteredAttributes().PutStr("a:b", "1;2")
				ex.FilteredAttributes().PutStr("a/b", "1")
				ex.FilteredAttributes().PutStr("a.b", "2")
				ex.FilteredAttributes().PutStr("a-b", "1")
			},
			wantLabels: map[string]string{
				"a_b": "1;2;1;1;2",
			},
		},
		{
			name: "enforces post-normalization trace_id and span_id precedence without consuming rune budget",
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				ex.FilteredAttributes().PutStr("trace_id", "raw-override")
				ex.FilteredAttributes().PutStr("trace.id", strings.Repeat("t", 150))
				ex.FilteredAttributes().PutStr("span_id", "raw-override")
				ex.FilteredAttributes().PutStr("span.id", strings.Repeat("s", 150))
				ex.FilteredAttributes().PutStr("env", "prod")
			},
			wantLabels: map[string]string{
				"trace_id": traceIDHex,
				"span_id":  spanIDHex,
				"env":      "prod",
			},
		},
		{
			name: "exports filtered trace_id and span_id when exemplar trace context is empty",
			setup: func(ex pmetric.Exemplar) {
				ex.FilteredAttributes().PutStr("trace.id", "custom-trace")
				ex.FilteredAttributes().PutStr("span.id", "custom-span")
			},
			wantLabels: map[string]string{
				"trace_id": "custom-trace",
				"span_id":  "custom-span",
			},
		},
		{
			name: "skips invalid, reserved, and non-UTF-8 attributes per attribute under underscore escaping",
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				ex.FilteredAttributes().PutStr("", "empty-key")
				ex.FilteredAttributes().PutStr("___", "underscores-only")
				ex.FilteredAttributes().PutStr("---", "punctuation-only")
				ex.FilteredAttributes().PutStr("__reserved", strings.Repeat("r", 150))
				ex.FilteredAttributes().PutStr("..foo", "becomes-double-underscore")
				ex.FilteredAttributes().PutStr(string([]byte{'k', 0xff}), "bad-key-utf8")
				ex.FilteredAttributes().PutStr("bad_val", string([]byte{'v', 0xff}))
				// Invalid UTF-8 colliding attribute must not taint valid colliding sibling.
				ex.FilteredAttributes().PutStr("col.key", string([]byte{'x', 0xff}))
				ex.FilteredAttributes().PutStr("col-key", "ok")
				ex.FilteredAttributes().PutStr("valid", "kept")
			},
			wantLabels: map[string]string{
				"trace_id": traceIDHex,
				"span_id":  spanIDHex,
				"col_key":  "ok",
				"valid":    "kept",
			},
		},
		{
			name:     "skips invalid, reserved, and non-UTF-8 attributes per attribute under NoTranslation",
			strategy: noTranslation,
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				ex.FilteredAttributes().PutStr("", "empty-key")
				ex.FilteredAttributes().PutStr("___", "underscores-only")
				ex.FilteredAttributes().PutStr("__reserved", "reserved")
				ex.FilteredAttributes().PutStr(string([]byte{'k', 0xff}), "bad-key-utf8")
				ex.FilteredAttributes().PutStr("bad_val", string([]byte{'v', 0xff}))
				ex.FilteredAttributes().PutStr("valid.key", "kept")
			},
			wantLabels: map[string]string{
				"trace_id":  traceIDHex,
				"span_id":   spanIDHex,
				"valid.key": "kept",
			},
		},
		{
			name: "preserves trace and span IDs when all filtered attributes are skipped or overridden",
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				ex.FilteredAttributes().PutStr("", "empty-key")
				ex.FilteredAttributes().PutStr("__reserved", "reserved")
				ex.FilteredAttributes().PutStr("..foo", "becomes-double-underscore")
				ex.FilteredAttributes().PutStr("trace.id", "overridden")
				ex.FilteredAttributes().PutStr("bad_val", string([]byte{'v', 0xff}))
			},
			wantLabels: map[string]string{
				"trace_id": traceIDHex,
				"span_id":  spanIDHex,
			},
		},
		{
			name: "keeps filtered attributes at exact 128-rune boundary including multi-byte UTF-8",
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				// trace_id (8+32=40) + span_id (7+16=23) = 63 runes.
				// Remaining budget: 128 - 63 = 65 runes: key "k" (1) + 64 'é' runes (128 bytes, 64 runes).
				ex.FilteredAttributes().PutStr("k", strings.Repeat("é", 64))
			},
			wantLabels: map[string]string{
				"trace_id": traceIDHex,
				"span_id":  spanIDHex,
				"k":        strings.Repeat("é", 64),
			},
		},
		{
			name: "omits filtered attributes when total runes exceed 128 while preserving trace and span IDs",
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				// 63 + 1 + 65 = 129 runes > 128.
				ex.FilteredAttributes().PutStr("k", strings.Repeat("é", 65))
			},
			wantLabels: map[string]string{
				"trace_id": traceIDHex,
				"span_id":  spanIDHex,
			},
		},
		{
			name: "omits filtered attributes without trace context when runes exceed 128",
			setup: func(ex pmetric.Exemplar) {
				// 1 + 128 = 129 runes > 128.
				ex.FilteredAttributes().PutStr("k", strings.Repeat("a", 128))
			},
			wantLabels: map[string]string{},
		},
		{
			name: "counts runes on merged colliding attributes rather than raw inputs",
			setup: func(ex pmetric.Exemplar) {
				setTraceAndSpan(ex)
				// Raw inputs would total 63 (trace/span) + (3+30) + (3+30) = 129 > 128,
				// but after concatenation merged label "a_b" has 3+61 = 64 runes (63+64 = 127 <= 128).
				val := strings.Repeat("x", 30)
				ex.FilteredAttributes().PutStr("a-b", val)
				ex.FilteredAttributes().PutStr("a.b", val)
			},
			wantLabels: map[string]string{
				"trace_id": traceIDHex,
				"span_id":  spanIDHex,
				"a_b":      strings.Repeat("x", 30) + ";" + strings.Repeat("x", 30),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metric := makeCounterWithExemplar(tt.setup)
			c := newCollector(&Config{TranslationStrategy: tt.strategy}, zap.NewNop())

			pm, err := c.convertMetric(metric, pcommon.NewMap(), "", "", "", pcommon.NewMap())
			require.NoError(t, err)

			var out io_prometheus_client.Metric
			require.NoError(t, pm.Write(&out))

			got := exemplarLabelsMap(t, out.GetCounter().GetExemplar())
			require.Equal(t, tt.wantLabels, got)
		})
	}
}

func TestConvertExemplarFilteredAttributesAcrossMetricTypes(t *testing.T) {
	addExemplar := func(ex pmetric.Exemplar, val float64) {
		setTestExemplarWithDoubleValue(ex, val)
		ex.FilteredAttributes().PutStr("http.route", "/orders")
		ex.FilteredAttributes().PutStr("trace.id", "overridden")
		ex.FilteredAttributes().PutStr("..ignored", "bad")
	}

	c := newCollector(&Config{}, zap.NewNop())
	wantLabels := map[string]string{
		"trace_id":   "641d68e314a58152cc2581e7663435d1",
		"span_id":    "7436d6ac76178623",
		"http_route": "/orders",
	}

	t.Run("classic histogram", func(t *testing.T) {
		metric := pmetric.NewMetric()
		metric.SetName("test_hist")
		dp := metric.SetEmptyHistogram().DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{5, 25})
		dp.BucketCounts().FromRaw([]uint64{1, 1, 0})
		dp.SetCount(2)
		dp.SetSum(10)
		addExemplar(dp.Exemplars().AppendEmpty(), 3.0)

		pm, err := c.convertMetric(metric, pcommon.NewMap(), "", "", "", pcommon.NewMap())
		require.NoError(t, err)
		var out io_prometheus_client.Metric
		require.NoError(t, pm.Write(&out))
		require.Equal(t, wantLabels, exemplarLabelsMap(t, out.GetHistogram().GetBucket()[0].GetExemplar()))
	})

	t.Run("exponential histogram", func(t *testing.T) {
		metric := pmetric.NewMetric()
		metric.SetName("test_exp_hist")
		eh := metric.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetCount(1)
		dp.SetSum(3.0)
		dp.SetScale(0)
		dp.SetZeroThreshold(1)
		dp.Positive().SetOffset(0)
		dp.Positive().BucketCounts().FromRaw([]uint64{1})
		addExemplar(dp.Exemplars().AppendEmpty(), 3.0)

		pm, err := c.convertMetric(metric, pcommon.NewMap(), "", "", "", pcommon.NewMap())
		require.NoError(t, err)
		var out io_prometheus_client.Metric
		require.NoError(t, pm.Write(&out))
		require.Len(t, out.GetHistogram().GetExemplars(), 1)
		require.Equal(t, wantLabels, exemplarLabelsMap(t, out.GetHistogram().GetExemplars()[0]))
	})
}

// errorCheckCore keeps track of logged errors
type errorCheckCore struct {
	errorMessages []string
}

func (*errorCheckCore) Enabled(zapcore.Level) bool      { return true }
func (c *errorCheckCore) With([]zap.Field) zapcore.Core { return c }
func (c *errorCheckCore) Check(ent zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(ent.Level) {
		return ce.AddCore(ent, c)
	}
	return ce
}

func (c *errorCheckCore) Write(ent zapcore.Entry, _ []zapcore.Field) error {
	if ent.Level == zapcore.ErrorLevel {
		c.errorMessages = append(c.errorMessages, ent.Message)
	}
	return nil
}
func (*errorCheckCore) Sync() error { return nil }

func TestCollectMetricsLabelSanitize(t *testing.T) {
	metric := pmetric.NewMetric()
	metric.SetName("test_metric")
	metric.SetDescription("test description")
	dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
	dp.SetIntValue(42)
	dp.Attributes().PutStr("label.1", "1")
	dp.Attributes().PutStr("label/2", "2")
	dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))

	loggerCore := errorCheckCore{}

	c := newCollector(&Config{
		Namespace:      "test_space",
		SendTimestamps: false,
	}, zap.New(&loggerCore))
	// Replace accumulator with mock for test control
	c.accumulator = &mockAccumulator{
		[]pmetric.Metric{metric},
		pcommon.NewMap(),
		[]string{""},
		[]string{""},
		[]string{""},
		[]pcommon.Map{pcommon.NewMap()},
	}

	ch := make(chan prometheus.Metric, 1)
	go func() {
		c.Collect(ch)
		close(ch)
	}()

	for m := range ch {
		require.Contains(t, m.Desc().String(), "fqName: \"test_space_test_metric\"")
		require.Contains(t, m.Desc().String(), "label_1")
		require.Contains(t, m.Desc().String(), "label_2")

		pbMetric := io_prometheus_client.Metric{}
		require.NoError(t, m.Write(&pbMetric))

		labelsKeys := map[string]string{"label_1": "1", "label_2": "2"}
		for _, l := range pbMetric.Label {
			require.Equal(t, labelsKeys[*l.Name], *l.Value)
		}
	}

	require.Empty(t, loggerCore.errorMessages, "labels were not sanitized properly")
}

func TestWithoutScopeInfoFlag(t *testing.T) {
	metric := pmetric.NewMetric()
	metric.SetName("test_metric")
	metric.SetDescription("test description")
	dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
	dp.SetIntValue(42)
	dp.Attributes().PutStr("somelabel", "1")
	dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))

	loggerCore := errorCheckCore{}
	// Replace accumulator with mock for test control
	scopeAttributes := pcommon.NewMap()
	scopeAttributes.PutStr("lib", "clickhouse")
	scopeAttributes.PutStr("repo", "https://gitlab/project/source")
	ma := &mockAccumulator{
		[]pmetric.Metric{metric},
		pcommon.NewMap(),
		[]string{"io.opentelemetry.contrib.clickhouse"},
		[]string{"1.0.0"},
		[]string{"https://opentelemetry.io/schemas/1.7.0"},
		[]pcommon.Map{scopeAttributes},
	}

	withoutScopeCollector := newCollector(&Config{
		Namespace:        "test_space",
		SendTimestamps:   false,
		WithoutScopeInfo: true,
	}, zap.New(&loggerCore))
	withoutScopeCollector.accumulator = ma
	withScopeCollector := newCollector(&Config{
		Namespace:        "test_space",
		SendTimestamps:   false,
		WithoutScopeInfo: false,
	}, zap.New(&loggerCore))
	withScopeCollector.accumulator = ma

	withoutScopeCh := make(chan prometheus.Metric, 1)
	withScopeCh := make(chan prometheus.Metric, 1)
	go func() {
		withoutScopeCollector.Collect(withoutScopeCh)
		close(withoutScopeCh)
	}()
	go func() {
		withScopeCollector.Collect(withScopeCh)
		close(withScopeCh)
	}()

	for m := range withoutScopeCh {
		pbMetric := io_prometheus_client.Metric{}
		require.NoError(t, m.Write(&pbMetric))
		actualLabels := []string{}
		for _, l := range pbMetric.Label {
			actualLabels = append(actualLabels, *l.Name)
		}
		require.ElementsMatch(t, actualLabels, []string{"somelabel"})
	}
	for m := range withScopeCh {
		pbMetric := io_prometheus_client.Metric{}
		require.NoError(t, m.Write(&pbMetric))
		actualLabels := []string{}
		for _, l := range pbMetric.Label {
			actualLabels = append(actualLabels, *l.Name)
		}
		require.ElementsMatch(t, actualLabels, []string{"somelabel", "otel_scope_name", "otel_scope_version", "otel_scope_schema_url" /* scope attributes*/, "otel_scope_lib", "otel_scope_repo"})
	}

	require.Empty(t, loggerCore.errorMessages, "collector unexpectedly returned an error")
}

func TestScopeAttributeConflictsDropped(t *testing.T) {
	metric := pmetric.NewMetric()
	metric.SetName("test_metric")
	dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
	dp.SetIntValue(42)
	dp.Attributes().PutStr("somelabel", "1")

	scopeAttributes := pcommon.NewMap()
	scopeAttributes.PutStr("name", "should-be-dropped")
	scopeAttributes.PutStr("version", "should-be-dropped")
	scopeAttributes.PutStr("schema_url", "should-be-dropped")
	scopeAttributes.PutStr("custom", "should-be-kept")

	c := newCollector(&Config{}, zap.NewNop())
	m, err := c.convertMetric(metric, pcommon.NewMap(), "test.scope", "1.0.0", "https://opentelemetry.io/schemas/1.7.0", scopeAttributes)
	require.NoError(t, err)

	pbMetric := io_prometheus_client.Metric{}
	require.NoError(t, m.Write(&pbMetric))

	labels := make(map[string]string, len(pbMetric.Label))
	for _, l := range pbMetric.Label {
		labels[l.GetName()] = l.GetValue()
	}

	require.Equal(t, map[string]string{
		"somelabel":             "1",
		"otel_scope_name":       "test.scope",
		"otel_scope_version":    "1.0.0",
		"otel_scope_schema_url": "https://opentelemetry.io/schemas/1.7.0",
		"otel_scope_custom":     "should-be-kept",
	}, labels)
}

func TestCollectMetrics(t *testing.T) {
	tests := []struct {
		name       string
		metric     func(time.Time, bool) pmetric.Metric
		metricType prometheus.ValueType
		value      float64
	}{
		{
			name:       "IntGauge",
			metricType: prometheus.GaugeValue,
			value:      42.0,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetIntValue(42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				return metric
			},
		},
		{
			name:       "Gauge",
			metricType: prometheus.GaugeValue,
			value:      42.42,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(42.42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				return metric
			},
		},
		{
			name:       "IntSum",
			metricType: prometheus.GaugeValue,
			value:      42.0,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetEmptySum().SetIsMonotonic(false)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.SetDescription("test description")
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				return metric
			},
		},
		{
			name:       "Sum",
			metricType: prometheus.GaugeValue,
			value:      42.42,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetEmptySum().SetIsMonotonic(false)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.SetDescription("test description")
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(42.42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				return metric
			},
		},
		{
			name:       "MonotonicIntSum",
			metricType: prometheus.CounterValue,
			value:      42.0,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetEmptySum().SetIsMonotonic(true)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.SetDescription("test description")
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetIntValue(42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				return metric
			},
		},
		{
			name:       "MonotonicSum",
			metricType: prometheus.CounterValue,
			value:      42.42,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetEmptySum().SetIsMonotonic(true)
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.SetDescription("test description")
				dp := metric.Sum().DataPoints().AppendEmpty()
				dp.SetDoubleValue(42.42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				return metric
			},
		},
		{
			name:       "Unknown",
			metricType: prometheus.UntypedValue,
			value:      42.42,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				metric.Metadata().PutStr(prometheustranslator.MetricMetadataTypeKey, "unknown")
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(42.42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				return metric
			},
		},
	}

	for _, tt := range tests {
		for _, sendTimestamp := range []bool{true, false} {
			name := tt.name
			// In this test, sendTimestamp is used to test
			// both prometheus regular timestamp and "created timestamp".
			if sendTimestamp {
				name += "/WithTimestamp"
			}

			rAttrs := pcommon.NewMap()
			rAttrs.PutStr("service.instance.id", "localhost:9090")
			rAttrs.PutStr("service.name", "testapp")
			rAttrs.PutStr("service.namespace", "prod")

			t.Run(name, func(t *testing.T) {
				ts := time.Now()
				metric := tt.metric(ts, sendTimestamp)

				c := newCollector(&Config{
					Namespace:      "test_space",
					SendTimestamps: sendTimestamp,
				}, zap.NewNop())
				// Replace accumulator with mock for test control
				c.accumulator = &mockAccumulator{
					[]pmetric.Metric{metric},
					rAttrs,
					[]string{"test"},
					[]string{"1.0.0"},
					[]string{"http://test.com"},
					[]pcommon.Map{pcommon.NewMap()},
				}

				ch := make(chan prometheus.Metric, 1)
				go func() {
					c.Collect(ch)
					close(ch)
				}()

				j := 0
				for m := range ch {
					j++

					if strings.Contains(m.Desc().String(), "fqName: \"test_space_target_info\"") {
						pbMetric := io_prometheus_client.Metric{}
						require.NoError(t, m.Write(&pbMetric))

						labelsKeys := map[string]string{
							"job":                 "prod/testapp",
							"instance":            "localhost:9090",
							"service_name":        "testapp",
							"service_namespace":   "prod",
							"service_instance_id": "localhost:9090",
						}
						require.Len(t, pbMetric.Label, len(labelsKeys))
						for _, l := range pbMetric.Label {
							require.Equal(t, labelsKeys[*l.Name], *l.Value)
						}

						continue
					}

					expectedName := "test_space_test_metric"
					if tt.metricType == prometheus.CounterValue {
						expectedName += "_total"
					}
					require.Contains(t, m.Desc().String(), `fqName: "`+expectedName+`"`)
					require.Contains(t, m.Desc().String(), `variableLabels: {label_1,label_2,otel_scope_name,otel_scope_version,otel_scope_schema_url,job,instance}`)

					pbMetric := io_prometheus_client.Metric{}
					require.NoError(t, m.Write(&pbMetric))

					labelsKeys := map[string]string{"label_1": "1", "label_2": "2", "otel_scope_name": "test", "otel_scope_version": "1.0.0", "otel_scope_schema_url": "http://test.com", "job": "prod/testapp", "instance": "localhost:9090"}
					for _, l := range pbMetric.Label {
						require.Equal(t, labelsKeys[*l.Name], *l.Value)
					}

					if sendTimestamp {
						require.Equal(t, ts.UnixNano()/1e6, *pbMetric.TimestampMs)
						// Prometheus gauges don't have created timestamp.
						if tt.metricType == prometheus.CounterValue {
							require.Equal(t, timestamppb.New(ts), pbMetric.Counter.CreatedTimestamp)
						}
					} else {
						require.Nil(t, pbMetric.TimestampMs)
						if tt.metricType == prometheus.CounterValue {
							require.Nil(t, pbMetric.Counter.CreatedTimestamp)
						}
					}

					switch tt.metricType {
					case prometheus.CounterValue:
						require.Equal(t, tt.value, *pbMetric.Counter.Value)
						require.Nil(t, pbMetric.Gauge)
						require.Nil(t, pbMetric.Histogram)
						require.Nil(t, pbMetric.Summary)
					case prometheus.GaugeValue:
						require.Equal(t, tt.value, *pbMetric.Gauge.Value)
						require.Nil(t, pbMetric.Counter)
						require.Nil(t, pbMetric.Histogram)
						require.Nil(t, pbMetric.Summary)
					}
				}
				require.Equal(t, 2, j)
			})
		}
	}
}

func TestAccumulateHistograms(t *testing.T) {
	tests := []struct {
		name   string
		metric func(time.Time, bool) pmetric.Metric

		histogramPoints map[float64]uint64
		histogramSum    float64
		histogramCount  uint64
	}{
		{
			name: "Histogram",
			histogramPoints: map[float64]uint64{
				3.5:  5,
				10.0: 7,
			},
			histogramSum:   42.42,
			histogramCount: 7,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.SetDescription("test description")
				dp := metric.Histogram().DataPoints().AppendEmpty()
				dp.BucketCounts().FromRaw([]uint64{5, 2})
				dp.SetCount(7)
				dp.ExplicitBounds().FromRaw([]float64{3.5, 10.0})
				dp.SetSum(42.42)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}
				return metric
			},
		},
	}

	for _, tt := range tests {
		for _, sendTimestamp := range []bool{true, false} {
			name := tt.name
			// In this test, sendTimestamp is used to test
			// both prometheus regular timestamp and "created timestamp".
			if sendTimestamp {
				name += "/WithTimestamp"
			}
			t.Run(name, func(t *testing.T) {
				ts := time.Now()
				metric := tt.metric(ts, sendTimestamp)
				c := newCollector(&Config{
					SendTimestamps: sendTimestamp,
				}, zap.NewNop())
				// Replace accumulator with mock for test control
				c.accumulator = &mockAccumulator{
					[]pmetric.Metric{metric},
					pcommon.NewMap(),
					[]string{""},
					[]string{""},
					[]string{""},
					[]pcommon.Map{pcommon.NewMap()},
				}

				ch := make(chan prometheus.Metric, 1)
				go func() {
					c.Collect(ch)
					close(ch)
				}()

				n := 0
				for m := range ch {
					n++
					require.Contains(t, m.Desc().String(), "fqName: \"test_metric\"")
					require.Contains(t, m.Desc().String(), "label_1")
					require.Contains(t, m.Desc().String(), "label_2")

					pbMetric := io_prometheus_client.Metric{}
					require.NoError(t, m.Write(&pbMetric))

					labelsKeys := map[string]string{"label_1": "1", "label_2": "2"}
					for _, l := range pbMetric.Label {
						require.Equal(t, labelsKeys[*l.Name], *l.Value)
					}

					if sendTimestamp {
						require.Equal(t, ts.UnixNano()/1e6, *pbMetric.TimestampMs)
						require.Equal(t, timestamppb.New(ts), pbMetric.Histogram.CreatedTimestamp)
					} else {
						require.Nil(t, pbMetric.TimestampMs)
						require.Nil(t, pbMetric.Histogram.CreatedTimestamp)
					}

					require.Nil(t, pbMetric.Gauge)
					require.Nil(t, pbMetric.Counter)

					h := pbMetric.Histogram
					require.Equal(t, tt.histogramCount, h.GetSampleCount())
					require.Equal(t, tt.histogramSum, h.GetSampleSum())
					require.Len(t, h.Bucket, len(tt.histogramPoints))

					for _, b := range h.Bucket {
						require.Equal(t, tt.histogramPoints[(*b).GetUpperBound()], b.GetCumulativeCount())
					}
				}
				require.Equal(t, 1, n)
			})
		}
	}
}

func TestAccumulateExponentialHistograms(t *testing.T) {
	tests := []struct {
		name           string
		metric         func(time.Time, bool) pmetric.Metric
		wantCount      uint64
		wantSum        float64
		wantSchema     int32
		wantZeroCount  uint64
		wantZeroThresh float64
	}{
		{
			name:           "NativeHistogram basic (zero threshold)",
			wantCount:      10,
			wantSum:        42.0,
			wantSchema:     0,
			wantZeroCount:  4,
			wantZeroThresh: 0,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_native_hist")
				metric.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := metric.ExponentialHistogram().DataPoints().AppendEmpty()
				dp.SetScale(0)
				dp.Positive().SetOffset(0)
				dp.Positive().BucketCounts().FromRaw([]uint64{1, 2})
				dp.Negative().SetOffset(0)
				dp.Negative().BucketCounts().FromRaw([]uint64{3})
				dp.SetZeroCount(4)
				dp.SetCount(10)
				dp.SetSum(42.0)
				dp.SetZeroThreshold(0)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				return metric
			},
		},
		{
			name:           "NativeHistogram scale down (>8 to 8)",
			wantCount:      6,
			wantSum:        5.5,
			wantSchema:     8,
			wantZeroCount:  1,
			wantZeroThresh: 0.25,
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_native_hist_scaled")
				metric.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := metric.ExponentialHistogram().DataPoints().AppendEmpty()
				dp.SetScale(10) // will be downscaled to 8
				dp.Positive().SetOffset(0)
				dp.Positive().BucketCounts().FromRaw([]uint64{2, 3})
				dp.Negative().SetOffset(-1)
				dp.Negative().BucketCounts().FromRaw([]uint64{0, 0})
				dp.SetZeroCount(1)
				dp.SetCount(6)
				dp.SetSum(5.5)
				dp.SetZeroThreshold(0.25)
				dp.Attributes().PutStr("label_1", "1")
				dp.Attributes().PutStr("label_2", "2")
				dp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					dp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}
				return metric
			},
		},
	}

	for _, tt := range tests {
		for _, sendTimestamp := range []bool{true, false} {
			name := tt.name
			if sendTimestamp {
				name += "/WithTimestamp"
			}
			t.Run(name, func(t *testing.T) {
				ts := time.Now()
				metric := tt.metric(ts, sendTimestamp)
				c := newCollector(&Config{SendTimestamps: sendTimestamp}, zap.NewNop())
				// Replace accumulator with mock for test control
				c.accumulator = &mockAccumulator{
					[]pmetric.Metric{metric},
					pcommon.NewMap(),
					[]string{""},
					[]string{""},
					[]string{""},
					[]pcommon.Map{pcommon.NewMap()},
				}

				ch := make(chan prometheus.Metric, 1)
				go func() {
					c.Collect(ch)
					close(ch)
				}()

				n := 0
				for m := range ch {
					n++
					require.Contains(t, m.Desc().String(), "fqName: \""+metric.Name()+"\"")

					pbMetric := io_prometheus_client.Metric{}
					require.NoError(t, m.Write(&pbMetric))

					// Assert timestamp behavior
					if sendTimestamp {
						require.Equal(t, ts.UnixNano()/1e6, *pbMetric.TimestampMs)
						// withStartTime is tied to sendTimestamp in this test
						require.Equal(t, timestamppb.New(ts), pbMetric.Histogram.CreatedTimestamp)
					} else {
						require.Nil(t, pbMetric.TimestampMs)
						// Native histograms always include CreatedTimestamp; when no start
						// time is set, it encodes the zero time (0001-01-01) rather than nil.
						require.NotNil(t, pbMetric.Histogram.CreatedTimestamp)
						require.True(t, pbMetric.Histogram.CreatedTimestamp.AsTime().IsZero())
					}

					h := pbMetric.Histogram
					require.NotNil(t, h)
					require.Equal(t, tt.wantCount, h.GetSampleCount())
					require.InDelta(t, tt.wantSum, h.GetSampleSum(), 1e-12)
					require.Equal(t, tt.wantSchema, h.GetSchema())
					require.Equal(t, tt.wantZeroCount, h.GetZeroCount())
					requireNoZeroBucketOverlap(t, h)
					require.InDelta(t, tt.wantZeroThresh, h.GetZeroThreshold(), 0)
				}
				require.Equal(t, 1, n)
			})
		}
	}
}

// requireNoZeroBucketOverlap checks that no populated bucket overlaps the zero bucket.
func requireNoZeroBucketOverlap(t *testing.T, h *io_prometheus_client.Histogram) {
	toSpans := func(spans []*io_prometheus_client.BucketSpan) []histogram.Span {
		out := make([]histogram.Span, 0, len(spans))
		for _, s := range spans {
			out = append(out, histogram.Span{Offset: s.GetOffset(), Length: s.GetLength()})
		}
		return out
	}
	nh := &histogram.Histogram{
		Schema:          h.GetSchema(),
		ZeroThreshold:   h.GetZeroThreshold(),
		PositiveSpans:   toSpans(h.GetPositiveSpan()),
		PositiveBuckets: h.GetPositiveDelta(),
		NegativeSpans:   toSpans(h.GetNegativeSpan()),
		NegativeBuckets: h.GetNegativeDelta(),
	}
	for it := nh.PositiveBucketIterator(); it.Next(); {
		b := it.At()
		require.GreaterOrEqualf(t, b.Lower, nh.ZeroThreshold, "positive bucket %s overlaps the zero bucket with threshold %g", b.String(), nh.ZeroThreshold)
	}
	for it := nh.NegativeBucketIterator(); it.Next(); {
		b := it.At()
		require.LessOrEqualf(t, b.Upper, -nh.ZeroThreshold, "negative bucket %s overlaps the zero bucket with threshold %g", b.String(), nh.ZeroThreshold)
	}
}

func TestConvertExponentialHistogramInvalidScale(t *testing.T) {
	metric := pmetric.NewMetric()
	metric.SetName("invalid_native_hist")
	metric.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	dp := metric.ExponentialHistogram().DataPoints().AppendEmpty()
	dp.SetScale(-5) // invalid: must be >= -4
	dp.SetCount(0)
	dp.SetZeroThreshold(0)

	c := newCollector(&Config{}, zap.NewNop())
	_, err := c.convertExponentialHistogram(metric, pcommon.NewMap(), "", "", "", pcommon.NewMap())
	require.Error(t, err)
	require.Contains(t, err.Error(), "scale must be >= -4")
}

func TestCollectExponentialHistogramSum(t *testing.T) {
	for _, tt := range []struct {
		name   string
		hasSum bool
		sum    float64
	}{
		{name: "absent sum"},
		{name: "zero sum", hasSum: true},
		{name: "nonzero sum", hasSum: true, sum: -0.5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rm := pmetric.NewResourceMetrics()
			metric := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
			metric.SetName("test_native_hist")
			h := metric.SetEmptyExponentialHistogram()
			h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			dp := h.DataPoints().AppendEmpty()
			dp.SetCount(2)
			dp.Positive().BucketCounts().FromRaw([]uint64{1})
			dp.Negative().BucketCounts().FromRaw([]uint64{1})
			dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
			if tt.hasSum {
				dp.SetSum(tt.sum)
			}
			// Another series must still be exported when the first one is dropped.
			valid := h.DataPoints().AppendEmpty()
			dp.CopyTo(valid)
			valid.Attributes().PutStr("series", "valid")
			valid.SetSum(0.5)

			c := newCollector(&Config{MetricExpiration: time.Minute}, zap.NewNop())
			c.accumulator.Accumulate(rm)
			registry := prometheus.NewRegistry()
			registry.MustRegister(c)
			families, err := registry.Gather()
			require.NoError(t, err)
			require.Len(t, families, 1)
			wantSums := []float64{0.5}
			if tt.hasSum {
				wantSums = append(wantSums, tt.sum)
			}
			var sums []float64
			for _, m := range families[0].GetMetric() {
				require.NotNil(t, m.GetHistogram().Schema)
				sums = append(sums, m.GetHistogram().GetSampleSum())
			}
			require.ElementsMatch(t, wantSums, sums)
		})
	}
}

func TestAccumulateSummary(t *testing.T) {
	fillQuantileValue := func(pN, value float64, dest pmetric.SummaryDataPointValueAtQuantile) {
		dest.SetQuantile(pN)
		dest.SetValue(value)
	}
	tests := []struct {
		name          string
		metric        func(time.Time, bool) pmetric.Metric
		wantSum       float64
		wantCount     uint64
		wantQuantiles map[float64]float64
	}{
		{
			name:      "Summary with single point",
			wantSum:   0.012,
			wantCount: 10,
			wantQuantiles: map[float64]float64{
				0.50: 190,
				0.99: 817,
			},
			metric: func(ts time.Time, withStartTime bool) (metric pmetric.Metric) {
				metric = pmetric.NewMetric()
				metric.SetName("test_metric")
				metric.SetDescription("test description")
				sp := metric.SetEmptySummary().DataPoints().AppendEmpty()
				sp.SetCount(10)
				sp.SetSum(0.012)
				sp.SetCount(10)
				sp.Attributes().PutStr("label_1", "1")
				sp.Attributes().PutStr("label_2", "2")
				sp.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				if withStartTime {
					sp.SetStartTimestamp(pcommon.NewTimestampFromTime(ts))
				}

				fillQuantileValue(0.50, 190, sp.QuantileValues().AppendEmpty())
				fillQuantileValue(0.99, 817, sp.QuantileValues().AppendEmpty())

				return metric
			},
		},
	}

	for _, tt := range tests {
		for _, sendTimestamp := range []bool{true, false} {
			name := tt.name
			// In this test, sendTimestamp is used to test
			// both prometheus regular timestamp and "created timestamp".
			if sendTimestamp {
				name += "/WithTimestamp"
			}
			t.Run(name, func(t *testing.T) {
				ts := time.Now()
				metric := tt.metric(ts, sendTimestamp)
				c := newCollector(&Config{
					SendTimestamps: sendTimestamp,
				}, zap.NewNop())
				// Replace accumulator with mock for test control
				c.accumulator = &mockAccumulator{
					[]pmetric.Metric{metric},
					pcommon.NewMap(),
					[]string{""},
					[]string{""},
					[]string{""},
					[]pcommon.Map{pcommon.NewMap()},
				}

				ch := make(chan prometheus.Metric, 1)
				go func() {
					c.Collect(ch)
					close(ch)
				}()

				n := 0
				for m := range ch {
					n++
					require.Contains(t, m.Desc().String(), "fqName: \"test_metric\"")
					require.Contains(t, m.Desc().String(), "label_1")
					require.Contains(t, m.Desc().String(), "label_2")

					pbMetric := io_prometheus_client.Metric{}
					require.NoError(t, m.Write(&pbMetric))

					labelsKeys := map[string]string{"label_1": "1", "label_2": "2"}
					for _, l := range pbMetric.Label {
						require.Equal(t, labelsKeys[*l.Name], *l.Value)
					}

					if sendTimestamp {
						require.Equal(t, ts.UnixNano()/1e6, *pbMetric.TimestampMs)
						require.Equal(t, timestamppb.New(ts), pbMetric.Summary.CreatedTimestamp)
					} else {
						require.Nil(t, pbMetric.TimestampMs)
						require.Nil(t, pbMetric.Summary.CreatedTimestamp)
					}

					require.Nil(t, pbMetric.Gauge)
					require.Nil(t, pbMetric.Counter)
					require.Nil(t, pbMetric.Histogram)

					s := pbMetric.Summary
					require.Equal(t, tt.wantCount, *s.SampleCount)
					require.Equal(t, tt.wantSum, *s.SampleSum)
					// To ensure that we can compare quantiles, we need to just extract their values.
					gotQuantiles := make(map[float64]float64)
					for _, q := range s.Quantile {
						gotQuantiles[q.GetQuantile()] = q.GetValue()
					}
					require.Equal(t, tt.wantQuantiles, gotQuantiles)
				}
				require.Equal(t, 1, n)
			})
		}
	}
}

func TestNormalizeNamespaceEmpty(t *testing.T) {
	logger := zap.NewNop()
	labelNamer := otlptranslator.LabelNamer{UTF8Allowed: false}

	ns := normalizeNamespace("", labelNamer, logger)
	require.Empty(t, ns, "empty configNamespace should yield empty namespace")
}

func TestNormalizeNamespaceInvalid(t *testing.T) {
	logger := zap.NewNop()
	labelNamer := otlptranslator.LabelNamer{UTF8Allowed: false}

	ns := normalizeNamespace("----", labelNamer, logger)
	require.Empty(t, ns, "configNamespace with no valid characters should yield empty namespace")
}

func TestNormalizeNamespaceSanitizes(t *testing.T) {
	logger := zap.NewNop()

	// With UTF-8 not allowed, chars like '.' should be mapped to '_'
	labelNamer := otlptranslator.LabelNamer{UTF8Allowed: false}
	ns1 := normalizeNamespace("my_namespace.1", labelNamer, logger)
	require.Equal(t, "my_namespace_1", ns1, "UTF-8 not allowed should sanitize '.' to '_'")

	// With UTF-8 allowed, ASCII characters remain unchanged
	labelNamerUTF8 := otlptranslator.LabelNamer{UTF8Allowed: true}
	ns2 := normalizeNamespace("my_namespace.1", labelNamerUTF8, logger)

	require.Equal(t, "my_namespace.1", ns2, "UTF-8 allowed should not sanitize ASCII characters")
}

func TestTargetInfoIdentifyingResourceAttributes(t *testing.T) {
	require.True(t, prometheustranslator.KeepIdentifyingResourceAttributesGate.IsEnabled())
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			defer testutil.SetFeatureGateForTest(t, prometheustranslator.KeepIdentifyingResourceAttributesGate, enabled)()
			for _, strategy := range []translationStrategy{underscoreEscapingWithSuffixes, noTranslation} {
				for _, withOtherAttribute := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/other_attribute=%t", strategy, withOtherAttribute), func(t *testing.T) {
						attrs := pcommon.NewMap()
						attrs.PutStr("service.name", "api")
						attrs.PutStr("service.namespace", "shop")
						attrs.PutStr("service.instance.id", "replica-1")
						want := map[string]string{"job": "shop/api", "instance": "replica-1"}
						if withOtherAttribute {
							attrs.PutStr("region", "west")
							want["region"] = "west"
						}
						original := attrs.AsRaw()
						if enabled {
							for key, value := range original {
								if strings.HasPrefix(key, "service.") {
									if strategy != noTranslation {
										key = strings.ReplaceAll(key, ".", "_")
									}
									want[key] = value.(string)
								}
							}
						}
						c := newCollector(&Config{TranslationStrategy: strategy}, zap.NewNop())
						metrics, err := c.createTargetInfoMetrics([]pcommon.Map{attrs})
						require.NoError(t, err)
						require.Len(t, metrics, 1)
						var metric io_prometheus_client.Metric
						require.NoError(t, metrics[0].Write(&metric))
						got := map[string]string{}
						for _, label := range metric.Label {
							got[label.GetName()] = label.GetValue()
						}
						require.Equal(t, want, got)
						require.Equal(t, float64(1), metric.Gauge.GetValue())
						require.Equal(t, original, attrs.AsRaw())
					})
				}
			}
		})
	}
}

func TestConvertExponentialHistogramZeroThreshold(t *testing.T) {
	tests := []struct {
		name         string
		threshold    float64
		setThreshold bool
		offset       int32
	}{
		{name: "unset threshold", offset: -432},
		{name: "explicit zero threshold", setThreshold: true, offset: -432},
		{name: "nonzero threshold", threshold: 0.5, setThreshold: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metric := pmetric.NewMetric()
			metric.SetName("test_native_histogram")
			hist := metric.SetEmptyExponentialHistogram()
			hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			dp := hist.DataPoints().AppendEmpty()
			dp.SetScale(0)
			dp.SetCount(3)
			dp.SetSum(0)
			dp.SetZeroCount(1)
			if tt.setThreshold {
				dp.SetZeroThreshold(tt.threshold)
			}
			dp.Positive().SetOffset(tt.offset)
			dp.Positive().BucketCounts().FromRaw([]uint64{1})
			dp.Negative().SetOffset(tt.offset)
			dp.Negative().BucketCounts().FromRaw([]uint64{1})
			c := newCollector(&Config{}, zap.NewNop())
			m, err := c.convertExponentialHistogram(metric, pcommon.NewMap(), "", "", "", pcommon.NewMap())
			require.NoError(t, err)
			out := &io_prometheus_client.Metric{}
			require.NoError(t, m.Write(out))
			h := out.GetHistogram()
			requireNoZeroBucketOverlap(t, h)
			require.Equal(t, tt.threshold, h.GetZeroThreshold())
			require.Equal(t, uint64(3), h.GetSampleCount())
			require.Equal(t, uint64(1), h.GetZeroCount())
			require.Equal(t, 0.0, h.GetSampleSum())
			require.Len(t, h.PositiveSpan, 1)
			require.Len(t, h.NegativeSpan, 1)
			require.Equal(t, tt.offset+1, h.PositiveSpan[0].GetOffset())
			require.Equal(t, tt.offset+1, h.NegativeSpan[0].GetOffset())
			require.Equal(t, uint32(1), h.PositiveSpan[0].GetLength())
			require.Equal(t, uint32(1), h.NegativeSpan[0].GetLength())
			require.Equal(t, []int64{1}, h.PositiveDelta)
			require.Equal(t, []int64{1}, h.NegativeDelta)
		})
	}
}

func TestCollectDeltaHistogramExemplars(t *testing.T) {
	base := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
	t0, t1, t2 := base, base.Add(time.Second), base.Add(2*time.Second)

	rm := pmetric.NewResourceMetrics()
	sm := rm.ScopeMetrics().AppendEmpty()

	m1 := sm.Metrics().AppendEmpty()
	m1.SetName("test_delta_hist")
	m1.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	dp1 := m1.Histogram().DataPoints().AppendEmpty()
	dp1.ExplicitBounds().FromRaw([]float64{5, 25})
	dp1.BucketCounts().FromRaw([]uint64{1, 1, 0})
	dp1.SetCount(2)
	dp1.SetSum(13.0)
	dp1.SetStartTimestamp(pcommon.NewTimestampFromTime(t0))
	dp1.SetTimestamp(pcommon.NewTimestampFromTime(t1))
	appendDoubleExemplar(dp1.Exemplars(), t0.Add(100*time.Millisecond), 3.0, 1, "")
	appendDoubleExemplar(dp1.Exemplars(), t0.Add(200*time.Millisecond), 10.0, 2, "")

	m2 := sm.Metrics().AppendEmpty()
	m2.SetName("test_delta_hist")
	m2.SetEmptyHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
	dp2 := m2.Histogram().DataPoints().AppendEmpty()
	dp2.ExplicitBounds().FromRaw([]float64{5, 25})
	dp2.BucketCounts().FromRaw([]uint64{1, 0, 1})
	dp2.SetCount(2)
	dp2.SetSum(44.0)
	dp2.SetStartTimestamp(pcommon.NewTimestampFromTime(t1))
	dp2.SetTimestamp(pcommon.NewTimestampFromTime(t2))
	appendDoubleExemplar(dp2.Exemplars(), t1.Add(100*time.Millisecond), 4.0, 3, "")
	appendDoubleExemplar(dp2.Exemplars(), t1.Add(200*time.Millisecond), 40.0, 4, "")

	c := newCollector(&Config{MetricExpiration: time.Hour}, zap.NewNop())
	require.Equal(t, 2, c.processMetrics(rm))

	ch := make(chan prometheus.Metric, 4)
	c.Collect(ch)
	close(ch)

	var collected []prometheus.Metric
	for m := range ch {
		collected = append(collected, m)
	}
	require.Len(t, collected, 1)

	out := &io_prometheus_client.Metric{}
	require.NoError(t, collected[0].Write(out))

	buckets := out.GetHistogram().GetBucket()
	require.Len(t, buckets, 3)
	require.Equal(t, 5.0, buckets[0].GetUpperBound())
	exemplarsEqual(t, dp2.Exemplars().At(0), buckets[0].GetExemplar())
	require.Equal(t, timestamppb.New(dp2.Exemplars().At(0).Timestamp().AsTime()), buckets[0].GetExemplar().GetTimestamp())
	require.Equal(t, 25.0, buckets[1].GetUpperBound())
	exemplarsEqual(t, dp1.Exemplars().At(1), buckets[1].GetExemplar())
	require.Equal(t, timestamppb.New(dp1.Exemplars().At(1).Timestamp().AsTime()), buckets[1].GetExemplar().GetTimestamp())
	require.True(t, math.IsInf(buckets[2].GetUpperBound(), 1))
	exemplarsEqual(t, dp2.Exemplars().At(1), buckets[2].GetExemplar())
	require.Equal(t, timestamppb.New(dp2.Exemplars().At(1).Timestamp().AsTime()), buckets[2].GetExemplar().GetTimestamp())
}

func TestCollectDeltaExponentialHistogramExemplars(t *testing.T) {
	base := time.Now().Add(-30 * time.Second).Truncate(time.Millisecond)

	rm := pmetric.NewResourceMetrics()
	sm := rm.ScopeMetrics().AppendEmpty()

	const merges = 4
	const perMerge = 4
	var lastExemplars []pmetric.Exemplar
	seq := byte(0)
	for i := range merges {
		start := base.Add(time.Duration(i) * time.Second)
		end := start.Add(time.Second)
		m := sm.Metrics().AppendEmpty()
		m.SetName("test_delta_exp_hist")
		m.SetEmptyExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := m.ExponentialHistogram().DataPoints().AppendEmpty()
		dp.SetScale(0)
		dp.Positive().SetOffset(0)
		dp.Positive().BucketCounts().FromRaw([]uint64{1})
		dp.SetCount(1)
		dp.SetSum(1.5)
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(start))
		dp.SetTimestamp(pcommon.NewTimestampFromTime(end))
		dp.Exemplars().EnsureCapacity(perMerge)
		for j := range perMerge {
			seq++
			appendDoubleExemplar(dp.Exemplars(), start.Add(time.Duration(j+1)*100*time.Millisecond), float64(seq), seq, "")
			lastExemplars = append(lastExemplars, dp.Exemplars().At(j))
		}
	}

	c := newCollector(&Config{MetricExpiration: time.Hour}, zap.NewNop())
	require.Equal(t, merges, c.processMetrics(rm))

	ch := make(chan prometheus.Metric, 4)
	c.Collect(ch)
	close(ch)

	var collected []prometheus.Metric
	for m := range ch {
		collected = append(collected, m)
	}
	require.Len(t, collected, 1)

	out := &io_prometheus_client.Metric{}
	require.NoError(t, collected[0].Write(out))

	gotExemplars := out.GetHistogram().GetExemplars()
	require.Len(t, gotExemplars, maxExponentialHistogramExemplars)
	wantExemplars := lastExemplars[len(lastExemplars)-maxExponentialHistogramExemplars:]
	for i, want := range wantExemplars {
		exemplarsEqual(t, want, gotExemplars[i])
		require.Equal(t, timestamppb.New(want.Timestamp().AsTime()), gotExemplars[i].GetTimestamp())
	}
}

func TestTargetInfoConflictResolution(t *testing.T) {
	makeRM := func(job, instance, env, metricName string, ts pcommon.Timestamp) pmetric.ResourceMetrics {
		rm := pmetric.NewResourceMetrics()
		attrs := rm.Resource().Attributes()
		attrs.PutStr("service.name", job)
		attrs.PutStr("service.instance.id", instance)
		attrs.PutStr("deployment.environment.name", env)

		m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		m.SetName(metricName)
		dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
		dp.SetDoubleValue(1)
		dp.SetTimestamp(ts)
		return rm
	}

	tests := []struct {
		name    string
		rms     []pmetric.ResourceMetrics
		wantEnv string
	}{
		{
			name: "different metrics, second resource has newer timestamp",
			rms: []pmetric.ResourceMetrics{
				makeRM("svc", "inst-1", "old-env", "metric_a", 100),
				makeRM("svc", "inst-1", "new-env", "metric_b", 200),
			},
			wantEnv: "new-env",
		},
		{
			name: "different metrics, first resource has newer timestamp",
			rms: []pmetric.ResourceMetrics{
				makeRM("svc", "inst-1", "new-env", "metric_a", 200),
				makeRM("svc", "inst-1", "old-env", "metric_b", 100),
			},
			wantEnv: "new-env",
		},
		{
			name: "different metrics, equal timestamps keeps last-seen resource",
			rms: []pmetric.ResourceMetrics{
				makeRM("svc", "inst-1", "first-env", "metric_a", 100),
				makeRM("svc", "inst-1", "second-env", "metric_b", 100),
			},
			wantEnv: "second-env",
		},
		{
			name: "same metric, first resource has newer timestamp",
			rms: []pmetric.ResourceMetrics{
				makeRM("svc", "inst-1", "new-env", "metric_a", 200),
				makeRM("svc", "inst-1", "old-env", "metric_a", 100),
			},
			wantEnv: "new-env",
		},
		{
			name: "same metric, equal timestamps keeps last-seen resource",
			rms: []pmetric.ResourceMetrics{
				makeRM("svc", "inst-1", "first-env", "metric_a", 100),
				makeRM("svc", "inst-1", "second-env", "metric_a", 100),
			},
			wantEnv: "second-env",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Run multiple times to ensure determinism regardless of sync.Map iteration order.
			for range 20 {
				c := newCollector(&Config{MetricExpiration: time.Minute}, zap.NewNop())
				for _, rm := range tt.rms {
					c.processMetrics(rm)
				}

				ch := make(chan prometheus.Metric, 10)
				c.Collect(ch)
				close(ch)

				var targetInfos []*io_prometheus_client.Metric
				for m := range ch {
					if strings.Contains(m.Desc().String(), `fqName: "target_info"`) {
						pbMetric := &io_prometheus_client.Metric{}
						require.NoError(t, m.Write(pbMetric))
						targetInfos = append(targetInfos, pbMetric)
					}
				}

				require.Len(t, targetInfos, 1)
				labels := map[string]string{}
				for _, l := range targetInfos[0].GetLabel() {
					labels[l.GetName()] = l.GetValue()
				}
				require.Equal(t, map[string]string{
					"job":                         "svc",
					"instance":                    "inst-1",
					"service_name":                "svc",
					"service_instance_id":         "inst-1",
					"deployment_environment_name": tt.wantEnv,
				}, labels)
			}
		})
	}

	collectTargetInfos := func(t *testing.T, c *collector) []map[string]string {
		t.Helper()
		ch := make(chan prometheus.Metric, 64)
		go func() {
			defer close(ch)
			c.Collect(ch)
		}()
		var out []map[string]string
		for m := range ch {
			if !strings.Contains(m.Desc().String(), `fqName: "target_info"`) {
				continue
			}
			pbMetric := &io_prometheus_client.Metric{}
			require.NoError(t, m.Write(pbMetric))
			labels := map[string]string{}
			for _, l := range pbMetric.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			out = append(out, labels)
		}
		return out
	}

	t.Run("keeps latest timestamp across separate scrapes", func(t *testing.T) {
		c := newCollector(&Config{MetricExpiration: time.Minute}, zap.NewNop())
		c.processMetrics(makeRM("svc", "inst-1", "newer-env", "metric_a", 200))
		require.Equal(t, []map[string]string{{
			"job":                         "svc",
			"instance":                    "inst-1",
			"service_name":                "svc",
			"service_instance_id":         "inst-1",
			"deployment_environment_name": "newer-env",
		}}, collectTargetInfos(t, c))

		// Subsequent batch with older timestamp must not overwrite cached target_info.
		c.processMetrics(makeRM("svc", "inst-1", "older-env", "metric_b", 100))
		require.Equal(t, []map[string]string{{
			"job":                         "svc",
			"instance":                    "inst-1",
			"service_name":                "svc",
			"service_instance_id":         "inst-1",
			"deployment_environment_name": "newer-env",
		}}, collectTargetInfos(t, c))

		// Newer batch replaces cached target_info.
		c.processMetrics(makeRM("svc", "inst-1", "newest-env", "metric_b", 300))
		require.Equal(t, []map[string]string{{
			"job":                         "svc",
			"instance":                    "inst-1",
			"service_name":                "svc",
			"service_instance_id":         "inst-1",
			"deployment_environment_name": "newest-env",
		}}, collectTargetInfos(t, c))
	})

	t.Run("refused, NoRecordedValue-only, and stale-only batches do not overwrite cached target_info", func(t *testing.T) {
		c := newCollector(&Config{MetricExpiration: time.Minute}, zap.NewNop())
		c.processMetrics(makeRM("svc", "inst-1", "env-1", "metric_a", 200))

		// Non-monotonic delta sum with higher timestamp is refused.
		refusedRM := pmetric.NewResourceMetrics()
		attrs := refusedRM.Resource().Attributes()
		attrs.PutStr("service.name", "svc")
		attrs.PutStr("service.instance.id", "inst-1")
		attrs.PutStr("deployment.environment.name", "refused-env")
		m := refusedRM.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		m.SetName("bad_sum")
		sum := m.SetEmptySum()
		sum.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		sum.SetIsMonotonic(false)
		dp := sum.DataPoints().AppendEmpty()
		dp.SetDoubleValue(1)
		dp.SetTimestamp(500)
		c.processMetrics(refusedRM)

		// NoRecordedValue-only and older-timestamp stale-only batches are also ignored.
		staleFlagRM := makeRM("svc", "inst-1", "stale-flag-env", "metric_other", 500)
		staleFlagRM.ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
		c.processMetrics(staleFlagRM)
		c.processMetrics(makeRM("svc", "inst-1", "stale-ts-env", "metric_a", 100))

		require.Equal(t, []map[string]string{{
			"job":                         "svc",
			"instance":                    "inst-1",
			"service_name":                "svc",
			"service_instance_id":         "inst-1",
			"deployment_environment_name": "env-1",
		}}, collectTargetInfos(t, c))
	})

	t.Run("expired target_info is evicted and replaced by subsequent older-timestamp batch", func(t *testing.T) {
		c := newCollector(&Config{MetricExpiration: time.Minute}, zap.NewNop())
		c.processMetrics(makeRM("svc", "inst-1", "expired-env", "metric_a", 500))

		a := c.accumulator.(*lastValueAccumulator)
		past := time.Now().Add(-2 * time.Minute)
		a.targetInfosMu.Lock()
		for k, entry := range a.targetInfos {
			entry.updated = past
			a.targetInfos[k] = entry
		}
		a.targetInfosMu.Unlock()

		c.processMetrics(makeRM("svc", "inst-1", "fresh-env", "metric_b", 100))
		require.Equal(t, []map[string]string{{
			"job":                         "svc",
			"instance":                    "inst-1",
			"service_name":                "svc",
			"service_instance_id":         "inst-1",
			"deployment_environment_name": "fresh-env",
		}}, collectTargetInfos(t, c))

		// Expiring without a replacement evicts target_info during Collect.
		a.targetInfosMu.Lock()
		for k, entry := range a.targetInfos {
			entry.updated = past
			a.targetInfos[k] = entry
		}
		a.targetInfosMu.Unlock()
		require.Empty(t, collectTargetInfos(t, c))
	})

	t.Run("multiple distinct targets are preserved", func(t *testing.T) {
		c := newCollector(&Config{MetricExpiration: time.Minute}, zap.NewNop())
		c.processMetrics(makeRM("svc-a", "inst-1", "env-a-old", "metric_a", 100))
		c.processMetrics(makeRM("svc-a", "inst-1", "env-a-new", "metric_a2", 200))
		c.processMetrics(makeRM("svc-b", "inst-2", "env-b", "metric_b", 150))

		require.ElementsMatch(t, []map[string]string{
			{
				"job":                         "svc-a",
				"instance":                    "inst-1",
				"service_name":                "svc-a",
				"service_instance_id":         "inst-1",
				"deployment_environment_name": "env-a-new",
			},
			{
				"job":                         "svc-b",
				"instance":                    "inst-2",
				"service_name":                "svc-b",
				"service_instance_id":         "inst-2",
				"deployment_environment_name": "env-b",
			},
		}, collectTargetInfos(t, c))
	})

	t.Run("non-gauge metric types and zero timestamps", func(t *testing.T) {
		c := newCollector(&Config{MetricExpiration: time.Minute}, zap.NewNop())

		// Zero-timestamp Sum first, then strictly ascending timestamps across all non-gauge
		// types (including existing-series updates) so every accumulate* maxTS path is falsifiable.
		newRM := func(env, name string) (pmetric.ResourceMetrics, pmetric.Metric) {
			rm := pmetric.NewResourceMetrics()
			rm.Resource().Attributes().PutStr("service.name", "svc")
			rm.Resource().Attributes().PutStr("service.instance.id", "inst-1")
			rm.Resource().Attributes().PutStr("deployment.environment.name", env)
			m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
			m.SetName(name)
			return rm, m
		}

		addSum := func(env string, ts pcommon.Timestamp) {
			rm, m := newRM(env, "sum_metric")
			sum := m.SetEmptySum()
			sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			sum.SetIsMonotonic(true)
			dp := sum.DataPoints().AppendEmpty()
			dp.SetDoubleValue(1)
			dp.SetTimestamp(ts)
			c.processMetrics(rm)
		}

		addSum("sum-zero-ts", 0)
		require.Equal(t, "sum-zero-ts", collectTargetInfos(t, c)[0]["deployment_environment_name"])

		c.processMetrics(makeRM("svc", "inst-1", "gauge-100", "gauge_metric", 100))
		require.Equal(t, "gauge-100", collectTargetInfos(t, c)[0]["deployment_environment_name"])

		// Updates existing sum_metric (ok == true branch) and beats gauge-100.
		addSum("sum-200", 200)
		require.Equal(t, "sum-200", collectTargetInfos(t, c)[0]["deployment_environment_name"])

		summaryRM, summ := newRM("summary-300", "summary_metric")
		sdp := summ.SetEmptySummary().DataPoints().AppendEmpty()
		sdp.SetTimestamp(300)
		sdp.SetCount(1)
		sdp.SetSum(1)
		c.processMetrics(summaryRM)
		require.Equal(t, "summary-300", collectTargetInfos(t, c)[0]["deployment_environment_name"])

		addHist := func(env string, ts pcommon.Timestamp) {
			rm, m := newRM(env, "hist_metric")
			hist := m.SetEmptyHistogram()
			hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			hdp := hist.DataPoints().AppendEmpty()
			hdp.SetTimestamp(ts)
			hdp.SetCount(1)
			hdp.SetSum(1)
			hdp.ExplicitBounds().FromRaw([]float64{1})
			hdp.BucketCounts().FromRaw([]uint64{1, 0})
			c.processMetrics(rm)
		}
		addHist("hist-400", 400)
		addHist("hist-450", 450) // existing-series update
		require.Equal(t, "hist-450", collectTargetInfos(t, c)[0]["deployment_environment_name"])

		// Older gauge must not overwrite hist-450.
		c.processMetrics(makeRM("svc", "inst-1", "gauge-425", "gauge_metric", 425))
		require.Equal(t, "hist-450", collectTargetInfos(t, c)[0]["deployment_environment_name"])

		addExp := func(env string, ts pcommon.Timestamp) {
			rm, m := newRM(env, "exp_metric")
			eh := m.SetEmptyExponentialHistogram()
			eh.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			edp := eh.DataPoints().AppendEmpty()
			edp.SetTimestamp(ts)
			edp.SetCount(1)
			edp.SetSum(1)
			c.processMetrics(rm)
		}
		addExp("exp-500", 500)
		addExp("exp-550", 550) // existing-series update
		require.Equal(t, "exp-550", collectTargetInfos(t, c)[0]["deployment_environment_name"])
	})

	t.Run("concurrent Accumulate, Collect, and cleanupExpired are race-free", func(t *testing.T) {
		c := newCollector(&Config{MetricExpiration: time.Minute}, zap.NewNop())
		a := c.accumulator.(*lastValueAccumulator)
		var wg sync.WaitGroup
		for worker := range 4 {
			wg.Go(func() {
				for i := range 25 {
					c.processMetrics(makeRM("svc", fmt.Sprintf("inst-%d", i%3), fmt.Sprintf("env-%d-%d", worker, i), fmt.Sprintf("metric_%d", worker), pcommon.Timestamp(i+1)))
				}
			})
		}
		for range 25 {
			_ = collectTargetInfos(t, c)
			a.cleanupExpired()
		}
		wg.Wait()
	})
}
