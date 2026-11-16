// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package sqlserverreceiver

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

func basicConfig(portNumber uint) *Config {
	return &Config{
		Server:   "localhost",
		Port:     portNumber,
		Username: "otelcollectoruser",
		Password: "otel-password123",
		QuerySample: QuerySample{
			MaxRowsPerQuery: 100,
		},
		TopQueryCollection: TopQueryCollection{
			LookbackTime:        1 * time.Second,
			MaxQuerySampleCount: 100,
			TopQueryCount:       100,
			CollectionInterval:  1 * time.Millisecond,
		},
		isDirectDBConnectionEnabled: true,
		MetricsBuilderConfig:        metadata.NewDefaultMetricsBuilderConfig(),
		LogsBuilderConfig: metadata.LogsBuilderConfig{
			Events: metadata.EventsConfig{
				DbServerQuerySample: metadata.EventConfig{
					Enabled: false,
				},
				DbServerTopQuery: metadata.EventConfig{
					Enabled: false,
				},
			},
		},
	}
}

func setupContainer() (testcontainers.Container, error) {
	return testcontainers.GenericContainer(
		context.Background(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: "mcr.microsoft.com/mssql/server:2022-latest",
				Env: map[string]string{
					"ACCEPT_EULA":       "Y",
					"MSSQL_SA_PASSWORD": "^otelcol1234",
					"MSSQL_PID":         "Developer",
				},
				Files: []testcontainers.ContainerFile{{
					HostFilePath:      filepath.Join("testdata", "integration", "01-init.sh"),
					ContainerFilePath: "/init/01-init.sh",
					FileMode:          0o777,
				}},
				Cmd:          []string{"/bin/bash", "-c", "/opt/mssql/bin/sqlservr & /init/01-init.sh && sleep infinity"},
				ExposedPorts: []string{"1433/tcp"},
				WaitingFor:   wait.NewLogStrategy("Initialization complete."),
			},
		},
	)
}

func TestIndexPhysicalStatsScraper(t *testing.T) {
	ci, err := setupContainer()
	require.NoError(t, err)
	require.NoError(t, ci.Start(t.Context()))
	defer testcontainers.CleanupContainer(t, ci)

	p, err := ci.MappedPort(t.Context(), "1433")
	require.NoError(t, err)

	portNumber, err := strconv.Atoi(p.Port())
	require.NoError(t, err)

	cfg := basicConfig(uint(portNumber))
	cfg.MetricsBuilderConfig.Metrics.SqlserverIndexFragmentation.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.SqlserverIndexPageCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.SqlserverIndexPageUtilization.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.SqlserverIndexRecordCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.SqlserverIndexSize.Enabled = true

	settings := receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.Must(zap.NewProduction()),
		},
	}

	scrapers, provider := setupSQLServerScrapers(settings, cfg)
	require.NotEmpty(t, scrapers)
	require.NotNil(t, provider)

	// Find the index physical stats scraper
	var indexScraper *sqlServerScraperHelper
	for _, s := range scrapers {
		if s.sqlQuery == getSQLServerIndexPhysicalStatsQuery() {
			indexScraper = s
			break
		}
	}
	require.NotNil(t, indexScraper, "index physical stats scraper not found")
	require.NoError(t, indexScraper.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		assert.NoError(t, indexScraper.Shutdown(t.Context()))
		// The receiver owns the shared pool; close it here in the test.
		assert.NoError(t, provider.close())
	}()

	actualMetrics, err := indexScraper.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	// We expect at least 2 indexes from test_indexed_table (PK clustered + nonclustered)
	// in the mydb database
	require.Positive(t, actualMetrics.ResourceMetrics().Len(), "expected at least one resource metric")

	// Collect all data points and verify attribute presence
	foundMyDB := false
	for i := 0; i < actualMetrics.ResourceMetrics().Len(); i++ {
		rm := actualMetrics.ResourceMetrics().At(i)
		resourceAttrs := rm.Resource().Attributes()
		dbNameVal, ok := resourceAttrs.Get("sqlserver.database.name")
		if !ok {
			continue
		}
		if dbNameVal.AsString() != "mydb" {
			continue
		}
		foundMyDB = true

		for j := 0; j < rm.ScopeMetrics().Len(); j++ {
			sm := rm.ScopeMetrics().At(j)
			for k := 0; k < sm.Metrics().Len(); k++ {
				m := sm.Metrics().At(k)
				gauge := m.Gauge()
				for l := 0; l < gauge.DataPoints().Len(); l++ {
					dp := gauge.DataPoints().At(l)
					attrs := dp.Attributes()
					_, hasIndexID := attrs.Get("sqlserver.index.id")
					_, hasObjectName := attrs.Get("sqlserver.object.name")
					_, hasSchemaName := attrs.Get("sqlserver.schema.name")
					assert.True(t, hasIndexID, "metric %s missing sqlserver.index.id", m.Name())
					assert.True(t, hasObjectName, "metric %s missing sqlserver.object.name", m.Name())
					assert.True(t, hasSchemaName, "metric %s missing sqlserver.schema.name", m.Name())
				}
			}
		}
	}

	assert.True(t, foundMyDB, "expected metrics for 'mydb' database")
}

