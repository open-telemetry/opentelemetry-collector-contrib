// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

// procedureClientFactory hands out one sqlmock connection per database.
type procedureClientFactory struct {
	dbs map[string]*sql.DB
}

func (f procedureClientFactory) getClient(_ context.Context, database string) (client, error) {
	db, ok := f.dbs[database]
	if !ok {
		return nil, fmt.Errorf("unknown database %q", database)
	}
	return &postgreSQLClient{client: db}, nil
}

func (procedureClientFactory) close() error { return nil }

func (procedureClientFactory) setCredentialProvider(dbauth.Provider) {}

type procedureRow struct {
	id, schema, name, arguments string
	procedure                   bool
	language                    string
	calls                       int64
	totalMs, selfMs             float64
	statsReset                  time.Time
}

const (
	pg16 = 160004
	pg19 = 190000
)

// newProcedureScraper returns a scraper with both procedure events enabled, reading the given
// databases, and a sqlmock per database. mockDatabases lists the databases that can be connected to.
func newProcedureScraper(t *testing.T, settings receiver.Settings, databases, mockDatabases []string, configure func(*Config)) (*postgreSQLScraper, map[string]sqlmock.Sqlmock) {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.Databases = databases
	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = true
	if configure != nil {
		configure(cfg)
	}
	factory := procedureClientFactory{dbs: map[string]*sql.DB{}}
	mocks := map[string]sqlmock.Sqlmock{}
	for _, database := range mockDatabases {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		factory.dbs[database] = db
		mocks[database] = mock
	}
	s, err := newPostgreSQLScraper(settings, cfg, factory, newCache(1), newTTLCache[string](1, 0))
	require.NoError(t, err)
	return s, mocks
}

func expectProcedureStatsInfo(mock sqlmock.Sqlmock, trackFunctions string, versionNum int) {
	rows := sqlmock.NewRows([]string{"track_functions", "server_version_num"}).AddRow(trackFunctions, versionNum)
	mock.ExpectQuery(procedureStatsInfoQuery).WillReturnRows(rows)
}

func renderTopProcedureQuery(t *testing.T, functionStatsReset bool) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, topProcedureTmpl.Execute(&buf, map[string]any{"functionStatsReset": functionStatsReset}))
	return buf.String()
}

func expectTopProcedures(t *testing.T, mock sqlmock.Sqlmock, versionNum int, limit uint64, rows ...procedureRow) {
	t.Helper()
	r := sqlmock.NewRows([]string{"oid", "schemaname", "funcname", "arguments", "is_procedure", "lanname", "calls", "total_time", "self_time", "stats_reset"})
	for i := range rows {
		row := &rows[i]
		var statsReset any
		if !row.statsReset.IsZero() {
			statsReset = row.statsReset
		}
		r.AddRow(row.id, row.schema, row.name, row.arguments, row.procedure, row.language, row.calls, row.totalMs, row.selfMs, statsReset)
	}
	mock.ExpectQuery(renderTopProcedureQuery(t, versionNum >= minFunctionStatsResetVersion)).WithArgs(limit).WillReturnRows(r)
}

// expectProcedureRead expects one database's settings and statistics to be read.
func expectProcedureRead(t *testing.T, mock sqlmock.Sqlmock, trackFunctions string, versionNum int, limit uint64, rows ...procedureRow) {
	t.Helper()
	expectProcedureStatsInfo(mock, trackFunctions, versionNum)
	expectTopProcedures(t, mock, versionNum, limit, rows...)
}

func renderProcedureDefinitionQuery(t *testing.T, sqlStandardBodies bool) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, procedureDefinitionTmpl.Execute(&buf, map[string]any{"sqlStandardBodies": sqlStandardBodies}))
	return buf.String()
}

func expectProcedureDefinitions(t *testing.T, mock sqlmock.Sqlmock, sqlStandardBodies bool, ids []string, bodies map[string]string) {
	t.Helper()
	r := sqlmock.NewRows([]string{"oid", "body"})
	for _, id := range ids {
		if body, ok := bodies[id]; ok {
			r.AddRow(id, body)
		}
	}
	mock.ExpectQuery(renderProcedureDefinitionQuery(t, sqlStandardBodies)).WithArgs(pq.Array(ids)).WillReturnRows(r)
}

