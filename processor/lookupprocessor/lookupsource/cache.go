// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupsource // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"

import (
	"bytes"
	"container/list"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.uber.org/zap"
)

type CacheConfig struct {
	Enabled bool `mapstructure:"enabled"`

	Size int `mapstructure:"size"`

	TTL time.Duration `mapstructure:"ttl"`

	// NegativeTTL is the time-to-live for negative cache entries (not found results).
	// Set to 0 to disable negative caching.
	// Default: 0 (disabled)
	NegativeTTL time.Duration `mapstructure:"negative_ttl"`

	// StorageID is the ID of a storage extension (e.g. file_storage) that backs
	// the cache, so entries persist across collector restarts. When unset, the
	// cache is held in memory. Size applies only to the in-memory cache; a
	// storage extension manages its own retention.
	StorageID *component.ID `mapstructure:"storage"`
}

func (c CacheConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if c.Size <= 0 {
		return errors.New("cache.size must be greater than 0 when cache is enabled")
	}
	if c.TTL < 0 {
		return errors.New("cache.ttl cannot be negative")
	}
	if c.NegativeTTL < 0 {
		return errors.New("cache.negative_ttl cannot be negative")
	}
	return nil
}

type cacheEntry struct {
	key       string
	value     any
	found     bool
	expiresAt time.Time
	element   *list.Element
}

func (e *cacheEntry) isExpired() bool {
	if e.expiresAt.IsZero() {
		return false
	}
	return time.Now().After(e.expiresAt)
}

// Cache holds lookup results in memory, or in a storage extension when
// StorageID is set.
type Cache struct {
	config  CacheConfig
	mu      sync.RWMutex
	entries map[string]*cacheEntry
	order   *list.List

	// client is set by Start when StorageID is configured. Lookups read it
	// concurrently with Start and Shutdown, so it is held atomically.
	client atomic.Pointer[storage.Client]
	// logger reports storage failures. Start sets it before storing client,
	// and lookups read it only after loading client.
	logger *zap.Logger
	now    func() time.Time
}

// NewCache creates a cache from cfg. Call Start to open storage.
func NewCache(cfg CacheConfig) *Cache {
	return &Cache{
		config:  cfg,
		entries: make(map[string]*cacheEntry, cfg.Size),
		order:   list.New(),
		now:     time.Now,
		logger:  zap.NewNop(),
	}
}

// Start resolves the storage extension named by StorageID from host and opens
// a client namespaced to settings.ID and settings.Signal, so processor instances
// sharing one extension do not share entries. It is a no-op when the cache is
// disabled or StorageID is unset.
func (c *Cache) Start(ctx context.Context, host component.Host, settings CreateSettings) error {
	if !c.config.Enabled || c.config.StorageID == nil {
		return nil
	}
	ext, ok := host.GetExtensions()[*c.config.StorageID]
	if !ok {
		return fmt.Errorf("storage extension %q not found", c.config.StorageID)
	}
	storageExt, ok := ext.(storage.Extension)
	if !ok {
		return fmt.Errorf("extension %q is not a storage extension", c.config.StorageID)
	}
	client, err := storageExt.GetClient(ctx, component.KindProcessor, settings.ID, settings.Signal)
	if err != nil {
		return fmt.Errorf("failed to get storage client: %w", err)
	}
	if settings.TelemetrySettings.Logger != nil {
		c.logger = settings.TelemetrySettings.Logger
	}
	c.client.Store(&client)
	return nil
}

// Shutdown closes the storage client opened by Start, if any.
func (c *Cache) Shutdown(ctx context.Context) error {
	if client := c.client.Swap(nil); client != nil {
		return (*client).Close(ctx)
	}
	return nil
}

// get retrieves a value from the cache and indicates whether the original lookup found a value.
// Returns (value, lookupFound, cacheHit).
func (c *Cache) get(key string) (any, bool, bool) {
	c.mu.RLock()
	entry, exists := c.entries[key]
	c.mu.RUnlock()

	if !exists {
		return nil, false, false
	}

	if !entry.isExpired() {
		return entry.value, entry.found, true
	}

	c.mu.Lock()
	// Re-check after acquiring write lock
	if entry, exists = c.entries[key]; exists && entry.isExpired() {
		c.removeEntryLocked(entry)
	}
	c.mu.Unlock()
	return nil, false, false
}

// set adds or updates a value in the cache.
func (c *Cache) set(key string, value any, found bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Invalid cache size means this cache cannot store entries.
	// Config validation should reject this, but keep runtime behavior safe.
	if c.config.Size <= 0 {
		return
	}

	expiresAt, ok := c.expiry(found, time.Now())
	if !ok {
		return
	}

	if existing, exists := c.entries[key]; exists {
		existing.value = value
		existing.found = found
		existing.expiresAt = expiresAt
		// MRU: move to back (most recently used)
		c.order.MoveToBack(existing.element)
		return
	}

	// Evict oldest entry if at capacity
	for len(c.entries) >= c.config.Size && c.order.Len() > 0 {
		oldest := c.order.Front()
		if entry, ok := oldest.Value.(*cacheEntry); ok {
			c.removeEntryLocked(entry)
		} else {
			c.order.Remove(oldest)
		}
	}

	entry := &cacheEntry{
		key:       key,
		value:     value,
		found:     found,
		expiresAt: expiresAt,
	}
	entry.element = c.order.PushBack(entry)
	c.entries[key] = entry
}

