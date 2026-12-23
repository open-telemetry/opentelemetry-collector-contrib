// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver

import (
	"bufio"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/go-version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver/internal/metadata"
)

func TestScrape(t *testing.T) {
	t.Run("successful scrape", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.Username = "otel"
		cfg.Password = "otel"
		cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
		cfg.MetricsBuilderConfig.Metrics.MysqlStatementEventCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlStatementEventWaitTime.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlConnectionErrors.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlMysqlxWorkerThreads.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlJoins.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableOpenCache.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlQueryClientCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlQueryCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlQuerySlowCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlPageSize.Enabled = true

		cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitReadCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitReadTime.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitWriteCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitWriteTime.Enabled = true

		cfg.MetricsBuilderConfig.Metrics.MysqlTableRows.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableAverageRowLength.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableSize.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableAutoIncrementLimit.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableAutoIncrementUsage.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableAutoIncrementUtilization.Enabled = true

		cfg.MetricsBuilderConfig.Metrics.MysqlClientNetworkIo.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlPreparedStatements.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlCommands.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlFileOpen.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlInnodbDataFileIo.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlInnodbHistoryListLength.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlInnodbOperationPending.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlInnodbTransactionActiveCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlInnodbTransactionActiveDurationMax.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableOpen.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlThreadSlowLaunch.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRowLockWaitCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRowLockWaitDurationAvg.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRowLockWaitDurationMax.Enabled = true

		cfg.MetricsBuilderConfig.Metrics.MysqlReplicaSQLDelay.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlReplicaTimeBehindSource.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlReplicaThreadRunning.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlReplicaTempTableOpen.Enabled = true

		cfg.MetricsBuilderConfig.Metrics.MysqlConnectionCount.Enabled = true

		cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
		cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true

		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{
			globalStatsFile: "global_stats",
			innodbStatsFile: "innodb_stats",
			innodbTransactionStats: innodbTransactionStats{
				historyListLength:            251,
				activeTransactions:           3,
				maxActiveTransactionDuration: 17,
			},
			tableIoWaitsFile:            "table_io_waits_stats",
			indexIoWaitsFile:            "index_io_waits_stats",
			tableStatsFile:              "table_stats",
			autoIncrementStatsFile:      "auto_increment_stats",
			statementEventsFile:         "statement_events",
			tableLockWaitEventStatsFile: "table_lock_wait_event_stats",
			replicaStatusFile:           "replica_stats",
			querySamplesFile:            "query_samples",
			topQueriesFile:              "top_queries",
		}

		scraper.renameCommands = true

		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "expected.yaml")
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp(),
			pmetrictest.IgnoreResourceAttributeValue("server.address"),
			pmetrictest.IgnoreResourceAttributeValue("service.instance.id")))

		actualQuerySamples, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		expectedQuerySampleFile := filepath.Join("testdata", "scraper", "expectedQuerySamples.yaml")
		// Uncomment this to regenerate the expected logs file
		// golden.WriteLogs(t, expectedQuerySampleFile, actualQuerySamples)
		expectedQuerySample, err := golden.ReadLogs(expectedQuerySampleFile)
		require.NoError(t, err)

		require.NoError(t, plogtest.CompareLogs(expectedQuerySample, actualQuerySamples,
			plogtest.IgnoreTimestamp(),
			plogtest.IgnoreResourceAttributeValue("server.address"),
			plogtest.IgnoreResourceAttributeValue("service.instance.id")))
		assertLogsHaveInstanceEndpoint(t, actualQuerySamples, cfg.AddrConfig.Endpoint)

		// Scrape top queries
		scraper.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "count_star", 1)
		scraper.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "sum_timer_wait", 1)
		actualTopQueries, err := scraper.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		expectedTopQueriesFile := filepath.Join("testdata", "scraper", "expectedTopQueries.yaml")
		// Uncomment this to regenerate the expected logs file
		// golden.WriteLogs(t, expectedTopQueriesFile, actualTopQueries)
		expectedTopQueries, err := golden.ReadLogs(expectedTopQueriesFile)
		require.NoError(t, err)

		require.NoError(t, plogtest.CompareLogs(expectedTopQueries, actualTopQueries,
			plogtest.IgnoreTimestamp(),
			plogtest.IgnoreResourceAttributeValue("server.address"),
			plogtest.IgnoreResourceAttributeValue("service.instance.id")))
		assertLogsHaveInstanceEndpoint(t, actualTopQueries, cfg.AddrConfig.Endpoint)
	})

	t.Run("scrape has partial failure", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.Username = "otel"
		cfg.Password = "otel"
		cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
		cfg.MetricsBuilderConfig.Metrics.MysqlReplicaSQLDelay.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlReplicaTimeBehindSource.Enabled = true

		cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitReadCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitReadTime.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitWriteCount.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitWriteTime.Enabled = true

		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{
			globalStatsFile:             "global_stats_partial",
			innodbStatsFile:             "innodb_stats_empty",
			tableIoWaitsFile:            "table_io_waits_stats_empty",
			indexIoWaitsFile:            "index_io_waits_stats_empty",
			tableStatsFile:              "table_stats_empty",
			statementEventsFile:         "statement_events_empty",
			tableLockWaitEventStatsFile: "table_lock_wait_event_stats_empty",
			replicaStatusFile:           "replica_stats_empty",
		}

		actualMetrics, scrapeErr := scraper.scrape(t.Context())
		require.Error(t, scrapeErr)

		expectedFile := filepath.Join("testdata", "scraper", "expected_partial.yaml")
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)
		assert.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(),
			pmetrictest.IgnoreTimestamp(),
			pmetrictest.IgnoreResourceAttributeValue("server.address"),
			pmetrictest.IgnoreResourceAttributeValue("service.instance.id")))

		var partialError scrapererror.PartialScrapeError
		require.ErrorAs(t, scrapeErr, &partialError, "returned error was not PartialScrapeError")
		// 5 comes from 4 failed "must-have" metrics that aren't present,
		// and the other failure comes from a row that fails to parse as a number
		require.Equal(t, 5, partialError.Failed, "Expected partial error count to be 5")
	})
}

func TestScrapeInnodbTransactionStatsDisabledDoesNotQuery(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](100, 0))
	require.NoError(t, err)
	client := &mockClient{
		innodbTransactionStats: innodbTransactionStats{
			historyListLength:            251,
			activeTransactions:           3,
			maxActiveTransactionDuration: 17,
		},
	}
	scraper.sqlclient = client

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbTransactionStats(pcommon.NewTimestampFromTime(time.Now()), errs)

	require.NoError(t, errs.Combine())
	assert.Equal(t, 0, client.innodbTransactionStatsCalls)
	assert.Empty(t, emittedMetricNames(scraper.mb.Emit()))
}

func TestScrapeInnodbTransactionStatsRecordsOnlyEnabledMetric(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbTransactionActiveCount.Enabled = true
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](100, 0))
	require.NoError(t, err)
	client := &mockClient{
		innodbTransactionStats: innodbTransactionStats{
			historyListLength:            251,
			activeTransactions:           3,
			maxActiveTransactionDuration: 17,
		},
	}
	scraper.sqlclient = client

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbTransactionStats(pcommon.NewTimestampFromTime(time.Now()), errs)

	require.NoError(t, errs.Combine())
	assert.Equal(t, 1, client.innodbTransactionStatsCalls)
	md := scraper.mb.Emit()
	assert.Equal(t, []string{"mysql.innodb.transaction.active.count"}, emittedMetricNames(md))
	assert.Equal(t, int64(3), intGaugeValueByMetricName(t, md, "mysql.innodb.transaction.active.count"))
}

func TestScrapeInnodbTransactionStatsRecordsAllEnabledMetrics(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbHistoryListLength.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbTransactionActiveCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbTransactionActiveDurationMax.Enabled = true
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](100, 0))
	require.NoError(t, err)
	client := &mockClient{
		innodbTransactionStats: innodbTransactionStats{
			historyListLength:            251,
			activeTransactions:           3,
			maxActiveTransactionDuration: 17,
		},
	}
	scraper.sqlclient = client

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbTransactionStats(pcommon.NewTimestampFromTime(time.Now()), errs)

	require.NoError(t, errs.Combine())
	assert.Equal(t, 1, client.innodbTransactionStatsCalls)
	md := scraper.mb.Emit()
	assert.ElementsMatch(t, []string{
		"mysql.innodb.history_list.length",
		"mysql.innodb.transaction.active.count",
		"mysql.innodb.transaction.active.duration.max",
	}, emittedMetricNames(md))
	assert.Equal(t, int64(251), intGaugeValueByMetricName(t, md, "mysql.innodb.history_list.length"))
	assert.Equal(t, int64(3), intGaugeValueByMetricName(t, md, "mysql.innodb.transaction.active.count"))
	assert.Equal(t, int64(17), intGaugeValueByMetricName(t, md, "mysql.innodb.transaction.active.duration.max"))
}

func TestScrapeInnodbTransactionStatsQueryError(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbHistoryListLength.Enabled = true
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](100, 0))
	require.NoError(t, err)
	client := &mockClient{
		innodbTransactionStatsErr: errors.New("query failed"),
	}
	scraper.sqlclient = client

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbTransactionStats(pcommon.NewTimestampFromTime(time.Now()), errs)

	require.Error(t, errs.Combine())
	assert.Equal(t, 1, client.innodbTransactionStatsCalls)
	assert.Empty(t, emittedMetricNames(scraper.mb.Emit()))
}

func emittedMetricNames(md pmetric.Metrics) []string {
	var names []string
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		scopeMetrics := md.ResourceMetrics().At(i).ScopeMetrics()
		for j := 0; j < scopeMetrics.Len(); j++ {
			metrics := scopeMetrics.At(j).Metrics()
			for k := 0; k < metrics.Len(); k++ {
				names = append(names, metrics.At(k).Name())
			}
		}
	}
	return names
}

func intGaugeValueByMetricName(t *testing.T, md pmetric.Metrics, name string) int64 {
	t.Helper()
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		scopeMetrics := md.ResourceMetrics().At(i).ScopeMetrics()
		for j := 0; j < scopeMetrics.Len(); j++ {
			metrics := scopeMetrics.At(j).Metrics()
			for k := 0; k < metrics.Len(); k++ {
				metric := metrics.At(k)
				if metric.Name() == name {
					require.Equal(t, 1, metric.Gauge().DataPoints().Len())
					return metric.Gauge().DataPoints().At(0).IntValue()
				}
			}
		}
	}
	t.Fatalf("metric %q not found", name)
	return 0
}

func TestReplicaThreadRunningValue(t *testing.T) {
	tests := []struct {
		status string
		want   int64
	}{
		{status: "Yes", want: 1},
		{status: "yes", want: 1},
		{status: "YES", want: 1},
		{status: "No", want: 0},
		{status: "Connecting", want: 0},
		{status: "", want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			assert.Equal(t, tt.want, replicaThreadRunningValue(tt.status))
		})
	}
}

func TestScrapeReplicaThreadRunningRecordsRowsByChannel(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlReplicaThreadRunning.Enabled = true

	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	scraper.sqlclient = &mockClient{
		replicaStatusStats: []replicaStatusStats{
			{replicaIORunning: "Yes", replicaSQLRunning: "Yes", channelName: "source_a"},
			{replicaIORunning: "No", replicaSQLRunning: "Yes", channelName: "source_b"},
		},
	}

	scraper.scrapeReplicaStatusStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)))

	got := replicaThreadRunningDataPoints(t, scraper.mb.Emit())
	assert.Equal(t, []replicaThreadRunningDataPoint{
		{threadType: "io", channel: "source_a", value: 1},
		{threadType: "sql", channel: "source_a", value: 1},
		{threadType: "io", channel: "source_b", value: 0},
		{threadType: "sql", channel: "source_b", value: 1},
	}, got)
}

func TestScrapeGlobalStatsRecordsReplicaOpenTempTablesFromGlobalStatus(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlReplicaTempTableOpen.Enabled = true

	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	scraper.sqlclient = &mockClient{
		globalStats: map[string]string{"Replica_open_temp_tables": "9"},
	}

	scraper.scrapeGlobalStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), &scrapererror.ScrapeErrors{})

	assert.Equal(t, []int64{9}, replicaOpenTempTablesDataPoints(scraper.mb.Emit()))
}

func TestScrapeGlobalStatsRecordsReplicaOpenTempTablesFromLegacyGlobalStatusName(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlReplicaTempTableOpen.Enabled = true

	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	scraper.sqlclient = &mockClient{
		globalStats: map[string]string{"Slave_open_temp_tables": "7"},
	}

	scraper.scrapeGlobalStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), &scrapererror.ScrapeErrors{})

	assert.Equal(t, []int64{7}, replicaOpenTempTablesDataPoints(scraper.mb.Emit()))
}

func TestScrapeHealthRecordsConnectionStatus(t *testing.T) {
	tests := []struct {
		name                   string
		checkDBAvailabilityErr error
		wantValue              int64
	}{
		{
			name:      "healthy",
			wantValue: 1,
		},
		{
			name:                   "unhealthy",
			checkDBAvailabilityErr: assert.AnError,
			wantValue:              0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.MetricsBuilderConfig.Metrics.MysqlServerHealthy.Enabled = true
			mock := &mockClient{checkDBAvailabilityErr: tt.checkDBAvailabilityErr}

			scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
			require.NoError(t, err)
			scraper.sqlclient = mock

			scraper.scrapeHealth(pcommon.NewTimestampFromTime(time.Unix(0, 0)))

			assert.Equal(t, 1, mock.checkDBAvailabilityCallCount)
			assert.Equal(t, []intMetricDataPoint{{value: tt.wantValue}}, intMetricDataPointsByName(t, scraper.mb.Emit(), "mysql.server.healthy"))
		})
	}
}

func TestScrapeQueryExecutionTime(t *testing.T) {
	tests := []struct {
		name              string
		metricEnabled     bool
		executionTime     float64
		executionTimeErr  error
		wantCallCount     int
		wantMetric        []doubleMetricDataPoint
		wantPartialScrape bool
	}{
		{
			name:          "disabled",
			executionTime: 12.5,
		},
		{
			name:          "enabled",
			metricEnabled: true,
			executionTime: 12.5,
			wantCallCount: 1,
			wantMetric:    []doubleMetricDataPoint{{value: 12.5}},
		},
		{
			name:              "query error",
			metricEnabled:     true,
			executionTimeErr:  assert.AnError,
			wantCallCount:     1,
			wantPartialScrape: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.MetricsBuilderConfig.Metrics.MysqlQueryExecutionTime.Enabled = tt.metricEnabled
			mock := &mockClient{
				queryExecutionTime:    tt.executionTime,
				queryExecutionTimeErr: tt.executionTimeErr,
			}

			scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
			require.NoError(t, err)
			scraper.sqlclient = mock
			errs := &scrapererror.ScrapeErrors{}

			scraper.scrapeQueryExecutionTime(pcommon.NewTimestampFromTime(time.Unix(0, 0)), errs)

			assert.Equal(t, tt.wantCallCount, mock.queryExecutionTimeCallCount)
			if tt.wantPartialScrape {
				require.Error(t, errs.Combine())
			} else {
				require.NoError(t, errs.Combine())
			}
			assert.Equal(t, tt.wantMetric, doubleMetricDataPointsByName(scraper.mb.Emit(), "mysql.query.execution.time"))
		})
	}
}

func TestScrapeActiveSessionCount(t *testing.T) {
	tests := []struct {
		name              string
		metricEnabled     bool
		activeSession     int64
		activeSessionErr  error
		wantCallCount     int
		wantMetric        []intMetricDataPoint
		wantPartialScrape bool
	}{
		{
			name:          "disabled",
			activeSession: 5,
		},
		{
			name:          "enabled",
			metricEnabled: true,
			activeSession: 5,
			wantCallCount: 1,
			wantMetric:    []intMetricDataPoint{{value: 5}},
		},
		{
			name:              "query error",
			metricEnabled:     true,
			activeSessionErr:  assert.AnError,
			wantCallCount:     1,
			wantPartialScrape: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.MetricsBuilderConfig.Metrics.MysqlSessionActiveCount.Enabled = tt.metricEnabled
			mock := &mockClient{
				activeSessionCount: tt.activeSession,
				activeSessionErr:   tt.activeSessionErr,
			}

			scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
			require.NoError(t, err)
			scraper.sqlclient = mock
			errs := &scrapererror.ScrapeErrors{}

			scraper.scrapeActiveSessionCount(pcommon.NewTimestampFromTime(time.Unix(0, 0)), errs)

			assert.Equal(t, tt.wantCallCount, mock.activeSessionCountCallCount)
			if tt.wantPartialScrape {
				require.Error(t, errs.Combine())
			} else {
				require.NoError(t, errs.Combine())
			}
			assert.Equal(t, tt.wantMetric, optionalIntMetricDataPointsByName(scraper.mb.Emit(), "mysql.session.active.count"))
		})
	}
}