// Attributes and values of the top query events that the tests below read. Test files spell
// semantic conventions as strings (depguard semconv-in-test).
const (
	attrQueryText               = "db.query.text"
	attrQueryPlan               = "sqlserver.query_plan"
	attrProcedureID             = "sqlserver.procedure_id"
	attrProcedureName           = "sqlserver.procedure_name"
	attrProcedureExecutionCount = "sqlserver.procedure_execution_count"
	// testProcedureName is dbo.test_proc of testdata/integration/01-init.sh, as procedure_name reports it.
	testProcedureName = "[dbo].[test_proc]"
	// noProcedureID is the procedure_id of a statement outside a stored procedure.
	noProcedureID = "0"
)

func TestEventsScraper(t *testing.T) {
	ci, initErr := setupContainer()

	assert.NoError(t, initErr)

	initErr = ci.Start(t.Context())
	assert.NoError(t, initErr)
	defer testcontainers.CleanupContainer(t, ci)
	p, initErr := ci.MappedPort(t.Context(), "1433")
	assert.NoError(t, initErr)

	cases := []struct {
		name             string
		clientQuery      string
		configModifyFunc func(cfg *Config) *Config
		validateFunc     func(t *testing.T, scraper *sqlServerScraperHelper, queryCount *atomic.Int32, finished *atomic.Bool)
	}{
		{
			name:        "QuerySample",
			clientQuery: "WAITFOR DELAY '00:01:00' SELECT * FROM dbo.test_table",
			configModifyFunc: func(cfg *Config) *Config {
				cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
				return cfg
			},

			validateFunc: func(t *testing.T, scraper *sqlServerScraperHelper, queryCount *atomic.Int32, finished *atomic.Bool) {
				assert.Eventually(t, func() bool {
					return queryCount.Load() > 0
				}, 10*time.Second, 100*time.Millisecond, "Query did not start in time")

				assert.EventuallyWithT(t, func(tt *assert.CollectT) {
					actualLog, err := scraper.ScrapeLogs(t.Context())
					assert.NoError(tt, err)
					assert.NotNil(tt, actualLog)

					if actualLog.ResourceLogs().Len() == 0 {
						assert.Fail(tt, "No resource logs found")
						return
					}

					logRecords := actualLog.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
					assert.GreaterOrEqual(tt, logRecords.Len(), 1)

					found := false
					for i := 0; i < logRecords.Len(); i++ {
						attributes := logRecords.At(i).Attributes().AsRaw()
						if attributes["db.namespace"] == "master" {
							continue
						}
						found = true
						query := attributes["db.query.text"].(string)
						// as the query is not a standard query, only the `WAITFOR` part can be returned from db.
						assert.True(tt, strings.HasPrefix(query, "WAITFOR"), "Expected query to start with WAITFOR, got: %s", query)
					}

					assert.True(tt, found, "Expected query not found in logs")
				}, 10*time.Second, 100*time.Millisecond)

				finished.Store(true)
			},
		},
		{
			name:        "TopQuery",
			clientQuery: "SELECT * FROM dbo.test_table",
			configModifyFunc: func(cfg *Config) *Config {
				cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
				return cfg
			},
			validateFunc: func(t *testing.T, scraper *sqlServerScraperHelper, queryCount *atomic.Int32, finished *atomic.Bool) {
				assert.Eventually(t, func() bool {
					return queryCount.Load() > 1
				}, 10*time.Second, 100*time.Millisecond, "Query did not start in time")
				_, err := scraper.ScrapeLogs(t.Context())
				currentQueriesCount := queryCount.Load()
				assert.NoError(t, err)
				assert.Eventually(t, func() bool {
					// wait for the query to be executed at least once.
					// otherwise, the scraper will ignore this query as during the
					// collection interval it will not be considered as a top query.
					return queryCount.Load() > currentQueriesCount+1
				}, 10*time.Second, 2*time.Second, "Query did not execute enough times")

				var actualLog plog.Logs
				var found bool
				assert.EventuallyWithT(t, func(tt *assert.CollectT) {
					actualLog, err = scraper.ScrapeLogs(t.Context())
					assert.NoError(tt, err)
					assert.NotNil(tt, actualLog)

					if actualLog.LogRecordCount() == 0 {
						assert.Fail(tt, "No log records found")
						return
					}

					if actualLog.ResourceLogs().Len() == 0 {
						assert.Fail(tt, "No resource logs found")
						return
					}

					found = false
					logRecords := actualLog.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
					for i := 0; i < logRecords.Len(); i++ {
						attributes := logRecords.At(i).Attributes().AsRaw()
						query := attributes["db.query.text"].(string)
						if query == "SELECT * FROM dbo.test_table" {
							found = true
							break
						}
					}

					assert.True(tt, found, "Expected query not found in logs")
				}, 10*time.Second, 100*time.Millisecond)

				finished.Store(true)
			},
		},
		{
			// Both statements of the batch share one plan handle. Each top query record must carry the
			// plan of its own statement, not the plan of the whole batch.
			name:        "TopQueryStatementPlan",
			clientQuery: "SELECT * FROM dbo.test_table; SELECT COUNT(*) FROM dbo.test_table;",
			configModifyFunc: func(cfg *Config) *Config {
				cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
				return cfg
			},
			validateFunc: func(t *testing.T, scraper *sqlServerScraperHelper, queryCount *atomic.Int32, finished *atomic.Bool) {
				assert.Eventually(t, func() bool {
					return queryCount.Load() > 1
				}, 10*time.Second, 100*time.Millisecond, "Query did not start in time")
				_, err := scraper.ScrapeLogs(t.Context())
				assert.NoError(t, err)
				currentQueriesCount := queryCount.Load()
				assert.Eventually(t, func() bool {
					return queryCount.Load() > currentQueriesCount+1
				}, 10*time.Second, 2*time.Second, "Query did not execute enough times")

				assert.EventuallyWithT(t, func(tt *assert.CollectT) {
					actualLog, err := scraper.ScrapeLogs(t.Context())
					assert.NoError(tt, err)
					if actualLog.ResourceLogs().Len() == 0 {
						assert.Fail(tt, "No resource logs found")
						return
					}

					plans := map[string]string{}
					logRecords := actualLog.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
					for i := 0; i < logRecords.Len(); i++ {
						attributes := logRecords.At(i).Attributes().AsRaw()
						query := attributes[attrQueryText].(string)
						if strings.Contains(query, "dbo.test_table") {
							plans[query], _ = attributes[attrQueryPlan].(string)
						}
					}

					assert.Len(tt, plans, 2, "Expected both statements of the batch")
					for query, plan := range plans {
						assert.Equal(tt, 1, strings.Count(plan, "<StmtSimple "), "Expected the plan of one statement for %q", query)
					}
				}, 10*time.Second, 100*time.Millisecond)

				finished.Store(true)
			},
		},
		{
			// dbo.test_proc runs the same statement as the ad hoc batch. The two are separate top query
			// records: only the one from the procedure carries the procedure and its execution count.
			name:        "TopQueryProcedure",
			clientQuery: "EXEC dbo.test_proc; SELECT COUNT(*) FROM dbo.test_table;",
			configModifyFunc: func(cfg *Config) *Config {
				cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
				return cfg
			},
			validateFunc: func(t *testing.T, scraper *sqlServerScraperHelper, queryCount *atomic.Int32, finished *atomic.Bool) {
				assert.Eventually(t, func() bool {
					return queryCount.Load() > 1
				}, 10*time.Second, 100*time.Millisecond, "Query did not start in time")
				_, err := scraper.ScrapeLogs(t.Context())
				assert.NoError(t, err)
				currentQueriesCount := queryCount.Load()
				assert.Eventually(t, func() bool {
					return queryCount.Load() > currentQueriesCount+1
				}, 10*time.Second, 2*time.Second, "Query did not execute enough times")

				assert.EventuallyWithT(t, func(tt *assert.CollectT) {
					actualLog, err := scraper.ScrapeLogs(t.Context())
					assert.NoError(tt, err)
					if actualLog.ResourceLogs().Len() == 0 {
						assert.Fail(tt, "No resource logs found")
						return
					}

					var fromProcedure, adHoc []map[string]any
					logRecords := actualLog.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
					for i := 0; i < logRecords.Len(); i++ {
						attributes := logRecords.At(i).Attributes().AsRaw()
						query := attributes[attrQueryText].(string)
						if !strings.Contains(query, "COUNT") || !strings.Contains(query, "dbo.test_table") {
							continue
						}
						if attributes[attrProcedureName] == testProcedureName {
							fromProcedure = append(fromProcedure, attributes)
						} else {
							adHoc = append(adHoc, attributes)
						}
					}

					if assert.Len(tt, fromProcedure, 1, "Expected one record for the statement of dbo.test_proc") {
						assert.NotEqual(tt, noProcedureID, fromProcedure[0][attrProcedureID])
						assert.Positive(tt, fromProcedure[0][attrProcedureExecutionCount])
					}
					if assert.NotEmpty(tt, adHoc, "Expected a record for the ad hoc statement") {
						for _, attributes := range adHoc {
							assert.Equal(tt, noProcedureID, attributes[attrProcedureID])
							assert.Empty(tt, attributes[attrProcedureName])
							assert.EqualValues(tt, 0, attributes[attrProcedureExecutionCount])
						}
					}
				}, 10*time.Second, 100*time.Millisecond)

				finished.Store(true)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// this connection is trying to simulate a client that is running queries against the SQL Server
			connStr := fmt.Sprintf("Server=localhost,%s;Database=mydb;User Id=myuser;Password=UserStrongPass1;", p.Port())
			db, err := sql.Open("sqlserver", connStr)
			assert.NoError(t, err)

			queryContext, cancel := context.WithCancel(t.Context())
			defer func() {
				db.Close()
				cancel()
			}()
			finished := atomic.Bool{}
			queriesCount := atomic.Int32{}
			queriesCount.Store(0)
			finished.Store(false)

			go func(ctx context.Context) {
				for {
					select {
					case <-ctx.Done():
						return
					default:
						queriesCount.Add(1)
						// Simulate a long-running query
						_, queryErr := db.Exec(tc.clientQuery)
						if !finished.Load() {
							// only check this condition if the test is not finished
							assert.NoError(t, queryErr)
						}
					}
				}
			}(queryContext)

			portNumber, err := strconv.Atoi(p.Port())
			assert.NoError(t, err)

			cfg := basicConfig(uint(portNumber))
			cfg = tc.configModifyFunc(cfg)
			settings := receiver.Settings{
				TelemetrySettings: component.TelemetrySettings{
					Logger: zap.Must(zap.NewProduction()),
				},
			}
			scrapers, provider := setupSQLServerLogsScrapers(settings, cfg)
			assert.Len(t, scrapers, 1)
			scraper := scrapers[0]
			assert.NoError(t, scraper.Start(t.Context(), componenttest.NewNopHost()))
			defer func() {
				assert.NoError(t, scraper.Shutdown(t.Context()))
				// The receiver owns the shared pool; close it here in the test.
				assert.NoError(t, provider.close())
			}()

			tc.validateFunc(t, scraper, &queriesCount, &finished)
		})
	}
}

