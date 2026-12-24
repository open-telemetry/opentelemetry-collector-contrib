// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

func newTestScraper(t *testing.T, fc *fakeClient) *mongodbScraper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.QueryPlanCacheTTL = 0
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	s.planCache = buildPlanCache(cfg, zap.NewNop())
	s.client = fc
	return s
}

// --- slowQueryEntry / topN ---

func TestSlowQueryEntry_TSField(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	d := slowQueryEntry{
		TS:     ts,
		Millis: 250,
	}
	require.Equal(t, ts, d.TS)
	require.Equal(t, int64(250), d.Millis)
}

func TestTopN_RanksByMillisAndLimits(t *testing.T) {
	entries := []slowQueryEntry{
		{NS: "appdb.users", Millis: 100},
		{NS: "appdb.orders", Millis: 500},
		{NS: "appdb.things", Millis: 250},
	}
	ranked := topN(entries, 2)
	require.Len(t, ranked, 2)
	require.Equal(t, int64(500), ranked[0].Millis)
	require.Equal(t, int64(250), ranked[1].Millis)
}

func TestTopN_ZeroReturnsNil(t *testing.T) {
	entries := []slowQueryEntry{
		{Millis: 100},
		{Millis: 500},
	}
	require.Nil(t, topN(entries, 0))
}

func TestTopN_StableOnTie(t *testing.T) {
	entries := []slowQueryEntry{
		{NS: "appdb.a", Millis: 100},
		{NS: "appdb.b", Millis: 100},
		{NS: "appdb.c", Millis: 100},
	}
	ranked := topN(entries, 3)
	ranked2 := topN([]slowQueryEntry{
		{NS: "appdb.a", Millis: 100},
		{NS: "appdb.b", Millis: 100},
		{NS: "appdb.c", Millis: 100},
	}, 3)
	for i := range ranked {
		require.Equal(t, ranked[i].NS, ranked2[i].NS)
	}
}

func TestCleanCommand_StripsSessionKeys(t *testing.T) {
	cmd := bson.D{
		{Key: "find", Value: "users"},
		{Key: "lsid", Value: bson.D{{Key: "id", Value: "x"}}},
		{Key: "$clusterTime", Value: bson.D{{Key: "t", Value: 1}}},
		{Key: "comment", Value: "hello"},
		{Key: "let", Value: bson.D{{Key: "v", Value: 1}}},
	}
	out := cleanCommand(cmd)
	keys := keysOf(out)
	require.NotContains(t, keys, "lsid")
	require.NotContains(t, keys, "$clusterTime")
	require.NotContains(t, keys, "comment")
	require.Contains(t, keys, "let")
	require.Contains(t, keys, "find")
}

// --- explain / obfuscation ---

func TestObfuscateExplainPlan_ObfuscatesTargetedFields(t *testing.T) {
	plan := map[string]any{
		"queryPlanner": map[string]any{
			"winningPlan": map[string]any{
				"stage": "COLLSCAN",
				"filter": map[string]any{
					"status": map[string]any{"$eq": "A"},
				},
			},
			"parsedQuery": map[string]any{
				"status": map[string]any{"$eq": "A"},
			},
		},
	}
	out := obfuscateExplainPlan(plan).(map[string]any)
	qp := out["queryPlanner"].(map[string]any)

	pq := qp["parsedQuery"].(map[string]any)
	statusPQ := pq["status"].(map[string]any)
	require.Equal(t, "?", statusPQ["$eq"])

	wp := qp["winningPlan"].(map[string]any)
	require.Equal(t, "COLLSCAN", wp["stage"])
	filter := wp["filter"].(map[string]any)
	statusF := filter["status"].(map[string]any)
	require.Equal(t, "?", statusF["$eq"])
}

func TestObfuscateExplainPlan_ScrubsSlotBasedPlan(t *testing.T) {
	plan := map[string]any{
		"queryPlanner": map[string]any{
			"winningPlan": map[string]any{
				"queryPlan": map[string]any{
					"stage":  "IXSCAN",
					"filter": map[string]any{"age": map[string]any{"$gt": 30}},
				},
				"slotBasedPlan": map[string]any{
					"slots":  `s4 = 30 (const value), s3 = "alice@example.com"`,
					"stages": `[3] filter {(s7 > 30)}`,
				},
			},
		},
	}
	out := obfuscateExplainPlan(plan).(map[string]any)
	wp := out["queryPlanner"].(map[string]any)["winningPlan"].(map[string]any)
	sbe := wp["slotBasedPlan"].(map[string]any)
	require.Equal(t, "?", sbe["slots"])
	require.Equal(t, "?", sbe["stages"])

	// Classic-shaped queryPlan above is still recursed normally.
	qp := wp["queryPlan"].(map[string]any)
	require.Equal(t, "IXSCAN", qp["stage"])
	require.Equal(t, "?", qp["filter"].(map[string]any)["age"].(map[string]any)["$gt"])
}

