// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver"

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/hashicorp/go-version"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/scraper/scrapererror"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

var errKeyNotFound = errors.New("could not find key for metric")

var operationsMap = map[string]metadata.AttributeOperation{
	"insert":   metadata.AttributeOperationInsert,
	"queries":  metadata.AttributeOperationQuery,
	"update":   metadata.AttributeOperationUpdate,
	"remove":   metadata.AttributeOperationDelete,
	"getmore":  metadata.AttributeOperationGetmore,
	"commands": metadata.AttributeOperationCommand,
}

var documentMap = map[string]metadata.AttributeOperation{
	"inserted": metadata.AttributeOperationInsert,
	"updated":  metadata.AttributeOperationUpdate,
	"deleted":  metadata.AttributeOperationDelete,
}

var lockTypeMap = map[string]metadata.AttributeLockType{
	"ParallelBatchWriterMode":    metadata.AttributeLockTypeParallelBatchWriteMode,
	"ReplicationStateTransition": metadata.AttributeLockTypeReplicationStateTransition,
	"Global":                     metadata.AttributeLockTypeGlobal,
	"Database":                   metadata.AttributeLockTypeDatabase,
	"Collection":                 metadata.AttributeLockTypeCollection,
	"Mutex":                      metadata.AttributeLockTypeMutex,
	"Metadata":                   metadata.AttributeLockTypeMetadata,
	"oplog":                      metadata.AttributeLockTypeOplog,
}

var lockModeMap = map[string]metadata.AttributeLockMode{
	"R": metadata.AttributeLockModeShared,
	"W": metadata.AttributeLockModeExclusive,
	"r": metadata.AttributeLockModeIntentShared,
	"w": metadata.AttributeLockModeIntentExclusive,
}

// assertTypeMap omits asserts.rollovers on purpose: it counts how many times the assert counters
// wrapped rather than a kind of assertion, so recording it would break sums across the attribute.
var assertTypeMap = map[string]metadata.AttributeMongodbAssertType{
	"msg":      metadata.AttributeMongodbAssertTypeMsg,
	"regular":  metadata.AttributeMongodbAssertTypeRegular,
	"user":     metadata.AttributeMongodbAssertTypeUser,
	"warning":  metadata.AttributeMongodbAssertTypeWarning,
	"tripwire": metadata.AttributeMongodbAssertTypeTripwire,
}

// globalLockQueueMap omits currentQueue.total: it is readers + writers, and emitting it alongside
// them would double count any sum across the attribute.
var globalLockQueueMap = map[string]metadata.AttributeMongodbGlobalLockQueueType{
	"readers": metadata.AttributeMongodbGlobalLockQueueTypeRead,
	"writers": metadata.AttributeMongodbGlobalLockQueueTypeWrite,
}

const (
	collectMetricError          = "failed to collect metric %s: %w"
	collectMetricWithAttributes = "failed to collect metric %s with attribute(s) %s: %w"
)

// DBStats
func (s *mongodbScraper) recordCollections(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"collections"}
	metricName := "mongodb.collection.count"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dbName, err))
		return
	}
	s.mb.RecordMongodbCollectionCountDataPoint(now, val, dbName)
}

func (s *mongodbScraper) recordDataSize(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"dataSize"}
	metricName := "mongodb.data.size"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dbName, err))
		return
	}
	s.mb.RecordMongodbDataSizeDataPoint(now, val, dbName)
}

func (s *mongodbScraper) recordStorageSize(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"storageSize"}
	metricName := "mongodb.storage.size"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dbName, err))
		return
	}
	s.mb.RecordMongodbStorageSizeDataPoint(now, val, dbName)
}

func (s *mongodbScraper) recordObjectCount(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"objects"}
	metricName := "mongodb.object.count"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dbName, err))
		return
	}
	s.mb.RecordMongodbObjectCountDataPoint(now, val, dbName)
}

func (s *mongodbScraper) recordIndexCount(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"indexes"}
	metricName := "mongodb.index.count"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dbName, err))
		return
	}
	s.mb.RecordMongodbIndexCountDataPoint(now, val, dbName)
}

func (s *mongodbScraper) recordIndexSize(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"indexSize"}
	metricName := "mongodb.index.size"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dbName, err))
		return
	}
	s.mb.RecordMongodbIndexSizeDataPoint(now, val, dbName)
}

func (s *mongodbScraper) recordExtentCount(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	// Mongo version 4.4+ no longer returns numExtents since it is part of the obsolete MMAPv1
	// https://www.mongodb.com/docs/manual/release-notes/4.4-compatibility/#mmapv1-cleanup
	mongo44, _ := version.NewVersion("4.4")
	if s.mongoVersion != nil && s.mongoVersion.LessThan(mongo44) {
		metricPath := []string{"numExtents"}
		metricName := "mongodb.extent.count"
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dbName, err))
			return
		}
		s.mb.RecordMongodbExtentCountDataPoint(now, val, dbName)
	}
}

// ServerStatus
func (s *mongodbScraper) recordConnections(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	for ctVal, ct := range metadata.MapAttributeConnectionType {
		metricPath := []string{"connections", ctVal}
		metricName := "mongodb.connection.count"
		metricAttributes := fmt.Sprintf("%s, %s", ctVal, dbName)
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, err))
			continue
		}
		s.mb.RecordMongodbConnectionCountDataPoint(now, val, ct, dbName)
	}
}

