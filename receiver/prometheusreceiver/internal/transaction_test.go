// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/exemplar"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/metadata"
	"github.com/prometheus/prometheus/scrape"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/tsdbutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus"
	mdata "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver/internal/metadatatest"
)

const (
	ts                  = int64(1555366610000)
	interval            = int64(15 * 1000)
	tsNanos             = pcommon.Timestamp(ts * 1e6)
	tsPlusIntervalNanos = pcommon.Timestamp((ts + interval) * 1e6)
)

var (
	target = scrape.NewTarget(
		labels.FromMap(map[string]string{
			model.InstanceLabel: "localhost:8080",
			model.AddressLabel:  "localhost:8080",
			model.SchemeLabel:   "http",
		}),
		&config.ScrapeConfig{},
		map[model.LabelName]model.LabelValue{
			model.AddressLabel: "localhost:8080",
			model.SchemeLabel:  "http",
		},
		nil,
	)

	scrapeCtx = scrape.ContextWithMetricMetadataStore(
		scrape.ContextWithTarget(context.Background(), target),
		testMetadataStore(testMetadata),
	)
)

func TestTransactionCommitWithoutAdding(t *testing.T) {
	testTransactionCommitWithoutAdding(t)
}

func testTransactionCommitWithoutAdding(t *testing.T) {
	tr := newTransaction(scrapeCtx, consumertest.NewNop(), labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	assert.NoError(t, tr.Commit())
}

func TestTransactionRollbackDoesNothing(t *testing.T) {
	testTransactionRollbackDoesNothing(t)
}

func testTransactionRollbackDoesNothing(t *testing.T) {
	tr := newTransaction(scrapeCtx, consumertest.NewNop(), labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	assert.NoError(t, tr.Rollback())
}

func TestTransactionUpdateMetadataDoesNothing(t *testing.T) {
	testTransactionUpdateMetadataDoesNothing(t)
}

func testTransactionUpdateMetadataDoesNothing(t *testing.T) {
	tr := newTransaction(scrapeCtx, consumertest.NewNop(), labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	_, err := tr.updateMetadata(0, labels.New(), metadata.Metadata{})
	assert.NoError(t, err)
}

func TestTransactionAppendNoTarget(t *testing.T) {
	testTransactionAppendNoTarget(t)
}

func testTransactionAppendNoTarget(t *testing.T) {
	badLabels := labels.FromStrings(model.MetricNameLabel, "counter_test")
	tr := newTransaction(scrapeCtx, consumertest.NewNop(), labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	_, err := tr.Append(0, badLabels, 0, time.Now().Unix()*1000, 1.0, nil, nil, storage.AOptions{})
	assert.Error(t, err)
}

func TestTransactionAppendNoMetricName(t *testing.T) {
	testTransactionAppendNoMetricName(t)
}

func testTransactionAppendNoMetricName(t *testing.T) {
	jobNotFoundLb := labels.FromMap(map[string]string{
		model.InstanceLabel: "localhost:8080",
		model.JobLabel:      "test2",
	})
	tr := newTransaction(scrapeCtx, consumertest.NewNop(), labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	_, err := tr.Append(0, jobNotFoundLb, 0, time.Now().Unix()*1000, 1.0, nil, nil, storage.AOptions{})
	assert.ErrorIs(t, err, errMetricNameNotFound)
	assert.ErrorIs(t, tr.Commit(), errNoDataToBuild)
}

func TestTransactionAppendEmptyMetricName(t *testing.T) {
	testTransactionAppendEmptyMetricName(t)
}

func testTransactionAppendEmptyMetricName(t *testing.T) {
	tr := newTransaction(scrapeCtx, consumertest.NewNop(), labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	_, err := tr.Append(0, labels.FromMap(map[string]string{
		model.InstanceLabel:   "localhost:8080",
		model.JobLabel:        "test2",
		model.MetricNameLabel: "",
	}), 0, time.Now().Unix()*1000, 1.0, nil, nil, storage.AOptions{})
	assert.ErrorIs(t, err, errMetricNameNotFound)
}

func TestTransactionAppendResource(t *testing.T) {
	testTransactionAppendResource(t)
}

func testTransactionAppendResource(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	_, err := tr.Append(0, labels.FromMap(map[string]string{
		model.InstanceLabel:   "localhost:8080",
		model.JobLabel:        "test",
		model.MetricNameLabel: "counter_test",
	}), 0, time.Now().Unix()*1000, 1.0, nil, nil, storage.AOptions{})
	assert.NoError(t, err)
	_, err = tr.Append(0, labels.FromMap(map[string]string{
		model.InstanceLabel:   "localhost:8080",
		model.JobLabel:        "test",
		model.MetricNameLabel: startTimeMetricName,
	}), 0, time.Now().UnixMilli(), 1.0, nil, nil, storage.AOptions{})
	assert.NoError(t, err)
	assert.NoError(t, tr.Commit())
	expectedResource := CreateResource("test", "localhost:8080", "localhost:8080", "http", labels.FromStrings(model.SchemeLabel, "http"))
	mds := sink.AllMetrics()
	require.Len(t, mds, 1)
	gotResource := mds[0].ResourceMetrics().At(0).Resource()
	require.Equal(t, expectedResource, gotResource)
}

func TestTransactionAppendMultipleResources(t *testing.T) {
	testTransactionAppendMultipleResources(t)
}

func testTransactionAppendMultipleResources(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	_, err := tr.Append(0, labels.FromMap(map[string]string{
		model.InstanceLabel:   "localhost:8080",
		model.JobLabel:        "test-1",
		model.MetricNameLabel: "counter_test",
	}), 0, time.Now().Unix()*1000, 1.0, nil, nil, storage.AOptions{})
	assert.NoError(t, err)
	_, err = tr.Append(0, labels.FromMap(map[string]string{
		model.InstanceLabel:   "localhost:8080",
		model.JobLabel:        "test-2",
		model.MetricNameLabel: startTimeMetricName,
	}), 0, time.Now().UnixMilli(), 1.0, nil, nil, storage.AOptions{})
	assert.NoError(t, err)
	assert.NoError(t, tr.Commit())

	expectedResources := []pcommon.Resource{
		CreateResource("test-1", "localhost:8080", "localhost:8080", "http", labels.FromStrings(model.SchemeLabel, "http")),
		CreateResource("test-2", "localhost:8080", "localhost:8080", "http", labels.FromStrings(model.SchemeLabel, "http")),
	}

	mds := sink.AllMetrics()
	require.Len(t, mds, 1)
	require.Equal(t, 2, mds[0].ResourceMetrics().Len())

	for _, expectedResource := range expectedResources {
		foundResource := false
		expectedServiceName, _ := expectedResource.Attributes().Get("service.name")
		for i := 0; i < mds[0].ResourceMetrics().Len(); i++ {
			res := mds[0].ResourceMetrics().At(i).Resource()
			if serviceName, ok := res.Attributes().Get("service.name"); ok {
				if serviceName.AsString() == expectedServiceName.AsString() {
					foundResource = true
					require.Equal(t, expectedResource, res)
					break
				}
			}
		}
		require.True(t, foundResource)
	}
}

func TestReceiverVersionAndNameAreAttached(t *testing.T) {
	testReceiverVersionAndNameAreAttached(t)
}

func testReceiverVersionAndNameAreAttached(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
	_, err := tr.Append(0, labels.FromMap(map[string]string{
		model.InstanceLabel:   "localhost:8080",
		model.JobLabel:        "test",
		model.MetricNameLabel: "counter_test",
	}), 0, time.Now().Unix()*1000, 1.0, nil, nil, storage.AOptions{})
	assert.NoError(t, err)
	assert.NoError(t, tr.Commit())

	expectedResource := CreateResource("test", "localhost:8080", "localhost:8080", "http", labels.FromStrings(model.SchemeLabel, "http"))
	mds := sink.AllMetrics()
	require.Len(t, mds, 1)
	gotResource := mds[0].ResourceMetrics().At(0).Resource()
	require.Equal(t, expectedResource, gotResource)

	gotScope := mds[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Scope()
	require.Equal(t, "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver", gotScope.Name())
	require.Equal(t, component.NewDefaultBuildInfo().Version, gotScope.Version())
}

// Ensure that we reject duplicate label keys. See https://github.com/open-telemetry/wg-prometheus/issues/44.
func TestTransactionAppendDuplicateLabels(t *testing.T) {
	testTransactionAppendDuplicateLabels(t)
}

func testTransactionAppendDuplicateLabels(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	dupLabels := labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "counter_test",
		"a", "1",
		"a", "6",
		"z", "9",
	)

	_, err := tr.Append(0, dupLabels, 0, 1917, 1.0, nil, nil, storage.AOptions{})
	assert.ErrorContains(t, err, `invalid sample: non-unique label names: "a"`)
}

func TestTransactionAppendHistogramNoLe(t *testing.T) {
	testTransactionAppendHistogramNoLe(t)
}

func testTransactionAppendHistogramNoLe(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	receiverSettings := receivertest.NewNopSettings(receivertest.NopType)
	core, observedLogs := observer.New(zap.InfoLevel)
	receiverSettings.Logger = zap.New(core)
	tr := newTransaction(
		scrapeCtx,
		sink,
		labels.EmptyLabels(),
		receiverSettings,
		nopObsRecv(t),
		nopTelemetry(t),
		false,
		true,
	)

	goodLabels := labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "hist_test_bucket",
	)

	_, err := tr.Append(0, goodLabels, 0, 1917, 1.0, nil, nil, storage.AOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, observedLogs.Len())
	assert.Equal(t, 1, observedLogs.FilterMessage("failed to add datapoint").Len())

	assert.NoError(t, tr.Commit())
	assert.Empty(t, sink.AllMetrics())
}

func TestTransactionAppendNativeHistogramBucketLimit(t *testing.T) {
	// Two populated buckets with gap empty buckets between them.
	spans := func(gap int32) []histogram.Span {
		return []histogram.Span{{Offset: 0, Length: 1}, {Offset: gap, Length: 1}}
	}
	const fits = maxExponentialHistogramBuckets - 2
	// Far over the limit, but still cheap to convert if the limit is not applied.
	const tooSparse = 1 << 20

	tests := []struct {
		name        string
		h           *histogram.Histogram
		fh          *histogram.FloatHistogram
		wantBuckets int
		wantDropped bool
	}{
		{
			name:        "integer positive spans at the limit",
			h:           &histogram.Histogram{Count: 2, Sum: 1, PositiveSpans: spans(fits), PositiveBuckets: []int64{1, 0}},
			wantBuckets: maxExponentialHistogramBuckets,
		},
		{
			name:        "float negative spans at the limit",
			fh:          &histogram.FloatHistogram{Count: 2, Sum: 1, NegativeSpans: spans(fits), NegativeBuckets: []float64{1, 1}},
			wantBuckets: maxExponentialHistogramBuckets,
		},
		{
			name:        "negative offset after the first span adds no buckets",
			h:           &histogram.Histogram{Count: 2, Sum: 1, PositiveSpans: spans(-tooSparse), PositiveBuckets: []int64{1, 0}},
			wantBuckets: 2,
		},
		{
			name:        "integer positive spans over the limit",
			h:           &histogram.Histogram{Count: 2, Sum: 1, PositiveSpans: spans(fits + 1), PositiveBuckets: []int64{1, 0}},
			wantDropped: true,
		},
		{
			name:        "integer negative spans over the limit",
			h:           &histogram.Histogram{Count: 2, Sum: 1, NegativeSpans: spans(tooSparse), NegativeBuckets: []int64{1, 0}},
			wantDropped: true,
		},
		{
			name:        "float positive spans over the limit",
			fh:          &histogram.FloatHistogram{Count: 2, Sum: 1, PositiveSpans: spans(tooSparse), PositiveBuckets: []float64{1, 1}},
			wantDropped: true,
		},
		{
			name:        "float negative spans over the limit",
			fh:          &histogram.FloatHistogram{Count: 2, Sum: 1, NegativeSpans: spans(fits + 1), NegativeBuckets: []float64{1, 1}},
			wantDropped: true,
		},
		{
			name: "both ranges together over the limit",
			h: &histogram.Histogram{
				Count:           3,
				Sum:             1,
				PositiveSpans:   spans(fits),
				PositiveBuckets: []int64{1, 0},
				NegativeSpans:   []histogram.Span{{Offset: 0, Length: 1}},
				NegativeBuckets: []int64{1},
			},
			wantDropped: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.MetricsSink)
			receiverSettings := receivertest.NewNopSettings(receivertest.NopType)
			core, observedLogs := observer.New(zap.DebugLevel)
			receiverSettings.Logger = zap.New(core)
			tel := componenttest.NewTelemetry()
			defer func() { require.NoError(t, tel.Shutdown(t.Context())) }()
			telemetry, err := mdata.NewTelemetryBuilder(tel.NewTelemetrySettings())
			require.NoError(t, err)
			tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receiverSettings, nopObsRecv(t), telemetry, false, true)

			histogramLabels := labels.FromStrings(
				model.InstanceLabel, "0.0.0.0:8855",
				model.JobLabel, "test",
				model.MetricNameLabel, "hist_test",
				// A dropped histogram must not leave behind an empty scope.
				"otel_scope_name", "custom",
			)
			ref, err := tr.Append(0, histogramLabels, 0, 1917, 0, tt.h, tt.fh, storage.AOptions{})
			require.NoError(t, err)
			_, err = tr.Append(0, labels.FromStrings(
				model.InstanceLabel, "0.0.0.0:8855",
				model.JobLabel, "test",
				model.MetricNameLabel, "counter_test",
			), 0, 1917, 1, nil, nil, storage.AOptions{})
			require.NoError(t, err)
			require.NoError(t, tr.Commit())

			mds := sink.AllMetrics()
			require.Len(t, mds, 1)
			scopes := mds[0].ResourceMetrics().At(0).ScopeMetrics()
			if tt.wantDropped {
				assert.Zero(t, ref)
				assert.Equal(t, 1, observedLogs.FilterMessage("dropping native histogram with too many buckets").Len())
				metadatatest.AssertEqualPrometheusReceiverNativeHistogramsDropped(t, tel,
					[]metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())
				require.Equal(t, 1, scopes.Len())
				require.Equal(t, 1, scopes.At(0).Metrics().Len())
				assert.Equal(t, "counter_test", scopes.At(0).Metrics().At(0).Name())
				return
			}
			assert.NotZero(t, ref)
			assert.Zero(t, observedLogs.FilterMessage("dropping native histogram with too many buckets").Len())
			_, err = tel.GetMetric("otelcol_prometheus_receiver_native_histograms_dropped")
			assert.Error(t, err)
			require.Equal(t, 2, scopes.Len())
			var point pmetric.ExponentialHistogramDataPoint
			for i := 0; i < scopes.Len(); i++ {
				if m := scopes.At(i).Metrics().At(0); m.Name() == "hist_test" {
					point = m.ExponentialHistogram().DataPoints().At(0)
				}
			}
			assert.Equal(t, tt.wantBuckets, point.Positive().BucketCounts().Len()+point.Negative().BucketCounts().Len())
		})
	}
}

func TestTransactionAppendSummaryNoQuantile(t *testing.T) {
	testTransactionAppendSummaryNoQuantile(t)
}

func testTransactionAppendSummaryNoQuantile(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	receiverSettings := receivertest.NewNopSettings(receivertest.NopType)
	core, observedLogs := observer.New(zap.InfoLevel)
	receiverSettings.Logger = zap.New(core)
	tr := newTransaction(
		scrapeCtx,
		sink,
		labels.EmptyLabels(),
		receiverSettings,
		nopObsRecv(t),
		nopTelemetry(t),
		false,
		true,
	)

	goodLabels := labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "summary_test",
	)

	_, err := tr.Append(0, goodLabels, 0, 1917, 1.0, nil, nil, storage.AOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, observedLogs.Len())
	assert.Equal(t, 1, observedLogs.FilterMessage("failed to add datapoint").Len())

	assert.NoError(t, tr.Commit())
	assert.Empty(t, sink.AllMetrics())
}

func TestTransactionAppendValidAndInvalid(t *testing.T) {
	testTransactionAppendValidAndInvalid(t)
}

func testTransactionAppendValidAndInvalid(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	receiverSettings := receivertest.NewNopSettings(receivertest.NopType)
	core, observedLogs := observer.New(zap.InfoLevel)
	receiverSettings.Logger = zap.New(core)
	tr := newTransaction(
		scrapeCtx,
		sink,
		labels.EmptyLabels(),
		receiverSettings,
		nopObsRecv(t),
		nopTelemetry(t),
		false,
		true,
	)

	// a valid counter
	_, err := tr.Append(0, labels.FromMap(map[string]string{
		model.InstanceLabel:   "localhost:8080",
		model.JobLabel:        "test",
		model.MetricNameLabel: "counter_test",
	}), 0, time.Now().Unix()*1000, 1.0, nil, nil, storage.AOptions{})
	assert.NoError(t, err)

	// summary without quantiles, should be ignored
	summarylabels := labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "summary_test",
	)

	_, err = tr.Append(0, summarylabels, 0, 1917, 1.0, nil, nil, storage.AOptions{})
	require.NoError(t, err)

	assert.Equal(t, 1, observedLogs.Len())
	assert.Equal(t, 1, observedLogs.FilterMessage("failed to add datapoint").Len())

	assert.NoError(t, tr.Commit())
	expectedResource := CreateResource("test", "localhost:8080", "localhost:8080", "http", labels.FromStrings(model.SchemeLabel, "http"))
	mds := sink.AllMetrics()
	require.Len(t, mds, 1)
	gotResource := mds[0].ResourceMetrics().At(0).Resource()
	require.Equal(t, expectedResource, gotResource)
	require.Equal(t, 1, mds[0].MetricCount())
}

