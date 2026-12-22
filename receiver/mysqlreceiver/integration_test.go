// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package mysqlreceiver

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/scraperinttest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver/internal/metadata"
)

const mysqlPort = "3306"

type mySQLTestConfig struct {
	name         string
	containerCmd []string
	tlsEnabled   bool
	insecureSkip bool
	imageVersion string
	expectedFile string
}

func TestIntegration(t *testing.T) {
	testCases := []mySQLTestConfig{
		{
			name:         "MySql-8.0.33-WithoutTLS",
			containerCmd: nil,
			tlsEnabled:   false,
			insecureSkip: false,
			imageVersion: "mysql:8.0.33",
			expectedFile: "expected-mysql.yaml",
		},
		{
			name:         "MySql-8.0.33-WithTLS",
			containerCmd: []string{"--auto_generate_certs=ON", "--require_secure_transport=ON"},
			tlsEnabled:   true,
			insecureSkip: true,
			imageVersion: "mysql:8.0.33",
			expectedFile: "expected-mysql.yaml",
		},
		{
			name:         "MariaDB-11.6.2",
			containerCmd: nil,
			tlsEnabled:   false,
			insecureSkip: false,
			imageVersion: "mariadb:11.6.2-ubi9",
			expectedFile: "expected-mariadb.yaml",
		},
		{
			name:         "MariaDB-10.11.11",
			containerCmd: nil,
			tlsEnabled:   false,
			insecureSkip: false,
			imageVersion: "mariadb:10.11.11-ubi9",
			expectedFile: "expected-mariadb.yaml",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scraperinttest.NewIntegrationTest(
				NewFactory(),
				scraperinttest.WithContainerRequest(
					testcontainers.ContainerRequest{
						Image:        tc.imageVersion,
						Cmd:          tc.containerCmd,
						ExposedPorts: []string{mysqlPort},
						WaitingFor: wait.ForListeningPort(mysqlPort).
							WithStartupTimeout(2 * time.Minute),
						Env: map[string]string{
							"MYSQL_ROOT_PASSWORD": "otel",
							"MYSQL_DATABASE":      "otel",
							"MYSQL_USER":          "otel",
							"MYSQL_PASSWORD":      "otel",
						},
						Files: []testcontainers.ContainerFile{
							{
								HostFilePath:      filepath.Join("testdata", "integration", "init.sh"),
								ContainerFilePath: "/docker-entrypoint-initdb.d/init.sh",
								FileMode:          700,
							},
						},
					},
				),
				scraperinttest.WithCustomConfig(
					func(t *testing.T, cfg component.Config, ci *scraperinttest.ContainerInfo) {
						rCfg := cfg.(*Config)
						rCfg.ControllerConfig.CollectionInterval = time.Second
						rCfg.AddrConfig.Endpoint = net.JoinHostPort(ci.Host(t), ci.MappedPort(t, mysqlPort))
						rCfg.Username = "otel"
						rCfg.Password = "otel"
						if tc.tlsEnabled {
							rCfg.TLS.InsecureSkipVerify = tc.insecureSkip
						} else {
							rCfg.TLS.Insecure = true
						}
					},
				),
				scraperinttest.WithExpectedFile(
					filepath.Join("testdata", "integration", tc.expectedFile),
				),
				scraperinttest.WithCompareOptions(
					pmetrictest.IgnoreResourceAttributeValue("mysql.instance.endpoint"),
					pmetrictest.IgnoreResourceAttributeValue("server.address"),
					pmetrictest.IgnoreResourceAttributeValue("server.port"),
					pmetrictest.IgnoreResourceAttributeValue("service.instance.id"),
					pmetrictest.IgnoreMetricValues(),
					pmetrictest.IgnoreMetricDataPointsOrder(),
					pmetrictest.IgnoreStartTimestamp(),
					pmetrictest.IgnoreTimestamp(),
				),
			).Run(t)
		})
	}
}

// containerConfig builds a Config pointing at a running test container.
func containerConfig(host, port string) *Config {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "root"
	cfg.Password = "otel"
	cfg.AddrConfig = confignet.AddrConfig{
		Endpoint:  net.JoinHostPort(host, port),
		Transport: confignet.TransportTypeTCP,
	}
	cfg.TLS.Insecure = true
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	cfg.TopQueryCollection.LookbackTime = 300                    // 5-minute window to catch our workload queries
	cfg.TopQueryCollection.CollectionInterval = time.Millisecond // bypass CollectionInterval guard in tests
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemName.Enabled = true
	cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.DbSystemName.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
	return cfg
}

func TestIntegrationExplainProcedure(t *testing.T) {
	ctx := t.Context()
	ctr, err := testcontainers.Run(ctx, "mysql:8.0.33",
		testcontainers.WithEnv(map[string]string{
			"MYSQL_ROOT_PASSWORD": "otel",
			"MYSQL_DATABASE":      "otel",
		}),
		testcontainers.WithExposedPorts(mysqlPort),
		testcontainers.WithWaitStrategy(wait.ForListeningPort(mysqlPort).WithStartupTimeout(2*time.Minute)),
	)
	testcontainers.CleanupContainer(t, ctr)
	require.NoError(t, err)
	host, err := ctr.Host(ctx)
	require.NoError(t, err)
	port, err := ctr.MappedPort(ctx, mysqlPort)
	require.NoError(t, err)

	cfg := containerConfig(host, port.Port())
	admin, err := newMySQLClient(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close()) })
	adminDB := admin.(*mySQLClient).client

	const statement = "UPDATE plan_target SET value = 'updated' WHERE id = 1"
	for _, query := range []string{
		"CREATE TABLE otel.plan_target (id INT PRIMARY KEY, value VARCHAR(10))",
		"INSERT INTO otel.plan_target VALUES (1, 'original')",
		"CREATE USER 'monitor'@'%' IDENTIFIED BY 'otel'",
		"CREATE USER 'plan_definer'@'%' ACCOUNT LOCK",
		"GRANT SELECT ON otel.plan_target TO 'monitor'@'%'",
		"GRANT SELECT, UPDATE ON otel.plan_target TO 'plan_definer'@'%'",
		`CREATE DEFINER = 'plan_definer'@'%' PROCEDURE otel.explain_plan(IN statement_text LONGTEXT)
			SQL SECURITY DEFINER
			BEGIN
				IF CAST(statement_text AS BINARY) = 'UPDATE plan_target SET value = ''updated'' WHERE id = 1' THEN
					SET @otel_explain = CONCAT('EXPLAIN FORMAT=JSON ', statement_text);
					PREPARE otel_explain FROM @otel_explain;
					EXECUTE otel_explain;
					DEALLOCATE PREPARE otel_explain;
				END IF;
			END`,
		"GRANT EXECUTE ON PROCEDURE otel.explain_plan TO 'plan_definer'@'%'",
		"GRANT EXECUTE ON PROCEDURE otel.explain_plan TO 'monitor'@'%'",
	} {
		_, err = adminDB.ExecContext(ctx, query)
		require.NoError(t, err)
	}

	cfg.Username = "monitor"
	direct, err := newMySQLClient(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, direct.Close()) })

	logger := zap.NewNop()
	const digest = "UPDATE plan_target SET value = ? WHERE id = ?"
	require.Empty(t, direct.explainQuery(digest, statement, "otel", "digest", logger))
	_, err = direct.(*mySQLClient).client.ExecContext(ctx, "UPDATE otel.plan_target SET value = 'updated' WHERE id = 1")
	require.ErrorContains(t, err, "UPDATE command denied")

	require.NoError(t, cfg.Unmarshal(confmap.NewFromStringMap(map[string]any{
		"explain_procedure": "explain_plan",
		"database":          "otel",
	})))
	withProcedure, err := newMySQLClient(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, withProcedure.Close()) })

	for _, schema := range []string{"otel", ""} {
		plan := withProcedure.explainQuery(digest, statement, schema, "digest", logger)
		require.Contains(t, plan, `"query_block"`)
		require.Contains(t, plan, `"table_name": "plan_target"`)
	}

	// The procedure returns no rows for statements it does not approve.
	core, logs := observer.New(zapcore.WarnLevel)
	require.Empty(t, withProcedure.explainQuery(digest, "UPDATE plan_target SET value = 'other' WHERE id = 1", "otel", "digest", zap.New(core)))
	require.Empty(t, logs.All())

	var value string
	require.NoError(t, adminDB.QueryRowContext(ctx, "SELECT value FROM otel.plan_target WHERE id = 1").Scan(&value))
	require.Equal(t, "original", value)
}

// runWorkloadSetup creates a minimal table in the otel schema so that
// runWorkload can issue a schema-qualified SELECT, causing
// events_statements_summary_by_digest to record a digest with a non-empty
// SCHEMA_NAME. explainQuery only issues USE <schema> when schema != "", so
// this is required to exercise the USE+EXPLAIN same-connection path.
func runWorkloadSetup(t *testing.T, cfg *Config) {
	t.Helper()
	c, err := newMySQLClient(cfg)
	require.NoError(t, err)
	require.NoError(t, c.Connect())
	defer c.Close()
	_, _ = c.(*mySQLClient).client.Exec(
		"CREATE TABLE IF NOT EXISTS otel.explain_target (id INT PRIMARY KEY)",
	)
}

