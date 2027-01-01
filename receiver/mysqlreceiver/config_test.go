// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver"

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/confmap/confmaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	expected := factory.CreateDefaultConfig().(*Config)
	expected.AddrConfig.Endpoint = "localhost:3306"
	expected.Username = "otel"
	expected.Password = "${env:MYSQL_PASSWORD}"
	expected.Database = "otel"
	expected.ControllerConfig.CollectionInterval = 10 * time.Second
	// This defaults to true when tls is omitted from the configmap.
	expected.TLS.Insecure = true

	require.Equal(t, expected, cfg)
}

func TestLoadConfigDefaultTLS(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "").String() + "/default_tls")
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	expected := factory.CreateDefaultConfig().(*Config)
	expected.AddrConfig.Endpoint = "localhost:3306"
	expected.Username = "otel"
	expected.Password = "${env:MYSQL_PASSWORD}"
	expected.Database = "otel"
	expected.ControllerConfig.CollectionInterval = 10 * time.Second
	// This defaults to false when tls is defined in the configmap.
	expected.TLS.Insecure = false
	expected.TLS.ServerName = "localhost"

	require.Equal(t, expected, cfg)
}

func TestConfigValidate_UnixSocketEndpoint(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.AddrConfig.Transport = confignet.TransportTypeUnix
	cfg.AddrConfig.Endpoint = "/var/run/mysqld/mysqld.sock"

	require.NoError(t, cfg.Validate())
}

func TestConfigValidate_UnixSocketMissingEndpoint(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.AddrConfig.Transport = confignet.TransportTypeUnix
	cfg.AddrConfig.Endpoint = ""

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), ErrNoEndpoint)
}

func TestConfigValidate_TCPEndpointWithoutPort(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.AddrConfig.Transport = confignet.TransportTypeTCP
	cfg.AddrConfig.Endpoint = "localhost"

	require.NoError(t, cfg.Validate())
}

func TestConfigValidate_TCPMissingEndpoint(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.AddrConfig.Transport = confignet.TransportTypeTCP
	cfg.AddrConfig.Endpoint = ""

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), ErrNoEndpoint)
}

// db.server.query_plan reports plans collected for the other two events, so on its own it reports
// nothing.
func TestConfigValidate_QueryPlanEventWithoutSource(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Username = "otel"
	cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled = true

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), ErrQueryPlanWithoutSource)
}

func TestConfigValidate_QueryPlanEventWithSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		enable func(cfg *Config)
	}{
		{
			name:   "top query",
			enable: func(cfg *Config) { cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true },
		},
		{
			name:   "query sample",
			enable: func(cfg *Config) { cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Username = "otel"
			cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled = true
			tc.enable(cfg)

			require.NoError(t, cfg.Validate())
		})
	}
}

func TestEffectiveLookbackTime(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(cfg *Config)
		want      uint64
	}{
		{
			name:      "default is twice the top query collection interval",
			configure: func(*Config) {},
			want:      120,
		},
		{
			name:      "default follows a custom collection interval",
			configure: func(cfg *Config) { cfg.TopQueryCollection.CollectionInterval = 5 * time.Minute },
			want:      600,
		},
		{
			name: "default uses the receiver collection interval when it is larger",
			configure: func(cfg *Config) {
				cfg.ControllerConfig.CollectionInterval = 10 * time.Second
				cfg.TopQueryCollection.CollectionInterval = 5 * time.Second
			},
			want: 20,
		},
		{
			name: "explicit value is used as is",
			configure: func(cfg *Config) {
				cfg.TopQueryCollection.CollectionInterval = 5 * time.Minute
				cfg.TopQueryCollection.LookbackTime = 30
			},
			want: 30,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			tc.configure(cfg)

			assert.Equal(t, tc.want, cfg.effectiveLookbackTime())
		})
	}
}

func TestLoadConfigDatabaseFilter(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "database_filter").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	expected := factory.CreateDefaultConfig().(*Config)
	expected.AddrConfig.Endpoint = "localhost:3306"
	expected.Username = "otel"
	expected.Password = "${env:MYSQL_PASSWORD}"
	expected.TLS.Insecure = true
	expected.Databases = []string{"sales*", "hr"}
	expected.ExcludeDatabases = []string{"*_test"}

	require.Equal(t, expected, cfg)
	require.NoError(t, cfg.(*Config).Validate())
}

func TestConfigValidate_DatabaseFilter(t *testing.T) {
	for _, tc := range []struct {
		name             string
		databases        []string
		excludeDatabases []string
		expectedErr      string
	}{
		{
			name:             "patterns in both lists",
			databases:        []string{"sales*", "hr"},
			excludeDatabases: []string{"hr", "sales_??"},
		},
		{
			name:        "empty name in databases",
			databases:   []string{"sales", ""},
			expectedErr: ErrEmptyDatabase,
		},
		{
			name:             "empty name in exclude_databases",
			excludeDatabases: []string{""},
			expectedErr:      ErrEmptyExcludeDatabase,
		},
		{
			// The server ignores trailing spaces when comparing names, so a name
			// of only spaces matches the empty name of rows without a database.
			name:        "name of only spaces in databases",
			databases:   []string{"  "},
			expectedErr: ErrEmptyDatabase,
		},
		{
			name:             "name of only spaces in exclude_databases",
			excludeDatabases: []string{" "},
			expectedErr:      ErrEmptyExcludeDatabase,
		},
		{
			name:             "leading spaces and spaces in patterns",
			databases:        []string{" sales", " *"},
			excludeDatabases: []string{"? "},
		},
		{
			name:        "invalid UTF-8 in databases",
			databases:   []string{"\xff*"},
			expectedErr: ErrInvalidDatabase,
		},
		{
			name:             "invalid UTF-8 in exclude_databases",
			excludeDatabases: []string{"bad\xfe"},
			expectedErr:      ErrInvalidExcludeDatabase,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Username = "otel"
			cfg.Databases = tc.databases
			cfg.ExcludeDatabases = tc.excludeDatabases

			err := cfg.Validate()
			if tc.expectedErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.expectedErr)
		})
	}
}
