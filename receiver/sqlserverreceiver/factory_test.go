// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"go.yaml.in/yaml/v4"

	"github.com/open-telemetry/opentelemetry-collector-contrib/config/configdbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

type dbAuthTestHost struct {
	component.Host
	extensions map[component.ID]component.Component
}

func (h dbAuthTestHost) GetExtensions() map[component.ID]component.Component {
	return h.extensions
}

type dbAuthTestExtension struct {
	component.Component
	dbauth.Provider
}

func TestDBProviderStartReportsMissingProvider(t *testing.T) {
	id := component.MustNewID("azure_auth")
	provider := newDBProvider(&Config{DBAuth: configdbauth.ID(id)}, 1)
	err := provider.start(dbAuthTestHost{extensions: map[component.ID]component.Component{}})
	require.ErrorContains(t, err, `db_auth: requested credential provider is not present: "azure_auth"`)
}

func TestDBProviderStartResolvesProvider(t *testing.T) {
	id := component.MustNewID("azure_auth")
	extension := &dbAuthTestExtension{}
	provider := newDBProvider(&Config{DBAuth: configdbauth.ID(id)}, 1)
	err := provider.start(dbAuthTestHost{
		extensions: map[component.ID]component.Component{id: extension},
	})
	require.NoError(t, err)
	require.Same(t, dbauth.Provider(extension), provider.credentialProvider)
}

func TestGetDBConnectionStringWithDBAuth(t *testing.T) {
	cfg := &Config{
		DBAuth:   configdbauth.ID(component.MustNewID("azure_auth")),
		Server:   "sql.example.database.windows.net",
		Username: "user",
		Password: "static-secret",
		Port:     1433,
	}

	dsn := getDBConnectionString(cfg)
	require.Equal(t, "server=sql.example.database.windows.net;user id=user;port=1433", dsn)
	require.NotContains(t, dsn, "password=")
	require.NotContains(t, dsn, "static-secret")
}

func TestGetDBConnectionStringWithReadTimeout(t *testing.T) {
	cfg := &Config{Server: "sql1", Username: "user", Password: "secret", Port: 1433}
	require.NotContains(t, getDBConnectionString(cfg), "connection timeout", "no read timeout unless set for a discovered replica")

	cfg.readTimeout = 9500 * time.Millisecond
	require.Equal(t, "server=sql1;user id=user;password=secret;port=1433;connection timeout=10", getDBConnectionString(cfg))

	cfg.DBAuth = configdbauth.ID(component.MustNewID("azure_auth"))
	require.Equal(t, "server=sql1;user id=user;port=1433;connection timeout=10", getDBConnectionString(cfg))

	cfg.DataSource = "server=other;connection timeout=3"
	require.Equal(t, "server=other;connection timeout=3", getDBConnectionString(cfg), "a user data source is used as is")
}

func TestHasFedAuth(t *testing.T) {
	tests := []struct {
		name     string
		dsn      string
		expected bool
	}{
		{
			name:     "fedauth parameter selects Azure SQL driver",
			dsn:      "server=sql.example.database.windows.net;fedauth=ActiveDirectoryManagedIdentity",
			expected: true,
		},
		{
			name:     "password containing fedauth text does not select Azure SQL driver",
			dsn:      "server=sql.example.database.windows.net;user id=user;password=fedauth=ActiveDirectoryManagedIdentity",
			expected: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := msdsn.Parse(tt.dsn)
			require.NoError(t, err)
			require.Equal(t, tt.expected, hasFedAuth(parsed))
		})
	}
}