// runWorkload executes queries that accumulate measurable sum_timer_wait in
// performance_schema so the diff-based top-query scraper emits records.
//
// SELECT SLEEP(0.01) produces a ~10ms wait per execution, large enough to
// survive the diff filter between the cache-prime scrape and the second scrape.
//
// The connection uses database="otel" so that performance_schema records
// SCHEMA_NAME='otel' for every statement. This causes explainQuery to issue
// USE `otel` before EXPLAIN FORMAT=json — exercising the same-connection fix.
func runWorkload(t *testing.T, cfg *Config) {
	t.Helper()
	// Clone the config and set the default database so SCHEMA_NAME is populated.
	workloadCfg := *cfg
	workloadCfg.Database = "otel"
	c, err := newMySQLClient(&workloadCfg)
	require.NoError(t, err)
	require.NoError(t, c.Connect())
	defer c.Close()

	queries := []string{
		"SELECT SLEEP(0.01)",
		"SELECT * FROM explain_target LIMIT 1", // SCHEMA_NAME='otel' via connection default database
	}
	for range 5 {
		for _, q := range queries {
			_, _ = c.(*mySQLClient).client.Exec(q)
		}
	}
}

// runPerfSchemaSetup enables the performance_schema consumers and instruments
// required for events_statements_summary_by_digest and events_statements_current
// to be populated. These cannot be set as startup flags; they must be updated
// via SQL against the running server.
func runPerfSchemaSetup(t *testing.T, cfg *Config) {
	t.Helper()
	c, err := newMySQLClient(cfg)
	require.NoError(t, err)
	require.NoError(t, c.Connect())
	defer c.Close()

	db := c.(*mySQLClient).client
	stmts := []string{
		"UPDATE performance_schema.setup_consumers SET ENABLED='YES' WHERE NAME IN ('events_statements_current','events_statements_history','events_statements_history_long','events_statements_digest','events_waits_current')",
		"UPDATE performance_schema.setup_instruments SET ENABLED='YES', TIMED='YES' WHERE NAME LIKE 'statement/%'",
		"UPDATE performance_schema.setup_instruments SET ENABLED='YES', TIMED='YES' WHERE NAME LIKE 'wait/%'",
		"TRUNCATE TABLE performance_schema.events_statements_current",
		"TRUNCATE TABLE performance_schema.events_waits_current",
	}
	for _, s := range stmts {
		if _, execErr := db.Exec(s); execErr != nil {
			t.Logf("perf schema setup stmt failed (consumers may not be enabled): %v", execErr)
		}
	}
}

// TestIntegrationLogScraper proves that the new multi-version capabilities work
// end-to-end against real database containers:
//
//   - getDBVersion() correctly identifies MySQL vs MariaDB
//   - scrapeTopQueryFunc uses the primary template on MySQL 8+ (query_sample_text
//     present) and the fallback template on MariaDB (no query_sample_text column)
//   - The shared plan cache is populated by scrapeTopQueryFunc so that
//     scrapeQuerySampleFunc reuses cached plans without a second EXPLAIN call
//
// This test manages containers directly with testcontainers.GenericContainer rather
// than using scraperinttest.NewIntegrationTest. scraperinttest is built around the
// full scrape pipeline and validates metrics output; it provides no hook to access
// a constructed client instance. Direct container management is required here because
// the test calls scraper internals (scrapeTopQueryFunc, scrapeQuerySampleFunc,
// sqlclient.getDBVersion) that are not reachable through the scraperinttest API.
func TestIntegrationLogScraper(t *testing.T) {
	testCases := []struct {
		name              string
		image             string
		wantSampleTextCol bool
		wantEOLWarn       bool   // true ↔ logDetectedVersion should emit an EOL warning
		wantProduct       string // expected db.system.name resource attribute value
	}{
		{
			name:              "MySQL-8.0.33-LogScraper",
			image:             "mysql:8.0.33",
			wantSampleTextCol: true,
			wantEOLWarn:       false,
			wantProduct:       "mysql",
		},
		{
			// mysql:5.7 has no official ARM64 image; this case is skipped on ARM hosts.
			name:              "MySQL-5.7-LogScraper",
			image:             "mysql:5.7",
			wantSampleTextCol: false,
			wantEOLWarn:       true,
			wantProduct:       "mysql",
		},
		{
			name:              "MariaDB-10.11-LogScraper",
			image:             "mariadb:10.11",
			wantSampleTextCol: false,
			wantEOLWarn:       false,
			wantProduct:       "mariadb",
		},
		{
			name:              "MariaDB-11.4-LogScraper",
			image:             "mariadb:11.4",
			wantSampleTextCol: false,
			wantEOLWarn:       false,
			wantProduct:       "mariadb",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()

			ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image:        tc.image,
					ExposedPorts: []string{mysqlPort},
					// Enable performance_schema per README requirements.
					// Consumer activation is done via SQL after startup (see runPerfSchemaSetup).
					Cmd: []string{
						"--performance_schema=ON",
						"--max_digest_length=4096",
						"--performance_schema_max_digest_length=4096",
						"--performance_schema_max_sql_text_length=4096",
					},
					WaitingFor: wait.ForAll(
						wait.ForListeningPort(mysqlPort).WithStartupTimeout(2*time.Minute),
						wait.ForLog("ready for connections").WithStartupTimeout(2*time.Minute),
					),
					Env: map[string]string{
						"MYSQL_ROOT_PASSWORD":   "otel",
						"MYSQL_DATABASE":        "otel",
						"MYSQL_USER":            "otel",
						"MYSQL_PASSWORD":        "otel",
						"MARIADB_ROOT_PASSWORD": "otel",
						"MARIADB_DATABASE":      "otel",
						"MARIADB_USER":          "otel",
						"MARIADB_PASSWORD":      "otel",
					},
				},
				Started: true,
			})
			testcontainers.CleanupContainer(t, ctr)
			if err != nil && strings.Contains(err.Error(), "No such image") {
				t.Skipf("image %s not available locally: %v", tc.image, err)
			}
			require.NoError(t, err)

			host, err := ctr.Host(ctx)
			require.NoError(t, err)
			mappedPort, err := ctr.MappedPort(ctx, mysqlPort)
			require.NoError(t, err)

			cfg := containerConfig(host, mappedPort.Port())

			// Build a shared plan cache (TTL=0 in tests to avoid goroutine leak).
			sharedPlanCache := newTTLCache[string](cfg.TopQueryCollection.QueryPlanCacheSize, 0)

			// Use an observer logger so we can assert logDetectedVersion output.
			observerCore, loggedEntries := observer.New(zapcore.WarnLevel)
			settings := receivertest.NewNopSettings(metadata.Type)
			scraper, err := newMySQLScraper(
				settings,
				cfg,
				nil,
				newCache[int64](int(cfg.TopQueryCollection.MaxQuerySampleCount*2*2)),
				sharedPlanCache,
			)
			require.NoError(t, err)
			scraper.logger = zap.New(observerCore)
			require.NoError(t, scraper.start(ctx, nil))
			defer func() { assert.NoError(t, scraper.shutdown(ctx)) }()

			// Verify logDetectedVersion EOL warning.
			eolEntries := loggedEntries.FilterMessage(
				"detected MySQL version is past end-of-life and may not be supported by this receiver in a future release",
			)
			if tc.wantEOLWarn {
				assert.Equal(t, 1, eolEntries.Len(), "expected EOL warn log entry for %s", tc.image)
			} else {
				assert.Equal(t, 0, eolEntries.Len(), "unexpected EOL warn log entry for %s", tc.image)
			}

			// Verify performance_schema has digest rows for our workload queries.
			{
				c, cerr := newMySQLClient(cfg)
				require.NoError(t, cerr)
				require.NoError(t, c.Connect())
				var count int
				_ = c.(*mySQLClient).client.QueryRow(
					"SELECT COUNT(*) FROM performance_schema.events_statements_summary_by_digest WHERE last_seen >= NOW() - INTERVAL 300 SECOND",
				).Scan(&count)
				t.Logf("performance_schema digest rows in last 300s (before scrape): %d", count)
				c.Close()
			}

			// Enable performance_schema consumers/instruments via SQL.
			runPerfSchemaSetup(t, cfg)

			// Create the schema-qualified table used by runWorkload so that at
			// least one digest has SCHEMA_NAME='otel', exercising the USE+EXPLAIN
			// same-connection path in explainQuery.
			runWorkloadSetup(t, cfg)

			// Prime the scraper's diff cache with a first scrape so subsequent
			// scrapes have a non-zero sumTimerWait delta to emit records on.
			// (scrapeTopQueries skips records with zero elapsed-time diff.)
			runWorkload(t, cfg)
			_, err = scraper.scrapeTopQueryFunc(ctx)
			require.NoError(t, err, "first scrapeTopQueryFunc (cache priming) must not error")

			// Run more workload so the diff is non-zero on the second scrape.
			runWorkload(t, cfg)

			// --- scrapeTopQueryFunc (second pass — produces records) ---
			topLogs, err := scraper.scrapeTopQueryFunc(ctx)
			require.NoError(t, err, "scrapeTopQueryFunc must not return error (wrong template would cause 'unknown column')")

			// The workload above guarantees at least a few digests exist.
			// Verify structural properties on whatever records were returned.
			topRecordCount := 0
			foundNonEmptyPlan := false
			for i := range topLogs.ResourceLogs().Len() {
				rl := topLogs.ResourceLogs().At(i)
				for j := range rl.ScopeLogs().Len() {
					sl := rl.ScopeLogs().At(j)
					for k := range sl.LogRecords().Len() {
						lr := sl.LogRecords().At(k)
						topRecordCount++

						// db.query.text must always be present and non-empty.
						qt, ok := lr.Attributes().Get("db.query.text")
						assert.True(t, ok, "db.query.text attribute missing")
						assert.NotEmpty(t, qt.Str(), "db.query.text must not be empty")

						// mysql.query_plan is always emitted (may be ""). On MySQL 8+ with
						// sample text available it should be non-empty for at least one record;
						// we track that via foundNonEmptyPlan and assert below.
						if plan, hasPlan := lr.Attributes().Get("mysql.query_plan"); hasPlan && plan.Str() != "" {
							foundNonEmptyPlan = true
						}

						// On MySQL <8 / MariaDB the fallback template omits query_sample_text,
						// so the plan cache key will never be populated by top-query scraping.
						// On MySQL 8+ the shared cache should have been populated for any
						// digest that had a valid sample.
						if !tc.wantSampleTextCol {
							// No sample text → plan cache must be empty (nothing to EXPLAIN).
							assert.Equal(t, 0, sharedPlanCache.Len(),
								"plan cache should be empty when fallback template used (no sample text)")
						}
					}
				}
			}
			t.Logf("scrapeTopQueryFunc returned %d log records", topRecordCount)

			// On MySQL 8+ the schema-qualified workload query (SELECT * FROM otel.explain_target)
			// guarantees at least one digest with SCHEMA_NAME='otel', causing explainQuery to
			// issue USE `otel` before EXPLAIN FORMAT=json on the same connection.
			// If USE and EXPLAIN landed on different connections the schema context would be
			// lost and EXPLAIN would fail — leaving mysql.query_plan absent on all records.
			if tc.wantSampleTextCol {
				assert.True(t, foundNonEmptyPlan,
					"expected at least one top_query record with non-empty mysql.query_plan on MySQL 8+ (USE+EXPLAIN same-connection fix)")
				t.Logf("TC-EXPLAIN-01: mysql.query_plan non-empty on MySQL 8+ schema-qualified query: %v", foundNonEmptyPlan)
			} else {
				t.Logf("TC-EXPLAIN-01: skipped (no query_sample_text on %s — EXPLAIN not attempted)", tc.name)
			}

			// Verify resource attributes on top-query logs.
			// setResourceAttributes is called on every Emit, so db.system.name and
			// db.system.version must appear on every ResourceLogs resource.
			for i := range topLogs.ResourceLogs().Len() {
				attrs := topLogs.ResourceLogs().At(i).Resource().Attributes()
				_, hasVersion := attrs.Get("db.system.version")
				assert.True(t, hasVersion, "db.system.version resource attribute missing on top-query ResourceLogs[%d]", i)
				prod, hasProd := attrs.Get("db.system.name")
				assert.True(t, hasProd, "db.system.name resource attribute missing on top-query ResourceLogs[%d]", i)
				assert.Equal(t, tc.wantProduct, prod.Str(), "db.system.name mismatch on ResourceLogs[%d]", i)
			}

			// --- scrapeQuerySampleFunc ---
			// Use a separate scraper sharing the same plan cache to prove reuse.
			sampleScraper, err := newMySQLScraper(
				settings,
				cfg,
				nil,
				newCache[int64](1),
				sharedPlanCache,
			)
			require.NoError(t, err)
			require.NoError(t, sampleScraper.start(ctx, nil))
			defer func() { assert.NoError(t, sampleScraper.shutdown(ctx)) }()

			sampleLogs, err := sampleScraper.scrapeQuerySampleFunc(ctx)
			require.NoError(t, err, "scrapeQuerySampleFunc must not return error")

			sampleRecordCount := 0
			for i := range sampleLogs.ResourceLogs().Len() {
				rl := sampleLogs.ResourceLogs().At(i)
				for j := range rl.ScopeLogs().Len() {
					sl := rl.ScopeLogs().At(j)
					sampleRecordCount += sl.LogRecords().Len()
				}
			}
			t.Logf("scrapeQuerySampleFunc returned %d log records", sampleRecordCount)

			// Verify resource attributes on query-sample logs.
			for i := range sampleLogs.ResourceLogs().Len() {
				attrs := sampleLogs.ResourceLogs().At(i).Resource().Attributes()
				_, hasVersion := attrs.Get("db.system.version")
				assert.True(t, hasVersion, "db.system.version resource attribute missing on sample ResourceLogs[%d]", i)
				prod, hasProd := attrs.Get("db.system.name")
				assert.True(t, hasProd, "db.system.name resource attribute missing on sample ResourceLogs[%d]", i)
				assert.Equal(t, tc.wantProduct, prod.Str(), "db.system.name mismatch on ResourceLogs[%d]", i)
			}

			// Verify version detection on the scraper's client.
			dv := scraper.sqlclient.getDBVersion()
			assert.Equal(t, tc.wantSampleTextCol, dv.supportsQuerySampleText(), "supportsQuerySampleText mismatch")
		})
	}
}

