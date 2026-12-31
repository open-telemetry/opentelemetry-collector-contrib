// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

func TestGetBackendsRowError(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}
	rows := sqlmock.NewRows([]string{"datname", "count"}).
		AddRow("db1", int64(3)).
		AddRow("db2", int64(1)).
		AddRow("db3", int64(4)).
		RowError(1, errors.New("connection reset by peer"))
	mock.ExpectQuery("SELECT datname, count(*) as count from pg_stat_activity GROUP BY datname;").
		WillReturnRows(rows)

	got, err := client.getBackends(t.Context(), nil, backendGrouping{})
	require.ErrorContains(t, err, "connection reset by peer")
	assert.Equal(t, map[databaseName][]backendStateCount{
		databaseName("db1"): {{count: 3}},
	}, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListDatabasesRowError(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}
	rows := sqlmock.NewRows([]string{"datname"}).
		AddRow("db1").
		AddRow("db2").
		RowError(1, errors.New("connection reset by peer"))
	mock.ExpectQuery("SELECT datname FROM pg_database\n\tWHERE datistemplate = false;").
		WillReturnRows(rows)

	got, err := client.listDatabases(t.Context())
	require.ErrorContains(t, err, "connection reset by peer")
	assert.Equal(t, []string{"db1"}, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestQueryRowErrors(t *testing.T) {
	rowErr := errors.New("connection reset by peer")
	tests := []struct {
		name  string
		cols  int
		lead  int
		setup func(t *testing.T)
		call  func(t *testing.T, client *postgreSQLClient) (int, error)
	}{
		{
			name: "getDatabaseStats",
			cols: 13,
			lead: 1,
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.getDatabaseStats(t.Context(), nil)
				return len(got), err
			},
		},
		{
			name: "queryDatabaseLocks",
			cols: 4,
			lead: 3,
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.queryDatabaseLocks(t.Context(), "SELECT locks")
				return len(got), err
			},
		},
		{
			name: "getDatabaseSize",
			cols: 2,
			lead: 1,
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.getDatabaseSize(t.Context(), nil)
				return len(got), err
			},
		},
		{
			name: "getDatabaseTableMetrics",
			cols: 11,
			lead: 2,
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.getDatabaseTableMetrics(t.Context(), "db1")
				return len(got), err
			},
		},
		{
			name: "getBlocksReadByTable",
			cols: 10,
			lead: 2,
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.getBlocksReadByTable(t.Context(), "db1")
				return len(got), err
			},
		},
		{
			name: "getIndexStats",
			cols: 5,
			lead: 3,
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.getIndexStats(t.Context(), "db1")
				return len(got), err
			},
		},
		{
			name: "getFunctionStats",
			cols: 3,
			lead: 2,
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.getFunctionStats(t.Context(), "db1")
				return len(got), err
			},
		},
		{
			name: "getDeprecatedReplicationStats",
			cols: 5,
			lead: 1,
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.getDeprecatedReplicationStats(t.Context())
				return len(got), err
			},
		},
		{
			name: "getReplicationStats",
			cols: 5,
			lead: 1,
			setup: func(t *testing.T) {
				t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PostgresqlreceiverPreciselagmetricsFeatureGate, true))
			},
			call: func(t *testing.T, client *postgreSQLClient) (int, error) {
				got, err := client.getReplicationStats(t.Context())
				return len(got), err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup(t)
			}
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			cols := make([]string, tc.cols)
			for i := range cols {
				cols[i] = "c"
			}
			row := make([]driver.Value, tc.cols)
			for i := range row {
				switch {
				case i < tc.lead:
					row[i] = "db1"
				case tc.name == "getReplicationStats" && i > 1:
					row[i] = float64(1)
				default:
					row[i] = int64(1)
				}
			}
			rows := sqlmock.NewRows(cols).AddRow(row...).AddRow(row...).RowError(1, rowErr)
			mock.ExpectQuery(".*").WillReturnRows(rows).RowsWillBeClosed()

			client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}
			got, err := tc.call(t, client)
			require.ErrorContains(t, err, "connection reset by peer")
			assert.Equal(t, 1, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestIsReadOnlyQuery(t *testing.T) {
	for _, query := range []string{
		"SELECT * FROM users",
		"TABLE users",
		"VALUES ($1)",
		"/* UPDATE */ WITH data AS (SELECT $1) SELECT * FROM data",
		`SELECT "into", 'FOR SHARE', $$FOR UPDATE$$ /* outer /* nested */ FOR UPDATE */`,
		"SELECT * FROM jobs -- FOR UPDATE",
	} {
		assert.True(t, isReadOnlyQuery(query), query)
	}
	for _, query := range []string{
		"INSERT INTO users VALUES ($1)",
		"UPDATE users SET name = $1",
		"DELETE FROM users",
		"MERGE INTO users USING updates ON users.id = updates.id WHEN MATCHED THEN DELETE",
		"SELECT * INTO users_copy FROM users",
		"WITH removed AS (DELETE FROM users RETURNING id) SELECT * FROM removed",
		"WITH ids AS (SELECT $1 AS id) /* batch */ UPDATE users SET active = true FROM ids",
		"WITH jobs AS (SELECT * FROM queue FOR UPDATE SKIP LOCKED) SELECT * FROM jobs",
		"SELECT * FROM users FOR NO KEY UPDATE OF users",
		"SELECT * FROM users for /* lock */ share NOWAIT",
		"SELECT * FROM users FOR KEY\nSHARE",
	} {
		assert.False(t, isReadOnlyQuery(query), query)
	}
}

func TestQuoteDatabaseList(t *testing.T) {
	tests := []struct {
		name      string
		databases []string
		expected  string
	}{
		{name: "nil", databases: nil, expected: ""},
		{name: "empty", databases: []string{}, expected: ""},
		{name: "single", databases: []string{"rdsadmin"}, expected: "'rdsadmin'"},
		{name: "multiple preserves order", databases: []string{"b", "a"}, expected: "'b','a'"},
		{name: "doubles embedded single quotes", databases: []string{"o'brien"}, expected: "'o''brien'"},
		{name: "backslashes use E-escaped form", databases: []string{`db\name`}, expected: ` E'db\\name'`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, quoteDatabaseList(tc.databases))
		})
	}
}

