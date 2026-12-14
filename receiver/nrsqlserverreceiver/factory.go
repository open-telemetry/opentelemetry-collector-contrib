// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrsqlserverreceiver // import "github.com/newrelic-forks/opentelemetry-collector-contrib/receiver/nrsqlserverreceiver"

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	mssql "github.com/microsoft/go-mssqldb"
	_ "github.com/microsoft/go-mssqldb/azuread"             // register "azuresql" driver for Azure AD / managed identity auth
	_ "github.com/microsoft/go-mssqldb/integratedauth/krb5" // register Kerberos driver
	"github.com/microsoft/go-mssqldb/msdsn"
	sqlquery "github.com/newrelic-forks/opentelemetry-collector-contrib/internal/nrsqlquery"
	"github.com/newrelic-forks/opentelemetry-collector-contrib/receiver/nrsqlserverreceiver/internal/metadata"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/config/configdbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
)

var errConfigNotSQLServer = errors.New("config was not a sqlserver receiver config")

// newCache creates a new cache with the given size.
// If the size is less or equal to 0, it will be set to 1.
// It will never return an error.
func newCache(size int) *lru.Cache[string, int64] {
	if size <= 0 {
		size = 1
	}
	// lru will only returns error when the size is less than 0
	cache, _ := lru.New[string, int64](size)
	return cache
}

// NewFactory creates a factory for SQL Server receiver.
func NewFactory() receiver.Factory {
	return receiver.NewFactory(
		metadata.Type,
		createDefaultConfig,
		receiver.WithMetrics(createMetricsReceiver, metadata.MetricsStability),
		receiver.WithLogs(createLogsReceiver, metadata.LogsStability),
	)
}

func createDefaultConfig() component.Config {
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 10 * time.Second
	return &Config{
		ControllerConfig:     cfg,
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
		LogsBuilderConfig:    metadata.DefaultLogsBuilderConfig(),
		QuerySample: QuerySample{
			MaxRowsPerQuery: 100,
		},
		TopQueryCollection: TopQueryCollection{
			MaxQuerySampleCount: 1000,
			TopQueryCount:       250,
			CollectionInterval:  time.Minute,
		},
		TopProcedureCollection: TopProcedureCollection{
			MaxProcedureSampleCount: 1000,
			TopProcedureCount:       250,
			CollectionInterval:      time.Minute,
		},
	}
}

