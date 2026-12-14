// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrsqlserverreceiver

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/newrelic-forks/opentelemetry-collector-contrib/internal/nrcommon/sqlnormalizer"
	sqlquery "github.com/newrelic-forks/opentelemetry-collector-contrib/internal/nrsqlquery"
	"github.com/newrelic-forks/opentelemetry-collector-contrib/receiver/nrsqlserverreceiver/internal/metadata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
)

func configureAllScraperMetricsAndEvents(cfg *Config, enabled bool) {
	// Some of these metrics are enabled by default, but it's still helpful to include
	// in the case of using a config that may have previously disabled a metric.
	cfg.Metrics.SqlserverAvailabilityGroupDatabaseReplicaQueueRate.Enabled = enabled
	cfg.Metrics.SqlserverAvailabilityGroupDatabaseReplicaQueueSize.Enabled = enabled
	cfg.Metrics.SqlserverAvailabilityGroupDatabaseReplicaSecondaryLag.Enabled = enabled
	cfg.Metrics.SqlserverBatchRequestRate.Enabled = enabled
	cfg.Metrics.SqlserverBatchSQLCompilationRate.Enabled = enabled
	cfg.Metrics.SqlserverBatchSQLRecompilationRate.Enabled = enabled
	cfg.Metrics.SqlserverCPUUtilization.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseBackupOrRestoreRate.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseCount.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseExecutionErrors.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseFileSize.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseFullScanRate.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseIo.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseLatency.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseOperations.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseTempdbSpace.Enabled = enabled
	cfg.Metrics.SqlserverDatabaseTempdbVersionStoreSize.Enabled = enabled
	cfg.Metrics.SqlserverTempdbAllocationWaitersCount.Enabled = enabled
	cfg.Metrics.SqlserverDeadlockRate.Enabled = enabled
	cfg.Metrics.SqlserverDiskIo.Enabled = enabled
	cfg.Metrics.SqlserverDiskOperations.Enabled = enabled
	cfg.Metrics.SqlserverHostMemoryLimit.Enabled = enabled
	cfg.Metrics.SqlserverHostMemoryUsage.Enabled = enabled
	cfg.Metrics.SqlserverIndexSearchRate.Enabled = enabled
	cfg.Metrics.SqlserverLatchSuperlatchCount.Enabled = enabled
	cfg.Metrics.SqlserverLatchSuperlatchTransitionRate.Enabled = enabled
	cfg.Metrics.SqlserverLatchWaitRate.Enabled = enabled
	cfg.Metrics.SqlserverLatchWaitTimeAvg.Enabled = enabled
	cfg.Metrics.SqlserverLatchWaitTimeTotal.Enabled = enabled
	cfg.Metrics.SqlserverLockTimeoutRate.Enabled = enabled
	cfg.Metrics.SqlserverLockWaitCount.Enabled = enabled
	cfg.Metrics.SqlserverLockWaitRate.Enabled = enabled
	cfg.Metrics.SqlserverLockWaitTimeAvg.Enabled = enabled
	cfg.Metrics.SqlserverLoginRate.Enabled = enabled
	cfg.Metrics.SqlserverLogoutRate.Enabled = enabled
	cfg.Metrics.SqlserverMemoryArea.Enabled = enabled
	cfg.Metrics.SqlserverMemoryCacheObjectCount.Enabled = enabled
	cfg.Metrics.SqlserverMemoryGrantsPendingCount.Enabled = enabled
	cfg.Metrics.SqlserverMemoryPageCount.Enabled = enabled
	cfg.Metrics.SqlserverMemoryUsage.Enabled = enabled
	cfg.Metrics.SqlserverOsWaitDuration.Enabled = enabled
	cfg.Metrics.SqlserverPageBufferCacheFreeListStallsRate.Enabled = enabled
	cfg.Metrics.SqlserverPageBufferCacheHitRatio.Enabled = enabled
	cfg.Metrics.SqlserverPageCheckpointFlushRate.Enabled = enabled
	cfg.Metrics.SqlserverPageLazyWriteRate.Enabled = enabled
	cfg.Metrics.SqlserverPageLifeExpectancy.Enabled = enabled
	cfg.Metrics.SqlserverPageLookupRate.Enabled = enabled
	cfg.Metrics.SqlserverPageOperationRate.Enabled = enabled
	cfg.Metrics.SqlserverPageSplitRate.Enabled = enabled
	cfg.Metrics.SqlserverProcessesBlocked.Enabled = enabled
	cfg.Metrics.SqlserverReplicaDataRate.Enabled = enabled
	cfg.Metrics.SqlserverResourcePoolDiskOperations.Enabled = enabled
	cfg.Metrics.SqlserverResourcePoolDiskThrottledReadRate.Enabled = enabled
	cfg.Metrics.SqlserverResourcePoolDiskThrottledWriteRate.Enabled = enabled
	cfg.Metrics.SqlserverAttentionRate.Enabled = enabled
	cfg.Metrics.SqlserverParameterizationRate.Enabled = enabled
	cfg.Metrics.SqlserverPlanExecutionRate.Enabled = enabled
	cfg.Metrics.SqlserverRecompilationRatio.Enabled = enabled
	cfg.Metrics.SqlserverTableCount.Enabled = enabled
	cfg.Metrics.SqlserverTransactionDelay.Enabled = enabled
	cfg.Metrics.SqlserverTransactionLogFlushDataRate.Enabled = enabled
	cfg.Metrics.SqlserverTransactionLogFlushRate.Enabled = enabled
	cfg.Metrics.SqlserverTransactionLogFlushWaitRate.Enabled = enabled
	cfg.Metrics.SqlserverTransactionLogGrowthCount.Enabled = enabled
	cfg.Metrics.SqlserverTransactionLogShrinkCount.Enabled = enabled
	cfg.Metrics.SqlserverTransactionLogUsage.Enabled = enabled
	cfg.Metrics.SqlserverTransactionMirrorWriteRate.Enabled = enabled
	cfg.Metrics.SqlserverTransactionRate.Enabled = enabled
	cfg.Metrics.SqlserverTransactionWriteRate.Enabled = enabled
	cfg.Metrics.SqlserverUserConnectionCount.Enabled = enabled

	cfg.Events.DbServerTopQuery.Enabled = enabled
	cfg.Events.DbServerQuerySample.Enabled = enabled
	cfg.Events.DbServerQueryPlan.Enabled = enabled
	cfg.Metrics.SqlserverCPUCount.Enabled = enabled
	cfg.Metrics.SqlserverComputerUptime.Enabled = enabled
	// cfg.TopQueryCollection.Enabled = enabled
	// cfg.QuerySample.Enabled = enabled
}

func enableSQLServerResourceAttributesForTests(resourceAttributes *metadata.ResourceAttributesConfig) {
	resourceAttributes.SqlserverComputerName.Enabled = true
	resourceAttributes.SqlserverInstanceName.Enabled = true
	resourceAttributes.ServerAddress.Enabled = true
	resourceAttributes.ServerPort.Enabled = true
	resourceAttributes.ServiceName.Enabled = true
	resourceAttributes.ServiceNamespace.Enabled = true
}

func TestEmptyScrape(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverInstanceName.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.ServerPort.Enabled = true
	assert.NoError(t, cfg.Validate())

	// Ensure there aren't any scrapers when all metrics are disabled.
	// Disable all metrics manually that are enabled by default
	configureAllScraperMetricsAndEvents(cfg, false)

	scrapers, _ := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.Empty(t, scrapers)
}

func TestSuccessfulScrape(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverInstanceName.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.ServiceName.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.ServiceNamespace.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.ServiceName.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.ServiceNamespace.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, true)

	scrapers, provider := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotEmpty(t, scrapers)
	// The receiver owns the shared pool; close it once the test is done.
	t.Cleanup(func() { assert.NoError(t, provider.close()) })

	for _, scraper := range scrapers {
		err := scraper.Start(t.Context(), componenttest.NewNopHost())
		assert.NoError(t, err)
		defer assert.NoError(t, scraper.Shutdown(t.Context()))

		if scraper.sqlQuery == getSQLServerPerformanceCounterQuery(scraper.config.InstanceName) {
			scrapeTimes := []time.Time{
				time.Unix(100, 0),
				time.Unix(101, 0),
			}
			timeCall := 0
			scraper.now = func() time.Time {
				now := scrapeTimes[timeCall]
				timeCall++
				return now
			}

			queryCall := 0
			scraper.client = queryRowsFuncClient{
				queryRowsFunc: func(context.Context, ...any) ([]sqlquery.StringMap, error) {
					rows, readErr := readFile("perfCounterQueryData.txt")
					if readErr != nil {
						return nil, readErr
					}

					if queryCall == 0 {
						for _, row := range rows {
							if isPerformanceCounterRate(row["counter_type"], row["counter"]) {
								row["value"] = "0"
								row["raw_value"] = "0"
							}
						}
					}
					queryCall++
					return rows, nil
				},
			}

			_, scrapeErr := scraper.ScrapeMetrics(t.Context())
			assert.NoError(t, scrapeErr)
		}

		scraper.client = mockClient{
			instanceName:        scraper.config.InstanceName,
			SQL:                 scraper.sqlQuery,
			maxQuerySampleCount: 1000,
			lookbackTime:        20,
		}

		actualMetrics, err := scraper.ScrapeMetrics(t.Context())
		assert.NoError(t, err)
		var expectedFile string
		switch scraper.sqlQuery {
		case getSQLServerAvailabilityGroupQuery(scraper.config.InstanceName):
			expectedFile = filepath.Join("testdata", "expectedAvailabilityGroupMetrics.yaml")
		case getSQLServerDatabaseIOQuery(scraper.config.InstanceName):
			expectedFile = filepath.Join("testdata", "expectedDatabaseIO.yaml")
		case getSQLServerPerformanceCounterQuery(scraper.config.InstanceName):
			expectedFile = filepath.Join("testdata", "expectedPerfCounters.yaml")
		case getSQLServerPropertiesQuery(scraper.config.InstanceName):
			expectedFile = filepath.Join("testdata", "expectedProperties.yaml")
		case getSQLServerWaitStatsQuery(scraper.config.InstanceName):
			expectedFile = filepath.Join("testdata", "expectedWaitStats.yaml")
		case getSQLServerDatabaseSizeQuery(scraper.config.InstanceName):
			expectedFile = filepath.Join("testdata", "expectedDatabaseSize.yaml")
		case getSQLServerCPUMemoryQuery(scraper.config.InstanceName):
			expectedFile = filepath.Join("testdata", "expectedCPUMemory.yaml")
		case getSQLServerDiskIOQuery(scraper.config.InstanceName):
			expectedFile = filepath.Join("testdata", "expectedDiskIO.yaml")
		case getSQLServerTempDBSpaceQuery():
			expectedFile = filepath.Join("testdata", "expectedTempDB.yaml")
		case getSQLServerTempDBContentionQuery():
			expectedFile = filepath.Join("testdata", "expectedTempDBContention.yaml")
		}

		// Uncomment line below to re-generate expected metrics.
		// golden.WriteMetrics(t, expectedFile, actualMetrics)
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		assert.NoError(t, err)

		assert.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
			pmetrictest.IgnoreMetricDataPointsOrder(),
			pmetrictest.IgnoreStartTimestamp(),
			pmetrictest.IgnoreTimestamp(),
			pmetrictest.IgnoreResourceMetricsOrder()), expectedFile)
	}
}

func TestScrapeInvalidQuery(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverInstanceName.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.ServerPort.Enabled = true

	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, true)
	scrapers, provider := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)
	// The receiver owns the shared pool; close it once the test is done.
	t.Cleanup(func() { assert.NoError(t, provider.close()) })

	for _, scraper := range scrapers {
		err := scraper.Start(t.Context(), componenttest.NewNopHost())
		assert.NoError(t, err)
		defer assert.NoError(t, scraper.Shutdown(t.Context()))

		scraper.client = mockClient{
			instanceName: scraper.config.InstanceName,
			SQL:          "Invalid SQL query",
		}

		actualMetrics, err := scraper.ScrapeMetrics(t.Context())
		assert.Error(t, err)
		assert.Empty(t, actualMetrics)
	}
}

func TestScrapeCacheAndDiff(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverInstanceName.Enabled = true
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)

	cfg.Events.DbServerTopQuery.Enabled = true
	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)

	scraper := scrapers[0]
	cached, val := scraper.cacheAndDiff("query_hash", "query_plan_hash", "procedure_id", "column", -1)
	assert.False(t, cached)
	assert.Equal(t, int64(0), val)

	cached, val = scraper.cacheAndDiff("query_hash", "query_plan_hash", "procedure_id", "column", 1)
	assert.False(t, cached)
	assert.Equal(t, int64(1), val)

	cached, val = scraper.cacheAndDiff("query_hash", "query_plan_hash", "procedure_id", "column", 1)
	assert.True(t, cached)
	assert.Equal(t, int64(0), val)

	cached, val = scraper.cacheAndDiff("query_hash", "query_plan_hash", "procedure_id", "column", 3)
	assert.True(t, cached)
	assert.Equal(t, int64(2), val)
}

