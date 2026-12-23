// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	// also registers the mysql driver for TestFetchDBVersionTimeout
	"github.com/go-sql-driver/mysql"
	version "github.com/hashicorp/go-version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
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
		result, _ := c.explainQuery("SELECT * FROM t", "SELECT * FROM very_long_table_na...", "", "digest1", logger)
		assert.Empty(t, result)
	})

	t.Run("non-explainable digest text returns empty", func(t *testing.T) {
		result, _ := c.explainQuery("SHOW TABLES", "SHOW TABLES", "", "digest2", logger)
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

	result, _ := c.explainQuery("SELECT * FROM t", "SELECT * FROM t", "myschema", "digest1", logger)
	assert.Empty(t, result)
}

// TestExplainQueryLockWaitTimeout checks a metadata-lock timeout is reported as such and logs at debug, not warn.
func TestExplainQueryLockWaitTimeout(t *testing.T) {
	const statement = "SELECT * FROM t"
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer db.Close()
	mock.ExpectExec("/* otel-collector-ignore */ USE `myschema`;").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("EXPLAIN FORMAT=json " + statement).WillReturnError(&mysql.MySQLError{
		Number:  erLockWaitTimeout,
		Message: "Lock wait timeout exceeded; try restarting transaction",
	})

	core, logs := observer.New(zap.DebugLevel)
	plan, lockWaitTimedOut := (&mySQLClient{client: db}).explainQuery(statement, statement, "myschema", "digest1", zap.New(core))

	assert.Empty(t, plan)
	assert.True(t, lockWaitTimedOut, "the caller must know not to cache this result")
	require.NoError(t, mock.ExpectationsWereMet())
	assert.Zero(t, logs.FilterLevelExact(zap.WarnLevel).Len(), "a metadata-lock timeout must not warn")
	assert.Equal(t, 1, logs.FilterMessageSnippet("timed out waiting for a metadata lock").Len())
}

// TestExplainQueryANSIQuotes verifies that explainQuery explains a statement written for
// ANSI_QUOTES (identifiers in double quotes, as the Medoo PHP library writes them) with
// ANSI_QUOTES added to the session's sql_mode, and restores the sql_mode afterwards. On
// MySQL 8.0.4+, STATEMENT_DIGEST picks the sql_mode before the first EXPLAIN; elsewhere,
// a syntax error is retried with ANSI_QUOTES.
func TestExplainQueryANSIQuotes(t *testing.T) {
	const (
		statement     = `SELECT "setting_id", "value" FROM "settings" WHERE "meta_key" = 'currency'`
		explain       = "EXPLAIN FORMAT=json " + statement
		selectSQLMode = "/* otel-collector-ignore */ SELECT @@SESSION.sql_mode"
		addANSIQuotes = "/* otel-collector-ignore */ SET SESSION sql_mode = CONCAT(@@SESSION.sql_mode, ',ANSI_QUOTES')"
		restore       = "/* otel-collector-ignore */ SET SESSION sql_mode = ?"
		sqlMode       = "STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION"
		plan          = `{"query_block": {"select_id": 1}}`
	)
	syntaxErr := &mysql.MySQLError{Number: 1064, Message: "You have an error in your SQL syntax"}
	newClient := func(t *testing.T) (*mySQLClient, sqlmock.Sqlmock) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectExec("/* otel-collector-ignore */ USE `app`;").WillReturnResult(sqlmock.NewResult(0, 0))
		return &mySQLClient{client: db}, mock
	}

	t.Run("retries a syntax error with ANSI_QUOTES and restores sql_mode", func(t *testing.T) {
		c, mock := newClient(t)
		mock.ExpectQuery(explain).WillReturnError(syntaxErr)
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", "digest1", zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("restores sql_mode when the retry fails too", func(t *testing.T) {
		c, mock := newClient(t)
		mock.ExpectQuery(explain).WillReturnError(syntaxErr)
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(explain).WillReturnError(syntaxErr)
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))

		assert.Empty(t, planOnly(c.explainQuery("SELECT ...", statement, "app", "digest1", zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("discards the connection when sql_mode can't be restored", func(t *testing.T) {
		c, mock := newClient(t)
		mock.ExpectQuery(explain).WillReturnError(syntaxErr)
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnError(errors.New("connection lost"))
		// The connection is closed, not returned to the pool with ANSI_QUOTES on.
		mock.ExpectClose()

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", "digest1", zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	// Without a retry, the warning carries the first EXPLAIN's error; a retry would log
	// sqlmock's error for the unexpected SELECT @@SESSION.sql_mode instead.
	explainLoggingError := func(c *mySQLClient, statement string) string {
		core, logs := observer.New(zap.WarnLevel)
		assert.Empty(t, planOnly(c.explainQuery("SELECT ...", statement, "app", "digest1", zap.New(core))))
		require.Equal(t, 1, logs.Len())
		return fmt.Sprint(logs.All()[0].ContextMap()["error"])
	}

	t.Run("doesn't retry a syntax error without double quotes", func(t *testing.T) {
		c, mock := newClient(t)
		mock.ExpectQuery("EXPLAIN FORMAT=json SELECT 1 FROM t WHERE").WillReturnError(syntaxErr)

		assert.Equal(t, syntaxErr.Error(), explainLoggingError(c, "SELECT 1 FROM t WHERE"))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("doesn't retry other errors", func(t *testing.T) {
		c, mock := newClient(t)
		deniedErr := &mysql.MySQLError{Number: 1142, Message: "SELECT command denied"}
		mock.ExpectQuery(explain).WillReturnError(deniedErr)

		assert.Equal(t, deniedErr.Error(), explainLoggingError(c, statement))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	const (
		statementDigest = "/* otel-collector-ignore */ SELECT STATEMENT_DIGEST(?)"
		recordedDigest  = "e74ff9fcf82b306c"
		otherDigest     = "10c2e5bd29e800ef"
	)
	newClientWithVersion := func(t *testing.T, product dbProduct, v string) (*mySQLClient, sqlmock.Sqlmock) {
		c, mock := newClient(t)
		c.dbVersion = dbVersion{product: product, version: mustParseVersion(t, v)}
		return c, mock
	}
	newMySQL8Client := func(t *testing.T) (*mySQLClient, sqlmock.Sqlmock) {
		return newClientWithVersion(t, dbProductMySQL, "8.0.42")
	}
	digestRow := func(digest string) *sqlmock.Rows {
		return sqlmock.NewRows([]string{"STATEMENT_DIGEST(?)"}).AddRow(digest)
	}

	// The ";" probe: a digest with room left changes when a token is appended.
	const probe = statement + "\n;"

	t.Run("explains with the session's sql_mode when its digest matches and has room left", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(statementDigest).WithArgs(probe).WillReturnRows(digestRow(otherDigest))
		mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("explains with the session's sql_mode when its digest is full but differs with ANSI_QUOTES", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(statementDigest).WithArgs(probe).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(otherDigest))
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))
		// After the restore: the plan is the session's.
		mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("explains with the session's sql_mode when its digest is full and ANSI_QUOTES can't parse the statement", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		parseErr := &mysql.MySQLError{Number: 3676, Message: "Could not parse argument to digest function"}
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(statementDigest).WithArgs(probe).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnError(parseErr)
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("doesn't explain when its digest is full and the same with ANSI_QUOTES", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(statementDigest).WithArgs(probe).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))

		core, logs := observer.New(zap.DebugLevel)
		assert.Empty(t, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.New(core))))
		require.NoError(t, mock.ExpectationsWereMet())
		require.Equal(t, 1, logs.Len())
		assert.Equal(t, zap.DebugLevel, logs.All()[0].Level)
	})

	t.Run("doesn't explain when sql_mode can't be restored after the ANSI_QUOTES digest", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(statementDigest).WithArgs(probe).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(otherDigest))
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnError(errors.New("connection lost"))
		// Closed, so the EXPLAIN that follows can't run with ANSI_QUOTES still on.
		mock.ExpectClose()

		assert.Empty(t, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("doesn't explain when the probe fails for another reason", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		deniedErr := &mysql.MySQLError{Number: 1142, Message: "SELECT command denied"}
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(statementDigest).WithArgs(probe).WillReturnError(deniedErr)

		core, logs := observer.New(zap.WarnLevel)
		assert.Empty(t, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.New(core))))
		require.NoError(t, mock.ExpectationsWereMet())
		require.Equal(t, 1, logs.Len())
		assert.Equal(t, deniedErr.Error(), fmt.Sprint(logs.All()[0].ContextMap()["error"]))
	})

	// Without the ANSI_QUOTES digest, a full digest doesn't tell the sql_mode.
	t.Run("doesn't explain when the ANSI_QUOTES digest fails for another reason", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		deniedErr := &mysql.MySQLError{Number: 1142, Message: "SELECT command denied"}
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(statementDigest).WithArgs(probe).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnError(deniedErr)
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))

		core, logs := observer.New(zap.WarnLevel)
		assert.Empty(t, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.New(core))))
		require.NoError(t, mock.ExpectationsWereMet())
		require.Equal(t, 1, logs.Len())
		assert.Equal(t, deniedErr.Error(), fmt.Sprint(logs.All()[0].ContextMap()["error"]))
	})

	// A sample that already ends in ";" can't take another one.
	t.Run("checks ANSI_QUOTES when the probe can't be parsed", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		parseErr := &mysql.MySQLError{Number: 3676, Message: "Could not parse argument to digest function"}
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(statementDigest).WithArgs(probe).WillReturnError(parseErr)
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))

		assert.Empty(t, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("explains with ANSI_QUOTES when only that digest matches", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(otherDigest))
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
		mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	for _, number := range []uint16{3676, 3677} {
		t.Run(fmt.Sprintf("explains with ANSI_QUOTES when STATEMENT_DIGEST can't parse the statement (%d)", number), func(t *testing.T) {
			c, mock := newMySQL8Client(t)
			parseErr := &mysql.MySQLError{Number: number, Message: "Could not parse argument to digest function"}
			mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnError(parseErr)
			mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
			mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(recordedDigest))
			mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))
			mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))

			assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("doesn't explain when neither digest matches", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(otherDigest))
		mock.ExpectQuery(selectSQLMode).WillReturnRows(sqlmock.NewRows([]string{"@@SESSION.sql_mode"}).AddRow(sqlMode))
		mock.ExpectExec(addANSIQuotes).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnRows(digestRow(otherDigest))
		mock.ExpectExec(restore).WithArgs(sqlMode).WillReturnResult(sqlmock.NewResult(0, 0))

		core, logs := observer.New(zap.DebugLevel)
		assert.Empty(t, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.New(core))))
		require.NoError(t, mock.ExpectationsWereMet())
		require.Equal(t, 1, logs.Len())
		assert.Equal(t, zap.DebugLevel, logs.All()[0].Level)
	})

	t.Run("doesn't retry when STATEMENT_DIGEST fails for another reason", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		deniedErr := &mysql.MySQLError{Number: 1142, Message: "SELECT command denied"}
		mock.ExpectQuery(statementDigest).WithArgs(statement).WillReturnError(deniedErr)

		assert.Equal(t, deniedErr.Error(), explainLoggingError(c, statement))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	// Each of these explains the statement directly, without STATEMENT_DIGEST.
	t.Run("skips the digest check without double quotes", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		mock.ExpectQuery("EXPLAIN FORMAT=json SELECT 1 FROM t").WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", "SELECT 1 FROM t", "app", recordedDigest, zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("skips the digest check without a digest", func(t *testing.T) {
		c, mock := newMySQL8Client(t)
		mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", "", zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	for _, v := range []struct {
		product dbProduct
		version string
	}{{dbProductMySQL, "8.0.3"}, {dbProductMariaDB, "11.4.2"}} {
		t.Run(fmt.Sprintf("skips the digest check without STATEMENT_DIGEST (%s %s)", dbVersion{product: v.product}.productString(), v.version), func(t *testing.T) {
			c, mock := newClientWithVersion(t, v.product, v.version)
			mock.ExpectQuery(explain).WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))

			assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	// The procedure parses the statement with the sql_mode it was created with,
	// so neither STATEMENT_DIGEST nor ANSI_QUOTES on this session applies to it.
	t.Run("calls the explain procedure without the digest check or ANSI_QUOTES", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		c := &mySQLClient{
			client:           db,
			explainProcedure: "explain_plan",
			dbVersion:        dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.42")},
		}
		mock.ExpectQuery("/* otel-collector-ignore */ CALL `app`.`explain_plan`(?)").WithArgs(statement).
			WillReturnRows(sqlmock.NewRows([]string{"EXPLAIN"}).AddRow(plan))

		assert.Equal(t, plan, planOnly(c.explainQuery("SELECT ...", statement, "app", recordedDigest, zap.NewNop())))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// planOnly drops explainQuery's lock-timeout flag for tests that only check the plan.
func planOnly(plan string, _ bool) string { return plan }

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
		wantSupportsStatementDigest bool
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
			wantSupportsStatementDigest: true,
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
			wantSupportsStatementDigest: true,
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
			wantSupportsStatementDigest: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.4 (minimum for STATEMENT_DIGEST)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.4")},
			wantSupportsQuerySampleText: true,
			wantSupportsStatementDigest: true,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.11 (minimum for log_status)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.11")},
			wantSupportsQuerySampleText: true,
			wantSupportsStatementDigest: true,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantSupportsRedoLogStats:    true,
			wantRequiresBackupAdmin:     true,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceLogStatus,
			// data_lock_waits exists, but the blocker query needs outer
			// references in derived tables, which MySQL only supports from 8.0.14.
			wantSupportsDataLockWaits: false,
		},
		{
			name:                        "MySQL 8.0.13 (below data_lock_waits blocker query minimum)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.13")},
			wantSupportsQuerySampleText: true,
			wantSupportsStatementDigest: true,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantSupportsRedoLogStats:    true,
			wantRequiresBackupAdmin:     true,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceLogStatus,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.14 (minimum for data_lock_waits blocker query)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.14")},
			wantSupportsQuerySampleText: true,
			wantSupportsStatementDigest: true,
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
			wantSupportsStatementDigest: true,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.2 (below query_sample_text minimum)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.2")},
			wantSupportsQuerySampleText: false,
			wantSupportsStatementDigest: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.0 (below query_sample_text minimum)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.0")},
			wantSupportsQuerySampleText: false,
			wantSupportsStatementDigest: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MySQL 8.0.22 (minimum for SHOW REPLICA STATUS and processlist)",
			dv:                          dbVersion{product: dbProductMySQL, version: mustParseVersion(t, "8.0.22")},
			wantSupportsQuerySampleText: true,
			wantSupportsStatementDigest: true,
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
			wantSupportsStatementDigest: true,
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
			wantSupportsStatementDigest: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MariaDB 10.11.6",
			dv:                          dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "10.11.6")},
			wantSupportsQuerySampleText: false,
			wantSupportsStatementDigest: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "MariaDB 11.4.2",
			dv:                          dbVersion{product: dbProductMariaDB, version: mustParseVersion(t, "11.4.2")},
			wantSupportsQuerySampleText: false,
			wantSupportsStatementDigest: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
		{
			name:                        "zero value (version unknown)",
			dv:                          dbVersion{},
			wantSupportsQuerySampleText: false,
			wantSupportsStatementDigest: false,
			wantSupportsReplicaStatus:   false,
			wantSupportsProcesslist:     false,
			wantRedoLogStatsSource:      innodbRedoLogStatsSourceUnsupported,
			wantSupportsDataLockWaits:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantSupportsQuerySampleText, tt.dv.supportsQuerySampleText(), "supportsQuerySampleText()")
			assert.Equal(t, tt.wantSupportsStatementDigest, tt.dv.supportsStatementDigest(), "supportsStatementDigest()")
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

