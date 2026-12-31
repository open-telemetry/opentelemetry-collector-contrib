// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewritereceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusremotewritereceiver"

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gogo/protobuf/proto"
	"github.com/golang/snappy"
	remoteapi "github.com/prometheus/client_golang/exp/api/remote"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"github.com/prometheus/prometheus/storage/remote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.opentelemetry.io/collector/receiver/receivertest"
	otelattr "go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/exp/metrics/identity"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusremotewritereceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusremotewritereceiver/internal/metadatatest"
)

var writeV2RequestFixture = &writev2.Request{
	Symbols: []string{"", "__name__", "test_metric1", "job", "service-x/test", "instance", "107cn001", "d", "e", "foo", "bar", "f", "g", "h", "i", "Test gauge for test purposes", "Maybe op/sec who knows (:", "Test counter for test purposes"},
	Timeseries: []writev2.TimeSeries{
		{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
			LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, // Symbolized writeRequestFixture.Timeseries[0].Labels
			Samples:    []writev2.Sample{{Value: 1, Timestamp: 1, StartTimestamp: 1}},
		},
		{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
			LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, // Same series as first. Should use the same resource metrics.
			Samples:    []writev2.Sample{{Value: 2, Timestamp: 2, StartTimestamp: 2}},
		},
		{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
			LabelsRefs: []uint32{1, 2, 3, 9, 5, 10, 7, 8, 9, 10}, // This series has different label values for job and instance.
			Samples:    []writev2.Sample{{Value: 2, Timestamp: 2, StartTimestamp: 2}},
		},
	},
}

func setupMetricsReceiver(tb testing.TB) *prometheusRemoteWriteReceiver {
	tb.Helper()

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	prwReceiver, err := factory.CreateMetrics(tb.Context(), receivertest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	assert.NoError(tb, err)
	assert.NotNil(tb, prwReceiver, "metrics receiver creation failed")

	receiverID := component.MustNewID("test")
	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             receiverID,
		Transport:              "http",
		ReceiverCreateSettings: receivertest.NewNopSettings(metadata.Type),
	})
	assert.NoError(tb, err)

	prwReceiver.(*prometheusRemoteWriteReceiver).obsrecv = obsrecv
	writeReceiver := prwReceiver.(*prometheusRemoteWriteReceiver)

	// Add cleanup to ensure LRU cache is properly purged
	tb.Cleanup(func() {
		writeReceiver.rmCache.Purge()
	})

	return writeReceiver
}

func TestHandlePRWContentTypeNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		contentType  string
		expectedCode int
	}{
		{
			name:         "no content type",
			contentType:  "",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "whitespace only content type",
			contentType:  "   ",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "unsupported content type application/json",
			contentType:  "application/json",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "unsupported content type image/png",
			contentType:  "image/png",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "unsupported content type text/plain",
			contentType:  "text/plain",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "malformed media type",
			contentType:  ";invalid",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "malformed parameter",
			contentType:  "application/x-protobuf;invalid",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "x-protobuf/no proto parameter",
			contentType:  "application/x-protobuf",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "x-protobuf/v1 proto parameter",
			contentType:  fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV1MessageType),
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "unsupported proto parameter",
			contentType:  "application/x-protobuf;proto=unsupported.Message",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "empty proto parameter",
			contentType:  "application/x-protobuf;proto=",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "empty quoted proto parameter",
			contentType:  `application/x-protobuf;proto=""`,
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "unknown mode parameter",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=unknown",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "empty mode parameter",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "empty quoted mode parameter",
			contentType:  `application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=""`,
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "uppercase mode value is rejected",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=STATELESS",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "mode on rw1",
			contentType:  "application/x-protobuf;proto=prometheus.WriteRequest;mode=stateless",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "mode none on rw1",
			contentType:  "application/x-protobuf;proto=prometheus.WriteRequest;mode=none",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "mode without proto",
			contentType:  "application/x-protobuf;mode=stateless",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "mode none without proto",
			contentType:  "application/x-protobuf;mode=none",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "unknown parameter alongside v2 proto",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;unknown=param",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "conflicting duplicate proto parameter",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;proto=prometheus.WriteRequest",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "conflicting duplicate mode parameter",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=stateless;mode=stateless-st",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "rfc2231 unknown extended parameter rejected",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;unknown*=bad",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "rfc2231 malformed mode extended parameter rejected",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode*=bad",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "rfc2231 extended mode overriding bad mode rejected",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=unknown;mode*=utf-8''none",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "rfc2231 extended proto overriding rw1 proto rejected",
			contentType:  "application/x-protobuf;proto=prometheus.WriteRequest;proto*=utf-8''io.prometheus.write.v2.Request",
			expectedCode: http.StatusUnsupportedMediaType,
		},
		{
			name:         "x-protobuf/v2 proto parameter",
			contentType:  fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType),
			expectedCode: http.StatusNoContent,
		},
		{
			name:         "v2 explicit mode=none",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=none",
			expectedCode: http.StatusNoContent,
		},
		{
			name:         "v2 mode=stateless",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=stateless",
			expectedCode: http.StatusNoContent,
		},
		{
			name:         "v2 mode=stateless-st",
			contentType:  "application/x-protobuf;proto=io.prometheus.write.v2.Request;mode=stateless-st",
			expectedCode: http.StatusNoContent,
		},
		{
			name:         "rfc9110 whitespace around parameters",
			contentType:  "application/x-protobuf; proto=io.prometheus.write.v2.Request; mode=stateless-st",
			expectedCode: http.StatusNoContent,
		},
		{
			name:         "rfc9110 uppercase media type and parameter names",
			contentType:  "APPLICATION/X-PROTOBUF;PROTO=io.prometheus.write.v2.Request;MODE=stateless-st",
			expectedCode: http.StatusNoContent,
		},
		{
			name:         "rfc9110 quoted parameter values",
			contentType:  `application/x-protobuf;proto="io.prometheus.write.v2.Request";mode="stateless-st"`,
			expectedCode: http.StatusNoContent,
		},
		{
			name:         "rfc9110 reordered parameters",
			contentType:  "application/x-protobuf;mode=stateless-st;proto=io.prometheus.write.v2.Request",
			expectedCode: http.StatusNoContent,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := writev2.Request{}
			pBuf := proto.NewBuffer(nil)
			require.NoError(t, pBuf.Marshal(&body))

			// handlePRW is called directly without confighttp middleware, so the body is uncompressed.
			req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewReader(pBuf.Bytes()))
			req.Header.Set("Content-Type", tc.contentType)
			w := httptest.NewRecorder()

			prwReceiver := setupMetricsReceiver(t)
			prwReceiver.handlePRW(w, req)
			resp := w.Result()
			defer func() { _ = resp.Body.Close() }()

			assert.Equal(t, tc.expectedCode, resp.StatusCode)
			if tc.expectedCode == http.StatusUnsupportedMediaType {
				assert.Equal(t, acceptedContentTypes, resp.Header.Get("Accept"))
				assert.Empty(t, resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
			}
			if tc.expectedCode == http.StatusNoContent {
				assert.NotEmpty(t, resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.NotEmpty(t, resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.NotEmpty(t, resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
			}
		})
	}

	t.Run("multiple Content-Type header lines rejected with 415", func(t *testing.T) {
		body := writev2.Request{}
		pBuf := proto.NewBuffer(nil)
		require.NoError(t, pBuf.Marshal(&body))

		req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewReader(pBuf.Bytes()))
		req.Header.Add("Content-Type", writeV2ContentType)
		req.Header.Add("Content-Type", "application/json")
		w := httptest.NewRecorder()

		prwReceiver := setupMetricsReceiver(t)
		prwReceiver.handlePRW(w, req)
		resp := w.Result()
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)
		assert.Equal(t, acceptedContentTypes, resp.Header.Get("Accept"))
		assert.Empty(t, resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
	})
}

// exemplarSymbols is the symbol table the histogram exemplar tests share. The histogram and its
// exemplar always sit in the same TimeSeries, which is what the protocol asks for today.
var exemplarSymbols = []string{
	"",
	"__name__", "test_hist", // 1, 2
	"job", "service-x/test", // 3, 4
	"instance", "107cn001", // 5, 6
	"region", "us-east", // 7, 8
	"us-west",                                      // 9
	"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 10, 11
}

func exemplarHistogram(deltas []int64) []writev2.Histogram {
	return []writev2.Histogram{{
		Schema:         0,
		Count:          &writev2.Histogram_CountInt{CountInt: 3},
		Sum:            6,
		Timestamp:      1,
		PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
		PositiveDeltas: deltas,
	}}
}

func nhcbExemplarHistogram() []writev2.Histogram {
	return []writev2.Histogram{{
		Schema:         -53,
		Count:          &writev2.Histogram_CountInt{CountInt: 3},
		Sum:            6,
		Timestamp:      1,
		CustomValues:   []float64{1.0},
		PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
		PositiveDeltas: []int64{1, 1},
	}}
}

func theExemplar() []writev2.Exemplar {
	return []writev2.Exemplar{{LabelsRefs: []uint32{10, 11}, Value: 1.5, Timestamp: 1}}
}

func TestExemplarsStayWithTheirSeries(t *testing.T) {
	// The key is the whole label set, so anything that tells two series apart keeps their
	// exemplars apart too. Each case sends one exemplar, on the second series.
	symbols := []string{
		"",                       // 0
		"__name__", "test_total", // 1, 2
		"job", "service-a", "service-b", // 3, 4, 5
		"instance", "host-a", "host-b", // 6, 7, 8
		"otel_scope_name", "scope", // 9, 10
		"otel_scope_schema_url", "https://example.com/a", "https://example.com/b", // 11, 12, 13
		"otel_scope_attr_tier", "one", "two", // 14, 15, 16
		"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 17, 18
	}
	theExemplar := []writev2.Exemplar{{LabelsRefs: []uint32{17, 18}, Value: 1.5, Timestamp: 1}}

	for _, tc := range []struct {
		name       string
		first      []uint32
		second     []uint32
		metricType writev2.Metadata_MetricType
	}{
		{
			name:   "different job",
			first:  []uint32{1, 2, 3, 4, 6, 7, 9, 10},
			second: []uint32{1, 2, 3, 5, 6, 7, 9, 10},
		},
		{
			name:   "different instance",
			first:  []uint32{1, 2, 3, 4, 6, 7, 9, 10},
			second: []uint32{1, 2, 3, 4, 6, 8, 9, 10},
		},
		{
			name:   "different scope schema URL",
			first:  []uint32{1, 2, 3, 4, 6, 7, 9, 10, 11, 12},
			second: []uint32{1, 2, 3, 4, 6, 7, 9, 10, 11, 13},
		},
		{
			name:   "different scope attribute",
			first:  []uint32{1, 2, 3, 4, 6, 7, 9, 10, 14, 15},
			second: []uint32{1, 2, 3, 4, 6, 7, 9, 10, 14, 16},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			series := func(refs []uint32, exemplars []writev2.Exemplar, ts int64) writev2.TimeSeries {
				return writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
					LabelsRefs: refs,
					Samples:    []writev2.Sample{{Value: 1, Timestamp: ts}},
					Exemplars:  exemplars,
				}
			}

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols:    symbols,
				Timeseries: []writev2.TimeSeries{series(tc.first, nil, 1), series(tc.second, theExemplar, 2)},
			})
			require.NoError(t, err)

			dataPoints, carrying := 0, 0
			rms := metrics.ResourceMetrics()
			for i := 0; i < rms.Len(); i++ {
				sms := rms.At(i).ScopeMetrics()
				for j := 0; j < sms.Len(); j++ {
					ms := sms.At(j).Metrics()
					for k := 0; k < ms.Len(); k++ {
						dps := ms.At(k).Sum().DataPoints()
						for d := 0; d < dps.Len(); d++ {
							dataPoints++
							if dps.At(d).Exemplars().Len() > 0 {
								carrying++
							}
						}
					}
				}
			}
			require.Equal(t, 2, dataPoints, "the two series stay apart")
			assert.Equal(t, 1, carrying, "only the series that sent the exemplar carries it")
			assert.Equal(t, 1, stats.Exemplars)
		})
	}
}

func TestExemplarsAreClaimedByOneMetricOnly(t *testing.T) {
	// The key is the label set, so two metric identities built from the same labels look the
	// same to the exemplar map. Whichever conversion attaches the exemplars consumes them, so
	// the other cannot publish a second copy of what the sender wrote once.
	symbols := []string{
		"",
		"__name__", "test_metric", // 1, 2
		"job", "service-x/test", // 3, 4
		"instance", "107cn001", // 5, 6
		"seconds", "milliseconds", // 7, 8
		"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 9, 10
	}
	labelRefs := []uint32{1, 2, 3, 4, 5, 6}
	theExemplar := []writev2.Exemplar{{LabelsRefs: []uint32{9, 10}, Value: 1.5, Timestamp: 1}}

	counter := func(unitRef uint32, exemplars []writev2.Exemplar) writev2.TimeSeries {
		return writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER, UnitRef: unitRef},
			LabelsRefs: labelRefs,
			Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
			Exemplars:  exemplars,
		}
	}
	gauge := func(exemplars []writev2.Exemplar) writev2.TimeSeries {
		return writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
			LabelsRefs: labelRefs,
			Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
			Exemplars:  exemplars,
		}
	}
	info := func(exemplars []writev2.Exemplar) writev2.TimeSeries {
		return writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_INFO},
			LabelsRefs: labelRefs,
			Samples:    []writev2.Sample{{Value: 1, Timestamp: 2}},
			Exemplars:  exemplars,
		}
	}
	histogram := func(exemplars []writev2.Exemplar) writev2.TimeSeries {
		return writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
			LabelsRefs: labelRefs,
			Histograms: []writev2.Histogram{{
				Schema:         -53,
				Count:          &writev2.Histogram_CountInt{CountInt: 1},
				Sum:            1,
				Timestamp:      1,
				CustomValues:   []float64{1},
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}},
				PositiveDeltas: []int64{1},
			}},
			Exemplars: exemplars,
		}
	}

	for _, tc := range []struct {
		name   string
		series []writev2.TimeSeries
	}{
		{"two units", []writev2.TimeSeries{counter(7, theExemplar), counter(8, nil)}},
		{"counter then info", []writev2.TimeSeries{counter(7, theExemplar), info(nil)}},
		{"info then counter", []writev2.TimeSeries{info(theExemplar), counter(7, nil)}},
		{"gauge then counter", []writev2.TimeSeries{gauge(theExemplar), counter(7, nil)}},
		{"the same gauge twice", []writev2.TimeSeries{gauge(theExemplar), gauge(nil)}},
		{"counter then histogram", []writev2.TimeSeries{counter(7, theExemplar), histogram(nil)}},
		{"histogram then counter", []writev2.TimeSeries{histogram(theExemplar), counter(7, nil)}},
		{"the same counter twice", []writev2.TimeSeries{counter(7, theExemplar), counter(7, nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols:    symbols,
				Timeseries: tc.series,
			})
			require.NoError(t, err)

			attached := 0
			rms := metrics.ResourceMetrics()
			for i := 0; i < rms.Len(); i++ {
				sms := rms.At(i).ScopeMetrics()
				for j := 0; j < sms.Len(); j++ {
					ms := sms.At(j).Metrics()
					for k := 0; k < ms.Len(); k++ {
						switch m := ms.At(k); m.Type() {
						case pmetric.MetricTypeGauge:
							dps := m.Gauge().DataPoints()
							for d := 0; d < dps.Len(); d++ {
								attached += dps.At(d).Exemplars().Len()
							}
						case pmetric.MetricTypeSum:
							dps := m.Sum().DataPoints()
							for d := 0; d < dps.Len(); d++ {
								attached += dps.At(d).Exemplars().Len()
							}
						case pmetric.MetricTypeHistogram:
							dps := m.Histogram().DataPoints()
							for d := 0; d < dps.Len(); d++ {
								attached += dps.At(d).Exemplars().Len()
							}
						default:
							// The test only sends gauges, sums and classic histograms.
						}
					}
				}
			}
			assert.Equal(t, 1, attached, "the one exemplar the sender wrote is published once")
			assert.Equal(t, 1, stats.Exemplars)
		})
	}
}

func TestHistogramExemplarsAttachToLabelledSeries(t *testing.T) {
	// A histogram carrying an ordinary label must still find its own exemplars.
	prwReceiver := setupMetricsReceiver(t)

	metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
		Symbols: exemplarSymbols,
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
				Histograms: exemplarHistogram([]int64{1, 1}),
				Exemplars:  theExemplar(),
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Exemplars)

	dp := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).
		ExponentialHistogram().DataPoints().At(0)
	assert.Equal(t, 1, dp.Exemplars().Len(), "the exemplar belongs to this data point")
}

func TestHistogramExemplarsAttachToTheirOwnDataPoint(t *testing.T) {
	// One metric holds the data points of every series with its identity, so a histogram has to
	// take the one it just produced. With a single data point the first and the last are the
	// same, which is why this uses two series and puts the exemplar on the second.
	for _, tc := range []struct {
		name       string
		histograms []writev2.Histogram
		byRegion   func(pmetric.Metric) map[string]int
	}{
		{
			name:       "exponential",
			histograms: exemplarHistogram([]int64{1, 1}),
			byRegion: func(m pmetric.Metric) map[string]int {
				dps := m.ExponentialHistogram().DataPoints()
				counts := map[string]int{}
				for i := range dps.Len() {
					region, _ := dps.At(i).Attributes().Get("region")
					counts[region.Str()] = dps.At(i).Exemplars().Len()
				}
				return counts
			},
		},
		{
			name:       "custom buckets",
			histograms: nhcbExemplarHistogram(),
			byRegion: func(m pmetric.Metric) map[string]int {
				dps := m.Histogram().DataPoints()
				counts := map[string]int{}
				for i := range dps.Len() {
					region, _ := dps.At(i).Attributes().Get("region")
					counts[region.Str()] = dps.At(i).Exemplars().Len()
				}
				return counts
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			series := func(regionRef uint32, exemplars []writev2.Exemplar) writev2.TimeSeries {
				return writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, regionRef},
					Histograms: tc.histograms,
					Exemplars:  exemplars,
				}
			}

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols:    exemplarSymbols,
				Timeseries: []writev2.TimeSeries{series(8, nil), series(9, theExemplar())},
			})
			require.NoError(t, err)
			assert.Equal(t, 1, stats.Exemplars)

			counts := tc.byRegion(metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0))
			assert.Equal(t, 1, counts["us-west"], "the exemplar belongs to the series that sent it")
			assert.Equal(t, 0, counts["us-east"])
		})
	}
}

func TestHistogramExemplarsAreAttachedOnce(t *testing.T) {
	// One key can end up with several data points, either because the request repeats a series or
	// because one of them carries several histograms. The exemplars belong to the series once.
	series := func(histograms []writev2.Histogram, exemplars []writev2.Exemplar) writev2.TimeSeries {
		return writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
			LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
			Histograms: histograms,
			Exemplars:  exemplars,
		}
	}
	first := exemplarHistogram([]int64{1, 1})
	later := first[0]
	later.Timestamp = 2

	for _, tc := range []struct {
		name       string
		timeseries []writev2.TimeSeries
	}{
		{
			name:       "series sent twice",
			timeseries: []writev2.TimeSeries{series(first, theExemplar()), series(first, nil)},
		},
		{
			name:       "two histograms in one series",
			timeseries: []writev2.TimeSeries{series([]writev2.Histogram{first[0], later}, theExemplar())},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols:    exemplarSymbols,
				Timeseries: tc.timeseries,
			})
			require.NoError(t, err)
			assert.Equal(t, 1, stats.Exemplars)

			dps := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).
				ExponentialHistogram().DataPoints()
			require.Equal(t, 2, dps.Len(), "the request produces two data points")

			attached := 0
			for i := 0; i < dps.Len(); i++ {
				attached += dps.At(i).Exemplars().Len()
			}
			assert.Equal(t, 1, attached, "the exemplars must not be copied onto both data points")
		})
	}
}

func TestDroppedHistogramExemplarDoesNotAttachToPreviousDataPoint(t *testing.T) {
	// A refused histogram has no data point, so its exemplars must not land on an earlier one.
	prwReceiver := setupMetricsReceiver(t)

	series := func(regionRef uint32, histograms []writev2.Histogram, exemplars []writev2.Exemplar) writev2.TimeSeries {
		return writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
			LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, regionRef},
			Histograms: histograms,
			Exemplars:  exemplars,
		}
	}

	// Prometheus accepts a bucket past the overflow bucket at index 1025, so the request still
	// succeeds, but no data point can hold it and the converter drops the histogram.
	pastOverflow := exemplarHistogram([]int64{1, 1})
	pastOverflow[0].PositiveSpans = []writev2.BucketSpan{{Offset: 2000, Length: 2}}

	metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
		Symbols: exemplarSymbols,
		Timeseries: []writev2.TimeSeries{
			series(8, exemplarHistogram([]int64{1, 1}), nil),
			series(9, pastOverflow, theExemplar()),
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 0, stats.Exemplars, "exemplars on a dropped histogram are not attached and not counted as written")

	dps := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).
		ExponentialHistogram().DataPoints()
	require.Equal(t, 1, dps.Len(), "only the first histogram produced a data point")
	assert.Equal(t, 0, dps.At(0).Exemplars().Len(), "a dropped histogram must not reach an earlier data point")

	// When a later TimeSeries in the same request carries a valid histogram for the dropped series,
	// its exemplar stays in the map and attaches to that later valid data point.
	metrics, stats, err = prwReceiver.translateV2(t.Context(), &writev2.Request{
		Symbols: exemplarSymbols,
		Timeseries: []writev2.TimeSeries{
			series(9, pastOverflow, theExemplar()),
			series(9, exemplarHistogram([]int64{1, 1}), nil),
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Exemplars, "exemplar is claimed by the subsequent valid histogram for the same series")
	dps = metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).
		ExponentialHistogram().DataPoints()
	require.Equal(t, 1, dps.Len())
	assert.Equal(t, 1, dps.At(0).Exemplars().Len())
}

func TestNHCBUnrepresentablePopulationIsDropped(t *testing.T) {
	// Five buckets of 2^62 sum past what a uint64 count can hold, so there is no data point that
	// both keeps the buckets and carries a count OTLP accepts. The declared count is the value
	// the sum wraps to, so only the population check can refuse it.
	prwReceiver := setupMetricsReceiver(t)

	metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
		Symbols: []string{
			"",
			"__name__", "test_metric", // 1, 2
			"job", "service-x/test", // 3, 4
			"instance", "107cn001", // 5, 6
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
				Histograms: []writev2.Histogram{{
					Count:          &writev2.Histogram_CountInt{CountInt: 1 << 62},
					Sum:            1,
					Timestamp:      1,
					Schema:         -53,
					CustomValues:   []float64{1.0, 2.0, 3.0, 4.0},
					PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 5}},
					PositiveDeltas: []int64{1 << 62, 0, 0, 0, 0},
				}},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 0, stats.Histograms)

	// The populations are summed while the histogram is validated, before the series is given a
	// resource, so the rejection leaves nothing behind.
	assert.Equal(t, 0, metrics.ResourceMetrics().Len(), "a population that cannot be represented is not published")
}

func TestMalformedNHCBIsNotTruncated(t *testing.T) {
	// The dense form is as long as the bounds, so spans and deltas that describe a different
	// shape have no translation. Reading as far as the shorter of the two and reporting what
	// that produced would drop observations the sender wrote, with a count that agrees with
	// the buckets and says nothing about what went missing. A negative range is refused for
	// the same reason: these bounds describe no bucket it could go in. Prometheus refuses these
	// shapes too, so the request fails.
	for _, tc := range []struct {
		name      string
		bounds    []float64
		spans     []writev2.BucketSpan
		deltas    []int64
		count     uint64
		negSpans  []writev2.BucketSpan
		negDeltas []int64
	}{
		{
			name:   "more buckets than the bounds allow",
			bounds: []float64{1},
			spans:  []writev2.BucketSpan{{Offset: 0, Length: 3}},
			deltas: []int64{1, 1, 1},
			count:  6,
		},
		{
			name:   "fewer deltas than the span declares",
			bounds: []float64{1, 2},
			spans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
			deltas: []int64{1},
			count:  1,
		},
		{
			name:   "offset past the last bucket",
			bounds: []float64{1},
			spans:  []writev2.BucketSpan{{Offset: 10, Length: 1}},
			deltas: []int64{5},
			count:  5,
		},
		{
			name:      "deltas for a negative range",
			bounds:    []float64{1},
			spans:     []writev2.BucketSpan{{Offset: 0, Length: 2}},
			deltas:    []int64{1, 0},
			count:     2,
			negDeltas: []int64{1},
		},
		{
			name:     "a span in the negative range",
			bounds:   []float64{1},
			spans:    []writev2.BucketSpan{{Offset: 0, Length: 2}},
			deltas:   []int64{1, 0},
			count:    2,
			negSpans: []writev2.BucketSpan{{Offset: 0, Length: 1}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{{
							Schema:         -53,
							Count:          &writev2.Histogram_CountInt{CountInt: tc.count},
							Sum:            1,
							Timestamp:      1,
							CustomValues:   tc.bounds,
							PositiveSpans:  tc.spans,
							PositiveDeltas: tc.deltas,
							NegativeSpans:  tc.negSpans,
							NegativeDeltas: tc.negDeltas,
						}},
					},
				},
			})
			require.ErrorContains(t, err, "invalid histogram for metric")
			assert.Equal(t, 0, stats.Histograms, "a histogram that was not translated is not written")
			assert.Equal(t, 0, metrics.ResourceMetrics().Len(),
				"a shape with no translation leaves nothing behind")
		})
	}
}

func TestNHCBNegativeBucketPopulationIsDropped(t *testing.T) {
	// Deltas are cumulative, so a run of them can go below zero. A bucket holds a count of
	// observations, which cannot, so the conversion to uint64 would turn one into a very large
	// population, and the data point count comes from those buckets. Prometheus refuses a
	// negative population too, so the request fails.
	for _, tc := range []struct {
		name   string
		deltas []int64
	}{
		{name: "first delta below zero", deltas: []int64{-1, 0}},
		{name: "running count falls below zero", deltas: []int64{1, -5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{{
							Count:          &writev2.Histogram_CountInt{CountInt: 1},
							Sum:            1,
							Timestamp:      1,
							Schema:         -53,
							CustomValues:   []float64{1.0},
							PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
							PositiveDeltas: tc.deltas,
						}},
					},
				},
			})
			require.ErrorContains(t, err, "invalid histogram for metric")
			assert.Equal(t, 0, stats.Histograms)
			assert.Equal(t, 0, metrics.ResourceMetrics().Len(),
				"a negative bucket population is not published")
		})
	}
}

func TestStaleCustomBucketMarkerCarriesNoPopulation(t *testing.T) {
	// A stale marker says the series stopped, so its spans and deltas describe nothing and are
	// left unread. Reading them would put observations on a data point whose count is zero, and
	// for deltas that overflow it would take the marker down with them.
	for _, tc := range []struct {
		name   string
		count  uint64
		bounds []float64
		spans  []writev2.BucketSpan
		deltas []int64
	}{
		{
			name:   "deltas that would populate the buckets",
			count:  777,
			bounds: []float64{1.0, 2.0},
			spans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
			deltas: []int64{9, 9},
		},
		{
			name:   "deltas that would overflow the count",
			count:  0,
			bounds: []float64{1, 2, 3, 4},
			spans:  []writev2.BucketSpan{{Offset: 0, Length: 5}},
			deltas: []int64{1 << 62, 0, 0, 0, 0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{{
							Schema:         -53,
							Count:          &writev2.Histogram_CountInt{CountInt: tc.count},
							Sum:            math.Float64frombits(value.StaleNaN),
							Timestamp:      1,
							CustomValues:   tc.bounds,
							PositiveSpans:  tc.spans,
							PositiveDeltas: tc.deltas,
						}},
					},
				},
			})
			require.NoError(t, err)
			require.Equal(t, 1, stats.Histograms)

			dps := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).
				Histogram().DataPoints()
			require.Equal(t, 1, dps.Len(), "the stale marker is published")
			dp := dps.At(0)
			assert.True(t, dp.Flags().NoRecordedValue())
			assert.Equal(t, uint64(0), dp.Count())
			assert.Equal(t, make([]uint64, len(tc.bounds)+1), dp.BucketCounts().AsRaw(), "the deltas are not read")
			assert.Equal(t, tc.bounds, dp.ExplicitBounds().AsRaw(), "the shape is still described")
		})
	}
}

func TestNHCBWithoutBoundsIsKept(t *testing.T) {
	// Bounds sit between buckets, so a histogram with none of them still has the bucket above the
	// last one. Prometheus produces that shape for a classic histogram whose only bucket was +Inf.
	for _, tc := range []struct {
		name     string
		count    uint64
		spans    []writev2.BucketSpan
		deltas   []int64
		expected []uint64
	}{
		{
			name:     "one observation in the implicit bucket",
			count:    1,
			spans:    []writev2.BucketSpan{{Offset: 0, Length: 1}},
			deltas:   []int64{1},
			expected: []uint64{1},
		},
		{
			name:     "no observations at all",
			expected: []uint64{0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{{
							Count:          &writev2.Histogram_CountInt{CountInt: tc.count},
							Sum:            1,
							Timestamp:      1,
							Schema:         -53,
							PositiveSpans:  tc.spans,
							PositiveDeltas: tc.deltas,
						}},
					},
				},
			})
			require.NoError(t, err)
			require.Equal(t, 1, stats.Histograms)

			dp := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).
				Histogram().DataPoints().At(0)
			assert.Empty(t, dp.ExplicitBounds().AsRaw())
			assert.Equal(t, tc.expected, dp.BucketCounts().AsRaw())
			assert.Equal(t, tc.count, dp.Count())
		})
	}
}

func TestNHCBCountComesFromTheBuckets(t *testing.T) {
	// An observation of NaN raises the Prometheus count without landing in a bucket, so the count
	// that arrives can be larger than the buckets account for. OTLP requires the two to agree.
	prwReceiver := setupMetricsReceiver(t)

	metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
		Symbols: []string{
			"",
			"__name__", "test_metric", // 1, 2
			"job", "service-x/test", // 3, 4
			"instance", "107cn001", // 5, 6
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
				Histograms: []writev2.Histogram{{
					// Three observations landed in buckets and one was NaN.
					Count:          &writev2.Histogram_CountInt{CountInt: 4},
					Sum:            math.NaN(),
					Timestamp:      1,
					Schema:         -53,
					CustomValues:   []float64{1.0},
					PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
					PositiveDeltas: []int64{1, 1},
				}},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, stats.Histograms)

	dp := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).
		Histogram().DataPoints().At(0)
	assert.Equal(t, []uint64{1, 2}, dp.BucketCounts().AsRaw())
	assert.Equal(t, uint64(3), dp.Count(), "the count is the sum of the buckets, not the 4 that arrived")
	assert.True(t, dp.HasSum() && math.IsNaN(dp.Sum()), "the NaN sum is carried through")
}

