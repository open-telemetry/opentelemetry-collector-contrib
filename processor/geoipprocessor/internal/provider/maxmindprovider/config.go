// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider"

import (
	"errors"

	"go.opentelemetry.io/collector/config/configoptional"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider"
)

// Config defines configuration for MaxMind provider.
type Config struct {
	// DatabasePath section allows specifying a local GeoIP database
	// file to retrieve the geographical metadata from.
	DatabasePath string `mapstructure:"database_path"`

	// Download section allows downloading the GeoIP database from a URL
	// at startup instead of using DatabasePath.
	Download configoptional.Optional[DownloadConfig] `mapstructure:"download"`
}

var _ provider.Config = (*Config)(nil)

// Validate implements provider.Config.
func (c *Config) Validate() error {
	switch {
	case c.DatabasePath != "" && c.Download.HasValue():
		return errors.New("only one of database_path or download can be set")
	case c.DatabasePath == "" && !c.Download.HasValue():
		return errors.New("either database_path or download must be set")
	}
	return nil
}
