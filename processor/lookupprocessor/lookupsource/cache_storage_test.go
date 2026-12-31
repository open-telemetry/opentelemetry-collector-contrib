// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupsource

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/storagetest"
)

var (
	testProcessorID = component.MustNewIDWithName("lookup", "test")
	testStorageID   = storagetest.NewStorageID("test")
)

func storageCacheConfig() CacheConfig {
	id := testStorageID
	return CacheConfig{
		Enabled:   true,
		Size:      10,
		TTL:       time.Minute,
		StorageID: &id,
	}
}

// countingLookup returns a LookupFunc that serves results from values (missing
// keys are not found) and counts how often it is called.
func countingLookup(values map[string]any) (LookupFunc, *atomic.Int64) {
	var calls atomic.Int64
	return func(_ context.Context, key string) (any, bool, error) {
		calls.Add(1)
		v, ok := values[key]
		return v, ok, nil
	}, &calls
}

// cacheSettings returns source settings for the processor id and signal.
func cacheSettings(id component.ID, signal string) CreateSettings {
	return CreateSettings{TelemetrySettings: componenttest.NewNopTelemetrySettings(), ID: id, Signal: signal}
}

// startStorageCache creates and starts a storage-backed cache on host and
// shuts it down at test cleanup.
func startStorageCache(t *testing.T, cfg CacheConfig, host component.Host, id component.ID, signal string) *Cache {
	t.Helper()
	cache := NewCache(cfg)
	require.NoError(t, cache.Start(t.Context(), host, cacheSettings(id, signal)))
	t.Cleanup(func() { require.NoError(t, cache.Shutdown(t.Context())) })
	return cache
}

func TestStorageCachePersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	value := map[string]any{
		"str":    "a",
		"int":    int64(3),
		"float":  float64(3),
		"bool":   true,
		"bytes":  []byte("raw"),
		"nested": map[string]any{"list": []any{"x", int64(1), 2.5, false}},
	}
	lookup, calls := countingLookup(map[string]any{"key": value, "scalar": int64(42)})

	first := NewCache(storageCacheConfig())
	require.NoError(t, first.Start(t.Context(), storagetest.NewStorageHost().WithFileBackedStorageExtension("test", dir), cacheSettings(testProcessorID, "logs")))
	cached := WrapWithCache(first, lookup)
	for _, key := range []string{"key", "scalar"} {
		_, found, err := cached(t.Context(), key)
		require.NoError(t, err)
		require.True(t, found)
	}
	require.NoError(t, first.Shutdown(t.Context()))
	require.Equal(t, int64(2), calls.Load())

	second := startStorageCache(t, storageCacheConfig(), storagetest.NewStorageHost().WithFileBackedStorageExtension("test", dir), testProcessorID, "logs")
	cached = WrapWithCache(second, lookup)

	got, found, err := cached(t.Context(), "key")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, value, got)

	got, found, err = cached(t.Context(), "scalar")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, int64(42), got)

	assert.Equal(t, int64(2), calls.Load(), "restarted cache should serve stored entries")
	assert.Equal(t, 0, second.Size(), "storage-backed cache should not populate the in-memory cache")
}

func TestStorageCacheTTLExpiresOnRead(t *testing.T) {
	host := storagetest.NewStorageHost().WithInMemoryStorageExtension("test")
	cache := startStorageCache(t, storageCacheConfig(), host, testProcessorID, "logs")
	now := time.Unix(1_000_000, 0)
	cache.now = func() time.Time { return now }

	lookup, calls := countingLookup(map[string]any{"key": "value"})
	cached := WrapWithCache(cache, lookup)

	_, _, err := cached(t.Context(), "key")
	require.NoError(t, err)
	now = now.Add(59 * time.Second)
	_, _, err = cached(t.Context(), "key")
	require.NoError(t, err)
	require.Equal(t, int64(1), calls.Load(), "entry within TTL should be served from storage")

	now = now.Add(2 * time.Second)
	val, found, hit := cache.storageGet(t.Context(), *cache.client.Load(), "key")
	assert.False(t, hit)
	assert.False(t, found)
	assert.Nil(t, val)
	raw, err := (*cache.client.Load()).Get(t.Context(), "key")
	require.NoError(t, err)
	assert.Nil(t, raw, "expired entry should be removed on read")

	_, _, err = cached(t.Context(), "key")
	require.NoError(t, err)
	assert.Equal(t, int64(2), calls.Load(), "expired entry should be looked up again")
}

func TestStorageCacheZeroTTLNeverExpires(t *testing.T) {
	cfg := storageCacheConfig()
	cfg.TTL = 0
	cache := startStorageCache(t, cfg, storagetest.NewStorageHost().WithInMemoryStorageExtension("test"), testProcessorID, "logs")
	now := time.Unix(1_000_000, 0)
	cache.now = func() time.Time { return now }

	lookup, calls := countingLookup(map[string]any{"key": "value"})
	cached := WrapWithCache(cache, lookup)
	_, _, err := cached(t.Context(), "key")
	require.NoError(t, err)
	now = now.Add(24 * 365 * time.Hour)
	_, _, err = cached(t.Context(), "key")
	require.NoError(t, err)
	assert.Equal(t, int64(1), calls.Load())
	assert.Equal(t, 0, cache.Size(), "entry should be served from storage")
}