func TestTranslateV2(t *testing.T) {
	prwReceiver := setupMetricsReceiver(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	for _, tc := range []struct {
		name            string
		request         *writev2.Request
		expectError     string
		expectedMetrics pmetric.Metrics
		expectedStats   remote.WriteResponseStats
	}{
		{
			name: "missing metric name",
			request: &writev2.Request{
				Symbols: []string{"", "foo", "bar"},
				Timeseries: []writev2.TimeSeries{
					{
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "missing metric name in labels",
			expectedStats: remote.WriteResponseStats{
				Confirmed:  false,
				Samples:    0,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			name: "duplicate label",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test"},
				Timeseries: []writev2.TimeSeries{
					{
						LabelsRefs: []uint32{1, 2, 1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: `duplicate label "__name__" in labels`,
			expectedStats: remote.WriteResponseStats{
				Confirmed:  false,
				Samples:    0,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			// An empty name cannot become an OTLP attribute key, so the series is refused rather
			// than normalized. Under some labels implementations it also reads as a duplicate of
			// nothing, which is why it is checked first.
			name: "empty label name",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test", "job", "j", "v"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 0, 5},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "empty label name in labels",
			expectedStats: remote.WriteResponseStats{
				Confirmed:  false,
				Samples:    0,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			name: "UnitRef bigger than symbols length",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 3},
						LabelsRefs: []uint32{1, 2},
					},
				},
			},
			expectError: "unit ref 3 is out of bounds of symbolsTable",
		},
		{
			name: "HelpRef bigger than symbols length",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, HelpRef: 3},
						LabelsRefs: []uint32{1, 2},
					},
				},
			},
			expectError: "help ref 3 is out of bounds of symbolsTable",
		},
		{
			name: "UnitRef bigger than symbols length on target_info",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "target_info"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 3},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "unit ref 3 is out of bounds of symbolsTable",
		},
		{
			name: "HelpRef bigger than symbols length on target_info",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "target_info"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, HelpRef: 3},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "help ref 3 is out of bounds of symbolsTable",
		},
		{
			name: "invalid UTF-8 in label name",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test", "\xff\xfe", "val"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: `invalid UTF-8 in label name "\xff\xfe"`,
		},
		{
			name: "invalid UTF-8 in label name with empty value",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test", "\xff\xfe"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 0},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: `invalid UTF-8 in label name "\xff\xfe"`,
		},
		{
			name: "invalid UTF-8 in label value",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test", "job", "\xff\xfe"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: `invalid UTF-8 in value for label "job"`,
		},
		{
			name: "invalid UTF-8 in metric name",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "\xff\xfe"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: `invalid UTF-8 in value for label "__name__"`,
		},
		{
			name: "invalid UTF-8 in UnitRef",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test", "\xff\xfe"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 3},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "unit ref 3 contains invalid UTF-8",
		},
		{
			name: "invalid UTF-8 in HelpRef",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test", "\xff\xfe"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, HelpRef: 3},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "help ref 3 contains invalid UTF-8",
		},
		{
			name: "invalid UTF-8 in UnitRef on target_info",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "target_info", "\xff\xfe"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 3},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "unit ref 3 contains invalid UTF-8",
		},
		{
			name: "invalid UTF-8 in HelpRef on target_info",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "target_info", "\xff\xfe"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, HelpRef: 3},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "help ref 3 contains invalid UTF-8",
		},
		{
			name: "invalid UTF-8 at default symbol index 0",
			request: &writev2.Request{
				Symbols: []string{"\xff\xfe", "__name__", "test"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectError: "unit ref 0 contains invalid UTF-8",
		},
		{
			name: "metadata-only timeseries without samples, histograms, or exemplars",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "orphan_metric", "Orphan help", "count"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_COUNTER,
							HelpRef: 3,
							UnitRef: 4,
						},
						LabelsRefs: []uint32{1, 2},
					},
				},
			},
			expectError: `timeseries for metric "orphan_metric" must contain at least one sample, histogram, or exemplar`,
		},
		{
			name: "metadata-only target_info without samples",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "target_info", "job", "j", "instance", "i"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					},
				},
			},
			expectError: `timeseries for metric "target_info" must contain at least one sample, histogram, or exemplar`,
		},
		{
			name: "accept unspecified metric type as gauge",
			request: &writev2.Request{
				Symbols: []string{"", "__name__", "test_metric", "job", "test_job", "instance", "test_instance"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_UNSPECIFIED},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1, StartTimestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "test_job")
				attrs.PutStr("service.instance.id", "test_instance")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				metric := sm.Metrics().AppendEmpty()
				metric.SetName("test_metric")
				metric.SetUnit("")
				metric.SetDescription("")
				metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "unknown")

				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetDoubleValue(1.0)
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    1,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			name:    "valid request",
			request: writeV2RequestFixture,
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm1 := expected.ResourceMetrics().AppendEmpty()
				rmAttributes1 := rm1.Resource().Attributes()
				rmAttributes1.PutStr("service.name", "service-x/test")
				rmAttributes1.PutStr("service.instance.id", "107cn001")

				sm1 := rm1.ScopeMetrics().AppendEmpty()
				// Since we don't define the labels otel_scope_name and otel_scope_version, the default values coming from the receiver settings will be used.
				sm1.Scope().SetName("OpenTelemetry Collector")
				sm1.Scope().SetVersion("latest")
				metrics1 := sm1.Metrics().AppendEmpty()
				metrics1.SetName("test_metric1")
				metrics1.SetUnit("")
				metrics1.SetDescription("")
				metrics1.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp1 := metrics1.SetEmptyGauge().DataPoints().AppendEmpty()
				dp1.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp1.SetDoubleValue(1.0)
				dp1.Attributes().PutStr("d", "e")
				dp1.Attributes().PutStr("foo", "bar")
				dp1.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				dp2 := metrics1.Gauge().DataPoints().AppendEmpty()
				dp2.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))
				dp2.SetDoubleValue(2.0)
				dp2.Attributes().PutStr("d", "e")
				dp2.Attributes().PutStr("foo", "bar")
				dp2.SetStartTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))

				rm2 := expected.ResourceMetrics().AppendEmpty()
				rmAttributes2 := rm2.Resource().Attributes()
				rmAttributes2.PutStr("service.name", "foo")
				rmAttributes2.PutStr("service.instance.id", "bar")

				sm2 := rm2.ScopeMetrics().AppendEmpty()
				sm2.Scope().SetName("OpenTelemetry Collector")
				sm2.Scope().SetVersion("latest")
				metrics2 := sm2.Metrics().AppendEmpty()
				metrics2.SetName("test_metric1")
				metrics2.SetUnit("")
				metrics2.SetDescription("")
				metrics2.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp3 := metrics2.SetEmptyGauge().DataPoints().AppendEmpty()
				dp3.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))
				dp3.SetDoubleValue(2.0)
				dp3.Attributes().PutStr("d", "e")
				dp3.Attributes().PutStr("foo", "bar")
				dp3.SetStartTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))

				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    3,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			name: "timeseries with different scopes",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"otel_scope_name", "scope2", // 11, 12
					"otel_scope_version", "v2", // 13, 14
					"d", "e", // 15, 16
					"foo", "bar", // 17, 18
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 15, 16},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 15, 16},
						Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
					},
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 11, 12, 13, 14, 17, 18},
						Samples:    []writev2.Sample{{Value: 3, Timestamp: 3}},
					},
					{
						// NHCB histogram with scope1
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 15, 16},
						Histograms: []writev2.Histogram{
							{
								Schema:         -53,
								Count:          &writev2.Histogram_CountInt{CountInt: 4},
								Sum:            1,
								Timestamp:      1,
								CustomValues:   []float64{1.0},
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
								PositiveDeltas: []int64{1, 2},
							},
						},
					},
					{
						// Exponential histogram with scope2
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 11, 12, 13, 14, 17, 18},
						Histograms: []writev2.Histogram{
							{
								Schema:         0,
								Count:          &writev2.Histogram_CountInt{CountInt: 6},
								Sum:            1,
								Timestamp:      1,
								StartTimestamp: 150,
								ZeroThreshold:  1,
								ZeroCount:      &writev2.Histogram_ZeroCountInt{ZeroCountInt: 1},
								PositiveSpans: []writev2.BucketSpan{
									{Offset: 0, Length: 2},
								},
								PositiveDeltas: []int64{2, 2},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm1 := expected.ResourceMetrics().AppendEmpty()
				rmAttributes1 := rm1.Resource().Attributes()
				rmAttributes1.PutStr("service.name", "service-x/test")
				rmAttributes1.PutStr("service.instance.id", "107cn001")

				sm1 := rm1.ScopeMetrics().AppendEmpty()
				sm1.Scope().SetName("scope1")
				sm1.Scope().SetVersion("v1")
				metrics1 := sm1.Metrics().AppendEmpty()
				metrics1.SetName("test_metric")
				metrics1.SetUnit("")
				metrics1.SetDescription("")
				metrics1.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp1 := metrics1.SetEmptyGauge().DataPoints().AppendEmpty()
				dp1.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp1.SetDoubleValue(1.0)
				dp1.Attributes().PutStr("d", "e")

				dp2 := metrics1.Gauge().DataPoints().AppendEmpty()
				dp2.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))
				dp2.SetDoubleValue(2.0)
				dp2.Attributes().PutStr("d", "e")

				// Add NHCB histogram to scope1
				cbneMetric := sm1.Metrics().AppendEmpty()
				cbneMetric.SetName("test_metric")
				cbneMetric.SetUnit("")
				cbneMetric.SetDescription("")
				cbneMetric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")
				hist := cbneMetric.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				cbneDP := hist.DataPoints().AppendEmpty()
				cbneDP.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				cbneDP.SetCount(4)
				cbneDP.SetSum(1)
				cbneDP.ExplicitBounds().FromRaw([]float64{1.0})
				cbneDP.BucketCounts().FromRaw([]uint64{1, 3})
				cbneDP.Attributes().PutStr("d", "e")

				sm2 := rm1.ScopeMetrics().AppendEmpty()
				sm2.Scope().SetName("scope2")
				sm2.Scope().SetVersion("v2")
				metrics2 := sm2.Metrics().AppendEmpty()
				metrics2.SetName("test_metric")
				metrics2.SetUnit("")
				metrics2.SetDescription("")
				metrics2.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp3 := metrics2.SetEmptyGauge().DataPoints().AppendEmpty()
				dp3.SetTimestamp(pcommon.Timestamp(3 * int64(time.Millisecond)))
				dp3.SetDoubleValue(3.0)
				dp3.Attributes().PutStr("foo", "bar")

				// Add exponential histogram to scope2
				expMetric := sm2.Metrics().AppendEmpty()
				expMetric.SetName("test_metric")
				expMetric.SetUnit("")
				expMetric.SetDescription("")
				expMetric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")
				expHist := expMetric.SetEmptyExponentialHistogram()
				expHist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				expDP := expHist.DataPoints().AppendEmpty()
				expDP.SetStartTimestamp(pcommon.Timestamp(150 * int64(time.Millisecond)))
				expDP.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				expDP.SetCount(7) // 1 zero + 6 across the buckets
				expDP.SetSum(1)
				expDP.SetScale(0)
				expDP.SetZeroThreshold(1)
				expDP.SetZeroCount(1)
				expDP.Positive().SetOffset(-1)
				expDP.Positive().BucketCounts().FromRaw([]uint64{2, 4})
				expDP.Attributes().PutStr("foo", "bar")

				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    3,
				Histograms: 2,
				Exemplars:  0,
			},
		},
		{
			name: "separate timeseries - same labels - should be same datapointslice",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"d", "e", // 11, 12
					"foo", "bar", // 13, 14
					"f", "g", // 15, 16
					"seconds", "milliseconds", // 17, 18
					"small desc", "longer description", // 19, 20
				},
				Timeseries: []writev2.TimeSeries{
					// The only difference between ts 0 and 1 is the value assigned in the HelpRef. According to the spec
					// Ref: https://opentelemetry.io/docs/specs/otel/metrics/data-model/#opentelemetry-protocol-data-model,
					// the HelpRef(description) field is not considered an identifying property.
					// This means that if you have two metrics with the same name, unit, scope, and resource attributes but different description values, they are still considered to be the same
					// But, between them, the longer description should be used.
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 17, HelpRef: 19},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 17, HelpRef: 20},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
						Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
					},
					{
						// Unit changed, so it should be a different metric.
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 18, HelpRef: 19},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 13, 14},
						Samples:    []writev2.Sample{{Value: 3, Timestamp: 3}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm1 := expected.ResourceMetrics().AppendEmpty()
				rmAttributes1 := rm1.Resource().Attributes()
				rmAttributes1.PutStr("service.name", "service-x/test")
				rmAttributes1.PutStr("service.instance.id", "107cn001")

				sm1 := rm1.ScopeMetrics().AppendEmpty()
				sm1.Scope().SetName("scope1")
				sm1.Scope().SetVersion("v1")

				// Expected to have 2 metrics and 3 data points.
				// The first metric should have 2 data points.
				// The second metric should have 1 data point.
				metrics1 := sm1.Metrics().AppendEmpty()
				metrics1.SetName("test_metric")
				metrics1.SetUnit("s")
				metrics1.SetDescription("longer description")
				metrics1.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp1 := metrics1.SetEmptyGauge().DataPoints().AppendEmpty()
				dp1.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp1.SetDoubleValue(1.0)
				dp1.Attributes().PutStr("d", "e")

				dp2 := metrics1.Gauge().DataPoints().AppendEmpty()
				dp2.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))
				dp2.SetDoubleValue(2.0)
				dp2.Attributes().PutStr("d", "e")

				metrics2 := sm1.Metrics().AppendEmpty()
				metrics2.SetName("test_metric")
				metrics2.SetUnit("ms")
				metrics2.SetDescription("small desc")
				metrics2.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp3 := metrics2.SetEmptyGauge().DataPoints().AppendEmpty()
				dp3.SetTimestamp(pcommon.Timestamp(3 * int64(time.Millisecond)))
				dp3.SetDoubleValue(3.0)
				dp3.Attributes().PutStr("foo", "bar")

				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    3,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			name: "service with target_info metric",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"job", "production/service_a", // 1, 2
					"instance", "host1", // 3, 4
					"machine_type", "n1-standard-1", // 5, 6
					"cloud_provider", "gcp", // 7, 8
					"region", "us-central1", // 9, 10
					"datacenter", "sdc", // 11, 12
					"__name__", "normal_metric", // 13, 14
					"d", "e", // 15, 16
					"__name__", "target_info", // 17, 18
				},
				Timeseries: []writev2.TimeSeries{
					// Generating 2 metrics, one have the target_info in the name and the other is a normal gauge.
					// The target_info metric should be translated to use the resource attributes.
					// The normal_metric should be translated as usual.
					{
						// target_info metric
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 17, 18},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
					{
						// normal metric
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{13, 14, 1, 2, 3, 4, 15, 16},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()

				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")
				attrs.PutStr("machine_type", "n1-standard-1")
				attrs.PutStr("cloud_provider", "gcp")
				attrs.PutStr("region", "us-central1")
				attrs.PutStr("datacenter", "sdc")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				m := sm.Metrics().AppendEmpty()
				m.SetName("normal_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(1.0)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.Attributes().PutStr("d", "e")

				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    2,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			// The name is not empty, so the series is accepted, but nothing is left of it once the
			// scope prefix is stripped and an empty attribute key cannot be emitted.
			name: "the bare otel_scope_ prefix leaves no scope attribute",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "normal_metric", // 1, 2
					"job", "test_job", // 3, 4
					"otel_scope_", "value", // 5, 6
					"otel_scope_attr", "attr_value", // 7, 8
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()

				rm := metrics.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "test_job")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				sm.Scope().Attributes().PutStr("attr", "attr_value")

				m := sm.Metrics().AppendEmpty()
				m.SetName("normal_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(1.0)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    1,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			name: "labels with empty values are dropped",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "normal_metric", // 1, 2
					"job", "production/service_a", // 3, 4
					"instance", "host1", // 5, 6
					"empty_label", "", // 7, 8
					"label", "value", // 9, 10
					"otel_scope_name", "", // 11, 12
					"otel_scope_empty_attr", "", // 13, 14
					"otel_scope_attr", "scope_value", // 15, 16
					"__name__", "target_info", // 17, 18
					"empty_resource_label", "", // 19, 20
					"resource_label", "resource_value", // 21, 22
				},
				Timeseries: []writev2.TimeSeries{
					{
						// target_info metric: an empty label value is the same as an absent label,
						// so it must not become a resource attribute.
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{17, 18, 3, 4, 5, 6, 19, 20, 21, 22},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()

				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")
				attrs.PutStr("resource_label", "resource_value")

				sm := rm.ScopeMetrics().AppendEmpty()
				// otel_scope_name is empty, so the receiver build info is used instead.
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				sm.Scope().Attributes().PutStr("attr", "scope_value")

				m := sm.Metrics().AppendEmpty()
				m.SetName("normal_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")

				dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(1.0)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.Attributes().PutStr("label", "value")

				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    2,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			name: "exponential histogram - integer",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"attr1", "attr1", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count: &writev2.Histogram_CountInt{
									CountInt: 20,
								},
								Sum:            30,
								Timestamp:      1,
								StartTimestamp: 1,
								ZeroThreshold:  1,
								ZeroCount: &writev2.Histogram_ZeroCountInt{
									ZeroCountInt: 2,
								},
								Schema:         -4,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 1, Length: 2}, {Offset: 3, Length: 1}},
								NegativeSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 2, Length: 1}},
								PositiveDeltas: []int64{100, 244, 221},
								NegativeDeltas: []int64{1, 2},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				m := sm.Metrics().AppendEmpty()
				m.SetName("test_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyExponentialHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetScale(-4)
				dp.SetSum(30)
				dp.SetCount(1015) // 2 zero + 1009 positive + 4 negative
				dp.SetZeroCount(2)
				dp.SetZeroThreshold(1)
				dp.Positive().SetOffset(0)
				dp.Positive().BucketCounts().FromRaw([]uint64{100, 344, 0, 0, 0, 565})
				dp.Negative().BucketCounts().FromRaw([]uint64{1})
				dp.Negative().SetOffset(-1)
				dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 3})
				dp.Attributes().PutStr("attr1", "attr1")
				return metrics
			}(),
		},
		{
			name: "exponential histogram - integer with negative counts",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"attr1", "attr1", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count: &writev2.Histogram_CountInt{
									CountInt: 20,
								},
								Sum:            30,
								Timestamp:      1,
								StartTimestamp: 1,
								ZeroThreshold:  1,
								ZeroCount: &writev2.Histogram_ZeroCountInt{
									ZeroCountInt: 2,
								},
								Schema:         -4,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 1, Length: 2}, {Offset: 3, Length: 1}},
								NegativeSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 2, Length: 1}},
								PositiveDeltas: []int64{100, 244, -500},
								NegativeDeltas: []int64{1, 2},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
					},
				},
			},
			expectError: `invalid histogram for metric "test_metric": positive side: bucket number 3 has observation count of -156: histogram has a bucket whose observation count is negative`,
		},
		{
			name: "nhcb histogram - all observations outside the buckets leave a zero count and sum",
			// A histogram whose observations were all NaN has nothing in any bucket. OTLP requires
			// the sum to be zero when the count is, so both are zero.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountInt{CountInt: 48},
								Sum:            math.NaN(),
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         -53,
								CustomValues:   []float64{1.0},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				m := sm.Metrics().AppendEmpty()
				m.SetName("test_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.ExplicitBounds().FromRaw([]float64{1.0})
				dp.BucketCounts().FromRaw([]uint64{0, 0})
				dp.SetSum(0)

				return metrics
			}(),
		},
		{
			name: "exponential histogram - float carrying a stale marker is dropped",
			// A stale marker short circuits the rest of the histogram, so the flavor has to be
			// checked before it. Otherwise a float histogram is admitted whenever it happens to
			// be stale, and emits a data point the specification says to drop.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountFloat{CountFloat: 0},
								Sum:            math.Float64frombits(value.StaleNaN),
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
			expectedMetrics: pmetric.NewMetrics(),
		},
		{
			name: "nhcb histogram - float carrying a stale marker is dropped",
			// The custom bucket schema reaches the stale short circuit through a different branch.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountFloat{CountFloat: 0},
								Sum:            math.Float64frombits(value.StaleNaN),
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         -53,
								CustomValues:   []float64{1.0},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
			expectedMetrics: pmetric.NewMetrics(),
		},
		{
			name: "exponential histogram - float",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"attr1", "attr1", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count: &writev2.Histogram_CountFloat{
									CountFloat: 20,
								},
								Sum:            33.3,
								Timestamp:      1,
								StartTimestamp: 1,
								ZeroThreshold:  1,
								ZeroCount: &writev2.Histogram_ZeroCountFloat{
									ZeroCountFloat: 2,
								},
								Schema:         -4,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 1, Length: 2}, {Offset: 3, Length: 1}, {Offset: 5, Length: 1}},
								NegativeSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}},
								NegativeCounts: []float64{1},
								PositiveCounts: []float64{33, 30, 26, 100},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
					},
				},
			},
			// The float flavor is dropped by design and counted as written.
			expectedMetrics: pmetric.NewMetrics(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
		},
		{
			name: "exponential histogram - float with negative counts",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count: &writev2.Histogram_CountFloat{
									CountFloat: 20,
								},
								Sum:            33.3,
								Timestamp:      1,
								StartTimestamp: 1,
								ZeroThreshold:  1,
								ZeroCount: &writev2.Histogram_ZeroCountFloat{
									ZeroCountFloat: 2,
								},
								Schema:         -4,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 1, Length: 2}, {Offset: 3, Length: 1}, {Offset: 5, Length: 1}},
								NegativeSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}},
								NegativeCounts: []float64{1},
								// Negative bucket counts fail Prometheus validation, so the request is rejected.
								PositiveCounts: []float64{-33, 30, 26, -100},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectError: "invalid histogram for metric",
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 0,
				Exemplars:  0,
			},
			// Rejected before the resource, scope and metric are built, so nothing is emitted.
			expectedMetrics: pmetric.NewMetrics(),
		},
		{
			name: "reset hint gauge should be dropped",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								ResetHint: writev2.Histogram_RESET_HINT_GAUGE,
								Count: &writev2.Histogram_CountFloat{
									CountFloat: 20,
								},
								Sum:           33.3,
								Timestamp:     1,
								ZeroThreshold: 1,
								ZeroCount: &writev2.Histogram_ZeroCountFloat{
									ZeroCountFloat: 2,
								},
								Schema:         -4,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 1, Length: 1}},
								NegativeSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}},
								NegativeCounts: []float64{1},
								PositiveCounts: []float64{33},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  0,
			},
			expectedMetrics: pmetric.NewMetrics(), // Reset hint gauge is dropped by design and counted as written, no resources should be created
		},
		{
			name: "classic histogram - should be dropped",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"attr1", "attr1", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						// Classic histograms populate samples instead of histograms. Those should be dropped.
						Histograms: []writev2.Histogram{},
						Samples: []writev2.Sample{
							{
								Value:     1,
								Timestamp: 1,
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
					},
				},
			},
			// The sample is dropped by design, so the receiver accepts it and counts it as written.
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    1,
				Histograms: 0,
				Exemplars:  0,
			},
			expectedMetrics: pmetric.NewMetrics(), // Classic histograms should be dropped completely, no resources should be created
		},
		{
			name: "summary - should be dropped",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_SUMMARY,
						},
						Samples: []writev2.Sample{
							{
								Value:     1,
								Timestamp: 1,
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			// The sample is dropped by design, so the receiver accepts it and counts it as written.
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    1,
				Histograms: 0,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				return metrics
			}(),
		},
		{
			name: "NHCB translation",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__",
					"test_hncb_histogram",
					"job",
					"test",
					"instance",
					"localhost:8080",
					"seconds",
					"Test NHCB histogram",
				},
				Timeseries: []writev2.TimeSeries{
					{
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6}, // __name__=test_hncb_histogram, job=test, instance=localhost:8080
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Timestamp:      123456789,
								StartTimestamp: 123456000,
								Schema:         -53, // NHCB schema
								Sum:            100.5,
								Count:          &writev2.Histogram_CountInt{CountInt: 180},
								CustomValues:   []float64{1.0, 2.0, 5.0, 10.0}, // Custom bucket boundaries
								PositiveSpans: []writev2.BucketSpan{
									{Offset: 0, Length: 5}, // 5 buckets: 4 custom + 1 overflow
								},
								PositiveDeltas: []int64{10, 15, 20, 5, 0}, // Delta counts for each bucket
							},
						},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "test")
				attrs.PutStr("service.instance.id", "localhost:8080")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m1 := sm.Metrics().AppendEmpty()
				m1.SetName("test_hncb_histogram")
				m1.SetUnit("")
				m1.SetDescription("")
				m1.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")
				hist := m1.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetStartTimestamp(pcommon.Timestamp(123456000 * int64(time.Millisecond)))
				dp.SetTimestamp(pcommon.Timestamp(123456789 * int64(time.Millisecond)))
				dp.SetSum(100.5)
				dp.SetCount(180)
				dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 5.0, 10.0})
				dp.BucketCounts().FromRaw([]uint64{10, 25, 45, 50, 50})

				return metrics
			}(),
		},
		{
			name: "NHCB translation with stale NaN",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__",
					"test_hncb_histogram_stale",
					"job",
					"test",
					"instance",
					"localhost:8080",
					"seconds",
					"Test NHCB histogram with stale NaN",
				},
				Timeseries: []writev2.TimeSeries{
					{
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6}, // __name__=test_hncb_histogram_stale, job=test, instance=localhost:8080
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Timestamp:    123456789,
								Schema:       -53, // NHCB schema
								Sum:          math.Float64frombits(value.StaleNaN),
								Count:        &writev2.Histogram_CountInt{CountInt: 0},
								CustomValues: []float64{1.0, 2.0, 5.0, 10.0}, // Custom bucket boundaries
							},
						},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "test")
				attrs.PutStr("service.instance.id", "localhost:8080")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m1 := sm.Metrics().AppendEmpty()
				m1.SetName("test_hncb_histogram_stale")
				m1.SetUnit("")
				m1.SetDescription("")
				m1.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")
				hist := m1.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(123456789 * int64(time.Millisecond)))
				dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
				dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 5.0, 10.0})
				dp.BucketCounts().FromRaw([]uint64{0, 0, 0, 0, 0})

				return metrics
			}(),
		},
		{
			name: "invalid schema histogram dropped",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__",
					"test_invalid_schema_histogram",
					"job",
					"test",
					"instance",
					"localhost:8080",
				},
				Timeseries: []writev2.TimeSeries{
					{
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6}, // __name__=test_invalid_schema_histogram, job=test, instance=localhost:8080
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Timestamp: 123456789,
								Schema:    -10, // Invalid schema (outside -4 to 8 range)
								Sum:       100.5,
								Count:     &writev2.Histogram_CountInt{CountInt: 50},
								PositiveSpans: []writev2.BucketSpan{
									{Offset: 0, Length: 2},
								},
								PositiveDeltas: []int64{10, 15},
							},
							{
								Timestamp: 123456789,
								Schema:    15, // Invalid schema (outside -4 to 8 range)
								Sum:       200.5,
								Count:     &writev2.Histogram_CountInt{CountInt: 100},
								PositiveSpans: []writev2.BucketSpan{
									{Offset: 0, Length: 2},
								},
								PositiveDeltas: []int64{20, 25},
							},
						},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 0,
				Exemplars:  0,
			},
			expectedMetrics: pmetric.NewMetrics(), // When all histograms have invalid schemas, no metrics should be created
		},
		{
			name: "mixed schema histograms - NHCB and exponential",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__",
					"test_mixed_histogram",
					"job",
					"test",
					"instance",
					"localhost:8080",
					"seconds",
					"Test mixed histogram",
				},
				Timeseries: []writev2.TimeSeries{
					{
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6}, // __name__=test_mixed_histogram, job=test, instance=localhost:8080
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								// First histogram - NHCB
								Timestamp:      123456789,
								StartTimestamp: 123456000,
								Schema:         -53,
								Sum:            100.5,
								Count:          &writev2.Histogram_CountInt{CountInt: 180},
								CustomValues:   []float64{1.0, 2.0, 5.0, 10.0},
								PositiveSpans: []writev2.BucketSpan{
									{Offset: 0, Length: 5},
								},
								PositiveDeltas: []int64{10, 15, 20, 5, 0},
							},
							{
								// Second histogram - Exponential
								Timestamp:      123456790,
								StartTimestamp: 123456000,
								Schema:         -4,
								Sum:            200.0,
								Count:          &writev2.Histogram_CountInt{CountInt: 100},
								ZeroThreshold:  1.0,
								ZeroCount:      &writev2.Histogram_ZeroCountInt{ZeroCountInt: 5},
								PositiveSpans: []writev2.BucketSpan{
									{Offset: 1, Length: 2},
								},
								PositiveDeltas: []int64{30, 40},
							},
						},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 2,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "test")
				attrs.PutStr("service.instance.id", "localhost:8080")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				// First metric - NHCB (regular histogram)
				m1 := sm.Metrics().AppendEmpty()
				m1.SetName("test_mixed_histogram")
				m1.SetUnit("")
				m1.SetDescription("")
				hist1 := m1.SetEmptyHistogram()
				hist1.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp1 := hist1.DataPoints().AppendEmpty()
				dp1.SetStartTimestamp(pcommon.Timestamp(123456000 * int64(time.Millisecond)))
				dp1.SetTimestamp(pcommon.Timestamp(123456789 * int64(time.Millisecond)))
				dp1.SetSum(100.5)
				dp1.SetCount(180)
				dp1.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 5.0, 10.0})
				dp1.BucketCounts().FromRaw([]uint64{10, 25, 45, 50, 50})

				// Second metric - Exponential histogram
				m2 := sm.Metrics().AppendEmpty()
				m2.SetName("test_mixed_histogram")
				m2.SetUnit("")
				m2.SetDescription("")
				m2.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")
				hist2 := m2.SetEmptyExponentialHistogram()
				hist2.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp2 := hist2.DataPoints().AppendEmpty()
				dp2.SetStartTimestamp(pcommon.Timestamp(123456000 * int64(time.Millisecond)))
				dp2.SetTimestamp(pcommon.Timestamp(123456790 * int64(time.Millisecond)))
				dp2.SetScale(-4)
				dp2.SetSum(200.0)
				dp2.SetCount(105) // 5 zero + 100 across the buckets
				dp2.SetZeroCount(5)
				dp2.SetZeroThreshold(1.0)
				dp2.Positive().SetOffset(0)
				dp2.Positive().BucketCounts().FromRaw([]uint64{30, 70})

				return metrics
			}(),
		},
		{
			name: "unspecified histogram",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"attr1", "attr1", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{},
						Histograms: []writev2.Histogram{
							{
								Count: &writev2.Histogram_CountInt{
									CountInt: 20,
								},
								Sum:            30,
								Timestamp:      1,
								StartTimestamp: 1,
								ZeroThreshold:  1,
								ZeroCount: &writev2.Histogram_ZeroCountInt{
									ZeroCountInt: 2,
								},
								Schema:         -4,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 1, Length: 2}, {Offset: 3, Length: 1}},
								NegativeSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 2, Length: 1}},
								PositiveDeltas: []int64{100, 244, 221},
								NegativeDeltas: []int64{1, 2},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				m := sm.Metrics().AppendEmpty()
				m.SetName("test_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "unknown")

				hist := m.SetEmptyExponentialHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetScale(-4)
				dp.SetSum(30)
				dp.SetCount(1015) // 2 zero + 1009 positive + 4 negative
				dp.SetZeroCount(2)
				dp.SetZeroThreshold(1)
				dp.Positive().SetOffset(0)
				dp.Positive().BucketCounts().FromRaw([]uint64{100, 344, 0, 0, 0, 565})
				dp.Negative().BucketCounts().FromRaw([]uint64{1})
				dp.Negative().SetOffset(-1)
				dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 3})
				dp.Attributes().PutStr("attr1", "attr1")
				return metrics
			}(),
		},
		{
			name: "unspecified nhcb",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_hncb_histogram", // 1,2
					"job", "test", // 3, 4
					"instance", "localhost:8080", // 5, 6
					"seconds", "Test NHCB histogram", // 7, 8
				},
				Timeseries: []writev2.TimeSeries{
					{
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Metadata:   writev2.Metadata{},
						Histograms: []writev2.Histogram{
							{
								Timestamp:      123456789,
								StartTimestamp: 123456000,
								Schema:         -53, // NHCB schema
								Sum:            100.5,
								Count:          &writev2.Histogram_CountInt{CountInt: 180},
								CustomValues:   []float64{1.0, 2.0, 5.0, 10.0}, // Custom bucket boundaries
								PositiveSpans: []writev2.BucketSpan{
									{Offset: 0, Length: 5}, // 5 buckets: 4 custom + 1 overflow
								},
								PositiveDeltas: []int64{10, 15, 20, 5, 0}, // Delta counts for each bucket
							},
						},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "test")
				attrs.PutStr("service.instance.id", "localhost:8080")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m1 := sm.Metrics().AppendEmpty()
				m1.SetName("test_hncb_histogram")
				m1.SetUnit("")
				m1.SetDescription("")
				m1.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "unknown")
				hist := m1.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetStartTimestamp(pcommon.Timestamp(123456000 * int64(time.Millisecond)))
				dp.SetTimestamp(pcommon.Timestamp(123456789 * int64(time.Millisecond)))
				dp.SetSum(100.5)
				dp.SetCount(180)
				dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 5.0, 10.0})
				dp.BucketCounts().FromRaw([]uint64{10, 25, 45, 50, 50})

				return metrics
			}(),
		},
		{
			name: "histogram metric with exemplar",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"job", "production/service_a", // 1,2
					"instance", "host1", // 3,4
					"__name__", "request_duration_ms", // 5,6
					"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7,8
					"span_id", "00f067aa0ba902b7", // 9,10,
					"4bf92f3577b34da6a3ce929d0e0e4740", "fff067aa0ba902b7", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Histograms: []writev2.Histogram{
							{
								Schema:         -53,
								Count:          &writev2.Histogram_CountInt{CountInt: 4},
								Sum:            1,
								Timestamp:      1,
								CustomValues:   []float64{1.0},
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
								PositiveDeltas: []int64{1, 2},
							},
						},
					},
					// We're sending exemplars disconnected from histograms because
					// remote-write 2.0 emits exemplars independently of histogram samples.
					// See https://github.com/prometheus/prometheus/issues/17857.
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Exemplars: []writev2.Exemplar{
							{
								Value:     1.0,
								Timestamp: 1,
								LabelsRefs: []uint32{
									7, 8, // trace_id
									9, 10, // span_id
								},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				m := sm.Metrics().AppendEmpty()
				m.SetName("request_duration_ms")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetCount(4)
				dp.SetSum(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				ex := dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(1.0)
				ex.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				traceID, _ := hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e4736")
				var tid [16]byte
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				spanID, _ := hex.DecodeString("00f067aa0ba902b7")
				var sid [8]byte
				copy(sid[:], spanID)
				ex.SetSpanID(pcommon.SpanID(sid))

				// Bucket counts from PositiveDeltas
				dp.BucketCounts().Append(1)
				dp.BucketCounts().Append(3)
				// Custom boundaries
				dp.ExplicitBounds().Append(1.0) // matches CustomValues
				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  1,
			},
		},
		{
			name: "exponential histogram - stale NaN sum",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Sum:            math.Float64frombits(value.StaleNaN),
								Timestamp:      1,
								StartTimestamp: 1,
								ZeroThreshold:  1,
								Schema:         -4,
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				m := sm.Metrics().AppendEmpty()
				m.SetName("test_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyExponentialHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetScale(-4)
				dp.SetZeroThreshold(1)
				dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))

				return metrics
			}(),
		},
		{
			name: "exponential histogram - stale NaN sum ignores its spans",
			// The remaining fields of a stale marker are ignored, so spans that would otherwise
			// be rejected must neither drop the marker nor be walked. These span lengths do not
			// match the deltas, which is exactly the shape that must not reach the converter.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Sum:            math.Float64frombits(value.StaleNaN),
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 3}},
								PositiveDeltas: []int64{1, 2},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				m := sm.Metrics().AppendEmpty()
				m.SetName("test_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyExponentialHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetScale(0)
				dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))

				return metrics
			}(),
		},
		{
			name: "exponential histogram - overflow buckets dropped",
			// Bucket 1024 is the last one mapping to a finite OTLP bucket at scale 0, so it is kept.
			// Bucket 1025 is the Prometheus overflow bucket: it covers values past the IEEE float
			// range, and the compatibility specification requires it to be dropped and left out of
			// the count.
			// The original count was 50. Bucket 1024 has count 10, bucket 1025 has count 30 (10 + 20).
			// The total count is updated to 50 - 30 = 20.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count: &writev2.Histogram_CountInt{
									CountInt: 50,
								},
								Sum:            100,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 1024, Length: 2}},
								PositiveDeltas: []int64{10, 20},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 1,
				Exemplars:  0,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				m := sm.Metrics().AppendEmpty()
				m.SetName("test_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyExponentialHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetScale(0)
				dp.SetSum(100)
				dp.SetCount(10) // recomputed from the one retained bucket

				dp.Positive().SetOffset(1023)
				dp.Positive().BucketCounts().FromRaw([]uint64{10})

				return metrics
			}(),
		},
		{
			name: "exponential histogram - float overflow buckets are dropped with the histogram",
			// The integer twin of this case keeps bucket 1024 and drops the overflow bucket. The
			// float flavor is turned away before any of that, so nothing is emitted at all.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountFloat{CountFloat: 50},
								Sum:            100,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 1024, Length: 2}},
								PositiveCounts: []float64{10, 30},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
			expectedMetrics: pmetric.NewMetrics(),
		},
		{
			name: "exponential histogram - malformed negative spans fail the request",
			// Both ranges are validated. The positive one is well formed here, so this is the
			// only shape that reaches the negative range's error path.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountInt{CountInt: 3},
								Sum:            6,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
								PositiveDeltas: []int64{1, 1},
								// Three buckets promised, two values sent.
								NegativeSpans:  []writev2.BucketSpan{{Offset: 0, Length: 3}},
								NegativeDeltas: []int64{1, 0},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectError: `invalid histogram for metric "test_metric": negative side: spans need 3 buckets, have 2 buckets: histogram spans specify different number of buckets than provided`,
		},
		{
			name: "exponential histogram - trailing empty span is not materialized",
			// A trailing span of length 0 carries an offset but no bucket, so it must not
			// widen the dense representation.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountInt{CountInt: 4},
								Sum:            6,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}, {Offset: 100_000_000, Length: 0}},
								PositiveDeltas: []int64{1, 2},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				m := sm.Metrics().AppendEmpty()
				m.SetName("test_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyExponentialHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetScale(0)
				dp.SetSum(6)
				dp.SetCount(4)

				dp.Positive().SetOffset(-1)
				dp.Positive().BucketCounts().FromRaw([]uint64{1, 3})

				return metrics
			}(),
		},
		{
			name: "exponential histogram - leading empty span keeps its offset",
			// A span of length 0 produces no bucket, but its offset still shifts the spans
			// after it, so the single bucket lands on index -10 + 3 = -7.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountInt{CountInt: 5},
								Sum:            10,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: -10, Length: 0}, {Offset: 3, Length: 1}},
								PositiveDeltas: []int64{5},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "service-x/test")
				attrs.PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("scope1")
				sm.Scope().SetVersion("v1")

				m := sm.Metrics().AppendEmpty()
				m.SetName("test_metric")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyExponentialHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetScale(0)
				dp.SetSum(10)
				dp.SetCount(5)

				dp.Positive().SetOffset(-8)
				dp.Positive().BucketCounts().FromRaw([]uint64{5})

				return metrics
			}(),
		},
		{
			name: "exponential histogram - bucket past the overflow bucket is dropped",
			// Only index 1025 is the +Inf overflow bucket at scale 0. Bucket 100000001 is past it,
			// which the specification forbids, so the whole histogram is treated as malformed.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountInt{CountInt: 50},
								Sum:            100,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 100_000_000, Length: 1}},
								PositiveDeltas: []int64{10, 20},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed: true,
			},
			expectedMetrics: pmetric.NewMetrics(),
		},
		{
			name: "exponential histogram - spans expanding past the bucket limit are dropped",
			// Buckets 0 and 16384 are both within the schema 8 limit, but expanding them into a
			// dense range needs 16385 buckets, one more than maxExponentialHistogramBuckets.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountInt{CountInt: 2},
								Sum:            2,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         8,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 16383, Length: 1}},
								PositiveDeltas: []int64{1, 0},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed: true,
			},
			expectedMetrics: pmetric.NewMetrics(),
		},
		{
			name: "exponential histogram - float spans expanding past the bucket limit are dropped",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountFloat{CountFloat: 2},
								Sum:            2,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         8,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 16383, Length: 1}},
								PositiveCounts: []float64{1, 1},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
			expectedMetrics: pmetric.NewMetrics(),
		},
		{
			name: "exponential histogram - negative offset after the first span fails the request",
			// Prometheus only allows the first span of a list to move backwards.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountInt{CountInt: 2},
								Sum:            2,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: -1, Length: 1}},
								PositiveDeltas: []int64{1, 0},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectError: `invalid histogram for metric "test_metric": positive side: span number 2 with offset -1: histogram has a span whose offset is negative`,
		},
		{
			name: "exponential histogram - spans longer than the bucket values fail the request",
			// The span promises three buckets and the histogram carries two deltas, so the
			// third bucket has no value to read.
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "scope1", // 7, 8
					"otel_scope_version", "v1", // 9, 10
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						Histograms: []writev2.Histogram{
							{
								Count:          &writev2.Histogram_CountInt{CountInt: 3},
								Sum:            3,
								Timestamp:      1,
								StartTimestamp: 1,
								Schema:         0,
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 3}},
								PositiveDeltas: []int64{1, 2},
							},
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
					},
				},
			},
			expectError: `invalid histogram for metric "test_metric": positive side: spans need 3 buckets, have 2 buckets: histogram spans specify different number of buckets than provided`,
		},
		{
			name: "multiple histogram metrics with exemplars",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"job", "production/service_a", // 1,2
					"instance", "host1", // 3,4
					"__name__", "request_duration_ms", // 5,6
					"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7,8
					"span_id", "00f067aa0ba902b7", // 9,10,
					"4bf92f3577b34da6a3ce929d0e0e4740", "fff067aa0ba902b7", // 11, 12
					"latency_ms", // 13
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Histograms: []writev2.Histogram{
							{
								Schema:         -53,
								Count:          &writev2.Histogram_CountInt{CountInt: 4},
								Sum:            1,
								Timestamp:      1,
								CustomValues:   []float64{1.0},
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
								PositiveDeltas: []int64{1, 2},
							},
						},
					},
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						LabelsRefs: []uint32{
							5, 13, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Histograms: []writev2.Histogram{
							{
								Schema:         -53,
								Count:          &writev2.Histogram_CountInt{CountInt: 4},
								Sum:            1,
								Timestamp:      1,
								CustomValues:   []float64{1.0},
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
								PositiveDeltas: []int64{1, 2},
							},
						},
					},
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Exemplars: []writev2.Exemplar{
							{
								Value:     1.0,
								Timestamp: 1,
								LabelsRefs: []uint32{
									7, 8, // trace_id
									9, 10, // span_id
								},
							},
						},
					},
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
						},
						LabelsRefs: []uint32{
							5, 13, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Exemplars: []writev2.Exemplar{
							{
								Value:     1.0,
								Timestamp: 1,
								LabelsRefs: []uint32{
									7, 11, // trace_id
									9, 12, // span_id
								},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				m := sm.Metrics().AppendEmpty()
				m.SetName("request_duration_ms")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist := m.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp := hist.DataPoints().AppendEmpty()
				dp.SetCount(4)
				dp.SetSum(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				ex := dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(1.0)
				ex.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				traceID, _ := hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e4736")
				var tid [16]byte
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				spanID, _ := hex.DecodeString("00f067aa0ba902b7")
				var sid [8]byte
				copy(sid[:], spanID)
				ex.SetSpanID(pcommon.SpanID(sid))

				// Bucket counts from PositiveDeltas
				dp.BucketCounts().Append(1)
				dp.BucketCounts().Append(3)
				// Custom boundaries
				dp.ExplicitBounds().Append(1.0) // matches CustomValues

				m = sm.Metrics().AppendEmpty()
				m.SetName("latency_ms")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")

				hist = m.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

				dp = hist.DataPoints().AppendEmpty()
				dp.SetCount(4)
				dp.SetSum(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				ex = dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(1.0)
				ex.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				traceID, _ = hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e4740")
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				spanID, _ = hex.DecodeString("fff067aa0ba902b7")
				copy(sid[:], spanID)
				ex.SetSpanID(pcommon.SpanID(sid))

				// Bucket counts from PositiveDeltas
				dp.BucketCounts().Append(1)
				dp.BucketCounts().Append(3)
				// Custom boundaries
				dp.ExplicitBounds().Append(1.0) // matches CustomValues

				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    0,
				Histograms: 2,
				Exemplars:  2,
			},
		},
		{
			name: "counter metric with exemplar",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"job", "production/service_a", // 1,2
					"instance", "host1", // 3,4
					"__name__", "request_duration_ms", // 5,6
					"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7,8
					"span_id", "00f067aa0ba902b7", // 9,10,
					"4bf92f3577b34da6a3ce929d0e0e4740", "fff067aa0ba902b7", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Samples: []writev2.Sample{
							{
								Value:     1,
								Timestamp: 1,
							},
						},
					},
					// We're sending exemplars disconnected from counters because
					// remote-write 2.0 emits exemplars independently of counter samples.
					// See https://github.com/prometheus/prometheus/issues/17857.
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Exemplars: []writev2.Exemplar{
							{
								Value:     1.0,
								Timestamp: 1,
								LabelsRefs: []uint32{
									7, 8, // trace_id
									9, 10, // span_id
								},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				m := sm.Metrics().AppendEmpty()
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "counter")

				m.SetName("request_duration_ms")
				m.SetUnit("")
				m.SetDescription("")

				sum := m.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)

				dp := sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				ex := dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(1.0)
				ex.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				traceID, _ := hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e4736")
				var tid [16]byte
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				spanID, _ := hex.DecodeString("00f067aa0ba902b7")
				var sid [8]byte
				copy(sid[:], spanID)
				ex.SetSpanID(pcommon.SpanID(sid))

				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Samples:   1,
				Exemplars: 1,
				Confirmed: true,
			},
		},
		{
			// The exemplar label name resolves to symbol 0, the empty string the symbol table
			// starts with, so the name is empty without the series itself being malformed. Only
			// the attribute that label would become is unusable, so the exemplar is kept and the
			// label dropped.
			name: "exemplar label with an empty name is dropped",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "request_duration_ms", // 1,2
					"job", "production/service_a", // 3,4
					"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 5,6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							1, 2, // __name__
							3, 4, // job
						},
						Samples: []writev2.Sample{
							{
								Value:     1,
								Timestamp: 1,
							},
						},
						Exemplars: []writev2.Exemplar{
							{
								Value:     1.5,
								Timestamp: 1,
								LabelsRefs: []uint32{
									5, 6, // trace_id
									0, 2, // an empty name, carrying the metric name as its value
								},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				m := sm.Metrics().AppendEmpty()
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "counter")
				m.SetName("request_duration_ms")
				m.SetUnit("")
				m.SetDescription("")

				sum := m.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)

				dp := sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				// No filtered attributes: the label with the empty name has nowhere to go.
				ex := dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(1.5)
				ex.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				traceID, _ := hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e4736")
				var tid [16]byte
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Samples:   1,
				Exemplars: 1,
				Confirmed: true,
			},
		},
		{
			name: "counter metric with exemplar, multiple data points",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"job", "production/service_a", // 1,2
					"instance", "host1", // 3,4
					"__name__", "request_duration_ms", // 5,6
					"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7,8
					"span_id", "00f067aa0ba902b7", // 9,10,
					"4bf92f3577b34da6a3ce929d0e0e4740", "fff067aa0ba902b7", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Samples: []writev2.Sample{
							{
								Value:     1,
								Timestamp: 1,
							},
							{
								Value:     2,
								Timestamp: 2,
							},
						},
					},
					// We're sending exemplars disconnected from counters because
					// remote-write 2.0 emits exemplars independently of counter samples.
					// See https://github.com/prometheus/prometheus/issues/17857.
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Exemplars: []writev2.Exemplar{
							{
								Value:     1.0,
								Timestamp: 1,
								LabelsRefs: []uint32{
									7, 8, // trace_id
									9, 10, // span_id
								},
							},
							{
								Value:     2.0,
								Timestamp: 2,
								LabelsRefs: []uint32{
									7, 8, // trace_id
									9, 10, // span_id
								},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				m := sm.Metrics().AppendEmpty()
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "counter")

				m.SetName("request_duration_ms")
				m.SetUnit("")
				m.SetDescription("")

				sum := m.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)

				dp := sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				ex := dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(1.0)
				ex.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				traceID, _ := hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e4736")
				var tid [16]byte
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				spanID, _ := hex.DecodeString("00f067aa0ba902b7")
				var sid [8]byte
				copy(sid[:], spanID)
				ex.SetSpanID(pcommon.SpanID(sid))

				// 2nd exemplar
				ex = dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(2.0)
				ex.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))

				traceID, _ = hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e4736")
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				spanID, _ = hex.DecodeString("00f067aa0ba902b7")
				copy(sid[:], spanID)
				ex.SetSpanID(pcommon.SpanID(sid))

				dp = sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(2)
				dp.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))
				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Exemplars: 2,
				Samples:   2,
				Confirmed: true,
			},
		},
		{
			name: "unit word conversion - bytes to By",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "disk_read", // 1, 2
					"job", "test_job", // 3, 4
					"instance", "test_instance", // 5, 6
					"bytes", // 7
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER, UnitRef: 7},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Samples:    []writev2.Sample{{Value: 512, Timestamp: 1, StartTimestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "test_job")
				rm.Resource().Attributes().PutStr("service.instance.id", "test_instance")
				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m := sm.Metrics().AppendEmpty()
				m.SetName("disk_read")
				m.SetUnit("By")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "counter")
				sum := m.SetEmptySum()
				sum.SetIsMonotonic(true)
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(512)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed: true,
				Samples:   1,
			},
		},
		{
			name: "unit word conversion - bytes_per_second rate to By/s",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "network_throughput", // 1, 2
					"job", "test_job", // 3, 4
					"instance", "test_instance", // 5, 6
					"bytes_per_second", // 7
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 7},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Samples:    []writev2.Sample{{Value: 1024, Timestamp: 1, StartTimestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "test_job")
				rm.Resource().Attributes().PutStr("service.instance.id", "test_instance")
				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m := sm.Metrics().AppendEmpty()
				m.SetName("network_throughput")
				m.SetUnit("By/s")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")
				dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(1024)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed: true,
				Samples:   1,
			},
		},
		{
			name: "unit word conversion - meters_per_second rate to m/s",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "velocity", // 1, 2
					"job", "test_job", // 3, 4
					"instance", "test_instance", // 5, 6
					"meters_per_second", // 7
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 7},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Samples:    []writev2.Sample{{Value: 30, Timestamp: 1, StartTimestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "test_job")
				rm.Resource().Attributes().PutStr("service.instance.id", "test_instance")
				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m := sm.Metrics().AppendEmpty()
				m.SetName("velocity")
				m.SetUnit("m/s")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")
				dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(30)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed: true,
				Samples:   1,
			},
		},
		{
			name: "unit word conversion - unknown unit passes through unchanged",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "custom_metric", // 1, 2
					"job", "test_job", // 3, 4
					"instance", "test_instance", // 5, 6
					"widgets", // 7 - unknown unit, not in the wordToUCUM map
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 7},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Samples:    []writev2.Sample{{Value: 42, Timestamp: 1, StartTimestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "test_job")
				rm.Resource().Attributes().PutStr("service.instance.id", "test_instance")
				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m := sm.Metrics().AppendEmpty()
				m.SetName("custom_metric")
				m.SetUnit("widgets")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")
				dp := m.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetDoubleValue(42)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed: true,
				Samples:   1,
			},
		},
		{
			name: "unit word conversion - histogram with seconds unit to s",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "request_duration", // 1, 2
					"job", "test_job", // 3, 4
					"instance", "test_instance", // 5, 6
					"seconds", // 7
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type:    writev2.Metadata_METRIC_TYPE_HISTOGRAM,
							UnitRef: 7,
						},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{
							{
								Schema:         -53,
								Count:          &writev2.Histogram_CountInt{CountInt: 26},
								Sum:            5.0,
								Timestamp:      1,
								StartTimestamp: 1,
								CustomValues:   []float64{0.1, 0.5, 1.0},
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 4}},
								PositiveDeltas: []int64{2, 3, 4, 1},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "test_job")
				rm.Resource().Attributes().PutStr("service.instance.id", "test_instance")
				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m := sm.Metrics().AppendEmpty()
				m.SetName("request_duration")
				m.SetUnit("s")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")
				hist := m.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := hist.DataPoints().AppendEmpty()
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetCount(26)
				dp.SetSum(5.0)
				dp.ExplicitBounds().FromRaw([]float64{0.1, 0.5, 1.0})
				dp.BucketCounts().FromRaw([]uint64{2, 5, 9, 10})
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Histograms: 1,
			},
		},
		{
			name: "multiple counter metrics with exemplar",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"job", "production/service_a", // 1,2
					"instance", "host1", // 3,4
					"__name__", "request_duration_ms", // 5,6
					"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7,8
					"span_id", "00f067aa0ba902b7", // 9,10,
					"4bf92f3577b34da6a3ce929d0e0e4740", "fff067aa0ba902b7", // 11, 12
					"latency_ms",                                           // 13
					"4bf92f3577b34da6a3ce929d0e0e47ab", "fff067aa0ba902ff", // 14, 15
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Samples: []writev2.Sample{
							{
								Value:     1,
								Timestamp: 1,
							},
						},
					},
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							5, 13, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Samples: []writev2.Sample{
							{
								Value:     2,
								Timestamp: 1,
							},
						},
					},
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							5, 6, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Exemplars: []writev2.Exemplar{
							{
								Value:     1.0,
								Timestamp: 1,
								LabelsRefs: []uint32{
									7, 8, // trace_id
									9, 10, // span_id
								},
							},
						},
					},
					{
						Metadata: writev2.Metadata{
							Type: writev2.Metadata_METRIC_TYPE_COUNTER,
						},
						LabelsRefs: []uint32{
							5, 13, // __name__
							1, 2, // job
							3, 4, // instance
						},
						Exemplars: []writev2.Exemplar{
							{
								Value:     1.0,
								Timestamp: 1,
								LabelsRefs: []uint32{
									7, 14, // trace_id
									9, 15, // span_id
								},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				m := sm.Metrics().AppendEmpty()
				m.SetName("request_duration_ms")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "counter")

				sum := m.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)

				dp := sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				ex := dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(1.0)
				ex.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				traceID, _ := hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e4736")
				var tid [16]byte
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				spanID, _ := hex.DecodeString("00f067aa0ba902b7")
				var sid [8]byte
				copy(sid[:], spanID)
				ex.SetSpanID(pcommon.SpanID(sid))

				m = sm.Metrics().AppendEmpty()
				m.SetName("latency_ms")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "counter")

				sum = m.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)

				dp = sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(2)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				ex = dp.Exemplars().AppendEmpty()
				ex.SetDoubleValue(1.0)
				ex.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))

				traceID, _ = hex.DecodeString("4bf92f3577b34da6a3ce929d0e0e47ab")
				copy(tid[:], traceID)
				ex.SetTraceID(pcommon.TraceID(tid))

				spanID, _ = hex.DecodeString("fff067aa0ba902ff")
				copy(sid[:], spanID)
				ex.SetSpanID(pcommon.SpanID(sid))

				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Exemplars: 2,
				Samples:   2,
				Confirmed: true,
			},
		},
		{
			// Regression test: exemplars from different label-set variants of the
			// same counter must be attached to their matching datapoint, not At(0).
			name: "counter metric with exemplars for multiple label-set variants",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"job", "production/service_a", // 1, 2
					"instance", "host1", // 3, 4
					"__name__", "http_requests_total", // 5, 6
					"status", "200", "500", // 7, 8, 9
					"trace_id", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", // 10, 11
					"span_id", "aaaaaaaaaaaaaaaa", // 12, 13
					"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", // 14, oversized on purpose
					"bbbbbbbbbbbbbbbb", // 15
				},
				Timeseries: []writev2.TimeSeries{
					{
						// samples for status=200
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
						LabelsRefs: []uint32{5, 6, 1, 2, 3, 4, 7, 8},
						Samples:    []writev2.Sample{{Value: 100, Timestamp: 1}},
					},
					{
						// samples for status=500
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
						LabelsRefs: []uint32{5, 6, 1, 2, 3, 4, 7, 9},
						Samples:    []writev2.Sample{{Value: 5, Timestamp: 1}},
					},
					{
						// disconnected exemplar for status=200
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
						LabelsRefs: []uint32{5, 6, 1, 2, 3, 4, 7, 8},
						Exemplars: []writev2.Exemplar{{
							Value:      100,
							Timestamp:  1,
							LabelsRefs: []uint32{10, 11, 12, 13},
						}},
					},
					{
						// disconnected exemplar for status=500
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
						LabelsRefs: []uint32{5, 6, 1, 2, 3, 4, 7, 9},
						Exemplars: []writev2.Exemplar{{
							Value:      5,
							Timestamp:  1,
							LabelsRefs: []uint32{10, 14, 12, 15},
						}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "production/service_a")
				rm.Resource().Attributes().PutStr("service.instance.id", "host1")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")

				m := sm.Metrics().AppendEmpty()
				m.SetName("http_requests_total")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "counter")
				sum := m.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)

				// datapoint for status=200 must get only trace-A
				dp200 := sum.DataPoints().AppendEmpty()
				dp200.SetDoubleValue(100)
				dp200.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp200.Attributes().PutStr("status", "200")
				ex200 := dp200.Exemplars().AppendEmpty()
				ex200.SetDoubleValue(100)
				ex200.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				traceA, _ := hex.DecodeString("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
				var tidA [16]byte
				copy(tidA[:], traceA)
				ex200.SetTraceID(pcommon.TraceID(tidA))
				spanA, _ := hex.DecodeString("aaaaaaaaaaaaaaaa")
				var sidA [8]byte
				copy(sidA[:], spanA)
				ex200.SetSpanID(pcommon.SpanID(sidA))

				// datapoint for status=500 must get only trace-B
				dp500 := sum.DataPoints().AppendEmpty()
				dp500.SetDoubleValue(5)
				dp500.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp500.Attributes().PutStr("status", "500")
				ex500 := dp500.Exemplars().AppendEmpty()
				ex500.SetDoubleValue(5)
				ex500.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				// trace-B is 48 characters, which is not a valid trace ID: it must be
				// kept as a filtered attribute instead of being truncated into the
				// exemplar. The span ID alongside it is valid and is still converted.
				ex500.FilteredAttributes().PutStr("trace_id", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
				spanB, _ := hex.DecodeString("bbbbbbbbbbbbbbbb")
				var sidB [8]byte
				copy(sidB[:], spanB)
				ex500.SetSpanID(pcommon.SpanID(sidB))

				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Exemplars: 2,
				Samples:   2,
				Confirmed: true,
			},
		},
		{
			name: "service with only target_info metric",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"job", "production/service_a", // 1, 2
					"instance", "host1", // 3, 4
					"machine_type", "n1-standard-1", // 5, 6
					"cloud_provider", "gcp", // 7, 8
					"region", "us-central1", // 9, 10
					"datacenter", "sdc", // 11, 12
					"__name__", "target_info", // 13, 14
				},
				Timeseries: []writev2.TimeSeries{
					{
						// target_info metric
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")
				attrs.PutStr("machine_type", "n1-standard-1")
				attrs.PutStr("cloud_provider", "gcp")
				attrs.PutStr("region", "us-central1")
				attrs.PutStr("datacenter", "sdc")
				return metrics
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    1,
				Histograms: 0,
				Exemplars:  0,
			},
		},
		{
			// otel_scope_schema_url must be set as the schema URL on the ScopeMetrics,
			// not appear as a metric data point attribute.
			name: "otel_scope_schema_url sets scope schema URL",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "myscope", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"otel_scope_schema_url", "https://example.com/schema/v1", // 11, 12
					"extra_attr", "extra_value", // 13, 14
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "service-x/test")
				rm.Resource().Attributes().PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("myscope")
				sm.Scope().SetVersion("v1")
				sm.SetSchemaUrl("https://example.com/schema/v1")

				metric := sm.Metrics().AppendEmpty()
				metric.SetName("test_metric")
				metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetDoubleValue(1.0)
				dp.Attributes().PutStr("extra_attr", "extra_value")
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{Confirmed: true, Samples: 1},
		},
		{
			// Labels with otel_scope_ prefix other than name/version/schema_url must become
			// scope attributes (with the prefix stripped) and must NOT appear as metric point attributes.
			name: "otel_scope_* extra labels become scope attributes",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "myscope", // 7, 8
					"otel_scope_version", "v1", // 9, 10
					"otel_scope_foo", "bar", // 11, 12  → scope attr "foo"="bar"
					"regular_attr", "regular_value", // 13, 14
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "service-x/test")
				rm.Resource().Attributes().PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("myscope")
				sm.Scope().SetVersion("v1")
				sm.Scope().Attributes().PutStr("foo", "bar")

				metric := sm.Metrics().AppendEmpty()
				metric.SetName("test_metric")
				metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")
				dp := metric.SetEmptyGauge().DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetDoubleValue(1.0)
				dp.Attributes().PutStr("regular_attr", "regular_value")
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{Confirmed: true, Samples: 1},
		},
		{
			// All otel_scope_* label variants together (name, version, schema_url, extra attr).
			name: "all otel_scope_* labels handled correctly for NHCB histogram",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_hist", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"otel_scope_name", "histscope", // 7, 8
					"otel_scope_version", "v2", // 9, 10
					"otel_scope_schema_url", "https://example.com/schema/v2", // 11, 12
					"otel_scope_lib", "mylib", // 13, 14  → scope attr "lib"="mylib"
					"dp_attr", "dp_value", // 15, 16
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
						Histograms: []writev2.Histogram{
							{
								Schema:         -53, // NHCB
								Count:          &writev2.Histogram_CountInt{CountInt: 3},
								Sum:            3.0,
								Timestamp:      1000,
								CustomValues:   []float64{1.0},
								PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
								PositiveDeltas: []int64{1, 1},
							},
						},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "service-x/test")
				rm.Resource().Attributes().PutStr("service.instance.id", "107cn001")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("histscope")
				sm.Scope().SetVersion("v2")
				sm.SetSchemaUrl("https://example.com/schema/v2")
				sm.Scope().Attributes().PutStr("lib", "mylib")

				metric := sm.Metrics().AppendEmpty()
				metric.SetName("test_hist")
				metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")
				hist := metric.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := hist.DataPoints().AppendEmpty()
				dp.SetTimestamp(pcommon.Timestamp(1000 * int64(time.Millisecond)))
				dp.SetSum(3.0)
				dp.SetCount(3)
				dp.ExplicitBounds().FromRaw([]float64{1.0})
				dp.BucketCounts().FromRaw([]uint64{1, 2})
				dp.Attributes().PutStr("dp_attr", "dp_value")
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{Confirmed: true, Histograms: 1},
		},
		{
			name: "info metric - converted to non-monotonic sum",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "build_info", // 1, 2
					"job", "test_job", // 3, 4
					"instance", "test_instance", // 5, 6
					"version", "v1.0.0", // 7, 8
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_INFO},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1, StartTimestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "test_job")
				rm.Resource().Attributes().PutStr("service.instance.id", "test_instance")
				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m := sm.Metrics().AppendEmpty()
				m.SetName("build_info")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "info")
				sum := m.SetEmptySum()
				sum.SetIsMonotonic(false)
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.Attributes().PutStr("version", "v1.0.0")
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed: true,
				Samples:   1,
			},
		},
		{
			name: "stateset metric - converted to non-monotonic sum",
			request: &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "my_feature_flag", // 1, 2
					"job", "test_job", // 3, 4
					"instance", "test_instance", // 5, 6
					"my_feature_flag", "enabled", // 7, 8
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_STATESET},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1, StartTimestamp: 1}},
					},
				},
			},
			expectedMetrics: func() pmetric.Metrics {
				expected := pmetric.NewMetrics()
				rm := expected.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("service.name", "test_job")
				rm.Resource().Attributes().PutStr("service.instance.id", "test_instance")
				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m := sm.Metrics().AppendEmpty()
				m.SetName("my_feature_flag")
				m.SetUnit("")
				m.SetDescription("")
				m.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "stateset")
				sum := m.SetEmptySum()
				sum.SetIsMonotonic(false)
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				dp := sum.DataPoints().AppendEmpty()
				dp.SetDoubleValue(1)
				dp.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.SetStartTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
				dp.Attributes().PutStr("my_feature_flag", "enabled")
				return expected
			}(),
			expectedStats: remote.WriteResponseStats{
				Confirmed: true,
				Samples:   1,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// since we are using the rmCache to store values across requests, we need to clear it after each test, otherwise it will affect the next test
			prwReceiver.rmCache.Purge()
			metrics, stats, err := prwReceiver.translateV2(ctx, tc.request)
			if tc.expectError != "" {
				assert.ErrorContains(t, err, tc.expectError)
				return
			}

			assert.NoError(t, err)
			assert.NoError(t, pmetrictest.CompareMetrics(tc.expectedMetrics, metrics))
			assertExponentialHistogramInvariants(t, metrics)
			assert.Equal(t, tc.expectedStats, stats)
			assert.Equal(t, buildMetaDataMapByID(tc.expectedMetrics), buildMetaDataMapByID(metrics))
		})
	}
}