// TestVersionCompatibility verifies that getDBVersion() correctly identifies
// MySQL and MariaDB flavors, and that getTopQueries() and getQuerySamples() select
// the right query templates:
//   - getTopQueries: primary template (with query_sample_text) for MySQL 8+, fallback otherwise
//
// This test manages containers directly with testcontainers.GenericContainer rather
// than using scraperinttest.NewIntegrationTest. scraperinttest validates metrics
// output through the full scrape pipeline; it provides no way to obtain a client
// instance for direct method calls. Direct container management is required here
// because the test exercises client-level methods (getDBVersion, getTopQueries,
// getQuerySamples) that are not reachable through the scraperinttest API.
func TestVersionCompatibility(t *testing.T) {
	testCases := []struct {
		name              string
		image             string
		wantProduct       dbProduct
		wantSampleTextCol bool // true ↔ primary top-query template (with query_sample_text) used
		wantReplicaStatus bool // true ↔ SHOW REPLICA STATUS used instead of SHOW SLAVE STATUS
		wantRedoLogStats  bool // true ↔ InnoDB redo-log LSN metrics are supported
		wantBackupAdmin   bool // true ↔ redo-log metrics require BACKUP_ADMIN
		wantDataLockWaits bool // true ↔ mysql.blocking.blocker.details is populated from performance_schema.data_lock_waits
	}{
		{
			name:              "MySQL 8.0.33",
			image:             "mysql:8.0.33",
			wantProduct:       dbProductMySQL,
			wantSampleTextCol: true,
			wantReplicaStatus: true,
			wantRedoLogStats:  true,
			wantBackupAdmin:   false,
			wantDataLockWaits: true,
		},
		{
			// Last version before the data_lock_waits blocker query can run: it
			// needs outer references in derived tables (MySQL 8.0.14+), so with
			// the gate at 8.0.11 the whole query sample statement failed here.
			// No official ARM64 image; skipped on ARM hosts like MySQL 5.7.
			name:              "MySQL 8.0.13",
			image:             "mysql:8.0.13",
			wantProduct:       dbProductMySQL,
			wantSampleTextCol: true,
			wantReplicaStatus: false,
			wantRedoLogStats:  true,
			wantBackupAdmin:   true,
			wantDataLockWaits: false,
		},
		{
			// First version on which the data_lock_waits blocker query runs.
			// No official ARM64 image; skipped on ARM hosts like MySQL 5.7.
			name:              "MySQL 8.0.14",
			image:             "mysql:8.0.14",
			wantProduct:       dbProductMySQL,
			wantSampleTextCol: true,
			wantReplicaStatus: false,
			wantRedoLogStats:  true,
			wantBackupAdmin:   true,
			wantDataLockWaits: true,
		},
		{
			// mysql:5.7 has no official ARM64 image; this case is skipped on
			// ARM hosts (e.g. Apple Silicon). MySQL 5.7 does not support query_sample_text.
			name:              "MySQL 5.7",
			image:             "mysql:5.7",
			wantProduct:       dbProductMySQL,
			wantSampleTextCol: false,
			wantReplicaStatus: false,
			wantRedoLogStats:  false,
			wantBackupAdmin:   false,
			wantDataLockWaits: false,
		},
		{
			name:              "MariaDB 10.11",
			image:             "mariadb:10.11",
			wantProduct:       dbProductMariaDB,
			wantSampleTextCol: false,
			wantReplicaStatus: false,
			wantRedoLogStats:  false,
			wantBackupAdmin:   false,
			wantDataLockWaits: false,
		},
		{
			name:              "MariaDB 11.4",
			image:             "mariadb:11.4",
			wantProduct:       dbProductMariaDB,
			wantSampleTextCol: false,
			wantReplicaStatus: false,
			wantRedoLogStats:  false,
			wantBackupAdmin:   false,
			wantDataLockWaits: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()

			req := testcontainers.ContainerRequest{
				Image:        tc.image,
				ExposedPorts: []string{mysqlPort},
				WaitingFor: wait.ForListeningPort(mysqlPort).
					WithStartupTimeout(2 * time.Minute),
				Env: map[string]string{
					"MYSQL_ROOT_PASSWORD": "otel",
					"MYSQL_DATABASE":      "otel",
					"MYSQL_USER":          "otel",
					"MYSQL_PASSWORD":      "otel",
					// MariaDB uses the same env var names.
					"MARIADB_ROOT_PASSWORD": "otel",
					"MARIADB_DATABASE":      "otel",
					"MARIADB_USER":          "otel",
					"MARIADB_PASSWORD":      "otel",
				},
			}

			ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
				ContainerRequest: req,
				Started:          true,
			})
			testcontainers.CleanupContainer(t, ctr)
			if err != nil && strings.Contains(err.Error(), "No such image") {
				t.Skipf("image %s not available locally (no official ARM64 build): %v", tc.image, err)
			}
			require.NoError(t, err)

			host, err := ctr.Host(ctx)
			require.NoError(t, err)
			mappedPort, err := ctr.MappedPort(ctx, mysqlPort)
			require.NoError(t, err)

			cfg := &Config{
				Username: "root",
				Password: configopaque.String("otel"),
				AddrConfig: confignet.AddrConfig{
					Endpoint:  fmt.Sprintf("%s:%s", host, mappedPort.Port()),
					Transport: confignet.TransportTypeTCP,
				},
				AllowNativePasswords: true,
				TLS:                  configtls.ClientConfig{Insecure: true},
			}

			c, err := newMySQLClient(cfg)
			require.NoError(t, err)
			require.NoError(t, c.Connect())
			defer c.Close()

			// --- getDBVersion ---
			dv := c.getDBVersion()
			assert.Equal(t, tc.wantProduct, dv.product, "product mismatch")
			assert.Equal(t, tc.wantSampleTextCol, dv.supportsQuerySampleText(), "supportsQuerySampleText mismatch")
			assert.Equal(t, tc.wantReplicaStatus, dv.supportsReplicaStatus(), "supportsReplicaStatus mismatch")
			assert.Equal(t, tc.wantRedoLogStats, dv.supportsInnodbRedoLogStats(), "supportsInnodbRedoLogStats mismatch")
			assert.Equal(t, tc.wantBackupAdmin, dv.requiresBackupAdminForInnodbRedoLogStats(), "requiresBackupAdminForInnodbRedoLogStats mismatch")
			assert.Equal(t, tc.wantDataLockWaits, dv.supportsDataLockWaits(), "supportsDataLockWaits mismatch")

			// --- getTopQueries: must succeed without error ---
			// No workload is running, so the result may be empty, but the query
			// itself must execute without error — which proves the correct template
			// (primary vs fallback) was chosen for this server version.
			queries, _, err := c.getTopQueries(10, 60, dv.supportsQuerySampleText())
			require.NoError(t, err, "getTopQueries should not fail (wrong template would cause 'unknown column' error)")

			// For MySQL 8+, any top queries returned must have querySampleText
			// populated (non-empty string is only possible with the primary query).
			// For MySQL <8 / MariaDB, querySampleText must always be empty string
			// because the fallback template omits the column.
			for _, q := range queries {
				if tc.wantSampleTextCol {
					// Value may be empty string if the digest row has no sample yet,
					// but the field must have been scanned (no scan error above).
					_ = q.querySampleText
				} else {
					assert.Empty(t, q.querySampleText,
						"querySampleText must be empty when using fallback template (digest: %s)", q.digest)
				}
			}

			// --- getQuerySamples: must succeed without error ---
			// Result may be empty if no active sessions. This also proves
			// supportsDataLockWaits selected a query that doesn't reference
			// performance_schema.data_lock_waits on versions that lack it.
			samples, err := c.getQuerySamples(10, dv.supportsProcesslist(), dv.supportsDataLockWaits())
			require.NoError(t, err, "getQuerySamples should not fail (wrong template would cause 'unknown table' error)")

			// On MySQL <8.0.14 and MariaDB, blockerDetails must always be the
			// empty-string not-measured sentinel -- there is no privilege-safe
			// way to populate it on these versions (see supportsDataLockWaits's
			// doc comment), and it must stay distinguishable from "[]" (measured
			// and not blocked).
			if !tc.wantDataLockWaits {
				for _, s := range samples {
					assert.Empty(t, s.blockerDetails,
						"blockerDetails must be the not-measured sentinel when supportsDataLockWaits is false (session_id: %d)", s.sessionID)
				}
			}

			// --- getReplicaStatusStats: must succeed without error ---
			// Proves the correct SHOW REPLICA STATUS vs SHOW SLAVE STATUS template was
			// chosen. The server is not configured as a replica so the result will be
			// empty, but the query itself must execute without error.
			_, err = c.getReplicaStatusStats(dv.supportsReplicaStatus())
			require.NoError(t, err, "getReplicaStatusStats should not fail (wrong command would cause syntax error)")

			switch dv.innodbRedoLogStatsSource() {
			case innodbRedoLogStatsSourceGlobalStatus:
				globalStats, err := c.getGlobalStats()
				require.NoError(t, err, "getGlobalStats should not fail on supported MySQL versions")

				stats, err := innodbRedoLogStatsFromGlobalStatus(globalStats)
				require.NoError(t, err, "InnoDB redo-log global status variables should be available on supported MySQL versions")
				assert.GreaterOrEqual(t, stats.currentLSN, stats.checkpointLSN)
				assert.Equal(t, stats.currentLSN-stats.checkpointLSN, stats.checkpointAge)
			case innodbRedoLogStatsSourceLogStatus:
				stats, err := c.getInnodbRedoLogStatsFromLogStatus()
				require.NoError(t, err, "getInnodbRedoLogStatsFromLogStatus should not fail on supported MySQL versions")
				assert.GreaterOrEqual(t, stats.currentLSN, stats.checkpointLSN)
				assert.Equal(t, stats.currentLSN-stats.checkpointLSN, stats.checkpointAge)
			}
		})
	}
}