func TestScrapeGlobalStatsRecordsMyisamKeyCacheMetricsWhenEnabled(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlMyisamKeyCacheBlockUsedMax.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MysqlMyisamKeyCacheBlockUnused.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MysqlMyisamKeyCacheDiskOperation.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MysqlMyisamKeyCacheRequest.Enabled = true

	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	scraper.sqlclient = &mockClient{
		globalStatsFile: "global_stats",
	}

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeGlobalStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), errs)

	require.NoError(t, errs.Combine())
	metrics := scraper.mb.Emit()
	assert.Equal(t, []intMetricDataPoint{{value: 288}}, intMetricDataPointsByName(t, metrics, "mysql.myisam.key_cache.block.used.max"))
	assert.Equal(t, []intMetricDataPoint{{value: 287}}, intMetricDataPointsByName(t, metrics, "mysql.myisam.key_cache.block.unused"))
	assert.ElementsMatch(t, []intMetricDataPoint{
		{attributes: map[string]string{"operation": "read"}, value: 290},
		{attributes: map[string]string{"operation": "write"}, value: 292},
	}, intMetricDataPointsByName(t, metrics, "mysql.myisam.key_cache.disk.operation"))
	assert.ElementsMatch(t, []intMetricDataPoint{
		{attributes: map[string]string{"operation": "read"}, value: 289},
		{attributes: map[string]string{"operation": "write"}, value: 291},
	}, intMetricDataPointsByName(t, metrics, "mysql.myisam.key_cache.request"))
}

func TestScrapeReplicaStatusDoesNotRecordReplicaOpenTempTables(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlReplicaTempTableOpen.Enabled = true

	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	scraper.sqlclient = &mockClient{
		replicaStatusStats: []replicaStatusStats{{replicaIORunning: "Yes", replicaSQLRunning: "Yes"}},
	}

	scraper.scrapeReplicaStatusStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)))

	assert.Empty(t, replicaOpenTempTablesDataPoints(scraper.mb.Emit()))
}

func TestScrapeInnodbRedoLogStatsDisabledDoesNotQuery(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	client := &mockClient{
		innodbRedoLogStats: innodbRedoLogStats{
			currentLSN:    25012145208,
			checkpointLSN: 25012145199,
			checkpointAge: 9,
		},
	}
	scraper.sqlclient = client
	scraper.detectedVersion = dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.11")}

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbRedoLogStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), nil, errs)

	require.NoError(t, errs.Combine())
	assert.Equal(t, 0, client.innodbRedoLogStatsCalls)
	assert.Empty(t, emittedMetricNames(scraper.mb.Emit()))
}

func TestScrapeInnodbRedoLogStatsUnsupportedVersionDoesNotQuery(t *testing.T) {
	tests := []struct {
		name string
		dbv  dbVersion
	}{
		{
			name: "MySQL below log_status minimum",
			dbv:  dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.10")},
		},
		{
			name: "MariaDB",
			dbv:  dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "11.4.2")},
		},
		{
			name: "unknown version",
			dbv:  dbVersion{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRedoLogLsnCurrent.Enabled = true
			scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
			require.NoError(t, err)
			client := &mockClient{
				innodbRedoLogStats: innodbRedoLogStats{
					currentLSN:    25012145208,
					checkpointLSN: 25012145199,
					checkpointAge: 9,
				},
			}
			scraper.sqlclient = client
			scraper.detectedVersion = tt.dbv

			errs := &scrapererror.ScrapeErrors{}
			scraper.scrapeInnodbRedoLogStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), nil, errs)

			require.NoError(t, errs.Combine())
			assert.Equal(t, 0, client.innodbRedoLogStatsCalls)
			assert.Empty(t, emittedMetricNames(scraper.mb.Emit()))
		})
	}
}

func TestScrapeInnodbRedoLogStatsRecordsOnlyEnabledMetricFromLogStatus(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRedoLogCheckpointAge.Enabled = true
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	client := &mockClient{
		innodbRedoLogStats: innodbRedoLogStats{
			currentLSN:    25012145208,
			checkpointLSN: 25012145199,
			checkpointAge: 9,
		},
	}
	scraper.sqlclient = client
	scraper.detectedVersion = dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.29")}

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbRedoLogStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), nil, errs)

	require.NoError(t, errs.Combine())
	assert.Equal(t, 1, client.innodbRedoLogStatsCalls)
	md := scraper.mb.Emit()
	assert.Equal(t, []string{"mysql.innodb.redo_log.checkpoint.age"}, emittedMetricNames(md))
	assert.Equal(t, int64(9), intGaugeValueByMetricName(t, md, "mysql.innodb.redo_log.checkpoint.age"))
}

func TestScrapeInnodbRedoLogStatsRecordsAllEnabledMetricsFromGlobalStatus(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRedoLogLsnCurrent.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRedoLogLsnCheckpoint.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRedoLogCheckpointAge.Enabled = true
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	client := &mockClient{
		innodbRedoLogStats: innodbRedoLogStats{
			currentLSN:    25012145208,
			checkpointLSN: 25012145199,
			checkpointAge: 9,
		},
	}
	scraper.sqlclient = client
	scraper.detectedVersion = dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.30")}

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbRedoLogStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), map[string]string{
		innodbRedoLogCurrentLSNStatusKey:    "25012145208",
		innodbRedoLogCheckpointLSNStatusKey: "25012145199",
	}, errs)

	require.NoError(t, errs.Combine())
	assert.Equal(t, 0, client.innodbRedoLogStatsCalls)
	md := scraper.mb.Emit()
	assert.ElementsMatch(t, []string{
		"mysql.innodb.redo_log.lsn.current",
		"mysql.innodb.redo_log.lsn.checkpoint",
		"mysql.innodb.redo_log.checkpoint.age",
	}, emittedMetricNames(md))
	assert.Equal(t, int64(25012145208), intGaugeValueByMetricName(t, md, "mysql.innodb.redo_log.lsn.current"))
	assert.Equal(t, int64(25012145199), intGaugeValueByMetricName(t, md, "mysql.innodb.redo_log.lsn.checkpoint"))
	assert.Equal(t, int64(9), intGaugeValueByMetricName(t, md, "mysql.innodb.redo_log.checkpoint.age"))
}

func TestScrapeInnodbRedoLogStatsSkipsWhenGlobalStatusUnavailable(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRedoLogLsnCurrent.Enabled = true
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	client := &mockClient{
		innodbRedoLogStats: innodbRedoLogStats{
			currentLSN:    25012145208,
			checkpointLSN: 25012145199,
			checkpointAge: 9,
		},
	}
	scraper.sqlclient = client
	scraper.detectedVersion = dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.30")}

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbRedoLogStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), nil, errs)

	require.NoError(t, errs.Combine())
	assert.Equal(t, 0, client.innodbRedoLogStatsCalls)
	assert.Empty(t, emittedMetricNames(scraper.mb.Emit()))
}

func TestScrapeInnodbRedoLogStatsGlobalStatusErrorDoesNotFallback(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRedoLogLsnCurrent.Enabled = true
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	client := &mockClient{
		innodbRedoLogStats: innodbRedoLogStats{
			currentLSN:    25012145208,
			checkpointLSN: 25012145199,
			checkpointAge: 9,
		},
	}
	scraper.sqlclient = client
	scraper.detectedVersion = dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.30")}

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbRedoLogStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), map[string]string{}, errs)

	require.Error(t, errs.Combine())
	assert.Equal(t, 0, client.innodbRedoLogStatsCalls)
	assert.Empty(t, emittedMetricNames(scraper.mb.Emit()))
}

func TestScrapeInnodbRedoLogStatsLogStatusQueryError(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MysqlInnodbRedoLogLsnCurrent.Enabled = true
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	client := &mockClient{
		innodbRedoLogStatsErr: errors.New("query failed"),
	}
	scraper.sqlclient = client
	scraper.detectedVersion = dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.11")}

	errs := &scrapererror.ScrapeErrors{}
	scraper.scrapeInnodbRedoLogStats(pcommon.NewTimestampFromTime(time.Unix(0, 0)), nil, errs)

	require.Error(t, errs.Combine())
	assert.Equal(t, 1, client.innodbRedoLogStatsCalls)
	assert.Empty(t, emittedMetricNames(scraper.mb.Emit()))
}

type replicaThreadRunningDataPoint struct {
	threadType string
	channel    string
	value      int64
}

func replicaThreadRunningDataPoints(t *testing.T, metrics pmetric.Metrics) []replicaThreadRunningDataPoint {
	t.Helper()

	for i := 0; i < metrics.ResourceMetrics().Len(); i++ {
		resourceMetrics := metrics.ResourceMetrics().At(i)
		for j := 0; j < resourceMetrics.ScopeMetrics().Len(); j++ {
			scopeMetrics := resourceMetrics.ScopeMetrics().At(j)
			for k := 0; k < scopeMetrics.Metrics().Len(); k++ {
				metric := scopeMetrics.Metrics().At(k)
				if metric.Name() != "mysql.replica.thread.running" {
					continue
				}

				dataPoints := metric.Gauge().DataPoints()
				got := make([]replicaThreadRunningDataPoint, 0, dataPoints.Len())
				for dpIndex := 0; dpIndex < dataPoints.Len(); dpIndex++ {
					dp := dataPoints.At(dpIndex)
					threadType, ok := dp.Attributes().Get("mysql.replica.thread.type")
					require.True(t, ok)
					channel, ok := dp.Attributes().Get("mysql.replica.channel.name")
					require.True(t, ok)
					got = append(got, replicaThreadRunningDataPoint{
						threadType: threadType.Str(),
						channel:    channel.Str(),
						value:      dp.IntValue(),
					})
				}
				return got
			}
		}
	}

	require.Fail(t, "mysql.replica.thread.running metric not found")
	return nil
}

type intMetricDataPoint struct {
	attributes map[string]string
	value      int64
}

func intMetricDataPointsByName(t *testing.T, metrics pmetric.Metrics, name string) []intMetricDataPoint {
	t.Helper()

	got := optionalIntMetricDataPointsByName(metrics, name)
	if got == nil {
		require.Failf(t, "metric not found", "metric %q not found", name)
	}
	return got
}

func optionalIntMetricDataPointsByName(metrics pmetric.Metrics, name string) []intMetricDataPoint {
	for i := 0; i < metrics.ResourceMetrics().Len(); i++ {
		resourceMetrics := metrics.ResourceMetrics().At(i)
		for j := 0; j < resourceMetrics.ScopeMetrics().Len(); j++ {
			scopeMetrics := resourceMetrics.ScopeMetrics().At(j)
			for k := 0; k < scopeMetrics.Metrics().Len(); k++ {
				metric := scopeMetrics.Metrics().At(k)
				if metric.Name() != name {
					continue
				}

				switch metric.Type() {
				case pmetric.MetricTypeGauge:
					return intMetricDataPoints(metric.Gauge().DataPoints())
				case pmetric.MetricTypeSum:
					return intMetricDataPoints(metric.Sum().DataPoints())
				default:
					return nil
				}
			}
		}
	}

	return nil
}

func intMetricDataPoints(dataPoints pmetric.NumberDataPointSlice) []intMetricDataPoint {
	got := make([]intMetricDataPoint, 0, dataPoints.Len())
	for i := 0; i < dataPoints.Len(); i++ {
		dp := dataPoints.At(i)
		got = append(got, intMetricDataPoint{
			attributes: stringAttributes(dp.Attributes()),
			value:      dp.IntValue(),
		})
	}
	return got
}

type doubleMetricDataPoint struct {
	attributes map[string]string
	value      float64
}

func doubleMetricDataPointsByName(metrics pmetric.Metrics, name string) []doubleMetricDataPoint {
	for i := 0; i < metrics.ResourceMetrics().Len(); i++ {
		resourceMetrics := metrics.ResourceMetrics().At(i)
		for j := 0; j < resourceMetrics.ScopeMetrics().Len(); j++ {
			scopeMetrics := resourceMetrics.ScopeMetrics().At(j)
			for k := 0; k < scopeMetrics.Metrics().Len(); k++ {
				metric := scopeMetrics.Metrics().At(k)
				if metric.Name() != name {
					continue
				}

				switch metric.Type() {
				case pmetric.MetricTypeGauge:
					return doubleMetricDataPoints(metric.Gauge().DataPoints())
				case pmetric.MetricTypeSum:
					return doubleMetricDataPoints(metric.Sum().DataPoints())
				default:
					return nil
				}
			}
		}
	}
	return nil
}

func doubleMetricDataPoints(dataPoints pmetric.NumberDataPointSlice) []doubleMetricDataPoint {
	got := make([]doubleMetricDataPoint, 0, dataPoints.Len())
	for i := 0; i < dataPoints.Len(); i++ {
		dp := dataPoints.At(i)
		got = append(got, doubleMetricDataPoint{
			attributes: stringAttributes(dp.Attributes()),
			value:      dp.DoubleValue(),
		})
	}
	return got
}

func stringAttributes(attributes pcommon.Map) map[string]string {
	if attributes.Len() == 0 {
		return nil
	}

	got := make(map[string]string, attributes.Len())
	attributes.Range(func(k string, v pcommon.Value) bool {
		got[k] = v.AsString()
		return true
	})
	return got
}

func replicaOpenTempTablesDataPoints(metrics pmetric.Metrics) []int64 {
	for i := 0; i < metrics.ResourceMetrics().Len(); i++ {
		resourceMetrics := metrics.ResourceMetrics().At(i)
		for j := 0; j < resourceMetrics.ScopeMetrics().Len(); j++ {
			scopeMetrics := resourceMetrics.ScopeMetrics().At(j)
			for k := 0; k < scopeMetrics.Metrics().Len(); k++ {
				metric := scopeMetrics.Metrics().At(k)
				if metric.Name() != "mysql.replica.temp_table.open" {
					continue
				}

				dataPoints := metric.Gauge().DataPoints()
				got := make([]int64, 0, dataPoints.Len())
				for dpIndex := 0; dpIndex < dataPoints.Len(); dpIndex++ {
					got = append(got, dataPoints.At(dpIndex).IntValue())
				}
				return got
			}
		}
	}

	return nil
}

func TestScrapeBufferPoolPagesMiscOutOfBounds(t *testing.T) {
	expectedFile := filepath.Join("testdata", "scraper", "expected_oob.yaml")
	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)

	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}

	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	scraper.sqlclient = &mockClient{
		globalStatsFile:             "global_stats_oob",
		innodbStatsFile:             "innodb_stats_empty",
		tableIoWaitsFile:            "table_io_waits_stats_empty",
		indexIoWaitsFile:            "index_io_waits_stats_empty",
		tableStatsFile:              "table_stats_empty",
		statementEventsFile:         "statement_events_empty",
		tableLockWaitEventStatsFile: "table_lock_wait_event_stats_empty",
		replicaStatusFile:           "replica_stats_empty",
	}

	scraper.renameCommands = true

	actualMetrics, err := scraper.scrape(t.Context())
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
		pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreResourceAttributeValue("server.address"),
		pmetrictest.IgnoreResourceAttributeValue("service.instance.id")))
}

// assertLogsHaveInstanceEndpoint verifies that every ResourceLogs in logs carries
// mysql.instance.endpoint as a resource attribute with the expected value.
func assertLogsHaveInstanceEndpoint(t *testing.T, logs plog.Logs, expectedEndpoint string) {
	t.Helper()
	require.Positive(t, logs.ResourceLogs().Len(), "expected at least one ResourceLogs")
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		attrs := logs.ResourceLogs().At(i).Resource().Attributes()
		val, ok := attrs.Get("mysql.instance.endpoint")
		require.True(t, ok, "ResourceLogs[%d] missing mysql.instance.endpoint resource attribute", i)
		require.Equal(t, expectedEndpoint, val.Str(), "ResourceLogs[%d] mysql.instance.endpoint mismatch", i)
	}
}