func TestRefusedTargetInfoIsNotCountedAsWritten(t *testing.T) {
	// target_info produces no metric but still reports its samples as written, so a series the
	// receiver refuses has to stop being counted as well as stop being read.
	prwReceiver := setupMetricsReceiver(t)

	request := func(unitRef uint32) *writev2.Request {
		return &writev2.Request{
			Symbols: []string{
				"",
				"__name__", "target_info", // 1, 2
				"job", "test_job", // 3, 4
				"instance", "test_instance", // 5, 6
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: unitRef},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				},
			},
		}
	}

	_, stats, err := prwReceiver.translateV2(t.Context(), request(1))
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Samples, "a reference in range leaves target_info reporting its sample")

	prwReceiver.rmCache.Purge()
	_, stats, err = prwReceiver.translateV2(t.Context(), request(7))
	assert.ErrorContains(t, err, "unit ref 7 is out of bounds of symbolsTable")
	assert.Equal(t, 0, stats.Samples, "a refused series reports nothing written")
}

func TestValidateBucketSpanLayout(t *testing.T) {
	// The last bucket that maps to a finite OTLP bucket: 1024*2^schema.
	const (
		schema0Limit = 1024
		schema8Limit = 262144
	)

	for _, tc := range []struct {
		name          string
		spans         []writev2.BucketSpan
		valueCount    int     // shorthand for valueCount zero deltas, for the cases about layout
		deltas        []int64 // set instead of valueCount for the cases about population
		overflowLimit int32
		expected      bucketSpanLayout
		expectError   string
	}{
		{
			name:          "no spans",
			overflowLimit: schema0Limit,
		},
		{
			name:          "single span",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 3}},
			valueCount:    3,
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 0, lastIndex: 2, numBuckets: 3},
		},
		{
			name:          "negative offset on the first span",
			spans:         []writev2.BucketSpan{{Offset: -10, Length: 2}},
			valueCount:    2,
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: -10, lastIndex: -9, numBuckets: 2},
		},
		{
			name:          "leading empty span shifts the first bucket",
			spans:         []writev2.BucketSpan{{Offset: -10, Length: 0}, {Offset: 3, Length: 1}},
			valueCount:    1,
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: -7, lastIndex: -7, numBuckets: 1},
		},
		{
			name:          "intermediate empty span shifts the buckets after it",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 5, Length: 0}, {Offset: 3, Length: 1}},
			valueCount:    2,
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 0, lastIndex: 9, numBuckets: 10},
		},
		{
			name:          "trailing empty span adds no buckets",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 100_000_000, Length: 0}},
			valueCount:    1,
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 0, lastIndex: 0, numBuckets: 1},
		},
		{
			name:          "only empty spans",
			spans:         []writev2.BucketSpan{{Offset: 100_000_000, Length: 0}},
			overflowLimit: schema0Limit,
		},
		{
			name:          "span straddling the last finite bucket",
			spans:         []writev2.BucketSpan{{Offset: 1023, Length: 3}},
			valueCount:    3,
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 1023, lastIndex: 1024, numBuckets: 2},
		},
		{
			name:          "the overflow bucket alone is not retained",
			spans:         []writev2.BucketSpan{{Offset: 1025, Length: 1}},
			valueCount:    1,
			overflowLimit: schema0Limit,
		},
		{
			name:          "bucket past the overflow bucket is rejected",
			spans:         []writev2.BucketSpan{{Offset: 2000, Length: 1}},
			valueCount:    1,
			overflowLimit: schema0Limit,
			expectError:   "bucket index 2000 is past the overflow bucket at 1025",
		},
		{
			name:          "bucket one past the overflow bucket is rejected",
			spans:         []writev2.BucketSpan{{Offset: 1026, Length: 1}},
			valueCount:    1,
			overflowLimit: schema0Limit,
			expectError:   "bucket index 1026 is past the overflow bucket at 1025",
		},
		{
			name:          "distant bucket is past the overflow bucket",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 100_000_000, Length: 1}},
			valueCount:    2,
			overflowLimit: schema0Limit,
			expectError:   "is past the overflow bucket",
		},
		{
			name:          "exactly the bucket limit",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 16382, Length: 1}},
			valueCount:    2,
			overflowLimit: schema8Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 0, lastIndex: 16383, numBuckets: maxExponentialHistogramBuckets},
		},
		{
			// One range on its own is not held to the limit any more, only the two together are.
			name:          "one bucket past the limit",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 16383, Length: 1}},
			valueCount:    2,
			overflowLimit: schema8Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 0, lastIndex: 16384, numBuckets: 16385},
		},
		{
			name:          "negative offset after the first span",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: -1, Length: 1}},
			valueCount:    2,
			overflowLimit: schema0Limit,
			expectError:   "span number 2 has negative offset -1",
		},
		{
			name:          "spans longer than the bucket values",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 3}},
			valueCount:    2,
			overflowLimit: schema0Limit,
			expectError:   "spans define more buckets than the 2 bucket values provided",
		},
		{
			name:          "spans shorter than the bucket values",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 1}},
			valueCount:    2,
			overflowLimit: schema0Limit,
			expectError:   "spans define 1 bucket values, 2 provided",
		},
		{
			name:          "first bucket index has no OTLP offset",
			spans:         []writev2.BucketSpan{{Offset: math.MinInt32, Length: 1}},
			valueCount:    1,
			overflowLimit: schema0Limit,
			expectError:   "cannot be expressed as an OTLP offset",
		},
		{
			name:          "trailing empty spans past the end of int32",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 2_000_000_000, Length: 0}, {Offset: 2_000_000_000, Length: 0}},
			valueCount:    1,
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 0, lastIndex: 0, numBuckets: 1},
		},
		{
			name:          "bucket index past the end of int32",
			spans:         []writev2.BucketSpan{{Offset: 2_000_000_000, Length: 1}, {Offset: 2_000_000_000, Length: 1}},
			valueCount:    2,
			overflowLimit: schema0Limit,
			expectError:   "bucket index 2000000000 is past the overflow bucket",
		},
		{
			// The bucket directly above the finite range is the +Inf bucket. It is consumed and
			// dropped, and a span may straddle the boundary into it.
			name:          "span reaching the overflow bucket is accepted",
			spans:         []writev2.BucketSpan{{Offset: 1024, Length: 2}},
			valueCount:    2,
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 1024, lastIndex: 1024, numBuckets: 1},
		},
		{
			// Deltas are cumulative: 1,2,-2 holds 1,3,1.
			name:          "population is the running total of the deltas",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 3}},
			deltas:        []int64{1, 2, -2},
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 0, lastIndex: 2, numBuckets: 3, retained: 5},
		},
		{
			// The overflow bucket is consumed so the deltas after it still add up, but it holds
			// observations no OTLP bucket can carry, so it is left out of the population.
			name:          "the overflow bucket is not counted",
			spans:         []writev2.BucketSpan{{Offset: 1024, Length: 2}},
			deltas:        []int64{7, 0},
			overflowLimit: schema0Limit,
			expected:      bucketSpanLayout{hasBuckets: true, firstIndex: 1024, lastIndex: 1024, numBuckets: 1, retained: 7},
		},
		{
			name:          "a delta that takes a bucket below zero is rejected",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 2}},
			deltas:        []int64{1, -3},
			overflowLimit: schema0Limit,
			expectError:   "bucket 2 holds a negative population of -2",
		},
		{
			// Deltas are cumulative, so these are five buckets holding 2^62 each. Every bucket
			// fits an int64; their total does not fit a uint64.
			name:          "a population no uint64 can hold is rejected",
			spans:         []writev2.BucketSpan{{Offset: 0, Length: 5}},
			deltas:        []int64{1 << 62, 0, 0, 0, 0},
			overflowLimit: schema0Limit,
			expectError:   "bucket populations are too large to represent",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A zero delta leaves every bucket empty, so a case that says nothing about the
			// deltas keeps the layout it asserted before they were read here.
			deltas := tc.deltas
			if deltas == nil {
				deltas = make([]int64, tc.valueCount)
			}
			layout, err := validateBucketSpanLayout(tc.spans, deltas, tc.overflowLimit)
			if tc.expectError != "" {
				assert.ErrorContains(t, err, tc.expectError)
				return
			}

			assert.NoError(t, err)
			assert.Equal(t, tc.expected, layout)
		})
	}
}

func TestSpanRangeWiderThanInt32(t *testing.T) {
	// Both indexes come from untrusted int32 offsets, so the distance between them can be wider
	// than a 32-bit int holds. The limit has to be applied to the int64 before anything narrows it.
	spans := []writev2.BucketSpan{
		{Offset: math.MinInt32 + 1, Length: 1},
		{Offset: math.MaxInt32, Length: 1},
		{Offset: 1023, Length: 1},
	}
	layout, err := validateBucketSpanLayout(spans, make([]int64, 3), exponentialHistogramFiniteLimit(0))
	require.NoError(t, err)

	// Comparing against an int64 also pins the field's type: narrowing it to an int makes this
	// assertion fail rather than quietly truncating on the builds where an int is 32 bits.
	assert.Greater(t, layout.numBuckets, int64(math.MaxInt32), "the range does not fit an int32")

	_, err = validateExponentialHistogram(&writev2.Histogram{
		Schema:         0,
		Count:          &writev2.Histogram_CountInt{CountInt: 1},
		PositiveSpans:  spans,
		PositiveDeltas: []int64{1, 0, 0},
	})
	assert.ErrorContains(t, err, "more than the maximum of")
}

func TestValidateExponentialHistogramSharesTheBucketBudget(t *testing.T) {
	// Each range on its own expands to 8192 buckets, so only the sum can exceed the limit.
	halfTheLimit := []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 8190, Length: 1}}
	oneMore := []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 8191, Length: 1}}

	fits := &writev2.Histogram{
		Schema:         8,
		PositiveSpans:  halfTheLimit,
		PositiveDeltas: []int64{1, 0},
		NegativeSpans:  halfTheLimit,
		NegativeDeltas: []int64{1, 0},
	}
	layout, err := validateExponentialHistogram(fits)
	require.NoError(t, err)
	assert.Equal(t, int64(maxExponentialHistogramBuckets), layout.positive.numBuckets+layout.negative.numBuckets)

	exceeds := &writev2.Histogram{
		Schema:         8,
		PositiveSpans:  halfTheLimit,
		PositiveDeltas: []int64{1, 0},
		NegativeSpans:  oneMore,
		NegativeDeltas: []int64{1, 0},
	}
	_, err = validateExponentialHistogram(exceeds)
	assert.ErrorContains(t, err, "spans expand to 16385 buckets")
}

func TestHistogramBucketBudgetReserve(t *testing.T) {
	budget := histogramBucketBudget{remaining: 10}

	fits := exponentialHistogramLayout{
		positive: bucketSpanLayout{numBuckets: 4},
		negative: bucketSpanLayout{numBuckets: 4},
	}
	require.True(t, budget.reserve(fits))
	assert.Equal(t, int64(2), budget.remaining)
	assert.False(t, budget.exhausted)

	// Positive and negative are charged together, so 3 does not fit in the remaining 2.
	tooBig := exponentialHistogramLayout{
		positive: bucketSpanLayout{numBuckets: 2},
		negative: bucketSpanLayout{numBuckets: 1},
	}
	assert.False(t, budget.reserve(tooBig))
	assert.Equal(t, int64(2), budget.remaining, "a rejected reservation must not consume budget")
	assert.True(t, budget.exhausted)

	// A later, smaller histogram can still be admitted.
	assert.True(t, budget.reserve(exponentialHistogramLayout{positive: bucketSpanLayout{numBuckets: 2}}))
	assert.Equal(t, int64(0), budget.remaining)
}

func TestRequestBucketBudgetLimitsHistogramExpansion(t *testing.T) {
	// Each histogram expands to exactly the per-data-point limit from two spans and two deltas,
	// so the request budget admits maxExponentialHistogramBucketsPerRequest/maxExponentialHistogramBuckets
	// of them and rejects the rest. Without a request budget a body of these is unbounded.
	const perRequest = maxExponentialHistogramBucketsPerRequest / maxExponentialHistogramBuckets

	histograms := make([]writev2.Histogram, 0, perRequest+1)
	for i := range perRequest + 1 {
		histograms = append(histograms, writev2.Histogram{
			Count:          &writev2.Histogram_CountInt{CountInt: 2},
			Sum:            1,
			Timestamp:      int64(i + 1),
			StartTimestamp: 1,
			Schema:         8,
			PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 16382, Length: 1}},
			PositiveDeltas: []int64{1, 0},
		})
	}

	prwReceiver := setupMetricsReceiver(t)
	metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
		Symbols: []string{"", "__name__", "test_metric", "job", "service-x/test", "instance", "107cn001"},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
				Histograms: histograms,
			},
		},
	})
	require.NoError(t, err)

	dps := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints()
	assert.Equal(t, perRequest, dps.Len(), "the histogram past the request budget must not be translated")
	assert.Equal(t, perRequest, stats.Histograms, "rejected histograms must not be reported as written")
	assert.Equal(t, maxExponentialHistogramBuckets, dps.At(0).Positive().BucketCounts().Len())
}

