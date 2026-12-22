// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package signingprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/signingprocessor"

import (
	"context"
	"errors"
	"time"

	"github.com/cenkalti/backoff/v7"
	"go.opentelemetry.io/collector/config/configretry"
	"go.uber.org/zap"
)

// transientError marks a key source failure that is worth retrying, such as an
// unreachable server or a secret that has not been created yet. Any error that
// is not marked transient (bad credentials, malformed key material, missing
// field) is treated as permanent and returned immediately.
type transientError struct {
	err error
}

func (e *transientError) Error() string { return e.err.Error() }

func (e *transientError) Unwrap() error { return e.err }

func markTransient(err error) error {
	if err == nil {
		return nil
	}
	return &transientError{err: err}
}

func isTransient(err error) bool {
	var t *transientError
	return errors.As(err, &t)
}

// loadWithRetry runs load, retrying transient failures with exponential backoff
// as configured by cfg. With retries disabled, load runs exactly once.
func loadWithRetry(
	ctx context.Context,
	cfg configretry.BackOffConfig,
	logger *zap.Logger,
	source string,
	load func(context.Context) (KeyMaterialProvider, error),
) (KeyMaterialProvider, error) {
	if !cfg.Enabled {
		return load(ctx)
	}

	b := &backoff.ExponentialBackOff{
		InitialInterval:     cfg.InitialInterval,
		RandomizationFactor: cfg.RandomizationFactor,
		Multiplier:          cfg.Multiplier,
		MaxInterval:         cfg.MaxInterval,
	}
	attempt := 0
	provider, err := backoff.Retry(ctx,
		func() (KeyMaterialProvider, error) {
			attempt++
			provider, err := load(ctx)
			if err != nil && !isTransient(err) {
				return nil, backoff.Permanent(err)
			}
			return provider, err
		},
		backoff.WithBackOff(b),
		backoff.WithMaxElapsedTime(cfg.MaxElapsedTime),
		backoff.WithNotify(func(err error, next time.Duration) {
			logger.Warn("Key source unavailable, retrying",
				zap.String("source", source),
				zap.Int("attempt", attempt),
				zap.Duration("retry_in", next),
				zap.Error(err),
			)
		}),
	)
	err = unwrapRetryError(err)
	if err != nil && attempt > 1 {
		logger.Error("Key source still unavailable, giving up",
			zap.String("source", source),
			zap.Int("attempts", attempt),
			zap.Duration("max_elapsed_time", cfg.MaxElapsedTime),
			zap.Error(err),
		)
	}
	return provider, err
}

func unwrapRetryError(err error) error {
	re := backoff.AsRetryError(err)
	if re == nil {
		return err
	}
	if re.Cause != nil &&
		!errors.Is(re.Cause, backoff.ErrPermanent) &&
		!errors.Is(re.Cause, backoff.ErrMaxElapsedTime) &&
		!errors.Is(re.Cause, backoff.ErrExhausted) {
		return re.Cause
	}
	if re.LastErr != nil {
		return re.LastErr
	}
	return err
}
