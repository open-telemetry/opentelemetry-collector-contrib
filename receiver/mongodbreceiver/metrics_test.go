// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

const (
	oplogOldestSecond = 1756425600
	oplogNewestSecond = 1756512000
	oplogWindow       = float64(oplogNewestSecond - oplogOldestSecond)
)

// findMetric returns the emitted metric with the given name, failing the test if absent.
func findMetric(t *testing.T, md pmetric.Metrics, name string) pmetric.Metric {
	t.Helper()
	require.Equal(t, 1, md.ResourceMetrics().Len())
	sms := md.ResourceMetrics().At(0).ScopeMetrics()
	require.Equal(t, 1, sms.Len())
	ms := sms.At(0).Metrics()
	for i := 0; i < ms.Len(); i++ {
		if ms.At(i).Name() == name {
			return ms.At(i)
		}
	}
	t.Fatalf("metric %q not found among emitted metrics", name)
	return pmetric.Metric{}
}

// sumIntByAttr maps an attribute value to its int data-point value for a Sum metric.
func sumIntByAttr(t *testing.T, m pmetric.Metric, attrKey string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	dps := m.Sum().DataPoints()
	for i := 0; i < dps.Len(); i++ {
		dp := dps.At(i)
		v, ok := dp.Attributes().Get(attrKey)
		require.True(t, ok, "data point missing attribute %q", attrKey)
		out[v.Str()] = dp.IntValue()
	}
	return out
}

// newAssertQueueScraper builds a scraper with the assert, global-lock queue and write-concern
// metrics enabled.
func newAssertQueueScraper(t *testing.T) *mongodbScraper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MongodbAssertCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbGlobalLockQueueCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbWriteConcernWaitTime.Enabled = true
	return newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
}

