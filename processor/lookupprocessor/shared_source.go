// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor"

import (
	"context"
	"sync"

	"go.opentelemetry.io/collector/component"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

// sharedSourceKey identifies a lookup processor component instance. The
// collector builds one processor per pipeline from the same ID and config.
type sharedSourceKey struct {
	id  component.ID
	cfg *Config
}

// sharedSources hands the processors built for one component instance a
// single source, so its data is held, started and polled once no matter how
// many pipelines use the component.
//
// Unlike internal/sharedcomponent, which shuts the shared component down on
// the first Shutdown, the source is shut down only after the last processor
// using it shuts down: the collector shuts pipelines down one at a time, and
// a processor in a pipeline still draining must keep a working source.
type sharedSources struct {
	mu      sync.Mutex
	entries map[sharedSourceKey]*sharedSource
}

type sharedSource struct {
	source lookupsource.Source
	// refs counts the processors using source. Guarded by sharedSources.mu.
	refs int

	startOnce sync.Once
	startErr  error
}

func newSharedSources() *sharedSources {
	return &sharedSources{entries: make(map[sharedSourceKey]*sharedSource)}
}

// acquire returns a handle to the source for key, creating it on first use.
// Each handle must be shut down once.
func (s *sharedSources) acquire(key sharedSourceKey, create func() (lookupsource.Source, error)) (lookupsource.Source, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.entries[key]
	if !ok {
		source, err := create()
		if err != nil {
			return nil, err
		}
		entry = &sharedSource{source: source}
		s.entries[key] = entry
	}
	entry.refs++
	return &sharedSourceHandle{Source: entry.source, owner: s, key: key, entry: entry}, nil
}

func (s *sharedSources) release(ctx context.Context, key sharedSourceKey, entry *sharedSource) error {
	s.mu.Lock()
	entry.refs--
	last := entry.refs == 0
	if last {
		delete(s.entries, key)
	}
	s.mu.Unlock()

	if !last {
		return nil
	}
	return entry.source.Shutdown(ctx)
}

// sharedSourceHandle is one processor's view of a shared source. Lookup and
// Type pass through; Start and Shutdown are counted across all handles.
type sharedSourceHandle struct {
	lookupsource.Source
	owner *sharedSources
	key   sharedSourceKey
	entry *sharedSource

	shutdownOnce sync.Once
}

// Start starts the shared source on the first call and returns that call's
// result to every handle.
func (h *sharedSourceHandle) Start(ctx context.Context, host component.Host) error {
	h.entry.startOnce.Do(func() {
		h.entry.startErr = h.entry.source.Start(ctx, host)
	})
	return h.entry.startErr
}

// Shutdown releases this handle, shutting the shared source down when it is
// the last one.
func (h *sharedSourceHandle) Shutdown(ctx context.Context) error {
	var err error
	h.shutdownOnce.Do(func() {
		err = h.owner.release(ctx, h.key, h.entry)
	})
	return err
}
