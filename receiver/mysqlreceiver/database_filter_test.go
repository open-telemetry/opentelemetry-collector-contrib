// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver

import (
	"database/sql/driver"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver/internal/metadata"
)

func TestDatabaseFilterAllows(t *testing.T) {
	tests := []struct {
		name     string
		include  []string
		exclude  []string
		allowed  []string
		rejected []string
	}{
		{
			name:    "no filter allows every database",
			allowed: []string{"mysql", "sales", ""},
		},
		{
			name:     "include keeps only the listed databases",
			include:  []string{"sales", "hr"},
			allowed:  []string{"sales", "hr"},
			rejected: []string{"mysql", ""},
		},
		{
			name:     "exclude drops the listed databases",
			exclude:  []string{"sys"},
			allowed:  []string{"mysql", "sales", ""},
			rejected: []string{"sys"},
		},
		{
			name:     "exclude wins over include",
			include:  []string{"sales", "hr"},
			exclude:  []string{"hr"},
			allowed:  []string{"sales"},
			rejected: []string{"hr", "mysql"},
		},
		{
			name:     "names match case-insensitively",
			include:  []string{"Sales"},
			exclude:  []string{"HR"},
			allowed:  []string{"sales", "SALES"},
			rejected: []string{"hr"},
		},
		{
			name:     "trailing star matches a prefix",
			include:  []string{"sales*"},
			allowed:  []string{"sales", "sales_eu", "SalesUS"},
			rejected: []string{"presales", "sale", ""},
		},
		{
			name:     "leading star matches a suffix",
			include:  []string{"*sales"},
			allowed:  []string{"sales", "presales", "EU-Sales"},
			rejected: []string{"sales_eu", "sale"},
		},
		{
			name:     "stars on both sides match a substring",
			include:  []string{"*sales*"},
			allowed:  []string{"sales", "presales", "sales_eu", "eu_sales_2"},
			rejected: []string{"sale", "s_ales"},
		},
		{
			name:     "question mark matches exactly one character",
			include:  []string{"sales_??"},
			allowed:  []string{"sales_eu", "sales_US", "sales_%\\", "sales_éü"},
			rejected: []string{"sales_e", "sales_eur", "sales-eu", "salesxeu"},
		},
		{
			name:    "star alone matches every database",
			include: []string{"*"},
			allowed: []string{"mysql", "sales", ""},
		},
		{
			name:     "underscore matches only itself",
			include:  []string{"sales_eu"},
			allowed:  []string{"sales_eu", "SALES_EU"},
			rejected: []string{"salesxeu", "sales_euro"},
		},
		{
			name:     "percent matches only itself",
			include:  []string{"100%"},
			allowed:  []string{"100%"},
			rejected: []string{"100", "1000", "100%x"},
		},
		{
			name:     "backslash matches only itself",
			include:  []string{`a\b*`},
			allowed:  []string{`a\b`, `a\bc`},
			rejected: []string{"ab", `a\\b`},
		},
		{
			name:     "regular expression characters match only themselves",
			include:  []string{"a.b+(c)[d]"},
			allowed:  []string{"a.b+(c)[d]"},
			rejected: []string{"axbb(c)d", "a.bb(c)[d]"},
		},
		{
			name:     "accents are not ignored",
			include:  []string{"café"},
			allowed:  []string{"café", "CAFÉ"},
			rejected: []string{"cafe"},
		},
		{
			name:     "exclude wins over include with patterns",
			include:  []string{"sales*", "hr"},
			exclude:  []string{"*_test", "sales_??"},
			allowed:  []string{"sales", "sales_prod", "hr"},
			rejected: []string{"sales_test", "sales_eu", "hr_test", "mysql"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := newDatabaseFilter(&Config{Databases: tt.include, ExcludeDatabases: tt.exclude})
			for _, db := range tt.allowed {
				assert.True(t, filter.allows(db), "database %q should be allowed", db)
			}
			for _, db := range tt.rejected {
				assert.False(t, filter.allows(db), "database %q should be rejected", db)
			}
		})
	}
}

