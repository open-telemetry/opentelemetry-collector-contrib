// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrsqlserverreceiver

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/newrelic-forks/opentelemetry-collector-contrib/receiver/nrsqlserverreceiver/internal/metadata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/scraper/scraperhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/config/configdbauth"
)

func TestValidate(t *testing.T) {
	testCases := []struct {
		desc            string
		cfg             *Config
		expectedSuccess bool
	}{
		{
			desc: "valid config",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
			},
			expectedSuccess: true,
		},
		{
			desc: "valid config with no metric settings",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
			},
			expectedSuccess: true,
		},
		{
			desc:            "default config is valid",
			cfg:             createDefaultConfig().(*Config),
			expectedSuccess: true,
		},
		{
			desc: "invalid config with partial direct connect settings",
			cfg: &Config{
				ControllerConfig: scraperhelper.NewDefaultControllerConfig(),
				Server:           "0.0.0.0",
				Username:         "sa",
			},
			expectedSuccess: false,
		},
		{
			desc: "invalid config with datasource and any direct connect settings",
			cfg: &Config{
				ControllerConfig: scraperhelper.NewDefaultControllerConfig(),
				DataSource:       "a connection string",
				Username:         "sa",
				Port:             1433,
			},
			expectedSuccess: false,
		},
		{
			desc: "valid config only datasource and none direct connect settings",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				DataSource:           "a connection string",
			},
			expectedSuccess: true,
		},
		{
			desc: "valid config with all direct connection settings",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				Server:               "0.0.0.0",
				Username:             "sa",
				Password:             "password",
				Port:                 1433,
			},
			expectedSuccess: true,
		},
		{
			desc: "valid config with db_auth provider",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				DBAuth:               configdbauth.ID(component.MustNewID("azure_auth")),
				Username:             "sql-user",
				Server:               "sql.example.database.windows.net",
				Port:                 1433,
			},
			expectedSuccess: true,
		},
		{
			desc: "invalid config with db_auth and static password",
			cfg: &Config{
				ControllerConfig: scraperhelper.NewDefaultControllerConfig(),
				DBAuth:           configdbauth.ID(component.MustNewID("azure_auth")),
				Password:         "secret",
				Server:           "sql.example.database.windows.net",
				Port:             1433,
			},
			expectedSuccess: false,
		},
		{
			desc: "config with invalid MaxQuerySampleCount value",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				TopQueryCollection: TopQueryCollection{
					MaxQuerySampleCount: 100000,
				},
			},
			expectedSuccess: false,
		},
		{
			desc: "config with invalid TopQueryCount value",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				TopQueryCollection: TopQueryCollection{
					MaxQuerySampleCount: 100,
					TopQueryCount:       200000,
				},
			},
			expectedSuccess: false,
		},
		{
			desc: "valid config with databases and exclude_databases",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				Databases:            []string{"sales", "hr"},
				ExcludeDatabases:     []string{"hr"},
			},
			expectedSuccess: true,
		},
		{
			desc: "config with an empty name in databases",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				Databases:            []string{"sales", ""},
			},
			expectedSuccess: false,
		},
		{
			desc: "config with an empty name in exclude_databases",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				ExcludeDatabases:     []string{""},
			},
			expectedSuccess: false,
		},
		{
			desc: "config with invalid MaxProcedureSampleCount value",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				TopProcedureCollection: TopProcedureCollection{
					MaxProcedureSampleCount: 100000,
				},
			},
			expectedSuccess: false,
		},
		{
			desc: "config with TopProcedureCount above MaxProcedureSampleCount",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				TopProcedureCollection: TopProcedureCollection{
					MaxProcedureSampleCount: 100,
					TopProcedureCount:       200,
				},
			},
			expectedSuccess: false,
		},
		{
			desc: "config with zero TopProcedureCount while the event is enabled",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				LogsBuilderConfig:    topProcedureEnabledLogsConfig(),
				TopProcedureCollection: TopProcedureCollection{
					MaxProcedureSampleCount: 1000,
					TopProcedureCount:       0,
				},
			},
			expectedSuccess: false,
		},
		{
			desc: "valid top procedure config with the event enabled",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				LogsBuilderConfig:    topProcedureEnabledLogsConfig(),
				TopProcedureCollection: TopProcedureCollection{
					MaxProcedureSampleCount: 1000,
					TopProcedureCount:       250,
					CollectionInterval:      time.Minute,
				},
			},
			expectedSuccess: true,
		},
		{
			desc: "config with negative top procedure collection interval",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				LogsBuilderConfig:    topProcedureEnabledLogsConfig(),
				TopProcedureCollection: TopProcedureCollection{
					MaxProcedureSampleCount: 1000,
					TopProcedureCount:       250,
					CollectionInterval:      -1 * time.Second,
				},
			},
			expectedSuccess: false,
		},
		{
			desc: "config with invalid LookbackTime",
			cfg: &Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ControllerConfig:     scraperhelper.NewDefaultControllerConfig(),
				TopQueryCollection: TopQueryCollection{
					MaxQuerySampleCount: 100,
					TopQueryCount:       200000,
					LookbackTime:        -1,
				},
			},
			expectedSuccess: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			if tc.expectedSuccess {
				require.NoError(t, confmap.Validate(tc.cfg))
			} else {
				require.Error(t, confmap.Validate(tc.cfg))
			}
		})
	}
}