func TestGetDatabaseConflicts(t *testing.T) {
	conflictColumns := []string{"datname", "confl_tablespace", "confl_lock", "confl_snapshot", "confl_bufferpin", "confl_deadlock"}

	tests := []struct {
		name        string
		databases   []string
		expectedSQL string
		rows        *sqlmock.Rows
		expected    map[databaseName]databaseConflictStats
	}{
		{
			name:        "all databases",
			databases:   nil,
			expectedSQL: "SELECT datname, confl_tablespace, confl_lock, confl_snapshot, confl_bufferpin, confl_deadlock FROM pg_stat_database_conflicts;",
			rows: sqlmock.NewRows(conflictColumns).
				AddRow("otel", 1, 2, 3, 4, 5).
				AddRow("telemetry", 6, 7, 8, 9, 10),
			expected: map[databaseName]databaseConflictStats{
				"otel":      {conflTablespace: 1, conflLock: 2, conflSnapshot: 3, conflBufferpin: 4, conflDeadlock: 5},
				"telemetry": {conflTablespace: 6, conflLock: 7, conflSnapshot: 8, conflBufferpin: 9, conflDeadlock: 10},
			},
		},
		{
			name:        "filtered by database",
			databases:   []string{"otel"},
			expectedSQL: "SELECT datname, confl_tablespace, confl_lock, confl_snapshot, confl_bufferpin, confl_deadlock FROM pg_stat_database_conflicts WHERE datname IN ('otel');",
			rows: sqlmock.NewRows(conflictColumns).
				AddRow("otel", 0, 0, 0, 0, 0),
			expected: map[databaseName]databaseConflictStats{
				"otel": {},
			},
		},
		{
			name:        "rows with empty datname are skipped",
			databases:   nil,
			expectedSQL: "SELECT datname, confl_tablespace, confl_lock, confl_snapshot, confl_bufferpin, confl_deadlock FROM pg_stat_database_conflicts;",
			rows: sqlmock.NewRows(conflictColumns).
				AddRow("", 1, 1, 1, 1, 1).
				AddRow("otel", 2, 2, 2, 2, 2),
			expected: map[databaseName]databaseConflictStats{
				"otel": {conflTablespace: 2, conflLock: 2, conflSnapshot: 2, conflBufferpin: 2, conflDeadlock: 2},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()

			client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

			mock.ExpectQuery(tc.expectedSQL).WillReturnRows(tc.rows)

			conflicts, err := client.getDatabaseConflicts(t.Context(), tc.databases)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, conflicts)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestGetExecutionTimeStats(t *testing.T) {
	const baseSQL = "SELECT pd.datname AS datname, SUM(pss.total_exec_time) / 1000.0 AS execution_time_seconds FROM pg_stat_statements pss JOIN pg_database pd ON pss.dbid = pd.oid"
	columns := []string{"datname", "execution_time_seconds"}

	tests := []struct {
		name        string
		databases   []string
		expectedSQL string
		rows        *sqlmock.Rows
		queryErr    error
		expected    map[databaseName]float64
		wantErr     bool
	}{
		{
			name:        "all databases",
			databases:   nil,
			expectedSQL: baseSQL + " GROUP BY datname;",
			// total_exec_time is reported in milliseconds; the query divides by 1000 to return seconds.
			rows: sqlmock.NewRows(columns).
				AddRow("otel", 1.5).
				AddRow("telemetry", 42.25),
			expected: map[databaseName]float64{
				"otel":      1.5,
				"telemetry": 42.25,
			},
		},
		{
			name:        "filtered by database",
			databases:   []string{"otel"},
			expectedSQL: baseSQL + " WHERE datname IN ('otel') GROUP BY datname;",
			rows: sqlmock.NewRows(columns).
				AddRow("otel", 0.0),
			expected: map[databaseName]float64{
				"otel": 0.0,
			},
		},
		{
			name:        "rows with empty datname are skipped",
			databases:   nil,
			expectedSQL: baseSQL + " GROUP BY datname;",
			rows: sqlmock.NewRows(columns).
				AddRow("", 9.9).
				AddRow("otel", 2.5),
			expected: map[databaseName]float64{
				"otel": 2.5,
			},
		},
		{
			name:        "query error when pg_stat_statements is unavailable",
			databases:   nil,
			expectedSQL: baseSQL + " GROUP BY datname;",
			queryErr:    errors.New(`relation "pg_stat_statements" does not exist`),
			expected:    nil,
			wantErr:     true,
		},
		{
			name:        "row scan error on non-numeric value",
			databases:   nil,
			expectedSQL: baseSQL + " GROUP BY datname;",
			rows: sqlmock.NewRows(columns).
				AddRow("otel", "not-a-number"),
			expected: map[databaseName]float64{},
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()

			client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

			if tc.queryErr != nil {
				mock.ExpectQuery(tc.expectedSQL).WillReturnError(tc.queryErr)
			} else {
				mock.ExpectQuery(tc.expectedSQL).WillReturnRows(tc.rows)
			}

			stats, err := client.getExecutionTimeStats(t.Context(), tc.databases)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expected, stats)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestGetBackends(t *testing.T) {
	const (
		selectDatname       = "SELECT datname"
		selectBackendType   = ", coalesce(backend_type, 'unknown') as backend_type"
		selectState         = ", coalesce(state, 'unknown') as state"
		waitEventTypeExpr   = "CASE WHEN backend_type IS NULL THEN 'unknown' ELSE coalesce(wait_event_type, 'none') END"
		selectWaitEventType = ", " + waitEventTypeExpr + " as wait_event_type"
		fromActivity        = ", count(*) as count from pg_stat_activity"
	)
	allGrouping := backendGrouping{backendType: true, state: true, waitEventType: true}
	allSQL := selectDatname + selectBackendType + selectState + selectWaitEventType + fromActivity
	allGroupBy := " GROUP BY datname, backend_type, state, " + waitEventTypeExpr + ";"
	allColumns := []string{"datname", "backend_type", "state", "wait_event_type", "count"}

	tests := []struct {
		name        string
		databases   []string
		grouping    backendGrouping
		expectedSQL string
		rows        *sqlmock.Rows
		queryErr    error
		expected    map[databaseName][]backendStateCount
		wantErr     bool
	}{
		{
			// The default query is the same as before the breakdown existed.
			name:        "no grouping counts backends per database only",
			grouping:    backendGrouping{},
			expectedSQL: "SELECT datname, count(*) as count from pg_stat_activity GROUP BY datname;",
			rows: sqlmock.NewRows([]string{"datname", "count"}).
				AddRow("otel", 12).
				AddRow("telemetry", 1),
			expected: map[databaseName][]backendStateCount{
				"otel":      {{count: 12}},
				"telemetry": {{count: 1}},
			},
		},
		{
			name:        "no grouping filtered by database",
			databases:   []string{"otel"},
			grouping:    backendGrouping{},
			expectedSQL: "SELECT datname, count(*) as count from pg_stat_activity WHERE datname IN ('otel') GROUP BY datname;",
			rows:        sqlmock.NewRows([]string{"datname", "count"}).AddRow("otel", 12),
			expected: map[databaseName][]backendStateCount{
				"otel": {{count: 12}},
			},
		},
		{
			name:        "backend type only",
			grouping:    backendGrouping{backendType: true},
			expectedSQL: selectDatname + selectBackendType + fromActivity + " GROUP BY datname, backend_type;",
			rows: sqlmock.NewRows([]string{"datname", "backend_type", "count"}).
				AddRow("otel", "client backend", 10).
				AddRow("otel", "autovacuum worker", 2),
			expected: map[databaseName][]backendStateCount{
				"otel": {
					{backendType: "client backend", count: 10},
					{backendType: "autovacuum worker", count: 2},
				},
			},
		},
		{
			name:        "state only",
			grouping:    backendGrouping{state: true},
			expectedSQL: selectDatname + selectState + fromActivity + " GROUP BY datname, state;",
			rows: sqlmock.NewRows([]string{"datname", "state", "count"}).
				AddRow("otel", "active", 5).
				AddRow("otel", "idle", 7),
			expected: map[databaseName][]backendStateCount{
				"otel": {
					{state: "active", count: 5},
					{state: "idle", count: 7},
				},
			},
		},
		{
			name:        "wait event type only",
			grouping:    backendGrouping{waitEventType: true},
			expectedSQL: selectDatname + selectWaitEventType + fromActivity + " GROUP BY datname, " + waitEventTypeExpr + ";",
			rows: sqlmock.NewRows([]string{"datname", "wait_event_type", "count"}).
				AddRow("otel", "none", 4).
				AddRow("otel", "Lock", 8),
			expected: map[databaseName][]backendStateCount{
				"otel": {
					{waitEventType: "none", count: 4},
					{waitEventType: "Lock", count: 8},
				},
			},
		},
		{
			// Hidden backends report "unknown", not "none".
			name:        "wait event type of hidden backends is unknown",
			grouping:    backendGrouping{waitEventType: true},
			expectedSQL: selectDatname + selectWaitEventType + fromActivity + " GROUP BY datname, " + waitEventTypeExpr + ";",
			rows: sqlmock.NewRows([]string{"datname", "wait_event_type", "count"}).
				AddRow("otel", "none", 1).
				AddRow("otel", "unknown", 3),
			expected: map[databaseName][]backendStateCount{
				"otel": {
					{waitEventType: "none", count: 1},
					{waitEventType: "unknown", count: 3},
				},
			},
		},
		{
			name:        "state and wait event type",
			grouping:    backendGrouping{state: true, waitEventType: true},
			expectedSQL: selectDatname + selectState + selectWaitEventType + fromActivity + " GROUP BY datname, state, " + waitEventTypeExpr + ";",
			rows: sqlmock.NewRows([]string{"datname", "state", "wait_event_type", "count"}).
				AddRow("otel", "active", "Lock", 3),
			expected: map[databaseName][]backendStateCount{
				"otel": {{state: "active", waitEventType: "Lock", count: 3}},
			},
		},
		{
			name:        "groups backends by backend type, state and wait event type",
			grouping:    allGrouping,
			expectedSQL: allSQL + allGroupBy,
			rows: sqlmock.NewRows(allColumns).
				AddRow("otel", "client backend", "active", "none", 3).
				AddRow("otel", "client backend", "idle", "Client", 7).
				AddRow("otel", "autovacuum worker", "active", "none", 2).
				AddRow("telemetry", "client backend", "idle in transaction", "Lock", 1),
			expected: map[databaseName][]backendStateCount{
				"otel": {
					{backendType: "client backend", state: "active", waitEventType: "none", count: 3},
					{backendType: "client backend", state: "idle", waitEventType: "Client", count: 7},
					{backendType: "autovacuum worker", state: "active", waitEventType: "none", count: 2},
				},
				"telemetry": {
					{backendType: "client backend", state: "idle in transaction", waitEventType: "Lock", count: 1},
				},
			},
		},
		{
			name:        "full grouping filtered by database",
			databases:   []string{"otel"},
			grouping:    allGrouping,
			expectedSQL: allSQL + " WHERE datname IN ('otel')" + allGroupBy,
			rows: sqlmock.NewRows(allColumns).
				AddRow("otel", "client backend", "active", "none", 2),
			expected: map[databaseName][]backendStateCount{
				"otel": {{backendType: "client backend", state: "active", waitEventType: "none", count: 2}},
			},
		},
		{
			name:        "rows with empty datname are skipped",
			grouping:    allGrouping,
			expectedSQL: allSQL + allGroupBy,
			rows: sqlmock.NewRows(allColumns).
				AddRow("", "client backend", "active", "none", 9).
				AddRow("otel", "client backend", "active", "none", 1),
			expected: map[databaseName][]backendStateCount{
				"otel": {{backendType: "client backend", state: "active", waitEventType: "none", count: 1}},
			},
		},
		{
			name:        "query error",
			grouping:    allGrouping,
			expectedSQL: allSQL + allGroupBy,
			queryErr:    errors.New("permission denied for view pg_stat_activity"),
			expected:    nil,
			wantErr:     true,
		},
		{
			// A bad row must not leak values into the next row, which reuses the scan destinations.
			name:        "row scan error skips only the bad row",
			grouping:    allGrouping,
			expectedSQL: allSQL + allGroupBy,
			rows: sqlmock.NewRows(allColumns).
				AddRow("otel", "client backend", "active", "none", "not-a-number").
				AddRow("otel", "autovacuum worker", "idle", "IO", 2),
			expected: map[databaseName][]backendStateCount{
				"otel": {{backendType: "autovacuum worker", state: "idle", waitEventType: "IO", count: 2}},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()

			client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

			if tc.queryErr != nil {
				mock.ExpectQuery(tc.expectedSQL).WillReturnError(tc.queryErr)
			} else {
				mock.ExpectQuery(tc.expectedSQL).WillReturnRows(tc.rows)
			}

			backends, err := client.getBackends(t.Context(), tc.databases, tc.grouping)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expected, backends)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestFilterQueryByDatabases(t *testing.T) {
	tests := []struct {
		name      string
		baseQuery string
		databases []string
		groupBy   []string
		expected  string
	}{
		{
			name:      "no databases and no group by",
			baseQuery: "SELECT datname FROM pg_stat_database",
			expected:  "SELECT datname FROM pg_stat_database;",
		},
		{
			name:      "no databases with group by",
			baseQuery: "SELECT datname, count(*) FROM pg_stat_activity",
			groupBy:   []string{"datname"},
			expected:  "SELECT datname, count(*) FROM pg_stat_activity GROUP BY datname;",
		},
		{
			name:      "single database",
			baseQuery: "SELECT datname FROM pg_stat_database",
			databases: []string{"otel"},
			expected:  "SELECT datname FROM pg_stat_database WHERE datname IN ('otel');",
		},
		{
			name:      "multiple databases with group by",
			baseQuery: "SELECT datname, count(*) FROM pg_stat_activity",
			databases: []string{"otel", "open"},
			groupBy:   []string{"datname"},
			expected:  "SELECT datname, count(*) FROM pg_stat_activity WHERE datname IN ('otel','open') GROUP BY datname;",
		},
		{
			name:      "existing WHERE clause is extended with AND",
			baseQuery: "SELECT datname FROM pg_catalog.pg_database WHERE datistemplate = false",
			databases: []string{"otel"},
			expected:  "SELECT datname FROM pg_catalog.pg_database WHERE datistemplate = false AND datname IN ('otel');",
		},
		{
			name:      "multi-column group by",
			baseQuery: "SELECT datname, state, count(*) FROM pg_stat_activity",
			databases: []string{"otel"},
			groupBy:   []string{"datname", "state"},
			expected:  "SELECT datname, state, count(*) FROM pg_stat_activity WHERE datname IN ('otel') GROUP BY datname, state;",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, filterQueryByDatabases(tc.baseQuery, tc.databases, tc.groupBy...))
		})
	}
}

func TestGetTableCount(t *testing.T) {
	const countSQLPre14 = `SELECT count(*) FROM pg_class
WHERE relkind IN ('r', 'm')
AND relnamespace NOT IN (
    SELECT oid FROM pg_namespace
    WHERE nspname = 'pg_catalog' OR nspname = 'information_schema' OR nspname ~ '^pg_toast'
);`
	const countSQLPost14 = `SELECT count(*) FROM pg_class
WHERE relkind IN ('r', 'm', 'p')
AND relnamespace NOT IN (
    SELECT oid FROM pg_namespace
    WHERE nspname = 'pg_catalog' OR nspname = 'information_schema' OR nspname ~ '^pg_toast'
);`

	tests := []struct {
		name          string
		serverVersion string
		expectedSQL   string
		count         int64
		versionErr    error
		queryErr      error
		wantErr       bool
	}{
		{
			name:          "PostgreSQL 13 excludes partitioned parents",
			serverVersion: "13.4",
			expectedSQL:   countSQLPre14,
			count:         5,
		},
		{
			name:          "PostgreSQL 14 includes partitioned parents",
			serverVersion: "14.0",
			expectedSQL:   countSQLPost14,
			count:         6,
		},
		{
			name:          "PostgreSQL 17 includes partitioned parents",
			serverVersion: "17.2",
			expectedSQL:   countSQLPost14,
			count:         6,
		},
		{
			name:          "error resolving server version",
			serverVersion: "",
			versionErr:    errors.New("connection reset"),
			wantErr:       true,
		},
		{
			name:          "unparsable server version",
			serverVersion: "not-a-version",
			wantErr:       true,
		},
		{
			name:          "count query fails",
			serverVersion: "16.0",
			expectedSQL:   countSQLPost14,
			queryErr:      errors.New("statement timeout"),
			wantErr:       true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()

			client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

			if tc.versionErr != nil {
				mock.ExpectQuery("SHOW server_version;").WillReturnError(tc.versionErr)
			} else {
				mock.ExpectQuery("SHOW server_version;").
					WillReturnRows(sqlmock.NewRows([]string{"server_version"}).AddRow(tc.serverVersion))
			}

			// No count query when the version fails to resolve or parse.
			if tc.versionErr == nil && tc.serverVersion != "not-a-version" {
				if tc.queryErr != nil {
					mock.ExpectQuery(tc.expectedSQL).WillReturnError(tc.queryErr)
				} else {
					mock.ExpectQuery(tc.expectedSQL).
						WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(tc.count))
				}
			}

			count, err := client.getTableCount(t.Context())
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.count, count)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestLockQueries(t *testing.T) {
	// Both queries outer-join pg_class to keep non-relation targets, and split on
	// pg_locks.database so a lock is reported exactly once.
	const databaseLocksSQL = "SELECT COALESCE(relname, '') AS relation, mode, locktype,COUNT(*) " +
		"AS locks FROM pg_locks " +
		"LEFT JOIN pg_class ON pg_locks.relation = pg_class.oid " +
		"WHERE pg_locks.database = (SELECT oid FROM pg_database WHERE datname = current_database()) " +
		"GROUP BY relname, mode, locktype;"
	const serverScopedLocksSQL = "SELECT COALESCE(relname, '') AS relation, mode, locktype,COUNT(*) " +
		"AS locks FROM pg_locks " +
		"LEFT JOIN pg_class ON pg_locks.relation = pg_class.oid " +
		"WHERE pg_locks.database IS NULL " +
		"OR (pg_locks.database = 0 AND (pg_locks.relation IS NULL OR pg_class.relisshared)) " +
		"GROUP BY relname, mode, locktype;"

	columns := []string{"relation", "mode", "locktype", "locks"}

	tests := []struct {
		name        string
		serverScope bool
		rows        *sqlmock.Rows
		queryErr    error
		expected    []databaseLocks
		wantErr     bool
	}{
		{
			name: "database locks keep relation names and non-relation targets",
			rows: sqlmock.NewRows(columns).
				AddRow("pg_class", "AccessShareLock", "relation", 2).
				// COALESCE turns a non-relation target into an empty relation.
				AddRow("", "ExclusiveLock", "advisory", 1).
				AddRow("", "ShareUpdateExclusiveLock", "object", 1),
			expected: []databaseLocks{
				{relation: "pg_class", mode: "AccessShareLock", lockType: "relation", locks: 2},
				{relation: "", mode: "ExclusiveLock", lockType: "advisory", locks: 1},
				{relation: "", mode: "ShareUpdateExclusiveLock", lockType: "object", locks: 1},
			},
		},
		{
			name:        "server scoped locks report transaction id targets",
			serverScope: true,
			rows: sqlmock.NewRows(columns).
				AddRow("pg_database", "AccessShareLock", "relation", 1).
				AddRow("", "ExclusiveLock", "transactionid", 3).
				AddRow("", "ExclusiveLock", "virtualxid", 4),
			expected: []databaseLocks{
				{relation: "pg_database", mode: "AccessShareLock", lockType: "relation", locks: 1},
				{relation: "", mode: "ExclusiveLock", lockType: "transactionid", locks: 3},
				{relation: "", mode: "ExclusiveLock", lockType: "virtualxid", locks: 4},
			},
		},
		{
			name:        "distinct modes on the same lock type stay separate",
			serverScope: true,
			rows: sqlmock.NewRows(columns).
				AddRow("", "ExclusiveLock", "transactionid", 1).
				AddRow("", "ShareLock", "transactionid", 2),
			expected: []databaseLocks{
				{relation: "", mode: "ExclusiveLock", lockType: "transactionid", locks: 1},
				{relation: "", mode: "ShareLock", lockType: "transactionid", locks: 2},
			},
		},
		{
			name:     "query error is wrapped",
			queryErr: errors.New("permission denied for table pg_locks"),
			expected: nil,
			wantErr:  true,
		},
		{
			name:        "a NULL relation does not drop the remaining rows",
			serverScope: true,
			// COALESCE means the driver should never hand us a NULL relation, but a
			// scan failure must not discard the rows that did scan cleanly.
			rows: sqlmock.NewRows(columns).
				AddRow(nil, "ExclusiveLock", "transactionid", 1).
				AddRow("", "ExclusiveLock", "virtualxid", 2),
			expected: []databaseLocks{
				{relation: "", mode: "ExclusiveLock", lockType: "virtualxid", locks: 2},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()

			client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

			expectedSQL, queryLocks := databaseLocksSQL, client.getDatabaseLocks
			if tc.serverScope {
				expectedSQL, queryLocks = serverScopedLocksSQL, client.getServerScopedLocks
			}

			if tc.queryErr != nil {
				mock.ExpectQuery(expectedSQL).WillReturnError(tc.queryErr)
			} else {
				mock.ExpectQuery(expectedSQL).WillReturnRows(tc.rows)
			}

			locks, err := queryLocks(t.Context())
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.expected, locks)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestRepairNormalizedQuery(t *testing.T) {
	tests := []struct {
		name     string
		query    string
		expected string
	}{
		{
			name:     "extract with parameter is rewritten to a function call",
			query:    "SELECT * FROM orders WHERE EXTRACT($1 FROM order_date) = $2",
			expected: "SELECT * FROM orders WHERE pg_catalog.extract($1, order_date) = $2",
		},
		{
			name:     "extract rewrite preserves surrounding parameter numbering",
			query:    "SELECT CAST($1 AS varchar(50)) FROM orders WHERE EXTRACT($2 FROM order_date) BETWEEN $3 AND $4",
			expected: "SELECT CAST($1 AS varchar(50)) FROM orders WHERE pg_catalog.extract($2, order_date) BETWEEN $3 AND $4",
		},
		{
			name:     "extract rewrite is balanced when the source is a nested call",
			query:    "SELECT EXTRACT($1 FROM greatest(a, b))",
			expected: "SELECT pg_catalog.extract($1, greatest(a, b))",
		},
		{
			name:     "extract rewrite tolerates extra whitespace",
			query:    "SELECT extract(  $1   FROM   order_date )",
			expected: "SELECT pg_catalog.extract($1, order_date )",
		},
		{
			name:     "extract rewrite is case insensitive",
			query:    "SELECT Extract($1 From order_date)",
			expected: "SELECT pg_catalog.extract($1, order_date)",
		},
		{
			name:     "multiple extracts are all rewritten",
			query:    "SELECT EXTRACT($1 FROM a), EXTRACT($2 FROM b)",
			expected: "SELECT pg_catalog.extract($1, a), pg_catalog.extract($2, b)",
		},
		{
			name:     "extract with a literal field is already valid and left alone",
			query:    "SELECT EXTRACT(YEAR FROM order_date)",
			expected: "SELECT EXTRACT(YEAR FROM order_date)",
		},
		{
			name:     "extract rewrite reaches a nested extract",
			query:    "SELECT EXTRACT($1 FROM EXTRACT($2 FROM x))",
			expected: "SELECT pg_catalog.extract($1, pg_catalog.extract($2, x))",
		},
		{
			name:     "typed interval literal is rewritten to a cast",
			query:    "SELECT now() - interval $1",
			expected: "SELECT now() - CAST($1 AS interval)",
		},
		{
			name:     "typed timestamp literal is rewritten to a cast",
			query:    "SELECT * FROM events WHERE created_at > timestamp $1",
			expected: "SELECT * FROM events WHERE created_at > CAST($1 AS timestamp)",
		},
		{
			name:     "typed timestamptz literal is rewritten to a cast",
			query:    "SELECT * FROM events WHERE created_at > timestamptz $1",
			expected: "SELECT * FROM events WHERE created_at > CAST($1 AS timestamptz)",
		},
		{
			name:     "typed date literal is rewritten to a cast",
			query:    "SELECT * FROM events WHERE created_at > date $1",
			expected: "SELECT * FROM events WHERE created_at > CAST($1 AS date)",
		},
		{
			name:     "typed time literal is rewritten to a cast",
			query:    "SELECT * FROM events WHERE created_at > time $1",
			expected: "SELECT * FROM events WHERE created_at > CAST($1 AS time)",
		},
		{
			name:     "typed timetz literal is rewritten to a cast",
			query:    "SELECT * FROM events WHERE started_at > timetz $1",
			expected: "SELECT * FROM events WHERE started_at > CAST($1 AS timetz)",
		},
		{
			name:     "timestamp is not truncated to time when both appear",
			query:    "SELECT * FROM t WHERE ts > timestamp $1 AND t > time $2",
			expected: "SELECT * FROM t WHERE ts > CAST($1 AS timestamp) AND t > CAST($2 AS time)",
		},
		{
			name:     "typed literal rewrite is case insensitive",
			query:    "SELECT now() - INTERVAL $1",
			expected: "SELECT now() - CAST($1 AS INTERVAL)",
		},
		{
			name:     "multi word timestamp with time zone is rewritten whole",
			query:    "SELECT * FROM t WHERE ts > timestamp with time zone $1",
			expected: "SELECT * FROM t WHERE ts > CAST($1 AS timestamp with time zone)",
		},
		{
			name:     "multi word timestamp without time zone is rewritten whole",
			query:    "SELECT * FROM t WHERE ts > timestamp without time zone $1",
			expected: "SELECT * FROM t WHERE ts > CAST($1 AS timestamp without time zone)",
		},
		{
			name:     "multi word double precision is rewritten whole",
			query:    "SELECT * FROM t WHERE d > double precision $1",
			expected: "SELECT * FROM t WHERE d > CAST($1 AS double precision)",
		},
		{
			name:     "non temporal typed literal is rewritten to a cast",
			query:    "SELECT * FROM t WHERE total > numeric $1",
			expected: "SELECT * FROM t WHERE total > CAST($1 AS numeric)",
		},
		{
			name:     "uuid typed literal is rewritten to a cast",
			query:    "SELECT * FROM t WHERE id = uuid $1",
			expected: "SELECT * FROM t WHERE id = CAST($1 AS uuid)",
		},
		{
			name:     "single interval field qualifier is kept inside the cast",
			query:    "SELECT now() - interval $1 day",
			expected: "SELECT now() - CAST($1 AS interval day)",
		},
		{
			name:     "interval field range qualifier is kept inside the cast",
			query:    "SELECT now() - interval $1 DAY TO SECOND",
			expected: "SELECT now() - CAST($1 AS interval DAY TO SECOND)",
		},
		{
			name:     "a word after the parameter that is not a field keyword is left outside the cast",
			query:    "SELECT * FROM t WHERE ts > timestamp $1 ORDER BY ts",
			expected: "SELECT * FROM t WHERE ts > CAST($1 AS timestamp) ORDER BY ts",
		},
		{
			name:     "both repairs apply to the same expression",
			query:    "SELECT EXTRACT($1 FROM timestamp $2)",
			expected: "SELECT pg_catalog.extract($1, CAST($2 AS timestamp))",
		},
		{
			name:     "AT TIME ZONE is already valid and left alone",
			query:    "SELECT now() AT TIME ZONE $1",
			expected: "SELECT now() AT TIME ZONE $1",
		},
		{
			name:     "quoted identifier that looks like extract is left alone",
			query:    `SELECT * FROM t WHERE "EXTRACT($1 FROM x)" = $2`,
			expected: `SELECT * FROM t WHERE "EXTRACT($1 FROM x)" = $2`,
		},
		{
			name:     "string literal that looks like extract is left alone",
			query:    "SELECT * FROM t WHERE msg = 'EXTRACT($1 FROM x)'",
			expected: "SELECT * FROM t WHERE msg = 'EXTRACT($1 FROM x)'",
		},
		{
			name:     "quoted identifier that looks like a typed literal is left alone",
			query:    `SELECT * FROM t WHERE "interval $1" = $2`,
			expected: `SELECT * FROM t WHERE "interval $1" = $2`,
		},
		{
			name:     "string literal that looks like a typed literal is left alone",
			query:    "SELECT * FROM t WHERE msg = 'interval $1'",
			expected: "SELECT * FROM t WHERE msg = 'interval $1'",
		},
		{
			name:     "type name deeper inside a string literal is left alone",
			query:    "SELECT * FROM t WHERE msg = 'waited an interval $1'",
			expected: "SELECT * FROM t WHERE msg = 'waited an interval $1'",
		},
		{
			name:     "type name deeper inside a quoted identifier is left alone",
			query:    `SELECT * FROM t WHERE "my interval $1" = $2`,
			expected: `SELECT * FROM t WHERE "my interval $1" = $2`,
		},
		{
			name:     "doubled quote inside a literal does not end the protected span",
			query:    "SELECT * FROM t WHERE msg = 'it''s an interval $1'",
			expected: "SELECT * FROM t WHERE msg = 'it''s an interval $1'",
		},
		{
			name:     "escaped quote in an E string does not end the protected span",
			query:    `SELECT * FROM t WHERE msg = E'x\' interval $1'`,
			expected: `SELECT * FROM t WHERE msg = E'x\' interval $1'`,
		},
		{
			name:     "type name inside a line comment is left alone",
			query:    "SELECT * FROM t WHERE ts > -- interval\n  $1",
			expected: "SELECT * FROM t WHERE ts > -- interval\n  $1",
		},
		{
			name:     "type name inside a block comment is left alone",
			query:    "SELECT /* interval $1 */ * FROM t WHERE id = $2",
			expected: "SELECT /* interval $1 */ * FROM t WHERE id = $2",
		},
		{
			name:     "type name inside a nested block comment is left alone",
			query:    "SELECT /* a /* interval $1 */ b */ * FROM t WHERE id = $2",
			expected: "SELECT /* a /* interval $1 */ b */ * FROM t WHERE id = $2",
		},
		{
			name:     "type name inside a dollar quoted string is left alone",
			query:    "SELECT $tag$ interval $1 $tag$ FROM t",
			expected: "SELECT $tag$ interval $1 $tag$ FROM t",
		},
		{
			name:     "type name inside an untagged dollar quoted string is left alone",
			query:    "SELECT $$ interval $1 $$ FROM t",
			expected: "SELECT $$ interval $1 $$ FROM t",
		},
		{
			name:     "a protected span does not suppress a later repair",
			query:    "SELECT * FROM t WHERE msg = 'interval $1' AND ts > timestamp $2",
			expected: "SELECT * FROM t WHERE msg = 'interval $1' AND ts > CAST($2 AS timestamp)",
		},
		{
			name:     "identifier prefixed with a type name is not rewritten",
			query:    "SELECT * FROM t WHERE interval_col = $1",
			expected: "SELECT * FROM t WHERE interval_col = $1",
		},
		{
			name: "a type modifier breaks the typed literal form and is left alone",
			// timestamp(3) $1 is still unparseable; the parenthesis means there is no whitespace
			// between the type name and the parameter, so no cast is inferred. Recorded as a
			// known limit rather than a rewrite that guesses at the modifier.
			query:    "SELECT * FROM t WHERE ts > timestamp(3) $1",
			expected: "SELECT * FROM t WHERE ts > timestamp(3) $1",
		},
		{
			name:     "already valid query is returned unchanged",
			query:    "SELECT a, b FROM t WHERE id = $1 ORDER BY b DESC",
			expected: "SELECT a, b FROM t WHERE id = $1 ORDER BY b DESC",
		},
		{
			name:     "date_part with a parameter is already valid and left alone",
			query:    "SELECT date_part($1, order_date)",
			expected: "SELECT date_part($1, order_date)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, repairNormalizedQuery(tc.query))
		})
	}
}

func TestGetVersion(t *testing.T) {
	tests := []struct {
		name        string
		serverValue string
		want        string
		wantErr     bool
	}{
		{
			name:        "plain version",
			serverValue: "17.2",
			want:        "17.2",
		},
		{
			name:        "debian packaging suffix stripped",
			serverValue: "17.2 (Debian 17.2-1.pgdg120+1)",
			want:        "17.2",
		},
		{
			name:        "alpine/minimal build no suffix",
			serverValue: "16.1",
			want:        "16.1",
		},
		{
			name:        "empty response is an error",
			serverValue: "",
			wantErr:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()

			client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

			mock.ExpectQuery("SHOW server_version;").
				WillReturnRows(sqlmock.NewRows([]string{"server_version"}).AddRow(tc.serverValue))

			got, err := client.getVersion(t.Context())
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestProtectedSpans(t *testing.T) {
	tests := []struct {
		name string
		// query marks the expected spans inline: every byte covered by a protected span is
		// written as one of the marker runes below in want, and every other byte as a dot. That
		// keeps offsets readable next to the query instead of listing index pairs.
		query string
		want  string
	}{
		{
			name:  "no protected regions",
			query: "SELECT a FROM t WHERE id = $1",
			want:  ".............................",
		},
		{
			name:  "string literal",
			query: "SELECT 'abc' FROM t",
			want:  ".......XXXXX.......",
		},
		{
			name:  "doubled quote continues the literal",
			query: "SELECT 'it''s' FROM t",
			want:  ".......XXXXXXX.......",
		},
		{
			name:  "backslash escape only applies to an E string",
			query: `SELECT E'a\'b' , 'c'`,
			want:  "........XXXXXX...XXX",
		},
		{
			name:  "a word ending in e does not introduce an E string",
			query: `SELECT tare'a\'`,
			want:  "...........XXXX",
		},
		{
			name:  "quoted identifier",
			query: `SELECT "col" FROM t`,
			want:  ".......XXXXX.......",
		},
		{
			name:  "line comment stops at the newline",
			query: "SELECT a -- note\nFROM t",
			want:  ".........XXXXXXX.......",
		},
		{
			name:  "block comments nest",
			query: "SELECT /* a /* b */ c */ 1",
			want:  ".......XXXXXXXXXXXXXXXXX..",
		},
		{
			name:  "dollar quoted string",
			query: "SELECT $t$ a $t$ FROM x",
			want:  ".......XXXXXXXXX.......",
		},
		{
			name:  "a parameter placeholder does not open a dollar quote",
			query: "SELECT $1 FROM t WHERE b = $2",
			want:  ".............................",
		},
		{
			name:  "unterminated literal protects to the end",
			query: "SELECT 'abc FROM t",
			want:  ".......XXXXXXXXXXX",
		},
		{
			name:  "unterminated block comment protects to the end",
			query: "SELECT /* abc FROM t",
			want:  ".......XXXXXXXXXXXXX",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Len(t, tc.want, len(tc.query), "the want mask must be as long as the query")

			got := []byte(strings.Repeat(".", len(tc.query)))
			for _, span := range protectedSpans(tc.query) {
				for i := span[0]; i < span[1]; i++ {
					got[i] = 'X'
				}
			}
			assert.Equal(t, tc.want, string(got), "query: %s", tc.query)
		})
	}
}

func TestGetDatabaseTableMetricsUnavailableSize(t *testing.T) {
	columns := []string{"schema", "table", "live", "dead", "ins", "upd", "del", "hot_upd", "seq_scans", "table_size", "vacuum_count"}

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

	// The size function returns NULL for a relation dropped mid-query; the
	// query must coalesce it so the scan never sees NULL.
	mock.ExpectQuery(`coalesce\(pg_total_relation_size\(s\.relid\), -1\) AS table_size`).
		WillReturnRows(sqlmock.NewRows(columns).
			AddRow("public", "kept", 10, 1, 2, 3, 4, 5, 6, 8192, 7).
			AddRow("public", "dropped", 11, 0, 1, 0, 0, 0, 2, -1, 0))

	tables, err := client.getDatabaseTableMetrics(t.Context(), "otel")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	assert.Equal(t, tableStats{
		database: "otel", schema: "public", table: "kept",
		live: 10, dead: 1, inserts: 2, upd: 3, del: 4, hotUpd: 5, seqScans: 6, size: 8192, vacuumCount: 7,
	}, tables[tableKey("otel", "public", "kept")])
	assert.Equal(t, tableStats{
		database: "otel", schema: "public", table: "dropped",
		live: 11, inserts: 1, seqScans: 2, size: -1,
	}, tables[tableKey("otel", "public", "dropped")])
}

func TestGetDatabaseTableMetricsRowsErr(t *testing.T) {
	columns := []string{"schema", "table", "live", "dead", "ins", "upd", "del", "hot_upd", "seq_scans", "table_size", "vacuum_count"}

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

	iterErr := errors.New("connection reset mid-result")
	mock.ExpectQuery("pg_stat_user_tables").
		WillReturnRows(sqlmock.NewRows(columns).
			AddRow("public", "first", 1, 0, 0, 0, 0, 0, 0, 8192, 0).
			AddRow("public", "second", 1, 0, 0, 0, 0, 0, 0, 8192, 0).
			RowError(1, iterErr))

	tables, err := client.getDatabaseTableMetrics(t.Context(), "otel")
	require.ErrorIs(t, err, iterErr)
	assert.Len(t, tables, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetBlocksReadByTableRowsErr(t *testing.T) {
	columns := []string{"schema", "table", "heap_read", "heap_hit", "idx_read", "idx_hit", "toast_read", "toast_hit", "tidx_read", "tidx_hit"}

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

	iterErr := errors.New("connection reset mid-result")
	mock.ExpectQuery("pg_statio_user_tables").
		WillReturnRows(sqlmock.NewRows(columns).
			AddRow("public", "first", 1, 2, 3, 4, 5, 6, 7, 8).
			AddRow("public", "second", 1, 2, 3, 4, 5, 6, 7, 8).
			RowError(1, iterErr))

	stats, err := client.getBlocksReadByTable(t.Context(), "otel")
	require.ErrorIs(t, err, iterErr)
	assert.Len(t, stats, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetIndexStatsUnavailableSize(t *testing.T) {
	columns := []string{"schemaname", "relname", "indexrelname", "index_size", "idx_scan"}

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

	mock.ExpectQuery(`coalesce\(pg_relation_size\(indexrelid\), -1\) AS index_size`).
		WillReturnRows(sqlmock.NewRows(columns).
			AddRow("public", "t", "kept_idx", 16384, 9).
			AddRow("public", "t", "dropped_idx", -1, 3))

	stats, err := client.getIndexStats(t.Context(), "otel")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	assert.Equal(t, indexStat{index: "kept_idx", table: "t", schema: "public", database: "otel", size: 16384, scans: 9},
		stats[indexKey("otel", "public", "t", "kept_idx")])
	assert.Equal(t, indexStat{index: "dropped_idx", table: "t", schema: "public", database: "otel", size: -1, scans: 3},
		stats[indexKey("otel", "public", "t", "dropped_idx")])
}

func TestGetIndexStatsRowsErr(t *testing.T) {
	columns := []string{"schemaname", "relname", "indexrelname", "index_size", "idx_scan"}

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

	iterErr := errors.New("connection reset mid-result")
	mock.ExpectQuery("pg_stat_user_indexes").
		WillReturnRows(sqlmock.NewRows(columns).
			AddRow("public", "t", "first_idx", 16384, 1).
			AddRow("public", "t", "second_idx", 16384, 1).
			RowError(1, iterErr))

	stats, err := client.getIndexStats(t.Context(), "otel")
	require.ErrorIs(t, err, iterErr)
	assert.Len(t, stats, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetDatabaseSessionStats(t *testing.T) {
	const (
		nulls = "NULL::bigint, NULL::bigint, NULL::bigint, NULL::bigint, NULL::float8, NULL::float8, NULL::float8"
		sess  = "sessions, sessions_abandoned, sessions_fatal, sessions_killed, session_time / 1000.0, active_time / 1000.0, idle_in_transaction_time / 1000.0"
		from  = " FROM pg_stat_database WHERE datname IS NOT NULL"
	)
	columns := []string{"datname", "sessions", "sessions_abandoned", "sessions_fatal", "sessions_killed", "session_time", "active_time", "idle_in_transaction_time", "checksum_failures"}

	tests := []struct {
		name          string
		serverVersion string
		databases     []string
		expectedSQL   string
		rows          [][]any
		want          map[databaseName]databaseSessionStats
	}{
		{
			name:          "PostgreSQL 16 selects every column",
			serverVersion: "16.2 (Debian 16.2-1.pgdg120+2)",
			expectedSQL:   "SELECT datname, " + sess + ", checksum_failures" + from + ";",
			rows:          [][]any{{"otel", 10, 1, 2, 3, 12.5, 4.5, 0.25, 6}},
			want: map[databaseName]databaseSessionStats{"otel": {
				sessions:          sql.NullInt64{Int64: 10, Valid: true},
				sessionsAbandoned: sql.NullInt64{Int64: 1, Valid: true},
				sessionsFatal:     sql.NullInt64{Int64: 2, Valid: true},
				sessionsKilled:    sql.NullInt64{Int64: 3, Valid: true},
				sessionTime:       sql.NullFloat64{Float64: 12.5, Valid: true},
				activeTime:        sql.NullFloat64{Float64: 4.5, Valid: true},
				idleInTransaction: sql.NullFloat64{Float64: 0.25, Valid: true},
				checksumFailures:  sql.NullInt64{Int64: 6, Valid: true},
			}},
		},
		{
			name:          "PostgreSQL 14 is the first version with session columns",
			serverVersion: "14.0",
			expectedSQL:   "SELECT datname, " + sess + ", checksum_failures" + from + ";",
			rows:          [][]any{{"otel", 1, 0, 0, 0, 1.0, 1.0, 0.0, nil}},
			want: map[databaseName]databaseSessionStats{"otel": {
				sessions:          sql.NullInt64{Int64: 1, Valid: true},
				sessionsAbandoned: sql.NullInt64{Valid: true},
				sessionsFatal:     sql.NullInt64{Valid: true},
				sessionsKilled:    sql.NullInt64{Valid: true},
				sessionTime:       sql.NullFloat64{Float64: 1, Valid: true},
				activeTime:        sql.NullFloat64{Float64: 1, Valid: true},
				idleInTransaction: sql.NullFloat64{Valid: true},
			}},
		},
		{
			name:          "PostgreSQL 13 has checksums but no session columns",
			serverVersion: "13.23",
			expectedSQL:   "SELECT datname, " + nulls + ", checksum_failures" + from + ";",
			rows:          [][]any{{"otel", nil, nil, nil, nil, nil, nil, nil, 4}},
			want: map[databaseName]databaseSessionStats{"otel": {
				checksumFailures: sql.NullInt64{Int64: 4, Valid: true},
			}},
		},
		{
			name:          "PostgreSQL 11 has neither",
			serverVersion: "11.5",
			expectedSQL:   "SELECT datname, " + nulls + ", NULL::bigint" + from + ";",
			rows:          [][]any{{"otel", nil, nil, nil, nil, nil, nil, nil, nil}},
			want:          map[databaseName]databaseSessionStats{"otel": {}},
		},
		{
			name:          "configured databases filter the query",
			serverVersion: "16.2",
			databases:     []string{"otel", "o'brien"},
			expectedSQL:   "SELECT datname, " + sess + ", checksum_failures" + from + " AND datname IN ('otel','o''brien');",
			rows:          nil,
			want:          map[databaseName]databaseSessionStats{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()
			client := &postgreSQLClient{client: db, closeFn: func() error { return nil }}

			mock.ExpectQuery("SHOW server_version;").
				WillReturnRows(sqlmock.NewRows([]string{"server_version"}).AddRow(tc.serverVersion))
			rows := sqlmock.NewRows(columns)
			for _, row := range tc.rows {
				vals := make([]driver.Value, len(row))
				for i, v := range row {
					vals[i] = v
				}
				rows.AddRow(vals...)
			}
			mock.ExpectQuery(tc.expectedSQL).WillReturnRows(rows)

			got, err := client.getDatabaseSessionStats(t.Context(), tc.databases)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestGetStatStatementsState(t *testing.T) {
	reset := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name      string
		available bool
		toplevel  bool
		probeErr  error
		readErr   error
	}{
		{name: "supported", available: true, toplevel: true},
		{name: "older extension without reset information"},
		{name: "capability query fails", probeErr: errors.New("connection failed")},
		{name: "reset query fails", available: true, readErr: &pq.Error{Code: "42501"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()
			probe := mock.ExpectQuery(`/* otel-collector-ignore */ SELECT EXISTS (
  SELECT 1 FROM pg_catalog.pg_attribute
  WHERE attrelid = pg_catalog.to_regclass('pg_stat_statements_info')
    AND attname = 'stats_reset' AND NOT attisdropped
), EXISTS (
  SELECT 1 FROM pg_catalog.pg_attribute
  WHERE attrelid = pg_catalog.to_regclass('pg_stat_statements')
    AND attname = 'toplevel' AND NOT attisdropped
);`)
			if tt.probeErr != nil {
				probe.WillReturnError(tt.probeErr)
			} else {
				probe.WillReturnRows(sqlmock.NewRows([]string{"reset", "toplevel"}).AddRow(tt.available, tt.toplevel))
			}
			if tt.available {
				query := mock.ExpectQuery("/* otel-collector-ignore */ SELECT stats_reset FROM pg_stat_statements_info;")
				if tt.readErr != nil {
					query.WillReturnError(tt.readErr)
				} else {
					query.WillReturnRows(sqlmock.NewRows([]string{"stats_reset"}).AddRow(reset))
				}
			}
			client := &postgreSQLClient{client: db}
			got, toplevel, err := client.getStatStatementsState(t.Context())
			assert.Equal(t, tt.toplevel, toplevel)
			switch {
			case tt.probeErr != nil:
				require.ErrorIs(t, err, tt.probeErr)
			case tt.readErr != nil:
				require.ErrorIs(t, err, tt.readErr)
			case !tt.available:
				require.NoError(t, err)
				assert.True(t, got.IsZero())
			default:
				require.NoError(t, err)
				assert.True(t, got.Equal(reset))
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestGetDatabaseSessionStatsErrors(t *testing.T) {
	newClient := func(t *testing.T) (*postgreSQLClient, sqlmock.Sqlmock) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		t.Cleanup(func() { db.Close() })
		return &postgreSQLClient{client: db, closeFn: func() error { return nil }}, mock
	}

	t.Run("version lookup fails", func(t *testing.T) {
		client, mock := newClient(t)
		mock.ExpectQuery("SHOW server_version;").WillReturnError(errors.New("boom"))
		got, err := client.getDatabaseSessionStats(t.Context(), nil)
		require.Error(t, err)
		assert.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("unparsable version runs no stats query", func(t *testing.T) {
		client, mock := newClient(t)
		mock.ExpectQuery("SHOW server_version;").
			WillReturnRows(sqlmock.NewRows([]string{"server_version"}).AddRow("not-a-version"))
		got, err := client.getDatabaseSessionStats(t.Context(), nil)
		require.Error(t, err)
		assert.Nil(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stats query fails", func(t *testing.T) {
		client, mock := newClient(t)
		mock.ExpectQuery("SHOW server_version;").
			WillReturnRows(sqlmock.NewRows([]string{"server_version"}).AddRow("16.2"))
		mock.ExpectQuery("FROM pg_stat_database").WillReturnError(errors.New("permission denied"))
		got, err := client.getDatabaseSessionStats(t.Context(), nil)
		require.ErrorContains(t, err, "permission denied")
		assert.Nil(t, got)
	})

	t.Run("a bad row does not drop valid rows", func(t *testing.T) {
		client, mock := newClient(t)
		mock.ExpectQuery("SHOW server_version;").
			WillReturnRows(sqlmock.NewRows([]string{"server_version"}).AddRow("16.2"))
		mock.ExpectQuery("FROM pg_stat_database").WillReturnRows(
			sqlmock.NewRows([]string{"datname", "sessions", "a", "b", "c", "d", "e", "f", "g"}).
				AddRow("bad", "not-a-number", 0, 0, 0, 0.0, 0.0, 0.0, 0).
				AddRow("good", 1, 0, 0, 0, 0.0, 0.0, 0.0, 0),
		)
		got, err := client.getDatabaseSessionStats(t.Context(), nil)
		require.Error(t, err)
		require.Contains(t, got, databaseName("good"))
		assert.NotContains(t, got, databaseName("bad"))
	})
}
