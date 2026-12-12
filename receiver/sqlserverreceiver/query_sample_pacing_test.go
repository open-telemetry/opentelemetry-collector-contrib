// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

// sampleRunClient counts query runs and delegates each run to run.
type sampleRunClient struct {
	mu    sync.Mutex
	calls int
	run   func(ctx context.Context) ([]sqlquery.StringMap, error)
}

func (c *sampleRunClient) QueryRows(ctx context.Context, _ ...any) ([]sqlquery.StringMap, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.run(ctx)
}

func (c *sampleRunClient) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// newQuerySamplePacingScraper returns the query sample scraper of a receiver that has
// only db.server.query_sample enabled.
func newQuerySamplePacingScraper(t *testing.T, interval time.Duration) *sqlServerScraperHelper {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Port = 1433
	cfg.Server = "0.0.0.0"
	require.NoError(t, cfg.Validate())
	configureAllScraperMetricsAndEvents(cfg, false)
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	cfg.ControllerConfig.CollectionInterval = interval

	scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	require.Len(t, scrapers, 1)
	return scrapers[0]
}

func TestQuerySampleSkipsWithinIntervalAfterLastRunEnded(t *testing.T) {
	scraper := newQuerySamplePacingScraper(t, time.Minute)
	client := &sampleRunClient{run: func(context.Context) ([]sqlquery.StringMap, error) { return nil, nil }}
	scraper.client = client
	scraper.lastSampleEnd = time.Now()

	logs, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 0, logs.LogRecordCount())
	assert.Equal(t, 0, client.callCount(), "query must not run before the interval has elapsed")
}

func TestQuerySampleRunsOnceIntervalElapsedSinceLastRunEnded(t *testing.T) {
	scraper := newQuerySamplePacingScraper(t, time.Minute)
	client := &sampleRunClient{run: func(context.Context) ([]sqlquery.StringMap, error) { return nil, nil }}
	scraper.client = client
	scraper.lastSampleEnd = time.Now().Add(-2 * time.Minute)

	_, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, client.callCount())
}

// A run that finishes just after a tick must not cost the next tick too: the tick
// arrives a little under one interval after the run ended.
func TestQuerySampleFastRunKeepsIntervalCadence(t *testing.T) {
	scraper := newQuerySamplePacingScraper(t, 10*time.Second)
	client := &sampleRunClient{run: func(context.Context) ([]sqlquery.StringMap, error) { return nil, nil }}
	scraper.client = client
	scraper.lastSampleEnd = time.Now().Add(-9500 * time.Millisecond)

	_, err := scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, client.callCount())
}

// A failed run must still set the end time, so the next tick does not retry at once.
func TestQuerySampleFailedRunStillPacesNextRun(t *testing.T) {
	scraper := newQuerySamplePacingScraper(t, time.Minute)
	client := &sampleRunClient{run: func(context.Context) ([]sqlquery.StringMap, error) {
		return nil, errors.New("boom")
	}}
	scraper.client = client

	_, err := scraper.ScrapeLogs(t.Context())
	require.Error(t, err)
	assert.False(t, scraper.lastSampleEnd.IsZero(), "end time must be recorded after a failed run")

	_, err = scraper.ScrapeLogs(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, client.callCount(), "run right after a failed run must be skipped")
}

// partialSampleRow is a sample row with the statement and fields the sample recorder reads.
func partialSampleRow() sqlquery.StringMap {
	return sqlquery.StringMap{
		"session_id":          "51",
		"statement_text":      "SELECT 1",
		"command":             "SELECT",
		"client_port":         "1433",
		"db_name":             "master",
		"query_hash":          "0x01",
		"query_plan_hash":     "0x02",
		"blocking_session_id": "0",
		"request_status":      "running",
		"session_status":      "running",
		"total_elapsed_time":  "1",
		"cpu_time":            "1",
		"logical_reads":       "0",
	}
}

// When the deadline cancels the query, the driver stops reading without an error. The rows
// read before the deadline are exported, and the error marks the sample as partial.
func TestQuerySampleTimeoutExportsPartialRows(t *testing.T) {
	scraper := newQuerySamplePacingScraper(t, time.Minute)
	scraper.config.QuerySample.QueryTimeout = 50 * time.Millisecond
	scraper.client = deadlineClient{inner: &sampleRunClient{run: func(ctx context.Context) ([]sqlquery.StringMap, error) {
		if err := awaitDeadline(ctx); err != nil {
			return nil, err
		}
		return []sqlquery.StringMap{partialSampleRow()}, nil
	}}}

	start := time.Now()
	logs, err := scraper.ScrapeLogs(t.Context())
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.True(t, scrapererror.IsPartialScrapeError(err), "expected a partial scrape error, got %v", err)
	assert.Equal(t, 1, logs.LogRecordCount(), "rows read before the deadline must be exported")
	assert.Less(t, elapsed, 5*time.Second, "run must stop at the timeout")
	assert.False(t, scraper.lastSampleEnd.IsZero())
}
