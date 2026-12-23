// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package noop provides a no-operation lookup source for testing.
package noop // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/noop"

import (
	"context"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

const sourceType = "noop"

// Config is the configuration for the noop source, which has no settings.
type Config struct{}

// Validate implements lookupsource.SourceConfig.
func (*Config) Validate() error {
	return nil
}

// NewFactory creates a factory for the noop source.
func NewFactory() lookupsource.SourceFactory {
	return lookupsource.NewSourceFactory(
		sourceType,
		createDefaultConfig,
		createSource,
	)
}

func createDefaultConfig() lookupsource.SourceConfig {
	return &Config{}
}

func createSource(
	_ context.Context,
	_ lookupsource.CreateSettings,
	_ lookupsource.SourceConfig,
) (lookupsource.Source, error) {
	return lookupsource.NewSource(
		noopLookup,
		func() string { return sourceType },
		nil, // no start needed
		nil, // no shutdown needed
	), nil
}

// noopLookup always returns not found.
func noopLookup(_ context.Context, _ string) (any, bool, error) {
	return nil, false, nil
}