func TestObfuscateExplainPlan_SameStructureSameHash(t *testing.T) {
	plan1 := map[string]any{
		"queryPlanner": map[string]any{
			"winningPlan": map[string]any{"stage": "COLLSCAN"},
			"parsedQuery": map[string]any{"status": map[string]any{"$eq": "A"}},
		},
	}
	plan2 := map[string]any{
		"queryPlanner": map[string]any{
			"winningPlan": map[string]any{"stage": "COLLSCAN"},
			"parsedQuery": map[string]any{"status": map[string]any{"$eq": "B"}},
		},
	}
	h1 := querySignature(marshalJSON(obfuscateExplainPlan(plan1)))
	h2 := querySignature(marshalJSON(obfuscateExplainPlan(plan2)))
	require.Equal(t, h1, h2, "different literals, same plan structure → same hash")
}

func TestObfuscateExplainPlan_DifferentStructureDifferentHash(t *testing.T) {
	collscan := map[string]any{
		"queryPlanner": map[string]any{
			"winningPlan": map[string]any{"stage": "COLLSCAN"},
		},
	}
	ixscan := map[string]any{
		"queryPlanner": map[string]any{
			"winningPlan": map[string]any{
				"stage":      "FETCH",
				"inputStage": map[string]any{"stage": "IXSCAN", "keyPattern": map[string]any{"status": 1}},
			},
		},
	}
	h1 := querySignature(marshalJSON(obfuscateExplainPlan(collscan)))
	h2 := querySignature(marshalJSON(obfuscateExplainPlan(ixscan)))
	require.NotEqual(t, h1, h2, "different plan structures → different hash")
}

// --- parseLogLine ---

func TestParseLogLine_SlowQuery(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	raw := map[string]any{
		"t":   map[string]any{"$date": ts.Format(time.RFC3339Nano)},
		"msg": "Slow query",
		"attr": map[string]any{
			"ns":             "appdb.users",
			"type":           "command",
			"durationMillis": float64(125),
			"cpuNanos":       float64(1_000_000),
			"reslen":         float64(42),
			"keysExamined":   float64(2),
			"docsExamined":   float64(3),
			"nreturned":      float64(1),
			"command": map[string]any{
				"find":   "users",
				"filter": map[string]any{"age": float64(25)},
			},
		},
	}
	b, err := json.Marshal(raw)
	require.NoError(t, err)

	entry, ok := parseLogLine(string(b))
	require.True(t, ok)
	require.Equal(t, "appdb.users", entry.NS)
	require.Equal(t, "command", entry.Op)
	require.Equal(t, int64(125), entry.Millis)
	require.Equal(t, int64(1_000_000), entry.CPUNanos)
	require.Equal(t, int64(42), entry.ResponseLength)
	require.Equal(t, int64(2), entry.KeysExamined)
	require.Equal(t, int64(3), entry.DocsExamined)
	require.Equal(t, int64(1), entry.NReturned)
	require.NotEmpty(t, entry.Command)
	require.True(t, entry.TS.Equal(ts))
}

func TestParseLogLine_NotSlowQuery(t *testing.T) {
	_, ok := parseLogLine(`{"t":{"$date":"2026-01-02T03:04:05Z"},"msg":"Connection ended"}`)
	require.False(t, ok)
}

func TestParseLogLine_BadJSON(t *testing.T) {
	_, ok := parseLogLine("not json")
	require.False(t, ok)
}

func TestParseLogLine_MissingCommand(t *testing.T) {
	raw := `{"t":{"$date":"2026-01-02T03:04:05Z"},"msg":"Slow query","attr":{"ns":"x.y","durationMillis":1}}`
	_, ok := parseLogLine(raw)
	require.False(t, ok)
}

// --- getProfilingLevel ---

func TestGetProfilingLevel(t *testing.T) {
	cases := []struct {
		desc string
		ret  bson.M
		want int
	}{
		{"int32 was=1", bson.M{"was": int32(1)}, 1},
		{"int64 was=2", bson.M{"was": int64(2)}, 2},
		{"float64 was=0", bson.M{"was": float64(0)}, 0},
		{"missing was", bson.M{"ok": float64(1)}, 0},
		{"unknown type", bson.M{"was": "1"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			fc := &fakeClient{}
			fc.On("RunCommand", mock.Anything, "appdb", bson.M{"profile": -1}).Return(tc.ret, nil)
			s := newTestScraper(t, fc)
			level, err := s.getProfilingLevel(t.Context(), "appdb")
			require.NoError(t, err)
			require.Equal(t, tc.want, level)
		})
	}
}

func TestGetProfilingLevel_RunCommandError(t *testing.T) {
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, "appdb", bson.M{"profile": -1}).Return(bson.M(nil), errors.New("auth failed"))
	s := newTestScraper(t, fc)
	_, err := s.getProfilingLevel(t.Context(), "appdb")
	require.Error(t, err)
}

// --- scrapeTopQueryFromProfiler ---

func TestScrapeTopQueryFromProfiler_DisabledFallsBack(t *testing.T) {
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, "appdb", bson.M{"profile": -1}).Return(bson.M{"was": int32(0)}, nil)
	s := newTestScraper(t, fc)
	now := time.Now()
	_, used, err := s.scrapeTopQueryFromProfiler(t.Context(), "appdb", now.Add(-time.Minute), now, 20)
	require.NoError(t, err)
	require.False(t, used)
}