// procedureRecords returns the attributes of each emitted record, grouped by event name.
func procedureRecords(logs plog.Logs) map[string][]map[string]any {
	records := map[string][]map[string]any{}
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		scopeLogs := logs.ResourceLogs().At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			logRecords := scopeLogs.At(j).LogRecords()
			for k := 0; k < logRecords.Len(); k++ {
				lr := logRecords.At(k)
				records[lr.EventName()] = append(records[lr.EventName()], lr.Attributes().AsRaw())
			}
		}
	}
	return records
}

// executionCounts maps each reported routine name to its execution count.
func executionCounts(logs plog.Logs) map[string]int64 {
	counts := map[string]int64{}
	for _, record := range procedureRecords(logs)["db.server.top_procedure"] {
		counts[record["db.stored_procedure.name"].(string)] = record["postgresql.procedure.execution_count"].(int64)
	}
	return counts
}

// rescrapeTopProcedures runs the scraper again without waiting for the collection interval.
func rescrapeTopProcedures(t *testing.T, s *postgreSQLScraper) (plog.Logs, error) {
	t.Helper()
	s.lastExecutionTimestamp = time.Time{}
	return s.scrapeTopProcedures(t.Context())
}

func TestScrapeTopProcedures(t *testing.T) {
	s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app"}, []string{"app"}, nil)
	mock := mocks["app"]
	bump := procedureRow{id: "16494", schema: "billing", name: "bump", arguments: "IN k integer", procedure: true, language: "plpgsql", calls: 10, totalMs: 4000, selfMs: 3000}
	addOne := procedureRow{id: "16490", schema: "billing", name: "add_one", arguments: "i integer", language: "plpgsql", calls: 20, totalMs: 1000, selfMs: 1000}

	expectProcedureRead(t, mock, "pl", pg16, 1000, bump, addOne)
	logs, err := s.scrapeTopProcedures(t.Context())
	require.NoError(t, err)
	assert.Empty(t, procedureRecords(logs), "the first run only seeds the counters")

	bump.calls, bump.totalMs, bump.selfMs = 13, 5500, 4000
	addOne.calls, addOne.totalMs, addOne.selfMs = 26, 1600, 1600
	bumpBody := "BEGIN PERFORM billing.add_one(k); UPDATE billing.t SET note = 'card 4111' WHERE id = 7; END"
	addOneBody := "BEGIN RETURN i + 1; END"
	expectProcedureRead(t, mock, "pl", pg16, 1000, bump, addOne)
	expectProcedureDefinitions(t, mock, true, []string{"16494", "16490"}, map[string]string{"16494": bumpBody, "16490": addOneBody})
	logs, err = rescrapeTopProcedures(t, s)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	records := procedureRecords(logs)
	assert.Equal(t, []map[string]any{
		{
			"db.system.name":                          "postgresql",
			"db.namespace":                            "app|billing",
			"db.stored_procedure.name":                "bump",
			"postgresql.procedure.id":                 "16494",
			"postgresql.procedure.type":               "procedure",
			"postgresql.procedure.arguments":          "IN k integer",
			"postgresql.procedure.language":           "plpgsql",
			"postgresql.procedure.execution_count":    int64(3),
			"postgresql.procedure.total_elapsed_time": 1.5,
			"postgresql.procedure.self_time":          1.0,
		},
		{
			"db.system.name":                          "postgresql",
			"db.namespace":                            "app|billing",
			"db.stored_procedure.name":                "add_one",
			"postgresql.procedure.id":                 "16490",
			"postgresql.procedure.type":               "function",
			"postgresql.procedure.arguments":          "i integer",
			"postgresql.procedure.language":           "plpgsql",
			"postgresql.procedure.execution_count":    int64(6),
			"postgresql.procedure.total_elapsed_time": 0.6,
			"postgresql.procedure.self_time":          0.6,
		},
	}, records["db.server.top_procedure"], "ranked by elapsed time in the interval")

	wantBump, err := obfuscateSQL(bumpBody)
	require.NoError(t, err)
	assert.NotContains(t, wantBump, "4111")
	wantAddOne, err := obfuscateSQL(addOneBody)
	require.NoError(t, err)
	assert.Equal(t, []map[string]any{
		{
			"db.system.name":                  "postgresql",
			"db.namespace":                    "app|billing",
			"db.stored_procedure.name":        "bump",
			"postgresql.procedure.id":         "16494",
			"postgresql.procedure.type":       "procedure",
			"postgresql.procedure.definition": wantBump,
		},
		{
			"db.system.name":                  "postgresql",
			"db.namespace":                    "app|billing",
			"db.stored_procedure.name":        "add_one",
			"postgresql.procedure.id":         "16490",
			"postgresql.procedure.type":       "function",
			"postgresql.procedure.definition": wantAddOne,
		},
	}, records["db.server.procedure_definition"])
}

