// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oracledbreceiver

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/oracledbreceiver/internal/metadata"
)

type planFixture struct {
	scraper.Logs
	metrics []metricRow
	plans   []metricRow
	calls   []capturedCall
	fail    bool
}

func newPlanFixture(t *testing.T, split bool, ttl time.Duration, size int) *planFixture {
	t.Helper()
	f := &planFixture{}
	require.NoError(t, json.Unmarshal(readFile("oracleQueryMetricsData.txt"), &f.metrics))
	metric := f.metrics[0]
	metric[queryExecutionMetric], metric[elapsedTimeMetric] = "0", "0"
	f.plans = []metricRow{{childAddressAttr: metric[childAddressAttr], "OPERATION": "SELECT STATEMENT"}}
	if ttl > 0 {
		for _, k := range []string{sqlIDAttr, childNumberAttr, planHashValueAttr} {
			f.plans[0][k] = metric[k]
		}
	}

	provider := func(_ *sql.DB, query string, _ *zap.Logger) dbClient {
		if !strings.Contains(query, SQLPlanTable) {
			return rowClient(f.metrics)
		}
		assert.Equal(t, ttl > 0, strings.Contains(query, "SQL_ID, CHILD_NUMBER, PLAN_HASH_VALUE"))
		if f.fail {
			return errClient()
		}
		return &capturingClient{sql: query, calls: &f.calls, respFn: func(args []any) []metricRow {
			assert.Equal(t, len(args), strings.Count(query, "HEXTORAW("))
			return cloneRows(f.plans)
		}}
	}
	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled = split
	cfg.TopQueryCollection.CollectionInterval = 0
	cfg.TopQueryCollection.QueryPlanCacheTTL = ttl
	cfg.TopQueryCollection.QueryPlanCacheSize = size
	cache, err := lru.New[string, map[string]int64](100)
	require.NoError(t, err)
	lb := metadata.NewLogsBuilder(cfg.LogsBuilderConfig, receivertest.NewNopSettings(metadata.Type))
	f.Logs, err = newLogsScraper(lb, cfg.LogsBuilderConfig, cfg.ControllerConfig, zap.NewNop(),
		func() (*sql.DB, error) { return nil, nil }, provider, "oraclehost:1521/ORCL", cache,
		cfg.TopQueryCollection, cfg.QuerySample, cfg.SessionWaitEvent, "oraclehost:1521", nil, nil, cfg.ProcedureMetrics)
	require.NoError(t, err)
	require.NoError(t, f.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, f.Shutdown(t.Context())) })

	// Warm the delta cache without fetching a plan.
	require.Empty(t, f.scrape(t))
	require.Empty(t, f.calls)
	return f
}

func (f *planFixture) scrape(t *testing.T) []plog.LogRecord {
	t.Helper()
	for _, row := range f.metrics {
		n, err := strconv.Atoi(row[queryExecutionMetric])
		require.NoError(t, err)
		row[queryExecutionMetric] = strconv.Itoa(n + 1)
	}
	logs, err := f.ScrapeLogs(t.Context())
	if f.fail {
		require.ErrorIs(t, err, errQuery)
	} else {
		require.NoError(t, err)
	}
	return logRecordsFrom(logs)
}

func TestQueryPlanCacheDisabled(t *testing.T) {
	f := newPlanFixture(t, false, 0, 0)
	for range 2 {
		records := f.scrape(t)
		require.Len(t, records, 1)
		plan, ok := records[0].Attributes().Get("oracledb.query_plan")
		require.True(t, ok)
		assert.JSONEq(t, `[{"OPERATION":"SELECT STATEMENT"}]`, plan.Str())
	}
	require.Len(t, f.calls, 2)
	for _, call := range f.calls {
		assert.Equal(t, fmt.Sprintf(oracleQueryPlanDataSQL, "", "HEXTORAW(:1)"), call.sql)
		assert.Equal(t, []any{f.metrics[0][childAddressAttr]}, call.args)
	}
}

