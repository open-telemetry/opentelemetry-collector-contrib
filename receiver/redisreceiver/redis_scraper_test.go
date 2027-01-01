// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package redisreceiver

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/redisreceiver/internal/metadata"
)

func TestRedisRunnable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/38955")
	}
	logger, _ := zap.NewDevelopment()
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = logger
	cfg := createDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "localhost:6379"
	rs := &redisScraper{mb: metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings)}
	runner, err := newRedisScraperWithClient(newFakeClient(), settings, cfg)
	require.NoError(t, err)
	md, err := runner.ScrapeMetrics(t.Context())
	require.NoError(t, err)
	// + 9 because there are three keyspace entries each of which has three metrics
	// -22 because that many recorders either have disabled metrics or keys absent from the test info fixture
	// (includes cluster_enabled, maxmemory, tracking_total_keys, used_memory_overhead, used_memory_startup,
	//  slave_repl_offset, all other cluster_*/links_buffer_limit_exceeded.count fields not in info.txt,
	//  and pubsub_channels, pubsub_shardchannels, pubsub_clients, pubsub_patterns, which are all disabled
	//  by default)
	assert.Equal(t, len(rs.dataPointRecorders())+9-22, md.DataPointCount())
	rm := md.ResourceMetrics().At(0)
	ilm := rm.ScopeMetrics().At(0)
	il := ilm.Scope()
	assert.Equal(t, "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/redisreceiver", il.Name())
}

// TestRedisRunnable_ClusterMetrics verifies that, once enabled, the redis.cluster.* metrics
// are actually populated from a cluster node's INFO and CLUSTER INFO output
// (testdata/info_cluster.txt and testdata/cluster_info.txt), using the real Redis field names.
func TestRedisRunnable_ClusterMetrics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/38955")
	}
	logger, _ := zap.NewDevelopment()
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = logger
	cfg := createDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "localhost:6379"
	m := &cfg.MetricsBuilderConfig.Metrics
	m.RedisClusterClusterEnabled.Enabled = true
	m.RedisClusterKnownNodes.Enabled = true
	m.RedisClusterLinksBufferLimitExceededCount.Enabled = true
	m.RedisClusterNodeCount.Enabled = true
	m.RedisClusterNodeUptime.Enabled = true
	m.RedisClusterSlotsAssigned.Enabled = true
	m.RedisClusterSlotsFail.Enabled = true
	m.RedisClusterSlotsOk.Enabled = true
	m.RedisClusterSlotsPfail.Enabled = true
	m.RedisClusterState.Enabled = true
	m.RedisClusterStatsMessagesReceived.Enabled = true
	m.RedisClusterStatsMessagesSent.Enabled = true
	m.RedisClusterUptime.Enabled = true

	runner, err := newRedisScraperWithClient(clusterClient{}, settings, cfg)
	require.NoError(t, err)
	md, err := runner.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	metricsByName := map[string]pmetric.Metric{}
	ms := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := range ms.Len() {
		metricsByName[ms.At(i).Name()] = ms.At(i)
	}

	requireGaugeInt := func(name string, want int64) {
		metric, ok := metricsByName[name]
		require.True(t, ok, "missing metric %s", name)
		require.Equal(t, want, metric.Gauge().DataPoints().At(0).IntValue(), name)
	}
	requireSumInt := func(name string, want int64) {
		metric, ok := metricsByName[name]
		require.True(t, ok, "missing metric %s", name)
		require.Equal(t, want, metric.Sum().DataPoints().At(0).IntValue(), name)
	}

	requireGaugeInt("redis.cluster.cluster_enabled", 1)
	requireGaugeInt("redis.cluster.known_nodes", 6)
	requireSumInt("redis.cluster.links_buffer_limit_exceeded.count", 0)
	requireGaugeInt("redis.cluster.node.count", 3)
	requireGaugeInt("redis.cluster.node.uptime", 2)
	requireGaugeInt("redis.cluster.slots_assigned", 16384)
	requireGaugeInt("redis.cluster.slots_fail", 0)
	requireGaugeInt("redis.cluster.slots_ok", 16384)
	requireGaugeInt("redis.cluster.slots_pfail", 0)
	requireGaugeInt("redis.cluster.uptime", 6)
	requireSumInt("redis.cluster.stats_messages_received", 1483968)
	requireSumInt("redis.cluster.stats_messages_sent", 1483972)

	stateMetric, ok := metricsByName["redis.cluster.state"]
	require.True(t, ok, "missing metric redis.cluster.state")
	dp := stateMetric.Gauge().DataPoints().At(0)
	require.Equal(t, int64(1), dp.IntValue())
	clusterState, ok := dp.Attributes().Get("cluster_state")
	require.True(t, ok)
	require.Equal(t, "ok", clusterState.Str())
}

