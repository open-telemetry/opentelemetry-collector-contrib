// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver"

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

// Scheduling itself is the controller's job; what this receiver decides is
// which collection owns which interval. db.server.query_plan and
// db.server.procedure_definition are absent by design: they are derived from
// the top query and top procedure rows, so they have no cadence of their own.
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

// The controller gives every distinct interval its own ticker and emits the
// collections sharing one in a single batch, so what this receiver has to get
// right is which collections resolve to the same interval. The batching itself
// is covered by the controller's own tests.
func TestEnabledCollectionsGroupByInterval(t *testing.T) {
	newCfg := func(t *testing.T) *Config {
		t.Helper()
		cfg := createDefaultConfig().(*Config)
		cfg.Username = "sa"
		cfg.Password = "password"
		cfg.Server = "0.0.0.0"
		cfg.Port = 1433
		cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
		cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
		cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
		return cfg
	}

	// groupsFor buckets the enabled collections the way the controller does, by
	// the interval each one resolves to.
	groupsFor := func(t *testing.T, cfg *Config) map[time.Duration][]string {
		t.Helper()
		require.NoError(t, cfg.Validate())
		groups := make(map[time.Duration][]string)
		for _, query := range setupLogQueries(cfg) {
			name, interval, ok := logsCollectionFor(query, cfg)
			require.True(t, ok, "every enabled log query must own a collection")
			groups[interval] = append(groups[interval], name)
		}
		return groups
	}

	t.Run("top query and top procedure share their 60s default", func(t *testing.T) {
		groups := groupsFor(t, newCfg(t))

		require.Len(t, groups, 2, "two distinct intervals means two tickers, not three")
		assert.ElementsMatch(t, []string{"top_query", "top_procedure"}, groups[time.Minute],
			"collections that resolve to the same interval are emitted in one batch")
		assert.Equal(t, []string{"query_sample"}, groups[10*time.Second],
			"query samples have no default of their own and follow the receiver interval")
	})

	t.Run("overriding one of them splits the group", func(t *testing.T) {
		cfg := newCfg(t)
		cfg.TopProcedureCollection.CollectionInterval = 30 * time.Second

		groups := groupsFor(t, cfg)

		require.Len(t, groups, 3)
		assert.Equal(t, []string{"top_query"}, groups[time.Minute])
		assert.Equal(t, []string{"top_procedure"}, groups[30*time.Second])
		assert.Equal(t, []string{"query_sample"}, groups[10*time.Second])
	})

	t.Run("a shared override merges collections into one group", func(t *testing.T) {
		cfg := newCfg(t)
		cfg.QuerySample.CollectionInterval = time.Minute

		groups := groupsFor(t, cfg)

		require.Len(t, groups, 1, "all three collections on 60s must share a single ticker")
		assert.ElementsMatch(t, []string{"top_query", "top_procedure", "query_sample"},
			groups[time.Minute])
	})
}

// Every enabled log query must map to a collection, because an unmapped query
// fails receiver construction rather than running on some default cadence.
func TestSetupLogsScrapersBuildsOnePerCollection(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Server = "0.0.0.0"
	cfg.Port = 1433
	cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
	require.NoError(t, cfg.Validate())

	opts, provider, err := setupLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, provider.close()) })
	assert.Len(t, opts, 3)
}