func TestFactory(t *testing.T) {
	testCases := []struct {
		desc     string
		testFunc func(*testing.T)
	}{
		{
			desc: "creates a new factory with correct type",
			testFunc: func(t *testing.T) {
				factory := NewFactory()
				require.Equal(t, metadata.Type, factory.Type())
			},
		},
		{
			desc: "creates a new factory with valid default config",
			testFunc: func(t *testing.T) {
				factory := NewFactory()

				var expectedCfg component.Config = &Config{
					ControllerConfig: scraperhelper.ControllerConfig{
						CollectionInterval: 10 * time.Second,
						InitialDelay:       time.Second,
					},
					TopQueryCollection: TopQueryCollection{
						MaxQuerySampleCount: 1000,
						TopQueryCount:       250,
						CollectionInterval:  time.Minute,
					},
					QuerySample: QuerySample{
						MaxRowsPerQuery: 100,
					},
					TopProcedureCollection: TopProcedureCollection{
						MaxProcedureSampleCount: 1000,
						TopProcedureCount:       250,
						CollectionInterval:      time.Minute,
					},
					ClusterDiscovery: ClusterDiscovery{
						RefreshInterval: time.Minute,
					},
					MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
					LogsBuilderConfig:    metadata.DefaultLogsBuilderConfig(),
				}

				require.Equal(t, expectedCfg, factory.CreateDefaultConfig())
			},
		},
		{
			desc: "creates a new factory and CreateMetrics returns error with incorrect config",
			testFunc: func(t *testing.T) {
				factory := NewFactory()
				_, err := factory.CreateMetrics(
					t.Context(),
					receivertest.NewNopSettings(metadata.Type),
					nil,
					consumertest.NewNop(),
				)
				require.ErrorIs(t, err, errConfigNotSQLServer)
			},
		},
		{
			desc: "creates a new factory and CreateMetrics returns no error",
			testFunc: func(t *testing.T) {
				factory := NewFactory()
				cfg := factory.CreateDefaultConfig()
				r, err := factory.CreateMetrics(
					t.Context(),
					receivertest.NewNopSettings(metadata.Type),
					cfg,
					consumertest.NewNop(),
				)
				require.NoError(t, err)
				scrapers, _ := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg.(*Config))
				require.Empty(t, scrapers)
				require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
				require.NoError(t, r.Shutdown(t.Context()))
			},
		},
		{
			desc: "[metrics] Test direct connection",
			testFunc: func(t *testing.T) {
				factory := NewFactory()
				cfg := factory.CreateDefaultConfig().(*Config)
				cfg.Username = "sa"
				cfg.Password = "password"
				cfg.Server = "0.0.0.0"
				cfg.Port = 1433
				require.NoError(t, cfg.Validate())
				cfg.MetricsBuilderConfig.Metrics.SqlserverDatabaseLatency.Enabled = true

				require.True(t, cfg.isDirectDBConnectionEnabled)
				require.Equal(t, "server=0.0.0.0;user id=sa;password=password;port=1433", getDBConnectionString(cfg))

				params := receivertest.NewNopSettings(metadata.Type)
				scrapers, _, err := setupScrapers(params, cfg)
				require.NoError(t, err)
				require.NotEmpty(t, scrapers)

				sqlScrapers, _ := setupSQLServerScrapers(params, cfg)
				require.NotEmpty(t, sqlScrapers)

				databaseIOScraperFound := false
				for _, scraper := range sqlScrapers {
					if scraper.sqlQuery == getSQLServerDatabaseIOQuery() {
						databaseIOScraperFound = true
						break
					}
				}

				require.True(t, databaseIOScraperFound)
				cfg.InstanceName = "instanceName"
				sqlScrapers, _ = setupSQLServerScrapers(params, cfg)
				require.NotEmpty(t, sqlScrapers)

				databaseIOScraperFound = false
				for _, scraper := range sqlScrapers {
					if scraper.sqlQuery == getSQLServerDatabaseIOQuery() {
						databaseIOScraperFound = true
						break
					}
				}

				require.True(t, databaseIOScraperFound)

				r, err := factory.CreateMetrics(
					t.Context(),
					receivertest.NewNopSettings(metadata.Type),
					cfg,
					consumertest.NewNop(),
				)
				require.NoError(t, err)
				require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
				require.NoError(t, r.Shutdown(t.Context()))
			},
		},
		// Test cases for logs
		{
			desc: "creates a new factory and CreateLogs returns error with incorrect config",
			testFunc: func(t *testing.T) {
				factory := NewFactory()
				_, err := factory.CreateLogs(
					t.Context(),
					receivertest.NewNopSettings(metadata.Type),
					nil,
					consumertest.NewNop(),
				)
				require.ErrorIs(t, err, errConfigNotSQLServer)
			},
		},
		{
			desc: "creates a new factory and CreateLogs returns no error",
			testFunc: func(t *testing.T) {
				factory := NewFactory()
				cfg := factory.CreateDefaultConfig()
				r, err := factory.CreateLogs(
					t.Context(),
					receivertest.NewNopSettings(metadata.Type),
					cfg,
					consumertest.NewNop(),
				)
				require.NoError(t, err)
				scrapers, _ := setupSQLServerLogsScrapers(receivertest.NewNopSettings(metadata.Type), cfg.(*Config))
				require.Empty(t, scrapers)
				require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
				require.NoError(t, r.Shutdown(t.Context()))
			},
		},
		{
			desc: "[logs] Test direct connection",
			testFunc: func(t *testing.T) {
				factory := NewFactory()
				cfg := factory.CreateDefaultConfig().(*Config)
				cfg.Username = "sa"
				cfg.Password = "password"
				cfg.Server = "0.0.0.0"
				cfg.Port = 1433
				require.NoError(t, cfg.Validate())
				cfg.MetricsBuilderConfig.Metrics.SqlserverDatabaseLatency.Enabled = true

				require.True(t, cfg.isDirectDBConnectionEnabled)
				require.Equal(t, "server=0.0.0.0;user id=sa;password=password;port=1433", getDBConnectionString(cfg))

				params := receivertest.NewNopSettings(metadata.Type)
				scrapers, _, err := setupLogsScrapers(params, cfg)
				require.NoError(t, err)
				require.Empty(t, scrapers)

				sqlScrapers, _ := setupSQLServerLogsScrapers(params, cfg)
				require.Empty(t, sqlScrapers)

				cfg.InstanceName = "instanceName"
				cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
				scrapers, _, err = setupLogsScrapers(params, cfg)
				require.NoError(t, err)
				require.NotEmpty(t, scrapers)

				sqlScrapers, _ = setupSQLServerLogsScrapers(params, cfg)
				require.NotEmpty(t, sqlScrapers)

				q := getSQLServerQueryTextAndPlanQuery()

				databaseTopQueryScraperFound := false
				for _, scraper := range sqlScrapers {
					if scraper.sqlQuery == q {
						databaseTopQueryScraperFound = true
						break
					}
				}

				require.True(t, databaseTopQueryScraperFound)

				r, err := factory.CreateLogs(
					t.Context(),
					receivertest.NewNopSettings(metadata.Type),
					cfg,
					consumertest.NewNop(),
				)
				require.NoError(t, err)
				require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
				require.NoError(t, r.Shutdown(t.Context()))
			},
		},
		{
			desc: "[logs] db.server.query_plan alone does not run the query-text-and-plan scraper",
			testFunc: func(t *testing.T) {
				factory := NewFactory()
				cfg := factory.CreateDefaultConfig().(*Config)
				cfg.Username = "sa"
				cfg.Password = "password"
				cfg.Server = "0.0.0.0"
				cfg.Port = 1433
				require.NoError(t, cfg.Validate())
				cfg.InstanceName = "instanceName"

				// db.server.query_plan only splits the plan out of db.server.top_query, so on its own
				// it collects nothing.
				cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled = true

				params := receivertest.NewNopSettings(metadata.Type)
				sqlScrapers, _ := setupSQLServerLogsScrapers(params, cfg)
				require.Empty(t, sqlScrapers)

				// Enabling db.server.top_query as well wires the shared scraper up.
				cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled = true
				sqlScrapers, _ = setupSQLServerLogsScrapers(params, cfg)

				q := getSQLServerQueryTextAndPlanQuery()

				databaseTopQueryScraperFound := false
				for _, scraper := range sqlScrapers {
					if scraper.sqlQuery == q {
						databaseTopQueryScraperFound = true
						break
					}
				}

				require.True(t, databaseTopQueryScraperFound)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, tc.testFunc)
	}
}

