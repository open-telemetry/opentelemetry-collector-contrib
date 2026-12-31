// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package postgresqlreceiver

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
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/scraperinttest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

const postgresqlPort = "5432"

const (
	pre17TestVersion  = "13.18"
	post17TestVersion = "17.2"
)

func TestIntegration(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, false)()
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlConnectionPoolFeatureGate, false)()
	t.Run("single_db", integrationTest("single_db", []string{"otel"}, pre17TestVersion))
	t.Run("multi_db", integrationTest("multi_db", []string{"otel", "otel2"}, pre17TestVersion))
	t.Run("all_db", integrationTest("all_db", []string{}, pre17TestVersion))
	// The fixture's non-template databases are postgres, otel and otel2.
	t.Run("multi_db_wildcard", integrationTest("multi_db", []string{"otel*"}, pre17TestVersion))

	t.Run("single_db_post17", integrationTest("single_db_post17", []string{"otel"}, post17TestVersion))
}

func TestIntegrationWithSeparateSchemaAttr(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, true)()
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlConnectionPoolFeatureGate, false)()
	t.Run("single_db_schemaattr", integrationTest("single_db_schemaattr", []string{"otel"}, pre17TestVersion))
	t.Run("multi_db_schemaattr", integrationTest("multi_db_schemaattr", []string{"otel", "otel2"}, pre17TestVersion))
	t.Run("all_db_schemaattr", integrationTest("all_db_schemaattr", []string{}, pre17TestVersion))
}

func TestIntegrationWithConnectionPool(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate, false)()
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlConnectionPoolFeatureGate, true)()
	t.Run("single_db_connpool", integrationTest("single_db_connpool", []string{"otel"}, pre17TestVersion))
	t.Run("multi_db_connpool", integrationTest("multi_db_connpool", []string{"otel", "otel2"}, pre17TestVersion))
	t.Run("all_db_connpool", integrationTest("all_db_connpool", []string{}, pre17TestVersion))
}

func TestIntegrationSemconv(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate, true)()
	defer testutil.SetFeatureGateForTest(t, metadata.ReceiverPostgresqlConnectionPoolFeatureGate, false)()
	t.Run("multi_db", integrationTestSemconv("multi_db_semconv", []string{"otel", "otel2"}, pre17TestVersion))
}

