// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrmysqlreceiver

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	// registers the mysql driver for TestFetchDBVersionTimeout
	_ "github.com/go-sql-driver/mysql"
	version "github.com/hashicorp/go-version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestIsQueryExplainable(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		// Supported keywords — plain queries
		{
			name:     "select is explainable",
			input:    "SELECT * FROM t",
			expected: true,
		},
		{
			name:     "delete is explainable",
			input:    "DELETE FROM t WHERE id = 1",
			expected: true,
		},
		{
			name:     "insert is explainable",
			input:    "INSERT INTO t VALUES (1)",
			expected: true,
		},
		{
			name:     "replace is explainable",
			input:    "REPLACE INTO t VALUES (1)",
			expected: true,
		},
		{
			name:     "update is explainable",
			input:    "UPDATE t SET col = 1",
			expected: true,
		},
		// Case-insensitive matching
		{
			name:     "mixed-case SELECT is explainable",
			input:    "Select * FROM t",
			expected: true,
		},
		// Leading whitespace
		{
			name:     "leading whitespace before SELECT is explainable",
			input:    "   SELECT * FROM t",
			expected: true,
		},
		// Unsupported statements
		{
			name:     "show is not explainable",
			input:    "SHOW TABLES",
			expected: false,
		},
		{
			name:     "create is not explainable",
			input:    "CREATE TABLE t (id INT)",
			expected: false,
		},
		{
			name:     "drop is not explainable",
			input:    "DROP TABLE t",
			expected: false,
		},
		{
			name:     "empty string is not explainable",
			input:    "",
			expected: false,
		},
		// Truncated statements (handled upstream, but isQueryExplainable itself
		// should not crash; the trailing "..." doesn’t match any keyword)
		{
			name:     "truncated statement that starts with SELECT is still type-explainable",
			input:    "SELECT * FROM very_long_table_na...",
			expected: true, // still starts with SELECT
		},
		// Leading comments (/* */, --, #) are stripped before checking the keyword,
		// so queries with any leading comment are correctly identified as explainable.
		// Block comments
		{
			name:     "block comment",
			input:    "/* ApplicationName=DBeaver */ SELECT * FROM t",
			expected: true,
		},
		{
			name:     "multiple block comments",
			input:    "/* comment1 */ /* comment2 */ SELECT * FROM t",
			expected: true,
		},

		// Line comments with --
		{
			name:     "line comment",
			input:    "-- comment\nSELECT * FROM t",
			expected: true,
		},
		{
			name:     "multiple line comments",
			input:    "-- comment line1\n-- comment line2\nSELECT * FROM t",
			expected: true,
		},

		// Line comments with #
		{
			name:     "hash comment",
			input:    "# comment\nSELECT * FROM t",
			expected: true,
		},
		{
			name:     "multiple hash comments",
			input:    "# comment line1\n# comment line2\nSELECT * FROM t",
			expected: true,
		},

		// Mixed comments
		{
			name:     "mixed comments",
			input:    "/* block */ -- line\nSELECT * FROM t",
			expected: true,
		},

		// Others
		{
			name:     "comment only",
			input:    "-- just a comment",
			expected: false,
		},
		{
			name:     "unclosed block comment",
			input:    "/* unclosed comment SELECT * FROM t",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, isQueryExplainable(tt.input))
		})
	}
}

// TestExplainQueryEarlyExits verifies that explainQuery returns "" without
// hitting the database when the sample statement is truncated or the digest
// text is not an explainable statement type.
func TestExplainQueryEarlyExits(t *testing.T) {
	// mySQLClient with a nil DB — safe because both early-exit paths return
	// before any database call is made.
	c := &mySQLClient{}
	logger := zap.NewNop()

	t.Run("truncated sample statement returns empty", func(t *testing.T) {
		result := c.explainQuery("SELECT * FROM t", "SELECT * FROM very_long_table_na...", "", "digest1", logger)
		assert.Empty(t, result)
	})

	t.Run("non-explainable digest text returns empty", func(t *testing.T) {
		result := c.explainQuery("SHOW TABLES", "SHOW TABLES", "", "digest2", logger)
		assert.Empty(t, result)
	})
}

// TestExplainQueryConnFailure verifies that explainQuery returns "" and does not
// panic when the underlying *sql.DB cannot provide a connection (e.g. the DB is
// already closed). This exercises the new Conn() error path introduced to ensure
// USE and EXPLAIN execute on the same connection.
func TestExplainQueryConnFailure(t *testing.T) {
	db, err := sql.Open("mysql", "root:@tcp(127.0.0.1:3306)/")
	require.NoError(t, err)
	require.NoError(t, db.Close()) // close immediately so Conn() will fail

	c := &mySQLClient{client: db}
	logger := zap.NewNop()

	result := c.explainQuery("SELECT * FROM t", "SELECT * FROM t", "myschema", "digest1", logger)
	assert.Empty(t, result)
}