func TestNewCache(t *testing.T) {
	var cache *lru.Cache[string, int64]
	// even when size is less than 0, cache should be created with size 1.
	// Also noticed that the cache returned would never be nil, only
	// cache.lru could be nil, which is invisible to us. So we can
	// test the cache.Values() method to check if the cache is created.
	cache = newCache(10)
	require.NotNil(t, cache.Values())
	cache = newCache(-1)
	require.NotNil(t, cache.Values())
	cache = newCache(0)
	require.NotNil(t, cache.Values())
}

// TestScrapersShareSingleConnectionPool verifies that all scrapers created for
// a receiver share one *sql.DB connection pool rather than each opening its own.
func TestScrapersShareSingleConnectionPool(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Server = "0.0.0.0"
	cfg.Port = 1433
	// Enable metrics that map to several distinct queries so more than one
	// scraper is created.
	cfg.MetricsBuilderConfig.Metrics.SqlserverDatabaseLatency.Enabled = true // database IO query
	cfg.MetricsBuilderConfig.Metrics.SqlserverOsWaitDuration.Enabled = true  // wait stats query
	cfg.MetricsBuilderConfig.Metrics.SqlserverDatabaseCount.Enabled = true   // properties query
	require.NoError(t, cfg.Validate())
	require.True(t, cfg.isDirectDBConnectionEnabled)

	params := receivertest.NewNopSettings(metadata.Type)
	scrapers, provider := setupSQLServerScrapers(params, cfg)
	require.Greater(t, len(scrapers), 1, "expected more than one scraper to prove pool sharing")
	require.NotNil(t, provider)
	// The pool is owned by the receiver; close it once when the test finishes.
	defer func() { require.NoError(t, provider.close()) }()

	for _, s := range scrapers {
		require.NoError(t, s.Start(t.Context(), componenttest.NewNopHost()))
	}

	shared := scrapers[0].db
	require.NotNil(t, shared)
	for _, s := range scrapers {
		require.Same(t, shared, s.db, "all scrapers must share the same *sql.DB pool")
	}

	// Scraper shutdown must not close the shared pool; the receiver owns it.
	for _, s := range scrapers {
		require.NoError(t, s.Shutdown(t.Context()))
	}
}

