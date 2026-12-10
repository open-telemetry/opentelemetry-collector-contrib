// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver/internal/metadata"
)

const topProcedureEvent = "db.server.top_procedure"

func (c *mockClient) getTopProcedures(uint64) ([]topProcedure, error) {
	return c.topProcedures, c.topProceduresErr
}

func (c *mockClient) getProcedureDefinitions(routines []topProcedure) ([]procedureDefinition, error) {
	c.definitionCalls = append(c.definitionCalls, routines)
	return c.definitions, c.definitionsErr
}

func (c *mockClient) getServerUptime() (time.Duration, error) {
	return c.uptime, c.uptimeErr
}

func (c *mockClient) getProcedureStatements(uint64) ([]procedureStatement, error) {
	c.statementCalls++
	return c.procedureStatements, c.procedureStatementsErr
}

func newTopProcedureScraper(t *testing.T, mc *mockClient) *mySQLScraper {
	t.Helper()
	if mc.dbVersionOverride == nil {
		v := mustDBVersion(t, "8.4.0")
		mc.dbVersionOverride = &v
	}
	s := newQueryPlanEventScraper(t, mc)
	s.config.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
	s.config.TopProcedureCollection.CollectionInterval = 0
	// The logs builder captured the config at construction, so rebuild it with the event on.
	s.lb = metadata.NewLogsBuilder(s.config.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))
	return s
}

func TestScrapeTopProcedures(t *testing.T) {
	proc := func(count, elapsed int64) topProcedure {
		return topProcedure{
			schemaName: "shop", name: "place_order", objectType: "procedure",
			countStar: count, sumTimerWaitNs: elapsed, sumCPUTimeNs: elapsed / 2, sumErrors: count / 4,
			maxTimerWaitNs:  3_000_000_000,
			sumRowsAffected: count * 2, sumRowsExamined: count * 10, sumRowsSent: count * 3,
			sumTmpDiskTables: count / 2, sumSortMergePasses: count / 4,
		}
	}
	fn := topProcedure{schemaName: "shop", name: "place_order", objectType: "function", countStar: 5, sumTimerWaitNs: 5}
	mc := &mockClient{topProcedures: []topProcedure{proc(4, 4_000_000_000), fn}}
	s := newTopProcedureScraper(t, mc)

	// Seeding scrape primes the delta cache and reports nothing.
	logs, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	assert.Empty(t, recordsByEvent(logs)[topProcedureEvent])

	// A procedure and a function sharing a name are tracked separately: only the procedure moves.
	mc.topProcedures = []topProcedure{proc(8, 10_000_000_000), fn}
	logs, err = s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	records := recordsByEvent(logs)[topProcedureEvent]
	require.Len(t, records, 1)

	attrs := records[0].Attributes().AsRaw()
	assert.Equal(t, "mysql", attrs["db.system.name"])
	assert.Equal(t, "shop", attrs["db.namespace"])
	assert.Equal(t, "place_order", attrs["db.stored_procedure.name"])
	assert.Equal(t, "procedure", attrs["mysql.procedure.type"])
	assert.Equal(t, int64(4), attrs["mysql.procedure.execution_count"])
	assert.InDelta(t, 6.0, attrs["mysql.procedure.total_elapsed_time"], 1e-9)
	assert.InDelta(t, 3.0, attrs["mysql.procedure.cpu_time"], 1e-9)
	assert.Equal(t, int64(1), attrs["mysql.procedure.error_count"])
	assert.NotContains(t, attrs, "mysql.procedure.min_duration")
	assert.InDelta(t, 3.0, attrs["mysql.procedure.max_duration"], 1e-9)
	assert.Equal(t, int64(8), attrs["mysql.procedure.rows_affected"])
	assert.Equal(t, int64(40), attrs["mysql.procedure.rows_examined"])
	assert.Equal(t, int64(12), attrs["mysql.procedure.rows_sent"])
	assert.Equal(t, int64(2), attrs["mysql.procedure.tmp_disk_tables"])
	assert.Equal(t, int64(1), attrs["mysql.procedure.sort_merge_passes"])
}

