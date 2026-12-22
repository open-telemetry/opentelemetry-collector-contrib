// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cassandrareceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cassandrareceiver"

import (
	"errors"
	"fmt"
	"strings"

	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
)

// Config defines the Cassandra CQL connection and collection settings.
type Config struct {
	ControllerConfig scraperhelper.ControllerConfig `mapstructure:",squash"`
	Nodes            []string                       `mapstructure:"nodes"`
	CQL              CQLConfig                      `mapstructure:"cql"`
	Username         string                         `mapstructure:"username"`
	Password         configopaque.String            `mapstructure:"password"`
}

// CQLConfig configures the native CQL protocol connection to each node.
type CQLConfig struct {
	Port      int                     `mapstructure:"port"`
	Transport confignet.TransportType `mapstructure:"transport"`
	TLS       configtls.ClientConfig  `mapstructure:"tls,omitempty"`
}

// Validate checks the CQL connection settings.
func (cfg *Config) Validate() error {
	var errs error
	if len(cfg.Nodes) == 0 {
		errs = errors.Join(errs, errors.New("at least one node must be configured"))
	}
	for _, node := range cfg.Nodes {
		if strings.TrimSpace(node) == "" || strings.ContainsAny(node, " /\\") {
			errs = errors.Join(errs, fmt.Errorf("node %q is not a valid hostname or IP address", node))
		}
	}
	if cfg.CQL.Port < 1 || cfg.CQL.Port > 65535 {
		errs = errors.Join(errs, errors.New("cql.port must be between 1 and 65535"))
	}
	return errs
}