func TestStorageCacheNegativeCaching(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		cache := startStorageCache(t, storageCacheConfig(), storagetest.NewStorageHost().WithInMemoryStorageExtension("test"), testProcessorID, "logs")
		lookup, calls := countingLookup(nil)
		cached := WrapWithCache(cache, lookup)
		for range 2 {
			_, found, err := cached(t.Context(), "missing")
			require.NoError(t, err)
			assert.False(t, found)
		}
		assert.Equal(t, int64(2), calls.Load(), "not-found results should not be stored without negative_ttl")
	})

	t.Run("enabled", func(t *testing.T) {
		cfg := storageCacheConfig()
		cfg.NegativeTTL = 10 * time.Second
		cache := startStorageCache(t, cfg, storagetest.NewStorageHost().WithInMemoryStorageExtension("test"), testProcessorID, "logs")
		now := time.Unix(1_000_000, 0)
		cache.now = func() time.Time { return now }
		lookup, calls := countingLookup(nil)
		cached := WrapWithCache(cache, lookup)

		for range 2 {
			val, found, err := cached(t.Context(), "missing")
			require.NoError(t, err)
			assert.False(t, found)
			assert.Nil(t, val)
		}
		assert.Equal(t, int64(1), calls.Load(), "not-found result should be stored")

		now = now.Add(11 * time.Second)
		_, _, err := cached(t.Context(), "missing")
		require.NoError(t, err)
		assert.Equal(t, int64(2), calls.Load(), "negative entry should expire after negative_ttl")
	})
}

func TestStorageCacheNamespacedPerComponentAndSignal(t *testing.T) {
	dir := t.TempDir()
	lookup, calls := countingLookup(map[string]any{"key": "value"})

	writer := NewCache(storageCacheConfig())
	require.NoError(t, writer.Start(t.Context(), storagetest.NewStorageHost().WithFileBackedStorageExtension("test", dir), cacheSettings(testProcessorID, "logs")))
	_, _, err := WrapWithCache(writer, lookup)(t.Context(), "key")
	require.NoError(t, err)
	require.NoError(t, writer.Shutdown(t.Context()))

	for _, tc := range []struct {
		id     component.ID
		signal string
	}{
		{testProcessorID, "metrics"},
		{component.MustNewIDWithName("lookup", "other"), "logs"},
	} {
		cache := startStorageCache(t, storageCacheConfig(), storagetest.NewStorageHost().WithFileBackedStorageExtension("test", dir), tc.id, tc.signal)
		before := calls.Load()
		_, _, err := WrapWithCache(cache, lookup)(t.Context(), "key")
		require.NoError(t, err)
		assert.Equal(t, before+1, calls.Load(), "%s/%s should not see entries written by %s/logs", tc.id, tc.signal, testProcessorID)
	}
}

func TestStorageCacheStartErrors(t *testing.T) {
	t.Run("missing extension", func(t *testing.T) {
		err := NewCache(storageCacheConfig()).Start(t.Context(), storagetest.NewStorageHost(), cacheSettings(testProcessorID, "logs"))
		assert.ErrorContains(t, err, "not found")
	})
	t.Run("not a storage extension", func(t *testing.T) {
		cfg := storageCacheConfig()
		id := storagetest.NewNonStorageID("test")
		cfg.StorageID = &id
		err := NewCache(cfg).Start(t.Context(), storagetest.NewStorageHost().WithNonStorageExtension("test"), cacheSettings(testProcessorID, "logs"))
		assert.ErrorContains(t, err, "not a storage extension")
	})
}

func TestStorageCacheStartWithoutStorage(t *testing.T) {
	t.Run("storage unset uses memory", func(t *testing.T) {
		cache := NewCache(CacheConfig{Enabled: true, Size: 10, TTL: time.Minute})
		require.NoError(t, cache.Start(t.Context(), storagetest.NewStorageHost(), cacheSettings(testProcessorID, "logs")))
		lookup, calls := countingLookup(map[string]any{"key": "value"})
		cached := WrapWithCache(cache, lookup)
		for range 2 {
			_, _, err := cached(t.Context(), "key")
			require.NoError(t, err)
		}
		assert.Equal(t, int64(1), calls.Load())
		assert.Equal(t, 1, cache.Size())
		require.NoError(t, cache.Shutdown(t.Context()))
	})
	t.Run("disabled cache does not open storage", func(t *testing.T) {
		cfg := storageCacheConfig()
		cfg.Enabled = false
		cache := NewCache(cfg)
		require.NoError(t, cache.Start(t.Context(), storagetest.NewStorageHost(), cacheSettings(testProcessorID, "logs")))
		assert.Nil(t, cache.client.Load())
		require.NoError(t, cache.Shutdown(t.Context()))
	})
}