func TestScrapeTopProceduresCounterReset(t *testing.T) {
	s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app"}, []string{"app"}, func(cfg *Config) {
		cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = false
	})
	mock := mocks["app"]
	reset := procedureRow{id: "1", schema: "public", name: "reset", language: "plpgsql", calls: 10, totalMs: 4000, selfMs: 4000}
	kept := procedureRow{id: "2", schema: "public", name: "kept", language: "plpgsql", calls: 10, totalMs: 4000, selfMs: 4000}
	expectProcedureRead(t, mock, "pl", pg16, 1000, reset, kept)
	_, err := s.scrapeTopProcedures(t.Context())
	require.NoError(t, err)

	// Only the counters of "reset" were reset, so it reports its current values.
	reset.calls, reset.totalMs, reset.selfMs = 1, 200, 200
	kept.calls, kept.totalMs, kept.selfMs = 12, 4500, 4500
	expectProcedureRead(t, mock, "pl", pg16, 1000, kept, reset)
	logs, err := rescrapeTopProcedures(t, s)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	got := procedureRecords(logs)["db.server.top_procedure"]
	require.Len(t, got, 2)
	assert.Equal(t, "kept", got[0]["db.stored_procedure.name"])
	assert.Equal(t, int64(2), got[0]["postgresql.procedure.execution_count"])
	assert.InDelta(t, 0.5, got[0]["postgresql.procedure.total_elapsed_time"], 1e-9)
	assert.Equal(t, "reset", got[1]["db.stored_procedure.name"])
	assert.Equal(t, int64(1), got[1]["postgresql.procedure.execution_count"])
	assert.InDelta(t, 0.2, got[1]["postgresql.procedure.total_elapsed_time"], 1e-9)
}

func TestScrapeTopProceduresKeepsMissingRoutines(t *testing.T) {
	s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app"}, []string{"app"}, func(cfg *Config) {
		cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = false
	})
	mock := mocks["app"]
	busy := procedureRow{id: "1", schema: "public", name: "busy", language: "plpgsql", calls: 10, totalMs: 4000}
	reset := procedureRow{id: "2", schema: "public", name: "reset", language: "plpgsql", calls: 10, totalMs: 4000}
	back := procedureRow{id: "3", schema: "public", name: "back", language: "plpgsql", calls: 5, totalMs: 50}
	expectProcedureRead(t, mock, "pl", pg16, 1000, busy, reset, back)
	_, err := s.scrapeTopProcedures(t.Context())
	require.NoError(t, err)

	// "reset" and "back" are missing from this run, as after a statistics reset.
	busy.calls, busy.totalMs = 11, 4100
	expectProcedureRead(t, mock, "pl", pg16, 1000, busy)
	_, err = rescrapeTopProcedures(t, s)
	require.NoError(t, err)

	// Both are compared with the counters they had before they went missing.
	busy.calls, busy.totalMs = 12, 4200
	reset.calls, reset.totalMs = 2, 300
	back.calls, back.totalMs = 8, 80
	expectProcedureRead(t, mock, "pl", pg16, 1000, busy, reset, back)
	logs, err := rescrapeTopProcedures(t, s)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	assert.Equal(t, map[string]int64{"busy": 1, "reset": 2, "back": 3}, executionCounts(logs))
}

func TestScrapeTopProceduresResetTime(t *testing.T) {
	s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app"}, []string{"app"}, func(cfg *Config) {
		cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = false
	})
	mock := mocks["app"]
	firstReset := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	reset := procedureRow{id: "1", schema: "public", name: "reset", language: "plpgsql", calls: 10, totalMs: 4000, statsReset: firstReset}
	kept := procedureRow{id: "2", schema: "public", name: "kept", language: "plpgsql", calls: 10, totalMs: 4000, statsReset: firstReset}
	expectProcedureRead(t, mock, "pl", pg19, 1000, reset, kept)
	_, err := s.scrapeTopProcedures(t.Context())
	require.NoError(t, err)

	// "reset" was reset and then called more often than before, which only its reset time shows.
	reset.calls, reset.totalMs, reset.statsReset = 12, 4500, firstReset.Add(time.Hour)
	kept.calls, kept.totalMs = 12, 4500
	expectProcedureRead(t, mock, "pl", pg19, 1000, reset, kept)
	logs, err := rescrapeTopProcedures(t, s)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	assert.Equal(t, map[string]int64{"reset": 12, "kept": 2}, executionCounts(logs))
}