// TestConnectionPoolSettings verifies the pool is sized from the scraper count
// by default and that explicit config overrides win.
func TestConnectionPoolSettings(t *testing.T) {
	const dsn = "server=0.0.0.0;user id=sa;password=password;port=1433"

	t.Run("default max_open derived from scraper count", func(t *testing.T) {
		db, err := sql.Open("sqlserver", dsn)
		require.NoError(t, err)
		defer db.Close()

		setConnectionPoolSettings(db, ConnectionPool{}, 4)
		require.Equal(t, 4, db.Stats().MaxOpenConnections)
	})

	t.Run("explicit max_open overrides the default", func(t *testing.T) {
		db, err := sql.Open("sqlserver", dsn)
		require.NoError(t, err)
		defer db.Close()

		maxOpen := 12
		setConnectionPoolSettings(db, ConnectionPool{MaxOpen: &maxOpen}, 4)
		require.Equal(t, 12, db.Stats().MaxOpenConnections)
	})

	t.Run("scraper count is floored at one", func(t *testing.T) {
		db, err := sql.Open("sqlserver", dsn)
		require.NoError(t, err)
		defer db.Close()

		setConnectionPoolSettings(db, ConnectionPool{}, 0)
		require.Equal(t, 1, db.Stats().MaxOpenConnections)
	})
}