func integrationTest(
	name string,
	databases []string,
	pgVersion string,
) func(*testing.T) {
	compareOptions := []pmetrictest.CompareMetricsOption{
		// All three derive from the container endpoint, whose host name and mapped port
		// differ on every run.
		pmetrictest.IgnoreResourceAttributeValue("service.instance.id"),
		pmetrictest.IgnoreResourceAttributeValue("server.address"),
		pmetrictest.IgnoreResourceAttributeValue("server.port"),
	}
	compareOptions = append(
		compareOptions,
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricValues(
			"postgresql.backends",
			"postgresql.bgwriter.buffers.allocated",
			"postgresql.bgwriter.buffers.writes",
			"postgresql.bgwriter.checkpoint.count",
			"postgresql.bgwriter.duration",
			"postgresql.bgwriter.maxwritten",
			"postgresql.blks_hit",
			"postgresql.blks_read",
			"postgresql.blocks_read",
			"postgresql.commits",
			"postgresql.connection.max",
			"postgresql.database.count",
			"postgresql.database.locks",
			"postgresql.db_size",
			"postgresql.deadlocks",
			"postgresql.index.scans",
			"postgresql.index.size",
			"postgresql.operations",
			"postgresql.replication.data_delay",
			"postgresql.rollbacks",
			"postgresql.rows",
			"postgresql.sequential_scans",
			"postgresql.table.count",
			"postgresql.table.size",
			"postgresql.table.vacuum.count",
			"postgresql.tup_deleted",
			"postgresql.tup_fetched",
			"postgresql.tup_inserted",
			"postgresql.tup_returned",
			"postgresql.tup_updated",
			"postgresql.wal.age",
			"postgresql.wal.delay",
			"postgresql.wal.lag",
		),
		pmetrictest.IgnoreSubsequentDataPoints("postgresql.backends"),
		pmetrictest.IgnoreMetricDataPointsOrder(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreTimestamp(),
	)

	expectedFile := filepath.Join("testdata", "integration", "expected_"+name+".yaml")
	return scraperinttest.NewIntegrationTest(
		NewFactory(),
		scraperinttest.WithContainerRequest(
			testcontainers.ContainerRequest{
				Image: fmt.Sprintf("postgres:%s", pgVersion),
				// 03-prepared-lock.sql needs prepared transactions, which are off by default.
				Cmd: []string{"-c", "max_prepared_transactions=10"},
				Env: map[string]string{
					"POSTGRES_USER":     "root",
					"POSTGRES_PASSWORD": "otel",
					"POSTGRES_DB":       "otel",
				},
				Files: []testcontainers.ContainerFile{
					{
						HostFilePath:      filepath.Join("testdata", "integration", "01-init.sql"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
						FileMode:          700,
					},
					{
						HostFilePath:      filepath.Join("testdata", "integration", "03-prepared-lock.sql"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/03-prepared-lock.sql",
						FileMode:          700,
					},
				},
				ExposedPorts: []string{postgresqlPort},
				// A listening port is not enough: the postgres image runs a temporary
				// server for its init scripts, so the port accepts connections while the
				// real server is still "starting up" (57P03). The readiness log line is
				// emitted twice -- once for the init server, once for the real one -- so
				// waiting for the second occurrence guarantees the DB is ready to query.
				WaitingFor: wait.ForLog("database system is ready to accept connections").
					WithOccurrence(2).
					WithStartupTimeout(2 * time.Minute),
			},
		),
		scraperinttest.WithCustomConfig(
			func(t *testing.T, cfg component.Config, ci *scraperinttest.ContainerInfo) {
				rCfg := cfg.(*Config)
				rCfg.ControllerConfig.CollectionInterval = time.Second
				rCfg.AddrConfig.Endpoint = net.JoinHostPort(ci.Host(t), ci.MappedPort(t, postgresqlPort))
				rCfg.Databases = databases
				rCfg.Username = "otelu"
				rCfg.Password = "otelp"
				rCfg.ClientConfig.Insecure = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlWalDelay.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlDeadlocks.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlTempIo.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlTempFiles.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlTupUpdated.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlTupReturned.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlTupFetched.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlTupInserted.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlTupDeleted.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlBlksHit.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlBlksRead.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlSequentialScans.Enabled = true
				rCfg.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled = true
			},
		),
		scraperinttest.WithExpectedFile(expectedFile),
		scraperinttest.WithCompareOptions(compareOptions...),
	).Run
}

func integrationTestSemconv(name string, databases []string, pgVersion string) func(*testing.T) {
	return integrationTest(name, databases, pgVersion)
}

func TestGetDatabaseTableMetricsIgnoresAccessExclusiveLocks(t *testing.T) {
	ci, err := testcontainers.GenericContainer(
		t.Context(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: fmt.Sprintf("postgres:%s", pre17TestVersion),
				Env: map[string]string{
					"POSTGRES_USER":     "root",
					"POSTGRES_PASSWORD": "otel",
					"POSTGRES_DB":       "otel",
				},
				Files: []testcontainers.ContainerFile{{
					HostFilePath:      filepath.Join("testdata", "integration", "01-init.sql"),
					ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
					FileMode:          700,
				}},
				ExposedPorts: []string{postgresqlPort},
				// A listening port is not enough: the postgres image runs a temporary
				// server for its init scripts, so the port accepts connections while the
				// real server is still "starting up" (57P03). The readiness log line is
				// emitted twice -- once for the init server, once for the real one -- so
				// waiting for the second occurrence guarantees the DB is ready to query.
				WaitingFor: wait.ForLog("database system is ready to accept connections").
					WithOccurrence(2).
					WithStartupTimeout(2 * time.Minute),
			},
		},
	)
	require.NoError(t, err)

	err = ci.Start(t.Context())
	require.NoError(t, err)
	defer testcontainers.CleanupContainer(t, ci)

	p, err := ci.MappedPort(t.Context(), postgresqlPort)
	require.NoError(t, err)

	lockDB, err := sql.Open("postgres", fmt.Sprintf("postgres://root:otel@localhost:%s/otel?sslmode=disable", p.Port()))
	require.NoError(t, err)
	defer lockDB.Close()

	_, err = lockDB.Exec("CREATE TABLE toasted (body text)")
	require.NoError(t, err)
	var toastIndex string
	err = lockDB.QueryRow(`SELECT indexrelid::regclass::text FROM pg_index
		WHERE indrelid = (SELECT reltoastrelid FROM pg_class WHERE relname = 'toasted')`).Scan(&toastIndex)
	require.NoError(t, err)

	clientDB, err := getDB(t.Context(), postgreSQLConfig{
		username: "otelu",
		password: "otelp",
		address: confignet.AddrConfig{
			Endpoint: net.JoinHostPort("localhost", p.Port()),
		},
		tls: configtls.ClientConfig{
			Insecure: true,
		},
	}, "otel")
	require.NoError(t, err)

	client := postgreSQLClient{client: clientDB, closeFn: clientDB.Close}
	defer func() {
		require.NoError(t, client.Close())
	}()

	// pg_total_relation_size locks the table, its indexes, and its TOAST table's
	// indexes, so a lock on any of them must exclude the table from the query.
	for _, tc := range []struct {
		name        string
		lock        string
		lockedTable string
	}{
		{name: "table", lock: "LOCK TABLE table1 IN ACCESS EXCLUSIVE MODE", lockedTable: "table1"},
		{name: "index", lock: "REINDEX INDEX table1_pkey", lockedTable: "table1"},
		{name: "toast_index", lock: "REINDEX INDEX " + toastIndex, lockedTable: "toasted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := lockDB.Begin()
			require.NoError(t, err)
			defer func() {
				_ = tx.Rollback()
			}()

			_, err = tx.Exec(tc.lock)
			require.NoError(t, err)

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			tableMetrics, err := client.getDatabaseTableMetrics(ctx, "otel")
			require.NoError(t, err)
			require.NotContains(t, tableMetrics, tableKey("otel", "public", tc.lockedTable))
			require.Contains(t, tableMetrics, tableKey("otel", "public", "table2"))
		})
	}
}

func TestGetIndexStatsIgnoresAccessExclusiveLocks(t *testing.T) {
	ci, err := testcontainers.GenericContainer(
		t.Context(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: fmt.Sprintf("postgres:%s", pre17TestVersion),
				Env: map[string]string{
					"POSTGRES_USER":     "root",
					"POSTGRES_PASSWORD": "otel",
					"POSTGRES_DB":       "otel",
				},
				Files: []testcontainers.ContainerFile{{
					HostFilePath:      filepath.Join("testdata", "integration", "01-init.sql"),
					ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
					FileMode:          700,
				}},
				ExposedPorts: []string{postgresqlPort},
				// A listening port is not enough: the postgres image runs a temporary
				// server for its init scripts, so the port accepts connections while the
				// real server is still "starting up" (57P03). The readiness log line is
				// emitted twice -- once for the init server, once for the real one -- so
				// waiting for the second occurrence guarantees the DB is ready to query.
				WaitingFor: wait.ForLog("database system is ready to accept connections").
					WithOccurrence(2).
					WithStartupTimeout(2 * time.Minute),
			},
		},
	)
	require.NoError(t, err)

	err = ci.Start(t.Context())
	require.NoError(t, err)
	defer testcontainers.CleanupContainer(t, ci)

	p, err := ci.MappedPort(t.Context(), postgresqlPort)
	require.NoError(t, err)

	lockDB, err := sql.Open("postgres", fmt.Sprintf("postgres://root:otel@localhost:%s/otel?sslmode=disable", p.Port()))
	require.NoError(t, err)
	defer lockDB.Close()

	tx, err := lockDB.Begin()
	require.NoError(t, err)
	defer func() {
		_ = tx.Rollback()
	}()

	_, err = tx.Exec("REINDEX INDEX table1_pkey")
	require.NoError(t, err)

	clientDB, err := getDB(t.Context(), postgreSQLConfig{
		username: "otelu",
		password: "otelp",
		address: confignet.AddrConfig{
			Endpoint: net.JoinHostPort("localhost", p.Port()),
		},
		tls: configtls.ClientConfig{
			Insecure: true,
		},
	}, "otel")
	require.NoError(t, err)

	client := postgreSQLClient{client: clientDB, closeFn: clientDB.Close}
	defer func() {
		require.NoError(t, client.Close())
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	indexStats, err := client.getIndexStats(ctx, "otel")
	require.NoError(t, err)
	require.NotContains(t, indexStats, indexKey("otel", "public", "table1", "table1_pkey"))
	require.Contains(t, indexStats, indexKey("otel", "public", "table2", "table2_pkey"))
}

// TestLockCollectionIncludesNonRelationTargets asserts that targets which are not
// relations are reported, each in the bucket matching its pg_locks.database.
func TestLockCollectionIncludesNonRelationTargets(t *testing.T) {
	ci, err := testcontainers.GenericContainer(
		t.Context(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: fmt.Sprintf("postgres:%s", pre17TestVersion),
				// Needed for the prepared transaction below.
				Cmd: []string{"-c", "max_prepared_transactions=10"},
				Env: map[string]string{
					"POSTGRES_USER":     "root",
					"POSTGRES_PASSWORD": "otel",
					"POSTGRES_DB":       "otel",
				},
				Files: []testcontainers.ContainerFile{{
					HostFilePath:      filepath.Join("testdata", "integration", "01-init.sql"),
					ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
					FileMode:          700,
				}},
				ExposedPorts: []string{postgresqlPort},
				// A listening port is not enough: the postgres image runs a temporary
				// server for its init scripts, so the port accepts connections while the
				// real server is still "starting up" (57P03). The readiness log line is
				// emitted twice -- once for the init server, once for the real one -- so
				// waiting for the second occurrence guarantees the DB is ready to query.
				WaitingFor: wait.ForLog("database system is ready to accept connections").
					WithOccurrence(2).
					WithStartupTimeout(2 * time.Minute),
			},
		},
	)
	require.NoError(t, err)

	err = ci.Start(t.Context())
	require.NoError(t, err)
	defer testcontainers.CleanupContainer(t, ci)

	p, err := ci.MappedPort(t.Context(), postgresqlPort)
	require.NoError(t, err)

	lockDB, err := sql.Open("postgres", fmt.Sprintf("postgres://root:otel@localhost:%s/otel?sslmode=disable", p.Port()))
	require.NoError(t, err)
	defer lockDB.Close()

	// A prepared transaction holds a transactionid lock with a NULL database.
	prepConn, err := lockDB.Conn(t.Context())
	require.NoError(t, err)
	_, err = prepConn.ExecContext(t.Context(), "BEGIN")
	require.NoError(t, err)
	_, err = prepConn.ExecContext(t.Context(), "INSERT INTO table1 (id) VALUES (42)")
	require.NoError(t, err)
	_, err = prepConn.ExecContext(t.Context(), "PREPARE TRANSACTION 'otel_non_relation_locks'")
	require.NoError(t, err)
	require.NoError(t, prepConn.Close())
	defer func() {
		_, rollbackErr := lockDB.ExecContext(t.Context(), "ROLLBACK PREPARED 'otel_non_relation_locks'")
		assert.NoError(t, rollbackErr)
	}()

	// A session-level advisory lock carries the connected database's OID.
	advisoryConn, err := lockDB.Conn(t.Context())
	require.NoError(t, err)
	defer advisoryConn.Close()
	_, err = advisoryConn.ExecContext(t.Context(), "SELECT pg_advisory_lock(4973300)")
	require.NoError(t, err)
	defer func() {
		_, unlockErr := advisoryConn.ExecContext(t.Context(), "SELECT pg_advisory_unlock(4973300)")
		assert.NoError(t, unlockErr)
	}()

	// Commenting on a database locks a shared object: database = 0, relation NULL.
	objectConn, err := lockDB.Conn(t.Context())
	require.NoError(t, err)
	defer objectConn.Close()
	_, err = objectConn.ExecContext(t.Context(), "BEGIN")
	require.NoError(t, err)
	_, err = objectConn.ExecContext(t.Context(), "COMMENT ON DATABASE otel IS 'otel shared object lock'")
	require.NoError(t, err)
	defer func() {
		_, rollbackErr := objectConn.ExecContext(t.Context(), "ROLLBACK")
		assert.NoError(t, rollbackErr)
	}()

	clientDB, err := getDB(t.Context(), postgreSQLConfig{
		username: "otelu",
		password: "otelp",
		address: confignet.AddrConfig{
			Endpoint: net.JoinHostPort("localhost", p.Port()),
		},
		tls: configtls.ClientConfig{
			Insecure: true,
		},
	}, "otel")
	require.NoError(t, err)

	client := postgreSQLClient{client: clientDB, closeFn: clientDB.Close}
	defer func() {
		require.NoError(t, client.Close())
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	dbLocks, err := client.getDatabaseLocks(ctx)
	require.NoError(t, err)
	require.Contains(t, dbLocks, databaseLocks{
		relation: "",
		mode:     "ExclusiveLock",
		lockType: "advisory",
		locks:    1,
	})
	// Relation locks keep their name, so the LEFT JOIN did not regress them.
	relationLocks := filterLocksByType(dbLocks, "relation")
	require.NotEmpty(t, relationLocks)
	for _, lock := range relationLocks {
		assert.NotEmpty(t, lock.relation)
	}
	assert.Empty(t, filterLocksByType(dbLocks, "transactionid"))
	assert.Empty(t, filterLocksByType(dbLocks, "virtualxid"))

	serverLocks, err := client.getServerScopedLocks(ctx)
	require.NoError(t, err)

	// The prepared transaction and the open COMMENT transaction each hold one
	// transaction ID lock. The prepared one has a NULL pid, so a count that skips
	// rows without a pid misses it. Autovacuum can hold more of these locks, so do
	// not assert an exact count.
	transactionIDLock, found := findLock(serverLocks, "transactionid", "ExclusiveLock")
	require.True(t, found)
	assert.Empty(t, transactionIDLock.relation)
	assert.GreaterOrEqual(t, transactionIDLock.locks, int64(2))

	// Every backend holds an ExclusiveLock on its own virtual transaction ID.
	virtualXIDLock, found := findLock(serverLocks, "virtualxid", "ExclusiveLock")
	require.True(t, found)
	assert.Empty(t, virtualXIDLock.relation)
	require.Positive(t, virtualXIDLock.locks)

	// database = 0 with a NULL relation: only kept if the shared bucket allows it.
	objectLocks := filterLocksByType(serverLocks, "object")
	require.NotEmpty(t, objectLocks)
	for _, lock := range objectLocks {
		assert.Empty(t, lock.relation)
	}

	// The advisory lock is scoped to a database, so it is not reported twice.
	assert.Empty(t, filterLocksByType(serverLocks, "advisory"))
}

func filterLocksByType(locks []databaseLocks, lockType string) []databaseLocks {
	var filtered []databaseLocks
	for _, lock := range locks {
		if lock.lockType == lockType {
			filtered = append(filtered, lock)
		}
	}
	return filtered
}

// findLock returns the single row for a lock type and mode. The query groups on
// both, so at most one row matches.
func findLock(locks []databaseLocks, lockType, mode string) (databaseLocks, bool) {
	for _, lock := range locks {
		if lock.lockType == lockType && lock.mode == mode {
			return lock, true
		}
	}
	return databaseLocks{}, false
}

// TestExplainQueryParamCount verifies explainQuery against a live PostgreSQL.
// It covers the two shapes that broke text-based $N counting, and the
// pg_stat_statements forms that are not valid SQL until repairNormalizedQuery
// rewrites them.
//
// Both sides of the PG14 boundary are exercised because pg_catalog.extract, the
// target of the EXTRACT repair, was added in 14. Cases carrying minMajor skip
// below that; the typed-literal repairs have to prepare on either side.
func TestExplainQueryParamCount(t *testing.T) {
	t.Run("pre14", explainQueryParamCountTest(pre17TestVersion))
	t.Run("post14", explainQueryParamCountTest(post17TestVersion))
}

func explainQueryParamCountTest(pgVersion string) func(*testing.T) {
	return func(t *testing.T) {
		ci, err := testcontainers.GenericContainer(
			t.Context(),
			testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image: fmt.Sprintf("postgres:%s", pgVersion),
					Env: map[string]string{
						"POSTGRES_USER":     "root",
						"POSTGRES_PASSWORD": "otel",
						"POSTGRES_DB":       "otel",
					},
					Files: []testcontainers.ContainerFile{{
						HostFilePath:      filepath.Join("testdata", "integration", "01-init.sql"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
						FileMode:          700,
					}},
					ExposedPorts: []string{postgresqlPort},
					// A listening port is not enough: the postgres image runs a temporary
					// server for its init scripts, so the port accepts connections while the
					// real server is still "starting up" (57P03). The readiness log line is
					// emitted twice -- once for the init server, once for the real one -- so
					// waiting for the second occurrence guarantees the DB is ready to query.
					WaitingFor: wait.ForLog("database system is ready to accept connections").
						WithOccurrence(2).
						WithStartupTimeout(2 * time.Minute),
				},
			},
		)
		require.NoError(t, err)
		require.NoError(t, ci.Start(t.Context()))
		defer testcontainers.CleanupContainer(t, ci)

		p, err := ci.MappedPort(t.Context(), postgresqlPort)
		require.NoError(t, err)

		clientDB, err := getDB(t.Context(), postgreSQLConfig{
			username: "otelu",
			password: "otelp",
			address: confignet.AddrConfig{
				Endpoint: net.JoinHostPort("localhost", p.Port()),
			},
			tls: configtls.ClientConfig{
				Insecure: true,
			},
		}, "otel")
		require.NoError(t, err)
		client := postgreSQLClient{client: clientDB, closeFn: clientDB.Close}
		defer func() {
			require.NoError(t, client.Close())
		}()

		logger := zap.Must(zap.NewProduction())

		testCases := []struct {
			name  string
			query string
			// wantPlanContains is a substring of the returned plan JSON, so a case asserts
			// that the plan describes the query rather than only that some plan came back.
			// The obfuscator re-marshals the plan compactly, hence no space after the colon.
			wantPlanContains string
			// minMajor skips the case below that server major version.
			minMajor int
		}{
			{
				name:             "repeated placeholder counts as one parameter",
				query:            "SELECT * FROM table1 WHERE id = $1 OR id = $1",
				wantPlanContains: `"Relation Name":"table1"`,
			},
			{
				name:             "dollar-sign inside a string literal is not a parameter",
				query:            "SELECT * FROM table1 WHERE id::text = '$123'",
				wantPlanContains: `"Relation Name":"table1"`,
			},
			{
				name:             "extract with a parameter is repaired and explained",
				query:            "SELECT id FROM table1 WHERE EXTRACT($1 FROM now()) = $2",
				wantPlanContains: `"Relation Name":"table1"`,
				minMajor:         14,
			},
			{
				// Why the repair targets extract and not date_part: EXTRACT returns numeric
				// from 14 on, and round(double precision, integer) does not exist, so a
				// date_part rewrite would fail to prepare here for a new reason.
				name:             "extract feeding a numeric-only function is repaired and explained",
				query:            "SELECT round(EXTRACT($1 FROM now()), $2)",
				wantPlanContains: `"Node Type":"Result"`,
				minMajor:         14,
			},
			{
				name:             "typed interval literal is repaired and explained",
				query:            "SELECT now() - interval $1",
				wantPlanContains: `"Node Type":"Result"`,
			},
			{
				name:             "multi word typed literal is repaired and explained",
				query:            "SELECT now() > timestamp with time zone $1",
				wantPlanContains: `"Node Type":"Result"`,
			},
			{
				name:             "typed interval literal with a field qualifier is repaired and explained",
				query:            "SELECT now() - interval $1 day",
				wantPlanContains: `"Node Type":"Result"`,
			},
		}

		major, err := parseMajorVersion(pgVersion)
		require.NoError(t, err)

		// A text-based $N count gets the first two cases wrong: 2 instead of 1 for the repeated
		// placeholder (which PostgreSQL rejects outright -- "wrong number of parameters"), and
		// 1 instead of 0 for the string literal (which happens to still run, just with an unused
		// bound null). pg_prepared_statements reports the correct count either way.
		for i, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				if major < tc.minMajor {
					t.Skipf("requires PostgreSQL %d or later", tc.minMajor)
				}

				plan, err := client.explainQuery(t.Context(), tc.query, fmt.Sprintf("paramcount%d", i), "", logger)
				require.NoError(t, err)
				require.NotEmpty(t, plan)
				require.Contains(t, plan, tc.wantPlanContains)
			})
		}
	}
}

