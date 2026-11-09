// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor"

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

// backgroundSource starts the wrapped source in a goroutine, retrying until
// it succeeds, so that a source that cannot start yet does not fail the
// collector. Lookups made before the source has started are not found.
type backgroundSource struct {
	lookupsource.Source
	retryInterval time.Duration
	logger        *zap.Logger

	// started is set once the wrapped Start succeeds. Lookups check it
	// before calling the wrapped source, and the atomic store orders
	// everything Start wrote before those lookups.
	started atomic.Bool

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newBackgroundSource(source lookupsource.Source, retryInterval time.Duration, logger *zap.Logger) *backgroundSource {
	return &backgroundSource{
		Source:        source,
		retryInterval: retryInterval,
		logger:        logger,
	}
}

func (s *backgroundSource) Start(_ context.Context, host component.Host) error {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.wg.Add(1)
	go s.startLoop(ctx, host)
	return nil
}

func (s *backgroundSource) startLoop(ctx context.Context, host component.Host) {
	defer s.wg.Done()

	ticker := time.NewTicker(s.retryInterval)
	defer ticker.Stop()

	for {
		err := s.Source.Start(ctx, host)
		if err == nil {
			s.started.Store(true)
			return
		}
		if ctx.Err() != nil {
			return
		}
		s.logger.Warn("failed to start lookup source; lookups are not found until it starts",
			zap.String("source", s.Type()), zap.Duration("retry_interval", s.retryInterval), zap.Error(err))

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *backgroundSource) Lookup(ctx context.Context, key string) (any, bool, error) {
	if !s.started.Load() {
		return nil, false, nil
	}
	return s.Source.Lookup(ctx, key)
}

// Shutdown stops any pending start attempt, waits for it to return, then
// shuts down the wrapped source.
func (s *backgroundSource) Shutdown(ctx context.Context) error {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
	return s.Source.Shutdown(ctx)
}