// TestSharedConnectionPool verifies against a live SQL Server that all metric
// scrapers of a receiver share a single connection pool: they reference the
// same *sql.DB, the pool is sized from the scraper count, and the number of
// connections opened to the database stays bounded by that single pool rather
// than growing per scraper.
func TestSharedConnectionPool(t *testing.T) {
	ci, initErr := setupContainer()
	require.NoError(t, initErr)
	require.NoError(t, ci.Start(t.Context()))
	defer testcontainers.CleanupContainer(t, ci)

	p, err := ci.MappedPort(t.Context(), "1433")
	require.NoError(t, err)
	portNumber, err := strconv.Atoi(p.Port())
	require.NoError(t, err)

	cfg := basicConfig(uint(portNumber))
	// Enable metrics that map to several distinct queries so more than one
	// metric scraper is created and pool sharing can be observed.
	cfg.MetricsBuilderConfig = metadata.NewDefaultMetricsBuilderConfig()
	cfg.MetricsBuilderConfig.Metrics.SqlserverDatabaseLatency.Enabled = true  // database IO query
	cfg.MetricsBuilderConfig.Metrics.SqlserverBatchRequestRate.Enabled = true // performance counter query
	cfg.MetricsBuilderConfig.Metrics.SqlserverOsWaitDuration.Enabled = true   // wait stats query

	settings := receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.Must(zap.NewProduction()),
		},
	}

	scrapers, provider := setupSQLServerScrapers(settings, cfg)
	require.Greater(t, len(scrapers), 1, "expected more than one metric scraper to prove pool sharing")
	require.NotNil(t, provider)

	for _, s := range scrapers {
		require.NoError(t, s.Start(t.Context(), componenttest.NewNopHost()))
	}
	defer func() {
		for _, s := range scrapers {
			assert.NoError(t, s.Shutdown(t.Context()))
		}
		// The receiver owns the shared pool; close it once at the end.
		assert.NoError(t, provider.close())
	}()

	// Every scraper must reference the exact same shared pool.
	shared := scrapers[0].db
	require.NotNil(t, shared)
	for _, s := range scrapers {
		assert.Same(t, shared, s.db, "all scrapers must share the same *sql.DB pool")
	}

	// The shared pool is sized from the number of scrapers.
	assert.Equal(t, len(scrapers), shared.Stats().MaxOpenConnections)

	// Exercise every scraper so the shared pool actually opens connections to
	// the database. Scrapes are best-effort: some queries may be rejected by
	// the granted permissions, but they still open a connection first.
	for _, s := range scrapers {
		if _, scrapeErr := s.ScrapeMetrics(t.Context()); scrapeErr != nil {
			t.Logf("scrape returned error (tolerated): %v", scrapeErr)
		}
	}

	// A single shared pool bounds the open connections to its configured size.
	// One independent pool per scraper would not share this limit.
	assert.LessOrEqual(t, shared.Stats().OpenConnections, len(scrapers),
		"open connections must be bounded by the single shared pool")
}

