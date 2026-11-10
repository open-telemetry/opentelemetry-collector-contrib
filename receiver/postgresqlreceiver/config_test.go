// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

func TestValidate(t *testing.T) {
	testCases := []struct {
		desc                  string
		defaultConfigModifier func(cfg *Config)
		expected              []error
	}{
		{
			desc:                  "missing username and password",
			defaultConfigModifier: func(*Config) {},
			expected: []error{
				errors.New(ErrNoUsername),
				errors.New(ErrNoPassword),
			},
		},
		{
			desc: "missing password",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
			},
			expected: []error{
				errors.New(ErrNoPassword),
			},
		},
		{
			desc: "missing username",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Password = "otel"
			},
			expected: []error{
				errors.New(ErrNoUsername),
			},
		},
		{
			desc: "bad endpoint",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.AddrConfig.Endpoint = "open-telemetry"
			},
			expected: []error{
				errors.New(ErrHostPort),
			},
		},
		{
			desc: "bad transport",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.AddrConfig.Transport = "udp"
			},
			expected: []error{
				errors.New(ErrTransportsSupported),
			},
		},
		{
			desc: "unsupported SSL params",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.ClientConfig.ServerName = "notlocalhost"
				cfg.ClientConfig.MinVersion = "1.0"
				cfg.ClientConfig.MaxVersion = "1.0"
			},
			expected: []error{
				fmt.Errorf(ErrNotSupported, "ServerName"),
				fmt.Errorf(ErrNotSupported, "MaxVersion"),
				fmt.Errorf(ErrNotSupported, "MinVersion"),
			},
		},
		{
			desc: "exclude_databases covering every listed database is not a config error",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.Databases = []string{"otel", "rdsadmin"}
				cfg.ExcludeDatabases = []string{"rdsadmin", "otel", "template0"}
			},
			expected: nil,
		},
		{
			desc: "connect_database outside databases is not a config error",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.ConnectDatabase = "monitoring"
				cfg.Databases = []string{"mydb"}
			},
			expected: nil,
		},
		{
			desc: "empty connect_database is a config error",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.ConnectDatabase = ""
			},
			expected: []error{
				errors.New(ErrEmptyConnectDatabase),
			},
		},
		{
			desc: "whitespace-only connect_database is a config error",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.ConnectDatabase = "   "
			},
			expected: []error{
				errors.New(ErrEmptyConnectDatabase),
			},
		},
		{
			desc: "no error",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
			},
			expected: nil,
		},
		{
			desc: "query plan event without top query event",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled = true
			},
			expected: []error{
				errQueryPlanWithoutTopQuery,
			},
		},
		{
			desc: "database definition event alone validates the schema_collection settings",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.LogsBuilderConfig.Events.DbServerDatabaseDefinition.Enabled = true
				cfg.SchemaCollection.MaxTables = 0
			},
			expected: []error{
				errSchemaCollectionMaxTables,
			},
		},
		{
			desc: "table definition event with non-positive schema_collection settings",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.LogsBuilderConfig.Events.DbServerTableDefinition.Enabled = true
				cfg.SchemaCollection.CollectionInterval = 0
				cfg.SchemaCollection.MaxTables = 0
				cfg.SchemaCollection.MaxColumns = -1
			},
			expected: []error{
				errSchemaCollectionInterval,
				errSchemaCollectionMaxTables,
				errSchemaCollectionMaxColumns,
			},
		},
		{
			desc: "schema_collection settings are ignored when the table definition event is disabled",
			defaultConfigModifier: func(cfg *Config) {
				cfg.Username = "otel"
				cfg.Password = "otel"
				cfg.SchemaCollection.MaxTables = 0
			},
			expected: nil,
		},
	}
	for _, tC := range testCases {
		t.Run(tC.desc, func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig().(*Config)
			tC.defaultConfigModifier(cfg)
			actual := confmap.Validate(cfg)
			if len(tC.expected) > 0 {
				for _, err := range tC.expected {
					require.ErrorContains(t, actual, err.Error())
				}
			} else {
				require.NoError(t, actual)
			}
		})
	}
}