func (s *mongodbScraper) recordMemoryUsage(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	for mtVal, mt := range metadata.MapAttributeMemoryType {
		metricPath := []string{"mem", mtVal}
		metricName := "mongodb.memory.usage"
		metricAttributes := fmt.Sprintf("%s, %s", mtVal, dbName)
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, err))
			continue
		}
		// convert from mebibytes to bytes
		memUsageBytes := val * int64(1048576)
		s.mb.RecordMongodbMemoryUsageDataPoint(now, memUsageBytes, mt, dbName)
	}
}

func (s *mongodbScraper) recordDocumentOperations(now pcommon.Timestamp, doc bson.M, dbName string, errs *scrapererror.ScrapeErrors) {
	for operationKey, metadataKey := range documentMap {
		metricPath := []string{"metrics", "document", operationKey}
		metricName := "mongodb.document.operation.count"
		metricAttributes := fmt.Sprintf("%s, %s", operationKey, dbName)
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, err))
			continue
		}
		s.mb.RecordMongodbDocumentOperationCountDataPoint(now, val, metadataKey, dbName)
	}
}

func (s *mongodbScraper) recordSessionCount(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	storageEngine, err := dig(doc, []string{"storageEngine", "name"})
	if err != nil {
		errs.AddPartial(1, errors.New("failed to find storage engine for session count"))
		return
	}
	if storageEngine != "wiredTiger" {
		// mongodb is using a different storage engine and this metric cannot be collected
		return
	}

	metricPath := []string{"wiredTiger", "session", "open session count"}
	metricName := "mongodb.session.count"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbSessionCountDataPoint(now, val)
}

func (s *mongodbScraper) recordLatencyTime(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	for operationVal, operation := range metadata.MapAttributeOperationLatency {
		metricPath := []string{"opLatencies", operationVal + "s", "latency"}
		metricName := "mongodb.operation.latency.time"
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, operationVal, err))
			continue
		}
		s.mb.RecordMongodbOperationLatencyTimeDataPoint(now, val, operation)
	}
}

func (s *mongodbScraper) recordLatencyCount(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	for operationVal, operation := range metadata.MapAttributeOperationLatency {
		metricPath := []string{"opLatencies", operationVal + "s", "ops"}
		metricName := "mongodb.operation.latency.count"
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, operationVal, err))
			continue
		}
		s.mb.RecordMongodbOperationLatencyCountDataPoint(now, val, operation)
	}
}

// Admin Stats
func (s *mongodbScraper) recordOperations(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	currentCounts := make(map[string]int64)

	for operationVal, operation := range metadata.MapAttributeOperation {
		metricPath := []string{"opcounters", operationVal}
		metricName := "mongodb.operation.count"
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			if s.config.MetricsBuilderConfig.Metrics.MongodbOperationCount.Enabled {
				errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, operationVal, err))
			}
			continue
		}

		s.mb.RecordMongodbOperationCountDataPoint(now, val, operation)

		currentCounts[operationVal] = val
		s.recordOperationPerSecond(now, operationVal, val)
	}

	// For telegraf metrics to get QPS for opcounters
	// Store current counts for next iteration
	s.prevCounts = currentCounts
	s.prevTimestamp = now
}

func (s *mongodbScraper) recordOperationsRepl(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	currentCounts := make(map[string]int64)
	for operationVal, operation := range metadata.MapAttributeOperation {
		metricPath := []string{"opcountersRepl", operationVal}
		metricName := "mongodb.operation.repl.count"
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			if s.config.MetricsBuilderConfig.Metrics.MongodbOperationReplCount.Enabled {
				errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, operationVal, err))
			}
			continue
		}
		s.mb.RecordMongodbOperationReplCountDataPoint(now, val, operation)

		currentCounts[operationVal] = val
		s.recordReplOperationPerSecond(now, operationVal, val)
	}

	s.prevReplCounts = currentCounts
	s.prevReplTimestamp = now
}

func (s *mongodbScraper) recordReplOperationPerSecond(now pcommon.Timestamp, operationVal string, currentCount int64) {
	if s.prevReplTimestamp > 0 {
		timeDelta := float64(now-s.prevReplTimestamp) / 1e9
		if timeDelta > 0 {
			if prevReplCount, exists := s.prevReplCounts[operationVal]; exists {
				delta := currentCount - prevReplCount
				queriesPerSec := float64(delta) / timeDelta

				switch operationVal {
				case "query":
					s.mb.RecordMongodbReplQueriesPerSecDataPoint(now, queriesPerSec)
				case "insert":
					s.mb.RecordMongodbReplInsertsPerSecDataPoint(now, queriesPerSec)
				case "command":
					s.mb.RecordMongodbReplCommandsPerSecDataPoint(now, queriesPerSec)
				case "getmore":
					s.mb.RecordMongodbReplGetmoresPerSecDataPoint(now, queriesPerSec)
				case "delete":
					s.mb.RecordMongodbReplDeletesPerSecDataPoint(now, queriesPerSec)
				case "update":
					s.mb.RecordMongodbReplUpdatesPerSecDataPoint(now, queriesPerSec)
				default:
					fmt.Printf("Unhandled repl operation: %s\n", operationVal)
				}
			}
		}
	}
}