// startWorkload runs query against database in a loop until the test ends,
// simulating a client of that database.
func startWorkload(t *testing.T, port, database, query string) {
	connStr := fmt.Sprintf("Server=localhost,%s;Database=%s;User Id=myuser;Password=UserStrongPass1;", port, database)
	db, err := sql.Open("sqlserver", connStr)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
		assert.NoError(t, db.Close())
	})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			// Errors are expected once the context is canceled at the end of the test.
			_, _ = db.ExecContext(ctx, query)
		}
	}()
}

// loggedDatabases returns the distinct db.namespace values of the log records.
func loggedDatabases(logs plog.Logs) []string {
	var names []string
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		scopeLogs := logs.ResourceLogs().At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			records := scopeLogs.At(j).LogRecords()
			for k := 0; k < records.Len(); k++ {
				if db, ok := records.At(k).Attributes().Get("db.namespace"); ok && !slices.Contains(names, db.AsString()) {
					names = append(names, db.AsString())
				}
			}
		}
	}
	return names
}

// TestDatabaseFilter checks that databases and exclude_databases filter the
// metrics and events of a live SQL Server holding the user databases mydb and
// otherdb, both running the same workload.
func TestDatabaseFilter(t *testing.T) {
	ci, err := setupContainer()
	require.NoError(t, err)
	require.NoError(t, ci.Start(t.Context()))
	defer testcontainers.CleanupContainer(t, ci)

	p, err := ci.MappedPort(t.Context(), "1433")
	require.NoError(t, err)
	portNumber, err := strconv.Atoi(p.Port())
	require.NoError(t, err)

	for _, database := range []string{"mydb", "otherdb"} {
		startWorkload(t, p.Port(), database, "EXEC dbo.test_proc; WAITFOR DELAY '00:00:01'")
	}

	filters := []struct {
		name      string
		configure func(*Config)
		check     func(tt *assert.CollectT, databases []string)
	}{
		{
			name:      "databases",
			configure: func(cfg *Config) { cfg.Databases = []string{"MYDB"} },
			check: func(tt *assert.CollectT, databases []string) {
				assert.Equal(tt, []string{"mydb"}, databases)
			},
		},
		{
			name:      "exclude_databases",
			configure: func(cfg *Config) { cfg.ExcludeDatabases = []string{"mydb"} },
			check: func(tt *assert.CollectT, databases []string) {
				assert.Contains(tt, databases, "otherdb")
				assert.NotContains(tt, databases, "mydb")
			},
		},
		{
			// Both patterns match otherdb, which exclude_databases drops.
			name: "patterns",
			configure: func(cfg *Config) {
				cfg.Databases = []string{"MY*", "o?her*"}
				cfg.ExcludeDatabases = []string{"*rdb"}
			},
			check: func(tt *assert.CollectT, databases []string) {
				assert.Equal(tt, []string{"mydb"}, databases)
			},
		},
	}

	signals := []struct {
		name      string
		query     string
		configure func(*Config)
	}{
		{
			name:  "database io",
			query: getSQLServerDatabaseIOQuery(),
			configure: func(cfg *Config) {
				cfg.MetricsBuilderConfig.Metrics.SqlserverDatabaseLatency.Enabled = true
			},
		},
		{
			name:  "index physical stats",
			query: getSQLServerIndexPhysicalStatsQuery(),
			configure: func(cfg *Config) {
				cfg.MetricsBuilderConfig.Metrics.SqlserverIndexPageCount.Enabled = true
			},
		},
		{
			name:  "query sample",
			query: getSQLServerQuerySamplesQuery(),
			configure: func(cfg *Config) {
				cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
			},
		},
		{
			name:  "top query",
			query: getSQLServerQueryTextAndPlanQuery(),
			configure: func(cfg *Config) {
				cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
			},
		},
		{
			name:  "top procedure",
			query: getSQLServerTopProcedureQuery(),
			configure: func(cfg *Config) {
				cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
				cfg.TopProcedureCollection = TopProcedureCollection{
					MaxProcedureSampleCount: 1000,
					TopProcedureCount:       250,
					CollectionInterval:      time.Millisecond,
				}
			},
		},
	}

	settings := receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.Must(zap.NewProduction()),
		},
	}

	for _, filter := range filters {
		for _, signal := range signals {
			t.Run(filter.name+"/"+signal.name, func(t *testing.T) {
				cfg := basicConfig(uint(portNumber))
				signal.configure(cfg)
				filter.configure(cfg)

				scrapers, provider := setupSQLServerScrapers(settings, cfg)
				logsScrapers, logsProvider := setupSQLServerLogsScrapers(settings, cfg)
				scrapers = append(scrapers, logsScrapers...)
				defer func() {
					for _, p := range []*dbProvider{provider, logsProvider} {
						assert.NoError(t, p.close())
					}
				}()

				var scraper *sqlServerScraperHelper
				for _, s := range scrapers {
					if s.sqlQuery == signal.query {
						scraper = s
					}
				}
				require.NotNil(t, scraper)
				require.NoError(t, scraper.Start(t.Context(), componenttest.NewNopHost()))
				defer func() { assert.NoError(t, scraper.Shutdown(t.Context())) }()

				// Every scrape adds its databases, so a database the filter lets
				// through on any scrape fails the check from then on.
				var databases []string
				assert.EventuallyWithT(t, func(tt *assert.CollectT) {
					var scraped []string
					if slices.Contains(setupLogQueries(cfg), signal.query) {
						logs, scrapeErr := scraper.ScrapeLogs(t.Context())
						require.NoError(tt, scrapeErr)
						scraped = loggedDatabases(logs)
					} else {
						metrics, scrapeErr := scraper.ScrapeMetrics(t.Context())
						require.NoError(tt, scrapeErr)
						scraped = reportedDatabases(metrics)
					}
					for _, db := range scraped {
						if !slices.Contains(databases, db) {
							databases = append(databases, db)
						}
					}
					slices.Sort(databases)
					filter.check(tt, databases)
				}, time.Minute, time.Second)
				t.Logf("reported databases: %v", databases)
			})
		}
	}
}