func TestScrapeTopQueryFromProfiler_EnabledReturnsRankedDocs(t *testing.T) {
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, "appdb", bson.M{"profile": -1}).Return(bson.M{"was": int32(1)}, nil)

	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	docs := []slowQueryEntry{
		{
			TS:      ts,
			NS:      "appdb.users",
			Op:      "insert",
			Millis:  100,
			Command: bson.D{{Key: "insert", Value: "users"}, {Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}}},
		},
	}
	// FindProfileDocs is now called with (ctx, dbName, sinceTime, upperBound, topN)
	fc.On("FindProfileDocs", mock.Anything, "appdb", mock.Anything, mock.Anything, mock.Anything).Return(docs, nil)

	s := newTestScraper(t, fc)
	now := time.Now()
	entries, used, err := s.scrapeTopQueryFromProfiler(t.Context(), "appdb", now.Add(-time.Minute), now, 20)
	require.NoError(t, err)
	require.True(t, used)
	require.Len(t, entries, 1)
	require.Equal(t, "appdb.users", entries[0].NS)
}

func TestScrapeTopQueryFromProfiler_EmptyReturnsNoEntries(t *testing.T) {
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, "appdb", bson.M{"profile": -1}).Return(bson.M{"was": int32(1)}, nil)
	fc.On("FindProfileDocs", mock.Anything, "appdb", mock.Anything, mock.Anything, mock.Anything).Return([]slowQueryEntry{}, nil)

	s := newTestScraper(t, fc)
	now := time.Now()
	entries, used, err := s.scrapeTopQueryFromProfiler(t.Context(), "appdb", now.Add(-time.Minute), now, 20)
	require.NoError(t, err)
	require.True(t, used)
	require.Empty(t, entries)
}

// --- scrapeTopQueryFromGetLog ---

func TestScrapeTopQueryFromGetLog_FiltersByDB(t *testing.T) {
	cmdJSON := func(ns, op string, ms int) string {
		raw := map[string]any{
			"t":   map[string]any{"$date": time.Now().UTC().Format(time.RFC3339Nano)},
			"msg": "Slow query",
			"attr": map[string]any{
				"ns":             ns,
				"type":           op,
				"durationMillis": float64(ms),
				"command":        map[string]any{"insert": "x", "documents": []any{map[string]any{"a": 1}}},
			},
		}
		b, _ := json.Marshal(raw)
		return string(b)
	}

	lines := []string{
		cmdJSON("appdb.users", "command", 100),
		cmdJSON("otherdb.things", "command", 200),
		cmdJSON("appdb.orders", "command", 300),
		`{"msg":"not slow"}`,
	}

	fc := &fakeClient{}
	fc.On("GetLog", mock.Anything).Return(bson.A{lines[0], lines[1], lines[2], lines[3]}, nil)

	s := newTestScraper(t, fc)
	dbSet := map[string]struct{}{"appdb": {}}
	now := time.Now()
	entries, err := s.scrapeTopQueryFromGetLog(t.Context(), dbSet, now.Add(-time.Minute), now.Add(time.Second), 20)
	require.NoError(t, err)
	// Two of the four log lines belong to the "appdb" namespace and should pass the filter.
	require.Len(t, entries, 2)
}

func TestScrapeTopQueryFromGetLog_AdvancesCursor(t *testing.T) {
	now := time.Now().UTC()
	t1 := now.Add(-30 * time.Second)
	t2 := now.Add(-5 * time.Second)

	mkLine := func(ts time.Time) string {
		raw := map[string]any{
			"t":   map[string]any{"$date": ts.Format(time.RFC3339Nano)},
			"msg": "Slow query",
			"attr": map[string]any{
				"ns":             "appdb.users",
				"type":           "command",
				"durationMillis": float64(50),
				"command":        map[string]any{"insert": "users", "documents": []any{map[string]any{"a": 1}}},
			},
		}
		b, _ := json.Marshal(raw)
		return string(b)
	}

	fc := &fakeClient{}
	fc.On("GetLog", mock.Anything).Return(bson.A{mkLine(t1), mkLine(t2)}, nil)

	s := newTestScraper(t, fc)
	dbSet := map[string]struct{}{"appdb": {}}
	// Both entries fall in the window (sinceTime is far in the past, upperBound is now).
	entries, err := s.scrapeTopQueryFromGetLog(t.Context(), dbSet, now.Add(-time.Minute), now, 20)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}

// --- retrieveQueryPlan ---

func TestRetrieveQueryPlan_NotExplainable(t *testing.T) {
	fc := &fakeClient{}
	s := newTestScraper(t, fc)

	e := &slowQueryEntry{
		NS:      "appdb.users",
		Op:      "insert",
		Command: bson.D{{Key: "insert", Value: "users"}},
	}
	obfuscated, _ := s.obfuscator.obfuscateCommand(e.Command)
	sig := querySignature(obfuscated)
	budget := defaultMaxExplainEachInterval
	plan, planHash := s.retrieveQueryPlan(t.Context(), e, sig, &budget)
	require.Empty(t, plan)
	require.Empty(t, planHash)

	if s.planCache != nil {
		v, ok := s.planCache.Get("appdb.users|" + sig)
		require.True(t, ok)
		require.Equal(t, queryPlanSentinel, v)
	}
}

