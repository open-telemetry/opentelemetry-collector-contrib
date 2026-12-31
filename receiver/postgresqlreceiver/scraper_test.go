// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

func TestUnsuccessfulScrape(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "fake:11111"

	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	actualMetrics, err := scraper.scrape(t.Context())
	require.Error(t, err)

	require.NoError(t, pmetrictest.CompareMetrics(pmetric.NewMetrics(), actualMetrics))
}

func TestMetricsBuilderConfigForFeatureGate(t *testing.T) {
	cfg := metadata.NewDefaultMetricsBuilderConfig()

	semconvConfig := metricsBuilderConfigForFeatureGate(cfg, true)
	assert.Equal(t, cfg, semconvConfig)

	legacyConfig := metricsBuilderConfigForFeatureGate(cfg, false)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlBlksHit.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlBlksRead.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlCommits.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlDbSize.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlDeadlocks.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlIndexScans.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlIndexSize.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlRollbacks.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlSequentialScans.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTableCount.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTableSize.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTableVacuumCount.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTempIo.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTempFiles.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTupDeleted.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTupFetched.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTupInserted.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTupReturned.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlTupUpdated.EnabledAttributes)
	assert.Empty(t, legacyConfig.Metrics.PostgresqlBackends.EnabledAttributes)
	assert.Equal(t, []metadata.PostgresqlBlocksReadMetricAttributeKey{metadata.PostgresqlBlocksReadMetricAttributeKeySource}, legacyConfig.Metrics.PostgresqlBlocksRead.EnabledAttributes)
	assert.Equal(t, []metadata.PostgresqlDatabaseLocksMetricAttributeKey{metadata.PostgresqlDatabaseLocksMetricAttributeKeyRelation, metadata.PostgresqlDatabaseLocksMetricAttributeKeyMode, metadata.PostgresqlDatabaseLocksMetricAttributeKeyLockType}, legacyConfig.Metrics.PostgresqlDatabaseLocks.EnabledAttributes)
	assert.Equal(t, []metadata.PostgresqlFunctionCallsMetricAttributeKey{metadata.PostgresqlFunctionCallsMetricAttributeKeyFunction}, legacyConfig.Metrics.PostgresqlFunctionCalls.EnabledAttributes)
	assert.Equal(t, []metadata.PostgresqlOperationsMetricAttributeKey{metadata.PostgresqlOperationsMetricAttributeKeyOperation}, legacyConfig.Metrics.PostgresqlOperations.EnabledAttributes)
	assert.Equal(t, []metadata.PostgresqlQueryConflictsMetricAttributeKey{metadata.PostgresqlQueryConflictsMetricAttributeKeyPostgresqlConflictType}, legacyConfig.Metrics.PostgresqlQueryConflicts.EnabledAttributes)
	assert.Equal(t, []metadata.PostgresqlRowsMetricAttributeKey{metadata.PostgresqlRowsMetricAttributeKeyState}, legacyConfig.Metrics.PostgresqlRows.EnabledAttributes)
	assert.Equal(t, cfg.Metrics.PostgresqlReplicationDataDelay.EnabledAttributes, legacyConfig.Metrics.PostgresqlReplicationDataDelay.EnabledAttributes)
	assert.Equal(t, cfg.Metrics.PostgresqlWalDelay.EnabledAttributes, legacyConfig.Metrics.PostgresqlWalDelay.EnabledAttributes)
	assert.Equal(t, cfg.Metrics.PostgresqlWalLag.EnabledAttributes, legacyConfig.Metrics.PostgresqlWalLag.EnabledAttributes)
	assert.Equal(t, []metadata.PostgresqlBackendsMetricAttributeKey{metadata.PostgresqlBackendsMetricAttributeKeyDbNamespace}, cfg.Metrics.PostgresqlBackends.EnabledAttributes)
	assert.Contains(t, cfg.Metrics.PostgresqlQueryConflicts.EnabledAttributes, metadata.PostgresqlQueryConflictsMetricAttributeKeyDbNamespace)
	assert.Equal(t, metadata.NewDefaultMetricsBuilderConfig(), cfg)

	customConfig := cfg
	customConfig.Metrics.PostgresqlBlocksRead.EnabledAttributes = []metadata.PostgresqlBlocksReadMetricAttributeKey{metadata.PostgresqlBlocksReadMetricAttributeKeyDbNamespace}
	customLegacyConfig := metricsBuilderConfigForFeatureGate(customConfig, false)
	assert.Empty(t, customLegacyConfig.Metrics.PostgresqlBlocksRead.EnabledAttributes)
	assert.Equal(t, []metadata.PostgresqlBlocksReadMetricAttributeKey{metadata.PostgresqlBlocksReadMetricAttributeKeyDbNamespace}, customConfig.Metrics.PostgresqlBlocksRead.EnabledAttributes)
}

// findMetric returns the metric with the given name, failing the test if it is not present.
func findMetric(t *testing.T, metrics pmetric.Metrics, name string) pmetric.Metric {
	t.Helper()
	resourceMetrics := metrics.ResourceMetrics()
	for i := 0; i < resourceMetrics.Len(); i++ {
		scopeMetrics := resourceMetrics.At(i).ScopeMetrics()
		for j := 0; j < scopeMetrics.Len(); j++ {
			metricSlice := scopeMetrics.At(j).Metrics()
			for k := 0; k < metricSlice.Len(); k++ {
				if metricSlice.At(k).Name() == name {
					return metricSlice.At(k)
				}
			}
		}
	}
	require.FailNowf(t, "metric not found", "%s", name)
	return pmetric.NewMetric()
}

func TestRecordDatabaseBackendsPerBackendTypeStateAndWaitEventType(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlBackends.EnabledAttributes = []metadata.PostgresqlBackendsMetricAttributeKey{
		metadata.PostgresqlBackendsMetricAttributeKeyDbNamespace,
		metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendType,
		metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendState,
		metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendWaitEventType,
	}
	scraper := &postgreSQLScraper{
		config:            cfg,
		mb:                metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
		serviceInstanceID: "example.com:5432",
		useOTelSemconv:    true,
	}
	retrieval := &dbRetrieval{
		backendStateMap: map[databaseName][]backendStateCount{
			"orders": {
				{backendType: "client backend", state: "active", waitEventType: "none", count: 3},
				{backendType: "client backend", state: "idle", waitEventType: "Client", count: 7},
				{backendType: "autovacuum worker", state: "active", waitEventType: "none", count: 1},
				{backendType: "logical replication worker", state: "idle", waitEventType: "Activity", count: 1},
				// Hidden backends (no pg_monitor) report "unknown" for all three columns.
				{backendType: "unknown", state: "unknown", waitEventType: "unknown", count: 4},
			},
		},
	}

	now := pcommon.NewTimestampFromTime(time.Unix(0, 1))
	scraper.recordDatabase(now, "orders", retrieval, 0)
	rb := scraper.setupSemconvResourceBuilder(scraper.mb.NewResourceBuilder())
	metrics := scraper.mb.Emit(metadata.WithResource(rb.Emit()))

	backends := findMetric(t, metrics, "postgresql.backends")

	type backendKey struct {
		namespace     string
		backendType   string
		state         string
		waitEventType string
	}
	actual := map[backendKey]int64{}
	dataPoints := backends.Sum().DataPoints()
	require.Equal(t, 5, dataPoints.Len())
	for i := 0; i < dataPoints.Len(); i++ {
		dp := dataPoints.At(i)
		namespace, ok := dp.Attributes().Get("db.namespace")
		require.True(t, ok)
		backendType, ok := dp.Attributes().Get("postgresql.backend.type")
		require.True(t, ok)
		state, ok := dp.Attributes().Get("postgresql.backend.state")
		require.True(t, ok)
		waitEventType, ok := dp.Attributes().Get("postgresql.backend.wait_event.type")
		require.True(t, ok)
		actual[backendKey{namespace.Str(), backendType.Str(), state.Str(), waitEventType.Str()}] = dp.IntValue()
	}

	assert.Equal(t, map[backendKey]int64{
		{namespace: "orders", backendType: "client backend", state: "active", waitEventType: "none"}:               3,
		{namespace: "orders", backendType: "client backend", state: "idle", waitEventType: "Client"}:               7,
		{namespace: "orders", backendType: "autovacuum worker", state: "active", waitEventType: "none"}:            1,
		{namespace: "orders", backendType: "logical replication worker", state: "idle", waitEventType: "Activity"}: 1,
		{namespace: "orders", backendType: "unknown", state: "unknown", waitEventType: "unknown"}:                  4,
	}, actual)
}

func TestBackendGroupingFor(t *testing.T) {
	tests := []struct {
		name       string
		attributes []metadata.PostgresqlBackendsMetricAttributeKey
		expected   backendGrouping
	}{
		{
			name:     "no attributes",
			expected: backendGrouping{},
		},
		{
			name:       "db.namespace alone needs no extra column",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{metadata.PostgresqlBackendsMetricAttributeKeyDbNamespace},
			expected:   backendGrouping{},
		},
		{
			name:       "backend type",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendType},
			expected:   backendGrouping{backendType: true},
		},
		{
			name:       "state",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendState},
			expected:   backendGrouping{state: true},
		},
		{
			name:       "wait event type",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendWaitEventType},
			expected:   backendGrouping{waitEventType: true},
		},
		{
			name: "all attributes",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{
				metadata.PostgresqlBackendsMetricAttributeKeyDbNamespace,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendType,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendState,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendWaitEventType,
			},
			expected: backendGrouping{backendType: true, state: true, waitEventType: true},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, backendGroupingFor(tc.attributes))
		})
	}
}

func TestScraperRequestsBackendGroupingForEnabledAttributes(t *testing.T) {
	tests := []struct {
		name           string
		useOTelSemconv bool
		attributes     []metadata.PostgresqlBackendsMetricAttributeKey
		expected       backendGrouping
	}{
		{
			name:     "default attributes, legacy mode",
			expected: backendGrouping{},
		},
		{
			name:           "default attributes, semconv mode",
			useOTelSemconv: true,
			expected:       backendGrouping{},
		},
		{
			name: "state and wait event type, legacy mode",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendState,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendWaitEventType,
			},
			expected: backendGrouping{state: true, waitEventType: true},
		},
		{
			name:           "all attributes, semconv mode",
			useOTelSemconv: true,
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{
				metadata.PostgresqlBackendsMetricAttributeKeyDbNamespace,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendType,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendState,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendWaitEventType,
			},
			expected: backendGrouping{backendType: true, state: true, waitEventType: true},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate, tc.useOTelSemconv)()

			factory := new(mockClientFactory)
			factory.initMocks([]string{"otel"})

			cfg := createDefaultConfig().(*Config)
			cfg.Databases = []string{"otel"}
			if tc.attributes != nil {
				cfg.MetricsBuilderConfig.Metrics.PostgresqlBackends.EnabledAttributes = tc.attributes
			}

			scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
			require.NoError(t, err)
			_, err = scraper.scrape(t.Context())
			require.NoError(t, err)

			listClientAny, clientErr := factory.getClient(t.Context(), defaultPostgreSQLDatabase)
			require.NoError(t, clientErr)
			listClient := listClientAny.(*mockClient)
			listClient.AssertCalled(t, "getBackends", []string{"otel"}, tc.expected)
		})
	}
}

// groupBackendsLikePostgres fakes the server side of getBackends: it sums rows on the grouped columns.
func groupBackendsLikePostgres(backends []backendStateCount, grouping backendGrouping) []backendStateCount {
	var grouped []backendStateCount
	index := map[backendStateCount]int{}
	for _, b := range backends {
		var key backendStateCount
		if grouping.backendType {
			key.backendType = b.backendType
		}
		if grouping.state {
			key.state = b.state
		}
		if grouping.waitEventType {
			key.waitEventType = b.waitEventType
		}
		if i, ok := index[key]; ok {
			grouped[i].count += b.count
			continue
		}
		index[key] = len(grouped)
		row := key
		row.count = b.count
		grouped = append(grouped, row)
	}
	return grouped
}

// TestRecordDatabaseBackendsIndependentOfAggregationStrategy checks that every aggregation_strategy
// reports exact counts, because the query returns one row per data point.
func TestRecordDatabaseBackendsIndependentOfAggregationStrategy(t *testing.T) {
	type backendKey struct {
		backendType   string
		state         string
		waitEventType string
	}
	// One database's backends, counted per combination of all three columns.
	backends := []backendStateCount{
		{backendType: "client backend", state: "active", waitEventType: "none", count: 3},
		{backendType: "client backend", state: "active", waitEventType: "Lock", count: 2},
		{backendType: "client backend", state: "idle", waitEventType: "Client", count: 7},
		{backendType: "autovacuum worker", state: "active", waitEventType: "none", count: 1},
		{backendType: "unknown", state: "unknown", waitEventType: "none", count: 4},
	}

	attributeSets := []struct {
		name       string
		attributes []metadata.PostgresqlBackendsMetricAttributeKey
		expected   map[backendKey]int64
	}{
		{
			name:       "default attributes report the total",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{metadata.PostgresqlBackendsMetricAttributeKeyDbNamespace},
			expected:   map[backendKey]int64{{}: 17},
		},
		{
			name: "state only",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{
				metadata.PostgresqlBackendsMetricAttributeKeyDbNamespace,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendState,
			},
			expected: map[backendKey]int64{
				{state: "active"}:  6,
				{state: "idle"}:    7,
				{state: "unknown"}: 4,
			},
		},
		{
			name: "backend type and wait event type",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendType,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendWaitEventType,
			},
			expected: map[backendKey]int64{
				{backendType: "client backend", waitEventType: "none"}:    3,
				{backendType: "client backend", waitEventType: "Lock"}:    2,
				{backendType: "client backend", waitEventType: "Client"}:  7,
				{backendType: "autovacuum worker", waitEventType: "none"}: 1,
				{backendType: "unknown", waitEventType: "none"}:           4,
			},
		},
		{
			name: "all attributes",
			attributes: []metadata.PostgresqlBackendsMetricAttributeKey{
				metadata.PostgresqlBackendsMetricAttributeKeyDbNamespace,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendType,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendState,
				metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendWaitEventType,
			},
			expected: map[backendKey]int64{
				{backendType: "client backend", state: "active", waitEventType: "none"}:    3,
				{backendType: "client backend", state: "active", waitEventType: "Lock"}:    2,
				{backendType: "client backend", state: "idle", waitEventType: "Client"}:    7,
				{backendType: "autovacuum worker", state: "active", waitEventType: "none"}: 1,
				{backendType: "unknown", state: "unknown", waitEventType: "none"}:          4,
			},
		},
	}
	strategies := []string{
		metadata.AggregationStrategySum,
		metadata.AggregationStrategyAvg,
		metadata.AggregationStrategyMin,
		metadata.AggregationStrategyMax,
	}

	for _, attributeSet := range attributeSets {
		for _, strategy := range strategies {
			t.Run(attributeSet.name+"/"+strategy, func(t *testing.T) {
				cfg := createDefaultConfig().(*Config)
				backendsCfg := &cfg.MetricsBuilderConfig.Metrics.PostgresqlBackends
				backendsCfg.EnabledAttributes = attributeSet.attributes
				backendsCfg.AggregationStrategy = strategy
				grouping := backendGroupingFor(attributeSet.attributes)
				scraper := &postgreSQLScraper{
					config:            cfg,
					mb:                metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
					serviceInstanceID: "example.com:5432",
					useOTelSemconv:    true,
					backendGrouping:   grouping,
				}
				retrieval := &dbRetrieval{
					backendStateMap: map[databaseName][]backendStateCount{
						"orders": groupBackendsLikePostgres(backends, grouping),
					},
				}

				scraper.recordDatabase(pcommon.NewTimestampFromTime(time.Unix(0, 1)), "orders", retrieval, 0)
				rb := scraper.setupSemconvResourceBuilder(scraper.mb.NewResourceBuilder())
				metric := findMetric(t, scraper.mb.Emit(metadata.WithResource(rb.Emit())), "postgresql.backends")

				attributeValue := func(dp pmetric.NumberDataPoint, name string) string {
					v, ok := dp.Attributes().Get(name)
					if !ok {
						return ""
					}
					return v.Str()
				}
				actual := map[backendKey]int64{}
				dataPoints := metric.Sum().DataPoints()
				for i := 0; i < dataPoints.Len(); i++ {
					dp := dataPoints.At(i)
					key := backendKey{
						backendType:   attributeValue(dp, "postgresql.backend.type"),
						state:         attributeValue(dp, "postgresql.backend.state"),
						waitEventType: attributeValue(dp, "postgresql.backend.wait_event.type"),
					}
					_, seen := actual[key]
					require.False(t, seen, "duplicate data point for %+v", key)
					actual[key] = dp.IntValue()
				}
				assert.Equal(t, attributeSet.expected, actual)
			})
		}
	}
}

func TestSemconvQueryConflictsPreserveDatabaseNamespace(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlQueryConflicts.Enabled = true
	scraper := &postgreSQLScraper{
		config:            cfg,
		mb:                metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
		serviceInstanceID: "example.com:5432",
		serverEndpoint:    newServerEndpoint(cfg, zap.NewNop()),
		useOTelSemconv:    true,
	}
	retrieval := &dbRetrieval{
		dbConflictStats: map[databaseName]databaseConflictStats{
			"orders": {
				conflTablespace: 1,
				conflLock:       2,
				conflSnapshot:   3,
				conflBufferpin:  4,
				conflDeadlock:   5,
			},
			"users": {
				conflTablespace: 6,
				conflLock:       7,
				conflSnapshot:   8,
				conflBufferpin:  9,
				conflDeadlock:   10,
			},
		},
	}

	now := pcommon.NewTimestampFromTime(time.Unix(0, 1))
	scraper.recordDatabase(now, "orders", retrieval, 0)
	scraper.recordDatabase(now, "users", retrieval, 0)
	rb := scraper.setupSemconvResourceBuilder(scraper.mb.NewResourceBuilder())
	metrics := scraper.mb.Emit(metadata.WithResource(rb.Emit()))

	queryConflicts := findMetric(t, metrics, "postgresql.query.conflicts")

	actual := map[string]int64{}
	dataPoints := queryConflicts.Sum().DataPoints()
	require.Equal(t, 10, dataPoints.Len())
	for i := 0; i < dataPoints.Len(); i++ {
		dp := dataPoints.At(i)
		namespace, ok := dp.Attributes().Get("db.namespace")
		require.True(t, ok)
		conflictType, ok := dp.Attributes().Get("postgresql.conflict.type")
		require.True(t, ok)
		actual[namespace.Str()+"/"+conflictType.Str()] = dp.IntValue()
	}
	require.Equal(t, map[string]int64{
		"orders/tablespace": 1,
		"orders/lock":       2,
		"orders/snapshot":   3,
		"orders/bufferpin":  4,
		"orders/deadlock":   5,
		"users/tablespace":  6,
		"users/lock":        7,
		"users/snapshot":    8,
		"users/bufferpin":   9,
		"users/deadlock":    10,
	}, actual)
}

func TestScraper(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocks([]string{"otel"})

	runTest := func(separateSchemaAttr bool, file string) {
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, separateSchemaAttr)()

		cfg := createDefaultConfig().(*Config)
		cfg.Databases = []string{"otel"}
		cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.PostgresqlQueryConflicts.Enabled = true

		scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)

		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "otel", file)
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
	}

	runTest(true, "expected_schemaattr.yaml")
	runTest(false, "expected.yaml")
}

func TestScraperWithExecutionTime(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocks([]string{"otel"})

	runTest := func(separateSchemaAttr bool, file string) {
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, separateSchemaAttr)()

		cfg := createDefaultConfig().(*Config)
		cfg.Databases = []string{"otel"}
		cfg.MetricsBuilderConfig.Metrics.PostgresqlQueryExecutionTime.Enabled = true

		scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)

		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "otel", file)
		// golden.WriteMetrics(t, expectedFile, actualMetrics)
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
	}

	runTest(true, "expected_execution_time_schemaattr.yaml")
	runTest(false, "expected_execution_time.yaml")
}

func TestScraperVectorMetrics(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocks([]string{"otel"})

	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, false)()

	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"otel"}
	// Opt in to all pgvector metrics; everything else stays at defaults.
	require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorSearchCalls.Enabled)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorSearchCalls.Enabled = true
	require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorSearchDuration.Enabled)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorSearchDuration.Enabled = true
	require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorSearchRowsReturned.Enabled)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorSearchRowsReturned.Enabled = true
	require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorInsertRows.Enabled)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorInsertRows.Enabled = true
	require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorInsertDuration.Enabled)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlVectorInsertDuration.Enabled = true

	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	actualMetrics, err := scraper.scrape(t.Context())
	require.NoError(t, err)

	expectedFile := filepath.Join("testdata", "scraper", "otel", "expected_vector.yaml")
	// Uncomment line below to re-generate expected metrics.
	// golden.WriteMetrics(t, expectedFile, actualMetrics)
	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)

	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
}

func TestGetVectorSearchStats(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()

	c := &postgreSQLClient{client: db}

	rows := sqlmock.NewRows([]string{"distance_function", "calls", "total_exec_time", "rows_returned"}).
		AddRow("cosine", int64(50), 8.429, int64(500)).
		AddRow("l2", int64(50), 10.408, int64(510))
	mock.ExpectQuery(vectorSearchStatsQuery).WillReturnRows(rows)

	stats, err := c.getVectorSearchStats(t.Context())
	require.NoError(t, err)
	require.Len(t, stats, 2)

	assert.Equal(t, "cosine", stats[0].distanceFunction)
	assert.Equal(t, int64(50), stats[0].calls)
	// total_exec_time is reported in milliseconds by pg_stat_statements and converted to seconds.
	assert.InDelta(t, 0.008429, stats[0].totalExecTime, 1e-9)
	assert.Equal(t, int64(500), stats[0].rowsReturned)

	assert.Equal(t, "l2", stats[1].distanceFunction)
	assert.Equal(t, int64(50), stats[1].calls)
	assert.InDelta(t, 0.010408, stats[1].totalExecTime, 1e-9)
	assert.Equal(t, int64(510), stats[1].rowsReturned)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetVectorInsertStats(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()

	c := &postgreSQLClient{client: db}

	rows := sqlmock.NewRows([]string{"rows", "total_exec_time"}).
		AddRow(int64(1234), 56.789)
	mock.ExpectQuery(vectorInsertStatsQuery).WillReturnRows(rows)

	stats, err := c.getVectorInsertStats(t.Context())
	require.NoError(t, err)
	require.Len(t, stats, 1)

	assert.Equal(t, int64(1234), stats[0].rows)
	// total_exec_time is reported in milliseconds by pg_stat_statements and converted to seconds.
	assert.InDelta(t, 0.056789, stats[0].totalExecTime, 1e-9)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestScraperNoDatabaseSingle(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocks([]string{"otel"})

	runTest := func(separateSchemaAttr bool, file, fileDefault string) {
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, separateSchemaAttr)()

		cfg := createDefaultConfig().(*Config)

		// Validate expected default config values and then enable all metrics
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlQueryConflicts.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlQueryConflicts.Enabled = true

		scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)
		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "otel", file)
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))

		cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = false
		cfg.MetricsBuilderConfig.Metrics.PostgresqlQueryConflicts.Enabled = false

		scraper, err = newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)
		actualMetrics, err = scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile = filepath.Join("testdata", "scraper", "otel", fileDefault)
		expectedMetrics, err = golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
	}

	runTest(true, "expected_schemaattr.yaml", "expected_default_metrics_schemaattr.yaml")
	runTest(false, "expected.yaml", "expected_default_metrics.yaml")
}