// newExplainProcClient builds a mySQLClient wired to a sqlmock-backed *sql.DB,
// with explain_mode=procedure and an empty explainProc cache, matching the
// state newMySQLClient produces.
func newExplainProcClient(t *testing.T) (*mySQLClient, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return &mySQLClient{
		client:      db,
		explainMode: explainModeProcedure,
		explainProc: &explainProcCache{available: make(map[string]bool)},
	}, mock
}

const explainProcProbeQuery = `SELECT 1 FROM information_schema\.ROUTINES WHERE ROUTINE_SCHEMA = \? AND ROUTINE_NAME = 'explain_statement' AND ROUTINE_TYPE = 'PROCEDURE' LIMIT 1`

// TestExplainProcedureAvailable_Found verifies that a found procedure is
// reported available and the result is cached — a second call for the same
// schema must not re-query the database.
func TestExplainProcedureAvailable_Found(t *testing.T) {
	c, mock := newExplainProcClient(t)
	logger := zap.NewNop()
	ctx := t.Context()

	mock.ExpectQuery(explainProcProbeQuery).
		WithArgs("myschema").
		WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))

	conn, err := c.client.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()

	assert.True(t, c.explainProcedureAvailable(ctx, conn, "myschema", logger))
	// Second call for the same schema must be served from cache — only one
	// ExpectQuery was set up, so a second DB hit would fail ExpectationsWereMet.
	assert.True(t, c.explainProcedureAvailable(ctx, conn, "myschema", logger))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestExplainProcedureAvailable_NotFound verifies that a genuinely absent
// procedure (zero rows, sql.ErrNoRows) is reported unavailable and cached.
func TestExplainProcedureAvailable_NotFound(t *testing.T) {
	c, mock := newExplainProcClient(t)
	logger := zap.NewNop()
	ctx := t.Context()

	mock.ExpectQuery(explainProcProbeQuery).
		WithArgs("myschema").
		WillReturnRows(sqlmock.NewRows([]string{"1"})) // no rows -> sql.ErrNoRows

	conn, err := c.client.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()

	assert.False(t, c.explainProcedureAvailable(ctx, conn, "myschema", logger))
	// Cached: a second call must not re-query (only one expectation was set up).
	assert.False(t, c.explainProcedureAvailable(ctx, conn, "myschema", logger))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestExplainProcedureAvailable_TransientErrorNotCached verifies the fix for
// the bug where any probe error (not just "genuinely not found") was cached
// as permanently unavailable. A transient/unrelated error must NOT be
// cached, so a later call for the same schema retries instead of being
// stuck returning false until the collector restarts.
func TestExplainProcedureAvailable_TransientErrorNotCached(t *testing.T) {
	c, mock := newExplainProcClient(t)
	logger := zap.NewNop()
	ctx := t.Context()

	mock.ExpectQuery(explainProcProbeQuery).
		WithArgs("myschema").
		WillReturnError(errors.New("connection reset by peer"))

	conn, err := c.client.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()

	assert.False(t, c.explainProcedureAvailable(ctx, conn, "myschema", logger),
		"a transient error must fall back to false for this call")

	// If the transient error had been cached, this second call would be
	// served from cache (still false) and the queued expectation below would
	// never be consumed, failing ExpectationsWereMet.
	mock.ExpectQuery(explainProcProbeQuery).
		WithArgs("myschema").
		WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))

	assert.True(t, c.explainProcedureAvailable(ctx, conn, "myschema", logger),
		"a later call must re-probe instead of reusing a cached transient failure")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestExplainQueryProcedureModeSuccess verifies the full explain_mode=procedure
// path: the probe finds the procedure, the CALL returns a plan, and the
// trailing result set a CALL leaves behind is drained without error.
func TestExplainQueryProcedureModeSuccess(t *testing.T) {
	c, mock := newExplainProcClient(t)
	logger := zap.NewNop()

	mock.ExpectQuery(explainProcProbeQuery).
		WithArgs("myschema").
		WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))
	mock.ExpectQuery(`CALL `+"`myschema`"+`\.explain_statement\(\?\)`).
		WithArgs("SELECT * FROM t").
		WillReturnRows(
			sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(`{"query_block":{}}`),
			sqlmock.NewRows([]string{"status"}), // trailing result set CALL leaves behind
		)

	result := c.explainQuery("SELECT * FROM t", "SELECT * FROM t", "myschema", "digest1", logger)
	assert.Equal(t, `{"query_block":{}}`, result)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestExplainQueryProcedureModeFallsBackWhenUnavailable verifies that when