func TestScrapeTopProceduresCountResetAndTopN(t *testing.T) {
	mk := func(name string, count, elapsed int64) topProcedure {
		return topProcedure{schemaName: "s", name: name, objectType: "procedure", countStar: count, sumTimerWaitNs: elapsed}
	}
	mc := &mockClient{topProcedures: []topProcedure{mk("a", 10, 100), mk("b", 10, 100)}}
	s := newTopProcedureScraper(t, mc)
	s.config.TopProcedureCollection.TopProcedureCount = 1

	_, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)

	// "a" reset (counter dropped), so its whole current value is the delta; "b" grew by 50 only.
	mc.topProcedures = []topProcedure{mk("a", 3, 300), mk("b", 15, 150)}
	logs, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	records := recordsByEvent(logs)[topProcedureEvent]
	require.Len(t, records, 1, "top_procedure_count must cap the reported routines")
	name, _ := records[0].Attributes().Get("db.stored_procedure.name")
	assert.Equal(t, "a", name.Str())
}

// The summary table exists on older MySQL and MariaDB too, so only an undetected version is skipped.
func TestScrapeTopProceduresVersionDetection(t *testing.T) {
	undetected := &mockClient{dbVersionOverride: &dbVersion{}, topProceduresErr: errors.New("must not be queried")}
	logs, err := newTopProcedureScraper(t, undetected).scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	assert.Empty(t, recordsByEvent(logs)[topProcedureEvent])

	for _, v := range []string{"8.0.27", "5.7.38"} {
		ver := mustDBVersion(t, v)
		mc := &mockClient{dbVersionOverride: &ver, topProcedures: []topProcedure{{name: "a", objectType: "procedure", countStar: 1}}}
		s := newTopProcedureScraper(t, mc)
		_, err := s.scrapeTopProcedureFunc(t.Context())
		require.NoError(t, err, v)
	}
}

func TestScrapeTopProceduresQueryError(t *testing.T) {
	s := newTopProcedureScraper(t, &mockClient{topProceduresErr: errors.New("denied")})
	_, err := s.scrapeTopProcedureFunc(t.Context())
	require.Error(t, err)
}

func TestConfigValidate_TopProcedureCollection(t *testing.T) {
	valid := func() *Config {
		cfg := createDefaultConfig().(*Config)
		cfg.Username = "otel"
		cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
		return cfg
	}
	require.NoError(t, valid().Validate())

	cfg := valid()
	cfg.TopProcedureCollection.TopProcedureCount = 0
	require.ErrorContains(t, cfg.Validate(), "must be greater than 0")

	cfg = valid()
	cfg.TopProcedureCollection.TopProcedureCount = cfg.TopProcedureCollection.MaxProcedureSampleCount + 1
	require.ErrorContains(t, cfg.Validate(), "less than or equal to")

	cfg = valid()
	cfg.TopProcedureCollection.MaxProcedureSampleCount = 10001
	require.ErrorContains(t, cfg.Validate(), "between 1 and 10000")

	// A huge length would wrap to a negative int when text is truncated.
	cfg = valid()
	cfg.TopProcedureCollection.DefinitionMaxLength = math.MaxUint64
	require.ErrorContains(t, cfg.Validate(), "definition_max_length")
	cfg.TopProcedureCollection.DefinitionMaxLength = maxDefinitionLength
	require.NoError(t, cfg.Validate())

	// Zero counts are tolerated while the event is off.
	cfg = valid()
	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = false
	cfg.TopProcedureCollection.TopProcedureCount = 0
	require.NoError(t, cfg.Validate())
}

func TestSupportsProcedureStats(t *testing.T) {
	assert.True(t, mustDBVersion(t, "8.4.0").supportsProcedureStats())
	assert.True(t, mustDBVersion(t, "8.0.28").supportsProcedureStats())
	assert.True(t, mustDBVersion(t, "8.0.27").supportsProcedureStats())
	assert.True(t, mustDBVersion(t, "5.7.44").supportsProcedureStats())
	assert.True(t, dbVersion{product: dbProductMariaDB, version: mustDBVersion(t, "10.5.0").version}.supportsProcedureStats())
	assert.False(t, dbVersion{}.supportsProcedureStats())
}