func TestConvertDeltaBucketsWhenEveryBucketOverflows(t *testing.T) {
	// A histogram holding nothing but the +Inf overflow bucket. It is consumed and dropped, so
	// the layout retains nothing at all.
	spans := []writev2.BucketSpan{{Offset: 1025, Length: 1}}
	deltas := []int64{10}

	layout, err := validateBucketSpanLayout(spans, deltas, exponentialHistogramFiniteLimit(0))
	require.NoError(t, err)
	require.False(t, layout.hasBuckets)

	dp := pmetric.NewExponentialHistogramDataPoint()
	convertDeltaBuckets(spans, deltas, dp.Positive(), layout)

	// The overflow bucket is consumed but never emitted, so it contributes nothing to Count.
	assert.Equal(t, uint64(0), layout.retained)
	assert.Empty(t, dp.Positive().BucketCounts().AsRaw())
	assert.Equal(t, int32(0), dp.Positive().Offset())
}

func TestExponentialHistogramSpanExpansionIsBounded(t *testing.T) {
	// The trailing span carries a large offset but no bucket, so the conversion has to stay
	// proportional to the two buckets that are emitted rather than to the offset.
	spans := []writev2.BucketSpan{{Offset: 0, Length: 2}, {Offset: 100_000_000, Length: 0}}
	deltas := []int64{1, 2}

	layout, err := validateBucketSpanLayout(spans, deltas, exponentialHistogramFiniteLimit(0))
	require.NoError(t, err)
	require.Equal(t, int64(2), layout.numBuckets)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	dp := pmetric.NewExponentialHistogramDataPoint()
	convertDeltaBuckets(spans, deltas, dp.Positive(), layout)

	runtime.ReadMemStats(&after)

	// Both buckets are emitted, holding 1 and 3.
	assert.Equal(t, uint64(4), layout.retained)
	assert.Equal(t, int32(-1), dp.Positive().Offset())
	assert.Equal(t, []uint64{1, 3}, dp.Positive().BucketCounts().AsRaw())
	// Reserving one bucket per unit of offset would allocate 800MB here, so the budget only has
	// to be far below that to catch it.
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8<<20))
}

func TestTranslatedHistogramsSatisfyTheDataModel(t *testing.T) {
	// The checks a custom bucket histogram goes through are written here rather than borrowed, so
	// this drives random shapes past them and asserts the OTLP rules on whatever comes out: the
	// bounds increase, there is one more bucket than bounds, and the count is the bucket total.
	prwReceiver := setupMetricsReceiver(t)
	random := rand.New(rand.NewPCG(20260916, 20260916))
	stale := math.Float64frombits(value.StaleNaN)

	emitted := 0
	for n := range 50000 {
		bounds := make([]float64, random.IntN(6))
		for i := range bounds {
			bounds[i] = float64(i) + random.Float64()
		}
		// Every so often, break one of the rules the bounds have to follow.
		if len(bounds) > 1 {
			switch random.IntN(20) {
			case 0:
				bounds[0], bounds[1] = bounds[1], bounds[0]
			case 1:
				bounds[1] = bounds[0]
			case 2:
				bounds[random.IntN(len(bounds))] = math.NaN()
			case 3:
				bounds[random.IntN(len(bounds))] = math.Inf(random.IntN(2)*2 - 1)
			}
		}

		spans := make([]writev2.BucketSpan, random.IntN(4))
		declared := 0
		for i := range spans {
			spans[i] = writev2.BucketSpan{Offset: int32(random.IntN(5)) - 1, Length: uint32(random.IntN(5))}
			declared += int(spans[i].Length)
		}
		// Sometimes send a number of values the spans did not ask for.
		if random.IntN(3) == 0 {
			declared = random.IntN(8)
		}
		deltas := make([]int64, declared)
		for i := range deltas {
			deltas[i] = int64(random.IntN(11)) - 3
		}

		histogram := writev2.Histogram{
			Schema:         -53,
			Count:          &writev2.Histogram_CountInt{CountInt: uint64(random.IntN(50))},
			Sum:            1,
			Timestamp:      1,
			CustomValues:   bounds,
			PositiveSpans:  spans,
			PositiveDeltas: deltas,
		}
		if random.IntN(8) == 0 {
			histogram.Sum = stale
		}
		if random.IntN(30) == 0 {
			histogram.ZeroCount = &writev2.Histogram_ZeroCountInt{ZeroCountInt: uint64(random.IntN(3))}
		}

		metrics, _, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
			Symbols: []string{
				"",
				"__name__", "test_metric", // 1, 2
				"job", "service-x/test", // 3, 4
				"instance", "107cn001", // 5, 6
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Histograms: []writev2.Histogram{histogram},
				},
			},
		})

		// Worked out from the request on its own, so that a shape the converter should have
		// refused cannot pass by producing output that is merely self consistent.
		translatable := true
		previous := math.Inf(-1)
		for _, bound := range bounds {
			if math.IsNaN(bound) || math.IsInf(bound, 0) || bound <= previous {
				translatable = false
			}
			previous = bound
		}
		if !value.IsStaleNaN(histogram.Sum) {
			described, dense := 0, 0
			for _, span := range spans {
				if span.Offset < 0 {
					translatable = false
				}
				described += int(span.Length)
				dense += int(span.Offset) + int(span.Length)
			}
			if described != len(deltas) || dense > len(bounds)+1 {
				translatable = false
			}
			running := int64(0)
			for _, delta := range deltas {
				running += delta
				if running < 0 {
					translatable = false
				}
			}
			if histogram.GetZeroCountInt() != 0 {
				translatable = false
			}
		}

		// A shape the converter refuses fails the request exactly when Prometheus' own validation
		// refuses it too. The count is rebuilt here rather than checked, so Prometheus is given
		// one that cannot disagree with the buckets.
		structural := histogram.ToIntHistogram()
		structural.Count, structural.Sum = math.MaxUint64, math.NaN()
		require.Equal(t, !translatable && structural.Validate() != nil, err != nil, "iteration %d: %v", n, err)

		rms := metrics.ResourceMetrics()
		for i := 0; i < rms.Len(); i++ {
			sms := rms.At(i).ScopeMetrics()
			for j := 0; j < sms.Len(); j++ {
				ms := sms.At(j).Metrics()
				for k := 0; k < ms.Len(); k++ {
					if ms.At(k).Type() != pmetric.MetricTypeHistogram {
						continue
					}
					dps := ms.At(k).Histogram().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						emitted++
						require.True(t, translatable,
							"iteration %d: a shape the converter cannot represent was published", n)
						dp := dps.At(d)
						buckets := dp.BucketCounts().AsRaw()
						explicit := dp.ExplicitBounds().AsRaw()
						require.Len(t, buckets, len(explicit)+1,
							"iteration %d: one more bucket than bounds", n)

						previous := math.Inf(-1)
						for b, bound := range explicit {
							require.False(t, math.IsNaN(bound) || math.IsInf(bound, 0),
								"iteration %d: bound %d is %v", n, b, bound)
							require.Greater(t, bound, previous, "iteration %d: bound %d", n, b)
							previous = bound
						}

						var population uint64
						for _, bucket := range buckets {
							population += bucket
						}
						require.Equal(t, population, dp.Count(),
							"iteration %d: count is the bucket total", n)
						if dp.Count() == 0 && !dp.Flags().NoRecordedValue() {
							require.True(t, dp.HasSum(), "iteration %d: a zero count still carries a sum", n)
							require.Zero(t, dp.Sum(), "iteration %d: the sum is zero when the count is", n)
						}
					}
				}
			}
		}
	}
	// A run that rejected everything would satisfy the assertions above without testing them.
	require.Greater(t, emitted, 1000, "the shapes generated here have to reach the converter")
}

func TestCustomBoundsThatCannotDescribeABucketAreRejected(t *testing.T) {
	// The bounds are copied into ExplicitBounds unchanged, and a bucket between two bounds that
	// do not increase, or either side of an infinity, can hold nothing. A stale marker copies
	// them too, so it is checked the same way. Prometheus refuses all of these except a first
	// bound of -Inf, and the ones it refuses fail the request.
	stale := math.Float64frombits(value.StaleNaN)
	for _, tc := range []struct {
		name              string
		bounds            []float64
		sum               float64
		prometheusRefuses bool
	}{
		{name: "leading -Inf", bounds: []float64{math.Inf(-1), 1}, sum: 1},
		{name: "trailing +Inf", bounds: []float64{1, math.Inf(1)}, sum: 1, prometheusRefuses: true},
		{name: "NaN bound", bounds: []float64{1, math.NaN()}, sum: 1, prometheusRefuses: true},
		{name: "bounds out of order", bounds: []float64{5, 1}, sum: 1, prometheusRefuses: true},
		{name: "repeated bound", bounds: []float64{1, 1}, sum: 1, prometheusRefuses: true},
		{name: "stale marker, -Inf bound", bounds: []float64{math.Inf(-1), 1}, sum: stale},
		{name: "stale marker, bounds out of order", bounds: []float64{5, 1, 3}, sum: stale, prometheusRefuses: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{{
							Schema:         -53,
							Count:          &writev2.Histogram_CountInt{CountInt: 0},
							Sum:            tc.sum,
							Timestamp:      1,
							CustomValues:   tc.bounds,
							PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 3}},
							PositiveDeltas: []int64{0, 0, 0},
						}},
					},
				},
			})
			if tc.prometheusRefuses {
				require.ErrorContains(t, err, "invalid histogram for metric")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, 0, stats.Histograms, "a dropped histogram is not written")
			assert.Equal(t, 0, metrics.ResourceMetrics().Len(), "bounds are checked before anything is built")
		})
	}
}

func TestBoundsOnASchemaWithoutThemAreRejected(t *testing.T) {
	// Only the custom bucket schema separates its buckets with explicit bounds. On any other one
	// they are wire data the translation never looks at, so the histogram is refused rather than
	// carried across without them. Prometheus refuses them on these schemas too, so the request
	// fails.
	for _, tc := range []struct {
		name   string
		bounds []float64
	}{
		{name: "finite bounds on the standard schema", bounds: []float64{1, 2}},
		{name: "a NaN bound on the standard schema", bounds: []float64{math.NaN()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{{
							Schema:         0,
							Count:          &writev2.Histogram_CountInt{CountInt: 2},
							Sum:            1,
							Timestamp:      1,
							CustomValues:   tc.bounds,
							PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
							PositiveDeltas: []int64{1, 0},
						}},
					},
				},
			})
			require.ErrorContains(t, err, "invalid histogram for metric")
			assert.Equal(t, 0, stats.Histograms, "a dropped histogram is not written")
			assert.Equal(t, 0, metrics.ResourceMetrics().Len(), "the schema is checked before anything is built")
		})
	}
}

func TestOnlyHistogramsPrometheusRefusesFailTheRequest(t *testing.T) {
	// A histogram the converter refuses fails the request when Prometheus' own validation refuses
	// it too, and is only dropped when Prometheus accepts it.
	for _, tc := range []struct {
		name      string
		histogram writev2.Histogram
		status    int
	}{
		{
			name: "a negative bucket population",
			histogram: writev2.Histogram{
				Count:          &writev2.Histogram_CountInt{CountInt: 1},
				Sum:            1,
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
				PositiveDeltas: []int64{2, -5},
			},
			status: http.StatusBadRequest,
		},
		{
			name: "spans longer than the bucket values",
			histogram: writev2.Histogram{
				Count:          &writev2.Histogram_CountInt{CountInt: 5},
				Sum:            1,
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 3}},
				PositiveDeltas: []int64{5},
			},
			status: http.StatusBadRequest,
		},
		{
			name: "custom bounds out of order",
			histogram: writev2.Histogram{
				Schema:         -53,
				Count:          &writev2.Histogram_CountInt{CountInt: 4},
				Sum:            2,
				CustomValues:   []float64{5, 1},
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
				PositiveDeltas: []int64{2, 0},
			},
			status: http.StatusBadRequest,
		},
		{
			name: "a first custom bound of -Inf",
			histogram: writev2.Histogram{
				Schema:         -53,
				Count:          &writev2.Histogram_CountInt{CountInt: 2},
				Sum:            2,
				CustomValues:   []float64{math.Inf(-1), 1},
				PositiveSpans:  []writev2.BucketSpan{{Offset: 1, Length: 2}},
				PositiveDeltas: []int64{1, 0},
			},
			status: http.StatusNoContent,
		},
		{
			name: "a bucket past the overflow bucket",
			histogram: writev2.Histogram{
				Count:          &writev2.Histogram_CountInt{CountInt: 1},
				Sum:            1,
				PositiveSpans:  []writev2.BucketSpan{{Offset: 2000, Length: 1}},
				PositiveDeltas: []int64{1},
			},
			status: http.StatusNoContent,
		},
		{
			name: "more buckets than a data point holds",
			histogram: writev2.Histogram{
				Schema:         8,
				Count:          &writev2.Histogram_CountInt{CountInt: 2},
				Sum:            1,
				PositiveSpans:  []writev2.BucketSpan{{Offset: -10000, Length: 1}, {Offset: 19999, Length: 1}},
				PositiveDeltas: []int64{1, 0},
			},
			status: http.StatusNoContent,
		},
		{
			name: "a bucket index no OTLP offset can express",
			histogram: writev2.Histogram{
				Count:          &writev2.Histogram_CountInt{CountInt: 1},
				Sum:            1,
				PositiveSpans:  []writev2.BucketSpan{{Offset: math.MinInt32, Length: 1}},
				PositiveDeltas: []int64{1},
			},
			status: http.StatusBadRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			histogram := tc.histogram
			histogram.Timestamp = 1
			assert.Equal(t, tc.status == http.StatusBadRequest, histogram.ToIntHistogram().Validate() != nil,
				"the request fails exactly when Prometheus refuses the histogram")

			sink := &consumertest.MetricsSink{}
			resp := sendPRW(t, setupMetricsReceiverWithConsumer(t, sink), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{histogram},
					},
				},
			})
			defer resp.Body.Close()

			assert.Equal(t, tc.status, resp.StatusCode)
			written, err := remote.ParseWriteResponseStats(resp)
			require.NoError(t, err)
			assert.Equal(t, 0, written.Histograms, "the histogram is not written either way")
			assert.Empty(t, sink.AllMetrics())
		})
	}
}

func TestPartialWriteOnBadRequest(t *testing.T) {
	// When a request mixes valid series with refused items, valid data points are still passed on
	// to the consumer and counted in the Written response headers, while the HTTP status is 400.
	exemplar := []writev2.Exemplar{{LabelsRefs: []uint32{8, 9}, Value: 1, Timestamp: 1}}
	gauge := writev2.TimeSeries{
		Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
		LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
		Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
		Exemplars:  exemplar,
	}
	for _, tc := range []struct {
		name    string
		refused writev2.TimeSeries
	}{
		{
			name: "a histogram Prometheus refuses",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 7, 3, 4, 5, 6},
				Histograms: []writev2.Histogram{{
					Count:          &writev2.Histogram_CountInt{CountInt: 1},
					Sum:            1,
					Timestamp:      1,
					PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
					PositiveDeltas: []int64{2, -5},
				}},
				Exemplars: exemplar,
			},
		},
		{
			name: "a series without a metric name",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{3, 4, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an empty label name",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 0, 2},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an out-of-bounds unit ref",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 99},
				LabelsRefs: []uint32{1, 7, 3, 4, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an out-of-bounds help ref",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, HelpRef: 99},
				LabelsRefs: []uint32{1, 7, 3, 4, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an unsupported metric type",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_MetricType(99)},
				LabelsRefs: []uint32{1, 7, 3, 4, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with invalid exemplar label refs",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 7, 3, 4, 5, 6},
				Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{99, 100}, Value: 1, Timestamp: 1}},
			},
		},
		{
			name: "a series with an invalid UTF-8 label name",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 7, 3, 4, 5, 6, 10, 4},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an invalid UTF-8 label value",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 7, 3, 10, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an invalid UTF-8 metric name",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 10, 3, 4, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an invalid UTF-8 unit ref",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 10},
				LabelsRefs: []uint32{1, 7, 3, 4, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an invalid UTF-8 help ref",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, HelpRef: 10},
				LabelsRefs: []uint32{1, 7, 3, 4, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				Exemplars:  exemplar,
			},
		},
		{
			name: "a series with an invalid UTF-8 exemplar label name",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 7, 3, 11, 5, 12},
				Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{10, 4}, Value: 1, Timestamp: 1}},
			},
		},
		{
			name: "a series with an invalid UTF-8 exemplar label value",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 7, 3, 11, 5, 12},
				Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{8, 10}, Value: 1, Timestamp: 1}},
			},
		},
		{
			name: "an exemplar-only counter with invalid exemplar label refs",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
				LabelsRefs: []uint32{1, 7, 3, 11, 5, 12},
				Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{99, 100}, Value: 1, Timestamp: 1}},
			},
		},
		{
			name: "an exemplar-only summary with invalid exemplar label refs",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_SUMMARY},
				LabelsRefs: []uint32{1, 7, 3, 11, 5, 12},
				Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{99, 100}, Value: 1, Timestamp: 1}},
			},
		},
		{
			name: "a metadata-only series without samples, histograms, or exemplars",
			refused: writev2.TimeSeries{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
				LabelsRefs: []uint32{1, 7, 3, 11, 5, 12},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &consumertest.MetricsSink{}
			prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
			resp := sendPRW(t, prwReceiver, &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_gauge", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"test_histogram",                               // 7
					"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 8, 9
					"\xff\xfe",                // 10 (invalid UTF-8)
					"other_job", "other_inst", // 11, 12
				},
				Timeseries: []writev2.TimeSeries{gauge, tc.refused},
			})
			defer resp.Body.Close()

			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
			assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
			assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
			require.Len(t, sink.AllMetrics(), 1)
			assert.Equal(t, 1, sink.AllMetrics()[0].DataPointCount())
			require.Equal(t, 1, sink.AllMetrics()[0].ResourceMetrics().Len())
			require.Equal(t, 1, sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().Len())
			dp := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
			assert.Equal(t, 1, dp.Exemplars().Len())
			assert.Equal(t, 1, prwReceiver.rmCache.Len())
		})
	}
}

func TestExemplarWithoutSampleIsCountedAsWritten(t *testing.T) {
	// Prometheus's populateV2TimeSeries puts each exemplar in a TimeSeries of its own without a
	// sample or histogram. When a batch carries an exemplar without a sample or histogram of its
	// series, the receiver has no data point to attach it to, but still counts it as written so the
	// 204 response does not report a partial write.
	for _, metricType := range []writev2.Metadata_MetricType{
		writev2.Metadata_METRIC_TYPE_COUNTER,
		writev2.Metadata_METRIC_TYPE_HISTOGRAM,
	} {
		t.Run(metricType.String(), func(t *testing.T) {
			sink := &consumertest.MetricsSink{}
			resp := sendPRW(t, setupMetricsReceiverWithConsumer(t, sink), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
					"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7, 8
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: metricType},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{7, 8}, Value: 1, Timestamp: 1}},
					},
				},
			})
			defer resp.Body.Close()

			assert.Equal(t, http.StatusNoContent, resp.StatusCode)
			assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
			assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
			assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
			assert.Empty(t, sink.AllMetrics())
		})
	}
}

func TestEmptyLabelValueIsAcceptedNotRefused(t *testing.T) {
	// A label with an empty value normalizes to an absent label instead of being refused. See
	// validateSeriesLabels for why refusing it would lose the series.
	sink := &consumertest.MetricsSink{}
	resp := sendPRW(t, setupMetricsReceiverWithConsumer(t, sink), &writev2.Request{
		Symbols: []string{
			"",
			"__name__", "test_gauge", // 1, 2
			"job", "service-x/test", // 3, 4
			"instance", "107cn001", // 5, 6
			"empty", "", // 7, 8
			"kept", "value", // 9, 10
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
			},
		},
	})
	defer resp.Body.Close()

	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	written, err := remote.ParseWriteResponseStats(resp)
	require.NoError(t, err)
	assert.Equal(t, 1, written.Samples, "the series is written, not refused")

	metrics := sink.AllMetrics()
	require.Len(t, metrics, 1)
	dp := metrics[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
	assert.Equal(t, map[string]any{"kept": "value"}, dp.Attributes().AsRaw())
}

func TestEmptyLabelValuesAreDroppedFromHistogramDataPoints(t *testing.T) {
	// Each histogram flavor builds its data points on its own, and every builder copies the one
	// attribute map the series produced, so an empty label has to be gone from all of them,
	// including the marker a reset leaves behind.
	stale := math.Float64frombits(value.StaleNaN)
	prwReceiver := setupMetricsReceiver(t)

	metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
		Symbols: []string{
			"",
			"__name__", "test_histogram", // 1, 2
			"job", "service-x/test", // 3, 4
			"instance", "107cn001", // 5, 6
			"empty", "", // 7, 8
			"attr", "value", // 9, 10
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
				Histograms: []writev2.Histogram{
					{
						Schema:         0,
						Count:          &writev2.Histogram_CountInt{CountInt: 2},
						Sum:            2,
						Timestamp:      1,
						StartTimestamp: 1,
						PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}},
						PositiveDeltas: []int64{2},
					},
					{
						Schema:    0,
						Sum:       stale,
						Timestamp: 2,
					},
				},
			},
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
				Histograms: []writev2.Histogram{{
					Schema:         -53,
					Count:          &writev2.Histogram_CountInt{CountInt: 1},
					Sum:            1,
					Timestamp:      3,
					CustomValues:   []float64{1},
					PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}},
					PositiveDeltas: []int64{1},
				}},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, 3, stats.Histograms, "the stale marker is written too")

	require.Equal(t, 1, metrics.ResourceMetrics().Len())
	expected := map[string]any{"attr": "value"}
	sms := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	require.Equal(t, 2, sms.Len(), "each flavor is its own metric")

	seen := 0
	for i := 0; i < sms.Len(); i++ {
		switch m := sms.At(i); m.Type() {
		case pmetric.MetricTypeExponentialHistogram:
			dps := m.ExponentialHistogram().DataPoints()
			require.Equal(t, 2, dps.Len())
			for j := 0; j < dps.Len(); j++ {
				assert.Equal(t, expected, dps.At(j).Attributes().AsRaw())
				seen++
			}
		case pmetric.MetricTypeHistogram:
			dps := m.Histogram().DataPoints()
			require.Equal(t, 1, dps.Len())
			assert.Equal(t, expected, dps.At(0).Attributes().AsRaw())
			seen++
		default:
			t.Fatalf("unexpected metric type %v", m.Type())
		}
	}
	assert.Equal(t, 3, seen)
}

func TestExtractScopeInfoDropsUnrepresentableScopeLabels(t *testing.T) {
	// A scope attribute needs both a key and a value, so a label whose suffix is empty and a label
	// whose value is empty drop out while the attribute around them survives. Each row pins one of
	// the two checks on its own: they are independent, and neither may take the other's labels out.
	prwReceiver := setupMetricsReceiver(t)
	want := []attribute{{Key: "kept", Value: "kept"}}
	for _, tc := range []struct {
		name   string
		labels labels.Labels
	}{
		{name: "empty value", labels: labels.FromStrings("otel_scope_empty", "", "otel_scope_kept", "kept")},
		{name: "bare prefix", labels: labels.FromStrings("otel_scope_", "value", "otel_scope_kept", "kept")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			si := prwReceiver.extractScopeInfo(tc.labels)
			assert.Equal(t, want, si.scopeAttrs)
			assert.Equal(t, "OpenTelemetry Collector", si.Name)
			assert.Equal(t, "latest", si.Version)
		})
	}
}

func TestNHCBCountIsRebuiltLikeTheExponentialSchemas(t *testing.T) {
	// Count is derived from the buckets for both schemas, so a count that disagrees with them is
	// replaced rather than refused. Prometheus sends one when an observation of NaN raised the
	// count without landing in a bucket.
	for _, tc := range []struct {
		name string
		hist writev2.Histogram
	}{
		{
			name: "custom buckets",
			hist: writev2.Histogram{
				Schema:         -53,
				Count:          &writev2.Histogram_CountInt{CountInt: 5},
				Sum:            1,
				Timestamp:      1,
				CustomValues:   []float64{1},
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
				PositiveDeltas: []int64{1, 0},
			},
		},
		{
			name: "standard schema",
			hist: writev2.Histogram{
				Schema:         0,
				Count:          &writev2.Histogram_CountInt{CountInt: 5},
				Sum:            1,
				Timestamp:      1,
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
				PositiveDeltas: []int64{1, 0},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)

			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "test_metric", // 1, 2
					"job", "service-x/test", // 3, 4
					"instance", "107cn001", // 5, 6
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{tc.hist},
					},
				},
			})
			require.NoError(t, err)
			require.Equal(t, 1, stats.Histograms)

			metric := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
			var count uint64
			if metric.Type() == pmetric.MetricTypeHistogram {
				count = metric.Histogram().DataPoints().At(0).Count()
			} else {
				count = metric.ExponentialHistogram().DataPoints().At(0).Count()
			}
			assert.Equal(t, uint64(2), count, "the count comes from the two buckets, not from the wire")
		})
	}
}

func TestFloatFlavorHistogramsAreDropped(t *testing.T) {
	// The compatibility mapping requires float flavored native histograms to be dropped, for the
	// custom bucket schema as well as the standard one.
	// A count field can be left unset on the wire, so the flavor is not always visible in the
	// count oneof. The bucket lists and the zero count carry it too.
	for _, tc := range []struct {
		name string
		hist writev2.Histogram
	}{
		{
			name: "standard schema",
			hist: writev2.Histogram{
				Schema:         0,
				Count:          &writev2.Histogram_CountFloat{CountFloat: 3},
				Sum:            6,
				Timestamp:      1,
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
				PositiveCounts: []float64{1, 2},
			},
		},
		{
			name: "custom buckets",
			hist: writev2.Histogram{
				Schema:         -53,
				Count:          &writev2.Histogram_CountFloat{CountFloat: 30},
				Sum:            1,
				Timestamp:      1,
				CustomValues:   []float64{1, 2, 3},
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}, {Offset: 1, Length: 1}},
				PositiveCounts: []float64{10, 20},
			},
		},
		{
			name: "no count, float buckets",
			hist: writev2.Histogram{
				Schema:         -53,
				Sum:            1,
				Timestamp:      1,
				CustomValues:   []float64{1},
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
				PositiveCounts: []float64{1, 2},
			},
		},
		{
			name: "integer count, float zero count",
			hist: writev2.Histogram{
				Schema:         0,
				Count:          &writev2.Histogram_CountInt{CountInt: 2},
				ZeroCount:      &writev2.Histogram_ZeroCountFloat{ZeroCountFloat: 1},
				Sum:            1,
				Timestamp:      1,
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 2}},
				PositiveDeltas: []int64{1, 0},
			},
		},
		{
			name: "stale marker, float buckets",
			hist: writev2.Histogram{
				Schema:         -53,
				Sum:            math.Float64frombits(value.StaleNaN),
				Timestamp:      1,
				CustomValues:   []float64{1},
				PositiveCounts: []float64{1, 2},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prwReceiver := setupMetricsReceiver(t)
			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{"", "__name__", "test_hist", "job", "service-x/test", "instance", "107cn001"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{tc.hist},
					},
				},
			})
			require.NoError(t, err)
			assert.Equal(t, 0, metrics.ResourceMetrics().Len(), "nothing should be emitted")
			assert.Equal(t, 1, stats.Histograms, "a float histogram dropped by design is counted as written")
		})
	}
}

func TestHistogramWithOnlyOverflowBucketHasZeroSum(t *testing.T) {
	// Every observation landed in the +Inf bucket, which cannot be represented, so the data point
	// holds nothing. OTLP requires the sum to be zero once the count is.
	prwReceiver := setupMetricsReceiver(t)

	metrics, _, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
		Symbols: []string{"", "__name__", "test_hist", "job", "service-x/test", "instance", "107cn001"},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
				Histograms: []writev2.Histogram{{
					Schema:         0,
					Count:          &writev2.Histogram_CountInt{CountInt: 5},
					Sum:            100,
					Timestamp:      1,
					PositiveSpans:  []writev2.BucketSpan{{Offset: 1025, Length: 1}},
					PositiveDeltas: []int64{10},
				}},
			},
		},
	})
	require.NoError(t, err)

	dp := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).
		ExponentialHistogram().DataPoints().At(0)
	assert.Equal(t, uint64(0), dp.Count())
	assert.True(t, dp.HasSum(), "a zero count still carries a sum")
	assert.Zero(t, dp.Sum(), "OTLP requires the sum to be zero when the count is")
	assert.Empty(t, dp.Positive().BucketCounts().AsRaw())
}

func TestHistogramWithUnrepresentablePopulationIsDropped(t *testing.T) {
	// No data point can satisfy the OTLP rule that the count equals the bucket populations when
	// those populations do not fit a uint64, so the histogram is dropped rather than emitted with
	// a count that silently wrapped. Deltas are cumulative, so a leading 2^62 and then zeroes is
	// a run of buckets holding 2^62 each.
	const huge = int64(1) << 62

	for _, tc := range []struct {
		name      string
		histogram writev2.Histogram
	}{
		{
			// Five buckets of 2^62 pass the limit within the positive range on its own.
			name: "one range overflows by itself",
			histogram: writev2.Histogram{
				Schema:         0,
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 5}},
				PositiveDeltas: []int64{huge, 0, 0, 0, 0},
			},
		},
		{
			// Three buckets of 2^62 fit a uint64, so neither range reaches the limit alone. They
			// only pass it once both are added to the count the data point has to carry.
			name: "the two ranges only overflow together",
			histogram: writev2.Histogram{
				Schema:         0,
				PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 3}},
				PositiveDeltas: []int64{huge, 0, 0},
				NegativeSpans:  []writev2.BucketSpan{{Offset: 0, Length: 3}},
				NegativeDeltas: []int64{huge, 0, 0},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			histogram := tc.histogram
			histogram.Count = &writev2.Histogram_CountInt{CountInt: 5}
			histogram.Sum = 1
			histogram.Timestamp = 1

			prwReceiver := setupMetricsReceiver(t)
			metrics, stats, err := prwReceiver.translateV2(t.Context(), &writev2.Request{
				Symbols: []string{"", "__name__", "test_hist", "job", "service-x/test", "instance", "107cn001"},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Histograms: []writev2.Histogram{histogram},
					},
				},
			})
			require.NoError(t, err)

			// The population is read while the spans are validated, which is before the series is
			// given a resource, a scope or a metric, so the rejection leaves nothing behind.
			assert.Equal(t, 0, metrics.ResourceMetrics().Len(), "no data point can represent this population")
			assert.Equal(t, 0, stats.Histograms, "a dropped histogram is not written")
		})
	}
}

// assertExponentialHistogramInvariants checks the two rules the OTLP data model states for an
// exponential histogram data point: the count equals zero_count plus the bucket populations, and
// the sum is zero when the count is.
func assertExponentialHistogramInvariants(t *testing.T, md pmetric.Metrics) {
	t.Helper()
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		sms := md.ResourceMetrics().At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				if ms.At(k).Type() != pmetric.MetricTypeExponentialHistogram {
					continue
				}
				dps := ms.At(k).ExponentialHistogram().DataPoints()
				for d := 0; d < dps.Len(); d++ {
					dp := dps.At(d)
					population := dp.ZeroCount()
					for b := 0; b < dp.Positive().BucketCounts().Len(); b++ {
						population += dp.Positive().BucketCounts().At(b)
					}
					for b := 0; b < dp.Negative().BucketCounts().Len(); b++ {
						population += dp.Negative().BucketCounts().At(b)
					}
					assert.Equal(t, population, dp.Count(),
						"metric %q: count must equal zero_count plus the bucket populations", ms.At(k).Name())
					if dp.Count() == 0 && !dp.Flags().NoRecordedValue() {
						assert.True(t, dp.HasSum(), "metric %q: a zero count still carries a sum", ms.At(k).Name())
						assert.Zero(t, dp.Sum(), "metric %q: sum must be zero when count is zero", ms.At(k).Name())
					}
				}
			}
		}
	}
}

type nonMutatingConsumer struct{}

// Capabilities returns the base consumer capabilities.
func (nonMutatingConsumer) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

type mockConsumer struct {
	nonMutatingConsumer
	mu         sync.Mutex
	metrics    []pmetric.Metrics
	dataPoints int
}

func (m *mockConsumer) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.metrics = append(m.metrics, md)
	m.dataPoints += md.DataPointCount()
	return nil
}

func TestTargetInfoWithMultipleRequests(t *testing.T) {
	tests := []struct {
		name     string
		requests []*writev2.Request
		// batches is the number of ConsumeMetrics calls the requests produce; every batch is
		// compared with expected.
		batches  int
		expected pmetric.Metrics
	}{
		{
			name: "target_info first, normal metric second",
			requests: []*writev2.Request{
				{
					Symbols: []string{
						"",
						"job", "production/service_a", // 1, 2
						"instance", "host1", // 3, 4
						"machine_type", "n1-standard-1", // 5, 6
						"cloud_provider", "gcp", // 7, 8
						"region", "us-central1", // 9, 10
						"__name__", "target_info", // 11, 12
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
							Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
						},
					},
				},
				{
					Symbols: []string{
						"",
						"job", "production/service_a", // 1, 2
						"instance", "host1", // 3, 4
						"__name__", "normal_metric", // 5, 6
						"foo", "bar", // 7, 8
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
							LabelsRefs: []uint32{5, 6, 1, 2, 3, 4, 7, 8},
							Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
						},
					},
				},
			},
			batches: 1,
			// The only batch is the join between the target_info and the normal metric.
			expected: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")
				attrs.PutStr("machine_type", "n1-standard-1")
				attrs.PutStr("cloud_provider", "gcp")
				attrs.PutStr("region", "us-central1")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m1 := sm.Metrics().AppendEmpty()
				m1.SetName("normal_metric")
				m1.SetUnit("")
				m1.SetDescription("")
				dp1 := m1.SetEmptyGauge().DataPoints().AppendEmpty()
				dp1.SetDoubleValue(2.0)
				dp1.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))
				dp1.Attributes().PutStr("foo", "bar")

				return metrics
			}(),
		},
		{
			// A label that arrives with an empty value means an absent label, so it neither sets
			// region nor clears the one an earlier target_info cached.
			name: "an empty label value does not clear a cached attribute",
			requests: []*writev2.Request{
				targetInfoRequest("us-central1"),
				targetInfoRequest(""),
			},
			batches: 2,
			expected: func() pmetric.Metrics {
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				attrs := rm.Resource().Attributes()
				attrs.PutStr("service.name", "production/service_a")
				attrs.PutStr("service.instance.id", "host1")
				attrs.PutStr("region", "us-central1")

				sm := rm.ScopeMetrics().AppendEmpty()
				sm.Scope().SetName("OpenTelemetry Collector")
				sm.Scope().SetVersion("latest")
				m1 := sm.Metrics().AppendEmpty()
				m1.SetName("normal_metric")
				m1.SetUnit("")
				m1.SetDescription("")
				dp1 := m1.SetEmptyGauge().DataPoints().AppendEmpty()
				dp1.SetDoubleValue(2.0)
				dp1.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))

				return metrics
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockConsumer := new(mockConsumer)
			prwReceiver := setupMetricsReceiver(t)
			prwReceiver.nextConsumer = mockConsumer

			ts := httptest.NewServer(http.HandlerFunc(prwReceiver.handlePRW))
			defer ts.Close()

			for _, req := range tt.requests {
				pBuf := proto.NewBuffer(nil)
				// we don't need to compress the body to use the snappy compression in the unit test
				// because the encoder is just initialized when we initialize the http server.
				// so we can just use the uncompressed body.
				require.NoError(t, pBuf.Marshal(req))

				resp, err := http.Post(
					ts.URL,
					fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType),
					bytes.NewBuffer(pBuf.Bytes()),
				)
				require.NoError(t, err)

				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				require.NoError(t, err)
				require.Equal(t, http.StatusNoContent, resp.StatusCode, string(body))
			}

			require.Len(t, mockConsumer.metrics, tt.batches)
			for i, batch := range mockConsumer.metrics {
				assert.NoError(t, pmetrictest.CompareMetrics(tt.expected, batch), "batch %d", i)
			}
		})
	}
}

// targetInfoRequest builds a request carrying a target_info with the given region plus a sample
// of the metric it describes, so the two can be joined within the request.
func targetInfoRequest(region string) *writev2.Request {
	return &writev2.Request{
		Symbols: []string{
			"",
			"job", "production/service_a", // 1, 2
			"instance", "host1", // 3, 4
			"region", region, // 5, 6
			"__name__", "target_info", // 7, 8
			"__name__", "normal_metric", // 9, 10
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
			},
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{9, 10, 1, 2, 3, 4},
				Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
			},
		},
	}
}