func TestTransactionAppendWithEmptyLabelArrayFallbackToTargetLabels(t *testing.T) {
	testTransactionAppendWithEmptyLabelArrayFallbackToTargetLabels(t)
}

func testTransactionAppendWithEmptyLabelArrayFallbackToTargetLabels(t *testing.T) {
	sink := new(consumertest.MetricsSink)

	scrapeTarget := scrape.NewTarget(
		labels.FromMap(map[string]string{
			model.InstanceLabel: "localhost:8080",
			model.JobLabel:      "federate",
		}),
		&config.ScrapeConfig{},
		map[model.LabelName]model.LabelValue{
			model.AddressLabel: "address:8080",
			model.SchemeLabel:  "http",
		},
		nil,
	)

	ctx := scrape.ContextWithMetricMetadataStore(
		scrape.ContextWithTarget(t.Context(), scrapeTarget),
		testMetadataStore(testMetadata),
	)

	tr := newTransaction(ctx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	_, err := tr.Append(0, labels.FromMap(map[string]string{
		model.MetricNameLabel: "counter_test",
	}), 0, time.Now().Unix()*1000, 1.0, nil, nil, storage.AOptions{})
	assert.NoError(t, err)
}

func TestAppendExemplarWithNoMetricName(t *testing.T) {
	testAppendExemplarWithNoMetricName(t)
}

func testAppendExemplarWithNoMetricName(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	labels := labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
	)

	err := tr.appendExemplar(labels, exemplar.Exemplar{Value: 0})
	assert.Equal(t, errMetricNameNotFound, err)
}

func TestAppendExemplarWithEmptyMetricName(t *testing.T) {
	testAppendExemplarWithEmptyMetricName(t)
}

func testAppendExemplarWithEmptyMetricName(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	labels := labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "",
	)
	err := tr.appendExemplar(labels, exemplar.Exemplar{Value: 0})
	assert.Equal(t, errMetricNameNotFound, err)
}

func TestAppendExemplarWithDuplicateLabels(t *testing.T) {
	testAppendExemplarWithDuplicateLabels(t)
}

func testAppendExemplarWithDuplicateLabels(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	labels := labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "",
		"a", "b",
		"a", "c",
	)
	err := tr.appendExemplar(labels, exemplar.Exemplar{Value: 0})
	assert.ErrorContains(t, err, `invalid sample: non-unique label names: "a"`)
}