func TestScraperNoDatabaseMultipleWithoutPreciseLag(t *testing.T) {
	factory := mockClientFactory{}
	factory.initMocks([]string{"otel", "open", "telemetry"})

	runTest := func(separateSchemaAttr bool, file string) {
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, separateSchemaAttr)()
		defer testutil.SetFeatureGateForTest(t, metadata.PostgresqlreceiverPreciselagmetricsFeatureGate, false)()

		cfg := createDefaultConfig().(*Config)

		// Validate expected default config values and then enable all metrics except wal delay
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled)
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true
		scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, &factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)

		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "multiple", file)
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
	}

	runTest(true, "expected_imprecise_lag_schemaattr.yaml")
	runTest(false, "expected_imprecise_lag.yaml")
}

func TestScraperNoDatabaseMultiple(t *testing.T) {
	factory := mockClientFactory{}
	factory.initMocks([]string{"otel", "open", "telemetry"})

	runTest := func(separateSchemaAttr, useOTelSemconv bool, file string) {
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, separateSchemaAttr)()
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate, useOTelSemconv)()

		cfg := createDefaultConfig().(*Config)

		// Validate expected default config values and then enable all metrics
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true
		scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, &factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)

		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "multiple", file)
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)
		compareOpts := []pmetrictest.CompareMetricsOption{
			pmetrictest.IgnoreResourceAttributeValue("service.instance.id"),
			pmetrictest.IgnoreResourceAttributeValue("server.address"),
			pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(),
			pmetrictest.IgnoreStartTimestamp(),
			pmetrictest.IgnoreTimestamp(),
		}
		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, compareOpts...))
	}

	runTest(true, false, "expected_schemaattr.yaml")
	runTest(false, false, "expected.yaml")
	runTest(false, true, "expected_semconv.yaml")
}

func TestScraperWithResourceAttributeFeatureGate(t *testing.T) {
	factory := mockClientFactory{}
	factory.initMocks([]string{"otel", "open", "telemetry"})

	runTest := func(separateSchemaAttr bool, file string) {
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, separateSchemaAttr)()

		cfg := createDefaultConfig().(*Config)

		// Validate expected default config values and then enable all metrics
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true

		scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, &factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)

		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "multiple", file)
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
	}

	runTest(true, "expected_schemaattr.yaml")
	runTest(false, "expected.yaml")
}

func TestScraperWithResourceAttributeFeatureGateSingle(t *testing.T) {
	factory := mockClientFactory{}
	factory.initMocks([]string{"otel"})

	runTest := func(separateSchemaAttr bool, file string) {
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, separateSchemaAttr)()

		cfg := createDefaultConfig().(*Config)

		// Validate expected default config values and then enable all metrics
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true
		require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlQueryConflicts.Enabled)
		cfg.MetricsBuilderConfig.Metrics.PostgresqlQueryConflicts.Enabled = true
		scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, &factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)

		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "otel", file)
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
	}

	runTest(true, "expected_schemaattr.yaml")
	runTest(false, "expected.yaml")
}

func TestScraperExcludeDatabase(t *testing.T) {
	factory := mockClientFactory{}
	factory.initMocks([]string{"otel", "telemetry"})

	runTest := func(separateSchemaAttr bool, file string) {
		defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, separateSchemaAttr)()

		cfg := createDefaultConfig().(*Config)
		cfg.ExcludeDatabases = []string{"open"}

		scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, &factory, newCache(1), newTTLCache[string](1, time.Second))
		require.NoError(t, err)

		actualMetrics, err := scraper.scrape(t.Context())
		require.NoError(t, err)

		expectedFile := filepath.Join("testdata", "scraper", "multiple", file)

		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)

		require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreResourceAttributeValue("service.instance.id"), pmetrictest.IgnoreResourceAttributeValue("server.address"), pmetrictest.IgnoreResourceMetricsOrder(),
			pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
	}

	runTest(true, "exclude_schemaattr.yaml")
	runTest(false, "exclude.yaml")
}

func TestMetricDatabases(t *testing.T) {
	listed := []string{"postgres", "otel", "otel2", "sales_eu", "sales_us", "Sales_apac", "presales"}
	tests := []struct {
		name     string
		include  []string
		exclude  []string
		expected []string
		listed   bool
	}{
		{
			name:     "empty databases lists all",
			expected: listed,
			listed:   true,
		},
		{
			name:     "exact names are used as given without listing",
			include:  []string{"otel", "missing"},
			expected: []string{"otel", "missing"},
		},
		{
			name:     "exact exclude",
			exclude:  []string{"otel", "postgres"},
			expected: []string{"otel2", "sales_eu", "sales_us", "Sales_apac", "presales"},
			listed:   true,
		},
		{
			name:     "prefix pattern",
			include:  []string{"sales*"},
			expected: []string{"sales_eu", "sales_us"},
			listed:   true,
		},
		{
			name:     "suffix and contains patterns",
			include:  []string{"*_us", "*esal*"},
			expected: []string{"sales_us", "presales"},
			listed:   true,
		},
		{
			name:     "single character pattern",
			include:  []string{"sales_??"},
			expected: []string{"sales_eu", "sales_us"},
			listed:   true,
		},
		{
			name:     "literal names are kept alongside patterns",
			include:  []string{"missing", "otel", "otel*"},
			expected: []string{"missing", "otel", "otel2"},
			listed:   true,
		},
		{
			name:     "exclude pattern",
			exclude:  []string{"sales*", "otel?"},
			expected: []string{"postgres", "otel", "Sales_apac", "presales"},
			listed:   true,
		},
		{
			name:     "exclude wins over include",
			include:  []string{"sales*", "otel"},
			exclude:  []string{"*_us", "otel"},
			expected: []string{"sales_eu"},
			listed:   true,
		},
		{
			name:    "pattern matching nothing",
			include: []string{"nomatch*"},
			listed:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Databases = tc.include
			cfg.ExcludeDatabases = tc.exclude
			scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, &mockClientFactory{}, newCache(1), newTTLCache[string](1, time.Second))
			require.NoError(t, err)

			listClient := new(mockClient)
			listClient.On("listDatabases").Return(listed, nil)

			databases, err := scraper.metricDatabases(t.Context(), listClient)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, databases)
			if tc.listed {
				listClient.AssertCalled(t, "listDatabases")
			} else {
				listClient.AssertNotCalled(t, "listDatabases")
			}
		})
	}
}

func TestMetricDatabasesListError(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"otel*"}
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, &mockClientFactory{}, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	listClient := new(mockClient)
	listClient.On("listDatabases").Return([]string(nil), errors.New("boom"))

	_, err = scraper.metricDatabases(t.Context(), listClient)
	require.EqualError(t, err, "boom")
}

// TestScraperDatabasePatterns checks that wildcard databases and
// exclude_databases entries decide which databases get metrics and connections.
func TestScraperDatabasePatterns(t *testing.T) {
	tests := []struct {
		name    string
		include []string
		exclude []string
	}{
		{name: "include pattern", include: []string{"ot*"}},
		{name: "exclude pattern", exclude: []string{"tele*", "sales_??"}},
		{name: "exclude wins over include pattern", include: []string{"*e*"}, exclude: []string{"*y", "*_eu"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			factory := new(mockClientFactory)
			factory.initMocksWithListedDatabases([]string{"otel", "telemetry", "sales_eu"}, []string{"otel"})

			cfg := createDefaultConfig().(*Config)
			cfg.Databases = tc.include
			cfg.ExcludeDatabases = tc.exclude
			scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
			require.NoError(t, err)

			actualMetrics, err := scraper.scrape(t.Context())
			require.NoError(t, err)

			listClient, err := factory.getClient(t.Context(), defaultPostgreSQLDatabase)
			require.NoError(t, err)
			listClient.(*mockClient).AssertCalled(t, "getDatabaseSize", []string{"otel"})
			factory.AssertNotCalled(t, "getClient", mock.Anything, "telemetry")
			factory.AssertNotCalled(t, "getClient", mock.Anything, "sales_eu")

			var databaseCount int64 = -1
			rms := actualMetrics.ResourceMetrics()
			for i := 0; i < rms.Len(); i++ {
				sms := rms.At(i).ScopeMetrics()
				for j := 0; j < sms.Len(); j++ {
					ms := sms.At(j).Metrics()
					for k := 0; k < ms.Len(); k++ {
						if ms.At(k).Name() == "postgresql.database.count" {
							databaseCount = ms.At(k).Sum().DataPoints().At(0).IntValue()
						}
					}
				}
			}
			assert.Equal(t, int64(1), databaseCount)
		})
	}
}

// TestScraperDatabasePatternMatchingNothing checks that a databases pattern
// that matches no database runs no per-database query: without a database
// name the queries would read every database.
func TestScraperDatabasePatternMatchingNothing(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocksWithListedDatabases([]string{"otel", "telemetry"}, []string{"otel"})

	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"sales_*"}
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	_, err = scraper.scrape(t.Context())
	require.NoError(t, err)

	listClient, err := factory.getClient(t.Context(), defaultPostgreSQLDatabase)
	require.NoError(t, err)
	listClient.(*mockClient).AssertNotCalled(t, "getDatabaseSize", mock.Anything)
	listClient.(*mockClient).AssertNotCalled(t, "getDatabaseStats", mock.Anything)
	factory.AssertNotCalled(t, "getClient", mock.Anything, "otel")
}

func TestMutualExclusionOfFeatureGates(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, true)()
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate, true)()

	cfg := createDefaultConfig().(*Config)
	factory := new(mockClientFactory)
	factory.initMocks([]string{"otel"})

	_, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.Error(t, err)
	require.Contains(t, err.Error(), "mutually exclusive")
}

//go:embed testdata/scraper/query-sample/expectedSql.sql
var expectedScrapeSampleQuery string

var querySampleColumns = []string{
	querySampleColumnDatname,
	querySampleColumnUsename,
	querySampleColumnClientAddr,
	querySampleColumnClientHostname,
	querySampleColumnClientPort,
	querySampleColumnQueryStart,
	querySampleColumnBackendStart,
	querySampleColumnWaitEventType,
	querySampleColumnWaitEvent,
	querySampleColumnQueryID,
	querySampleColumnPID,
	querySampleColumnApplicationName,
	querySampleColumnBackendType,
	querySampleColumnQueryStartTimestamp,
	querySampleColumnState,
	querySampleColumnQuery,
	querySampleColumnDurationMilliseconds,
	querySampleColumnBlockingPIDs,
	querySampleColumnBlockingStartTime,
	querySampleColumnBlockingWaitDuration,
	querySampleColumnBlockingLockMode,
	querySampleColumnBlockingLockType,
	querySampleColumnBlockingLockRelation,
	querySampleColumnBlockingTxnStartTime,
}

// newSQLMockRows builds a one-row sqlmock result in the given column order,
// filling any column missing from values with an empty string.
func newSQLMockRows(columns []string, values map[string]any) *sqlmock.Rows {
	rowValues := make([]driver.Value, len(columns))
	for i, col := range columns {
		if v, ok := values[col]; ok {
			rowValues[i] = v
			continue
		}
		rowValues[i] = ""
	}

	return sqlmock.NewRows(columns).AddRow(rowValues...)
}

var topQueryColumns = []string{
	callsColumnName,
	"datname",
	sharedBlksDirtiedColumnName,
	sharedBlksHitColumnName,
	sharedBlksReadColumnName,
	sharedBlksWrittenColumnName,
	tempBlksReadColumnName,
	tempBlksWrittenColumnName,
	"query",
	queryidColumnName,
	"userid",
	"rolname",
	rowsColumnName,
	totalExecTimeColumnName,
	totalPlanTimeColumnName,
}

func TestScrapeQuerySample(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	assert.NoError(t, err)

	defer db.Close()

	factory := mockSimpleClientFactory{
		db: db,
	}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	assert.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{
		Logger: logger,
	}
	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)
	scraper.newestQueryTimestamp = 123440.111
	mock.ExpectQuery(expectedScrapeSampleQuery).WillReturnRows(newSQLMockRows(querySampleColumns, map[string]any{
		querySampleColumnDatname:              "postgres",
		querySampleColumnUsename:              "otelu",
		querySampleColumnClientAddr:           "11.4.5.14",
		querySampleColumnClientHostname:       "otel",
		querySampleColumnClientPort:           "114514",
		querySampleColumnQueryStart:           "2025-02-12T16:37:54.843+08:00",
		querySampleColumnBackendStart:         "2025-02-10T09:15:00Z",
		querySampleColumnQueryID:              "123131231231",
		querySampleColumnPID:                  "1450",
		querySampleColumnApplicationName:      "receiver",
		querySampleColumnBackendType:          "client backend",
		querySampleColumnQueryStartTimestamp:  "123445.123",
		querySampleColumnState:                "idle",
		querySampleColumnQuery:                "select * from pg_stat_activity where id = 32",
		querySampleColumnDurationMilliseconds: "1.2",
		querySampleColumnBlockingPIDs:         "{}",
	}))
	actualLogs, err := scraper.scrapeQuerySamples(t.Context(), 30)
	assert.NoError(t, err)
	expectedFile := filepath.Join("testdata", "scraper", "query-sample", "expected.yaml")
	// Uncomment line below to re-generate expected logs.
	// golden.WriteLogs(t, expectedFile, actualLogs)
	expectedLogs, err := golden.ReadLogs(expectedFile)
	require.NoError(t, err)
	errs := plogtest.CompareLogs(expectedLogs, actualLogs, plogtest.IgnoreResourceAttributeValue("service.instance.id"), plogtest.IgnoreResourceAttributeValue("server.address"), plogtest.IgnoreTimestamp())
	assert.NoError(t, errs)
}

func TestScrapeQuerySampleSemconv(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate, true)()

	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()

	factory := mockSimpleClientFactory{db: db}
	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)
	scraper.newestQueryTimestamp = 123440.111
	mock.ExpectQuery(expectedScrapeSampleQuery).WillReturnRows(newSQLMockRows(querySampleColumns, map[string]any{
		querySampleColumnDatname:              "postgres",
		querySampleColumnUsename:              "otelu",
		querySampleColumnClientAddr:           "11.4.5.14",
		querySampleColumnClientHostname:       "otel",
		querySampleColumnClientPort:           "114514",
		querySampleColumnQueryStart:           "2025-02-12T16:37:54.843+08:00",
		querySampleColumnBackendStart:         "2025-02-10T09:15:00Z",
		querySampleColumnQueryID:              "123131231231",
		querySampleColumnPID:                  "1450",
		querySampleColumnApplicationName:      "receiver",
		querySampleColumnBackendType:          "client backend",
		querySampleColumnQueryStartTimestamp:  "123445.123",
		querySampleColumnState:                "idle",
		querySampleColumnQuery:                "select * from pg_stat_activity where id = 32",
		querySampleColumnDurationMilliseconds: "1.2",
		querySampleColumnBlockingPIDs:         "{}",
	}))

	actualLogs, err := scraper.scrapeQuerySamples(t.Context(), 30)
	require.NoError(t, err)
	expectedFile := filepath.Join("testdata", "scraper", "query-sample", "expected_semconv.yaml")
	expectedLogs, err := golden.ReadLogs(expectedFile)
	require.NoError(t, err)
	require.NoError(t, plogtest.CompareLogs(
		expectedLogs, actualLogs,
		plogtest.IgnoreResourceAttributeValue("service.instance.id"),
		plogtest.IgnoreResourceAttributeValue("server.address"),
		plogtest.IgnoreResourceAttributeValue("server.port"),
		plogtest.IgnoreTimestamp(),
	))
}

func TestScrapeQuerySampleWithTraceparent(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)

	defer db.Close()

	factory := mockSimpleClientFactory{
		db: db,
	}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{
		Logger: logger,
	}

	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)
	scraper.newestQueryTimestamp = 123440.111

	traceparent := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	mock.ExpectQuery(expectedScrapeSampleQuery).WillReturnRows(newSQLMockRows(querySampleColumns, map[string]any{
		querySampleColumnDatname:              "postgres",
		querySampleColumnUsename:              "otelu",
		querySampleColumnClientAddr:           "11.4.5.14",
		querySampleColumnClientHostname:       "otel",
		querySampleColumnClientPort:           "114514",
		querySampleColumnQueryStart:           "2025-02-12T16:37:54.843+08:00",
		querySampleColumnQueryID:              "123131231231",
		querySampleColumnPID:                  "1450",
		querySampleColumnApplicationName:      traceparent,
		querySampleColumnQueryStartTimestamp:  "123445.123",
		querySampleColumnState:                "idle",
		querySampleColumnQuery:                "select * from pg_stat_activity where id = 32",
		querySampleColumnDurationMilliseconds: "1.2",
		querySampleColumnBlockingPIDs:         "{}",
	}))
	actualLogs, err := scraper.scrapeQuerySamples(t.Context(), 30)
	require.NoError(t, err)

	require.Equal(t, 1, actualLogs.ResourceLogs().Len())
	rl := actualLogs.ResourceLogs().At(0)
	require.Equal(t, 1, rl.ScopeLogs().Len())
	sl := rl.ScopeLogs().At(0)
	require.Equal(t, 1, sl.LogRecords().Len())
	lr := sl.LogRecords().At(0)

	require.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", lr.TraceID().String())
	require.Equal(t, "00f067aa0ba902b7", lr.SpanID().String())

	applicationName, ok := lr.Attributes().Get("postgresql.application_name")
	require.True(t, ok)
	require.Equal(t, traceparent, applicationName.Str())
}

func TestQuerySampleTemplateRendering(t *testing.T) {
	tmpl := template.Must(template.New("querySample").Option("missingkey=error").Parse(querySampleTemplate))

	tests := []struct {
		name           string
		params         map[string]any
		expectedClause string
	}{
		{
			name: "renders with standard parameters",
			params: map[string]any{
				"limit":                    int64(50),
				"newestQueryTimestamp":     999999.555,
				"includedDatabases":        "",
				"includedDatabasePatterns": []string(nil),
				"excludedDatabases":        "",
				"excludedDatabasePatterns": []string(nil),
				"excludedUsers":            "",
			},
		},
		{
			name: "renders with zero timestamp",
			params: map[string]any{
				"limit":                    int64(10),
				"newestQueryTimestamp":     float64(0),
				"includedDatabases":        "",
				"includedDatabasePatterns": []string(nil),
				"excludedDatabases":        "",
				"excludedDatabasePatterns": []string(nil),
				"excludedUsers":            "",
			},
		},
		{
			name: "renders excluded databases filter",
			params: map[string]any{
				"limit":                    int64(10),
				"newestQueryTimestamp":     float64(0),
				"includedDatabases":        "",
				"includedDatabasePatterns": []string(nil),
				"excludedDatabases":        quoteDatabaseList([]string{"rdsadmin", "template0"}),
				"excludedDatabasePatterns": []string(nil),
				"excludedUsers":            "",
			},
			// COALESCE keeps NULL datname rows (background workers) that a bare NOT IN would drop.
			expectedClause: "AND COALESCE(sa.datname, '') NOT IN ('rdsadmin','template0')",
		},
		{
			name: "renders excluded users filter",
			params: map[string]any{
				"limit":                    int64(10),
				"newestQueryTimestamp":     float64(0),
				"includedDatabases":        "",
				"includedDatabasePatterns": []string(nil),
				"excludedDatabases":        "",
				"excludedDatabasePatterns": []string(nil),
				"excludedUsers":            quoteDatabaseList([]string{"otel_monitor", "o'brien"}),
			},
			// COALESCE keeps NULL usename rows (background workers) that a bare NOT IN would drop.
			expectedClause: "AND COALESCE(sa.usename, '') NOT IN ('otel_monitor','o''brien')",
		},
		{
			name: "renders excluded database patterns filter",
			params: map[string]any{
				"limit":                    int64(10),
				"newestQueryTimestamp":     float64(0),
				"includedDatabases":        "",
				"includedDatabasePatterns": []string(nil),
				"excludedDatabases":        "",
				"excludedDatabasePatterns": quoteLikePatterns([]string{"azure_*", "tmp?"}),
				"excludedUsers":            "",
			},
			expectedClause: `AND (sa.datname IS NULL OR NOT (sa.datname LIKE E'azure\\_%' ESCAPE E'\\' OR sa.datname LIKE 'tmp_' ESCAPE E'\\'))`,
		},
		{
			// An IN without LIKE, which drops the NULL datname of background workers.
			name: "renders databases filter with exact names only",
			params: map[string]any{
				"limit":                    int64(10),
				"newestQueryTimestamp":     float64(0),
				"includedDatabases":        quoteDatabaseList([]string{"app1", "o'brien"}),
				"includedDatabasePatterns": []string(nil),
				"excludedDatabases":        "",
				"excludedDatabasePatterns": []string(nil),
				"excludedUsers":            "",
			},
			expectedClause: "AND sa.datname IN ('app1','o''brien')\n",
		},
		{
			name: "renders databases filter with patterns only",
			params: map[string]any{
				"limit":                    int64(10),
				"newestQueryTimestamp":     float64(0),
				"includedDatabases":        "",
				"includedDatabasePatterns": quoteLikePatterns([]string{"app_*", "tmp?"}),
				"excludedDatabases":        "",
				"excludedDatabasePatterns": []string(nil),
				"excludedUsers":            "",
			},
			expectedClause: `AND (sa.datname LIKE E'app\\_%' ESCAPE E'\\' OR sa.datname LIKE 'tmp_' ESCAPE E'\\')`,
		},
		{
			name: "renders databases filter with exact names and patterns",
			params: map[string]any{
				"limit":                    int64(10),
				"newestQueryTimestamp":     float64(0),
				"includedDatabases":        quoteDatabaseList([]string{"app1"}),
				"includedDatabasePatterns": quoteLikePatterns([]string{"app?"}),
				"excludedDatabases":        "",
				"excludedDatabasePatterns": []string(nil),
				"excludedUsers":            "",
			},
			expectedClause: `AND (sa.datname IN ('app1') OR sa.datname LIKE 'app_' ESCAPE E'\\')`,
		},
	}

	requiredClauses := []string{
		"pid != pg_backend_pid()",
		"query_start IS NOT NULL",
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := bytes.Buffer{}
			err := tmpl.Execute(&buf, tc.params)
			require.NoError(t, err)

			rendered := buf.String()
			for _, clause := range requiredClauses {
				assert.Contains(t, rendered, clause, "rendered SQL should contain %q", clause)
			}

			assert.Contains(t, rendered, fmt.Sprintf("LIMIT %v;", tc.params["limit"]))
			assert.Contains(t, rendered, fmt.Sprintf("TO_TIMESTAMP(%v)", tc.params["newestQueryTimestamp"]))

			// Narrow match: the template has an unrelated sa.pid NOT IN (...) subquery.
			if tc.expectedClause == "" {
				assert.NotContains(t, rendered, "sa.datname, '') NOT IN (", "no database filter should be emitted without excludes")
				assert.NotContains(t, rendered, "sa.usename, '') NOT IN (", "no user filter should be emitted without excludes")
				assert.NotContains(t, rendered, "LIKE E'", "no database pattern filter should be emitted without excludes")
				assert.NotContains(t, rendered, "sa.datname IN (", "no databases filter should be emitted without databases")
			} else {
				assert.Contains(t, rendered, tc.expectedClause)
			}
		})
	}
}