func TestTargetInfoUpdatesCachedResource(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	prw := setupMetricsReceiverWithConsumer(t, sink)
	plain := &writev2.Request{
		Symbols: []string{"", "job", "j", "instance", "i", "__name__", "m"},
		Timeseries: []writev2.TimeSeries{{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
			LabelsRefs: []uint32{5, 6, 1, 2, 3, 4},
			Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
		}},
	}
	info := &writev2.Request{
		Symbols: []string{"", "job", "j", "instance", "i", "__name__", "target_info", "region", "eu"},
		Timeseries: []writev2.TimeSeries{{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
			LabelsRefs: []uint32{5, 6, 1, 2, 3, 4, 7, 8},
			Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
		}},
	}
	for _, r := range []*writev2.Request{plain, info, plain} {
		resp := sendPRW(t, prw, r)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusNoContent, resp.StatusCode)
	}
	all := sink.AllMetrics()
	require.Len(t, all, 2)
	v, ok := all[1].ResourceMetrics().At(0).Resource().Attributes().Get("region")
	require.True(t, ok, "third request lost the target_info attribute: %v", all[1].ResourceMetrics().At(0).Resource().Attributes().AsRaw())
	require.Equal(t, "eu", v.Str())
}

// TestLRUCacheResourceMetrics verifies the LRU cache behavior for resource metrics:
// 1. Caching: Metrics with same job/instance share resource attributes
// 2. Eviction: When cache is full, least recently used entries are evicted
// 3. Reuse: After eviction, same job/instance metrics create new resource attributes
func TestLRUCacheResourceMetrics(t *testing.T) {
	prwReceiver := setupMetricsReceiver(t)

	// Set a small cache size to emulate the cache eviction
	prwReceiver.rmCache.Resize(1)

	t.Cleanup(func() {
		prwReceiver.rmCache.Purge()
	})

	// Metric 1.
	targetInfoRequest := &writev2.Request{
		Symbols: []string{
			"",
			"job", "production/service_a", // 1, 2
			"instance", "host1", // 3, 4
			"machine_type", "n1-standard-1", // 5, 6
			"cloud_provider", "gcp", // 7, 8
			"region", "us-central1", // 9, 10
			"__name__", "target_info", // 11, 12
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
			},
		},
	}

	// Metric 1 because it has the same job/instance as the target_info metric.
	metric1 := &writev2.Request{
		Symbols: []string{
			"",
			"job", "production/service_a", // 1, 2
			"instance", "host1", // 3, 4
			"__name__", "normal_metric", // 5, 6
			"foo", "bar", // 7, 8
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
			},
		},
	}

	// Metric 2. Different job/instance than metric1/target_info.
	metric2 := &writev2.Request{
		Symbols: []string{
			"",
			"job", "production/service_b", // 1, 2
			"instance", "host2", // 3, 4
			"__name__", "different_metric", // 5, 6
			"baz", "qux", // 7, 8
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
				Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
			},
		},
	}

	// Metric 1_1. Same job/instance as metric 1. As it will be inserted after cache eviction, it should not be cached.
	// And should generate a new resource metric/metric even having the same job/instance than the metric1.
	metric1_1 := &writev2.Request{
		Symbols: []string{
			"",
			"job", "production/service_a", // 1, 2
			"instance", "host1", // 3, 4
			"__name__", "normal_metric2", // 5, 6
			"joo", "kar", // 7, 8
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
				Samples:    []writev2.Sample{{Value: 11, Timestamp: 11}},
			},
		},
	}

	// This metric is the result of target_info and metric1.
	expectedMetrics1 := func() pmetric.Metrics {
		metrics := pmetric.NewMetrics()
		rm := metrics.ResourceMetrics().AppendEmpty()
		attrs := rm.Resource().Attributes()
		attrs.PutStr("service.name", "production/service_a")
		attrs.PutStr("service.instance.id", "host1")
		attrs.PutStr("machine_type", "n1-standard-1")
		attrs.PutStr("cloud_provider", "gcp")
		attrs.PutStr("region", "us-central1")

		sm := rm.ScopeMetrics().AppendEmpty()
		sm.Scope().SetName("OpenTelemetry Collector")
		sm.Scope().SetVersion("latest")

		m1 := sm.Metrics().AppendEmpty()
		m1.SetName("normal_metric")
		m1.SetUnit("")
		m1.SetDescription("")

		dp1 := m1.SetEmptyGauge().DataPoints().AppendEmpty()
		dp1.SetDoubleValue(1.0)
		dp1.SetTimestamp(pcommon.Timestamp(1 * int64(time.Millisecond)))
		dp1.Attributes().PutStr("foo", "bar")

		return metrics
	}()

	// Result of metric2.
	expectedMetrics2 := func() pmetric.Metrics {
		metrics := pmetric.NewMetrics()
		rm := metrics.ResourceMetrics().AppendEmpty()
		attrs := rm.Resource().Attributes()
		attrs.PutStr("service.name", "production/service_b")
		attrs.PutStr("service.instance.id", "host2")

		sm := rm.ScopeMetrics().AppendEmpty()
		sm.Scope().SetName("OpenTelemetry Collector")
		sm.Scope().SetVersion("latest")

		m2 := sm.Metrics().AppendEmpty()
		m2.SetName("different_metric")
		m2.SetUnit("")

		dp1 := m2.SetEmptyGauge().DataPoints().AppendEmpty()
		dp1.SetDoubleValue(2.0)
		dp1.SetTimestamp(pcommon.Timestamp(2 * int64(time.Millisecond)))
		dp1.Attributes().PutStr("baz", "qux")

		return metrics
	}()

	// Result of metric1_1.
	expectedMetrics1_1 := func() pmetric.Metrics {
		metrics := pmetric.NewMetrics()
		rm := metrics.ResourceMetrics().AppendEmpty()
		attrs := rm.Resource().Attributes()
		attrs.PutStr("service.name", "production/service_a")
		attrs.PutStr("service.instance.id", "host1")

		sm := rm.ScopeMetrics().AppendEmpty()
		sm.Scope().SetName("OpenTelemetry Collector")
		sm.Scope().SetVersion("latest")

		m1_1 := sm.Metrics().AppendEmpty()
		m1_1.SetName("normal_metric2")
		m1_1.SetUnit("")

		dp1_1 := m1_1.SetEmptyGauge().DataPoints().AppendEmpty()
		dp1_1.SetDoubleValue(11.0)
		dp1_1.SetTimestamp(pcommon.Timestamp(11 * int64(time.Millisecond)))
		dp1_1.Attributes().PutStr("joo", "kar")

		return metrics
	}()

	mockConsumer := new(mockConsumer)
	prwReceiver.nextConsumer = mockConsumer

	ts := httptest.NewServer(http.HandlerFunc(prwReceiver.handlePRW))
	defer ts.Close()

	for _, req := range []*writev2.Request{targetInfoRequest, metric1, metric2, metric1_1} {
		pBuf := proto.NewBuffer(nil)
		err := pBuf.Marshal(req)
		assert.NoError(t, err)

		resp, err := http.Post(
			ts.URL,
			fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType),
			bytes.NewBuffer(pBuf.Bytes()),
		)
		assert.NoError(t, err)

		body, err := io.ReadAll(resp.Body)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, resp.StatusCode, string(body))
	}

	// As target_info and metric1 have the same job/instance, they generate the same end metric: mockConsumer.metrics[0].
	assert.NoError(t, pmetrictest.CompareMetrics(expectedMetrics1, mockConsumer.metrics[0]))
	// As metric2 have different job/instance, it generates a different end metric: mockConsumer.metrics[1]. At this point, the cache is full it should evict the target_info metric to store the metric2.
	assert.NoError(t, pmetrictest.CompareMetrics(expectedMetrics2, mockConsumer.metrics[1]))
	// As just have 1 slot in the cache, but the cache for metric1 was evicted, this metric1_1 should generate a new resource metric, even having the same job/instance than the metric1.
	assert.NoError(t, pmetrictest.CompareMetrics(expectedMetrics1_1, mockConsumer.metrics[2]))
}

// TestResourceCacheEvictionsAreCounted asserts that every entry evicted from the
// resource metrics cache is reported in the receiver's internal telemetry.
func TestResourceCacheEvictionsAreCounted(t *testing.T) {
	tel := componenttest.NewTelemetry()
	defer func() { require.NoError(t, tel.Shutdown(t.Context())) }()

	settings := metadatatest.NewSettings(tel)
	prwReceiver, err := NewFactory().CreateMetrics(t.Context(), settings, createDefaultConfig(), consumertest.NewNop())
	require.NoError(t, err)
	writeReceiver := prwReceiver.(*prometheusRemoteWriteReceiver)
	// Purge before the telemetry shutdown above so the evictions it triggers are still recorded.
	defer writeReceiver.rmCache.Purge()

	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             component.MustNewID("test"),
		Transport:              "http",
		ReceiverCreateSettings: settings,
	})
	require.NoError(t, err)
	writeReceiver.obsrecv = obsrecv

	// Shrink the still empty cache so that every new job/instance pair evicts the previous one.
	require.Zero(t, writeReceiver.rmCache.Resize(1))

	ts := httptest.NewServer(http.HandlerFunc(writeReceiver.handlePRW))
	defer ts.Close()

	const pairs = 3
	for i := range pairs {
		req := &writev2.Request{
			Symbols: []string{
				"",
				"__name__", "normal_metric", // 1, 2
				"job", fmt.Sprintf("service_%d", i), // 3, 4
				"instance", fmt.Sprintf("host_%d", i), // 5, 6
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				},
			},
		}
		pBuf := proto.NewBuffer(nil)
		require.NoError(t, pBuf.Marshal(req))

		resp, err := http.Post(
			ts.URL,
			fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType),
			bytes.NewBuffer(pBuf.Bytes()),
		)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusNoContent, resp.StatusCode, string(body))
	}

	// The first pair fills the single slot; each of the following pairs evicts one entry.
	metadatatest.AssertEqualReceiverPrometheusremotewriteResourceCacheEvictions(t, tel,
		[]metricdata.DataPoint[int64]{{Value: pairs - 1}},
		metricdatatest.IgnoreTimestamp())
}

// setupMetricsReceiverWithConfig creates a receiver from the given config, so tests can
// exercise settings such as resource_cache_size the way a user would set them.
func setupMetricsReceiverWithConfig(t *testing.T, cfg *Config, nextConsumer consumer.Metrics) *prometheusRemoteWriteReceiver {
	t.Helper()

	require.NoError(t, cfg.Validate())
	prwReceiver, err := NewFactory().CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, nextConsumer)
	require.NoError(t, err)
	require.NotNil(t, prwReceiver, "metrics receiver creation failed")

	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             component.MustNewID("test"),
		Transport:              "http",
		ReceiverCreateSettings: receivertest.NewNopSettings(metadata.Type),
	})
	require.NoError(t, err)

	writeReceiver := prwReceiver.(*prometheusRemoteWriteReceiver)
	writeReceiver.obsrecv = obsrecv
	t.Cleanup(func() {
		writeReceiver.rmCache.Purge()
	})

	return writeReceiver
}

// TestResourceCacheSizeKeepsTargetInfoAcrossRequests is the regression guard for
// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52195:
// a Prometheus server with more job/instance pairs than the resource cache can hold
// evicts entries on every request, so metrics sent after target_info lose the
// target_info resource attributes and end up in a separate resource.
// With resource_cache_size at or above the number of pairs every metric keeps them.
func TestResourceCacheSizeKeepsTargetInfoAcrossRequests(t *testing.T) {
	const pairs = 3

	// Symbols shared by both requests: the job/instance pairs, the metric names and the
	// extra target_info label that must survive as a resource attribute.
	symbols := []string{""}
	symbolRef := func(s string) uint32 {
		for i, existing := range symbols {
			if existing == s {
				return uint32(i)
			}
		}
		symbols = append(symbols, s)
		return uint32(len(symbols) - 1)
	}
	nameRef := symbolRef("__name__")
	jobRef := symbolRef("job")
	instanceRef := symbolRef("instance")
	regionRef := symbolRef("region")
	regionValueRef := symbolRef("us-central1")
	targetInfoRef := symbolRef("target_info")
	normalMetricRef := symbolRef("normal_metric")

	targetInfoRequest := &writev2.Request{}
	metricsRequest := &writev2.Request{}
	for i := range pairs {
		jobValueRef := symbolRef(fmt.Sprintf("service_%d", i))
		instanceValueRef := symbolRef(fmt.Sprintf("host_%d", i))
		targetInfoRequest.Timeseries = append(targetInfoRequest.Timeseries, writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
			LabelsRefs: []uint32{nameRef, targetInfoRef, jobRef, jobValueRef, instanceRef, instanceValueRef, regionRef, regionValueRef},
			Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
		})
		metricsRequest.Timeseries = append(metricsRequest.Timeseries, writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
			LabelsRefs: []uint32{nameRef, normalMetricRef, jobRef, jobValueRef, instanceRef, instanceValueRef},
			Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
		})
	}
	targetInfoRequest.Symbols = symbols
	metricsRequest.Symbols = symbols

	tests := []struct {
		name              string
		resourceCacheSize int
		// allEnriched is whether every resource of the second request still carries the
		// "region" attribute learned from target_info in the first request.
		allEnriched bool
	}{
		{
			name:              "cache smaller than the number of job/instance pairs",
			resourceCacheSize: pairs - 1,
			// The pairs evicted after the first request are cache misses in the second one:
			// each miss stores a bare job/instance resource and evicts another entry.
			allEnriched: false,
		},
		{
			name:              "cache holds every job/instance pair",
			resourceCacheSize: pairs,
			allEnriched:       true,
		},
		{
			name:              "cache larger than the number of job/instance pairs",
			resourceCacheSize: pairs * 10,
			allEnriched:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.ResourceCacheSize = tt.resourceCacheSize
			mockConsumer := new(mockConsumer)
			prwReceiver := setupMetricsReceiverWithConfig(t, cfg, mockConsumer)

			ts := httptest.NewServer(http.HandlerFunc(prwReceiver.handlePRW))
			defer ts.Close()

			for _, req := range []*writev2.Request{targetInfoRequest, metricsRequest} {
				pBuf := proto.NewBuffer(nil)
				require.NoError(t, pBuf.Marshal(req))

				resp, err := http.Post(
					ts.URL,
					fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType),
					bytes.NewBuffer(pBuf.Bytes()),
				)
				require.NoError(t, err)
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				require.Equal(t, http.StatusNoContent, resp.StatusCode, string(body))
			}

			// The first request only carries target_info, which is stored in the cache and
			// never forwarded as a metric; only the second request reaches the consumer.
			require.Len(t, mockConsumer.metrics, 1)
			rms := mockConsumer.metrics[0].ResourceMetrics()
			// Within one request the receiver never splits a job/instance pair.
			require.Equal(t, pairs, rms.Len())

			enriched := 0
			for i := 0; i < rms.Len(); i++ {
				attrs := rms.At(i).Resource().Attributes()
				_, hasServiceName := attrs.Get("service.name")
				assert.True(t, hasServiceName, "resource %d lost its job label", i)
				if region, ok := attrs.Get("region"); ok {
					assert.Equal(t, "us-central1", region.Str())
					enriched++
				}
			}
			if tt.allEnriched {
				assert.Equal(t, pairs, enriched, "every resource should carry the target_info attributes")
			} else {
				assert.Less(t, enriched, pairs, "some resources should have lost the target_info attributes")
			}
		})
	}
}

func buildMetaDataMapByID(ms pmetric.Metrics) map[string]map[string]any {
	result := make(map[string]map[string]any)
	for i := 0; i < ms.ResourceMetrics().Len(); i++ {
		rm := ms.ResourceMetrics().At(i)
		resourceID := identity.OfResource(rm.Resource()).String()
		for j := 0; j < rm.ScopeMetrics().Len(); j++ {
			sm := rm.ScopeMetrics().At(j)
			scopeName := sm.Scope().Name()
			scopeVersion := sm.Scope().Version()
			for k := 0; k < sm.Metrics().Len(); k++ {
				m := sm.Metrics().At(k)
				metricID := fmt.Sprintf("%s:%s:%s:%s:%s",
					resourceID,
					scopeName,
					scopeVersion,
					m.Name(),
					m.Unit(),
				)
				result[metricID] = m.Metadata().AsRaw()
			}
		}
	}
	return result
}

// TestConcurrentRequestsforSameResourceAttributes asserts the receiver and its cache work even with concurrent requests
func TestConcurrentRequestsforSameResourceAttributes(t *testing.T) {
	mockConsumer := &mockConsumer{}
	prwReceiver := setupMetricsReceiver(t)
	prwReceiver.nextConsumer = mockConsumer

	ts := httptest.NewServer(http.HandlerFunc(prwReceiver.handlePRW))
	defer ts.Close()

	// Create multiple requests with the same job/instance labels (triggering cache key collision)
	createRequest := func(metricName string, value float64, timestamp int64) *writev2.Request {
		return &writev2.Request{
			Symbols: []string{
				"",                     // 0
				"__name__", metricName, // 1, 2
				"job", "test_job", // 3, 4
				"instance", "test_instance", // 5, 6
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: value, Timestamp: timestamp}},
				},
			},
		}
	}

	requests := []*writev2.Request{}
	for i := range 5 {
		requests = append(requests, createRequest("metric_"+strconv.Itoa(i+1), float64(i+1)*10, int64(i+1)*1000))
	}

	var wg sync.WaitGroup
	var httpResults []int
	var mu sync.Mutex

	for _, req := range requests {
		wg.Add(1)
		go func(request *writev2.Request) {
			defer wg.Done()

			pBuf := proto.NewBuffer(nil)
			err := pBuf.Marshal(request)
			assert.NoError(t, err)

			resp, err := http.Post(
				ts.URL,
				fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType),
				bytes.NewBuffer(pBuf.Bytes()),
			)
			assert.NoError(t, err)
			defer resp.Body.Close()

			mu.Lock()
			httpResults = append(httpResults, resp.StatusCode)
			mu.Unlock()
		}(req)
	}
	wg.Wait()

	// Give some time for async processing
	time.Sleep(100 * time.Millisecond)

	mockConsumer.mu.Lock()
	totalDataPoints := mockConsumer.dataPoints
	mockConsumer.mu.Unlock()

	// Verify all HTTP requests succeeded
	for i, status := range httpResults {
		assert.Equal(t, http.StatusNoContent, status, "Request %d should return 204", i+1)
	}

	// The expected behavior is:
	// - All HTTP requests return 204 (success)
	// - All 5 data points are present (no data loss)
	// - We have 5 resource attributes, each with 1 data point. The resource attributes are equal since they have the same job/instance labels.
	// - The cache should have a single resource attribute.
	assert.Equal(t, 5, totalDataPoints)
	assert.Equal(t, 1, prwReceiver.rmCache.Len())

	// Verify thread safety: Check that metrics are properly consolidated without corruption
	for i, metrics := range mockConsumer.metrics {
		if metrics.DataPointCount() > 0 {
			resourceMetrics := metrics.ResourceMetrics()
			for j := 0; j < resourceMetrics.Len(); j++ {
				rm := resourceMetrics.At(j)
				scopeMetrics := rm.ScopeMetrics()
				for k := 0; k < scopeMetrics.Len(); k++ {
					scope := scopeMetrics.At(k)
					metricsCount := scope.Metrics().Len()
					if metricsCount != 1 {
						t.Errorf("Batch %d: Found %d datapoints when it should be 1", i+1, metricsCount)
					}
				}
			}
		}
	}
}

// setupMetricsReceiverWithConsumer creates a receiver with a custom consumer for testing.
// sendPRW passes a remote write 2.0 request to handlePRW. It is called without the confighttp
// middleware, so the body is not compressed.
func sendPRW(t *testing.T, prwReceiver *prometheusRemoteWriteReceiver, request *writev2.Request) *http.Response {
	t.Helper()
	pBuf := proto.NewBuffer(nil)
	require.NoError(t, pBuf.Marshal(request))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewBuffer(pBuf.Bytes()))
	req.Header.Set("Content-Type", fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType))
	w := httptest.NewRecorder()
	prwReceiver.handlePRW(w, req)
	return w.Result()
}

func setupMetricsReceiverWithConsumer(t *testing.T, nextConsumer consumer.Metrics) *prometheusRemoteWriteReceiver {
	t.Helper()
	return setupMetricsReceiverWithConfig(t, createDefaultConfig().(*Config), nextConsumer)
}

func TestHandlePRWConsumerResponse(t *testing.T) {
	// Create a valid request with metrics.
	request := &writev2.Request{
		Symbols: []string{"", "__name__", "test_metric", "job", "test-job", "instance", "test-instance"},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
			},
		},
	}

	pBuf := proto.NewBuffer(nil)
	err := pBuf.Marshal(request)
	require.NoError(t, err)

	// Send raw protobuf body - in production the confighttp middleware decompresses
	// but in tests we call handlePRW directly without middleware.
	rawBody := pBuf.Bytes()

	t.Run("success returns 204", func(t *testing.T) {
		sink := &consumertest.MetricsSink{}
		prwReceiver := setupMetricsReceiverWithConsumer(t, sink)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewBuffer(rawBody))
		req.Header.Set("Content-Type", fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType))

		w := httptest.NewRecorder()
		prwReceiver.handlePRW(w, req)
		resp := w.Result()

		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Len(t, sink.AllMetrics(), 1)
	})

	t.Run("retryable error returns 500 and leaves Written headers at zero and rmCache untouched", func(t *testing.T) {
		prwReceiver := setupMetricsReceiverWithConsumer(t, consumertest.NewErr(errors.New("temporary failure")))

		req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewBuffer(rawBody))
		req.Header.Set("Content-Type", fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType))

		w := httptest.NewRecorder()
		prwReceiver.handlePRW(w, req)
		resp := w.Result()

		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		for _, header := range []string{
			"X-Prometheus-Remote-Write-Samples-Written",
			"X-Prometheus-Remote-Write-Histograms-Written",
			"X-Prometheus-Remote-Write-Exemplars-Written",
		} {
			assert.Equal(t, "0", resp.Header.Get(header), header)
		}
		assert.Equal(t, 0, prwReceiver.rmCache.Len())
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Contains(t, string(body), "temporary failure")
	})

	t.Run("permanent error returns 400 and leaves Written headers at zero and rmCache untouched", func(t *testing.T) {
		prwReceiver := setupMetricsReceiverWithConsumer(t, consumertest.NewErr(consumererror.NewPermanent(errors.New("permanent failure"))))

		// Include target_info in the failing request to verify rmCache is not updated when ConsumeMetrics fails.
		withTargetInfo := &writev2.Request{
			Symbols: []string{"", "__name__", "target_info", "test_metric", "job", "test-job", "instance", "test-instance", "region", "us-west"},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 4, 5, 6, 7, 8, 9},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				},
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 3, 4, 5, 6, 7},
					Samples:    []writev2.Sample{{Value: 2, Timestamp: 1}},
				},
			},
		}
		tiBuf := proto.NewBuffer(nil)
		require.NoError(t, tiBuf.Marshal(withTargetInfo))

		req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewBuffer(tiBuf.Bytes()))
		req.Header.Set("Content-Type", fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType))

		w := httptest.NewRecorder()
		prwReceiver.handlePRW(w, req)
		resp := w.Result()

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		for _, header := range []string{
			"X-Prometheus-Remote-Write-Samples-Written",
			"X-Prometheus-Remote-Write-Histograms-Written",
			"X-Prometheus-Remote-Write-Exemplars-Written",
		} {
			assert.Equal(t, "0", resp.Header.Get(header), header)
		}
		assert.Equal(t, 0, prwReceiver.rmCache.Len())
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Contains(t, string(body), "permanent failure")
	})

	t.Run("corrupt protobuf returns 400 with zero Written headers", func(t *testing.T) {
		prwReceiver := setupMetricsReceiverWithConsumer(t, consumertest.NewNop())

		req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewBuffer([]byte("not a valid protobuf")))
		req.Header.Set("Content-Type", fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType))

		w := httptest.NewRecorder()
		prwReceiver.handlePRW(w, req)
		resp := w.Result()

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		for _, header := range []string{
			"X-Prometheus-Remote-Write-Samples-Written",
			"X-Prometheus-Remote-Write-Histograms-Written",
			"X-Prometheus-Remote-Write-Exemplars-Written",
		} {
			assert.Equal(t, "0", resp.Header.Get(header), header)
		}
	})
}

type mutatingMetricsConsumer struct{}

func (*mutatingMetricsConsumer) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: true}
}

func (*mutatingMetricsConsumer) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		attrs := md.ResourceMetrics().At(i).Resource().Attributes()
		attrs.Remove("service.name")
		attrs.PutStr("mutated_by_consumer", "true")
	}
	dest := pmetric.NewMetrics()
	md.ResourceMetrics().MoveAndAppendTo(dest.ResourceMetrics())
	return nil
}

// TestEndMetricsOpReportsDataPointCount verifies that EndMetricsOp is called with the
// number of data points, not the number of resource metric groups, even when downstream
// consumers mutate or move the metric data.
// See: https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/48306
// See: https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52819
func TestEndMetricsOpReportsDataPointCount(t *testing.T) {
	// Build a request with 3 gauge time series all from the same job/instance.
	// ResourceMetrics().Len() == 1, but DataPointCount() == 3.
	request := &writev2.Request{
		Symbols: []string{
			"",              // 0 - required empty string
			"__name__",      // 1
			"gauge_a",       // 2
			"gauge_b",       // 3
			"gauge_c",       // 4
			"job",           // 5
			"test-job",      // 6
			"instance",      // 7
			"test-instance", // 8
		},
		Timeseries: []writev2.TimeSeries{
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 2, 5, 6, 7, 8},
				Samples:    []writev2.Sample{{Value: 1.0, Timestamp: 1000}},
			},
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 3, 5, 6, 7, 8},
				Samples:    []writev2.Sample{{Value: 2.0, Timestamp: 1000}},
			},
			{
				Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
				LabelsRefs: []uint32{1, 4, 5, 6, 7, 8},
				Samples:    []writev2.Sample{{Value: 3.0, Timestamp: 1000}},
			},
		},
	}
	pBuf := proto.NewBuffer(nil)
	err := pBuf.Marshal(request)
	require.NoError(t, err)

	receiverID := component.NewIDWithName(metadata.Type, "test")
	tt := componenttest.NewTelemetry()
	defer func() {
		require.NoError(t, tt.Shutdown(t.Context()))
	}()

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.TelemetrySettings = tt.NewTelemetrySettings()
	settings.ID = receiverID

	prwReceiver, err := factory.CreateMetrics(t.Context(), settings, cfg, &mutatingMetricsConsumer{})
	require.NoError(t, err)

	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             receiverID,
		Transport:              "http",
		ReceiverCreateSettings: settings,
	})
	require.NoError(t, err)
	prwReceiver.(*prometheusRemoteWriteReceiver).obsrecv = obsrecv

	writeReceiver := prwReceiver.(*prometheusRemoteWriteReceiver)
	t.Cleanup(func() {
		writeReceiver.rmCache.Purge()
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewBuffer(pBuf.Bytes()))
	req.Header.Set("Content-Type", fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType))
	w := httptest.NewRecorder()
	writeReceiver.handlePRW(w, req)

	assert.Equal(t, http.StatusNoContent, w.Result().StatusCode)
	require.Equal(t, 1, writeReceiver.rmCache.Len())
	for _, cachedRM := range writeReceiver.rmCache.Values() {
		serviceName, ok := cachedRM.Resource().Attributes().Get("service.name")
		require.True(t, ok, "cached resource must keep unmutated service.name")
		assert.Equal(t, "test-job", serviceName.Str())
		_, polluted := cachedRM.Resource().Attributes().Get("mutated_by_consumer")
		assert.False(t, polluted, "downstream consumer mutations must not pollute rmCache")
	}

	// The accepted metric points must equal the data point count (3), not the
	// resource group count (1). This also verifies data point count is preserved
	// even when downstream consumers mutate the data (#48306, #52819).
	got, err := tt.GetMetric("otelcol_receiver_accepted_metric_points")
	require.NoError(t, err)
	metricdatatest.AssertEqual(t,
		metricdata.Metrics{
			Name:        "otelcol_receiver_accepted_metric_points",
			Description: "Number of metric points successfully pushed into the pipeline. [Alpha]",
			Unit:        "{datapoint}",
			Data: metricdata.Sum[int64]{
				Temporality: metricdata.CumulativeTemporality,
				IsMonotonic: true,
				DataPoints: []metricdata.DataPoint[int64]{
					{
						Attributes: otelattr.NewSet(
							otelattr.String("receiver", receiverID.String()),
							otelattr.String("transport", "http"),
						),
						Value: 3, // 3 data points, not 1 (resource count)
					},
				},
			},
		}, got, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
}

// TestInvalidSchemaLogging verifies that invalid histogram schemas trigger debug logs
func TestInvalidSchemaLogging(t *testing.T) {
	core, obs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = logger

	prwReceiver, err := factory.CreateMetrics(t.Context(), settings, cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NotNil(t, prwReceiver)

	receiverID := component.MustNewID("test")
	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             receiverID,
		Transport:              "http",
		ReceiverCreateSettings: settings,
	})
	require.NoError(t, err)

	prwReceiver.(*prometheusRemoteWriteReceiver).obsrecv = obsrecv
	writeReceiver := prwReceiver.(*prometheusRemoteWriteReceiver)
	t.Cleanup(func() {
		writeReceiver.rmCache.Purge()
	})

	request := &writev2.Request{
		Symbols: []string{
			"",
			"__name__", "test_invalid_histogram",
			"job", "test_job",
			"instance", "test_instance",
		},
		Timeseries: []writev2.TimeSeries{
			{
				LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
				Metadata: writev2.Metadata{
					Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM,
				},
				Histograms: []writev2.Histogram{
					{
						Timestamp: 123456789,
						Schema:    -10, // Invalid schema
						Sum:       100.5,
						Count:     &writev2.Histogram_CountInt{CountInt: 50},
						PositiveSpans: []writev2.BucketSpan{
							{Offset: 0, Length: 2},
						},
						PositiveDeltas: []int64{10, 15},
					},
				},
			},
		},
	}

	metrics, stats, err := writeReceiver.translateV2(t.Context(), request)
	require.NoError(t, err)
	assert.Equal(t, 0, metrics.MetricCount())
	assert.Equal(t, 0, stats.Histograms)

	// Verify that debug log was emitted for the invalid schema
	logs := obs.All()
	require.Len(t, logs, 1, "Expected 1 debug log for invalid schema")

	// Check log entry
	assert.Equal(t, "Dropping histogram with invalid schema", logs[0].Message)
	assert.Equal(t, "test_invalid_histogram", logs[0].ContextMap()["metric_name"])
	assert.Equal(t, int32(-10), logs[0].ContextMap()["schema"])
	assert.Equal(t, "test_job", logs[0].ContextMap()["job"])
	assert.Equal(t, "test_instance", logs[0].ContextMap()["instance"])
	assert.Equal(t, int64(123456789), logs[0].ContextMap()["timestamp"])
}

// droppedSeriesRequest builds a request carrying a classic histogram family, a summary family and
// a counter. With typed metadata the first two families are dropped by design; without it every
// series is translated to an untyped gauge. The two shapes share the samples and exemplars so
// that the written stats can be compared against the same sent counts.
func droppedSeriesRequest(typed bool) *writev2.Request {
	symbols := []string{
		"",
		"__name__",              // 1
		"test_histogram_bucket", // 2
		"test_histogram_sum",    // 3
		"test_histogram_count",  // 4
		"test_summary",          // 5
		"test_summary_sum",      // 6
		"test_summary_count",    // 7
		"test_counter_total",    // 8
		"job", "test_job",       // 9, 10
		"instance", "test_instance", // 11, 12
		"le", "1", "+Inf", // 13, 14, 15
		"quantile", "0.5", "0.99", // 16, 17, 18
		"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 19, 20
	}
	metricType := func(typed bool, t writev2.Metadata_MetricType) writev2.Metadata {
		if !typed {
			return writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_UNSPECIFIED}
		}
		return writev2.Metadata{Type: t}
	}
	sample := []writev2.Sample{{Value: 1, Timestamp: 1}}
	exemplar := []writev2.Exemplar{{LabelsRefs: []uint32{19, 20}, Value: 1.5, Timestamp: 1}}
	histogram := metricType(typed, writev2.Metadata_METRIC_TYPE_HISTOGRAM)
	summary := metricType(typed, writev2.Metadata_METRIC_TYPE_SUMMARY)
	counter := metricType(typed, writev2.Metadata_METRIC_TYPE_COUNTER)
	return &writev2.Request{
		Symbols: symbols,
		Timeseries: []writev2.TimeSeries{
			{Metadata: histogram, LabelsRefs: []uint32{1, 2, 11, 12, 9, 10, 13, 14}, Samples: sample},
			{Metadata: histogram, LabelsRefs: []uint32{1, 2, 11, 12, 9, 10, 13, 15}, Samples: sample, Exemplars: exemplar},
			{Metadata: histogram, LabelsRefs: []uint32{1, 3, 11, 12, 9, 10}, Samples: sample},
			{Metadata: histogram, LabelsRefs: []uint32{1, 4, 11, 12, 9, 10}, Samples: sample},
			{Metadata: summary, LabelsRefs: []uint32{1, 5, 11, 12, 9, 10, 16, 17}, Samples: sample},
			{Metadata: summary, LabelsRefs: []uint32{1, 5, 11, 12, 9, 10, 16, 18}, Samples: sample, Exemplars: exemplar},
			{Metadata: summary, LabelsRefs: []uint32{1, 6, 11, 12, 9, 10}, Samples: sample},
			{Metadata: summary, LabelsRefs: []uint32{1, 7, 11, 12, 9, 10}, Samples: sample},
			{
				Metadata:   counter,
				LabelsRefs: []uint32{1, 8, 11, 12, 9, 10},
				Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}, {Value: 2, Timestamp: 2}},
				Exemplars:  exemplar,
			},
		},
	}
}

// sentStats counts what a sender puts in a request. Prometheus subtracts the Written response
// headers from these counts and reports any positive difference as failed samples.
func sentStats(req *writev2.Request) remote.WriteResponseStats {
	stats := remote.WriteResponseStats{Confirmed: true}
	for i := range req.Timeseries {
		ts := &req.Timeseries[i]
		stats.Samples += len(ts.Samples)
		stats.Histograms += len(ts.Histograms)
		stats.Exemplars += len(ts.Exemplars)
	}
	return stats
}

func TestDroppedSeriesAreCountedAsWritten(t *testing.T) {
	for _, tc := range []struct {
		name string
		// typed sends the metadata a Prometheus started with --enable-feature=metadata-wal-records sends.
		typed               bool
		expectedMetricNames map[string]pmetric.MetricType
		expectedDataPoints  int
	}{
		{
			name:  "with metadata the classic histogram and summary series are dropped but still counted",
			typed: true,
			expectedMetricNames: map[string]pmetric.MetricType{
				"test_counter_total": pmetric.MetricTypeSum,
			},
			expectedDataPoints: 2,
		},
		{
			// Nothing changes without metadata: every series is an untyped gauge and was already
			// counted before this regression test existed.
			name:  "without metadata every series is written as an untyped gauge",
			typed: false,
			expectedMetricNames: map[string]pmetric.MetricType{
				"test_histogram_bucket": pmetric.MetricTypeGauge,
				"test_histogram_sum":    pmetric.MetricTypeGauge,
				"test_histogram_count":  pmetric.MetricTypeGauge,
				"test_summary":          pmetric.MetricTypeGauge,
				"test_summary_sum":      pmetric.MetricTypeGauge,
				"test_summary_count":    pmetric.MetricTypeGauge,
				"test_counter_total":    pmetric.MetricTypeGauge,
			},
			expectedDataPoints: 10,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := droppedSeriesRequest(tc.typed)
			sink := &consumertest.MetricsSink{}
			prwReceiver := setupMetricsReceiverWithConsumer(t, sink)

			pBuf := proto.NewBuffer(nil)
			require.NoError(t, pBuf.Marshal(request))
			// handlePRW is called without the confighttp middleware, so the body is not compressed.
			req := httptest.NewRequest(http.MethodPost, "/api/v1/write", bytes.NewBuffer(pBuf.Bytes()))
			req.Header.Set("Content-Type", fmt.Sprintf("application/x-protobuf;proto=%s", remoteapi.WriteV2MessageType))
			w := httptest.NewRecorder()
			prwReceiver.handlePRW(w, req)
			resp := w.Result()
			defer resp.Body.Close()

			require.Equal(t, http.StatusNoContent, resp.StatusCode)
			// The headers are what the sender compares against what it sent: any difference is
			// reported as failed samples and logged as a partial write.
			written, err := remote.ParseWriteResponseStats(resp)
			require.NoError(t, err)
			assert.Equal(t, sentStats(request), written)

			require.Len(t, sink.AllMetrics(), 1)
			metrics := sink.AllMetrics()[0]
			assert.Equal(t, tc.expectedDataPoints, metrics.DataPointCount())
			gotMetricNames := make(map[string]pmetric.MetricType)
			for _, rm := range metrics.ResourceMetrics().All() {
				for _, sm := range rm.ScopeMetrics().All() {
					for _, m := range sm.Metrics().All() {
						gotMetricNames[m.Name()] = m.Type()
					}
				}
			}
			assert.Equal(t, tc.expectedMetricNames, gotMetricNames)
		})
	}
}