func TestLoadConfig(t *testing.T) {
	cm, confErr := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, confErr)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	t.Run("postgresql/minimal", func(t *testing.T) {
		sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "minimal").String())
		require.NoError(t, err)
		require.NoError(t, sub.Unmarshal(cfg))

		expected := factory.CreateDefaultConfig().(*Config)
		expected.AddrConfig.Endpoint = "localhost:5432"
		expected.Username = "otel"
		expected.Password = "${env:POSTGRESQL_PASSWORD}"
		expected.TopQueryCollection.TopNQuery = 1234
		expected.TopQueryCollection.QueryPlanCacheTTL = time.Second * 123
		expected.SchemaCollection.CollectionInterval = time.Hour
		expected.SchemaCollection.MaxTables = 1000
		require.Equal(t, expected, cfg)
	})

	cfg = factory.CreateDefaultConfig()

	t.Run("postgresql/pool", func(t *testing.T) {
		sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "pool").String())
		require.NoError(t, err)
		require.NoError(t, sub.Unmarshal(cfg))

		expected := factory.CreateDefaultConfig().(*Config)
		expected.AddrConfig.Endpoint = "localhost:5432"
		expected.AddrConfig.Transport = confignet.TransportTypeTCP
		expected.Username = "otel"
		expected.Password = "${env:POSTGRESQL_PASSWORD}"
		expected.ConnectionPool = ConnectionPool{
			MaxIdleTime: ptr(30 * time.Second),
			MaxIdle:     new(5),
		}

		require.Equal(t, expected, cfg)
	})

	cfg = factory.CreateDefaultConfig()

	t.Run("postgresql/all", func(t *testing.T) {
		sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "all").String())
		require.NoError(t, err)
		require.NoError(t, sub.Unmarshal(cfg))

		expected := factory.CreateDefaultConfig().(*Config)
		expected.AddrConfig.Endpoint = "localhost:5432"
		expected.AddrConfig.Transport = confignet.TransportTypeTCP
		expected.Username = "otel"
		expected.Password = "${env:POSTGRESQL_PASSWORD}"
		expected.Databases = []string{"otel"}
		expected.ExcludeDatabases = []string{"template0"}
		expected.ExcludeUsers = []string{"otel_monitor"}
		expected.ConnectDatabase = "monitoring"
		expected.ControllerConfig.CollectionInterval = 10 * time.Second
		expected.ClientConfig = configtls.ClientConfig{
			Insecure:           false,
			InsecureSkipVerify: false,
			Config: configtls.Config{
				CAFile:   "/home/otel/authorities.crt",
				CertFile: "/home/otel/mypostgrescert.crt",
				KeyFile:  "/home/otel/mypostgreskey.key",
			},
		}
		expected.ConnectionPool = ConnectionPool{
			MaxIdleTime: ptr(30 * time.Second),
			MaxLifetime: ptr(time.Minute),
			MaxIdle:     new(5),
			MaxOpen:     new(10),
		}

		require.Equal(t, expected, cfg)
	})
}

func ptr[T any](value T) *T {
	return new(value)
}

func TestTimeoutConfig(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values map[string]any
		want   time.Duration
	}{
		{name: "default", values: map[string]any{}, want: time.Minute},
		{name: "shorter", values: map[string]any{"timeout": "5s"}, want: 5 * time.Second},
		{name: "longer", values: map[string]any{"timeout": "2m"}, want: 2 * time.Minute},
		{name: "disabled", values: map[string]any{"timeout": "0s"}},
		{name: "independent interval", values: map[string]any{"collection_interval": "1s"}, want: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			require.NoError(t, confmap.NewFromStringMap(tc.values).Unmarshal(cfg))
			require.Equal(t, tc.want, cfg.ControllerConfig.Timeout)
		})
	}
}
