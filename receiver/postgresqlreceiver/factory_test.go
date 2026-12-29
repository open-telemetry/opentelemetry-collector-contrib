// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver

import (
	"bytes"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scraperhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/config/configdbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

func TestType(t *testing.T) {
	factory := NewFactory()
	ft := factory.Type()
	require.Equal(t, metadata.Type, ft)
}

func TestValidConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	require.NoError(t, confmap.Validate(cfg))
}

func TestCreateMetrics(t *testing.T) {
	factory := NewFactory()
	metricsReceiver, err := factory.CreateMetrics(
		t.Context(),
		receivertest.NewNopSettings(metadata.Type),
		&Config{
			ControllerConfig: scraperhelper.ControllerConfig{
				CollectionInterval: 10 * time.Second,
				InitialDelay:       time.Second,
			},
			Username: "otel",
			Password: "otel",
		},
		consumertest.NewNop(),
	)
	require.NoError(t, err)
	require.NotNil(t, metricsReceiver)
}

func TestCreateLogsWithTopProcedure(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.Password = "otel"
	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = true
	logsReceiver, err := factory.CreateLogs(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NotNil(t, logsReceiver)
}

func TestCreateMetricsResolvesDBAuthAtStart(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.DBAuth = configdbauth.ID(component.MustNewID("aws_iam_dbauth"))

	metricsReceiver, err := factory.CreateMetrics(
		t.Context(),
		receivertest.NewNopSettings(metadata.Type),
		cfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	err = metricsReceiver.Start(t.Context(), componenttest.NewNopHost())
	require.ErrorContains(t, err, "requested credential provider is not present")
}

type extensionsHost map[component.ID]component.Component

func (h extensionsHost) GetExtensions() map[component.ID]component.Component {
	return h
}

func TestCreateMetricsStartsWithDBAuthProvider(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.DBAuth = configdbauth.ID(component.MustNewID("aws_iam_dbauth"))
	cfg.ControllerConfig.InitialDelay = time.Hour

	metricsReceiver, err := factory.CreateMetrics(
		t.Context(),
		receivertest.NewNopSettings(metadata.Type),
		cfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	require.NoError(t, metricsReceiver.Start(t.Context(), extensionsHost(credExtMap())))
	require.NoError(t, metricsReceiver.Shutdown(t.Context()))
}

func TestCreateDefaultConfig(t *testing.T) {
	defaultCfg := createDefaultConfig().(*Config)
	assert.Equal(t, int64(1000), defaultCfg.TopQueryCollection.MaxRowsPerQuery)
	assert.Equal(t, int64(200), defaultCfg.TopQueryCollection.TopNQuery)
	assert.Equal(t, int64(1000), defaultCfg.TopQueryCollection.MaxExplainEachInterval)
	assert.Equal(t, 1000, defaultCfg.TopQueryCollection.QueryPlanCacheSize)
	assert.Equal(t, time.Hour, defaultCfg.TopQueryCollection.QueryPlanCacheTTL)

	assert.Equal(t, int64(1000), defaultCfg.QuerySampleCollection.MaxRowsPerQuery)

	assert.Equal(t, TopProcedureCollection{
		MaxProcedureSampleCount: 1000,
		TopProcedureCount:       100,
		CollectionInterval:      time.Minute,
		DefinitionMaxLength:     1000,
	}, defaultCfg.TopProcedureCollection)

	assert.Equal(t, "postgres", defaultCfg.ConnectDatabase)
}

// expirableCacheGoroutines counts the cleanup goroutines started by expirable.NewLRU.
func expirableCacheGoroutines(t *testing.T) int {
	t.Helper()
	var stacks bytes.Buffer
	require.NoError(t, pprof.Lookup("goroutine").WriteTo(&stacks, 2))
	return strings.Count(stacks.String(), "created by github.com/hashicorp/golang-lru/v2/expirable.NewLRU")
}

func TestPlaceholderCacheHasNoCleanupGoroutine(t *testing.T) {
	newConfig := func() *Config {
		cfg := NewFactory().CreateDefaultConfig().(*Config)
		cfg.Username = "otel"
		cfg.Password = "otel"
		cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = false
		cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = false
		return cfg
	}
	createLogs := func(t *testing.T, cfg *Config) {
		_, err := NewFactory().CreateLogs(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
		require.NoError(t, err)
	}

	t.Run("metrics", func(t *testing.T) {
		before := expirableCacheGoroutines(t)
		_, err := NewFactory().CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), newConfig(), consumertest.NewNop())
		require.NoError(t, err)
		assert.Equal(t, before, expirableCacheGoroutines(t))
	})

	t.Run("query sample", func(t *testing.T) {
		cfg := newConfig()
		cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
		before := expirableCacheGoroutines(t)
		createLogs(t, cfg)
		assert.Equal(t, before, expirableCacheGoroutines(t))
	})

	t.Run("top procedure", func(t *testing.T) {
		cfg := newConfig()
		cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
		before := expirableCacheGoroutines(t)
		createLogs(t, cfg)
		assert.Equal(t, before, expirableCacheGoroutines(t))
	})

	// The top query scraper uses the cache, so it still expires its entries.
	t.Run("top query", func(t *testing.T) {
		cfg := newConfig()
		cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
		before := expirableCacheGoroutines(t)
		createLogs(t, cfg)
		assert.Equal(t, before+1, expirableCacheGoroutines(t))
	})
}