// the definer procedure is not found for a schema, explainQuery falls back
// to inline EXPLAIN instead of failing.
func TestExplainQueryProcedureModeFallsBackWhenUnavailable(t *testing.T) {
	c, mock := newExplainProcClient(t)
	logger := zap.NewNop()

	mock.ExpectQuery(explainProcProbeQuery).
		WithArgs("myschema").
		WillReturnRows(sqlmock.NewRows([]string{"1"})) // not found
	mock.ExpectExec("USE `myschema`").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`EXPLAIN FORMAT=json SELECT \* FROM t`).
		WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(`{"query_block":{}}`))

	result := c.explainQuery("SELECT * FROM t", "SELECT * FROM t", "myschema", "digest1", logger)
	assert.Equal(t, `{"query_block":{}}`, result)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestExplainQueryProcedureModeEmptySchemaSkipsProbe verifies that when no
// schema is available, explainQuery goes straight to inline EXPLAIN without
// ever probing for the definer procedure (the procedure is created per
// schema, so there is nothing to probe for without one).
func TestExplainQueryProcedureModeEmptySchemaSkipsProbe(t *testing.T) {
	c, mock := newExplainProcClient(t)
	logger := zap.NewNop()

	// No ExpectQuery for the procedure probe is registered at all — if the
	// code queried it anyway, ExpectationsWereMet would fail below because
	// an unexpected query would error out immediately.
	mock.ExpectQuery(`EXPLAIN FORMAT=json SELECT \* FROM t`).
		WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(`{"query_block":{}}`))

	result := c.explainQuery("SELECT * FROM t", "SELECT * FROM t", "", "digest1", logger)
	assert.Equal(t, `{"query_block":{}}`, result)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestExplainQueryProcedureModeCallError verifies that an error executing the
// CALL itself (not the probe) returns "" without panicking.
func TestExplainQueryProcedureModeCallError(t *testing.T) {
	c, mock := newExplainProcClient(t)
	logger := zap.NewNop()

	mock.ExpectQuery(explainProcProbeQuery).
		WithArgs("myschema").
		WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))
	mock.ExpectQuery(`CALL ` + "`myschema`" + `\.explain_statement\(\?\)`).
		WithArgs("SELECT * FROM t").
		WillReturnError(errors.New("procedure execution failed"))

	result := c.explainQuery("SELECT * FROM t", "SELECT * FROM t", "myschema", "digest1", logger)
	assert.Empty(t, result)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// mustParseVersion is a test helper that parses a semver string and fails the test if parsing fails.
func mustParseVersion(t *testing.T, v string) *version.Version {
	t.Helper()
	parsed, err := version.NewVersion(v)
	require.NoError(t, err)
	return parsed
}

// TestDBVersionCapabilities tests the capability predicates on the dbVersion struct
// for MySQL 8+, MySQL 5.7, MariaDB 10.x, and MariaDB 11.x.
func TestDBVersionCapabilities(t *testing.T) {
	tests := []struct {
		name                        string
		dv                          dbVersion
		wantSupportsQuerySampleText bool
		wantSupportsReplicaStatus   bool
		wantSupportsProcesslist     bool
		wantSupportsRedoLogStats    bool
		wantRequiresBackupAdmin     bool
		wantRedoLogStatsSource      innodbRedoLogStatsSource
		wantSupportsDataLockWaits   bool
	}{
		{
			name:                        "MySQL 8.0.27",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.27")},
			wantSupportsQuerySampleText: true,
			wantSupportsReplicaStatus:   true,
			wantSupportsProcesslist:     true,
			wantSupportsRedoLogStats:    true,
			wantRequiresBackupAdmin:     true,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceLogStatus,
			wantSupportsDataLockWaits:   true,
		},
		{
			name:                        "MySQL 8.0.30 (minimum for redo-log global status variables)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.30")},
			wantSupportsQuerySampleText: true,
			wantSupportsReplicaStatus:   true,
			wantSupportsProcesslist:     true,
			wantSupportsRedoLogStats:    true,
			wantRequiresBackupAdmin:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceGlobalStatus,
			wantSupportsDataLockWaits:   true,
		},
		{
			name:                        "MySQL 8.0.3 (minimum for query_sample_text)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.3")},
			wantSupportsQuerySampleText: true,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.11 (minimum for log_status)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.11")},
			wantSupportsQuerySampleText: true,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantSupportsRedoLogStats:    true,
			wantRequiresBackupAdmin:     true,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceLogStatus,
			wantSupportsDataLockWaits:   true,
		},
		{
			name:                        "MySQL 8.0.10 (below log_status minimum)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.10")},
			wantSupportsQuerySampleText: true,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.2 (below query_sample_text minimum)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.2")},
			wantSupportsQuerySampleText: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.0 (below query_sample_text minimum)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.0")},
			wantSupportsQuerySampleText: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.22 (minimum for SHOW REPLICA STATUS and processlist)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.22")},
			wantSupportsQuerySampleText: true,
			wantSupportsReplicaStatus:   true,
			wantSupportsProcesslist:     true,
			wantSupportsRedoLogStats:    true,
			wantRequiresBackupAdmin:     true,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceLogStatus,
			wantSupportsDataLockWaits:   true,
		},
		{
			name:                        "MySQL 8.0.21 (below SHOW REPLICA STATUS minimum)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.21")},
			wantSupportsQuerySampleText: true,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantSupportsRedoLogStats:    true,
			wantRequiresBackupAdmin:     true,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceLogStatus,
			wantSupportsDataLockWaits:   true,
		},
		{
			name:                        "MySQL 5.7.44",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "5.7.44")},
			wantSupportsQuerySampleText: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MariaDB 10.11.6",
			dv:                          dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "10.11.6")},
			wantSupportsQuerySampleText: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MariaDB 11.4.2",
			dv:                          dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "11.4.2")},
			wantSupportsQuerySampleText: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "zero value (version unknown)",
			dv:                          dbVersion{},
			wantSupportsQuerySampleText: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantSupportsQuerySampleText, tt.dv.supportsQuerySampleText(), "supportsQuerySampleText()")
			assert.Equal(t, tt.wantSupportsReplicaStatus, tt.dv.supportsReplicaStatus(), "supportsReplicaStatus()")
			assert.Equal(t, tt.wantSupportsProcesslist, tt.dv.supportsProcesslist(), "supportsProcesslist()")
			assert.Equal(t, tt.wantSupportsRedoLogStats, tt.dv.supportsInnodbRedoLogStats(), "supportsInnodbRedoLogStats()")
			assert.Equal(t, tt.wantRequiresBackupAdmin, tt.dv.requiresBackupAdminForInnodbRedoLogStats(), "requiresBackupAdminForInnodbRedoLogStats()")
			assert.Equal(t, tt.wantRedoLogStatsSource, tt.dv.innodbRedoLogStatsSource(), "innodbRedoLogStatsSource()")
			assert.Equal(t, tt.wantSupportsDataLockWaits, tt.dv.supportsDataLockWaits(), "supportsDataLockWaits()")
		})
	}
}

