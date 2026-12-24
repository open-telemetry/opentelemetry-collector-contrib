// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cassandrareceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cassandrareceiver"

import (
	"errors"
	"fmt"
	"net"

	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/scraper/scraperhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cassandrareceiver/internal/metadata"
)

// Config defines the Cassandra CQL connection and collection settings.
type Config struct {
	ControllerConfig     scraperhelper.ControllerConfig `mapstructure:",squash"`
	Endpoint             string                         `mapstructure:"endpoint"`
	CQL                  CQLConfig                      `mapstructure:"cql"`
	Username             string                         `mapstructure:"username"`
	Password             configopaque.String            `mapstructure:"password"`
	MetricsBuilderConfig metadata.MetricsBuilderConfig  `mapstructure:",squash"`
}

// CQLConfig configures the native CQL protocol connection to each node.
type CQLConfig struct {
	Transport confignet.TransportType `mapstructure:"transport"`
	TLS       configtls.ClientConfig  `mapstructure:"tls,omitempty"`
}

// Validate checks the CQL connection settings.
func (cfg *Config) Validate() error {
	var errs error
	if _, _, err := net.SplitHostPort(cfg.Endpoint); err != nil {
		errs = errors.Join(errs, fmt.Errorf("endpoint must be in host:port form: %w", err))
	}
	return errs
}