func TestSortRows(t *testing.T) {
	assert.Equal(t, []sqlquery.StringMap{}, sortRows(nil, nil, 0))
	assert.Equal(t, []sqlquery.StringMap{}, sortRows([]sqlquery.StringMap{}, []int64{}, 0))
	assert.Equal(t, []sqlquery.StringMap{}, sortRows([]sqlquery.StringMap{
		{"column": "1"},
	}, []int64{1, 2}, 1))
	assert.Equal(
		t,
		[]sqlquery.StringMap{{"ghi": "56"}, {"def": "34"}, {"abc": "12"}},
		sortRows([]sqlquery.StringMap{{"abc": "12"}, {"ghi": "56"}, {"def": "34"}}, []int64{1, 2, 2}, 3),
	)

	assert.Equal(
		t,
		[]sqlquery.StringMap{{"ghi": "56"}, {"def": "34"}},
		sortRows([]sqlquery.StringMap{{"abc": "12"}, {"ghi": "56"}, {"def": "34"}}, []int64{1, 2, 2}, 2),
	)

	assert.Equal(
		t,
		[]sqlquery.StringMap{{"ghi": "56"}},
		sortRows([]sqlquery.StringMap{{"abc": "12"}, {"ghi": "56"}, {"def": "34"}}, []int64{1, 2, 2}, 1),
	)

	weights := make([]int64, 50)

	for i := range weights {
		weights[i] = rand.Int64()
	}

	var rows []sqlquery.StringMap
	for _, v := range weights {
		rows = append(rows, sqlquery.StringMap{"column": strconv.FormatInt(v, 10)})
	}

	rows = sortRows(rows, weights, uint(len(weights)))
	sort.Slice(weights, func(i, j int) bool {
		return weights[i] > weights[j]
	})

	for i, v := range weights {
		expected := v
		actual, err := strconv.ParseInt(rows[i]["column"], 10, 64)
		assert.NoError(t, err)
		assert.Equal(t, expected, actual)
	}
}

var (
	_ sqlquery.DbClient = (*mockClient)(nil)
	_ sqlquery.DbClient = (*mockMultiStatementProcClient)(nil)
)

type mockClient struct {
	SQL                 string
	instanceName        string
	maxQuerySampleCount uint
	lookbackTime        uint
	topQueryCount       uint
	maxRowsPerQuery     uint64
	// procedureFixtureFile, when set, overrides the fixture returned for the stored
	// top procedure query.
	procedureFixtureFile string
}

type mockInvalidClient struct {
	mockClient
}

// mockEmptyResultClient returns no rows for every query, so a scrape records nothing.
type mockEmptyResultClient struct{}

func (mockEmptyResultClient) QueryRows(context.Context, ...any) ([]sqlquery.StringMap, error) {
	return nil, nil
}

type mockMultiStatementProcClient struct {
	mockClient
}

func readFile(fname string) ([]sqlquery.StringMap, error) {
	file, err := os.ReadFile(filepath.Join("testdata", fname))
	if err != nil {
		return nil, err
	}

	var metrics []sqlquery.StringMap
	err = json.Unmarshal(file, &metrics)
	if err != nil {
		return nil, err
	}

	return metrics, nil
}

func TestParseWaitResource(t *testing.T) {
	testCases := map[string]struct {
		input        string
		expectedType string
		expectedID   string
	}{
		"empty": {
			input:        "",
			expectedType: "",
			expectedID:   "",
		},
		"invalid": {
			input:        "not-a-wait-resource",
			expectedType: "",
			expectedID:   "",
		},
		"key": {
			input:        "KEY: 5:72057594043359232 (abc)",
			expectedType: "KEY",
			expectedID:   "72057594043359232",
		},
		"page": {
			input:        "PAGE: 7:1:232",
			expectedType: "PAGE",
			expectedID:   "1:232",
		},
		"rid": {
			input:        "RID: 7:1:232:3",
			expectedType: "RID",
			expectedID:   "1:232:3",
		},
		"object": {
			input:        "OBJECT: 9:245575913:0",
			expectedType: "OBJECT",
			expectedID:   "245575913:0",
		},
		"database": {
			input:        "DATABASE: 5",
			expectedType: "DATABASE",
			expectedID:   "5",
		},
		"file": {
			input:        "FILE: 5:2",
			expectedType: "FILE",
			expectedID:   "2",
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			resourceType, resourceID := parseWaitResource(tc.input)
			assert.Equal(t, tc.expectedType, resourceType)
			assert.Equal(t, tc.expectedID, resourceID)
		})
	}
}

func (mc mockClient) QueryRows(context.Context, ...any) ([]sqlquery.StringMap, error) {
	var queryResults []sqlquery.StringMap
	var err error

	switch mc.SQL {
	case getSQLServerAvailabilityGroupQuery(mc.instanceName):
		queryResults, err = readFile("availabilityGroupQueryData.txt")
	case getSQLServerDatabaseIOQuery(mc.instanceName):
		queryResults, err = readFile("database_io_scraped_data.txt")
	case getSQLServerPerformanceCounterQuery(mc.instanceName):
		queryResults, err = readFile("perfCounterQueryData.txt")
	case getSQLServerPropertiesQuery(mc.instanceName):
		queryResults, err = readFile("propertyQueryData.txt")
	case getSQLServerWaitStatsQuery(mc.instanceName):
		queryResults, err = readFile("waitStatsQueryData.txt")
	case getSQLServerQueryTextAndPlanQuery():
		queryResults, err = readFile("queryTextAndPlanQueryData.txt")
	case getSQLServerQuerySamplesQuery():
		queryResults, err = readFile("recordDatabaseSampleQueryData.txt")
	case getSQLServerDatabaseSizeQuery(mc.instanceName):
		queryResults, err = readFile("database_size_scraped_data.txt")
	case getSQLServerCPUMemoryQuery(mc.instanceName):
		queryResults, err = readFile("cpuMemoryQueryData.txt")
	case getSQLServerDiskIOQuery(mc.instanceName):
		queryResults, err = readFile("diskIOQueryData.txt")
	case getSQLServerWorkerThreadsQuery(mc.instanceName):
		queryResults, err = readFile("workerThreadsQueryData.txt")
	case getSQLServerTempDBSpaceQuery():
		queryResults, err = readFile("tempDBQueryData.txt")
	case getSQLServerTempDBContentionQuery():
		queryResults, err = readFile("tempDBContentionQueryData.txt")
	case getSQLServerTopProcedureQuery(mc.instanceName):
		fixture := "topProcedureQueryData.txt"
		if mc.procedureFixtureFile != "" {
			fixture = mc.procedureFixtureFile
		}
		queryResults, err = readFile(fixture)
	default:
		return nil, errors.New("No valid query found")
	}

	if err != nil {
		return nil, err
	}
	return queryResults, nil
}

func (mc mockInvalidClient) QueryRows(context.Context, ...any) ([]sqlquery.StringMap, error) {
	var queryResults []sqlquery.StringMap
	var err error

	switch mc.SQL {
	case getSQLServerQuerySamplesQuery():
		queryResults, err = readFile("recordInvalidDatabaseSampleQueryData.txt")
	case getSQLServerQueryTextAndPlanQuery():
		queryResults, err = readFile("queryTextAndPlanQueryInvalidData.txt")
	default:
		return nil, errors.New("No valid query found")
	}

	if err != nil {
		return nil, err
	}
	return queryResults, nil
}

func (mc mockMultiStatementProcClient) QueryRows(context.Context, ...any) ([]sqlquery.StringMap, error) {
	switch mc.SQL {
	case getSQLServerQueryTextAndPlanQuery():
		return readFile("queryTextAndPlanMultiStatementProcData.txt")
	default:
		return nil, errors.New("No valid query found")
	}
}

func TestQueryTextAndPlanQueryMetricsShouldBeCachedSinceFirstCollection(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)

	scraper := scrapers[0]
	assert.NotNil(t, scraper.cache)

	const totalElapsedTime = "total_elapsed_time"
	const rowsReturned = "total_rows"
	const totalWorkerTime = "total_worker_time"
	const logicalReads = "total_logical_reads"
	const physicalReads = "total_physical_reads"
	const executionCount = "execution_count"
	const totalGrant = "total_grant_kb"
	const procedureExecutionCount = "procedure_execution_count"

	scraper.client = mockClient{
		instanceName:        scraper.config.InstanceName,
		SQL:                 scraper.sqlQuery,
		maxQuerySampleCount: 1000,
		lookbackTime:        20,
		topQueryCount:       200,
	}

	_, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)

	expectedFile := filepath.Join("testdata", "expectedQueryTextAndPlanQuery.yaml")
	expectedLogs, _ := golden.ReadLogs(expectedFile)

	queryHash, _ := expectedLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Get("sqlserver.query_hash")
	planHash, _ := expectedLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Get("sqlserver.query_plan_hash")
	keyPrefix := queryHash.Str() + "-" + planHash.Str()

	tetValue, ok := scraper.cache.Get(keyPrefix + "-" + totalElapsedTime)
	assert.True(t, ok, "Expected to find elapsed time in cache right after the first collection")
	assert.Equal(t, 3846, int(tetValue))

	rtValue, ok := scraper.cache.Get(keyPrefix + "-" + rowsReturned)
	assert.True(t, ok, "Expected to find rowsReturned in cache right after the first collection")
	assert.Equal(t, 2, int(rtValue))

	twtValue, ok := scraper.cache.Get(keyPrefix + "-" + totalWorkerTime)
	assert.True(t, ok, "Expected to find totalWorkerTime in cache right after the first collection")
	assert.Equal(t, 3845, int(twtValue))

	lrValue, ok := scraper.cache.Get(keyPrefix + "-" + logicalReads)
	assert.True(t, ok, "Expected to find logicalReads in cache right after the first collection")
	assert.Equal(t, 3, int(lrValue))

	prValue, ok := scraper.cache.Get(keyPrefix + "-" + physicalReads)
	assert.True(t, ok, "Expected to find physicalReads in cache right after the first collection")
	assert.Equal(t, 5, int(prValue))

	ecValue, ok := scraper.cache.Get(keyPrefix + "-" + executionCount)
	assert.True(t, ok, "Expected to find executionCount in cache right after the first collection")
	assert.Equal(t, 6, int(ecValue))

	tgValue, ok := scraper.cache.Get(keyPrefix + "-" + totalGrant)
	assert.True(t, ok, "Expected to find totalGrant in cache right after the first collection")
	assert.Equal(t, 3096, int(tgValue))

	pecValue, ok := scraper.cache.Get(keyPrefix + "-" + procedureExecutionCount)
	assert.True(t, ok, "Expected to find procedureExecutionCount in cache right after the first collection")
	assert.Equal(t, 0, int(pecValue))
}

func TestQueryTextAndPlanQuery(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)

	scraper := scrapers[0]
	assert.NotNil(t, scraper.cache)

	const totalElapsedTime = "total_elapsed_time"
	const rowsReturned = "total_rows"
	const totalWorkerTime = "total_worker_time"
	const logicalReads = "total_logical_reads"
	const logicalWrites = "total_logical_writes"
	const physicalReads = "total_physical_reads"
	const executionCount = "execution_count"
	const totalGrant = "total_grant_kb"
	const procedureExecutionCount = "procedure_execution_count"

	queryHash := hex.EncodeToString([]byte("0x37849E874171E3F3"))
	queryPlanHash := hex.EncodeToString([]byte("0xD3112909429A1B50"))
	procedureID := "0"
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalElapsedTime, 846)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, rowsReturned, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalWrites, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, physicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, executionCount, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalWorkerTime, 845)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalGrant, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, procedureExecutionCount, 0)

	scraper.client = mockClient{
		instanceName:        scraper.config.InstanceName,
		SQL:                 scraper.sqlQuery,
		maxQuerySampleCount: 1000,
		lookbackTime:        20,
		topQueryCount:       200,
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)

	expectedFile := filepath.Join("testdata", "expectedQueryTextAndPlanQuery.yaml")

	// Uncomment line below to re-generate expected logs.
	// golden.WriteLogs(t, expectedFile, actualLogs)
	expectedLogs, _ := golden.ReadLogs(expectedFile)
	errs := plogtest.CompareLogs(expectedLogs, actualLogs, plogtest.IgnoreTimestamp())
	assert.Equal(t, "db.server.top_query", actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).EventName())
	assert.NoError(t, errs)
}