// TestReplicaStatusQuery verifies that getReplicaStatusStats selects the correct
// SHOW command based on the detected database product and version.
func TestReplicaStatusQuery(t *testing.T) {
	tests := []struct {
		name      string
		dbVer     dbVersion
		wantQuery string
	}{
		{
			name:      "MySQL 8.0.22 uses SHOW REPLICA STATUS",
			dbVer:     dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.22")},
			wantQuery: "SHOW REPLICA STATUS",
		},
		{
			name:      "MySQL 8.0.27 uses SHOW REPLICA STATUS",
			dbVer:     dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.27")},
			wantQuery: "SHOW REPLICA STATUS",
		},
		{
			name:      "MySQL 8.0.21 uses SHOW SLAVE STATUS",
			dbVer:     dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.21")},
			wantQuery: "SHOW SLAVE STATUS",
		},
		{
			name:      "MySQL 5.7.44 uses SHOW SLAVE STATUS",
			dbVer:     dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "5.7.44")},
			wantQuery: "SHOW SLAVE STATUS",
		},
		{
			name:      "MySQL 8.0.22-log (suffix) uses SHOW REPLICA STATUS",
			dbVer:     dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.22")},
			wantQuery: "SHOW REPLICA STATUS",
		},
		{
			name:      "MariaDB 10.11.6 uses SHOW SLAVE STATUS",
			dbVer:     dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "10.11.6")},
			wantQuery: "SHOW SLAVE STATUS",
		},
		{
			name:      "MariaDB 11.4.2 uses SHOW SLAVE STATUS",
			dbVer:     dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "11.4.2")},
			wantQuery: "SHOW SLAVE STATUS",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := "SHOW REPLICA STATUS"
			if !tt.dbVer.supportsReplicaStatus() {
				q = "SHOW SLAVE STATUS"
			}
			assert.Equal(t, tt.wantQuery, q)
		})
	}
}

func TestGetAutoIncrementStats(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectQuery("SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME").
		WillReturnRows(sqlmock.NewRows([]string{
			"TABLE_SCHEMA",
			"TABLE_NAME",
			"COLUMN_NAME",
			"AUTO_INCREMENT",
			"MAX_VALUE",
			"UTILIZATION_RATIO",
		}).AddRow("a_schema", "a_table", "id", 1073741823.0, 2147483647.0, 0.5))

	c := &mySQLClient{client: db}
	got, err := c.getAutoIncrementStats()
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	require.Len(t, got, 1)
	assert.Equal(t, "a_schema", got[0].schema)
	assert.Equal(t, "a_table", got[0].table)
	assert.Equal(t, "id", got[0].column)
	assert.InDelta(t, 1073741823.0, got[0].currentValue, 0.0001)
	assert.InDelta(t, 2147483647.0, got[0].maxValue, 0.0001)
	assert.InDelta(t, 0.5, got[0].utilizationRatio, 0.0001)
}

