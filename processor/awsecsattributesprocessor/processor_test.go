// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsecsattributesprocessor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.uber.org/zap"
)

func defaultTestConfig() *Config {
	return &Config{
		CacheTTL:    60,
		ContainerID: ContainerID{Sources: []string{"container.id"}},
	}
}

func TestCapabilities(t *testing.T) {
	c := newTestCore(t, defaultTestConfig(), staticEndpoints("http://unused"))
	require.Equal(t, consumer.Capabilities{MutatesData: true}, c.Capabilities())
}

func TestAllowAttr(t *testing.T) {
	t.Run("with patterns", func(t *testing.T) {
		cfg := &Config{
			CacheTTL:    60,
			Attributes:  []string{"^aws.*", "^docker.*", "^image.*"},
			ContainerID: ContainerID{Sources: []string{"container.id"}},
		}
		c := newTestCore(t, cfg, staticEndpoints("http://unused"))
		require.True(t, c.allowAttr("aws.ecs.cluster"))
		require.True(t, c.allowAttr("docker.id"))
		require.True(t, c.allowAttr("image.id"))
		require.False(t, c.allowAttr("random.attribute"))
	})

	t.Run("empty patterns allow all", func(t *testing.T) {
		c := newTestCore(t, defaultTestConfig(), staticEndpoints("http://unused"))
		require.True(t, c.allowAttr("anything"))
	})
}

func TestNewCoreInvalidPattern(t *testing.T) {
	cfg := &Config{
		CacheTTL:    60,
		Attributes:  []string{"?="},
		ContainerID: ContainerID{Sources: []string{"container.id"}},
	}
	_, err := newCore(zaptestLogger(t), cfg, staticEndpoints("http://unused"))
	require.Error(t, err)
}

func TestSyncMetadataAndGet(t *testing.T) {
	srv := newMetadataServer(t)
	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))

	attrs, err := c.get(t.Context(), testContainerID)
	require.NoError(t, err)
	require.Equal(t, expectedAttributeStrings(), attrsToStringMap(attrs))

	// A second get is served from cache.
	attrs2, err := c.get(t.Context(), testContainerID)
	require.NoError(t, err)
	require.Equal(t, attrsToStringMap(attrs), attrsToStringMap(attrs2))
}

func TestGetNotFoundAfterSync(t *testing.T) {
	srv := newMetadataServer(t)
	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))

	_, err := c.get(t.Context(), "does-not-exist")
	require.ErrorContains(t, err, "metadata not found")
}

func TestRunsyncPreservesCacheOnEcsUnavailable(t *testing.T) {
	// Seed the cache, then run a sync whose endpoints fn reports the recoverable
	// ECS-unavailable error; the cache must be preserved and no error returned.
	c := newTestCore(t, defaultTestConfig(), func(context.Context, *zap.Logger) (map[string][]string, []containerMetadata, error) {
		return nil, nil, errECSTaskMetadataUnavailable
	})
	c.metadata[testContainerID] = pcommon.NewMap()

	require.NoError(t, c.runsync(t.Context()))
	require.Len(t, c.metadata, 1)
}

func TestRunsyncEndpointError(t *testing.T) {
	c := newTestCore(t, defaultTestConfig(), func(context.Context, *zap.Logger) (map[string][]string, []containerMetadata, error) {
		return nil, nil, errBoom
	})
	require.ErrorContains(t, c.runsync(t.Context()), "failed to fetch metadata endpoints")
}

func TestRunsyncPreload(t *testing.T) {
	// Endpoints with an empty URL list rely on the preload slice for metadata.
	c := newTestCore(t, defaultTestConfig(), func(context.Context, *zap.Logger) (map[string][]string, []containerMetadata, error) {
		return map[string][]string{testContainerID: {}}, []containerMetadata{{DockerID: testContainerID, Image: "img:preload"}}, nil
	})
	require.NoError(t, c.runsync(t.Context()))
	preloaded, ok := c.metadata[testContainerID].Get("container.image.name")
	require.True(t, ok)
	require.Equal(t, "img:preload", preloaded.AsString())
}

func TestSyncMetadataEvictsStale(t *testing.T) {
	srv := newMetadataServer(t)
	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))

	// Seed a stale entry and push the eviction clock past the TTL.
	c.metadata["stale"] = pcommon.NewMap()
	c.metadataAge = time.Now().Add(-2 * time.Minute)

	require.NoError(t, c.syncMetadata(t.Context(), map[string][]string{testContainerID: {srv.URL}}))
	require.Contains(t, c.metadata, testContainerID)
	require.NotContains(t, c.metadata, "stale")
}