func TestQueryTextAndPlanQueryDbServerQueryPlanEvent(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopQuery.Enabled = true
	cfg.Events.DbServerQueryPlan.Enabled = true
	cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)

	scraper := scrapers[0]
	assert.NotNil(t, scraper.cache)

	const totalElapsedTime = "total_elapsed_time"
	const rowsReturned = "total_rows"
	const totalWorkerTime = "total_worker_time"
	const logicalReads = "total_logical_reads"
	const logicalWrites = "total_logical_writes"
	const physicalReads = "total_physical_reads"
	const executionCount = "execution_count"
	const totalGrant = "total_grant_kb"
	const procedureExecutionCount = "procedure_execution_count"

	queryHash := hex.EncodeToString([]byte("0x37849E874171E3F3"))
	queryPlanHash := hex.EncodeToString([]byte("0xD3112909429A1B50"))
	procedureID := "0"
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalElapsedTime, 846)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, rowsReturned, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalWrites, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, physicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, executionCount, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalWorkerTime, 845)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalGrant, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, procedureExecutionCount, 0)

	scraper.client = mockClient{
		instanceName:        scraper.config.InstanceName,
		SQL:                 scraper.sqlQuery,
		maxQuerySampleCount: 1000,
		lookbackTime:        20,
		topQueryCount:       200,
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)

	logRecords := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	assert.Equal(t, 2, logRecords.Len())

	var topQueryRecord, queryPlanRecord plog.LogRecord
	for i := 0; i < logRecords.Len(); i++ {
		switch logRecords.At(i).EventName() {
		case "db.server.top_query":
			topQueryRecord = logRecords.At(i)
		case "db.server.query_plan":
			queryPlanRecord = logRecords.At(i)
		}
	}

	_, hasQueryPlanOnTopQuery := topQueryRecord.Attributes().Get("sqlserver.query_plan")
	assert.False(t, hasQueryPlanOnTopQuery, "with db.server.query_plan enabled, the plan moves off db.server.top_query and onto the dedicated event")

	queryHashAttr, ok := queryPlanRecord.Attributes().Get("sqlserver.query_hash")
	assert.True(t, ok)
	assert.Equal(t, queryHash, queryHashAttr.Str())

	queryPlanHashAttr, ok := queryPlanRecord.Attributes().Get("sqlserver.query_plan_hash")
	assert.True(t, ok)
	assert.Equal(t, queryPlanHash, queryPlanHashAttr.Str())

	queryPlanAttr, ok := queryPlanRecord.Attributes().Get("sqlserver.query_plan")
	assert.True(t, ok)
	assert.NotEmpty(t, queryPlanAttr.Str())

	// db.system.name and db.namespace identify the engine and the database on the other three log
	// events, so a consumer filtering or routing on either must not lose plan records.
	dbSystemNameAttr, ok := queryPlanRecord.Attributes().Get("db.system.name")
	assert.True(t, ok)
	assert.Equal(t, "microsoft.sql_server", dbSystemNameAttr.Str())

	dbNamespaceOnQueryPlan, ok := queryPlanRecord.Attributes().Get("db.namespace")
	require.True(t, ok)
	dbNamespaceOnTopQuery, ok := topQueryRecord.Attributes().Get("db.namespace")
	require.True(t, ok)
	// Both records describe the same statement, so they have to agree on the database.
	assert.Equal(t, dbNamespaceOnTopQuery.Str(), dbNamespaceOnQueryPlan.Str())
	assert.NotEmpty(t, dbNamespaceOnQueryPlan.Str())
}

// TestQueryTextAndPlanQueryDbServerQueryPlanEventDisabled covers the default configuration, where
// db.server.query_plan is off and db.server.top_query keeps carrying the plan as it always has.
func TestQueryTextAndPlanQueryDbServerQueryPlanEventDisabled(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopQuery.Enabled = true
	cfg.Events.DbServerQueryPlan.Enabled = false
	cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)

	scraper := scrapers[0]
	assert.NotNil(t, scraper.cache)

	const totalElapsedTime = "total_elapsed_time"
	const rowsReturned = "total_rows"
	const totalWorkerTime = "total_worker_time"
	const logicalReads = "total_logical_reads"
	const logicalWrites = "total_logical_writes"
	const physicalReads = "total_physical_reads"
	const executionCount = "execution_count"
	const totalGrant = "total_grant_kb"
	const procedureExecutionCount = "procedure_execution_count"

	queryHash := hex.EncodeToString([]byte("0x37849E874171E3F3"))
	queryPlanHash := hex.EncodeToString([]byte("0xD3112909429A1B50"))
	procedureID := "0"
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalElapsedTime, 846)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, rowsReturned, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalWrites, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, physicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, executionCount, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalWorkerTime, 845)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalGrant, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, procedureExecutionCount, 0)

	scraper.client = mockClient{
		instanceName:        scraper.config.InstanceName,
		SQL:                 scraper.sqlQuery,
		maxQuerySampleCount: 1000,
		lookbackTime:        20,
		topQueryCount:       200,
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)

	logRecords := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	assert.Equal(t, 1, logRecords.Len(), "only db.server.top_query is emitted while db.server.query_plan is disabled")

	topQueryRecord := logRecords.At(0)
	assert.Equal(t, "db.server.top_query", topQueryRecord.EventName())

	queryPlanAttr, ok := topQueryRecord.Attributes().Get("sqlserver.query_plan")
	assert.True(t, ok, "db.server.top_query keeps carrying the plan by default")
	assert.NotEmpty(t, queryPlanAttr.Str())
}

// TestQueryTextAndPlanQueryDbServerQueryPlanEventNoRows covers a scrape that records nothing, which
// emits no resource at all. db.server.query_plan is enabled, so the plan removal still runs and has
// to cope with empty logs.
func TestQueryTextAndPlanQueryDbServerQueryPlanEventNoRows(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopQuery.Enabled = true
	cfg.Events.DbServerQueryPlan.Enabled = true
	cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)

	scraper := scrapers[0]
	scraper.client = mockEmptyResultClient{}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, 0, actualLogs.ResourceLogs().Len())
}

func TestInvalidQueryTextAndPlanQuery(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopQuery.Enabled = true

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)

	scraper := scrapers[0]
	assert.NotNil(t, scraper.cache)

	const totalElapsedTime = "total_elapsed_time"
	const rowsReturned = "total_rows"
	const totalWorkerTime = "total_worker_time"
	const logicalReads = "total_logical_reads"
	const logicalWrites = "total_logical_writes"
	const physicalReads = "total_physical_reads"
	const executionCount = "execution_count"
	const totalGrant = "total_grant_kb"
	const procedureExecutionCount = "procedure_execution_count"

	queryHash := hex.EncodeToString([]byte("0x37849E874171E3F3"))
	queryPlanHash := hex.EncodeToString([]byte("0xD3112909429A1B50"))
	procedureID := "0"
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalElapsedTime, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, rowsReturned, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalWrites, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, physicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, executionCount, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalWorkerTime, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalGrant, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, procedureExecutionCount, 0)

	scraper.client = mockInvalidClient{
		mockClient: mockClient{
			instanceName:        scraper.config.InstanceName,
			SQL:                 scraper.sqlQuery,
			maxQuerySampleCount: 1000,
			lookbackTime:        20,
		},
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.Error(t, err)

	assert.Zero(t, actualLogs.LogRecordCount(), "If the metrics does not hold meaningful values then those records need not be exported by the receiver")
}

func TestRecordDatabaseSampleQuery(t *testing.T) {
	tests := map[string]struct {
		expectedFile string
		mockClient   func(instance, sql string) sqlquery.DbClient
		errors       bool
	}{
		"valid data": {
			expectedFile: "expectedRecordDatabaseSampleQuery.yaml",
			mockClient: func(instance, sql string) sqlquery.DbClient {
				return mockClient{
					instanceName:    instance,
					SQL:             sql,
					maxRowsPerQuery: 100,
				}
			},
			errors: false,
		},
		"invalid data": {
			expectedFile: "expectedRecordDatabaseSampleQueryWithInvalidData.yaml",
			mockClient: func(instance, sql string) sqlquery.DbClient {
				return mockInvalidClient{
					mockClient{
						instanceName:    instance,
						SQL:             sql,
						maxRowsPerQuery: 100,
					},
				}
			},
			errors: true,
		},
	}

	for name, tc := range tests {
		t.Run("TestRecordDatabaseSampleQuery/"+name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Username = "sa"
			cfg.Password = "password"
			cfg.Port = 1433
			cfg.Server = "0.0.0.0"
			enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
			assert.NoError(t, cfg.Validate())

			configureAllScraperMetricsAndEvents(cfg, false)
			cfg.Events.DbServerQuerySample.Enabled = true

			scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
			assert.NotNil(t, scrapers)

			scraper := scrapers[0]
			assert.NotNil(t, scraper.cache)

			scraper.client = tc.mockClient(scraper.instanceName, scraper.sqlQuery)

			actualLogs, err := scraper.ScrapeLogs(t.Context())
			if tc.errors {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}

			logRecord := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
			blockingSessionIDAttr, ok := logRecord.Attributes().Get("sqlserver.blocking_session_id")
			assert.True(t, ok)
			blockingStartTimeAttr, hasBlockingStartTime := logRecord.Attributes().Get("sqlserver.blocking.start_time")
			assert.Equal(t, blockingSessionIDAttr.Int() > 0, hasBlockingStartTime)
			if hasBlockingStartTime {
				_, parseErr := time.Parse(time.RFC3339, blockingStartTimeAttr.Str())
				assert.NoError(t, parseErr)
			}

			// Uncomment line below to re-generate expected logs.
			// golden.WriteLogs(t, filepath.Join("testdata", tc.expectedFile), actualLogs)
			expectedLogs, err := golden.ReadLogs(filepath.Join("testdata", tc.expectedFile))
			assert.NoError(t, err)
			removeAttributeFromAllLogRecords(expectedLogs, "sqlserver.blocking.start_time")
			removeAttributeFromAllLogRecords(actualLogs, "sqlserver.blocking.start_time")
			errs := plogtest.CompareLogs(expectedLogs, actualLogs, plogtest.IgnoreTimestamp())
			assert.Equal(t, "db.server.query_sample", logRecord.EventName())
			assert.NoError(t, errs)
		})
	}
}

func removeAttributeFromAllLogRecords(logs plog.Logs, key string) {
	resourceLogs := logs.ResourceLogs()
	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			logRecords := scopeLogs.At(j).LogRecords()
			for k := 0; k < logRecords.Len(); k++ {
				logRecords.At(k).Attributes().Remove(key)
			}
		}
	}
}

type queryRowsFuncClient struct {
	queryRowsFunc func(context.Context, ...any) ([]sqlquery.StringMap, error)
}

func (c queryRowsFuncClient) QueryRows(ctx context.Context, args ...any) ([]sqlquery.StringMap, error) {
	return c.queryRowsFunc(ctx, args...)
}

func setupQuerySampleScraper(t *testing.T, logger *zap.Logger) *sqlServerScraperHelper {
	t.Helper()

	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerQuerySample.Enabled = true
	assert.NoError(t, cfg.Validate())

	settings := receivertest.NewNopSettings(metadata.Type)
	if logger != nil {
		settings.Logger = logger
	}

	scrapers, _ := setupSQLServerLogsScrapers(settings, cfg)
	assert.Len(t, scrapers, 1)
	return scrapers[0]
}

func buildQuerySampleRow(sessionID, blockingSessionID, command, statement string) sqlquery.StringMap {
	return sqlquery.StringMap{
		"sql_instance":                "sqlserver",
		"computer_name":               "DESKTOP-GHAEGRD",
		"db_name":                     "master",
		"client_address":              "172.19.0.1",
		"client_port":                 "59286",
		"query_start":                 "2025-02-12T16:37:54.843+08:00",
		"session_id":                  sessionID,
		"session_status":              "running",
		"request_status":              "running",
		"host_name":                   "DESKTOP-GHAEGRD",
		"command":                     command,
		"statement_text":              statement,
		"blocking_session_id":         blockingSessionID,
		"wait_type":                   "",
		"wait_time":                   "0",
		"wait_resource":               "",
		"open_transaction_count":      "0",
		"transaction_id":              "11089",
		"percent_complete":            "0",
		"estimated_completion_time":   "0",
		"cpu_time":                    "6",
		"total_elapsed_time":          "6",
		"reads":                       "0",
		"writes":                      "0",
		"logical_reads":               "38",
		"transaction_isolation_level": "2",
		"lock_timeout":                "-1",
		"deadlock_priority":           "0",
		"row_count":                   "1",
		"query_hash":                  "0x70A3B130B1048D4D",
		"query_plan_hash":             "0x140210F64B788CB9",
		"context_info":                "",
		"username":                    "sa",
		"client_app_name":             "SSMS",
		"session_start_time":          "2025-02-12T15:00:00.000+08:00",
		"session_duration":            "720",
		"procedure_id":                "0",
		"procedure_name":              "",
		"blocking_start_time":         "",
	}
}