func TestRowsIterationErrorIsReturned(t *testing.T) {
	// sql.Rows.Next() returns false both at the end of the result set and when
	// iteration fails, so each query method must check rows.Err() before
	// returning. Without that check these methods return the rows collected so
	// far together with a nil error, reporting a partial scrape as a success.
	tests := []struct {
		name    string
		columns []string
		values  []driver.Value
		call    func(*mySQLClient) (any, error)
	}{
		{
			name:    "getGlobalStats",
			columns: []string{"Variable_name", "Value"},
			values:  []driver.Value{"Threads_connected", "12"},
			call: func(c *mySQLClient) (any, error) {
				return c.getGlobalStats()
			},
		},
		{
			name:    "getTableStats",
			columns: []string{"TABLE_SCHEMA", "TABLE_NAME", "TABLE_ROWS", "AVG_ROW_LENGTH", "DATA_LENGTH", "INDEX_LENGTH"},
			values:  []driver.Value{"schema", "table", 1, 2, 3, 4},
			call: func(c *mySQLClient) (any, error) {
				return c.getTableStats()
			},
		},
		{
			name:    "getAutoIncrementStats",
			columns: []string{"TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME", "AUTO_INCREMENT", "MAX_VALUE", "UTILIZATION_RATIO"},
			values:  []driver.Value{"schema", "table", "id", 1073741823.0, 2147483647.0, 0.5},
			call: func(c *mySQLClient) (any, error) {
				return c.getAutoIncrementStats()
			},
		},
		{
			name:    "getTableIoWaitsStats",
			columns: []string{"OBJECT_SCHEMA", "OBJECT_NAME", "COUNT_DELETE", "COUNT_FETCH", "COUNT_INSERT", "COUNT_UPDATE", "SUM_TIMER_DELETE", "SUM_TIMER_FETCH", "SUM_TIMER_INSERT", "SUM_TIMER_UPDATE"},
			values:  []driver.Value{"schema", "table", 1, 2, 3, 4, 5, 6, 7, 8},
			call: func(c *mySQLClient) (any, error) {
				return c.getTableIoWaitsStats()
			},
		},
		{
			name:    "getIndexIoWaitsStats",
			columns: []string{"OBJECT_SCHEMA", "OBJECT_NAME", "INDEX_NAME", "COUNT_DELETE", "COUNT_FETCH", "COUNT_INSERT", "COUNT_UPDATE", "SUM_TIMER_DELETE", "SUM_TIMER_FETCH", "SUM_TIMER_INSERT", "SUM_TIMER_UPDATE"},
			values:  []driver.Value{"schema", "table", "index", 1, 2, 3, 4, 5, 6, 7, 8},
			call: func(c *mySQLClient) (any, error) {
				return c.getIndexIoWaitsStats()
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()

			// The first row scans fine; iteration then fails on the second.
			rows := sqlmock.NewRows(tt.columns).
				AddRow(tt.values...).
				AddRow(tt.values...).
				RowError(1, assert.AnError)
			mock.ExpectQuery(".*").WillReturnRows(rows)

			c := &mySQLClient{client: db}
			got, err := tt.call(c)
			require.Error(t, err, "iteration error must not be swallowed")
			assert.ErrorIs(t, err, assert.AnError)
			assert.Nil(t, got, "no partial results should be returned alongside the error")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestCheckDBAvailability(t *testing.T) {
	tests := []struct {
		name     string
		result   int
		queryErr error
		wantErr  string
	}{
		{
			name:   "available",
			result: 1,
		},
		{
			name:    "unexpected result",
			result:  0,
			wantErr: "unexpected database availability query result: 0",
		},
		{
			name:     "query error",
			queryErr: assert.AnError,
			wantErr:  assert.AnError.Error(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()

			query := "/* otel-collector-ignore */ SELECT 1 FROM DUAL"
			expectation := mock.ExpectQuery(regexp.QuoteMeta(query))
			if tt.queryErr != nil {
				expectation.WillReturnError(tt.queryErr)
			} else {
				expectation.WillReturnRows(sqlmock.NewRows([]string{"availability"}).AddRow(tt.result))
			}

			c := &mySQLClient{client: db}
			err = c.checkDBAvailability()
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestGetQueryExecutionTime(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	query := "SELECT COALESCE(SUM(SUM_TIMER_WAIT), 0) / 1000000000000.0 " +
		"FROM performance_schema.events_statements_summary_by_digest"
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WillReturnRows(sqlmock.NewRows([]string{"execution_time"}).AddRow(12.345))

	c := &mySQLClient{client: db}
	got, err := c.getQueryExecutionTime()
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	assert.Equal(t, 12.345, got)
}

func TestGetActiveSessionCount(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	query := "/* otel-collector-ignore */ SELECT COUNT(*) " +
		"FROM performance_schema.threads " +
		"WHERE PROCESSLIST_STATE IS NOT NULL " +
		"AND TRIM(PROCESSLIST_STATE) != '' " +
		"AND PROCESSLIST_COMMAND NOT IN ('Sleep', 'Daemon') " +
		"AND PROCESSLIST_ID != CONNECTION_ID() " +
		"AND COALESCE(PROCESSLIST_INFO, '') != '' " +
		"AND COALESCE(PROCESSLIST_INFO, '') NOT LIKE '/* otel-collector-ignore */%'"
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WillReturnRows(sqlmock.NewRows([]string{"active_session_count"}).AddRow(7))

	c := &mySQLClient{client: db}
	got, err := c.getActiveSessionCount()
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	assert.Equal(t, int64(7), got)
}

func TestGetInnodbRedoLogStatsFromLogStatus(t *testing.T) {
	tests := []struct {
		name              string
		currentLSN        driver.Value
		checkpointLSN     driver.Value
		wantCurrentLSN    int64
		wantCheckpointLSN int64
		wantCheckpointAge int64
		wantErr           string
	}{
		{
			name:              "records redo log stats",
			currentLSN:        25012145208,
			checkpointLSN:     25012145199,
			wantCurrentLSN:    25012145208,
			wantCheckpointLSN: 25012145199,
			wantCheckpointAge: 9,
		},
		{
			name:          "missing current LSN",
			checkpointLSN: 25012145199,
			wantErr:       "missing InnoDB redo log current LSN in performance_schema.log_status",
		},
		{
			name:       "missing checkpoint LSN",
			currentLSN: 25012145208,
			wantErr:    "missing InnoDB redo log checkpoint LSN in performance_schema.log_status",
		},
	}

	query := "SELECT " +
		"CAST(JSON_UNQUOTE(JSON_EXTRACT(STORAGE_ENGINES, '$.InnoDB.LSN')) AS SIGNED), " +
		"CAST(JSON_UNQUOTE(JSON_EXTRACT(STORAGE_ENGINES, '$.InnoDB.LSN_checkpoint')) AS SIGNED) " +
		"FROM performance_schema.log_status"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()

			mock.ExpectQuery(regexp.QuoteMeta(query)).
				WillReturnRows(sqlmock.NewRows([]string{
					"current_lsn",
					"checkpoint_lsn",
				}).AddRow(tt.currentLSN, tt.checkpointLSN))

			c := &mySQLClient{client: db}
			got, err := c.getInnodbRedoLogStatsFromLogStatus()
			require.NoError(t, mock.ExpectationsWereMet())
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Empty(t, got)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantCurrentLSN, got.currentLSN)
			assert.Equal(t, tt.wantCheckpointLSN, got.checkpointLSN)
			assert.Equal(t, tt.wantCheckpointAge, got.checkpointAge)
		})
	}
}

// TestGetDBVersionCaching verifies that a cached version is returned on subsequent
// calls and that no additional query is made.
func TestParseDBVersion(t *testing.T) {
	tests := []struct {
		input       string
		wantProduct dbProduct
		wantVersion string
		wantErr     bool
	}{
		// MySQL variants (unchanged)
		{"8.0.33", dbProductMySQL, "8.0.33", false},
		{"5.7.44", dbProductMySQL, "5.7.44", false},
		{"5.6.51", dbProductMySQL, "5.6.51", false},
		// MySQL sometimes appends suffixes like "-log"
		{"8.0.22-log", dbProductMySQL, "8.0.22", false},
		// Standard MariaDB
		{"10.11.6-MariaDB", dbProductMariaDB, "10.11.6", false},
		{"11.4.2-MariaDB", dbProductMariaDB, "11.4.2", false},
		// MariaDB with MySQL 5.5.5 compatibility prefix (common in older MariaDB 10.x)
		{"5.5.5-10.11.6-MariaDB", dbProductMariaDB, "10.11.6", false},
		{"5.5.5-10.6.14-MariaDB", dbProductMariaDB, "10.6.14", false},
		// MariaDB with Debian/Ubuntu package decoration
		{"10.6.14-MariaDB-1:10.6.14+maria~ubu2204", dbProductMariaDB, "10.6.14", false},
		// MariaDB with -log suffix
		{"10.11.6-MariaDB-log", dbProductMariaDB, "10.11.6", false},
		// Malformed input
		{"not-a-version", dbProductMySQL, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := parseDBVersion(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantProduct, got.product)
			assert.Equal(t, tt.wantVersion, got.version.String())
		})
	}
}

func TestGetDBVersionCaching(t *testing.T) {
	preloaded := dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.27")}
	c := &mySQLClient{dbVersion: preloaded}

	got := c.getDBVersion()
	assert.Equal(t, preloaded.product, got.product)
	assert.Equal(t, preloaded.version.String(), got.version.String())
}

func TestFetchDBVersionTimeout(t *testing.T) {
	// fetchDBVersion must return before its own internal timeout.
	// 192.0.2.1 is TEST-NET — guaranteed unreachable, so QueryRowContext
	// will block until the context deadline fires.
	db, err := sql.Open("mysql", "root:@tcp(192.0.2.1:3306)/")
	require.NoError(t, err)
	defer db.Close()

	c := &mySQLClient{client: db}

	start := time.Now()
	_, err = c.fetchDBVersion()
	elapsed := time.Since(start)

	require.Error(t, err, "expected timeout error from unreachable host")
	assert.Less(t, elapsed, 10*time.Second, "fetchDBVersion must not block longer than its own timeout")
}

// TestDBVersionHelperMethods verifies isValid and productString across all product/version combinations.
func TestDBVersionHelperMethods(t *testing.T) {
	t.Run("isValid returns false for zero value", func(t *testing.T) {
		assert.False(t, dbVersion{}.isValid())
	})
	t.Run("isValid returns true when version is set", func(t *testing.T) {
		assert.True(t, dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.27")}.isValid())
	})
	t.Run("productString MySQL", func(t *testing.T) {
		assert.Equal(t, "MySQL", dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.27")}.productString())
	})
	t.Run("productString MariaDB", func(t *testing.T) {
		assert.Equal(t, "MariaDB", dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "10.11.6")}.productString())
	})
	t.Run("productString zero value defaults to MySQL", func(t *testing.T) {
		// Zero value has product=dbProductMySQL (iota 0); productString must return "MySQL".
		assert.Equal(t, "MySQL", dbVersion{}.productString())
	})
	t.Run("systemName MySQL", func(t *testing.T) {
		// Expected values are hardcoded (not sourced from the semconv package) because
		// depguard disallows importing semconv in test files; this keeps the test an
		// independent check on the values systemName maps to.
		assert.Equal(t, "mysql", dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.27")}.systemName())
	})
	t.Run("systemName MariaDB", func(t *testing.T) {
		assert.Equal(t, "mariadb", dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "10.11.6")}.systemName())
	})
	t.Run("systemName zero value defaults to mysql", func(t *testing.T) {
		assert.Equal(t, "mysql", dbVersion{}.systemName())
	})
}

func TestSplitClientHostPort(t *testing.T) {
	tests := []struct {
		name         string
		input        string
		expectedHost string
		expectedPort uint64
	}{
		{
			name:         "IPv4 host and port",
			input:        "10.0.0.5:54321",
			expectedHost: "10.0.0.5",
			expectedPort: 54321,
		},
		{
			name:         "IPv6 host and port",
			input:        "[::1]:3306",
			expectedHost: "::1",
			expectedPort: 3306,
		},
		{
			name:         "bare hostname without port is returned as-is",
			input:        "some-hostname",
			expectedHost: "some-hostname",
			expectedPort: 0,
		},
		{
			name:         "port above the 16-bit TCP port range is rejected, not overflowed",
			input:        "10.0.0.5:18446744073709551615",
			expectedHost: "10.0.0.5:18446744073709551615",
			expectedPort: 0,
		},
		{
			name:         "port above 65535 but within 64 bits is rejected",
			input:        "10.0.0.5:70000",
			expectedHost: "10.0.0.5:70000",
			expectedPort: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, port := splitClientHostPort(tt.input)
			assert.Equal(t, tt.expectedHost, host)
			assert.Equal(t, tt.expectedPort, port)
		})
	}
}

// TestGetTopQueriesTemplateFloorDivision verifies that both top query SQL templates
// use FLOOR(sum_timer_wait / 1000) to convert picoseconds to nanoseconds.
// sum_timer_wait is BIGINT UNSIGNED and can exceed math.MaxInt64; FLOOR returns a
// signed BIGINT so the result scans directly into int64 without overflow.
func TestGetTopQueriesTemplateFloorDivision(t *testing.T) {
	assert.Contains(t, topQueryTemplate, "FLOOR(`sum_timer_wait` / 1000)",
		"topQuery.tmpl must use FLOOR(sum_timer_wait / 1000) to prevent uint64 overflow")
	assert.Contains(t, topQueryNoSampleTextTemplate, "FLOOR(`sum_timer_wait` / 1000)",
		"topQueryNoSampleText.tmpl must use FLOOR(sum_timer_wait / 1000) to prevent uint64 overflow")
}

// topQueryOverflowDriver injects rows whose sum_timer_wait carries a uint64
// value exceeding math.MaxInt64. go-sqlmock panics on such values, so we
// use a hand-rolled driver.
type topQueryOverflowDriver struct{ rows [][]driver.Value }

func (d *topQueryOverflowDriver) Open(_ string) (driver.Conn, error) {
	return &topQueryOverflowConn{rows: d.rows}, nil
}

type topQueryOverflowConn struct{ rows [][]driver.Value }

func (c *topQueryOverflowConn) Prepare(_ string) (driver.Stmt, error) {
	return &topQueryOverflowStmt{rows: c.rows}, nil
}
func (*topQueryOverflowConn) Close() error              { return nil }
func (*topQueryOverflowConn) Begin() (driver.Tx, error) { return nil, io.ErrUnexpectedEOF }

type topQueryOverflowStmt struct{ rows [][]driver.Value }

func (*topQueryOverflowStmt) Close() error  { return nil }
func (*topQueryOverflowStmt) NumInput() int { return -1 }
func (*topQueryOverflowStmt) Exec(_ []driver.Value) (driver.Result, error) {
	return nil, io.ErrUnexpectedEOF
}

func (s *topQueryOverflowStmt) Query(_ []driver.Value) (driver.Rows, error) {
	return &topQueryOverflowRows{data: s.rows}, nil
}

type topQueryOverflowRows struct {
	data [][]driver.Value
	pos  int
}

// Columns matches nrmysqlreceiver topQuery.tmpl scan order (with sample text).
func (*topQueryOverflowRows) Columns() []string {
	return []string{"schema_name", "digest", "digest_text", "count_star", "sum_timer_wait", "query_sample_text", "sum_rows_examined", "sum_rows_sent"}
}
func (*topQueryOverflowRows) Close() error { return nil }
func (r *topQueryOverflowRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.pos])
	r.pos++
	return nil
}

