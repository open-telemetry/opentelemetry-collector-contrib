// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package libhoneyreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/libhoneyreceiver"

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/confmap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/libhoneyreceiver/internal/libhoneyevent"
)

// Config represents the receiver config settings within the collector's config.yaml
type Config struct {
	HTTP           configoptional.Optional[HTTPConfig] `mapstructure:"http"`
	AuthAPI        string                              `mapstructure:"auth_api"`
	Wrapper        string                              `mapstructure:"wrapper"`
	FieldMapConfig libhoneyevent.FieldMapConfig        `mapstructure:"fields"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// HTTPConfig defines the configuration for the HTTP server receiving traces.
type HTTPConfig struct {
	ServerConfig confighttp.ServerConfig `mapstructure:",squash"`

	// The URL path to receive traces on. If omitted "/" will be used.
	TracesURLPaths []string `mapstructure:"traces_url_paths,omitempty"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Validate ensures the HTTP configuration is set.
func (cfg *Config) Validate() error {
	if !cfg.HTTP.HasValue() {
		return errors.New("must specify at least one protocol when using the arbitrary JSON receiver")
	}
	return nil
}

// Unmarshal unmarshals the configuration from the given configuration and then checks for errors.
func (cfg *Config) Unmarshal(conf *confmap.Conf) error {
	// first load the config normally
	err := conf.Unmarshal(cfg)
	if err != nil {
		return err
	}

	if conf.IsSet("http") {
		var err error
		httpCfg := cfg.HTTP.Get()
		for idx := range httpCfg.TracesURLPaths {
			if httpCfg.TracesURLPaths[idx], err = sanitizeURLPath(httpCfg.TracesURLPaths[idx]); err != nil {
				return err
			}
		}
	}
	if cfg.AuthAPI != "" {
		// "host:port" parses with "host" as the scheme, so look for "://" instead.
		if !strings.Contains(cfg.AuthAPI, "://") {
			cfg.AuthAPI = "https://" + cfg.AuthAPI
		}
		cleanURL, err := url.Parse(cfg.AuthAPI)
		if err != nil {
			return fmt.Errorf("invalid auth_api: %w", err)
		}
		if cleanURL.Scheme != "http" && cleanURL.Scheme != "https" {
			return fmt.Errorf("invalid auth_api: scheme must be http or https, got %q", cleanURL.Scheme)
		}
		cfg.AuthAPI = strings.TrimRight(cleanURL.String(), "/")
	}

	return nil
}

func sanitizeURLPath(urlPath string) (string, error) {
	u, err := url.Parse(urlPath)
	if err != nil {
		return "", fmt.Errorf("invalid HTTP URL path set for signal: %w", err)
	}

	if !path.IsAbs(u.Path) {
		u.Path = "/" + u.Path
	}

	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}

	return u.Path, nil
}