// checkpointCountPaths lists where serverStatus reports a WiredTiger
// checkpoint counter, newest layout first.
var checkpointCountPaths = [][]string{
	// MongoDB 8.0 and later.
	{"wiredTiger", "checkpoint", "total succeed number of checkpoints"},
	// MongoDB 7.0 and earlier. Counts checkpoint requests, not only successful ones.
	{"wiredTiger", "transaction", "transaction checkpoints"},
}

func (s *mongodbScraper) recordFlushesPerSecond(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.flushes.rate"
	var currentFlushes int64
	var err error
	for _, metricPath := range checkpointCountPaths {
		currentFlushes, err = collectMetric(doc, metricPath)
		if err == nil {
			break
		}
	}
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}

	if s.prevFlushTimestamp > 0 {
		timeDelta := float64(now-s.prevFlushTimestamp) / 1e9
		if timeDelta > 0 {
			if prevFlushCount := s.prevFlushCount; true {
				delta := currentFlushes - prevFlushCount
				flushesPerSec := float64(delta) / timeDelta
				s.mb.RecordMongodbFlushesRateDataPoint(now, flushesPerSec)
			}
		}
	}

	s.prevFlushCount = currentFlushes
	s.prevFlushTimestamp = now
}

func (s *mongodbScraper) recordOperationPerSecond(now pcommon.Timestamp, operationVal string, currentCount int64) {
	if s.prevTimestamp > 0 {
		timeDelta := float64(now-s.prevTimestamp) / 1e9
		if timeDelta > 0 {
			if prevCount, exists := s.prevCounts[operationVal]; exists {
				delta := currentCount - prevCount
				queriesPerSec := float64(delta) / timeDelta

				switch operationVal {
				case "query":
					s.mb.RecordMongodbQueriesRateDataPoint(now, queriesPerSec)
				case "insert":
					s.mb.RecordMongodbInsertsRateDataPoint(now, queriesPerSec)
				case "command":
					s.mb.RecordMongodbCommandsRateDataPoint(now, queriesPerSec)
				case "getmore":
					s.mb.RecordMongodbGetmoresRateDataPoint(now, queriesPerSec)
				case "delete":
					s.mb.RecordMongodbDeletesRateDataPoint(now, queriesPerSec)
				case "update":
					s.mb.RecordMongodbUpdatesRateDataPoint(now, queriesPerSec)
				default:
					fmt.Printf("Unhandled operation: %s\n", operationVal)
				}
			}
		}
	}
}

func (s *mongodbScraper) recordActiveWrites(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"globalLock", "activeClients", "writers"}
	metricName := "mongodb.active.writes"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbActiveWritesDataPoint(now, val)
}

func (s *mongodbScraper) recordActiveReads(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"globalLock", "activeClients", "readers"}
	metricName := "mongodb.active.reads"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbActiveReadsDataPoint(now, val)
}

func (s *mongodbScraper) recordWTCacheBytes(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"wiredTiger", "cache", "bytes read into cache"}
	metricName := "mongodb.wtcache.bytes.read"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbWtcacheBytesReadDataPoint(now, val)
}

const storageEngineWiredTiger = "wiredTiger"

// isWiredTiger reports whether serverStatus indicates the WiredTiger storage engine.
func isWiredTiger(doc bson.M) bool {
	name, err := dig(doc, []string{"storageEngine", "name"})
	if err != nil {
		return false
	}
	return name == storageEngineWiredTiger
}

// wtLogOperationsMap keys are the serverStatus.wiredTiger.log.<key> field names; values
// are the mdatagen-generated attribute enums for mongodb.wt.log.operation.type.
var wtLogOperationsMap = map[string]metadata.AttributeMongodbWtLogOperationType{
	"log write operations": metadata.AttributeMongodbWtLogOperationTypeWrite,
	"log sync operations":  metadata.AttributeMongodbWtLogOperationTypeSync,
	"log flush operations": metadata.AttributeMongodbWtLogOperationTypeFlush,
}

func (s *mongodbScraper) recordWTLogWrite(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	if !isWiredTiger(doc) {
		return
	}
	metricPath := []string{"wiredTiger", "log", "log bytes written"}
	metricName := "mongodb.wt.log.write"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbWtLogWriteDataPoint(now, val)
}

func (s *mongodbScraper) recordWTLogOperations(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	if !isWiredTiger(doc) {
		return
	}
	metricName := "mongodb.wt.log.operation.count"
	for fieldKey, attr := range wtLogOperationsMap {
		val, err := collectMetric(doc, []string{"wiredTiger", "log", fieldKey})
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, attr.String(), err))
			continue
		}
		s.mb.RecordMongodbWtLogOperationCountDataPoint(now, val, attr)
	}
}

func (s *mongodbScraper) recordWTLogSyncTime(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	if !isWiredTiger(doc) {
		return
	}
	metricPath := []string{"wiredTiger", "log", "log sync time duration (usecs)"}
	metricName := "mongodb.wt.log.sync.time"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	// Source field is microseconds; emit seconds.
	seconds := float64(val) / 1_000_000.0
	s.mb.RecordMongodbWtLogSyncTimeDataPoint(now, seconds)
}

func (s *mongodbScraper) recordWTFsyncCount(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	if !isWiredTiger(doc) {
		return
	}
	metricPath := []string{"wiredTiger", "connection", "total fsync I/Os"}
	metricName := "mongodb.wt.fsync.count"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbWtFsyncCountDataPoint(now, val)
}