func TestTopQueryTemplateRendering(t *testing.T) {
	tmpl := template.Must(template.New("topQuery").Option("missingkey=error").Parse(topQueryTemplate))

	tests := []struct {
		name           string
		includes       []string
		excludes       []string
		excludedUsers  []string
		expectedClause string
	}{
		{
			name:     "no excludes emits no filter",
			excludes: nil,
		},
		{
			name:           "excludes are filtered server side",
			excludes:       []string{"rdsadmin", "azure_maintenance"},
			expectedClause: "AND datname NOT IN ('rdsadmin','azure_maintenance')",
		},
		{
			name:           "excluded users are filtered server side",
			excludedUsers:  []string{"otel_monitor", "o'brien"},
			expectedClause: "AND COALESCE(rolname, '') NOT IN ('otel_monitor','o''brien')",
		},
		{
			name:           "exclude patterns are filtered server side",
			excludes:       []string{"rdsadmin", "*_maint?", "100%*"},
			expectedClause: "AND datname NOT IN ('rdsadmin')\n  AND NOT (datname LIKE E'%\\\\_maint_' ESCAPE E'\\\\' OR datname LIKE E'100\\\\%%' ESCAPE E'\\\\')",
		},
		{
			name:           "exact databases are an IN without LIKE",
			includes:       []string{"app1", "app2"},
			expectedClause: "AND datname IN ('app1','app2')\nGROUP BY",
		},
		{
			name:           "database patterns are filtered server side",
			includes:       []string{"app_*"},
			expectedClause: "AND (datname LIKE E'app\\\\_%' ESCAPE E'\\\\')",
		},
		{
			name:           "exact databases and patterns are combined, and exclude_databases still applies",
			includes:       []string{"app1", "app?"},
			excludes:       []string{"app2", "*_x"},
			expectedClause: "AND (datname IN ('app1') OR datname LIKE 'app_' ESCAPE E'\\\\')\n  AND datname NOT IN ('app2')\n  AND NOT (datname LIKE E'%\\\\_x' ESCAPE E'\\\\')",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buf := bytes.Buffer{}
			includedLiterals, includedPatterns := splitDatabasePatterns(tc.includes)
			literals, patterns := splitDatabasePatterns(tc.excludes)
			err := tmpl.Execute(&buf, map[string]any{
				"limit":                    int64(10),
				"toplevel":                 false,
				"includedDatabases":        quoteDatabaseList(includedLiterals),
				"includedDatabasePatterns": quoteLikePatterns(includedPatterns),
				"excludedDatabases":        quoteDatabaseList(literals),
				"excludedDatabasePatterns": quoteLikePatterns(patterns),
				"excludedUsers":            quoteDatabaseList(tc.excludedUsers),
			})
			require.NoError(t, err)

			rendered := buf.String()
			assert.Contains(t, rendered, "LIMIT 10;")

			if tc.expectedClause == "" {
				assert.NotContains(t, rendered, "datname NOT IN (", "no database filter should be emitted without excludes")
				assert.NotContains(t, rendered, "rolname, '') NOT IN (", "no user filter should be emitted without excludes")
				assert.NotContains(t, rendered, "LIKE E'", "no database pattern filter should be emitted without excludes")
				assert.NotContains(t, rendered, "datname IN (", "no databases filter should be emitted without databases")
			} else {
				assert.Contains(t, rendered, tc.expectedClause)
			}
		})
	}
}

// TestTemplatesCombineDatabaseAndUserExclusions checks that exclude_databases
// (names and patterns) and exclude_users each add their own condition to the
// query sample and top query templates, so that both options work together.
func TestTemplatesCombineDatabaseAndUserExclusions(t *testing.T) {
	collapse := func(sql string) string { return strings.Join(strings.Fields(sql), " ") }
	params := map[string]any{
		"limit":                    int64(10),
		"newestQueryTimestamp":     float64(0),
		"toplevel":                 false,
		"includedDatabases":        "",
		"includedDatabasePatterns": []string(nil),
		"excludedDatabases":        quoteDatabaseList([]string{"rdsadmin"}),
		"excludedDatabasePatterns": quoteLikePatterns([]string{"azure_*"}),
		"excludedUsers":            quoteDatabaseList([]string{"otel_monitor"}),
	}

	var sample bytes.Buffer
	require.NoError(t, querySampleTmpl.Execute(&sample, params))
	assert.Contains(t, collapse(sample.String()),
		`AND COALESCE(sa.datname, '') NOT IN ('rdsadmin') `+
			`AND (sa.datname IS NULL OR NOT (sa.datname LIKE E'azure\\_%' ESCAPE E'\\')) `+
			`AND COALESCE(sa.usename, '') NOT IN ('otel_monitor')`)

	var top bytes.Buffer
	require.NoError(t, topQueryTmpl.Execute(&top, params))
	assert.Contains(t, collapse(top.String()),
		`AND datname NOT IN ('rdsadmin') `+
			`AND NOT (datname LIKE E'azure\\_%' ESCAPE E'\\') `+
			`AND COALESCE(rolname, '') NOT IN ('otel_monitor')`)
}

func TestScrapeQuerySampleNoResults(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)

	defer db.Close()

	factory := mockSimpleClientFactory{db: db}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)
	scraper.newestQueryTimestamp = 123440.111

	mock.ExpectQuery(expectedScrapeSampleQuery).WillReturnRows(sqlmock.NewRows(querySampleColumns))

	actualLogs, err := scraper.scrapeQuerySamples(t.Context(), 30)
	assert.NoError(t, err)

	totalRecords := 0
	for i := 0; i < actualLogs.ResourceLogs().Len(); i++ {
		rl := actualLogs.ResourceLogs().At(i)
		for j := 0; j < rl.ScopeLogs().Len(); j++ {
			totalRecords += rl.ScopeLogs().At(j).LogRecords().Len()
		}
	}
	assert.Equal(t, 0, totalRecords)
}

func TestScrapeQuerySampleMultipleRows(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)

	defer db.Close()

	factory := mockSimpleClientFactory{db: db}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)
	scraper.newestQueryTimestamp = 123440.111

	row1 := map[string]any{
		querySampleColumnDatname:              "postgres",
		querySampleColumnUsename:              "user1",
		querySampleColumnClientAddr:           "10.0.0.1",
		querySampleColumnClientHostname:       "host1",
		querySampleColumnClientPort:           "5432",
		querySampleColumnQueryStart:           "2025-02-12T16:37:54.843+08:00",
		querySampleColumnQueryID:              "111",
		querySampleColumnPID:                  "1001",
		querySampleColumnApplicationName:      "app1",
		querySampleColumnQueryStartTimestamp:  "123445.123",
		querySampleColumnState:                "active",
		querySampleColumnQuery:                "SELECT * FROM orders WHERE status = 'pending'",
		querySampleColumnDurationMilliseconds: "5.3",
	}
	row2 := map[string]any{
		querySampleColumnDatname:              "postgres",
		querySampleColumnUsename:              "user2",
		querySampleColumnClientAddr:           "10.0.0.2",
		querySampleColumnClientHostname:       "host2",
		querySampleColumnClientPort:           "5433",
		querySampleColumnQueryStart:           "2025-02-12T16:38:00.000+08:00",
		querySampleColumnQueryID:              "222",
		querySampleColumnPID:                  "1002",
		querySampleColumnApplicationName:      "app2",
		querySampleColumnQueryStartTimestamp:  "123450.000",
		querySampleColumnState:                "idle",
		querySampleColumnQuery:                "UPDATE users SET last_login = now() WHERE id = 42",
		querySampleColumnDurationMilliseconds: "12.7",
	}

	rows := sqlmock.NewRows(querySampleColumns)
	for _, rowData := range []map[string]any{row1, row2} {
		rowValues := make([]driver.Value, len(querySampleColumns))
		for i, col := range querySampleColumns {
			if v, ok := rowData[col]; ok {
				rowValues[i] = v
				continue
			}
			rowValues[i] = ""
		}
		rows.AddRow(rowValues...)
	}

	mock.ExpectQuery(expectedScrapeSampleQuery).WillReturnRows(rows)

	actualLogs, err := scraper.scrapeQuerySamples(t.Context(), 30)
	assert.NoError(t, err)

	require.Equal(t, 1, actualLogs.ResourceLogs().Len())
	rl := actualLogs.ResourceLogs().At(0)
	require.Equal(t, 1, rl.ScopeLogs().Len())
	sl := rl.ScopeLogs().At(0)
	assert.Equal(t, 2, sl.LogRecords().Len())
}

func TestScrapeQuerySampleBlockedSession(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()

	factory := mockSimpleClientFactory{db: db}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)
	scraper.newestQueryTimestamp = 123440.111

	mock.ExpectQuery(expectedScrapeSampleQuery).WillReturnRows(newSQLMockRows(querySampleColumns, map[string]any{
		querySampleColumnDatname:              "postgres",
		querySampleColumnUsename:              "otelu",
		querySampleColumnClientAddr:           "11.4.5.14",
		querySampleColumnClientHostname:       "otel",
		querySampleColumnClientPort:           "114514",
		querySampleColumnQueryStart:           "2025-02-12T16:37:54.843+08:00",
		querySampleColumnQueryID:              "999",
		querySampleColumnPID:                  "2500",
		querySampleColumnApplicationName:      "app",
		querySampleColumnQueryStartTimestamp:  "123445.123",
		querySampleColumnState:                "active",
		querySampleColumnQuery:                "update orders set status = ? where id = ?",
		querySampleColumnDurationMilliseconds: "42.0",
		querySampleColumnBlockingPIDs:         "{3001}",
		querySampleColumnBlockingStartTime:    "2025-02-12T16:37:50Z",
		querySampleColumnBlockingWaitDuration: "42",
		querySampleColumnBlockingLockMode:     "AccessExclusiveLock",
		querySampleColumnBlockingLockType:     "relation",
		querySampleColumnBlockingLockRelation: "orders",
		querySampleColumnBlockingTxnStartTime: "2025-02-12T16:37:49Z",
	}))

	actualLogs, err := scraper.scrapeQuerySamples(t.Context(), 30)
	require.NoError(t, err)
	require.Equal(t, 1, actualLogs.ResourceLogs().Len())
	lr := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	attrs := lr.Attributes().AsRaw()
	assert.Equal(t, "{3001}", attrs["postgresql.blocking.pids"])
	assert.Equal(t, "2025-02-12T16:37:50Z", attrs["postgresql.blocking.start_time"])
	assert.Equal(t, int64(42), attrs["postgresql.blocking.wait_duration"])
	assert.Equal(t, "AccessExclusiveLock", attrs["postgresql.blocking.lock.mode"])
	assert.Equal(t, "relation", attrs["postgresql.blocking.lock.type"])
	assert.Equal(t, "orders", attrs["postgresql.blocking.lock.relation"])
	assert.Equal(t, "2025-02-12T16:37:49Z", attrs["postgresql.blocking.transaction.start_time"])
}

func TestScrapeQuerySampleMultiBlocker(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()

	factory := mockSimpleClientFactory{db: db}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)
	scraper.newestQueryTimestamp = 123440.111

	mock.ExpectQuery(expectedScrapeSampleQuery).WillReturnRows(newSQLMockRows(querySampleColumns, map[string]any{
		querySampleColumnDatname:              "postgres",
		querySampleColumnUsename:              "otelu",
		querySampleColumnClientAddr:           "11.4.5.14",
		querySampleColumnClientHostname:       "otel",
		querySampleColumnClientPort:           "5432",
		querySampleColumnQueryStart:           "2025-02-12T16:37:54.843+08:00",
		querySampleColumnQueryID:              "888",
		querySampleColumnPID:                  "2600",
		querySampleColumnApplicationName:      "app",
		querySampleColumnQueryStartTimestamp:  "123445.123",
		querySampleColumnState:                "active",
		querySampleColumnQuery:                "update orders set status = ? where id = ?",
		querySampleColumnDurationMilliseconds: "10.0",
		querySampleColumnBlockingPIDs:         "{3001,3002}",
		querySampleColumnBlockingStartTime:    "2025-02-12T16:37:50Z",
		querySampleColumnBlockingWaitDuration: "10",
		querySampleColumnBlockingLockMode:     "RowExclusiveLock",
		querySampleColumnBlockingLockType:     "relation",
		querySampleColumnBlockingLockRelation: "orders",
		querySampleColumnBlockingTxnStartTime: "2025-02-12T16:37:49Z",
	}))

	actualLogs, err := scraper.scrapeQuerySamples(t.Context(), 30)
	require.NoError(t, err)
	require.Equal(t, 1, actualLogs.ResourceLogs().Len())
	lr := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	attrs := lr.Attributes().AsRaw()
	assert.Equal(t, "{3001,3002}", attrs["postgresql.blocking.pids"])
	assert.Equal(t, "2025-02-12T16:37:50Z", attrs["postgresql.blocking.start_time"])
	assert.Equal(t, int64(10), attrs["postgresql.blocking.wait_duration"])
	assert.Equal(t, "RowExclusiveLock", attrs["postgresql.blocking.lock.mode"])
	assert.Equal(t, "relation", attrs["postgresql.blocking.lock.type"])
	assert.Equal(t, "orders", attrs["postgresql.blocking.lock.relation"])
	assert.Equal(t, "2025-02-12T16:37:49Z", attrs["postgresql.blocking.transaction.start_time"])
}

func TestScrapeTopQueriesHonorsExcludeDatabases(t *testing.T) {
	// Exclusion must behave the same with and without the semconv feature gate.
	for _, useSemconv := range []bool{false, true} {
		t.Run(fmt.Sprintf("semconv=%t", useSemconv), func(t *testing.T) {
			defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate, useSemconv)()

			cfg := createDefaultConfig().(*Config)
			cfg.Databases = []string{}
			cfg.ExcludeDatabases = []string{"rdsadmin"}
			cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true

			// Regexp matches the clause itself, not a re-render of the template.
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()

			settings := receivertest.NewNopSettings(metadata.Type)
			logger, err := zap.NewProduction()
			require.NoError(t, err)
			settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

			factory := &recordingClientFactory{mockSimpleClientFactory: mockSimpleClientFactory{db: db}}
			scraper, err := newPostgreSQLScraper(settings, cfg, factory, newCache(30), newTTLCache[string](1, time.Second))
			require.NoError(t, err)

			// The server filters this row out; return it anyway to exercise the EXPLAIN guard.
			mock.ExpectQuery(regexp.QuoteMeta(statStatementsCapabilitiesQuery)).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
			mock.ExpectQuery(`AND datname NOT IN \('rdsadmin'\)`).
				WillReturnRows(newSQLMockRows(topQueryColumns, map[string]any{
					callsColumnName:             "123",
					"datname":                   "rdsadmin",
					sharedBlksDirtiedColumnName: "1111",
					sharedBlksHitColumnName:     "1112",
					sharedBlksReadColumnName:    "1113",
					sharedBlksWrittenColumnName: "1114",
					tempBlksReadColumnName:      "1115",
					tempBlksWrittenColumnName:   "1116",
					"query":                     "select s.* from rds_get_stat_dxl_counters() as s",
					queryidColumnName:           "114514",
					"rolname":                   "rdsadmin",
					rowsColumnName:              "30",
					totalExecTimeColumnName:     "11000",
					totalPlanTimeColumnName:     "12000",
				}))

			actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
			require.NoError(t, err)

			require.NoError(t, mock.ExpectationsWereMet())
			// No EXPLAIN connection to the excluded database.
			require.Equal(t, []string{defaultPostgreSQLDatabase}, factory.requestedDatabases)
			assert.Equal(t, 0, actualLogs.LogRecordCount())
		})
	}
}

func TestScrapeTopQueriesHonorsExcludeDatabasePatterns(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.ExcludeDatabases = []string{"rdsadmin", "azure_*"}
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	factory := &recordingClientFactory{mockSimpleClientFactory: mockSimpleClientFactory{db: db}}
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta(statStatementsCapabilitiesQuery)).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
	// The server filters this row out; return it anyway to exercise the EXPLAIN guard.
	mock.ExpectQuery(`AND datname NOT IN \('rdsadmin'\)\s+AND NOT \(datname LIKE E'azure\\\\_%' ESCAPE E'\\\\'\)`).
		WillReturnRows(newSQLMockRows(topQueryColumns, map[string]any{
			callsColumnName:             "123",
			"datname":                   "azure_maintenance",
			sharedBlksDirtiedColumnName: "1111",
			sharedBlksHitColumnName:     "1112",
			sharedBlksReadColumnName:    "1113",
			sharedBlksWrittenColumnName: "1114",
			tempBlksReadColumnName:      "1115",
			tempBlksWrittenColumnName:   "1116",
			"query":                     "select 1",
			queryidColumnName:           "114514",
			"rolname":                   "azure_superuser",
			rowsColumnName:              "30",
			totalExecTimeColumnName:     "11000",
			totalPlanTimeColumnName:     "12000",
		}))

	actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
	require.NoError(t, err)

	require.NoError(t, mock.ExpectationsWereMet())
	// No EXPLAIN connection to the excluded database.
	require.Equal(t, []string{defaultPostgreSQLDatabase}, factory.requestedDatabases)
	assert.Equal(t, 0, actualLogs.LogRecordCount())
}

func TestScrapeQuerySamplesHonorsExcludeDatabasePatterns(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.ExcludeDatabases = []string{"cloudsql*", "alloydb?????"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, mockSimpleClientFactory{db: db}, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	// No literal excludes, so no NOT IN; the IS NULL check keeps NULL datname rows.
	mock.ExpectQuery(`AND \(sa\.datname IS NULL OR NOT \(sa\.datname LIKE 'cloudsql%' ESCAPE E'\\\\' OR sa\.datname LIKE 'alloydb_____' ESCAPE E'\\\\'\)\)`).
		WillReturnRows(sqlmock.NewRows(querySampleColumns))

	_, err = scraper.scrapeQuerySamples(t.Context(), 30)
	require.NoError(t, err)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestScrapeQuerySamplesHonorsConnectDatabase(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"mydb"}
	cfg.ConnectDatabase = "monitoring"
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	factory := &recordingClientFactory{mockSimpleClientFactory: mockSimpleClientFactory{db: db}}
	scraper, err := newPostgreSQLScraper(settings, cfg, factory, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	mock.ExpectQuery(".*").WillReturnRows(sqlmock.NewRows(querySampleColumns))

	_, err = scraper.scrapeQuerySamples(t.Context(), 30)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	// The connection target (monitoring) is independent of the reporting scope
	// (mydb) — connecting to monitoring must not add it to Databases.
	require.Equal(t, []string{"monitoring"}, factory.requestedDatabases)
	require.Equal(t, []string{"mydb"}, cfg.Databases)
}

func TestScrapeTopQueryHonorsConnectDatabase(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"mydb"}
	cfg.ConnectDatabase = "monitoring"
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	defer db.Close()

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	factory := &recordingClientFactory{mockSimpleClientFactory: mockSimpleClientFactory{db: db}}
	scraper, err := newPostgreSQLScraper(settings, cfg, factory, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta(statStatementsCapabilitiesQuery)).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
	mock.ExpectQuery(".*").WillReturnRows(sqlmock.NewRows(topQueryColumns))

	_, err = scraper.scrapeTopQuery(t.Context(), 30, 5, 5, time.Minute)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	require.Equal(t, []string{"monitoring"}, factory.requestedDatabases)
	require.Equal(t, []string{"mydb"}, cfg.Databases)
}

func TestScrapeHonorsConnectDatabase(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocksWithConnectDatabase([]string{"mydb"}, "monitoring")

	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"mydb"}
	cfg.ConnectDatabase = "monitoring"

	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	_, err = scraper.scrape(t.Context())
	require.NoError(t, err)

	// scrape's discovery/server-level client must come from connect_database
	// ("monitoring"), not the hardcoded defaultPostgreSQLDatabase constant.
	factory.AssertCalled(t, "getClient", mock.Anything, "monitoring")
	factory.AssertNotCalled(t, "getClient", mock.Anything, defaultPostgreSQLDatabase)
}

func TestScrapeConnectsToConnectDatabaseEvenWhenExcluded(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocksWithConnectDatabase([]string{"mydb"}, "monitoring")

	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"mydb"}
	cfg.ConnectDatabase = "monitoring"
	cfg.ExcludeDatabases = []string{"monitoring"}

	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	_, err = scraper.scrape(t.Context())
	require.NoError(t, err)

	// connect_database is excluded from reporting, but the receiver still
	// connects to it for discovery and server-level queries.
	factory.AssertCalled(t, "getClient", mock.Anything, "monitoring")
}