func TestSyncMetadataFetchError(t *testing.T) {
	c := newTestCore(t, defaultTestConfig(), staticEndpoints("http://unused"))
	// An unreachable endpoint is logged and skipped, not fatal.
	require.NoError(t, c.syncMetadata(t.Context(), map[string][]string{"x": {"http://127.0.0.1:0/nope"}}))
	require.NotContains(t, c.metadata, "x")
}

func TestFetchMetadata(t *testing.T) {
	srv := newMetadataServer(t)
	md, err := fetchMetadata(t.Context(), srv.URL)
	require.NoError(t, err)
	require.Equal(t, "196a0e6abfce1e33ee24b65e97875f089878dd7d1d7e9f15155d6094c8b908f5", md.DockerID)

	_, err = fetchMetadata(t.Context(), "http://127.0.0.1:0/nope")
	require.Error(t, err)
}

func TestFetchMetadataNon200(t *testing.T) {
	// A non-200 response must error instead of decoding the body as metadata.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	_, err := fetchMetadata(t.Context(), srv.URL)
	require.ErrorContains(t, err, "status 500")
}

func TestContainerIDFromAttrs(t *testing.T) {
	attrs := pcommon.NewMap()
	attrs.PutStr("log.file.name", testContainerID+"-json.log")
	attrs.PutStr("container.id", testContainerID)

	// First matching source wins; ID is normalized.
	require.Equal(t, testContainerID, containerIDFromAttrs(attrs, "container.id"))
	require.Equal(t, testContainerID, containerIDFromAttrs(attrs, "log.file.name"))
	// No matching source yields an empty ID.
	require.Empty(t, containerIDFromAttrs(attrs, "missing"))
	// An empty source is skipped in favor of the next one.
	attrs.PutStr("container.id", "")
	require.Equal(t, testContainerID, containerIDFromAttrs(attrs, "container.id", "log.file.name"))
}

func TestEnrichResourceSkipsNilMetadata(t *testing.T) {
	c := newTestCore(t, defaultTestConfig(), staticEndpoints("http://unused"))
	// Metadata that lacks the ECS managed labels: the aws.ecs.* label-derived
	// values are nil and must not be written as the literal "<nil>".
	c.metadata[testContainerID] = c.cacheAttrs(containerMetadata{DockerID: "abc", Image: "img:1"})

	res := pcommon.NewResource()
	res.Attributes().PutStr("container.id", testContainerID)
	c.enrichResource(t.Context(), res)

	_, hasCluster := res.Attributes().Get("aws.ecs.cluster")
	require.False(t, hasCluster, "nil managed-label value must be skipped, not stringified")
	v, ok := res.Attributes().Get("container.id")
	require.True(t, ok)
	require.Equal(t, "abc", v.AsString())
}

func TestEnrichResourceNoContainerID(t *testing.T) {
	// An empty container ID must short-circuit without triggering a metadata sync.
	synced := false
	c := newTestCore(t, defaultTestConfig(), func(context.Context, *zap.Logger) (map[string][]string, []containerMetadata, error) {
		synced = true
		return nil, nil, nil
	})

	res := pcommon.NewResource()
	res.Attributes().PutStr("unrelated", "x")
	c.enrichResource(t.Context(), res)

	require.False(t, synced, "no container ID should not trigger a sync")
	require.Equal(t, 1, res.Attributes().Len())
}

func TestStartShutdownLifecycle(t *testing.T) {
	srv := newMetadataServer(t)
	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))

	require.NoError(t, c.Start(t.Context(), nil))
	containerID, ok := c.metadata[testContainerID].Get("container.id")
	require.True(t, ok)
	require.Equal(t, "196a0e6abfce1e33ee24b65e97875f089878dd7d1d7e9f15155d6094c8b908f5", containerID.AsString())
	require.NoError(t, c.Shutdown(t.Context()))
}

func TestStartFatalDockerClientError(t *testing.T) {
	c := newTestCore(t, defaultTestConfig(), staticEndpoints("http://unused"))
	c.newDockerClient = nonRecoverableDockerClient
	require.ErrorContains(t, c.Start(t.Context(), nil), "failed to initialize Docker API client")
}