// recordWTConcurrentTransactionsOut reads WiredTiger concurrent-transaction ticket usage,
// with a version-gated dual-path read to handle the MongoDB 8.0 rename of
// serverStatus.wiredTiger.concurrentTransactions.{read,write} to
// serverStatus.queues.execution.{read,write}. On 8.0+ the legacy path is absent; on
// pre-8.0 the new queues.execution path is absent. The receiver tries the new path
// first (cheap probe) and falls back to the legacy WiredTiger path if needed.
func (s *mongodbScraper) recordWTConcurrentTransactionsOut(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	// These are WiredTiger concurrency tickets, so only emit on the WiredTiger storage
	// engine. The gate covers both version paths below: on 8.0+ the queues.execution
	// section can also be present under non-WiredTiger engines (e.g. inMemory), and this
	// metric should not be emitted there.
	if !isWiredTiger(doc) {
		return
	}
	metricName := "mongodb.wt.concurrent_transaction.ticket.in_use"
	directions := map[string]metadata.AttributeMongodbWtConcurrentTransactionTicketType{
		"read":  metadata.AttributeMongodbWtConcurrentTransactionTicketTypeRead,
		"write": metadata.AttributeMongodbWtConcurrentTransactionTicketTypeWrite,
	}
	// MongoDB 8.0+ path
	if _, err := dig(doc, []string{"queues", "execution"}); err == nil {
		for dir, attr := range directions {
			val, e := collectMetric(doc, []string{"queues", "execution", dir, "out"})
			if e != nil {
				errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dir, e))
				continue
			}
			s.mb.RecordMongodbWtConcurrentTransactionTicketInUseDataPoint(now, val, attr)
		}
		return
	}
	// Pre-8.0 path
	for dir, attr := range directions {
		val, e := collectMetric(doc, []string{"wiredTiger", "concurrentTransactions", dir, "out"})
		if e != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, dir, e))
			continue
		}
		s.mb.RecordMongodbWtConcurrentTransactionTicketInUseDataPoint(now, val, attr)
	}
}

func (s *mongodbScraper) recordPageFaults(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"extra_info", "page_faults"}
	metricName := "mongodb.page_faults"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbPageFaultsDataPoint(now, val)
}

func (s *mongodbScraper) recordCacheOperations(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	storageEngine, err := dig(doc, []string{"storageEngine", "name"})
	if err != nil {
		errs.AddPartial(1, errors.New("failed to find storage engine for cache operations"))
		return
	}
	if storageEngine != "wiredTiger" {
		// mongodb is using a different storage engine and this metric cannot be collected
		return
	}

	metricPath := []string{"wiredTiger", "cache", "pages read into cache"}
	metricName := "mongodb.cache.operations"
	cacheMissVal, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(2, fmt.Errorf(collectMetricWithAttributes, metricName, "miss, hit", err))
		return
	}
	s.mb.RecordMongodbCacheOperationsDataPoint(now, cacheMissVal, metadata.AttributeTypeMiss)

	cacheHitPath := []string{"wiredTiger", "cache", "pages requested from the cache"}
	cacheHitName := "mongodb.cache.operations"
	cacheHitVal, err := collectMetric(doc, cacheHitPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, cacheHitName, "hit", err))
		return
	}

	cacheHits := cacheHitVal - cacheMissVal
	s.mb.RecordMongodbCacheOperationsDataPoint(now, cacheHits, metadata.AttributeTypeHit)
}

func (s *mongodbScraper) recordGlobalLockTime(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"globalLock", "totalTime"}
	metricName := "mongodb.global_lock.time"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	heldTimeMilliseconds := val / 1000
	s.mb.RecordMongodbGlobalLockTimeDataPoint(now, heldTimeMilliseconds)
}

// recordAsserts records the server's assertion counters.
func (s *mongodbScraper) recordAsserts(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.assert.count"
	for fieldKey, attr := range assertTypeMap {
		val, err := collectMetric(doc, []string{"asserts", fieldKey})
		if err != nil {
			// Tripwire assertions are only reported by newer servers; their absence is not an error.
			if fieldKey == "tripwire" && errors.Is(err, errKeyNotFound) {
				continue
			}
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, attr.String(), err))
			continue
		}
		s.mb.RecordMongodbAssertCountDataPoint(now, val, attr)
	}
}

// recordGlobalLockQueue records how many operations are waiting for the global lock, split by the
// kind of operation waiting.
func (s *mongodbScraper) recordGlobalLockQueue(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.global_lock.queue.count"
	for fieldKey, attr := range globalLockQueueMap {
		val, err := collectMetric(doc, []string{"globalLock", "currentQueue", fieldKey})
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, attr.String(), err))
			continue
		}
		s.mb.RecordMongodbGlobalLockQueueCountDataPoint(now, val, attr)
	}
}

// recordWriteConcernWaitTime records the cumulative time spent waiting for write concern
// acknowledgement. The source counter is in milliseconds; the metric is emitted in seconds.
func (s *mongodbScraper) recordWriteConcernWaitTime(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"metrics", "getLastError", "wtime", "totalMillis"}
	metricName := "mongodb.write_concern.wait.time"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbWriteConcernWaitTimeDataPoint(now, float64(val)/1000.0)
}

func (s *mongodbScraper) recordCursorCount(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"metrics", "cursor", "open", "total"}
	metricName := "mongodb.cursor.count"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbCursorCountDataPoint(now, val)
}

func (s *mongodbScraper) recordCursorTimeoutCount(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"metrics", "cursor", "timedOut"}
	metricName := "mongodb.cursor.timeout.count"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbCursorTimeoutCountDataPoint(now, val)
}

