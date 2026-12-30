// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package redisreceiver

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func newFakeAPIParser() *redisSvc {
	return newRedisSvc(fakeClient{}, zap.NewNop(), true)
}

func TestParser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/38955")
	}
	s := newFakeAPIParser()
	info, err := s.info()
	require.NoError(t, err)
	require.Len(t, info, 134)
	require.Equal(t, "1.24", info["allocator_frag_ratio"]) // spot check
}

func TestParser_StandaloneSkipsClusterInfo(t *testing.T) {
	client := &standaloneClient{}
	s := newRedisSvc(client, zap.NewNop(), true)
	info, err := s.info()
	require.NoError(t, err)
	require.False(t, client.clusterInfoCalled, "CLUSTER INFO should not be attempted against a standalone server")
	require.Len(t, info, 1)
	require.Equal(t, "0", info["cluster_enabled"])
}

func TestParser_ClusterMetricsDisabledSkipsClusterInfo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/38955")
	}
	client := &trackingClient{}
	s := newRedisSvc(client, zap.NewNop(), false)
	info, err := s.info()
	require.NoError(t, err)
	require.False(t, client.clusterInfoCalled,
		"CLUSTER INFO should not be attempted when no redis.cluster.* metric is enabled, even on a real cluster node")
	require.Equal(t, "1", info["cluster_enabled"])
}

func TestParser_ClusterInfoErrorStillReturnsInfo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/38955")
	}
	core, logs := observer.New(zap.WarnLevel)
	s := newRedisSvc(failingClusterInfoClient{}, zap.New(core), true)
	info, err := s.info()
	require.NoError(t, err, "a CLUSTER INFO failure must not fail the scrape")
	require.Len(t, info, 134, "all INFO keys should still be returned")
	require.Equal(t, "1", info["cluster_enabled"])
	require.NotContains(t, info, "cluster_state")
	require.Equal(t, 1, logs.FilterMessageSnippet("failed to retrieve CLUSTER INFO").Len())
}