func setupQueries(cfg *Config) []string {
	var queries []string

	if isAvailabilityGroupQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerAvailabilityGroupQuery(cfg.InstanceName))
	}

	if isDatabaseIOQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerDatabaseIOQuery(cfg.InstanceName))
	}

	if isPerfCounterQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerPerformanceCounterQuery(cfg.InstanceName))
	}

	if cfg.Metrics.SqlserverDatabaseCount.Enabled || cfg.Metrics.SqlserverCPUCount.Enabled || cfg.Metrics.SqlserverComputerUptime.Enabled {
		queries = append(queries, getSQLServerPropertiesQuery(cfg.InstanceName))
	}

	if isWaitStatsQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerWaitStatsQuery(cfg.InstanceName))
	}

	if cfg.Metrics.SqlserverDatabaseFileSize.Enabled {
		queries = append(queries, getSQLServerDatabaseSizeQuery(cfg.InstanceName))
	}

	if cfg.Metrics.SqlserverOsMemoryUsage.Enabled || cfg.Metrics.SqlserverOsMemoryUtilization.Enabled {
		queries = append(queries, getSQLServerOSMemoryQuery(cfg.InstanceName))
	}

	if cfg.Metrics.SqlserverOsDiskSize.Enabled {
		queries = append(queries, getSQLServerOSDiskQuery(cfg.InstanceName))
	}

	if cfg.Metrics.SqlserverOsSchedulerRunnableTasksCount.Enabled {
		queries = append(queries, getSQLServerOSSchedulerRunnableTasksQuery(cfg.InstanceName))
	}

	if cfg.Metrics.SqlserverProcessCount.Enabled {
		queries = append(queries, getSQLServerProcessCountQuery(cfg.InstanceName))
	}

	if isThreadPoolQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerThreadPoolQuery(cfg.InstanceName))
	}

	if isWorkerThreadsQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerWorkerThreadsQuery(cfg.InstanceName))
	}

	if isTempDBQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerTempDBQuery(cfg.InstanceName))
	}

	if isTempDBSpaceQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerTempDBSpaceQuery())
	}

	if isTempDBContentionQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerTempDBContentionQuery())
	}

	if cfg.Metrics.SqlserverTempdbFileSize.Enabled {
		queries = append(queries, getSQLServerTempDBFileQuery(cfg.InstanceName))
	}

	if isFailoverClusterAGQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerFailoverClusterAGQuery(cfg.InstanceName))
	}

	if isFailoverClusterReplicaQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerFailoverClusterReplicaQuery(cfg.InstanceName))
	}

	if isFailoverClusterReplicaDatabaseQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerFailoverClusterReplicaDatabaseQuery(cfg.InstanceName))
	}

	if cfg.Metrics.SqlserverTransactionLongestRunningTime.Enabled {
		queries = append(queries, getSQLServerLongestRunningTransactionQuery(cfg.InstanceName))
	}

	if isIndexPhysicalStatsQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerIndexPhysicalStatsQuery(cfg.InstanceName))
	}

	if isCPUMemoryQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerCPUMemoryQuery(cfg.InstanceName))
	}

	if isDiskIOQueryEnabled(&cfg.Metrics) {
		queries = append(queries, getSQLServerDiskIOQuery(cfg.InstanceName))
	}

	return queries
}

func isIndexPhysicalStatsQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverIndexFragmentation.Enabled ||
		metrics.SqlserverIndexPageCount.Enabled ||
		metrics.SqlserverIndexPageUtilization.Enabled ||
		metrics.SqlserverIndexRecordCount.Enabled ||
		metrics.SqlserverIndexSize.Enabled
}

func isCPUMemoryQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverCPUUtilization.Enabled ||
		metrics.SqlserverHostMemoryLimit.Enabled ||
		metrics.SqlserverHostMemoryUsage.Enabled
}

func isDiskIOQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverDiskOperations.Enabled ||
		metrics.SqlserverDiskIo.Enabled
}

func isFailoverClusterAGQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}
	return metrics.SqlserverFailoverClusterAgClusterType.Enabled ||
		metrics.SqlserverFailoverClusterAgFailureConditionLevel.Enabled ||
		metrics.SqlserverFailoverClusterAgHealthCheckTimeout.Enabled ||
		metrics.SqlserverFailoverClusterAgRequiredSyncSecondaries.Enabled
}

func isFailoverClusterReplicaQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}
	return metrics.SqlserverFailoverClusterReplicaRole.Enabled ||
		metrics.SqlserverFailoverClusterReplicaSynchronizationHealth.Enabled
}

func isFailoverClusterReplicaDatabaseQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}
	return metrics.SqlserverFailoverClusterReplicaDatabaseQueueSize.Enabled ||
		metrics.SqlserverFailoverClusterReplicaDatabaseRedoRate.Enabled
}

func isThreadPoolQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}
	return metrics.SqlserverThreadPoolWorkersCount.Enabled ||
		metrics.SqlserverThreadPoolWorkersMax.Enabled ||
		metrics.SqlserverThreadPoolWorkersUtilization.Enabled ||
		metrics.SqlserverThreadPoolTasksCount.Enabled
}

func isWorkerThreadsQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}
	return metrics.SqlserverWorkerRequestCount.Enabled ||
		metrics.SqlserverWorkerThreadCount.Enabled ||
		metrics.SqlserverThreadPoolTaskCount.Enabled
}

func isTempDBQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}
	return metrics.SqlserverTempdbAllocationWaitTimeTotal.Enabled ||
		metrics.SqlserverTempdbContentionWaitersCount.Enabled ||
		metrics.SqlserverTempdbDataFilesCount.Enabled ||
		metrics.SqlserverTempdbSpaceUsage.Enabled
}

func isTempDBSpaceQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverDatabaseTempdbSpace.Enabled
}

func isTempDBContentionQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverTempdbAllocationWaitersCount.Enabled
}

func setupLogQueries(cfg *Config) []string {
	var queries []string

	if cfg.Events.DbServerQuerySample.Enabled {
		queries = append(queries, getSQLServerQuerySamplesQuery())
	}

	// db.server.query_plan is sourced from the same query as db.server.top_query and only splits the
	// plan out of it, so it is collected as part of top query collection rather than on its own.
	if cfg.Events.DbServerTopQuery.Enabled {
		queries = append(queries, getSQLServerQueryTextAndPlanQuery())
	}

	if cfg.Events.DbServerTopProcedure.Enabled {
		queries = append(queries, getSQLServerTopProcedureQuery(cfg.InstanceName))
	}

	return queries
}

// Assumes config has all information necessary to directly connect to the database
func getDBConnectionString(config *Config) string {
	if config.DataSource != "" {
		return string(config.DataSource)
	}
	if !config.DBAuth.IsEmpty() {
		// The credential provider supplies secrets at connection time. Keep the
		// username in the DSN because providers may use it as mint input.
		return fmt.Sprintf("server=%s;user id=%s;port=%d", config.Server, config.Username, config.Port)
	}
	return fmt.Sprintf("server=%s;user id=%s;password=%s;port=%d", config.Server, config.Username, string(config.Password), config.Port)
}

// sqlServerMetricsReceiver wraps the scraper controller so that the shared
// connection pool is closed when the receiver shuts down.
type sqlServerMetricsReceiver struct {
	receiver.Metrics
	provider *dbProvider
}

func (r *sqlServerMetricsReceiver) Shutdown(ctx context.Context) error {
	err := r.Metrics.Shutdown(ctx)
	if r.provider != nil {
		err = errors.Join(err, r.provider.close())
	}
	return err
}

// sqlServerLogsReceiver wraps the scraper controller so that the shared
// connection pool is closed when the receiver shuts down.
type sqlServerLogsReceiver struct {
	receiver.Logs
	provider *dbProvider
}

func (r *sqlServerLogsReceiver) Shutdown(ctx context.Context) error {
	err := r.Logs.Shutdown(ctx)
	if r.provider != nil {
		err = errors.Join(err, r.provider.close())
	}
	return err
}

// dbProvider owns the single connection pool shared by all scrapers of a
// receiver. It is created in the factory so that the pool's ownership and
// lifecycle are tied to the receiver rather than to any individual scraper:
// the pool is opened lazily the first time a scraper starts and is closed once
// by the receiver on shutdown. A *sql.DB is safe for concurrent use and already
// maintains its own connection pool, so sharing one pool across all scrapers
// avoids creating a redundant, independently-managed pool per query.
type dbProvider struct {
	dsn         string
	pool        ConnectionPool
	numScrapers int
	dbAuthID    configdbauth.ID

	mu                      sync.Mutex
	db                      *sql.DB
	openErr                 error
	opened                  bool
	closed                  bool
	closeErr                error
	dbVersion               *string
	dbEdition               *string
	instanceInfoErrReported bool

	// credentialProvider is set by start() when db_auth is configured.
	credentialProvider dbauth.Provider
	startOnce          sync.Once
	startErr           error
}

var errDBProviderClosed = errors.New("connection pool is closed")

func newDBProvider(cfg *Config, numScrapers int) *dbProvider {
	return &dbProvider{
		dsn:         getDBConnectionString(cfg),
		pool:        cfg.ConnectionPool,
		numScrapers: numScrapers,
		dbAuthID:    cfg.DBAuth,
	}
}