func TestScrapeQuerySamplesHonorsExcludeDatabases(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.ExcludeDatabases = []string{"rdsadmin"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	// Regexp matches the clause itself, not a re-render of the template.
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	scraper, err := newPostgreSQLScraper(settings, cfg, mockSimpleClientFactory{db: db}, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	// Exclusion happens server side only, so the clause is the assertion.
	mock.ExpectQuery(`AND COALESCE\(sa\.datname, ''\) NOT IN \('rdsadmin'\)`).
		WillReturnRows(sqlmock.NewRows(querySampleColumns))

	_, err = scraper.scrapeQuerySamples(t.Context(), 30)
	require.NoError(t, err)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestScrapeQuerySamplesHonorsDatabases(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"app1", "app_*"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, mockSimpleClientFactory{db: db}, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	// The filter happens server side only, so the clause is the assertion.
	mock.ExpectQuery(`AND \(sa\.datname IN \('app1'\) OR sa\.datname LIKE E'app\\\\_%' ESCAPE E'\\\\'\)`).
		WillReturnRows(sqlmock.NewRows(querySampleColumns))

	_, err = scraper.scrapeQuerySamples(t.Context(), 30)
	require.NoError(t, err)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestScrapeTopQueriesHonorsDatabases(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"app?"}
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	factory := &recordingClientFactory{mockSimpleClientFactory: mockSimpleClientFactory{db: db}}
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta(statStatementsCapabilitiesQuery)).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
	// The server filters this row out; return it anyway to exercise the EXPLAIN guard.
	mock.ExpectQuery(`AND \(datname LIKE 'app_' ESCAPE E'\\\\'\)`).
		WillReturnRows(newSQLMockRows(topQueryColumns, map[string]any{
			callsColumnName:             "123",
			"datname":                   "other",
			sharedBlksDirtiedColumnName: "1111",
			sharedBlksHitColumnName:     "1112",
			sharedBlksReadColumnName:    "1113",
			sharedBlksWrittenColumnName: "1114",
			tempBlksReadColumnName:      "1115",
			tempBlksWrittenColumnName:   "1116",
			"query":                     "select * from t",
			queryidColumnName:           "114514",
			"rolname":                   "app",
			rowsColumnName:              "30",
			totalExecTimeColumnName:     "11000",
			totalPlanTimeColumnName:     "12000",
		}))

	actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
	require.NoError(t, err)

	require.NoError(t, mock.ExpectationsWereMet())
	// No EXPLAIN connection to a database databases does not list.
	require.Equal(t, []string{defaultPostgreSQLDatabase}, factory.requestedDatabases)
	assert.Equal(t, 0, actualLogs.LogRecordCount())
}

//go:embed testdata/scraper/top-query/expectedSql.sql
var expectedScrapeTopQuery string

//go:embed testdata/scraper/top-query/expectedExplain.sql
var expectedExplain string

func TestScrapeTopQueries(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	assert.NoError(t, err)

	defer db.Close()

	factory := mockSimpleClientFactory{
		db: db,
	}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	assert.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{
		Logger: logger,
	}

	queryid := "114514"
	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)
	cacheKey := "postgres\x0016415\x00" + queryid
	scraper.cache.Add(cacheKey, statementSnapshot{counters: statementCounters{
		totalExecTimeColumnName: 10, totalPlanTimeColumnName: 11,
		callsColumnName: 120, rowsColumnName: 20,
		sharedBlksDirtiedColumnName: 1110, sharedBlksHitColumnName: 1110,
		sharedBlksReadColumnName: 1110, sharedBlksWrittenColumnName: 1110,
		tempBlksReadColumnName: 1110, tempBlksWrittenColumnName: 1110,
	}})

	mock.ExpectQuery(statStatementsCapabilitiesQuery).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))

	mock.ExpectQuery(expectedScrapeTopQuery).WillReturnRows(newSQLMockRows(topQueryColumns, map[string]any{
		callsColumnName:             "123",
		"datname":                   "postgres",
		sharedBlksDirtiedColumnName: "1111",
		sharedBlksHitColumnName:     "1112",
		sharedBlksReadColumnName:    "1113",
		sharedBlksWrittenColumnName: "1114",
		tempBlksReadColumnName:      "1115",
		tempBlksWrittenColumnName:   "1116",
		"query":                     "select * from pg_stat_activity where id = 32",
		queryidColumnName:           queryid,
		"userid":                    "16415",
		"rolname":                   "master",
		rowsColumnName:              "30",
		totalExecTimeColumnName:     "11000",
		totalPlanTimeColumnName:     "12000",
	}))
	mock.ExpectQuery(expectedExplain).WillReturnRows(sqlmock.NewRows([]string{"result"}))
	mock.ExpectQuery("/* otel-collector-ignore */ SELECT COALESCE(array_length(parameter_types, 1), 0) AS param_count FROM pg_prepared_statements WHERE name = 'otel_114514';").
		WillReturnRows(sqlmock.NewRows([]string{"param_count"}).AddRow("0"))
	mock.ExpectQuery("EXPLAIN(FORMAT JSON) EXECUTE otel_114514;").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow("[{\"Plan\":{\"Node Type\":\"Merge Join\",\"Parallel Aware\":false,\"Async Capable\":false,\"Join Type\":\"Inner\",\"Startup Cost\":0.43,\"Total Cost\":55.27,\"Plan Rows\":290,\"Plan Width\":1675,\"Inner Unique\":\"?\",\"Merge Cond\":\"( e.businessentityid = p.businessentityid )\",\"Plans\":[{\"Node Type\":\"Index Scan\",\"Parent Relationship\":\"Outer\",\"Parallel Aware\":false,\"Async Capable\":false,\"Scan Direction\":\"Forward\",\"Index Name\":\"PK_Employee_BusinessEntityID\",\"Relation Name\":\"employee\",\"Alias\":\"e\",\"Startup Cost\":0.15,\"Total Cost\":21.5,\"Plan Rows\":290,\"Plan Width\":112},{\"Node Type\":\"Index Scan\",\"Parent Relationship\":\"Inner\",\"Parallel Aware\":false,\"Async Capable\":false,\"Scan Direction\":\"Forward\",\"Index Name\":\"PK_Person_BusinessEntityID\",\"Relation Name\":\"person\",\"Alias\":\"p\",\"Startup Cost\":0.29,\"Total Cost\":2261.87,\"Plan Rows\":19972,\"Plan Width\":1563}]}}]"))
	mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_114514").WillReturnResult(sqlmock.NewResult(0, 0))
	actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
	assert.NoError(t, err)
	expectedFile := filepath.Join("testdata", "scraper", "top-query", "expected.yaml")
	expectedLogs, err := golden.ReadLogs(expectedFile)
	require.NoError(t, err)
	// golden.WriteLogs(t, expectedFile, actualLogs)
	errs := plogtest.CompareLogs(expectedLogs, actualLogs, plogtest.IgnoreResourceAttributeValue("service.instance.id"), plogtest.IgnoreResourceAttributeValue("server.address"), plogtest.IgnoreTimestamp())
	assert.NoError(t, errs)

	// Verify the cache has updated with latest counter

	snapshot, exists := scraper.cache.Get(cacheKey)
	require.True(t, exists)
	assert.Equal(t, float64(123), snapshot.counters[callsColumnName])
	assert.Equal(t, float64(11), snapshot.counters[totalExecTimeColumnName])
	assert.Equal(t, float64(12), snapshot.counters[totalPlanTimeColumnName])
}