func (s *mongodbScraper) recordNetworkCount(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	networkRecorderMap := map[string]func(pcommon.Timestamp, int64){
		"bytesIn":     s.mb.RecordMongodbNetworkIoReceiveDataPoint,
		"bytesOut":    s.mb.RecordMongodbNetworkIoTransmitDataPoint,
		"numRequests": s.mb.RecordMongodbNetworkRequestCountDataPoint,
	}
	for networkKey, recorder := range networkRecorderMap {
		metricPath := []string{"network", networkKey}
		val, err := collectMetric(doc, metricPath)
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricError, networkKey, err))
			continue
		}
		recorder(now, val)
	}
}

func (s *mongodbScraper) recordUptime(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"uptimeMillis"}
	metricName := "mongodb.uptime"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbUptimeDataPoint(now, val)
}

func (s *mongodbScraper) recordHealth(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"ok"}
	metricName := "mongodb.health"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbHealthDataPoint(now, val)
}

// Lock Metrics are only supported by MongoDB v3.2+
func (s *mongodbScraper) recordLockAcquireCounts(now pcommon.Timestamp, doc bson.M, dBName string, errs *scrapererror.ScrapeErrors) {
	mongo32, _ := version.NewVersion("3.2")
	if s.mongoVersion.LessThan(mongo32) {
		return
	}
	mongo42, _ := version.NewVersion("4.2")
	for lockTypeKey, lockTypeAttribute := range lockTypeMap {
		for lockModeKey, lockModeAttribute := range lockModeMap {
			// Continue if the lock type is not supported by current server's MongoDB version
			if s.mongoVersion.LessThan(mongo42) && (lockTypeKey == "ParallelBatchWriterMode" || lockTypeKey == "ReplicationStateTransition") {
				continue
			}
			metricPath := []string{"locks", lockTypeKey, "acquireCount", lockModeKey}
			metricName := "mongodb.lock.acquire.count"
			metricAttributes := fmt.Sprintf("%s, %s, %s", dBName, lockTypeAttribute.String(), lockModeAttribute.String())
			val, err := collectMetric(doc, metricPath)
			// MongoDB only publishes this lock metric is it is available.
			// Do not raise error when key is not found
			if errors.Is(err, errKeyNotFound) {
				continue
			}
			if err != nil {
				errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, err))
				continue
			}
			s.mb.RecordMongodbLockAcquireCountDataPoint(now, val, lockTypeAttribute, lockModeAttribute, dBName)
		}
	}
}

func (s *mongodbScraper) recordLockAcquireWaitCounts(now pcommon.Timestamp, doc bson.M, dBName string, errs *scrapererror.ScrapeErrors) {
	mongo32, _ := version.NewVersion("3.2")
	if s.mongoVersion.LessThan(mongo32) {
		return
	}
	mongo42, _ := version.NewVersion("4.2")
	for lockTypeKey, lockTypeAttribute := range lockTypeMap {
		for lockModeKey, lockModeAttribute := range lockModeMap {
			// Continue if the lock type is not supported by current server's MongoDB version
			if s.mongoVersion.LessThan(mongo42) && (lockTypeKey == "ParallelBatchWriterMode" || lockTypeKey == "ReplicationStateTransition") {
				continue
			}
			metricPath := []string{"locks", lockTypeKey, "acquireWaitCount", lockModeKey}
			metricName := "mongodb.lock.acquire.wait_count"
			metricAttributes := fmt.Sprintf("%s, %s, %s", dBName, lockTypeAttribute.String(), lockModeAttribute.String())
			val, err := collectMetric(doc, metricPath)
			// MongoDB only publishes this lock metric is it is available.
			// Do not raise error when key is not found
			if errors.Is(err, errKeyNotFound) {
				continue
			}
			if err != nil {
				errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, err))
				continue
			}
			s.mb.RecordMongodbLockAcquireWaitCountDataPoint(now, val, lockTypeAttribute, lockModeAttribute, dBName)
		}
	}
}

func (s *mongodbScraper) recordLockTimeAcquiringMicros(now pcommon.Timestamp, doc bson.M, dBName string, errs *scrapererror.ScrapeErrors) {
	mongo32, _ := version.NewVersion("3.2")
	if s.mongoVersion.LessThan(mongo32) {
		return
	}
	mongo42, _ := version.NewVersion("4.2")
	for lockTypeKey, lockTypeAttribute := range lockTypeMap {
		for lockModeKey, lockModeAttribute := range lockModeMap {
			// Continue if the lock type is not supported by current server's MongoDB version
			if s.mongoVersion.LessThan(mongo42) && (lockTypeKey == "ParallelBatchWriterMode" || lockTypeKey == "ReplicationStateTransition") {
				continue
			}
			metricPath := []string{"locks", lockTypeKey, "timeAcquiringMicros", lockModeKey}
			metricName := "mongodb.lock.acquire.time"
			metricAttributes := fmt.Sprintf("%s, %s, %s", dBName, lockTypeAttribute.String(), lockModeAttribute.String())
			val, err := collectMetric(doc, metricPath)
			// MongoDB only publishes this lock metric is it is available.
			// Do not raise error when key is not found
			if errors.Is(err, errKeyNotFound) {
				continue
			}
			if err != nil {
				errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, err))
				continue
			}
			s.mb.RecordMongodbLockAcquireTimeDataPoint(now, val, lockTypeAttribute, lockModeAttribute, dBName)
		}
	}
}