func TestClusterMetricsEnabled(t *testing.T) {
	tests := []struct {
		name   string
		enable func(*metadata.MetricsConfig)
		want   bool
	}{
		{"defaults", func(*metadata.MetricsConfig) {}, false},
		// cluster_enabled comes from INFO, so it alone must not trigger CLUSTER INFO.
		{"cluster_enabled only", func(m *metadata.MetricsConfig) { m.RedisClusterClusterEnabled.Enabled = true }, false},
		{"known_nodes", func(m *metadata.MetricsConfig) { m.RedisClusterKnownNodes.Enabled = true }, true},
		{"links_buffer_limit_exceeded.count", func(m *metadata.MetricsConfig) { m.RedisClusterLinksBufferLimitExceededCount.Enabled = true }, true},
		{"node.count", func(m *metadata.MetricsConfig) { m.RedisClusterNodeCount.Enabled = true }, true},
		{"node.uptime", func(m *metadata.MetricsConfig) { m.RedisClusterNodeUptime.Enabled = true }, true},
		{"slots_assigned", func(m *metadata.MetricsConfig) { m.RedisClusterSlotsAssigned.Enabled = true }, true},
		{"slots_fail", func(m *metadata.MetricsConfig) { m.RedisClusterSlotsFail.Enabled = true }, true},
		{"slots_ok", func(m *metadata.MetricsConfig) { m.RedisClusterSlotsOk.Enabled = true }, true},
		{"slots_pfail", func(m *metadata.MetricsConfig) { m.RedisClusterSlotsPfail.Enabled = true }, true},
		{"state", func(m *metadata.MetricsConfig) { m.RedisClusterState.Enabled = true }, true},
		{"stats_messages_received", func(m *metadata.MetricsConfig) { m.RedisClusterStatsMessagesReceived.Enabled = true }, true},
		{"stats_messages_sent", func(m *metadata.MetricsConfig) { m.RedisClusterStatsMessagesSent.Enabled = true }, true},
		{"uptime", func(m *metadata.MetricsConfig) { m.RedisClusterUptime.Enabled = true }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := metadata.DefaultMetricsConfig()
			tt.enable(&m)
			assert.Equal(t, tt.want, clusterMetricsEnabled(m))
		})
	}
}

// TestRedisRunnable_ClusterEnabledOnlySkipsClusterInfo verifies that enabling only
// redis.cluster.cluster_enabled (sourced from INFO) still emits it, without sending CLUSTER INFO.
func TestRedisRunnable_ClusterEnabledOnlySkipsClusterInfo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/38955")
	}
	cfg := createDefaultConfig().(*Config)
	cfg.AddrConfig.Endpoint = "localhost:6379"
	cfg.MetricsBuilderConfig.Metrics.RedisClusterClusterEnabled.Enabled = true

	client := &trackingClient{}
	runner, err := newRedisScraperWithClient(client, receivertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	md, err := runner.ScrapeMetrics(t.Context())
	require.NoError(t, err)

	require.False(t, client.clusterInfoCalled, "CLUSTER INFO should not be sent when only redis.cluster.cluster_enabled is enabled")
	ms := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	var found bool
	for i := range ms.Len() {
		if ms.At(i).Name() == "redis.cluster.cluster_enabled" {
			found = true
			require.Equal(t, int64(1), ms.At(i).Gauge().DataPoints().At(0).IntValue())
		}
	}
	require.True(t, found, "missing metric redis.cluster.cluster_enabled")
}

func TestNewReceiver_invalid_endpoint(t *testing.T) {
	c := createDefaultConfig().(*Config)
	_, err := createMetricsReceiver(t.Context(), receivertest.NewNopSettings(metadata.Type), c, nil)
	assert.ErrorContains(t, err, "invalid endpoint")
}

func TestNewReceiver_invalid_auth_error(t *testing.T) {
	c := createDefaultConfig().(*Config)
	c.TLS = configtls.ClientConfig{
		Config: configtls.Config{
			CAFile: "/invalid",
		},
	}
	r, err := createMetricsReceiver(t.Context(), receivertest.NewNopSettings(metadata.Type), c, nil)
	assert.ErrorContains(t, err, "failed to load TLS config")
	assert.Nil(t, r)
}