// TestDatabaseFilterAllowsWithoutFilter checks that the metric rows of a
// receiver without a filter cost no allocation.
func TestDatabaseFilterAllowsWithoutFilter(t *testing.T) {
	filter := newDatabaseFilter(&Config{})
	assert.Zero(t, testing.AllocsPerRun(100, func() { assert.True(t, filter.allows("Sales_EU")) }))
}

func TestLikePattern(t *testing.T) {
	tests := map[string]string{
		"sales":    "sales",
		"Sales*":   "sales%",
		"*sales*":  "%sales%",
		"sales_??": `sales\___`,
		"100%":     `100\%`,
		`a\b`:      `a\\b`,
		`*\?_%*`:   `%\\_\_\%%`,
	}
	for pattern, expected := range tests {
		assert.Equal(t, expected, likePattern(pattern), "pattern %q", pattern)
	}
}

// likeMatches evaluates a LIKE pattern declared with ESCAPE '\', as MySQL does
// under a binary collation: % and _ are the only wildcards and _ matches one
// character, not one byte.
func likeMatches(t *testing.T, pattern, name string) bool {
	p, s := []rune(pattern), []rune(name)
	if len(p) == 0 {
		return len(s) == 0
	}
	switch p[0] {
	case '%':
		for i := 0; i <= len(s); i++ {
			if likeMatches(t, string(p[1:]), string(s[i:])) {
				return true
			}
		}
		return false
	case '_':
		return len(s) > 0 && likeMatches(t, string(p[1:]), string(s[1:]))
	case '\\':
		require.Greater(t, len(p), 1, "LIKE pattern %q ends with the escape character", pattern)
		p = p[1:]
	}
	return len(s) > 0 && s[0] == p[0] && likeMatches(t, string(p[1:]), string(s[1:]))
}