func (s *mongodbScraper) recordLockDeadlockCount(now pcommon.Timestamp, doc bson.M, dBName string, errs *scrapererror.ScrapeErrors) {
	mongo32, _ := version.NewVersion("3.2")
	if s.mongoVersion.LessThan(mongo32) {
		return
	}
	mongo42, _ := version.NewVersion("4.2")
	for lockTypeKey, lockTypeAttribute := range lockTypeMap {
		for lockModeKey, lockModeAttribute := range lockModeMap {
			// Continue if the lock type is not supported by current server's MongoDB version
			if s.mongoVersion.LessThan(mongo42) && (lockTypeKey == "ParallelBatchWriterMode" || lockTypeKey == "ReplicationStateTransition") {
				continue
			}
			metricPath := []string{"locks", lockTypeKey, "deadlockCount", lockModeKey}
			metricName := "mongodb.lock.deadlock.count"
			metricAttributes := fmt.Sprintf("%s, %s, %s", dBName, lockTypeAttribute.String(), lockModeAttribute.String())
			val, err := collectMetric(doc, metricPath)
			// MongoDB only publishes this lock metric is it is available.
			// Do not raise error when key is not found
			if errors.Is(err, errKeyNotFound) {
				continue
			}
			if err != nil {
				errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, err))
				continue
			}
			s.mb.RecordMongodbLockDeadlockCountDataPoint(now, val, lockTypeAttribute, lockModeAttribute, dBName)
		}
	}
}

// Replica Set and Oplog Stats
const (
	replicaSetMembersKey       = "members"
	replicaSetMemberDurableKey = "lastDurableWallTime"
	replicaSetMemberNameKey    = "name"
	replicaSetMemberOptimeKey  = "optimeDate"
	replicaSetMemberSelfKey    = "self"
	replicaSetMemberStateKey   = "state"
)

// replicaSetMemberStates maps every member state MongoDB reports to its attribute value. The
// numeric state is used rather than its string rendering, which MongoDB decorates for a member
// it cannot reach ("(not reachable/healthy)" rather than "DOWN").
var replicaSetMemberStates = map[int64]metadata.AttributeMongodbReplicaState{
	0:  metadata.AttributeMongodbReplicaStateStartup,
	1:  metadata.AttributeMongodbReplicaStatePrimary,
	2:  metadata.AttributeMongodbReplicaStateSecondary,
	3:  metadata.AttributeMongodbReplicaStateRecovering,
	5:  metadata.AttributeMongodbReplicaStateStartup2,
	6:  metadata.AttributeMongodbReplicaStateUnknown,
	7:  metadata.AttributeMongodbReplicaStateArbiter,
	8:  metadata.AttributeMongodbReplicaStateDown,
	9:  metadata.AttributeMongodbReplicaStateRollback,
	10: metadata.AttributeMongodbReplicaStateRemoved,
}

// replicaSetLag holds the replication lag of a single secondary, in seconds.
type replicaSetLag struct {
	member     string
	applied    float64
	durable    float64
	hasDurable bool
}

func (s *mongodbScraper) recordOplogUsage(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"storageStats", "size"}
	metricName := "mongodb.oplog.usage"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbOplogUsageDataPoint(now, val)
}

func (s *mongodbScraper) recordOplogLimit(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricPath := []string{"storageStats", "maxSize"}
	metricName := "mongodb.oplog.limit"
	val, err := collectMetric(doc, metricPath)
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbOplogLimitDataPoint(now, val)
}

// oplogWindowSeconds returns the time span the oplog covers. Only the seconds component of a
// BSON timestamp carries wall-clock meaning; the ordinal disambiguates entries within a second.
func oplogWindowSeconds(oldest, newest bson.Timestamp) float64 {
	return float64(newest.T) - float64(oldest.T)
}

func (s *mongodbScraper) recordOplogWindow(now pcommon.Timestamp, oldest, newest bson.Timestamp) {
	s.mb.RecordMongodbOplogWindowDataPoint(now, oplogWindowSeconds(oldest, newest))
}

// recordReplicaSetMemberCount emits a data point for every known state, so that a state no
// member is in is reported as zero rather than as a missing series.
func (s *mongodbScraper) recordReplicaSetMemberCount(now pcommon.Timestamp, members bson.A) {
	counts := make(map[metadata.AttributeMongodbReplicaState]int64, len(replicaSetMemberStates))
	for _, state := range replicaSetMemberStates {
		counts[state] = 0
	}
	for _, member := range members {
		if state, ok := replicaSetMemberStates[getInt64Value(member, replicaSetMemberStateKey)]; ok {
			counts[state]++
		}
	}
	for state, count := range counts {
		s.mb.RecordMongodbReplicaSetMemberCountDataPoint(now, count, state)
	}
}

// recordReplicaStatus emits a data point for every known state, valued 1 for the state
// the scraped instance is currently in and 0 for the rest, so each state is its own timeseries.
func (s *mongodbScraper) recordReplicaStatus(now pcommon.Timestamp, members bson.A, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.replica.status"
	member, ok := replicaSetSelf(members)
	if !ok {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, errKeyNotFound))
		return
	}
	current, ok := replicaSetMemberStates[getInt64Value(member, replicaSetMemberStateKey)]
	if !ok {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, errKeyNotFound))
		return
	}
	for _, state := range replicaSetMemberStates {
		var value int64
		if state == current {
			value = 1
		}
		s.mb.RecordMongodbReplicaStatusDataPoint(now, value, state)
	}
}

