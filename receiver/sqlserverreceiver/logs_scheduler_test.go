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

// With everything enabled and nothing overridden, top query and top procedure
// take their own 60s default while query samples fall back to the receiver
// interval -- two distinct cadences, which is what the skip-based
// implementation produced too.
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

	byName := make(map[string]time.Duration)
	for _, query := range setupLogQueries(cfg) {
		name, interval, ok := logsCollectionFor(query, cfg)
		require.True(t, ok, "every enabled log query must own a collection")
		byName[name] = interval
	}

	assert.Equal(t, map[string]time.Duration{
		"top_query":     time.Minute,
		"top_procedure": time.Minute,
		"query_sample":  10 * time.Second,
	}, byName)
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