func TestScrapeLogsFromContainer(t *testing.T) {
	for _, version := range []string{pre17TestVersion, post17TestVersion} {
		t.Run(version, func(t *testing.T) {
			testScrapeLogsFromContainer(t, version)
		})
	}
}

func testScrapeLogsFromContainer(t *testing.T, version string) {
	t.Helper()
	ci, err := testcontainers.GenericContainer(
		t.Context(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: fmt.Sprintf("postgres:%s", version),
				Env: map[string]string{
					"POSTGRES_USER":     "root",
					"POSTGRES_PASSWORD": "otel",
					"POSTGRES_DB":       "otel",
				},
				Files: []testcontainers.ContainerFile{
					{
						HostFilePath:      filepath.Join("testdata", "integration", "01-init.sql"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
						FileMode:          700,
					},
					{
						HostFilePath:      filepath.Join("testdata", "integration", "02-create-extension.sh"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/02-create-extension.sh",
						FileMode:          700,
					},
				},
				ExposedPorts: []string{postgresqlPort},
				Cmd: []string{
					"-c",
					"shared_preload_libraries=pg_stat_statements",
				},
				WaitingFor: wait.ForLog("database system is ready to accept connections").
					WithOccurrence(2),
			},
		},
	)
	assert.NoError(t, err)

	err = ci.Start(t.Context())
	assert.NoError(t, err)
	defer testcontainers.CleanupContainer(t, ci)
	p, err := ci.MappedPort(t.Context(), postgresqlPort)
	assert.NoError(t, err)
	connStr := fmt.Sprintf("postgres://root:otel@localhost:%s/otel2?sslmode=disable", p.Port())
	db, err := sql.Open("postgres", connStr)
	assert.NoError(t, err)

	var resetAvailable, toplevelAvailable bool
	require.NoError(t, db.QueryRowContext(t.Context(), statStatementsCapabilitiesQuery).Scan(&resetAvailable, &toplevelAvailable))
	assert.Equal(t, version != pre17TestVersion, resetAvailable)
	assert.Equal(t, version != pre17TestVersion, toplevelAvailable)

	_, err = db.Exec("Select * from test2 where id = 67")
	assert.NoError(t, err)
	defer db.Close()

	cfg := Config{
		Databases:       []string{"otel2"},
		Username:        "otelu",
		Password:        "otelp",
		ConnectDatabase: "postgres",
		ControllerConfig: scraperhelper.ControllerConfig{
			CollectionInterval: 1 * time.Second,
		},
		ClientConfig: configtls.ClientConfig{
			Insecure: true,
		},
		AddrConfig: confignet.AddrConfig{
			Endpoint: net.JoinHostPort("localhost", p.Port()),
		},
		LogsBuilderConfig: func() metadata.LogsBuilderConfig {
			cfg := metadata.DefaultLogsBuilderConfig()
			cfg.Events.DbServerQuerySample.Enabled = true
			cfg.Events.DbServerTopQuery.Enabled = true
			return cfg
		}(),
	}
	clientFactory := newDefaultClientFactory(&cfg)

	ns, err := newPostgreSQLScraper(receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.Must(zap.NewProduction()),
		},
	}, &cfg, clientFactory, newCache(60), newTTLCache[string](1000, time.Second))
	assert.NoError(t, err)
	if version == post17TestVersion {
		t.Run("query samples", func(t *testing.T) {
			sampleLogs, sampleErr := ns.scrapeQuerySamples(t.Context(), 30)
			require.NoError(t, sampleErr)
			require.Positive(t, sampleLogs.LogRecordCount())
			logRecords := sampleLogs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
			found := false
			for _, record := range logRecords.All() {
				attributes := record.Attributes().AsRaw()
				queryAttribute, ok := attributes["db.query.text"]
				query := strings.ToLower(queryAttribute.(string))
				assert.True(t, ok)
				if !strings.HasPrefix(query, "select * from test2") {
					continue
				}
				assert.Equal(t, "select * from test2 where id = ?", query)
				databaseAttribute, ok := attributes["db.namespace"]
				assert.True(t, ok)
				assert.Equal(t, "otel2", databaseAttribute.(string))
				found = true
			}
			assert.True(t, found, "Expected to find a log record with the query text")
			assert.Positive(t, ns.newestQueryTimestamp)
		})
	}

	for _, step := range []struct {
		name              string
		calls             int
		reset             bool
		restart           bool
		requiresResetInfo bool
	}{
		{name: "startup seeds a baseline"},
		{name: "only new calls are emitted", calls: 3},
		{name: "unchanged counters emit nothing"},
		{name: "reset reports new counters", calls: 1, reset: true},
		{name: "activity after reset", calls: 2},
		{name: "reset with statement absent", reset: true},
		{name: "statement returns after reset", calls: 1},
		{name: "receiver restart seeds a baseline", restart: true},
		{name: "activity after receiver restart", calls: 2},
		{name: "reset followed by fast growth", reset: true, calls: 100, requiresResetInfo: true},
		{name: "activity after fast growth", calls: 2, requiresResetInfo: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.requiresResetInfo && !resetAvailable {
				t.Skip("extension has no reset timestamp")
			}
			if step.reset {
				_, resetErr := db.ExecContext(t.Context(), "/* otel-collector-ignore */ SELECT pg_stat_statements_reset()")
				require.NoError(t, resetErr)
			}
			if step.restart {
				ns, err = newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), &cfg, clientFactory,
					newCache(60), newTTLCache[string](1000, time.Second))
				require.NoError(t, err)
			}
			for range step.calls {
				_, execErr := db.ExecContext(t.Context(), "Select * from test2 where id = 67")
				require.NoError(t, execErr)
			}
			logs, scrapeErr := ns.scrapeTopQuery(t.Context(), 30, 30, 30, 0)
			require.NoError(t, scrapeErr)
			var matches []plog.LogRecord
			for _, resource := range logs.ResourceLogs().All() {
				for _, scope := range resource.ScopeLogs().All() {
					for _, record := range scope.LogRecords().All() {
						query, _ := record.Attributes().Get("db.query.text")
						if strings.HasPrefix(strings.ToLower(query.Str()), "select * from test2 where") {
							matches = append(matches, record)
						}
					}
				}
			}
			if step.calls == 0 {
				require.Empty(t, matches)
				return
			}
			require.Len(t, matches, 1)
			record := matches[0]
			assert.Equal(t, "db.server.top_query", record.EventName())
			attrs := record.Attributes().AsRaw()
			assert.Equal(t, "select * from test2 where id = ?", strings.ToLower(attrs["db.query.text"].(string)))
			assert.Equal(t, "otel2", attrs["db.namespace"])
			assert.Equal(t, int64(step.calls), attrs["postgresql.calls"])
			assert.Equal(t, int64(step.calls), attrs["postgresql.rows"])
			assert.Positive(t, attrs["postgresql.total_exec_time"])
			assert.NotEmpty(t, attrs["postgresql.query_plan"])
		})
	}

	// Use a role that can explain all three statements so an empty plan
	// cannot be the result of missing write privileges.
	const (
		write       = "UPDATE test2 SET id = id"
		lockingRead = "SELECT id FROM test2 FOR UPDATE"
		read        = "SELECT id FROM test2 ORDER BY id"
	)
	runQueries := func(t *testing.T) {
		t.Helper()
		for _, query := range []string{write, lockingRead, read} {
			_, execErr := db.ExecContext(t.Context(), query)
			require.NoError(t, execErr)
		}
	}
	runQueries(t)
	for _, readOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("explain_read_only=%t", readOnly), func(t *testing.T) {
			config := cfg
			config.Username = "root"
			config.Password = "otel"
			config.TopQueryCollection = createDefaultConfig().(*Config).TopQueryCollection
			config.TopQueryCollection.ExplainReadOnly = readOnly
			scraper, err := newTopQueryScraper(receivertest.NewNopSettings(metadata.Type), &config, newDefaultClientFactory(&config))
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, scraper.shutdown(t.Context())) })

			baseline, err := scraper.scrapeTopQuery(t.Context(), 100, 100, 100, 0)
			require.NoError(t, err)
			require.Zero(t, baseline.LogRecordCount())
			runQueries(t)
			logs, err := scraper.scrapeTopQuery(t.Context(), 100, 100, 100, 0)
			require.NoError(t, err)
			wantPlan := map[string]bool{
				write:       !readOnly,
				lockingRead: !readOnly,
				read:        true,
			}
			for _, record := range logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().All() {
				attrs := record.Attributes().AsRaw()
				query := attrs["db.query.text"].(string)
				if expected, ok := wantPlan[query]; ok {
					assert.Equal(t, int64(1), attrs["postgresql.calls"], query)
					assert.Equal(t, expected, attrs["postgresql.query_plan"].(string) != "", query)
					delete(wantPlan, query)
				}
			}
			assert.Empty(t, wantPlan, "missing top query records")
		})
	}

	t.Run("statement absent from reset collection", func(t *testing.T) {
		if !resetAvailable {
			t.Skip("extension has no reset timestamp")
		}
		// Exclude collector queries so LIMIT 1 selects between only our two statements.
		cfg.ExcludeDatabases = []string{"postgres"}
		scraper, scrapeErr := newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), &cfg, clientFactory,
			newCache(60), newTTLCache[string](1, time.Second))
		require.NoError(t, scrapeErr)
		reset := func() {
			_, resetErr := db.ExecContext(t.Context(), "/* otel-collector-ignore */ SELECT pg_stat_statements_reset()")
			require.NoError(t, resetErr)
		}
		execute := func(query string, count int) {
			for range count {
				_, execErr := db.ExecContext(t.Context(), query)
				require.NoError(t, execErr)
			}
		}
		check := func(query string, calls int64) {
			logs, collectErr := scraper.scrapeTopQuery(t.Context(), 1, 1, 0, 0)
			require.NoError(t, collectErr)
			require.Equal(t, 1, logs.LogRecordCount())
			attrs := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().AsRaw()
			assert.Equal(t, query, strings.ToLower(attrs["db.query.text"].(string)))
			assert.Equal(t, calls, attrs["postgresql.calls"])
		}
		const queryA = "select * from test2 where id = 67"
		const queryB = "select * from test1 where id = 67"
		reset()
		execute(queryA, 1)
		execute(queryB, 1)
		baseline, baselineErr := scraper.scrapeTopQuery(t.Context(), 30, 30, 0, 0)
		require.NoError(t, baselineErr)
		require.Zero(t, baseline.LogRecordCount())

		reset()
		execute(queryA, 30)
		execute(queryB, 20)
		check("select * from test2 where id = ?", 30)
		execute(queryB, 20)
		check("select * from test1 where id = ?", 40)
	})
	t.Run("direct and nested statements", func(t *testing.T) {
		conn, connErr := db.Conn(t.Context())
		require.NoError(t, connErr)
		defer conn.Close()
		_, connErr = conn.ExecContext(t.Context(), "/* otel-collector-ignore */ SET pg_stat_statements.track = 'all'")
		require.NoError(t, connErr)
		_, connErr = conn.ExecContext(t.Context(), `/* otel-collector-ignore */ CREATE FUNCTION otel_nested() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  EXECUTE 'SELECT id FROM test2 WHERE id = 67';
END;
$$`)
		require.NoError(t, connErr)
		admin, adminErr := sql.Open("postgres", strings.Replace(connStr, "/otel2?", "/postgres?", 1))
		require.NoError(t, adminErr)
		defer admin.Close()
		nestedCfg := cfg
		nestedCfg.ExcludeDatabases = []string{"postgres"}
		factory := newDefaultClientFactory(&nestedCfg)
		var scraper *postgreSQLScraper
		run := func(t *testing.T, direct, nested int) {
			t.Helper()
			for range direct {
				_, execErr := conn.ExecContext(t.Context(), "SELECT id FROM test2 WHERE id = 67")
				require.NoError(t, execErr)
			}
			for range nested {
				_, execErr := conn.ExecContext(t.Context(), "/* otel-collector-ignore */ SELECT otel_nested()")
				require.NoError(t, execErr)
			}
		}
		collect := func(t *testing.T, limit, calls int64) {
			t.Helper()
			logs, collectErr := scraper.scrapeTopQuery(t.Context(), limit, 1, 0, 0)
			require.NoError(t, collectErr)
			if calls == 0 {
				require.Zero(t, logs.LogRecordCount())
				return
			}
			require.Equal(t, 1, logs.LogRecordCount())
			attrs := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().AsRaw()
			assert.Equal(t, "select id from test2 where id = ?", strings.ToLower(attrs["db.query.text"].(string)))
			assert.Equal(t, calls, attrs["postgresql.calls"])
			assert.Equal(t, calls, attrs["postgresql.rows"])
			assert.Positive(t, attrs["postgresql.total_exec_time"])
			assert.NotContains(t, attrs, "postgresql.toplevel")
		}
		modes := []string{"installed extension"}
		if version == post17TestVersion {
			modes = append(modes, "old extension view", "upgraded extension")
		}
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				switch mode {
				case "old extension view":
					_, ddlErr := admin.ExecContext(t.Context(), "/* otel-collector-ignore */ DROP EXTENSION pg_stat_statements")
					require.NoError(t, ddlErr)
					_, ddlErr = admin.ExecContext(t.Context(), "/* otel-collector-ignore */ CREATE EXTENSION pg_stat_statements VERSION '1.8'")
					require.NoError(t, ddlErr)
				case "upgraded extension":
					_, ddlErr := admin.ExecContext(t.Context(), "/* otel-collector-ignore */ ALTER EXTENSION pg_stat_statements UPDATE")
					require.NoError(t, ddlErr)
				}
				legacy := version == pre17TestVersion || mode == "old extension view"
				limit := int64(10)
				if legacy {
					// Both execution contexts must contribute even with LIMIT 1.
					limit = 1
				}
				if mode != "upgraded extension" {
					_, resetErr := conn.ExecContext(t.Context(), "/* otel-collector-ignore */ SELECT pg_stat_statements_reset()")
					require.NoError(t, resetErr)
					var scraperErr error
					scraper, scraperErr = newPostgreSQLScraper(receivertest.NewNopSettings(metadata.Type), &nestedCfg, factory,
						newCache(20), newTTLCache[string](1, time.Second))
					require.NoError(t, scraperErr)
					run(t, 100, 20)
				}
				var count, identities int
				require.NoError(t, admin.QueryRowContext(t.Context(), `/* otel-collector-ignore */ SELECT count(*), count(DISTINCT queryid)
FROM pg_stat_statements WHERE query LIKE 'SELECT id FROM test2 WHERE id = %'`).Scan(&count, &identities))
				assert.Equal(t, 1, identities)
				if version == post17TestVersion {
					assert.Equal(t, 2, count)
				} else {
					assert.Equal(t, 1, count)
				}
				collect(t, limit, 0)
				run(t, 5, 2)
				collect(t, limit, 7)
			})
		}
	})
}