func TestRetrieveQueryPlan_NoCommand(t *testing.T) {
	fc := &fakeClient{}
	s := newTestScraper(t, fc)
	e := &slowQueryEntry{NS: "appdb.users"}
	budget := defaultMaxExplainEachInterval
	plan, planHash := s.retrieveQueryPlan(t.Context(), e, "abc", &budget)
	require.Empty(t, plan)
	require.Empty(t, planHash)
}

func TestRetrieveQueryPlan_CachesSuccess(t *testing.T) {
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, "appdb", mock.Anything).Return(bson.M{
		"queryPlanner": bson.M{"winningPlan": bson.M{"stage": "COLLSCAN"}},
		"ok":           float64(1),
	}, nil)

	s := newTestScraper(t, fc)
	e := &slowQueryEntry{
		NS:      "appdb.users",
		Op:      "query",
		Command: bson.D{{Key: "find", Value: "users"}, {Key: "filter", Value: bson.D{{Key: "x", Value: 1}}}},
	}
	obfuscated, _ := s.obfuscator.obfuscateCommand(e.Command)
	sig := querySignature(obfuscated)

	budget := defaultMaxExplainEachInterval
	plan, planHash := s.retrieveQueryPlan(t.Context(), e, sig, &budget)
	require.NotEmpty(t, plan)
	require.NotEmpty(t, planHash)

	plan2, planHash2 := s.retrieveQueryPlan(t.Context(), e, sig, &budget)
	require.Equal(t, plan, plan2)
	require.Equal(t, planHash, planHash2)
	fc.AssertNumberOfCalls(t, "RunCommand", 1)
}

// --- processTopQueryEntries ---

func TestProcessTopQueryEntries_EmitsTopQueryEvent(t *testing.T) {
	fc := &fakeClient{}
	s := newTestScraper(t, fc)

	entries := []slowQueryEntry{
		{
			TS:             time.Now(),
			NS:             "appdb.users",
			Op:             "insert",
			Millis:         100,
			CPUNanos:       1_000_000,
			ResponseLength: 10,
			KeysExamined:   1,
			DocsExamined:   1,
			NReturned:      1,
			Command:        bson.D{{Key: "insert", Value: "users"}, {Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}}},
		},
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	s.processTopQueryEntries(t.Context(), entries, now, defaultMaxExplainEachInterval)

	rb := s.lb.NewResourceBuilder()
	setResourceAttributes(rb, "localhost", 27017, nil, replicaSetIdentity{})
	s.lb.EmitForResource(metadata.WithLogsResource(rb.Emit()))

	logs := s.lb.Emit()
	require.Equal(t, 1, logs.ResourceLogs().Len())
	sl := logs.ResourceLogs().At(0).ScopeLogs().At(0)
	require.Equal(t, 1, sl.LogRecords().Len())

	attrs := sl.LogRecords().At(0).Attributes()

	v, ok := attrs.Get("db.system.name")
	require.True(t, ok)
	require.Equal(t, "mongodb", v.AsString())

	v, ok = attrs.Get("db.namespace")
	require.True(t, ok)
	require.Equal(t, "appdb", v.AsString())

	v, ok = attrs.Get("db.collection.name")
	require.True(t, ok)
	require.Equal(t, "users", v.AsString())

	v, ok = attrs.Get("mongodb.operation.type")
	require.True(t, ok)
	require.Equal(t, "insert", v.AsString())

	_, hasCount := attrs.Get("mongodb.operation.count")
	require.False(t, hasCount)
	_, hasMax := attrs.Get("mongodb.operation.max_duration")
	require.False(t, hasMax)
	_, hasMean := attrs.Get("mongodb.operation.mean_duration")
	require.False(t, hasMean)
}

func TestProcessTopQueryEntries_EmitsCommentAndTruncated(t *testing.T) {
	fc := &fakeClient{}
	s := newTestScraper(t, fc)

	entries := []slowQueryEntry{
		{
			TS:     time.Now(),
			NS:     "appdb.users",
			Op:     "insert",
			Millis: 100,
			Command: bson.D{
				{Key: "insert", Value: "users"},
				{Key: "documents", Value: bson.A{bson.D{{Key: "a", Value: 1}}}},
				{Key: "comment", Value: "app=checkout"},
				{Key: "$truncated", Value: "..."},
			},
		},
	}

	s.processTopQueryEntries(t.Context(), entries, pcommon.NewTimestampFromTime(time.Now()), defaultMaxExplainEachInterval)

	rb := s.lb.NewResourceBuilder()
	setResourceAttributes(rb, "localhost", 27017, nil, replicaSetIdentity{})
	s.lb.EmitForResource(metadata.WithLogsResource(rb.Emit()))

	logs := s.lb.Emit()
	require.Equal(t, 1, logs.ResourceLogs().Len())
	attrs := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

	v, ok := attrs.Get("mongodb.query.truncated")
	require.True(t, ok)
	require.True(t, v.Bool())

	v, ok = attrs.Get("mongodb.operation.comment")
	require.True(t, ok)
	require.Equal(t, 1, v.Slice().Len())
	require.Equal(t, "app=checkout", v.Slice().At(0).AsString())
}