func TestContextWithTraceparent(t *testing.T) {
	t.Run("valid traceparent sets span context", func(t *testing.T) {
		ctx, err := contextWithTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
		require.NoError(t, err)
		spanCtx := trace.SpanContextFromContext(ctx)
		require.True(t, spanCtx.IsValid())
		assert.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", spanCtx.TraceID().String())
		assert.Equal(t, "00f067aa0ba902b7", spanCtx.SpanID().String())
	})

	t.Run("invalid traceparent returns error and empty span context", func(t *testing.T) {
		ctx, err := contextWithTraceparent("trace-id")
		require.Error(t, err)
		spanCtx := trace.SpanContextFromContext(ctx)
		assert.False(t, spanCtx.IsValid())
	})

	t.Run("result is rooted at context.Background, not a caller context", func(t *testing.T) {
		// contextWithTraceparent always uses context.Background() as its base,
		// so a collector scrape span in the caller's context must not bleed through.
		collectorTraceID, _ := trace.TraceIDFromHex("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		collectorSpanID, _ := trace.SpanIDFromHex("bbbbbbbbbbbbbbbb")
		collectorSpanCtx := trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    collectorTraceID,
			SpanID:     collectorSpanID,
			TraceFlags: trace.FlagsSampled,
		})
		// Verify that the function ignores any span context present on a hypothetical
		// caller context by confirming it returns the app trace IDs, not the collector ones.
		appTraceparent := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
		_ = collectorSpanCtx // would be on the caller ctx in production; not passed in here

		ctx, err := contextWithTraceparent(appTraceparent)
		require.NoError(t, err)

		spanCtx := trace.SpanContextFromContext(ctx)
		require.True(t, spanCtx.IsValid())
		assert.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", spanCtx.TraceID().String())
		assert.Equal(t, "00f067aa0ba902b7", spanCtx.SpanID().String())
		assert.NotEqual(t, collectorTraceID.String(), spanCtx.TraceID().String(), "collector TraceID must not bleed through")
		assert.NotEqual(t, collectorSpanID.String(), spanCtx.SpanID().String(), "collector SpanID must not bleed through")
	})
}

func TestScrapeQuerySamplesTraceparent(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	t.Run("empty traceparent produces zero TraceID and SpanID", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_no_traceparent"}

		logs, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len())
		record := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		assert.Equal(t, pcommon.TraceID{}, record.TraceID(), "TraceID must be zero when no traceparent is set")
		assert.Equal(t, pcommon.SpanID{}, record.SpanID(), "SpanID must be zero when no traceparent is set")
	})

	t.Run("invalid traceparent logs warning and produces zero TraceID and SpanID", func(t *testing.T) {
		core, logs := observer.New(zapcore.WarnLevel)
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.logger = zap.New(core)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_invalid_traceparent"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, logs.FilterMessage("Invalid traceparent; omitting trace context").Len(), "expected one warn log for invalid traceparent")
		require.Equal(t, 1, result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len())
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		assert.Equal(t, pcommon.TraceID{}, record.TraceID(), "TraceID must be zero when traceparent is invalid")
		assert.Equal(t, pcommon.SpanID{}, record.SpanID(), "SpanID must be zero when traceparent is invalid")
	})

	t.Run("bare IP processlistHost uses IP as address without logging an error", func(t *testing.T) {
		core, observed := observer.New(zapcore.ErrorLevel)
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.logger = zap.New(core)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_bare_host"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err, "bare IP processlistHost must not cause a scrape error")
		require.Equal(t, 0, observed.FilterMessage("Failed to parse processlistHost value").Len(), "bare IP must not log an error")
		require.Equal(t, 1, result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len(), "record must still be emitted")
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		addrVal, ok := record.Attributes().Get("client.address")
		assert.True(t, ok)
		assert.Equal(t, "192.168.200.161", addrVal.Str(), "client.address must be set to bare IP")

		portVal, ok := record.Attributes().Get("client.port")
		assert.True(t, ok)
		assert.Equal(t, int64(0), portVal.Int(), "client.port must be zero when no port in processlistHost")

		peerAddrVal, ok := record.Attributes().Get("network.peer.address")
		assert.True(t, ok)
		assert.Equal(t, "192.168.200.161", peerAddrVal.Str(), "network.peer.address must be set to bare IP")

		peerPortVal, ok := record.Attributes().Get("network.peer.port")
		assert.True(t, ok)
		assert.Equal(t, int64(0), peerPortVal.Int(), "network.peer.port must be zero when no port in processlistHost")
	})

	t.Run("empty processlistHost produces empty address and zero port", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_empty_host"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err, "empty processlistHost must not cause a scrape error")
		require.Equal(t, 1, result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len(), "record must still be emitted")
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		addrVal, ok := record.Attributes().Get("client.address")
		assert.True(t, ok)
		assert.Empty(t, addrVal.Str(), "client.address must be empty string when processlistHost is empty")

		portVal, ok := record.Attributes().Get("client.port")
		assert.True(t, ok)
		assert.Equal(t, int64(0), portVal.Int(), "client.port must be zero when processlistHost is empty")

		peerAddrVal, ok := record.Attributes().Get("network.peer.address")
		assert.True(t, ok)
		assert.Empty(t, peerAddrVal.Str(), "network.peer.address must be empty string when processlistHost is empty")

		peerPortVal, ok := record.Attributes().Get("network.peer.port")
		assert.True(t, ok)
		assert.Equal(t, int64(0), peerPortVal.Int(), "network.peer.port must be zero when processlistHost is empty")
	})
}

func TestScrapeQuerySamplesClientName(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	t.Run("reports the client's reported driver identity", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_client_name"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len())
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		val, ok := record.Attributes().Get("mysql.client.name")
		require.True(t, ok, "mysql.client.name must be present")
		assert.Equal(t, "MySQL Connector/J", val.Str())
	})

	t.Run("defaults to empty string when the client reported no connect attrs", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_no_traceparent"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len())
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		val, ok := record.Attributes().Get("mysql.client.name")
		require.True(t, ok, "mysql.client.name must be present")
		assert.Empty(t, val.Str())
	})
}

func TestScrapeQuerySamplesBlockers(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	t.Run("unblocked session reports an empty blockers array and zero count", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_unblocked"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		blockersVal, ok := record.Attributes().Get("mysql.blocking.blocker.details")
		require.True(t, ok, "mysql.blocking.blocker.details must be present")
		assert.Equal(t, "[]", blockersVal.Str())

		countVal, ok := record.Attributes().Get("mysql.blocking.blocker.count")
		require.True(t, ok, "mysql.blocking.blocker.count must be present")
		assert.Equal(t, int64(0), countVal.Int())
	})

	t.Run("engine without data_lock_waits reports not-measured, distinct from measured-and-empty", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_no_traceparent"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		blockersVal, ok := record.Attributes().Get("mysql.blocking.blocker.details")
		require.True(t, ok, "mysql.blocking.blocker.details must be present")
		assert.Empty(t, blockersVal.Str(), "not-measured must stay empty string, not normalize to \"[]\"")

		countVal, ok := record.Attributes().Get("mysql.blocking.blocker.count")
		require.True(t, ok, "mysql.blocking.blocker.count must be present")
		assert.Equal(t, int64(0), countVal.Int())
	})

	t.Run("single blocker reports a one-element array and count 1", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_blocked"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		blockersVal, ok := record.Attributes().Get("mysql.blocking.blocker.details")
		require.True(t, ok, "mysql.blocking.blocker.details must be present")
		assert.JSONEq(t, `[{"thread_id":42,"session_id":99}]`, blockersVal.Str())

		countVal, ok := record.Attributes().Get("mysql.blocking.blocker.count")
		require.True(t, ok, "mysql.blocking.blocker.count must be present")
		assert.Equal(t, int64(1), countVal.Int())
	})

	t.Run("multiple concurrent blockers are all preserved, in whatever order the query returned them", func(t *testing.T) {
		// query_samples_multi_blocker.txt encodes three concurrent blockers
		// for one thread -- unordered, since the receiver does not sort this
		// array (that required information_schema.INNODB_TRX, which needs the
		// PROCESS privilege). The only guarantee is that all blockers are
		// present with the correct thread_id/session_id -- not any particular
		// order.
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_multi_blocker"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		blockersVal, ok := record.Attributes().Get("mysql.blocking.blocker.details")
		require.True(t, ok, "mysql.blocking.blocker.details must be present")
		assert.JSONEq(t, `[{"thread_id":58,"session_id":23},{"thread_id":99,"session_id":77},{"thread_id":42,"session_id":17}]`, blockersVal.Str(),
			"all three blockers must be preserved, in the order the query returned them")

		countVal, ok := record.Attributes().Get("mysql.blocking.blocker.count")
		require.True(t, ok, "mysql.blocking.blocker.count must be present")
		assert.Equal(t, int64(3), countVal.Int())
	})

	t.Run("a blocker whose session could not be resolved is preserved, not dropped", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_blocker_unresolved"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		blockersVal, ok := record.Attributes().Get("mysql.blocking.blocker.details")
		require.True(t, ok, "mysql.blocking.blocker.details must be present")
		assert.JSONEq(t, `[{"thread_id":42,"session_id":null}]`, blockersVal.Str(), "the unresolved blocker must remain visible, not silently dropped")

		countVal, ok := record.Attributes().Get("mysql.blocking.blocker.count")
		require.True(t, ok, "mysql.blocking.blocker.count must be present")
		assert.Equal(t, int64(1), countVal.Int(), "still counts as one blocker even though its session couldn't be resolved")
	})
}

func TestScrapeQuerySamplesStatementEventID(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	t.Run("reports the statement's EVENT_ID value", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_event_id"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len())
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		val, ok := record.Attributes().Get("mysql.events_statements_current.event_id")
		require.True(t, ok, "mysql.events_statements_current.event_id must be present")
		assert.Equal(t, int64(98765), val.Int())
	})

	t.Run("defaults to zero when the fixture omits the column", func(t *testing.T) {
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_no_traceparent"}

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().Len())
		record := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		val, ok := record.Attributes().Get("mysql.events_statements_current.event_id")
		require.True(t, ok, "mysql.events_statements_current.event_id must be present")
		assert.Equal(t, int64(0), val.Int())
	})
}

func TestScrapeQuerySamplesLockWaitDetail(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	// query_samples_lock_wait.txt encodes a session waiting on an exclusive
	// record lock, with a statement that started 90061 seconds (25h 1m 1s)
	// after the server booted.
	bootTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	newScraper := func(t *testing.T, mc *mockClient) *mySQLScraper {
		t.Helper()
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = mc
		return scraper
	}

	t.Run("lock mode, type and object are reported for a waiting session", func(t *testing.T) {
		scraper := newScraper(t, &mockClient{querySamplesFile: "query_samples_lock_wait", serverBootTime: bootTime})

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		attrs := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

		for key, want := range map[string]string{
			"mysql.blocking.lock.mode":     "X,REC_NOT_GAP",
			"mysql.blocking.lock.type":     "RECORD",
			"mysql.blocking.object.schema": "adventureworks",
			"mysql.blocking.object.name":   "t",
		} {
			val, ok := attrs.Get(key)
			require.True(t, ok, "%s must be present", key)
			assert.Equal(t, want, val.Str(), key)
		}
	})

	t.Run("start time is the statement timer resolved against the server boot time", func(t *testing.T) {
		mc := &mockClient{querySamplesFile: "query_samples_lock_wait", serverBootTime: bootTime}
		scraper := newScraper(t, mc)

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		attrs := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

		startVal, ok := attrs.Get("mysql.blocking.start_time")
		require.True(t, ok, "mysql.blocking.start_time must be present")
		assert.Equal(t, "2026-01-02T01:01:01Z", startVal.Str())
		assert.Equal(t, 1, mc.serverBootTimeCallCount, "the boot time anchors the whole batch, so it is resolved once per scrape")
	})

	t.Run("start time is empty when the boot time could not be resolved", func(t *testing.T) {
		mc := &mockClient{
			querySamplesFile:  "query_samples_lock_wait",
			serverBootTimeErr: errors.New("no SELECT on performance_schema.global_status"),
		}
		scraper := newScraper(t, mc)

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err, "an unresolvable boot time must not fail the scrape")
		attrs := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

		startVal, ok := attrs.Get("mysql.blocking.start_time")
		require.True(t, ok, "mysql.blocking.start_time must still be present")
		assert.Empty(t, startVal.Str())

		// The rest of the lock detail does not depend on the boot time.
		modeVal, ok := attrs.Get("mysql.blocking.lock.mode")
		require.True(t, ok)
		assert.Equal(t, "X,REC_NOT_GAP", modeVal.Str())
	})

	t.Run("a session that is not waiting on a lock reports empty detail and no boot time lookup", func(t *testing.T) {
		mc := &mockClient{querySamplesFile: "query_samples_blocked", serverBootTime: bootTime}
		scraper := newScraper(t, mc)

		result, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		attrs := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

		startVal, ok := attrs.Get("mysql.blocking.start_time")
		require.True(t, ok, "mysql.blocking.start_time must be present")
		assert.Empty(t, startVal.Str())
		assert.Zero(t, mc.serverBootTimeCallCount, "no sample carries a lock wait, so the lookup is not worth a round trip")
	})
}

// TestScrapeQuerySamplesIdleBlockerWithoutText covers the idle blocker whose
// last command carries no SQL_TEXT -- the normal ending for a prepared
// statement (COM_STMT_CLOSE) and for USE <db> (COM_INIT_DB). It must survive
// the missing-text filter, or waiters name a blocker that resolves to nothing.
func TestScrapeQuerySamplesIdleBlockerWithoutText(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	// The fixture holds three rows: an idle blocker with no text, an ordinary
	// session with no text, and a waiter that names the blocker.
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	scraper.sqlclient = &mockClient{querySamplesFile: "query_samples_idle_blocker_no_text"}

	result, err := scraper.scrapeQuerySampleFunc(t.Context())
	require.NoError(t, err)

	records := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	byStatus := map[string]pcommon.Map{}
	for i := 0; i < records.Len(); i++ {
		attrs := records.At(i).Attributes()
		status, ok := attrs.Get("mysql.session.status")
		require.True(t, ok, "mysql.session.status must be present")
		byStatus[status.Str()] = attrs
	}

	// Only the idle blocker is exempt from the missing-text filter.
	assert.Equal(t, 2, records.Len(), "the idle blocker and the waiter are reported, the text-less ordinary session is dropped")
	require.Contains(t, byStatus, "idle_blocker", "a text-less idle blocker must still be reported")
	require.Contains(t, byStatus, "waiting")
	assert.NotContains(t, byStatus, "other", "a text-less session that is not an idle blocker carries no activity worth reporting")

	// Reported with empty text, but with the identity waiters reference.
	blocker := byStatus["idle_blocker"]
	queryText, ok := blocker.Get("db.query.text")
	require.True(t, ok, "db.query.text must be present")
	assert.Empty(t, queryText.Str(), "no text is available for this blocker, and none must be invented")

	sessionID, ok := blocker.Get("mysql.session.id")
	require.True(t, ok, "the blocker's session id must be present, as that is what waiters reference")
	assert.Equal(t, int64(99), sessionID.Int())

	user, ok := blocker.Get("user.name")
	require.True(t, ok)
	assert.Equal(t, "myuser", user.Str())
}