// TestDBProviderCloseIsSafe verifies the close semantics the receiver relies on
// when construction fails: closing is safe on a nil provider, a no-op when the
// pool was never opened, and idempotent.
func TestDBProviderCloseIsSafe(t *testing.T) {
	t.Run("nil provider", func(t *testing.T) {
		var provider *dbProvider
		require.NoError(t, provider.close())
	})

	t.Run("never opened", func(t *testing.T) {
		provider := newDBProvider(&Config{Server: "0.0.0.0", Username: "sa", Password: "password", Port: 1433}, 2)
		require.NoError(t, provider.close())
	})

	t.Run("idempotent after open", func(t *testing.T) {
		provider := newDBProvider(&Config{Server: "0.0.0.0", Username: "sa", Password: "password", Port: 1433}, 2)
		_, err := provider.getDB()
		require.NoError(t, err)
		require.NoError(t, provider.close())
		require.NoError(t, provider.close())
	})

	t.Run("getDB after close does not open a new pool", func(t *testing.T) {
		provider := newDBProvider(&Config{Server: "0.0.0.0", Username: "sa", Password: "password", Port: 1433}, 2)
		// close before the pool is ever opened, as happens on construction
		// error paths.
		require.NoError(t, provider.close())

		db, err := provider.getDB()
		require.ErrorIs(t, err, errDBProviderClosed)
		require.Nil(t, db, "getDB must not open a pool after close")
	})
}

func TestDBProviderDetectInstanceInfo(t *testing.T) {
	t.Run("returns cached value on second call without re-querying", func(t *testing.T) {
		calls := 0
		orig := detectSQLServerInstanceInfo
		t.Cleanup(func() { detectSQLServerInstanceInfo = orig })
		detectSQLServerInstanceInfo = func(_ context.Context, _ *sql.DB) (*string, *string, error) {
			calls++
			v, e := "15.0.4261.1", "enterprise"
			return &v, &e, nil
		}

		provider := newDBProvider(&Config{Server: "127.0.0.1", Port: 1433}, 1)
		db, err := sql.Open("sqlserver", "sqlserver://sa:invalid@127.0.0.1:1433")
		require.NoError(t, err)
		defer db.Close()
		provider.db = db

		v1, e1, resolved1 := provider.detectInstanceInfo(t.Context(), zap.NewNop())
		require.True(t, resolved1)
		require.Equal(t, "15.0.4261.1", v1)
		require.Equal(t, "enterprise", e1)

		v2, e2, resolved2 := provider.detectInstanceInfo(t.Context(), zap.NewNop())
		require.True(t, resolved2)
		require.Equal(t, "15.0.4261.1", v2)
		require.Equal(t, "enterprise", e2)
		require.Equal(t, 1, calls, "detectSQLServerInstanceInfo should only be called once")
	})

	t.Run("NULL result latches so subsequent intervals do not retry", func(t *testing.T) {
		orig := detectSQLServerInstanceInfo
		t.Cleanup(func() { detectSQLServerInstanceInfo = orig })
		nullStr := ""
		detectSQLServerInstanceInfo = func(_ context.Context, _ *sql.DB) (*string, *string, error) {
			return &nullStr, &nullStr, nil
		}

		provider := newDBProvider(&Config{Server: "127.0.0.1", Port: 1433}, 1)
		db, err := sql.Open("sqlserver", "sqlserver://sa:invalid@127.0.0.1:1433")
		require.NoError(t, err)
		defer db.Close()
		provider.db = db

		v, e, resolved := provider.detectInstanceInfo(t.Context(), zap.NewNop())
		require.True(t, resolved)
		require.Empty(t, v)
		require.Empty(t, e)
		require.NotNil(t, provider.dbVersion)
		require.NotNil(t, provider.dbEdition)

		detectSQLServerInstanceInfo = func(_ context.Context, _ *sql.DB) (*string, *string, error) {
			t.Fatal("detectSQLServerInstanceInfo called again after NULL was latched")
			return nil, nil, nil
		}
		v, e, resolved = provider.detectInstanceInfo(t.Context(), zap.NewNop())
		require.True(t, resolved)
		require.Empty(t, v)
		require.Empty(t, e)
	})

	t.Run("transient error returns unresolved and retries next interval", func(t *testing.T) {
		calls := 0
		orig := detectSQLServerInstanceInfo
		t.Cleanup(func() { detectSQLServerInstanceInfo = orig })
		detectSQLServerInstanceInfo = func(_ context.Context, _ *sql.DB) (*string, *string, error) {
			calls++
			return nil, nil, errors.New("connection refused")
		}

		provider := newDBProvider(&Config{Server: "127.0.0.1", Port: 1433}, 1)
		db, err := sql.Open("sqlserver", "sqlserver://sa:invalid@127.0.0.1:1433")
		require.NoError(t, err)
		defer db.Close()
		provider.db = db

		_, _, resolved1 := provider.detectInstanceInfo(t.Context(), zap.NewNop())
		require.False(t, resolved1)
		_, _, resolved2 := provider.detectInstanceInfo(t.Context(), zap.NewNop())
		require.False(t, resolved2)
		require.Equal(t, 2, calls, "should retry on transient errors")
	})
}

