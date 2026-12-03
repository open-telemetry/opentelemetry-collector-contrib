// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver"

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scraperhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

func newNopLogsScraper(t *testing.T) scraper.Logs {
	t.Helper()
	s, err := scraper.NewLogs(func(context.Context) (plog.Logs, error) {
		return plog.NewLogs(), nil
	})
	require.NoError(t, err)
	return s
}

func newTestCollections(t *testing.T, intervals ...time.Duration) []logsCollection {
	t.Helper()
	collections := make([]logsCollection, 0, len(intervals))
	for i, interval := range intervals {
		collections = append(collections, logsCollection{
			name:     "collection-" + time.Duration(i).String(),
			interval: interval,
			scraper:  newNopLogsScraper(t),
		})
	}
	return collections
}

// Collections that resolve to the same interval must share one controller, so
// that they are still scraped together and emitted in a single ConsumeLogs
// call. Only a genuinely distinct interval earns its own ticker.
func TestBuildLogsReceiverGroupsByInterval(t *testing.T) {
	tests := []struct {
		desc            string
		intervals       []time.Duration
		wantControllers int
	}{
		{
			desc:            "no collections still yields a receiver",
			intervals:       nil,
			wantControllers: 1,
		},
		{
			desc:            "single collection",
			intervals:       []time.Duration{10 * time.Second},
			wantControllers: 1,
		},
		{
			desc:            "all collections on the same interval share one ticker",
			intervals:       []time.Duration{10 * time.Second, 10 * time.Second, 10 * time.Second},
			wantControllers: 1,
		},
		{
			desc:            "one override splits off a second ticker",
			intervals:       []time.Duration{10 * time.Second, 10 * time.Second, 5 * time.Second},
			wantControllers: 2,
		},
		{
			desc:            "all distinct intervals get their own ticker",
			intervals:       []time.Duration{10 * time.Second, 60 * time.Second, 5 * time.Minute},
			wantControllers: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			base := scraperhelper.NewDefaultControllerConfig()
			base.CollectionInterval = 10 * time.Second

			r, err := buildLogsReceiver(
				base,
				receivertest.NewNopSettings(metadata.Type),
				consumertest.NewNop(),
				newTestCollections(t, tt.intervals...),
			)
			require.NoError(t, err)
			require.NotNil(t, r)

			if tt.wantControllers == 1 {
				// A single bucket is returned unwrapped, so the receiver is
				// exactly what it was before this change.
				_, isMulti := r.(*multiLogsController)
				assert.False(t, isMulti, "a single bucket must be returned unwrapped")
				return
			}

			multi, ok := r.(*multiLogsController)
			require.True(t, ok, "expected several controllers to be wrapped")
			assert.Len(t, multi.controllers, tt.wantControllers)
		})
	}
}

// The receiver-level config must not be mutated while deriving per-bucket
// configs, and each bucket must carry its own interval.
func TestBuildLogsReceiverLeavesBaseConfigUntouched(t *testing.T) {
	base := scraperhelper.NewDefaultControllerConfig()
	base.CollectionInterval = 10 * time.Second
	base.InitialDelay = 2 * time.Second

	_, err := buildLogsReceiver(
		base,
		receivertest.NewNopSettings(metadata.Type),
		consumertest.NewNop(),
		newTestCollections(t, 10*time.Second, 60*time.Second),
	)
	require.NoError(t, err)

	assert.Equal(t, 10*time.Second, base.CollectionInterval)
	assert.Equal(t, 2*time.Second, base.InitialDelay)
}

// Tickers started at the same instant realign on every common multiple of their
// periods, bunching the collections into one burst of queries. The stagger
// de-phases them, and must stay below the smallest interval so that no
// collection is delayed past its own period.
func TestStagger(t *testing.T) {
	tests := []struct {
		desc     string
		i, n     int
		smallest time.Duration
		want     time.Duration
	}{
		{desc: "first bucket is never delayed", i: 0, n: 3, smallest: 30 * time.Second, want: 0},
		{desc: "single bucket needs no stagger", i: 0, n: 1, smallest: 30 * time.Second, want: 0},
		{desc: "second of three", i: 1, n: 3, smallest: 30 * time.Second, want: 10 * time.Second},
		{desc: "third of three", i: 2, n: 3, smallest: 30 * time.Second, want: 20 * time.Second},
		{desc: "second of two", i: 1, n: 2, smallest: 10 * time.Second, want: 5 * time.Second},
		{desc: "non-positive smallest is ignored", i: 1, n: 2, smallest: 0, want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			got := stagger(tt.i, tt.n, tt.smallest)
			assert.Equal(t, tt.want, got)
			assert.Less(t, got, tt.smallest+time.Nanosecond,
				"stagger must not push a collection past its own period")
		})
	}
}

type fakeLogsController struct {
	startErr  error
	starts    int
	shutdowns int
}

var _ receiver.Logs = (*fakeLogsController)(nil)