func TestQueryPlanCacheExpiry(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprintf("separate_event=%t", split), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newPlanFixture(t, split, 4*time.Minute, 2)
				for tick := 1; tick <= 10; tick++ {
					time.Sleep(time.Minute)
					records := f.scrape(t)
					refresh := tick == 1 || tick == 5 || tick == 9
					var topCount int
					var plans []string
					for _, r := range records {
						plan, ok := r.Attributes().Get("oracledb.query_plan")
						if r.EventName() == "db.server.top_query" {
							topCount++
							executions, _ := r.Attributes().Get("oracledb.executions")
							assert.Equal(t, int64(1), executions.Int())
							assert.Equal(t, refresh && !split, ok)
						} else {
							require.Equal(t, "db.server.query_plan", r.EventName())
							require.True(t, split)
							require.True(t, ok)
						}
						if ok {
							plans = append(plans, plan.Str())
						}
					}
					assert.Equal(t, 1, topCount)
					if refresh {
						require.Len(t, plans, 1)
						assert.JSONEq(t, fmt.Sprintf(`[{"OPERATION":%q}]`, f.plans[0]["OPERATION"]), plans[0])
					} else {
						assert.Empty(t, plans)
					}
					// The plan can change under the same hash. Hits must not extend the TTL.
					f.plans[0]["OPERATION"] = "INDEX RANGE SCAN"
				}
				require.Len(t, f.calls, 3)
			})
		})
	}
}

func TestQueryPlanCacheRefetch(t *testing.T) {
	f := newPlanFixture(t, true, time.Hour, 2)
	m, p := f.metrics[0], f.plans[0]
	require.Len(t, f.scrape(t), 2)
	for _, attr := range []string{planHashValueAttr, childAddressAttr, lastLoadTimeAttr, dbNamespaceAttr} {
		m[attr] += "1"
		if _, ok := p[attr]; ok {
			p[attr] = m[attr]
		}
		require.Len(t, f.scrape(t), 2, attr)
		require.Len(t, f.scrape(t), 1, attr)
	}
	m[queryExecutionMetric] = "0"
	require.Empty(t, f.scrape(t)) // A counter reset invalidates the previous snapshot.
	require.Len(t, f.scrape(t), 2)
	for _, hash := range []string{"0", ""} {
		m[planHashValueAttr], p[planHashValueAttr] = hash, hash
		for range 2 {
			require.Len(t, f.scrape(t), 2)
		}
	}
}

func TestQueryPlanCacheRetry(t *testing.T) {
	f := newPlanFixture(t, true, time.Hour, 2)
	f.fail = true
	require.Len(t, f.scrape(t), 1)
	f.fail = false
	require.Len(t, f.scrape(t), 2)
	m := f.metrics[0]
	hash := m[planHashValueAttr]
	m[planHashValueAttr] = "42"
	f.fail = true
	require.Len(t, f.scrape(t), 1)
	f.fail = false
	// A failed refresh must invalidate even the previous hash.
	m[planHashValueAttr] = hash
	require.Len(t, f.scrape(t), 2)
	m[planHashValueAttr] = "42"
	// The old cursor still owns the address in the plan result.
	require.Len(t, f.scrape(t), 1)
	f.plans[0][planHashValueAttr] = "42"
	require.Len(t, f.scrape(t), 2)
	require.Len(t, f.scrape(t), 1)
}

func TestQueryPlanCacheFailedScrape(t *testing.T) {
	f := newPlanFixture(t, true, time.Hour, 2)
	// A malformed metric fails the scrape even though the plan query succeeded.
	f.metrics[0][queryExecutionMetric] = "2"
	f.metrics[0][applicationWaitTimeMetric] = "invalid"
	logs, err := f.ScrapeLogs(t.Context())
	require.ErrorIs(t, err, strconv.ErrSyntax)
	require.Len(t, logRecordsFrom(logs), 2)
	f.metrics[0][applicationWaitTimeMetric] = "0"
	require.Len(t, f.scrape(t), 2)
	require.Len(t, f.scrape(t), 1)
}

func TestQueryPlanCachePartialBatchAndEviction(t *testing.T) {
	f := newPlanFixture(t, true, time.Hour, 2)
	a, planA := f.metrics[0], f.plans[0]
	b, planB := maps.Clone(a), maps.Clone(planA)
	b[childNumberAttr], planB[childNumberAttr] = "1", "1"
	b[childAddressAttr], planB[childAddressAttr] = "BB", "BB"
	f.metrics = []metricRow{a, b}
	require.Len(t, f.scrape(t), 2) // B warms up.
	a[elapsedTimeMetric] = "1"
	a[lastLoadTimeAttr] = "2026-01-01T13:00:00Z"
	require.Len(t, f.scrape(t), 3) // Only A has plan rows.
	require.Len(t, f.calls, 2)
	require.Equal(t, []any{a[childAddressAttr], "BB"}, f.calls[1].args)
	f.plans = []metricRow{planB}
	require.Len(t, f.scrape(t), 3)
	require.Len(t, f.calls, 3)
	require.Equal(t, []any{"BB"}, f.calls[2].args)

	c, planC := maps.Clone(a), maps.Clone(planA)
	c[childNumberAttr], planC[childNumberAttr] = "2", "2"
	c[childAddressAttr], planC[childAddressAttr] = "CC", "CC"
	f.metrics = []metricRow{a, c}
	require.Len(t, f.scrape(t), 1) // Touch A and warm up C.
	f.plans = []metricRow{planC}
	require.Len(t, f.scrape(t), 3) // C evicts B.
	require.Len(t, f.calls, 4)
	require.Equal(t, []any{"CC"}, f.calls[3].args)
	f.metrics, f.plans = []metricRow{a, b}, []metricRow{planB}
	require.Len(t, f.scrape(t), 3)
	require.Len(t, f.calls, 5)
	require.Equal(t, []any{"BB"}, f.calls[4].args)
}