func TestRecordAsserts(t *testing.T) {
	s := newAssertQueueScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordAsserts(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.assert.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	// The fixture has no tripwire field, so no tripwire point is emitted and no error is raised.
	// asserts.rollovers is 9 in the fixture and must not appear: it is not a kind of assertion.
	require.Equal(t, map[string]int64{
		"msg":     1,
		"regular": 2,
		"user":    3,
		"warning": 4,
	}, sumIntByAttr(t, m, "mongodb.assert.type"))
}

// TestRecordAssertsWithTripwire covers a newer server that does report asserts.tripwire.
func TestRecordAssertsWithTripwire(t *testing.T) {
	s := newAssertQueueScraper(t)
	doc := bson.M{"asserts": bson.M{
		"msg": int64(1), "regular": int64(2), "user": int64(3), "warning": int64(4),
		"tripwire": int64(5), "rollovers": int64(9),
	}}
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordAsserts(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.assert.count")
	require.Equal(t, map[string]int64{
		"msg":      1,
		"regular":  2,
		"user":     3,
		"warning":  4,
		"tripwire": 5,
	}, sumIntByAttr(t, m, "mongodb.assert.type"))
}

// TestRecordAssertsMissingSubdocument covers a server that reports no asserts at all: the four
// long-standing counters are reported as failures, while the version-dependent tripwire is not.
func TestRecordAssertsMissingSubdocument(t *testing.T) {
	s := newAssertQueueScraper(t)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordAsserts(now, bson.M{}, errs)

	var partial scrapererror.PartialScrapeError
	require.ErrorAs(t, errs.Combine(), &partial)
	require.Equal(t, 4, partial.Failed)
	require.Equal(t, 0, s.mb.Emit().MetricCount())
}

func TestRecordGlobalLockQueue(t *testing.T) {
	s := newAssertQueueScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordGlobalLockQueue(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.global_lock.queue.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.False(t, m.Sum().IsMonotonic(), "queue depth rises and falls, so it is not monotonic")
	byType := sumIntByAttr(t, m, "mongodb.global_lock.queue.type")
	// The fixture reports readers 5, writers 7, total 12. Only the two parts are emitted.
	require.Equal(t, map[string]int64{"read": 5, "write": 7}, byType)
	require.Equal(t, int64(12), byType["read"]+byType["write"], "read + write must equal the server's total")
}

func TestRecordWriteConcernWaitTime(t *testing.T) {
	s := newAssertQueueScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWriteConcernWaitTime(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.write_concern.wait.time")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	// The fixture reports 2500 ms; the metric is emitted in seconds.
	require.InDelta(t, 2.5, m.Sum().DataPoints().At(0).DoubleValue(), 1e-9)
}

// newWTScraper builds a scraper with all five WiredTiger metrics enabled.
func newWTScraper(t *testing.T) *mongodbScraper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MongodbWtLogWrite.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbWtLogOperationCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbWtLogSyncTime.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbWtFsyncCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbWtConcurrentTransactionTicketInUse.Enabled = true
	return newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
}

// newLatencyScraper builds a scraper with the operation latency count metric enabled.
func newLatencyScraper(t *testing.T) *mongodbScraper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MongodbOperationLatencyCount.Enabled = true
	return newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
}

func TestRecordLatencyCount(t *testing.T) {
	s := newLatencyScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordLatencyCount(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.operation.latency.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	// The values come from opLatencies.*.ops, not .latency: the fixture reports
	// opLatencies.commands.latency 8631 against opLatencies.commands.ops 23.
	require.Equal(t, map[string]int64{
		"read":    0,
		"write":   0,
		"command": 23,
	}, sumIntByAttr(t, m, "operation"))
}

// TestRecordLatencyCountPerOperation gives each operation class a distinct value, which the
// shared fixture cannot do because its read and write counters are both zero.
func TestRecordLatencyCountPerOperation(t *testing.T) {
	s := newLatencyScraper(t)
	doc := bson.M{
		"opLatencies": bson.M{
			"reads":        bson.M{"latency": int64(1100), "ops": int64(11)},
			"writes":       bson.M{"latency": int64(2200), "ops": int64(22)},
			"commands":     bson.M{"latency": int64(3300), "ops": int64(33)},
			"transactions": bson.M{"latency": int64(4400), "ops": int64(44)},
		},
	}
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordLatencyCount(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.operation.latency.count")
	// opLatencies.transactions is reported by the server but stays out of the metric, so that
	// this pairs point-for-point with mongodb.operation.latency.time.
	require.Equal(t, 3, m.Sum().DataPoints().Len())
	require.Equal(t, map[string]int64{
		"read":    11,
		"write":   22,
		"command": 33,
	}, sumIntByAttr(t, m, "operation"))
}

func TestRecordLatencyCountMissingSubdocument(t *testing.T) {
	s := newLatencyScraper(t)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordLatencyCount(now, bson.M{}, errs)

	var partial scrapererror.PartialScrapeError
	require.ErrorAs(t, errs.Combine(), &partial)
	// One failure per operation class.
	require.Equal(t, 3, partial.Failed)
	require.Equal(t, 0, s.mb.Emit().MetricCount())
}

// newQueryExecutorScraper builds a scraper with all four query executor metrics enabled.
func newQueryExecutorScraper(t *testing.T) *mongodbScraper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MongodbQueryExecutorIndexKeyScannedCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbQueryExecutorDocumentScannedCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbQueryExecutorCollectionScanCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbQueryExecutorCollectionScanNonTailableCount.Enabled = true
	return newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
}

func TestRecordQueryExecutorIndexKeysScanned(t *testing.T) {
	s := newQueryExecutorScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordQueryExecutorIndexKeysScanned(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.query_executor.index_key.scanned.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	// queryExecutor.scanned counts index keys.
	require.Equal(t, int64(123456), m.Sum().DataPoints().At(0).IntValue())
}

func TestRecordQueryExecutorDocumentsScanned(t *testing.T) {
	s := newQueryExecutorScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordQueryExecutorDocumentsScanned(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.query_executor.document.scanned.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	// queryExecutor.scannedObjects counts documents.
	require.Equal(t, int64(234567), m.Sum().DataPoints().At(0).IntValue())
}

func TestRecordQueryExecutorCollectionScans(t *testing.T) {
	s := newQueryExecutorScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordQueryExecutorCollectionScans(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.query_executor.collection_scan.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	// collectionScans.total as the server reports it. The fixture also carries
	// collectionScans.nonTailable 900, which this metric does not read.
	require.Equal(t, int64(1200), m.Sum().DataPoints().At(0).IntValue())
}

// TestRecordQueryExecutorMissingSubdocument covers a server that does not report queryExecutor at
// all: the scrape records partial errors rather than failing, and emits no data points.
func TestRecordQueryExecutorNonTailableCollectionScans(t *testing.T) {
	s := newQueryExecutorScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordQueryExecutorNonTailableCollectionScans(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.query_executor.collection_scan.non_tailable.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	// collectionScans.nonTailable as the server reports it. The fixture also carries
	// collectionScans.total 1200, which belongs to the sibling metric.
	require.Equal(t, int64(900), m.Sum().DataPoints().At(0).IntValue())
}

func TestRecordQueryExecutorMissingSubdocument(t *testing.T) {
	s := newQueryExecutorScraper(t)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordQueryExecutorIndexKeysScanned(now, bson.M{}, errs)
	s.recordQueryExecutorDocumentsScanned(now, bson.M{}, errs)
	s.recordQueryExecutorCollectionScans(now, bson.M{}, errs)
	s.recordQueryExecutorNonTailableCollectionScans(now, bson.M{}, errs)

	var partial scrapererror.PartialScrapeError
	require.ErrorAs(t, errs.Combine(), &partial)
	// One failure per metric: index keys, documents, collection scans and non-tailable scans.
	require.Equal(t, 4, partial.Failed)
	require.Equal(t, 0, s.mb.Emit().MetricCount())
}

func TestRecordWTLogWrite(t *testing.T) {
	s := newWTScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTLogWrite(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.wt.log.write")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	require.Equal(t, int64(1048576000), m.Sum().DataPoints().At(0).IntValue())
}

func TestRecordWTLogOperations(t *testing.T) {
	s := newWTScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTLogOperations(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.wt.log.operation.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	byType := sumIntByAttr(t, m, "mongodb.wt.log.operation.type")
	require.Equal(t, map[string]int64{
		"write": 12345,
		"sync":  2345,
		"flush": 8100,
	}, byType)
}

func TestRecordWTLogSyncTime(t *testing.T) {
	s := newWTScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTLogSyncTime(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.wt.log.sync.time")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	// Source field is 5_000_000 microseconds; emitted as 5.0 seconds.
	require.InDelta(t, 5.0, m.Sum().DataPoints().At(0).DoubleValue(), 1e-9)
}

func TestRecordWTFsyncCount(t *testing.T) {
	s := newWTScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTFsyncCount(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.wt.fsync.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	require.Equal(t, int64(42), m.Sum().DataPoints().At(0).IntValue())
}

// TestRecordWTConcurrentTransactionsOutLegacy exercises the pre-8.0 path that reads
// serverStatus.wiredTiger.concurrentTransactions.{read,write}.out (present in admin.json).
func TestRecordWTConcurrentTransactionsOutLegacy(t *testing.T) {
	s := newWTScraper(t)
	doc, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTConcurrentTransactionsOut(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.wt.concurrent_transaction.ticket.in_use")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	byDir := sumIntByAttr(t, m, "mongodb.wt.concurrent_transaction.ticket.type")
	require.Equal(t, map[string]int64{"read": 3, "write": 1}, byDir)
}

// TestRecordWTConcurrentTransactionsOut80 exercises the MongoDB 8.0+ path where the field
// was renamed to serverStatus.queues.execution.{read,write}.out. The receiver must read the
// queues.execution path preferentially, even when the legacy WiredTiger path is also present.
func TestRecordWTConcurrentTransactionsOut80(t *testing.T) {
	// Document with the 8.0 queues.execution path AND a conflicting legacy path, to assert
	// the 8.0 path wins.
	doc := bson.M{
		"queues": bson.M{
			"execution": bson.M{
				"read":  bson.M{"out": int64(7)},
				"write": bson.M{"out": int64(4)},
			},
		},
		"storageEngine": bson.M{"name": "wiredTiger"},
		"wiredTiger": bson.M{
			"concurrentTransactions": bson.M{
				"read":  bson.M{"out": int64(999)},
				"write": bson.M{"out": int64(999)},
			},
		},
	}
	s := newWTScraper(t)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTConcurrentTransactionsOut(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.wt.concurrent_transaction.ticket.in_use")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	byDir := sumIntByAttr(t, m, "mongodb.wt.concurrent_transaction.ticket.type")
	require.Equal(t, map[string]int64{"read": 7, "write": 4}, byDir)
}

// TestRecordWTConcurrentTransactionsAttributeDisabled verifies the metric is a non-monotonic
// Sum, not a Gauge: when the read/write attribute is disabled the two data points collapse by
// addition (7 + 4 = 11), not by averaging (which a Gauge would do, yielding 5).
func TestRecordWTConcurrentTransactionsAttributeDisabled(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MongodbWtConcurrentTransactionTicketInUse.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MongodbWtConcurrentTransactionTicketInUse.EnabledAttributes = []metadata.MongodbWtConcurrentTransactionTicketInUseMetricAttributeKey{}
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)

	doc := bson.M{
		"storageEngine": bson.M{"name": "wiredTiger"},
		"wiredTiger": bson.M{
			"concurrentTransactions": bson.M{
				"read":  bson.M{"out": int64(7)},
				"write": bson.M{"out": int64(4)},
			},
		},
	}
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTConcurrentTransactionsOut(now, doc, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.wt.concurrent_transaction.ticket.in_use")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.Equal(t, 1, m.Sum().DataPoints().Len())
	require.Equal(t, int64(11), m.Sum().DataPoints().At(0).IntValue())
}

// TestRecordWTConcurrentTransactionsNonWiredTiger80 asserts that on MongoDB 8.0+ the
// queues.execution path is still gated by the storage engine: a non-WiredTiger engine
// (e.g. inMemory) that exposes queues.execution must not emit the metric.
func TestRecordWTConcurrentTransactionsNonWiredTiger80(t *testing.T) {
	doc := bson.M{
		"queues": bson.M{
			"execution": bson.M{
				"read":  bson.M{"out": int64(7)},
				"write": bson.M{"out": int64(4)},
			},
		},
		"storageEngine": bson.M{"name": "inMemory"},
	}
	s := newWTScraper(t)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTConcurrentTransactionsOut(now, doc, errs)
	require.NoError(t, errs.Combine())

	md := s.mb.Emit()
	require.Equal(t, 0, md.ResourceMetrics().Len())
}

// TestRecordWTMetricsNonWiredTiger asserts the log/fsync metrics emit nothing when the
// storage engine is not WiredTiger.
func TestRecordWTMetricsNonWiredTiger(t *testing.T) {
	doc := bson.M{"storageEngine": bson.M{"name": "inMemory"}}
	s := newWTScraper(t)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordWTLogWrite(now, doc, errs)
	s.recordWTLogOperations(now, doc, errs)
	s.recordWTLogSyncTime(now, doc, errs)
	s.recordWTFsyncCount(now, doc, errs)
	s.recordWTConcurrentTransactionsOut(now, doc, errs)
	require.NoError(t, errs.Combine())

	md := s.mb.Emit()
	require.Equal(t, 0, md.ResourceMetrics().Len())
}

// metricNames returns the names of every emitted metric.
func metricNames(md pmetric.Metrics) []string {
	var names []string
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		sms := md.ResourceMetrics().At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				names = append(names, ms.At(k).Name())
			}
		}
	}
	return names
}

// newReplicaSetScraper builds a scraper with every replica set and oplog metric enabled.
func newReplicaSetScraper(t *testing.T) *mongodbScraper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	metrics := &cfg.MetricsBuilderConfig.Metrics
	metrics.MongodbOplogUsage.Enabled = true
	metrics.MongodbOplogLimit.Enabled = true
	metrics.MongodbOplogWindow.Enabled = true
	metrics.MongodbReplicaSetHeadroom.Enabled = true
	metrics.MongodbReplicaSetLag.Enabled = true
	metrics.MongodbReplicaSetMemberCount.Enabled = true
	metrics.MongodbReplicaStatus.Enabled = true
	return newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
}

func loadReplicaSetMembers(t *testing.T) bson.A {
	t.Helper()
	status, err := loadTestFileAsMap("./testdata/replSetGetStatus.json")
	require.NoError(t, err)
	members, ok := status[replicaSetMembersKey].(bson.A)
	require.True(t, ok)
	return members
}

func TestRecordOplogUsage(t *testing.T) {
	s := newReplicaSetScraper(t)
	doc, err := loadTestFileAsMap("./testdata/oplogStats.json")
	require.NoError(t, err)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordOplogUsage(now, doc, errs)
	s.recordOplogLimit(now, doc, errs)
	require.NoError(t, errs.Combine())

	emitted := s.mb.Emit()
	usage := findMetric(t, emitted, "mongodb.oplog.usage")
	require.Equal(t, pmetric.MetricTypeSum, usage.Type())
	require.False(t, usage.Sum().IsMonotonic())
	require.Equal(t, 1, usage.Sum().DataPoints().Len())
	require.Equal(t, int64(1073741824), usage.Sum().DataPoints().At(0).IntValue())

	limit := findMetric(t, emitted, "mongodb.oplog.limit")
	require.Equal(t, 1, limit.Sum().DataPoints().Len())
	require.Equal(t, int64(2147483648), limit.Sum().DataPoints().At(0).IntValue())
}

func TestRecordOplogWindow(t *testing.T) {
	s := newReplicaSetScraper(t)
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordOplogWindow(now, bson.Timestamp{T: oplogOldestSecond, I: 1}, bson.Timestamp{T: oplogNewestSecond, I: 4})

	m := findMetric(t, s.mb.Emit(), "mongodb.oplog.window")
	require.Equal(t, pmetric.MetricTypeGauge, m.Type())
	require.Equal(t, 1, m.Gauge().DataPoints().Len())
	require.InDelta(t, oplogWindow, m.Gauge().DataPoints().At(0).DoubleValue(), 0)
}

func TestRecordReplicaSetMemberCount(t *testing.T) {
	s := newReplicaSetScraper(t)
	members := loadReplicaSetMembers(t)
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordReplicaSetMemberCount(now, members)

	m := findMetric(t, s.mb.Emit(), "mongodb.replica_set.member.count")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.False(t, m.Sum().IsMonotonic())

	dps := m.Sum().DataPoints()
	// Every known state is reported, so a state no member is in reads as zero.
	require.Equal(t, len(replicaSetMemberStates), dps.Len())
	counts := map[string]int64{}
	for i := 0; i < dps.Len(); i++ {
		state, ok := dps.At(i).Attributes().Get("mongodb.replica.state")
		require.True(t, ok)
		counts[state.Str()] = dps.At(i).IntValue()
	}
	require.Equal(t, int64(1), counts[metadata.AttributeMongodbReplicaStatePrimary.String()])
	require.Equal(t, int64(1), counts[metadata.AttributeMongodbReplicaStateSecondary.String()])
	require.Equal(t, int64(1), counts[metadata.AttributeMongodbReplicaStateArbiter.String()])
	require.Equal(t, int64(0), counts[metadata.AttributeMongodbReplicaStateDown.String()])
}

func TestRecordReplicaSetMemberCountUnreachableMember(t *testing.T) {
	// MongoDB renders the state of a member it cannot reach as "(not reachable/healthy)" rather
	// than "DOWN", so the member state must be read from the numeric field.
	s := newReplicaSetScraper(t)
	members := bson.A{
		bson.D{
			bson.E{Key: replicaSetMemberNameKey, Value: "mongo-0:27017"},
			bson.E{Key: replicaSetMemberStateKey, Value: int32(1)},
			bson.E{Key: "stateStr", Value: "PRIMARY"},
		},
		bson.D{
			bson.E{Key: replicaSetMemberNameKey, Value: "mongo-1:27017"},
			bson.E{Key: replicaSetMemberStateKey, Value: int32(8)},
			bson.E{Key: "stateStr", Value: "(not reachable/healthy)"},
		},
	}

	s.recordReplicaSetMemberCount(pcommon.NewTimestampFromTime(time.Now()), members)

	m := findMetric(t, s.mb.Emit(), "mongodb.replica_set.member.count")
	dps := m.Sum().DataPoints()
	counts := map[string]int64{}
	total := int64(0)
	for i := 0; i < dps.Len(); i++ {
		state, ok := dps.At(i).Attributes().Get("mongodb.replica.state")
		require.True(t, ok)
		counts[state.Str()] = dps.At(i).IntValue()
		total += dps.At(i).IntValue()
	}
	require.Equal(t, int64(1), counts[metadata.AttributeMongodbReplicaStateDown.String()])
	require.Equal(t, int64(1), counts[metadata.AttributeMongodbReplicaStatePrimary.String()])
	// Every member is accounted for; none is dropped by an unrecognized state rendering.
	require.Equal(t, int64(len(members)), total)
}

func TestRecordReplicaStatus(t *testing.T) {
	s := newReplicaSetScraper(t)
	members := loadReplicaSetMembers(t)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordReplicaStatus(now, members, errs)
	require.NoError(t, errs.Combine())

	m := findMetric(t, s.mb.Emit(), "mongodb.replica.status")
	require.Equal(t, pmetric.MetricTypeSum, m.Type())
	require.False(t, m.Sum().IsMonotonic())

	// A timeseries is produced for every state: 1 for the instance's current state, 0 for the rest.
	dps := m.Sum().DataPoints()
	require.Equal(t, len(replicaSetMemberStates), dps.Len())
	values := map[string]int64{}
	for i := 0; i < dps.Len(); i++ {
		state, ok := dps.At(i).Attributes().Get("mongodb.replica.state")
		require.True(t, ok)
		values[state.Str()] = dps.At(i).IntValue()
	}
	require.Equal(t, int64(1), values[metadata.AttributeMongodbReplicaStatePrimary.String()])
	require.Equal(t, int64(0), values[metadata.AttributeMongodbReplicaStateSecondary.String()])
	require.Equal(t, int64(0), values[metadata.AttributeMongodbReplicaStateDown.String()])
	var total int64
	for _, v := range values {
		total += v
	}
	require.Equal(t, int64(1), total, "exactly one state may be set to 1")
}

func TestRecordReplicaStatusWithoutSelf(t *testing.T) {
	s := newReplicaSetScraper(t)
	errs := &scrapererror.ScrapeErrors{}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordReplicaStatus(now, bson.A{bson.D{bson.E{Key: replicaSetMemberStateKey, Value: int32(1)}}}, errs)

	require.Error(t, errs.Combine())
	require.Empty(t, metricNames(s.mb.Emit()))
}

func TestRecordReplicaSetLag(t *testing.T) {
	s := newReplicaSetScraper(t)
	members := loadReplicaSetMembers(t)
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordReplicaSetLag(now, replicaSetLags(members))

	m := findMetric(t, s.mb.Emit(), "mongodb.replica_set.lag")
	require.Equal(t, pmetric.MetricTypeGauge, m.Type())
	dps := m.Gauge().DataPoints()
	require.Equal(t, 2, dps.Len())

	lags := map[string]float64{}
	for i := 0; i < dps.Len(); i++ {
		dp := dps.At(i)
		member, ok := dp.Attributes().Get("mongodb.replica.name")
		require.True(t, ok)
		lagType, ok := dp.Attributes().Get("mongodb.replica_set.lag.type")
		require.True(t, ok)
		lags[member.Str()+"/"+lagType.Str()] = dp.DoubleValue()
	}
	require.Equal(t, map[string]float64{
		"mongo-1:27017/" + metadata.AttributeMongodbReplicaSetLagTypeApplied.String(): 1.5,
		"mongo-1:27017/" + metadata.AttributeMongodbReplicaSetLagTypeDurable.String(): 3,
	}, lags)
}

func TestRecordReplicaSetLagWithoutDurableTime(t *testing.T) {
	s := newReplicaSetScraper(t)
	members := bson.A{
		bson.D{
			bson.E{Key: replicaSetMemberNameKey, Value: "mongo-0:27017"},
			bson.E{Key: replicaSetMemberStateKey, Value: int32(1)},
			bson.E{Key: replicaSetMemberOptimeKey, Value: bson.DateTime(1756512000000)},
		},
		bson.D{
			bson.E{Key: replicaSetMemberNameKey, Value: "mongo-1:27017"},
			bson.E{Key: replicaSetMemberStateKey, Value: int32(2)},
			bson.E{Key: replicaSetMemberOptimeKey, Value: bson.DateTime(1756511998500)},
		},
	}
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordReplicaSetLag(now, replicaSetLags(members))

	m := findMetric(t, s.mb.Emit(), "mongodb.replica_set.lag")
	require.Equal(t, 1, m.Gauge().DataPoints().Len())
	lagType, ok := m.Gauge().DataPoints().At(0).Attributes().Get("mongodb.replica_set.lag.type")
	require.True(t, ok)
	require.Equal(t, metadata.AttributeMongodbReplicaSetLagTypeApplied.String(), lagType.Str())
}

func TestRecordReplicaSetHeadroom(t *testing.T) {
	s := newReplicaSetScraper(t)
	members := loadReplicaSetMembers(t)
	now := pcommon.NewTimestampFromTime(time.Now())

	s.recordReplicaSetHeadroom(now, replicaSetLags(members), oplogWindow)

	m := findMetric(t, s.mb.Emit(), "mongodb.replica_set.headroom")
	require.Equal(t, pmetric.MetricTypeGauge, m.Type())
	require.Equal(t, 1, m.Gauge().DataPoints().Len())
	dp := m.Gauge().DataPoints().At(0)
	require.InDelta(t, oplogWindow-1.5, dp.DoubleValue(), 0)
	member, ok := dp.Attributes().Get("mongodb.replica.name")
	require.True(t, ok)
	require.Equal(t, "mongo-1:27017", member.Str())
}

func TestCollectReplicaSetMetrics(t *testing.T) {
	s := newReplicaSetScraper(t)
	status, err := loadTestFileAsMap("./testdata/replSetGetStatus.json")
	require.NoError(t, err)
	oplogStats, err := loadTestFileAsMap("./testdata/oplogStats.json")
	require.NoError(t, err)

	fc := &fakeClient{}
	fc.On("OplogStats", mock.Anything).Return(oplogStats, nil)
	fc.On("OplogBounds", mock.Anything).
		Return(bson.Timestamp{T: oplogOldestSecond}, bson.Timestamp{T: oplogNewestSecond}, nil)
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(status, nil)
	s.client = fc

	errs := &scrapererror.ScrapeErrors{}
	s.collectReplicaSetMetrics(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)
	require.NoError(t, errs.Combine())

	require.ElementsMatch(t, []string{
		"mongodb.oplog.limit",
		"mongodb.oplog.usage",
		"mongodb.oplog.window",
		"mongodb.replica_set.headroom",
		"mongodb.replica_set.lag",
		"mongodb.replica_set.member.count",
		"mongodb.replica.status",
	}, metricNames(s.mb.Emit()))
}

func TestCollectReplicaSetMetricsOnSecondary(t *testing.T) {
	s := newReplicaSetScraper(t)
	status, err := loadTestFileAsMap("./testdata/replSetGetStatusSecondary.json")
	require.NoError(t, err)
	oplogStats, err := loadTestFileAsMap("./testdata/oplogStats.json")
	require.NoError(t, err)

	fc := &fakeClient{}
	fc.On("OplogStats", mock.Anything).Return(oplogStats, nil)
	fc.On("OplogBounds", mock.Anything).
		Return(bson.Timestamp{T: oplogOldestSecond}, bson.Timestamp{T: oplogNewestSecond}, nil)
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(status, nil)
	s.client = fc

	errs := &scrapererror.ScrapeErrors{}
	s.collectReplicaSetMetrics(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)
	require.NoError(t, errs.Combine())

	// Lag and headroom are only reported by the primary.
	require.ElementsMatch(t, []string{
		"mongodb.oplog.limit",
		"mongodb.oplog.usage",
		"mongodb.oplog.window",
		"mongodb.replica_set.member.count",
		"mongodb.replica.status",
	}, metricNames(s.mb.Emit()))
}

func TestCollectReplicaSetMetricsWithoutReplication(t *testing.T) {
	s := newReplicaSetScraper(t)
	noReplication := mongo.CommandError{Code: 76, Name: "NoReplicationEnabled", Message: "not running with --replSet"}

	fc := &fakeClient{}
	fc.On("OplogStats", mock.Anything).Return(nil, noReplication)
	fc.On("OplogBounds", mock.Anything).Return(bson.Timestamp{}, bson.Timestamp{}, mongo.ErrNoDocuments)
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(nil, noReplication)
	s.client = fc

	errs := &scrapererror.ScrapeErrors{}
	s.collectReplicaSetMetrics(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)

	// A standalone or a mongos exposes no replica set state; the scrape must not fail over it.
	require.NoError(t, errs.Combine())
	require.Empty(t, metricNames(s.mb.Emit()))
}

func TestCollectReplicaSetMetricsUnauthorized(t *testing.T) {
	s := newReplicaSetScraper(t)
	unauthorized := mongo.CommandError{Code: 13, Name: "Unauthorized", Message: "not authorized on admin to execute command"}

	fc := &fakeClient{}
	fc.On("OplogStats", mock.Anything).Return(nil, unauthorized)
	fc.On("OplogBounds", mock.Anything).Return(bson.Timestamp{}, bson.Timestamp{}, unauthorized)
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(nil, unauthorized)
	s.client = fc

	errs := &scrapererror.ScrapeErrors{}
	s.collectReplicaSetMetrics(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)

	// The user opted in to these metrics, so a missing privilege must surface rather than be skipped.
	var partial scrapererror.PartialScrapeError
	require.ErrorAs(t, errs.Combine(), &partial)
	require.Equal(t, 7, partial.Failed)
	require.Empty(t, metricNames(s.mb.Emit()))
}

func TestCollectReplicaSetMetricsFailedCount(t *testing.T) {
	status, err := loadTestFileAsMap("./testdata/replSetGetStatus.json")
	require.NoError(t, err)
	readErr := errors.New("connection reset")

	tests := []struct {
		name         string
		enable       func(*metadata.MetricsConfig)
		oplogWindow  bool
		statusFails  bool
		expectFailed int
	}{
		{
			name:         "oplog limit only",
			enable:       func(m *metadata.MetricsConfig) { m.MongodbOplogLimit.Enabled = true },
			expectFailed: 1,
		},
		{
			name:         "replica status only",
			enable:       func(m *metadata.MetricsConfig) { m.MongodbReplicaStatus.Enabled = true },
			statusFails:  true,
			expectFailed: 1,
		},
		{
			name: "lag and member count",
			enable: func(m *metadata.MetricsConfig) {
				m.MongodbReplicaSetLag.Enabled = true
				m.MongodbReplicaSetMemberCount.Enabled = true
			},
			statusFails:  true,
			expectFailed: 2,
		},
		{
			// The failed oplog read counts headroom once; the failed status read must not count it again.
			name:         "headroom only without oplog window",
			enable:       func(m *metadata.MetricsConfig) { m.MongodbReplicaSetHeadroom.Enabled = true },
			statusFails:  true,
			expectFailed: 1,
		},
		{
			name:         "headroom only with oplog window",
			enable:       func(m *metadata.MetricsConfig) { m.MongodbReplicaSetHeadroom.Enabled = true },
			oplogWindow:  true,
			statusFails:  true,
			expectFailed: 1,
		},
		{
			name:         "oplog window without headroom",
			enable:       func(m *metadata.MetricsConfig) { m.MongodbOplogWindow.Enabled = true },
			expectFailed: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			tt.enable(&cfg.MetricsBuilderConfig.Metrics)
			s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)

			fc := &fakeClient{}
			fc.On("OplogStats", mock.Anything).Return(nil, readErr)
			if tt.oplogWindow {
				fc.On("OplogBounds", mock.Anything).
					Return(bson.Timestamp{T: oplogOldestSecond}, bson.Timestamp{T: oplogNewestSecond}, nil)
			} else {
				fc.On("OplogBounds", mock.Anything).Return(bson.Timestamp{}, bson.Timestamp{}, readErr)
			}
			if tt.statusFails {
				fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(nil, readErr)
			} else {
				fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(status, nil)
			}
			s.client = fc

			errs := &scrapererror.ScrapeErrors{}
			s.collectReplicaSetMetrics(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)

			var partial scrapererror.PartialScrapeError
			require.ErrorAs(t, errs.Combine(), &partial)
			require.Equal(t, tt.expectFailed, partial.Failed)
		})
	}
}

func TestCollectReplicaSetMetricsDisabled(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	// The mock has no expectations, so it fails the test if any command is issued.
	s.client = &fakeClient{}

	errs := &scrapererror.ScrapeErrors{}
	s.collectReplicaSetMetrics(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)

	require.NoError(t, errs.Combine())
	require.Empty(t, metricNames(s.mb.Emit()))
}

// TestRecordFlushesPerSecond checks that the checkpoint count is read from the
// serverStatus layout of each supported MongoDB version.
func TestRecordFlushesPerSecond(t *testing.T) {
	tests := []struct {
		name  string
		first bson.M
		next  bson.M
	}{
		{
			name: "mongodb 8.0 and later",
			first: bson.M{"wiredTiger": bson.M{"checkpoint": bson.M{
				"total succeed number of checkpoints": int64(10),
			}}},
			next: bson.M{"wiredTiger": bson.M{"checkpoint": bson.M{
				"total succeed number of checkpoints": int64(30),
			}}},
		},
		{
			name: "mongodb 7.0 and earlier",
			first: bson.M{"wiredTiger": bson.M{"transaction": bson.M{
				"transaction checkpoints": int64(10),
			}}},
			next: bson.M{"wiredTiger": bson.M{"transaction": bson.M{
				"transaction checkpoints": int64(30),
			}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.MetricsBuilderConfig.Metrics.MongodbFlushesRate.Enabled = true
			s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			errs := &scrapererror.ScrapeErrors{}
			start := time.Now()

			s.recordFlushesPerSecond(pcommon.NewTimestampFromTime(start), tt.first, errs)
			s.recordFlushesPerSecond(pcommon.NewTimestampFromTime(start.Add(10*time.Second)), tt.next, errs)
			require.NoError(t, errs.Combine())

			m := findMetric(t, s.mb.Emit(), "mongodb.flushes.rate")
			require.Equal(t, 1, m.Gauge().DataPoints().Len())
			// 20 checkpoints over 10 seconds.
			require.InDelta(t, 2.0, m.Gauge().DataPoints().At(0).DoubleValue(), 1e-9)
		})
	}
}

// TestRecordFlushesPerSecondMissingCheckpointCount covers a server that reports
// no checkpoint count, such as one not using WiredTiger.
func TestRecordFlushesPerSecondMissingCheckpointCount(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MongodbFlushesRate.Enabled = true
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	errs := &scrapererror.ScrapeErrors{}

	s.recordFlushesPerSecond(pcommon.NewTimestampFromTime(time.Now()), bson.M{"wiredTiger": bson.M{}}, errs)

	var partial scrapererror.PartialScrapeError
	require.ErrorAs(t, errs.Combine(), &partial)
	require.Equal(t, 1, partial.Failed)
	require.Equal(t, 0, s.mb.Emit().MetricCount())
}

func TestReportsReplicaSetMemberCount(t *testing.T) {
	member := func(state int32, self bool) bson.D {
		d := bson.D{bson.E{Key: replicaSetMemberStateKey, Value: state}}
		if self {
			d = append(d, bson.E{Key: replicaSetMemberSelfKey, Value: true})
		}
		return d
	}
	const primary, secondary, down = int32(1), int32(2), int32(8)

	tests := []struct {
		name             string
		memberConnection bool
		members          bson.A
		want             bool
	}{
		{"not cluster discovery, on a secondary", false, bson.A{member(primary, false), member(secondary, true)}, true},
		{"cluster member that is primary", true, bson.A{member(primary, true), member(secondary, false)}, true},
		{"cluster member that is secondary while a primary exists", true, bson.A{member(primary, false), member(secondary, true)}, false},
		{"cluster member while no member is primary", true, bson.A{member(down, false), member(secondary, true)}, true},
		{"cluster member without a self entry while a primary exists", true, bson.A{member(primary, false), member(secondary, false)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newReplicaSetScraper(t)
			s.memberConnection = tt.memberConnection
			require.Equal(t, tt.want, s.reportsReplicaSetMemberCount(tt.members))
		})
	}
}

func TestCollectReplicaSetMetricsOnSecondaryClusterMember(t *testing.T) {
	s := newReplicaSetScraper(t)
	s.memberConnection = true
	status, err := loadTestFileAsMap("./testdata/replSetGetStatusSecondary.json")
	require.NoError(t, err)
	oplogStats, err := loadTestFileAsMap("./testdata/oplogStats.json")
	require.NoError(t, err)

	fc := &fakeClient{}
	fc.On("OplogStats", mock.Anything).Return(oplogStats, nil)
	fc.On("OplogBounds", mock.Anything).
		Return(bson.Timestamp{T: oplogOldestSecond}, bson.Timestamp{T: oplogNewestSecond}, nil)
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(status, nil)
	s.client = fc

	errs := &scrapererror.ScrapeErrors{}
	s.collectReplicaSetMetrics(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)
	require.NoError(t, errs.Combine())

	// The oplog metrics describe this member's own oplog and its own state; the member count
	// describes the whole set and is left to the primary.
	require.ElementsMatch(t, []string{
		"mongodb.oplog.limit",
		"mongodb.oplog.usage",
		"mongodb.oplog.window",
		"mongodb.replica.status",
	}, metricNames(s.mb.Emit()))
}