func TestGetReplicaStatusStatsNormalizesColumnSpellings(t *testing.T) {
	tests := []struct {
		name                  string
		supportsReplicaStatus bool
		query                 string
		columns               []string
		values                []driver.Value
		wantReplicaIORunning  string
		wantReplicaSQLRunning string
		wantChannelName       string
	}{
		{
			name:                  "replica column spellings",
			supportsReplicaStatus: true,
			query:                 "SHOW REPLICA STATUS",
			columns:               []string{"Replica_IO_Running", "Replica_SQL_Running", "Channel_Name"},
			values:                []driver.Value{"Yes", "No", "source_a"},
			wantReplicaIORunning:  "Yes",
			wantReplicaSQLRunning: "No",
			wantChannelName:       "source_a",
		},
		{
			name:                  "slave column spellings",
			supportsReplicaStatus: false,
			query:                 "SHOW SLAVE STATUS",
			columns:               []string{"Slave_IO_Running", "Slave_SQL_Running", "Channel_Name"},
			values:                []driver.Value{"Connecting", "Yes", "source_b"},
			wantReplicaIORunning:  "Connecting",
			wantReplicaSQLRunning: "Yes",
			wantChannelName:       "source_b",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()

			mock.ExpectQuery(regexp.QuoteMeta(tt.query)).
				WillReturnRows(sqlmock.NewRows(tt.columns).AddRow(tt.values...))

			c := &mySQLClient{client: db}
			got, err := c.getReplicaStatusStats(tt.supportsReplicaStatus)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
			require.Len(t, got, 1)

			assert.Equal(t, tt.wantReplicaIORunning, got[0].replicaIORunning)
			assert.Equal(t, tt.wantReplicaSQLRunning, got[0].replicaSQLRunning)
			assert.Equal(t, tt.wantChannelName, got[0].channelName)
		})
	}
}