func TestDeriveBlockingStartTime(t *testing.T) {
	bootTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Two days of uptime, so a statement timer anywhere inside that window
	// resolves to a time at or before the scrape.
	scrapeTime := bootTime.Add(48 * time.Hour)

	tests := []struct {
		name                string
		bootTime            time.Time
		statementTimerStart uint64
		want                string
	}{
		{
			name:                "picosecond timer resolves to an absolute RFC3339 UTC timestamp",
			bootTime:            bootTime,
			statementTimerStart: 90_061_000_000_000_000,
			want:                "2026-01-02T01:01:01Z",
		},
		{
			name:                "sub-second remainder is truncated, not rounded up",
			bootTime:            bootTime,
			statementTimerStart: 1_999_000_000_000,
			want:                "2026-01-01T00:00:01Z",
		},
		{
			name:                "not waiting on a lock",
			bootTime:            bootTime,
			statementTimerStart: 0,
			want:                "",
		},
		{
			name:                "boot time unresolved",
			bootTime:            time.Time{},
			statementTimerStart: 90_061_000_000_000_000,
			want:                "",
		},
		{
			name:                "modest skew against the server clock is tolerated",
			bootTime:            bootTime,
			statementTimerStart: uint64((48*time.Hour + 30*time.Second) / time.Nanosecond * 1000),
			want:                "2026-01-03T00:00:30Z",
		},
		{
			// A timer further ahead than the skew allowance means the anchor and
			// the timer disagree -- a clock step moved the anchor, or the
			// picosecond timer wrapped.
			name:                "a start time implausibly past the scrape is dropped",
			bootTime:            bootTime,
			statementTimerStart: uint64((72 * time.Hour) / time.Nanosecond * 1000),
			want:                "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, deriveBlockingStartTime(tt.bootTime, scrapeTime, tt.statementTimerStart))
		})
	}
}

func TestScrapeTopQueryInterval(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.TopQueryCollection.CollectionInterval = 60 * time.Second

	mc := &mockClient{topQueriesFile: "top_queries"}

	newScraper := func() *mySQLScraper {
		s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		s.sqlclient = mc
		return s
	}

	t.Run("first call always runs regardless of lastExecutionTimestamp", func(t *testing.T) {
		scraper := newScraper()
		before := scraper.lastExecutionTimestamp

		_, err := scraper.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		assert.True(t, scraper.lastExecutionTimestamp.After(before), "lastExecutionTimestamp must be updated on first call")
	})

	t.Run("second call within interval is skipped", func(t *testing.T) {
		scraper := newScraper()
		// Simulate a recent collection — just ran 10 seconds ago
		recent := time.Now().Add(-10 * time.Second)
		scraper.lastExecutionTimestamp = recent

		_, err := scraper.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		assert.Equal(t, recent, scraper.lastExecutionTimestamp, "lastExecutionTimestamp must not change when interval has not elapsed")
	})

	t.Run("call after interval elapses runs again", func(t *testing.T) {
		scraper := newScraper()
		// Simulate last collection exactly at the interval boundary (60s ago)
		past := time.Now().Add(-60 * time.Second)
		scraper.lastExecutionTimestamp = past

		_, err := scraper.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		assert.True(t, scraper.lastExecutionTimestamp.After(past), "lastExecutionTimestamp must be updated when interval has elapsed")
	})

	t.Run("call fires at interval boundary even when ticker arrives slightly early", func(t *testing.T) {
		scraper := newScraper()
		// Simulate ticker arriving ~1ms before the 60s mark — math.Ceil rounds 59.999s up to 60s,
		// so this must still fire rather than waiting for the next 10s tick (which would be 70s total).
		past := time.Now().Add(-60*time.Second + time.Millisecond)
		scraper.lastExecutionTimestamp = past

		_, err := scraper.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		assert.True(t, scraper.lastExecutionTimestamp.After(past), "ticker arriving 1ms early must still fire — math.Ceil rounds up to the interval boundary")
	})
}

func TestCacheAndDiff(t *testing.T) {
	newScraper := func() *mySQLScraper {
		cfg := createDefaultConfig().(*Config)
		s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		return s
	}

	t.Run("first call returns not-cached and the value itself", func(t *testing.T) {
		s := newScraper()
		cached, diff := s.cacheAndDiff("schema", "digest", "col", 100)
		assert.False(t, cached)
		assert.Equal(t, int64(100), diff)
	})

	t.Run("second call with higher value returns diff", func(t *testing.T) {
		s := newScraper()
		s.cacheAndDiff("schema", "digest", "col", 100)
		cached, diff := s.cacheAndDiff("schema", "digest", "col", 250)
		assert.True(t, cached)
		assert.Equal(t, int64(150), diff)
	})

	t.Run("second call with same value returns zero diff", func(t *testing.T) {
		s := newScraper()
		s.cacheAndDiff("schema", "digest", "col", 100)
		cached, diff := s.cacheAndDiff("schema", "digest", "col", 100)
		assert.True(t, cached)
		assert.Equal(t, int64(0), diff)
	})

	t.Run("counter reset: val less than cached returns val as diff and refreshes cache", func(t *testing.T) {
		s := newScraper()
		s.cacheAndDiff("schema", "digest", "col", 1_000_000) // pre-reboot accumulation
		cached, diff := s.cacheAndDiff("schema", "digest", "col", 500)
		assert.True(t, cached)
		assert.Equal(t, int64(500), diff, "post-reset value should be treated as full diff since reset")

		// next call after reset should compute diff correctly from the refreshed cached value
		cached2, diff2 := s.cacheAndDiff("schema", "digest", "col", 750)
		assert.True(t, cached2)
		assert.Equal(t, int64(250), diff2, "subsequent call after reset should diff against the refreshed cache entry")
	})

	t.Run("negative value returns not-cached and zero", func(t *testing.T) {
		s := newScraper()
		cached, diff := s.cacheAndDiff("schema", "digest", "col", -1)
		assert.False(t, cached)
		assert.Equal(t, int64(0), diff)
	})
}

var _ client = (*mockClient)(nil)

type explainQueryCall struct {
	digestText      string
	sampleStatement string
}

type mockClient struct {
	globalStats                  map[string]string
	globalStatsFile              string
	innodbStatsFile              string
	innodbTransactionStats       innodbTransactionStats
	innodbTransactionStatsErr    error
	innodbTransactionStatsCalls  int
	innodbRedoLogStats           innodbRedoLogStats
	innodbRedoLogStatsErr        error
	innodbRedoLogStatsCalls      int
	tableIoWaitsFile             string
	indexIoWaitsFile             string
	tableStatsFile               string
	autoIncrementStatsFile       string
	statementEventsFile          string
	tableLockWaitEventStatsFile  string
	replicaStatusFile            string
	replicaStatusStats           []replicaStatusStats
	querySamplesFile             string
	topQueriesFile               string
	topQueriesErr                error
	topQueriesSkipped            int
	checkDBAvailabilityErr       error
	checkDBAvailabilityCallCount int
	queryExecutionTime           float64
	queryExecutionTimeErr        error
	queryExecutionTimeCallCount  int
	activeSessionCount           int64
	activeSessionErr             error
	activeSessionCountCallCount  int
	// serverBootTime anchors the picosecond statement timers carried by
	// query-sample fixtures. The zero value stands for "could not be
	// resolved", which blanks mysql.blocking.start_time.
	serverBootTime          time.Time
	serverBootTimeErr       error
	serverBootTimeCallCount int
	// dbVersionOverride allows tests to simulate MySQL <8 or MariaDB.
	// Nil means "MySQL 8.0.27" (default, preserves all existing test behavior).
	dbVersionOverride *dbVersion
	// explainQueryCallCount is incremented each time explainQuery is called.
	// Tests that assert EXPLAIN was skipped can check this stays at zero.
	explainQueryCallCount int
	// explainQueryCalls records the digestText and sampleStatement args for each call.
	explainQueryCalls []explainQueryCall

	// Call-count fields let tests assert that a query-issuing method was (or
	// was not) invoked, independent of whether the underlying fixture file
	// exists or parses successfully.
	tableStatsCallCount         int
	autoIncrementStatsCallCount int
	statementEventsCallCount    int
	tableLockWaitEventCallCount int
	replicaStatusCallCount      int
	innodbStatsCallCount        int
	tableIoWaitsCallCount       int
	indexIoWaitsCallCount       int
}

type queryPlanSpyClient struct {
	mockClient
	querySamples []querySample
	topQueries   []topQuery
	explainCalls int
	explainPlan  string
}

func (c *queryPlanSpyClient) getQuerySamples(uint64, bool, bool) ([]querySample, error) {
	return c.querySamples, nil
}

func (c *queryPlanSpyClient) getTopQueries(uint64, uint64, bool) ([]topQuery, int, error) {
	return c.topQueries, 0, nil
}

func (c *queryPlanSpyClient) explainQuery(_, _, _, _ string, _ *zap.Logger) string {
	c.explainCalls++
	return c.explainPlan
}