// TestDatabasePatternsFromContainer checks wildcard databases and
// exclude_databases entries against a real server: the LIKE translation used
// for server-side filtering, metric database resolution, and the query sample
// and top query filters.
func TestDatabasePatternsFromContainer(t *testing.T) {
	ci, err := testcontainers.GenericContainer(
		t.Context(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: fmt.Sprintf("postgres:%s", post17TestVersion),
				Env: map[string]string{
					"POSTGRES_USER":     "root",
					"POSTGRES_PASSWORD": "otel",
					"POSTGRES_DB":       "otel",
				},
				Files: []testcontainers.ContainerFile{
					{
						HostFilePath:      filepath.Join("testdata", "integration", "01-init.sql"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
						FileMode:          700,
					},
					{
						HostFilePath:      filepath.Join("testdata", "integration", "02-create-extension.sh"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/02-create-extension.sh",
						FileMode:          700,
					},
				},
				ExposedPorts: []string{postgresqlPort},
				Cmd:          []string{"-c", "shared_preload_libraries=pg_stat_statements"},
				// The listening-port check also waits for the host port mapping, which
				// some Docker setups make available only after the server is ready.
				WaitingFor: wait.ForAll(
					wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
					wait.ForListeningPort(postgresqlPort+"/tcp"),
				).WithDeadline(2 * time.Minute),
			},
			Started: true,
		},
	)
	require.NoError(t, err)
	defer testcontainers.CleanupContainer(t, ci)
	host, err := ci.Host(t.Context())
	require.NoError(t, err)
	p, err := ci.MappedPort(t.Context(), postgresqlPort)
	require.NoError(t, err)
	endpoint := net.JoinHostPort(host, p.Port())

	newScraper := func(t *testing.T, databases, excludeDatabases []string) *postgreSQLScraper {
		cfg := Config{
			Databases:        databases,
			ExcludeDatabases: excludeDatabases,
			Username:         "otelu",
			Password:         "otelp",
			ConnectDatabase:  "postgres",
			ControllerConfig: scraperhelper.ControllerConfig{
				CollectionInterval: 1 * time.Second,
			},
			ClientConfig: configtls.ClientConfig{
				Insecure: true,
			},
			AddrConfig: confignet.AddrConfig{
				Endpoint: endpoint,
			},
			LogsBuilderConfig: func() metadata.LogsBuilderConfig {
				cfg := metadata.DefaultLogsBuilderConfig()
				cfg.Events.DbServerQuerySample.Enabled = true
				cfg.Events.DbServerTopQuery.Enabled = true
				return cfg
			}(),
		}
		ns, err := newPostgreSQLScraper(receiver.Settings{
			TelemetrySettings: component.TelemetrySettings{
				Logger: zap.Must(zap.NewProduction()),
			},
		}, &cfg, newDefaultClientFactory(&cfg), newCache(1000), newTTLCache[string](1000, time.Second))
		require.NoError(t, err)
		return ns
	}

	t.Run("like_matches_go_matcher", func(t *testing.T) {
		db, err := sql.Open("postgres", fmt.Sprintf("postgres://root:otel@%s/otel?sslmode=disable", endpoint))
		require.NoError(t, err)
		defer db.Close()

		patterns := []string{
			"sales*", "*sales", "*sales*", "sales_??", "a_b*", "100%*", `a\*`, "it's*", "Sales*", "ü?",
			// Quotes and backslashes must stay inside the literal.
			"x' OR '1'='1*", `x\' OR 1=1 --*`, `E'\'*`, `*\`, " *", "😀?",
		}
		names := []string{
			"", "sales", "Sales", "sales_eu", "salesXeu", "presales", "a_b", "axb", "100%", "1000", `a\`, `a\b`, "ab", "it's", "ü1", "u1",
			"x' OR '1'='1", "x' OR '1'='1 x", `x\' OR 1=1 -- `, `E'\'`, `\`, " lead", "😀a", "😀",
		}
		for _, pattern := range patterns {
			f := newDatabaseFilter([]string{pattern})
			query := "SELECT $1::name LIKE " + quoteLikePatterns([]string{pattern})[0] + ` ESCAPE E'\\'`
			for _, name := range names {
				var matches bool
				require.NoError(t, db.QueryRowContext(t.Context(), query, name).Scan(&matches))
				assert.Equal(t, matches, f.matches(name), "pattern %q disagrees with PostgreSQL on %q", pattern, name)
			}
		}
	})

	t.Run("metric_databases", func(t *testing.T) {
		tests := []struct {
			databases        []string
			excludeDatabases []string
			expected         []string
		}{
			{databases: []string{"otel*"}, expected: []string{"otel", "otel2"}},
			{databases: []string{"otel", "otel?"}, expected: []string{"otel", "otel2"}},
			{databases: []string{"OTEL*"}},
			{excludeDatabases: []string{"otel?", "post*"}, expected: []string{"otel"}},
			{databases: []string{"*"}, excludeDatabases: []string{"*s"}, expected: []string{"otel", "otel2"}},
		}
		for _, tc := range tests {
			ns := newScraper(t, tc.databases, tc.excludeDatabases)
			listClient, err := ns.clientFactory.getClient(t.Context(), "postgres")
			require.NoError(t, err)
			databases, err := ns.metricDatabases(t.Context(), listClient)
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.expected, databases, "databases %q, exclude_databases %q", tc.databases, tc.excludeDatabases)
			require.NoError(t, listClient.Close())
			require.NoError(t, ns.shutdown(t.Context()))
		}
	})

	t.Run("query_logs", func(t *testing.T) {
		db, err := sql.Open("postgres", fmt.Sprintf("postgres://root:otel@%s/otel2?sslmode=disable", endpoint))
		require.NoError(t, err)
		defer db.Close()
		_, err = db.Exec("Select * from test2 where id = 67")
		require.NoError(t, err)

		hasOtel2Query := func(logs plog.Logs) bool {
			for _, rl := range logs.ResourceLogs().All() {
				for _, sl := range rl.ScopeLogs().All() {
					for _, record := range sl.LogRecords().All() {
						attributes := record.Attributes().AsRaw()
						query, _ := attributes["db.query.text"].(string)
						if strings.HasPrefix(strings.ToLower(query), "select * from test2 where") && attributes["db.namespace"] == "otel2" {
							return true
						}
					}
				}
			}
			return false
		}

		for _, tc := range []struct {
			databases        []string
			excludeDatabases []string
			expected         bool
		}{
			{excludeDatabases: []string{"nomatch*", "x?"}, expected: true},
			{excludeDatabases: []string{"otel?"}, expected: false},
			{excludeDatabases: []string{"rdsadmin", "*2"}, expected: false},
			{databases: []string{"otel2"}, expected: true},
			{databases: []string{"otel"}, expected: false},
			{databases: []string{"otel", "otel?"}, expected: true},
			{databases: []string{"ot*"}, excludeDatabases: []string{"otel2"}, expected: false},
		} {
			ns := newScraper(t, tc.databases, tc.excludeDatabases)
			samples, err := ns.scrapeQuerySamples(t.Context(), 30)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, hasOtel2Query(samples), "query samples with databases %q, exclude_databases %q", tc.databases, tc.excludeDatabases)

			// The first top query scrape records the counters the second reports
			// the increase of.
			_, err = ns.scrapeTopQuery(t.Context(), 30, 30, 30, 0)
			require.NoError(t, err)
			_, err = db.Exec("Select * from test2 where id = 67")
			require.NoError(t, err)
			topQueries, err := ns.scrapeTopQuery(t.Context(), 30, 30, 30, 0)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, hasOtel2Query(topQueries), "top queries with databases %q, exclude_databases %q", tc.databases, tc.excludeDatabases)
			require.NoError(t, ns.shutdown(t.Context()))
		}
	})
}