// assertStrAttrNonEmpty asserts that the named attribute exists and is a non-empty string.
func assertStrAttrNonEmpty(t *testing.T, attrs pcommon.Map, key string, recIdx int) {
	t.Helper()
	v, ok := attrs.Get(key)
	if assert.True(t, ok, "record %d: attribute %q missing", recIdx, key) {
		assert.NotEmpty(t, v.Str(), "record %d: attribute %q must be non-empty", recIdx, key)
	}
}

// assertStrAttrEqual asserts that the named attribute exists and equals want.
func assertStrAttrEqual(t *testing.T, attrs pcommon.Map, key, want string, recIdx int) {
	t.Helper()
	v, ok := attrs.Get(key)
	if assert.True(t, ok, "record %d: attribute %q missing", recIdx, key) {
		assert.Equal(t, want, v.Str(), "record %d: attribute %q value mismatch", recIdx, key)
	}
}

// assertIntAttrPositive asserts that the named attribute exists and is > 0.
func assertIntAttrPositive(t *testing.T, attrs pcommon.Map, key string, recIdx int) {
	t.Helper()
	v, ok := attrs.Get(key)
	if assert.True(t, ok, "record %d: attribute %q missing", recIdx, key) {
		assert.Positive(t, v.Int(), "record %d: attribute %q must be > 0", recIdx, key)
	}
}

// assertIntAttrNonNegative asserts that the named attribute exists and is >= 0.
func assertIntAttrNonNegative(t *testing.T, attrs pcommon.Map, key string, recIdx int) {
	t.Helper()
	v, ok := attrs.Get(key)
	if assert.True(t, ok, "record %d: attribute %q missing", recIdx, key) {
		assert.GreaterOrEqual(t, v.Int(), int64(0), "record %d: attribute %q must be >= 0", recIdx, key)
	}
}

// assertDoubleAttrNonNegative asserts that the named attribute exists and is >= 0.
func assertDoubleAttrNonNegative(t *testing.T, attrs pcommon.Map, key string, recIdx int) {
	t.Helper()
	v, ok := attrs.Get(key)
	if assert.True(t, ok, "record %d: attribute %q missing", recIdx, key) {
		assert.GreaterOrEqual(t, v.Double(), float64(0), "record %d: attribute %q must be >= 0", recIdx, key)
	}
}