func TestSupportsProcedureCPUTime(t *testing.T) {
	assert.True(t, mustDBVersion(t, "8.4.0").supportsProcedureCPUTime())
	assert.True(t, mustDBVersion(t, "8.0.28").supportsProcedureCPUTime())
	assert.False(t, mustDBVersion(t, "8.0.27").supportsProcedureCPUTime())
	assert.False(t, mustDBVersion(t, "5.7.44").supportsProcedureCPUTime())
	assert.False(t, dbVersion{product: dbProductMariaDB, version: mustDBVersion(t, "11.8.0").version}.supportsProcedureCPUTime())
	assert.False(t, dbVersion{}.supportsProcedureCPUTime())
}

func TestScrapeProcedureDefinitions(t *testing.T) {
	proc := func(name string, count int64) topProcedure {
		return topProcedure{schemaName: "shop", name: name, objectType: "procedure", countStar: count, sumTimerWaitNs: count}
	}
	mc := &mockClient{
		topProcedures: []topProcedure{proc("a", 1), proc("idle", 1), proc("hidden", 1)},
		definitions: []procedureDefinition{
			{schemaName: "shop", name: "a", objectType: "procedure", definition: "BEGIN SELECT * FROM t WHERE pw = 'hunter2'; END"},
			{schemaName: "shop", name: "hidden", objectType: "procedure", definition: ""},
		},
	}
	s := newTopProcedureScraper(t, mc)
	s.config.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = true
	s.config.TopProcedureCollection.DefinitionMaxLength = 20
	s.lb = metadata.NewLogsBuilder(s.config.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))

	_, err := s.scrapeTopProcedureFunc(t.Context()) // seeding scrape
	require.NoError(t, err)
	require.Empty(t, mc.definitionCalls, "no routine was reported, so no body is fetched")

	mc.topProcedures = []topProcedure{proc("a", 2), proc("idle", 1), proc("hidden", 2)}
	logs, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	require.Len(t, mc.definitionCalls, 1)
	require.Len(t, mc.definitionCalls[0], 2, "only routines reported on top_procedure are looked up")

	records := recordsByEvent(logs)["db.server.procedure_definition"]
	require.Len(t, records, 1, "a routine with a hidden body emits no definition")
	attrs := records[0].Attributes().AsRaw()
	assert.Equal(t, "a", attrs["db.stored_procedure.name"])
	assert.Equal(t, "shop", attrs["db.namespace"])
	assert.Equal(t, "procedure", attrs["mysql.procedure.type"])
	body, _ := attrs["mysql.procedure.definition"].(string)
	assert.NotContains(t, body, "hunter2")
	assert.LessOrEqual(t, len([]rune(body)), 20)
	assert.True(t, s.warnedHiddenDefinitions)
}

func TestConfigValidate_ProcedureDefinition(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = true
	require.ErrorContains(t, cfg.Validate(), ErrProcedureDefinitionWithoutSource)

	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
	require.NoError(t, cfg.Validate())

	cfg.TopProcedureCollection.DefinitionMaxLength = 0
	require.ErrorContains(t, cfg.Validate(), "definition_max_length")
}