func TestAppendExemplarWithoutAddingMetric(t *testing.T) {
	testAppendExemplarWithoutAddingMetric(t)
}

func testAppendExemplarWithoutAddingMetric(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	labels := labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "counter_test",
		"a", "b",
	)
	err := tr.appendExemplar(labels, exemplar.Exemplar{Value: 0})
	assert.NoError(t, err)
}

func TestAppendExemplarWithNoLabels(t *testing.T) {
	testAppendExemplarWithNoLabels(t)
}

func testAppendExemplarWithNoLabels(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	err := tr.appendExemplar(labels.EmptyLabels(), exemplar.Exemplar{Value: 0})
	assert.Equal(t, errNoJobInstance, err)
}

func TestAppendExemplarWithEmptyLabelArray(t *testing.T) {
	testAppendExemplarWithEmptyLabelArray(t)
}

func testAppendExemplarWithEmptyLabelArray(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	err := tr.appendExemplar(labels.FromStrings(), exemplar.Exemplar{Value: 0})
	assert.Equal(t, errNoJobInstance, err)
}

func TestAppendSTZeroSampleNoLabels(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	_, err := tr.appendSTZeroSample(labels.FromStrings(), 0, 50)
	assert.ErrorContains(t, err, "job or instance cannot be found from labels")
}

func TestAppendHistogramCTZeroSampleNoLabels(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	_, err := tr.appendHistogramSTZeroSample(labels.FromStrings(), 0, 50, tsdbutil.GenerateTestHistogram(1), nil)
	assert.ErrorContains(t, err, "job or instance cannot be found from labels")
}

func TestAppendSTZeroSampleDuplicateLabels(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	_, err := tr.appendSTZeroSample(labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "counter_test",
		"a", "b",
		"a", "c",
	), 0, 100)
	assert.ErrorContains(t, err, "invalid sample: non-unique label names")
}

func TestAppendHistogramCTZeroSampleDuplicateLabels(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	_, err := tr.appendHistogramSTZeroSample(labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "hist_test_bucket",
		"a", "b",
		"a", "c",
	), 0, 100, nil, nil)
	assert.ErrorContains(t, err, "invalid sample: non-unique label names")
}

func TestAppendSTZeroSampleEmptyMetricName(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	_, err := tr.appendSTZeroSample(labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "",
	), 0, 100)
	assert.ErrorContains(t, err, "metricName not found")
}

func TestAppendHistogramCTZeroSampleEmptyMetricName(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	_, err := tr.appendHistogramSTZeroSample(labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "",
	), 0, 100, nil, nil)
	assert.ErrorContains(t, err, "metricName not found")
}

func TestAppendSTZeroSample(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	var atMs, ctMs int64
	atMs, ctMs = 200, 100
	_, err := tr.appendSTZeroSample(labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "counter_test",
	), atMs, ctMs)
	assert.NoError(t, err)

	_, err = tr.append(labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "counter_test",
	), atMs, 100)
	assert.NoError(t, err)

	assert.NoError(t, tr.Commit())
	expectedResource := CreateResource("test", "0.0.0.0:8855", "localhost:8080", "http", labels.FromStrings(model.SchemeLabel, "http"))
	mds := sink.AllMetrics()
	require.Len(t, mds, 1)
	gotResource := mds[0].ResourceMetrics().At(0).Resource()
	require.Equal(t, expectedResource, gotResource)
	require.Equal(t, 1, mds[0].MetricCount())
	require.Equal(
		t,
		pcommon.NewTimestampFromTime(time.UnixMilli(ctMs)),
		mds[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Sum().DataPoints().At(0).StartTimestamp(),
	)
}

func TestAppendHistogramCTZeroSample(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)

	var atMs, ctMs int64
	atMs, ctMs = 200, 100
	_, err := tr.appendHistogramSTZeroSample(labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "hist_test_bucket",
	), atMs, ctMs, nil, tsdbutil.GenerateTestFloatHistogram(1))
	assert.NoError(t, err)

	_, err = tr.appendHistogram(labels.FromStrings(
		model.InstanceLabel, "0.0.0.0:8855",
		model.JobLabel, "test",
		model.MetricNameLabel, "hist_test_bucket",
	), atMs, tsdbutil.GenerateTestHistogram(1), tsdbutil.GenerateTestFloatHistogram(1))

	assert.NoError(t, err)

	assert.NoError(t, tr.Commit())
	expectedResource := CreateResource("test", "0.0.0.0:8855", "localhost:8080", "http", labels.FromStrings(model.SchemeLabel, "http"))
	mds := sink.AllMetrics()
	require.Len(t, mds, 1)
	gotResource := mds[0].ResourceMetrics().At(0).Resource()
	require.Equal(t, expectedResource, gotResource)
	require.Equal(t, 1, mds[0].MetricCount())
	require.Equal(
		t,
		pcommon.NewTimestampFromTime(time.UnixMilli(ctMs)),
		mds[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).ExponentialHistogram().DataPoints().At(0).StartTimestamp(),
	)
}

func TestAppendHistogramReturnsStableSeriesRef(t *testing.T) {
	tr := newTxn(t, false)
	lsA := labels.FromStrings(
		model.InstanceLabel, "localhost:1234",
		model.JobLabel, "job-a",
		model.MetricNameLabel, "native_hist_test",
		"foo", "bar",
	)
	lsB := labels.FromStrings(
		model.InstanceLabel, "localhost:1234",
		model.JobLabel, "job-a",
		model.MetricNameLabel, "native_hist_test",
		"foo", "baz",
	)

	refA, err := tr.Append(0, lsA, 0, ts, 0, tsdbutil.GenerateTestHistogram(1), nil, storage.AOptions{})
	require.NoError(t, err)
	require.Equal(t, storage.SeriesRef(lsA.Hash()), refA)

	refB, err := tr.Append(0, lsB, 0, ts, 0, tsdbutil.GenerateTestHistogram(1), nil, storage.AOptions{})
	require.NoError(t, err)
	require.Equal(t, storage.SeriesRef(lsB.Hash()), refB)
	require.NotEqual(t, refA, refB)
}

func TestAppendHistogramStableSeriesRefEnablesSeriesDisappearanceTracking(t *testing.T) {
	lsA := labels.FromStrings(
		model.InstanceLabel, "localhost:1234",
		model.JobLabel, "job-a",
		model.MetricNameLabel, "native_hist_test",
		"foo", "bar",
	)
	lsB := labels.FromStrings(
		model.InstanceLabel, "localhost:1234",
		model.JobLabel, "job-a",
		model.MetricNameLabel, "native_hist_test",
		"foo", "baz",
	)

	// Scrape #1: both series are present.
	tr1 := newTxn(t, false)
	refA1, err := tr1.Append(0, lsA, 0, ts, 0, tsdbutil.GenerateTestHistogram(1), nil, storage.AOptions{})
	require.NoError(t, err)
	refB1, err := tr1.Append(0, lsB, 0, ts, 0, tsdbutil.GenerateTestHistogram(1), nil, storage.AOptions{})
	require.NoError(t, err)

	// Scrape #2: only series A is present.
	tr2 := newTxn(t, false)
	refA2, err := tr2.Append(0, lsA, 0, ts+interval, 0, tsdbutil.GenerateTestHistogram(1), nil, storage.AOptions{})
	require.NoError(t, err)

	prev := map[storage.SeriesRef]struct{}{refA1: {}, refB1: {}}
	cur := map[storage.SeriesRef]struct{}{refA2: {}}

	var missing []storage.SeriesRef
	for ref := range prev {
		if _, ok := cur[ref]; !ok {
			missing = append(missing, ref)
		}
	}

	require.Len(t, missing, 1)
	require.Equal(t, refB1, missing[0])
}

func nopObsRecv(t *testing.T) *receiverhelper.ObsReport {
	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             component.MustNewID("prometheus"),
		Transport:              transport,
		ReceiverCreateSettings: receivertest.NewNopSettings(receivertest.NopType),
	})
	require.NoError(t, err)
	return obsrecv
}

func nopTelemetry(tb testing.TB) *mdata.TelemetryBuilder {
	telemetry, err := mdata.NewTelemetryBuilder(componenttest.NewNopTelemetrySettings())
	require.NoError(tb, err)
	return telemetry
}

