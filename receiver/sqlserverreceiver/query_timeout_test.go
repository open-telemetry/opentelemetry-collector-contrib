// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

// unboundedAfter is how long a fake query waits for its context to end before it gives
// up. A missing timeout then fails the test's assertions instead of hanging the suite.
const unboundedAfter = 5 * time.Second

// awaitDeadline blocks until ctx is done. It returns an error if ctx is still live after
// unboundedAfter, which means the query was not bounded by its timeout.
func awaitDeadline(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case <-time.After(unboundedAfter):
		return errors.New("query was not cancelled by its timeout")
	}
}

// blockingRunClient returns rows only after its context is done, the way the driver
// reports a cancelled query: no error, and whatever was read so far.
func blockingRunClient() *sampleRunClient {
	return &sampleRunClient{run: func(ctx context.Context) ([]sqlquery.StringMap, error) {
		if err := awaitDeadline(ctx); err != nil {
			return nil, err
		}
		return []sqlquery.StringMap{{"session_id": "51"}}, nil
	}}
}

// newTimeoutTestScraper builds a scraper for query using client, through the same
// wrapping the constructor applies to every client.
func newTimeoutTestScraper(t *testing.T, query string, cfg *Config, client sqlquery.DbClient) *sqlServerScraperHelper {
	t.Helper()
	s := newSQLServerScraper(
		component.NewIDWithName(metadata.Type, "timeout-test"),
		query,
		sqlquery.TelemetryConfig{},
		nil,
		func(sqlquery.Db, string, *zap.Logger, sqlquery.TelemetryConfig) sqlquery.DbClient { return client },
		receivertest.NewNopSettings(metadata.Type),
		cfg,
		newCache(1),
	)
	s.client = s.clientProviderFunc(nil, query, zap.NewNop(), sqlquery.TelemetryConfig{})
	return s
}