// start resolves the database credential provider referenced by dbAuthID. It is
// idempotent and safe for concurrent calls: the extension is
// looked up exactly once, and the result (credential or error) is cached.
// start must be called before the first getDB() when db_auth is configured.
func (p *dbProvider) start(host component.Host) error {
	if p.dbAuthID.IsEmpty() {
		return nil
	}
	p.startOnce.Do(func() {
		credentialProvider, err := p.dbAuthID.GetProvider(host.GetExtensions())
		if err != nil {
			p.startErr = err
			return
		}
		// Write under p.mu so getDB() can safely read the resolved provider.
		p.mu.Lock()
		p.credentialProvider = credentialProvider
		p.mu.Unlock()
	})
	return p.startErr
}

// getDB lazily opens and configures the shared pool, returning the same
// *sql.DB on every call. It satisfies sqlquery.DbProviderFunc. Once the
// provider has been closed it refuses to open a new pool, so a pool can never
// be created after close and leaked.
//
// Three connection modes are supported:
//   - db_auth provider set: uses mssql.NewSecurityTokenConnector so a fresh
//     credential is fetched for every new physical connection.
//   - DSN fedauth (datasource contains "fedauth="): opens with the "azuresql"
//     driver, which handles token acquisition internally.
//   - Default: opens with the "sqlserver" driver (SQL auth or Kerberos).
func (p *dbProvider) getDB() (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return nil, errDBProviderClosed
	}
	if !p.opened {
		p.opened = true
		dsnConfig, dsnErr := msdsn.Parse(p.dsn)
		switch {
		case p.credentialProvider != nil:
			// Mode 1: token injected by the configured database credential provider.
			// mssql.NewSecurityTokenConnector calls the provider for every new
			// physical connection, so expiring credentials are refreshed.
			if dsnErr != nil {
				p.openErr = fmt.Errorf("failed to parse DSN for credential connector: %w", dsnErr)
				break
			}
			credentialProvider := p.credentialProvider
			endpoint := dsnConfig.Host
			if dsnConfig.Port != 0 {
				endpoint = fmt.Sprintf("%s:%d", endpoint, dsnConfig.Port)
			}
			username := dsnConfig.User
			connector, err := mssql.NewSecurityTokenConnector(dsnConfig,
				func(ctx context.Context) (string, error) {
					credential, credentialErr := credentialProvider.GetCredential(ctx, dbauth.Request{
						Endpoint: endpoint,
						Username: username,
					})
					if credentialErr != nil {
						return "", credentialErr
					}
					if credential == nil {
						return "", errors.New("credential provider returned a nil credential")
					}
					return credential.Secret, nil
				},
			)
			if err != nil {
				p.openErr = fmt.Errorf("failed to create SQL credential connector: %w", err)
				break
			}
			p.db = sql.OpenDB(connector)
		case dsnErr == nil && hasFedAuth(dsnConfig):
			// Mode 2: DSN-based fedauth; the azuresql driver handles token
			// acquisition internally using the fedauth= parameter value.
			p.db, p.openErr = sql.Open("azuresql", p.dsn)
		default:
			// Mode 3: SQL Server auth or Kerberos (existing behavior).
			p.db, p.openErr = sql.Open("sqlserver", p.dsn)
		}
		if p.openErr == nil && p.db != nil {
			setConnectionPoolSettings(p.db, p.pool, p.numScrapers)
		}
	}
	return p.db, p.openErr
}

func hasFedAuth(config msdsn.Config) bool {
	return config.Parameters["fedauth"] != ""
}

// close closes the shared pool. It is idempotent and safe to call on a nil
// provider or when the pool was never opened. After close, getDB will not open
// a new pool.
func (p *dbProvider) close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return p.closeErr
	}
	p.closed = true
	if p.db != nil {
		p.closeErr = p.db.Close()
	}
	return p.closeErr
}