func TestMetricBuilderCounters(t *testing.T) {
	tests := []buildTestData{
		{
			name: "single-item",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("counter_test", 100, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("counter_test")
				m0.Metadata().PutStr("prometheus.type", "counter")
				sum := m0.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)
				pt0 := sum.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "single-item-with-exemplars",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint(
							"counter_test",
							100,
							[]exemplar.Exemplar{
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: model.MetricNameLabel, Value: "counter_test"}, {Name: model.JobLabel, Value: "job"}, {Name: model.InstanceLabel, Value: "instance"}, {Name: "foo", Value: "bar"}}...),
								},
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: ""}, {Name: "span_id", Value: ""}}...),
								},
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: "10a47365b8aa04e08291fab9deca84db6170"}, {Name: "span_id", Value: "719cee4a669fd7d109ff"}}...),
								},
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: "174137cab66dc880"}, {Name: "span_id", Value: "dfa4597a9d"}}...),
								},
							},
							"foo", "bar",
						),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("counter_test")
				m0.Metadata().PutStr("prometheus.type", "counter")
				sum := m0.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)
				pt0 := sum.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				e0 := pt0.Exemplars().AppendEmpty()
				e0.SetTimestamp(timestampFromMs(1663113420863))
				e0.SetDoubleValue(1)
				e0.FilteredAttributes().PutStr(model.MetricNameLabel, "counter_test")
				e0.FilteredAttributes().PutStr("foo", "bar")
				e0.FilteredAttributes().PutStr(model.InstanceLabel, "instance")
				e0.FilteredAttributes().PutStr(model.JobLabel, "job")

				e1 := pt0.Exemplars().AppendEmpty()
				e1.SetTimestamp(timestampFromMs(1663113420863))
				e1.SetDoubleValue(1)
				e1.FilteredAttributes().PutStr("foo", "bar")

				e2 := pt0.Exemplars().AppendEmpty()
				e2.SetTimestamp(timestampFromMs(1663113420863))
				e2.SetDoubleValue(1)
				e2.FilteredAttributes().PutStr("foo", "bar")
				e2.FilteredAttributes().PutStr("span_id", "719cee4a669fd7d109ff")
				e2.FilteredAttributes().PutStr("trace_id", "10a47365b8aa04e08291fab9deca84db6170")

				e3 := pt0.Exemplars().AppendEmpty()
				e3.SetTimestamp(timestampFromMs(1663113420863))
				e3.SetDoubleValue(1)
				e3.FilteredAttributes().PutStr("foo", "bar")
				e3.FilteredAttributes().PutStr("span_id", "dfa4597a9d")
				e3.FilteredAttributes().PutStr("trace_id", "174137cab66dc880")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "two-items",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("counter_test", 150, nil, "foo", "bar"),
						createDataPoint("counter_test", 25, nil, "foo", "other"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("counter_test")
				m0.Metadata().PutStr("prometheus.type", "counter")
				sum := m0.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)
				pt0 := sum.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(150.0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				pt1 := sum.DataPoints().AppendEmpty()
				pt1.SetDoubleValue(25.0)
				pt1.SetTimestamp(tsNanos)
				pt1.Attributes().PutStr("foo", "other")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "two-metrics",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("counter_test", 150, nil, "foo", "bar"),
						createDataPoint("counter_test", 25, nil, "foo", "other"),
						createDataPoint("counter_test2", 100, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("counter_test")
				m0.Metadata().PutStr("prometheus.type", "counter")
				sum0 := m0.SetEmptySum()
				sum0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum0.SetIsMonotonic(true)
				pt0 := sum0.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(150.0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				pt1 := sum0.DataPoints().AppendEmpty()
				pt1.SetDoubleValue(25.0)
				pt1.SetTimestamp(tsNanos)
				pt1.Attributes().PutStr("foo", "other")

				m1 := mL0.AppendEmpty()
				m1.SetName("counter_test2")
				m1.Metadata().PutStr("prometheus.type", "counter")
				sum1 := m1.SetEmptySum()
				sum1.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum1.SetIsMonotonic(true)
				pt2 := sum1.DataPoints().AppendEmpty()
				pt2.SetDoubleValue(100.0)
				pt2.SetTimestamp(tsNanos)
				pt2.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "metrics-with-poor-names",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("poor_name_count", 100, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("poor_name_count")
				m0.Metadata().PutStr("prometheus.type", "counter")
				sum := m0.SetEmptySum()
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				sum.SetIsMonotonic(true)
				pt0 := sum.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
	}

	for _, tt := range tests {
		tt.run(t)
	}
}

func TestMetricBuilderGauges(t *testing.T) {
	tests := []buildTestData{
		{
			name: "one-gauge",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("gauge_test", 100, nil, "foo", "bar"),
					},
				},
				{
					pts: []*testDataPoint{
						createDataPoint("gauge_test", 90, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("gauge_test")
				m0.Metadata().PutStr("prometheus.type", "gauge")
				gauge0 := m0.SetEmptyGauge()
				pt0 := gauge0.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetStartTimestamp(0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				md1 := pmetric.NewMetrics()
				mL1 := md1.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m1 := mL1.AppendEmpty()
				m1.SetName("gauge_test")
				m1.Metadata().PutStr("prometheus.type", "gauge")
				gauge1 := m1.SetEmptyGauge()
				pt1 := gauge1.DataPoints().AppendEmpty()
				pt1.SetDoubleValue(90.0)
				pt1.SetStartTimestamp(0)
				pt1.SetTimestamp(tsPlusIntervalNanos)
				pt1.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0, md1}
			},
		},
		{
			name: "one-gauge-with-exemplars",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint(
							"gauge_test",
							100,
							[]exemplar.Exemplar{
								{
									Value:  2,
									Ts:     1663350815890,
									Labels: labels.New([]labels.Label{{Name: model.MetricNameLabel, Value: "counter_test"}, {Name: model.JobLabel, Value: "job"}, {Name: model.InstanceLabel, Value: "instance"}, {Name: "foo", Value: "bar"}}...),
								},
								{
									Value:  2,
									Ts:     1663350815890,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: ""}, {Name: "span_id", Value: ""}}...),
								},
								{
									Value:  2,
									Ts:     1663350815890,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: "10a47365b8aa04e08291fab9deca84db6170"}, {Name: "span_id", Value: "719cee4a669fd7d109ff"}}...),
								},
								{
									Value:  2,
									Ts:     1663350815890,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: "174137cab66dc880"}, {Name: "span_id", Value: "dfa4597a9d"}}...),
								},
							},
							"foo", "bar",
						),
					},
				},
				{
					pts: []*testDataPoint{
						createDataPoint("gauge_test", 90, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("gauge_test")
				m0.Metadata().PutStr("prometheus.type", "gauge")
				gauge0 := m0.SetEmptyGauge()
				pt0 := gauge0.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetStartTimestamp(0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				e0 := pt0.Exemplars().AppendEmpty()
				e0.SetTimestamp(timestampFromMs(1663350815890))
				e0.SetDoubleValue(2)
				e0.FilteredAttributes().PutStr(model.MetricNameLabel, "counter_test")
				e0.FilteredAttributes().PutStr("foo", "bar")
				e0.FilteredAttributes().PutStr(model.InstanceLabel, "instance")
				e0.FilteredAttributes().PutStr(model.JobLabel, "job")

				e1 := pt0.Exemplars().AppendEmpty()
				e1.SetTimestamp(timestampFromMs(1663350815890))
				e1.SetDoubleValue(2)
				e1.FilteredAttributes().PutStr("foo", "bar")

				e2 := pt0.Exemplars().AppendEmpty()
				e2.SetTimestamp(timestampFromMs(1663350815890))
				e2.SetDoubleValue(2)
				e2.FilteredAttributes().PutStr("foo", "bar")
				e2.FilteredAttributes().PutStr("span_id", "719cee4a669fd7d109ff")
				e2.FilteredAttributes().PutStr("trace_id", "10a47365b8aa04e08291fab9deca84db6170")

				e3 := pt0.Exemplars().AppendEmpty()
				e3.SetTimestamp(timestampFromMs(1663350815890))
				e3.SetDoubleValue(2)
				e3.FilteredAttributes().PutStr("foo", "bar")
				e3.FilteredAttributes().PutStr("span_id", "dfa4597a9d")
				e3.FilteredAttributes().PutStr("trace_id", "174137cab66dc880")

				md1 := pmetric.NewMetrics()
				mL1 := md1.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m1 := mL1.AppendEmpty()
				m1.SetName("gauge_test")
				m1.Metadata().PutStr("prometheus.type", "gauge")
				gauge1 := m1.SetEmptyGauge()
				pt1 := gauge1.DataPoints().AppendEmpty()
				pt1.SetDoubleValue(90.0)
				pt1.SetStartTimestamp(0)
				pt1.SetTimestamp(tsPlusIntervalNanos)
				pt1.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0, md1}
			},
		},
		{
			name: "gauge-with-different-tags",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("gauge_test", 100, nil, "foo", "bar"),
						createDataPoint("gauge_test", 200, nil, "bar", "foo"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("gauge_test")
				m0.Metadata().PutStr("prometheus.type", "gauge")
				gauge0 := m0.SetEmptyGauge()
				pt0 := gauge0.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetStartTimestamp(0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				pt1 := gauge0.DataPoints().AppendEmpty()
				pt1.SetDoubleValue(200.0)
				pt1.SetStartTimestamp(0)
				pt1.SetTimestamp(tsNanos)
				pt1.Attributes().PutStr("bar", "foo")

				return []pmetric.Metrics{md0}
			},
		},
		{
			// TODO: A decision need to be made. If we want to have the behavior which can generate different tag key
			//  sets because metrics come and go
			name: "gauge-comes-and-go-with-different-tagset",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("gauge_test", 100, nil, "foo", "bar"),
						createDataPoint("gauge_test", 200, nil, "bar", "foo"),
					},
				},
				{
					pts: []*testDataPoint{
						createDataPoint("gauge_test", 20, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("gauge_test")
				m0.Metadata().PutStr("prometheus.type", "gauge")
				gauge0 := m0.SetEmptyGauge()
				pt0 := gauge0.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetStartTimestamp(0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				pt1 := gauge0.DataPoints().AppendEmpty()
				pt1.SetDoubleValue(200.0)
				pt1.SetStartTimestamp(0)
				pt1.SetTimestamp(tsNanos)
				pt1.Attributes().PutStr("bar", "foo")

				md1 := pmetric.NewMetrics()
				mL1 := md1.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m1 := mL1.AppendEmpty()
				m1.SetName("gauge_test")
				m1.Metadata().PutStr("prometheus.type", "gauge")
				gauge1 := m1.SetEmptyGauge()
				pt2 := gauge1.DataPoints().AppendEmpty()
				pt2.SetDoubleValue(20.0)
				pt2.SetStartTimestamp(0)
				pt2.SetTimestamp(tsPlusIntervalNanos)
				pt2.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0, md1}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.run(t)
		})
	}
}