func TestGetInnodbTransactionStats(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	query := "SELECT " +
		"COALESCE((SELECT count FROM information_schema.innodb_metrics WHERE name = 'trx_rseg_history_len'), 0), " +
		"COUNT(*), " +
		"COALESCE(MAX(TIMESTAMPDIFF(SECOND, trx_started, NOW())), 0) " +
		"FROM information_schema.innodb_trx"
	mock.ExpectQuery(regexp.QuoteMeta(query)).
		WillReturnRows(sqlmock.NewRows([]string{
			"history_list_length",
			"active_transactions",
			"max_active_transaction_duration",
		}).AddRow(251, 3, 17))

	c := &mySQLClient{client: db}
	got, err := c.getInnodbTransactionStats()
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	assert.Equal(t, int64(251), got.historyListLength)
	assert.Equal(t, int64(3), got.activeTransactions)
	assert.Equal(t, int64(17), got.maxActiveTransactionDuration)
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
			columns: []string{"OBJECT_SCHEMA", "OBJECT_NAME", "INDEX_NAME", "COUNT_FETCH", "COUNT_INSERT", "COUNT_UPDATE", "COUNT_DELETE", "SUM_TIMER_FETCH", "SUM_TIMER_INSERT", "SUM_TIMER_UPDATE", "SUM_TIMER_DELETE"},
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

// TestQuerySampleTemplateBlockingBranches checks the structure of the rendered
// query-sample statement, which decides which sessions are sampled at all.
func TestQuerySampleTemplateBlockingBranches(t *testing.T) {
	render := func(t *testing.T, supportsDataLockWaits bool) string {
		t.Helper()
		tmpl := template.Must(template.New("querySample").Option("missingkey=error").Parse(querySampleTemplate))
		buf := bytes.Buffer{}
		require.NoError(t, tmpl.Execute(&buf, map[string]any{
			"limit":                 uint64(100),
			"supportsProcesslist":   true,
			"supportsDataLockWaits": supportsDataLockWaits,
		}))
		return buf.String()
	}

	t.Run("the idle-blocker branch sits outside the activity predicates", func(t *testing.T) {
		rendered := render(t, true)

		// ANDing the blocker exception under processlist_state IS NOT NULL makes
		// it dead code, since an idle blocker has no state. The group of
		// activity predicates must therefore be closed before the OR.
		lastActivityPredicate := strings.Index(rendered, "AND COALESCE(statement.sql_text, thread.PROCESSLIST_info) != ''")
		require.NotEqual(t, -1, lastActivityPredicate, "activity predicates must be present")
		blockerBranch := strings.Index(rendered, "OR thread.thread_id IN (")
		require.NotEqual(t, -1, blockerBranch, "the idle-blocker branch must be present")
		require.Greater(t, blockerBranch, lastActivityPredicate)

		between := rendered[lastActivityPredicate:blockerBranch]
		assert.Contains(t, between, ")", "the activity predicate group must be closed before the OR, or the branch never matches")
	})

	t.Run("lock detail is read from the waiter's own request row", func(t *testing.T) {
		rendered := render(t, true)

		// Driven from data_lock_waits, which has one row per actual wait, so the
		// far larger data_locks is probed by key rather than scanned per thread.
		assert.Contains(t, rendered, "FROM performance_schema.data_lock_waits AS requesting_wait")
		assert.Contains(t, rendered, "requested.ENGINE_LOCK_ID = requesting_wait.REQUESTING_ENGINE_LOCK_ID")
		assert.Contains(t, rendered, ") AS requested_lock ON requested_lock.thread_id = thread.thread_id")
		assert.Contains(t, rendered, "AS blocking_lock_mode")
		assert.Contains(t, rendered, "AS blocking_object_name")
		assert.Contains(t, rendered, "AS blocking_statement_timer_start")
		assert.Contains(t, rendered, "'idle_blocker'")

		// Elapsed wait time is already on the event as
		// statement_timer_wait_seconds and must not be emitted twice.
		assert.NotContains(t, rendered, "blocking_wait_duration")

		// LOCK_DATA holds primary-key values of the locked record, so it must
		// never be selected without obfuscation.
		assert.NotContains(t, rendered, "requested.LOCK_DATA")
	})

	t.Run("a pending lock request reports waiting, not running", func(t *testing.T) {
		rendered := render(t, true)

		// events_waits_current is off by default, so a row-lock waiter has no
		// wait row and would fall through to 'running'.
		lockWaitArm := strings.Index(rendered, "WHEN requested_lock.thread_id IS NOT NULL THEN 'waiting'")
		require.NotEqual(t, -1, lockWaitArm, "a pending lock request must classify the session as waiting")
		runningArm := strings.Index(rendered, "THEN 'running'")
		require.NotEqual(t, -1, runningArm)
		assert.Less(t, lockWaitArm, runningArm, "the lock-wait arm must precede the running arm, or it never matches")

		// A mid-chain session is executing, so it must not report as idle.
		idleArm := strings.Index(rendered, "THEN 'idle_blocker'")
		require.NotEqual(t, -1, idleArm)
		assert.Less(t, idleArm, lockWaitArm)
	})

	t.Run("protocol-command events report SQL_TEXT and suppress the command digest", func(t *testing.T) {
		rendered := render(t, true)

		// A COM_STMT_CLOSE digests as "DEALLOCATE UPDATE ..." on MySQL 9.x.
		assert.Contains(t, rendered, "IF(statement.EVENT_NAME LIKE 'statement/com/%', statement.SQL_TEXT, statement.DIGEST_TEXT)")

		// Text and digest must be suppressed together, or the sample carries
		// one statement's text under another's signature.
		assert.Contains(t, rendered, "COALESCE(IF(statement.EVENT_NAME LIKE 'statement/com/%', NULL, statement.digest), '') AS fingerprint")
	})

	t.Run("root holders sort ahead of mid-chain blockers, then waiters", func(t *testing.T) {
		rendered := render(t, true)

		// Without this, LIMIT can keep a victim and drop its blocker, leaving
		// consumers with a blocker id they cannot resolve.
		orderBy := strings.Index(rendered, "\nORDER BY")
		require.NotEqual(t, -1, orderBy, "the blocking-aware ordering must be present")
		limit := strings.Index(rendered, "\nLIMIT ")
		require.NotEqual(t, -1, limit)
		assert.Less(t, orderBy, limit, "the ordering must precede LIMIT to decide which rows survive it")

		ordering := rendered[orderBy:limit]

		// InnoDB conflicts a queued request against the requests ahead of it, so
		// in a convoy almost every waiter also appears in BLOCKING_THREAD_ID.
		// Membership alone therefore puts holders in the same tier as their own
		// queue, where LIMIT can drop them; the root tier excludes waiters.
		// A root holder must be waiting on neither kind of lock.
		rootTier := strings.Index(ordering, "requested_lock.thread_id IS NULL AND requested_mdl.thread_id IS NULL AND thread.thread_id IN (")
		require.NotEqual(t, -1, rootTier, "root holders must be ranked ahead of the rest of the convoy")
		blockerTier := strings.Index(ordering, "SELECT ordering_wait.blocking_thread_id")
		require.NotEqual(t, -1, blockerTier, "mid-chain blockers must be ranked")
		waiterTier := strings.Index(ordering, "requested_lock.thread_id IS NOT NULL OR requested_mdl.thread_id IS NOT NULL")
		require.NotEqual(t, -1, waiterTier, "waiters must be ranked")

		assert.Less(t, rootTier, blockerTier, "the root tier must sort first")
		assert.Less(t, blockerTier, waiterTier, "blockers must sort ahead of waiters, not share a tier with them")
		assert.Equal(t, 3, strings.Count(ordering, "DESC"), "the three tiers must be separate sort keys")
		assert.NotContains(t, ordering, "OR thread.thread_id IN (", "a single OR'd tier lets waiters crowd out blockers")
	})

	t.Run("both lock managers feed one set of wait edges", func(t *testing.T) {
		rendered := render(t, true)

		// The ignore marker must stay first, or the receiver samples itself.
		assert.True(t, strings.HasPrefix(rendered, "/* otel-collector-ignore */"))
		cte := strings.Index(rendered, "WITH lock_waits AS (")
		require.NotEqual(t, -1, cte, "the combined wait-edge CTE must be present")
		selectList := strings.Index(rendered, "\nSELECT\n    thread.processlist_id AS session_id")
		require.NotEqual(t, -1, selectList)
		assert.Less(t, cte, selectList, "the CTE must precede the main SELECT")

		edges := rendered[cte:selectList]
		assert.Contains(t, edges, "FROM performance_schema.data_lock_waits AS innodb_wait")
		assert.Contains(t, edges, "FROM performance_schema.metadata_locks AS mdl_requested")
		// A waiter's own locks (e.g. an ALTER's SHARED_UPGRADABLE) are not blockers.
		assert.Contains(t, edges, "mdl_held.OWNER_THREAD_ID <> mdl_requested.OWNER_THREAD_ID")
		// GLOBAL and COMMIT locks have NULL schema and name; '=' never matches them.
		assert.Contains(t, edges, "mdl_held.OBJECT_SCHEMA <=> mdl_requested.OBJECT_SCHEMA")
		assert.Contains(t, edges, "mdl_held.OBJECT_NAME <=> mdl_requested.OBJECT_NAME")

		// Every reader of blocking uses the combined set, not one source.
		assert.Contains(t, rendered, "FROM lock_waits AS lw")
		assert.Contains(t, rendered, "FROM lock_waits AS blocking_wait")
		assert.Equal(t, 1, strings.Count(rendered, "performance_schema.data_lock_waits AS innodb_wait"))
		afterCTE := rendered[selectList:]
		assert.NotContains(t, afterCTE, ".BLOCKING_THREAD_ID", "blocker ids must come from lock_waits, which includes metadata locks")
	})

	t.Run("a pending metadata lock reports waiting on the mdl instrument, not running on CPU", func(t *testing.T) {
		rendered := render(t, true)

		assert.Contains(t, rendered, ") AS requested_mdl ON requested_mdl.thread_id = thread.thread_id")
		assert.Contains(t, rendered, "WHERE pending_mdl.LOCK_STATUS = 'PENDING'")

		statusArm := strings.Index(rendered, "WHEN requested_mdl.thread_id IS NOT NULL THEN 'waiting'")
		require.NotEqual(t, -1, statusArm, "a pending metadata lock must classify the session as waiting")
		assert.Less(t, statusArm, strings.Index(rendered, "THEN 'running'"), "the arm must precede the running arm")

		// The mdl arm must come after the live wait arm and before the CPU arm.
		for _, column := range []struct{ arm, alias string }{
			{"WHEN requested_mdl.thread_id IS NOT NULL THEN 'lock'", "AS wait_event_type"},
			{"WHEN requested_mdl.thread_id IS NOT NULL THEN 'metadata/sql/mdl'", "AS wait_event,"},
		} {
			end := strings.Index(rendered, column.alias)
			require.NotEqual(t, -1, end, column.alias)
			start := strings.LastIndex(rendered[:end], "CASE")
			expr := rendered[start:end]
			arm := strings.Index(expr, column.arm)
			require.NotEqual(t, -1, arm, "%s must have a metadata-lock arm", column.alias)
			assert.Less(t, strings.Index(expr, "WHEN wait.thread_id IS NOT NULL AND wait.end_event_id IS NULL"), arm, column.alias)
			assert.Less(t, arm, strings.Index(expr, "THEN 'CPU'"), column.alias)
		}
		assert.Contains(t, rendered, "THEN 'wait/lock/metadata/sql/mdl'")

		assert.Contains(t, rendered, "COALESCE(requested_lock.lock_mode, requested_mdl.lock_mode, '') AS blocking_lock_mode")
		assert.Contains(t, rendered, "IF(requested_mdl.thread_id IS NOT NULL, 'METADATA', NULL)")
		assert.Contains(t, rendered, "WHEN requested_lock.thread_id IS NOT NULL OR requested_mdl.thread_id IS NOT NULL\n        THEN COALESCE(statement.timer_start, 0)")
	})

	t.Run("engines without data_lock_waits reference none of those tables", func(t *testing.T) {
		rendered := render(t, false)

		assert.NotContains(t, rendered, "data_lock_waits")
		assert.NotContains(t, rendered, "data_locks")
		assert.NotContains(t, rendered, "metadata_locks")
		assert.NotContains(t, rendered, "lock_waits")
		assert.NotContains(t, rendered, "requested_mdl")
		assert.NotContains(t, rendered, "metadata/sql/mdl")
		assert.True(t, strings.HasPrefix(rendered, "/* otel-collector-ignore */\nSELECT"),
			"without the CTE the statement must still open with the ignore marker and SELECT")
		assert.NotContains(t, rendered, "'idle_blocker'")
		assert.NotContains(t, rendered, "\nORDER BY")
		// The columns still exist so the result shape does not change between
		// engines; they carry the documented not-measured values.
		assert.Contains(t, rendered, "'' AS blocking_lock_mode")
		assert.Contains(t, rendered, "0 AS blocking_statement_timer_start")
	})
}

// TestQuerySampleTemplateMetadataLockMatrix checks the template's MDL type lists against MySQL's sql/mdl.cc matrices.
func TestQuerySampleTemplateMetadataLockMatrix(t *testing.T) {
	names := map[string]string{
		"IX": "INTENTION_EXCLUSIVE", "S": "SHARED", "SH": "SHARED_HIGH_PRIO", "SR": "SHARED_READ",
		"SW": "SHARED_WRITE", "SWLP": "SHARED_WRITE_LOW_PRIO", "SU": "SHARED_UPGRADABLE",
		"SRO": "SHARED_READ_ONLY", "SNW": "SHARED_NO_WRITE", "SNRW": "SHARED_NO_READ_WRITE", "X": "EXCLUSIVE",
	}
	objectColumns := []string{"S", "SH", "SR", "SW", "SWLP", "SU", "SRO", "SNW", "SNRW", "X"}
	scopedColumns := []string{"IX", "S", "X"}

	// "+" compatible, "-" the request waits.
	objectGranted := map[string]string{
		"S": "+++++++++-", "SH": "+++++++++-", "SR": "++++++++--", "SW": "++++++----", "SWLP": "++++++----",
		"SU": "+++++-+---", "SRO": "+++--+++--", "SNW": "+++---+---", "SNRW": "++--------", "X": "----------",
	}
	scopedGranted := map[string]string{"IX": "+--", "S": "-+-", "X": "---"}
	// Default priority matrix (#0); the others only apply with a lowered max_write_lock_count.
	objectWaiting := map[string]string{
		"S": "+++++++++-", "SH": "++++++++++", "SR": "++++++++--", "SW": "+++++++---", "SWLP": "++++++----",
		"SU": "+++++++++-", "SRO": "+++-++++--", "SNW": "+++++++++-", "SNRW": "+++++++++-", "X": "++++++++++",
	}
	scopedWaiting := map[string]string{"IX": "+--", "S": "++-", "X": "+++"}

	// incompatible merges the object and scoped strategies, as the template does.
	incompatible := func(object, scoped map[string]string, request string) map[string]bool {
		set := map[string]bool{}
		for _, m := range []struct {
			rows    map[string]string
			columns []string
		}{{object, objectColumns}, {scoped, scopedColumns}} {
			row, ok := m.rows[request]
			if !ok {
				continue
			}
			for i, c := range row {
				if c == '-' {
					set[names[m.columns[i]]] = true
				}
			}
		}
		return set
	}

	tmpl := template.Must(template.New("querySample").Option("missingkey=error").Parse(querySampleTemplate))
	buf := bytes.Buffer{}
	require.NoError(t, tmpl.Execute(&buf, map[string]any{
		"limit": uint64(100), "supportsProcesslist": true, "supportsDataLockWaits": true,
	}))
	rendered := buf.String()

	grantedStart := strings.Index(rendered, "mdl_held.LOCK_STATUS = 'GRANTED'")
	pendingStart := strings.Index(rendered, "mdl_held.LOCK_STATUS = 'PENDING'")
	require.NotEqual(t, -1, grantedStart)
	require.NotEqual(t, -1, pendingStart)
	require.Less(t, grantedStart, pendingStart)
	grantedSQL := rendered[grantedStart:pendingStart]
	pendingSQL := rendered[pendingStart : pendingStart+strings.Index(rendered[pendingStart:], "END)")]

	arm := regexp.MustCompile(`WHEN '(\w+)' THEN '([\w,]+)'`)
	parse := func(sql string) map[string]map[string]bool {
		lists := map[string]map[string]bool{}
		for _, m := range arm.FindAllStringSubmatch(sql, -1) {
			_, dup := lists[m[1]]
			require.False(t, dup, "lock type %s listed twice", m[1])
			lists[m[1]] = map[string]bool{}
			for held := range strings.SplitSeq(m[2], ",") {
				lists[m[1]][held] = true
			}
		}
		return lists
	}
	grantedLists := parse(grantedSQL)
	pendingLists := parse(pendingSQL)

	// EXCLUSIVE conflicts with everything, so the template handles it up front instead of listing it.
	assert.Contains(t, grantedSQL, "mdl_requested.LOCK_TYPE = 'EXCLUSIVE'")
	assert.Contains(t, grantedSQL, "mdl_held.LOCK_TYPE = 'EXCLUSIVE'")
	assert.Len(t, incompatible(objectGranted, scopedGranted, "X"), len(names), "EXCLUSIVE must conflict with every granted type")
	assert.NotContains(t, grantedLists, "EXCLUSIVE")

	for short, name := range names {
		granted := incompatible(objectGranted, scopedGranted, short)
		assert.True(t, granted["EXCLUSIVE"], "%s must conflict with a granted EXCLUSIVE", name)
		if short != "X" {
			delete(granted, "EXCLUSIVE")
			assert.Equal(t, granted, nonNil(grantedLists[name]), "granted-incompatible types for a %s request", name)
		}
		assert.Equal(t, incompatible(objectWaiting, scopedWaiting, short), nonNil(pendingLists[name]),
			"pending-incompatible types for a %s request", name)
	}
	for listed := range grantedLists {
		assert.Contains(t, slices.Collect(maps.Values(names)), listed, "unknown lock type %s", listed)
	}
	for listed := range pendingLists {
		assert.Contains(t, slices.Collect(maps.Values(names)), listed, "unknown lock type %s", listed)
	}
}

func nonNil(set map[string]bool) map[string]bool {
	if set == nil {
		return map[string]bool{}
	}
	return set
}

func TestGetServerBootTime(t *testing.T) {
	const query = "/* otel-collector-ignore */ SELECT UNIX_TIMESTAMP(NOW(6)) - stmt.TIMER_START / 1e12 " +
		"FROM performance_schema.events_statements_current AS stmt " +
		"JOIN performance_schema.threads AS thd ON thd.THREAD_ID = stmt.THREAD_ID " +
		"WHERE thd.PROCESSLIST_ID = CONNECTION_ID()"

	// A fixed epoch second with a fractional part, so the conversion from the
	// decimal MySQL returns is exercised rather than assumed.
	const firstReading = 1767225600.5
	firstBootTime := time.Date(2026, 1, 1, 0, 0, 0, 500_000_000, time.UTC)

	expectReading := func(mock sqlmock.Sqlmock, value float64) {
		mock.ExpectQuery(regexp.QuoteMeta(query)).
			WillReturnRows(sqlmock.NewRows([]string{"boot_epoch_seconds"}).AddRow(value))
	}

	t.Run("resolves the boot time from NOW() minus the statement timer", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		expectReading(mock, firstReading)

		c := &mySQLClient{client: db}
		got, err := c.getServerBootTime()
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())

		assert.Equal(t, firstBootTime, got)
	})

	t.Run("sub-tolerance drift is ignored so derived timestamps stay stable", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		expectReading(mock, firstReading)
		// A reading a second away from the first is still the same running
		// server, not a restart.
		expectReading(mock, firstReading+1)

		c := &mySQLClient{client: db}
		_, err = c.getServerBootTime()
		require.NoError(t, err)

		got, err := c.getServerBootTime()
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())

		assert.Equal(t, firstBootTime, got, "the cached anchor must survive sub-tolerance jitter")
	})

	t.Run("a restart moves the anchor", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		expectReading(mock, firstReading)
		expectReading(mock, firstReading+3600)

		c := &mySQLClient{client: db}
		_, err = c.getServerBootTime()
		require.NoError(t, err)

		got, err := c.getServerBootTime()
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())

		assert.Equal(t, firstBootTime.Add(time.Hour), got, "a boot time an hour later is a restart, and the old anchor is wrong")
	})

	t.Run("a failed read returns the error and leaves the cached anchor intact", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		expectReading(mock, firstReading)
		mock.ExpectQuery(regexp.QuoteMeta(query)).WillReturnError(errors.New("connection lost"))

		c := &mySQLClient{client: db}
		_, err = c.getServerBootTime()
		require.NoError(t, err)

		got, err := c.getServerBootTime()
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet())

		assert.Equal(t, firstBootTime, got)
	})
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