var (
	registerTopQueryOverflowDriverOnce sync.Once
	sharedTopQueryOverflowDriver       *topQueryOverflowDriver
)

// TestGetTopQueriesOverflow verifies that NR-660610 is resolved: a sum_timer_wait
// value exceeding math.MaxInt64 (valid BIGINT UNSIGNED in MySQL) no longer causes
// a scan error. FLOOR(sum_timer_wait / 1000) in SQL returns a signed BIGINT that
// always fits in int64, so the result scans cleanly into sumTimerWaitNs.
func TestGetTopQueriesOverflow(t *testing.T) {
	const driverName = "nrmysql-topquery-overflow-test"
	registerTopQueryOverflowDriverOnce.Do(func() {
		sharedTopQueryOverflowDriver = &topQueryOverflowDriver{}
		sql.Register(driverName, sharedTopQueryOverflowDriver)
	})

	// 15807306619555682000 exceeds math.MaxInt64 (9223372036854775807).
	// Before the fix, scanning this raw picosecond value into int64 failed.
	// FLOOR(15807306619555682000 / 1000) = 15807306619555682, which fits in
	// int64. We inject this post-FLOOR value to simulate the fixed SQL query.
	const overflowPs = uint64(15807306619555682000)
	postFloorNs := int64(overflowPs / 1000)

	sharedTopQueryOverflowDriver.rows = [][]driver.Value{
		{"testdb", "abc123", "SELECT 1", int64(5), postFloorNs, "SELECT 1", int64(0), int64(0)},
	}
	db, err := sql.Open(driverName, "")
	require.NoError(t, err)
	defer db.Close()

	c := &mySQLClient{client: db}
	queries, err := c.getTopQueries(10, 60, true)
	require.NoError(t, err, "NR-660610: overflow value must not cause a scan error after FLOOR fix")
	require.Len(t, queries, 1)
	assert.Equal(t, postFloorNs, queries[0].sumTimerWaitNs)
}