func buildIdleBlockerRow(sessionID string) sqlquery.StringMap {
	row := buildQuerySampleRow(sessionID, "0", "IDLE_BLOCKER", "SELECT 1")
	row["session_status"] = "sleeping"
	row["request_status"] = ""
	return row
}

func TestRecordDatabaseSampleQueryFetchesIdleBlockers(t *testing.T) {
	scraper := setupQuerySampleScraper(t, nil)
	scraper.db = &sql.DB{}

	mainRows := []sqlquery.StringMap{buildQuerySampleRow("60", "77", "SELECT", "SELECT 2")}
	idleRows := []sqlquery.StringMap{buildIdleBlockerRow("77")}

	idleQueryCalls := 0
	scraper.client = queryRowsFuncClient{queryRowsFunc: func(context.Context, ...any) ([]sqlquery.StringMap, error) {
		return mainRows, nil
	}}
	scraper.clientProviderFunc = func(_ sqlquery.Db, query string, _ *zap.Logger, _ sqlquery.TelemetryConfig) sqlquery.DbClient {
		expectedQuery := fmt.Sprintf(getSQLServerIdleBlockingSessionsQuery(), "77")
		assert.Equal(t, expectedQuery, query)
		return queryRowsFuncClient{queryRowsFunc: func(_ context.Context, args ...any) ([]sqlquery.StringMap, error) {
			idleQueryCalls++
			assert.Equal(t, []any{
				sql.Named("top", scraper.config.QuerySample.MaxRowsPerQuery),
			}, args)
			return idleRows, nil
		}}
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, 2, actualLogs.LogRecordCount())
	assert.Equal(t, 1, idleQueryCalls)

	foundIdleBlocker := false
	records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	for i := 0; i < records.Len(); i++ {
		attrs := records.At(i).Attributes()
		command, ok := attrs.Get("sqlserver.command")
		if ok && command.Str() == "IDLE_BLOCKER" {
			foundIdleBlocker = true
			sessionID, hasSessionID := attrs.Get("sqlserver.session_id")
			assert.True(t, hasSessionID)
			assert.Equal(t, int64(77), sessionID.Int())
			_, hasBlockingStartTime := attrs.Get("sqlserver.blocking.start_time")
			assert.False(t, hasBlockingStartTime)
		}
	}
	assert.True(t, foundIdleBlocker)
}

func TestSessionDurationSecondsAndZeroClamp(t *testing.T) {
	tests := []struct {
		name             string
		sessionDuration  string
		expectedDuration float64
	}{
		{"seconds passthrough", "720", 720},
		{"zero clamp", "0", 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scraper := setupQuerySampleScraper(t, nil)
			scraper.db = &sql.DB{}

			row := buildQuerySampleRow("60", "0", "SELECT", "SELECT 1")
			row["session_duration"] = tc.sessionDuration
			scraper.client = queryRowsFuncClient{queryRowsFunc: func(context.Context, ...any) ([]sqlquery.StringMap, error) {
				return []sqlquery.StringMap{row}, nil
			}}

			actualLogs, err := scraper.ScrapeLogs(t.Context())
			assert.NoError(t, err)
			assert.Equal(t, 1, actualLogs.LogRecordCount())

			attrs := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()
			duration, ok := attrs.Get("sqlserver.session.duration")
			assert.True(t, ok)
			assert.Equal(t, tc.expectedDuration, duration.Double())
		})
	}
}

func TestRecordDatabaseSampleQueryDoesNotFetchIdleBlockersWhenNoneMissing(t *testing.T) {
	scraper := setupQuerySampleScraper(t, nil)
	scraper.db = &sql.DB{}

	mainRows := []sqlquery.StringMap{
		buildQuerySampleRow("60", "61", "SELECT", "SELECT 2"),
		buildQuerySampleRow("61", "0", "SELECT", "SELECT 3"),
	}

	providerCalls := 0
	scraper.client = queryRowsFuncClient{queryRowsFunc: func(context.Context, ...any) ([]sqlquery.StringMap, error) {
		return mainRows, nil
	}}
	scraper.clientProviderFunc = func(_ sqlquery.Db, _ string, _ *zap.Logger, _ sqlquery.TelemetryConfig) sqlquery.DbClient {
		providerCalls++
		return queryRowsFuncClient{queryRowsFunc: func(context.Context, ...any) ([]sqlquery.StringMap, error) {
			return nil, nil
		}}
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, 2, actualLogs.LogRecordCount())
	assert.Equal(t, 0, providerCalls)
}

func TestRecordDatabaseSampleQueryIdleBlockerQueryFailureDoesNotFailScrape(t *testing.T) {
	core, observedLogs := observer.New(zap.WarnLevel)
	scraper := setupQuerySampleScraper(t, zap.New(core))
	scraper.db = &sql.DB{}

	mainRows := []sqlquery.StringMap{buildQuerySampleRow("60", "77", "SELECT", "SELECT 2")}

	idleQueryCalls := 0
	scraper.client = queryRowsFuncClient{queryRowsFunc: func(context.Context, ...any) ([]sqlquery.StringMap, error) {
		return mainRows, nil
	}}
	scraper.clientProviderFunc = func(_ sqlquery.Db, query string, _ *zap.Logger, _ sqlquery.TelemetryConfig) sqlquery.DbClient {
		expectedQuery := fmt.Sprintf(getSQLServerIdleBlockingSessionsQuery(), "77")
		assert.Equal(t, expectedQuery, query)
		return queryRowsFuncClient{queryRowsFunc: func(_ context.Context, args ...any) ([]sqlquery.StringMap, error) {
			idleQueryCalls++
			assert.Equal(t, []any{
				sql.Named("top", scraper.config.QuerySample.MaxRowsPerQuery),
			}, args)
			return nil, errors.New("idle blocker query failed")
		}}
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, 1, actualLogs.LogRecordCount())
	assert.Equal(t, 1, idleQueryCalls)
	assert.Equal(t, 1, observedLogs.FilterMessageSnippet("problems encountered getting idle blocker log rows").Len())
}

// TestMultiStatementProcNoDuplicateRows validates that a stored procedure
// containing multiple SELECT statements (each with a distinct query_hash /
// query_plan_hash but sharing the same plan_handle) produces exactly one
// log record per statement -- not duplicated rows caused by a 1:N join on
// plan_handle alone.
func TestMultiStatementProcNoDuplicateRows(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverInstanceName.Enabled = true
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotNil(t, scrapers)

	scraper := scrapers[0]
	assert.NotNil(t, scraper.cache)

	// Seed the cache so that cacheAndDiff returns non-zero diffs (simulates a
	// prior scrape). Use the hex-encoded query_hash values from the mock data.
	stmt1Hash := hex.EncodeToString([]byte("0xAAAAAAAAAAAAAAAA"))
	stmt1PlanHash := hex.EncodeToString([]byte("0xBBBBBBBBBBBBBBBB"))
	stmt2Hash := hex.EncodeToString([]byte("0xCCCCCCCCCCCCCCCC"))
	stmt2PlanHash := hex.EncodeToString([]byte("0xDDDDDDDDDDDDDDDD"))
	procID := "1431676148"

	for _, pair := range [][2]string{{stmt1Hash, stmt1PlanHash}, {stmt2Hash, stmt2PlanHash}} {
		scraper.cacheAndDiff(pair[0], pair[1], procID, "execution_count", 1)
		scraper.cacheAndDiff(pair[0], pair[1], procID, "total_elapsed_time", 1)
		scraper.cacheAndDiff(pair[0], pair[1], procID, "total_grant_kb", 1)
		scraper.cacheAndDiff(pair[0], pair[1], procID, "total_logical_reads", 1)
		scraper.cacheAndDiff(pair[0], pair[1], procID, "total_logical_writes", 1)
		scraper.cacheAndDiff(pair[0], pair[1], procID, "total_physical_reads", 1)
		scraper.cacheAndDiff(pair[0], pair[1], procID, "total_rows", 1)
		scraper.cacheAndDiff(pair[0], pair[1], procID, "total_worker_time", 1)
	}

	scraper.client = mockMultiStatementProcClient{
		mockClient: mockClient{
			instanceName:        scraper.config.InstanceName,
			SQL:                 scraper.sqlQuery,
			maxQuerySampleCount: 1000,
			lookbackTime:        20,
			topQueryCount:       200,
		},
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)

	// The mock data contains exactly 2 rows (two distinct statements inside one
	// stored procedure sharing a single plan_handle). Before the fix, a join on
	// plan_handle alone would fan these into 4 rows. After the fix the join
	// additionally matches on query_hash + query_plan_hash, keeping the count
	// at 2. Verify we get exactly 2 log records.
	assert.Equal(t, 2, actualLogs.LogRecordCount(),
		"Expected exactly 2 log records for 2 distinct statements; duplicates indicate the plan_handle join is too broad")

	// Verify both records are top_query events.
	scopeLogs := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0)
	for i := 0; i < scopeLogs.LogRecords().Len(); i++ {
		assert.Equal(t, "db.server.top_query", scopeLogs.LogRecords().At(i).EventName())
	}

	// Collect query_hash attribute values and verify they are distinct.
	seenHashes := make(map[string]bool)
	for i := 0; i < scopeLogs.LogRecords().Len(); i++ {
		qh, ok := scopeLogs.LogRecords().At(i).Attributes().Get("sqlserver.query_hash")
		assert.True(t, ok)
		seenHashes[qh.Str()] = true
	}
	assert.Len(t, seenHashes, 2,
		"Expected 2 distinct query_hash values, got duplicates")
}

func TestSetupResourceBuilder(t *testing.T) {
	tests := []struct {
		name                  string
		config                *Config
		expectedHostName      string
		expectedServerAddress string
		expectedServerPort    int64
	}{
		{
			name: "with server configuration",
			config: func() *Config {
				cfg := createDefaultConfig().(*Config)
				cfg.Server = "testserver.example.com"
				cfg.Port = 1433
				cfg.Username = "sa"
				cfg.Password = "password"
				cfg.MetricsBuilderConfig.ResourceAttributes.HostName.Enabled = true
				return cfg
			}(),
			expectedHostName:      "testserver.example.com",
			expectedServerAddress: "testserver.example.com",
			expectedServerPort:    1433,
		},
		{
			name: "with datasource configuration",
			config: func() *Config {
				cfg := createDefaultConfig().(*Config)
				cfg.DataSource = "sqlserver://testuser:testpass@datasource-host.example.com:1434?database=testdb"
				cfg.MetricsBuilderConfig.ResourceAttributes.HostName.Enabled = true
				return cfg
			}(),
			expectedHostName:      "datasource-host.example.com",
			expectedServerAddress: "datasource-host.example.com",
			expectedServerPort:    1434,
		},
		{
			name: "with datasource default port",
			config: func() *Config {
				cfg := createDefaultConfig().(*Config)
				cfg.DataSource = "sqlserver://testuser:testpass@datasource-host2.example.com?database=testdb"
				cfg.MetricsBuilderConfig.ResourceAttributes.HostName.Enabled = true
				return cfg
			}(),
			expectedHostName:      "datasource-host2.example.com",
			expectedServerAddress: "datasource-host2.example.com",
			expectedServerPort:    defaultSQLServerPort,
		},
		{
			// A loopback target is only reachable when the instance is co-located with the
			// collector, so server.address reports the collector's host name instead.
			name: "with loopback server configuration",
			config: func() *Config {
				cfg := createDefaultConfig().(*Config)
				cfg.Server = "localhost"
				cfg.Port = 1433
				cfg.MetricsBuilderConfig.ResourceAttributes.HostName.Enabled = true
				return cfg
			}(),
			expectedHostName:      "localhost",
			expectedServerAddress: getTestHostname(),
			expectedServerPort:    1433,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := receivertest.NewNopSettings(metadata.Type)
			scraper := newSQLServerScraper(
				settings.ID,
				"SELECT 1",
				sqlquery.TelemetryConfig{},
				func() (*sql.DB, error) { return nil, nil },
				func(_ sqlquery.Db, _ string, _ *zap.Logger, _ sqlquery.TelemetryConfig) sqlquery.DbClient {
					return nil
				},
				settings,
				tt.config,
				nil,
			)
			scraper.mb = metadata.NewMetricsBuilder(tt.config.MetricsBuilderConfig, settings)

			row := sqlquery.StringMap{
				computerNameKey: "test-computer",
				instanceNameKey: "test-instance",
			}

			rb := scraper.setupResourceBuilder(scraper.mb.NewResourceBuilder(), row)
			resource := rb.Emit()

			hostName, exists := resource.Attributes().Get("host.name")
			assert.True(t, exists)
			assert.Equal(t, tt.expectedHostName, hostName.AsString())

			serverAddress, exists := resource.Attributes().Get("server.address")
			assert.True(t, exists)
			assert.Equal(t, tt.expectedServerAddress, serverAddress.AsString())

			serverPort, exists := resource.Attributes().Get("server.port")
			assert.True(t, exists)
			assert.Equal(t, tt.expectedServerPort, serverPort.Int())
		})
	}
}