func TestStorageCacheUnreadableEntryIsMiss(t *testing.T) {
	cache := startStorageCache(t, storageCacheConfig(), storagetest.NewStorageHost().WithInMemoryStorageExtension("test"), testProcessorID, "logs")
	require.NoError(t, (*cache.client.Load()).Set(t.Context(), "key", []byte("not an entry")))

	lookup, calls := countingLookup(map[string]any{"key": "value"})
	cached := WrapWithCache(cache, lookup)
	val, found, err := cached(t.Context(), "key")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "value", val)
	assert.Equal(t, int64(1), calls.Load())

	_, _, err = cached(t.Context(), "key")
	require.NoError(t, err)
	assert.Equal(t, int64(1), calls.Load(), "unreadable entry should be overwritten with the fresh result")
}

func TestStorageCacheUnencodableValueIsReturned(t *testing.T) {
	cache := startStorageCache(t, storageCacheConfig(), storagetest.NewStorageHost().WithInMemoryStorageExtension("test"), testProcessorID, "logs")
	unencodable := make(chan int)
	lookup, calls := countingLookup(map[string]any{"key": unencodable})
	cached := WrapWithCache(cache, lookup)
	for range 2 {
		val, found, err := cached(t.Context(), "key")
		require.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, unencodable, val)
	}
	assert.Equal(t, int64(2), calls.Load(), "a value that cannot be stored should not be cached")
}

func TestStorageCacheConcurrentLookups(t *testing.T) {
	cache := startStorageCache(t, storageCacheConfig(), storagetest.NewStorageHost().WithInMemoryStorageExtension("test"), testProcessorID, "logs")
	lookup, _ := countingLookup(map[string]any{"a": "1", "b": "2"})
	cached := WrapWithCache(cache, lookup)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			key := []string{"a", "b"}[i%2]
			for range 50 {
				val, found, err := cached(t.Context(), key)
				assert.NoError(t, err)
				assert.True(t, found)
				assert.NotNil(t, val)
			}
		})
	}
	wg.Wait()
}

// failingStorage is a storage extension whose client fails every operation.
type failingStorage struct {
	component.StartFunc
	component.ShutdownFunc
}

func (failingStorage) GetClient(context.Context, component.Kind, component.ID, string) (storage.Client, error) {
	return failingClient{}, nil
}

type failingClient struct{}

var errStorageFailed = errors.New("storage failed")

func (failingClient) Get(context.Context, string) ([]byte, error) { return nil, errStorageFailed }
func (failingClient) Set(context.Context, string, []byte) error   { return errStorageFailed }
func (failingClient) Delete(context.Context, string) error        { return errStorageFailed }
func (failingClient) Batch(context.Context, ...*storage.Operation) error {
	return errStorageFailed
}
func (failingClient) Close(context.Context) error { return nil }

func TestStorageCacheLogsStorageFailures(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	settings := cacheSettings(testProcessorID, "logs")
	settings.TelemetrySettings.Logger = zap.New(core)
	host := storagetest.NewStorageHost().WithExtension(testStorageID, failingStorage{})

	cache := NewCache(storageCacheConfig())
	require.NoError(t, cache.Start(t.Context(), host, settings))
	t.Cleanup(func() { require.NoError(t, cache.Shutdown(t.Context())) })

	lookup, calls := countingLookup(map[string]any{"key": "value"})
	val, found, err := WrapWithCache(cache, lookup)(t.Context(), "key")
	require.NoError(t, err, "a storage failure must not fail the lookup")
	assert.True(t, found)
	assert.Equal(t, "value", val)
	assert.Equal(t, int64(1), calls.Load())

	assert.Equal(t, 1, logs.FilterMessage("Failed to read lookup cache entry from storage").Len())
	assert.Equal(t, 1, logs.FilterMessage("Failed to write lookup cache entry to storage").Len())
}

func TestStorageCacheLogsExpiredEntryDeleteFailure(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	cache := NewCache(storageCacheConfig())
	cache.logger = zap.New(core)
	now := time.Now()
	cache.now = func() time.Time { return now }

	var buf bytes.Buffer
	buf.WriteByte(storageFormatV1)
	require.NoError(t, gob.NewEncoder(&buf).Encode(storedEntry{Value: "old", Found: true, ExpiresAt: now.Add(-time.Second)}))

	_, _, hit := cache.storageGet(t.Context(), expiredEntryClient{data: buf.Bytes()}, "key")
	assert.False(t, hit)
	assert.Equal(t, 1, logs.FilterMessage("Failed to delete expired lookup cache entry from storage").Len())
}

// expiredEntryClient returns data from Get and fails Delete.
type expiredEntryClient struct {
	failingClient
	data []byte
}

func (c expiredEntryClient) Get(context.Context, string) ([]byte, error) { return c.data, nil }