// pgvector image published on Docker Hub (same registry as the postgres image used
// by the other integration tests). Pinned for reproducibility.
const pgvectorTestImage = "pgvector/pgvector:0.8.0-pg17"

// startPostgresContainerForVector starts a PostgreSQL container with
// pg_stat_statements preloaded and the given init script mounted, then returns a
// database handle connected to the seeded database along with a cleanup func.
func startPostgresContainerForVector(t *testing.T, image, initScript string) (*sql.DB, func()) {
	t.Helper()
	ctx := t.Context()
	ci, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: image,
			Env: map[string]string{
				"POSTGRES_USER":     "root",
				"POSTGRES_PASSWORD": "otel",
				"POSTGRES_DB":       "otel",
			},
			Files: []testcontainers.ContainerFile{{
				HostFilePath:      filepath.Join("testdata", "integration", initScript),
				ContainerFilePath: "/docker-entrypoint-initdb.d/" + initScript,
				FileMode:          0o644,
			}},
			Cmd:          []string{"-c", "shared_preload_libraries=pg_stat_statements"},
			ExposedPorts: []string{postgresqlPort},
			WaitingFor: wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("failed to start container: %v", err)
	}
	host, err := ci.Host(ctx)
	if err != nil {
		t.Fatalf("failed to get container host: %v", err)
	}
	port, err := ci.MappedPort(ctx, postgresqlPort)
	if err != nil {
		t.Fatalf("failed to get mapped port: %v", err)
	}
	connStr := fmt.Sprintf("postgres://root:otel@%s/otel?sslmode=disable", net.JoinHostPort(host, port.Port()))
	db, err := sql.Open("postgres", connStr)
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("failed to ping db: %v", err)
	}
	return db, func() {
		db.Close()
		testcontainers.CleanupContainer(t, ci)
	}
}