func TestScrapeTopProceduresRanksAcrossDatabases(t *testing.T) {
	s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app", "sales"}, []string{"app", "sales"}, func(cfg *Config) {
		cfg.TopProcedureCollection.MaxProcedureSampleCount = 50
		cfg.TopProcedureCollection.TopProcedureCount = 2
		cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = false
	})
	a := procedureRow{id: "10", schema: "public", name: "a", language: "plpgsql", calls: 1, totalMs: 100}
	b := procedureRow{id: "11", schema: "public", name: "b", language: "plpgsql", calls: 1, totalMs: 100}
	// OIDs are per database, so another database can reuse a's.
	c := procedureRow{id: "10", schema: "public", name: "c", language: "sql", calls: 1, totalMs: 100}
	expectProcedureRead(t, mocks["app"], "all", pg16, 50, a, b)
	expectProcedureRead(t, mocks["sales"], "all", pg16, 50, c)
	_, err := s.scrapeTopProcedures(t.Context())
	require.NoError(t, err)

	// In the interval a takes 0.5 s, c 0.3 s and b 0.1 s.
	a.calls, a.totalMs = 2, 600
	b.calls, b.totalMs = 2, 200
	c.calls, c.totalMs = 3, 400
	expectProcedureRead(t, mocks["app"], "all", pg16, 50, a, b)
	expectProcedureRead(t, mocks["sales"], "all", pg16, 50, c)
	logs, err := rescrapeTopProcedures(t, s)
	require.NoError(t, err)

	got := procedureRecords(logs)["db.server.top_procedure"]
	require.Len(t, got, 2)
	assert.Equal(t, "app|public", got[0]["db.namespace"])
	assert.Equal(t, "a", got[0]["db.stored_procedure.name"])
	assert.Equal(t, "sales|public", got[1]["db.namespace"])
	assert.Equal(t, "c", got[1]["db.stored_procedure.name"])
	assert.Equal(t, int64(2), got[1]["postgresql.procedure.execution_count"])
}

func TestScrapeTopProceduresSkipsIdleRoutinesAndExplainHelper(t *testing.T) {
	tests := []struct {
		name          string
		explainHelper string
		helperSchema  string
	}{
		{name: "schema-qualified helper", explainHelper: "otel.explain_statement", helperSchema: "otel"},
		{name: "unqualified helper", explainHelper: "explain_statement", helperSchema: "public"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app"}, []string{"app"}, func(cfg *Config) {
				cfg.TopQueryCollection.ExplainFunctionName = tt.explainHelper
				cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = false
			})
			mock := mocks["app"]
			idle := procedureRow{id: "1", schema: "public", name: "idle", language: "plpgsql", calls: 5, totalMs: 50}
			busy := procedureRow{id: "2", schema: "public", name: "busy", language: "plpgsql", calls: 5, totalMs: 50}
			helper := procedureRow{id: "3", schema: tt.helperSchema, name: "explain_statement", language: "plpgsql", calls: 5, totalMs: 50}
			expectProcedureRead(t, mock, "pl", pg16, 1000, idle, busy, helper)
			_, err := s.scrapeTopProcedures(t.Context())
			require.NoError(t, err)

			busy.calls, busy.totalMs = 6, 70
			helper.calls, helper.totalMs = 9, 900
			expectProcedureRead(t, mock, "pl", pg16, 1000, idle, busy, helper)
			logs, err := rescrapeTopProcedures(t, s)
			require.NoError(t, err)
			assert.Equal(t, map[string]int64{"busy": 1}, executionCounts(logs))
		})
	}
}