func TestRecordDatabaseSampleQueryUsesResourceBuilderForLogs(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.DataSource = "sqlserver://testuser:testpass@datasource-host.example.com:1434?database=testdb"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	cfg.Events.DbServerQuerySample.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerQuerySample.Enabled = true

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.Len(t, scrapers, 1)

	scraper := scrapers[0]
	scraper.client = mockClient{
		instanceName:    scraper.config.InstanceName,
		SQL:             scraper.sqlQuery,
		maxRowsPerQuery: 100,
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, 1, actualLogs.ResourceLogs().Len())

	resourceAttributes := actualLogs.ResourceLogs().At(0).Resource().Attributes()
	hostName, exists := resourceAttributes.Get("host.name")
	assert.True(t, exists)
	assert.Equal(t, "datasource-host.example.com", hostName.AsString())

	serviceInstanceID, exists := resourceAttributes.Get("service.instance.id")
	assert.True(t, exists)
	assert.Equal(t, "datasource-host.example.com:1434", serviceInstanceID.AsString())

	computerName, exists := resourceAttributes.Get("sqlserver.computer.name")
	assert.True(t, exists)
	assert.Equal(t, "DESKTOP-GHAEGRD", computerName.AsString())

	instanceName, exists := resourceAttributes.Get("sqlserver.instance.name")
	assert.True(t, exists)
	assert.Equal(t, "sqlserver", instanceName.AsString())
}

func TestRecordDatabaseQueryTextAndPlanUsesResourceBuilderForLogs(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.DataSource = "sqlserver://testuser:testpass@datasource-host.example.com:1434?database=testdb"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	cfg.Events.DbServerTopQuery.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.Len(t, scrapers, 1)

	scraper := scrapers[0]
	const totalElapsedTime = "total_elapsed_time"
	const rowsReturned = "total_rows"
	const totalWorkerTime = "total_worker_time"
	const logicalReads = "total_logical_reads"
	const logicalWrites = "total_logical_writes"
	const physicalReads = "total_physical_reads"
	const executionCount = "execution_count"
	const totalGrant = "total_grant_kb"

	queryHash := hex.EncodeToString([]byte("0x37849E874171E3F3"))
	queryPlanHash := hex.EncodeToString([]byte("0xD3112909429A1B50"))
	procedureID := "0"
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalElapsedTime, 846)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, rowsReturned, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, logicalWrites, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, physicalReads, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, executionCount, 1)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalWorkerTime, 845)
	scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, totalGrant, 1)

	scraper.client = mockClient{
		instanceName:        scraper.config.InstanceName,
		SQL:                 scraper.sqlQuery,
		maxQuerySampleCount: 1000,
		lookbackTime:        20,
		topQueryCount:       200,
	}

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, 1, actualLogs.ResourceLogs().Len())

	resourceAttributes := actualLogs.ResourceLogs().At(0).Resource().Attributes()
	hostName, exists := resourceAttributes.Get("host.name")
	assert.True(t, exists)
	assert.Equal(t, "datasource-host.example.com", hostName.AsString())

	serviceInstanceID, exists := resourceAttributes.Get("service.instance.id")
	assert.True(t, exists)
	assert.Equal(t, "datasource-host.example.com:1434", serviceInstanceID.AsString())

	computerName, exists := resourceAttributes.Get("sqlserver.computer.name")
	assert.True(t, exists)
	assert.Equal(t, "DESKTOP-GHAEGRD", computerName.AsString())

	instanceName, exists := resourceAttributes.Get("sqlserver.instance.name")
	assert.True(t, exists)
	assert.Equal(t, "sqlserver", instanceName.AsString())

	serverAddress, exists := resourceAttributes.Get("server.address")
	assert.True(t, exists)
	assert.Equal(t, "datasource-host.example.com", serverAddress.AsString())

	serverPort, exists := resourceAttributes.Get("server.port")
	assert.True(t, exists)
	assert.Equal(t, int64(1434), serverPort.Int())
}

func TestRecordDatabaseStatusMetricsUsesResourceBuilderForMetrics(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.DataSource = "sqlserver://testuser:testpass@datasource-host.example.com:1434?database=testdb"
	enableSQLServerResourceAttributesForTests(&cfg.MetricsBuilderConfig.ResourceAttributes)
	cfg.Metrics.SqlserverCPUCount.Enabled = true
	assert.NoError(t, cfg.Validate())

	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Metrics.SqlserverCPUCount.Enabled = true

	scrapers, _ := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.Len(t, scrapers, 1)

	scraper := scrapers[0]
	scraper.client = mockClient{
		instanceName: scraper.config.InstanceName,
		SQL:          scraper.sqlQuery,
	}

	actualMetrics, err := scraper.ScrapeMetrics(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, 1, actualMetrics.ResourceMetrics().Len())

	resourceAttributes := actualMetrics.ResourceMetrics().At(0).Resource().Attributes()
	hostName, exists := resourceAttributes.Get("host.name")
	assert.True(t, exists)
	assert.Equal(t, "datasource-host.example.com", hostName.AsString())

	serviceInstanceID, exists := resourceAttributes.Get("service.instance.id")
	assert.True(t, exists)
	assert.Equal(t, "datasource-host.example.com:1434", serviceInstanceID.AsString())

	computerName, exists := resourceAttributes.Get("sqlserver.computer.name")
	assert.True(t, exists)
	assert.Equal(t, "abcde", computerName.AsString())

	instanceName, exists := resourceAttributes.Get("sqlserver.instance.name")
	assert.True(t, exists)
	assert.Equal(t, "ad8fb2b53dce", instanceName.AsString())

	serverAddress, exists := resourceAttributes.Get("server.address")
	assert.True(t, exists)
	assert.Equal(t, "datasource-host.example.com", serverAddress.AsString())

	serverPort, exists := resourceAttributes.Get("server.port")
	assert.True(t, exists)
	assert.Equal(t, int64(1434), serverPort.Int())
}

// TestScrapeErrorDoesNotBlockOtherMetrics verifies that when one scraper fails
// (e.g., a permission error), the concurrent scraper still emits metrics from
// every other query group.
func TestScrapeErrorDoesNotBlockOtherMetrics(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	assert.NoError(t, cfg.Validate())

	// Disable everything, then enable only DatabaseIO and ProcessCount so we
	// get exactly two child scrapers — one that succeeds and one that fails.
	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Metrics.SqlserverDatabaseIo.Enabled = true
	cfg.Metrics.SqlserverProcessCount.Enabled = true

	scrapers, provider := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.Len(t, scrapers, 2)
	t.Cleanup(func() { assert.NoError(t, provider.close()) })

	permissionErr := errors.New("permission denied: cannot access database")

	for _, s := range scrapers {
		assert.NoError(t, s.Start(t.Context(), componenttest.NewNopHost()))
		defer assert.NoError(t, s.Shutdown(t.Context()))

		switch s.sqlQuery {
		case getSQLServerDatabaseIOQuery(s.config.InstanceName):
			s.client = mockClient{instanceName: s.config.InstanceName, SQL: s.sqlQuery}
		case getSQLServerProcessCountQuery(s.config.InstanceName):
			s.client = queryRowsFuncClient{
				queryRowsFunc: func(_ context.Context, _ ...any) ([]sqlquery.StringMap, error) {
					return nil, permissionErr
				},
			}
		}
	}

	concurrent := newConcurrentMetricsScraper(scrapers, 4, zap.NewNop())
	md, err := concurrent.ScrapeMetrics(t.Context())

	// The process_count failure must surface as a PartialScrapeError so the OTel
	// framework forwards the successful metrics instead of dropping everything.
	assert.True(t, scrapererror.IsPartialScrapeError(err), "error should be a PartialScrapeError so the OTel framework forwards partial metrics")
	assert.ErrorContains(t, err, permissionErr.Error())

	// DatabaseIO metrics must still be present despite the process_count failure.
	assert.Positive(t, md.ResourceMetrics().Len(), "DatabaseIO metrics should still be emitted when process.count fails")

	var foundProcessCount, foundDatabaseIO bool
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		scopeMetrics := md.ResourceMetrics().At(i).ScopeMetrics()
		for j := 0; j < scopeMetrics.Len(); j++ {
			metrics := scopeMetrics.At(j).Metrics()
			for k := 0; k < metrics.Len(); k++ {
				switch metrics.At(k).Name() {
				case "sqlserver.process.count":
					foundProcessCount = true
				case "sqlserver.database.io":
					foundDatabaseIO = true
				}
			}
		}
	}
	assert.False(t, foundProcessCount, "sqlserver.process.count should not appear when its query errors")
	assert.True(t, foundDatabaseIO, "sqlserver.database.io should still appear even when process.count errors")
}

// TestSetupResourceBuilder_SetsVersionAndEdition verifies that db.system.version and
// sqlserver.db.edition are stamped onto the resource when non-empty and enabled.
func TestSetupResourceBuilder_SetsVersionAndEdition(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Server = "testserver.example.com"
	cfg.Port = 1433
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverDbEdition.Enabled = true
	require.NoError(t, cfg.Validate())

	settings := receivertest.NewNopSettings(metadata.Type)
	scraper := newSQLServerScraper(
		settings.ID,
		"SELECT 1",
		sqlquery.TelemetryConfig{},
		func() (*sql.DB, error) { return nil, nil },
		func(_ sqlquery.Db, _ string, _ *zap.Logger, _ sqlquery.TelemetryConfig) sqlquery.DbClient {
			return nil
		},
		settings,
		cfg,
		nil,
	)
	scraper.mb = metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings)
	scraper.dbVersion = "15.0.4261.1"
	scraper.dbEdition = "enterprise"

	row := sqlquery.StringMap{
		computerNameKey: "test-computer",
		instanceNameKey: "test-instance",
	}

	rb := scraper.setupResourceBuilder(scraper.mb.NewResourceBuilder(), row)
	resource := rb.Emit()

	version, ok := resource.Attributes().Get("db.system.version")
	assert.True(t, ok, "db.system.version should be present")
	assert.Equal(t, "15.0.4261.1", version.Str())

	edition, ok := resource.Attributes().Get("sqlserver.db.edition")
	assert.True(t, ok, "sqlserver.db.edition should be present")
	assert.Equal(t, "enterprise", edition.Str())
}

// TestSetupResourceBuilder_EmptyVersionAndEditionNotEmitted verifies that db.system.version
// and sqlserver.db.edition are not emitted when empty.
func TestSetupResourceBuilder_EmptyVersionAndEditionNotEmitted(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Server = "testserver.example.com"
	cfg.Port = 1433
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverDbEdition.Enabled = true
	require.NoError(t, cfg.Validate())

	settings := receivertest.NewNopSettings(metadata.Type)
	scraper := newSQLServerScraper(
		settings.ID,
		"SELECT 1",
		sqlquery.TelemetryConfig{},
		func() (*sql.DB, error) { return nil, nil },
		func(_ sqlquery.Db, _ string, _ *zap.Logger, _ sqlquery.TelemetryConfig) sqlquery.DbClient {
			return nil
		},
		settings,
		cfg,
		nil,
	)
	scraper.mb = metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings)
	// dbVersion and dbEdition left as "" (zero value)

	row := sqlquery.StringMap{
		computerNameKey: "test-computer",
		instanceNameKey: "test-instance",
	}

	rb := scraper.setupResourceBuilder(scraper.mb.NewResourceBuilder(), row)
	resource := rb.Emit()

	_, ok := resource.Attributes().Get("db.system.version")
	assert.False(t, ok, "db.system.version should not be emitted when empty")

	_, ok = resource.Attributes().Get("sqlserver.db.edition")
	assert.False(t, ok, "sqlserver.db.edition should not be emitted when empty")
}

// findLogAttr returns the first value recorded for attrName across all log
// records whose event name is eventName.
func findLogAttr(logs plog.Logs, eventName, attrName string) (string, bool) {
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		scopeLogs := logs.ResourceLogs().At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			records := scopeLogs.At(j).LogRecords()
			for k := 0; k < records.Len(); k++ {
				record := records.At(k)
				if record.EventName() != eventName {
					continue
				}
				if val, ok := record.Attributes().Get(attrName); ok {
					return val.Str(), true
				}
			}
		}
	}
	return "", false
}

