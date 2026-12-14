// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlqueryreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver"

import (
	"errors"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/scraper/scraperhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/config/configdbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

type Config struct {
	Config sqlquery.Config `mapstructure:",squash"`
	// DBAuth references an extension that supplies database credentials when
	// opening Azure SQL, PostgreSQL or SQL Server connections. It cannot be
	// combined with a datasource string or a static password.
	DBAuth configdbauth.ID `mapstructure:"db_auth,omitempty"`
	// The maximumn number of open connections to the sql server. <= 0 means unlimited
	MaxOpenConn int `mapstructure:"max_open_conn"`

	// prevent unkeyed literal initialization
	_ struct{}
}

func (cfg *Config) Validate() error {
	if err := cfg.Config.Validate(); err != nil {
		return err
	}
	return cfg.validateDBAuth()
}

// validateDBAuth checks that the driver and connection settings can be used
// with a 'db_auth' extension. It does nothing when 'db_auth' is not set.
func (cfg *Config) validateDBAuth() error {
	if cfg.DBAuth.IsEmpty() {
		return nil
	}
	switch cfg.Config.Driver {
	case sqlquery.DriverAzureSQL, sqlquery.DriverPostgres, sqlquery.DriverSQLServer:
	default:
		return errors.New("'db_auth' is currently supported only with the 'azuresql', 'postgres' and 'sqlserver' drivers")
	}
	if cfg.Config.DataSource != "" {
		return errors.New("'db_auth' cannot be set when 'datasource' is specified")
	}
	if cfg.Config.Password != "" {
		return errors.New("set either 'db_auth' or 'password', not both")
	}
	if cfg.Config.Driver == sqlquery.DriverPostgres && cfg.Config.Username == "" {
		return errors.New("'username' must be set when 'db_auth' is configured with the 'postgres' driver")
	}
	if cfg.Config.Driver != sqlquery.DriverPostgres {
		for key := range cfg.Config.AdditionalParams {
			if strings.EqualFold(key, "fedauth") {
				return errors.New("'fedauth' in 'additional_params' cannot be combined with 'db_auth'; the token comes from the 'db_auth' extension")
			}
		}
	}
	return nil
}

func createDefaultConfig() component.Config {
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 60 * time.Second
	return &Config{
		Config: sqlquery.Config{
			ControllerConfig: cfg,
		},
	}
}