func TestProcessTopQueryEntries_EmitsCursorAndOriginatingCommand(t *testing.T) {
	fc := &fakeClient{}
	s := newTestScraper(t, fc)

	entries := []slowQueryEntry{
		{
			TS:                 time.Now(),
			NS:                 "appdb.users",
			Op:                 "getmore",
			Millis:             100,
			Command:            bson.D{{Key: "getMore", Value: int64(42)}, {Key: "collection", Value: "users"}},
			CursorID:           123456789,
			OriginatingCommand: bson.D{{Key: "find", Value: "users"}, {Key: "filter", Value: bson.D{{Key: "status", Value: "active"}}}},
		},
	}

	s.processTopQueryEntries(t.Context(), entries, pcommon.NewTimestampFromTime(time.Now()), defaultMaxExplainEachInterval)

	rb := s.lb.NewResourceBuilder()
	setResourceAttributes(rb, "localhost", 27017, nil, replicaSetIdentity{})
	s.lb.EmitForResource(metadata.WithLogsResource(rb.Emit()))

	logs := s.lb.Emit()
	require.Equal(t, 1, logs.ResourceLogs().Len())
	attrs := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

	v, ok := attrs.Get("mongodb.cursor.id")
	require.True(t, ok)
	require.Equal(t, "123456789", v.AsString())

	v, ok = attrs.Get("mongodb.cursor.originating_command")
	require.True(t, ok)
	require.NotEmpty(t, v.AsString())
	require.Contains(t, v.AsString(), "find")
}

func TestProcessTopQueryEntries_EmitsEventForEmptyCommand(t *testing.T) {
	fc := &fakeClient{}
	s := newTestScraper(t, fc)

	entries := []slowQueryEntry{
		{NS: "appdb.users", Op: "query", Millis: 100, Command: bson.D{}},
	}
	s.processTopQueryEntries(t.Context(), entries, pcommon.NewTimestampFromTime(time.Now()), defaultMaxExplainEachInterval)

	require.Equal(t, 1, s.lb.Emit().ResourceLogs().Len())
}

// --- scrapeTopQueryLogs (end-to-end) ---

func TestDoScrapeTopQueryLogs_MergesProfilerAndGetLog(t *testing.T) {
	fc := &fakeClient{}

	serverNow := time.Now().UTC()
	fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{
		"host":      "mongo-host:27017",
		"localTime": bson.DateTime(serverNow.UnixMilli()),
	}, nil)
	fc.On("ListDatabaseNames", mock.Anything, bson.M{}, mock.Anything).Return([]string{"profiled", "unprofiled", "admin"}, nil)

	// profiled DB: profiler enabled, returns 1 slow doc.
	fc.On("RunCommand", mock.Anything, "profiled", bson.M{"profile": -1}).Return(bson.M{"was": int32(1)}, nil)
	profilerDocs := []slowQueryEntry{
		{
			TS:      serverNow.Add(-5 * time.Second),
			NS:      "profiled.orders",
			Op:      "command",
			Millis:  500,
			Command: bson.D{{Key: "aggregate", Value: "orders"}, {Key: "pipeline", Value: bson.A{}}},
		},
	}
	fc.On("FindProfileDocs", mock.Anything, "profiled", mock.Anything, mock.Anything, mock.Anything).Return(profilerDocs, nil)

	// unprofiled DB: profiler disabled, falls back to getLog.
	fc.On("RunCommand", mock.Anything, "unprofiled", bson.M{"profile": -1}).Return(bson.M{"was": int32(0)}, nil)

	logLine := func(ns string, ms int) string {
		raw := map[string]any{
			"t":   map[string]any{"$date": serverNow.Add(-3 * time.Second).Format(time.RFC3339Nano)},
			"msg": "Slow query",
			"attr": map[string]any{
				"ns":             ns,
				"type":           "command",
				"durationMillis": float64(ms),
				"command":        map[string]any{"insert": "users", "documents": []any{map[string]any{"a": 1}}},
			},
		}
		b, _ := json.Marshal(raw)
		return string(b)
	}
	fc.On("GetLog", mock.Anything).Return(bson.A{logLine("unprofiled.users", 250)}, nil)

	// explain call fired for the profiler entry (aggregate is explainable).
	fc.On("RunCommand", mock.Anything, "profiled", mock.Anything).Return(bson.M{
		"queryPlanner": bson.M{"winningPlan": bson.M{"stage": "COLLSCAN"}},
		"ok":           float64(1),
	}, nil)

	s := newTestScraper(t, fc)
	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)

	require.Equal(t, 1, logs.ResourceLogs().Len())
	sl := logs.ResourceLogs().At(0).ScopeLogs().At(0)
	require.Equal(t, 2, sl.LogRecords().Len(), "expected one event from profiler and one from getLog")

	namespaces := make(map[string]struct{}, 2)
	for i := 0; i < sl.LogRecords().Len(); i++ {
		v, ok := sl.LogRecords().At(i).Attributes().Get("db.namespace")
		require.True(t, ok)
		namespaces[v.AsString()] = struct{}{}
	}
	require.Contains(t, namespaces, "profiled")
	require.Contains(t, namespaces, "unprofiled")

	// admin is a system DB and must never be scraped.
	fc.AssertNotCalled(t, "RunCommand", mock.Anything, "admin", bson.M{"profile": -1})

	// Cursor advanced for the next scrape.
	require.False(t, s.lastScrapeTime.IsZero())
	require.False(t, s.lastTopQueryExecution.IsZero())
}