// seedTopQueryCacheForTests primes the counter cache with values below the ones
// in queryTextAndPlanQueryData.txt. The top query collection only reports a row
// whose total elapsed time grew since the previous scrape, so without this the
// first scrape emits nothing. No-op for scrapers that do not collect top queries.
func seedTopQueryCacheForTests(scraper *sqlServerScraperHelper) {
	const (
		executionCount          = "execution_count"
		logicalReads            = "total_logical_reads"
		logicalWrites           = "total_logical_writes"
		physicalReads           = "total_physical_reads"
		procedureExecutionCount = "procedure_execution_count"
		rowsReturned            = "total_rows"
		totalElapsedTime        = "total_elapsed_time"
		totalGrant              = "total_grant_kb"
		totalWorkerTime         = "total_worker_time"
	)

	queryHash := hex.EncodeToString([]byte("0x37849E874171E3F3"))
	queryPlanHash := hex.EncodeToString([]byte("0xD3112909429A1B50"))
	procedureID := "0"

	for column, value := range map[string]int64{
		totalElapsedTime:        846,
		totalWorkerTime:         845,
		rowsReturned:            1,
		logicalReads:            1,
		logicalWrites:           1,
		physicalReads:           1,
		executionCount:          1,
		totalGrant:              1,
		procedureExecutionCount: 0,
	} {
		scraper.cacheAndDiff(queryHash, queryPlanHash, procedureID, column, value)
	}
}

// TestCommentKeysAreScopedPerEventCollection asserts each event collection reads
// collect_full_query_text and allowed_comment_keys from its own config block, so
// enabling them for one collection does not enable them for the other.
func TestCommentKeysAreScopedPerEventCollection(t *testing.T) {
	const guidAttr = "db.query.comment_tags.nr_service_guid"

	// Both testdata fixtures carry an nr_service_guid comment, with a distinct
	// value per event, so a cross-wired read would be visible.
	const topQueryGUID = "test-guid-123"
	const querySampleGUID = "test-guid-456"

	tests := map[string]struct {
		configure         func(cfg *Config)
		wantTopQueryGUID  string
		wantQuerySampleID string
	}{
		"top query only": {
			configure: func(cfg *Config) {
				cfg.TopQueryCollection.CollectFullQueryText = true
				cfg.TopQueryCollection.AllowedCommentKeys = []string{"nr_service_guid"}
			},
			wantTopQueryGUID:  topQueryGUID,
			wantQuerySampleID: "",
		},
		"query sample only": {
			configure: func(cfg *Config) {
				cfg.QuerySample.CollectFullQueryText = true
				cfg.QuerySample.AllowedCommentKeys = []string{"nr_service_guid"}
			},
			wantTopQueryGUID:  "",
			wantQuerySampleID: querySampleGUID,
		},
		"both collections": {
			configure: func(cfg *Config) {
				cfg.TopQueryCollection.CollectFullQueryText = true
				cfg.TopQueryCollection.AllowedCommentKeys = []string{"nr_service_guid"}
				cfg.QuerySample.CollectFullQueryText = true
				cfg.QuerySample.AllowedCommentKeys = []string{"nr_service_guid"}
			},
			wantTopQueryGUID:  topQueryGUID,
			wantQuerySampleID: querySampleGUID,
		},
		"neither collection": {
			configure:         func(*Config) {},
			wantTopQueryGUID:  "",
			wantQuerySampleID: "",
		},
		"allowed keys omitted": {
			// collect_full_query_text alone must not surface the comment tag:
			// the key still has to be allow-listed on the same block.
			configure: func(cfg *Config) {
				cfg.TopQueryCollection.CollectFullQueryText = true
				cfg.QuerySample.CollectFullQueryText = true
			},
			wantTopQueryGUID:  "",
			wantQuerySampleID: "",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Username = "sa"
			cfg.Password = "password"
			cfg.Port = 1433
			cfg.Server = "0.0.0.0"
			enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
			require.NoError(t, cfg.Validate())

			configureAllScraperMetricsAndEvents(cfg, false)
			cfg.Events.DbServerTopQuery.Enabled = true
			cfg.Events.DbServerQuerySample.Enabled = true
			cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval
			tc.configure(cfg)

			scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
			require.NotEmpty(t, scrapers)

			var gotTopQueryGUID, gotQuerySampleGUID string
			for _, scraper := range scrapers {
				scraper.client = mockClient{
					instanceName:        scraper.config.InstanceName,
					SQL:                 scraper.sqlQuery,
					maxQuerySampleCount: 1000,
					lookbackTime:        20,
					topQueryCount:       200,
					maxRowsPerQuery:     100,
				}
				seedTopQueryCacheForTests(scraper)

				logs, err := scraper.ScrapeLogs(t.Context())
				require.NoError(t, err)

				if val, ok := findLogAttr(logs, "db.server.top_query", guidAttr); ok && val != "" {
					gotTopQueryGUID = val
				}
				if val, ok := findLogAttr(logs, "db.server.query_sample", guidAttr); ok && val != "" {
					gotQuerySampleGUID = val
				}
			}

			assert.Equal(t, tc.wantTopQueryGUID, gotTopQueryGUID,
				"db.server.top_query must read allowed_comment_keys from top_query_collection only")
			assert.Equal(t, tc.wantQuerySampleID, gotQuerySampleGUID,
				"db.server.query_sample must read allowed_comment_keys from query_sample_collection only")
		})
	}
}

// fullTextRowsClient returns the fixture rows of the wrapped client with the given columns replaced.
type fullTextRowsClient struct {
	mockClient
	override map[string]string
}

func (c fullTextRowsClient) QueryRows(ctx context.Context, args ...any) ([]sqlquery.StringMap, error) {
	rows, err := c.mockClient.QueryRows(ctx, args...)
	for _, row := range rows {
		maps.Copy(row, c.override)
	}
	return rows, err
}

// TestFullQueryTextOfWindowedRows feeds rows shaped like the SQL output for a statement after offset 0 (the text
// from the window start to the statement end, offsets relative to it, and the head of the batch) through both
// event collections, and checks the text, the comment tag and the hash that reach the log record.
func TestFullQueryTextOfWindowedRows(t *testing.T) {
	const (
		statement = "SELECT a FROM t WHERE id = 5"
		textAttr  = "db.query.full_text"
		guidAttr  = "db.query.comment_tags.nr_service_guid"
		hashAttr  = "db.query.text.normalized.hash"
	)
	_, wantHash := sqlnormalizer.NormalizeSQLAndHash("SELECT a FROM t WHERE id = ?")

	// windowRow is the row for a window that is the given text before the statement, then the statement.
	windowRow := func(beforeStatement, head string) map[string]string {
		start := utf16Bytes(beforeStatement)
		return map[string]string{
			"query_text":             statement,
			"statement_text":         statement,
			"full_query_text":        beforeStatement + statement,
			"statement_start_offset": strconv.Itoa(start),
			"statement_end_offset":   strconv.Itoa(start + (len(statement)-1)*2),
			"full_query_text_head":   head,
		}
	}
	longHead := ("/* nr_service_guid=G-LONG,filler=" + strings.Repeat("z", 2*fullQueryTextHeadChars) + " */ SELECT 1; ")[:fullQueryTextHeadChars]
	batchHead := "/* nr_service_guid=G-1 */ SELECT 1; "

	tests := map[string]struct {
		row      map[string]string
		wantText string
		wantGUID string
	}{
		"a window with a comment directly before the statement": {
			row:      windowRow("x; /* note */ ", batchHead),
			wantText: "? SELECT a FROM t WHERE id = ?", wantGUID: "G-1",
		},
		"a window with no comment": {
			row:      windowRow("x; ", batchHead),
			wantText: "SELECT a FROM t WHERE id = ?", wantGUID: "G-1",
		},
		"a window in a batch shorter than the window": {
			// The text starts at the start of the batch, so there is no head and the tag is read from the text.
			row:      windowRow("/* nr_service_guid=G-2 */ SELECT 1; /* note */ ", ""),
			wantText: "? SELECT a FROM t WHERE id = ?", wantGUID: "G-2",
		},
		"parameter declarations before the leading comment of the head": {
			row:      windowRow("x; ", "(@p1 int)/* nr_service_guid=G-3 */ SELECT 1; "),
			wantText: "SELECT a FROM t WHERE id = ?", wantGUID: "G-3",
		},
		"a statement at offset 0 keeps the whole batch": {
			row: map[string]string{
				"query_text":             statement,
				"statement_text":         statement,
				"full_query_text":        "/* nr_service_guid=G-4 */ " + statement,
				"statement_start_offset": "0",
				"statement_end_offset":   strconv.Itoa((len("/* nr_service_guid=G-4 */ "+statement) - 1) * 2),
				"full_query_text_head":   "",
			},
			wantText: "? SELECT a FROM t WHERE id = ?", wantGUID: "G-4",
		},
		"text that is not ASCII in the window": {
			row:      windowRow("caf\u00e9 \U0001F600; /* note */ ", batchHead),
			wantText: "? SELECT a FROM t WHERE id = ?", wantGUID: "G-1",
		},
		"a window after the batch start and no head": {
			row:      windowRow("x; ", ""),
			wantText: "SELECT a FROM t WHERE id = ?", wantGUID: "",
		},
		"a leading comment longer than the head": {
			row:      windowRow("x; ", longHead),
			wantText: "SELECT a FROM t WHERE id = ?", wantGUID: "",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Username = "sa"
			cfg.Password = "password"
			cfg.Port = 1433
			cfg.Server = "0.0.0.0"
			enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
			require.NoError(t, cfg.Validate())
			configureAllScraperMetricsAndEvents(cfg, false)
			cfg.Events.DbServerTopQuery.Enabled = true
			cfg.Events.DbServerQuerySample.Enabled = true
			cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval
			cfg.TopQueryCollection.CollectFullQueryText = true
			cfg.TopQueryCollection.AllowedCommentKeys = []string{"nr_service_guid"}
			cfg.QuerySample.CollectFullQueryText = true
			cfg.QuerySample.AllowedCommentKeys = []string{"nr_service_guid"}

			scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
			require.NotEmpty(t, scrapers)

			got := map[string]map[string]string{}
			for _, scraper := range scrapers {
				scraper.client = fullTextRowsClient{
					mockClient: mockClient{
						instanceName:        scraper.config.InstanceName,
						SQL:                 scraper.sqlQuery,
						maxQuerySampleCount: 1000,
						lookbackTime:        20,
						topQueryCount:       200,
						maxRowsPerQuery:     100,
					},
					override: tc.row,
				}
				seedTopQueryCacheForTests(scraper)
				logs, err := scraper.ScrapeLogs(t.Context())
				require.NoError(t, err)
				for _, event := range []string{"db.server.top_query", "db.server.query_sample"} {
					for _, attr := range []string{textAttr, guidAttr, hashAttr} {
						if val, ok := findLogAttr(logs, event, attr); ok {
							if got[event] == nil {
								got[event] = map[string]string{}
							}
							got[event][attr] = val
						}
					}
				}
			}

			for _, event := range []string{"db.server.top_query", "db.server.query_sample"} {
				require.Contains(t, got, event, "no %s record was produced", event)
				assert.Equal(t, tc.wantText, got[event][textAttr], "%s %s", event, textAttr)
				assert.Equal(t, tc.wantGUID, got[event][guidAttr], "%s %s", event, guidAttr)
				assert.Equal(t, wantHash, got[event][hashAttr], "%s %s is built from the statement, not the full text", event, hashAttr)
			}
		})
	}
}

