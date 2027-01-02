// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsecsattributesprocessor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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
	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))
	md, err := c.fetchMetadata(t.Context(), srv.URL)
	require.NoError(t, err)
	require.Equal(t, testContainerID, md.DockerID)

	_, err = c.fetchMetadata(t.Context(), "http://127.0.0.1:0/nope")
	require.Error(t, err)
}

func TestFetchMetadataNon200(t *testing.T) {
	// A non-200 response must error instead of decoding the body as metadata.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))
	_, err := c.fetchMetadata(t.Context(), srv.URL)
	require.ErrorContains(t, err, "status 500")
}

func TestFetchMetadataRejectsDisallowedHost(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	// Default core uses strict validateMetadataURL (169.254.170.2 only).
	c, err := newCore(zaptestLogger(t), defaultTestConfig(), staticEndpoints(srv.URL))
	require.NoError(t, err)

	_, err = c.fetchMetadata(t.Context(), srv.URL)
	require.ErrorContains(t, err, "unexpected metadata endpoint host")
	require.Zero(t, hits.Load(), "disallowed host must not receive any HTTP request")
}

func TestFetchMetadataRejectsRedirect(t *testing.T) {
	target := newMetadataServer(t)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	c := newTestCore(t, defaultTestConfig(), staticEndpoints(redirector.URL))
	_, err := c.fetchMetadata(t.Context(), redirector.URL)
	require.ErrorContains(t, err, "redirects are not allowed")
}

func TestFetchMetadataRejectsOversizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"DockerId":"` + strings.Repeat("a", maxContainerMetadataResponseBytes+10) + `"}`))
	}))
	t.Cleanup(srv.Close)

	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))
	_, err := c.fetchMetadata(t.Context(), srv.URL)
	require.ErrorContains(t, err, "exceeds maximum allowed size")
}

func TestFetchMetadataAtSizeLimit(t *testing.T) {
	prefix, suffix := `{"DockerId":"`, `"}`
	body := prefix + strings.Repeat("a", maxContainerMetadataResponseBytes-len(prefix)-len(suffix)) + suffix
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))
	md, err := c.fetchMetadata(t.Context(), srv.URL)
	require.NoError(t, err)
	require.Len(t, md.DockerID, maxContainerMetadataResponseBytes-len(prefix)-len(suffix))
}

func TestFetchMetadataNon200TruncatesBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat("x", maxMetadataErrorBodyBytes+100)))
	}))
	t.Cleanup(srv.Close)

	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))
	_, err := c.fetchMetadata(t.Context(), srv.URL)
	require.EqualError(t, err, "container metadata endpoint returned status 500: "+strings.Repeat("x", maxMetadataErrorBodyBytes))
}

func TestSyncMetadataRejectsDockerIDMismatch(t *testing.T) {
	srv := newMetadataServer(t)
	const otherContainerID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))

	require.NoError(t, c.syncMetadata(t.Context(), map[string][]string{otherContainerID: {srv.URL}}))
	require.NotContains(t, c.metadata, otherContainerID)
}

func TestSyncMetadataDoesNotBlockCachedGet(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var closeRelease sync.Once
	unblock := func() { closeRelease.Do(func() { close(release) }) }
	hungSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		unblock()
		hungSrv.Close()
	})

	const slowID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	c := newTestCore(t, defaultTestConfig(), staticEndpoints(hungSrv.URL))
	cached := pcommon.NewMap()
	cached.PutStr("aws.ecs.cluster", "already-cached")
	c.metadata[testContainerID] = cached

	syncDone := make(chan error, 1)
	go func() {
		syncDone <- c.syncMetadata(t.Context(), map[string][]string{
			testContainerID: {hungSrv.URL},
			slowID:          {hungSrv.URL},
		})
	}()

	<-started

	// While slowID's HTTP fetch is hanging, getting an already-cached container must
	// not wait on the sync's network I/O.
	type getResult struct {
		attrs pcommon.Map
		err   error
	}
	gotCh := make(chan getResult, 1)
	go func() {
		attrs, err := c.get(t.Context(), testContainerID)
		gotCh <- getResult{attrs: attrs, err: err}
	}()

	select {
	case got := <-gotCh:
		require.NoError(t, got.err)
		v, ok := got.attrs.Get("aws.ecs.cluster")
		require.True(t, ok)
		require.Equal(t, "already-cached", v.AsString())
	case <-time.After(time.Second):
		t.Fatal("get() for an already-cached container blocked behind an in-flight metadata fetch")
	}

	unblock()
	require.NoError(t, <-syncDone)
}

func TestSyncMetadataNegativeCacheCooldown(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	now := time.Now()
	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL), func(core *ecsCore) {
		core.now = func() time.Time { return now }
	})

	// First sync attempts fetch and caches the failure.
	_, err := c.get(t.Context(), testContainerID)
	require.Error(t, err)
	require.Equal(t, int32(1), hits.Load())

	// Second get within cooldown does not re-fetch.
	now = now.Add(failedFetchCooldown / 2)
	_, err = c.get(t.Context(), testContainerID)
	require.Error(t, err)
	require.Equal(t, int32(1), hits.Load())

	// After cooldown elapses, fetch is retried.
	now = now.Add(failedFetchCooldown)
	_, err = c.get(t.Context(), testContainerID)
	require.Error(t, err)
	require.Equal(t, int32(2), hits.Load())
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

func TestSyncMetadataConcurrentFetchesOnce(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		time.Sleep(100 * time.Millisecond)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(srv.Close)

	c := newTestCore(t, defaultTestConfig(), staticEndpoints(srv.URL))
	endpoints := map[string][]string{testContainerID: {srv.URL}}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			errs <- c.syncMetadata(t.Context(), endpoints)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.Equal(t, int32(1), hits.Load())
	require.Contains(t, c.metadata, testContainerID)
}