func TestMetricBuilderUntyped(t *testing.T) {
	tests := []buildTestData{
		{
			name: "one-unknown",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("unknown_test", 100, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("unknown_test")
				m0.Metadata().PutStr("prometheus.type", "unknown")
				gauge0 := m0.SetEmptyGauge()
				pt0 := gauge0.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetStartTimestamp(0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "no-type-hint",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("something_not_exists", 100, nil, "foo", "bar"),
						createDataPoint("theother_not_exists", 200, nil, "foo", "bar"),
						createDataPoint("theother_not_exists", 300, nil, "bar", "foo"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("something_not_exists")
				m0.Metadata().PutStr("prometheus.type", "unknown")
				gauge0 := m0.SetEmptyGauge()
				pt0 := gauge0.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				m1 := mL0.AppendEmpty()
				m1.SetName("theother_not_exists")
				m1.Metadata().PutStr("prometheus.type", "unknown")
				gauge1 := m1.SetEmptyGauge()
				pt1 := gauge1.DataPoints().AppendEmpty()
				pt1.SetDoubleValue(200.0)
				pt1.SetTimestamp(tsNanos)
				pt1.Attributes().PutStr("foo", "bar")

				pt2 := gauge1.DataPoints().AppendEmpty()
				pt2.SetDoubleValue(300.0)
				pt2.SetTimestamp(tsNanos)
				pt2.Attributes().PutStr("bar", "foo")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "untype-metric-poor-names",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("some_count", 100, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("some_count")
				m0.Metadata().PutStr("prometheus.type", "unknown")
				gauge0 := m0.SetEmptyGauge()
				pt0 := gauge0.DataPoints().AppendEmpty()
				pt0.SetDoubleValue(100.0)
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.run(t)
		})
	}
}

func TestMetricBuilderHistogram(t *testing.T) {
	tests := []buildTestData{
		{
			name: "single item",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_bucket", 1, nil, "foo", "bar", "le", "10"),
						createDataPoint("hist_test_bucket", 2, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test_bucket", 10, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test_sum", 99, nil, "foo", "bar"),
						createDataPoint("hist_test_count", 10, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(10)
				pt0.SetSum(99)
				pt0.ExplicitBounds().FromRaw([]float64{10, 20})
				pt0.BucketCounts().FromRaw([]uint64{1, 1, 8})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "single item with exemplars",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint(
							"hist_test_bucket",
							1,
							[]exemplar.Exemplar{
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: model.MetricNameLabel, Value: "counter_test"}, {Name: model.JobLabel, Value: "job"}, {Name: model.InstanceLabel, Value: "instance"}, {Name: "foo", Value: "bar"}}...),
								},
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: ""}, {Name: "span_id", Value: ""}, {Name: "le", Value: "20"}}...),
								},
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: "10a47365b8aa04e08291fab9deca84db6170"}, {Name: "traceid", Value: "e3688e1aa2961786"}, {Name: "span_id", Value: "719cee4a669fd7d109ff"}}...),
								},
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: "174137cab66dc880"}, {Name: "span_id", Value: "dfa4597a9d"}}...),
								},
								{
									Value:  1,
									Ts:     1663113420863,
									Labels: labels.New([]labels.Label{{Name: "foo", Value: "bar"}, {Name: "trace_id", Value: "174137cab66dc88"}, {Name: "span_id", Value: "dfa4597a9"}}...),
								},
							},
							"foo", "bar", "le", "10",
						),
						createDataPoint("hist_test_bucket", 2, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test_bucket", 10, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test_sum", 99, nil, "foo", "bar"),
						createDataPoint("hist_test_count", 10, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(10)
				pt0.SetSum(99)
				pt0.ExplicitBounds().FromRaw([]float64{10, 20})
				pt0.BucketCounts().FromRaw([]uint64{1, 1, 8})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				e0 := pt0.Exemplars().AppendEmpty()
				e0.SetTimestamp(timestampFromMs(1663113420863))
				e0.SetDoubleValue(1)
				e0.FilteredAttributes().PutStr(model.MetricNameLabel, "counter_test")
				e0.FilteredAttributes().PutStr("foo", "bar")
				e0.FilteredAttributes().PutStr(model.InstanceLabel, "instance")
				e0.FilteredAttributes().PutStr(model.JobLabel, "job")

				e1 := pt0.Exemplars().AppendEmpty()
				e1.SetTimestamp(timestampFromMs(1663113420863))
				e1.SetDoubleValue(1)
				e1.FilteredAttributes().PutStr("foo", "bar")
				e1.FilteredAttributes().PutStr("le", "20")

				e2 := pt0.Exemplars().AppendEmpty()
				e2.SetTimestamp(timestampFromMs(1663113420863))
				e2.SetDoubleValue(1)
				e2.FilteredAttributes().PutStr("foo", "bar")
				e2.FilteredAttributes().PutStr("span_id", "719cee4a669fd7d109ff")
				e2.FilteredAttributes().PutStr("trace_id", "10a47365b8aa04e08291fab9deca84db6170")
				e2.FilteredAttributes().PutStr("traceid", "e3688e1aa2961786")

				e3 := pt0.Exemplars().AppendEmpty()
				e3.SetTimestamp(timestampFromMs(1663113420863))
				e3.SetDoubleValue(1)
				e3.FilteredAttributes().PutStr("foo", "bar")
				e3.FilteredAttributes().PutStr("span_id", "dfa4597a9d")
				e3.FilteredAttributes().PutStr("trace_id", "174137cab66dc880")

				e4 := pt0.Exemplars().AppendEmpty()
				e4.SetTimestamp(timestampFromMs(1663113420863))
				e4.SetDoubleValue(1)
				e4.FilteredAttributes().PutStr("foo", "bar")
				e4.FilteredAttributes().PutStr("span_id", "dfa4597a9")
				e4.FilteredAttributes().PutStr("trace_id", "174137cab66dc88")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "multi-groups",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_bucket", 1, nil, "foo", "bar", "le", "10"),
						createDataPoint("hist_test_bucket", 2, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test_bucket", 10, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test_sum", 99, nil, "foo", "bar"),
						createDataPoint("hist_test_count", 10, nil, "foo", "bar"),
						createDataPoint("hist_test_bucket", 1, nil, "key2", "v2", "le", "10"),
						createDataPoint("hist_test_bucket", 2, nil, "key2", "v2", "le", "20"),
						createDataPoint("hist_test_bucket", 3, nil, "key2", "v2", "le", "+inf"),
						createDataPoint("hist_test_sum", 50, nil, "key2", "v2"),
						createDataPoint("hist_test_count", 3, nil, "key2", "v2"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(10)
				pt0.SetSum(99)
				pt0.ExplicitBounds().FromRaw([]float64{10, 20})
				pt0.BucketCounts().FromRaw([]uint64{1, 1, 8})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				pt1 := hist0.DataPoints().AppendEmpty()
				pt1.SetCount(3)
				pt1.SetSum(50)
				pt1.ExplicitBounds().FromRaw([]float64{10, 20})
				pt1.BucketCounts().FromRaw([]uint64{1, 1, 1})
				pt1.SetTimestamp(tsNanos)
				pt1.Attributes().PutStr("key2", "v2")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "multi-groups-and-families",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_bucket", 1, nil, "foo", "bar", "le", "10"),
						createDataPoint("hist_test_bucket", 2, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test_bucket", 10, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test_sum", 99, nil, "foo", "bar"),
						createDataPoint("hist_test_count", 10, nil, "foo", "bar"),
						createDataPoint("hist_test_bucket", 1, nil, "key2", "v2", "le", "10"),
						createDataPoint("hist_test_bucket", 2, nil, "key2", "v2", "le", "20"),
						createDataPoint("hist_test_bucket", 3, nil, "key2", "v2", "le", "+inf"),
						createDataPoint("hist_test_sum", 50, nil, "key2", "v2"),
						createDataPoint("hist_test_count", 3, nil, "key2", "v2"),
						createDataPoint("hist_test2_bucket", 1, nil, "foo", "bar", "le", "10"),
						createDataPoint("hist_test2_bucket", 2, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test2_bucket", 3, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test2_sum", 50, nil, "foo", "bar"),
						createDataPoint("hist_test2_count", 3, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(10)
				pt0.SetSum(99)
				pt0.ExplicitBounds().FromRaw([]float64{10, 20})
				pt0.BucketCounts().FromRaw([]uint64{1, 1, 8})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				pt1 := hist0.DataPoints().AppendEmpty()
				pt1.SetCount(3)
				pt1.SetSum(50)
				pt1.ExplicitBounds().FromRaw([]float64{10, 20})
				pt1.BucketCounts().FromRaw([]uint64{1, 1, 1})
				pt1.SetTimestamp(tsNanos)
				pt1.Attributes().PutStr("key2", "v2")

				m1 := mL0.AppendEmpty()
				m1.SetName("hist_test2")
				m1.Metadata().PutStr("prometheus.type", "histogram")
				hist1 := m1.SetEmptyHistogram()
				hist1.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt2 := hist1.DataPoints().AppendEmpty()
				pt2.SetCount(3)
				pt2.SetSum(50)
				pt2.ExplicitBounds().FromRaw([]float64{10, 20})
				pt2.BucketCounts().FromRaw([]uint64{1, 1, 1})
				pt2.SetTimestamp(tsNanos)
				pt2.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "unordered-buckets",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_bucket", 10, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test_bucket", 1, nil, "foo", "bar", "le", "10"),
						createDataPoint("hist_test_bucket", 2, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test_sum", 99, nil, "foo", "bar"),
						createDataPoint("hist_test_count", 10, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(10)
				pt0.SetSum(99)
				pt0.ExplicitBounds().FromRaw([]float64{10, 20})
				pt0.BucketCounts().FromRaw([]uint64{1, 1, 8})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			// this won't likely happen in real env, as prometheus wont generate histogram with less than 3 buckets
			name: "only-one-bucket",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_bucket", 3, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test_count", 3, nil, "foo", "bar"),
						createDataPoint("hist_test_sum", 100, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(3)
				pt0.SetSum(100)
				pt0.BucketCounts().FromRaw([]uint64{3})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			// this won't likely happen in real env, as prometheus wont generate histogram with less than 3 buckets
			name: "only-one-bucket-noninf",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_bucket", 3, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test_count", 3, nil, "foo", "bar"),
						createDataPoint("hist_test_sum", 100, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(3)
				pt0.SetSum(100)
				pt0.BucketCounts().FromRaw([]uint64{3, 0})
				pt0.ExplicitBounds().FromRaw([]float64{20})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "no-sum",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_bucket", 1, nil, "foo", "bar", "le", "10"),
						createDataPoint("hist_test_bucket", 2, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test_bucket", 3, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test_count", 3, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(3)
				pt0.ExplicitBounds().FromRaw([]float64{10, 20})
				pt0.BucketCounts().FromRaw([]uint64{1, 1, 1})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "corrupted-no-buckets",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_sum", 99, nil, "foo", "bar"),
						createDataPoint("hist_test_count", 10, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				hist0 := m0.SetEmptyHistogram()
				hist0.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := hist0.DataPoints().AppendEmpty()
				pt0.SetCount(10)
				pt0.SetSum(99)
				pt0.BucketCounts().FromRaw([]uint64{10})
				pt0.SetTimestamp(tsNanos)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "corrupted-no-count",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("hist_test_bucket", 1, nil, "foo", "bar", "le", "10"),
						createDataPoint("hist_test_bucket", 2, nil, "foo", "bar", "le", "20"),
						createDataPoint("hist_test_bucket", 3, nil, "foo", "bar", "le", "+inf"),
						createDataPoint("hist_test_sum", 99, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				return []pmetric.Metrics{pmetric.NewMetrics()}
			},
		},
	}

	for _, tt := range tests {
		tt.run(t)
	}
}

func TestMetricBuilderSummary(t *testing.T) {
	tests := []buildTestData{
		{
			name: "no-sum-and-count",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("summary_test", 5, nil, "foo", "bar", "quantile", "1"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				return []pmetric.Metrics{pmetric.NewMetrics()}
			},
		},
		{
			name: "no-count",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("summary_test", 1, nil, "foo", "bar", "quantile", "0.5"),
						createDataPoint("summary_test", 2, nil, "foo", "bar", "quantile", "0.75"),
						createDataPoint("summary_test", 5, nil, "foo", "bar", "quantile", "1"),
						createDataPoint("summary_test_sum", 500, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				return []pmetric.Metrics{pmetric.NewMetrics()}
			},
		},
		{
			name: "no-sum",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("summary_test", 1, nil, "foo", "bar", "quantile", "0.5"),
						createDataPoint("summary_test", 2, nil, "foo", "bar", "quantile", "0.75"),
						createDataPoint("summary_test", 5, nil, "foo", "bar", "quantile", "1"),
						createDataPoint("summary_test_count", 500, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("summary_test")
				m0.Metadata().PutStr("prometheus.type", "summary")
				sum0 := m0.SetEmptySummary()
				pt0 := sum0.DataPoints().AppendEmpty()
				pt0.SetTimestamp(tsNanos)
				pt0.SetCount(500)
				pt0.SetSum(0.0)
				pt0.Attributes().PutStr("foo", "bar")
				qvL := pt0.QuantileValues()
				q50 := qvL.AppendEmpty()
				q50.SetQuantile(.50)
				q50.SetValue(1.0)
				q75 := qvL.AppendEmpty()
				q75.SetQuantile(.75)
				q75.SetValue(2.0)
				q100 := qvL.AppendEmpty()
				q100.SetQuantile(1)
				q100.SetValue(5.0)
				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "empty-quantiles",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("summary_test_sum", 100, nil, "foo", "bar"),
						createDataPoint("summary_test_count", 500, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("summary_test")
				m0.Metadata().PutStr("prometheus.type", "summary")
				sum0 := m0.SetEmptySummary()
				pt0 := sum0.DataPoints().AppendEmpty()
				pt0.SetTimestamp(tsNanos)
				pt0.SetCount(500)
				pt0.SetSum(100.0)
				pt0.Attributes().PutStr("foo", "bar")

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "regular-summary",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createDataPoint("summary_test", 1, nil, "foo", "bar", "quantile", "0.5"),
						createDataPoint("summary_test", 2, nil, "foo", "bar", "quantile", "0.75"),
						createDataPoint("summary_test", 5, nil, "foo", "bar", "quantile", "1"),
						createDataPoint("summary_test_sum", 100, nil, "foo", "bar"),
						createDataPoint("summary_test_count", 500, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("summary_test")
				m0.Metadata().PutStr("prometheus.type", "summary")
				sum0 := m0.SetEmptySummary()
				pt0 := sum0.DataPoints().AppendEmpty()
				pt0.SetTimestamp(tsNanos)
				pt0.SetCount(500)
				pt0.SetSum(100.0)
				pt0.Attributes().PutStr("foo", "bar")
				qvL := pt0.QuantileValues()
				q50 := qvL.AppendEmpty()
				q50.SetQuantile(.50)
				q50.SetValue(1.0)
				q75 := qvL.AppendEmpty()
				q75.SetQuantile(.75)
				q75.SetValue(2.0)
				q100 := qvL.AppendEmpty()
				q100.SetQuantile(1)
				q100.SetValue(5.0)

				return []pmetric.Metrics{md0}
			},
		},
	}

	for _, tt := range tests {
		tt.run(t)
	}
}

func TestMetricBuilderNativeHistogram(t *testing.T) {
	emptyH := &histogram.Histogram{
		Schema:        1,
		Count:         0,
		Sum:           0,
		ZeroThreshold: 0.001,
		ZeroCount:     0,
	}
	h0 := tsdbutil.GenerateTestHistogram(0)

	tests := []buildTestData{
		{
			name: "empty integer histogram",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createHistogramDataPoint("hist_test", emptyH, nil, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				m0.SetEmptyExponentialHistogram()
				m0.ExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := m0.ExponentialHistogram().DataPoints().AppendEmpty()
				pt0.Attributes().PutStr("foo", "bar")
				pt0.SetTimestamp(tsNanos)
				pt0.SetCount(0)
				pt0.SetSum(0)
				pt0.SetZeroThreshold(0.001)
				pt0.SetScale(1)

				return []pmetric.Metrics{md0}
			},
		},
		{
			name: "integer histogram",
			inputs: []*testScrapedPage{
				{
					pts: []*testDataPoint{
						createHistogramDataPoint("hist_test", h0, nil, nil, "foo", "bar"),
					},
				},
			},
			wants: func() []pmetric.Metrics {
				md0 := pmetric.NewMetrics()
				mL0 := md0.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics()
				m0 := mL0.AppendEmpty()
				m0.SetName("hist_test")
				m0.Metadata().PutStr("prometheus.type", "histogram")
				m0.SetEmptyExponentialHistogram()
				m0.ExponentialHistogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				pt0 := m0.ExponentialHistogram().DataPoints().AppendEmpty()
				pt0.Attributes().PutStr("foo", "bar")
				pt0.SetTimestamp(tsNanos)
				pt0.SetCount(12)
				pt0.SetSum(18.4)
				pt0.SetScale(1)
				pt0.SetZeroThreshold(0.001)
				pt0.SetZeroCount(2)
				pt0.Positive().SetOffset(-1)
				pt0.Positive().BucketCounts().Append(1)
				pt0.Positive().BucketCounts().Append(2)
				pt0.Positive().BucketCounts().Append(0)
				pt0.Positive().BucketCounts().Append(1)
				pt0.Positive().BucketCounts().Append(1)
				pt0.Negative().SetOffset(-1)
				pt0.Negative().BucketCounts().Append(1)
				pt0.Negative().BucketCounts().Append(2)
				pt0.Negative().BucketCounts().Append(0)
				pt0.Negative().BucketCounts().Append(1)
				pt0.Negative().BucketCounts().Append(1)

				return []pmetric.Metrics{md0}
			},
		},
	}

	for _, tt := range tests {
		tt.run(t)
	}
}

type buildTestData struct {
	name   string
	inputs []*testScrapedPage
	wants  func() []pmetric.Metrics
}

func (tt buildTestData) run(t *testing.T) {
	wants := tt.wants()
	assert.Len(t, tt.inputs, len(wants))
	st := ts
	for i, page := range tt.inputs {
		sink := new(consumertest.MetricsSink)
		tr := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
		for _, pt := range page.pts {
			// set ts for testing
			pt.t = st
			_, err := tr.Append(0, pt.lb, 0, pt.t, pt.v, pt.h, pt.fh, storage.AOptions{
				Exemplars: pt.exemplars,
			})
			assert.NoError(t, err)
		}
		assert.NoError(t, tr.Commit())
		mds := sink.AllMetrics()
		if wants[i].ResourceMetrics().Len() == 0 {
			// Receiver does not emit empty metrics, so will not have anything in the sink.
			require.Empty(t, mds)
			st += interval
			continue
		}
		require.Len(t, mds, 1)
		assertEquivalentMetrics(t, wants[i], mds[0])
		st += interval
	}
}

type testDataPoint struct {
	lb        labels.Labels
	t         int64
	v         float64
	h         *histogram.Histogram
	fh        *histogram.FloatHistogram
	exemplars []exemplar.Exemplar
}

type testScrapedPage struct {
	pts []*testDataPoint
}

func createDataPoint(mname string, value float64, es []exemplar.Exemplar, tagPairs ...string) *testDataPoint {
	var lbls []string
	lbls = append(lbls, tagPairs...)
	lbls = append(lbls, model.MetricNameLabel, mname, model.JobLabel, "job", model.InstanceLabel, "instance")

	return &testDataPoint{
		lb:        labels.FromStrings(lbls...),
		t:         ts,
		v:         value,
		exemplars: es,
	}
}

func createHistogramDataPoint(mname string, h *histogram.Histogram, fh *histogram.FloatHistogram, es []exemplar.Exemplar, tagPairs ...string) *testDataPoint {
	dataPoint := createDataPoint(mname, 0, es, tagPairs...)
	dataPoint.h = h
	dataPoint.fh = fh
	return dataPoint
}

func assertEquivalentMetrics(t *testing.T, want, got pmetric.Metrics) {
	require.Equal(t, want.ResourceMetrics().Len(), got.ResourceMetrics().Len())
	if want.ResourceMetrics().Len() == 0 {
		return
	}
	for i := 0; i < want.ResourceMetrics().Len(); i++ {
		wantSm := want.ResourceMetrics().At(i).ScopeMetrics()
		gotSm := got.ResourceMetrics().At(i).ScopeMetrics()
		require.Equal(t, wantSm.Len(), gotSm.Len())
		if wantSm.Len() == 0 {
			return
		}

		for j := 0; j < wantSm.Len(); j++ {
			wantMs := wantSm.At(j).Metrics()
			gotMs := gotSm.At(j).Metrics()
			require.Equal(t, wantMs.Len(), gotMs.Len())

			wmap := map[string]pmetric.Metric{}
			gmap := map[string]pmetric.Metric{}

			for k := 0; k < wantMs.Len(); k++ {
				wi := wantMs.At(k)
				wmap[wi.Name()] = wi
				gi := gotMs.At(k)
				gmap[gi.Name()] = gi
			}
			assert.Equal(t, wmap, gmap)
		}
	}
}

func newObs(t *testing.T) *receiverhelper.ObsReport {
	obs, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		Transport:              "http",
		ReceiverCreateSettings: receivertest.NewNopSettings(receivertest.NopType),
	})
	require.NoError(t, err)
	return obs
}

func TestDetectAndStoreNativeHistogramStaleness_NonHistogramReturnsFalse(t *testing.T) {
	tr := newTxn(t, true)
	// metadata says "gauge" → should not be considered native histogram staleness
	tr.mc = newFakeMetadataStore(map[string]scrape.MetricMetadata{
		"foo": {MetricFamily: "foo", Type: model.MetricTypeGauge},
	})

	rk := resourceKey{job: "job-a", instance: "localhost:1234"}
	ok := tr.detectAndStoreNativeHistogramStaleness(time.Now().UnixMilli(), rk, emptyScopeID, "foo", labels.FromMap(map[string]string{
		string(model.MetricNameLabel): "foo",
	}), false)
	require.False(t, ok, "expected false when metadata type != histogram")
}

func TestGetOrCreateMetricFamily_DistinctFamiliesForNativeVsClassic(t *testing.T) {
	tr := newTxn(t, true)
	// Provide metadata so normalization doesn't kick in; name is the same family
	tr.mc = newFakeMetadataStore(map[string]scrape.MetricMetadata{
		"same_family": {MetricFamily: "same_family", Type: model.MetricTypeHistogram},
	})

	rk := resourceKey{job: "job-a", instance: "localhost:1234"}

	// First: classic path (addingNativeHistogram=false)
	tr.addingNativeHistogram = false
	mfClassic := tr.getOrCreateMetricFamily(rk, emptyScopeID, "same_family")

	// Second: native path (addingNativeHistogram=true)
	tr.addingNativeHistogram = true
	mfNative := tr.getOrCreateMetricFamily(rk, emptyScopeID, "same_family")

	require.NotNil(t, mfClassic)
	require.NotNil(t, mfNative)
	// Even with the same name, keys include native flag → distinct entries
	require.NotEqual(t, mfClassic, mfNative, "expected distinct metric family instances for native vs classic")
}

func TestGetSeriesRef_IgnoresNotUsefulLabels(t *testing.T) {
	// Build two label sets that differ only in scope labels, which are excluded from series identity.
	lsA := labels.FromStrings(
		string(model.MetricNameLabel), "metric_x",
		"env", "prod",
		"__name__", "metric_x", // already the metric name label
		"otel_scope_name", "scope_a",
	)
	lsB := labels.FromStrings(
		string(model.MetricNameLabel), "metric_x",
		"env", "prod",
		"otel_scope_name", "scope_b", // differs only in an excluded label
	)

	var buf []byte
	hashA, buf := getSeriesRefWithoutScopeLabels(buf, lsA, pmetric.MetricTypeSum)
	hashB, _ := getSeriesRefWithoutScopeLabels(buf, lsB, pmetric.MetricTypeSum)

	require.Equal(t, hashA, hashB, "series ref should be equal when differing only by excluded labels")
}

func TestGetScopeID_EmptyScopeAttributesUseZeroHash(t *testing.T) {
	scope, attrs, _ := getScopeID(labels.FromStrings(
		string(model.MetricNameLabel), "metric_x",
		prometheus.ScopeNameLabelKey, "scope.with.info",
		prometheus.ScopeVersionLabelKey, "v1.0.0",
	))

	require.Equal(t, "scope.with.info", scope.name)
	require.Equal(t, "v1.0.0", scope.version)
	require.Zero(t, scope.attrsHash)
	if attrs != (pcommon.Map{}) {
		require.Zero(t, attrs.Len())
	}
}

func TestAddTargetInfo_DoesNotCopyJobInstanceOrMetricName(t *testing.T) {
	tr := newTxn(t, false)
	rk := resourceKey{job: "job-a", instance: "localhost:1234"}
	// Prime nodeResources
	tr.nodeResources[rk] = CreateResource(rk.job, rk.instance, "", "", labels.FromStrings(model.SchemeLabel, "http"))

	ls := labels.FromStrings(
		string(model.MetricNameLabel), "target_info",
		string(model.JobLabel), rk.job,
		string(model.InstanceLabel), rk.instance,
		"extra", "v",
		"another", "x",
	)
	tr.AddTargetInfo(rk, ls)

	res := tr.nodeResources[rk]
	attrs := res.Attributes()
	_, hasJob := attrs.Get(string(model.JobLabel))
	_, hasInstance := attrs.Get(string(model.InstanceLabel))
	_, hasName := attrs.Get(string(model.MetricNameLabel))
	_, hasExtra := attrs.Get("extra")
	_, hasAnother := attrs.Get("another")

	require.False(t, hasJob, "job label must not be copied to resource attributes")
	require.False(t, hasInstance, "instance label must not be copied to resource attributes")
	require.False(t, hasName, "metric name label must not be copied to resource attributes")
	require.True(t, hasExtra, "custom label should be copied")
	require.True(t, hasAnother, "custom label should be copied")
}

func newTxn(t *testing.T, useMetadata bool) *transaction {
	ctx := t.Context()
	lbls := labels.FromMap(map[string]string{
		string(model.InstanceLabel): "localhost:1234",
		string(model.JobLabel):      "job-a",
	})
	target := scrape.NewTarget(
		lbls,
		&config.ScrapeConfig{},
		map[model.LabelName]model.LabelValue{
			model.AddressLabel: "localhost:1234",
			model.SchemeLabel:  "http",
		},
		nil,
	)
	ctx = scrape.ContextWithTarget(ctx, target)
	if useMetadata {
		ctx = scrape.ContextWithMetricMetadataStore(ctx, newFakeMetadataStore(map[string]scrape.MetricMetadata{}))
	}
	sink := &consumertest.MetricsSink{}
	settings := receivertest.NewNopSettings(receivertest.NopType)
	// quiet logger
	settings.Logger = zap.NewNop()
	return newTransaction(ctx, sink, labels.EmptyLabels(), settings, newObs(t), nopTelemetry(t), false, useMetadata)
}

// ---- Append tests ----
//
// These tests validate the V2 append surface used by Prometheus:
// transaction.Append(...).
//
// Some tests in this file still call transaction methods directly because they
// validate method-specific behavior that is not exposed as independent calls in
// the V2 interface (for example, direct AppendExemplar/STZero contract checks).

func TestTransactionAppend(t *testing.T) {
	type testCase struct {
		name               string
		stMs               int64
		atMs               int64
		val                float64
		h                  *histogram.Histogram
		fh                 *histogram.FloatHistogram
		opts               storage.AOptions
		labels             labels.Labels
		expectedMetricType pmetric.MetricType
		expectedExemplars  int
		expectedScope      string
		expectedVersion    string
	}

	tests := []testCase{
		{
			name:               "counter with exemplars",
			stMs:               1,
			atMs:               ts,
			val:                42.0,
			expectedMetricType: pmetric.MetricTypeSum,
			labels: labels.FromStrings(
				model.InstanceLabel, "localhost:8080",
				model.JobLabel, "test",
				model.MetricNameLabel, "counter_test",
			),
			opts: storage.AOptions{
				Exemplars: []exemplar.Exemplar{
					{
						Labels: labels.FromStrings("key", "value"),
						Value:  1.0,
						Ts:     ts,
					},
				},
			},
			expectedExemplars: 1,
		},
		{
			name: "float histogram",
			stMs: 1,
			atMs: ts,
			fh:   tsdbutil.GenerateTestFloatHistogram(1),
			opts: storage.AOptions{},
			labels: labels.FromStrings(
				model.InstanceLabel, "localhost:8080",
				model.JobLabel, "test",
				model.MetricNameLabel, "hist_test",
			),
			expectedMetricType: pmetric.MetricTypeExponentialHistogram,
			expectedExemplars:  0,
		},
		{
			name:               "histogram",
			stMs:               1,
			atMs:               ts,
			h:                  tsdbutil.GenerateTestHistogram(1),
			opts:               storage.AOptions{},
			expectedMetricType: pmetric.MetricTypeExponentialHistogram,
			labels: labels.FromStrings(
				model.InstanceLabel, "localhost:8080",
				model.JobLabel, "test",
				model.MetricNameLabel, "hist_test",
			),
			expectedExemplars: 0,
		},
		{
			name:               "counter with scope name and version",
			stMs:               1,
			atMs:               ts,
			val:                10.0,
			opts:               storage.AOptions{},
			expectedMetricType: pmetric.MetricTypeSum,
			labels: labels.FromStrings(
				model.InstanceLabel, "localhost:8080",
				model.JobLabel, "test",
				model.MetricNameLabel, "counter_test",
				prometheus.ScopeNameLabelKey, "my.scope",
				prometheus.ScopeVersionLabelKey, "v1.2.3",
			),
			expectedScope:   "my.scope",
			expectedVersion: "v1.2.3",
		},
		{
			name: "histogram with scope name and version",
			stMs: 1,
			atMs: ts,
			h:    tsdbutil.GenerateTestHistogram(1),
			opts: storage.AOptions{},
			labels: labels.FromStrings(
				model.InstanceLabel, "localhost:8080",
				model.JobLabel, "test",
				model.MetricNameLabel, "hist_test",
				prometheus.ScopeNameLabelKey, "my.scope",
				prometheus.ScopeVersionLabelKey, "v1.2.3",
			),
			expectedScope:      "my.scope",
			expectedVersion:    "v1.2.3",
			expectedMetricType: pmetric.MetricTypeExponentialHistogram,
			expectedExemplars:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.MetricsSink)
			txn := newTransaction(scrapeCtx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
			ref, err := txn.Append(0, tt.labels, tt.stMs, tt.atMs, tt.val, tt.h, tt.fh, tt.opts)
			require.NoError(t, err)
			assert.NotZero(t, ref)

			require.NoError(t, txn.Commit())
			mds := sink.AllMetrics()
			require.Len(t, mds, 1)
			md := mds[0]
			sm := md.ResourceMetrics().At(0).ScopeMetrics().At(0)
			require.Equal(t, tt.expectedMetricType, sm.Metrics().At(0).Type())
			if tt.expectedScope != "" {
				require.Equal(t, tt.expectedScope, sm.Scope().Name())
			}
			if tt.expectedVersion != "" {
				require.Equal(t, tt.expectedVersion, sm.Scope().Version())
			}
			switch tt.expectedMetricType {
			case pmetric.MetricTypeSum:
				dp := sm.Metrics().At(0).Sum().DataPoints().At(0)
				require.Equal(t, tt.val, dp.DoubleValue())
				if tt.expectedExemplars > 0 {
					require.Equal(t, tt.expectedExemplars, dp.Exemplars().Len())
				}
				require.Equal(t, pcommon.NewTimestampFromTime(time.UnixMilli(tt.stMs)), dp.StartTimestamp())
			case pmetric.MetricTypeExponentialHistogram:
				dp := sm.Metrics().At(0).ExponentialHistogram().DataPoints().At(0)
				expectedSum := func() float64 {
					if tt.h != nil {
						return tt.h.Sum
					}
					return tt.fh.Sum
				}()
				require.Equal(t, expectedSum, dp.Sum())
				if tt.expectedExemplars > 0 {
					require.Equal(t, tt.expectedExemplars, dp.Exemplars().Len())
				}
				require.Equal(t, pcommon.NewTimestampFromTime(time.UnixMilli(tt.stMs)), dp.StartTimestamp())
			default:
				t.Fatalf("unsupported expected metric type: %s", tt.expectedMetricType)
			}
		})
	}
}

func TestTransactionAppendFailedScrapeWithReason(t *testing.T) {
	sink := new(consumertest.MetricsSink)
	receiverSettings := receivertest.NewNopSettings(receivertest.NopType)
	core, observedLogs := observer.New(zap.WarnLevel)
	receiverSettings.Logger = zap.New(core)

	scrapeErr := errors.New("connection refused")
	targetWithErr := scrape.NewTarget(
		labels.FromMap(map[string]string{
			model.InstanceLabel: "localhost:8080",
			model.JobLabel:      "test",
		}),
		&config.ScrapeConfig{},
		map[model.LabelName]model.LabelValue{
			model.AddressLabel: "address:8080",
			model.SchemeLabel:  "http",
		},
		nil,
	)
	targetWithErr.Report(time.Now(), 0, scrapeErr)

	scrapeCtxWithTarget := scrape.ContextWithMetricMetadataStore(
		scrape.ContextWithTarget(t.Context(), targetWithErr),
		testMetadataStore(testMetadata),
	)

	tr := newTransaction(
		scrapeCtxWithTarget,
		sink,
		labels.EmptyLabels(),
		receiverSettings,
		nopObsRecv(t),
		nopTelemetry(t),
		false,
		true,
	)

	badLabels := labels.FromMap(map[string]string{
		model.InstanceLabel:   "localhost:8080",
		model.JobLabel:        "test",
		model.MetricNameLabel: scrapeUpMetricName,
	})

	_, err := tr.Append(0, badLabels, 0, time.Now().Unix()*1000, 0.0, nil, nil, storage.AOptions{})
	require.NoError(t, err)

	assert.Equal(t, 1, observedLogs.Len())
	logs := observedLogs.All()
	assert.Equal(t, "Failed to scrape Prometheus endpoint", logs[0].Message)

	errField, ok := logs[0].ContextMap()["error"]
	assert.True(t, ok)
	assert.Equal(t, "connection refused", errField)
}

func TestTransactionInitWithUseTargetURLFeatureGate(t *testing.T) {
	relabeledTarget := scrape.NewTarget(
		labels.FromMap(map[string]string{
			model.JobLabel:      "my-job",
			model.InstanceLabel: "logical-instance-1",
			model.AddressLabel:  "example.com:8443",
			model.SchemeLabel:   "https",
		}),
		&config.ScrapeConfig{},
		map[model.LabelName]model.LabelValue{
			model.AddressLabel: "10.0.0.1:8080",
			model.SchemeLabel:  "http",
		},
		nil,
	)

	tests := []struct {
		name           string
		enabled        bool
		wantAttributes map[string]any
	}{
		{
			name:    "feature gate enabled (default)",
			enabled: true,
			wantAttributes: map[string]any{
				"service.name":        "my-job",
				"service.instance.id": "logical-instance-1",
				"server.address":      "example.com",
				"server.port":         "8443",
				"url.scheme":          "https",
			},
		},
		{
			name:    "feature gate disabled",
			enabled: false,
			wantAttributes: map[string]any{
				"service.name":        "my-job",
				"service.instance.id": "logical-instance-1",
				"server.address":      "logical-instance-1",
				"server.port":         "",
				"url.scheme":          "http",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prev := mdata.ReceiverPrometheusUseTargetURLForServerAddressFeatureGate.IsEnabled()
			require.NoError(t, featuregate.GlobalRegistry().Set(mdata.ReceiverPrometheusUseTargetURLForServerAddressFeatureGate.ID(), tt.enabled))
			t.Cleanup(func() {
				require.NoError(t, featuregate.GlobalRegistry().Set(mdata.ReceiverPrometheusUseTargetURLForServerAddressFeatureGate.ID(), prev))
			})

			ctx := scrape.ContextWithMetricMetadataStore(
				scrape.ContextWithTarget(t.Context(), relabeledTarget),
				testMetadataStore(testMetadata),
			)

			sink := new(consumertest.MetricsSink)
			tr := newTransaction(ctx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
			_, err := tr.Append(0, labels.FromMap(map[string]string{
				model.JobLabel:        "my-job",
				model.InstanceLabel:   "logical-instance-1",
				model.MetricNameLabel: "counter_test",
			}), 0, time.Now().UnixMilli(), 1.0, nil, nil, storage.AOptions{})
			require.NoError(t, err)
			require.NoError(t, tr.Commit())

			mds := sink.AllMetrics()
			require.Len(t, mds, 1)
			gotAttrs := mds[0].ResourceMetrics().At(0).Resource().Attributes()
			require.Equal(t, tt.wantAttributes, gotAttrs.AsRaw())
		})
	}
}

func TestTransactionInitWithEmitServerPortAsIntFeatureGate(t *testing.T) {
	tests := []struct {
		name           string
		useTargetURL   bool
		instanceLabel  string
		wantAttributes map[string]any
		wantPortExists bool
		wantPort       int64
	}{
		{
			name:          "with UseTargetUrlForServerAddress enabled",
			useTargetURL:  true,
			instanceLabel: "logical-instance-1",
			wantAttributes: map[string]any{
				"service.name":        "my-job",
				"service.instance.id": "logical-instance-1",
				"server.address":      "example.com",
				"server.port":         int64(8443),
				"url.scheme":          "https",
			},
			wantPortExists: true,
			wantPort:       8443,
		},
		{
			name:          "with UseTargetUrlForServerAddress disabled and numeric instance port",
			useTargetURL:  false,
			instanceLabel: "instance-host:9090",
			wantAttributes: map[string]any{
				"service.name":        "my-job",
				"service.instance.id": "instance-host:9090",
				"server.address":      "instance-host",
				"server.port":         int64(9090),
				"url.scheme":          "http",
			},
			wantPortExists: true,
			wantPort:       9090,
		},
		{
			name:          "with UseTargetUrlForServerAddress disabled and portless instance",
			useTargetURL:  false,
			instanceLabel: "logical-instance-1",
			wantAttributes: map[string]any{
				"service.name":        "my-job",
				"service.instance.id": "logical-instance-1",
				"server.address":      "logical-instance-1",
				"url.scheme":          "http",
			},
			wantPortExists: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(testutil.SetFeatureGateForTest(t, mdata.ReceiverPrometheusEmitServerPortAsIntFeatureGate, true))
			t.Cleanup(testutil.SetFeatureGateForTest(t, mdata.ReceiverPrometheusUseTargetURLForServerAddressFeatureGate, tt.useTargetURL))

			relabeledTarget := scrape.NewTarget(
				labels.FromMap(map[string]string{
					model.JobLabel:      "my-job",
					model.InstanceLabel: tt.instanceLabel,
					model.AddressLabel:  "example.com:8443",
					model.SchemeLabel:   "https",
				}),
				&config.ScrapeConfig{},
				map[model.LabelName]model.LabelValue{
					model.AddressLabel: "10.0.0.1:8080",
					model.SchemeLabel:  "http",
				},
				nil,
			)

			ctx := scrape.ContextWithMetricMetadataStore(
				scrape.ContextWithTarget(t.Context(), relabeledTarget),
				testMetadataStore(testMetadata),
			)

			sink := new(consumertest.MetricsSink)
			tr := newTransaction(ctx, sink, labels.EmptyLabels(), receivertest.NewNopSettings(receivertest.NopType), nopObsRecv(t), nopTelemetry(t), false, true)
			_, err := tr.Append(0, labels.FromMap(map[string]string{
				model.JobLabel:        "my-job",
				model.InstanceLabel:   tt.instanceLabel,
				model.MetricNameLabel: "counter_test",
			}), 0, time.Now().UnixMilli(), 1.0, nil, nil, storage.AOptions{})
			require.NoError(t, err)
			require.NoError(t, tr.Commit())

			mds := sink.AllMetrics()
			require.Len(t, mds, 1)
			gotAttrs := mds[0].ResourceMetrics().At(0).Resource().Attributes()
			require.Equal(t, tt.wantAttributes, gotAttrs.AsRaw())

			portVal, ok := gotAttrs.Get("server.port")
			require.Equal(t, tt.wantPortExists, ok)
			if tt.wantPortExists {
				require.Equal(t, pcommon.ValueTypeInt, portVal.Type())
				require.Equal(t, tt.wantPort, portVal.Int())
			}
		})
	}
}