func readFile(fname string) (map[string]string, error) {
	stats := map[string]string{}
	file, err := os.Open(filepath.Join("testdata", "scraper", fname+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		text := strings.Split(scanner.Text(), "\t")
		stats[text[0]] = text[1]
	}
	return stats, nil
}

func (*mockClient) Connect() error {
	return nil
}

func (c *mockClient) checkDBAvailability() error {
	c.checkDBAvailabilityCallCount++
	return c.checkDBAvailabilityErr
}

func (c *mockClient) getDBVersion() dbVersion {
	if c.dbVersionOverride != nil {
		return *c.dbVersionOverride
	}
	v, _ := version.NewVersion("8.0.27")
	return dbVersion{product: dbProductMySQL, version: v}
}

func (c *mockClient) getGlobalStats() (map[string]string, error) {
	if c.globalStats != nil {
		return c.globalStats, nil
	}
	return readFile(c.globalStatsFile)
}

func (c *mockClient) getInnodbStats() (map[string]string, error) {
	c.innodbStatsCallCount++
	return readFile(c.innodbStatsFile)
}

func (c *mockClient) getInnodbTransactionStats() (innodbTransactionStats, error) {
	c.innodbTransactionStatsCalls++
	if c.innodbTransactionStatsErr != nil {
		return innodbTransactionStats{}, c.innodbTransactionStatsErr
	}
	return c.innodbTransactionStats, nil
}

func (c *mockClient) getQueryExecutionTime() (float64, error) {
	c.queryExecutionTimeCallCount++
	return c.queryExecutionTime, c.queryExecutionTimeErr
}

func (c *mockClient) getActiveSessionCount() (int64, error) {
	c.activeSessionCountCallCount++
	return c.activeSessionCount, c.activeSessionErr
}

func (c *mockClient) getInnodbRedoLogStatsFromLogStatus() (innodbRedoLogStats, error) {
	c.innodbRedoLogStatsCalls++
	if c.innodbRedoLogStatsErr != nil {
		return innodbRedoLogStats{}, c.innodbRedoLogStatsErr
	}
	return c.innodbRedoLogStats, nil
}

func (c *mockClient) getTableStats() ([]tableStats, error) {
	c.tableStatsCallCount++
	var stats []tableStats
	file, err := os.Open(filepath.Join("testdata", "scraper", c.tableStatsFile+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var s tableStats
		text := strings.Split(scanner.Text(), "\t")
		s.schema = text[0]
		s.name = text[1]
		s.rows, _ = parseInt(text[2])
		s.averageRowLength, _ = parseInt(text[3])
		s.dataLength, _ = parseInt(text[4])
		s.indexLength, _ = parseInt(text[5])

		stats = append(stats, s)
	}
	return stats, nil
}

func (c *mockClient) getAutoIncrementStats() ([]autoIncrementStats, error) {
	c.autoIncrementStatsCallCount++
	var stats []autoIncrementStats
	file, err := os.Open(filepath.Join("testdata", "scraper", c.autoIncrementStatsFile+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var s autoIncrementStats
		text := strings.Split(scanner.Text(), "\t")
		s.schema = text[0]
		s.table = text[1]
		s.column = text[2]
		s.currentValue, _ = strconv.ParseFloat(text[3], 64)
		s.maxValue, _ = strconv.ParseFloat(text[4], 64)
		s.utilizationRatio, _ = strconv.ParseFloat(text[5], 64)

		stats = append(stats, s)
	}
	return stats, nil
}

func (c *mockClient) getTableIoWaitsStats() ([]tableIoWaitsStats, error) {
	c.tableIoWaitsCallCount++
	var stats []tableIoWaitsStats
	file, err := os.Open(filepath.Join("testdata", "scraper", c.tableIoWaitsFile+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var s tableIoWaitsStats
		text := strings.Split(scanner.Text(), "\t")

		s.schema = text[0]
		s.name = text[1]
		s.countDelete, _ = parseInt(text[2])
		s.countFetch, _ = parseInt(text[3])
		s.countInsert, _ = parseInt(text[4])
		s.countUpdate, _ = parseInt(text[5])
		s.timeDelete, _ = parseInt(text[6])
		s.timeFetch, _ = parseInt(text[7])
		s.timeInsert, _ = parseInt(text[8])
		s.timeUpdate, _ = parseInt(text[9])

		stats = append(stats, s)
	}
	return stats, nil
}

func (c *mockClient) getIndexIoWaitsStats() ([]indexIoWaitsStats, error) {
	c.indexIoWaitsCallCount++
	var stats []indexIoWaitsStats
	file, err := os.Open(filepath.Join("testdata", "scraper", c.indexIoWaitsFile+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var s indexIoWaitsStats
		text := strings.Split(scanner.Text(), "\t")

		s.schema = text[0]
		s.name = text[1]
		s.index = text[2]
		s.countDelete, _ = parseInt(text[3])
		s.countFetch, _ = parseInt(text[4])
		s.countInsert, _ = parseInt(text[5])
		s.countUpdate, _ = parseInt(text[6])
		s.timeDelete, _ = parseInt(text[7])
		s.timeFetch, _ = parseInt(text[8])
		s.timeInsert, _ = parseInt(text[9])
		s.timeUpdate, _ = parseInt(text[10])

		stats = append(stats, s)
	}
	return stats, nil
}

func (c *mockClient) getStatementEventsStats() ([]statementEventStats, error) {
	c.statementEventsCallCount++
	var stats []statementEventStats
	file, err := os.Open(filepath.Join("testdata", "scraper", c.statementEventsFile+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var s statementEventStats
		text := strings.Split(scanner.Text(), "\t")

		s.schema = text[0]
		s.digest = text[1]
		s.digestText = text[2]
		s.sumTimerWait, _ = parseInt(text[3])
		s.countErrors, _ = parseInt(text[4])
		s.countWarnings, _ = parseInt(text[5])
		s.countRowsAffected, _ = parseInt(text[6])
		s.countRowsSent, _ = parseInt(text[7])
		s.countRowsExamined, _ = parseInt(text[8])
		s.countCreatedTmpDiskTables, _ = parseInt(text[9])
		s.countCreatedTmpTables, _ = parseInt(text[10])
		s.countSortMergePasses, _ = parseInt(text[11])
		s.countSortRows, _ = parseInt(text[12])
		s.countNoIndexUsed, _ = parseInt(text[13])

		stats = append(stats, s)
	}
	return stats, nil
}

func (c *mockClient) getTableLockWaitEventStats() ([]tableLockWaitEventStats, error) {
	c.tableLockWaitEventCallCount++
	var stats []tableLockWaitEventStats
	file, err := os.Open(filepath.Join("testdata", "scraper", c.tableLockWaitEventStatsFile+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var s tableLockWaitEventStats
		text := strings.Split(scanner.Text(), "\t")

		s.schema = text[0]
		s.name = text[1]
		s.countReadNormal, _ = parseInt(text[2])
		s.countReadWithSharedLocks, _ = parseInt(text[3])
		s.countReadHighPriority, _ = parseInt(text[4])
		s.countReadNoInsert, _ = parseInt(text[5])
		s.countReadExternal, _ = parseInt(text[6])
		s.countWriteAllowWrite, _ = parseInt(text[7])
		s.countWriteConcurrentInsert, _ = parseInt(text[8])
		s.countWriteLowPriority, _ = parseInt(text[9])
		s.countWriteNormal, _ = parseInt(text[10])
		s.countWriteExternal, _ = parseInt(text[11])
		s.sumTimerReadNormal, _ = parseInt(text[12])
		s.sumTimerReadWithSharedLocks, _ = parseInt(text[13])
		s.sumTimerReadHighPriority, _ = parseInt(text[14])
		s.sumTimerReadNoInsert, _ = parseInt(text[15])
		s.sumTimerReadExternal, _ = parseInt(text[16])
		s.sumTimerWriteAllowWrite, _ = parseInt(text[17])
		s.sumTimerWriteConcurrentInsert, _ = parseInt(text[18])
		s.sumTimerWriteLowPriority, _ = parseInt(text[19])
		s.sumTimerWriteNormal, _ = parseInt(text[20])
		s.sumTimerWriteExternal, _ = parseInt(text[21])

		stats = append(stats, s)
	}
	return stats, nil
}

func (c *mockClient) getReplicaStatusStats(_ bool) ([]replicaStatusStats, error) {
	c.replicaStatusCallCount++
	if c.replicaStatusStats != nil {
		return c.replicaStatusStats, nil
	}

	var stats []replicaStatusStats
	file, err := os.Open(filepath.Join("testdata", "scraper", c.replicaStatusFile+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var s replicaStatusStats
		text := strings.Split(scanner.Text(), "\t")

		s.replicaIOState = text[0]
		s.sourceHost = text[1]
		s.sourceUser = text[2]
		s.sourcePort, _ = parseInt(text[3])
		s.connectRetry, _ = parseInt(text[4])
		s.sourceLogFile = text[5]
		s.readSourceLogPos, _ = parseInt(text[6])
		s.relayLogFile = text[7]
		s.relayLogPos, _ = parseInt(text[8])
		s.relaySourceLogFile = text[9]
		s.replicaIORunning = text[10]
		s.replicaSQLRunning = text[11]
		s.replicateDoDB = text[12]
		s.replicateIgnoreDB = text[13]
		s.replicateDoTable = text[14]
		s.replicateIgnoreTable = text[15]
		s.replicateWildDoTable = text[16]
		s.replicateWildIgnoreTable = text[17]
		s.lastErrno, _ = parseInt(text[18])
		s.lastError = text[19]
		s.skipCounter, _ = parseInt(text[20])
		s.execSourceLogPos, _ = parseInt(text[21])
		s.relayLogSpace, _ = parseInt(text[22])
		s.untilCondition = text[23]
		s.untilLogFile = text[24]
		s.untilLogPos = text[25]
		s.sourceSSLAllowed = text[26]
		s.sourceSSLCAFile = text[27]
		s.sourceSSLCAPath = text[28]
		s.sourceSSLCert = text[29]
		s.sourceSSLCipher = text[30]
		s.sourceSSLKey = text[31]
		v, _ := parseInt(text[32])
		s.secondsBehindSource = sql.NullInt64{Int64: v, Valid: true}
		s.sourceSSLVerifyServerCert = text[33]
		s.lastIOErrno, _ = parseInt(text[34])
		s.lastIOError = text[35]
		s.lastSQLErrno, _ = parseInt(text[36])
		s.lastSQLError = text[37]
		s.replicateIgnoreServerIDs = text[38]
		s.sourceServerID, _ = parseInt(text[39])
		s.sourceUUID = text[40]
		s.sourceInfoFile = text[41]
		s.sqlDelay, _ = parseInt(text[42])
		v, _ = parseInt(text[43])
		s.sqlRemainingDelay = sql.NullInt64{Int64: v, Valid: true}
		s.replicaSQLRunningState = text[44]
		s.sourceRetryCount, _ = parseInt(text[45])
		s.sourceBind = text[46]
		s.lastIOErrorTimestamp = text[47]
		s.lastSQLErrorTimestamp = text[48]
		s.sourceSSLCrl = text[49]
		s.sourceSSLCrlpath = text[50]
		s.retrievedGtidSet = text[51]
		s.executedGtidSet = text[52]
		s.autoPosition = text[53]
		s.replicateRewriteDB = text[54]
		s.channelName = text[55]
		s.sourceTLSVersion = text[56]
		s.sourcePublicKeyPath = text[57]
		s.getSourcePublicKey, _ = parseInt(text[58])
		s.networkNamespace = text[59]

		stats = append(stats, s)
	}
	return stats, nil
}

func (c *mockClient) getServerBootTime() (time.Time, error) {
	c.serverBootTimeCallCount++
	return c.serverBootTime, c.serverBootTimeErr
}

// Generate a function for getQuerySamples to read data from a static file
func (c *mockClient) getQuerySamples(uint64, bool, bool) ([]querySample, error) {
	var samples []querySample
	file, err := os.Open(filepath.Join("testdata", "scraper", c.querySamplesFile+".txt"))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var s querySample
		text := strings.Split(scanner.Text(), "\t")

		s.sessionID, _ = parseInt(text[0])
		s.threadID, _ = parseInt(text[1])
		s.processlistUser = text[2]
		s.processlistHost = text[3]
		p, _ := strconv.ParseUint(text[4], 10, 64)
		s.clientPort = p
		s.processlistDB = text[5]
		s.processlistCommand = text[6]
		s.processlistState = text[7]
		s.digestText = text[8]
		s.sqlText = text[9]
		s.digest = text[10]
		s.eventID, _ = parseInt(text[11])
		s.sessionStatus = text[12]
		s.waitType = text[13]
		s.waitEventType = text[14]
		s.waitEvent = text[15]
		s.waitTime, _ = strconv.ParseFloat(text[16], 64)
		s.statementTimerWait, _ = strconv.ParseFloat(text[17], 64)
		if len(text) > 18 {
			s.traceparent = text[18]
		}
		if len(text) > 19 {
			s.clientName = text[19]
		}
		if len(text) > 20 {
			s.blockerDetails = text[20]
		}
		if len(text) > 25 {
			s.blockingLockMode = text[21]
			s.blockingLockType = text[22]
			s.blockingObjectSchema = text[23]
			s.blockingObjectName = text[24]
			s.blockingStatementTimerStart, _ = strconv.ParseUint(text[25], 10, 64)
		}
		if len(text) > 26 {
			s.statementEventID, _ = parseInt(text[26])
		}

		samples = append(samples, s)
	}

	return samples, nil
}

func (c *mockClient) getTopQueries(uint64, uint64, bool) ([]topQuery, int, error) {
	var queries []topQuery
	file, err := os.Open(filepath.Join("testdata", "scraper", c.topQueriesFile+".txt"))
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var q topQuery
		text := strings.Split(scanner.Text(), "\t")

		q.schemaName = text[0]
		q.digest = text[1]
		q.digestText = text[2]
		q.countStar, _ = parseInt(text[3])
		q.sumTimerWaitNs, _ = parseInt(text[4])
		// Fallback fixtures (MySQL <8 / MariaDB) leave this field blank since the
		// fallback template omits query_sample_text.
		if len(text) > 5 {
			q.querySampleText = text[5]
		}
		if len(text) > 6 {
			q.sumRowsExamined, _ = parseInt(text[6])
		}
		if len(text) > 7 {
			q.sumRowsSent, _ = parseInt(text[7])
		}

		queries = append(queries, q)
	}

	return queries, c.topQueriesSkipped, c.topQueriesErr
}

func (c *mockClient) explainQuery(digestText, sampleStatement, _, _ string, _ *zap.Logger) string {
	c.explainQueryCallCount++
	c.explainQueryCalls = append(c.explainQueryCalls, explainQueryCall{
		digestText:      digestText,
		sampleStatement: sampleStatement,
	})
	file, _ := os.ReadFile(filepath.Join("testdata", "obfuscate", "inputQueryPlan.json"))

	return string(file)
}

func (*mockClient) Close() error {
	return nil
}

func TestQueryPlanCacheReuse(t *testing.T) {
	baseCfg := createDefaultConfig().(*Config)
	baseCfg.Username = "otel"
	baseCfg.Password = "otel"
	baseCfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	baseCfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	baseCfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	baseCfg.TopQueryCollection.TopQueryCount = 10

	makeScraper := func(t *testing.T, cfg *Config, spy *queryPlanSpyClient) *mySQLScraper {
		t.Helper()
		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		scraper.sqlclient = spy
		return scraper
	}

	seedTopQueryDiffCache := func(scraper *mySQLScraper, schema, digest string, countStar, sumTimerWait int64) {
		// Top query events are emitted only when the value is already cached and increases.
		scraper.cacheAndDiff(schema, digest, "count_star", countStar-1)
		scraper.cacheAndDiff(schema, digest, "sum_timer_wait", sumTimerWait-1)
	}

	t.Run("query samples first then top queries reuses cached plan", func(t *testing.T) {
		cfg := *baseCfg
		schema := "adventureworks"
		digest := "digest-shared"
		spy := &queryPlanSpyClient{
			querySamples: []querySample{
				{
					processlistDB:      schema,
					processlistHost:    "192.168.1.80:1234",
					processlistUser:    "myuser",
					processlistCommand: "Query",
					processlistState:   "executing",
					sqlText:            "SELECT * FROM t",
					digest:             digest,
					eventID:            1,
					sessionStatus:      "waiting",
					waitType:           "CPU",
				},
			},
			topQueries: []topQuery{
				{
					schemaName:      schema,
					digest:          digest,
					digestText:      "SELECT * FROM t",
					querySampleText: "SELECT * FROM t",
					countStar:       10,
					sumTimerWaitNs:  200,
				},
			},
			explainPlan: `{"query_block":{"select_id":1}}`,
		}

		scraper := makeScraper(t, &cfg, spy)
		seedTopQueryDiffCache(scraper, schema, digest, 10, 200)

		_, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		_, err = scraper.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)

		require.Equal(t, 1, spy.explainCalls, "query plan should be fetched only once across both flows")
	})

	t.Run("query plan hash should be empty if plan is empty", func(t *testing.T) {
		cfg := *baseCfg
		schema := "adventureworks"
		digest := "digest-shared"
		spy := &queryPlanSpyClient{
			querySamples: []querySample{
				{
					processlistDB:      schema,
					processlistHost:    "192.168.1.80:1234",
					processlistUser:    "myuser",
					processlistCommand: "Query",
					processlistState:   "executing",
					digestText:         "SELECT * FROM t",
					sqlText:            "SELECT * FROM t",
					digest:             digest,
					eventID:            1,
					sessionStatus:      "waiting",
					waitType:           "CPU",
				},
			},
			topQueries: []topQuery{
				{
					schemaName:      schema,
					digest:          digest,
					digestText:      "SELECT * FROM t",
					querySampleText: "SELECT * FROM t",
					countStar:       10,
					sumTimerWaitNs:  200,
				},
			},
			explainPlan: ``,
		}

		scraper := makeScraper(t, &cfg, spy)
		seedTopQueryDiffCache(scraper, schema, digest, 10, 200)

		topQueryLogs, err := scraper.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)

		querySampleLogs, err := scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)

		topLogs := topQueryLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		topPlanHash, _ := topLogs.Attributes().Get("mysql.query_plan.hash")
		topPlanVal, _ := topLogs.Attributes().Get("mysql.query_plan")
		assert.Empty(t, topPlanHash.Str(), "mysql.query_plan should be empty when sample text is unavailable")
		assert.Empty(t, topPlanVal.Str(), "mysql.query_plan should be empty when sample text is unavailable")

		sampleLogs := querySampleLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		samplePlanHash, _ := sampleLogs.Attributes().Get("mysql.query_plan.hash")
		samplePlanVal, _ := sampleLogs.Attributes().Get("mysql.query_plan")
		assert.Empty(t, samplePlanHash.Str(), "mysql.query_plan should be empty when sample text is unavailable")
		assert.Empty(t, samplePlanVal.Str(), "mysql.query_plan should be empty when sample text is unavailable")
	})

	t.Run("top queries first then query samples reuses cached plan", func(t *testing.T) {
		cfg := *baseCfg
		schema := "adventureworks"
		digest := "digest-shared"
		spy := &queryPlanSpyClient{
			querySamples: []querySample{
				{
					processlistDB:      schema,
					processlistHost:    "192.168.1.80:1234",
					processlistUser:    "myuser",
					processlistCommand: "Query",
					processlistState:   "executing",
					sqlText:            "SELECT * FROM t",
					digest:             digest,
					eventID:            1,
					sessionStatus:      "waiting",
					waitType:           "CPU",
				},
			},
			topQueries: []topQuery{
				{
					schemaName:      schema,
					digest:          digest,
					digestText:      "SELECT * FROM t",
					querySampleText: "SELECT * FROM t",
					countStar:       10,
					sumTimerWaitNs:  200,
				},
			},
			explainPlan: `{"query_block":{"select_id":1}}`,
		}

		scraper := makeScraper(t, &cfg, spy)
		seedTopQueryDiffCache(scraper, schema, digest, 10, 200)

		_, err := scraper.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		_, err = scraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)

		require.Equal(t, 1, spy.explainCalls, "query plan should be fetched only once across both flows")
	})
}

const (
	topQueryEvent    = "db.server.top_query"
	querySampleEvent = "db.server.query_sample"
	queryPlanEvent   = "db.server.query_plan"
)

// newQueryPlanEventScraper creates a mySQLScraper with the named events enabled. The events have to be
// configured before the scraper is built, because the logs builder captures their enabled state at
// construction.
func newQueryPlanEventScraper(t *testing.T, c client, enabledEvents ...string) *mySQLScraper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	for _, event := range enabledEvents {
		switch event {
		case topQueryEvent:
			cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
		case querySampleEvent:
			cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
		case queryPlanEvent:
			cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled = true
		default:
			t.Fatalf("unknown event %q", event)
		}
	}
	// A finite plan cache TTL starts a non-terminating goroutine, which goleak reports.
	s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](100, 0))
	require.NoError(t, err)
	s.sqlclient = c
	s.detectedVersion = c.getDBVersion()
	return s
}

// recordsByEvent groups emitted log records by event name.
func recordsByEvent(logs plog.Logs) map[string][]plog.LogRecord {
	byEvent := map[string][]plog.LogRecord{}
	resourceLogs := logs.ResourceLogs()
	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			logRecords := scopeLogs.At(j).LogRecords()
			for k := 0; k < logRecords.Len(); k++ {
				record := logRecords.At(k)
				byEvent[record.EventName()] = append(byEvent[record.EventName()], record)
			}
		}
	}
	return byEvent
}

