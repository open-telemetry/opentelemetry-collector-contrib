// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package productproxy forwards Datadog SDK product payloads that have no
// OpenTelemetry pipeline equivalent from the shared SDK listener to Datadog.
package productproxy // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/productproxy"

import (
	"errors"
	"strings"
	"time"

	"go.opentelemetry.io/collector/config/configopaque"
)

// ProductConfig enables forwarding for one Datadog product.
type ProductConfig struct {
	Enabled bool `mapstructure:"enabled"`
}

// Config selects the Datadog SDK products whose payloads the SDK listener
// forwards. Every product is disabled by default.
type Config struct {
	// DefaultEnv is reported to Datadog for payloads without an env tag.
	DefaultEnv string `mapstructure:"default_env"`
	// Tags are added to every forwarded payload, for example "env:prod".
	Tags []string `mapstructure:"tags"`
	// ApplicationKey is sent only to LLM Observability evaluation endpoints.
	ApplicationKey configopaque.String `mapstructure:"application_key"`
	// RequestTimeout bounds each forwarded request. Defaults to 30s.
	RequestTimeout time.Duration `mapstructure:"request_timeout"`

	ContinuousProfiling   ProductConfig `mapstructure:"continuous_profiling"`
	DataStreamsMonitoring ProductConfig `mapstructure:"data_streams_monitoring"`
	DataJobsMonitoring    ProductConfig `mapstructure:"data_jobs_monitoring"`
	LLMObservability      ProductConfig `mapstructure:"llm_observability"`
	CIVisibility          ProductConfig `mapstructure:"ci_visibility"`
	LiveDebugging         ProductConfig `mapstructure:"live_debugging"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// DefaultConfig returns a configuration with every product disabled.
func DefaultConfig() *Config {
	return &Config{RequestTimeout: 30 * time.Second}
}

// Enabled reports whether any product forwarding is enabled.
func (c *Config) Enabled() bool {
	return c != nil && (c.ContinuousProfiling.Enabled || c.DataStreamsMonitoring.Enabled ||
		c.DataJobsMonitoring.Enabled || c.LLMObservability.Enabled || c.CIVisibility.Enabled ||
		c.LiveDebugging.Enabled)
}

// ValidateConfig checks product settings against the Datadog site that every
// forwarded request is sent to.
func ValidateConfig(c *Config, site string) error {
	if !c.Enabled() {
		return nil
	}
	if c.RequestTimeout <= 0 {
		return errors.New("products.request_timeout must be positive")
	}
	// Destinations are always <subdomain>.<site>, so the site must be a bare
	// DNS suffix and never a URL or a client-selected upstream.
	if site == "" || strings.ContainsAny(site, "/:@?#\\ \t\r\n") || strings.Trim(site, ".") != site {
		return errors.New("api.site must be a DNS suffix when products are enabled")
	}
	for _, tag := range c.Tags {
		if strings.ContainsAny(tag, ",\r\n") {
			return errors.New("products.tags entries must not contain commas or newlines")
		}
	}
	return nil
}