func TestScrapeTopProceduresTrackFunctionsNone(t *testing.T) {
	core, observed := observer.New(zapcore.WarnLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	s, mocks := newProcedureScraper(t, settings, []string{"app"}, []string{"app"}, func(cfg *Config) {
		cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = false
	})
	mock := mocks["app"]
	warnings := func() []observer.LoggedEntry { return observed.FilterMessageSnippet("track_functions").All() }

	// With no statistics and track_functions none, one warning is logged.
	for range 2 {
		expectProcedureRead(t, mock, "none", pg16, 1000)
		logs, err := rescrapeTopProcedures(t, s)
		require.NoError(t, err)
		assert.Empty(t, procedureRecords(logs))
	}
	require.Len(t, warnings(), 1)
	assert.Equal(t, "app", warnings()[0].ContextMap()["database"])

	// Statistics recorded for roles that enable the setting themselves are still reported.
	f := procedureRow{id: "1", schema: "public", name: "f", language: "plpgsql", calls: 1, totalMs: 1}
	expectProcedureRead(t, mock, "none", pg16, 1000, f)
	_, err := rescrapeTopProcedures(t, s)
	require.NoError(t, err)
	f.calls, f.totalMs = 3, 3
	expectProcedureRead(t, mock, "none", pg16, 1000, f)
	logs, err := rescrapeTopProcedures(t, s)
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"f": 2}, executionCounts(logs))

	// Once the statistics are gone again, the warning is repeated.
	expectProcedureRead(t, mock, "none", pg16, 1000)
	_, err = rescrapeTopProcedures(t, s)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	assert.Len(t, warnings(), 2)
}

func TestScrapeTopProceduresPartialFailures(t *testing.T) {
	// "sales" can't be connected to; "app" still reports.
	s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app", "sales"}, []string{"app"}, func(cfg *Config) {
		cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = false
	})
	mock := mocks["app"]
	row := procedureRow{id: "1", schema: "public", name: "f", language: "plpgsql", calls: 1, totalMs: 100}
	expectProcedureRead(t, mock, "pl", pg16, 1000, row)
	_, err := s.scrapeTopProcedures(t.Context())
	require.Error(t, err)
	assert.True(t, scrapererror.IsPartialScrapeError(err))
	assert.ErrorContains(t, err, `"sales"`)

	// A failed read keeps the previous counters, so the next run reports the whole gap.
	expectProcedureStatsInfo(mock, "pl", pg16)
	mock.ExpectQuery(renderTopProcedureQuery(t, false)).WithArgs(uint64(1000)).WillReturnError(errors.New("connection reset"))
	logs, err := rescrapeTopProcedures(t, s)
	require.Error(t, err)
	assert.Empty(t, procedureRecords(logs))

	row.calls, row.totalMs = 4, 700
	expectProcedureRead(t, mock, "pl", pg16, 1000, row)
	logs, err = rescrapeTopProcedures(t, s)
	require.Error(t, err, "sales still fails")
	require.NoError(t, mock.ExpectationsWereMet())
	got := procedureRecords(logs)["db.server.top_procedure"]
	require.Len(t, got, 1)
	assert.Equal(t, int64(3), got[0]["postgresql.procedure.execution_count"])
	assert.InDelta(t, 0.6, got[0]["postgresql.procedure.total_elapsed_time"], 1e-9)
}

func TestScrapeTopProceduresThrottled(t *testing.T) {
	// No database can be connected to, so every run fails.
	s, _ := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app"}, nil, nil)
	_, err := s.scrapeTopProcedures(t.Context())
	require.Error(t, err)
	assert.False(t, s.lastExecutionTimestamp.IsZero(), "a failed run still starts the interval")

	// Within the interval nothing is attempted, so no error is returned.
	logs, err := s.scrapeTopProcedures(t.Context())
	require.NoError(t, err)
	assert.Empty(t, procedureRecords(logs))
}

func TestScrapeTopProceduresListsDatabases(t *testing.T) {
	s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), nil, []string{"postgres", "app", "sales"}, func(cfg *Config) {
		cfg.ExcludeDatabases = []string{"postgres"}
		cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = false
	})
	const listQuery = "SELECT datname FROM pg_database\n\tWHERE datistemplate = false;"
	listMock := mocks["postgres"]
	listMock.ExpectQuery(listQuery).WillReturnRows(sqlmock.NewRows([]string{"datname"}).AddRow("postgres").AddRow("app").AddRow("sales"))
	expectProcedureRead(t, mocks["app"], "pl", pg16, 1000, procedureRow{id: "1", schema: "public", name: "f", language: "plpgsql", calls: 1, totalMs: 1})
	expectProcedureRead(t, mocks["sales"], "none", pg16, 1000)
	_, err := s.scrapeTopProcedures(t.Context())
	require.NoError(t, err)
	assert.Contains(t, s.procedureStates, "sales")
	assert.Contains(t, s.warnedTrackFunctions, "sales")

	// A database that is no longer listed, such as a dropped one, has its state discarded.
	listMock.ExpectQuery(listQuery).WillReturnRows(sqlmock.NewRows([]string{"datname"}).AddRow("postgres").AddRow("app"))
	expectProcedureRead(t, mocks["app"], "pl", pg16, 1000)
	_, err = rescrapeTopProcedures(t, s)
	require.NoError(t, err)
	for database, mock := range mocks {
		require.NoError(t, mock.ExpectationsWereMet(), database)
	}
	assert.NotContains(t, s.procedureStates, "sales")
	assert.NotContains(t, s.warnedTrackFunctions, "sales")
}

