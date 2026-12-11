// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package vcenter // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/source/vcenter"

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
)

// Config is the configuration of the vcenter lookup source.
type Config struct {
	// Endpoint is the URL of the vCenter Server, for example "https://vcenter.example.com".
	Endpoint string `mapstructure:"endpoint"`

	// Username is the vCenter user. A read-only user is sufficient.
	Username string `mapstructure:"username"`

	// Password is the password of the vCenter user.
	Password configopaque.String `mapstructure:"password"`

	// TLS configures the TLS settings used to connect to vCenter.
	TLS configtls.ClientConfig `mapstructure:"tls"`

	// MinRefreshInterval is the minimum time between two inventory refreshes.
	// Inventory changes are pushed by vCenter, and bursts of changes (for example
	// many vMotions at once) are collapsed into one refresh per interval.
	// Default: 1 minute
	MinRefreshInterval time.Duration `mapstructure:"min_refresh_interval"`

	// Timeout is the maximum time to wait for a vCenter call such as logging in
	// or loading the inventory. It does not apply to waiting for changes.
	// Default: 30 seconds
	Timeout time.Duration `mapstructure:"timeout"`

	// WaitForMetadata makes the collector wait, when it starts, until the inventory
	// has been loaded for the first time. If that does not happen within
	// WaitForMetadataTimeout, the source fails to start and so does the collector.
	// By default the collector starts at once and the inventory is loaded in the
	// background, so telemetry that arrives earlier is not enriched.
	// Default: false
	WaitForMetadata bool `mapstructure:"wait_for_metadata"`

	// WaitForMetadataTimeout is the maximum time to wait for the first load of the
	// inventory when WaitForMetadata is set. Connecting is retried during this time.
	// Default: 30 seconds
	WaitForMetadataTimeout time.Duration `mapstructure:"wait_for_metadata_timeout"`
}

// Validate checks that the configuration is usable.
func (c *Config) Validate() error {
	if c.Endpoint == "" {
		return errors.New("endpoint is required")
	}

	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return fmt.Errorf("invalid endpoint %q: %w", c.Endpoint, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("endpoint scheme must be http or https")
	}
	if u.Host == "" {
		return errors.New("endpoint must include a host")
	}
	if u.User != nil {
		return errors.New("endpoint must not contain credentials, use username and password")
	}

	if c.Username == "" {
		return errors.New("username is required")
	}
	if c.Password == "" {
		return errors.New("password is required")
	}

	if c.MinRefreshInterval <= 0 {
		return errors.New("min_refresh_interval must be greater than 0")
	}

	if c.Timeout <= 0 {
		return errors.New("timeout must be greater than 0")
	}

	if c.WaitForMetadata && c.WaitForMetadataTimeout <= 0 {
		return errors.New("wait_for_metadata_timeout must be greater than 0 when wait_for_metadata is set")
	}

	if _, err := c.TLS.LoadTLSConfig(context.Background()); err != nil {
		return fmt.Errorf("invalid tls configuration: %w", err)
	}

	return nil
}

// sdkURL returns the URL of the vSphere SDK endpoint.
func (c *Config) sdkURL() (*url.URL, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return nil, err
	}
	u.Path = "/sdk"
	return u, nil
}