// TestVectorSearchClassificationIntegration validates the SQL classification logic
// against a real pgvector-enabled PostgreSQL: every distance function is detected
// (no false negatives), while column names that merely contain distance-function
// substrings and pg_trgm word-similarity operators are excluded (no false positives).
func TestVectorSearchClassificationIntegration(t *testing.T) {
	db, cleanup := startPostgresContainerForVector(t, pgvectorTestImage, "03-init-vector.sql")
	defer cleanup()
	ctx := t.Context()

	// Legitimate pgvector searches: operator and function forms for all six
	// distance functions. These MUST be classified.
	legit := []string{
		"SELECT id FROM items ORDER BY embedding <=> '[0.1,0.2,0.3]' LIMIT 5",
		"SELECT id FROM items ORDER BY embedding <-> '[0.1,0.2,0.3]' LIMIT 5",
		"SELECT id FROM items ORDER BY embedding <#> '[0.1,0.2,0.3]' LIMIT 5",
		"SELECT id FROM items ORDER BY embedding <+> '[0.1,0.2,0.3]' LIMIT 5",
		"SELECT id FROM items ORDER BY cosine_distance(embedding, '[0.1,0.2,0.3]') LIMIT 5",
		"SELECT id FROM items ORDER BY l2_distance(embedding, '[0.1,0.2,0.3]') LIMIT 5",
		"SELECT id FROM bitems ORDER BY b <~> B'10101010' LIMIT 5",
		"SELECT id FROM bitems ORDER BY b <%> B'10101010' LIMIT 5",
	}
	// Traps that MUST NOT be classified as vector searches:
	//   - column names containing distance-function substrings (word-boundary guard)
	//   - pg_trgm word-similarity operators <<-> and <->> (refined <-> guard)
	traps := []string{
		"SELECT cosine_distance_threshold, inner_product_score, my_l2_distance_col FROM fp_cols WHERE id > 0",
		"SELECT id FROM docs ORDER BY body <<-> 'abc' LIMIT 5",
		"SELECT id FROM docs ORDER BY body <->> 'abc' LIMIT 5",
	}
	for _, q := range append(append([]string{}, legit...), traps...) {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("failed to execute workload query %q: %v", q, err)
		}
	}

	stats, err := (&postgreSQLClient{client: db}).getVectorSearchStats(ctx)
	if err != nil {
		t.Fatalf("getVectorSearchStats failed: %v", err)
	}

	got := make(map[string]int64, len(stats))
	for _, s := range stats {
		got[s.distanceFunction] = s.calls
	}

	// No false negatives: every distance function is detected with a positive count.
	for _, fn := range []string{"cosine", "l2", "inner_product", "l1", "hamming", "jaccard"} {
		assert.Contains(t, got, fn, "expected distance function %q to be classified", fn)
		assert.Positive(t, got[fn], "expected positive call count for distance function %q", fn)
	}
	// No false positives: only the six expected classifications are present. Any leaked
	// trap statement would add an extra row (or an empty-string classification).
	assert.Len(t, stats, 6)
	assert.NotContains(t, got, "", "no statement should produce an unclassified (NULL) distance function")
}

// TestVectorSearchExtensionGateIntegration validates that no vector-search metrics
// are produced when pgvector is not installed, even though pg_trgm (which overloads
// the <-> operator) is present and its distance operators appear in pg_stat_statements.
func TestVectorSearchExtensionGateIntegration(t *testing.T) {
	db, cleanup := startPostgresContainerForVector(t, fmt.Sprintf("postgres:%s", post17TestVersion), "04-init-trgm.sql")
	defer cleanup()
	ctx := t.Context()

	for _, q := range []string{
		"SELECT id FROM docs ORDER BY body <-> 'abc' LIMIT 5",
		"SELECT id FROM docs ORDER BY body <<-> 'abc' LIMIT 5",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("failed to execute workload query %q: %v", q, err)
		}
	}

	stats, err := (&postgreSQLClient{client: db}).getVectorSearchStats(ctx)
	if err != nil {
		t.Fatalf("getVectorSearchStats failed: %v", err)
	}
	assert.Empty(t, stats, "extension gate should suppress vector metrics when pgvector is not installed")
}