func TestValidateTimeouts(t *testing.T) {
	tests := map[string]struct {
		mutate  func(*Config)
		wantErr string
	}{
		"defaults are valid":                        {mutate: func(*Config) {}},
		"zero means no timeout":                     {mutate: func(c *Config) { c.QuerySample.QueryTimeout = 0 }},
		"query sample timeout negative":             {mutate: func(c *Config) { c.QuerySample.QueryTimeout = -time.Second }, wantErr: "query_sample_collection.query_timeout"},
		"query sample timeout longer than interval": {mutate: func(c *Config) { c.QuerySample.QueryTimeout = 30 * time.Second }},
		"negative query timeout":                    {mutate: func(c *Config) { c.QueryTimeout = -time.Second }, wantErr: "query_timeout"},
		"negative top query timeout": {
			mutate:  func(c *Config) { c.TopQueryCollection.QueryTimeout = -time.Second },
			wantErr: "top_query_collection.query_timeout",
		},
		"negative top procedure timeout": {
			mutate:  func(c *Config) { c.TopProcedureCollection.QueryTimeout = -time.Second },
			wantErr: "top_procedure_collection.query_timeout",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Server = "0.0.0.0"
			cfg.Port = 1433
			cfg.Username = "sa"
			cfg.Password = "password"
			tc.mutate(cfg)

			err := cfg.Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestDeadlineClient(t *testing.T) {
	t.Run("passes rows through when the context is live", func(t *testing.T) {
		want := []sqlquery.StringMap{{"session_id": "7"}}
		client := deadlineClient{inner: &sampleRunClient{run: func(context.Context) ([]sqlquery.StringMap, error) {
			return want, nil
		}}}

		rows, err := client.QueryRows(t.Context())
		require.NoError(t, err)
		assert.Equal(t, want, rows)
	})

	t.Run("returns the rows read before the query_timeout with a partial scrape error", func(t *testing.T) {
		ctx, cancel := queryContext(t.Context(), 20*time.Millisecond)
		defer cancel()
		client := deadlineClient{inner: blockingRunClient()}

		rows, err := client.QueryRows(ctx)
		require.True(t, scrapererror.IsPartialScrapeError(err), "expected a partial scrape error, got %v", err)
		assert.EqualError(t, err, "query did not complete: it ran longer than its query_timeout of 20ms: context deadline exceeded")
		assert.Equal(t, []sqlquery.StringMap{{"session_id": "51"}}, rows)
	})

	t.Run("names the scrape deadline when it fires before the query_timeout", func(t *testing.T) {
		scrapeCtx, cancelScrape := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancelScrape()
		ctx, cancel := queryContext(scrapeCtx, time.Minute)
		defer cancel()
		client := deadlineClient{inner: blockingRunClient()}

		_, err := client.QueryRows(ctx)
		require.True(t, scrapererror.IsPartialScrapeError(err), "expected a partial scrape error, got %v", err)
		assert.EqualError(t, err, "query did not complete before the scrape deadline: context deadline exceeded")
	})
}

func TestQueryTimeoutCancelsMetricScrape(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.QueryTimeout = 50 * time.Millisecond
	// The metric is disabled by default, and disabled metrics record nothing.
	cfg.MetricsBuilderConfig.Metrics.SqlserverWorkerRequestCount.Enabled = true
	client := blockingRunClient()
	s := newTimeoutTestScraper(t, getSQLServerWorkerThreadsQuery(), cfg, client)

	// A record from an earlier run must not be emitted with a later one.
	s.mb.RecordSqlserverWorkerRequestCountDataPoint(pcommon.NewTimestampFromTime(time.Now()), 7, metadata.AttributeRequestStateWaiting)

	start := time.Now()
	_, err := s.ScrapeMetrics(t.Context())
	require.True(t, scrapererror.IsPartialScrapeError(err), "expected a partial scrape error, got %v", err)
	assert.Less(t, time.Since(start), 5*time.Second)

	client.run = func(context.Context) ([]sqlquery.StringMap, error) { return nil, nil }
	md, err := s.ScrapeMetrics(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 0, md.DataPointCount(), "records from the failed run must not be emitted")
}

// A timed-out top query or top procedure run is cancelled and its rows are dropped, because
// they are ranked here and a partial set would give a wrong top N. The run still paces the
// next one: the next logs tick does not start the same slow query again.
func TestTimedOutLogQueryDropsRowsAndPacesNextRun(t *testing.T) {
	for _, tc := range []struct {
		name     string
		query    func() string
		fixture  string
		setLimit func(*Config, time.Duration)
	}{
		{"top query", getSQLServerQueryTextAndPlanQuery, "queryTextAndPlanQueryData.txt", func(c *Config, d time.Duration) { c.TopQueryCollection.QueryTimeout = d }},
		{"top procedure", getSQLServerTopProcedureQuery, "topProcedureQueryData.txt", func(c *Config, d time.Duration) { c.TopProcedureCollection.QueryTimeout = d }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := readFile(tc.fixture)
			require.NoError(t, err)
			require.NotEmpty(t, rows)

			cfg := createDefaultConfig().(*Config)
			tc.setLimit(cfg, 50*time.Millisecond)
			client := &sampleRunClient{run: func(ctx context.Context) ([]sqlquery.StringMap, error) {
				if waitErr := awaitDeadline(ctx); waitErr != nil {
					return nil, waitErr
				}
				return rows, nil
			}}
			s := newTimeoutTestScraper(t, tc.query(), cfg, client)
			s.cache = newCache(1000)
			before := time.Now()

			logs, err := s.ScrapeLogs(t.Context())
			require.ErrorContains(t, err, "query did not complete: it ran longer than its query_timeout of 50ms")
			assert.False(t, scrapererror.IsPartialScrapeError(err), "the rows are dropped, so the error is not partial: %v", err)
			assert.Equal(t, 0, logs.LogRecordCount())
			assert.Equal(t, 0, s.cache.Len(), "rows read before the timeout must not be recorded")
			assert.False(t, s.lastExecutionTimestamp.Before(before), "the timed-out run must advance lastExecutionTimestamp")
			runs := client.callCount()

			_, err = s.ScrapeLogs(t.Context())
			require.NoError(t, err)
			assert.Equal(t, runs, client.callCount(), "the timed-out run must pace the next one")
		})
	}
}

// The sample client comes from the constructor, so this checks the sample path is wrapped
// there, not only in the test that wires deadlineClient by hand.
func TestQueryTimeoutCancelsQuerySample(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.QuerySample.QueryTimeout = 50 * time.Millisecond
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	client := &sampleRunClient{run: func(ctx context.Context) ([]sqlquery.StringMap, error) {
		if err := awaitDeadline(ctx); err != nil {
			return nil, err
		}
		return []sqlquery.StringMap{partialSampleRow()}, nil
	}}
	s := newTimeoutTestScraper(t, getSQLServerQuerySamplesQuery(), cfg, client)

	logs, err := s.ScrapeLogs(t.Context())
	require.True(t, scrapererror.IsPartialScrapeError(err), "expected a partial scrape error, got %v", err)
	assert.Equal(t, 1, logs.LogRecordCount(), "rows read before the deadline must be exported")
}

func TestQueryWithoutTimeoutIsNotBounded(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.QueryTimeout = 0
	client := &sampleRunClient{run: func(ctx context.Context) ([]sqlquery.StringMap, error) {
		select {
		case <-ctx.Done():
			return nil, errors.New("bounded unexpectedly")
		case <-time.After(100 * time.Millisecond):
			return nil, nil
		}
	}}
	s := newTimeoutTestScraper(t, getSQLServerWorkerThreadsQuery(), cfg, client)

	_, err := s.ScrapeMetrics(t.Context())
	require.NoError(t, err)
}