// TestScrapeTopQueriesDbServerQueryPlanEvent covers both sides of the db.server.query_plan switch.
func TestScrapeTopQueriesDbServerQueryPlanEvent(t *testing.T) {
	newScraper := func(t *testing.T, topQueryEnabled, queryPlanEnabled bool) (*postgreSQLScraper, sqlmock.Sqlmock) {
		t.Helper()
		cfg := createDefaultConfig().(*Config)
		cfg.Databases = []string{}
		cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = topQueryEnabled
		cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled = queryPlanEnabled
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		require.NoError(t, err)
		t.Cleanup(func() { db.Close() })

		settings := receivertest.NewNopSettings(metadata.Type)
		logger, err := zap.NewProduction()
		require.NoError(t, err)
		settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

		scraper, scraperErr := newPostgreSQLScraper(settings, cfg, mockSimpleClientFactory{db: db}, newCache(30), newTTLCache[string](1, time.Second))
		require.NoError(t, scraperErr)
		// These tests exercise plan events for statements with an existing baseline.
		for _, userid := range []string{"16415", "16416"} {
			scraper.cache.Add("postgres\x00"+userid+"\x00114514", statementSnapshot{counters: statementCounters{
				callsColumnName: 0, rowsColumnName: 0,
				sharedBlksDirtiedColumnName: 0, sharedBlksHitColumnName: 0,
				sharedBlksReadColumnName: 0, sharedBlksWrittenColumnName: 0,
				tempBlksReadColumnName: 0, tempBlksWrittenColumnName: 0,
				totalExecTimeColumnName: 0, totalPlanTimeColumnName: 0,
			}})
		}
		return scraper, mock
	}

	t.Run("disabled keeps the plan on db.server.top_query", func(t *testing.T) {
		scraper, mock := newScraper(t, true, false)

		mock.ExpectQuery(statStatementsCapabilitiesQuery).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))

		mock.ExpectQuery(expectedScrapeTopQuery).WillReturnRows(newSQLMockRows(topQueryColumns, map[string]any{
			callsColumnName:             "123",
			"datname":                   "postgres",
			sharedBlksDirtiedColumnName: "1111",
			sharedBlksHitColumnName:     "1112",
			sharedBlksReadColumnName:    "1113",
			sharedBlksWrittenColumnName: "1114",
			tempBlksReadColumnName:      "1115",
			tempBlksWrittenColumnName:   "1116",
			"query":                     "select * from pg_stat_activity where id = 32",
			queryidColumnName:           "114514",
			"userid":                    "16415",
			"rolname":                   "master",
			rowsColumnName:              "30",
			totalExecTimeColumnName:     "11000",
			totalPlanTimeColumnName:     "12000",
		}))
		mock.ExpectQuery(expectedExplain).WillReturnRows(sqlmock.NewRows([]string{"result"}))
		mock.ExpectQuery("/* otel-collector-ignore */ SELECT COALESCE(array_length(parameter_types, 1), 0) AS param_count FROM pg_prepared_statements WHERE name = 'otel_114514';").
			WillReturnRows(sqlmock.NewRows([]string{"param_count"}).AddRow("0"))
		mock.ExpectQuery("EXPLAIN(FORMAT JSON) EXECUTE otel_114514;").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"Seq Scan"}}]`))
		mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_114514").WillReturnResult(sqlmock.NewResult(0, 0))

		actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
		require.NoError(t, err)
		require.Equal(t, 1, actualLogs.LogRecordCount())
		lr := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		assert.Equal(t, "db.server.top_query", lr.EventName())
		plan, ok := lr.Attributes().Get("postgresql.query_plan")
		require.True(t, ok, "db.server.top_query must keep postgresql.query_plan while db.server.query_plan is disabled")
		assert.NotEmpty(t, plan.Str())
	})

	t.Run("enabled moves the plan to db.server.query_plan", func(t *testing.T) {
		scraper, mock := newScraper(t, true, true)

		mock.ExpectQuery(statStatementsCapabilitiesQuery).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))

		mock.ExpectQuery(expectedScrapeTopQuery).WillReturnRows(newSQLMockRows(topQueryColumns, map[string]any{
			callsColumnName:             "123",
			"datname":                   "postgres",
			sharedBlksDirtiedColumnName: "1111",
			sharedBlksHitColumnName:     "1112",
			sharedBlksReadColumnName:    "1113",
			sharedBlksWrittenColumnName: "1114",
			tempBlksReadColumnName:      "1115",
			tempBlksWrittenColumnName:   "1116",
			"query":                     "select * from pg_stat_activity where id = 32",
			queryidColumnName:           "114514",
			"userid":                    "16415",
			"rolname":                   "master",
			rowsColumnName:              "30",
			totalExecTimeColumnName:     "11000",
			totalPlanTimeColumnName:     "12000",
		}))
		mock.ExpectQuery(expectedExplain).WillReturnRows(sqlmock.NewRows([]string{"result"}))
		mock.ExpectQuery("/* otel-collector-ignore */ SELECT COALESCE(array_length(parameter_types, 1), 0) AS param_count FROM pg_prepared_statements WHERE name = 'otel_114514';").
			WillReturnRows(sqlmock.NewRows([]string{"param_count"}).AddRow("0"))
		mock.ExpectQuery("EXPLAIN(FORMAT JSON) EXECUTE otel_114514;").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"Seq Scan"}}]`))
		mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_114514").WillReturnResult(sqlmock.NewResult(0, 0))

		actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
		require.NoError(t, err)
		require.Equal(t, 2, actualLogs.LogRecordCount())

		records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
		byEventName := make(map[string]int, records.Len())
		for i := 0; i < records.Len(); i++ {
			byEventName[records.At(i).EventName()] = i
		}

		topQuery := records.At(byEventName["db.server.top_query"])
		_, hasPlan := topQuery.Attributes().Get("postgresql.query_plan")
		assert.False(t, hasPlan, "postgresql.query_plan must be removed from db.server.top_query once db.server.query_plan is enabled")

		queryPlan := records.At(byEventName["db.server.query_plan"])
		assert.Equal(t, 6, queryPlan.Attributes().Len())
		for attribute, want := range map[string]string{
			"db.system.name":        "postgresql",
			"postgresql.queryid":    "114514",
			"db.namespace":          "postgres",
			"postgresql.userid":     "16415",
			"postgresql.rolname":    "master",
			"postgresql.query_plan": `[{"Plan":{"Node Type":"Seq Scan"}}]`,
		} {
			got, found := queryPlan.Attributes().Get(attribute)
			require.True(t, found, "db.server.query_plan is missing %s", attribute)
			assert.Equal(t, want, got.Str(), attribute)
		}
	})

	t.Run("enabled without db.server.top_query collects nothing", func(t *testing.T) {
		scraper, mock := newScraper(t, false, true)

		mock.ExpectQuery(statStatementsCapabilitiesQuery).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))

		mock.ExpectQuery(expectedScrapeTopQuery).WillReturnRows(newSQLMockRows(topQueryColumns, map[string]any{
			callsColumnName:             "123",
			"datname":                   "postgres",
			sharedBlksDirtiedColumnName: "1111",
			sharedBlksHitColumnName:     "1112",
			sharedBlksReadColumnName:    "1113",
			sharedBlksWrittenColumnName: "1114",
			tempBlksReadColumnName:      "1115",
			tempBlksWrittenColumnName:   "1116",
			"query":                     "select * from pg_stat_activity where id = 32",
			queryidColumnName:           "114514",
			"userid":                    "16415",
			"rolname":                   "master",
			rowsColumnName:              "30",
			totalExecTimeColumnName:     "11000",
			totalPlanTimeColumnName:     "12000",
		}))
		mock.ExpectQuery(expectedExplain).WillReturnRows(sqlmock.NewRows([]string{"result"}))
		mock.ExpectQuery("/* otel-collector-ignore */ SELECT COALESCE(array_length(parameter_types, 1), 0) AS param_count FROM pg_prepared_statements WHERE name = 'otel_114514';").
			WillReturnRows(sqlmock.NewRows([]string{"param_count"}).AddRow("0"))
		mock.ExpectQuery("EXPLAIN(FORMAT JSON) EXECUTE otel_114514;").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"Seq Scan"}}]`))
		mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_114514").WillReturnResult(sqlmock.NewResult(0, 0))

		actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
		require.NoError(t, err)
		assert.Equal(t, 0, actualLogs.LogRecordCount())
	})

	// Two roles running the same statement in the same database share (queryid, db.namespace).
	t.Run("two roles sharing a queryid get distinct db.server.query_plan records", func(t *testing.T) {
		scraper, mock := newScraper(t, true, true)

		rows := sqlmock.NewRows(topQueryColumns).
			AddRow("100", "postgres", "1111", "1112", "1113", "1114", "1115", "1116",
				"select * from pg_stat_activity where id = 32", "114514", "16415", "roleA", "30", "11000", "12000").
			AddRow("100", "postgres", "1111", "1112", "1113", "1114", "1115", "1116",
				"select * from pg_stat_activity where id = 32", "114514", "16416", "roleB", "30", "22000", "23000")
		mock.ExpectQuery(statStatementsCapabilitiesQuery).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
		mock.ExpectQuery(expectedScrapeTopQuery).WillReturnRows(rows)
		// Same queryid, different rolname: each role still gets its own EXPLAIN cycle.
		for range 2 {
			mock.ExpectQuery(expectedExplain).WillReturnRows(sqlmock.NewRows([]string{"result"}))
			mock.ExpectQuery("/* otel-collector-ignore */ SELECT COALESCE(array_length(parameter_types, 1), 0) AS param_count FROM pg_prepared_statements WHERE name = 'otel_114514';").
				WillReturnRows(sqlmock.NewRows([]string{"param_count"}).AddRow("0"))
			mock.ExpectQuery("EXPLAIN(FORMAT JSON) EXECUTE otel_114514;").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"Seq Scan"}}]`))
			mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_114514").WillReturnResult(sqlmock.NewResult(0, 0))
		}

		actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
		require.NoError(t, err)

		records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
		var queryPlanRecords []plog.LogRecord
		for i := 0; i < records.Len(); i++ {
			if records.At(i).EventName() == "db.server.query_plan" {
				queryPlanRecords = append(queryPlanRecords, records.At(i))
			}
		}
		require.Len(t, queryPlanRecords, 2, "both roles must produce their own db.server.query_plan record")

		gotRolnames := make(map[string]bool, 2)
		gotUserids := make(map[string]bool, 2)
		for _, lr := range queryPlanRecords {
			queryID, ok := lr.Attributes().Get("postgresql.queryid")
			require.True(t, ok)
			assert.Equal(t, "114514", queryID.Str())
			namespace, ok := lr.Attributes().Get("db.namespace")
			require.True(t, ok)
			assert.Equal(t, "postgres", namespace.Str())
			userid, ok := lr.Attributes().Get("postgresql.userid")
			require.True(t, ok)
			gotUserids[userid.Str()] = true
			rolname, ok := lr.Attributes().Get("postgresql.rolname")
			require.True(t, ok, "postgresql.rolname must be present to disambiguate records sharing (queryid, db.namespace)")
			gotRolnames[rolname.Str()] = true
		}
		assert.Equal(t, map[string]bool{"roleA": true, "roleB": true}, gotRolnames)
		assert.Equal(t, map[string]bool{"16415": true, "16416": true}, gotUserids)
	})

	// Same queryid and database, both dropped roles (empty rolname): userid still
	// tells them apart.
	t.Run("two dropped roles sharing a queryid stay distinct via userid", func(t *testing.T) {
		scraper, mock := newScraper(t, true, true)

		rows := sqlmock.NewRows(topQueryColumns).
			AddRow("100", "postgres", "1111", "1112", "1113", "1114", "1115", "1116",
				"select * from pg_stat_activity where id = 32", "114514", "16415", "", "30", "11000", "12000").
			AddRow("100", "postgres", "1111", "1112", "1113", "1114", "1115", "1116",
				"select * from pg_stat_activity where id = 32", "114514", "16416", "", "30", "22000", "23000")
		mock.ExpectQuery(statStatementsCapabilitiesQuery).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
		mock.ExpectQuery(expectedScrapeTopQuery).WillReturnRows(rows)
		// Different userid, so each still gets its own EXPLAIN cycle.
		for range 2 {
			mock.ExpectQuery(expectedExplain).WillReturnRows(sqlmock.NewRows([]string{"result"}))
			mock.ExpectQuery("/* otel-collector-ignore */ SELECT COALESCE(array_length(parameter_types, 1), 0) AS param_count FROM pg_prepared_statements WHERE name = 'otel_114514';").
				WillReturnRows(sqlmock.NewRows([]string{"param_count"}).AddRow("0"))
			mock.ExpectQuery("EXPLAIN(FORMAT JSON) EXECUTE otel_114514;").WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"Seq Scan"}}]`))
			mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_114514").WillReturnResult(sqlmock.NewResult(0, 0))
		}

		actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())

		records := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
		var queryPlanRecords []plog.LogRecord
		for i := 0; i < records.Len(); i++ {
			if records.At(i).EventName() == "db.server.query_plan" {
				queryPlanRecords = append(queryPlanRecords, records.At(i))
			}
		}
		require.Len(t, queryPlanRecords, 2, "both dropped-role rows must produce their own db.server.query_plan record")

		gotUserids := make(map[string]bool, 2)
		for _, lr := range queryPlanRecords {
			rolname, ok := lr.Attributes().Get("postgresql.rolname")
			require.True(t, ok)
			assert.Empty(t, rolname.Str(), "rolname is empty for a dropped role")
			userid, ok := lr.Attributes().Get("postgresql.userid")
			require.True(t, ok, "postgresql.userid must be present to disambiguate records with empty rolname")
			gotUserids[userid.Str()] = true
		}
		assert.Equal(t, map[string]bool{"16415": true, "16416": true}, gotUserids)
	})

	t.Run("no plan available yields db.server.top_query only", func(t *testing.T) {
		scraper, mock := newScraper(t, true, true)

		// A non-explainable query (GRANT is not in the EXPLAIN whitelist) so
		// explainQuery short-circuits to ("", nil) without issuing EXPLAIN.
		mock.ExpectQuery(statStatementsCapabilitiesQuery).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
		mock.ExpectQuery(expectedScrapeTopQuery).WillReturnRows(newSQLMockRows(topQueryColumns, map[string]any{
			callsColumnName:             "123",
			"datname":                   "postgres",
			sharedBlksDirtiedColumnName: "1111",
			sharedBlksHitColumnName:     "1112",
			sharedBlksReadColumnName:    "1113",
			sharedBlksWrittenColumnName: "1114",
			tempBlksReadColumnName:      "1115",
			tempBlksWrittenColumnName:   "1116",
			"query":                     "GRANT SELECT ON pg_locks TO demo",
			queryidColumnName:           "114514",
			"userid":                    "16415",
			"rolname":                   "master",
			rowsColumnName:              "30",
			totalExecTimeColumnName:     "11000",
			totalPlanTimeColumnName:     "12000",
		}))

		actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
		require.NoError(t, err)
		require.Equal(t, 1, actualLogs.LogRecordCount())
		lr := actualLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
		assert.Equal(t, "db.server.top_query", lr.EventName())
		_, hasPlan := lr.Attributes().Get("postgresql.query_plan")
		assert.False(t, hasPlan, "postgresql.query_plan is removed from db.server.top_query whenever db.server.query_plan is enabled")
	})
}

// A database dropped while its stats linger in pg_stat_statements surfaces a row
// with a NULL datname and therefore no db.namespace attribute. collectTopQuery
// must skip such a row rather than panic on the string type assertion. See #45713.
func TestScrapeTopQueriesSkipsNilDatabase(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()

	factory := mockSimpleClientFactory{db: db}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	require.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{Logger: logger}

	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)

	cols := []string{
		"calls", "datname", "shared_blks_dirtied", "shared_blks_hit",
		"shared_blks_read", "shared_blks_written", "temp_blks_read",
		"temp_blks_written", "query", "queryid", "rolname", "rows",
		"total_exec_time", "total_plan_time",
	}
	// queryid is present so the earlier queryid guard passes; datname is NULL, so
	// the row scanner omits db.namespace and the nil guard under test must fire.
	rows := sqlmock.NewRows(cols).AddRow(
		"123", nil, "1", "1", "1", "1", "1", "1",
		"select 1", "999", "master", "1", "1", "1",
	)
	mock.ExpectQuery(statStatementsCapabilitiesQuery).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
	mock.ExpectQuery(expectedScrapeTopQuery).WillReturnRows(rows)

	actualLogs, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 0, actualLogs.LogRecordCount(), "row with nil db.namespace must be skipped, not emitted")
}

func TestIsExplainableQuery(t *testing.T) {
	testCases := []struct {
		name     string
		query    string
		expected bool
	}{
		// Explainable queries (whitelist: SELECT, TABLE, DELETE, INSERT, UPDATE, WITH, MERGE, VALUES)
		{name: "simple SELECT", query: "SELECT * FROM users", expected: true},
		{name: "SELECT with WHERE", query: "SELECT id, name FROM users WHERE active = true", expected: true},
		{name: "INSERT", query: "INSERT INTO users (name) VALUES ('test')", expected: true},
		{name: "UPDATE", query: "UPDATE users SET name = 'test' WHERE id = 1", expected: true},
		{name: "DELETE", query: "DELETE FROM users WHERE id = 1", expected: true},
		{name: "SELECT with leading whitespace", query: "   SELECT * FROM users", expected: true},
		{name: "WITH CTE", query: "WITH cte AS (SELECT * FROM users) SELECT * FROM cte", expected: true},
		{name: "TABLE shorthand", query: "TABLE users", expected: true},
		{name: "VALUES", query: "VALUES (1, 'a'), (2, 'b')", expected: true},
		{name: "MERGE", query: "MERGE INTO target USING source ON target.id = source.id WHEN MATCHED THEN UPDATE SET name = source.name", expected: true},
		{name: "SELECT after comment", query: "-- comment\nSELECT * FROM users", expected: true},
		{name: "SELECT after multi-line comment", query: "/* comment */ SELECT * FROM users", expected: true},
		{name: "SELECT with parenthesis", query: "(SELECT * FROM users)", expected: false}, // Subquery alone - first char is '('

		// Non-explainable queries (anything not in whitelist)
		{name: "GRANT", query: "GRANT SELECT ON pg_locks TO demo", expected: false},
		{name: "REVOKE", query: "REVOKE ALL ON FUNCTION pg_stat_statements_reset() FROM PUBLIC", expected: false},
		{name: "DROP FUNCTION", query: "DROP FUNCTION pg_stat_statements_reset(Oid, Oid, bigint)", expected: false},
		{name: "DROP TRIGGER", query: "DROP TRIGGER IF EXISTS update_users_updated_at ON users", expected: false},
		{name: "DROP TABLE", query: "DROP TABLE users", expected: false},
		{name: "CREATE INDEX", query: "CREATE INDEX idx_users_name ON users(name)", expected: false},
		{name: "CREATE EXTENSION", query: "CREATE EXTENSION IF NOT EXISTS pg_stat_statements", expected: false},
		{name: "CREATE FUNCTION", query: "CREATE FUNCTION my_func() RETURNS void AS $$ BEGIN END; $$ LANGUAGE plpgsql", expected: false},
		{name: "CREATE TRIGGER", query: "CREATE TRIGGER update_users BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION update_updated_at()", expected: false},
		{name: "CREATE TABLE", query: "CREATE TABLE users (id INT)", expected: false},
		{name: "CREATE TABLE AS SELECT", query: "CREATE TABLE new_table AS SELECT * FROM old_table", expected: false}, // CREATE not in whitelist
		{name: "ALTER TABLE", query: "ALTER TABLE users ADD COLUMN email VARCHAR(255)", expected: false},
		{name: "TRUNCATE", query: "TRUNCATE TABLE users", expected: false},
		{name: "SET", query: "SET plan_cache_mode = force_generic_plan", expected: false},
		{name: "COMMENT", query: "COMMENT ON TABLE users IS 'User table'", expected: false},
		{name: "VACUUM", query: "VACUUM ANALYZE users", expected: false},
		{name: "ANALYZE", query: "ANALYZE users", expected: false},
		{name: "BEGIN", query: "BEGIN", expected: false},
		{name: "COMMIT", query: "COMMIT", expected: false},
		{name: "ROLLBACK", query: "ROLLBACK", expected: false},
		{name: "COPY", query: "COPY users FROM '/tmp/data.csv'", expected: false},
		{name: "EXPLAIN", query: "EXPLAIN SELECT * FROM users", expected: false}, // EXPLAIN itself not in whitelist
		{name: "PREPARE", query: "PREPARE stmt AS SELECT * FROM users", expected: false},
		{name: "EXECUTE", query: "EXECUTE stmt", expected: false},
		{name: "DEALLOCATE", query: "DEALLOCATE stmt", expected: false},

		// DDL with leading comments (should still be detected as non-explainable)
		{name: "GRANT after comment", query: "-- Grant permissions\nGRANT SELECT ON users TO demo", expected: false},
		{name: "DROP after multi-line comment", query: "/* cleanup */ DROP TABLE old_table", expected: false},
		{name: "REVOKE after nested comments", query: "/* comment */ -- another\nREVOKE ALL FROM demo", expected: false},

		// Edge cases
		{name: "empty query", query: "", expected: false},
		{name: "only whitespace", query: "   ", expected: false},
		{name: "only comment", query: "-- just a comment", expected: false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := isExplainableQuery(tc.query)
			assert.Equal(t, tc.expected, result, "query: %s", tc.query)
		})
	}
}

func TestScrapeTopQueriesCollectsOnlyWhenIntervalHasElapsed(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{}
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.CollectionInterval = 600 * time.Second
	db, _, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	assert.NoError(t, err)

	defer db.Close()

	factory := mockSimpleClientFactory{
		db: db,
	}

	settings := receivertest.NewNopSettings(metadata.Type)
	logger, err := zap.NewProduction()
	assert.NoError(t, err)
	settings.TelemetrySettings = component.TelemetrySettings{
		Logger: logger,
	}

	scraper, scraperErr := newPostgreSQLScraper(settings, cfg, factory, newCache(30), newTTLCache[string](1, time.Second))
	require.NoError(t, scraperErr)

	assert.True(t, scraper.lastExecutionTimestamp.IsZero(), "lastExecutionTimestamp should be zero before first collection")
	logs1, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
	assert.NotNil(t, logs1)
	assert.NoError(t, err)
	assert.False(t, scraper.lastExecutionTimestamp.IsZero(), "lastExecutionTimestamp won't be zero after first collection")

	collectionTime := scraper.lastExecutionTimestamp
	logs2, err := scraper.scrapeTopQuery(t.Context(), 31, 32, 33, time.Minute)
	assert.NotNil(t, logs2)
	assert.NoError(t, err)
	assert.Equal(t, collectionTime, scraper.lastExecutionTimestamp, "No new collection should happen until configured collection_interval")
}

func TestIsCollectionDue(t *testing.T) {
	collectionInterval := 20 * time.Second
	currentCollectionTime := time.Now()

	logger, err := zap.NewProduction()
	require.NoError(t, err)
	scrpr := postgreSQLScraper{
		// setting lastExecutionTimestamp to be past 'collectionInterval'
		lastExecutionTimestamp: currentCollectionTime.Add(-collectionInterval),
		logger:                 logger,
	}
	isCollectionDue := scrpr.isCollectionDue(currentCollectionTime, collectionInterval)
	assert.True(t, isCollectionDue, "lastExecutionTimestamp is older than collection_interval, so collection should be due.")

	scrpr.lastExecutionTimestamp = currentCollectionTime.Add(-10 * time.Second)
	isCollectionDue = scrpr.isCollectionDue(currentCollectionTime, collectionInterval)
	assert.False(t, isCollectionDue, "collection_interval is not yet reached since lastExecutionTimestamp, so collection is not due.")
}

func TestExplainQuery(t *testing.T) {
	testCases := []struct {
		name              string
		query             string
		preparedQuery     string // SQL sent to PREPARE; empty means query is already valid
		queryID           string
		normalizedQueryID string
		paramCount        int
		mockPlanResult    string
	}{
		{
			name:              "query with no parameters",
			query:             "SELECT * FROM users",
			queryID:           "12345",
			normalizedQueryID: "12345",
			paramCount:        0,
			mockPlanResult:    `[{"Plan":{"Node Type":"Seq Scan","Relation Name":"users"}}]`,
		},
		{
			name:              "query with single parameter",
			query:             "SELECT * FROM users WHERE id = $1",
			queryID:           "12346",
			normalizedQueryID: "12346",
			paramCount:        1,
			mockPlanResult:    `[{"Plan":{"Node Type":"Index Scan","Relation Name":"users"}}]`,
		},
		{
			name:              "query with multiple distinct parameters",
			query:             "SELECT * FROM orders WHERE user_id = $1 AND status = $2 AND created_at > $3",
			queryID:           "12347",
			normalizedQueryID: "12347",
			paramCount:        3,
			mockPlanResult:    `[{"Plan":{"Node Type":"Index Scan","Relation Name":"orders"}}]`,
		},
		{
			name:              "query with hyphenated queryID",
			query:             "SELECT * FROM products WHERE id = $1",
			queryID:           "abc-def-123",
			normalizedQueryID: "abc_def_123",
			paramCount:        1,
			mockPlanResult:    `[{"Plan":{"Node Type":"Index Scan","Relation Name":"products"}}]`,
		},
		{
			// Bug-fix regression: the old regex counted "$1" twice here (it appears twice in
			// the query text) and would have tried to bind 2 nulls against a 1-parameter
			// prepared statement. The real parameter count from pg_prepared_statements is 1.
			name:              "query with repeated placeholder",
			query:             "SELECT * FROM orders WHERE customer_id = $1 OR referred_by = $1",
			queryID:           "20001",
			normalizedQueryID: "20001",
			paramCount:        1,
			mockPlanResult:    `[{"Plan":{"Node Type":"Seq Scan","Relation Name":"orders"}}]`,
		},
		{
			// Bug-fix regression: the old regex matched "$123" inside the string literal and
			// would have tried to bind 1 null against a 0-parameter prepared statement.
			name:              "query with dollar-sign inside string literal",
			query:             "SELECT * FROM logs WHERE message = '$123'",
			queryID:           "20002",
			normalizedQueryID: "20002",
			paramCount:        0,
			mockPlanResult:    `[{"Plan":{"Node Type":"Seq Scan","Relation Name":"logs"}}]`,
		},
		{
			// Combines both bug modes in one query to prove the fix isn't order-dependent or
			// only catching one at a time: one real (repeated) parameter, plus a string
			// literal that looks like a second placeholder but isn't.
			name:              "query with repeated placeholder and a literal dollar-sign",
			query:             "SELECT * FROM orders WHERE customer_id = $1 OR referred_by = $1 AND note = '$99'",
			queryID:           "20003",
			normalizedQueryID: "20003",
			paramCount:        1,
			mockPlanResult:    `[{"Plan":{"Node Type":"Seq Scan","Relation Name":"orders"}}]`,
		},
		{
			// pg_stat_statements emits EXTRACT($n FROM ...), which is not valid SQL.
			// explainQuery must rewrite it before PREPARE; the mock fails if the
			// unrepaired text is sent.
			name:              "extract with parameter is repaired before PREPARE",
			query:             "SELECT * FROM orders WHERE EXTRACT($1 FROM order_date) = $2",
			preparedQuery:     "SELECT * FROM orders WHERE pg_catalog.extract($1, order_date) = $2",
			queryID:           "30001",
			normalizedQueryID: "30001",
			paramCount:        2,
			mockPlanResult:    `[{"Plan":{"Node Type":"Seq Scan","Relation Name":"orders"}}]`,
		},
		{
			name:              "typed interval literal is repaired before PREPARE",
			query:             "SELECT now() - interval $1",
			preparedQuery:     "SELECT now() - CAST($1 AS interval)",
			queryID:           "30002",
			normalizedQueryID: "30002",
			paramCount:        1,
			mockPlanResult:    `[{"Plan":{"Node Type":"Result"}}]`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()

			logger, err := zap.NewProduction()
			require.NoError(t, err)

			client := &postgreSQLClient{
				client:  db,
				closeFn: func() error { return nil },
			}

			prepareBody := tc.query
			if tc.preparedQuery != "" {
				prepareBody = tc.preparedQuery
			}
			expectedPrepareSQL := fmt.Sprintf(
				"/* otel-collector-ignore */ SET plan_cache_mode = force_generic_plan;PREPARE otel_%s AS %s;",
				tc.normalizedQueryID, prepareBody,
			)
			mock.ExpectQuery(expectedPrepareSQL).WillReturnRows(sqlmock.NewRows([]string{"result"}))

			expectedParamCountSQL := fmt.Sprintf(
				"/* otel-collector-ignore */ SELECT COALESCE(array_length(parameter_types, 1), 0) AS param_count FROM pg_prepared_statements WHERE name = 'otel_%s';",
				tc.normalizedQueryID,
			)
			mock.ExpectQuery(expectedParamCountSQL).WillReturnRows(
				sqlmock.NewRows([]string{"param_count"}).AddRow(fmt.Sprintf("%d", tc.paramCount)),
			)

			nullsString := ""
			if tc.paramCount > 0 {
				nulls := make([]string, tc.paramCount)
				for i := range nulls {
					nulls[i] = "null"
				}
				nullsString = "(" + strings.Join(nulls, ", ") + ")"
			}
			expectedExplainSQL := fmt.Sprintf("EXPLAIN(FORMAT JSON) EXECUTE otel_%s%s;", tc.normalizedQueryID, nullsString)
			mock.ExpectQuery(expectedExplainSQL).WillReturnRows(
				sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(tc.mockPlanResult),
			)

			// The prepared statement must always be deallocated afterwards,
			// otherwise it leaks server-side state on pooled connections.
			mock.ExpectExec(fmt.Sprintf("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_%s", tc.normalizedQueryID)).
				WillReturnResult(sqlmock.NewResult(0, 0))

			plan, err := client.explainQuery(t.Context(), tc.query, tc.queryID, "", logger)
			require.NoError(t, err)
			assert.Equal(t, tc.mockPlanResult, plan)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestExplainQueryLogsRepair(t *testing.T) {
	const repairMessage = "repaired normalized query before EXPLAIN"

	testCases := []struct {
		name          string
		query         string
		preparedQuery string
		paramCount    int
	}{
		{
			name:          "a repaired query logs the text before and after",
			query:         "SELECT * FROM orders WHERE EXTRACT($1 FROM order_date) = $2",
			preparedQuery: "SELECT * FROM orders WHERE pg_catalog.extract($1, order_date) = $2",
			paramCount:    2,
		},
		{
			// The log is only useful when it means a rewrite happened, so a query that
			// passes through untouched must not produce one.
			name:       "an unrepaired query logs nothing",
			query:      "SELECT * FROM orders WHERE order_date = $1",
			paramCount: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()

			core, logs := observer.New(zapcore.DebugLevel)
			client := &postgreSQLClient{
				client:  db,
				closeFn: func() error { return nil },
			}

			prepareBody := tc.query
			if tc.preparedQuery != "" {
				prepareBody = tc.preparedQuery
			}
			mock.ExpectQuery(fmt.Sprintf(
				"/* otel-collector-ignore */ SET plan_cache_mode = force_generic_plan;PREPARE otel_40001 AS %s;",
				prepareBody,
			)).WillReturnRows(sqlmock.NewRows([]string{"result"}))

			mock.ExpectQuery(
				"/* otel-collector-ignore */ SELECT COALESCE(array_length(parameter_types, 1), 0) AS param_count FROM pg_prepared_statements WHERE name = 'otel_40001';",
			).WillReturnRows(sqlmock.NewRows([]string{"param_count"}).AddRow(fmt.Sprintf("%d", tc.paramCount)))

			nulls := make([]string, tc.paramCount)
			for i := range nulls {
				nulls[i] = "null"
			}
			mock.ExpectQuery(fmt.Sprintf("EXPLAIN(FORMAT JSON) EXECUTE otel_40001(%s);", strings.Join(nulls, ", "))).
				WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow(`[{"Plan":{"Node Type":"Seq Scan"}}]`))

			mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_40001").
				WillReturnResult(sqlmock.NewResult(0, 0))

			_, err = client.explainQuery(t.Context(), tc.query, "40001", "", zap.New(core))
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())

			entries := logs.FilterMessage(repairMessage).All()
			if tc.preparedQuery == "" {
				assert.Empty(t, entries)
				return
			}
			require.Len(t, entries, 1)
			assert.Equal(t, zapcore.DebugLevel, entries[0].Level)
			assert.Equal(t, map[string]any{
				"queryID":         "40001",
				"normalizedQuery": tc.query,
				"preparedQuery":   tc.preparedQuery,
			}, entries[0].ContextMap())
		})
	}
}

func TestExplainQueryErrorStillCleansUp(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()

	core, logs := observer.New(zapcore.WarnLevel)
	client := &postgreSQLClient{
		client:  db,
		closeFn: func() error { return nil },
	}

	expectedPrepareSQL := "/* otel-collector-ignore */ SET plan_cache_mode = force_generic_plan;PREPARE otel_12345 AS SELECT * FROM users;"
	mock.ExpectQuery(expectedPrepareSQL).WillReturnError(errors.New("syntax error"))

	// Even though PREPARE itself failed, cleanup must still run: PostgreSQL's DEALLOCATE
	// has no IF EXISTS clause, and a failed PREPARE can still register partial server-side
	// state, so the receiver always attempts cleanup rather than checking first.
	mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_12345").
		WillReturnResult(sqlmock.NewResult(0, 0))

	_, err = client.explainQuery(t.Context(), "SELECT * FROM users", "12345", "", zap.New(core))
	require.ErrorContains(t, err, "preparing query plan: syntax error")
	assert.Empty(t, logs.All())
	require.NoError(t, mock.ExpectationsWereMet())
}

type failingDBClientFactory struct {
	mockSimpleClientFactory
	failDatabase       string
	failErr            error
	requestedDatabases []string
}

func (f *failingDBClientFactory) getClient(ctx context.Context, database string) (client, error) {
	f.requestedDatabases = append(f.requestedDatabases, database)
	if database == f.failDatabase {
		return nil, f.failErr
	}
	return f.mockSimpleClientFactory.getClient(ctx, database)
}

func TestCollectTopQueryLogsPlanFailureAsWarnWithoutQueryText(t *testing.T) {
	newTopQueryRow := func(database, totalExecTime string) *sqlmock.Rows {
		rows := sqlmock.NewRows(topQueryColumns)
		values := map[string]driver.Value{
			"datname":               database,
			"rolname":               "app",
			"userid":                "101",
			"query":                 "UPDATE secrets SET token = $1",
			queryidColumnName:       "42",
			totalExecTimeColumnName: totalExecTime,
		}
		row := make([]driver.Value, len(topQueryColumns))
		for i, col := range topQueryColumns {
			if v, ok := values[col]; ok {
				row[i] = v
			} else {
				row[i] = "10000"
			}
		}
		return rows.AddRow(row...)
	}

	t.Run("explain failure logs single warn without query text and caches failure", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
		cfg.TopQueryCollection.MaxRowsPerQuery = 3
		cfg.TopQueryCollection.TopNQuery = 3
		cfg.TopQueryCollection.MaxExplainEachInterval = 3

		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, db.Close()) })

		core, recorded := observer.New(zapcore.WarnLevel)
		settings := receivertest.NewNopSettings(metadata.Type)
		settings.Logger = zap.New(core)

		factory := &recordingClientFactory{mockSimpleClientFactory: mockSimpleClientFactory{db: db}}
		scraper, err := newTopQueryScraper(settings, cfg, factory)
		require.NoError(t, err)
		recorded.TakeAll()
		// Seed a baseline so the first scrape reports the statement.
		scraper.cache.Add("appdb\x00101\x0042", statementSnapshot{counters: statementCounters{}})

		mock.ExpectQuery(regexp.QuoteMeta(statStatementsCapabilitiesQuery)).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
		mock.ExpectQuery("LIMIT 3").WillReturnRows(newTopQueryRow("appdb", "10000"))
		mock.ExpectQuery(regexp.QuoteMeta("/* otel-collector-ignore */ SET plan_cache_mode = force_generic_plan;PREPARE otel_42 AS UPDATE secrets SET token = $1;")).
			WillReturnError(errors.New("permission denied for table secrets"))
		mock.ExpectExec(regexp.QuoteMeta("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_42")).
			WillReturnResult(sqlmock.NewResult(0, 0))

		_, err = scraper.scrapeTopQuery(t.Context(), cfg.TopQueryCollection.MaxRowsPerQuery, cfg.TopQueryCollection.TopNQuery, cfg.TopQueryCollection.MaxExplainEachInterval, 0)
		require.NoError(t, err)
		assert.Equal(t, []string{defaultPostgreSQLDatabase, "appdb"}, factory.requestedDatabases)

		entries := recorded.TakeAll()
		require.Len(t, entries, 1)
		assert.Equal(t, zapcore.WarnLevel, entries[0].Level)
		assert.Equal(t, "query plan unavailable", entries[0].Message)
		ctxMap := entries[0].ContextMap()
		assert.Equal(t, "42", ctxMap["query_id"])
		assert.Equal(t, "appdb", ctxMap["database"])
		assert.Contains(t, ctxMap["error"], "preparing query plan")
		assert.NotContains(t, ctxMap, "query")
		assert.NotContains(t, ctxMap, "preparedQuery")

		// Second scrape uses the cached empty plan instead of retrying EXPLAIN.
		factory.requestedDatabases = nil
		mock.ExpectQuery(regexp.QuoteMeta(statStatementsCapabilitiesQuery)).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
		mock.ExpectQuery("LIMIT 3").WillReturnRows(newTopQueryRow("appdb", "20000"))
		_, err = scraper.scrapeTopQuery(t.Context(), cfg.TopQueryCollection.MaxRowsPerQuery, cfg.TopQueryCollection.TopNQuery, cfg.TopQueryCollection.MaxExplainEachInterval, 0)
		require.NoError(t, err)
		assert.Equal(t, []string{defaultPostgreSQLDatabase}, factory.requestedDatabases)
		assert.Empty(t, recorded.TakeAll())

		require.NoError(t, mock.ExpectationsWereMet())
		mock.ExpectClose()
	})

	t.Run("client connection failure logs warn and caches failure", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
		cfg.TopQueryCollection.MaxRowsPerQuery = 3
		cfg.TopQueryCollection.TopNQuery = 3
		cfg.TopQueryCollection.MaxExplainEachInterval = 3

		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, db.Close()) })

		core, recorded := observer.New(zapcore.WarnLevel)
		settings := receivertest.NewNopSettings(metadata.Type)
		settings.Logger = zap.New(core)

		factory := &failingDBClientFactory{
			mockSimpleClientFactory: mockSimpleClientFactory{db: db},
			failDatabase:            "restricted_db",
			failErr:                 errors.New("permission denied for database restricted_db"),
		}
		scraper, err := newTopQueryScraper(settings, cfg, factory)
		require.NoError(t, err)
		recorded.TakeAll()
		// Seed a baseline so the first scrape reports the statement.
		scraper.cache.Add("restricted_db\x00101\x0042", statementSnapshot{counters: statementCounters{}})

		mock.ExpectQuery(regexp.QuoteMeta(statStatementsCapabilitiesQuery)).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
		mock.ExpectQuery("LIMIT 3").WillReturnRows(newTopQueryRow("restricted_db", "10000"))
		_, err = scraper.scrapeTopQuery(t.Context(), cfg.TopQueryCollection.MaxRowsPerQuery, cfg.TopQueryCollection.TopNQuery, cfg.TopQueryCollection.MaxExplainEachInterval, 0)
		require.NoError(t, err)
		assert.Equal(t, []string{defaultPostgreSQLDatabase, "restricted_db"}, factory.requestedDatabases)

		entries := recorded.TakeAll()
		require.Len(t, entries, 1)
		assert.Equal(t, zapcore.WarnLevel, entries[0].Level)
		assert.Equal(t, "query plan unavailable", entries[0].Message)
		ctxMap := entries[0].ContextMap()
		assert.Equal(t, "42", ctxMap["query_id"])
		assert.Equal(t, "restricted_db", ctxMap["database"])
		assert.Contains(t, ctxMap["error"], "permission denied for database restricted_db")
		assert.NotContains(t, ctxMap, "query")

		// Second scrape uses the cached empty plan instead of retrying getClient.
		factory.requestedDatabases = nil
		mock.ExpectQuery(regexp.QuoteMeta(statStatementsCapabilitiesQuery)).WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(false, false))
		mock.ExpectQuery("LIMIT 3").WillReturnRows(newTopQueryRow("restricted_db", "20000"))
		_, err = scraper.scrapeTopQuery(t.Context(), cfg.TopQueryCollection.MaxRowsPerQuery, cfg.TopQueryCollection.TopNQuery, cfg.TopQueryCollection.MaxExplainEachInterval, 0)
		require.NoError(t, err)
		assert.Equal(t, []string{defaultPostgreSQLDatabase}, factory.requestedDatabases)
		assert.Empty(t, recorded.TakeAll())

		require.NoError(t, mock.ExpectationsWereMet())
		mock.ExpectClose()
	})
}

func TestExplainQueryUsesContext(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()

	logger := zap.NewNop()
	client := &postgreSQLClient{
		client:  db,
		closeFn: func() error { return nil },
	}

	expectedPrepareSQL := "/* otel-collector-ignore */ SET plan_cache_mode = force_generic_plan;PREPARE otel_12345 AS SELECT * FROM users;"
	mock.ExpectQuery(expectedPrepareSQL).
		WillDelayFor(200 * time.Millisecond).
		WillReturnRows(sqlmock.NewRows([]string{"result"}))

	// Cleanup (DEALLOCATE PREPARE) must still run even though ctx expires
	// mid-query, otherwise the prepared statement leaks on pooled connections.
	mock.ExpectExec("/* otel-collector-ignore */ DEALLOCATE PREPARE otel_12345").
		WillReturnResult(sqlmock.NewResult(0, 0))

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	_, err = client.explainQuery(ctx, "SELECT * FROM users", "12345", "", logger)
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStart_VersionDetectionSuccess(t *testing.T) {
	factory := new(mockClientFactory)
	versionClient := new(mockClient)
	versionClient.On("Close").Return(nil)
	versionClient.On("getVersion").Return("14.5", nil)
	factory.On("getClient", mock.Anything, defaultPostgreSQLDatabase).Return(versionClient, nil)

	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))
	assert.Equal(t, "14.5", scraper.dbVersion)
	factory.AssertExpectations(t)
	versionClient.AssertExpectations(t)
}

func TestStart_VersionDetectionUsesConnectDatabase(t *testing.T) {
	factory := new(mockClientFactory)
	versionClient := new(mockClient)
	versionClient.On("Close").Return(nil)
	versionClient.On("getVersion").Return("16.4", nil)
	factory.On("getClient", mock.Anything, "monitoring").Return(versionClient, nil)

	cfg := createDefaultConfig().(*Config)
	cfg.ConnectDatabase = "monitoring"
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))
	assert.Equal(t, "16.4", scraper.dbVersion)
	factory.AssertNotCalled(t, "getClient", mock.Anything, defaultPostgreSQLDatabase)
	factory.AssertExpectations(t)
	versionClient.AssertExpectations(t)
}

func TestStart_VersionDetectionConnectFailure(t *testing.T) {
	factory := new(mockClientFactory)
	factory.On("getClient", mock.Anything, defaultPostgreSQLDatabase).
		Return((*mockClient)(nil), errors.New("connection refused"))

	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	core, logs := observer.New(zapcore.WarnLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	scraper, err := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))
	assert.Empty(t, scraper.dbVersion)
	assert.Equal(t, 1, logs.FilterMessage("failed to connect for version detection. db.system.version will not be set").Len())
}

func TestStart_VersionDetectionQueryFailure(t *testing.T) {
	factory := new(mockClientFactory)
	versionClient := new(mockClient)
	versionClient.On("Close").Return(nil)
	versionClient.On("getVersion").Return("", errors.New("query failed"))
	factory.On("getClient", mock.Anything, defaultPostgreSQLDatabase).Return(versionClient, nil)

	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	core, logs := observer.New(zapcore.WarnLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	scraper, err := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))
	assert.Empty(t, scraper.dbVersion)
	assert.Equal(t, 1, logs.FilterMessage("failed to detect PostgreSQL version. db.system.version will not be set").Len())
	factory.AssertExpectations(t)
	versionClient.AssertExpectations(t)
}

func TestSetServerResourceAttributes_VersionEmittedWhenEnabled(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	scraper := &postgreSQLScraper{
		config:    cfg,
		mb:        metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
		dbVersion: "17.2",
	}

	rb := scraper.mb.NewResourceBuilder()
	scraper.setServerResourceAttributes(rb)
	res := rb.Emit()

	version, ok := res.Attributes().Get("db.system.version")
	require.True(t, ok)
	assert.Equal(t, "17.2", version.Str())
}

func TestSetServerResourceAttributes_EmptyVersionOmitsAttribute(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	scraper := &postgreSQLScraper{
		config:    cfg,
		mb:        metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
		dbVersion: "",
	}

	rb := scraper.mb.NewResourceBuilder()
	scraper.setServerResourceAttributes(rb)
	res := rb.Emit()

	_, ok := res.Attributes().Get("db.system.version")
	assert.False(t, ok)
}

type (
	mockClientFactory       struct{ mock.Mock }
	mockClient              struct{ mock.Mock }
	mockSimpleClientFactory struct {
		db *sql.DB
	}
)

// explainQuery implements client.
func (*mockClient) explainQuery(context.Context, string, string, string, *zap.Logger) (string, error) {
	panic("unimplemented")
}

func (*mockClient) probeExplainFunction(context.Context, string) error {
	return nil
}

// getTopQuery implements client.
func (*mockClient) getTopQuery(context.Context, int64, []string, []string, []string, *zap.Logger) ([]map[string]any, time.Time, error) {
	panic("unimplemented")
}

// close implements postgreSQLClientFactory.
func (mockSimpleClientFactory) close() error {
	return nil
}

// setCredentialProvider implements postgreSQLClientFactory (no-op for the mock).
func (mockSimpleClientFactory) setCredentialProvider(dbauth.Provider) {}

// getClient implements postgreSQLClientFactory.
func (m mockSimpleClientFactory) getClient(context.Context, string) (client, error) {
	return &postgreSQLClient{
		client:  m.db,
		closeFn: m.close,
	}, nil
}

// recordingClientFactory records the databases passed to getClient.
type recordingClientFactory struct {
	mockSimpleClientFactory
	requestedDatabases []string
}

var _ postgreSQLClientFactory = (*recordingClientFactory)(nil)

func (m *recordingClientFactory) getClient(ctx context.Context, database string) (client, error) {
	m.requestedDatabases = append(m.requestedDatabases, database)
	return m.mockSimpleClientFactory.getClient(ctx, database)
}

// getQuerySamples implements client.
func (*mockClient) getQuerySamples(context.Context, int64, float64, []string, []string, []string, *zap.Logger) ([]map[string]any, float64, error) {
	panic("this should not be invoked")
}

var _ client = &mockClient{}

func (m *mockClient) Close() error {
	args := m.Called()
	return args.Error(0)
}

func (m *mockClient) getDatabaseStats(_ context.Context, databases []string) (map[databaseName]databaseStats, error) {
	args := m.Called(databases)
	return args.Get(0).(map[databaseName]databaseStats), args.Error(1)
}

func (m *mockClient) getDatabaseSessionStats(_ context.Context, databases []string) (map[databaseName]databaseSessionStats, error) {
	args := m.Called(databases)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(map[databaseName]databaseSessionStats), args.Error(1)
}

func (m *mockClient) getDatabaseConflicts(_ context.Context, databases []string) (map[databaseName]databaseConflictStats, error) {
	args := m.Called(databases)
	return args.Get(0).(map[databaseName]databaseConflictStats), args.Error(1)
}

func (m *mockClient) getExecutionTimeStats(_ context.Context, databases []string) (map[databaseName]float64, error) {
	args := m.Called(databases)
	return args.Get(0).(map[databaseName]float64), args.Error(1)
}

func (m *mockClient) getDatabaseLocks(ctx context.Context) ([]databaseLocks, error) {
	args := m.Called(ctx)
	return args.Get(0).([]databaseLocks), args.Error(1)
}

func (m *mockClient) getServerScopedLocks(ctx context.Context) ([]databaseLocks, error) {
	args := m.Called(ctx)
	return args.Get(0).([]databaseLocks), args.Error(1)
}

func (m *mockClient) getBackends(_ context.Context, databases []string, grouping backendGrouping) (map[databaseName][]backendStateCount, error) {
	args := m.Called(databases, grouping)
	return args.Get(0).(map[databaseName][]backendStateCount), args.Error(1)
}

func (m *mockClient) getDatabaseSize(_ context.Context, databases []string) (map[databaseName]int64, error) {
	args := m.Called(databases)
	return args.Get(0).(map[databaseName]int64), args.Error(1)
}

func (m *mockClient) getDatabaseTableMetrics(ctx context.Context, database string) (map[tableIdentifier]tableStats, error) {
	args := m.Called(ctx, database)
	return args.Get(0).(map[tableIdentifier]tableStats), args.Error(1)
}

func (m *mockClient) getBlocksReadByTable(ctx context.Context, database string) (map[tableIdentifier]tableIOStats, error) {
	args := m.Called(ctx, database)
	return args.Get(0).(map[tableIdentifier]tableIOStats), args.Error(1)
}

func (m *mockClient) getTableCount(ctx context.Context) (int64, error) {
	args := m.Called(ctx)
	return args.Get(0).(int64), args.Error(1)
}

func (m *mockClient) getIndexStats(ctx context.Context, database string) (map[indexIdentifer]indexStat, error) {
	args := m.Called(ctx, database)
	return args.Get(0).(map[indexIdentifer]indexStat), args.Error(1)
}

func (m *mockClient) getFunctionStats(ctx context.Context, database string) (map[functionIdentifer]functionStat, error) {
	args := m.Called(ctx, database)
	return args.Get(0).(map[functionIdentifer]functionStat), args.Error(1)
}

func (m *mockClient) getVectorSearchStats(ctx context.Context) ([]vectorSearchStat, error) {
	args := m.Called(ctx)
	return args.Get(0).([]vectorSearchStat), args.Error(1)
}

func (m *mockClient) getVectorInsertStats(ctx context.Context) ([]vectorInsertStat, error) {
	args := m.Called(ctx)
	return args.Get(0).([]vectorInsertStat), args.Error(1)
}

func (m *mockClient) getBGWriterStats(ctx context.Context) (*bgStat, error) {
	args := m.Called(ctx)
	return args.Get(0).(*bgStat), args.Error(1)
}

func (m *mockClient) getMaxConnections(ctx context.Context) (int64, error) {
	args := m.Called(ctx)
	return args.Get(0).(int64), args.Error(1)
}

func (m *mockClient) getLatestWalAgeSeconds(ctx context.Context) (int64, error) {
	args := m.Called(ctx)
	return args.Get(0).(int64), args.Error(1)
}

func (m *mockClient) getArchiverStats(ctx context.Context) (*archiverStats, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*archiverStats), args.Error(1)
}

func (m *mockClient) getReplicationStats(ctx context.Context) ([]replicationStats, error) {
	args := m.Called(ctx)
	return args.Get(0).([]replicationStats), args.Error(1)
}

func (m *mockClient) listDatabases(_ context.Context) ([]string, error) {
	args := m.Called()
	return args.Get(0).([]string), args.Error(1)
}

func (m *mockClient) getVersion(_ context.Context) (string, error) {
	args := m.Called()
	return args.String(0), args.Error(1)
}

func (m *mockClientFactory) getClient(ctx context.Context, database string) (client, error) {
	args := m.Called(ctx, database)
	return args.Get(0).(client), args.Error(1)
}

func (m *mockClientFactory) close() error {
	args := m.Called()
	return args.Error(0)
}

func (*mockClientFactory) setCredentialProvider(dbauth.Provider) {}

func (m *mockClientFactory) initMocks(databases []string) {
	m.initMocksWithConnectDatabase(databases, defaultPostgreSQLDatabase)
}

// initMocksWithConnectDatabase behaves like initMocks, but registers the
// cluster-wide ("list") client under connectDatabase instead of the
// defaultPostgreSQLDatabase constant, so tests can verify the receiver
// connects to a configured connect_database rather than a hardcoded value.
func (m *mockClientFactory) initMocksWithConnectDatabase(databases []string, connectDatabase string) {
	m.initMocksWithListClient(new(mockClient), databases, connectDatabase)
}

// initMocksWithListedDatabases behaves like initMocks, but listDatabases
// returns listed while the remaining mocks cover only databases, the ones the
// scraper is expected to collect after filtering.
func (m *mockClientFactory) initMocksWithListedDatabases(listed, databases []string) {
	listClient := new(mockClient)
	// Registered first so it wins over the listDatabases mock in initMocks.
	listClient.On("listDatabases").Return(listed, nil)
	m.initMocksWithListClient(listClient, databases, defaultPostgreSQLDatabase)
}

func (m *mockClientFactory) initMocksWithListClient(listClient *mockClient, databases []string, connectDatabase string) {
	listClient.initMocks(defaultPostgreSQLDatabase, "public", databases, 0)
	m.On("getClient", mock.Anything, connectDatabase).Return(listClient, nil)

	for index, db := range databases {
		client := new(mockClient)
		client.initMocks(db, "public", databases, index)
		m.On("getClient", mock.Anything, db).Return(client, nil)
	}
}

func (m *mockClient) initMocks(database, schema string, databases []string, index int) {
	m.On("Close").Return(nil)

	if database == defaultPostgreSQLDatabase {
		m.On("listDatabases").Return(databases, nil)

		dbStats := map[databaseName]databaseStats{}
		dbConflictStats := map[databaseName]databaseConflictStats{}
		dbSize := map[databaseName]int64{}
		backends := map[databaseName][]backendStateCount{}
		execDuration := map[databaseName]float64{}

		for idx, db := range databases {
			dbStats[databaseName(db)] = databaseStats{
				transactionCommitted: int64(idx + 1),
				transactionRollback:  int64(idx + 2),
				deadlocks:            int64(idx + 3),
				tempFiles:            int64(idx + 4),
				tupUpdated:           int64(idx + 5),
				tupReturned:          int64(idx + 6),
				tupFetched:           int64(idx + 7),
				tupInserted:          int64(idx + 8),
				tupDeleted:           int64(idx + 9),
				blksHit:              int64(idx + 10),
				blksRead:             int64(idx + 11),
				tempIo:               int64(idx + 12),
			}
			dbConflictStats[databaseName(db)] = databaseConflictStats{
				conflTablespace: int64(idx + 13),
				conflLock:       int64(idx + 14),
				conflSnapshot:   int64(idx + 15),
				conflBufferpin:  int64(idx + 16),
				conflDeadlock:   int64(idx + 17),
			}
			dbSize[databaseName(db)] = int64(idx + 4)
			backends[databaseName(db)] = []backendStateCount{
				{backendType: "client backend", state: "active", waitEventType: "none", count: int64(idx + 3)},
			}
			execDuration[databaseName(db)] = float64(idx+1) + 0.5
		}

		m.On("getDatabaseStats", databases).Return(dbStats, nil)
		m.On("getDatabaseConflicts", databases).Return(dbConflictStats, nil)
		m.On("getExecutionTimeStats", databases).Return(execDuration, nil)
		m.On("getDatabaseSize", databases).Return(dbSize, nil)
		m.On("getBackends", databases, mock.Anything).Return(backends, nil)
		m.On("getBGWriterStats", mock.Anything).Return(&bgStat{
			checkpointsReq:       1,
			checkpointsScheduled: 2,
			checkpointWriteTime:  3.12,
			checkpointSyncTime:   4.23,
			bgWrites:             5,
			bufferBackendWrites:  7,
			bufferFsyncWrites:    8,
			bufferCheckpoints:    9,
			buffersAllocated:     10,
			maxWritten:           11,
		}, nil)
		m.On("getMaxConnections", mock.Anything).Return(int64(100), nil)
		m.On("getLatestWalAgeSeconds", mock.Anything).Return(int64(3600), nil)
		m.On("getServerScopedLocks", mock.Anything).Return([]databaseLocks{
			{
				relation: "pg_database",
				mode:     "AccessShareLock",
				lockType: "relation",
				locks:    2,
			},
			{
				// Transaction ID targets belong to no database and no relation.
				relation: "",
				mode:     "ExclusiveLock",
				lockType: "transactionid",
				locks:    3,
			},
			{
				relation: "",
				mode:     "ExclusiveLock",
				lockType: "virtualxid",
				locks:    4,
			},
		}, nil)
		m.On("getReplicationStats", mock.Anything).Return([]replicationStats{
			{
				clientAddr:   "unix",
				pendingBytes: 1024,
				flushLagInt:  600,
				replayLagInt: 700,
				writeLagInt:  800,
				flushLag:     600.400,
				replayLag:    700.550,
				writeLag:     800.660,
			},
			{
				clientAddr:   "nulls",
				pendingBytes: -1,
				flushLagInt:  -1,
				replayLagInt: -1,
				writeLagInt:  -1,
				flushLag:     -1,
				replayLag:    -1,
				writeLag:     -1,
			},
		}, nil)
	} else {
		table1 := "table1"
		table2 := "table2"
		tableMetrics := map[tableIdentifier]tableStats{
			tableKey(database, schema, table1): {
				database:    database,
				schema:      schema,
				table:       table1,
				live:        int64(index + 7),
				dead:        int64(index + 8),
				inserts:     int64(index + 39),
				upd:         int64(index + 40),
				del:         int64(index + 41),
				hotUpd:      int64(index + 42),
				size:        int64(index + 43),
				vacuumCount: int64(index + 44),
				seqScans:    int64(index + 45),
			},
			tableKey(database, schema, table2): {
				database:    database,
				schema:      schema,
				table:       table2,
				live:        int64(index + 9),
				dead:        int64(index + 10),
				inserts:     int64(index + 43),
				upd:         int64(index + 44),
				del:         int64(index + 45),
				hotUpd:      int64(index + 46),
				size:        int64(index + 47),
				vacuumCount: int64(index + 48),
				seqScans:    int64(index + 49),
			},
		}

		blocksMetrics := map[tableIdentifier]tableIOStats{
			tableKey(database, schema, table1): {
				database:  database,
				schema:    schema,
				table:     table1,
				heapRead:  int64(index + 19),
				heapHit:   int64(index + 20),
				idxRead:   int64(index + 21),
				idxHit:    int64(index + 22),
				toastRead: int64(index + 23),
				toastHit:  int64(index + 24),
				tidxRead:  int64(index + 25),
				tidxHit:   int64(index + 26),
			},
			tableKey(database, schema, table2): {
				database:  database,
				schema:    schema,
				table:     table2,
				heapRead:  int64(index + 27),
				heapHit:   int64(index + 28),
				idxRead:   int64(index + 29),
				idxHit:    int64(index + 30),
				toastRead: int64(index + 31),
				toastHit:  int64(index + 32),
				tidxRead:  int64(index + 33),
				tidxHit:   int64(index + 34),
			},
		}

		m.On("getDatabaseTableMetrics", mock.Anything, database).Return(tableMetrics, nil)
		m.On("getBlocksReadByTable", mock.Anything, database).Return(blocksMetrics, nil)
		m.On("getTableCount", mock.Anything).Return(int64(len(tableMetrics)), nil)

		index1 := database + "_test1_pkey"
		index2 := database + "_test2_pkey"
		indexStats := map[indexIdentifer]indexStat{
			indexKey(database, schema, table1, index1): {
				database: database,
				schema:   schema,
				table:    table1,
				index:    index1,
				scans:    int64(index + 35),
				size:     int64(index + 36),
			},
			indexKey(index2, schema, table2, index2): {
				database: database,
				schema:   schema,
				table:    table2,
				index:    index2,
				scans:    int64(index + 37),
				size:     int64(index + 38),
			},
		}
		m.On("getIndexStats", mock.Anything, database).Return(indexStats, nil)

		function1 := "test_function1"
		function2 := "test_function2"
		functionStats := map[functionIdentifer]functionStat{
			functionKey(database, schema, function1): {
				database: database,
				schema:   schema,
				function: function1,
				calls:    int64(index + 50),
			},
			functionKey(database, schema, function2): {
				database: database,
				schema:   schema,
				function: function2,
				calls:    int64(index + 51),
			},
		}
		m.On("getFunctionStats", mock.Anything, database).Return(functionStats, nil)

		m.On("getDatabaseLocks", mock.Anything).Return([]databaseLocks{
			{
				relation: "pg_locks",
				mode:     "AccessShareLock",
				lockType: "relation",
				locks:    int64(index + 3600),
			},
			{
				relation: "pg_class",
				mode:     "AccessShareLock",
				lockType: "relation",
				locks:    int64(index + 5600),
			},
			{
				// Non-relation target owned by this database: no relation name.
				relation: "",
				mode:     "ExclusiveLock",
				lockType: "advisory",
				locks:    int64(index + 7600),
			},
		}, nil)

		vectorSearchStats := []vectorSearchStat{
			{
				distanceFunction: "cosine",
				calls:            int64(index + 60),
				totalExecTime:    float64(index) + 0.5,
				rowsReturned:     int64(index + 600),
			},
			{
				distanceFunction: "l2",
				calls:            int64(index + 61),
				totalExecTime:    float64(index) + 1.5,
				rowsReturned:     int64(index + 610),
			},
		}
		m.On("getVectorSearchStats", mock.Anything).Return(vectorSearchStats, nil)

		vectorInsertStats := []vectorInsertStat{
			{
				rows:          int64(index + 70),
				totalExecTime: float64(index) + 2.5,
			},
		}
		m.On("getVectorInsertStats", mock.Anything).Return(vectorInsertStats, nil)
	}
}

func TestScraperSkipsQueriesForDisabledMetrics(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocks([]string{"otel"})

	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"otel"}
	// rows/operations/table.size/table.vacuum.count/blocks_read/index.scans/index.size default to enabled; disable them for this test.
	cfg.MetricsBuilderConfig.Metrics.PostgresqlRows.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.PostgresqlOperations.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.PostgresqlTableSize.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.PostgresqlTableVacuumCount.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.PostgresqlBlocksRead.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.PostgresqlIndexScans.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.PostgresqlIndexSize.Enabled = false
	require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled)
	require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlFunctionCalls.Enabled)
	require.False(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled)
	// table.count stays enabled, now satisfied by the cheap getTableCount query.
	require.True(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlTableCount.Enabled)

	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	_, err = scraper.scrape(t.Context())
	require.NoError(t, err)

	listClientAny, clientErr := factory.getClient(t.Context(), defaultPostgreSQLDatabase)
	require.NoError(t, clientErr)
	listClient := listClientAny.(*mockClient)

	dbClientAny, clientErr := factory.getClient(t.Context(), "otel")
	require.NoError(t, clientErr)
	dbClient := dbClientAny.(*mockClient)

	// Queries with no remaining enabled consumer must not run.
	dbClient.AssertNumberOfCalls(t, "getTableCount", 1)
	dbClient.AssertNotCalled(t, "getDatabaseTableMetrics", mock.Anything, mock.Anything)
	dbClient.AssertNotCalled(t, "getBlocksReadByTable", mock.Anything, mock.Anything)
	dbClient.AssertNotCalled(t, "getIndexStats", mock.Anything, mock.Anything)
	dbClient.AssertNotCalled(t, "getFunctionStats", mock.Anything, mock.Anything)
	dbClient.AssertNotCalled(t, "getDatabaseLocks", mock.Anything)
	listClient.AssertNotCalled(t, "getSharedRelationLocks", mock.Anything)
}

func TestScraperRunsQueriesWhenAnyFedMetricIsEnabled(t *testing.T) {
	factory := new(mockClientFactory)
	factory.initMocks([]string{"otel"})

	cfg := createDefaultConfig().(*Config)
	cfg.Databases = []string{"otel"}
	// Disable one of the two metrics fed by getIndexStats; the other stays enabled.
	cfg.MetricsBuilderConfig.Metrics.PostgresqlIndexScans.Enabled = false
	require.True(t, cfg.MetricsBuilderConfig.Metrics.PostgresqlIndexSize.Enabled)

	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	_, err = scraper.scrape(t.Context())
	require.NoError(t, err)

	dbClientAny, clientErr := factory.getClient(t.Context(), "otel")
	require.NoError(t, clientErr)
	dbClient := dbClientAny.(*mockClient)

	dbClient.AssertNumberOfCalls(t, "getIndexStats", 1)
}

// TestScraperSkipsServerWideQueriesForDisabledMetrics verifies the once-per-scrape (not once-per-database) queries are also skipped when disabled.
func TestScraperSkipsServerWideQueriesForDisabledMetrics(t *testing.T) {
	tests := []struct {
		name           string
		disableMetrics func(*Config)
		mockMethod     string
	}{
		{
			name:           "getBackends skipped when postgresql.backends disabled",
			disableMetrics: func(cfg *Config) { cfg.MetricsBuilderConfig.Metrics.PostgresqlBackends.Enabled = false },
			mockMethod:     "getBackends",
		},
		{
			name:           "getDatabaseSize skipped when postgresql.db_size disabled",
			disableMetrics: func(cfg *Config) { cfg.MetricsBuilderConfig.Metrics.PostgresqlDbSize.Enabled = false },
			mockMethod:     "getDatabaseSize",
		},
		{
			name: "getDatabaseStats skipped when all 11 metrics it feeds are disabled",
			disableMetrics: func(cfg *Config) {
				cfg.MetricsBuilderConfig.Metrics.PostgresqlCommits.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlRollbacks.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = false
			},
			mockMethod: "getDatabaseStats",
		},
		{
			name: "getBGWriterStats skipped when all 5 bgwriter metrics are disabled",
			disableMetrics: func(cfg *Config) {
				cfg.MetricsBuilderConfig.Metrics.PostgresqlBgwriterBuffersAllocated.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlBgwriterBuffersWrites.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlBgwriterCheckpointCount.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlBgwriterDuration.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlBgwriterMaxwritten.Enabled = false
			},
			mockMethod: "getBGWriterStats",
		},
		{
			name:           "getMaxConnections skipped when postgresql.connection.max disabled",
			disableMetrics: func(cfg *Config) { cfg.MetricsBuilderConfig.Metrics.PostgresqlConnectionMax.Enabled = false },
			mockMethod:     "getMaxConnections",
		},
		{
			name: "getReplicationStats skipped when data_delay and both wal lag metrics are disabled",
			disableMetrics: func(cfg *Config) {
				cfg.MetricsBuilderConfig.Metrics.PostgresqlReplicationDataDelay.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled = false
				cfg.MetricsBuilderConfig.Metrics.PostgresqlWalLag.Enabled = false
			},
			mockMethod: "getReplicationStats",
		},
		{
			name:           "getLatestWalAgeSeconds skipped when postgresql.wal.age disabled",
			disableMetrics: func(cfg *Config) { cfg.MetricsBuilderConfig.Metrics.PostgresqlWalAge.Enabled = false },
			mockMethod:     "getLatestWalAgeSeconds",
		},
		{
			name:           "getDatabaseSessionStats skipped when session and checksum metrics are disabled",
			disableMetrics: func(_ *Config) {},
			mockMethod:     "getDatabaseSessionStats",
		},
		{
			name:           "getArchiverStats skipped when archiver metrics are disabled",
			disableMetrics: func(_ *Config) {},
			mockMethod:     "getArchiverStats",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			factory := new(mockClientFactory)
			factory.initMocks([]string{"otel"})

			cfg := createDefaultConfig().(*Config)
			cfg.Databases = []string{"otel"}
			tc.disableMetrics(cfg)

			scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
			require.NoError(t, err)

			_, err = scraper.scrape(t.Context())
			require.NoError(t, err)

			listClientAny, clientErr := factory.getClient(t.Context(), defaultPostgreSQLDatabase)
			require.NoError(t, clientErr)
			listClient := listClientAny.(*mockClient)

			// AssertNotCalled also matches arguments, so count calls by name instead.
			listClient.AssertNumberOfCalls(t, tc.mockMethod, 0)
		})
	}
}

func TestCollectDatabaseLocksError(t *testing.T) {
	c := new(mockClient)
	c.On("getDatabaseLocks", mock.Anything).Return([]databaseLocks(nil), errors.New("some error"))
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	// Disabled by default; enable it so the query actually runs.
	cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)
	var errs errsMux
	scraper.collectDatabaseLocks(t.Context(), pcommon.NewTimestampFromTime(time.Now()), c, "otel", &errs)
	require.Error(t, errs.combine())
}

func TestCollectTablesSkipsUnavailableSize(t *testing.T) {
	c := new(mockClient)
	c.On("getBlocksReadByTable", mock.Anything, "otel").Return(map[tableIdentifier]tableIOStats{}, nil)
	c.On("getDatabaseTableMetrics", mock.Anything, "otel").Return(map[tableIdentifier]tableStats{
		tableKey("otel", "public", "kept"):    {database: "otel", schema: "public", table: "kept", live: 10, size: 8192},
		tableKey("otel", "public", "dropped"): {database: "otel", schema: "public", table: "dropped", live: 11, size: -1},
	}, nil)

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = true
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	var errs errsMux
	numTables := scraper.collectTables(t.Context(), pcommon.NewTimestampFromTime(time.Now()), c, "otel", &errs)
	require.NoError(t, errs.combine())
	assert.Equal(t, int64(2), numTables)

	counts := dataPointCounts(scraper.mb.Emit())
	assert.Equal(t, 1, counts["postgresql.table.size"], "the dropped table must not report a size")
	assert.Equal(t, 4, counts["postgresql.rows"], "both tables keep their live and dead row counts")
	assert.Equal(t, 8, counts["postgresql.operations"])
	assert.Equal(t, 2, counts["postgresql.table.vacuum.count"])
	assert.Equal(t, 2, counts["postgresql.sequential_scans"])
}

func TestCollectIndexesSkipsUnavailableSize(t *testing.T) {
	c := new(mockClient)
	c.On("getIndexStats", mock.Anything, "otel").Return(map[indexIdentifer]indexStat{
		indexKey("otel", "public", "t", "kept_idx"):    {database: "otel", schema: "public", table: "t", index: "kept_idx", size: 16384, scans: 9},
		indexKey("otel", "public", "t", "dropped_idx"): {database: "otel", schema: "public", table: "t", index: "dropped_idx", size: -1, scans: 3},
	}, nil)

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	var errs errsMux
	scraper.collectIndexes(t.Context(), pcommon.NewTimestampFromTime(time.Now()), c, "otel", &errs)
	require.NoError(t, errs.combine())

	counts := dataPointCounts(scraper.mb.Emit())
	assert.Equal(t, 1, counts["postgresql.index.size"], "the dropped index must not report a size")
	assert.Equal(t, 2, counts["postgresql.index.scans"], "both indexes keep their scan count")
}

func TestCollectIndexesKeepsRowsReadBeforeError(t *testing.T) {
	c := new(mockClient)
	c.On("getIndexStats", mock.Anything, "otel").Return(map[indexIdentifer]indexStat{
		indexKey("otel", "public", "t", "idx_1"): {database: "otel", schema: "public", table: "t", index: "idx_1", size: 16384, scans: 1},
		indexKey("otel", "public", "t", "idx_2"): {database: "otel", schema: "public", table: "t", index: "idx_2", size: 16384, scans: 2},
	}, errors.New("connection reset by peer"))

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	var errs errsMux
	scraper.collectIndexes(t.Context(), pcommon.NewTimestampFromTime(time.Now()), c, "otel", &errs)
	require.ErrorContains(t, errs.combine(), "connection reset by peer")
	require.True(t, scrapererror.IsPartialScrapeError(errs.combine()))

	counts := dataPointCounts(scraper.mb.Emit())
	assert.Equal(t, 2, counts["postgresql.index.scans"], "indexes read before the error are still reported")
	assert.Equal(t, 2, counts["postgresql.index.size"])
}

func dataPointCounts(md pmetric.Metrics) map[string]int {
	counts := map[string]int{}
	for _, rm := range md.ResourceMetrics().All() {
		for _, sm := range rm.ScopeMetrics().All() {
			for _, m := range sm.Metrics().All() {
				switch m.Type() {
				case pmetric.MetricTypeSum:
					counts[m.Name()] += m.Sum().DataPoints().Len()
				case pmetric.MetricTypeGauge:
					counts[m.Name()] += m.Gauge().DataPoints().Len()
				default:
					// The receiver only emits sums and gauges.
				}
			}
		}
	}
	return counts
}

func TestCollectServerScopedLocksError(t *testing.T) {
	c := new(mockClient)
	c.On("getServerScopedLocks", mock.Anything).Return([]databaseLocks(nil), errors.New("some error"))
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	// Disabled by default; enable it so the query actually runs.
	cfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)
	var errs errsMux
	scraper.collectServerScopedLocks(t.Context(), pcommon.NewTimestampFromTime(time.Now()), c, &errs)
	require.Error(t, errs.combine())
}

// queryGuard maps one *MetricsEnabled guard method (scraper.go) to the
// MetricsConfig fields it checks. guard is called directly, not looked up by
// name, since reflect.Value.MethodByName can't see unexported methods.
type queryGuard struct {
	name   string
	guard  func(*postgreSQLScraper) bool
	fields []string
}

var queryGuards = []queryGuard{
	{"backendsMetricsEnabled", (*postgreSQLScraper).backendsMetricsEnabled, []string{"PostgresqlBackends"}},
	{"dbSizeMetricsEnabled", (*postgreSQLScraper).dbSizeMetricsEnabled, []string{"PostgresqlDbSize"}},
	{"databaseConflictsMetricsEnabled", (*postgreSQLScraper).databaseConflictsMetricsEnabled, []string{"PostgresqlQueryConflicts"}},
	{"executionTimeMetricsEnabled", (*postgreSQLScraper).executionTimeMetricsEnabled, []string{"PostgresqlQueryExecutionTime"}},
	{"blocksReadMetricsEnabled", (*postgreSQLScraper).blocksReadMetricsEnabled, []string{"PostgresqlBlocksRead"}},
	{"indexMetricsEnabled", (*postgreSQLScraper).indexMetricsEnabled, []string{"PostgresqlIndexScans", "PostgresqlIndexSize"}},
	{"functionCallsMetricsEnabled", (*postgreSQLScraper).functionCallsMetricsEnabled, []string{"PostgresqlFunctionCalls"}},
	{"databaseLocksMetricsEnabled", (*postgreSQLScraper).databaseLocksMetricsEnabled, []string{"PostgresqlDatabaseLocks"}},
	{"maxConnectionsMetricsEnabled", (*postgreSQLScraper).maxConnectionsMetricsEnabled, []string{"PostgresqlConnectionMax"}},
	{"walAgeMetricsEnabled", (*postgreSQLScraper).walAgeMetricsEnabled, []string{"PostgresqlWalAge"}},
	{"sessionStatsMetricsEnabled", (*postgreSQLScraper).sessionStatsMetricsEnabled, []string{
		"PostgresqlSessionCount", "PostgresqlSessionTerminated", "PostgresqlSessionTime",
		"PostgresqlSessionActiveTime", "PostgresqlSessionIdleInTransactionTime", "PostgresqlChecksumFailures",
	}},
	{"archiverMetricsEnabled", (*postgreSQLScraper).archiverMetricsEnabled, []string{"PostgresqlArchiverArchived", "PostgresqlArchiverFailed"}},
	{"databaseStatsMetricsEnabled", (*postgreSQLScraper).databaseStatsMetricsEnabled, []string{
		"PostgresqlCommits", "PostgresqlRollbacks", "PostgresqlDeadlocks",
		"PostgresqlTempFiles", "PostgresqlTempIo", "PostgresqlTupUpdated",
		"PostgresqlTupReturned", "PostgresqlTupFetched", "PostgresqlTupInserted",
		"PostgresqlTupDeleted", "PostgresqlBlksHit", "PostgresqlBlksRead",
	}},
	{"tableCountMetricsEnabled", (*postgreSQLScraper).tableCountMetricsEnabled, []string{"PostgresqlTableCount"}},
	{"perTableFieldsMetricsEnabled", (*postgreSQLScraper).perTableFieldsMetricsEnabled, []string{
		"PostgresqlRows", "PostgresqlOperations", "PostgresqlTableSize",
		"PostgresqlTableVacuumCount", "PostgresqlSequentialScans",
	}},
	{"vectorSearchMetricsEnabled", (*postgreSQLScraper).vectorSearchMetricsEnabled, []string{
		"PostgresqlVectorSearchCalls", "PostgresqlVectorSearchDuration", "PostgresqlVectorSearchRowsReturned",
	}},
	{"vectorInsertMetricsEnabled", (*postgreSQLScraper).vectorInsertMetricsEnabled, []string{
		"PostgresqlVectorInsertRows", "PostgresqlVectorInsertDuration",
	}},
	{"bgWriterMetricsEnabled", (*postgreSQLScraper).bgWriterMetricsEnabled, []string{
		"PostgresqlBgwriterBuffersAllocated", "PostgresqlBgwriterBuffersWrites",
		"PostgresqlBgwriterCheckpointCount", "PostgresqlBgwriterDuration", "PostgresqlBgwriterMaxwritten",
	}},
	{"replicationMetricsEnabled", (*postgreSQLScraper).replicationMetricsEnabled, []string{
		"PostgresqlReplicationDataDelay", "PostgresqlWalDelay", "PostgresqlWalLag",
	}},
}

// notQueryGated lists MetricsConfig fields with no skippable query to guard.
var notQueryGated = map[string]string{
	"PostgresqlDatabaseCount": "recordDatabase computes it from len(databases), no separate query to skip",
}

// TestQueryGuardsCoverEveryMetric guards against a metric being wired into a
// query's data path without being added to that query's guard: enabling only
// one metric at a time (all others disabled) and asserting its guard returns
// true catches that, where tests that just disable-one-of-many wouldn't.
func TestQueryGuardsCoverEveryMetric(t *testing.T) {
	allFields := reflect.VisibleFields(reflect.TypeFor[metadata.MetricsConfig]())

	seen := map[string]queryGuard{} // field name -> owning guard, to catch duplicates across guards
	for _, qg := range queryGuards {
		for _, f := range qg.fields {
			if prior, ok := seen[f]; ok {
				t.Fatalf("metric field %q is listed under both %q and %q in queryGuards — a metric belongs to exactly one query/guard", f, prior.name, qg.name)
			}
			seen[f] = qg
		}
	}

	for _, sf := range allFields {
		fieldName := sf.Name
		if reason, ok := notQueryGated[fieldName]; ok {
			t.Logf("skipping %s: not query-gated (%s)", fieldName, reason)
			continue
		}

		qg, ok := seen[fieldName]
		if !ok {
			t.Fatalf(
				"metric field %q on metadata.MetricsConfig has no entry in queryGuards and is not listed in "+
					"notQueryGated in scraper_test.go. If this metric is newly added: find the query guard method "+
					"in scraper.go that should skip its feeding query when nothing consumes it (or add a new one), "+
					"add this field's Enabled check to that guard's || chain, and add the field name here under "+
					"the right entry in queryGuards. If this metric's data is never gated by a skippable query, "+
					"add it to notQueryGated instead with a one-line reason.",
				fieldName,
			)
		}

		t.Run(fieldName, func(t *testing.T) {
			cfg := allMetricsDisabledConfig()
			enableMetricField(cfg, fieldName)

			scraper := &postgreSQLScraper{config: cfg}
			enabled := qg.guard(scraper)

			require.True(
				t, enabled,
				"enabling only %s left %s() returning false — %s's Enabled check is missing from that guard's "+
					"|| chain in scraper.go, so its feeding query would be skipped even when this metric alone is enabled",
				fieldName, qg.name, fieldName,
			)
		})
	}
}

func allMetricsDisabledConfig() *Config {
	cfg := createDefaultConfig().(*Config)
	v := reflect.ValueOf(&cfg.MetricsBuilderConfig.Metrics).Elem()
	for _, fieldValue := range v.Fields() {
		enabledField := fieldValue.FieldByName("Enabled")
		if enabledField.IsValid() && enabledField.CanSet() {
			enabledField.SetBool(false)
		}
	}
	return cfg
}

func enableMetricField(cfg *Config, fieldName string) {
	v := reflect.ValueOf(&cfg.MetricsBuilderConfig.Metrics).Elem()
	f := v.FieldByName(fieldName)
	if !f.IsValid() {
		panic(fmt.Sprintf("enableMetricField: no such MetricsConfig field %q", fieldName))
	}
	enabledField := f.FieldByName("Enabled")
	if !enabledField.IsValid() || !enabledField.CanSet() {
		panic(fmt.Sprintf("enableMetricField: field %q has no settable Enabled bool", fieldName))
	}
	enabledField.SetBool(true)
}

func TestGetInstanceId(t *testing.T) {
	localhostName, _ := os.Hostname()

	instanceString := "example.com:5432"
	instanceID := getInstanceID(instanceString, zap.NewNop())
	assert.Equal(t, "example.com:5432", instanceID)

	localHostStringUppercase := "Localhost:5432"
	localInstanceID := getInstanceID(localHostStringUppercase, zap.NewNop())
	assert.NotNil(t, localInstanceID)
	assert.Equal(t, localhostName+":5432", localInstanceID)

	localHostString := "127.0.0.1:5432"
	localInstanceID = getInstanceID(localHostString, zap.NewNop())
	assert.NotNil(t, localInstanceID)
	assert.Equal(t, localhostName+":5432", localInstanceID)

	localHostStringIPV6 := "[::1]:5432"
	localInstanceID = getInstanceID(localHostStringIPV6, zap.NewNop())
	assert.NotNil(t, localInstanceID)
	assert.Equal(t, localhostName+":5432", localInstanceID)

	hostNameErrorSample := ""
	localInstanceID = getInstanceID(hostNameErrorSample, zap.NewNop())
	assert.NotNil(t, localInstanceID)
	assert.Equal(t, "unknown:5432", localInstanceID)
}

func TestResolveServiceInstanceSeed(t *testing.T) {
	hostname, err := os.Hostname()
	require.NoError(t, err)
	localEndpoint := net.JoinHostPort(hostname, "5432")

	tests := []struct {
		name     string
		endpoint string
		expected string
	}{
		{
			name:     "hostname",
			endpoint: "db.example.com:5432",
			expected: "db.example.com:5432",
		},
		{
			name:     "IPv6",
			endpoint: "[2001:db8::1]:5432",
			expected: "[2001:db8::1]:5432",
		},
		{
			name:     "localhost",
			endpoint: "localhost:5432",
			expected: localEndpoint,
		},
		{
			name:     "case-insensitive localhost",
			endpoint: "Localhost:5432",
			expected: localEndpoint,
		},
		{
			name:     "IPv4 loopback",
			endpoint: "127.0.0.1:5432",
			expected: localEndpoint,
		},
		{
			name:     "IPv6 loopback",
			endpoint: "[::1]:5432",
			expected: localEndpoint,
		},
		{
			name:     "invalid endpoint",
			endpoint: "localhost",
			expected: "localhost",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.AddrConfig.Endpoint = tt.endpoint
			assert.Equal(t, tt.expected, resolveServiceInstanceSeed(cfg, zap.NewNop()))
		})
	}
}

func TestResolveUnixServiceInstanceSeed(t *testing.T) {
	hostname, err := os.Hostname()
	require.NoError(t, err)
	unixSeed := func(endpoint string) string {
		cfg := createDefaultConfig().(*Config)
		cfg.AddrConfig.Endpoint = endpoint
		cfg.AddrConfig.Transport = confignet.TransportTypeUnix
		return resolveServiceInstanceSeed(cfg, zap.NewNop())
	}

	seed := unixSeed("var/run/postgresql:5432")
	assert.Equal(t, strings.Join([]string{"unix", hostname, "/var/run/postgresql/.s.PGSQL.5432"}, "\x00"), seed)
	assert.Equal(t, seed, unixSeed("/var/run/postgresql:5432"))
	assert.NotEqual(t, seed, unixSeed("var/lib/postgresql:5432"))
	assert.NotEqual(t, seed, unixSeed("var/run/postgresql:5433"))
	assert.Equal(t, strings.Join([]string{"unix", hostname, "var/run/postgresql"}, "\x00"), unixSeed("var/run/postgresql"))

	tcpConfig := createDefaultConfig().(*Config)
	tcpConfig.AddrConfig.Endpoint = "var/run/postgresql:5432"
	assert.NotEqual(t, seed, resolveServiceInstanceSeed(tcpConfig, zap.NewNop()))
}

func TestNewPostgreSQLScraperSemconvServiceInstanceID(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate, true)()

	hostname, err := os.Hostname()
	require.NoError(t, err)
	cfg := createDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "[::1]:5432"
	scraper, err := newPostgreSQLScraper(
		receivertest.NewNopSettings(metadata.Type),
		cfg,
		newDefaultClientFactory(cfg),
		newCache(1),
		newTTLCache[string](1, time.Second),
	)
	require.NoError(t, err)

	seed := net.JoinHostPort(hostname, "5432")
	expected := newServiceInstanceID(seed)
	assert.Equal(t, expected, scraper.serviceInstanceID)
}

func TestNewPostgreSQLScraperSemconvUnixServiceInstanceID(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate, true)()

	hostname, err := os.Hostname()
	require.NoError(t, err)
	cfg := createDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "var/run/postgresql:5432"
	cfg.AddrConfig.Transport = confignet.TransportTypeUnix
	scraper, err := newPostgreSQLScraper(
		receivertest.NewNopSettings(metadata.Type),
		cfg,
		newDefaultClientFactory(cfg),
		newCache(1),
		newTTLCache[string](1, time.Second),
	)
	require.NoError(t, err)

	seed := strings.Join([]string{"unix", hostname, "/var/run/postgresql/.s.PGSQL.5432"}, "\x00")
	expected := newServiceInstanceID(seed)
	assert.Equal(t, expected, scraper.serviceInstanceID)
}

func TestSetupSemconvResourceBuilder(t *testing.T) {
	hostname, err := os.Hostname()
	require.NoError(t, err)

	cfg := createDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "127.0.0.1:5432"
	serviceInstanceID := newServiceInstanceID("collector-host:5432")
	scraper := &postgreSQLScraper{
		logger:            zap.NewNop(),
		config:            cfg,
		mb:                metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
		serviceInstanceID: serviceInstanceID,
		serverEndpoint:    newServerEndpoint(cfg, zap.NewNop()),
		useOTelSemconv:    true,
	}

	rb := scraper.mb.NewResourceBuilder()
	scraper.setupSemconvResourceBuilder(rb)
	res := rb.Emit()

	serverHost, ok := res.Attributes().Get("server.address")
	require.True(t, ok)
	assert.Equal(t, hostname, serverHost.Str())

	serverPort, ok := res.Attributes().Get("server.port")
	require.True(t, ok)
	assert.Equal(t, int64(5432), serverPort.Int())

	instanceID, ok := res.Attributes().Get("service.instance.id")
	require.True(t, ok)
	assert.Equal(t, serviceInstanceID, instanceID.Str())
	_, err = uuid.Parse(instanceID.Str())
	require.NoError(t, err)

	rb2 := scraper.mb.NewResourceBuilder()
	scraper.setupSemconvResourceBuilder(rb2)
	res2 := rb2.Emit()
	uuid2, _ := res2.Attributes().Get("service.instance.id")
	assert.Equal(t, instanceID.Str(), uuid2.Str())

	_, hasServiceName := res.Attributes().Get("service.name")
	assert.False(t, hasServiceName)
}

func TestServerEndpointAttributes(t *testing.T) {
	hostname, err := os.Hostname()
	require.NoError(t, err)

	tests := []struct {
		name            string
		endpoint        string
		transport       confignet.TransportType
		expectedAddress string
		expectedPort    int64
		wantErr         bool
	}{
		{
			name:            "hostname",
			endpoint:        "db.example.com:5432",
			transport:       confignet.TransportTypeTCP,
			expectedAddress: "db.example.com",
			expectedPort:    5432,
		},
		{
			name:            "loopback IPv4",
			endpoint:        "127.0.0.1:5433",
			transport:       confignet.TransportTypeTCP,
			expectedAddress: hostname,
			expectedPort:    5433,
		},
		{
			name:            "loopback IPv6",
			endpoint:        "[::1]:5432",
			transport:       confignet.TransportTypeTCP,
			expectedAddress: hostname,
			expectedPort:    5432,
		},
		{
			name:            "localhost",
			endpoint:        "localhost:5432",
			transport:       confignet.TransportTypeTCP,
			expectedAddress: hostname,
			expectedPort:    5432,
		},
		{
			name:            "case-insensitive localhost",
			endpoint:        "Localhost:5432",
			transport:       confignet.TransportTypeTCP,
			expectedAddress: hostname,
			expectedPort:    5432,
		},
		{
			name:            "IPv6",
			endpoint:        "[2001:db8::1]:5434",
			transport:       confignet.TransportTypeTCP,
			expectedAddress: "2001:db8::1",
			expectedPort:    5434,
		},
		{
			name:            "Unix socket",
			endpoint:        "var/run/postgresql:5435",
			transport:       confignet.TransportTypeUnix,
			expectedAddress: "/var/run/postgresql/.s.PGSQL.5435",
			expectedPort:    5435,
		},
		{
			name:            "Unix socket keeps a loopback-looking path",
			endpoint:        "localhost:5432",
			transport:       confignet.TransportTypeUnix,
			expectedAddress: "/localhost/.s.PGSQL.5432",
			expectedPort:    5432,
		},
		{
			name:      "invalid endpoint",
			endpoint:  "localhost",
			transport: confignet.TransportTypeTCP,
			wantErr:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.AddrConfig.Endpoint = tt.endpoint
			cfg.AddrConfig.Transport = tt.transport
			address, port, err := serverEndpointAttributes(cfg, zap.NewNop())
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expectedAddress, address)
			assert.Equal(t, tt.expectedPort, port)
		})
	}
}

// TestServerAddressAgreesWithServiceInstanceSeed guards against server.address and
// service.instance.id resolving the same endpoint differently, which would leave a
// single resource naming two different machines.
func TestServerAddressAgreesWithServiceInstanceSeed(t *testing.T) {
	endpoints := []string{
		"localhost:5432",
		"Localhost:5432",
		"127.0.0.1:5432",
		"[::1]:5432",
		"db.example.com:5432",
		"[2001:db8::1]:5432",
	}

	for _, endpoint := range endpoints {
		t.Run(endpoint, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.AddrConfig.Endpoint = endpoint

			address, _, err := serverEndpointAttributes(cfg, zap.NewNop())
			require.NoError(t, err)

			seedHost, _, err := net.SplitHostPort(resolveServiceInstanceSeed(cfg, zap.NewNop()))
			require.NoError(t, err)

			assert.Equal(t, seedHost, address)
		})
	}
}

func TestSetupLegacyResourceBuilder(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	scraper := &postgreSQLScraper{
		logger:            zap.NewNop(),
		config:            cfg,
		mb:                metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
		serviceInstanceID: "localhost:5432",
		serverEndpoint:    newServerEndpoint(cfg, zap.NewNop()),
		useOTelSemconv:    false,
	}

	rb := scraper.mb.NewResourceBuilder()
	scraper.setupLegacyResourceBuilder(rb, "mydb", "myschema", "mytable", "myindex")
	res := rb.Emit()

	instanceID, ok := res.Attributes().Get("service.instance.id")
	require.True(t, ok)
	assert.Equal(t, "localhost:5432", instanceID.Str())

	dbName, ok := res.Attributes().Get("postgresql.database.name")
	require.True(t, ok)
	assert.Equal(t, "mydb", dbName.Str())

	schemaName, ok := res.Attributes().Get("postgresql.schema.name")
	require.True(t, ok)
	assert.Equal(t, "myschema", schemaName.Str())

	tableName, ok := res.Attributes().Get("postgresql.table.name")
	require.True(t, ok)
	assert.Equal(t, "mytable", tableName.Str())

	indexName, ok := res.Attributes().Get("postgresql.index.name")
	require.True(t, ok)
	assert.Equal(t, "myindex", indexName.Str())

	hostname, err := os.Hostname()
	require.NoError(t, err)

	serverAddress, ok := res.Attributes().Get("server.address")
	require.True(t, ok)
	assert.Equal(t, hostname, serverAddress.Str())

	serverPort, ok := res.Attributes().Get("server.port")
	require.True(t, ok)
	assert.Equal(t, int64(5432), serverPort.Int())
}

// TestServerEndpointResolvedAtConstruction guards that the endpoint is resolved once when the
// scraper is built rather than for every resource, which is what keeps server.address consistent
// with the service.instance.id derived from the same endpoint at the same moment.
func TestServerEndpointResolvedAtConstruction(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "db.example.com:5432"
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	cfg.AddrConfig.Endpoint = "other.example.com:5433"

	rb := scraper.mb.NewResourceBuilder()
	scraper.setupLegacyResourceBuilder(rb, "mydb", "", "", "")
	res := rb.Emit()

	serverAddress, ok := res.Attributes().Get("server.address")
	require.True(t, ok)
	assert.Equal(t, "db.example.com", serverAddress.Str())

	serverPort, ok := res.Attributes().Get("server.port")
	require.True(t, ok)
	assert.Equal(t, int64(5432), serverPort.Int())
}

// TestServerEndpointUnresolvedOmitsAttributes checks that an endpoint that cannot be parsed leaves
// both attributes unset for the lifetime of the scraper instead of reporting empty values.
func TestServerEndpointUnresolvedOmitsAttributes(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "localhost"
	scraper := &postgreSQLScraper{
		logger:            zap.NewNop(),
		config:            cfg,
		mb:                metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
		serviceInstanceID: "unknown:5432",
		serverEndpoint:    newServerEndpoint(cfg, zap.NewNop()),
	}

	rb := scraper.mb.NewResourceBuilder()
	scraper.setupLegacyResourceBuilder(rb, "mydb", "", "", "")
	res := rb.Emit()

	_, ok := res.Attributes().Get("server.address")
	assert.False(t, ok)

	_, ok = res.Attributes().Get("server.port")
	assert.False(t, ok)
}

func enableSessionMetrics(cfg *Config) {
	m := &cfg.MetricsBuilderConfig.Metrics
	m.PostgresqlSessionCount.Enabled = true
	m.PostgresqlSessionTerminated.Enabled = true
	m.PostgresqlSessionTime.Enabled = true
	m.PostgresqlSessionActiveTime.Enabled = true
	m.PostgresqlSessionIdleInTransactionTime.Enabled = true
	m.PostgresqlChecksumFailures.Enabled = true
}

func newSessionTestScraper(t *testing.T, cfg *Config) *postgreSQLScraper {
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)
	return scraper
}

// sessionMetrics returns the session and checksum metrics of m. recordDatabase also records
// default-enabled metrics such as postgresql.table.count, which these tests do not look at.
func sessionMetrics(m pmetric.Metrics) []pmetric.Metric {
	var out []pmetric.Metric
	sms := m.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := 0; i < sms.Len(); i++ {
		if n := sms.At(i).Name(); strings.HasPrefix(n, "postgresql.session.") || n == "postgresql.checksum.failures" {
			out = append(out, sms.At(i))
		}
	}
	return out
}

func TestRecordDatabaseSessionStats(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	enableSessionMetrics(cfg)
	scraper := newSessionTestScraper(t, cfg)

	r := &dbRetrieval{sessionStats: map[databaseName]databaseSessionStats{
		"otel": {
			sessions:          sql.NullInt64{Int64: 100, Valid: true},
			sessionsAbandoned: sql.NullInt64{Int64: 1, Valid: true},
			sessionsFatal:     sql.NullInt64{Int64: 2, Valid: true},
			sessionsKilled:    sql.NullInt64{Int64: 3, Valid: true},
			sessionTime:       sql.NullFloat64{Float64: 10.5, Valid: true},
			activeTime:        sql.NullFloat64{Float64: 4.25, Valid: true},
			idleInTransaction: sql.NullFloat64{Float64: 0.5, Valid: true},
			checksumFailures:  sql.NullInt64{Int64: 7, Valid: true},
		},
	}}
	scraper.recordDatabase(pcommon.NewTimestampFromTime(time.Now()), "otel", r, 0)

	type point struct {
		reason string
		ival   int64
		fval   float64
	}
	got := map[string][]point{}
	for _, m := range sessionMetrics(scraper.mb.Emit()) {
		require.True(t, m.Sum().IsMonotonic(), m.Name())
		require.Equal(t, pmetric.AggregationTemporalityCumulative, m.Sum().AggregationTemporality(), m.Name())
		dps := m.Sum().DataPoints()
		for j := 0; j < dps.Len(); j++ {
			dp := dps.At(j)
			reason, _ := dp.Attributes().Get("postgresql.session.termination_reason")
			got[m.Name()] = append(got[m.Name()], point{reason.Str(), dp.IntValue(), dp.DoubleValue()})
		}
	}

	assert.Equal(t, point{ival: 100}, got["postgresql.session.count"][0])
	assert.Equal(t, point{fval: 10.5}, got["postgresql.session.time"][0])
	assert.Equal(t, point{fval: 4.25}, got["postgresql.session.active.time"][0])
	assert.Equal(t, point{fval: 0.5}, got["postgresql.session.idle_in_transaction.time"][0])
	assert.Equal(t, point{ival: 7}, got["postgresql.checksum.failures"][0])
	assert.ElementsMatch(t, []point{
		{reason: "abandoned", ival: 1},
		{reason: "fatal", ival: 2},
		{reason: "killed", ival: 3},
	}, got["postgresql.session.terminated"])
}

func TestRecordDatabaseSessionStatsSkipsNullColumns(t *testing.T) {
	// A PostgreSQL 13 server has no session columns, and checksums may be disabled.
	cfg := createDefaultConfig().(*Config)
	enableSessionMetrics(cfg)
	scraper := newSessionTestScraper(t, cfg)

	r := &dbRetrieval{sessionStats: map[databaseName]databaseSessionStats{"otel": {}}}
	scraper.recordDatabase(pcommon.NewTimestampFromTime(time.Now()), "otel", r, 0)
	assert.Empty(t, sessionMetrics(scraper.mb.Emit()))

	scraper = newSessionTestScraper(t, cfg)
	r = &dbRetrieval{sessionStats: map[databaseName]databaseSessionStats{
		"otel": {checksumFailures: sql.NullInt64{Int64: 0, Valid: true}},
	}}
	scraper.recordDatabase(pcommon.NewTimestampFromTime(time.Now()), "otel", r, 0)
	got := sessionMetrics(scraper.mb.Emit())
	require.Len(t, got, 1)
	assert.Equal(t, "postgresql.checksum.failures", got[0].Name())
	assert.Equal(t, int64(0), got[0].Sum().DataPoints().At(0).IntValue())
}

func TestRecordDatabaseSessionStatsOnlyEnabledMetricsEmitted(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlSessionActiveTime.Enabled = true
	scraper := newSessionTestScraper(t, cfg)

	r := &dbRetrieval{sessionStats: map[databaseName]databaseSessionStats{
		"otel": {
			sessions:   sql.NullInt64{Int64: 5, Valid: true},
			activeTime: sql.NullFloat64{Float64: 2, Valid: true},
		},
	}}
	scraper.recordDatabase(pcommon.NewTimestampFromTime(time.Now()), "otel", r, 0)

	var names []string
	for _, m := range sessionMetrics(scraper.mb.Emit()) {
		names = append(names, m.Name())
	}
	assert.Equal(t, []string{"postgresql.session.active.time"}, names)
}

func TestRetrieveDatabaseSessionStats(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	enableSessionMetrics(cfg)
	scraper := newSessionTestScraper(t, cfg)

	t.Run("stores the result", func(t *testing.T) {
		c := new(mockClient)
		want := map[databaseName]databaseSessionStats{"otel": {sessions: sql.NullInt64{Int64: 1, Valid: true}}}
		c.On("getDatabaseSessionStats", []string{"otel"}).Return(want, nil)

		r := &dbRetrieval{}
		var errs errsMux
		wg := &sync.WaitGroup{}
		wg.Add(1)
		scraper.retrieveDatabaseSessionStats(t.Context(), wg, c, []string{"otel"}, r, &errs)
		wg.Wait()
		require.NoError(t, errs.combine())
		assert.Equal(t, want, r.sessionStats)
	})

	t.Run("a failed query is a partial scrape error", func(t *testing.T) {
		c := new(mockClient)
		c.On("getDatabaseSessionStats", []string{"otel"}).Return(nil, errors.New("some error"))

		r := &dbRetrieval{}
		var errs errsMux
		wg := &sync.WaitGroup{}
		wg.Add(1)
		scraper.retrieveDatabaseSessionStats(t.Context(), wg, c, []string{"otel"}, r, &errs)
		wg.Wait()
		require.True(t, scrapererror.IsPartialScrapeError(errs.combine()))
		assert.Nil(t, r.sessionStats)
	})
}

// The session query must receive the same database list as every other per-database query:
// the configured databases (or all of them when none are configured) minus exclude_databases.
func TestScrapeSessionStatsHonorsDatabaseFilters(t *testing.T) {
	tests := []struct {
		name      string
		databases []string
		exclude   []string
		wantArg   []string
	}{
		{
			name:    "all databases listed, one excluded",
			exclude: []string{"rdsadmin"},
			wantArg: []string{"otel", "telemetry"},
		},
		{
			name:      "configured databases, one excluded",
			databases: []string{"otel", "rdsadmin"},
			exclude:   []string{"rdsadmin"},
			wantArg:   []string{"otel"},
		},
		{
			name:      "configured databases are not widened",
			databases: []string{"telemetry"},
			wantArg:   []string{"telemetry"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			factory := new(mockClientFactory)
			factory.initMocks([]string{"otel", "telemetry", "rdsadmin"})
			listClientAny, err := factory.getClient(t.Context(), defaultPostgreSQLDatabase)
			require.NoError(t, err)
			listClient := listClientAny.(*mockClient)

			// The mock reports a row for every database, including excluded ones, to prove
			// nothing is recorded for a database that is filtered out.
			stats := map[databaseName]databaseSessionStats{}
			for _, db := range []string{"otel", "telemetry", "rdsadmin"} {
				stats[databaseName(db)] = databaseSessionStats{sessions: sql.NullInt64{Int64: 5, Valid: true}}
			}
			// A call with any other database list has no matching expectation and fails the test.
			listClient.On("getDatabaseSessionStats", tc.wantArg).Return(stats, nil)

			// Only the session metric is enabled, so the other per-database queries do not run.
			cfg := allMetricsDisabledConfig()
			cfg.Databases = tc.databases
			cfg.ExcludeDatabases = tc.exclude
			cfg.MetricsBuilderConfig.Metrics.PostgresqlSessionCount.Enabled = true
			scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, factory, newCache(1), newTTLCache[string](1, time.Second))
			require.NoError(t, err)

			md, err := scraper.scrape(t.Context())
			require.NoError(t, err)
			listClient.AssertCalled(t, "getDatabaseSessionStats", tc.wantArg)

			got := map[string]bool{}
			rms := md.ResourceMetrics()
			for i := 0; i < rms.Len(); i++ {
				sms := rms.At(i).ScopeMetrics()
				for j := 0; j < sms.Len(); j++ {
					ms := sms.At(j).Metrics()
					for k := 0; k < ms.Len(); k++ {
						if ms.At(k).Name() != "postgresql.session.count" {
							continue
						}
						dps := ms.At(k).Sum().DataPoints()
						for d := 0; d < dps.Len(); d++ {
							dps.At(d).Attributes().Range(func(_ string, v pcommon.Value) bool {
								got[v.Str()] = true
								return true
							})
						}
					}
				}
			}
			for _, db := range tc.wantArg {
				assert.True(t, got[db], "expected sessions data point for %s", db)
			}
			assert.False(t, got["rdsadmin"] && !slices.Contains(tc.wantArg, "rdsadmin"), "excluded database must not be recorded")
		})
	}
}

func TestCollectArchiverStats(t *testing.T) {
	c := new(mockClient)
	c.On("getArchiverStats", mock.Anything).Return(&archiverStats{archivedCount: 42, failedCount: 3}, nil)

	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlArchiverArchived.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.PostgresqlArchiverFailed.Enabled = true
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	var errs errsMux
	scraper.collectArchiverStats(t.Context(), pcommon.NewTimestampFromTime(time.Now()), c, &errs)
	require.NoError(t, errs.combine())

	got := map[string]int64{}
	sms := scraper.mb.Emit().ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := 0; i < sms.Len(); i++ {
		m := sms.At(i)
		require.True(t, m.Sum().IsMonotonic(), m.Name())
		require.Equal(t, 1, m.Sum().DataPoints().Len(), m.Name())
		got[m.Name()] = m.Sum().DataPoints().At(0).IntValue()
	}
	assert.Equal(t, map[string]int64{
		"postgresql.archiver.archived": 42,
		"postgresql.archiver.failed":   3,
	}, got)
}

func TestCollectArchiverStatsOnlyEnabledMetricEmitted(t *testing.T) {
	c := new(mockClient)
	c.On("getArchiverStats", mock.Anything).Return(&archiverStats{archivedCount: 7, failedCount: 9}, nil)

	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlArchiverFailed.Enabled = true
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	var errs errsMux
	scraper.collectArchiverStats(t.Context(), pcommon.NewTimestampFromTime(time.Now()), c, &errs)
	require.NoError(t, errs.combine())

	sms := scraper.mb.Emit().ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	require.Equal(t, 1, sms.Len())
	assert.Equal(t, "postgresql.archiver.failed", sms.At(0).Name())
	assert.Equal(t, int64(9), sms.At(0).Sum().DataPoints().At(0).IntValue())
}

func TestCollectArchiverStatsError(t *testing.T) {
	c := new(mockClient)
	c.On("getArchiverStats", mock.Anything).Return(nil, errors.New("some error"))

	cfg := createDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.PostgresqlArchiverArchived.Enabled = true
	scraper, err := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, newDefaultClientFactory(cfg), newCache(1), newTTLCache[string](1, time.Second))
	require.NoError(t, err)

	var errs errsMux
	scraper.collectArchiverStats(t.Context(), pcommon.NewTimestampFromTime(time.Now()), c, &errs)
	require.True(t, scrapererror.IsPartialScrapeError(errs.combine()))
	assert.Zero(t, scraper.mb.Emit().DataPointCount())
}

func TestGetArchiverStats(t *testing.T) {
	db, mockDB, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	defer db.Close()
	c := &postgreSQLClient{client: db}

	mockDB.ExpectQuery(`(?s)SELECT\s+archived_count,\s+failed_count\s+FROM pg_stat_archiver`).
		WillReturnRows(sqlmock.NewRows([]string{"archived_count", "failed_count"}).AddRow(100, 5))

	stats, err := c.getArchiverStats(t.Context())
	require.NoError(t, err)
	require.Equal(t, &archiverStats{archivedCount: 100, failedCount: 5}, stats)
	require.NoError(t, mockDB.ExpectationsWereMet())
}

func TestGetArchiverStatsQueryError(t *testing.T) {
	db, mockDB, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	c := &postgreSQLClient{client: db}

	mockDB.ExpectQuery("FROM pg_stat_archiver").WillReturnError(errors.New("permission denied"))

	stats, err := c.getArchiverStats(t.Context())
	require.ErrorContains(t, err, "unable to query pg_stat_archiver")
	require.Nil(t, stats)
}