func TestDoScrapeTopQueryLogs_SelfGateSkipsCollection(t *testing.T) {
	fc := &fakeClient{}
	s := newTestScraper(t, fc)
	s.config.TopQueryCollection.CollectionInterval = time.Hour
	s.lastTopQueryExecution = time.Now()

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, 0, logs.ResourceLogs().Len())

	// No client calls should have been made when the gate skips.
	fc.AssertNotCalled(t, "ServerStatus", mock.Anything, mock.Anything)
	fc.AssertNotCalled(t, "ListDatabaseNames", mock.Anything, mock.Anything)
	fc.AssertNotCalled(t, "GetLog", mock.Anything)
}

func TestScrapeTopQueryLogsResourceAttributes(t *testing.T) {
	fc := &fakeClient{}
	serverNow := time.Now().UTC()
	fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{
		"host":      "mongo-host:27017",
		"localTime": bson.DateTime(serverNow.UnixMilli()),
	}, nil)
	fc.On("ListDatabaseNames", mock.Anything, bson.M{}, mock.Anything).Return([]string{"appdb"}, nil)
	// profiler disabled — falls back to getLog
	fc.On("RunCommand", mock.Anything, "appdb", bson.M{"profile": -1}).Return(bson.M{"was": int32(0)}, nil)
	logEntry, _ := json.Marshal(map[string]any{
		"t":   map[string]any{"$date": serverNow.Add(-3 * time.Second).Format(time.RFC3339Nano)},
		"msg": "Slow query",
		"attr": map[string]any{
			"ns":             "appdb.col",
			"type":           "command",
			"durationMillis": float64(300),
			"command":        map[string]any{"find": "col"},
		},
	})
	fc.On("GetLog", mock.Anything).Return(bson.A{string(logEntry)}, nil)

	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.MaxExplainEachInterval = 0
	cfg.LogsBuilderConfig.ResourceAttributes.ServiceName.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.ServiceNamespace.Enabled = true

	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	s.client = fc

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())

	attrs := logs.ResourceLogs().At(0).Resource().Attributes()

	svcName, ok := attrs.Get("service.name")
	require.True(t, ok, "service.name resource attribute missing")
	require.Equal(t, defaultServiceName, svcName.Str())

	svcNS, ok := attrs.Get("service.namespace")
	require.True(t, ok, "service.namespace resource attribute missing")
	require.Empty(t, svcNS.Str())
}

// --- top queries from every member ---

// memberTopQueryClient returns a client for the member at host, with the profiler off and one slow
// query on appdb in its log, read at serverNow.
func memberTopQueryClient(host string, serverNow time.Time, millis int) *fakeClient {
	return memberTopQueryClientReporting(host, host, serverNow, millis)
}

// memberTopQueryClientReporting returns a client for member me of replica set rs0, or for a server
// outside any replica set when me is empty, that reports host as its own location, with one slow
// query of the given duration in its log.
func memberTopQueryClientReporting(me, host string, serverNow time.Time, millis int) *fakeClient {
	fc := &fakeClient{}
	status := bson.M{
		"host":      host,
		"localTime": bson.DateTime(serverNow.UnixMilli()),
	}
	if me != "" {
		status["repl"] = bson.M{"setName": "rs0", "me": me}
	}
	fc.On("ServerStatus", mock.Anything, "admin").Return(status, nil)
	fc.On("ListDatabaseNames", mock.Anything, bson.M{}, mock.Anything).Return([]string{"appdb"}, nil)
	fc.On("RunCommand", mock.Anything, "appdb", bson.M{"profile": -1}).Return(bson.M{"was": int32(0)}, nil)
	line, _ := json.Marshal(map[string]any{
		"t":   map[string]any{"$date": serverNow.Add(-3 * time.Second).Format(time.RFC3339Nano)},
		"msg": "Slow query",
		"attr": map[string]any{
			"ns":             "appdb.orders",
			"type":           "command",
			"durationMillis": float64(millis),
			"command":        map[string]any{"find": "orders"},
		},
	})
	fc.On("GetLog", mock.Anything).Return(bson.A{string(line)}, nil)
	return fc
}

func newTopQueryTestConfig() *Config {
	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.MaxExplainEachInterval = 0
	return cfg
}

// logRecordsByServerAddress returns the server.address of each resource in logs, with its number of
// log records.
func logRecordsByServerAddress(t *testing.T, logs plog.Logs) map[string]int {
	t.Helper()
	got := make(map[string]int, logs.ResourceLogs().Len())
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		rl := logs.ResourceLogs().At(i)
		addr, ok := rl.Resource().Attributes().Get("server.address")
		require.True(t, ok, "server.address resource attribute missing")
		events := 0
		for j := 0; j < rl.ScopeLogs().Len(); j++ {
			events += rl.ScopeLogs().At(j).LogRecords().Len()
		}
		got[addr.Str()] += events
	}
	return got
}