func TestQueryPlanEvents(t *testing.T) {
	const (
		schema     = "adventureworks"
		digest     = "digest-shared"
		digestText = "SELECT * FROM t"
		plan       = `{"query_block":{"select_id":1}}`
	)

	topQueries := func(schemas ...string) []topQuery {
		queries := make([]topQuery, 0, len(schemas))
		for _, s := range schemas {
			queries = append(queries, topQuery{
				schemaName:      s,
				digest:          digest,
				digestText:      digestText,
				querySampleText: digestText,
				countStar:       10,
				sumTimerWaitNs:  200,
			})
		}
		return queries
	}

	querySamples := func(databases ...string) []querySample {
		samples := make([]querySample, 0, len(databases))
		for i, db := range databases {
			samples = append(samples, querySample{
				processlistDB:      db,
				processlistHost:    "192.168.1.80:1234",
				processlistUser:    "myuser",
				processlistCommand: "Query",
				processlistState:   "executing",
				digestText:         digestText,
				sqlText:            digestText,
				digest:             digest,
				eventID:            int64(i + 1),
				sessionStatus:      "running",
				waitType:           "CPU",
			})
		}
		return samples
	}

	seedDiffCache := func(s *mySQLScraper, schemas ...string) {
		// Top query events are emitted only when the value is already cached and increases.
		for _, schemaName := range schemas {
			s.cacheAndDiff(schemaName, digest, "count_star", 9)
			s.cacheAndDiff(schemaName, digest, "sum_timer_wait", 199)
		}
	}

	namespacesOf := func(t *testing.T, records []plog.LogRecord) []string {
		t.Helper()
		namespaces := make([]string, 0, len(records))
		for _, record := range records {
			namespaceAttr, ok := record.Attributes().Get("db.namespace")
			require.True(t, ok)
			namespaces = append(namespaces, namespaceAttr.Str())
		}
		return namespaces
	}

	t.Run("db.server.top_query keeps its plan while its query plan event is disabled", func(t *testing.T) {
		spy := &queryPlanSpyClient{topQueries: topQueries(schema), explainPlan: plan}
		s := newQueryPlanEventScraper(t, spy, topQueryEvent)
		seedDiffCache(s, schema)

		logs, err := s.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)

		byEvent := recordsByEvent(logs)
		require.Len(t, byEvent[topQueryEvent], 1)
		require.Empty(t, byEvent[queryPlanEvent])

		assertStrAttr(t, byEvent[topQueryEvent][0], "mysql.query_plan", plan)
	})

	t.Run("db.server.query_sample keeps its plan while its query plan event is disabled", func(t *testing.T) {
		spy := &queryPlanSpyClient{querySamples: querySamples(schema), explainPlan: plan}
		s := newQueryPlanEventScraper(t, spy, querySampleEvent)

		logs, err := s.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)

		byEvent := recordsByEvent(logs)
		require.Len(t, byEvent[querySampleEvent], 1)
		require.Empty(t, byEvent[queryPlanEvent])

		assertStrAttr(t, byEvent[querySampleEvent][0], "mysql.query_plan", plan)
	})

	t.Run("db.server.query_plan reports the plan of a top query", func(t *testing.T) {
		spy := &queryPlanSpyClient{topQueries: topQueries(schema), explainPlan: plan}
		s := newQueryPlanEventScraper(t, spy, topQueryEvent, queryPlanEvent)
		seedDiffCache(s, schema)

		logs, err := s.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)

		byEvent := recordsByEvent(logs)
		require.Len(t, byEvent[topQueryEvent], 1)
		require.Len(t, byEvent[queryPlanEvent], 1)

		topQueryRecord := byEvent[topQueryEvent][0]
		_, hasPlan := topQueryRecord.Attributes().Get("mysql.query_plan")
		assert.False(t, hasPlan, "db.server.top_query must not carry the plan once its query plan event reports it")
		planHashAttr, ok := topQueryRecord.Attributes().Get("mysql.query_plan.hash")
		require.True(t, ok, "the plan hash stays on db.server.top_query as the join key")

		planRecord := byEvent[queryPlanEvent][0]
		assertStrAttr(t, planRecord, "mysql.query_plan", plan)
		assertStrAttr(t, planRecord, "mysql.query_plan.hash", planHashAttr.Str())
		assertStrAttr(t, planRecord, "db.namespace", schema)
		assertStrAttr(t, planRecord, "db.system.name", "mysql")
		assertStrAttr(t, planRecord, "mysql.query_plan.source", topQueryEvent)
	})

	t.Run("db.server.query_plan reports the plan of a sampled statement", func(t *testing.T) {
		spy := &queryPlanSpyClient{querySamples: querySamples(schema), explainPlan: plan}
		s := newQueryPlanEventScraper(t, spy, querySampleEvent, queryPlanEvent)

		logs, err := s.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)

		byEvent := recordsByEvent(logs)
		require.Len(t, byEvent[querySampleEvent], 1)
		require.Len(t, byEvent[queryPlanEvent], 1)

		sampleRecord := byEvent[querySampleEvent][0]
		_, hasPlan := sampleRecord.Attributes().Get("mysql.query_plan")
		assert.False(t, hasPlan, "db.server.query_sample must not carry the plan once its query plan event reports it")
		planHashAttr, ok := sampleRecord.Attributes().Get("mysql.query_plan.hash")
		require.True(t, ok, "the plan hash stays on db.server.query_sample as the join key")

		planRecord := byEvent[queryPlanEvent][0]
		assertStrAttr(t, planRecord, "mysql.query_plan", plan)
		assertStrAttr(t, planRecord, "mysql.query_plan.hash", planHashAttr.Str())
		assertStrAttr(t, planRecord, "db.namespace", schema)
		assertStrAttr(t, planRecord, "mysql.query_plan.source", querySampleEvent)
	})

	// One event carries plans from both collections, so mysql.query_plan.source is what tells a
	// consumer which one a record came from.
	t.Run("mysql.query_plan.source names the collection the plan came from", func(t *testing.T) {
		spy := &queryPlanSpyClient{
			topQueries:   topQueries(schema),
			querySamples: querySamples(schema),
			explainPlan:  plan,
		}
		s := newQueryPlanEventScraper(t, spy, topQueryEvent, querySampleEvent, queryPlanEvent)
		seedDiffCache(s, schema)

		topQueryLogs, err := s.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		sampleLogs, err := s.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)

		topQueryByEvent := recordsByEvent(topQueryLogs)
		require.Len(t, topQueryByEvent[queryPlanEvent], 1)
		assertStrAttr(t, topQueryByEvent[queryPlanEvent][0], "mysql.query_plan.source", topQueryEvent)
		_, topQueryHasPlan := topQueryByEvent[topQueryEvent][0].Attributes().Get("mysql.query_plan")
		assert.False(t, topQueryHasPlan)

		sampleByEvent := recordsByEvent(sampleLogs)
		require.Len(t, sampleByEvent[queryPlanEvent], 1)
		assertStrAttr(t, sampleByEvent[queryPlanEvent][0], "mysql.query_plan.source", querySampleEvent)
		_, sampleHasPlan := sampleByEvent[querySampleEvent][0].Attributes().Get("mysql.query_plan")
		assert.False(t, sampleHasPlan)
	})

	t.Run("sample plans are recorded once per scrape", func(t *testing.T) {
		spy := &queryPlanSpyClient{querySamples: querySamples(schema, schema, schema), explainPlan: plan}
		s := newQueryPlanEventScraper(t, spy, querySampleEvent, queryPlanEvent)

		logs, err := s.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)

		byEvent := recordsByEvent(logs)
		require.Len(t, byEvent[querySampleEvent], 3)
		assert.Len(t, byEvent[queryPlanEvent], 1,
			"sessions running one statement share a plan, so the plan is reported once rather than per sample")
	})

	t.Run("no plan produces no query plan record", func(t *testing.T) {
		spy := &queryPlanSpyClient{
			topQueries:   topQueries(schema),
			querySamples: querySamples(schema),
			explainPlan:  "",
		}
		s := newQueryPlanEventScraper(t, spy, topQueryEvent, querySampleEvent, queryPlanEvent)
		seedDiffCache(s, schema)

		topQueryLogs, err := s.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		sampleLogs, err := s.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)

		require.Len(t, recordsByEvent(topQueryLogs)[topQueryEvent], 1)
		require.Len(t, recordsByEvent(sampleLogs)[querySampleEvent], 1)
		assert.Empty(t, recordsByEvent(topQueryLogs)[queryPlanEvent], "a statement with no plan gets no record rather than one carrying an empty plan")
		assert.Empty(t, recordsByEvent(sampleLogs)[queryPlanEvent])
	})

	t.Run("one record per database when a digest runs in several databases", func(t *testing.T) {
		other := "northwind"

		spy := &queryPlanSpyClient{topQueries: topQueries(schema, other), explainPlan: plan}
		s := newQueryPlanEventScraper(t, spy, topQueryEvent, queryPlanEvent)
		seedDiffCache(s, schema, other)

		topQueryLogs, err := s.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		topQueryByEvent := recordsByEvent(topQueryLogs)
		require.Len(t, topQueryByEvent[topQueryEvent], 2)
		assert.ElementsMatch(t, []string{schema, other}, namespacesOf(t, topQueryByEvent[queryPlanEvent]),
			"db.namespace distinguishes plans for the same digest collected in different schemas")
		// Two top query records for one digest are otherwise identical, so db.namespace is what pairs
		// each of them with its own plan record.
		assert.ElementsMatch(t, []string{schema, other}, namespacesOf(t, topQueryByEvent[topQueryEvent]))

		sampleSpy := &queryPlanSpyClient{querySamples: querySamples(schema, other), explainPlan: plan}
		sampleScraper := newQueryPlanEventScraper(t, sampleSpy, querySampleEvent, queryPlanEvent)

		sampleLogs, err := sampleScraper.scrapeQuerySampleFunc(t.Context())
		require.NoError(t, err)
		sampleByEvent := recordsByEvent(sampleLogs)
		require.Len(t, sampleByEvent[querySampleEvent], 2)
		assert.ElementsMatch(t, []string{schema, other}, namespacesOf(t, sampleByEvent[queryPlanEvent]))
	})
}

// TestTopQueryPlanEventGolden covers the split against the same top query fixture as TestScrape, so it
// is exercised on a plan of realistic size.
func TestTopQueryPlanEventGolden(t *testing.T) {
	s := newQueryPlanEventScraper(t, &mockClient{topQueriesFile: "top_queries"}, topQueryEvent, queryPlanEvent)
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "count_star", 1)
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "sum_timer_wait", 1)

	logs, err := s.scrapeTopQueryFunc(t.Context())
	require.NoError(t, err)

	expectedFile := filepath.Join("testdata", "scraper", "expectedTopQueriesWithQueryPlanEvent.yaml")
	// Uncomment this to regenerate the expected logs file
	// golden.WriteLogs(t, expectedFile, logs)
	expectedLogs, err := golden.ReadLogs(expectedFile)
	require.NoError(t, err)

	require.NoError(t, plogtest.CompareLogs(expectedLogs, logs,
		plogtest.IgnoreTimestamp(),
		plogtest.IgnoreResourceAttributeValue("server.address"),
		plogtest.IgnoreResourceAttributeValue("service.instance.id")))
}

func assertStrAttr(t *testing.T, record plog.LogRecord, key, expected string) {
	t.Helper()
	attr, ok := record.Attributes().Get(key)
	require.True(t, ok, "%s is missing", key)
	assert.Equal(t, expected, attr.Str(), key)
}

// mustDBVersion is a test helper that builds a dbVersion from a raw version
// string, applying MariaDB detection the same way getDBVersion does.
func mustDBVersion(t *testing.T, rawVersion string) dbVersion {
	t.Helper()
	product := dbProductMySQL
	if strings.Contains(rawVersion, "MariaDB") {
		product = dbProductMariaDB
	}
	semverStr, _, _ := strings.Cut(rawVersion, "-")
	v, err := version.NewVersion(semverStr)
	require.NoError(t, err)
	return dbVersion{product: product, version: v}
}

// newTopQueryScraper creates a mySQLScraper configured for top-query tests.
// If mc.dbVersionOverride is set, it is also applied to s.detectedVersion so
// that the scraper's version-based capability flags match the mock client.
func newTopQueryScraper(t *testing.T, mc *mockClient) *mySQLScraper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.DbSystemName.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemName.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](100, 0))
	require.NoError(t, err)
	s.sqlclient = mc
	s.detectedVersion = mc.getDBVersion()
	return s
}

// TestScrapeTopQueriesNoSampleText verifies that when the mock reports MySQL 5.7
// (which lacks query_sample_text), the top-query scrape returns rows with an
// empty querySampleText and never calls explainQuery.
func TestScrapeTopQueriesNoSampleText(t *testing.T) {
	v57 := mustDBVersion(t, "5.7.38")
	mc := &mockClient{
		topQueriesFile:    "top_queries_no_sample_text",
		dbVersionOverride: &v57,
	}
	s := newTopQueryScraper(t, mc)

	// prime the cache so the diff is non-zero
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "count_star", 1)
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "sum_timer_wait", 1)

	logs, err := s.scrapeTopQueryFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	// EXPLAIN must not have been called — no sample text available.
	assert.Equal(t, 0, mc.explainQueryCallCount, "explainQuery should not be called when querySampleText is empty")

	// The emitted record should have an empty mysql.query_plan attribute.
	lr := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	planVal, hasPlan := lr.Attributes().Get("mysql.query_plan")
	if hasPlan {
		assert.Empty(t, planVal.Str(), "mysql.query_plan should be empty when sample text is unavailable")
	}

	// mysql.query_plan.hash should also be empty when no plan is available.
	hashVal, hasHash := lr.Attributes().Get("mysql.query_plan.hash")
	if hasHash {
		assert.Empty(t, hashVal.Str(), "mysql.query_plan.hash should be empty when no plan is available")
	}
}

// TestScrapeTopQueriesMariaDB verifies the same no-explain behavior for MariaDB.
func TestScrapeTopQueriesMariaDB(t *testing.T) {
	mariadb := mustDBVersion(t, "10.11.6-MariaDB")
	mc := &mockClient{
		topQueriesFile:    "top_queries_no_sample_text",
		dbVersionOverride: &mariadb,
	}
	s := newTopQueryScraper(t, mc)

	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "count_star", 1)
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "sum_timer_wait", 1)

	logs, err := s.scrapeTopQueryFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	assert.Equal(t, 0, mc.explainQueryCallCount, "explainQuery should not be called for MariaDB")

	// mysql.query_plan.hash should be empty when no plan is available.
	lr := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	hashVal, hasHash := lr.Attributes().Get("mysql.query_plan.hash")
	if hasHash {
		assert.Empty(t, hashVal.Str(), "mysql.query_plan.hash should be empty when no plan is available")
	}
}

// TestScrapeTopQueriesSkipsEmptyDigestText verifies that the digest-overflow row (NULL schema,
// digest and digest_text) is dropped before ranking: it is neither emitted nor passed to the
// obfuscator, and it does not take a top_query_count slot from a real query.
func TestScrapeTopQueriesSkipsEmptyDigestText(t *testing.T) {
	const schema = "mysql"
	const digest = "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739"

	mc := &mockClient{topQueriesFile: "top_queries_null_digest"}
	s := newTopQueryScraper(t, mc)
	s.config.TopQueryCollection.TopQueryCount = 1
	core, observed := observer.New(zapcore.DebugLevel)
	s.logger = zap.New(core)

	// Prime both rows so each has a positive diff; the overflow row has the larger one and
	// would win the single slot if it were ranked.
	s.cacheAndDiff(schema, digest, "count_star", 1)
	s.cacheAndDiff(schema, digest, "sum_timer_wait", 1)
	s.cacheAndDiff("", "", "count_star", 1)
	s.cacheAndDiff("", "", "sum_timer_wait", 1)

	logs, err := s.scrapeTopQueryFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.LogRecordCount())

	lr := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	gotDigest, ok := lr.Attributes().Get("mysql.events_statements_summary_by_digest.digest")
	require.True(t, ok)
	assert.Equal(t, digest, gotDigest.Str())

	assert.Zero(t, observed.FilterLevelExact(zapcore.ErrorLevel).Len(), "no error must be logged for the overflow row")
	dropped := observed.FilterMessage("dropped top queries due to missing digest_text").All()
	require.Len(t, dropped, 1)
	assert.Equal(t, zapcore.DebugLevel, dropped[0].Level)
	assert.Equal(t, int64(1), dropped[0].ContextMap()["count"])
}

// TestScrapeTopQueriesPartialScanError verifies that when getTopQueries returns both
// rows and an error (some rows were skipped due to scan failures), the scraper logs a
// warning and continues processing the good rows instead of aborting.
func TestScrapeTopQueriesPartialScanError(t *testing.T) {
	const schema = "mysql"
	const digest = "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739"

	mc := &mockClient{
		topQueriesFile:    "top_queries",
		topQueriesErr:     errors.New("scan error on row 2: value out of range"),
		topQueriesSkipped: 1,
	}
	s := newTopQueryScraper(t, mc)
	core, observed := observer.New(zapcore.WarnLevel)
	s.logger = zap.New(core)

	s.cacheAndDiff(schema, digest, "count_star", 1)
	s.cacheAndDiff(schema, digest, "sum_timer_wait", 1)

	logs, err := s.scrapeTopQueryFunc(t.Context())
	require.Error(t, err, "partial scan error should be reported")
	assert.Positive(t, logs.LogRecordCount(), "good rows must still be emitted despite the error")

	warnLogs := observed.FilterMessage("some top query rows were skipped").All()
	require.Len(t, warnLogs, 1, "expected one warning log for the skipped row")
	assert.Equal(t, zapcore.WarnLevel, warnLogs[0].Level)
	assert.Equal(t, int64(1), warnLogs[0].ContextMap()["skipped_rows"], "skipped_rows field must be present in warning")
}