func TestScrapeProcedureStatements(t *testing.T) {
	proc := func(name string, count int64) topProcedure {
		return topProcedure{schemaName: "shop", name: name, objectType: "procedure", countStar: count, sumTimerWaitNs: count}
	}
	stmt := func(name, text string, end uint64, wait int64) procedureStatement {
		return procedureStatement{
			schemaName: "shop", name: name, objectType: "procedure", sqlText: text, timerEnd: end,
			timerWait: wait, cpuTime: wait / 2, rowsExamined: 10, rowsSent: 1, rowsAffected: 2,
		}
	}
	// Rows already in the history before the collector starts.
	old := []procedureStatement{
		stmt("idle", "SELECT 1", 40, 1),
		stmt("a", "SELECT 'before the collector'", 30, 1),
	}
	mc := &mockClient{topProcedures: []topProcedure{proc("a", 1), proc("idle", 1)}, procedureStatements: old}
	s := newTopProcedureScraper(t, mc)
	s.config.LogsBuilderConfig.Events.DbServerProcedureStatement.Enabled = true
	s.lb = metadata.NewLogsBuilder(s.config.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))

	// The seeding scrape reports no routine, but it still moves the watermark past the old rows.
	logs, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	assert.Empty(t, recordsByEvent(logs)["db.server.procedure_statement"])
	assert.Equal(t, 1, mc.statementCalls)
	assert.Equal(t, uint64(40), s.procedureStatementEnd)

	mc.topProcedures = []topProcedure{proc("a", 2), proc("idle", 1)}
	mc.procedureStatements = append([]procedureStatement{
		stmt("a", "UPDATE t SET v = 1", 60, 2_000_000_000_000),
		stmt("a", "SELECT * FROM t WHERE pw = 'other'", 50, 3_000_000_000_000),
		stmt("a", "SELECT * FROM t WHERE pw = 'hunter2'", 45, 1_000_000_000_000),
		stmt("idle", "SELECT 2", 42, 1),
	}, old...)
	logs, err = s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)

	records := recordsByEvent(logs)["db.server.procedure_statement"]
	require.Len(t, records, 2, "statements with the same obfuscated text are grouped, idle routines are skipped")
	var grouped map[string]any
	for _, r := range records {
		if a := r.Attributes().AsRaw(); a["mysql.procedure.execution_count"] == int64(2) {
			grouped = a
		}
	}
	require.NotNil(t, grouped)
	assert.Equal(t, "a", grouped["db.stored_procedure.name"])
	assert.Equal(t, "shop", grouped["db.namespace"])
	assert.InDelta(t, 4.0, grouped["mysql.procedure.total_elapsed_time"], 1e-9)
	assert.InDelta(t, 2.0, grouped["mysql.procedure.cpu_time"], 1e-9)
	assert.Equal(t, int64(20), grouped["mysql.procedure.rows_examined"])
	assert.Equal(t, int64(2), grouped["mysql.procedure.rows_sent"])
	assert.Equal(t, int64(4), grouped["mysql.procedure.rows_affected"])
	text, _ := grouped["db.query.text"].(string)
	assert.NotContains(t, text, "hunter2")
	assert.NotContains(t, text, "other")
	assert.Equal(t, uint64(60), s.procedureStatementEnd)

	// Rows already emitted are not counted again.
	mc.topProcedures = []topProcedure{proc("a", 3), proc("idle", 1)}
	logs, err = s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	assert.Empty(t, recordsByEvent(logs)["db.server.procedure_statement"])
}

// A statement that starts first but finishes last shows up in the history after a later-starting
// statement, so only its end time can order the rows.
func TestScrapeProcedureStatementsLateFinisher(t *testing.T) {
	proc := func(count int64) topProcedure {
		return topProcedure{schemaName: "shop", name: "a", objectType: "procedure", countStar: count, sumTimerWaitNs: count}
	}
	stmt := func(text string, end uint64) procedureStatement {
		return procedureStatement{schemaName: "shop", name: "a", objectType: "procedure", sqlText: text, timerEnd: end, timerWait: 1}
	}
	mc := &mockClient{topProcedures: []topProcedure{proc(1)}}
	s := newTopProcedureScraper(t, mc)
	s.config.LogsBuilderConfig.Events.DbServerProcedureStatement.Enabled = true
	s.lb = metadata.NewLogsBuilder(s.config.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))
	_, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)

	mc.topProcedures = []topProcedure{proc(2)}
	mc.procedureStatements = []procedureStatement{stmt("SELECT 2", 20)}
	logs, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	require.Len(t, recordsByEvent(logs)["db.server.procedure_statement"], 1)

	// The slow statement started before SELECT 2 but only now finished.
	mc.topProcedures = []topProcedure{proc(3)}
	mc.procedureStatements = []procedureStatement{stmt("SELECT SLEEP(3)", 30), stmt("SELECT 2", 20)}
	logs, err = s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	records := recordsByEvent(logs)["db.server.procedure_statement"]
	require.Len(t, records, 1)
	got, _ := records[0].Attributes().AsRaw()["db.query.text"].(string)
	assert.Contains(t, got, "SLEEP")
}