// TestDatabaseFilterMatchesServer runs the filter conditions the receiver sends
// against SQL Server for pairs of pattern and name, and for pairs of pattern and
// database ID, and checks that the server and the metric-row filter agree on each.
func TestDatabaseFilterMatchesServer(t *testing.T) {
	ci, err := setupContainer()
	require.NoError(t, err)
	require.NoError(t, ci.Start(t.Context()))
	defer testcontainers.CleanupContainer(t, ci)

	p, err := ci.MappedPort(t.Context(), "1433")
	require.NoError(t, err)
	db, err := sql.Open("sqlserver", fmt.Sprintf("Server=localhost,%s;User Id=otelcollectoruser;Password=otel-password123;", p.Port()))
	require.NoError(t, err)
	defer db.Close()

	// Entries without wildcards are compared with IN, entries with wildcards with
	// LIKE. Both forms are checked, including names with LIKE metacharacters and
	// names that end in a space.
	patterns := []string{
		"sales", "Sales*", "*sales", "*sales*", "sales_??", "?", "*",
		"a_b", "a_*", "100%", "100%*", "[ab]db", "[ab]*", `a\b`, `a\*`, "a]b", "a^b", "a-b", "*_*", "x?y", "café", "café*",
		"sales ", "sales *", "sales?",
	}
	names := []string{
		"", "sales", "SALES", "presales", "sales_eu", "salesxeu", "s", "sales ", "sales  ", "sales x",
		"a_b", "axb", "100%", "1000", "100%x", "[ab]db", "adb", "bdb", `a\b`, `a\\b`, "ab", "a]b", "a^b", "a-b",
		"x_y", "xy", "café", "CAFÉ", "cafe", "café ",
	}
	for _, pattern := range patterns {
		for _, filter := range []databaseFilter{
			newDatabaseFilter(&Config{Databases: []string{pattern}}),
			newDatabaseFilter(&Config{ExcludeDatabases: []string{pattern}}),
			// Exact names and patterns together, to check the combined condition.
			newDatabaseFilter(&Config{Databases: []string{pattern, "zz-literal", "zz*"}}),
			newDatabaseFilter(&Config{Databases: []string{"*"}, ExcludeDatabases: []string{pattern, "zz-literal", "zz*"}}),
		} {
			query := filter.apply("SELECT CASE WHEN 1 = 1{database_filter AND @name} THEN 1 ELSE 0 END")
			for _, name := range names {
				var matched int
				args := append(filter.args(), sql.Named("name", name))
				require.NoError(t, db.QueryRowContext(t.Context(), query, args...).Scan(&matched), query)
				assert.Equal(t, filter.allows(name), matched == 1, "pattern %q, database %q, query %s", pattern, name, query)
			}
			// The condition on database IDs, for the databases of the server, a NULL ID and
			// an ID that names no database.
			idQuery := filter.apply("SELECT v.id, ISNULL(DB_NAME(v.id), N'') FROM (SELECT database_id FROM sys.databases UNION ALL SELECT NULL UNION ALL SELECT 32000) AS v(id) " +
				"WHERE 1 = 1{database_id_filter AND v.id}")
			allIDs, err := db.QueryContext(t.Context(), filter.apply("SELECT v.id, ISNULL(DB_NAME(v.id), N'') FROM (SELECT database_id FROM sys.databases UNION ALL SELECT NULL UNION ALL SELECT 32000) AS v(id)"))
			require.NoError(t, err)
			expected := map[string]bool{}
			for allIDs.Next() {
				var id sql.NullInt64
				var name string
				require.NoError(t, allIDs.Scan(&id, &name))
				expected[fmt.Sprint(id)] = filter.allows(name)
			}
			require.NoError(t, allIDs.Close())
			matchedIDs, err := db.QueryContext(t.Context(), idQuery, filter.args()...)
			require.NoError(t, err, idQuery)
			for matchedIDs.Next() {
				var id sql.NullInt64
				var name string
				require.NoError(t, matchedIDs.Scan(&id, &name))
				assert.True(t, expected[fmt.Sprint(id)], "pattern %q, database %q kept by %s", pattern, name, idQuery)
				delete(expected, fmt.Sprint(id))
			}
			require.NoError(t, matchedIDs.Close())
			for id, allowed := range expected {
				assert.False(t, allowed, "pattern %q, database ID %s dropped by %s", pattern, id, idQuery)
			}
		}
	}
}