func (s *mongodbScraper) recordReplicaSetLag(now pcommon.Timestamp, lags []replicaSetLag) {
	for _, lag := range lags {
		s.mb.RecordMongodbReplicaSetLagDataPoint(now, lag.applied, lag.member, metadata.AttributeMongodbReplicaSetLagTypeApplied)
		if lag.hasDurable {
			s.mb.RecordMongodbReplicaSetLagDataPoint(now, lag.durable, lag.member, metadata.AttributeMongodbReplicaSetLagTypeDurable)
		}
	}
}

func (s *mongodbScraper) recordReplicaSetHeadroom(now pcommon.Timestamp, lags []replicaSetLag, oplogWindow float64) {
	for _, lag := range lags {
		s.mb.RecordMongodbReplicaSetHeadroomDataPoint(now, oplogWindow-lag.applied, lag.member)
	}
}

// reportsReplicaSetMemberCount reports whether this scraper records mongodb.replica_set.member.count.
// A scraper for one discovered member shares the replica set with the scrapers of the other
// members, and every member returns the same member list, so only the primary records the
// count. While a member sees no primary (an election, or the primary is down), it records the
// count too. While the collector cannot reach a primary that the members still see, no member
// records it. A scraper not created by cluster discovery always records it.
func (s *mongodbScraper) reportsReplicaSetMemberCount(members bson.A) bool {
	if !s.memberConnection {
		return true
	}
	if _, ok := replicaSetMemberInState(members, metadata.AttributeMongodbReplicaStatePrimary); !ok {
		return true
	}
	self, ok := replicaSetSelf(members)
	return ok && replicaSetMemberStates[getInt64Value(self, replicaSetMemberStateKey)] == metadata.AttributeMongodbReplicaStatePrimary
}

// replicaSetSelf returns the member the replica set status was read from.
func replicaSetSelf(members bson.A) (any, bool) {
	for _, member := range members {
		if getValue[bool](member, replicaSetMemberSelfKey) {
			return member, true
		}
	}
	return nil, false
}

// replicaSetLags returns how far behind the primary every secondary is. It is only meaningful
// on the primary, which is the only member holding an up-to-date view of the others' progress.
func replicaSetLags(members bson.A) []replicaSetLag {
	primary, ok := replicaSetMemberInState(members, metadata.AttributeMongodbReplicaStatePrimary)
	if !ok {
		return nil
	}
	primaryOptime, ok := replicaSetTimeMillis(primary, replicaSetMemberOptimeKey)
	if !ok {
		return nil
	}
	primaryDurable, primaryHasDurable := replicaSetTimeMillis(primary, replicaSetMemberDurableKey)

	var lags []replicaSetLag
	for _, member := range members {
		if replicaSetMemberStates[getInt64Value(member, replicaSetMemberStateKey)] != metadata.AttributeMongodbReplicaStateSecondary {
			continue
		}
		optime, ok := replicaSetTimeMillis(member, replicaSetMemberOptimeKey)
		if !ok {
			continue
		}
		lag := replicaSetLag{
			member:  getValue[string](member, replicaSetMemberNameKey),
			applied: float64(primaryOptime-optime) / 1000.0,
		}
		if durable, ok := replicaSetTimeMillis(member, replicaSetMemberDurableKey); ok && primaryHasDurable {
			lag.durable = float64(primaryDurable-durable) / 1000.0
			lag.hasDurable = true
		}
		lags = append(lags, lag)
	}
	return lags
}

func replicaSetMemberInState(members bson.A, state metadata.AttributeMongodbReplicaState) (any, bool) {
	for _, member := range members {
		if replicaSetMemberStates[getInt64Value(member, replicaSetMemberStateKey)] == state {
			return member, true
		}
	}
	return nil, false
}

// replicaSetTimeMillis returns the value of a BSON date field as milliseconds since the epoch.
func replicaSetTimeMillis(member any, key string) (int64, bool) {
	value, ok := lookup(member, key)
	if !ok {
		return 0, false
	}
	date, ok := value.(bson.DateTime)
	return int64(date), ok
}

// Index Stats
func (s *mongodbScraper) recordIndexAccess(now pcommon.Timestamp, documents []bson.M, dbName, collectionName string, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.index.access.count"
	var indexAccessTotal int64
	for _, doc := range documents {
		metricAttributes := fmt.Sprintf("%s, %s", dbName, collectionName)
		indexAccess, err := dig(doc, []string{"accesses", "ops"})
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, errors.New("could not find key for index access metric")))
			return
		}
		indexAccessValue, err := parseInt(indexAccess)
		if err != nil {
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, metricAttributes, err))
			return
		}
		indexAccessTotal += indexAccessValue
	}
	s.mb.RecordMongodbIndexAccessCountDataPoint(now, indexAccessTotal, collectionName, dbName)
}