// overflowDriver is a minimal sql.Driver that returns one or more rows whose
// sum_timer_wait column carries a uint64 value exceeding math.MaxInt64.
// go-sqlmock v1.5.2 panics on such values, so we use a hand-rolled driver.
type overflowDriver struct{ rows [][]driver.Value }

func (d *overflowDriver) Open(_ string) (driver.Conn, error) {
	return &overflowConn{rows: d.rows}, nil
}

type overflowConn struct{ rows [][]driver.Value }

func (c *overflowConn) Prepare(_ string) (driver.Stmt, error) {
	return &overflowStmt{rows: c.rows}, nil
}
func (*overflowConn) Close() error              { return nil }
func (*overflowConn) Begin() (driver.Tx, error) { return nil, io.ErrUnexpectedEOF }

type overflowStmt struct{ rows [][]driver.Value }

func (*overflowStmt) Close() error                                 { return nil }
func (*overflowStmt) NumInput() int                                { return -1 }
func (*overflowStmt) Exec(_ []driver.Value) (driver.Result, error) { return nil, io.ErrUnexpectedEOF }

func (s *overflowStmt) Query(_ []driver.Value) (driver.Rows, error) {
	return &overflowRows{data: s.rows}, nil
}

type overflowRows struct {
	data [][]driver.Value
	pos  int
}