// detectInstanceInfo lazily queries ProductVersion and Edition in one round-trip and caches both.
// Returns (version, edition string, resolved bool): resolved=true means a definitive answer
// was reached and the caller should nil out its instanceInfoFunc. resolved=false means a
// transient error; the caller should retry next interval.
func (p *dbProvider) detectInstanceInfo(ctx context.Context, logger *zap.Logger) (string, string, bool) {
	p.mu.Lock()
	if p.dbVersion != nil && p.dbEdition != nil {
		v, e := *p.dbVersion, *p.dbEdition
		p.mu.Unlock()
		return v, e, true
	}
	db := p.db
	errReported := p.instanceInfoErrReported
	p.mu.Unlock()

	v, e, err := detectSQLServerInstanceInfo(ctx, db)
	if v != nil && e != nil {
		if *v == "" {
			logger.Warn("failed to detect SQL Server version: SERVERPROPERTY returned NULL; db.system.version will not be set")
		}
		if *e == "" {
			logger.Warn("failed to detect SQL Server edition: SERVERPROPERTY returned NULL; sqlserver.db.edition will not be set")
		}
		p.mu.Lock()
		p.dbVersion = v
		p.dbEdition = e
		p.mu.Unlock()
		return *v, *e, true
	}
	if err != nil {
		if !errReported {
			logger.Warn("failed to detect SQL Server instance info; db.system.version and sqlserver.db.edition will not be set; will retry", zap.Error(err))
			p.mu.Lock()
			p.instanceInfoErrReported = true
			p.mu.Unlock()
		} else {
			logger.Debug("failed to detect SQL Server instance info; retrying next interval", zap.Error(err))
		}
	}
	return "", "", false
}

// setConnectionPoolSettings applies the configured pool settings, falling back
// to defaults derived from the number of scrapers that share the pool. The Go
// driver defaults (unlimited open connections, two idle connections) are
// sub-optimal when several scrapers query the same instance on every collection
// interval, so by default we size both limits to the number of scrapers: this
// lets every scraper run concurrently while bounding the total connections and
// avoiding idle-connection churn between intervals.
func setConnectionPoolSettings(db *sql.DB, pool ConnectionPool, numScrapers int) {
	if numScrapers < 1 {
		numScrapers = 1
	}

	maxOpen := numScrapers
	if pool.MaxOpen != nil {
		maxOpen = *pool.MaxOpen
	}
	db.SetMaxOpenConns(maxOpen)

	maxIdle := numScrapers
	if pool.MaxIdle != nil {
		maxIdle = *pool.MaxIdle
	}
	db.SetMaxIdleConns(maxIdle)

	if pool.MaxLifetime != nil {
		db.SetConnMaxLifetime(*pool.MaxLifetime)
	}
	if pool.MaxIdleTime != nil {
		db.SetConnMaxIdleTime(*pool.MaxIdleTime)
	}
}

// SQL Server scraper creation is split out into a separate method for the sake of testing.
// It returns the scrapers along with the shared connection pool provider, whose
// lifecycle is owned by the receiver. The provider is nil when no direct
// connection is made.
func setupSQLServerScrapers(params receiver.Settings, cfg *Config) ([]*sqlServerScraperHelper, *dbProvider) {
	if !cfg.isDirectDBConnectionEnabled {
		params.Logger.Info("No direct connection will be made to the SQL Server: Configuration doesn't include some options.")
		return nil, nil
	}

	queries := setupQueries(cfg)
	if len(queries) == 0 {
		params.Logger.Info("No direct connection will be made to the SQL Server: No metrics are enabled requiring it.")
		return nil, nil
	}

	// All scrapers of this receiver share a single connection pool so that the
	// number of pools does not grow with the number of enabled queries.
	provider := newDBProvider(cfg, len(queries))

	var scrapers []*sqlServerScraperHelper
	for i, query := range queries {
		id := component.NewIDWithName(metadata.Type, fmt.Sprintf("query-%d: %s", i, query))

		// lru only returns error when the size is less than 0
		cache := newCache(1)

		sqlServerScraper := newSQLServerScraper(id, query,
			sqlquery.TelemetryConfig{},
			provider.getDB,
			sqlquery.NewDbClient,
			params,
			cfg,
			cache)

		if isInstanceInfoEnabled(&cfg.MetricsBuilderConfig.ResourceAttributes) {
			sqlServerScraper.instanceInfoFunc = provider.detectInstanceInfo
		}

		if !cfg.DBAuth.IsEmpty() {
			sqlServerScraper.startProviderFunc = provider.start
		}

		scrapers = append(scrapers, sqlServerScraper)
	}

	return scrapers, provider
}