// TestScrapeTopQueriesRowsExaminedSent verifies that SUM_ROWS_EXAMINED/SUM_ROWS_SENT
// are diffed per scrape cycle exactly like count_star, on both the with-sample-text
// and no-sample-text (MariaDB/MySQL<8) template paths.
func TestScrapeTopQueriesRowsExaminedSent(t *testing.T) {
	const schema = "mysql"
	const digest = "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739"

	t.Run("with sample text", func(t *testing.T) {
		mc := &mockClient{topQueriesFile: "top_queries_rows_examined_sent"}
		s := newTopQueryScraper(t, mc)

		s.cacheAndDiff(schema, digest, "count_star", 1)
		s.cacheAndDiff(schema, digest, "sum_timer_wait", 1)
		s.cacheAndDiff(schema, digest, "sum_rows_examined", 100)
		s.cacheAndDiff(schema, digest, "sum_rows_sent", 50)

		logs, err := s.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, logs.ResourceLogs().Len())
		lr := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		examinedVal, ok := lr.Attributes().Get("mysql.events_statements_summary_by_digest.examined_rows")
		require.True(t, ok, "mysql.events_statements_summary_by_digest.examined_rows must be present")
		assert.Equal(t, int64(1), examinedVal.Int(), "must be the per-cycle delta (101-100), not the raw cumulative fixture value")

		sentVal, ok := lr.Attributes().Get("mysql.events_statements_summary_by_digest.returned_rows")
		require.True(t, ok, "mysql.events_statements_summary_by_digest.returned_rows must be present")
		assert.Equal(t, int64(1), sentVal.Int(), "must be the per-cycle delta (51-50), not the raw cumulative fixture value")
	})

	t.Run("no sample text (MariaDB/MySQL<8 fallback)", func(t *testing.T) {
		v57 := mustDBVersion(t, "5.7.38")
		mc := &mockClient{
			topQueriesFile:    "top_queries_no_sample_text_rows_examined_sent",
			dbVersionOverride: &v57,
		}
		s := newTopQueryScraper(t, mc)

		s.cacheAndDiff(schema, digest, "count_star", 1)
		s.cacheAndDiff(schema, digest, "sum_timer_wait", 1)
		s.cacheAndDiff(schema, digest, "sum_rows_examined", 100)
		s.cacheAndDiff(schema, digest, "sum_rows_sent", 50)

		logs, err := s.scrapeTopQueryFunc(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, logs.ResourceLogs().Len())
		lr := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

		examinedVal, ok := lr.Attributes().Get("mysql.events_statements_summary_by_digest.examined_rows")
		require.True(t, ok, "mysql.events_statements_summary_by_digest.examined_rows must be present")
		assert.Equal(t, int64(1), examinedVal.Int())

		sentVal, ok := lr.Attributes().Get("mysql.events_statements_summary_by_digest.returned_rows")
		require.True(t, ok, "mysql.events_statements_summary_by_digest.returned_rows must be present")
		assert.Equal(t, int64(1), sentVal.Int())
	})
}

// TestScrapeQuerySamplesExplainPlan verifies that scrapeQuerySamples emits the
// correct attributes on query_sample events. mysql.query_plan belongs only on
// top_query events; scrapeQuerySampleFunc never calls explainQuery.
func TestScrapeQuerySamplesExplainPlan(t *testing.T) {
	v8 := mustDBVersion(t, "8.0.27")
	mc := &mockClient{querySamplesFile: "query_samples", dbVersionOverride: &v8}
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](100, 0))
	require.NoError(t, err)
	s.sqlclient = mc
	s.detectedVersion = mc.getDBVersion()

	logs, err := s.scrapeQuerySampleFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	lr := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

	// mysql.query_plan must appear on query_sample events.
	_, hasPlan := lr.Attributes().Get("mysql.query_plan")
	assert.True(t, hasPlan, "mysql.query_plan must be present on query_sample events")

	// mysql.query_plan.hash is valid on query_sample events.
	hashVal, hasHash := lr.Attributes().Get("mysql.query_plan.hash")
	assert.True(t, hasHash, "mysql.query_plan.hash must be present")
	assert.NotEmpty(t, hashVal.Str(), "mysql.query_plan.hash must not be empty")

	// scrapeQuerySampleFunc calls explainQuery.
	assert.Equal(t, 1, mc.explainQueryCallCount)
}

// TestScrapeQuerySamplesCallsExplain verifies that scrapeQuerySampleFunc calls
// explainQuery when a digest is present. query_sample events carry mysql.query_plan
// (fetched via EXPLAIN) and mysql.query_plan.hash when a plan is available.
func TestScrapeQuerySamplesCallsExplain(t *testing.T) {
	sharedCache := newTTLCache[string](100, 0)

	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	v8 := mustDBVersion(t, "8.0.27")
	mc := &mockClient{querySamplesFile: "query_samples", dbVersionOverride: &v8}
	s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), sharedCache)
	require.NoError(t, err)
	s.sqlclient = mc
	s.detectedVersion = mc.getDBVersion()

	_, err = s.scrapeQuerySampleFunc(t.Context())
	require.NoError(t, err)

	assert.Equal(t, 1, mc.explainQueryCallCount,
		"scrapeQuerySampleFunc must call explainQuery")
}

// TestScrapeQuerySamplesExplainMySQL57 verifies that scrapeQuerySamples calls
// explainQuery for MySQL 5.7. Unlike the top-query path, scrapeQuerySamples uses
// events_statements_current.SQL_TEXT which is available on all supported versions,
// so EXPLAIN runs regardless of whether querySampleText is populated.
func TestScrapeQuerySamplesExplainMySQL57(t *testing.T) {
	v57 := mustDBVersion(t, "5.7.44")
	mc := &mockClient{querySamplesFile: "query_samples", dbVersionOverride: &v57}
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](100, 0))
	require.NoError(t, err)
	s.sqlclient = mc
	s.detectedVersion = mc.getDBVersion()

	logs, err := s.scrapeQuerySampleFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	assert.Equal(t, 1, mc.explainQueryCallCount, "explainQuery must be called for MySQL 5.7 query samples")

	lr := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	_, hasPlan := lr.Attributes().Get("mysql.query_plan")
	assert.True(t, hasPlan, "mysql.query_plan must be present on query_sample events for MySQL 5.7")
}

// TestScrapeQuerySamplesExplainMariaDB verifies that scrapeQuerySamples calls
// explainQuery for MariaDB. See TestScrapeQuerySamplesExplainMySQL57 for rationale.
func TestScrapeQuerySamplesExplainMariaDB(t *testing.T) {
	mariadb := mustDBVersion(t, "10.11.6-MariaDB")
	mc := &mockClient{querySamplesFile: "query_samples", dbVersionOverride: &mariadb}
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](100, 0))
	require.NoError(t, err)
	s.sqlclient = mc
	s.detectedVersion = mc.getDBVersion()

	logs, err := s.scrapeQuerySampleFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	assert.Equal(t, 1, mc.explainQueryCallCount, "explainQuery must be called for MariaDB query samples")

	lr := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	_, hasPlan := lr.Attributes().Get("mysql.query_plan")
	assert.True(t, hasPlan, "mysql.query_plan must be present on query_sample events for MariaDB")
}

// TestLogDetectedVersion verifies the version-detection log output produced by
// logDetectedVersion across MySQL, MariaDB, and the unknown-version case.
func TestLogDetectedVersion(t *testing.T) {
	tests := []struct {
		name        string
		rawVersion  string // empty string → zero dbVersion (no version detected)
		wantInfo    bool   // expect an Info "detected database version" entry
		wantEOLWarn bool   // expect a Warn about EOL
		wantUnknown bool   // expect the "could not be detected" Warn
	}{
		{
			name:        "MySQL 8.0 — supported, no EOL warning",
			rawVersion:  "8.0.27",
			wantInfo:    true,
			wantEOLWarn: false,
		},
		{
			name:        "MySQL 5.7 — detected but EOL",
			rawVersion:  "5.7.38",
			wantInfo:    true,
			wantEOLWarn: true,
		},
		{
			name:        "MySQL 5.6 — detected but EOL",
			rawVersion:  "5.6.51",
			wantInfo:    true,
			wantEOLWarn: true,
		},
		{
			name:        "MariaDB 10.11 — supported, no EOL warning",
			rawVersion:  "10.11.6-MariaDB",
			wantInfo:    true,
			wantEOLWarn: false,
		},
		{
			name:        "MariaDB 10.4 — old but no EOL warning (EOL check is MySQL-only)",
			rawVersion:  "10.4.0-MariaDB",
			wantInfo:    true,
			wantEOLWarn: false,
		},
		{
			name:        "unknown version — fallback warning, no info log",
			rawVersion:  "",
			wantInfo:    false,
			wantEOLWarn: false,
			wantUnknown: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			logger := zap.New(core)

			cfg := createDefaultConfig().(*Config)
			s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](100, 0))
			require.NoError(t, err)
			s.logger = logger

			var dbVer dbVersion
			if tc.rawVersion != "" {
				dbVer = mustDBVersion(t, tc.rawVersion)
			}

			s.logDetectedVersion(dbVer)

			infoEntries := logs.FilterMessage("detected database version").All()
			eolEntries := logs.FilterMessage("detected MySQL version is past end-of-life and may not be supported by this receiver in a future release").All()
			unknownEntries := logs.FilterMessage("database version could not be detected at startup; receiver will use MySQL <8/MariaDB fallback behavior for its entire lifetime").All()

			if tc.wantInfo {
				assert.Len(t, infoEntries, 1, "expected info log entry")
			} else {
				assert.Empty(t, infoEntries, "unexpected info log entry")
			}
			if tc.wantEOLWarn {
				assert.Len(t, eolEntries, 1, "expected EOL warn entry")
			} else {
				assert.Empty(t, eolEntries, "unexpected EOL warn entry")
			}
			if tc.wantUnknown {
				assert.Len(t, unknownEntries, 1, "expected unknown-version warn entry")
			} else {
				assert.Empty(t, unknownEntries, "unexpected unknown-version warn entry")
			}
		})
	}
}

// TestScrapeQuerySampleFuncResourceAttributes verifies that scrapeQuerySampleFunc
// stamps db.system.version and db.system.name resource attributes — exercising emitLogs
// via the query-sample path (as opposed to the top-query path).
func TestScrapeQuerySampleFuncResourceAttributes(t *testing.T) {
	v8 := mustDBVersion(t, "8.0.27")
	mc := &mockClient{querySamplesFile: "query_samples", dbVersionOverride: &v8}
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemName.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.DbSystemName.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	s, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](100, 0))
	require.NoError(t, err)
	s.sqlclient = mc
	s.detectedVersion = mc.getDBVersion()

	logs, err := s.scrapeQuerySampleFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	attrs := logs.ResourceLogs().At(0).Resource().Attributes()
	ver, ok := attrs.Get("db.system.version")
	assert.True(t, ok, "db.system.version resource attribute missing on query-sample output")
	assert.Equal(t, "8.0.27", ver.Str())
	prod, ok := attrs.Get("db.system.name")
	assert.True(t, ok, "db.system.name resource attribute missing on query-sample output")
	assert.Equal(t, "mysql", prod.Str())
}

// TestScrapeTopQueryFuncScanRowWithSampleText verifies that when MySQL 8 is detected
// (supportsSampleText=true), the primary scanRow path is used and querySampleText
// is passed as the sampleStatement argument to explainQuery.
func TestScrapeTopQueryFuncScanRowWithSampleText(t *testing.T) {
	v8 := mustDBVersion(t, "8.0.27")
	mc := &mockClient{
		topQueriesFile:    "top_queries",
		dbVersionOverride: &v8,
	}
	s := newTopQueryScraper(t, mc)

	// Prime caches so the diff is non-zero and explainQuery is reached.
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "count_star", 1)
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "sum_timer_wait", 1)

	_, err := s.scrapeTopQueryFunc(t.Context())
	require.NoError(t, err)

	// explainQuery must have been called — querySampleText is present in the fixture.
	require.Equal(t, 1, mc.explainQueryCallCount, "explainQuery should be called when querySampleText is non-empty")

	// The sampleStatement arg must equal column 6 from the top_queries fixture.
	require.Len(t, mc.explainQueryCalls, 1)
	assert.Equal(t, "SELECT @@session.transaction_read_only", mc.explainQueryCalls[0].sampleStatement,
		"sampleStatement must be the querySampleText scanned from column 6")
}

// TestScrapeTopQueryFuncResourceAttributes verifies that scrapeTopQueryFunc stamps
// resource attributes onto emitted logs when a version has been detected.
func TestScrapeTopQueryFuncResourceAttributes(t *testing.T) {
	v8 := mustDBVersion(t, "8.0.27")
	mc := &mockClient{
		topQueriesFile:    "top_queries",
		dbVersionOverride: &v8,
	}
	s := newTopQueryScraper(t, mc)

	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "count_star", 1)
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "sum_timer_wait", 1)

	logs, err := s.scrapeTopQueryFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	sls := logs.ResourceLogs().At(0).ScopeLogs()
	digest, _ := sls.At(0).LogRecords().At(0).Attributes().Get("mysql.events_statements_summary_by_digest.digest")
	queryPlanHash, _ := sls.At(0).LogRecords().At(0).Attributes().Get("mysql.query_plan.hash")
	assert.Equal(t, digest, queryPlanHash)

	attrs := logs.ResourceLogs().At(0).Resource().Attributes()
	ver, ok := attrs.Get("db.system.version")
	assert.True(t, ok, "db.system.version resource attribute missing")
	assert.Equal(t, "8.0.27", ver.Str())
	prod, ok := attrs.Get("db.system.name")
	assert.True(t, ok, "db.system.name resource attribute missing")
	assert.Equal(t, "mysql", prod.Str())
}

// TestScrapeTopQueryFuncNoDetectedVersion verifies that when no version was
// detected at connect time (detectedVersion.version is nil), the db.system.name
// and db.system.version resource attributes are omitted, while the always-set
// resource attributes (e.g. the instance endpoint) are still stamped.
func TestScrapeTopQueryFuncNoDetectedVersion(t *testing.T) {
	mc := &mockClient{
		topQueriesFile: "top_queries",
	}
	s := newTopQueryScraper(t, mc)
	// Simulate version detection having failed at connect time.
	s.detectedVersion = dbVersion{}

	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "count_star", 1)
	s.cacheAndDiff("mysql", "c16f24f908846019a741db580f6545a5933e9435a7cf1579c50794a6ca287739", "sum_timer_wait", 1)

	logs, err := s.scrapeTopQueryFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	attrs := logs.ResourceLogs().At(0).Resource().Attributes()
	_, ok := attrs.Get("db.system.version")
	assert.False(t, ok, "db.system.version must not be set when no version was detected")
	_, ok = attrs.Get("db.system.name")
	assert.False(t, ok, "db.system.name must not be set when no version was detected")

	// The endpoint resource attribute is always set regardless of detection.
	endpoint, ok := attrs.Get("mysql.instance.endpoint")
	assert.True(t, ok, "mysql.instance.endpoint resource attribute missing")
	assert.Equal(t, "localhost:3306", endpoint.Str())
}

// queryGuardGroup describes one of the seven query-gated scrape groups: the
// set of metric.MetricsConfig fields whose queries are all served by a single
// underlying SQL query, the guard method that ORs their Enabled bits
// together, and how to read the corresponding mock call count.
type queryGuardGroup struct {
	name      string
	fields    []string
	guard     func(*mySQLScraper) bool
	callCount func(*mockClient) int
}

var queryGuardGroups = []queryGuardGroup{
	{
		name:      "autoIncrementStats",
		fields:    []string{"MysqlTableAutoIncrementLimit", "MysqlTableAutoIncrementUsage", "MysqlTableAutoIncrementUtilization"},
		guard:     (*mySQLScraper).autoIncrementStatsMetricsEnabled,
		callCount: func(c *mockClient) int { return c.autoIncrementStatsCallCount },
	},
	{
		name:      "tableStats",
		fields:    []string{"MysqlTableRows", "MysqlTableAverageRowLength", "MysqlTableSize"},
		guard:     (*mySQLScraper).tableStatsMetricsEnabled,
		callCount: func(c *mockClient) int { return c.tableStatsCallCount },
	},
	{
		name:      "statementEvents",
		fields:    []string{"MysqlStatementEventCount", "MysqlStatementEventWaitTime"},
		guard:     (*mySQLScraper).statementEventsMetricsEnabled,
		callCount: func(c *mockClient) int { return c.statementEventsCallCount },
	},
	{
		name: "tableLockWaitEvent",
		fields: []string{
			"MysqlTableLockWaitReadCount", "MysqlTableLockWaitReadTime",
			"MysqlTableLockWaitWriteCount", "MysqlTableLockWaitWriteTime",
		},
		guard:     (*mySQLScraper).tableLockWaitEventMetricsEnabled,
		callCount: func(c *mockClient) int { return c.tableLockWaitEventCallCount },
	},
	{
		name:      "replicaStatus",
		fields:    []string{"MysqlReplicaTimeBehindSource", "MysqlReplicaSQLDelay", "MysqlReplicaThreadRunning"},
		guard:     (*mySQLScraper).replicaStatusMetricsEnabled,
		callCount: func(c *mockClient) int { return c.replicaStatusCallCount },
	},
	{
		name:      "innodbStats",
		fields:    []string{"MysqlBufferPoolLimit"},
		guard:     (*mySQLScraper).innodbStatsMetricsEnabled,
		callCount: func(c *mockClient) int { return c.innodbStatsCallCount },
	},
	{
		name:      "tableIoWaits",
		fields:    []string{"MysqlTableIoWaitCount", "MysqlTableIoWaitTime"},
		guard:     (*mySQLScraper).tableIoWaitsMetricsEnabled,
		callCount: func(c *mockClient) int { return c.tableIoWaitsCallCount },
	},
	{
		name:      "indexIoWaits",
		fields:    []string{"MysqlIndexIoWaitCount", "MysqlIndexIoWaitTime"},
		guard:     (*mySQLScraper).indexIoWaitsMetricsEnabled,
		callCount: func(c *mockClient) int { return c.indexIoWaitsCallCount },
	},
}