// Statements are emitted only for the interval their routine was reported in, so a routine that was
// idle, left the sampled list, or was first reported later does not get its earlier rows back.
func TestScrapeProcedureStatementsIntervalBoundaries(t *testing.T) {
	proc := func(name string, count int64) topProcedure {
		return topProcedure{schemaName: "shop", name: name, objectType: "procedure", countStar: count, sumTimerWaitNs: count}
	}
	stmt := func(name, text string, end uint64) procedureStatement {
		return procedureStatement{schemaName: "shop", name: name, objectType: "procedure", sqlText: text, timerEnd: end, timerWait: 1}
	}
	mc := &mockClient{topProcedures: []topProcedure{proc("a", 1), proc("b", 1)}}
	s := newTopProcedureScraper(t, mc)
	s.config.LogsBuilderConfig.Events.DbServerProcedureStatement.Enabled = true
	s.lb = metadata.NewLogsBuilder(s.config.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))
	emitted := func() []string {
		logs, err := s.scrapeTopProcedureFunc(t.Context())
		require.NoError(t, err)
		var names []string
		for _, r := range recordsByEvent(logs)["db.server.procedure_statement"] {
			names = append(names, r.Attributes().AsRaw()["db.stored_procedure.name"].(string))
		}
		return names
	}
	emitted() // seeding

	// Only a is reported, so b's row is consumed without being emitted.
	mc.topProcedures = []topProcedure{proc("a", 2), proc("b", 1)}
	mc.procedureStatements = []procedureStatement{stmt("a", "SELECT 'a'", 100), stmt("b", "SELECT 'b'", 50)}
	assert.Equal(t, []string{"a"}, emitted())

	// b is reported later: its earlier row belongs to the previous interval and is not emitted.
	mc.topProcedures = []topProcedure{proc("a", 2), proc("b", 2)}
	assert.Empty(t, emitted())

	// a leaves the sampled list and comes back: its old row is not emitted again.
	mc.topProcedures = []topProcedure{proc("b", 2)}
	assert.Empty(t, emitted())
	mc.topProcedures = []topProcedure{proc("a", 3), proc("b", 2)}
	assert.Empty(t, emitted())

	// New rows after that are still picked up.
	mc.topProcedures = []topProcedure{proc("a", 4), proc("b", 2)}
	mc.procedureStatements = append([]procedureStatement{stmt("a", "SELECT 'again'", 120)}, mc.procedureStatements...)
	assert.Equal(t, []string{"a"}, emitted())
}

// A server restart starts the timers again from 0, so Uptime falls back and the watermark is reset
// instead of hiding every later statement.
func TestScrapeProcedureStatementsRestart(t *testing.T) {
	proc := func(count int64) topProcedure {
		return topProcedure{schemaName: "shop", name: "a", objectType: "procedure", countStar: count, sumTimerWaitNs: count}
	}
	stmt := func(text string, end uint64) procedureStatement {
		return procedureStatement{schemaName: "shop", name: "a", objectType: "procedure", sqlText: text, timerEnd: end, timerWait: 1}
	}
	mc := &mockClient{
		topProcedures: []topProcedure{proc(5)}, procedureStatements: []procedureStatement{stmt("SELECT 1", 100)},
		uptime: 1000 * time.Second,
	}
	s := newTopProcedureScraper(t, mc)
	s.config.LogsBuilderConfig.Events.DbServerProcedureStatement.Enabled = true
	s.lb = metadata.NewLogsBuilder(s.config.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))
	_, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	require.Equal(t, uint64(100), s.procedureStatementEnd)

	mc.uptime = 10 * time.Second               // the server restarted
	mc.topProcedures = []topProcedure{proc(1)} // counters fall back after the restart
	mc.procedureStatements = []procedureStatement{stmt("SELECT 'after restart'", 5)}
	logs, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	require.Len(t, recordsByEvent(logs)["db.server.procedure_statement"], 1)
	assert.Equal(t, uint64(5), s.procedureStatementEnd)
}

