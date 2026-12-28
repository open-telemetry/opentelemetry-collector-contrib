// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package credentialsfile provides a ValueResolver interface for resolving
// secret values from either inline config strings or watched files.
package credentialsfile // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/internal/credentialsfile"

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"
)

var (
	errNoValueProvided                 = errors.New("no value or file path provided")
	errRetryOnFailureInvalidMaxRetries = errors.New("retry_on_failure.max_retries must be greater or equal to 0 when retry_on_failure.enabled is true")
	errRetryOnFailureInvalidInterval   = errors.New("retry_on_failure.interval must be greater than 0 when retry_on_failure.enabled is true")
)

// ValueResolver provides access to a secret value that may come from
// an inline config string or a watched file.
type ValueResolver interface {
	// Value returns the current secret value.
	Value() string
	// Start begins any background operations (e.g., file watching).
	Start(ctx context.Context) error
	// Shutdown stops any background operations.
	Shutdown() error
}

// RetryOnFailureConfig configures retry on missing credentials file.
type RetryOnFailureConfig struct {
	// Enabled defines if any retry logic should be done on a missing file.
	// Defaults to false.
	Enabled bool `mapstructure:"enabled,omitempty"`

	// MaxRetries is the maximum number of times to retry reading the file.
	// If it's value is set to 0, it means that the retry will continue infinity.
	// Defaults to 0.
	MaxRetries int `mapstructure:"max_retries,omitempty"`

	// Interval is the interval between retries.
	// Defaults to 0 seconds.
	Interval time.Duration `mapstructure:"interval,omitempty"`
}

func (rfg *RetryOnFailureConfig) Validate() error {
	if rfg.Enabled {
		if rfg.MaxRetries < 0 {
			return errRetryOnFailureInvalidMaxRetries
		}
		if rfg.Interval <= 0 {
			return errRetryOnFailureInvalidInterval
		}
	}
	return nil
}

// Option configures a ValueResolver.
type Option func(*options)

type options struct {
	onChange     func(string)
	retryCfg     RetryOnFailureConfig
	clearOnEmpty bool
}

// WithOnChange registers a callback invoked with the new value after each
// successful file reload. Not called for static values.
func WithOnChange(fn func(string)) Option {
	return func(o *options) { o.onChange = fn }
}

// WithClearOnEmpty makes a file that is emptied after start clear the value
// instead of keeping the last one. An empty file at start is still an error.
func WithClearOnEmpty() Option {
	return func(o *options) { o.clearOnEmpty = true }
}

// WithRetry enables retrying to read a credentials file.
func WithRetry(rfc RetryOnFailureConfig) Option {
	return func(o *options) {
		o.retryCfg = rfc
	}
}

// NewValueResolver returns a ValueResolver appropriate for the given inputs.
// If filePath is non-empty, returns a FileWatcher that watches the file for changes.
// Otherwise returns a StaticValue wrapping inlineValue.
// Returns an error if both inlineValue and filePath are empty.
func NewValueResolver(inlineValue, filePath string, logger *zap.Logger, opts ...Option) (ValueResolver, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if filePath != "" {
		return newFileWatcher(filePath, logger, o.onChange, o.retryCfg, o.clearOnEmpty), nil
	}
	if inlineValue == "" {
		return nil, errNoValueProvided
	}
	return staticValue(inlineValue), nil
}

// staticValue is a ValueResolver that returns a fixed string.
type staticValue string

func (s staticValue) Value() string             { return string(s) }
func (staticValue) Start(context.Context) error { return nil }
func (staticValue) Shutdown() error             { return nil }
