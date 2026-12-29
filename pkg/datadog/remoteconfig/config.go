// Copyright The OpenTelemetry Authors
// Copyright 2026-present Datadog, Inc.
// SPDX-License-Identifier: Apache-2.0

package remoteconfig // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/remoteconfig"

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/DataDog/datadog-agent/pkg/version"
	"go.opentelemetry.io/collector/config/configopaque"
)

// The RC backend requires an Agent-compatible identity.
const agentCompatibilityVersion = "7.1000.0-otel"

// APIConfig holds Collector-owned credentials for the RC backend.
type APIConfig struct {
	Key  configopaque.String
	Site string
}

// Config configures SDK Remote Configuration.
type Config struct {
	// Enabled starts SDK Remote Configuration.
	Enabled            bool      `mapstructure:"enabled"`
	API                APIConfig `mapstructure:"-"`
	AgentVersion       string    `mapstructure:"-"`
	MaxRequestBodySize int64     `mapstructure:"-"`
	// CacheDirectory is an absolute, per-instance cache path.
	CacheDirectory string `mapstructure:"cache_directory"`
	// RefreshInterval overrides polling; zero follows the backend.
	RefreshInterval time.Duration `mapstructure:"refresh_interval"`
	// RequestTimeout limits SDK-facing engine calls.
	RequestTimeout time.Duration `mapstructure:"request_timeout"`
}

// DefaultConfig leaves polling intervals under backend control.
func DefaultConfig() *Config {
	return &Config{
		API:                APIConfig{Site: "datadoghq.com"},
		AgentVersion:       agentCompatibilityVersion,
		MaxRequestBodySize: 1 << 20,
		RequestTimeout:     5 * time.Second,
	}
}

var sitePattern = regexp.MustCompile(`^[a-z0-9]+(?:[.-][a-z0-9]+)*$`)

// ValidateConfig checks resolved settings before opening the listener or RC cache.
func ValidateConfig(c *Config) error {
	if strings.TrimSpace(string(c.API.Key)) == "" {
		return errors.New("api.key must be configured in the Collector")
	}
	if !sitePattern.MatchString(c.API.Site) {
		return errors.New("api.site must be a Datadog site hostname")
	}
	if !filepath.IsAbs(c.CacheDirectory) {
		return errors.New("cache_directory must be an absolute path")
	}
	if c.RefreshInterval != 0 && c.RefreshInterval < 5*time.Second || c.RequestTimeout <= 0 {
		return errors.New("refresh_interval must be zero or at least 5s and request_timeout must be positive")
	}
	if c.MaxRequestBodySize <= 0 {
		return errors.New("max_request_body_size must be positive")
	}
	parsed, err := version.New(c.AgentVersion, "")
	if err != nil || parsed.GetNumber() == "6.0.0" || parsed.GetNumber() == "0.0.0" {
		return errors.New("RC requires a valid Agent compatibility version")
	}
	return nil
}