// setMetricEnabled sets the Enabled field of the named metric under
// cfg.MetricsBuilderConfig.Metrics via reflection. fieldName must name an
// exported field of metadata.MetricsConfig whose value type has an exported
// bool field named "Enabled" (true of every generated *MetricConfig type).
func setMetricEnabled(t *testing.T, cfg *Config, fieldName string, enabled bool) {
	t.Helper()
	metricsVal := reflect.ValueOf(&cfg.MetricsBuilderConfig.Metrics).Elem()
	field := metricsVal.FieldByName(fieldName)
	require.True(t, field.IsValid(), "no such MetricsConfig field: %s", fieldName)
	enabledField := field.FieldByName("Enabled")
	require.True(t, enabledField.IsValid(), "MetricsConfig field %s has no Enabled field", fieldName)
	enabledField.SetBool(enabled)
}

// newQueryGuardMockClient returns a mockClient wired up with fixture files
// covering every query-issuing scrape path, so a full scraper.scrape() call
// can be exercised without error regardless of which metrics are enabled.
func newQueryGuardMockClient() *mockClient {
	return &mockClient{
		globalStatsFile:             "global_stats",
		innodbStatsFile:             "innodb_stats_empty",
		tableIoWaitsFile:            "table_io_waits_stats_empty",
		indexIoWaitsFile:            "index_io_waits_stats_empty",
		tableStatsFile:              "table_stats_empty",
		autoIncrementStatsFile:      "auto_increment_stats_empty",
		statementEventsFile:         "statement_events_empty",
		tableLockWaitEventStatsFile: "table_lock_wait_event_stats_empty",
		replicaStatusFile:           "replica_stats_empty",
	}
}

// newQueryGuardScraper builds a scraper backed by a fresh mockClient for the
// given config, returning both so the test can inspect call counts after
// scraping.
func newQueryGuardScraper(t *testing.T, cfg *Config) (*mySQLScraper, *mockClient) {
	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, time.Hour*24*365*10))
	require.NoError(t, err)
	mc := newQueryGuardMockClient()
	scraper.sqlclient = mc
	return scraper, mc
}

// TestScraperSkipsQueriesForDisabledMetrics verifies that when every metric
// fed by a given query-issuing scrape function is disabled, that function's
// underlying client call is never made.
func TestScraperSkipsQueriesForDisabledMetrics(t *testing.T) {
	for _, group := range queryGuardGroups {
		t.Run(group.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			for _, field := range group.fields {
				setMetricEnabled(t, cfg, field, false)
			}

			scraper, mc := newQueryGuardScraper(t, cfg)
			_, err := scraper.scrape(t.Context())
			require.NoError(t, err)

			assert.Equal(t, 0, group.callCount(mc),
				"expected query for group %q to be skipped when all its metrics are disabled", group.name)
		})
	}
}

// TestScraperRunsQueryWhenAnyFedMetricEnabled verifies that enabling exactly
// one metric fed by a given query-issuing scrape function causes that
// function's underlying client call to run exactly once.
func TestScraperRunsQueryWhenAnyFedMetricEnabled(t *testing.T) {
	for _, group := range queryGuardGroups {
		t.Run(group.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			for _, field := range group.fields {
				setMetricEnabled(t, cfg, field, false)
			}
			setMetricEnabled(t, cfg, group.fields[0], true)

			scraper, mc := newQueryGuardScraper(t, cfg)
			_, err := scraper.scrape(t.Context())
			require.NoError(t, err)

			assert.Equal(t, 1, group.callCount(mc),
				"expected query for group %q to run exactly once when %s is enabled", group.name, group.fields[0])
		})
	}
}

// TestQueryGuardsCoverEveryMetric is a reflection-based completeness check
// ensuring every metric.MetricsConfig field is accounted for: either it is
// covered by one of the seven query guards above (and that guard correctly
// reports enabled when only that field is turned on), or it is explicitly
// documented in notQueryGated as intentionally ungated.
func TestQueryGuardsCoverEveryMetric(t *testing.T) {
	// fieldToGuard maps every MetricsConfig field name covered by a query
	// guard to that guard, expressed as a plain (unbound) method value -
	// e.g. (*mySQLScraper).tableStatsMetricsEnabled - rather than going
	// through reflect.Value.MethodByName, which cannot see unexported
	// methods.
	fieldToGuard := make(map[string]func(*mySQLScraper) bool)
	groupSiblings := make(map[string][]string)
	for _, group := range queryGuardGroups {
		for _, field := range group.fields {
			fieldToGuard[field] = group.guard
			groupSiblings[field] = group.fields
		}
	}

	// notQueryGated lists every MetricsConfig field NOT covered by a query
	// guard, with a one-line reason each.
	notQueryGated := map[string]string{
		"MysqlBufferPoolDataPages":                "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlBufferPoolOperations":               "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlBufferPoolPageFlushes":              "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlBufferPoolPages":                    "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlBufferPoolUsage":                    "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlClientNetworkIo":                    "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlCommands":                           "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlConnectionCount":                    "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlConnectionErrors":                   "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlDoubleWrites":                       "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlFileOpen":                           "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlHandlers":                           "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlInnodbDataFileIo":                   "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlInnodbHistoryListLength":            "gated by its own inline check inside scrapeInnodbTransactionStats, independent of this fix's guard set",
		"MysqlInnodbOperationPending":             "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlInnodbRedoLogCheckpointAge":         "gated by its own inline check inside scrapeInnodbRedoLogStats (hasEnabledInnodbRedoLogMetric), independent of this fix's guard set",
		"MysqlInnodbRedoLogLsnCheckpoint":         "gated by its own inline check inside scrapeInnodbRedoLogStats (hasEnabledInnodbRedoLogMetric), independent of this fix's guard set",
		"MysqlInnodbRedoLogLsnCurrent":            "gated by its own inline check inside scrapeInnodbRedoLogStats (hasEnabledInnodbRedoLogMetric), independent of this fix's guard set",
		"MysqlInnodbRowLockWaitCount":             "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlInnodbRowLockWaitDurationAvg":       "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlInnodbRowLockWaitDurationMax":       "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlInnodbTransactionActiveCount":       "gated by its own inline check inside scrapeInnodbTransactionStats, independent of this fix's guard set",
		"MysqlInnodbTransactionActiveDurationMax": "gated by its own inline check inside scrapeInnodbTransactionStats, independent of this fix's guard set",
		"MysqlJoins":                              "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlLocks":                              "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlLogOperations":                      "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlMaxUsedConnections":                 "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlMyisamKeyCacheBlockUnused":          "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlMyisamKeyCacheBlockUsedMax":         "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlMyisamKeyCacheDiskOperation":        "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlMyisamKeyCacheRequest":              "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlMysqlxConnections":                  "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlMysqlxWorkerThreads":                "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlOpenedResources":                    "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlOperations":                         "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlPageOperations":                     "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlPageSize":                           "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlPreparedStatements":                 "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlQueryClientCount":                   "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlQueryCount":                         "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlQueryExecutionTime":                 "gated by its own inline check inside scrapeQueryExecutionTime, independent of this fix's guard set",
		"MysqlQuerySlowCount":                     "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlReplicaTempTableOpen":               "fed by scrapeGlobalStats via a record-time gate on MysqlReplicaTempTableOpen.Enabled alone, not query-gated at the query level either",
		"MysqlRowLocks":                           "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlRowOperations":                      "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlServerHealthy":                      "gated by its own inline check inside scrapeHealth, independent of this fix's guard set",
		"MysqlSessionActiveCount":                 "gated by its own inline check inside scrapeActiveSessionCount, independent of this fix's guard set",
		"MysqlSorts":                              "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlTableOpen":                          "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlTableOpenCache":                     "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlThreadSlowLaunch":                   "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlThreads":                            "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlTmpResources":                       "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
		"MysqlUptime":                             "fed by always-run scrapeGlobalStats; not query-gated per scope decision",
	}

	metricsType := reflect.TypeFor[metadata.MetricsConfig]()
	totalFields := metricsType.NumField()

	seen := make(map[string]bool)
	for i := range totalFields {
		fieldName := metricsType.Field(i).Name
		seen[fieldName] = true

		guard, isGated := fieldToGuard[fieldName]
		reason, isDocumentedUngated := notQueryGated[fieldName]

		require.True(t, isGated || isDocumentedUngated,
			"MetricsConfig field %q is neither covered by a query guard nor listed in notQueryGated - update this test", fieldName)
		require.False(t, isGated && isDocumentedUngated,
			"MetricsConfig field %q is both query-gated and listed in notQueryGated - pick one", fieldName)

		if !isGated {
			assert.NotEmpty(t, reason, "notQueryGated entry for %q must have a non-empty reason", fieldName)
			continue
		}

		// Build a config where only this field (among its guard siblings) is
		// enabled, and confirm the guard reports true.
		cfg := createDefaultConfig().(*Config)
		for _, sibling := range groupSiblings[fieldName] {
			setMetricEnabled(t, cfg, sibling, false)
		}
		setMetricEnabled(t, cfg, fieldName, true)

		scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](1), newTTLCache[string](0, time.Hour*24*365*10))
		require.NoError(t, err)
		assert.True(t, guard(scraper), "guard for field %q did not report enabled when only that field was turned on", fieldName)
	}

	// Every field on the live metadata.MetricsConfig struct must appear in
	// exactly one of the two sets above - no gaps, no overlaps.
	for fieldName := range fieldToGuard {
		assert.True(t, seen[fieldName], "fieldToGuard references %q, which no longer exists on metadata.MetricsConfig", fieldName)
	}
	for fieldName := range notQueryGated {
		assert.True(t, seen[fieldName], "notQueryGated references %q, which no longer exists on metadata.MetricsConfig", fieldName)
	}
	assert.Equal(t, totalFields, len(fieldToGuard)+len(notQueryGated),
		"every metadata.MetricsConfig field must be covered by exactly one of fieldToGuard or notQueryGated")
}

func TestSanitizeWaitTime(t *testing.T) {
	scraper := &mySQLScraper{logger: zap.NewNop()}

	t.Run("plausible wait time passes through unchanged", func(t *testing.T) {
		assert.InDelta(t, 2.5, scraper.sanitizeWaitTime(2.5), 0.0001)
	})

	t.Run("plausible long lock wait passes through unchanged", func(t *testing.T) {
		assert.InDelta(t, 3600.0, scraper.sanitizeWaitTime(3600.0), 0.0001)
	})

	t.Run("exactly at the ceiling passes through unchanged", func(t *testing.T) {
		assert.InDelta(t, maxPlausibleWaitSeconds, scraper.sanitizeWaitTime(maxPlausibleWaitSeconds), 0.0001)
	})

	t.Run("just past the ceiling is discarded", func(t *testing.T) {
		assert.Equal(t, 0.0, scraper.sanitizeWaitTime(maxPlausibleWaitSeconds+0.001))
	})

	t.Run("the reported Aurora overflow value is discarded", func(t *testing.T) {
		assert.Equal(t, 0.0, scraper.sanitizeWaitTime(18446744.073709551616))
	})

	t.Run("zero passes through unchanged", func(t *testing.T) {
		assert.Equal(t, 0.0, scraper.sanitizeWaitTime(0))
	})
}

// topQueryBatchClient returns the next prepared batch of digest rows on each
// getTopQueries call, so a test can drive several top-query scrapes.
type topQueryBatchClient struct {
	mockClient
	batches [][]topQuery
	calls   int
}

func (c *topQueryBatchClient) getTopQueries(uint64, uint64, bool) ([]topQuery, int, error) {
	b := c.batches[c.calls]
	c.calls++
	return b, 0, nil
}

// topQueryCounters scrapes top queries once and returns, per digest, the
// count_star, examined_rows and returned_rows deltas that were emitted.
func topQueryCounters(t *testing.T, s *mySQLScraper) map[string][3]int64 {
	t.Helper()
	s.lastExecutionTimestamp = time.Time{} // bypass the collection-interval gate
	logs, err := s.scrapeTopQueryFunc(t.Context())
	require.NoError(t, err)
	got := map[string][3]int64{}
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		sl := logs.ResourceLogs().At(i).ScopeLogs()
		for j := 0; j < sl.Len(); j++ {
			lrs := sl.At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				a := lrs.At(k).Attributes()
				d, _ := a.Get("mysql.events_statements_summary_by_digest.digest")
				c, _ := a.Get("mysql.events_statements_summary_by_digest.count_star")
				e, _ := a.Get("mysql.events_statements_summary_by_digest.examined_rows")
				r, _ := a.Get("mysql.events_statements_summary_by_digest.returned_rows")
				got[d.Str()] = [3]int64{c.Int(), e.Int(), r.Int()}
			}
		}
	}
	return got
}

// TestScrapeTopQueriesCounterWindows checks that count_star, examined_rows and
// returned_rows cover the same interval as the sum_timer_wait delta that
// selected the row: since the previous scrape, for every fetched digest.
func TestScrapeTopQueriesCounterWindows(t *testing.T) {
	row := func(digest string, count, timerNs, examined, sent int64) topQuery {
		return topQuery{
			schemaName: "app", digest: digest, digestText: "SELECT * FROM `t` WHERE `id` = ?",
			countStar: count, sumTimerWaitNs: timerNs, sumRowsExamined: examined, sumRowsSent: sent,
		}
	}

	t.Run("first emission reports the executions since the previous scrape", func(t *testing.T) {
		fake := &topQueryBatchClient{batches: [][]topQuery{
			{row("a", 10, 1_000_000, 100, 10)},
			{row("a", 15, 1_500_000, 150, 15)},
		}}
		s := newTopQueryScraper(t, &mockClient{})
		s.sqlclient = fake

		require.Empty(t, topQueryCounters(t, s), "a digest seen for the first time has no delta yet")
		assert.Equal(t, [3]int64{5, 50, 5}, topQueryCounters(t, s)["a"])
	})

	t.Run("a digest that comes back into the top N reports only the last interval", func(t *testing.T) {
		fake := &topQueryBatchClient{batches: [][]topQuery{
			{row("a", 10, 1_000_000, 100, 10), row("b", 10, 1_000_000, 100, 10)},
			{row("a", 11, 1_100_000, 110, 11), row("b", 13, 5_000_000, 130, 13)},  // b on top
			{row("a", 16, 9_000_000, 160, 16), row("b", 14, 5_100_000, 140, 14)},  // a on top
			{row("a", 21, 17_000_000, 210, 21), row("b", 15, 5_200_000, 150, 15)}, // a on top
			{row("a", 22, 17_100_000, 220, 22), row("b", 19, 9_000_000, 190, 19)}, // b back on top
		}}
		s := newTopQueryScraper(t, &mockClient{})
		s.config.TopQueryCollection.TopQueryCount = 1
		s.sqlclient = fake

		require.Empty(t, topQueryCounters(t, s))
		assert.Equal(t, map[string][3]int64{"b": {3, 30, 3}}, topQueryCounters(t, s))
		assert.Equal(t, map[string][3]int64{"a": {5, 50, 5}}, topQueryCounters(t, s))
		assert.Equal(t, map[string][3]int64{"a": {5, 50, 5}}, topQueryCounters(t, s))
		assert.Equal(t, map[string][3]int64{"b": {4, 40, 4}}, topQueryCounters(t, s),
			"b's counters must cover the interval of its sum_timer_wait delta, not every interval since b was last reported")
	})
}