func TestDroppedSeriesAreCountedInTelemetry(t *testing.T) {
	tel := componenttest.NewTelemetry()
	defer func() { require.NoError(t, tel.Shutdown(t.Context())) }()

	prwReceiver, err := NewFactory().CreateMetrics(t.Context(), metadatatest.NewSettings(tel), createDefaultConfig(), consumertest.NewNop())
	require.NoError(t, err)
	writeReceiver := prwReceiver.(*prometheusRemoteWriteReceiver)
	defer writeReceiver.rmCache.Purge()

	// Nothing is dropped without metadata. With it, each request drops four classic histogram
	// series and four summary series.
	_, _, err = writeReceiver.translateV2(t.Context(), droppedSeriesRequest(false))
	require.NoError(t, err)
	for range 2 {
		_, _, err = writeReceiver.translateV2(t.Context(), droppedSeriesRequest(true))
		require.NoError(t, err)
	}

	metadatatest.AssertEqualReceiverPrometheusremotewriteDroppedSeries(t, tel,
		[]metricdata.DataPoint[int64]{
			{Attributes: otelattr.NewSet(otelattr.String("metric_type", "classic_histogram")), Value: 8},
			{Attributes: otelattr.NewSet(otelattr.String("metric_type", "summary")), Value: 8},
		},
		metricdatatest.IgnoreTimestamp())
}

func TestDroppedSeriesAreLoggedAtDebug(t *testing.T) {
	core, obs := observer.New(zapcore.DebugLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)

	prwReceiver, err := NewFactory().CreateMetrics(t.Context(), settings, createDefaultConfig(), consumertest.NewNop())
	require.NoError(t, err)
	writeReceiver := prwReceiver.(*prometheusRemoteWriteReceiver)
	defer writeReceiver.rmCache.Purge()

	// Nothing is dropped without metadata, so nothing is logged.
	_, _, err = writeReceiver.translateV2(t.Context(), droppedSeriesRequest(false))
	require.NoError(t, err)
	require.Empty(t, obs.All())

	_, _, err = writeReceiver.translateV2(t.Context(), droppedSeriesRequest(true))
	require.NoError(t, err)

	// One Debug entry per dropped series, and nothing at Info or above.
	assert.Empty(t, obs.FilterLevelExact(zapcore.InfoLevel).All())
	assert.Empty(t, obs.FilterLevelExact(zapcore.WarnLevel).All())
	assert.Empty(t, obs.FilterLevelExact(zapcore.ErrorLevel).All())
	var got []map[string]any
	for _, entry := range obs.FilterLevelExact(zapcore.DebugLevel).All() {
		got = append(got, entry.ContextMap())
	}
	series := func(name, extra string) string {
		return `{__name__="` + name + `", instance="test_instance", job="test_job"` + extra + `}`
	}
	assert.Equal(t, []map[string]any{
		{"series": series("test_histogram_bucket", `, le="1"`), "metric_type": "classic_histogram"},
		{"series": series("test_histogram_bucket", `, le="+Inf"`), "metric_type": "classic_histogram"},
		{"series": series("test_histogram_sum", ""), "metric_type": "classic_histogram"},
		{"series": series("test_histogram_count", ""), "metric_type": "classic_histogram"},
		{"series": series("test_summary", `, quantile="0.5"`), "metric_type": "summary"},
		{"series": series("test_summary", `, quantile="0.99"`), "metric_type": "summary"},
		{"series": series("test_summary_sum", ""), "metric_type": "summary"},
		{"series": series("test_summary_count", ""), "metric_type": "summary"},
	}, got)

	// At Info, the default level, the Debug entries are not even built.
	infoCore, infoObs := observer.New(zapcore.InfoLevel)
	writeReceiver.settings.Logger = zap.New(infoCore)
	_, _, err = writeReceiver.translateV2(t.Context(), droppedSeriesRequest(true))
	require.NoError(t, err)
	assert.Empty(t, infoObs.All())
}

func TestInvalidUTF8SymbolReferences(t *testing.T) {
	t.Run("unreferenced invalid UTF-8 symbol does not reject valid series", func(t *testing.T) {
		sink := &consumertest.MetricsSink{}
		prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
		resp := sendPRW(t, prwReceiver, &writev2.Request{
			Symbols: []string{
				"",
				"__name__", "test_gauge", // 1, 2
				"job", "test_job", // 3, 4
				"instance", "host1", // 5, 6
				"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7, 8
				"\xff\xfe", // 9 (unreferenced)
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: 42, Timestamp: 1}},
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{7, 8}, Value: 42, Timestamp: 1}},
				},
			},
		})
		defer resp.Body.Close()

		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
		assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
		require.Len(t, sink.AllMetrics(), 1)
		assert.Equal(t, 1, sink.AllMetrics()[0].DataPointCount())
	})

	t.Run("empty request with unreferenced invalid UTF-8 symbol still returns 204", func(t *testing.T) {
		sink := &consumertest.MetricsSink{}
		prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
		resp := sendPRW(t, prwReceiver, &writev2.Request{
			Symbols: []string{"", "\xff\xfe"},
		})
		defer resp.Body.Close()

		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
		assert.Empty(t, sink.AllMetrics())
	})

	t.Run("valid multibyte UTF-8 and invalid UTF-8 sequences", func(t *testing.T) {
		cases := []struct {
			name   string
			symbol string
			valid  bool
		}{
			{name: "valid multibyte and emoji", symbol: "test🚀_äöü_测试", valid: true},
			{name: "replacement char U+FFFD", symbol: "\uFFFD", valid: true},
			{name: "invalid raw bytes", symbol: "\xff\xfe", valid: false},
			{name: "UTF-16 surrogate half", symbol: "\xed\xa0\x80", valid: false},
			{name: "truncated multibyte sequence", symbol: "\xc3", valid: false},
			{name: "overlong encoding", symbol: "\xc0\xaf", valid: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_gauge",
						"env", tc.symbol,
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
							LabelsRefs: []uint32{1, 2, 3, 4},
							Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
						},
					},
				})
				defer resp.Body.Close()

				if tc.valid {
					assert.Equal(t, http.StatusNoContent, resp.StatusCode)
					assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
					require.Len(t, sink.AllMetrics(), 1)
				} else {
					assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
					assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
					assert.Empty(t, sink.AllMetrics())
				}
			})
		}
	})

	t.Run("mixed valid and invalid UTF-8 exemplars on valid sample series", func(t *testing.T) {
		sink := &consumertest.MetricsSink{}
		prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
		resp := sendPRW(t, prwReceiver, &writev2.Request{
			Symbols: []string{
				"",
				"__name__", "test_counter", // 1, 2
				"job", "test_job", // 3, 4
				"instance", "host1", // 5, 6
				"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7, 8
				"bad_val", "\xff\xfe", // 9, 10
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: 10, Timestamp: 1}},
					Exemplars: []writev2.Exemplar{
						{LabelsRefs: []uint32{9, 10}, Value: 1, Timestamp: 1},
						{LabelsRefs: []uint32{7, 8}, Value: 2, Timestamp: 2},
					},
				},
			},
		})
		defer resp.Body.Close()

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
		assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
		require.Len(t, sink.AllMetrics(), 1)
		dp := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0)
		require.Equal(t, 1, dp.Exemplars().Len())
		assert.Equal(t, 2.0, dp.Exemplars().At(0).DoubleValue())
	})

	t.Run("all invalid UTF-8 exemplars on valid sample series forwards sample with zero exemplars", func(t *testing.T) {
		sink := &consumertest.MetricsSink{}
		prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
		resp := sendPRW(t, prwReceiver, &writev2.Request{
			Symbols: []string{
				"",
				"__name__", "test_counter",
				"bad_key", "\xff\xfe",
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
					LabelsRefs: []uint32{1, 2},
					Samples:    []writev2.Sample{{Value: 10, Timestamp: 1}},
					Exemplars: []writev2.Exemplar{
						{LabelsRefs: []uint32{3, 4}, Value: 1, Timestamp: 1},
					},
				},
			},
		})
		defer resp.Body.Close()

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
		require.Len(t, sink.AllMetrics(), 1)
		dp := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0)
		assert.Equal(t, 0, dp.Exemplars().Len())
	})

	t.Run("rejected series with same labels does not leak exemplars onto valid sibling", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			meta writev2.Metadata
		}{
			{
				name: "invalid UTF-8 UnitRef",
				meta: writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER, UnitRef: 9},
			},
			{
				name: "invalid UTF-8 HelpRef",
				meta: writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER, HelpRef: 9},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_counter", // 1, 2
						"job", "test_job", // 3, 4
						"instance", "host1", // 5, 6
						"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7, 8
						"\xff\xfe", // 9
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   tc.meta,
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
							Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
							Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{7, 8}, Value: 1, Timestamp: 1}},
						},
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
							Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
						},
					},
				})
				defer resp.Body.Close()

				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				require.Len(t, sink.AllMetrics(), 1)
				dp := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0)
				assert.Equal(t, 2.0, dp.DoubleValue())
				assert.Equal(t, 0, dp.Exemplars().Len())
			})
		}
	})

	t.Run("classic histogram and summary with invalid UTF-8 refs are rejected not dropped", func(t *testing.T) {
		for _, metricType := range []writev2.Metadata_MetricType{
			writev2.Metadata_METRIC_TYPE_HISTOGRAM,
			writev2.Metadata_METRIC_TYPE_SUMMARY,
		} {
			for _, tc := range []struct {
				name       string
				ts         writev2.TimeSeries
				wantErrStr string
			}{
				{
					name: "invalid label name",
					ts: writev2.TimeSeries{
						Metadata:   writev2.Metadata{Type: metricType},
						LabelsRefs: []uint32{1, 2, 3, 4},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
					wantErrStr: `invalid UTF-8 in label name "\xff\xfe"`,
				},
				{
					name: "invalid label value",
					ts: writev2.TimeSeries{
						Metadata:   writev2.Metadata{Type: metricType},
						LabelsRefs: []uint32{1, 2, 4, 3},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
					wantErrStr: `invalid UTF-8 in value for label "val"`,
				},
				{
					name: "invalid UnitRef",
					ts: writev2.TimeSeries{
						Metadata:   writev2.Metadata{Type: metricType, UnitRef: 3},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
					wantErrStr: "unit ref 3 contains invalid UTF-8",
				},
				{
					name: "invalid HelpRef",
					ts: writev2.TimeSeries{
						Metadata:   writev2.Metadata{Type: metricType, HelpRef: 3},
						LabelsRefs: []uint32{1, 2},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
					wantErrStr: "help ref 3 contains invalid UTF-8",
				},
			} {
				t.Run(metricType.String()+"/"+tc.name, func(t *testing.T) {
					tel := componenttest.NewTelemetry()
					defer func() { require.NoError(t, tel.Shutdown(t.Context())) }()

					prw, err := NewFactory().CreateMetrics(t.Context(), metadatatest.NewSettings(tel), createDefaultConfig(), consumertest.NewNop())
					require.NoError(t, err)
					writeReceiver := prw.(*prometheusRemoteWriteReceiver)
					obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
						ReceiverID:             component.MustNewID("test"),
						ReceiverCreateSettings: metadatatest.NewSettings(tel),
						Transport:              "http",
					})
					require.NoError(t, err)
					writeReceiver.obsrecv = obsrecv
					defer writeReceiver.rmCache.Purge()

					resp := sendPRW(t, writeReceiver, &writev2.Request{
						Symbols:    []string{"", "__name__", "test_metric", "\xff\xfe", "val"},
						Timeseries: []writev2.TimeSeries{tc.ts},
					})
					defer resp.Body.Close()

					body, err := io.ReadAll(resp.Body)
					require.NoError(t, err)
					assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
					assert.Contains(t, string(body), tc.wantErrStr)
					assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
					assert.Equal(t, 0, writeReceiver.rmCache.Len())

					var rm metricdata.ResourceMetrics
					require.NoError(t, tel.Reader.Collect(t.Context(), &rm))
					assert.Empty(t, rm.ScopeMetrics)
				})
			}
		}
	})

	t.Run("target_info with invalid UTF-8 does not mutate rmCache or count samples", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			ts         writev2.TimeSeries
			wantErrStr string
		}{
			{
				name: "invalid label name",
				ts: writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 8, 9},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				},
				wantErrStr: `invalid UTF-8 in label name "\xff\xfe"`,
			},
			{
				name: "invalid label value",
				ts: writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				},
				wantErrStr: `invalid UTF-8 in value for label "region"`,
			},
			{
				name: "invalid UnitRef",
				ts: writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, UnitRef: 8},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				},
				wantErrStr: "unit ref 8 contains invalid UTF-8",
			},
			{
				name: "invalid HelpRef",
				ts: writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, HelpRef: 8},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				},
				wantErrStr: "help ref 8 contains invalid UTF-8",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "target_info", // 1, 2
						"job", "test_job", // 3, 4
						"instance", "host1", // 5, 6
						"region", "\xff\xfe", "poison", // 7, 8, 9
					},
					Timeseries: []writev2.TimeSeries{tc.ts},
				})
				defer resp.Body.Close()

				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(body), tc.wantErrStr)
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				assert.Equal(t, 0, prwReceiver.rmCache.Len())
				assert.Empty(t, sink.AllMetrics())
			})
		}

		t.Run("rejected target_info does not enrich sibling or follow-up requests", func(t *testing.T) {
			for _, targetInfoFirst := range []bool{true, false} {
				order := "target_info after valid"
				if targetInfoFirst {
					order = "target_info before valid"
				}
				t.Run(order, func(t *testing.T) {
					sink := &consumertest.MetricsSink{}
					prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
					badTargetInfo := writev2.TimeSeries{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE, HelpRef: 10},
						LabelsRefs: []uint32{1, 2, 4, 5, 6, 7, 8, 9},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					}
					valid := writev2.TimeSeries{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 3, 4, 5, 6, 7},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					}
					series := []writev2.TimeSeries{valid, badTargetInfo}
					if targetInfoFirst {
						series = []writev2.TimeSeries{badTargetInfo, valid}
					}

					resp := sendPRW(t, prwReceiver, &writev2.Request{
						Symbols: []string{
							"",
							"__name__", "target_info", "normal_metric", // 1, 2, 3
							"job", "test_job", // 4, 5
							"instance", "host1", // 6, 7
							"region", "should_not_appear", // 8, 9
							"\xff\xfe", // 10
						},
						Timeseries: series,
					})
					defer resp.Body.Close()

					body, err := io.ReadAll(resp.Body)
					require.NoError(t, err)
					assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
					assert.Contains(t, string(body), "help ref 10 contains invalid UTF-8")
					assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
					require.Len(t, sink.AllMetrics(), 1)
					_, hasRegion := sink.AllMetrics()[0].ResourceMetrics().At(0).Resource().Attributes().Get("region")
					assert.False(t, hasRegion)

					require.Equal(t, 1, prwReceiver.rmCache.Len())
					for _, cached := range prwReceiver.rmCache.Values() {
						_, cachedHasRegion := cached.Resource().Attributes().Get("region")
						assert.False(t, cachedHasRegion)
					}

					followUp := sendPRW(t, prwReceiver, &writev2.Request{
						Symbols: []string{
							"",
							"__name__", "normal_metric",
							"job", "test_job",
							"instance", "host1",
						},
						Timeseries: []writev2.TimeSeries{
							{
								Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
								LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
								Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
							},
						},
					})
					defer followUp.Body.Close()

					assert.Equal(t, http.StatusNoContent, followUp.StatusCode)
					require.Len(t, sink.AllMetrics(), 2)
					_, hasRegion = sink.AllMetrics()[1].ResourceMetrics().At(0).Resource().Attributes().Get("region")
					assert.False(t, hasRegion)
				})
			}
		})
	})

	t.Run("native histogram with invalid UTF-8 refs is rejected with zero histograms and exemplars", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			ts         writev2.TimeSeries
			wantErrStr string
		}{
			{
				name: "invalid label name",
				ts: writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
					LabelsRefs: []uint32{1, 2, 3, 4},
					Histograms: exemplarHistogram([]int64{1, 1}),
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{5, 6}, Value: 1, Timestamp: 1}},
				},
				wantErrStr: `invalid UTF-8 in label name "\xff\xfe"`,
			},
			{
				name: "invalid label value",
				ts: writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
					LabelsRefs: []uint32{1, 2, 4, 3},
					Histograms: exemplarHistogram([]int64{1, 1}),
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{5, 6}, Value: 1, Timestamp: 1}},
				},
				wantErrStr: `invalid UTF-8 in value for label "val"`,
			},
			{
				name: "invalid UnitRef",
				ts: writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM, UnitRef: 3},
					LabelsRefs: []uint32{1, 2},
					Histograms: exemplarHistogram([]int64{1, 1}),
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{5, 6}, Value: 1, Timestamp: 1}},
				},
				wantErrStr: "unit ref 3 contains invalid UTF-8",
			},
			{
				name: "invalid HelpRef",
				ts: writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM, HelpRef: 3},
					LabelsRefs: []uint32{1, 2},
					Histograms: exemplarHistogram([]int64{1, 1}),
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{5, 6}, Value: 1, Timestamp: 1}},
				},
				wantErrStr: "help ref 3 contains invalid UTF-8",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_hist", // 1, 2
						"\xff\xfe", "val", // 3, 4
						"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 5, 6
					},
					Timeseries: []writev2.TimeSeries{tc.ts},
				})
				defer resp.Body.Close()

				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(body), tc.wantErrStr)
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				assert.Empty(t, sink.AllMetrics())
				assert.Equal(t, 0, prwReceiver.rmCache.Len())
			})
		}
	})

	t.Run("valid native histogram with invalid UTF-8 exemplars forwards histogram and valid exemplars", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			exemplars       []writev2.Exemplar
			wantExemplars   int
			wantExemplarVal float64
		}{
			{
				name: "mixed valid and invalid exemplars",
				exemplars: []writev2.Exemplar{
					{LabelsRefs: []uint32{9, 10}, Value: 1, Timestamp: 1},
					{LabelsRefs: []uint32{7, 8}, Value: 2, Timestamp: 2},
				},
				wantExemplars:   1,
				wantExemplarVal: 2.0,
			},
			{
				name: "all invalid exemplars",
				exemplars: []writev2.Exemplar{
					{LabelsRefs: []uint32{9, 10}, Value: 1, Timestamp: 1},
				},
				wantExemplars: 0,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_hist", // 1, 2
						"job", "test_job", // 3, 4
						"instance", "host1", // 5, 6
						"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7, 8
						"bad_val", "\xff\xfe", // 9, 10
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
							Histograms: exemplarHistogram([]int64{1, 1}),
							Exemplars:  tc.exemplars,
						},
					},
				})
				defer resp.Body.Close()

				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(body), `invalid UTF-8 in value for label "bad_val"`)
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, fmt.Sprintf("%d", tc.wantExemplars), resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				require.Len(t, sink.AllMetrics(), 1)
				dp := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0)
				require.Equal(t, tc.wantExemplars, dp.Exemplars().Len())
				if tc.wantExemplars > 0 {
					assert.Equal(t, tc.wantExemplarVal, dp.Exemplars().At(0).DoubleValue())
				}
			})
		}
	})
}

func TestMetadataOnlyTimeSeriesRejected(t *testing.T) {
	t.Run("all metric types and target_info without data points return 400", func(t *testing.T) {
		types := []struct {
			name       string
			metricName string
			metricType writev2.Metadata_MetricType
		}{
			{name: "unspecified", metricName: "orphan_unspecified", metricType: writev2.Metadata_METRIC_TYPE_UNSPECIFIED},
			{name: "counter", metricName: "orphan_counter", metricType: writev2.Metadata_METRIC_TYPE_COUNTER},
			{name: "gauge", metricName: "orphan_gauge", metricType: writev2.Metadata_METRIC_TYPE_GAUGE},
			{name: "histogram", metricName: "orphan_histogram", metricType: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
			{name: "gaugehistogram", metricName: "orphan_gaugehist", metricType: writev2.Metadata_METRIC_TYPE_GAUGEHISTOGRAM},
			{name: "summary", metricName: "orphan_summary", metricType: writev2.Metadata_METRIC_TYPE_SUMMARY},
			{name: "info", metricName: "orphan_info", metricType: writev2.Metadata_METRIC_TYPE_INFO},
			{name: "stateset", metricName: "orphan_stateset", metricType: writev2.Metadata_METRIC_TYPE_STATESET},
			{name: "target_info", metricName: "target_info", metricType: writev2.Metadata_METRIC_TYPE_GAUGE},
		}
		for _, tc := range types {
			t.Run(tc.name, func(t *testing.T) {
				tel := componenttest.NewTelemetry()
				defer func() { require.NoError(t, tel.Shutdown(t.Context())) }()

				sink := &consumertest.MetricsSink{}
				prw, err := NewFactory().CreateMetrics(t.Context(), metadatatest.NewSettings(tel), createDefaultConfig(), sink)
				require.NoError(t, err)
				writeReceiver := prw.(*prometheusRemoteWriteReceiver)
				obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
					ReceiverID:             component.MustNewID("test"),
					ReceiverCreateSettings: metadatatest.NewSettings(tel),
					Transport:              "http",
				})
				require.NoError(t, err)
				writeReceiver.obsrecv = obsrecv
				defer writeReceiver.rmCache.Purge()

				resp := sendPRW(t, writeReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", tc.metricName,
						"job", "test_job",
						"instance", "host1",
						"Orphan help text", "seconds",
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata: writev2.Metadata{
								Type:    tc.metricType,
								HelpRef: 7,
								UnitRef: 8,
							},
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						},
					},
				})
				defer resp.Body.Close()

				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(body), fmt.Sprintf("timeseries for metric %q must contain at least one sample, histogram, or exemplar", tc.metricName))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				assert.Empty(t, sink.AllMetrics())
				assert.Equal(t, 0, writeReceiver.rmCache.Len())

				var rm metricdata.ResourceMetrics
				require.NoError(t, tel.Reader.Collect(t.Context(), &rm))
				assert.Empty(t, rm.ScopeMetrics)
			})
		}
	})

	t.Run("metadata-only target_info does not enrich valid sibling or rmCache", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			targetInfoFirst bool
		}{
			{name: "target_info before valid", targetInfoFirst: true},
			{name: "target_info after valid", targetInfoFirst: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				targetInfo := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 4, 5, 6, 7, 8, 9},
				}
				valid := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 3, 4, 5, 6, 7},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				}
				series := []writev2.TimeSeries{valid, targetInfo}
				if tc.targetInfoFirst {
					series = []writev2.TimeSeries{targetInfo, valid}
				}

				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "target_info", "normal_metric", // 1, 2, 3
						"job", "test_job", // 4, 5
						"instance", "host1", // 6, 7
						"region", "should_not_appear", // 8, 9
					},
					Timeseries: series,
				})
				defer resp.Body.Close()

				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(body), `timeseries for metric "target_info" must contain at least one sample, histogram, or exemplar`)
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				require.Len(t, sink.AllMetrics(), 1)
				resAttrs := sink.AllMetrics()[0].ResourceMetrics().At(0).Resource().Attributes()
				_, hasRegion := resAttrs.Get("region")
				assert.False(t, hasRegion)

				// Verify rmCache did not store the rejected target_info attributes.
				require.Equal(t, 1, prwReceiver.rmCache.Len())
				for _, cached := range prwReceiver.rmCache.Values() {
					_, cachedHasRegion := cached.Resource().Attributes().Get("region")
					assert.False(t, cachedHasRegion)
				}

				// Follow-up plain request confirms subsequent requests remain unpolluted.
				followUp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "normal_metric",
						"job", "test_job",
						"instance", "host1",
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
							Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
						},
					},
				})
				defer followUp.Body.Close()

				assert.Equal(t, http.StatusNoContent, followUp.StatusCode)
				require.Len(t, sink.AllMetrics(), 2)
				_, hasRegion = sink.AllMetrics()[1].ResourceMetrics().At(0).Resource().Attributes().Get("region")
				assert.False(t, hasRegion)
			})
		}
	})

	t.Run("metadata-only series does not overwrite valid sibling metric description", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			metadataFirst bool
		}{
			{name: "metadata-only before valid", metadataFirst: true},
			{name: "metadata-only after valid", metadataFirst: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				metaOnly := writev2.TimeSeries{
					Metadata: writev2.Metadata{
						Type:    writev2.Metadata_METRIC_TYPE_COUNTER,
						HelpRef: 4,
					},
					LabelsRefs: []uint32{1, 2},
				}
				valid := writev2.TimeSeries{
					Metadata: writev2.Metadata{
						Type:    writev2.Metadata_METRIC_TYPE_COUNTER,
						HelpRef: 3,
					},
					LabelsRefs: []uint32{1, 2},
					Samples:    []writev2.Sample{{Value: 5, Timestamp: 1}},
				}
				series := []writev2.TimeSeries{valid, metaOnly}
				if tc.metadataFirst {
					series = []writev2.TimeSeries{metaOnly, valid}
				}

				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_counter",
						"short",
						"much longer rejected metadata-only description",
					},
					Timeseries: series,
				})
				defer resp.Body.Close()

				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				require.Len(t, sink.AllMetrics(), 1)
				m := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
				assert.Equal(t, "short", m.Description())
			})
		}
	})

	t.Run("empty request with zero timeseries still returns 204", func(t *testing.T) {
		sink := &consumertest.MetricsSink{}
		prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
		resp := sendPRW(t, prwReceiver, &writev2.Request{
			Symbols: []string{""},
		})
		defer resp.Body.Close()

		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
		assert.Empty(t, sink.AllMetrics())
	})
}

func TestSamplelessExemplarOnlySeriesSkipped(t *testing.T) {
	t.Run("valid exemplar-only counter alongside sibling emits no empty metric or extra resource", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			counterRefs []uint32
		}{
			{
				name:        "different resource",
				counterRefs: []uint32{1, 3, 4, 6, 7, 9},
			},
			{
				name:        "same resource different metric",
				counterRefs: []uint32{1, 3, 4, 5, 7, 8},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_gauge", "orphan_counter", // 1, 2, 3
						"job", "test_job", "other_job", // 4, 5, 6
						"instance", "host1", "other_inst", // 7, 8, 9
						"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 10, 11
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
							LabelsRefs: []uint32{1, 2, 4, 5, 7, 8},
							Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
						},
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER},
							LabelsRefs: tc.counterRefs,
							Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{10, 11}, Value: 1, Timestamp: 1}},
						},
					},
				})
				defer resp.Body.Close()

				assert.Equal(t, http.StatusNoContent, resp.StatusCode)
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				require.Len(t, sink.AllMetrics(), 1)
				require.Equal(t, 1, sink.AllMetrics()[0].ResourceMetrics().Len())
				require.Equal(t, 1, sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().Len())
				assert.Equal(t, "test_gauge", sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Name())
				assert.Equal(t, 1, prwReceiver.rmCache.Len())
			})
		}
	})

	t.Run("valid exemplar-only counter with same labels attaches exemplar and preserves sibling description", func(t *testing.T) {
		for _, exemplarFirst := range []bool{true, false} {
			order := "exemplar-only after sample"
			if exemplarFirst {
				order = "exemplar-only before sample"
			}
			t.Run(order, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				sampleSeries := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER, HelpRef: 7},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: 5, Timestamp: 1}},
				}
				exemplarSeries := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER, HelpRef: 8},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{9, 10}, Value: 5, Timestamp: 1}},
				}
				series := []writev2.TimeSeries{sampleSeries, exemplarSeries}
				if exemplarFirst {
					series = []writev2.TimeSeries{exemplarSeries, sampleSeries}
				}

				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_counter", // 1, 2
						"job", "test_job", // 3, 4
						"instance", "host1", // 5, 6
						"short",                                        // 7
						"much longer exemplar-only help text",          // 8
						"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 9, 10
					},
					Timeseries: series,
				})
				defer resp.Body.Close()

				assert.Equal(t, http.StatusNoContent, resp.StatusCode)
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				require.Len(t, sink.AllMetrics(), 1)
				m := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
				assert.Equal(t, "short", m.Description())
				require.Equal(t, 1, m.Sum().DataPoints().Len())
				assert.Equal(t, 1, m.Sum().DataPoints().At(0).Exemplars().Len())
			})
		}
	})

	t.Run("valid exemplar-only histogram alongside sibling emits no extra resource and counts exemplar", func(t *testing.T) {
		sink := &consumertest.MetricsSink{}
		prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
		resp := sendPRW(t, prwReceiver, &writev2.Request{
			Symbols: []string{
				"",
				"__name__", "test_gauge", "orphan_histogram", // 1, 2, 3
				"job", "test_job", "other_job", // 4, 5, 6
				"instance", "host1", "other_inst", // 7, 8, 9
				"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 10, 11
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 4, 5, 7, 8},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				},
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
					LabelsRefs: []uint32{1, 3, 4, 6, 7, 9},
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{10, 11}, Value: 1, Timestamp: 1}},
				},
			},
		})
		defer resp.Body.Close()

		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
		assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
		require.Len(t, sink.AllMetrics(), 1)
		require.Equal(t, 1, sink.AllMetrics()[0].ResourceMetrics().Len())
		assert.Equal(t, 1, prwReceiver.rmCache.Len())
	})

	t.Run("separate exemplar-only histogram with same-labels dropped native histogram suppresses exemplars", func(t *testing.T) {
		for _, exemplarFirst := range []bool{true, false} {
			order := "exemplar-only after dropped histogram"
			if exemplarFirst {
				order = "exemplar-only before dropped histogram"
			}
			t.Run(order, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				droppedHist := writev2.Histogram{
					Schema:         -10,
					Count:          &writev2.Histogram_CountInt{CountInt: 1},
					Sum:            1,
					Timestamp:      1,
					PositiveSpans:  []writev2.BucketSpan{{Offset: 0, Length: 1}},
					PositiveDeltas: []int64{1},
				}
				histSeries := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Histograms: []writev2.Histogram{droppedHist},
				}
				exemplarSeries := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{7, 8}, Value: 1, Timestamp: 1}},
				}
				series := []writev2.TimeSeries{histSeries, exemplarSeries}
				if exemplarFirst {
					series = []writev2.TimeSeries{exemplarSeries, histSeries}
				}

				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "dropped_hist", // 1, 2
						"job", "test_job", // 3, 4
						"instance", "host1", // 5, 6
						"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 7, 8
					},
					Timeseries: series,
				})
				defer resp.Body.Close()

				assert.Equal(t, http.StatusNoContent, resp.StatusCode)
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				assert.Empty(t, sink.AllMetrics())
				assert.Equal(t, 0, prwReceiver.rmCache.Len())
			})
		}
	})

	t.Run("valid exemplar-only summary counts exemplar without incrementing dropped_series", func(t *testing.T) {
		tel := componenttest.NewTelemetry()
		defer func() { require.NoError(t, tel.Shutdown(t.Context())) }()

		sink := &consumertest.MetricsSink{}
		prw, err := NewFactory().CreateMetrics(t.Context(), metadatatest.NewSettings(tel), createDefaultConfig(), sink)
		require.NoError(t, err)
		writeReceiver := prw.(*prometheusRemoteWriteReceiver)
		obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
			ReceiverID:             component.MustNewID("test"),
			ReceiverCreateSettings: metadatatest.NewSettings(tel),
			Transport:              "http",
		})
		require.NoError(t, err)
		writeReceiver.obsrecv = obsrecv
		defer writeReceiver.rmCache.Purge()

		resp := sendPRW(t, writeReceiver, &writev2.Request{
			Symbols: []string{
				"",
				"__name__", "test_summary",
				"job", "test_job",
				"instance", "host1",
				"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736",
			},
			Timeseries: []writev2.TimeSeries{
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_SUMMARY},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{7, 8}, Value: 1, Timestamp: 1}},
				},
			},
		})
		defer resp.Body.Close()

		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
		assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
		assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
		assert.Empty(t, sink.AllMetrics())
		assert.Equal(t, 0, writeReceiver.rmCache.Len())

		var rm metricdata.ResourceMetrics
		require.NoError(t, tel.Reader.Collect(t.Context(), &rm))
		assert.Empty(t, rm.ScopeMetrics)
	})

	t.Run("valid exemplar-only target_info does not enrich sibling or rmCache", func(t *testing.T) {
		for _, targetInfoFirst := range []bool{true, false} {
			order := "target_info after valid"
			if targetInfoFirst {
				order = "target_info before valid"
			}
			t.Run(order, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				targetInfo := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 2, 4, 5, 6, 7, 8, 9},
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{10, 11}, Value: 1, Timestamp: 1}},
				}
				valid := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
					LabelsRefs: []uint32{1, 3, 4, 5, 6, 7},
					Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
				}
				series := []writev2.TimeSeries{valid, targetInfo}
				if targetInfoFirst {
					series = []writev2.TimeSeries{targetInfo, valid}
				}

				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "target_info", "normal_metric", // 1, 2, 3
						"job", "test_job", // 4, 5
						"instance", "host1", // 6, 7
						"region", "should_not_appear", // 8, 9
						"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736", // 10, 11
					},
					Timeseries: series,
				})
				defer resp.Body.Close()

				assert.Equal(t, http.StatusNoContent, resp.StatusCode)
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				require.Len(t, sink.AllMetrics(), 1)
				_, hasRegion := sink.AllMetrics()[0].ResourceMetrics().At(0).Resource().Attributes().Get("region")
				assert.False(t, hasRegion)

				require.Equal(t, 1, prwReceiver.rmCache.Len())
				for _, cached := range prwReceiver.rmCache.Values() {
					_, cachedHasRegion := cached.Resource().Attributes().Get("region")
					assert.False(t, cachedHasRegion)
				}

				followUp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "normal_metric",
						"job", "test_job",
						"instance", "host1",
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
							Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
						},
					},
				})
				defer followUp.Body.Close()

				assert.Equal(t, http.StatusNoContent, followUp.StatusCode)
				require.Len(t, sink.AllMetrics(), 2)
				_, hasRegion = sink.AllMetrics()[1].ResourceMetrics().At(0).Resource().Attributes().Get("region")
				assert.False(t, hasRegion)
			})
		}
	})

	t.Run("exemplar-only unsupported metric type still returns 400", func(t *testing.T) {
		for _, metricType := range []writev2.Metadata_MetricType{
			writev2.Metadata_MetricType(99),
		} {
			t.Run(metricType.String(), func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_unsupported",
						"job", "test_job",
						"instance", "host1",
						"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736",
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: metricType},
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
							Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{7, 8}, Value: 1, Timestamp: 1}},
						},
					},
				})
				defer resp.Body.Close()

				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(body), "unsupported metric type")
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				assert.Empty(t, sink.AllMetrics())
				assert.Equal(t, 0, prwReceiver.rmCache.Len())
			})
		}
	})

	t.Run("same-identity counter with rejected exemplar preserves description and emits no empty metric", func(t *testing.T) {
		for _, exemplarFirst := range []bool{true, false} {
			order := "rejected exemplar after sample"
			if exemplarFirst {
				order = "rejected exemplar before sample"
			}
			t.Run(order, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
				sampleSeries := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER, HelpRef: 7},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Samples:    []writev2.Sample{{Value: 5, Timestamp: 1}},
				}
				exemplarSeries := writev2.TimeSeries{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_COUNTER, HelpRef: 8},
					LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
					Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{99, 100}, Value: 5, Timestamp: 1}},
				}
				series := []writev2.TimeSeries{sampleSeries, exemplarSeries}
				if exemplarFirst {
					series = []writev2.TimeSeries{exemplarSeries, sampleSeries}
				}

				resp := sendPRW(t, prwReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_counter", // 1, 2
						"job", "test_job", // 3, 4
						"instance", "host1", // 5, 6
						"short", // 7
						"much longer rejected exemplar-only help text", // 8
					},
					Timeseries: series,
				})
				defer resp.Body.Close()

				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(body), `error converting exemplar label refs for metric "test_counter"`)
				assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				require.Len(t, sink.AllMetrics(), 1)
				require.Equal(t, 1, sink.AllMetrics()[0].ResourceMetrics().Len())
				require.Equal(t, 1, sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().Len())
				m := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
				assert.Equal(t, "short", m.Description())
				require.Equal(t, 1, m.Sum().DataPoints().Len())
				assert.Equal(t, 0, m.Sum().DataPoints().At(0).Exemplars().Len())
				assert.Equal(t, 1, prwReceiver.rmCache.Len())
			})
		}
	})

	t.Run("standalone exemplar-only counter and summary with rejected exemplar leave rmCache and dropped_series empty", func(t *testing.T) {
		for _, metricType := range []writev2.Metadata_MetricType{
			writev2.Metadata_METRIC_TYPE_COUNTER,
			writev2.Metadata_METRIC_TYPE_SUMMARY,
		} {
			t.Run(metricType.String(), func(t *testing.T) {
				tel := componenttest.NewTelemetry()
				defer func() { require.NoError(t, tel.Shutdown(t.Context())) }()

				sink := &consumertest.MetricsSink{}
				prw, err := NewFactory().CreateMetrics(t.Context(), metadatatest.NewSettings(tel), createDefaultConfig(), sink)
				require.NoError(t, err)
				writeReceiver := prw.(*prometheusRemoteWriteReceiver)
				obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
					ReceiverID:             component.MustNewID("test"),
					ReceiverCreateSettings: metadatatest.NewSettings(tel),
					Transport:              "http",
				})
				require.NoError(t, err)
				writeReceiver.obsrecv = obsrecv
				defer writeReceiver.rmCache.Purge()

				resp := sendPRW(t, writeReceiver, &writev2.Request{
					Symbols: []string{
						"",
						"__name__", "test_metric",
						"job", "other_job",
						"instance", "other_inst",
					},
					Timeseries: []writev2.TimeSeries{
						{
							Metadata:   writev2.Metadata{Type: metricType},
							LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
							Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{99, 100}, Value: 1, Timestamp: 1}},
						},
					},
				})
				defer resp.Body.Close()

				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
				assert.Contains(t, string(body), `error converting exemplar label refs for metric "test_metric"`)
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
				assert.Empty(t, sink.AllMetrics())
				assert.Equal(t, 0, writeReceiver.rmCache.Len())

				var rm metricdata.ResourceMetrics
				require.NoError(t, tel.Reader.Collect(t.Context(), &rm))
				assert.Empty(t, rm.ScopeMetrics)
			})
		}
	})

	t.Run("exemplar-only target_info with rejected exemplar does not mutate rmCache or enrich sibling or follow-up requests", func(t *testing.T) {
		t.Run("standalone", func(t *testing.T) {
			sink := &consumertest.MetricsSink{}
			prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
			resp := sendPRW(t, prwReceiver, &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "target_info", // 1, 2
					"job", "test_job", // 3, 4
					"instance", "host1", // 5, 6
					"region", "poison", // 7, 8
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6, 7, 8},
						Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{99, 100}, Value: 1, Timestamp: 1}},
					},
				},
			})
			defer resp.Body.Close()

			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			assert.Contains(t, string(body), `error converting exemplar label refs for metric "target_info"`)
			assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
			assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
			assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
			assert.Equal(t, 0, prwReceiver.rmCache.Len())
			assert.Empty(t, sink.AllMetrics())
		})

		t.Run("with sibling and follow-up", func(t *testing.T) {
			sink := &consumertest.MetricsSink{}
			prwReceiver := setupMetricsReceiverWithConsumer(t, sink)
			resp := sendPRW(t, prwReceiver, &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "target_info", "normal_metric", // 1, 2, 3
					"job", "test_job", // 4, 5
					"instance", "host1", // 6, 7
					"region", "poison", // 8, 9
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 4, 5, 6, 7, 8, 9},
						Exemplars:  []writev2.Exemplar{{LabelsRefs: []uint32{99, 100}, Value: 1, Timestamp: 1}},
					},
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 3, 4, 5, 6, 7},
						Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
					},
				},
			})
			defer resp.Body.Close()

			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			assert.Contains(t, string(body), `error converting exemplar label refs for metric "target_info"`)
			assert.Equal(t, "1", resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
			assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
			require.Len(t, sink.AllMetrics(), 1)
			_, hasRegion := sink.AllMetrics()[0].ResourceMetrics().At(0).Resource().Attributes().Get("region")
			assert.False(t, hasRegion)

			// Follow-up plain request confirms rmCache was not polluted with "region".
			followUp := sendPRW(t, prwReceiver, &writev2.Request{
				Symbols: []string{
					"",
					"__name__", "normal_metric",
					"job", "test_job",
					"instance", "host1",
				},
				Timeseries: []writev2.TimeSeries{
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
						LabelsRefs: []uint32{1, 2, 3, 4, 5, 6},
						Samples:    []writev2.Sample{{Value: 2, Timestamp: 2}},
					},
				},
			})
			defer followUp.Body.Close()

			assert.Equal(t, http.StatusNoContent, followUp.StatusCode)
			require.Len(t, sink.AllMetrics(), 2)
			_, hasRegion = sink.AllMetrics()[1].ResourceMetrics().At(0).Resource().Attributes().Get("region")
			assert.False(t, hasRegion)
		})
	})
}