func TestNormalizedQueryTextHash(t *testing.T) {
	_, want := sqlnormalizer.NormalizeSQLAndHash("SELECT a FROM t WHERE id = ?")
	require.NotEmpty(t, want)

	tests := map[string]struct {
		in   string
		want string
	}{
		"empty text":                 {in: "", want: ""},
		"whitespace only normalizes": {in: "   ", want: ""},
		"obfuscated statement":       {in: "SELECT a FROM t WHERE id = ?", want: want},
		"whitespace ignored":         {in: "SELECT  a\nFROM t  WHERE id = ?", want: want},
		"placeholders do not matter": {in: "SELECT a FROM t WHERE id = ? ?", want: want},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := normalizedQueryTextHash(tc.in)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestNormalizedHashWithoutFullQueryText checks that db.query.text.normalized.hash is built from the statement
// text for both event collections, whether or not collect_full_query_text is enabled and whatever the full text is.
func TestNormalizedHashWithoutFullQueryText(t *testing.T) {
	const (
		statement = "SELECT a FROM t WHERE id = 5"
		hashAttr  = "db.query.text.normalized.hash"
		textAttr  = "db.query.full_text"
	)
	_, wantHash := sqlnormalizer.NormalizeSQLAndHash("SELECT a FROM t WHERE id = ?")
	fullStart := utf16Bytes("x; ")
	batch := "x; " + statement
	fullRow := map[string]string{
		"full_query_text":        batch,
		"statement_start_offset": strconv.Itoa(fullStart),
		"statement_end_offset":   strconv.Itoa(fullStart + (len(statement)-1)*2),
		"full_query_text_head":   "",
	}
	withStatement := func(extra map[string]string) map[string]string {
		row := map[string]string{"query_text": statement, "statement_text": statement}
		maps.Copy(row, extra)
		return row
	}

	tests := map[string]struct {
		collectFull bool
		row         map[string]string
		wantHash    string
		wantFull    bool
	}{
		"disabled uses the statement text":             {row: withStatement(nil), wantHash: wantHash},
		"disabled ignores any full text returned":      {row: withStatement(fullRow), wantHash: wantHash},
		"enabled uses the statement text":              {collectFull: true, row: withStatement(fullRow), wantHash: wantHash, wantFull: true},
		"enabled ignores the rest of the batch":        {collectFull: true, row: withStatement(map[string]string{"full_query_text": "SELECT 1; " + statement, "statement_start_offset": "0", "statement_end_offset": "-1"}), wantHash: wantHash, wantFull: true},
		"enabled with empty full text uses statement":  {collectFull: true, row: withStatement(map[string]string{"full_query_text": ""}), wantHash: wantHash},
		"enabled with unparsable offsets still hashes": {collectFull: true, row: withStatement(map[string]string{"full_query_text": statement, "statement_start_offset": "bad", "statement_end_offset": "bad"}), wantHash: wantHash, wantFull: true},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Username = "sa"
			cfg.Password = "password"
			cfg.Port = 1433
			cfg.Server = "0.0.0.0"
			enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
			require.NoError(t, cfg.Validate())
			configureAllScraperMetricsAndEvents(cfg, false)
			cfg.Events.DbServerTopQuery.Enabled = true
			cfg.Events.DbServerQuerySample.Enabled = true
			cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval
			cfg.TopQueryCollection.CollectFullQueryText = tc.collectFull
			cfg.QuerySample.CollectFullQueryText = tc.collectFull

			scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
			require.NotEmpty(t, scrapers)

			got := map[string]map[string]string{}
			for _, scraper := range scrapers {
				scraper.client = fullTextRowsClient{
					mockClient: mockClient{
						instanceName:        scraper.config.InstanceName,
						SQL:                 scraper.sqlQuery,
						maxQuerySampleCount: 1000,
						lookbackTime:        20,
						topQueryCount:       200,
						maxRowsPerQuery:     100,
					},
					override: tc.row,
				}
				seedTopQueryCacheForTests(scraper)
				logs, err := scraper.ScrapeLogs(t.Context())
				require.NoError(t, err)
				for _, event := range []string{"db.server.top_query", "db.server.query_sample"} {
					for _, attr := range []string{hashAttr, textAttr} {
						if val, ok := findLogAttr(logs, event, attr); ok {
							if got[event] == nil {
								got[event] = map[string]string{}
							}
							got[event][attr] = val
						}
					}
				}
			}

			for _, event := range []string{"db.server.top_query", "db.server.query_sample"} {
				require.Contains(t, got, event, "no %s record was produced", event)
				assert.Equal(t, tc.wantHash, got[event][hashAttr], "%s %s", event, hashAttr)
				if tc.wantFull {
					assert.NotEmpty(t, got[event][textAttr], "%s %s", event, textAttr)
				} else {
					assert.Empty(t, got[event][textAttr], "%s %s", event, textAttr)
				}
			}
		})
	}
}

// TestNormalizedHashMatchesWithAndWithoutFullQueryText checks that a statement gets the same hash with
// collect_full_query_text on and off, including statements with aliases, which the db.query.text obfuscation
// strips, and comments or parameter declarations around the statement.
func TestNormalizedHashMatchesWithAndWithoutFullQueryText(t *testing.T) {
	const hashAttr = "db.query.text.normalized.hash"

	statements := map[string]string{
		"alias":                 "SELECT SUM(quantity_available - quantity_reserved) AS available FROM oltp.INVENTORY WHERE product_id = @P0",
		"alias on a table":      "SELECT o.order_id FROM oltp.ORDERS AS o WHERE o.customer_id = 5",
		"no alias":              "SELECT price FROM oltp.PRODUCTS WHERE product_id = 17",
		"literals":              "UPDATE oltp.ORDERS SET status = 'SHIPPED' WHERE order_id = 42",
		"in list":               "DELETE FROM oltp.ORDERS WHERE status IN ('A', 'B')",
		"multiline and spacing": "SELECT  a,\n\tb\nFROM   t\nWHERE id = 1",
	}

	hashes := func(t *testing.T, collectFull bool, row map[string]string) map[string]string {
		t.Helper()
		cfg := createDefaultConfig().(*Config)
		cfg.Username = "sa"
		cfg.Password = "password"
		cfg.Port = 1433
		cfg.Server = "0.0.0.0"
		enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
		require.NoError(t, cfg.Validate())
		configureAllScraperMetricsAndEvents(cfg, false)
		cfg.Events.DbServerTopQuery.Enabled = true
		cfg.Events.DbServerQuerySample.Enabled = true
		cfg.TopQueryCollection.CollectionInterval = cfg.CollectionInterval
		cfg.TopQueryCollection.CollectFullQueryText = collectFull
		cfg.QuerySample.CollectFullQueryText = collectFull

		scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
		require.NotEmpty(t, scrapers)

		got := map[string]string{}
		for _, scraper := range scrapers {
			scraper.client = fullTextRowsClient{
				mockClient: mockClient{
					instanceName:        scraper.config.InstanceName,
					SQL:                 scraper.sqlQuery,
					maxQuerySampleCount: 1000,
					lookbackTime:        20,
					topQueryCount:       200,
					maxRowsPerQuery:     100,
				},
				override: row,
			}
			seedTopQueryCacheForTests(scraper)
			logs, err := scraper.ScrapeLogs(t.Context())
			require.NoError(t, err)
			for _, event := range []string{"db.server.top_query", "db.server.query_sample"} {
				if val, ok := findLogAttr(logs, event, hashAttr); ok {
					got[event] = val
				}
			}
		}
		return got
	}

	for name, statement := range statements {
		t.Run(name, func(t *testing.T) {
			end := strconv.Itoa((utf16Bytes(statement) - 2))
			base := map[string]string{"query_text": statement, "statement_text": statement}
			withFull := map[string]string{
				"full_query_text":        statement,
				"statement_start_offset": "0",
				"statement_end_offset":   end,
				"full_query_text_head":   "",
			}
			maps.Copy(withFull, base)

			off := hashes(t, false, base)
			on := hashes(t, true, withFull)
			for _, event := range []string{"db.server.top_query", "db.server.query_sample"} {
				require.NotEmpty(t, off[event], "%s hash with the flag off", event)
				assert.Equal(t, on[event], off[event], "%s hash must not depend on collect_full_query_text", event)
			}
		})
	}

	// Statements that carry an APM comment (nr_service_guid) or parameter declarations in the batch text: the
	// statement text has neither, and neither may change the hash.
	const statement = "SELECT price FROM oltp.PRODUCTS WHERE product_id = 17"
	for name, before := range map[string]string{
		"apm comment before the statement":                 "/* nr_service_guid=G-1 */ ",
		"parameter declaration and apm comment":            "(@P0 int)/* nr_service_guid=G-1 */ ",
		"earlier statement and comment in the batch":       "SELECT 1; /* note */ ",
		"parameter declaration, no comment":                "(@P0 int)",
		"non ASCII text and comment before the statement":  "caf\u00e9 \U0001F600; /* nr_service_guid=G-2 */ ",
		"block comment with sql keywords before statement": "/* DELETE FROM x WHERE y = 1 */ ",
	} {
		t.Run(name, func(t *testing.T) {
			start := utf16Bytes(before)
			base := map[string]string{"query_text": statement, "statement_text": statement}
			withFull := map[string]string{
				"full_query_text":        before + statement,
				"statement_start_offset": strconv.Itoa(start),
				"statement_end_offset":   strconv.Itoa(start + (utf16Bytes(statement) - 2)),
				"full_query_text_head":   "",
			}
			maps.Copy(withFull, base)

			off := hashes(t, false, base)
			on := hashes(t, true, withFull)
			for _, event := range []string{"db.server.top_query", "db.server.query_sample"} {
				require.NotEmpty(t, off[event], "%s hash with the flag off", event)
				assert.Equal(t, on[event], off[event], "%s hash must not depend on collect_full_query_text", event)
			}
		})
	}
}

// newTopProcedureScraper builds a logs scraper with only the top procedure
// event enabled, so scrapers[0] is always the top procedure scraper.
func newTopProcedureScraper(t *testing.T) *sqlServerScraperHelper {
	t.Helper()

	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopProcedure.Enabled = true
	require.NoError(t, cfg.Validate())

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	require.NotEmpty(t, scrapers)

	scraper := scrapers[0]
	require.NotNil(t, scraper.cache)
	scraper.client = mockClient{
		instanceName: scraper.config.InstanceName,
		SQL:          scraper.sqlQuery,
	}
	return scraper
}

// seedProcedureCache primes the delta cache so the next scrape produces deltas rather
// than only seeding. Mirrors the key layout used by recordDatabaseTopProcedure; the
// fixture's procedures all live in database 5.
func seedProcedureCache(scraper *sqlServerScraperHelper, procedureID string, values map[string]int64) {
	const fixtureDatabaseID = "5"
	for column, value := range values {
		scraper.cacheAndDiff(fixtureDatabaseID, procedureID, "0", column, value)
	}
}

func TestTopProcedureQuery(t *testing.T) {
	scraper := newTopProcedureScraper(t)

	seedProcedureCache(scraper, "1234567", map[string]int64{
		"execution_count":      1000,
		"total_worker_time":    30_000_000,
		"total_elapsed_time":   60_000_000,
		"total_physical_reads": 100,
		"total_logical_reads":  400_000,
		"total_logical_writes": 500,
		"total_spills":         20,
	})
	seedProcedureCache(scraper, "7654321", map[string]int64{
		"execution_count":      200,
		"total_worker_time":    4_000_000,
		"total_elapsed_time":   8_000_000,
		"total_physical_reads": 5,
		"total_logical_reads":  15_000,
		"total_logical_writes": 3_000,
		"total_spills":         0,
	})

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)

	expectedFile := filepath.Join("testdata", "expectedTopProcedureQuery.yaml")
	// Uncomment line below to re-generate expected logs.
	// golden.WriteLogs(t, expectedFile, actualLogs)
	expectedLogs, err := golden.ReadLogs(expectedFile)
	require.NoError(t, err)
	require.NoError(t, plogtest.CompareLogs(expectedLogs, actualLogs, plogtest.IgnoreTimestamp()))

	records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	assert.Equal(t, "db.server.top_procedure", records.At(0).EventName())
}

// The first scrape has nothing to diff against, so it must only prime the cache.
func TestTopProcedureFirstScrapeSeedsCacheOnly(t *testing.T) {
	scraper := newTopProcedureScraper(t)

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 0, actualLogs.ResourceLogs().Len(), "first scrape should only seed the cache")
	assert.Positive(t, scraper.cache.Len(), "first scrape should have cached the procedure counters")
	assert.True(t, scraper.lastExecutionTimestamp.After(time.Unix(0, 0)),
		"a seeding scrape should still record its execution time")
}

// A scrape arriving before the interval elapses is skipped even when it has data to report.
func TestTopProcedureRespectsCollectionInterval(t *testing.T) {
	seed := func(scraper *sqlServerScraperHelper) {
		seedProcedureCache(scraper, "1234567", map[string]int64{
			"execution_count":      1000,
			"total_worker_time":    30_000_000,
			"total_elapsed_time":   60_000_000,
			"total_physical_reads": 100,
			"total_logical_reads":  400_000,
			"total_logical_writes": 500,
			"total_spills":         20,
		})
	}

	t.Run("skipped within the interval", func(t *testing.T) {
		scraper := newTopProcedureScraper(t)
		scraper.config.TopProcedureCollection.CollectionInterval = time.Minute
		seed(scraper)
		scraper.lastExecutionTimestamp = time.Now()

		actualLogs, err := scraper.ScrapeLogs(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 0, actualLogs.ResourceLogs().Len(), "scrape within the collection interval should be skipped")
	})

	t.Run("runs once the interval has elapsed", func(t *testing.T) {
		scraper := newTopProcedureScraper(t)
		scraper.config.TopProcedureCollection.CollectionInterval = time.Minute
		seed(scraper)
		scraper.lastExecutionTimestamp = time.Now().Add(-2 * time.Minute)

		actualLogs, err := scraper.ScrapeLogs(t.Context())
		require.NoError(t, err)
		assert.Positive(t, actualLogs.ResourceLogs().Len(), "scrape after the collection interval should run")
	})
}