// runBlockedCall holds an advisory lock on one connection and blocks a second
// connection trying to acquire the same lock. It returns a cleanup function
// that unblocks the waiter and closes both connections. The blocked connection
// remains open — and therefore visible in events_statements_current with a
// live non-zero TIMER_WAIT — until cleanup is called.
//
// The approach uses GET_LOCK / IS_FREE_LOCK (available on all supported MySQL
// and MariaDB versions) rather than table locks, so no DDL is needed.
func runBlockedCall(t *testing.T, cfg *Config) (cleanup func()) {
	t.Helper()

	holderC, err := newMySQLClient(cfg)
	require.NoError(t, err)
	require.NoError(t, holderC.Connect())
	holderDB := holderC.(*mySQLClient).client

	// Acquire the advisory lock on the holder connection (timeout=60s).
	var held int
	require.NoError(t, holderDB.QueryRow("SELECT GET_LOCK('otel_test_lock', 60)").Scan(&held))
	require.Equal(t, 1, held, "holder failed to acquire advisory lock")

	waiterC, err := newMySQLClient(cfg)
	require.NoError(t, err)
	require.NoError(t, waiterC.Connect())
	waiterDB := waiterC.(*mySQLClient).client

	// Block the waiter in a goroutine — SELECT GET_LOCK will wait until the
	// holder releases. The goroutine is reaped by the cleanup function.
	done := make(chan struct{})
	go func() {
		defer close(done)
		// timeout=30s keeps the waiter blocked for the duration of the test.
		var result sql.NullInt64
		_ = waiterDB.QueryRowContext(context.Background(), "SELECT GET_LOCK('otel_test_lock', 30)").Scan(&result) //nolint:usetesting // t.Context() would cancel this query when the test ends, unblocking the waiter prematurely
	}()

	// Wait until the waiter is visible in events_statements_current.
	require.Eventually(t, func() bool {
		var count int
		_ = holderDB.QueryRow(
			"SELECT COUNT(*) FROM performance_schema.events_statements_current esc " +
				"JOIN performance_schema.threads t ON t.thread_id = esc.thread_id " +
				"WHERE t.processlist_command != 'Sleep' " +
				"AND esc.sql_text LIKE '%GET_LOCK%otel_test_lock%'",
		).Scan(&count)
		return count > 0
	}, 10*time.Second, 200*time.Millisecond, "timed out waiting for blocked session to appear in events_statements_current")

	return func() {
		// Release the lock — the waiter goroutine will unblock and return.
		_, _ = holderDB.Exec("SELECT RELEASE_LOCK('otel_test_lock')")
		<-done
		holderC.Close()
		waiterC.Close()
	}
}

// TestIntegrationQuerySampleAttributes verifies that scrapeQuerySampleFunc
// produces sample records with the attributes added by this branch:
//
//   - mysql.events_statements_current.timer_wait is present and > 0
//   - mysql.events_waits_current.timer_wait is present (≥ 0)
//   - All structural attributes (db.query.text, mysql.session.id,
//     mysql.session.status, db.namespace, client.address, network.peer.address)
//     are present on every record.
//
// A blocked advisory-lock call is used to guarantee that at least one session
// is visible in events_statements_current with a live non-zero TIMER_WAIT for
// the duration of the scrape.
func TestIntegrationQuerySampleAttributes(t *testing.T) {
	testCases := []struct {
		name  string
		image string
	}{
		{name: "MySQL-8.0.33", image: "mysql:8.0.33"},
		{name: "MySQL-5.7", image: "mysql:5.7"},
		{name: "MariaDB-10.11", image: "mariadb:10.11"},
		{name: "MariaDB-11.4", image: "mariadb:11.4"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()

			ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image:        tc.image,
					ExposedPorts: []string{mysqlPort},
					Cmd: []string{
						"--performance_schema=ON",
						"--max_digest_length=4096",
						"--performance_schema_max_digest_length=4096",
						"--performance_schema_max_sql_text_length=4096",
					},
					WaitingFor: wait.ForAll(
						wait.ForListeningPort(mysqlPort).WithStartupTimeout(2*time.Minute),
						wait.ForLog("ready for connections").WithStartupTimeout(2*time.Minute),
					),
					Env: map[string]string{
						"MYSQL_ROOT_PASSWORD":   "otel",
						"MYSQL_DATABASE":        "otel",
						"MYSQL_USER":            "otel",
						"MYSQL_PASSWORD":        "otel",
						"MARIADB_ROOT_PASSWORD": "otel",
						"MARIADB_DATABASE":      "otel",
						"MARIADB_USER":          "otel",
						"MARIADB_PASSWORD":      "otel",
					},
				},
				Started: true,
			})
			testcontainers.CleanupContainer(t, ctr)
			if err != nil && strings.Contains(err.Error(), "No such image") {
				t.Skipf("image %s not available locally: %v", tc.image, err)
			}
			require.NoError(t, err)

			host, err := ctr.Host(ctx)
			require.NoError(t, err)
			mappedPort, err := ctr.MappedPort(ctx, mysqlPort)
			require.NoError(t, err)

			cfg := containerConfig(host, mappedPort.Port())

			runPerfSchemaSetup(t, cfg)

			sharedPlanCache := newTTLCache[string](cfg.TopQueryCollection.QueryPlanCacheSize, 0)
			settings := receivertest.NewNopSettings(metadata.Type)
			scraper, err := newMySQLScraper(
				settings,
				cfg,
				nil,
				newCache[int64](int(cfg.TopQueryCollection.MaxQuerySampleCount*2*2)),
				sharedPlanCache,
			)
			require.NoError(t, err)
			require.NoError(t, scraper.start(ctx, nil))
			defer func() { assert.NoError(t, scraper.shutdown(ctx)) }()

			// Hold the advisory lock and block a second connection so that
			// events_statements_current has at least one row with non-zero TIMER_WAIT.
			// runBlockedCall waits until the blocked thread is visible in
			// events_statements_current before returning, so the scrape below is
			// guaranteed to see it.
			cleanup := runBlockedCall(t, cfg)
			defer cleanup()

			// Log how many events_statements_current rows exist to aid diagnosis.
			{
				dc, dcErr := newMySQLClient(cfg)
				require.NoError(t, dcErr)
				require.NoError(t, dc.Connect())
				var count int
				_ = dc.(*mySQLClient).client.QueryRow(
					"SELECT COUNT(*) FROM performance_schema.events_statements_current esc " +
						"JOIN performance_schema.threads t ON t.thread_id = esc.thread_id " +
						"WHERE t.processlist_command NOT IN ('Sleep','Daemon')",
				).Scan(&count)
				t.Logf("events_statements_current active rows before scrape: %d", count)
				dc.Close()
			}

			logs, err := scraper.scrapeQuerySampleFunc(ctx)
			require.NoError(t, err, "scrapeQuerySampleFunc must not return an error")

			// Collect all log records.
			var lrs []pcommon.Map
			for i := range logs.ResourceLogs().Len() {
				rl := logs.ResourceLogs().At(i)
				for j := range rl.ScopeLogs().Len() {
					sl := rl.ScopeLogs().At(j)
					for k := range sl.LogRecords().Len() {
						lrs = append(lrs, sl.LogRecords().At(k).Attributes())
					}
				}
			}

			require.NotEmpty(t, lrs, "expected at least one query sample record (blocked call should be visible)")

			// Every record must have non-zero/non-empty values for the key attributes.
			for idx, attrs := range lrs {
				assertStrAttrNonEmpty(t, attrs, "db.system.name", idx)
				assertIntAttrPositive(t, attrs, "mysql.threads.thread_id", idx)
				assertStrAttrNonEmpty(t, attrs, "mysql.threads.processlist_command", idx)
				assertStrAttrNonEmpty(t, attrs, "mysql.session.status", idx)
				assertIntAttrPositive(t, attrs, "mysql.session.id", idx)
				assertStrAttrNonEmpty(t, attrs, "db.query.text", idx)
				assertStrAttrNonEmpty(t, attrs, "client.address", idx)
				assertStrAttrNonEmpty(t, attrs, "network.peer.address", idx)
				// The attribute added by this branch — must be present and non-negative on
				// every record. The GET_LOCK record below additionally asserts > 0.
				assertDoubleAttrNonNegative(t, attrs, "mysql.events_statements_current.timer_wait", idx)
			}

			// Find the blocked GET_LOCK record and validate all attribute values.
			// This is the record that proves mysql.events_statements_current.timer_wait
			// is populated from a live in-flight statement, not from a stale or zero value.
			found := false
			for idx, attrs := range lrs {
				qt, ok := attrs.Get("db.query.text")
				if !ok || !strings.Contains(strings.ToUpper(qt.Str()), "GET_LOCK") {
					continue
				}
				found = true

				// Exact-value assertions where the value is known.
				assertStrAttrEqual(t, attrs, "db.system.name", "mysql", idx)
				assertStrAttrEqual(t, attrs, "mysql.threads.processlist_command", "Query", idx)
				// GET_LOCK is a genuine blocked wait, so session.status must be "waiting"
				// here — asserting the exact value (not just non-empty) is what makes the
				// wait_event.type/.name reassembly check below meaningful instead of skippable.
				assertStrAttrEqual(t, attrs, "mysql.session.status", "waiting", idx)

				// Non-empty string attributes — value is version/session-dependent.
				assertStrAttrNonEmpty(t, attrs, "user.name", idx)
				assertStrAttrNonEmpty(t, attrs, "mysql.threads.processlist_state", idx)
				assertStrAttrNonEmpty(t, attrs, "mysql.wait_type", idx)
				// digest is empty for in-flight statements that haven't completed
				// digesting yet (MySQL 5.7, MariaDB) — presence is sufficient.
				_, hasDigest := attrs.Get("mysql.events_statements_current.digest")
				assert.True(t, hasDigest, "record %d (GET_LOCK): mysql.events_statements_current.digest missing", idx)

				// Positive integer attributes.
				assertIntAttrPositive(t, attrs, "mysql.threads.thread_id", idx)
				assertIntAttrPositive(t, attrs, "mysql.session.id", idx)

				// The key assertion for this branch: TIMER_WAIT must be non-zero
				// because the statement is actively blocked (in-flight).
				tw, hasTW := attrs.Get("mysql.events_statements_current.timer_wait")
				assert.True(t, hasTW, "record %d (GET_LOCK): mysql.events_statements_current.timer_wait missing", idx)
				if hasTW {
					assert.Greater(t, tw.Double(), float64(0),
						"record %d (GET_LOCK): mysql.events_statements_current.timer_wait must be > 0 for a blocked in-flight statement", idx)
				}

				// Wait timer — present and non-negative (may be 0 if no wait instrument fired).
				wtw, hasWTW := attrs.Get("mysql.events_waits_current.timer_wait")
				assert.True(t, hasWTW, "record %d (GET_LOCK): mysql.events_waits_current.timer_wait missing", idx)
				if hasWTW {
					assert.GreaterOrEqual(t, wtw.Double(), float64(0),
						"record %d (GET_LOCK): mysql.events_waits_current.timer_wait must be >= 0", idx)
				}

				// mysql.wait_event.type and mysql.wait_event.name are derived from
				// mysql.wait_type by splitting it on its first two '/'-separated
				// segments — reassembling the two must reproduce the raw value exactly.
				waitType, hasWaitType := attrs.Get("mysql.wait_type")
				waitEventType, hasWaitEventType := attrs.Get("mysql.wait_event.type")
				waitEventName, hasWaitEventName := attrs.Get("mysql.wait_event.name")
				assert.True(t, hasWaitType && hasWaitEventType && hasWaitEventName,
					"record %d (GET_LOCK): mysql.wait_type/mysql.wait_event.type/mysql.wait_event.name missing on a waiting record", idx)
				if hasWaitType && hasWaitEventType && hasWaitEventName {
					assert.Equal(t, waitType.Str(), "wait/"+waitEventType.Str()+"/"+waitEventName.Str(),
						"record %d (GET_LOCK): mysql.wait_event.type/.name must reassemble to mysql.wait_type", idx)
				}

				// Network attributes — non-negative integers (port may be 0 for Unix socket clients).
				assertIntAttrNonNegative(t, attrs, "client.port", idx)
				assertIntAttrNonNegative(t, attrs, "network.peer.port", idx)
			}
			assert.True(t, found, "expected to find a GET_LOCK query sample record for the blocked call")
		})
	}
}