func TestScrapeProcedureDefinitions(t *testing.T) {
	tests := []struct {
		name              string
		versionNum        int
		sqlStandardBodies bool
		maxLength         uint64
		body              string
		obfuscationFails  bool
		want              string
	}{
		{name: "PostgreSQL 13 reads prosrc only", versionNum: 130018, body: "BEGIN RETURN 1; END", maxLength: 1000},
		{name: "PostgreSQL 14 also reads SQL-standard bodies", versionNum: 140025, sqlStandardBodies: true, body: "RETURN (i * 3)", maxLength: 1000},
		{name: "a body is cut at definition_max_length", versionNum: pg16, sqlStandardBodies: true, body: "BEGIN RAISE NOTICE 'done'; END", maxLength: 7, want: "BEGIN R"},
		{name: "an empty body is not reported", versionNum: pg16, sqlStandardBodies: true, body: "", maxLength: 1000},
		{name: "a body that can't be obfuscated is not reported", versionNum: pg16, sqlStandardBodies: true, body: "BEGIN RAISE NOTICE 'secret-value; END", obfuscationFails: true, maxLength: 1000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.body != "" {
				_, obfuscateErr := obfuscateSQL(tt.body)
				require.Equal(t, tt.obfuscationFails, obfuscateErr != nil, "whether the obfuscator rejects the body")
			}
			s, mocks := newProcedureScraper(t, receivertest.NewNopSettings(metadata.Type), []string{"app"}, []string{"app"}, func(cfg *Config) {
				cfg.TopProcedureCollection.DefinitionMaxLength = tt.maxLength
			})
			mock := mocks["app"]
			row := procedureRow{id: "7", schema: "public", name: "f", language: "plpgsql", calls: 1, totalMs: 10}
			expectProcedureRead(t, mock, "pl", tt.versionNum, 1000, row)
			_, err := s.scrapeTopProcedures(t.Context())
			require.NoError(t, err)

			row.calls, row.totalMs = 2, 20
			expectProcedureRead(t, mock, "pl", tt.versionNum, 1000, row)
			expectProcedureDefinitions(t, mock, tt.sqlStandardBodies, []string{"7"}, map[string]string{"7": tt.body})
			logs, err := rescrapeTopProcedures(t, s)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())

			records := procedureRecords(logs)
			require.Len(t, records["db.server.top_procedure"], 1)
			got := records["db.server.procedure_definition"]
			if tt.body == "" || tt.obfuscationFails {
				assert.Empty(t, got)
				assert.NotContains(t, fmt.Sprint(records), "secret-value")
				return
			}
			require.Len(t, got, 1)
			want := tt.want
			if want == "" {
				want, err = obfuscateSQL(tt.body)
				require.NoError(t, err)
			}
			assert.Equal(t, want, got[0]["postgresql.procedure.definition"])
		})
	}
}

func TestProcedureQueryTemplates(t *testing.T) {
	assert.NotContains(t, renderProcedureDefinitionQuery(t, false), "pg_get_function_sqlbody", "the function doesn't exist before PostgreSQL 14")
	assert.Contains(t, renderProcedureDefinitionQuery(t, true), "pg_get_function_sqlbody(p.oid)")
	assert.NotContains(t, renderTopProcedureQuery(t, false), "s.stats_reset", "the column doesn't exist before PostgreSQL 19")
	assert.Contains(t, renderTopProcedureQuery(t, true), "s.stats_reset")
}

func TestTruncateRunes(t *testing.T) {
	assert.Equal(t, "abc", truncateRunes("abc", 3))
	assert.Equal(t, "ab", truncateRunes("abc", 2))
	assert.Equal(t, "日本", truncateRunes("日本語", 2))
}