func TestSetupSQLServerScrapersInstanceInfoWiring(t *testing.T) {
	cfg := &Config{
		Server:   "0.0.0.0",
		Username: "sa",
		Password: "password",
		Port:     1433,
	}
	require.NoError(t, cfg.Validate())

	t.Run("instanceInfoFunc is nil when both disabled", func(t *testing.T) {
		cfg.MetricsBuilderConfig = metadata.NewDefaultMetricsBuilderConfig()
		cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverDbEdition.Enabled = false
		cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = false
		scrapers, _ := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
		for _, s := range scrapers {
			require.Nil(t, s.instanceInfoFunc)
		}
	})

	t.Run("instanceInfoFunc is set when edition enabled", func(t *testing.T) {
		cfg.MetricsBuilderConfig = metadata.NewDefaultMetricsBuilderConfig()
		cfg.MetricsBuilderConfig.ResourceAttributes.SqlserverDbEdition.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.SqlserverDatabaseLatency.Enabled = true
		scrapers, _ := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
		require.NotEmpty(t, scrapers)
		for _, s := range scrapers {
			require.NotNil(t, s.instanceInfoFunc)
		}
	})

	t.Run("instanceInfoFunc is set when version enabled", func(t *testing.T) {
		cfg.MetricsBuilderConfig = metadata.NewDefaultMetricsBuilderConfig()
		cfg.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.SqlserverDatabaseLatency.Enabled = true
		scrapers, _ := setupSQLServerScrapers(receivertest.NewNopSettings(metadata.Type), cfg)
		require.NotEmpty(t, scrapers)
		for _, s := range scrapers {
			require.NotNil(t, s.instanceInfoFunc)
		}
	})
}

func TestSetupQueries(t *testing.T) {
	var metadata map[string]any

	yamlFile, err := os.ReadFile("./metadata.yaml")
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(yamlFile, &metadata))
	require.NotNil(t, metadata["metrics"])

	metricsMetadata, ok := metadata["metrics"].(map[string]any)
	require.True(t, ok)
	require.Len(t, metricsMetadata, 110, "Every time metrics are added or removed, the function `setupQueries` must "+
		"be modified to properly account for the change. Please update `setupQueries` and then, "+
		"and only then, update the expected metric count here.")
}

func TestProcedureDefinitionWithoutTopProcedureLogsWarning(t *testing.T) {
	core, observedLogs := observer.New(zapcore.WarnLevel)
	params := receivertest.NewNopSettings(metadata.Type)
	params.Logger = zap.New(core)

	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Server = "0.0.0.0"
	cfg.Port = 1433
	cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = false
	require.NoError(t, cfg.Validate())

	setupSQLServerLogsScrapers(params, cfg)

	require.Equal(t, 1, observedLogs.Len(), "expected exactly one warning log")
	assert.Contains(t, observedLogs.All()[0].Message, "db.server.procedure_definition is enabled but db.server.top_procedure is not")
}

func TestProcedureDefinitionWithTopProcedureLogsNoWarning(t *testing.T) {
	core, observedLogs := observer.New(zapcore.WarnLevel)
	params := receivertest.NewNopSettings(metadata.Type)
	params.Logger = zap.New(core)

	cfg := createDefaultConfig().(*Config)
	cfg.Username = "sa"
	cfg.Password = "password"
	cfg.Server = "0.0.0.0"
	cfg.Port = 1433
	cfg.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled = true
	cfg.LogsBuilderConfig.Events.DbServerTopProcedure.Enabled = true
	require.NoError(t, cfg.Validate())

	setupSQLServerLogsScrapers(params, cfg)

	assert.Equal(t, 0, observedLogs.Len(), "no warning expected when top_procedure is also enabled")
}