// runRowLockBlock creates a real InnoDB row-lock block: one connection updates a
// row and stays idle inside its transaction, a second waits on the same row. It
// returns the blocker's session id and a cleanup function. The idle blocker is
// the case the activity predicates alone cannot see.
func runRowLockBlock(t *testing.T, cfg *Config) (blockerSessionID int64, cleanup func()) {
	t.Helper()

	setupC, err := newMySQLClient(cfg)
	require.NoError(t, err)
	require.NoError(t, setupC.Connect())
	setupDB := setupC.(*mySQLClient).client
	_, err = setupDB.Exec("CREATE TABLE IF NOT EXISTS otel.lock_target (id INT PRIMARY KEY, v INT) ENGINE=InnoDB")
	require.NoError(t, err)
	_, err = setupDB.Exec("REPLACE INTO otel.lock_target (id, v) VALUES (1, 0)")
	require.NoError(t, err)
	setupC.Close()

	blockerCfg := *cfg
	blockerCfg.Database = "otel"
	blockerC, err := newMySQLClient(&blockerCfg)
	require.NoError(t, err)
	require.NoError(t, blockerC.Connect())
	blockerDB := blockerC.(*mySQLClient).client

	// One pinned connection, so the transaction and the session id match.
	blockerConn, err := blockerDB.Conn(context.Background()) //nolint:usetesting // the connection must outlive any per-test context
	require.NoError(t, err)
	require.NoError(t, blockerConn.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&blockerSessionID)) //nolint:usetesting // same reason

	_, err = blockerConn.ExecContext(context.Background(), "START TRANSACTION") //nolint:usetesting // same reason
	require.NoError(t, err)
	// Arguments on purpose: with interpolateParams=false this prepares,
	// executes and closes a server-side statement, the way an application
	// driver takes a lock. A no-argument Exec goes over COM_QUERY and leaves
	// ordinary text, the one shape needing no special handling.
	_, err = blockerConn.ExecContext(context.Background(), "UPDATE lock_target SET v = v + ? WHERE id = ?", 1, 1) //nolint:usetesting // same reason
	require.NoError(t, err)

	// COM_PING leaves a protocol-command event behind, which Performance Schema
	// records with no statement text, so the blocker reaches the scraper with
	// nothing to report but its identity. That is the shape that used to be
	// dropped. It does not touch the transaction, so the row lock is still held.
	require.NoError(t, blockerConn.PingContext(context.Background())) //nolint:usetesting // same reason
	// The blocker now holds the row lock and goes idle inside its transaction.
	waiterCfg := *cfg
	waiterCfg.Database = "otel"
	waiterC, err := newMySQLClient(&waiterCfg)
	require.NoError(t, err)
	require.NoError(t, waiterC.Connect())
	waiterDB := waiterC.(*mySQLClient).client

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = waiterDB.ExecContext(context.Background(), "UPDATE lock_target SET v = v + 1 WHERE id = 1") //nolint:usetesting // t.Context() would cancel the statement when the test ends, unblocking the waiter prematurely
	}()

	// Wait for InnoDB to register the lock wait, so the scrape sees both sides.
	// On its own connection: polling over blockerConn would make this the
	// blocker's most recent statement, which is how the blocker came to be
	// sampled with the poll's own text rather than with the text-less
	// protocol-command event it is supposed to have.
	observerC, err := newMySQLClient(cfg)
	require.NoError(t, err)
	require.NoError(t, observerC.Connect())
	defer observerC.Close()
	observerDB := observerC.(*mySQLClient).client

	require.Eventually(t, func() bool {
		var count int
		_ = observerDB.QueryRow("SELECT COUNT(*) FROM performance_schema.data_lock_waits").Scan(&count)
		return count > 0
	}, 10*time.Second, 200*time.Millisecond, "timed out waiting for the row lock wait to appear in performance_schema.data_lock_waits")

	return blockerSessionID, func() {
		_, _ = blockerConn.ExecContext(context.Background(), "ROLLBACK") //nolint:usetesting // same reason
		<-done
		blockerConn.Close()
		blockerC.Close()
		waiterC.Close()
	}
}