// TestDatabaseFilterAgreesWithLike checks that the rows filtered in Go and the
// rows filtered by the LIKE conditions of the queries agree on every name.
func TestDatabaseFilterAgreesWithLike(t *testing.T) {
	patterns := []string{
		"sales", "Sales*", "*sales", "*sales*", "sales_??", "?", "*", "100%", "[ab]db",
		`a\b`, `a\*`, "a.b", "a*b*c", "%", "_", `\`, "*_*", "x?y", "café", "caf?",
		"istanbul", "sales", "σ",
	}
	names := []string{
		"", "sales", "SALES", "presales", "sales_eu", "sales_e", "salesxeu", "sales_eur", "s",
		"100%", "1000", "[ab]db", "adb", `a\b`, `a\bc`, "ab", "a.b", "axb", "abc", "aXbYc",
		"%", "_", `\`, "x_y", "xy", "x%y", "mysql", "café", "CAFÉ", "cafe",
		"İstanbul", "ſales", "ς", "Σ",
	}
	for _, pattern := range patterns {
		filter := newDatabaseFilter(&Config{Databases: []string{pattern}})
		args := filter.args()
		if !strings.ContainsAny(pattern, "*?") {
			// A name without wildcards is compared with IN, which is equality
			// of the lowercased names.
			require.Equal(t, []any{strings.ToLower(pattern)}, args)
			for _, name := range names {
				// Lowercasing, not case folding: the SQL compares LOWER(name).
				lowered, want := strings.ToLower(name), strings.ToLower(pattern)
				assert.Equal(t, lowered == want, filter.allows(name),
					"name %q, database %q", pattern, name)
			}
			continue
		}
		require.Equal(t, []any{likePattern(pattern), likeEscape}, args)
		for _, name := range names {
			assert.Equal(t, likeMatches(t, args[0].(string), strings.ToLower(name)), filter.allows(name),
				"pattern %q (LIKE %q), database %q", pattern, args[0], name)
		}
	}
}

// TestDatabaseFilterTrailingSpaces checks that names ending in a space match as
// the server compares them: = and IN ignore trailing spaces under the PAD SPACE
// binary collation the queries use, and LIKE does not.
func TestDatabaseFilterTrailingSpaces(t *testing.T) {
	literal := newDatabaseFilter(&Config{Databases: []string{"sales ", "hr"}})
	for _, name := range []string{"sales", "sales ", "SALES  ", "hr", "hr "} {
		assert.True(t, literal.allows(name), "database %q", name)
	}
	for _, name := range []string{" sales", "sale", ""} {
		assert.False(t, literal.allows(name), "database %q", name)
	}
	assert.False(t, newDatabaseFilter(&Config{ExcludeDatabases: []string{"sales"}}).allows("sales  "))

	pattern := newDatabaseFilter(&Config{Databases: []string{"sales *", "hr?"}})
	assert.True(t, pattern.allows("sales eu"))
	assert.False(t, pattern.allows("sales"), "LIKE keeps trailing spaces significant")
	assert.True(t, pattern.allows("hr "))
	assert.False(t, pattern.allows("hr"))
}

func TestDatabaseFilterCondition(t *testing.T) {
	const name = "LOWER(CONVERT(COALESCE(t.db, '') USING utf8mb4)) COLLATE utf8mb4_bin"
	tests := []struct {
		name      string
		filter    databaseFilter
		condition string
		args      []any
	}{
		{
			name: "no filter",
		},
		{
			name:      "exact names only: include",
			filter:    newDatabaseFilter(&Config{Databases: []string{"Sales", "hr"}}),
			condition: name + " IN (?, ?)",
			args:      []any{"sales", "hr"},
		},
		{
			name:      "exact names only: exclude",
			filter:    newDatabaseFilter(&Config{ExcludeDatabases: []string{"sys"}}),
			condition: name + " NOT IN (?)",
			args:      []any{"sys"},
		},
		{
			name:      "exact names only: include and exclude",
			filter:    newDatabaseFilter(&Config{Databases: []string{"sales"}, ExcludeDatabases: []string{"it's", "hr"}}),
			condition: name + " IN (?) AND " + name + " NOT IN (?, ?)",
			args:      []any{"sales", "it's", "hr"},
		},
		{
			name:      "patterns only: include",
			filter:    newDatabaseFilter(&Config{Databases: []string{"Sales*", "h?"}}),
			condition: "(" + name + " LIKE ? ESCAPE ? OR " + name + " LIKE ? ESCAPE ?)",
			args:      []any{"sales%", `\`, "h_", `\`},
		},
		{
			name:      "patterns only: include and exclude",
			filter:    newDatabaseFilter(&Config{Databases: []string{"Sales*"}, ExcludeDatabases: []string{"it's_?", "*_test"}}),
			condition: "(" + name + " LIKE ? ESCAPE ?) AND NOT (" + name + " LIKE ? ESCAPE ? OR " + name + " LIKE ? ESCAPE ?)",
			args:      []any{"sales%", `\`, `it's\__`, `\`, `%\_test`, `\`},
		},
		{
			// The names come first, then the pattern and escape pairs, for each of
			// the settings in turn.
			name:   "exact names and patterns",
			filter: newDatabaseFilter(&Config{Databases: []string{"Sales*", "hr", "it"}, ExcludeDatabases: []string{"*_test", "sys", "mysql*", "x"}}),
			condition: "(" + name + " IN (?, ?) OR " + name + " LIKE ? ESCAPE ?)" +
				" AND " + name + " NOT IN (?, ?)" +
				" AND NOT (" + name + " LIKE ? ESCAPE ? OR " + name + " LIKE ? ESCAPE ?)",
			args: []any{"hr", "it", "sales%", `\`, "sys", "x", `%\_test`, `\`, "mysql%", `\`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.condition, tt.filter.condition("t.db"))
			if tt.args == nil {
				assert.Empty(t, tt.filter.args())
			} else {
				assert.Equal(t, tt.args, tt.filter.args())
			}
		})
	}
}

// capturingMock returns a client whose queries are recorded in query and
// answered with an empty result, after checking that they were given args.
func capturingMock(t *testing.T, filter databaseFilter, conditions int, query *string) *mySQLClient {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, actual string) error {
		*query = actual
		return nil
	})))
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, mock.ExpectationsWereMet())
		db.Close()
	})
	// Each condition the query holds binds its own copy of the arguments.
	var args []driver.Value
	for range conditions {
		for _, arg := range filter.args() {
			args = append(args, arg)
		}
	}
	mock.ExpectQuery("").WithArgs(args...).WillReturnRows(sqlmock.NewRows(nil))
	return newMySQLClientFromDB(db, StatementEventsConfig{DigestTextLimit: 120, Limit: 250, TimeLimit: time.Hour}, filter)
}

// queryPlaceholders counts the parameter placeholders of query, which the server
// does not look for in the -- comments of a template.
func queryPlaceholders(query string) int {
	count := 0
	for line := range strings.SplitSeq(query, "\n") {
		code, _, _ := strings.Cut(line, "--")
		count += strings.Count(code, "?")
	}
	return count
}

func TestDatabaseFilteredQueries(t *testing.T) {
	// Exact and pattern names in both settings: the arguments of each query are
	// the names, then the pattern and escape pairs, of each setting in turn.
	filter := newDatabaseFilter(&Config{Databases: []string{"sales*", "hr"}, ExcludeDatabases: []string{"sales_test", "*_old"}})
	tests := []struct {
		name       string
		expression string
		run        func(*mySQLClient) error
		// conditions is how many database filter conditions the query holds.
		conditions int
		// before is the text the condition must directly follow, and after the
		// text that must directly follow it.
		before, after string
	}{
		{
			name:       "top queries",
			expression: "`schema_name`",
			run: func(c *mySQLClient) error {
				_, _, err := c.getTopQueries(10, 60, true)
				return err
			},
			conditions: 1,
			before:     "OR `digest_text` IS NULL)\n    AND ",
			after:      "\nORDER BY `count_star` DESC\nLIMIT 10",
		},
		{
			name:       "top queries without sample text",
			expression: "`schema_name`",
			run: func(c *mySQLClient) error {
				_, _, err := c.getTopQueries(10, 60, false)
				return err
			},
			conditions: 1,
			before:     "OR `digest_text` IS NULL)\n    AND ",
			after:      "\nORDER BY `count_star` DESC\nLIMIT 10",
		},
		{
			name:       "query samples without lock waits",
			expression: "thread.processlist_db",
			run: func(c *mySQLClient) error {
				_, err := c.getQuerySamples(20, true, false)
				return err
			},
			conditions: 1,
			before:     "AND (\n        (",
			after:      ")\n    )\nLIMIT 20",
		},
		{
			name:       "statement events",
			expression: "SCHEMA_NAME",
			run: func(c *mySQLClient) error {
				_, err := c.getStatementEventsStats()
				return err
			},
			conditions: 1,
			before:     "INTERVAL 3600 SECOND) AND ",
			after:      " ORDER BY SUM_TIMER_WAIT DESC LIMIT 250",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var query string
			require.NoError(t, tt.run(capturingMock(t, filter, tt.conditions, &query)))
			assert.Contains(t, query, tt.before+filter.condition(tt.expression)+tt.after)
			assert.Equal(t, tt.conditions*len(filter.args()), queryPlaceholders(query), "one placeholder per bound argument")

			var unfiltered string
			require.NoError(t, tt.run(capturingMock(t, databaseFilter{}, 0, &unfiltered)))
			assert.NotContains(t, unfiltered, "LIKE ? ESCAPE ?")
			assert.Zero(t, queryPlaceholders(unfiltered))
		})
	}
}

// TestDatabaseFilteredQuerySamplesWithLockWaits checks that every blocker up the
// chain of lock waits from a thread of an allowed database is sampled, whatever
// its own database, that the chain is followed a bounded number of levels, and
// that the two conditions this takes bind their arguments in order. Which
// threads the chain reaches is checked against a server by
// TestIntegrationDatabaseFilterKeepsBlockerChains.
func TestDatabaseFilteredQuerySamplesWithLockWaits(t *testing.T) {
	filter := newDatabaseFilter(&Config{Databases: []string{"sales*", "hr"}, ExcludeDatabases: []string{"sales_test", "*_old"}})
	var query string
	require.NoError(t, func() error {
		_, err := capturingMock(t, filter, 2, &query).getQuerySamples(20, true, true)
		return err
	}())

	own, waiter := filter.condition("thread.processlist_db"), filter.condition("waiter.processlist_db")
	assert.Contains(t, query, "AND (\n        ("+own+")\n        OR thread.thread_id IN (\n"+
		"            WITH RECURSIVE blocker_chain (thread_id, depth) AS (\n"+
		"                SELECT filtered_wait.BLOCKING_THREAD_ID, 1\n"+
		"                FROM performance_schema.data_lock_waits AS filtered_wait\n"+
		"                JOIN performance_schema.threads AS waiter ON waiter.THREAD_ID = filtered_wait.REQUESTING_THREAD_ID\n"+
		"                WHERE "+waiter+"\n"+
		"                UNION\n"+
		"                SELECT chain_wait.BLOCKING_THREAD_ID, blocker_chain.depth + 1\n"+
		"                FROM blocker_chain\n"+
		"                JOIN performance_schema.data_lock_waits AS chain_wait ON chain_wait.REQUESTING_THREAD_ID = blocker_chain.thread_id\n"+
		"                WHERE blocker_chain.depth < 10\n"+
		"            )\n"+
		"            SELECT blocker_chain.thread_id FROM blocker_chain\n"+
		"        )\n    )\n")
	assert.Equal(t, 2*len(filter.args()), queryPlaceholders(query))

	// Without a filter every thread is sampled anyway, so there is no chain to
	// follow, and the query is the one the receiver runs without the setting.
	var unfiltered string
	require.NoError(t, func() error {
		_, err := capturingMock(t, databaseFilter{}, 0, &unfiltered).getQuerySamples(20, true, true)
		return err
	}())
	assert.NotContains(t, unfiltered, "blocker_chain")
	assert.NotContains(t, unfiltered, "filtered_wait")
	assert.Zero(t, queryPlaceholders(unfiltered))
}

// schemaRowsClient answers the queries of the table and index metrics with a
// row for each of schemas.
type schemaRowsClient struct {
	mockClient
	schemas []string
}

func (c *schemaRowsClient) getTableStats() ([]tableStats, error) {
	var stats []tableStats
	for _, schema := range c.schemas {
		stats = append(stats, tableStats{schema: schema, name: "t", rows: 1})
	}
	return stats, nil
}

func (c *schemaRowsClient) getAutoIncrementStats() ([]autoIncrementStats, error) {
	var stats []autoIncrementStats
	for _, schema := range c.schemas {
		stats = append(stats, autoIncrementStats{schema: schema, table: "t", column: "id", currentValue: 1, maxValue: 2, utilizationRatio: 0.5})
	}
	return stats, nil
}

func (c *schemaRowsClient) getTableIoWaitsStats() ([]tableIoWaitsStats, error) {
	var stats []tableIoWaitsStats
	for _, schema := range c.schemas {
		stats = append(stats, tableIoWaitsStats{ioWaitsStats{schema: schema, name: "t", countFetch: 1}})
	}
	return stats, nil
}

func (c *schemaRowsClient) getIndexIoWaitsStats() ([]indexIoWaitsStats, error) {
	var stats []indexIoWaitsStats
	for _, schema := range c.schemas {
		stats = append(stats, indexIoWaitsStats{ioWaitsStats{schema: schema, name: "t", countFetch: 1}, "PRIMARY"})
	}
	return stats, nil
}

func (c *schemaRowsClient) getTableLockWaitEventStats() ([]tableLockWaitEventStats, error) {
	var stats []tableLockWaitEventStats
	for _, schema := range c.schemas {
		stats = append(stats, tableLockWaitEventStats{schema: schema, name: "t", countReadNormal: 1})
	}
	return stats, nil
}

// schemaMetrics returns, for each metric with a schema attribute, the sorted
// distinct schemas it reports, and the names of the other metrics.
func schemaMetrics(md pmetric.Metrics) (map[string][]string, []string) {
	schemas := map[string][]string{}
	var others []string
	ms := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := 0; i < ms.Len(); i++ {
		m := ms.At(i)
		var dps pmetric.NumberDataPointSlice
		switch m.Type() {
		case pmetric.MetricTypeGauge:
			dps = m.Gauge().DataPoints()
		case pmetric.MetricTypeSum:
			dps = m.Sum().DataPoints()
		default:
			continue
		}
		for j := 0; j < dps.Len(); j++ {
			schema, ok := dps.At(j).Attributes().Get("schema")
			if !ok {
				others = append(others, m.Name())
				break
			}
			if !slices.Contains(schemas[m.Name()], schema.Str()) {
				schemas[m.Name()] = append(schemas[m.Name()], schema.Str())
			}
		}
		slices.Sort(schemas[m.Name()])
	}
	return schemas, others
}

func TestDatabaseFilterMetrics(t *testing.T) {
	filteredMetrics := []string{
		"mysql.index.io.wait.count",
		"mysql.index.io.wait.time",
		"mysql.table.auto_increment.limit",
		"mysql.table.auto_increment.usage",
		"mysql.table.auto_increment.utilization",
		"mysql.table.average_row_length",
		"mysql.table.io.wait.count",
		"mysql.table.io.wait.time",
		"mysql.table.lock_wait.read.count",
		"mysql.table.lock_wait.read.time",
		"mysql.table.lock_wait.write.count",
		"mysql.table.lock_wait.write.time",
		"mysql.table.rows",
		"mysql.table.size",
	}
	tests := []struct {
		name     string
		include  []string
		exclude  []string
		expected []string
	}{
		{
			name:     "no filter",
			expected: []string{"Sales_EU", "hr", "sales_test", "sys"},
		},
		{
			name:     "include and exclude",
			include:  []string{"sales*", "HR"},
			exclude:  []string{"*_test"},
			expected: []string{"Sales_EU", "hr"},
		},
		{
			name:     "exclude only",
			exclude:  []string{"s?s"},
			expected: []string{"Sales_EU", "hr", "sales_test"},
		},
		{
			name:    "nothing allowed",
			include: []string{"no_such_database"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Username = "otel"
			cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
			cfg.Databases = tt.include
			cfg.ExcludeDatabases = tt.exclude
			cfg.MetricsBuilderConfig.Metrics.MysqlTableRows.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableAverageRowLength.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableSize.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableAutoIncrementLimit.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableAutoIncrementUsage.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableAutoIncrementUtilization.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitReadCount.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitReadTime.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitWriteCount.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.MysqlTableLockWaitWriteTime.Enabled = true

			scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](0, 0))
			require.NoError(t, err)
			scraper.sqlclient = &schemaRowsClient{
				mockClient: mockClient{
					globalStatsFile: "global_stats",
					innodbStatsFile: "innodb_stats",
				},
				schemas: []string{"Sales_EU", "hr", "sales_test", "sys"},
			}

			md, err := scraper.scrape(t.Context())
			require.NoError(t, err)
			schemas, others := schemaMetrics(md)
			for _, metric := range filteredMetrics {
				assert.Equal(t, tt.expected, schemas[metric], "metric %s", metric)
			}
			assert.Len(t, schemas, len(filteredMetrics)*min(1, len(tt.expected)), "only the table and index metrics carry a schema")
			assert.Contains(t, others, "mysql.buffer_pool.pages", "instance metrics are reported whatever the filter")
		})
	}
}

// blockerSamplesClient answers the query samples query with the rows of samples.
type blockerSamplesClient struct {
	mockClient
	samples []querySample
}

func (c *blockerSamplesClient) getQuerySamples(uint64, bool, bool) ([]querySample, error) {
	return c.samples, nil
}

// TestDatabaseFilterDoesNotExplainBlockers checks that a session of a database
// the filter leaves out, which the query samples query returns only because it
// blocks a session of an allowed database, is reported with its statement, but
// that its statement is not explained.
func TestDatabaseFilterDoesNotExplainBlockers(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.AddrConfig = confignet.AddrConfig{Endpoint: "localhost:3306"}
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled = true
	cfg.ExcludeDatabases = []string{"secret*"}

	scraper, err := newMySQLScraper(receivertest.NewNopSettings(metadata.Type), cfg, nil, newCache[int64](100), newTTLCache[string](100, 0))
	require.NoError(t, err)
	client := &blockerSamplesClient{samples: []querySample{
		{
			sessionID: 1, threadID: 11, processlistUser: "app", processlistDB: "app", processlistCommand: "Query",
			digestText: "UPDATE secret_db.t SET v = v + 1 WHERE id = 1", sqlText: "UPDATE secret_db.t SET v = v + 1 WHERE id = 1",
			digest: "waiterdigest", sessionStatus: "waiting", blockerDetails: `[{"thread_id":22,"session_id":2}]`,
		},
		{
			sessionID: 2, threadID: 22, processlistUser: "batch", processlistHost: "10.0.0.2:5000", processlistDB: "secret_db", processlistCommand: "Sleep",
			digestText: "UPDATE t SET v = v + 1 WHERE id = 1", sqlText: "UPDATE t SET v = v + 1 WHERE id = 1",
			digest: "idledigest", sessionStatus: sessionStatusIdleBlocker, blockerDetails: "[]",
		},
		{
			sessionID: 3, threadID: 33, processlistUser: "batch", processlistDB: "Secret_DB", processlistCommand: "Query",
			digestText: "SELECT SLEEP(60)", sqlText: "SELECT SLEEP(60)",
			digest: "runningdigest", sessionStatus: "waiting", blockerDetails: "[]",
		},
	}}
	scraper.sqlclient = client

	logs, err := scraper.scrapeQuerySampleFunc(t.Context())
	require.NoError(t, err)

	samples := map[int64]pcommon.Map{}
	var planNamespaces []string
	records := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	for i := 0; i < records.Len(); i++ {
		attrs := records.At(i).Attributes()
		switch records.At(i).EventName() {
		case "db.server.query_sample":
			id, ok := attrs.Get("mysql.session.id")
			require.True(t, ok)
			samples[id.Int()] = attrs
		case "db.server.query_plan":
			namespace, _ := attrs.Get("db.namespace")
			planNamespaces = append(planNamespaces, namespace.Str())
		}
	}
	require.Len(t, samples, 3, "the blockers are reported, idle or not, so the waiter's blocker resolves to a session")

	text, _ := samples[1].Get("db.query.text")
	assert.NotEmpty(t, text.Str(), "the session of the allowed database keeps its statement")
	for _, id := range []int64{2, 3} {
		blocker := samples[id]
		for _, key := range []string{"db.query.text", "mysql.events_statements_current.digest"} {
			value, _ := blocker.Get(key)
			assert.NotEmpty(t, value.Str(), "session %d: %s is reported", id, key)
		}
		for _, key := range []string{"mysql.query_plan", "mysql.query_plan.hash"} {
			// An empty plan is left out of the record.
			value, _ := blocker.Get(key)
			assert.Empty(t, value.Str(), "session %d: %s is not reported", id, key)
		}
		namespace, _ := blocker.Get("db.namespace")
		assert.NotEmpty(t, namespace.Str(), "session %d: the database is still reported", id)
		user, _ := blocker.Get("user.name")
		assert.Equal(t, "batch", user.Str(), "session %d: the identity is still reported", id)
	}
	assert.Equal(t, []string{"app"}, planNamespaces, "only the allowed session's statement is explained")
	require.Len(t, client.explainQueryCalls, 1)
	assert.Equal(t, "UPDATE secret_db.t SET v = v + 1 WHERE id = 1", client.explainQueryCalls[0].sampleStatement)
}

// TestDatabaseFilterExplainWithoutDatabase checks that a statement without a
// database, which is explained in the configured database, is not explained
// when the filter leaves that database out.
func TestDatabaseFilterExplainWithoutDatabase(t *testing.T) {
	const (
		statement = "SELECT * FROM t"
		plan      = `{"query_block":{}}`
	)
	excludeAppDB := newDatabaseFilter(&Config{ExcludeDatabases: []string{"AppDB"}})
	tests := []struct {
		name      string
		filter    databaseFilter
		procedure string
		schema    string
		explained bool
	}{
		{
			name:      "procedure in a filtered-out configured database",
			filter:    excludeAppDB,
			procedure: "explain_plan",
		},
		{
			name:   "direct explain in a filtered-out configured database",
			filter: excludeAppDB,
		},
		{
			name:      "procedure in an allowed configured database",
			procedure: "explain_plan",
			explained: true,
		},
		{
			name:      "procedure in the statement's own allowed database",
			filter:    excludeAppDB,
			procedure: "explain_plan",
			schema:    "otherdb",
			explained: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer db.Close()
			client := newMySQLClientFromDB(db, StatementEventsConfig{}, tt.filter)
			client.database = "appdb"
			client.explainProcedure = tt.procedure
			// Answer whichever explain query the client runs, so that running one
			// where none is expected shows as a plan.
			mock.MatchExpectationsInOrder(false)
			mock.ExpectQuery("/* otel-collector-ignore */ CALL `appdb`.`explain_plan`(?)").WithArgs(statement).WillReturnRows(sqlmock.NewRows([]string{"plan"}).AddRow(plan))
			mock.ExpectQuery("/* otel-collector-ignore */ CALL `otherdb`.`explain_plan`(?)").WithArgs(statement).WillReturnRows(sqlmock.NewRows([]string{"plan"}).AddRow(plan))
			mock.ExpectQuery("EXPLAIN FORMAT=json " + statement).WillReturnRows(sqlmock.NewRows([]string{"plan"}).AddRow(plan))

			got := client.explainQuery(statement, statement, tt.schema, "digest", zap.NewNop())
			if tt.explained {
				assert.Equal(t, plan, got)
			} else {
				assert.Empty(t, got)
			}
		})
	}
}

// benchmarkFilterEntries returns count entries, half of them names without
// wildcards and half patterns, split between the include and exclude lists.
func benchmarkFilterEntries(count int) (include, exclude []string) {
	for i := range count / 2 {
		if i%2 == 0 {
			include = append(include, fmt.Sprintf("app_%d", i))
			exclude = append(exclude, fmt.Sprintf("app_%d_test", i))
		} else {
			include = append(include, fmt.Sprintf("app_%d_*", i))
			exclude = append(exclude, fmt.Sprintf("*_%d_tmp?", i))
		}
	}
	return include, exclude
}

// BenchmarkDatabaseFilterAllows measures the matching of the table and index
// metric rows, which are filtered in Go.
func BenchmarkDatabaseFilterAllows(b *testing.B) {
	names := make([]string, 50)
	for i := range names {
		names[i] = fmt.Sprintf("App_%d_Prod", i)
	}
	for _, count := range []int{0, 10, 500} {
		b.Run(fmt.Sprintf("entries=%d", count), func(b *testing.B) {
			include, exclude := benchmarkFilterEntries(count)
			filter := newDatabaseFilter(&Config{Databases: include, ExcludeDatabases: exclude})
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				filter.allows(names[i%len(names)])
			}
		})
	}
}