// Top Stats
func (s *mongodbScraper) recordOperationTime(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.operation.time"
	collectionPathNames, err := digForCollectionPathNames(doc)
	if err != nil {
		errs.AddPartial(len(operationsMap), fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	operationTimeValues, err := aggregateOperationTimeValues(doc, collectionPathNames, operationsMap)
	if err != nil {
		errs.AddPartial(len(operationsMap), fmt.Errorf(collectMetricError, metricName, err))
		return
	}

	for operationName, metadataOperationName := range operationsMap {
		operationValue, ok := operationTimeValues[operationName]
		if !ok {
			err := errors.New("could not find key for operation name")
			errs.AddPartial(1, fmt.Errorf(collectMetricWithAttributes, metricName, operationName, err))
			continue
		}
		s.mb.RecordMongodbOperationTimeDataPoint(now, operationValue, metadataOperationName)
	}
}

func (s *mongodbScraper) recordQueryExecutorIndexKeysScanned(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.query_executor.index_key.scanned.count"
	val, err := collectMetric(doc, []string{"metrics", "queryExecutor", "scanned"})
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbQueryExecutorIndexKeyScannedCountDataPoint(now, val)
}

func (s *mongodbScraper) recordQueryExecutorDocumentsScanned(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.query_executor.document.scanned.count"
	val, err := collectMetric(doc, []string{"metrics", "queryExecutor", "scannedObjects"})
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbQueryExecutorDocumentScannedCountDataPoint(now, val)
}

func (s *mongodbScraper) recordQueryExecutorCollectionScans(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.query_executor.collection_scan.count"
	val, err := collectMetric(doc, []string{"metrics", "queryExecutor", "collectionScans", "total"})
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbQueryExecutorCollectionScanCountDataPoint(now, val)
}

// recordQueryExecutorNonTailableCollectionScans records the non-tailable subset of
// collectionScans as the server reports it. It is a separate metric rather than an attribute
// value of mongodb.query_executor.collection_scan.count because it is a subset of that total,
// and summing a subset next to its total double counts.
func (s *mongodbScraper) recordQueryExecutorNonTailableCollectionScans(now pcommon.Timestamp, doc bson.M, errs *scrapererror.ScrapeErrors) {
	metricName := "mongodb.query_executor.collection_scan.non_tailable.count"
	val, err := collectMetric(doc, []string{"metrics", "queryExecutor", "collectionScans", "nonTailable"})
	if err != nil {
		errs.AddPartial(1, fmt.Errorf(collectMetricError, metricName, err))
		return
	}
	s.mb.RecordMongodbQueryExecutorCollectionScanNonTailableCountDataPoint(now, val)
}

func aggregateOperationTimeValues(document bson.M, collectionPathNames []string, operationMap map[string]metadata.AttributeOperation) (map[string]int64, error) {
	operationTotals := map[string]int64{}
	for _, collectionPathName := range collectionPathNames {
		for operationName := range operationMap {
			value, err := getOperationTimeValues(document, collectionPathName, operationName)
			if err != nil {
				return nil, err
			}
			operationTotals[operationName] += value
		}
	}
	return operationTotals, nil
}

func getOperationTimeValues(document bson.M, collectionPathName, operation string) (int64, error) {
	rawValue, err := dig(document, []string{"totals", collectionPathName, operation, "time"})
	if err != nil {
		return 0, err
	}
	return parseInt(rawValue)
}

func digForCollectionPathNames(document bson.M) ([]string, error) {
	docTotals, err := dig(document, []string{"totals"})
	if err != nil {
		return nil, err
	}
	docTotalsMap, ok := docTotals.(bson.D)
	if !ok {
		return nil, fmt.Errorf("expected bson.D, got %T", docTotals)
	}

	var collectionPathNames []string
	for _, v := range docTotalsMap {
		if v.Key != "note" {
			collectionPathNames = append(collectionPathNames, v.Key)
		}
	}
	return collectionPathNames, nil
}

func collectMetric(document bson.M, path []string) (int64, error) {
	metric, err := dig(document, path)
	if err != nil {
		return 0, err
	}
	return parseInt(metric)
}

func dig(document bson.M, path []string) (any, error) {
	if len(path) == 0 {
		return nil, errKeyNotFound
	}
	curItem, remainingPath := path[0], path[1:] // #nosec G602 -- len==0 is returned above
	value := document[curItem]
	if value == nil {
		return 0, errKeyNotFound
	}
	if len(remainingPath) == 0 {
		return value, nil
	}
	if value, ok := value.(bson.M); ok {
		return dig(value, remainingPath)
	}
	if value, ok := value.(bson.D); ok {
		return digBsonD(value, remainingPath)
	}
	return nil, fmt.Errorf("expected bson.M, got %T", value)
}

func digBsonD(value bson.D, remainingPath []string) (any, error) {
	if len(remainingPath) == 0 {
		return value, nil
	}
	curItem, remainingPath := remainingPath[0], remainingPath[1:] // #nosec G602 -- len==0 is returned above
	for _, v := range value {
		if v.Key == curItem {
			if len(remainingPath) == 0 {
				return v.Value, nil
			}
			if value, ok := v.Value.(bson.D); ok {
				return digBsonD(value, remainingPath)
			}
			if value, ok := v.Value.(bson.M); ok {
				return dig(value, remainingPath)
			}
			return nil, fmt.Errorf("expected bson.M or bson.D, got %T", v.Value)
		}
	}
	return nil, errKeyNotFound
}

func parseInt(val any) (int64, error) {
	switch v := val.(type) {
	case int:
		return int64(v), nil
	case int32:
		return int64(v), nil
	case int64:
		return v, nil
	case float64:
		return int64(v), nil
	default:
		return 0, fmt.Errorf("could not parse value as int: %v", reflect.TypeOf(val))
	}
}