func startTestHTTPServer(t *testing.T, modifyCfg func(*Config)) *httptest.Server {
	t.Helper()

	cfg := createDefaultConfig().(*Config)
	if modifyCfg != nil {
		modifyCfg(cfg)
	}

	factory := NewFactory()
	prwReceiver, err := factory.CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	require.NoError(t, err)
	writeReceiver := prwReceiver.(*prometheusRemoteWriteReceiver)

	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             component.MustNewID("test"),
		Transport:              "http",
		ReceiverCreateSettings: receivertest.NewNopSettings(metadata.Type),
	})
	require.NoError(t, err)
	writeReceiver.obsrecv = obsrecv

	t.Cleanup(func() {
		writeReceiver.rmCache.Purge()
		writeReceiver.telemetryBuilder.Shutdown()
	})

	srv, err := writeReceiver.buildHTTPServer(t.Context(), nil)
	require.NoError(t, err)

	ts := httptest.NewServer(srv.Handler)
	t.Cleanup(ts.Close)
	return ts
}

func marshalWriteV2Sample(t *testing.T) []byte {
	t.Helper()
	pBuf := proto.NewBuffer(nil)
	require.NoError(t, pBuf.Marshal(writeV2RequestFixture))
	return pBuf.Bytes()
}

func compressGzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, err := gw.Write(data)
	require.NoError(t, err)
	require.NoError(t, gw.Close())
	return buf.Bytes()
}

func compressZlibBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	_, err := zw.Write(data)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func compressSnappyFramedBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	sw := snappy.NewBufferedWriter(&buf)
	_, err := sw.Write(data)
	require.NoError(t, err)
	require.NoError(t, sw.Close())
	return buf.Bytes()
}

func TestHandlePRWDirectRejectsNonPostMethods(t *testing.T) {
	prwReceiver := setupMetricsReceiver(t)
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodHead, http.MethodOptions} {
		t.Run(method, func(t *testing.T) {
			req := httptest.NewRequest(method, writePath, http.NoBody)
			req.Header.Set("Content-Type", writeV2ContentType)
			w := httptest.NewRecorder()
			prwReceiver.handlePRW(w, req)

			resp := w.Result()
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
			assert.Equal(t, http.MethodPost, resp.Header.Get("Allow"))
		})
	}
}

func TestHTTPServerMethodAndPathConformance(t *testing.T) {
	ts := startTestHTTPServer(t, nil)
	raw := marshalWriteV2Sample(t)
	snappyBlock := snappy.Encode(nil, raw)

	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodHead, http.MethodOptions} {
		t.Run(method+" with valid snappy body", func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+writePath, bytes.NewReader(snappyBlock))
			require.NoError(t, err)
			req.Header.Set("Content-Type", writeV2ContentType)
			req.Header.Set("Content-Encoding", "snappy")

			resp, err := ts.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
			assert.Equal(t, http.MethodPost, resp.Header.Get("Allow"))
		})

		t.Run(method+" without Content-Encoding header", func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+writePath, http.NoBody)
			require.NoError(t, err)

			resp, err := ts.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
			assert.Equal(t, http.MethodPost, resp.Header.Get("Allow"))
		})

		t.Run(method+" with corrupt snappy body", func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+writePath, bytes.NewReader([]byte("not snappy")))
			require.NoError(t, err)
			req.Header.Set("Content-Encoding", "snappy")

			resp, err := ts.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
			assert.Equal(t, http.MethodPost, resp.Header.Get("Allow"))
		})
	}

	for _, tc := range []struct {
		name     string
		method   string
		path     string
		encoding string
		body     []byte
	}{
		{name: "GET unknown path without encoding", method: http.MethodGet, path: "/unknown"},
		{name: "POST unknown path without encoding", method: http.MethodPost, path: "/unknown"},
		{name: "POST trailing slash without encoding", method: http.MethodPost, path: writePath + "/"},
		{name: "POST unknown path with valid snappy", method: http.MethodPost, path: "/unknown", encoding: "snappy", body: snappyBlock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, ts.URL+tc.path, bytes.NewReader(tc.body))
			require.NoError(t, err)
			if tc.encoding != "" {
				req.Header.Set("Content-Encoding", tc.encoding)
			}

			resp, err := ts.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, http.StatusNotFound, resp.StatusCode)
		})
	}

	// Verify non-canonical paths and CONNECT match http.ServeMux identically across both
	// error-handler (missing/corrupt encoding) and decompressed-request paths.
	noRedirectClient := ts.Client()
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	for _, tc := range []struct {
		name           string
		method         string
		rawPath        string
		expectedStatus int
		expectLocation string
	}{
		{name: "POST double slash redirects", method: http.MethodPost, rawPath: "/api/v1//write", expectedStatus: http.StatusTemporaryRedirect, expectLocation: writePath},
		{name: "POST dot segment redirects", method: http.MethodPost, rawPath: "/api/v1/./write", expectedStatus: http.StatusTemporaryRedirect, expectLocation: writePath},
		{name: "GET double slash redirects", method: http.MethodGet, rawPath: "/api/v1//write", expectedStatus: http.StatusTemporaryRedirect, expectLocation: writePath},
	} {
		for _, encCase := range []struct {
			label    string
			encoding string
			body     []byte
		}{
			{label: "without encoding"},
			{label: "with valid snappy", encoding: "snappy", body: snappyBlock},
		} {
			t.Run(tc.name+" "+encCase.label, func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), tc.method, ts.URL+tc.rawPath, bytes.NewReader(encCase.body))
				require.NoError(t, err)
				if encCase.encoding != "" {
					req.Header.Set("Content-Encoding", encCase.encoding)
				}
				resp, err := noRedirectClient.Do(req)
				require.NoError(t, err)
				defer func() { _ = resp.Body.Close() }()
				assert.Equal(t, tc.expectedStatus, resp.StatusCode)
				assert.Equal(t, tc.expectLocation, resp.Header.Get("Location"))
			})
		}
	}

	t.Run("percent-encoded slashes match ServeMux 404 identically on all paths", func(t *testing.T) {
		for _, rawPath := range []string{"/api/v1%2Fwrite", "/api/v1%2fwrite", "/api%2Fv1/write"} {
			for _, tc := range []struct {
				label    string
				encoding string
				body     []byte
			}{
				{label: "without encoding", body: raw},
				{label: "with corrupt snappy", encoding: "snappy", body: []byte("not snappy")},
				{label: "with valid snappy", encoding: "snappy", body: snappyBlock},
			} {
				t.Run(rawPath+" "+tc.label, func(t *testing.T) {
					req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+rawPath, bytes.NewReader(tc.body))
					require.NoError(t, err)
					req.Header.Set("Content-Type", writeV2ContentType)
					if tc.encoding != "" {
						req.Header.Set("Content-Encoding", tc.encoding)
					}
					resp, err := noRedirectClient.Do(req)
					require.NoError(t, err)
					defer func() { _ = resp.Body.Close() }()
					assert.Equal(t, http.StatusNotFound, resp.StatusCode)
					assert.Empty(t, resp.Header.Get("Accept-Encoding"))
				})
			}
		}
	})

	t.Run("percent-encoded non-slash segments still enforce Content-Encoding", func(t *testing.T) {
		for _, rawPath := range []string{"/%61pi/v1/write", "/api/v1/%77rite"} {
			t.Run(rawPath+" without encoding rejected with 415", func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+rawPath, bytes.NewReader(raw))
				require.NoError(t, err)
				req.Header.Set("Content-Type", writeV2ContentType)
				resp, err := noRedirectClient.Do(req)
				require.NoError(t, err)
				defer func() { _ = resp.Body.Close() }()
				assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)
				assert.Equal(t, "snappy", resp.Header.Get("Accept-Encoding"))
			})
			t.Run(rawPath+" with valid snappy accepted with 204", func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+rawPath, bytes.NewReader(snappyBlock))
				require.NoError(t, err)
				req.Header.Set("Content-Type", writeV2ContentType)
				req.Header.Set("Content-Encoding", "snappy")
				resp, err := noRedirectClient.Do(req)
				require.NoError(t, err)
				defer func() { _ = resp.Body.Close() }()
				assert.Equal(t, http.StatusNoContent, resp.StatusCode)
			})
		}
	})

	t.Run("asterisk request-target delegates to ServeMux 400", func(t *testing.T) {
		prw := setupMetricsReceiver(t)
		srv, err := prw.buildHTTPServer(t.Context(), nil)
		require.NoError(t, err)
		for _, method := range []string{http.MethodOptions, http.MethodPost} {
			req := httptest.NewRequest(method, "http://example.com/", http.NoBody)
			req.RequestURI = "*"
			w := httptest.NewRecorder()
			srv.Handler.ServeHTTP(w, req)
			resp := w.Result()
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			assert.Equal(t, "close", resp.Header.Get("Connection"))
			assert.Empty(t, resp.Header.Get("Accept-Encoding"))
		}
	})

	t.Run("CONNECT matches ServeMux identically on both paths", func(t *testing.T) {
		prw := setupMetricsReceiver(t)
		srv, err := prw.buildHTTPServer(t.Context(), nil)
		require.NoError(t, err)
		for _, tc := range []struct {
			name     string
			path     string
			encoding string
			body     []byte
			wantCode int
			wantHdr  string
		}{
			{name: "clean path without encoding", path: writePath, wantCode: http.StatusMethodNotAllowed, wantHdr: http.MethodPost},
			{name: "clean path with valid snappy", path: writePath, encoding: "snappy", body: snappyBlock, wantCode: http.StatusMethodNotAllowed, wantHdr: http.MethodPost},
			{name: "unclean path without encoding", path: "/api/v1//write", wantCode: http.StatusNotFound},
			{name: "unclean path with valid snappy", path: "/api/v1//write", encoding: "snappy", body: snappyBlock, wantCode: http.StatusNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodConnect, tc.path, bytes.NewReader(tc.body))
				if tc.encoding != "" {
					req.Header.Set("Content-Encoding", tc.encoding)
				}
				w := httptest.NewRecorder()
				srv.Handler.ServeHTTP(w, req)
				resp := w.Result()
				defer func() { _ = resp.Body.Close() }()
				assert.Equal(t, tc.wantCode, resp.StatusCode)
				assert.Equal(t, tc.wantHdr, resp.Header.Get("Allow"))
			})
		}
	})
}

func TestHTTPServerContentEncodingAndSnappyFormat(t *testing.T) {
	ts := startTestHTTPServer(t, nil)
	raw := marshalWriteV2Sample(t)
	snappyBlock := snappy.Encode(nil, raw)
	emptySnappyBlock := snappy.Encode(nil, nil)
	corruptSnappy := append([]byte(nil), snappyBlock...)
	corruptSnappy[0] = '0'
	invalidProtoSnappy := snappy.Encode(nil, []byte("invalid protobuf wire payload \xff\xff\xff"))

	tests := []struct {
		name               string
		contentType        string
		contentEncoding    string
		body               []byte
		expectedStatus     int
		expectedAcceptEnc  string
		expectedAccept     string
		expectWrittenHdrs  bool
		expectSamples      string
		expectBodyContains string
	}{
		{
			name:              "valid snappy block payload",
			contentType:       writeV2ContentType,
			contentEncoding:   "snappy",
			body:              snappyBlock,
			expectedStatus:    http.StatusNoContent,
			expectWrittenHdrs: true,
			expectSamples:     "3",
		},
		{
			name:              "valid empty snappy block payload",
			contentType:       writeV2ContentType,
			contentEncoding:   "snappy",
			body:              emptySnappyBlock,
			expectedStatus:    http.StatusNoContent,
			expectWrittenHdrs: true,
			expectSamples:     "0",
		},
		{
			name:               "missing Content-Encoding rejected with 415",
			contentType:        writeV2ContentType,
			contentEncoding:    "",
			body:               raw,
			expectedStatus:     http.StatusUnsupportedMediaType,
			expectedAcceptEnc:  "snappy",
			expectBodyContains: "Content-Encoding header is required",
		},
		{
			name:              "identity encoding with matching payload rejected with 415",
			contentType:       writeV2ContentType,
			contentEncoding:   "identity",
			body:              raw,
			expectedStatus:    http.StatusUnsupportedMediaType,
			expectedAcceptEnc: "snappy",
		},
		{
			name:              "identity encoding with corrupt payload rejected with 415",
			contentType:       writeV2ContentType,
			contentEncoding:   "identity",
			body:              corruptSnappy,
			expectedStatus:    http.StatusUnsupportedMediaType,
			expectedAcceptEnc: "snappy",
		},
		{
			name:              "gzip encoding with matching payload rejected with 415",
			contentType:       writeV2ContentType,
			contentEncoding:   "gzip",
			body:              compressGzipBytes(t, raw),
			expectedStatus:    http.StatusUnsupportedMediaType,
			expectedAcceptEnc: "snappy",
		},
		{
			name:              "gzip encoding with corrupt payload rejected with 415",
			contentType:       writeV2ContentType,
			contentEncoding:   "gzip",
			body:              corruptSnappy,
			expectedStatus:    http.StatusUnsupportedMediaType,
			expectedAcceptEnc: "snappy",
		},
		{
			name:              "deflate encoding with matching payload rejected with 415",
			contentType:       writeV2ContentType,
			contentEncoding:   "deflate",
			body:              compressZlibBytes(t, raw),
			expectedStatus:    http.StatusUnsupportedMediaType,
			expectedAcceptEnc: "snappy",
		},
		{
			name:              "zstd encoding rejected with 415",
			contentType:       writeV2ContentType,
			contentEncoding:   "zstd",
			body:              corruptSnappy,
			expectedStatus:    http.StatusUnsupportedMediaType,
			expectedAcceptEnc: "snappy",
		},
		{
			name:              "x-snappy-framed encoding rejected with 415",
			contentType:       writeV2ContentType,
			contentEncoding:   "x-snappy-framed",
			body:              compressSnappyFramedBytes(t, raw),
			expectedStatus:    http.StatusUnsupportedMediaType,
			expectedAcceptEnc: "snappy",
		},
		{
			name:              "multiple encodings in single header rejected with 415",
			contentType:       writeV2ContentType,
			contentEncoding:   "snappy, gzip",
			body:              snappyBlock,
			expectedStatus:    http.StatusUnsupportedMediaType,
			expectedAcceptEnc: "snappy",
		},
		{
			name:               "snappy framed stream with Content-Encoding snappy rejected with 400",
			contentType:        writeV2ContentType,
			contentEncoding:    "snappy",
			body:               compressSnappyFramedBytes(t, raw),
			expectedStatus:     http.StatusBadRequest,
			expectBodyContains: "framed format",
		},
		{
			name:            "uncompressed protobuf with Content-Encoding snappy rejected with 400",
			contentType:     writeV2ContentType,
			contentEncoding: "snappy",
			body:            raw,
			expectedStatus:  http.StatusBadRequest,
		},
		{
			name:            "corrupt snappy body rejected with 400",
			contentType:     writeV2ContentType,
			contentEncoding: "snappy",
			body:            corruptSnappy,
			expectedStatus:  http.StatusBadRequest,
		},
		{
			name:            "empty 0-byte body with Content-Encoding snappy rejected with 400",
			contentType:     writeV2ContentType,
			contentEncoding: "snappy",
			body:            nil,
			expectedStatus:  http.StatusBadRequest,
		},
		{
			name:              "snappy block with invalid protobuf rejected with 400 and zero written headers",
			contentType:       writeV2ContentType,
			contentEncoding:   "snappy",
			body:              invalidProtoSnappy,
			expectedStatus:    http.StatusBadRequest,
			expectWrittenHdrs: true,
			expectSamples:     "0",
		},
		{
			name:            "rw1 content-type with corrupt snappy body rejected with 400 (rw1_compat/error_handling)",
			contentType:     appProtoContentType,
			contentEncoding: "snappy",
			body:            corruptSnappy,
			expectedStatus:  http.StatusBadRequest,
		},
		{
			name:            "rw1 content-type with valid snappy body rejected with 415 and Accept header",
			contentType:     appProtoContentType,
			contentEncoding: "snappy",
			body:            snappyBlock,
			expectedStatus:  http.StatusUnsupportedMediaType,
			expectedAccept:  acceptedContentTypes,
		},
		{
			name:            "bad mode with valid snappy body rejected with 415 and Accept header",
			contentType:     writeV2ContentType + ";mode=unknown",
			contentEncoding: "snappy",
			body:            snappyBlock,
			expectedStatus:  http.StatusUnsupportedMediaType,
			expectedAccept:  acceptedContentTypes,
		},
		{
			name:              "rfc9110 uppercase quoted content-type with valid snappy body accepted with 204",
			contentType:       `application/x-protobuf;PROTO="io.prometheus.write.v2.Request";MODE="stateless-st"`,
			contentEncoding:   "snappy",
			body:              snappyBlock,
			expectedStatus:    http.StatusNoContent,
			expectWrittenHdrs: true,
			expectSamples:     "3",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(tc.body))
			require.NoError(t, err)
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			if tc.contentEncoding != "" {
				req.Header.Set("Content-Encoding", tc.contentEncoding)
			}

			resp, err := ts.Client().Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			respBody, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			assert.Equal(t, tc.expectedStatus, resp.StatusCode, string(respBody))
			assert.Equal(t, tc.expectedAcceptEnc, resp.Header.Get("Accept-Encoding"))
			assert.Equal(t, tc.expectedAccept, resp.Header.Get("Accept"))
			if tc.expectWrittenHdrs {
				assert.Equal(t, tc.expectSamples, resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Equal(t, "0", resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
			} else {
				assert.Empty(t, resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Empty(t, resp.Header.Get("X-Prometheus-Remote-Write-Histograms-Written"))
				assert.Empty(t, resp.Header.Get("X-Prometheus-Remote-Write-Exemplars-Written"))
			}
			if tc.expectBodyContains != "" {
				assert.Contains(t, string(respBody), tc.expectBodyContains)
			}
		})
	}

	t.Run("multiple Content-Encoding header lines rejected with 415 across all body types", func(t *testing.T) {
		consumer := new(mockConsumer)
		prw := setupMetricsReceiver(t)
		prw.nextConsumer = consumer
		srv, srvErr := prw.buildHTTPServer(t.Context(), nil)
		require.NoError(t, srvErr)
		multiTS := httptest.NewServer(srv.Handler)
		defer multiTS.Close()

		for _, tc := range []struct {
			name    string
			headers []string
			body    []byte
		}{
			{
				name:    "snappy and gzip with valid snappy body",
				headers: []string{"snappy", "gzip"},
				body:    snappyBlock,
			},
			{
				name:    "snappy and gzip with corrupt/gzip body",
				headers: []string{"snappy", "gzip"},
				body:    compressGzipBytes(t, snappyBlock),
			},
			{
				name:    "snappy and snappy (double compression)",
				headers: []string{"snappy", "snappy"},
				body:    snappyBlock,
			},
			{
				name:    "gzip and deflate",
				headers: []string{"gzip", "deflate"},
				body:    corruptSnappy,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, multiTS.URL+writePath, bytes.NewReader(tc.body))
				require.NoError(t, err)
				req.Header.Set("Content-Type", writeV2ContentType)
				for _, h := range tc.headers {
					req.Header.Add("Content-Encoding", h)
				}

				resp, err := multiTS.Client().Do(req)
				require.NoError(t, err)
				defer func() { _ = resp.Body.Close() }()
				respBody, err := io.ReadAll(resp.Body)
				require.NoError(t, err)

				assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode, string(respBody))
				assert.Equal(t, "snappy", resp.Header.Get("Accept-Encoding"))
				assert.Empty(t, resp.Header.Get("Accept"))
				assert.Empty(t, resp.Header.Get("X-Prometheus-Remote-Write-Samples-Written"))
				assert.Contains(t, string(respBody), "unsupported Content-Encoding:")
				assert.NotContains(t, string(respBody), "snappy: corrupt input")
			})
		}

		assert.Empty(t, consumer.metrics, "rejected requests must not forward metrics to consumer")

		// Non-POST with multiple Content-Encoding headers must still return 405 with Allow: POST.
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, multiTS.URL+writePath, bytes.NewReader(snappyBlock))
		require.NoError(t, err)
		req.Header.Add("Content-Encoding", "snappy")
		req.Header.Add("Content-Encoding", "gzip")
		resp, err := multiTS.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
		assert.Equal(t, http.MethodPost, resp.Header.Get("Allow"))
	})
}

func TestHTTPServerCustomCompressionAlgorithms(t *testing.T) {
	raw := marshalWriteV2Sample(t)
	snappyBlock := snappy.Encode(nil, raw)
	gzipBody := compressGzipBytes(t, raw)

	t.Run("nil CompressionAlgorithms defaults to snappy without mutating config", func(t *testing.T) {
		var receiverCfg *Config
		ts := startTestHTTPServer(t, func(cfg *Config) {
			cfg.ServerConfig = confighttp.NewDefaultServerConfig()
			cfg.ServerConfig.CompressionAlgorithms = nil
			receiverCfg = cfg
		})
		assert.Nil(t, receiverCfg.ServerConfig.CompressionAlgorithms)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(gzipBody))
		require.NoError(t, err)
		req.Header.Set("Content-Type", writeV2ContentType)
		req.Header.Set("Content-Encoding", "gzip")
		resp, err := ts.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)
		assert.Equal(t, "snappy", resp.Header.Get("Accept-Encoding"))
	})

	t.Run("explicit snappy and gzip advertises both and still rejects framed snappy", func(t *testing.T) {
		ts := startTestHTTPServer(t, func(cfg *Config) {
			cfg.ServerConfig.CompressionAlgorithms = []string{"snappy", "gzip"}
		})

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(gzipBody))
		require.NoError(t, err)
		req.Header.Set("Content-Type", writeV2ContentType)
		req.Header.Set("Content-Encoding", "gzip")
		resp, err := ts.Client().Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)

		req2, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(raw))
		require.NoError(t, err)
		req2.Header.Set("Content-Type", writeV2ContentType)
		req2.Header.Set("Content-Encoding", "zstd")
		resp2, err := ts.Client().Do(req2)
		require.NoError(t, err)
		_ = resp2.Body.Close()
		assert.Equal(t, http.StatusUnsupportedMediaType, resp2.StatusCode)
		assert.Equal(t, "snappy, gzip", resp2.Header.Get("Accept-Encoding"))

		req3, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(compressSnappyFramedBytes(t, raw)))
		require.NoError(t, err)
		req3.Header.Set("Content-Type", writeV2ContentType)
		req3.Header.Set("Content-Encoding", "snappy")
		resp3, err := ts.Client().Do(req3)
		require.NoError(t, err)
		_ = resp3.Body.Close()
		assert.Equal(t, http.StatusBadRequest, resp3.StatusCode)
	})

	t.Run("explicit gzip only does not re-enable snappy", func(t *testing.T) {
		ts := startTestHTTPServer(t, func(cfg *Config) {
			cfg.ServerConfig.CompressionAlgorithms = []string{"gzip"}
		})

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(snappyBlock))
		require.NoError(t, err)
		req.Header.Set("Content-Type", writeV2ContentType)
		req.Header.Set("Content-Encoding", "snappy")
		resp, err := ts.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)
		assert.Equal(t, "gzip", resp.Header.Get("Accept-Encoding"))
	})

	t.Run("explicit empty string allows missing and identity encodings", func(t *testing.T) {
		ts := startTestHTTPServer(t, func(cfg *Config) {
			cfg.ServerConfig.CompressionAlgorithms = []string{"", "identity", "snappy"}
		})

		for _, enc := range []string{"", "identity"} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(raw))
			require.NoError(t, err)
			req.Header.Set("Content-Type", writeV2ContentType)
			if enc != "" {
				req.Header.Set("Content-Encoding", enc)
			}
			resp, err := ts.Client().Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusNoContent, resp.StatusCode, "encoding=%q", enc)
		}

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(gzipBody))
		require.NoError(t, err)
		req.Header.Set("Content-Type", writeV2ContentType)
		req.Header.Set("Content-Encoding", "gzip")
		resp, err := ts.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)
		assert.Equal(t, "identity, snappy", resp.Header.Get("Accept-Encoding"))
	})

	t.Run("empty non-nil CompressionAlgorithms disables confighttp decompression", func(t *testing.T) {
		ts := startTestHTTPServer(t, func(cfg *Config) {
			cfg.ServerConfig.CompressionAlgorithms = []string{}
		})

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(raw))
		require.NoError(t, err)
		req.Header.Set("Content-Type", writeV2ContentType)
		req.Header.Add("Content-Encoding", "snappy")
		req.Header.Add("Content-Encoding", "gzip")
		resp, err := ts.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	})

	t.Run("uppercase CompressionAlgorithms config is normalized without mutating caller config", func(t *testing.T) {
		orig := []string{"SNAPPY"}
		ts := startTestHTTPServer(t, func(cfg *Config) {
			cfg.ServerConfig.CompressionAlgorithms = orig
		})
		assert.Equal(t, []string{"SNAPPY"}, orig)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(snappyBlock))
		require.NoError(t, err)
		req.Header.Set("Content-Type", writeV2ContentType)
		req.Header.Set("Content-Encoding", "snappy")
		resp, err := ts.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)

		req2, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(gzipBody))
		require.NoError(t, err)
		req2.Header.Set("Content-Type", writeV2ContentType)
		req2.Header.Set("Content-Encoding", "gzip")
		resp2, err := ts.Client().Do(req2)
		require.NoError(t, err)
		defer func() { _ = resp2.Body.Close() }()
		assert.Equal(t, http.StatusUnsupportedMediaType, resp2.StatusCode)
		assert.Equal(t, "snappy", resp2.Header.Get("Accept-Encoding"))
	})
}

type closeTrackingReadCloser struct {
	io.Reader
	bytesRead int
	closed    bool
}

func (c *closeTrackingReadCloser) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.bytesRead += n
	return n, err
}

func (c *closeTrackingReadCloser) Close() error {
	c.closed = true
	return nil
}

func TestSnappyBlockDecoderBoundsAndClosesBody(t *testing.T) {
	t.Run("rejects oversized decoded size over HTTP before compressed body limit", func(t *testing.T) {
		const maxBody = 1024
		payload := make([]byte, binary.MaxVarintLen64+maxBody+1)
		n := binary.PutUvarint(payload, maxBody+1)
		payload = payload[:n+maxBody+1]

		ts := startTestHTTPServer(t, func(cfg *Config) {
			cfg.ServerConfig.MaxRequestBodySize = maxBody
		})

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+writePath, bytes.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("Content-Type", writeV2ContentType)
		req.Header.Set("Content-Encoding", "snappy")

		resp, err := ts.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Contains(t, string(body), "decoded size exceeds max request body size")
	})

	exactBoundary := bytes.Repeat([]byte("a"), 1024)
	overBoundary := bytes.Repeat([]byte("a"), 1025)

	for _, tc := range []struct {
		name         string
		maxBody      int64
		payload      []byte
		wantDecoded  []byte
		wantError    string
		maxBytesRead int
	}{
		{
			name:        "valid block closes body",
			maxBody:     1024,
			payload:     snappy.Encode(nil, []byte("hello world")),
			wantDecoded: []byte("hello world"),
		},
		{
			name:        "exact maxBody boundary passes",
			maxBody:     1024,
			payload:     snappy.Encode(nil, exactBoundary),
			wantDecoded: exactBoundary,
		},
		{
			name:         "maxBody+1 boundary fails early",
			maxBody:      1024,
			payload:      snappy.Encode(nil, overBoundary),
			wantError:    "snappy: decoded size exceeds max request body size",
			maxBytesRead: 16,
		},
		{
			name:         "framed stream closes body and stops reading after header",
			maxBody:      1024,
			payload:      compressSnappyFramedBytes(t, bytes.Repeat([]byte("hello world "), 512)),
			wantError:    "snappy: framed format is not supported; use snappy block format",
			maxBytesRead: 16,
		},
		{
			name:         "oversized block closes body and stops reading after header",
			maxBody:      1024,
			payload:      append(snappy.Encode(nil, make([]byte, 8*1024)), make([]byte, 8*1024)...),
			wantError:    "snappy: decoded size exceeds max request body size",
			maxBytesRead: 16,
		},
		{
			name:      "empty body closes body and returns corrupt error",
			maxBody:   1024,
			payload:   nil,
			wantError: snappy.ErrCorrupt.Error(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := &closeTrackingReadCloser{Reader: bytes.NewReader(tc.payload)}
			decoded, err := newSnappyBlockDecoder(tc.maxBody)(rc)
			assert.True(t, rc.closed, "original request body must always be closed")
			if tc.maxBytesRead > 0 {
				assert.LessOrEqual(t, rc.bytesRead, tc.maxBytesRead, "decoder must stop reading after peeking header")
			}
			if tc.wantError != "" {
				require.EqualError(t, err, tc.wantError)
				assert.Nil(t, decoded)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, decoded)
			defer func() { _ = decoded.Close() }()
			got, err := io.ReadAll(decoded)
			require.NoError(t, err)
			assert.Equal(t, tc.wantDecoded, got)
		})
	}
}

func TestHTTPErrorHandlerPassesThroughNon400(t *testing.T) {
	prw := setupMetricsReceiver(t)
	writeHandler := &writeRouteHandler{fn: prw.handlePRW}
	mux := http.NewServeMux()
	mux.Handle("POST "+writePath, writeHandler)
	allowed, acceptEnc := compressionSettings([]string{"snappy"})
	eh := prw.makeHTTPErrorHandler(mux, writeHandler, allowed, acceptEnc)

	req := httptest.NewRequest(http.MethodGet, writePath, http.NoBody)
	w := httptest.NewRecorder()
	eh(w, req, "unauthorized", http.StatusUnauthorized)

	resp := w.Result()
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("Allow"))
	assert.Empty(t, resp.Header.Get("Accept-Encoding"))
}