// TestVectorInsertStatsIntegration validates that inserts into pgvector tables are
// counted (no false negatives) while inserts into non-vector tables (including a
// table whose name is a prefix of a vector table) and non-insert statements over
// vector tables are excluded (no false positives).
func TestVectorInsertStatsIntegration(t *testing.T) {
	db, cleanup := startPostgresContainerForVector(t, pgvectorTestImage, "03-init-vector.sql")
	defer cleanup()
	ctx := t.Context()

	// Reset so the init-time seed inserts do not affect the deterministic counts below.
	if _, err := db.ExecContext(ctx, "SELECT pg_stat_statements_reset()"); err != nil {
		t.Fatalf("failed to reset pg_stat_statements: %v", err)
	}

	// Inserts into the vector table "items". SUM(rows) must be 6: three single-row
	// inserts plus one three-row insert.
	vectorInserts := []string{
		"INSERT INTO items (embedding) VALUES ('[0.1,0.2,0.3]')",
		"INSERT INTO items (embedding) VALUES ('[0.2,0.3,0.4]')",
		"INSERT INTO items (embedding) VALUES ('[0.9,0.8,0.7]')",
		"INSERT INTO items (embedding) VALUES ('[0.1,0.1,0.1]'), ('[0.2,0.2,0.2]'), ('[0.3,0.3,0.3]')",
	}
	// Statements that MUST NOT be counted:
	//   - inserts into non-vector tables (docs, fp_cols)
	//   - insert into items_archive (name is a prefix of the vector table "items")
	//   - a SELECT and an UPDATE over the vector table (not inserts)
	nonInserts := []string{
		"INSERT INTO docs (body) VALUES ('hello')",
		"INSERT INTO fp_cols (id) VALUES (99)",
		"INSERT INTO items_archive (note) VALUES ('archived')",
		"SELECT id FROM items ORDER BY embedding <-> '[0.1,0.2,0.3]' LIMIT 1",
		"UPDATE items SET embedding = '[0.5,0.5,0.5]' WHERE id = 1",
	}
	for _, q := range append(append([]string{}, vectorInserts...), nonInserts...) {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("failed to execute workload query %q: %v", q, err)
		}
	}

	stats, err := (&postgreSQLClient{client: db}).getVectorInsertStats(ctx)
	if err != nil {
		t.Fatalf("getVectorInsertStats failed: %v", err)
	}

	if len(stats) != 1 {
		t.Fatalf("expected exactly one aggregated insert-stats row, got %d", len(stats))
	}
	// No false negatives and no false positives: exactly the six rows inserted into the
	// vector table are counted.
	assert.Equal(t, int64(6), stats[0].rows)
	assert.Positive(t, stats[0].totalExecTime, "expected positive cumulative insert duration")
}

// pre17TestVersion/post17TestVersion also straddle the PG14 boundary this test
// cares about (partitioned tables only appear in pg_stat_user_tables from PG14 on).
func TestTableCountMatchesTableMetrics(t *testing.T) {
	t.Run("pre14", tableCountEquivalenceTest(pre17TestVersion))
	t.Run("post14", tableCountEquivalenceTest(post17TestVersion))
}

func tableCountEquivalenceTest(pgVersion string) func(*testing.T) {
	return func(t *testing.T) {
		ci, err := testcontainers.GenericContainer(
			t.Context(),
			testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image: fmt.Sprintf("postgres:%s", pgVersion),
					Env: map[string]string{
						"POSTGRES_USER":     "root",
						"POSTGRES_PASSWORD": "otel",
						"POSTGRES_DB":       "otel",
					},
					Files: []testcontainers.ContainerFile{{
						HostFilePath:      filepath.Join("testdata", "integration", "03-table-count-init.sql"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
						FileMode:          700,
					}},
					ExposedPorts: []string{postgresqlPort},
					// A listening port is not enough: the postgres image runs a temporary
					// server for its init scripts, so the port accepts connections while the
					// real server is still "starting up" (57P03). The readiness log line is
					// emitted twice -- once for the init server, once for the real one -- so
					// waiting for the second occurrence guarantees the DB is ready to query.
					WaitingFor: wait.ForLog("database system is ready to accept connections").
						WithOccurrence(2).
						WithStartupTimeout(2 * time.Minute),
				},
			},
		)
		require.NoError(t, err)
		defer testcontainers.CleanupContainer(t, ci)

		err = ci.Start(t.Context())
		require.NoError(t, err)

		p, err := ci.MappedPort(t.Context(), postgresqlPort)
		require.NoError(t, err)

		clientDB, err := getDB(t.Context(), postgreSQLConfig{
			username: "otelu",
			password: "otelp",
			address: confignet.AddrConfig{
				Endpoint: net.JoinHostPort("localhost", p.Port()),
			},
			tls: configtls.ClientConfig{
				Insecure: true,
			},
		}, "otel")
		require.NoError(t, err)

		client := postgreSQLClient{client: clientDB, closeFn: clientDB.Close}
		defer func() {
			require.NoError(t, client.Close())
		}()

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		tableMetrics, err := client.getDatabaseTableMetrics(ctx, "otel")
		require.NoError(t, err)
		count, err := client.getTableCount(ctx)
		require.NoError(t, err)

		assert.Greater(t, len(tableMetrics), 2, "fixture should include partitions and materialized views, not just plain tables")
		assert.Equal(t, int64(len(tableMetrics)), count, "cheap table count must equal the full per-table query's row count")
	}
}

// TestTableSizeIncludesIndexesAndToast is a regression test for the table_size
// query using pg_relation_size, which silently excludes a table's indexes and
// TOAST storage. Both fixture tables are built so pg_total_relation_size
// exceeds pg_relation_size by an unambiguous, multi-page margin: reverting to
// pg_relation_size (or only adding index size, but forgetting TOAST) fails
// this test rather than passing by a rounding coincidence.
//
// Run against both sides of the PG14 pg_stat_user_tables boundary that
// tableCountEquivalenceTest also straddles: pg_total_relation_size and TOAST
// storage predate both test versions, but nothing else in this file exercises
// table_size against a real database on pre17TestVersion.
func TestTableSizeIncludesIndexesAndToast(t *testing.T) {
	t.Run("pre17", tableSizeIncludesIndexesAndToastTest(pre17TestVersion))
	t.Run("post17", tableSizeIncludesIndexesAndToastTest(post17TestVersion))
}

func tableSizeIncludesIndexesAndToastTest(pgVersion string) func(*testing.T) {
	return func(t *testing.T) {
		ci, err := testcontainers.GenericContainer(
			t.Context(),
			testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image: fmt.Sprintf("postgres:%s", pgVersion),
					Env: map[string]string{
						"POSTGRES_USER":     "root",
						"POSTGRES_PASSWORD": "otel",
						"POSTGRES_DB":       "otel",
					},
					Files: []testcontainers.ContainerFile{{
						HostFilePath:      filepath.Join("testdata", "integration", "03-table-size-init.sql"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
						FileMode:          700,
					}},
					ExposedPorts: []string{postgresqlPort},
					// A listening port is not enough: the postgres image runs a temporary
					// server for its init scripts, so the port accepts connections while the
					// real server is still "starting up" (57P03). The readiness log line is
					// emitted twice -- once for the init server, once for the real one -- so
					// waiting for the second occurrence guarantees the DB is ready to query.
					WaitingFor: wait.ForLog("database system is ready to accept connections").
						WithOccurrence(2).
						WithStartupTimeout(2 * time.Minute),
				},
			},
		)
		require.NoError(t, err)
		defer testcontainers.CleanupContainer(t, ci)

		require.NoError(t, ci.Start(t.Context()))

		p, err := ci.MappedPort(t.Context(), postgresqlPort)
		require.NoError(t, err)

		clientDB, err := getDB(t.Context(), postgreSQLConfig{
			username: "otelu",
			password: "otelp",
			address: confignet.AddrConfig{
				Endpoint: net.JoinHostPort("localhost", p.Port()),
			},
			tls: configtls.ClientConfig{
				Insecure: true,
			},
		}, "otel")
		require.NoError(t, err)

		client := postgreSQLClient{client: clientDB, closeFn: clientDB.Close}
		defer func() {
			require.NoError(t, client.Close())
		}()

		// The receiver's own connection runs as otelu, so compute the reference
		// values it can actually see rather than as the superuser -- a permission
		// gap here would otherwise surface as a silent 0, not a test failure.
		referenceQuery := `SELECT
    c.relname,
    pg_total_relation_size(c.oid),
    pg_relation_size(c.oid),
    pg_indexes_size(c.oid),
    COALESCE(pg_total_relation_size(c.reltoastrelid), 0)
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relname IN ('big_index_table', 'toasted_table') AND n.nspname = 'public';`

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()

		rows, err := clientDB.QueryContext(ctx, referenceQuery)
		require.NoError(t, err)
		defer rows.Close()

		type reference struct {
			totalSize, relationSize, indexesSize, toastSize int64
		}
		referenceByTable := map[string]reference{}
		for rows.Next() {
			var name string
			var ref reference
			require.NoError(t, rows.Scan(&name, &ref.totalSize, &ref.relationSize, &ref.indexesSize, &ref.toastSize))
			referenceByTable[name] = ref
		}
		require.NoError(t, rows.Err())
		require.Len(t, referenceByTable, 2, "reference query should see both fixture tables")

		tableMetrics, err := client.getDatabaseTableMetrics(ctx, "otel")
		require.NoError(t, err)

		indexRef := referenceByTable["big_index_table"]
		require.Positive(t, indexRef.indexesSize, "fixture bug: index has no measurable size, assertion below would be vacuous")
		indexStats, ok := tableMetrics[tableKey("otel", "public", "big_index_table")]
		require.True(t, ok, "big_index_table missing from getDatabaseTableMetrics result")
		assert.Equal(t, indexRef.totalSize, indexStats.size,
			"postgresql.table.size must equal pg_total_relation_size, not pg_relation_size alone")
		assert.Greater(t, indexStats.size, indexRef.relationSize,
			"reported size must exceed the data-only size now that the table has a non-trivial index")

		toastRef := referenceByTable["toasted_table"]
		require.Positive(t, toastRef.toastSize, "fixture bug: no TOAST data was created, assertion below would be vacuous")
		toastStats, ok := tableMetrics[tableKey("otel", "public", "toasted_table")]
		require.True(t, ok, "toasted_table missing from getDatabaseTableMetrics result")
		assert.Equal(t, toastRef.totalSize, toastStats.size,
			"postgresql.table.size must equal pg_total_relation_size, not pg_relation_size alone")
		assert.Greater(t, toastStats.size, toastRef.relationSize+toastRef.indexesSize,
			"reported size must include TOAST data, not just the main heap and indexes")
	}
}