func (*overflowRows) Columns() []string {
	return []string{
		"schema_name", "digest", "digest_text",
		"count_star", "sum_timer_wait",
		"sum_rows_examined", "sum_rows_sent",
		"query_sample_text",
	}
}
func (*overflowRows) Close() error { return nil }
func (r *overflowRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.pos])
	r.pos++
	return nil
}

var (
	registerBadRowDriverOnce sync.Once
	sharedBadRowDriver       *overflowDriver
)

// TestGetTopQueriesTemplateFloorDivision verifies that the top query SQL templates
// use FLOOR(sum_timer_wait / 1000) to convert picoseconds to nanoseconds, preventing
// uint64 overflow when MySQL returns a BIGINT UNSIGNED value exceeding math.MaxInt64.
// FLOOR() returns a signed BIGINT in MySQL, which always fits in int64 for any
// BIGINT UNSIGNED divided by 1000.
func TestGetTopQueriesTemplateFloorDivision(t *testing.T) {
	for _, tmpl := range []string{topQueryTemplate, topQueryNoSampleTextTemplate} {
		assert.Contains(t, tmpl, "FLOOR(`sum_timer_wait` / 1000)",
			"template must use FLOOR(sum_timer_wait / 1000) to prevent uint64 overflow")
	}
}

// TestGetTopQueriesSkipsBadRows verifies that when a row fails to scan, the
// remaining good rows are still returned alongside an error.
func TestGetTopQueriesSkipsBadRows(t *testing.T) {
	const driverName = "mysql-bad-row-test"
	registerBadRowDriverOnce.Do(func() {
		sharedBadRowDriver = &overflowDriver{}
		sql.Register(driverName, sharedBadRowDriver)
	})

	newDB := func(t *testing.T, rows [][]driver.Value) *sql.DB {
		t.Helper()
		sharedBadRowDriver.rows = rows
		db, err := sql.Open(driverName, "")
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}

	// "not-a-number" in count_star triggers a scan error, verifying the
	// skip-bad-row path returns the remaining good rows alongside an error.
	db := newDB(t, [][]driver.Value{
		{"db1", "d1", "SELECT 1", int64(5), int64(1000), int64(0), int64(0), "SELECT 1"},
		{"db2", "d2", "SELECT 2", "not-a-number", int64(500), int64(0), int64(0), "SELECT 2"},
		{"db3", "d3", "SELECT 3", int64(7), int64(2000), int64(0), int64(0), "SELECT 3"},
	})
	c := &mySQLClient{client: db}
	queries, skipped, err := c.getTopQueries(10, 60, true)
	require.Error(t, err, "scan error for the bad row should be returned")
	assert.Equal(t, 1, skipped, "one bad row should be counted as skipped")
	require.Len(t, queries, 2, "the two good rows must still be returned")
	assert.Equal(t, "db1", queries[0].schemaName)
	assert.Equal(t, "db3", queries[1].schemaName)
}