// SQL Server scraper creation is split out into a separate method for the sake of testing.
// It returns the scrapers along with the shared connection pool provider, whose
// lifecycle is owned by the receiver. The provider is nil when no direct
// connection is made.
func setupSQLServerLogsScrapers(params receiver.Settings, cfg *Config) ([]*sqlServerScraperHelper, *dbProvider) {
	if !cfg.isDirectDBConnectionEnabled {
		params.Logger.Info("No direct connection will be made to the SQL Server: Configuration doesn't include some options.")
		return nil, nil
	}

	queries := setupLogQueries(cfg)

	if cfg.Events.DbServerProcedureDefinition.Enabled &&
		!cfg.Events.DbServerTopProcedure.Enabled {
		params.Logger.Warn("db.server.procedure_definition is enabled but db.server.top_procedure is not — no definition events will be emitted")
	}

	if len(queries) == 0 {
		params.Logger.Info("No direct connection will be made to the SQL Server: No logs are enabled requiring it.")
		return nil, nil
	}

	// All scrapers of this receiver share a single connection pool so that the
	// number of pools does not grow with the number of enabled queries.
	provider := newDBProvider(cfg, len(queries))

	var scrapers []*sqlServerScraperHelper
	for i, query := range queries {
		id := component.NewIDWithName(metadata.Type, fmt.Sprintf("logs-query-%d: %s", i, query))

		cache := newCache(1)

		if query == getSQLServerQueryTextAndPlanQuery() {
			// we have 8 metrics in this query and multiple 2 to allow to cache more queries.
			cache = newCache(int(cfg.TopQueryCollection.MaxQuerySampleCount * 8 * 2))
		}

		if query == getSQLServerQuerySamplesQuery() {
			cache = newCache(1)
		}

		if query == getSQLServerTopProcedureQuery(cfg.InstanceName) {
			// every candidate row caches 7 counters, and multiply by 2 so that a procedure
			// dropping out of one scrape's sample still has its previous values on the next.
			cache = newCache(int(cfg.TopProcedureCollection.MaxProcedureSampleCount * 7 * 2))
		}

		sqlServerScraper := newSQLServerScraper(id, query,
			sqlquery.TelemetryConfig{},
			provider.getDB,
			sqlquery.NewDbClient,
			params,
			cfg,
			cache)

		if isInstanceInfoEnabled(&cfg.LogsBuilderConfig.ResourceAttributes) {
			sqlServerScraper.instanceInfoFunc = provider.detectInstanceInfo
		}

		if !cfg.DBAuth.IsEmpty() {
			sqlServerScraper.startProviderFunc = provider.start
		}

		scrapers = append(scrapers, sqlServerScraper)
	}

	return scrapers, provider
}

// Note: This method will fail silently if there is no work to do. This is an acceptable use case
// as this receiver can still get information on Windows from performance counters without a direct
// connection. Messages will be logged at the INFO level in such cases.
func setupScrapers(params receiver.Settings, cfg *Config) ([]scraperhelper.ControllerOption, *dbProvider, error) {
	sqlServerScrapers, provider := setupSQLServerScrapers(params, cfg)
	if len(sqlServerScrapers) == 0 {
		return nil, nil, nil
	}

	// Wrap all per-query scrapers behind a single dispatcher that runs them
	// concurrently with a configurable cap. The collector controller still
	// sees one scraper.Metrics per receiver instance.
	dispatcher := newConcurrentMetricsScraper(sqlServerScrapers, cfg.EffectiveMaxConcurrentQueries(), params.Logger)
	s, err := scraper.NewMetrics(dispatcher.ScrapeMetrics,
		scraper.WithStart(dispatcher.Start),
		scraper.WithShutdown(dispatcher.Shutdown))
	if err != nil {
		// The provider owns the shared pool; close it so it is not leaked
		// when receiver construction fails before Shutdown can run.
		return nil, nil, errors.Join(err, provider.close())
	}

	return []scraperhelper.ControllerOption{scraperhelper.AddMetricsScraper(metadata.Type, s)}, provider, nil
}