// expiry returns when an entry stored at now expires (zero means never), and
// false when the result should not be cached at all.
func (c *Cache) expiry(found bool, now time.Time) (time.Time, bool) {
	ttl := c.config.TTL
	if !found {
		if c.config.NegativeTTL == 0 {
			return time.Time{}, false
		}
		ttl = c.config.NegativeTTL
	}
	if ttl > 0 {
		return now.Add(ttl), true
	}
	return time.Time{}, true
}

// Clear removes all in-memory entries. It does not affect entries held in a
// storage extension.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]*cacheEntry)
	c.order.Init()
}

func (c *Cache) Size() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

// removeEntryLocked removes an entry from the cache.
// Must be called with the write lock held.
func (c *Cache) removeEntryLocked(entry *cacheEntry) {
	c.order.Remove(entry.element)
	delete(c.entries, entry.key)
}

// WrapWithCache wraps a lookup function with caching.
//
// The cache supports:
//   - LRU eviction when max size is reached
//   - TTL-based expiration for positive results
//   - Negative caching (caching "not found" results) with separate TTL
//   - Persistence through a storage extension when StorageID is set; the
//     cache's Start must be called from the source's Start for this to apply
//
// Example:
//
//	cache := lookupsource.NewCache(lookupsource.CacheConfig{
//	    Enabled:     true,
//	    Size:        1000,
//	    TTL:         5 * time.Minute,
//	    NegativeTTL: 1 * time.Minute,
//	})
//	cachedLookup := lookupsource.WrapWithCache(cache, myLookupFunc)
func WrapWithCache(cache *Cache, fn LookupFunc) LookupFunc {
	if cache == nil || !cache.config.Enabled {
		return fn
	}
	return func(ctx context.Context, key string) (any, bool, error) {
		if client := cache.client.Load(); client != nil {
			return cache.storageLookup(ctx, *client, key, fn)
		}

		if val, lookupFound, cacheHit := cache.get(key); cacheHit {
			return val, lookupFound, nil
		}

		val, found, err := fn(ctx, key)
		if err != nil {
			return nil, false, err
		}

		cache.set(key, val, found)
		return val, found, nil
	}
}

// storageFormatV1 prefixes every stored entry so a later format change can
// tell old entries apart and treat them as misses.
const storageFormatV1 byte = 1

// storedEntry is the serialized form of a storage-backed cache entry. It is
// gob-encoded so lookup results keep their Go types across restarts (int64
// stays int64 rather than becoming float64 as it would through JSON, and
// []byte, map[string]any and []any nest as-is), which keeps the attribute
// types the processor writes identical on a cache hit and a miss.
type storedEntry struct {
	Value     any
	Found     bool
	ExpiresAt time.Time
}

func init() {
	// Lookup results of these types are held in the interface-typed Value.
	gob.Register(map[string]any{})
	gob.Register([]any{})
}

// storageLookup serves key from the storage extension, falling back to fn on a
// miss and storing its result. Storage failures and unreadable entries count
// as misses, so a storage problem never fails the lookup itself.
func (c *Cache) storageLookup(ctx context.Context, client storage.Client, key string, fn LookupFunc) (any, bool, error) {
	if val, lookupFound, cacheHit := c.storageGet(ctx, client, key); cacheHit {
		return val, lookupFound, nil
	}

	val, found, err := fn(ctx, key)
	if err != nil {
		return nil, false, err
	}

	if expiresAt, ok := c.expiry(found, c.now()); ok {
		var buf bytes.Buffer
		buf.WriteByte(storageFormatV1)
		if gob.NewEncoder(&buf).Encode(storedEntry{Value: val, Found: found, ExpiresAt: expiresAt}) == nil {
			if err := client.Set(ctx, key, buf.Bytes()); err != nil {
				c.logger.Debug("Failed to write lookup cache entry to storage", zap.Error(err))
			}
		}
	}
	return val, found, nil
}

// storageGet returns (value, lookupFound, cacheHit) like get. An expired entry
// is deleted from storage when read.
func (c *Cache) storageGet(ctx context.Context, client storage.Client, key string) (any, bool, bool) {
	data, err := client.Get(ctx, key)
	if err != nil {
		c.logger.Debug("Failed to read lookup cache entry from storage", zap.Error(err))
		return nil, false, false
	}
	if len(data) == 0 || data[0] != storageFormatV1 {
		return nil, false, false
	}
	var entry storedEntry
	if gob.NewDecoder(bytes.NewReader(data[1:])).Decode(&entry) != nil {
		return nil, false, false
	}
	if !entry.ExpiresAt.IsZero() && c.now().After(entry.ExpiresAt) {
		if err := client.Delete(ctx, key); err != nil {
			c.logger.Debug("Failed to delete expired lookup cache entry from storage", zap.Error(err))
		}
		return nil, false, false
	}
	return entry.Value, entry.Found, true
}