// TestGetBackendsBreakdown runs getBackends on a real server for every grouping, with and without
// pg_monitor, and checks the totals, the rows and the "unknown" values of hidden backends.
func TestGetBackendsBreakdown(t *testing.T) {
	t.Run("pre17", getBackendsBreakdownTest(pre17TestVersion))
	t.Run("post17", getBackendsBreakdownTest(post17TestVersion))
}

func getBackendsBreakdownTest(pgVersion string) func(*testing.T) {
	return func(t *testing.T) {
		ci, err := testcontainers.GenericContainer(
			t.Context(),
			testcontainers.GenericContainerRequest{
				ContainerRequest: testcontainers.ContainerRequest{
					Image: fmt.Sprintf("postgres:%s", pgVersion),
					// Autovacuum workers would change the totals between queries.
					Cmd: []string{"-c", "autovacuum=off"},
					Env: map[string]string{
						"POSTGRES_USER":     "root",
						"POSTGRES_PASSWORD": "otel",
						"POSTGRES_DB":       "otel",
					},
					Files: []testcontainers.ContainerFile{{
						HostFilePath:      filepath.Join("testdata", "integration", "01-init.sql"),
						ContainerFilePath: "/docker-entrypoint-initdb.d/01-init.sql",
						FileMode:          700,
					}},
					ExposedPorts: []string{postgresqlPort},
					// The first readiness log comes from the init server; wait for the second.
					WaitingFor: wait.ForLog("database system is ready to accept connections").
						WithOccurrence(2).
						WithStartupTimeout(2 * time.Minute),
				},
			},
		)
		require.NoError(t, err)
		defer testcontainers.CleanupContainer(t, ci)

		err = ci.Start(t.Context())
		require.NoError(t, err)

		p, err := ci.MappedPort(t.Context(), postgresqlPort)
		require.NoError(t, err)
		rootDSN := fmt.Sprintf("postgres://root:otel@localhost:%s/otel?sslmode=disable", p.Port())

		rootDB, err := sql.Open("postgres", rootDSN)
		require.NoError(t, err)
		defer rootDB.Close()
		// A monitoring user without pg_monitor.
		_, err = rootDB.Exec("CREATE ROLE unprivileged LOGIN PASSWORD 'unprivilegedp'")
		require.NoError(t, err)

		// One session holds a lock (idle in transaction); another waits on it.
		holder, err := rootDB.Begin()
		require.NoError(t, err)
		defer func() {
			_ = holder.Rollback()
		}()
		_, err = holder.Exec("LOCK TABLE table1 IN ACCESS EXCLUSIVE MODE")
		require.NoError(t, err)

		waiterDB, err := sql.Open("postgres", rootDSN)
		require.NoError(t, err)
		defer waiterDB.Close()
		waiterCtx, cancelWaiter := context.WithCancel(t.Context())
		waiterDone := make(chan struct{})
		go func() {
			defer close(waiterDone)
			_, _ = waiterDB.ExecContext(waiterCtx, "SELECT * FROM table1")
		}()
		defer func() {
			cancelWaiter()
			<-waiterDone
		}()
		require.Eventually(t, func() bool {
			var waiting int
			err := rootDB.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE datname = 'otel' AND wait_event_type = 'Lock'").Scan(&waiting)
			return err == nil && waiting == 1
		}, 30*time.Second, 100*time.Millisecond)

		for _, monitor := range []struct {
			username   string
			password   string
			privileged bool
		}{
			{username: "otelu", password: "otelp", privileged: true},
			{username: "unprivileged", password: "unprivilegedp", privileged: false},
		} {
			t.Run(monitor.username, func(t *testing.T) {
				clientDB, err := getDB(t.Context(), postgreSQLConfig{
					username: monitor.username,
					password: monitor.password,
					address: confignet.AddrConfig{
						Endpoint: net.JoinHostPort("localhost", p.Port()),
					},
					tls: configtls.ClientConfig{
						Insecure: true,
					},
				}, "otel")
				require.NoError(t, err)
				// One connection, so the client adds no backends between queries.
				clientDB.SetMaxOpenConns(1)
				client := postgreSQLClient{client: clientDB, closeFn: clientDB.Close}
				defer func() {
					require.NoError(t, client.Close())
				}()

				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()

				totals, err := client.getBackends(ctx, []string{"otel"}, backendGrouping{})
				require.NoError(t, err)
				require.Len(t, totals["otel"], 1)
				total := totals["otel"][0].count
				// At least the client, the lock holder and the waiter.
				require.GreaterOrEqual(t, total, int64(3))

				for i := range 8 {
					grouping := backendGrouping{backendType: i&1 != 0, state: i&2 != 0, waitEventType: i&4 != 0}
					backends, err := client.getBackends(ctx, []string{"otel"}, grouping)
					require.NoError(t, err, "grouping %+v", grouping)

					var sum int64
					backendTypes := map[string]int64{}
					states := map[string]int64{}
					waitEventTypes := map[string]int64{}
					seen := map[backendStateCount]bool{}
					for _, b := range backends["otel"] {
						sum += b.count
						backendTypes[b.backendType] += b.count
						states[b.state] += b.count
						waitEventTypes[b.waitEventType] += b.count
						key := b
						key.count = 0
						require.False(t, seen[key], "grouping %+v returned %+v twice", grouping, key)
						seen[key] = true
						require.Equal(t, grouping.backendType, b.backendType != "", "grouping %+v row %+v", grouping, b)
						require.Equal(t, grouping.state, b.state != "", "grouping %+v row %+v", grouping, b)
						require.Equal(t, grouping.waitEventType, b.waitEventType != "", "grouping %+v row %+v", grouping, b)
					}
					require.Equal(t, total, sum, "grouping %+v must split the total, not change it", grouping)

					if monitor.privileged {
						if grouping.backendType {
							require.Equal(t, total, backendTypes["client backend"], "grouping %+v", grouping)
						}
						if grouping.state {
							require.Equal(t, int64(1), states["idle in transaction"], "grouping %+v", grouping)
							require.Zero(t, states["unknown"], "grouping %+v", grouping)
						}
						if grouping.waitEventType {
							require.Equal(t, int64(1), waitEventTypes["Lock"], "grouping %+v", grouping)
							require.Zero(t, waitEventTypes["unknown"], "grouping %+v", grouping)
						}
						continue
					}
					// Without pg_monitor, only the client's own session is visible.
					if grouping.backendType {
						require.Equal(t, total-1, backendTypes["unknown"], "grouping %+v", grouping)
						require.Equal(t, int64(1), backendTypes["client backend"], "grouping %+v", grouping)
					}
					if grouping.state {
						require.Equal(t, total-1, states["unknown"], "grouping %+v", grouping)
						require.Equal(t, int64(1), states["active"], "grouping %+v", grouping)
					}
					if grouping.waitEventType {
						require.Equal(t, total-1, waitEventTypes["unknown"], "grouping %+v", grouping)
						require.Zero(t, waitEventTypes["Lock"], "grouping %+v", grouping)
					}
				}
			})
		}
	}
}