// serviceInstanceIDs returns the distinct service.instance.id values of the resources in logs.
func serviceInstanceIDs(t *testing.T, logs plog.Logs) map[string]struct{} {
	t.Helper()
	ids := make(map[string]struct{}, logs.ResourceLogs().Len())
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		id, ok := logs.ResourceLogs().At(i).Resource().Attributes().Get("service.instance.id")
		require.True(t, ok, "service.instance.id resource attribute missing")
		ids[id.Str()] = struct{}{}
	}
	return ids
}

func TestTopQueriesFromEveryMember(t *testing.T) {
	serverNow := time.Now().UTC()
	main := &fakeClient{}
	main.On("RunCommand", mock.Anything, "admin", bson.M{"hello": 1}).
		Return(bson.M{"setName": "rs0", "me": "a:27017", "hosts": bson.A{"a:27017", "b:27017", "c:27017"}}, nil)
	members := map[string]*fakeClient{
		"a:27017": memberTopQueryClient("a:27017", serverNow, 300),
		"b:27017": memberTopQueryClient("b:27017", serverNow, 200),
		"c:27017": memberTopQueryClient("c:27017", serverNow, 100),
	}
	setNewClient(t, func(cfg *Config, secondary bool) (client, error) {
		if !secondary {
			return main, nil
		}
		return members[cfg.Hosts[0].Endpoint], nil
	})

	cfg := newTopQueryTestConfig()
	cfg.ClusterDiscovery.Enabled = true
	s := newTopQueryScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, s.start(t.Context(), componenttest.NewNopHost()))
	require.Len(t, s.memberTopQueries, 3)

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)

	// Each member reports the slow query it ran, under its own resource, whatever its role.
	require.Equal(t, map[string]int{"a": 1, "b": 1, "c": 1}, logRecordsByServerAddress(t, logs))
	// The main client, which follows the primary, would report the primary a second time.
	main.AssertNotCalled(t, "ServerStatus", mock.Anything, mock.Anything)
	main.AssertNotCalled(t, "GetLog", mock.Anything)
	// Each member keeps its own collection window.
	for _, ms := range s.memberTopQueries {
		require.False(t, ms.lastScrapeTime.IsZero())
	}
	require.False(t, s.lastTopQueryExecution.IsZero())
}

func TestTopQueriesFromOtherMembersWhenOneFails(t *testing.T) {
	core, observed := observer.New(zap.WarnLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	s := newMongodbScraper(settings, newTopQueryTestConfig())
	s.collectsTopQueries = true

	serverNow := time.Now().UTC()
	down := &fakeClient{}
	down.On("ServerStatus", mock.Anything, "admin").Return(bson.M(nil), errors.New("connection refused"))
	for _, m := range []*member{
		{host: "a:27017", client: memberTopQueryClient("a:27017", serverNow, 300)},
		{host: "b:27017", client: down},
	} {
		s.members = append(s.members, m)
		s.memberTopQueries = append(s.memberTopQueries, s.newMemberTopQueryScraper(m))
	}

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err, "a member that fails must not fail the scrape for the others")
	require.Equal(t, map[string]int{"a": 1}, logRecordsByServerAddress(t, logs))

	warnings := observed.FilterMessage("failed to collect from replica set member, its data is missing until it recovers").All()
	require.Len(t, warnings, 1)
	require.Equal(t, "b:27017", warnings[0].ContextMap()["host"])
}

// TestTopQueriesComeFromTheConfiguredHostWithoutClusterDiscovery covers a top query configuration
// without cluster_discovery, as every configuration before it was: top queries come only from the
// node the configured connection reaches, and no member is connected to, so its explain calls,
// events and load on the secondaries are what they were.
func TestTopQueriesComeFromTheConfiguredHostWithoutClusterDiscovery(t *testing.T) {
	serverNow := time.Now().UTC()
	main := memberTopQueryClient("main:27017", serverNow, 300)
	main.On("RunCommand", mock.Anything, "admin", bson.M{"hello": 1}).
		Return(bson.M{"setName": "rs0", "me": "a:27017", "hosts": bson.A{"a:27017", "b:27017", "c:27017"}}, nil)
	setNewClient(t, func(_ *Config, secondary bool) (client, error) {
		require.False(t, secondary, "no member is connected to")
		return main, nil
	})

	s := newTopQueryScraper(receivertest.NewNopSettings(metadata.Type), newTopQueryTestConfig())
	require.NoError(t, s.start(t.Context(), componenttest.NewNopHost()))
	require.Empty(t, s.members)
	require.Empty(t, s.memberTopQueries)

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]int{"main": 1}, logRecordsByServerAddress(t, logs))
	main.AssertNotCalled(t, "RunCommand", mock.Anything, "admin", bson.M{"hello": 1})
}