// events_statements_history drops a thread's rows when it disconnects, so the newest row can fall
// below the watermark while the server keeps running. That must not reset the watermark, or rows
// already emitted from the remaining threads would be counted again.
func TestScrapeProcedureStatementsThreadDisconnect(t *testing.T) {
	proc := func(count int64) topProcedure {
		return topProcedure{schemaName: "shop", name: "a", objectType: "procedure", countStar: count, sumTimerWaitNs: count}
	}
	stmt := func(text string, end uint64) procedureStatement {
		return procedureStatement{schemaName: "shop", name: "a", objectType: "procedure", sqlText: text, timerEnd: end, timerWait: 1}
	}
	mc := &mockClient{topProcedures: []topProcedure{proc(1)}, uptime: 1000 * time.Second}
	s := newTopProcedureScraper(t, mc)
	s.config.LogsBuilderConfig.Events.DbServerProcedureStatement.Enabled = true
	s.lb = metadata.NewLogsBuilder(s.config.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))
	_, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)

	// A short-lived connection ran the newest statement (end 100) and a pooled one ran an older one.
	mc.topProcedures = []topProcedure{proc(2)}
	mc.procedureStatements = []procedureStatement{stmt("SELECT 'short-lived'", 100), stmt("SELECT 'pooled'", 50)}
	logs, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	records := recordsByEvent(logs)["db.server.procedure_statement"]
	require.Len(t, records, 1, "both statements obfuscate to the same text")
	assert.Equal(t, int64(2), records[0].Attributes().AsRaw()["mysql.procedure.execution_count"])

	// The short-lived connection closed, so only the older row is left.
	mc.topProcedures = []topProcedure{proc(3)}
	mc.procedureStatements = []procedureStatement{stmt("SELECT 'pooled'", 50)}
	logs, err = s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	assert.Empty(t, recordsByEvent(logs)["db.server.procedure_statement"])
	assert.Equal(t, uint64(100), s.procedureStatementEnd)
}

// When Uptime cannot be read, the watermark is kept rather than guessed at.
func TestScrapeProcedureStatementsUptimeError(t *testing.T) {
	mc := &mockClient{
		topProcedures:       []topProcedure{{schemaName: "shop", name: "a", objectType: "procedure", countStar: 1, sumTimerWaitNs: 1}},
		procedureStatements: []procedureStatement{{schemaName: "shop", name: "a", objectType: "procedure", sqlText: "SELECT 1", timerEnd: 100, timerWait: 1}},
		uptimeErr:           errors.New("denied"),
	}
	s := newTopProcedureScraper(t, mc)
	s.config.LogsBuilderConfig.Events.DbServerProcedureStatement.Enabled = true
	s.lb = metadata.NewLogsBuilder(s.config.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))
	_, err := s.scrapeTopProcedureFunc(t.Context())
	require.NoError(t, err)
	assert.Equal(t, uint64(100), s.procedureStatementEnd)
}

func TestConfigValidate_ProcedureStatement(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.LogsBuilderConfig.Events.DbServerProcedureStatement.Enabled = true
	require.ErrorContains(t, cfg.Validate(), ErrProcedureStatementWithoutSource)

	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
	require.NoError(t, cfg.Validate())

	cfg.TopProcedureCollection.DefinitionMaxLength = 0
	require.ErrorContains(t, cfg.Validate(), "definition_max_length")
}

// The cumulative timers in events_statements_summary_by_program are BIGINT UNSIGNED picoseconds and
// can exceed math.MaxInt64, which makes Scan into int64 fail for the whole query. Dividing in SQL
// keeps every value in range, so the template must not select them raw.
func TestTopProcedureTemplateDividesTimersInSQL(t *testing.T) {
	for _, col := range []string{"sum_timer_wait", "sum_cpu_time", "max_timer_wait"} {
		assert.Contains(t, topProcedureTemplate, "FLOOR(`"+col+"` / 1000)")
	}
}