// A procedure that has not executed since the last scrape has a zero execution delta
// and must be dropped rather than emitted with empty counters.
func TestTopProcedureSkipsUnexecutedProcedures(t *testing.T) {
	scraper := newTopProcedureScraper(t)

	// Seed with the fixture's own cumulative values so every delta is zero.
	seedProcedureCache(scraper, "1234567", map[string]int64{
		"execution_count":      1500,
		"total_worker_time":    45_000_000,
		"total_elapsed_time":   90_000_000,
		"total_physical_reads": 120,
		"total_logical_reads":  480_000,
		"total_logical_writes": 600,
		"total_spills":         24,
	})
	seedProcedureCache(scraper, "7654321", map[string]int64{
		"execution_count":      300,
		"total_worker_time":    6_000_000,
		"total_elapsed_time":   12_000_000,
		"total_physical_reads": 10,
		"total_logical_reads":  20_000,
		"total_logical_writes": 4_000,
		"total_spills":         0,
	})

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 0, actualLogs.ResourceLogs().Len(), "procedures with no new executions should not be reported")
}

// Procedures must be ranked by elapsed time accrued since the last scrape, not by the
// cumulative total the query orders on. usp_UpdateInventory has the smaller lifetime
// total but the larger delta here, so it is the one that survives a top count of 1.
func TestTopProcedureRanksByElapsedTimeDelta(t *testing.T) {
	scraper := newTopProcedureScraper(t)
	scraper.config.TopProcedureCollection.TopProcedureCount = 1

	seedProcedureCache(scraper, "1234567", map[string]int64{
		"execution_count":      1499,
		"total_worker_time":    44_999_000,
		"total_elapsed_time":   89_999_000, // delta of 1ms despite the largest total
		"total_physical_reads": 119,
		"total_logical_reads":  479_999,
		"total_logical_writes": 599,
		"total_spills":         23,
	})
	seedProcedureCache(scraper, "7654321", map[string]int64{
		"execution_count":      100,
		"total_worker_time":    1_000_000,
		"total_elapsed_time":   2_000_000, // delta of 10s
		"total_physical_reads": 1,
		"total_logical_reads":  1_000,
		"total_logical_writes": 100,
		"total_spills":         0,
	})

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)

	records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	require.Equal(t, 1, records.Len(), "top_procedure_count should cap the reported procedures")

	name, ok := records.At(0).Attributes().Get("sqlserver.procedure_name")
	require.True(t, ok)
	assert.Equal(t, "[sales].[usp_UpdateInventory]", name.Str(),
		"the procedure with the largest elapsed-time delta should win, not the largest cumulative total")
}

// procedureLookbackSeconds has no config knob of its own: on the first scrape it falls back to
// CollectionInterval, and afterwards it tracks the actual time since the last successful scrape
// (plus a fixed scheduling buffer), mirroring how oracledbreceiver derives its own lookback window.
func TestProcedureLookbackSeconds(t *testing.T) {
	t.Run("falls back to the collection interval on the first scrape", func(t *testing.T) {
		scraper := newTopProcedureScraper(t)
		scraper.config.TopProcedureCollection.CollectionInterval = 90 * time.Second

		assert.Equal(t, 90, scraper.procedureLookbackSeconds())
	})

	t.Run("tracks elapsed time since the last scrape plus the scheduling buffer", func(t *testing.T) {
		scraper := newTopProcedureScraper(t)
		scraper.lastExecutionTimestamp = time.Now().Add(-65 * time.Second)

		got := scraper.procedureLookbackSeconds()
		assert.GreaterOrEqual(t, got, 75, "expected roughly 65s elapsed plus a 10s buffer")
		assert.LessOrEqual(t, got, 80, "expected roughly 65s elapsed plus a 10s buffer, with some slack for test timing")
	})
}

func TestRecordTempDBMetrics(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Server = "0.0.0.0"
	cfg.Port = 1433
	assert.NoError(t, cfg.Validate())
	cfg.Metrics.SqlserverDatabaseTempdbSpace.Enabled = true

	scrapers, provider := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotEmpty(t, scrapers)
	defer func() { assert.NoError(t, provider.close()) }()

	var tempDBScraper *sqlServerScraperHelper
	for _, s := range scrapers {
		if s.sqlQuery == getSQLServerTempDBSpaceQuery() {
			tempDBScraper = s
			break
		}
	}
	assert.NotNil(t, tempDBScraper, "tempdb scraper should be present")

	err := tempDBScraper.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)
	defer assert.NoError(t, tempDBScraper.Shutdown(t.Context()))

	tempDBScraper.client = mockClient{
		SQL: tempDBScraper.sqlQuery,
	}

	actualMetrics, err := tempDBScraper.ScrapeMetrics(t.Context())
	assert.NoError(t, err)

	// 5 tempdb.space states (user_objects, internal_objects, version_store, free, mixed_extents)
	var totalDP int
	for i := 0; i < actualMetrics.ResourceMetrics().Len(); i++ {
		rm := actualMetrics.ResourceMetrics().At(i)
		for j := 0; j < rm.ScopeMetrics().Len(); j++ {
			sm := rm.ScopeMetrics().At(j)
			for k := 0; k < sm.Metrics().Len(); k++ {
				m := sm.Metrics().At(k)
				if m.Name() == metadata.MetricsInfo.SqlserverDatabaseTempdbSpace.Name {
					totalDP += m.Sum().DataPoints().Len()
				}
			}
		}
	}
	assert.Equal(t, 5, totalDP)
}

func TestRecordTempDBContentionMetrics(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Server = "0.0.0.0"
	cfg.Port = 1433
	assert.NoError(t, cfg.Validate())
	cfg.Metrics.SqlserverTempdbAllocationWaitersCount.Enabled = true

	scrapers, provider := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotEmpty(t, scrapers)
	defer func() { assert.NoError(t, provider.close()) }()

	var contentionScraper *sqlServerScraperHelper
	for _, s := range scrapers {
		if s.sqlQuery == getSQLServerTempDBContentionQuery() {
			contentionScraper = s
			break
		}
	}
	assert.NotNil(t, contentionScraper, "tempdb contention scraper should be present")

	err := contentionScraper.Start(t.Context(), componenttest.NewNopHost())
	assert.NoError(t, err)
	defer assert.NoError(t, contentionScraper.Shutdown(t.Context()))

	contentionScraper.client = mockClient{
		SQL: contentionScraper.sqlQuery,
	}

	actualMetrics, err := contentionScraper.ScrapeMetrics(t.Context())
	assert.NoError(t, err)

	// 4 allocation page types = 4 data points
	var totalDP int
	for i := 0; i < actualMetrics.ResourceMetrics().Len(); i++ {
		rm := actualMetrics.ResourceMetrics().At(i)
		for j := 0; j < rm.ScopeMetrics().Len(); j++ {
			sm := rm.ScopeMetrics().At(j)
			for k := 0; k < sm.Metrics().Len(); k++ {
				m := sm.Metrics().At(k)
				if m.Name() == metadata.MetricsInfo.SqlserverTempdbAllocationWaitersCount.Name {
					totalDP += m.Gauge().DataPoints().Len()
				}
			}
		}
	}
	assert.Equal(t, 4, totalDP)
}

// newProcedureDefinitionScraper builds a logs scraper with both the top procedure and
// procedure definition events enabled.
func newProcedureDefinitionScraper(t *testing.T) *sqlServerScraperHelper {
	t.Helper()

	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	enableSQLServerResourceAttributesForTests(&cfg.LogsBuilderConfig.ResourceAttributes)
	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.Events.DbServerTopProcedure.Enabled = true
	cfg.Events.DbServerProcedureDefinition.Enabled = true
	require.NoError(t, cfg.Validate())

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	require.NotEmpty(t, scrapers)

	scraper := scrapers[0]
	require.NotNil(t, scraper.cache)
	scraper.client = mockClient{
		SQL: scraper.sqlQuery,
	}
	return scraper
}

func TestProcedureDefinitionEvent(t *testing.T) {
	scraper := newProcedureDefinitionScraper(t)

	seedProcedureCache(scraper, "1234567", map[string]int64{
		"execution_count":      1000,
		"total_worker_time":    30_000_000,
		"total_elapsed_time":   60_000_000,
		"total_physical_reads": 100,
		"total_logical_reads":  400_000,
		"total_logical_writes": 500,
		"total_spills":         20,
	})
	seedProcedureCache(scraper, "7654321", map[string]int64{
		"execution_count":      200,
		"total_worker_time":    4_000_000,
		"total_elapsed_time":   8_000_000,
		"total_physical_reads": 5,
		"total_logical_reads":  15_000,
		"total_logical_writes": 3_000,
		"total_spills":         0,
	})

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)

	expectedFile := filepath.Join("testdata", "expectedProcedureDefinition.yaml")
	// Uncomment line below to re-generate expected logs.
	// golden.WriteLogs(t, expectedFile, actualLogs)
	expectedLogs, err := golden.ReadLogs(expectedFile)
	require.NoError(t, err)
	require.NoError(t, plogtest.CompareLogs(expectedLogs, actualLogs, plogtest.IgnoreTimestamp()))

	records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()

	// Verify both event types are present: top_procedure followed by procedure_definition.
	eventNames := make([]string, records.Len())
	for i := range records.Len() {
		eventNames[i] = records.At(i).EventName()
	}
	assert.Contains(t, eventNames, "db.server.top_procedure")
	assert.Contains(t, eventNames, "db.server.procedure_definition")
}

func TestProcedureDefinitionNotEmittedWhenDisabled(t *testing.T) {
	// Use the standard top-procedure scraper which has procedure_definition disabled.
	scraper := newTopProcedureScraper(t)

	seedProcedureCache(scraper, "1234567", map[string]int64{
		"execution_count":      1000,
		"total_worker_time":    30_000_000,
		"total_elapsed_time":   60_000_000,
		"total_physical_reads": 100,
		"total_logical_reads":  400_000,
		"total_logical_writes": 500,
		"total_spills":         20,
	})

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)

	records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	for i := range records.Len() {
		assert.NotEqual(t, "db.server.procedure_definition", records.At(i).EventName(),
			"procedure_definition event must not be emitted when disabled")
	}
}

func TestProcedureDefinitionEmptyDefinition(t *testing.T) {
	scraper := newProcedureDefinitionScraper(t)
	scraper.client = mockClient{
		SQL:                  scraper.sqlQuery,
		procedureFixtureFile: "topProcedureQueryEmptyDefinition.txt",
	}

	seedProcedureCache(scraper, "1234567", map[string]int64{
		"execution_count":      1000,
		"total_worker_time":    30_000_000,
		"total_elapsed_time":   60_000_000,
		"total_physical_reads": 100,
		"total_logical_reads":  400_000,
		"total_logical_writes": 500,
		"total_spills":         20,
	})

	actualLogs, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)

	records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	for i := range records.Len() {
		if records.At(i).EventName() == "db.server.procedure_definition" {
			def, ok := records.At(i).Attributes().Get("sqlserver.procedure.definition")
			require.True(t, ok)
			assert.Empty(t, def.Str(), "empty definition should be emitted as an empty string")
			return
		}
	}
	t.Fatal("expected at least one db.server.procedure_definition event")
}

func TestRecordWorkerThreadMetrics(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Server = "0.0.0.0"
	cfg.Port = 1433
	assert.NoError(t, cfg.Validate())
	cfg.Metrics.SqlserverWorkerThreadCount.Enabled = true
	cfg.Metrics.SqlserverWorkerRequestCount.Enabled = true
	cfg.Metrics.SqlserverThreadPoolTaskCount.Enabled = true

	scrapers, provider := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	assert.NotEmpty(t, scrapers)
	defer func() { assert.NoError(t, provider.close()) }()

	var workerScraper *sqlServerScraperHelper
	for _, s := range scrapers {
		if s.sqlQuery == getSQLServerWorkerThreadsQuery(cfg.InstanceName) {
			workerScraper = s
			break
		}
	}
	require.NotNil(t, workerScraper, "worker threads scraper should be present")

	require.NoError(t, workerScraper.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, workerScraper.Shutdown(t.Context())) }()

	workerScraper.client = mockClient{
		instanceName: cfg.InstanceName,
		SQL:          workerScraper.sqlQuery,
	}

	actualMetrics, err := workerScraper.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	expectedFile := filepath.Join("testdata", "expectedWorkerThreads.yaml")
	// Uncomment line below to re-generate expected metrics.
	// golden.WriteMetrics(t, expectedFile, actualMetrics)
	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)

	assert.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder()), expectedFile)
}

func TestIsWorkerThreadsQueryEnabled(t *testing.T) {
	assert.False(t, isWorkerThreadsQueryEnabled(nil))

	metrics := &metadata.MetricsConfig{}
	assert.False(t, isWorkerThreadsQueryEnabled(metrics))

	metrics.SqlserverWorkerThreadCount.Enabled = true
	assert.True(t, isWorkerThreadsQueryEnabled(metrics))

	metrics.SqlserverWorkerThreadCount.Enabled = false
	metrics.SqlserverWorkerRequestCount.Enabled = true
	assert.True(t, isWorkerThreadsQueryEnabled(metrics))

	metrics.SqlserverWorkerRequestCount.Enabled = false
	metrics.SqlserverThreadPoolTaskCount.Enabled = true
	assert.True(t, isWorkerThreadsQueryEnabled(metrics))
}