func (f *fakeLogsController) Start(context.Context, component.Host) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.starts++
	return nil
}

func (f *fakeLogsController) Shutdown(context.Context) error {
	f.shutdowns++
	return nil
}

func TestMultiLogsControllerStartShutdown(t *testing.T) {
	a, b := &fakeLogsController{}, &fakeLogsController{}
	m := &multiLogsController{controllers: []receiver.Logs{a, b}}

	require.NoError(t, m.Start(t.Context(), componenttest.NewNopHost()))
	assert.Equal(t, 1, a.starts)
	assert.Equal(t, 1, b.starts)

	require.NoError(t, m.Shutdown(t.Context()))
	assert.Equal(t, 1, a.shutdowns)
	assert.Equal(t, 1, b.shutdowns)

	// Stopping a controller twice would close an already-closed channel and
	// panic, so a second Shutdown must be a no-op.
	require.NoError(t, m.Shutdown(t.Context()))
	assert.Equal(t, 1, a.shutdowns)
	assert.Equal(t, 1, b.shutdowns)
}

// A controller that fails to start must not leave the controllers before it
// running, or their ticker goroutines outlive the failed start.
func TestMultiLogsControllerStartUnwindsOnFailure(t *testing.T) {
	errStart := errors.New("start failed")
	first := &fakeLogsController{}
	failing := &fakeLogsController{startErr: errStart}
	last := &fakeLogsController{}
	m := &multiLogsController{controllers: []receiver.Logs{first, failing, last}}

	err := m.Start(t.Context(), componenttest.NewNopHost())
	require.ErrorIs(t, err, errStart)

	assert.Equal(t, 1, first.starts)
	assert.Equal(t, 1, first.shutdowns, "already-started controller must be stopped")
	assert.Equal(t, 0, last.starts, "controllers after the failure must not start")
	assert.Equal(t, 0, last.shutdowns)

	// Shutdown after a failed Start must not stop anything a second time.
	require.NoError(t, m.Shutdown(t.Context()))
	assert.Equal(t, 1, first.shutdowns)
}

func TestLogsCollectionFor(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.ControllerConfig.CollectionInterval = 10 * time.Second
	cfg.TopQueryCollection.CollectionInterval = time.Minute
	cfg.TopProcedureCollection.CollectionInterval = 5 * time.Minute
	// Left unset, so it inherits the receiver-level interval.
	cfg.QuerySample.CollectionInterval = 0

	tests := []struct {
		desc         string
		query        string
		wantName     string
		wantInterval time.Duration
	}{
		{
			desc:         "top query",
			query:        getSQLServerQueryTextAndPlanQuery(),
			wantName:     "top_query",
			wantInterval: time.Minute,
		},
		{
			desc:         "query sample inherits the receiver interval",
			query:        getSQLServerQuerySamplesQuery(),
			wantName:     "query_sample",
			wantInterval: 10 * time.Second,
		},
		{
			desc:         "top procedure",
			query:        getSQLServerTopProcedureQuery(),
			wantName:     "top_procedure",
			wantInterval: 5 * time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			name, interval, ok := logsCollectionFor(tt.query, cfg)
			require.True(t, ok)
			assert.Equal(t, tt.wantName, name)
			assert.Equal(t, tt.wantInterval, interval)
		})
	}

	t.Run("a metrics query owns no log collection", func(t *testing.T) {
		_, _, ok := logsCollectionFor(getSQLServerDatabaseIOQuery(), cfg)
		assert.False(t, ok)
	})
}

// Zero has always meant "collect on every receiver tick", which is the same
// cadence as inheriting the receiver-level interval. Resolving it that way is
// what keeps existing configs behaving identically.
func TestResolveCollectionInterval(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.ControllerConfig.CollectionInterval = 10 * time.Second

	assert.Equal(t, 10*time.Second, cfg.resolveCollectionInterval(0),
		"unset must inherit the receiver-level interval")
	assert.Equal(t, 10*time.Second, cfg.resolveCollectionInterval(-1),
		"a non-positive interval must inherit rather than produce an invalid ticker")
	assert.Equal(t, 90*time.Second, cfg.resolveCollectionInterval(90*time.Second))
}

// The default config puts top query and top procedure on 60s and query samples
// on the receiver interval, which is two distinct cadences — exactly the
// cadences the skip-based implementation produced.
func TestDefaultConfigSchedulesTwoCadences(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Server = "0.0.0.0"
	cfg.Port = 1433
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
	require.NoError(t, cfg.Validate())

	collections, provider, err := setupLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, provider.close()) })
	require.Len(t, collections, 3)

	byName := make(map[string]time.Duration, len(collections))
	for _, c := range collections {
		byName[c.name] = c.interval
	}
	assert.Equal(t, map[string]time.Duration{
		"top_query":     time.Minute,
		"top_procedure": time.Minute,
		"query_sample":  10 * time.Second,
	}, byName)
}
