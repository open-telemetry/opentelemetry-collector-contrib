// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package sdk hosts SDK-facing HTTP routes in a Collector.
package sdk // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/sdk"

import (
	"errors"
	"net"
	"time"

	"go.opentelemetry.io/collector/config/confighttp"
)

// Config holds settings for the shared SDK listener.
type Config struct {
	ServerConfig confighttp.ServerConfig
	Version      string
}

// DefaultConfig returns loopback-only listener defaults.
func DefaultConfig() *Config {
	server := confighttp.NewDefaultServerConfig()
	server.NetAddr.Endpoint = "127.0.0.1:8234"
	server.ReadHeaderTimeout = 5 * time.Second
	server.ReadTimeout = 10 * time.Second
	server.MaxRequestBodySize = 1 << 20
	return &Config{ServerConfig: server}
}

// ValidateConfig checks listener settings before startup.
func ValidateConfig(c *Config) error {
	if c.ServerConfig.MaxRequestBodySize <= 0 {
		return errors.New("SDK listener max_request_body_size must be positive")
	}
	if _, _, err := net.SplitHostPort(c.ServerConfig.NetAddr.Endpoint); err != nil {
		return errors.New("sdk_endpoint must be a host:port address")
	}
	return nil
}
