// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package windows

import (
	"errors"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"golang.org/x/sys/windows"
)

func TestGetValidPublisher(t *testing.T) {
	publisherCache := newPublisherCache(defaultPublisherCacheSize, zap.NewNop())
	defer func() {
		require.NoError(t, publisherCache.evictAll())
	}()

	// Provider "Application" exists in all Windows versions.
	publisher, openPublisherErr := publisherCache.get("Application", nil)
	require.NoError(t, openPublisherErr)
	require.True(t, publisher.Valid())

	// Get the same publisher again.
	publisher, openPublisherErr = publisherCache.get("Application", nil)
	require.NoError(t, openPublisherErr)
	require.True(t, publisher.Valid())
}

func TestGetInvalidPublisher(t *testing.T) {
	publisherCache := newPublisherCache(defaultPublisherCacheSize, zap.NewNop())
	defer func() {
		require.NoError(t, publisherCache.evictAll())
	}()

	// Provider "InvalidProvider" does not exist in any Windows version.
	publisher, openPublisherErr := publisherCache.get("InvalidProvider", nil)
	require.Error(t, openPublisherErr, "%v", publisherCache)
	require.False(t, publisher.Valid())

	// Get "InvalidProvider" publisher again.
	publisher, openPublisherErr = publisherCache.get("InvalidProvider", nil)
	require.NoError(t, openPublisherErr) // It is cached, no error opening it.
	require.False(t, publisher.Valid())
}

func TestEmptyPublisherNameBehavior(t *testing.T) {
	publisherCache := newPublisherCache(defaultPublisherCacheSize, zap.NewNop())
	defer func() {
		require.NoError(t, publisherCache.evictAll())
	}()

	publisher, openPublisherErr := publisherCache.get("", nil)
	require.NoError(t, openPublisherErr) // There should be no error for an empty provider.
	require.False(t, publisher.Valid())

	// Checked that the cached version works as expected.
	publisher, openPublisherErr = publisherCache.get("", nil)
	require.NoError(t, openPublisherErr)
	require.False(t, publisher.Valid())
}

func TestValidAndInvalidPublishers(t *testing.T) {
	publisherCache := newPublisherCache(defaultPublisherCacheSize, zap.NewNop())
	defer func() {
		require.NoError(t, publisherCache.evictAll())
	}()

	// Provider "Application" exists in all Windows versions.
	publisher, openPublisherErr := publisherCache.get("Application", nil)
	require.NoError(t, openPublisherErr)
	require.True(t, publisher.Valid())

	// Provider "InvalidProvider" does not exist in any Windows version.
	publisher, openPublisherErr = publisherCache.get("InvalidProvider", nil)
	require.Error(t, openPublisherErr, "%v", publisherCache)
	require.False(t, publisher.Valid())

	// Get the existing publisher again.
	publisher, openPublisherErr = publisherCache.get("Application", nil)
	require.NoError(t, openPublisherErr)
	require.True(t, publisher.Valid())

	// Get "InvalidProvider" publisher again.
	publisher, openPublisherErr = publisherCache.get("InvalidProvider", nil)
	require.NoError(t, openPublisherErr) // It is cached, no error opening it.
	require.False(t, publisher.Valid())
}

// mockPublisherAPI fakes the publisher syscalls. Providers prefixed "Invalid" fail to open.
// It returns the set of currently open handles.
func mockPublisherAPI(t *testing.T) map[uintptr]string {
	originalOpen, originalClose := evtOpenPublisherMetadata, evtClose
	t.Cleanup(func() {
		evtOpenPublisherMetadata, evtClose = originalOpen, originalClose
	})

	open := map[uintptr]string{}
	var next uintptr
	evtOpenPublisherMetadata = func(_ uintptr, publisherIdentity, _ *uint16, _, _ uint32) (uintptr, error) {
		provider := windows.UTF16PtrToString(publisherIdentity)
		if strings.HasPrefix(provider, "Invalid") {
			return 0, syscall.Errno(15002) // ERROR_EVT_PUBLISHER_METADATA_NOT_FOUND
		}
		next++
		open[next] = provider
		return next, nil
	}
	evtClose = func(handle uintptr) error {
		if _, ok := open[handle]; !ok {
			t.Errorf("closed unknown or already closed handle %d", handle)
		}
		delete(open, handle)
		return nil
	}
	return open
}

func TestPublisherCacheIsBounded(t *testing.T) {
	open := mockPublisherAPI(t)
	const size = 4
	cache := newPublisherCache(size, zap.NewNop())

	for i := range 3 * size {
		publisher, err := cache.get("Provider"+strconv.Itoa(i), nil)
		require.NoError(t, err)
		require.True(t, publisher.Valid())
		require.LessOrEqual(t, cache.cache.Len(), size)
	}
	require.Equal(t, size, cache.cache.Len())
	require.Len(t, open, size, "evicted publishers must be closed")

	require.NoError(t, cache.evictAll())
	require.Empty(t, open)
	require.Zero(t, cache.cache.Len())
}

func TestPublisherCacheKeepsRecentlyUsed(t *testing.T) {
	open := mockPublisherAPI(t)
	const size = 4
	cache := newPublisherCache(size, zap.NewNop())
	defer func() { require.NoError(t, cache.evictAll()) }()

	hot, err := cache.get("Hot", nil)
	require.NoError(t, err)

	for i := range 3 * size {
		_, err = cache.get("Invalid"+strconv.Itoa(i), nil)
		require.Error(t, err)

		publisher, err := cache.get("Hot", nil)
		require.NoError(t, err)
		require.Equal(t, hot, publisher, "recently used publisher should not be reopened")
	}
	require.Equal(t, map[uintptr]string{hot.handle: "Hot"}, open)
}

func TestPublisherCacheInvalidIsRetriedAfterEviction(t *testing.T) {
	mockPublisherAPI(t)
	cache := newPublisherCache(1, zap.NewNop())
	defer func() { require.NoError(t, cache.evictAll()) }()

	_, err := cache.get("InvalidProvider", nil)
	require.Error(t, err)
	_, err = cache.get("InvalidProvider", nil)
	require.NoError(t, err, "failed open is cached")

	_, err = cache.get("Other", nil)
	require.NoError(t, err)
	_, err = cache.get("InvalidProvider", nil)
	require.Error(t, err, "open is retried once evicted")
}

func TestPublisherCacheEmptyProviderNotCached(t *testing.T) {
	mockPublisherAPI(t)
	cache := newPublisherCache(1, zap.NewNop())
	defer func() { require.NoError(t, cache.evictAll()) }()

	_, err := cache.get("Provider", nil)
	require.NoError(t, err)
	_, err = cache.get("", nil)
	require.NoError(t, err)
	require.True(t, cache.cache.Contains("Provider"), "empty provider must not evict real publishers")
}

func TestPublisherCacheEvictAllWithoutStart(t *testing.T) {
	var cache *publisherCache
	require.NoError(t, cache.evictAll())
}

func TestPublisherCacheCloseErrorIncludesProvider(t *testing.T) {
	mockPublisherAPI(t)
	evtClose = func(uintptr) error { return errors.New("close failed") }
	cache := newPublisherCache(1, zap.NewNop())

	_, err := cache.get("Provider", nil)
	require.NoError(t, err)

	err = cache.evictAll()
	require.ErrorContains(t, err, `provider "Provider"`)
	require.ErrorContains(t, err, "close failed")
}