// TestTopQueriesRecordNothingFromAnotherMember covers a member whose client reaches another member
// after start, for example once its name or address is given to that member: nothing more is read
// from that server, so its slow queries are not reported twice, and the member's failure is logged.
func TestTopQueriesRecordNothingFromAnotherMember(t *testing.T) {
	core, observed := observer.New(zap.WarnLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	cfg := newTopQueryTestConfig()
	cfg.ClusterDiscovery.Enabled = true
	s := newTopQueryScraper(settings, cfg)

	serverNow := time.Now().UTC()
	moved := memberTopQueryClient("c:27017", serverNow, 200)
	for _, m := range []*member{
		{host: "a:27017", set: "rs0", client: memberTopQueryClient("a:27017", serverNow, 300)},
		{host: "b:27017", set: "rs0", client: moved},
	} {
		s.members = append(s.members, m)
		s.memberTopQueries = append(s.memberTopQueries, s.newMemberTopQueryScraper(m))
	}

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]int{"a": 1}, logRecordsByServerAddress(t, logs))
	moved.AssertNotCalled(t, "ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything)
	moved.AssertNotCalled(t, "GetLog", mock.Anything)

	warnings := observed.FilterMessage("failed to collect from replica set member, its data is missing until it recovers").All()
	require.Len(t, warnings, 1)
	require.Equal(t, "b:27017", warnings[0].ContextMap()["host"])
	require.Contains(t, warnings[0].ContextMap()["error"], `now reaches member "c:27017" of replica set "rs0"`)
}

// TestTopQueriesNameMembersThatReportTheSameHost covers members started with the same host name, as
// containers can be, so that they report the same location for themselves: with cluster_discovery,
// each member's top queries are reported under its name in the replica set, apart from the others'.
func TestTopQueriesNameMembersThatReportTheSameHost(t *testing.T) {
	cfg := newTopQueryTestConfig()
	cfg.ClusterDiscovery.Enabled = true
	s := newTopQueryScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	serverNow := time.Now().UTC()
	for _, name := range []string{"mongo1:27017", "mongo2:27017"} {
		m := &member{host: name, set: "rs0", client: memberTopQueryClientReporting(name, "mongo:27017", serverNow, 300)}
		s.members = append(s.members, m)
		s.memberTopQueries = append(s.memberTopQueries, s.newMemberTopQueryScraper(m))
	}

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]int{"mongo1": 1, "mongo2": 1}, logRecordsByServerAddress(t, logs))
	require.Len(t, serviceInstanceIDs(t, logs), 2, "each member has its own service.instance.id")
}

// TestTopQueriesFromTheOnlyConfiguredServerUseItsEndpoint covers top queries read over the main
// client from the only configured server, a mongos router outside any replica set: with
// cluster_discovery, they are reported under its configured endpoint, as its metrics are, rather than
// under the location it reports for itself.
func TestTopQueriesFromTheOnlyConfiguredServerUseItsEndpoint(t *testing.T) {
	cfg := newTopQueryTestConfig()
	cfg.ClusterDiscovery.Enabled = true
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "mongos1.example.com:27017"}}
	s := newTopQueryScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	s.client = memberTopQueryClientReporting("", "shared-host:27017", time.Now().UTC(), 300)

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]int{"mongos1.example.com": 1}, logRecordsByServerAddress(t, logs))
}

// --- keysOf helper ---

func keysOf(d bson.D) []string {
	out := make([]string, 0, len(d))
	for _, e := range d {
		out = append(out, e.Key)
	}
	return out
}

// TestTopQueriesDoNotReadTheIDUnderOverride covers an override_value for mongodb.replica_set.id
// on top queries: it replaces whatever would be read, so replSetGetConfig is not sent.
func TestTopQueriesDoNotReadTheIDUnderOverride(t *testing.T) {
	fc := &fakeClient{}
	serverNow := time.Now().UTC()
	fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{
		"host":      "mongo-host:27017",
		"localTime": bson.DateTime(serverNow.UnixMilli()),
		"repl":      bson.M{"setName": "rs0", "me": "mongo-host:27017"},
	}, nil)
	fc.On("ListDatabaseNames", mock.Anything, bson.M{}, mock.Anything).Return([]string{"appdb"}, nil)
	fc.On("RunCommand", mock.Anything, "appdb", bson.M{"profile": -1}).Return(bson.M{"was": int32(0)}, nil)
	logEntry, _ := json.Marshal(map[string]any{
		"t":    map[string]any{"$date": serverNow.Add(-3 * time.Second).Format(time.RFC3339Nano)},
		"msg":  "Slow query",
		"attr": map[string]any{"ns": "appdb.col", "type": "command", "durationMillis": float64(300), "command": map[string]any{"find": "col"}},
	})
	fc.On("GetLog", mock.Anything).Return(bson.A{string(logEntry)}, nil)

	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.TopQueryCollection.MaxExplainEachInterval = 0
	cfg.LogsBuilderConfig.ResourceAttributes.MongodbReplicaSetID.Enabled = true
	cfg.LogsBuilderConfig.ResourceAttributes.MongodbReplicaSetID.OverrideValue = new("fixed-id")
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	s.client = fc

	logs, err := s.scrapeTopQueryLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, logs.ResourceLogs().Len())
	id, _ := logs.ResourceLogs().At(0).Resource().Attributes().Get("mongodb.replica_set.id")
	require.Equal(t, "fixed-id", id.Str())
	fc.AssertNotCalled(t, "RunCommand", mock.Anything, adminDatabase, bson.M{"replSetGetConfig": 1})
}