func TestQueryPlanCacheDuplicateChildAddress(t *testing.T) {
	for _, ttl := range []time.Duration{0, time.Hour} {
		t.Run(fmt.Sprintf("ttl=%s", ttl), func(t *testing.T) {
			f := newPlanFixture(t, true, ttl, 10)
			rowA := maps.Clone(f.metrics[0])
			rowB := maps.Clone(f.metrics[0])
			rowA[queryExecutionMetric], rowA[elapsedTimeMetric] = "10", "100"
			rowB[queryExecutionMetric], rowB[elapsedTimeMetric] = "11", "200"
			f.metrics = []metricRow{rowA, rowB}

			logs, err := f.ScrapeLogs(t.Context())
			require.NoError(t, err)
			var topCount, planCount int
			for _, r := range logRecordsFrom(logs) {
				switch r.EventName() {
				case "db.server.top_query":
					topCount++
				case "db.server.query_plan":
					planCount++
					plan, ok := r.Attributes().Get("oracledb.query_plan")
					require.True(t, ok)
					assert.JSONEq(t, `[{"OPERATION":"SELECT STATEMENT"}]`, plan.Str())
				}
			}
			assert.Equal(t, 2, topCount)
			assert.Equal(t, 2, planCount)
		})
	}
}

func TestQueryPlanCacheEncodePlanNoMutation(t *testing.T) {
	planCache, err := lru.New[planCacheKey, planSnapshot](4)
	require.NoError(t, err)
	s := &oracleScraper{planCache: planCache, logger: zap.NewNop()}
	hit := &queryMetricCacheHit{sqlID: "sql1", childNumber: "0", planHashValue: "100"}
	rows := []metricRow{
		{sqlIDAttr: "sql1", childNumberAttr: "0", planHashValueAttr: "100", "OPERATION": "SELECT STATEMENT"},
		{sqlIDAttr: "sql1", childNumberAttr: "0", planHashValueAttr: "999", "OPERATION": "TABLE ACCESS"},
	}
	original := cloneRows(rows)

	plan, hasPlan := s.encodeQueryPlan(hit, rows)
	assert.Empty(t, plan)
	assert.False(t, hasPlan)
	assert.Equal(t, original, rows)

	rows[1][planHashValueAttr] = "100"
	original = cloneRows(rows)
	plan, hasPlan = s.encodeQueryPlan(hit, rows)
	assert.True(t, hasPlan)
	assert.JSONEq(t, `[{"OPERATION":"SELECT STATEMENT"},{"OPERATION":"TABLE ACCESS"}]`, plan)
	assert.Equal(t, original, rows)
}

func TestQueryPlanCacheOverflowRetainsSlowest(t *testing.T) {
	f := newPlanFixture(t, true, time.Hour, 1)
	slow, planSlow := f.metrics[0], f.plans[0]
	fast, planFast := maps.Clone(slow), maps.Clone(planSlow)
	fast[childNumberAttr], planFast[childNumberAttr] = "1", "1"
	fast[childAddressAttr], planFast[childAddressAttr] = "BB", "BB"
	f.metrics = []metricRow{slow, fast}
	f.plans = []metricRow{planSlow, planFast}

	// Warm fast in metricCache (slow was already warmed in newPlanFixture).
	require.Len(t, f.scrape(t), 2)
	// Invalidate slow so both cursors miss in the same batch.
	slow[lastLoadTimeAttr] = "2026-01-01T13:00:00Z"
	slow[elapsedTimeMetric] = "500"
	fast[elapsedTimeMetric] = "100"
	require.Len(t, f.scrape(t), 4)
	require.Len(t, f.calls, 2)
	require.Equal(t, []any{slow[childAddressAttr], "BB"}, f.calls[1].args)

	// Capacity is 1: slow (higher elapsed time) stays cached while fast is evicted.
	slow[elapsedTimeMetric] = "600"
	fast[elapsedTimeMetric] = "150"
	require.Len(t, f.scrape(t), 3)
	require.Len(t, f.calls, 3)
	require.Equal(t, []any{"BB"}, f.calls[2].args)
}