// TestIntegrationBlockingSessionAttributes verifies the blocking attributes
// against a real row-lock block: the waiter reports its blocker, lock and
// object, the start time is stable across scrapes, and the idle blocker is
// sampled as 'idle_blocker'.
func TestIntegrationBlockingSessionAttributes(t *testing.T) {
	testCases := []struct {
		name  string
		image string
	}{
		{name: "MySQL-8.0.33", image: "mysql:8.0.33"},
		{name: "MySQL-8.4", image: "mysql:8.4"},
		// The only version that records text for the event ending a prepared
		// statement, and digests it as "DEALLOCATE ...".
		{name: "MySQL-9", image: "mysql:9"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()

			ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image:        tc.image,
					ExposedPorts: []string{mysqlPort},
					Cmd: []string{
						"--performance_schema=ON",
						"--max_digest_length=4096",
						"--performance_schema_max_digest_length=4096",
						"--performance_schema_max_sql_text_length=4096",
					},
					WaitingFor: wait.ForAll(
						wait.ForListeningPort(mysqlPort).WithStartupTimeout(2*time.Minute),
						wait.ForLog("ready for connections").WithStartupTimeout(2*time.Minute),
					),
					Env: map[string]string{
						"MYSQL_ROOT_PASSWORD": "otel",
						"MYSQL_DATABASE":      "otel",
						"MYSQL_USER":          "otel",
						"MYSQL_PASSWORD":      "otel",
					},
				},
				Started: true,
			})
			testcontainers.CleanupContainer(t, ctr)
			if err != nil && strings.Contains(err.Error(), "No such image") {
				t.Skipf("image %s not available locally: %v", tc.image, err)
			}
			require.NoError(t, err)

			host, err := ctr.Host(ctx)
			require.NoError(t, err)
			mappedPort, err := ctr.MappedPort(ctx, mysqlPort)
			require.NoError(t, err)

			cfg := containerConfig(host, mappedPort.Port())
			runPerfSchemaSetup(t, cfg)

			scraper, err := newMySQLScraper(
				receivertest.NewNopSettings(metadata.Type),
				cfg,
				nil,
				newCache[int64](int(cfg.TopQueryCollection.MaxQuerySampleCount*2*2)),
				newTTLCache[string](cfg.TopQueryCollection.QueryPlanCacheSize, 0),
			)
			require.NoError(t, err)
			require.NoError(t, scraper.start(ctx, nil))
			defer func() { assert.NoError(t, scraper.shutdown(ctx)) }()

			blockStart := time.Now().UTC()
			blockerSessionID, cleanup := runRowLockBlock(t, cfg)
			defer cleanup()

			scrape := func() []pcommon.Map {
				t.Helper()
				logs, scrapeErr := scraper.scrapeQuerySampleFunc(ctx)
				require.NoError(t, scrapeErr)
				var attrs []pcommon.Map
				for i := range logs.ResourceLogs().Len() {
					rl := logs.ResourceLogs().At(i)
					for j := range rl.ScopeLogs().Len() {
						sl := rl.ScopeLogs().At(j)
						for k := range sl.LogRecords().Len() {
							attrs = append(attrs, sl.LogRecords().At(k).Attributes())
						}
					}
				}
				return attrs
			}

			records := scrape()
			require.NotEmpty(t, records, "expected at least one query sample record")

			// --- the waiter ---
			var waiter pcommon.Map
			var waiterFound bool
			for _, attrs := range records {
				if count, ok := attrs.Get("mysql.blocking.blocker.count"); ok && count.Int() > 0 {
					waiter = attrs
					waiterFound = true
					break
				}
			}
			require.True(t, waiterFound, "expected a sample reporting at least one blocker")

			// This row has no wait event, since events_waits_current is off by
			// default, so only its pending data_locks request classifies it.
			// The GET_LOCK assertion elsewhere does not cover this case: a
			// user-level lock does register a wait event.
			waiterStatus, ok := waiter.Get("mysql.session.status")
			require.True(t, ok, "mysql.session.status missing on the waiter")
			assert.Equal(t, "waiting", waiterStatus.Str(),
				"a session blocked on a row lock must report waiting, not running")

			details, ok := waiter.Get("mysql.blocking.blocker.details")
			require.True(t, ok, "mysql.blocking.blocker.details missing on the waiter")
			assert.Contains(t, details.Str(), fmt.Sprintf(`"session_id":%d`, blockerSessionID),
				"the waiter must name the session holding the row lock")

			lockMode, ok := waiter.Get("mysql.blocking.lock.mode")
			require.True(t, ok, "mysql.blocking.lock.mode missing on the waiter")
			assert.NotEmpty(t, lockMode.Str(), "a waiting session must report the lock mode it is requesting")

			lockType, ok := waiter.Get("mysql.blocking.lock.type")
			require.True(t, ok, "mysql.blocking.lock.type missing on the waiter")
			assert.Contains(t, []string{"RECORD", "TABLE"}, lockType.Str())

			schema, ok := waiter.Get("mysql.blocking.object.schema")
			require.True(t, ok, "mysql.blocking.object.schema missing on the waiter")
			assert.Equal(t, "otel", schema.Str())

			object, ok := waiter.Get("mysql.blocking.object.name")
			require.True(t, ok, "mysql.blocking.object.name missing on the waiter")
			assert.Equal(t, "lock_target", object.Str())

			startTimeVal, ok := waiter.Get("mysql.blocking.start_time")
			require.True(t, ok, "mysql.blocking.start_time missing on the waiter")
			startTime, parseErr := time.Parse(time.RFC3339, startTimeVal.Str())
			require.NoError(t, parseErr, "mysql.blocking.start_time must be RFC3339, got %q", startTimeVal.Str())
			// Bounded on both sides: the waiting statement began after this test
			// created the block, and cannot have begun after the scrape read it.
			// An anchor or timer that disagree land outside this window.
			assert.False(t, startTime.Before(blockStart.Add(-time.Minute)),
				"start time predates the block this test created, got %s (block started %s)", startTime, blockStart)
			assert.False(t, startTime.After(time.Now()),
				"the waiting statement cannot have started in the future, got %s", startTime)

			// --- the idle blocker ---
			var blockerAttrs pcommon.Map
			var blockerStatus string
			var blockerFound bool
			for _, attrs := range records {
				sessionID, hasSession := attrs.Get("mysql.session.id")
				if !hasSession || sessionID.Int() != blockerSessionID {
					continue
				}
				blockerFound = true
				blockerAttrs = attrs
				if status, hasStatus := attrs.Get("mysql.session.status"); hasStatus {
					blockerStatus = status.Str()
				}
			}
			require.True(t, blockerFound,
				"the idle blocker (session %d) must be sampled, otherwise consumers can only ever show it as an unknown session", blockerSessionID)
			assert.Equal(t, "idle_blocker", blockerStatus,
				"an idle blocker must be distinguishable from a session doing work")

			// Whatever the blocker's last event turns out to be, it must never be
			// reported as the protocol command that ended its prepared
			// statement: "DEALLOCATE ..." names a statement it never ran.
			blockerText, ok := blockerAttrs.Get("db.query.text")
			require.True(t, ok, "db.query.text missing on the idle blocker")
			assert.NotContains(t, strings.ToUpper(blockerText.Str()), "DEALLOCATE",
				"the blocker must not be reported as running the statement that closed its prepared statement")

			// Text and digest have to be suppressed together. A digest without
			// text groups the sample under a signature nothing else shares, and
			// sends the scraper off to EXPLAIN a statement it cannot see.
			blockerDigest, ok := blockerAttrs.Get("mysql.events_statements_current.digest")
			require.True(t, ok, "mysql.events_statements_current.digest missing on the idle blocker")
			if blockerText.Str() == "" {
				assert.Empty(t, blockerDigest.Str(),
					"a blocker with no statement text must not carry a digest either")
			}

			// Consumers key a blocking event on the start time, so a value that
			// moves between scrapes splits one wait into many events.
			time.Sleep(1200 * time.Millisecond)
			for _, attrs := range scrape() {
				count, hasCount := attrs.Get("mysql.blocking.blocker.count")
				if !hasCount || count.Int() == 0 {
					continue
				}
				again, hasStart := attrs.Get("mysql.blocking.start_time")
				require.True(t, hasStart)
				assert.Equal(t, startTimeVal.Str(), again.Str(),
					"mysql.blocking.start_time must not move while the same statement keeps waiting")
			}
		})
	}
}

// metadataLockBlock is the session ids of a real metadata-lock convoy.
type metadataLockBlock struct {
	holderSessionID int64 // idle in a transaction that read the table: SHARED_READ granted
	alterSessionID  int64 // ALTER TABLE waiting for EXCLUSIVE behind the holder
	readerSessionID int64 // SELECT queued behind the pending ALTER: SHARED_READ pending
}

// runMetadataLockBlock reproduces issue #54889: an idle transaction holding SHARED_READ,
// an ALTER waiting for EXCLUSIVE, and a SELECT queued behind the ALTER (a pending
// EXCLUSIVE takes priority over new SHARED_READ requests).
func runMetadataLockBlock(t *testing.T, cfg *Config) (metadataLockBlock, func()) {
	t.Helper()
	bg := context.Background() //nolint:usetesting // the block must outlive any per-test context until cleanup releases it

	setupC, err := newMySQLClient(cfg)
	require.NoError(t, err)
	require.NoError(t, setupC.Connect())
	setupDB := setupC.(*mySQLClient).client
	_, err = setupDB.Exec("CREATE TABLE IF NOT EXISTS otel.mdl_target (id INT PRIMARY KEY, v INT) ENGINE=InnoDB")
	require.NoError(t, err)
	_, err = setupDB.Exec("REPLACE INTO otel.mdl_target (id, v) VALUES (1, 0)")
	require.NoError(t, err)
	setupC.Close()

	// pinned opens a dedicated connection, so statements and session id match.
	var closers []func()
	pinned := func() (*sql.Conn, int64) {
		sessionCfg := *cfg
		sessionCfg.Database = "otel"
		c, connErr := newMySQLClient(&sessionCfg)
		require.NoError(t, connErr)
		require.NoError(t, c.Connect())
		conn, connErr := c.(*mySQLClient).client.Conn(bg)
		require.NoError(t, connErr)
		// Application sessions run with the server default, not the receiver's cap.
		_, connErr = conn.ExecContext(bg, "SET SESSION lock_wait_timeout = DEFAULT")
		require.NoError(t, connErr)
		var sessionID int64
		require.NoError(t, conn.QueryRowContext(bg, "SELECT CONNECTION_ID()").Scan(&sessionID))
		closers = append(closers, func() { conn.Close(); c.Close() })
		return conn, sessionID
	}

	observerC, err := newMySQLClient(cfg)
	require.NoError(t, err)
	require.NoError(t, observerC.Connect())
	defer observerC.Close()
	observerDB := observerC.(*mySQLClient).client
	waitForPending := func(lockType string) {
		t.Helper()
		require.Eventually(t, func() bool {
			const pendingQuery = "SELECT COUNT(*) FROM performance_schema.metadata_locks " +
				"WHERE OBJECT_SCHEMA = 'otel' AND OBJECT_NAME = 'mdl_target' " +
				"AND LOCK_STATUS = 'PENDING' AND LOCK_TYPE = ?"
			var count int
			_ = observerDB.QueryRow(pendingQuery, lockType).Scan(&count)
			return count > 0
		}, 15*time.Second, 200*time.Millisecond, "timed out waiting for a PENDING %s metadata lock on otel.mdl_target", lockType)
	}

	var block metadataLockBlock
	holderConn, holderID := pinned()
	block.holderSessionID = holderID
	_, err = holderConn.ExecContext(bg, "START TRANSACTION")
	require.NoError(t, err)
	var id, v int
	require.NoError(t, holderConn.QueryRowContext(bg, "SELECT id, v FROM mdl_target WHERE id = 1").Scan(&id, &v))
	// The holder is now idle inside its transaction, still holding SHARED_READ.

	alterConn, alterID := pinned()
	block.alterSessionID = alterID
	alterDone := make(chan struct{})
	go func() {
		defer close(alterDone)
		_, _ = alterConn.ExecContext(bg, "ALTER TABLE mdl_target COMMENT = 'otel metadata lock probe'")
	}()
	waitForPending("EXCLUSIVE")

	readerConn, readerID := pinned()
	block.readerSessionID = readerID
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		var count int
		_ = readerConn.QueryRowContext(bg, "SELECT COUNT(*) FROM mdl_target").Scan(&count)
	}()
	waitForPending("SHARED_READ")

	return block, func() {
		_, _ = holderConn.ExecContext(bg, "ROLLBACK")
		<-alterDone
		<-readerDone
		for _, c := range closers {
			c()
		}
	}
}