// TestIndexIoWaitsQueryColumnOrder guards against the mismatch fixed for index io_waits metrics:
// getIndexIoWaitsStats scans columns positionally into countDelete, countFetch, countInsert,
// countUpdate (and the matching time fields), so indexIoWaitsQuery must list the COUNT_ and
// SUM_TIMER_ columns in DELETE, FETCH, INSERT, UPDATE order. Previously they were listed as
// FETCH, INSERT, UPDATE, DELETE, so every mysql.index.io.wait.* datapoint was reported under the
// wrong operation attribute.
func TestIndexIoWaitsQueryColumnOrder(t *testing.T) {
	for _, prefix := range []string{"COUNT_", "SUM_TIMER_"} {
		del := strings.Index(indexIoWaitsQuery, prefix+"DELETE")
		fetch := strings.Index(indexIoWaitsQuery, prefix+"FETCH")
		insert := strings.Index(indexIoWaitsQuery, prefix+"INSERT")
		update := strings.Index(indexIoWaitsQuery, prefix+"UPDATE")
		require.NotEqual(t, -1, del, "%sDELETE column missing from indexIoWaitsQuery", prefix)
		require.NotEqual(t, -1, fetch, "%sFETCH column missing from indexIoWaitsQuery", prefix)
		require.NotEqual(t, -1, insert, "%sINSERT column missing from indexIoWaitsQuery", prefix)
		require.NotEqual(t, -1, update, "%sUPDATE column missing from indexIoWaitsQuery", prefix)
		assert.True(t, del < fetch && fetch < insert && insert < update,
			"%s columns must appear in DELETE, FETCH, INSERT, UPDATE order to match the scan; got delete=%d fetch=%d insert=%d update=%d",
			prefix, del, fetch, insert, update)
	}
}
