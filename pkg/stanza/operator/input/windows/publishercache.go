// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package windows // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/input/windows"

import (
	"fmt"

	"github.com/hashicorp/golang-lru/v2/simplelru"
	"go.uber.org/multierr"
	"go.uber.org/zap"
)

// publisherCache is an LRU cache of publishers keyed by provider name. Evicted
// publishers are closed. It is not safe for concurrent use.
type publisherCache struct {
	cache     *simplelru.LRU[string, Publisher]
	logger    *zap.Logger
	closeErrs error
}

func newPublisherCache(size int, logger *zap.Logger) *publisherCache {
	c := &publisherCache{logger: logger}
	// NewLRU only errors on a non-positive size, which config validation rejects.
	c.cache, _ = simplelru.NewLRU(size, func(provider string, publisher Publisher) {
		if err := publisher.Close(); err != nil {
			c.closeErrs = multierr.Append(c.closeErrs, fmt.Errorf("provider %q: %w", provider, err))
		}
	})
	return c
}

func (c *publisherCache) get(provider string, logFilePath *string) (Publisher, error) {
	// Nothing to format for an empty provider, see issue #35135.
	if provider == "" {
		return NewPublisher(), nil
	}

	if publisher, ok := c.cache.Get(provider); ok {
		return publisher, nil
	}

	publisher := NewPublisher()
	err := publisher.Open(provider, logFilePath)

	// Store the publisher even on error so the open isn't retried until it is evicted.
	c.cache.Add(provider, publisher)
	if c.closeErrs != nil {
		c.logger.Warn("Failed to close evicted publisher", zap.Error(c.closeErrs))
		c.closeErrs = nil
	}

	return publisher, err
}

// evictAll closes and removes all cached publishers.
func (c *publisherCache) evictAll() error {
	if c == nil {
		return nil
	}
	c.cache.Purge()
	errs := c.closeErrs
	c.closeErrs = nil
	return errs
}