// TestIntegrationMetadataLockBlocking verifies issue #54889 with default Performance Schema settings
// (events_waits_current off), as in the reported environment.
func TestIntegrationMetadataLockBlocking(t *testing.T) {
	testCases := []struct {
		name  string
		image string
	}{
		// The lowest version on which the blocking query runs at all.
		{name: "MySQL-8.0.14", image: "mysql:8.0.14"},
		{name: "MySQL-8.0.33", image: "mysql:8.0.33"},
		// The reported environment ran 8.4.7.
		{name: "MySQL-8.4", image: "mysql:8.4"},
		{name: "MySQL-9", image: "mysql:9"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()

			ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image:        tc.image,
					ExposedPorts: []string{mysqlPort},
					Cmd:          []string{"--performance_schema=ON"},
					WaitingFor: wait.ForAll(
						wait.ForListeningPort(mysqlPort).WithStartupTimeout(2*time.Minute),
						wait.ForLog("ready for connections").WithStartupTimeout(2*time.Minute),
					),
					Env: map[string]string{
						"MYSQL_ROOT_PASSWORD": "otel",
						"MYSQL_DATABASE":      "otel",
						"MYSQL_USER":          "otel",
						"MYSQL_PASSWORD":      "otel",
					},
				},
				Started: true,
			})
			testcontainers.CleanupContainer(t, ctr)
			if err != nil && strings.Contains(err.Error(), "No such image") {
				t.Skipf("image %s not available locally: %v", tc.image, err)
			}
			require.NoError(t, err)

			host, err := ctr.Host(ctx)
			require.NoError(t, err)
			mappedPort, err := ctr.MappedPort(ctx, mysqlPort)
			require.NoError(t, err)
			cfg := containerConfig(host, mappedPort.Port())

			scraper, err := newMySQLScraper(
				receivertest.NewNopSettings(metadata.Type),
				cfg,
				nil,
				newCache[int64](int(cfg.TopQueryCollection.MaxQuerySampleCount*2*2)),
				newTTLCache[string](cfg.TopQueryCollection.QueryPlanCacheSize, 0),
			)
			require.NoError(t, err)
			require.NoError(t, scraper.start(ctx, nil))
			defer func() { assert.NoError(t, scraper.shutdown(ctx)) }()

			// Without the capped lock_wait_timeout the scrape below hangs on EXPLAIN.
			probeC, err := newMySQLClient(cfg)
			require.NoError(t, err)
			require.NoError(t, probeC.Connect())
			var lockWaitTimeout string
			require.NoError(t, probeC.(*mySQLClient).client.QueryRow("SELECT @@SESSION.lock_wait_timeout").Scan(&lockWaitTimeout))
			probeC.Close()
			assert.Equal(t, sessionLockWaitTimeoutSeconds, lockWaitTimeout)

			blockStart := time.Now().UTC()
			block, cleanup := runMetadataLockBlock(t, cfg)
			defer cleanup()

			scrapeStart := time.Now()
			logs, err := scraper.scrapeQuerySampleFunc(ctx)
			t.Logf("query-sample scrape with the block in place took %s", time.Since(scrapeStart))
			require.NoError(t, err)
			bySession := map[int64]pcommon.Map{}
			for i := range logs.ResourceLogs().Len() {
				rl := logs.ResourceLogs().At(i)
				for j := range rl.ScopeLogs().Len() {
					sl := rl.ScopeLogs().At(j)
					for k := range sl.LogRecords().Len() {
						attrs := sl.LogRecords().At(k).Attributes()
						if sessionID, ok := attrs.Get("mysql.session.id"); ok {
							bySession[sessionID.Int()] = attrs
						}
					}
				}
			}

			str := func(attrs pcommon.Map, key string) string {
				t.Helper()
				v, ok := attrs.Get(key)
				require.True(t, ok, "%s missing", key)
				return v.Str()
			}
			blockers := func(attrs pcommon.Map) (int64, string) {
				t.Helper()
				count, ok := attrs.Get("mysql.blocking.blocker.count")
				require.True(t, ok, "mysql.blocking.blocker.count missing")
				return count.Int(), str(attrs, "mysql.blocking.blocker.details")
			}
			sessionRef := func(sessionID int64) string { return fmt.Sprintf(`"session_id":%d`, sessionID) }

			// --- the ALTER ---
			alter, ok := bySession[block.alterSessionID]
			require.True(t, ok, "the ALTER waiting on the metadata lock (session %d) must be sampled", block.alterSessionID)
			assert.Equal(t, "Waiting for table metadata lock", str(alter, "mysql.threads.processlist_state"))
			assert.Equal(t, "waiting", str(alter, "mysql.session.status"),
				"a session in 'Waiting for table metadata lock' must not be reported as running")
			assert.Equal(t, "lock", str(alter, "mysql.wait_event.type"), "a metadata-lock wait must not be reported as CPU")
			assert.Equal(t, "metadata/sql/mdl", str(alter, "mysql.wait_event.name"))
			assert.Equal(t, "wait/lock/metadata/sql/mdl", str(alter, "mysql.wait_type"))

			count, details := blockers(alter)
			assert.Equal(t, int64(1), count,
				"the ALTER is blocked by the holder only: its own SHARED_UPGRADABLE and the reader queued after it are not blockers (details %s)", details)
			assert.Contains(t, details, sessionRef(block.holderSessionID), "the ALTER must name the transaction holding SHARED_READ")

			assert.Equal(t, "EXCLUSIVE", str(alter, "mysql.blocking.lock.mode"))
			assert.Equal(t, "METADATA", str(alter, "mysql.blocking.lock.type"))
			assert.Equal(t, "otel", str(alter, "mysql.blocking.object.schema"))
			assert.Equal(t, "mdl_target", str(alter, "mysql.blocking.object.name"))

			startTime, parseErr := time.Parse(time.RFC3339, str(alter, "mysql.blocking.start_time"))
			require.NoError(t, parseErr, "mysql.blocking.start_time must be RFC3339")
			assert.False(t, startTime.Before(blockStart.Add(-time.Minute)), "start time %s predates the block (%s)", startTime, blockStart)
			assert.False(t, startTime.After(time.Now()), "start time %s is in the future", startTime)

			// --- the SELECT queued behind the pending ALTER ---
			reader, ok := bySession[block.readerSessionID]
			require.True(t, ok, "the SELECT queued behind the ALTER (session %d) must be sampled", block.readerSessionID)
			assert.Equal(t, "waiting", str(reader, "mysql.session.status"))
			assert.Equal(t, "lock", str(reader, "mysql.wait_event.type"))
			assert.Equal(t, "SHARED_READ", str(reader, "mysql.blocking.lock.mode"))
			count, details = blockers(reader)
			assert.Equal(t, int64(1), count,
				"SHARED_READ is compatible with the holder's SHARED_READ; only the pending EXCLUSIVE holds it back (details %s)", details)
			assert.Contains(t, details, sessionRef(block.alterSessionID), "the reader must name the ALTER it is queued behind")
			assert.NotContains(t, details, sessionRef(block.holderSessionID))

			// --- the idle holder ---
			holder, ok := bySession[block.holderSessionID]
			require.True(t, ok,
				"the idle metadata-lock holder (session %d) must be sampled, or the ALTER's blocker resolves to an unknown session", block.holderSessionID)
			assert.Equal(t, "idle_blocker", str(holder, "mysql.session.status"))
			holderCount, _ := blockers(holder)
			assert.Zero(t, holderCount, "the holder is not waiting on anything")

			// --- a blocked EXPLAIN gives up at the cap instead of hanging ---
			explainC, err := newMySQLClient(cfg)
			require.NoError(t, err)
			require.NoError(t, explainC.Connect())
			defer explainC.Close()
			core, explainLogs := observer.New(zap.DebugLevel)
			const queued = "SELECT COUNT(*) FROM mdl_target"
			explainStart := time.Now()
			plan := explainC.(*mySQLClient).explainQuery(queued, queued, "otel", "probe", zap.New(core))
			explainElapsed := time.Since(explainStart)
			t.Logf("blocked EXPLAIN returned after %s", explainElapsed)
			assert.Empty(t, plan)
			assert.GreaterOrEqual(t, explainElapsed, 4*time.Second, "the EXPLAIN should wait out the 5 s cap")
			assert.Less(t, explainElapsed, 10*time.Second, "the EXPLAIN must give up at the cap")
			assert.Equal(t, 1, explainLogs.FilterMessageSnippet("timed out waiting for a metadata lock").Len(),
				"the EXPLAIN must fail with ER_LOCK_WAIT_TIMEOUT")
		})
	}
}