func TestLoadConfig(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
		require.NoError(t, err)
		factory := NewFactory()
		cfg := factory.CreateDefaultConfig()

		sub, err := cm.Sub("nrsqlserver")
		require.NoError(t, err)
		require.NoError(t, sub.Unmarshal(cfg))

		assert.NoError(t, confmap.Validate(cfg))
		assert.Equal(t, factory.CreateDefaultConfig(), cfg)
	})

	t.Run("named", func(t *testing.T) {
		cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
		require.NoError(t, err)

		factory := NewFactory()
		cfg := factory.CreateDefaultConfig()

		expected := factory.CreateDefaultConfig().(*Config)
		expected.MetricsBuilderConfig = metadata.MetricsBuilderConfig{
			Metrics: metadata.DefaultMetricsConfig(),
			ResourceAttributes: metadata.ResourceAttributesConfig{
				HostName: metadata.HostNameResourceAttributeConfig{
					Enabled: true,
				},
				ServiceName: metadata.ServiceNameResourceAttributeConfig{
					Enabled: true,
				},
				SqlserverDatabaseName: metadata.SqlserverDatabaseNameResourceAttributeConfig{
					Enabled: true,
				},
				SqlserverInstanceName: metadata.SqlserverInstanceNameResourceAttributeConfig{
					Enabled: true,
				},
				SqlserverComputerName: metadata.SqlserverComputerNameResourceAttributeConfig{
					Enabled: true,
				},
				SqlserverTargetHost: metadata.SqlserverTargetHostResourceAttributeConfig{
					Enabled: true,
				},
				ServerAddress: metadata.ServerAddressResourceAttributeConfig{
					Enabled: true,
				},
				ServerPort: metadata.ServerPortResourceAttributeConfig{
					Enabled: true,
				},
			},
		}
		expected.LogsBuilderConfig = metadata.LogsBuilderConfig{
			Events: metadata.EventsConfig{
				DbServerQuerySample: metadata.EventConfig{
					Enabled: true,
				},
				DbServerTopQuery: metadata.EventConfig{
					Enabled: true,
				},
			},
			ResourceAttributes: metadata.ResourceAttributesConfig{
				HostName: metadata.HostNameResourceAttributeConfig{
					Enabled: true,
				},
				ServiceName: metadata.ServiceNameResourceAttributeConfig{
					Enabled: true,
				},
				SqlserverDatabaseName: metadata.SqlserverDatabaseNameResourceAttributeConfig{
					Enabled: true,
				},
				SqlserverInstanceName: metadata.SqlserverInstanceNameResourceAttributeConfig{
					Enabled: true,
				},
				SqlserverComputerName: metadata.SqlserverComputerNameResourceAttributeConfig{
					Enabled: true,
				},
				SqlserverTargetHost: metadata.SqlserverTargetHostResourceAttributeConfig{
					Enabled: true,
				},
				ServerAddress: metadata.ServerAddressResourceAttributeConfig{
					Enabled: true,
				},
				ServerPort: metadata.ServerPortResourceAttributeConfig{
					Enabled: true,
				},
			},
		}
		expected.ComputerName = "CustomServer"
		expected.InstanceName = "CustomInstance"
		expected.TopQueryCollection.LookbackTime = 60 * time.Second
		expected.TopQueryCollection.TopQueryCount = 200
		expected.TopQueryCollection.MaxQuerySampleCount = 1000
		expected.TopQueryCollection.CollectionInterval = 80 * time.Second
		expected.TopQueryCollection.CollectFullQueryText = true
		expected.TopQueryCollection.AllowedCommentKeys = []string{"nr_service_guid"}

		expected.TopQueryCollection.QueryTimeout = 10 * time.Second
		expected.QuerySample = QuerySample{
			MaxRowsPerQuery:      1450,
			QueryTimeout:         10 * time.Second,
			CollectFullQueryText: true,
			AllowedCommentKeys:   []string{"nr_service_guid", "traceparent"},
		}
		expected.QueryTimeout = 10 * time.Second
		expected.TopProcedureCollection.QueryTimeout = 10 * time.Second
		expected.Databases = []string{"sales", "hr"}
		expected.ExcludeDatabases = []string{"hr"}

		sub, err := cm.Sub("nrsqlserver/named")
		require.NoError(t, err)
		require.NoError(t, sub.Unmarshal(cfg))

		assert.NoError(t, confmap.Validate(cfg))
		if diff := cmp.Diff(expected, cfg, cmp.FilterPath(func(p cmp.Path) bool {
			if sf, ok := p.Last().(cmp.StructField); ok {
				name := sf.Name()
				return name != "" && name[0] >= 'a' && name[0] <= 'z'
			}
			return false
		}, cmp.Ignore())); diff != "" {
			t.Errorf("Config mismatch (-expected +actual):\n%s", diff)
		}
	})

	t.Run("commentKeysAreScopedPerEvent", func(t *testing.T) {
		// collect_full_query_text and allowed_comment_keys are configured
		// independently for each event collection, so setting them on one
		// collection must not leak into the other.
		conf := confmap.NewFromStringMap(map[string]any{
			"top_query_collection": map[string]any{
				"collect_full_query_text": true,
				"allowed_comment_keys":    []any{"nr_service_guid"},
			},
		})

		cfg := NewFactory().CreateDefaultConfig().(*Config)
		require.NoError(t, conf.Unmarshal(cfg))

		assert.True(t, cfg.TopQueryCollection.CollectFullQueryText)
		assert.Equal(t, []string{"nr_service_guid"}, cfg.TopQueryCollection.AllowedCommentKeys)

		assert.False(t, cfg.QuerySample.CollectFullQueryText)
		assert.Empty(t, cfg.QuerySample.AllowedCommentKeys)
	})

	t.Run("topLevelCommentKeysAreRejected", func(t *testing.T) {
		// Both keys moved under the event collections; the former top-level
		// spelling must fail loudly rather than be silently ignored.
		conf := confmap.NewFromStringMap(map[string]any{
			"collect_full_query_text": true,
			"allowed_comment_keys":    []any{"nr_service_guid"},
		})

		cfg := NewFactory().CreateDefaultConfig().(*Config)
		err := conf.Unmarshal(cfg)

		require.Error(t, err)
		assert.ErrorContains(t, err, "collect_full_query_text")
		assert.ErrorContains(t, err, "allowed_comment_keys")
	})

	t.Run("effectiveLookBackTime", func(t *testing.T) {
		factory := NewFactory()
		config := factory.CreateDefaultConfig().(*Config)

		config.TopQueryCollection.CollectionInterval = 10 * time.Second
		assert.Equal(t, 2*config.TopQueryCollection.CollectionInterval, config.EffectiveLookbackTime(), "By default the 'EffectiveLookbackTime' value should be 2 x 'TopQueryCollection.CollectionInterval'")

		config.TopQueryCollection.LookbackTime = 60 * time.Second
		assert.Equal(t, 60*time.Second, config.EffectiveLookbackTime(), "'EffectiveLookbackTime' should return the user provided 'LookbackTime' if any.")
	})
}

func topProcedureEnabledLogsConfig() metadata.LogsBuilderConfig {
	cfg := metadata.DefaultLogsBuilderConfig()
	cfg.Events.DbServerTopProcedure.Enabled = true
	return cfg
}