// Note: This method will fail silently if there is no work to do. This is an acceptable use case
// as this receiver can still get information on Windows from performance counters without a direct
// connection. Messages will be logged at the INFO level in such cases.
func setupLogsScrapers(params receiver.Settings, cfg *Config) ([]scraperhelper.ControllerOption, *dbProvider, error) {
	sqlServerScrapers, provider := setupSQLServerLogsScrapers(params, cfg)

	var opts []scraperhelper.ControllerOption
	for _, sqlScraper := range sqlServerScrapers {
		s, err := scraper.NewLogs(sqlScraper.ScrapeLogs,
			scraper.WithStart(sqlScraper.Start),
			scraper.WithShutdown(sqlScraper.Shutdown))
		if err != nil {
			// The provider owns the shared pool; close it so it is not leaked
			// when receiver construction fails before Shutdown can run.
			return nil, nil, errors.Join(err, provider.close())
		}

		opt := scraperhelper.AddFactoryWithConfig(
			scraper.NewFactory(metadata.Type, nil,
				scraper.WithLogs(func(context.Context, scraper.Settings, component.Config) (scraper.Logs, error) {
					return s, nil
				}, component.StabilityLevelAlpha)), nil,
		)
		opts = append(opts, opt)
	}

	return opts, provider, nil
}

func isAvailabilityGroupQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverAvailabilityGroupDatabaseReplicaSecondaryLag.Enabled ||
		metrics.SqlserverAvailabilityGroupDatabaseReplicaQueueSize.Enabled ||
		metrics.SqlserverAvailabilityGroupDatabaseReplicaQueueRate.Enabled
}

func isDatabaseIOQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverDatabaseLatency.Enabled ||
		metrics.SqlserverDatabaseOperations.Enabled ||
		metrics.SqlserverDatabaseIo.Enabled
}

func isPerfCounterQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverAccessScanRate.Enabled ||
		metrics.SqlserverClrExecutionTime.Enabled ||
		metrics.SqlserverConnectionResetRate.Enabled ||
		metrics.SqlserverCursorCount.Enabled ||
		metrics.SqlserverCursorMemoryUsage.Enabled ||
		metrics.SqlserverCursorPlanCount.Enabled ||
		metrics.SqlserverCursorRequestRate.Enabled ||
		metrics.SqlserverStoredProcedureInvocationRate.Enabled ||
		metrics.SqlserverTaskCount.Enabled ||
		metrics.SqlserverTaskRate.Enabled ||
		metrics.SqlserverBatchCompilationUtilization.Enabled ||
		metrics.SqlserverBatchPageSplitUtilization.Enabled ||
		metrics.SqlserverBatchRequestRate.Enabled ||
		metrics.SqlserverBatchSQLCompilationRate.Enabled ||
		metrics.SqlserverBatchSQLRecompilationRate.Enabled ||
		metrics.SqlserverDatabaseBackupOrRestoreRate.Enabled ||
		metrics.SqlserverDatabaseExecutionErrors.Enabled ||
		metrics.SqlserverDatabaseFullScanRate.Enabled ||
		metrics.SqlserverDatabaseTransactionsActive.Enabled ||
		metrics.SqlserverDatabaseTempdbVersionStoreSize.Enabled ||
		metrics.SqlserverDeadlockRate.Enabled ||
		metrics.SqlserverErrorRate.Enabled ||
		metrics.SqlserverExtentOperationRate.Enabled ||
		metrics.SqlserverGhostRecordSkippedRate.Enabled ||
		metrics.SqlserverIndexSearchRate.Enabled ||
		metrics.SqlserverLatchSuperlatchCount.Enabled ||
		metrics.SqlserverLatchSuperlatchTransitionRate.Enabled ||
		metrics.SqlserverLatchWaitRate.Enabled ||
		metrics.SqlserverLatchWaitTimeAvg.Enabled ||
		metrics.SqlserverLatchWaitTimeTotal.Enabled ||
		metrics.SqlserverLockBlockCount.Enabled ||
		metrics.SqlserverLockEscalationRate.Enabled ||
		metrics.SqlserverLockMemory.Enabled ||
		metrics.SqlserverLockRequestRate.Enabled ||
		metrics.SqlserverLockTimeoutRate.Enabled ||
		metrics.SqlserverLockWaitCount.Enabled ||
		metrics.SqlserverLockWaitRate.Enabled ||
		metrics.SqlserverLockWaitTimeTotal.Enabled ||
		metrics.SqlserverLoginRate.Enabled ||
		metrics.SqlserverLogoutRate.Enabled ||
		metrics.SqlserverMemoryArea.Enabled ||
		metrics.SqlserverMemoryCacheObjectCount.Enabled ||
		metrics.SqlserverMemoryGrantsPendingCount.Enabled ||
		metrics.SqlserverMemoryPageCount.Enabled ||
		metrics.SqlserverMemoryUsage.Enabled ||
		metrics.SqlserverPageAllocationRate.Enabled ||
		metrics.SqlserverPageBufferCacheFreeListStallsRate.Enabled ||
		metrics.SqlserverPageBufferCacheHitRatio.Enabled ||
		metrics.SqlserverPageCompressionRate.Enabled ||
		metrics.SqlserverPageLookupRate.Enabled ||
		metrics.SqlserverPageReadAheadRate.Enabled ||
		metrics.SqlserverProcessesBlocked.Enabled ||
		metrics.SqlserverFailoverClusterReplicaFlowControlTime.Enabled ||
		metrics.SqlserverTransactionVersionCleanupRate.Enabled ||
		metrics.SqlserverTransactionVersionGenerationRate.Enabled ||
		metrics.SqlserverReplicaDataRate.Enabled ||
		metrics.SqlserverResourcePoolDiskThrottledReadRate.Enabled ||
		metrics.SqlserverResourcePoolDiskOperations.Enabled ||
		metrics.SqlserverResourcePoolDiskThrottledWriteRate.Enabled ||
		metrics.SqlserverScanPointRevalidationRate.Enabled ||
		metrics.SqlserverAttentionRate.Enabled ||
		metrics.SqlserverParameterizationRate.Enabled ||
		metrics.SqlserverPlanExecutionRate.Enabled ||
		metrics.SqlserverRecompilationRatio.Enabled ||
		metrics.SqlserverTableCount.Enabled ||
		metrics.SqlserverTransactionDelay.Enabled ||
		metrics.SqlserverTransactionMirrorWriteRate.Enabled ||
		metrics.SqlserverUserConnectionCount.Enabled ||
		metrics.SqlserverWorktableCacheHitRatio.Enabled
}

func isWaitStatsQueryEnabled(metrics *metadata.MetricsConfig) bool {
	if metrics == nil {
		return false
	}

	return metrics.SqlserverOsWaitDuration.Enabled ||
		metrics.SqlserverOsWaitTasksCount.Enabled
}

// isInstanceInfoEnabled returns true when either db.system.version or sqlserver.db.edition
// is enabled — both are fetched in a single query so either flag activates the detection.
func isInstanceInfoEnabled(resourceAttrs *metadata.ResourceAttributesConfig) bool {
	if resourceAttrs == nil {
		return false
	}
	return resourceAttrs.DbSystemVersion.Enabled || resourceAttrs.SqlserverDbEdition.Enabled
}