func TestFloatAndGaugeHistogramValidationRejectsMalformed(t *testing.T) {
	symbols := []string{
		"", "__name__", "test_gauge", "test_hist",
		"job", "test_job", "instance", "test_instance",
		"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736",
	}
	validGauge := writev2.TimeSeries{
		Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE},
		LabelsRefs: []uint32{1, 2, 4, 5, 6, 7},
		Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
	}
	histLabels := []uint32{1, 3, 4, 5, 6, 7}
	exemplar := []writev2.Exemplar{{LabelsRefs: []uint32{8, 9}, Value: 1, Timestamp: 1}}

	cf := func(v float64) *writev2.Histogram_CountFloat { return &writev2.Histogram_CountFloat{CountFloat: v} }
	ci := func(v uint64) *writev2.Histogram_CountInt { return &writev2.Histogram_CountInt{CountInt: v} }
	zf := func(v float64) *writev2.Histogram_ZeroCountFloat {
		return &writev2.Histogram_ZeroCountFloat{ZeroCountFloat: v}
	}
	zi := func(v uint64) *writev2.Histogram_ZeroCountInt {
		return &writev2.Histogram_ZeroCountInt{ZeroCountInt: v}
	}
	span := func(l uint32) []writev2.BucketSpan { return []writev2.BucketSpan{{Offset: 0, Length: l}} }
	stale := math.Float64frombits(value.StaleNaN)

	for _, tc := range []struct {
		name            string
		hist            writev2.Histogram
		wantStatus      int
		wantErrContains string
		wantHistograms  int
		wantExemplars   int
		wantMetricType  string
	}{
		{
			name:            "float negative CountFloat",
			hist:            writev2.Histogram{Count: cf(-1), PositiveSpans: span(1), PositiveCounts: []float64{1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "histogram's observation count is negative",
		},
		{
			name:            "float negative bucket count",
			hist:            writev2.Histogram{Count: cf(1), PositiveSpans: span(2), PositiveCounts: []float64{-1, 2}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "negative",
		},
		{
			name:            "float negative zero count",
			hist:            writev2.Histogram{Count: cf(1), ZeroCount: zf(-1), PositiveSpans: span(1), PositiveCounts: []float64{1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "zero bucket has observation count of -1",
		},
		{
			name:            "float span bucket length mismatch",
			hist:            writev2.Histogram{Count: cf(1), PositiveSpans: span(2), PositiveCounts: []float64{1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "spans need 2 buckets, have 1 buckets",
		},
		{
			name:            "float NHCB unsorted custom bounds",
			hist:            writev2.Histogram{Schema: -53, Count: cf(2), CustomValues: []float64{5, 1}, PositiveSpans: span(2), PositiveCounts: []float64{1, 1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "custom buckets",
		},
		{
			name:            "float NHCB non-zero ZeroCountFloat",
			hist:            writev2.Histogram{Schema: -53, Count: cf(2), ZeroCount: zf(1), CustomValues: []float64{1}, PositiveSpans: span(1), PositiveCounts: []float64{1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "zero count",
		},
		{
			name:            "unset Count with negative float bucket",
			hist:            writev2.Histogram{Schema: -53, CustomValues: []float64{1}, PositiveSpans: span(2), PositiveCounts: []float64{-1, 2}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "negative",
		},
		{
			name:            "unset Count with float span mismatch",
			hist:            writev2.Histogram{PositiveCounts: []float64{1, 2}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "spans need 0 buckets, have 2 buckets",
		},
		{
			name:            "unset Count with non-zero ZeroCountInt on NHCB",
			hist:            writev2.Histogram{Schema: -53, ZeroCount: zi(1), CustomValues: []float64{1}, PositiveSpans: span(2), PositiveCounts: []float64{1, 1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "custom buckets: must have zero count of 0",
		},
		{
			name:            "mixed CountInt with PositiveCounts",
			hist:            writev2.Histogram{Count: ci(0), PositiveCounts: []float64{1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "histogram mixes integer and float bucket counts",
		},
		{
			name:            "mixed CountFloat with PositiveDeltas",
			hist:            writev2.Histogram{Count: cf(1), PositiveSpans: span(1), PositiveCounts: []float64{1}, PositiveDeltas: []int64{1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "histogram mixes integer and float bucket counts",
		},
		{
			name:            "mixed CountInt with negative ZeroCountFloat",
			hist:            writev2.Histogram{Count: ci(2), ZeroCount: zf(-1), PositiveSpans: span(2), PositiveDeltas: []int64{1, 0}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "zero bucket has observation count of -1: negative bucket count",
		},
		{
			name:            "mixed CountInt with non-zero ZeroCountFloat on NHCB",
			hist:            writev2.Histogram{Schema: -53, Count: ci(2), ZeroCount: zf(1), CustomValues: []float64{1}, PositiveSpans: span(2), PositiveDeltas: []int64{1, 0}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "custom buckets: must have zero count of 0",
		},
		{
			name:            "mixed CountFloat with non-zero ZeroCountInt on NHCB",
			hist:            writev2.Histogram{Schema: -53, Count: cf(2), ZeroCount: zi(1), CustomValues: []float64{1}, PositiveSpans: span(2), PositiveCounts: []float64{1, 1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "custom buckets: must have zero count of 0",
		},
		{
			name:            "integer gauge RESET_HINT_GAUGE with bad count",
			hist:            writev2.Histogram{ResetHint: writev2.Histogram_RESET_HINT_GAUGE, Count: ci(99), PositiveSpans: span(2), PositiveDeltas: []int64{1, 0}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "observation count",
		},
		{
			name:            "integer gauge RESET_HINT_GAUGE with negative bucket count",
			hist:            writev2.Histogram{ResetHint: writev2.Histogram_RESET_HINT_GAUGE, Count: ci(1), PositiveSpans: span(2), PositiveDeltas: []int64{2, -5}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "negative",
		},
		{
			name:            "integer NHCB gauge RESET_HINT_GAUGE with unsorted bounds",
			hist:            writev2.Histogram{Schema: -53, ResetHint: writev2.Histogram_RESET_HINT_GAUGE, Count: ci(2), CustomValues: []float64{5, 1}, PositiveSpans: span(2), PositiveDeltas: []int64{1, 0}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "custom buckets",
		},
		{
			name:            "float gauge RESET_HINT_GAUGE with negative CountFloat",
			hist:            writev2.Histogram{ResetHint: writev2.Histogram_RESET_HINT_GAUGE, Count: cf(-1), PositiveSpans: span(1), PositiveCounts: []float64{1}},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "histogram's observation count is negative",
		},
		{
			name:           "stale float marker passes without validation",
			hist:           writev2.Histogram{Schema: -53, Count: cf(-1), Sum: stale, CustomValues: []float64{1}, PositiveCounts: []float64{1, 2}},
			wantStatus:     http.StatusNoContent,
			wantHistograms: 1,
			wantExemplars:  1,
			wantMetricType: "float_histogram",
		},
		{
			name:           "stale gauge marker passes without validation",
			hist:           writev2.Histogram{ResetHint: writev2.Histogram_RESET_HINT_GAUGE, Count: ci(0), Sum: stale, PositiveSpans: span(1), PositiveDeltas: []int64{1}},
			wantStatus:     http.StatusNoContent,
			wantHistograms: 1,
			wantExemplars:  1,
			wantMetricType: "gauge_histogram",
		},
		{
			name:       "unknown schema drops before validation",
			hist:       writev2.Histogram{Schema: -10, ResetHint: writev2.Histogram_RESET_HINT_GAUGE, Count: cf(-1), PositiveSpans: span(1), PositiveCounts: []float64{-5}},
			wantStatus: http.StatusNoContent,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hist := tc.hist
			if hist.Sum == 0 {
				hist.Sum = 1
			}
			hist.Timestamp = 1

			writeReceiver, tel, sink, obs := newObservedPRWReceiver(t)

			resp := sendPRW(t, writeReceiver, &writev2.Request{
				Symbols: symbols,
				Timeseries: []writev2.TimeSeries{
					validGauge,
					{
						Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
						LabelsRefs: histLabels,
						Histograms: []writev2.Histogram{hist},
						Exemplars:  exemplar,
					},
				},
			})
			defer resp.Body.Close()

			body, readErr := io.ReadAll(resp.Body)
			require.NoError(t, readErr)
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
			if tc.wantErrContains != "" {
				assert.Contains(t, string(body), tc.wantErrContains)
				errLogs := obs.FilterLevelExact(zapcore.ErrorLevel).All()
				require.Len(t, errLogs, 1)
				assert.Equal(t, "Dropping Native Histogram that cannot be converted", errLogs[0].Message)
				assert.Equal(t, "test_hist", errLogs[0].ContextMap()["metric_name"])
			} else {
				assert.Empty(t, obs.FilterLevelExact(zapcore.ErrorLevel).All())
			}

			written, err := remote.ParseWriteResponseStats(resp)
			require.NoError(t, err)
			assert.Equal(t, remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    1,
				Histograms: tc.wantHistograms,
				Exemplars:  tc.wantExemplars,
			}, written)
			require.Len(t, sink.AllMetrics(), 1)
			assert.Equal(t, 1, sink.AllMetrics()[0].DataPointCount())
			assertDroppedSeriesMetric(t, tel, tc.wantMetricType)
		})
	}

	// Protobuf round-tripping turns empty non-nil slices into nil; verify direct normalization too.
	t.Run("empty non-nil CustomValues normalized to nil", func(t *testing.T) {
		require.NoError(t, validatePrometheusHistogram(&writev2.Histogram{
			Schema: 0, Count: cf(1), Sum: 1, CustomValues: []float64{},
			PositiveSpans: span(1), PositiveCounts: []float64{1},
		}))
		require.NoError(t, validatePrometheusHistogram(&writev2.Histogram{
			Schema: 0, Count: ci(1), Sum: 1, CustomValues: []float64{},
			PositiveSpans: span(1), PositiveDeltas: []int64{1},
		}))
	})
}

func newObservedPRWReceiver(t *testing.T) (*prometheusRemoteWriteReceiver, *componenttest.Telemetry, *consumertest.MetricsSink, *observer.ObservedLogs) {
	t.Helper()
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.WithoutCancel(t.Context()))) })

	core, obs := observer.New(zapcore.DebugLevel)
	settings := metadatatest.NewSettings(tel)
	settings.Logger = zap.New(core)

	sink := &consumertest.MetricsSink{}
	prw, err := NewFactory().CreateMetrics(t.Context(), settings, createDefaultConfig(), sink)
	require.NoError(t, err)
	writeReceiver := prw.(*prometheusRemoteWriteReceiver)
	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             component.MustNewID("test"),
		Transport:              "http",
		ReceiverCreateSettings: settings,
	})
	require.NoError(t, err)
	writeReceiver.obsrecv = obsrecv
	t.Cleanup(writeReceiver.rmCache.Purge)
	return writeReceiver, tel, sink, obs
}

func assertDroppedSeriesMetric(t *testing.T, tel *componenttest.Telemetry, metricType string) {
	t.Helper()
	if metricType == "" {
		_, err := tel.GetMetric("otelcol_receiver_prometheusremotewrite_dropped_series")
		assert.Error(t, err)
		return
	}
	metadatatest.AssertEqualReceiverPrometheusremotewriteDroppedSeries(t, tel,
		[]metricdata.DataPoint[int64]{{
			Attributes: otelattr.NewSet(otelattr.String("metric_type", metricType)),
			Value:      1,
		}},
		metricdatatest.IgnoreTimestamp())
}

func TestDroppedFloatAndGaugeHistogramsAreCountedAsWritten(t *testing.T) {
	labelRefs := []uint32{1, 2, 3, 4, 5, 6}
	validFloatExp := writev2.Histogram{
		Schema: 0, Count: &writev2.Histogram_CountFloat{CountFloat: 3}, Sum: 6, Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 2}}, PositiveCounts: []float64{1, 2},
	}
	validFloatNHCB := writev2.Histogram{
		Schema: -53, Count: &writev2.Histogram_CountFloat{CountFloat: 3}, Sum: 6, Timestamp: 1,
		CustomValues: []float64{1.0}, PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 2}}, PositiveCounts: []float64{1, 2},
	}
	floatGauge := validFloatExp
	floatGauge.ResetHint = writev2.Histogram_RESET_HINT_GAUGE
	validIntGauge := exemplarHistogram([]int64{1, 1})[0]
	validIntGauge.ResetHint = writev2.Histogram_RESET_HINT_GAUGE
	staleFloat := writev2.Histogram{
		Schema: -53, Count: &writev2.Histogram_CountFloat{CountFloat: 0}, Sum: math.Float64frombits(value.StaleNaN), Timestamp: 1,
		CustomValues: []float64{1.0}, PositiveCounts: []float64{1, 2},
	}
	staleGauge := writev2.Histogram{
		Schema: 0, ResetHint: writev2.Histogram_RESET_HINT_GAUGE, Count: &writev2.Histogram_CountInt{CountInt: 0}, Sum: math.Float64frombits(value.StaleNaN), Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 1}}, PositiveDeltas: []int64{1},
	}

	const histType = writev2.Metadata_METRIC_TYPE_HISTOGRAM
	for _, tc := range []struct {
		name           string
		metaType       writev2.Metadata_MetricType
		histograms     []writev2.Histogram
		wantHistograms int
		wantMetricType string
	}{
		{"valid float exponential histogram", histType, []writev2.Histogram{validFloatExp}, 1, "float_histogram"},
		{"valid float NHCB histogram", histType, []writev2.Histogram{validFloatNHCB}, 1, "float_histogram"},
		{"multiple float histograms dedup to one dropped series", histType, []writev2.Histogram{validFloatExp, validFloatNHCB}, 2, "float_histogram"},
		{"RESET_HINT_GAUGE with HISTOGRAM metadata", histType, []writev2.Histogram{validIntGauge}, 1, "gauge_histogram"},
		{"RESET_HINT_GAUGE with UNSPECIFIED metadata", writev2.Metadata_METRIC_TYPE_UNSPECIFIED, []writev2.Histogram{validIntGauge}, 1, "gauge_histogram"},
		{"float + RESET_HINT_GAUGE takes gauge_histogram precedence", histType, []writev2.Histogram{floatGauge}, 1, "gauge_histogram"},
		{"multiple gauge histograms dedup to one dropped series", histType, []writev2.Histogram{validIntGauge, floatGauge}, 2, "gauge_histogram"},
		{"mixed float then gauge histogram dedups to gauge_histogram", histType, []writev2.Histogram{validFloatExp, validIntGauge}, 2, "gauge_histogram"},
		{"mixed gauge then float histogram dedups to gauge_histogram", histType, []writev2.Histogram{validIntGauge, validFloatExp}, 2, "gauge_histogram"},
		{"stale float histogram", histType, []writev2.Histogram{staleFloat}, 1, "float_histogram"},
		{"stale gauge histogram", histType, []writev2.Histogram{staleGauge}, 1, "gauge_histogram"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeReceiver, tel, sink, obs := newObservedPRWReceiver(t)

			resp := sendPRW(t, writeReceiver, &writev2.Request{
				Symbols: exemplarSymbols,
				Timeseries: []writev2.TimeSeries{{
					Metadata:   writev2.Metadata{Type: tc.metaType},
					LabelsRefs: labelRefs,
					Histograms: tc.histograms,
					Exemplars:  theExemplar(),
				}},
			})
			defer resp.Body.Close()

			require.Equal(t, http.StatusNoContent, resp.StatusCode)
			written, err := remote.ParseWriteResponseStats(resp)
			require.NoError(t, err)
			assert.Equal(t, remote.WriteResponseStats{Confirmed: true, Histograms: tc.wantHistograms, Exemplars: 1}, written)
			assert.Empty(t, sink.AllMetrics())
			assertDroppedSeriesMetric(t, tel, tc.wantMetricType)

			debugEntries := obs.FilterLevelExact(zapcore.DebugLevel).All()
			require.Len(t, debugEntries, 1)
			assert.Equal(t, "Dropped series of a type the receiver does not support; its samples and histograms are counted as written", debugEntries[0].Message)
			assert.Equal(t, tc.wantMetricType, debugEntries[0].ContextMap()["metric_type"])
		})
	}
}

func TestHistogramExemplarSuppressionAcrossMixedSeries(t *testing.T) {
	labelsRefs := []uint32{1, 2, 3, 4, 5, 6, 7, 8}
	validFloat := writev2.Histogram{
		Schema: 0, Count: &writev2.Histogram_CountFloat{CountFloat: 3}, Sum: 6, Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 2}}, PositiveCounts: []float64{1, 2},
	}
	validInt := exemplarHistogram([]int64{1, 1})[0]
	pastOverflow := writev2.Histogram{
		Schema: 0, Count: &writev2.Histogram_CountInt{CountInt: 3}, Sum: 6, Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 2000, Length: 2}}, PositiveDeltas: []int64{1, 1},
	}
	// Negative bucket population fails both receiver validation and Prometheus structural validation.
	badInt := writev2.Histogram{
		Schema: 0, Count: &writev2.Histogram_CountInt{CountInt: 3}, Sum: 1, Timestamp: 2,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 2}}, PositiveDeltas: []int64{2, -5},
	}
	badFloat := writev2.Histogram{
		Schema: 0, Count: &writev2.Histogram_CountFloat{CountFloat: -1}, Sum: 1, Timestamp: 2,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 1}}, PositiveCounts: []float64{1},
	}
	unknownSchema := writev2.Histogram{
		Schema: -10, Count: &writev2.Histogram_CountInt{CountInt: 1}, Sum: 1, Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 1}}, PositiveDeltas: []int64{1},
	}
	unknownSchemaFloatGauge := writev2.Histogram{
		Schema: -10, ResetHint: writev2.Histogram_RESET_HINT_GAUGE, Count: &writev2.Histogram_CountFloat{CountFloat: 1}, Sum: 1, Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 1}}, PositiveCounts: []float64{1},
	}

	histTS := func(hists []writev2.Histogram, ex []writev2.Exemplar, samples ...writev2.Sample) writev2.TimeSeries {
		return writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_HISTOGRAM},
			LabelsRefs: labelsRefs,
			Samples:    samples,
			Histograms: hists,
			Exemplars:  ex,
		}
	}
	summaryTS := func(samples ...writev2.Sample) writev2.TimeSeries {
		return writev2.TimeSeries{
			Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_SUMMARY},
			LabelsRefs: labelsRefs,
			Samples:    samples,
		}
	}
	sample := writev2.Sample{Value: 1, Timestamp: 1}

	for _, tc := range []struct {
		name            string
		series          []writev2.TimeSeries
		wantStatus      int
		wantErrContains string
		wantSamples     int
		wantHistograms  int
		wantExemplars   int
		wantAttached    int
		wantMetricType  string
	}{
		{
			name:            "refused badInt and valid float in same TimeSeries counts exemplar",
			series:          []writev2.TimeSeries{histTS([]writev2.Histogram{badInt, validFloat}, theExemplar())},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "negative",
			wantHistograms:  1,
			wantExemplars:   1,
			wantMetricType:  "float_histogram",
		},
		{
			name:            "refused malformed float and valid float in same TimeSeries counts exemplar",
			series:          []writev2.TimeSeries{histTS([]writev2.Histogram{badFloat, validFloat}, theExemplar())},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "negative",
			wantHistograms:  1,
			wantExemplars:   1,
			wantMetricType:  "float_histogram",
		},
		{
			name: "limit-dropped TS followed by valid float TS counts exemplar",
			series: []writev2.TimeSeries{
				histTS([]writev2.Histogram{pastOverflow}, theExemplar()),
				histTS([]writev2.Histogram{validFloat}, nil),
			},
			wantStatus:     http.StatusNoContent,
			wantHistograms: 1,
			wantExemplars:  1,
			wantMetricType: "float_histogram",
		},
		{
			name: "valid float TS followed by limit-dropped TS counts exemplar",
			series: []writev2.TimeSeries{
				histTS([]writev2.Histogram{validFloat}, theExemplar()),
				histTS([]writev2.Histogram{pastOverflow}, nil),
			},
			wantStatus:     http.StatusNoContent,
			wantHistograms: 1,
			wantExemplars:  1,
			wantMetricType: "float_histogram",
		},
		{
			name: "valid float TS followed by valid integer TS attaches exemplar once without double counting",
			series: []writev2.TimeSeries{
				histTS([]writev2.Histogram{validFloat}, theExemplar()),
				histTS([]writev2.Histogram{validInt}, nil),
			},
			wantStatus:     http.StatusNoContent,
			wantHistograms: 2,
			wantExemplars:  1,
			wantAttached:   1,
			wantMetricType: "float_histogram",
		},
		{
			name: "limit-dropped TS followed by classic histogram TS counts exemplar",
			series: []writev2.TimeSeries{
				histTS([]writev2.Histogram{pastOverflow}, theExemplar()),
				histTS(nil, nil, sample),
			},
			wantStatus:     http.StatusNoContent,
			wantSamples:    1,
			wantExemplars:  1,
			wantMetricType: "classic_histogram",
		},
		{
			name: "refused badInt followed by SUMMARY with sample counts exemplar",
			series: []writev2.TimeSeries{
				histTS([]writev2.Histogram{badInt}, theExemplar()),
				summaryTS(sample),
			},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "negative",
			wantSamples:     1,
			wantExemplars:   1,
			wantMetricType:  "summary",
		},
		{
			name: "refused badInt followed by exemplar-only SUMMARY without sample suppresses exemplar",
			series: []writev2.TimeSeries{
				histTS([]writev2.Histogram{badInt}, theExemplar()),
				{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_SUMMARY},
					LabelsRefs: labelsRefs,
					Exemplars:  theExemplar(),
				},
			},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "negative",
		},
		{
			name:            "HISTOGRAM with classic sample and badInt fails with 400 and counts exemplar",
			series:          []writev2.TimeSeries{histTS([]writev2.Histogram{badInt}, theExemplar(), sample)},
			wantStatus:      http.StatusBadRequest,
			wantErrContains: "negative",
			wantSamples:     1,
			wantExemplars:   1,
			wantMetricType:  "classic_histogram",
		},
		{
			name:           "HISTOGRAM with classic sample and validInt attaches exemplar once without double counting",
			series:         []writev2.TimeSeries{histTS([]writev2.Histogram{validInt}, theExemplar(), sample)},
			wantStatus:     http.StatusNoContent,
			wantSamples:    1,
			wantHistograms: 1,
			wantExemplars:  1,
			wantAttached:   1,
			wantMetricType: "classic_histogram",
		},
		{
			name:       "unknown schema only suppresses exemplar",
			series:     []writev2.TimeSeries{histTS([]writev2.Histogram{unknownSchema}, theExemplar())},
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "unknown schema float gauge drops before flavor check without dropped_series",
			series:     []writev2.TimeSeries{histTS([]writev2.Histogram{unknownSchemaFloatGauge}, theExemplar())},
			wantStatus: http.StatusNoContent,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeReceiver, tel, sink, _ := newObservedPRWReceiver(t)

			resp := sendPRW(t, writeReceiver, &writev2.Request{
				Symbols:    exemplarSymbols,
				Timeseries: tc.series,
			})
			defer resp.Body.Close()

			body, readErr := io.ReadAll(resp.Body)
			require.NoError(t, readErr)
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
			if tc.wantErrContains != "" {
				assert.Contains(t, string(body), tc.wantErrContains)
			}
			written, err := remote.ParseWriteResponseStats(resp)
			require.NoError(t, err)
			assert.Equal(t, remote.WriteResponseStats{
				Confirmed:  true,
				Samples:    tc.wantSamples,
				Histograms: tc.wantHistograms,
				Exemplars:  tc.wantExemplars,
			}, written)

			attached := 0
			for _, md := range sink.AllMetrics() {
				for _, rm := range md.ResourceMetrics().All() {
					for _, sm := range rm.ScopeMetrics().All() {
						for _, m := range sm.Metrics().All() {
							if m.Type() == pmetric.MetricTypeExponentialHistogram {
								for _, dp := range m.ExponentialHistogram().DataPoints().All() {
									attached += dp.Exemplars().Len()
								}
							}
						}
					}
				}
			}
			assert.Equal(t, tc.wantAttached, attached)
			assertDroppedSeriesMetric(t, tel, tc.wantMetricType)
		})
	}
}

func TestGaugeHistogramMetadataRouting(t *testing.T) {
	symbols := []string{
		"", "__name__", "test_gauge_hist", "job", "test_job", "instance", "test_instance",
		"trace_id", "4bf92f3577b34da6a3ce929d0e0e4736",
	}
	labelRefs := []uint32{1, 2, 3, 4, 5, 6}
	sample := []writev2.Sample{{Value: 1, Timestamp: 1}}
	exemplar := []writev2.Exemplar{{LabelsRefs: []uint32{7, 8}, Value: 1.5, Timestamp: 1}}

	intExp := func(hint writev2.Histogram_ResetHint) writev2.Histogram {
		return writev2.Histogram{
			Schema: 0, ResetHint: hint, Count: &writev2.Histogram_CountInt{CountInt: 3}, Sum: 6, Timestamp: 1,
			PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 2}}, PositiveDeltas: []int64{1, 1},
		}
	}
	intNHCB := writev2.Histogram{
		Schema: -53, Count: &writev2.Histogram_CountInt{CountInt: 3}, Sum: 6, Timestamp: 1,
		CustomValues: []float64{1.0}, PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 2}}, PositiveDeltas: []int64{1, 1},
	}
	floatExp := writev2.Histogram{
		Schema: 0, Count: &writev2.Histogram_CountFloat{CountFloat: 3}, Sum: 6, Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 2}}, PositiveCounts: []float64{1, 2},
	}
	staleExp := writev2.Histogram{
		Schema: 0, Count: &writev2.Histogram_CountInt{CountInt: 0}, Sum: math.Float64frombits(value.StaleNaN), Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 1}}, PositiveDeltas: []int64{1},
	}
	unknownSchema := writev2.Histogram{Schema: -10, Count: &writev2.Histogram_CountInt{CountInt: 1}, Sum: 1, Timestamp: 1}
	badIntExp := writev2.Histogram{
		Schema: 0, ResetHint: writev2.Histogram_RESET_HINT_UNSPECIFIED, Count: &writev2.Histogram_CountInt{CountInt: 1}, Sum: 1, Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 2}}, PositiveDeltas: []int64{1},
	}
	badFloatExp := writev2.Histogram{
		Schema: 0, Count: &writev2.Histogram_CountFloat{CountFloat: -1}, Sum: 1, Timestamp: 1,
		PositiveSpans: []writev2.BucketSpan{{Offset: 0, Length: 1}}, PositiveCounts: []float64{1},
	}
	badUnknownSchema := writev2.Histogram{
		Schema: -10, Count: &writev2.Histogram_CountFloat{CountFloat: -1}, Sum: 1, Timestamp: 1,
	}

	const droppedMsg = "Dropped series of a type the receiver does not support; its samples and histograms are counted as written"
	const expectedSeries = `{__name__="test_gauge_hist", instance="test_instance", job="test_job"}`

	tests := []struct {
		name              string
		samples           []writev2.Sample
		histograms        []writev2.Histogram
		wantStatus        int
		wantErrContains   string
		wantSamples       int
		wantHistograms    int
		wantExemplars     int
		wantDroppedSeries int64
		wantInvalidSchema int
		wantInvalidHist   int
	}{
		{
			name: "classic samples with exemplar", samples: sample,
			wantSamples: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "native histogram with RESET_HINT_UNSPECIFIED", histograms: []writev2.Histogram{intExp(writev2.Histogram_RESET_HINT_UNSPECIFIED)},
			wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "native histogram with RESET_HINT_YES", histograms: []writev2.Histogram{intExp(writev2.Histogram_RESET_HINT_YES)},
			wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "native histogram with RESET_HINT_NO", histograms: []writev2.Histogram{intExp(writev2.Histogram_RESET_HINT_NO)},
			wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "native histogram with RESET_HINT_GAUGE", histograms: []writev2.Histogram{intExp(writev2.Histogram_RESET_HINT_GAUGE)},
			wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "float native histogram", histograms: []writev2.Histogram{floatExp},
			wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "stale marker native histogram", histograms: []writev2.Histogram{staleExp},
			wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "multiple native histograms in one series", histograms: []writev2.Histogram{intExp(writev2.Histogram_RESET_HINT_GAUGE), intNHCB},
			wantHistograms: 2, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "both classic samples and native histogram", samples: sample, histograms: []writev2.Histogram{intExp(writev2.Histogram_RESET_HINT_GAUGE)},
			wantSamples: 1, wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "both classic samples and float native histogram", samples: sample, histograms: []writev2.Histogram{floatExp},
			wantSamples: 1, wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1,
		},
		{
			name: "exemplar-only series", wantExemplars: 1,
		},
		{
			name: "unknown schema only suppresses exemplar", histograms: []writev2.Histogram{unknownSchema},
			wantInvalidSchema: 1,
		},
		{
			name: "unknown schema with valid native histogram keeps exemplar", histograms: []writev2.Histogram{unknownSchema, intExp(writev2.Histogram_RESET_HINT_UNSPECIFIED)},
			wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1, wantInvalidSchema: 1,
		},
		{
			name: "classic samples with unknown schema keeps exemplar", samples: sample, histograms: []writev2.Histogram{unknownSchema},
			wantSamples: 1, wantExemplars: 1, wantDroppedSeries: 1, wantInvalidSchema: 1,
		},
		{
			name: "malformed integer native histogram rejected with 400", histograms: []writev2.Histogram{badIntExp},
			wantStatus: http.StatusBadRequest, wantErrContains: "spans need 2 buckets, have 1 buckets", wantInvalidHist: 1,
		},
		{
			name: "malformed float native histogram rejected with 400", histograms: []writev2.Histogram{badFloatExp},
			wantStatus: http.StatusBadRequest, wantErrContains: "histogram's observation count is negative", wantInvalidHist: 1,
		},
		{
			name: "malformed and valid native histograms return 400 and count valid", histograms: []writev2.Histogram{badIntExp, intExp(writev2.Histogram_RESET_HINT_UNSPECIFIED)},
			wantStatus: http.StatusBadRequest, wantErrContains: "spans need 2 buckets, have 1 buckets",
			wantHistograms: 1, wantExemplars: 1, wantDroppedSeries: 1, wantInvalidHist: 1,
		},
		{
			name: "classic samples with malformed native histogram return 400 and count samples", samples: sample, histograms: []writev2.Histogram{badIntExp},
			wantStatus: http.StatusBadRequest, wantErrContains: "spans need 2 buckets, have 1 buckets",
			wantSamples: 1, wantExemplars: 1, wantDroppedSeries: 1, wantInvalidHist: 1,
		},
		{
			name: "malformed unknown schema dropped before validation", histograms: []writev2.Histogram{badUnknownSchema},
			wantInvalidSchema: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			writeReceiver, tel, sink, obs := newObservedPRWReceiver(t)

			resp := sendPRW(t, writeReceiver, &writev2.Request{
				Symbols: symbols,
				Timeseries: []writev2.TimeSeries{{
					Metadata:   writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGEHISTOGRAM},
					LabelsRefs: labelRefs,
					Samples:    tc.samples,
					Histograms: tc.histograms,
					Exemplars:  exemplar,
				}},
			})
			defer resp.Body.Close()

			wantStatus := tc.wantStatus
			if wantStatus == 0 {
				wantStatus = http.StatusNoContent
			}
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, wantStatus, resp.StatusCode, string(body))
			if tc.wantErrContains != "" {
				assert.Contains(t, string(body), tc.wantErrContains)
			}
			written, err := remote.ParseWriteResponseStats(resp)
			require.NoError(t, err)
			assert.Equal(t, remote.WriteResponseStats{
				Confirmed: true, Samples: tc.wantSamples, Histograms: tc.wantHistograms, Exemplars: tc.wantExemplars,
			}, written)
			assert.Empty(t, sink.AllMetrics())
			assert.Equal(t, 0, writeReceiver.rmCache.Len())

			if tc.wantDroppedSeries > 0 {
				assertDroppedSeriesMetric(t, tel, "gauge_histogram")
			} else {
				assertDroppedSeriesMetric(t, tel, "")
			}

			var droppedLogs, invalidSchemaLogs, invalidHistLogs int
			for _, entry := range obs.All() {
				switch entry.Message {
				case droppedMsg:
					assert.Equal(t, zapcore.DebugLevel, entry.Level)
					droppedLogs++
					assert.Equal(t, map[string]any{"series": expectedSeries, "metric_type": "gauge_histogram"}, entry.ContextMap())
				case "Dropping histogram with invalid schema":
					assert.Equal(t, zapcore.DebugLevel, entry.Level)
					invalidSchemaLogs++
				case "Dropping Native Histogram that cannot be converted":
					assert.Equal(t, zapcore.ErrorLevel, entry.Level)
					invalidHistLogs++
				default:
					t.Errorf("unexpected log message: %q", entry.Message)
				}
			}
			assert.Equal(t, int(tc.wantDroppedSeries), droppedLogs)
			assert.Equal(t, tc.wantInvalidSchema, invalidSchemaLogs)
			assert.Equal(t, tc.wantInvalidHist, invalidHistLogs)
		})
	}

	// Cross-TimeSeries exemplar acceptance for the same label set (both orderings).
	t.Run("multi-series exemplar acceptance", func(t *testing.T) {
		pastOverflow := writev2.Histogram{
			Schema: 0, Count: &writev2.Histogram_CountInt{CountInt: 3}, Sum: 6, Timestamp: 1,
			PositiveSpans: []writev2.BucketSpan{{Offset: 2000, Length: 2}}, PositiveDeltas: []int64{1, 1},
		}
		validGauge := intExp(writev2.Histogram_RESET_HINT_UNSPECIFIED)
		mkTS := func(typ writev2.Metadata_MetricType, s []writev2.Sample, h []writev2.Histogram, ex []writev2.Exemplar) writev2.TimeSeries {
			return writev2.TimeSeries{Metadata: writev2.Metadata{Type: typ}, LabelsRefs: labelRefs, Samples: s, Histograms: h, Exemplars: ex}
		}
		const (
			gh   = writev2.Metadata_METRIC_TYPE_GAUGEHISTOGRAM
			hist = writev2.Metadata_METRIC_TYPE_HISTOGRAM
			sum  = writev2.Metadata_METRIC_TYPE_SUMMARY
		)

		for _, tc := range []struct {
			name           string
			series         []writev2.TimeSeries
			wantSamples    int
			wantHistograms int
			wantExemplars  int
		}{
			{
				name:           "unknown schema then valid gauge histogram",
				series:         []writev2.TimeSeries{mkTS(gh, nil, []writev2.Histogram{unknownSchema}, exemplar), mkTS(gh, nil, []writev2.Histogram{validGauge}, nil)},
				wantHistograms: 1, wantExemplars: 1,
			},
			{
				name:           "valid gauge histogram then unknown schema",
				series:         []writev2.TimeSeries{mkTS(gh, nil, []writev2.Histogram{validGauge}, exemplar), mkTS(gh, nil, []writev2.Histogram{unknownSchema}, nil)},
				wantHistograms: 1, wantExemplars: 1,
			},
			{
				name:        "unknown schema then classic gauge samples",
				series:      []writev2.TimeSeries{mkTS(gh, nil, []writev2.Histogram{unknownSchema}, exemplar), mkTS(gh, sample, nil, nil)},
				wantSamples: 1, wantExemplars: 1,
			},
			{
				name:        "classic gauge samples then unknown schema",
				series:      []writev2.TimeSeries{mkTS(gh, sample, nil, exemplar), mkTS(gh, nil, []writev2.Histogram{unknownSchema}, nil)},
				wantSamples: 1, wantExemplars: 1,
			},
			{
				name:           "limit-dropped HISTOGRAM then valid GAUGEHISTOGRAM",
				series:         []writev2.TimeSeries{mkTS(hist, nil, []writev2.Histogram{pastOverflow}, exemplar), mkTS(gh, nil, []writev2.Histogram{validGauge}, nil)},
				wantHistograms: 1, wantExemplars: 1,
			},
			{
				name:           "valid GAUGEHISTOGRAM then limit-dropped HISTOGRAM",
				series:         []writev2.TimeSeries{mkTS(gh, nil, []writev2.Histogram{validGauge}, exemplar), mkTS(hist, nil, []writev2.Histogram{pastOverflow}, nil)},
				wantHistograms: 1, wantExemplars: 1,
			},
			{
				name:        "unknown schema then classic HISTOGRAM samples",
				series:      []writev2.TimeSeries{mkTS(gh, nil, []writev2.Histogram{unknownSchema}, exemplar), mkTS(hist, sample, nil, nil)},
				wantSamples: 1, wantExemplars: 1,
			},
			{
				name:        "unknown schema then SUMMARY with sample",
				series:      []writev2.TimeSeries{mkTS(gh, nil, []writev2.Histogram{unknownSchema}, exemplar), mkTS(sum, sample, nil, nil)},
				wantSamples: 1, wantExemplars: 1,
			},
			{
				name:          "unknown schema then exemplar-only SUMMARY without sample suppresses exemplar",
				series:        []writev2.TimeSeries{mkTS(gh, nil, []writev2.Histogram{unknownSchema}, exemplar), mkTS(sum, nil, nil, exemplar)},
				wantExemplars: 0,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink := &consumertest.MetricsSink{}
				resp := sendPRW(t, setupMetricsReceiverWithConsumer(t, sink), &writev2.Request{Symbols: symbols, Timeseries: tc.series})
				defer resp.Body.Close()

				require.Equal(t, http.StatusNoContent, resp.StatusCode)
				written, err := remote.ParseWriteResponseStats(resp)
				require.NoError(t, err)
				assert.Equal(t, remote.WriteResponseStats{
					Confirmed: true, Samples: tc.wantSamples, Histograms: tc.wantHistograms, Exemplars: tc.wantExemplars,
				}, written)
				assert.Empty(t, sink.AllMetrics())
			})
		}

		t.Run("valid GAUGEHISTOGRAM then translated HISTOGRAM attaches exemplar without double-counting", func(t *testing.T) {
			sink := &consumertest.MetricsSink{}
			resp := sendPRW(t, setupMetricsReceiverWithConsumer(t, sink), &writev2.Request{
				Symbols: symbols,
				Timeseries: []writev2.TimeSeries{
					mkTS(gh, nil, []writev2.Histogram{validGauge}, exemplar),
					mkTS(hist, nil, []writev2.Histogram{intExp(writev2.Histogram_RESET_HINT_UNSPECIFIED)}, nil),
				},
			})
			defer resp.Body.Close()

			require.Equal(t, http.StatusNoContent, resp.StatusCode)
			written, err := remote.ParseWriteResponseStats(resp)
			require.NoError(t, err)
			assert.Equal(t, remote.WriteResponseStats{
				Confirmed: true, Histograms: 2, Exemplars: 1,
			}, written)
			require.Len(t, sink.AllMetrics(), 1)
			dp := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0)
			assert.Equal(t, 1, dp.Exemplars().Len())
		})
	})
}
