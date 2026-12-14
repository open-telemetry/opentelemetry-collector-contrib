// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nrsqlserverreceiver // import "github.com/newrelic-forks/opentelemetry-collector-contrib/receiver/nrsqlserverreceiver"

import (
	"container/heap"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/newrelic-forks/opentelemetry-collector-contrib/internal/nrcommon/priorityqueue"
	"github.com/newrelic-forks/opentelemetry-collector-contrib/internal/nrcommon/sqlcomments"
	"github.com/newrelic-forks/opentelemetry-collector-contrib/internal/nrcommon/sqlnormalizer"
	sqlquery "github.com/newrelic-forks/opentelemetry-collector-contrib/internal/nrsqlquery"
	"github.com/newrelic-forks/opentelemetry-collector-contrib/receiver/nrsqlserverreceiver/internal/metadata"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

const (
	computerNameKey = "computer_name"
	databaseNameKey = "database_name"
	instanceNameKey = "sql_instance"

	// Windows performance counter types that contain cumulative values and
	// require two samples to calculate a per-second rate.
	perfCounterCounterType   = "272696320"
	perfCounterBulkCountType = "272696576"

	// Windows performance counter type whose value accumulates a total that only
	// becomes an average once divided by a companion base counter.
	perfCounterAverageBulkType = "1073874176"

	// instanceRawKey holds the instance name as SQL Server reports it, before
	// [instance] renames the _Total aggregate.
	instanceRawKey    = "instance_raw"
	totalInstanceName = "_Total"

	defaultServiceName  = "unknown_service:microsoft.sql_server"
	versionQueryTimeout = 5 * time.Second
)

type performanceCounterKey struct {
	object   string
	counter  string
	instance string
}

type performanceCounterSample struct {
	value     int64
	timestamp time.Time
}

type sqlServerScraperHelper struct {
	id                        component.ID
	config                    *Config
	sqlQuery                  string
	instanceName              string
	clientProviderFunc        sqlquery.ClientProviderFunc
	dbProviderFunc            sqlquery.DbProviderFunc
	startProviderFunc         func(component.Host) error
	logger                    *zap.Logger
	telemetry                 sqlquery.TelemetryConfig
	client                    sqlquery.DbClient
	db                        *sql.DB
	mb                        *metadata.MetricsBuilder
	lb                        *metadata.LogsBuilder
	cache                     *lru.Cache[string, int64]
	performanceCounterSamples map[performanceCounterKey]performanceCounterSample
	lastExecutionTimestamp    time.Time
	lastSampleEnd             time.Time
	now                       func() time.Time
	obfuscator                *obfuscator
	serviceInstanceID         string
	serverAddress             string
	serverPort                int64
	dbVersion                 string
	dbEdition                 string
	instanceInfoFunc          func(context.Context, *zap.Logger) (version, edition string, resolved bool)
	databaseFilter            databaseFilter
}

var (
	_ scraper.Metrics = (*sqlServerScraperHelper)(nil)
	_ scraper.Logs    = (*sqlServerScraperHelper)(nil)
)

// queryContext bounds ctx by timeout. A zero timeout leaves ctx unbounded.
func queryContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

// deadlineClient reports a query that ended because its context was done. The driver
// stops reading rows at that point without returning an error, so this client adds a
// partial-scrape error. The rows read before the deadline are returned with that error:
// log queries export them, and metric queries return the error before using them.
type deadlineClient struct {
	inner sqlquery.DbClient
}

func (c deadlineClient) QueryRows(ctx context.Context, args ...any) ([]sqlquery.StringMap, error) {
	rows, err := c.inner.QueryRows(ctx, args...)
	if ctxErr := ctx.Err(); ctxErr != nil {
		// The rows read before the deadline are returned with a partial-scrape error. Log
		// queries export them; metric queries return the error before using them.
		return rows, scrapererror.NewPartialScrapeError(fmt.Errorf("query did not complete: %w", ctxErr), 1)
	}
	return rows, err
}

// withDeadlineCheck wraps every client the scraper creates, so each query reports
// a context that ended before it completed.
func withDeadlineCheck(next sqlquery.ClientProviderFunc) sqlquery.ClientProviderFunc {
	return func(db sqlquery.Db, query string, logger *zap.Logger, telemetry sqlquery.TelemetryConfig) sqlquery.DbClient {
		return deadlineClient{inner: next(db, query, logger, telemetry)}
	}
}

func newSQLServerScraper(id component.ID,
	query string,
	telemetry sqlquery.TelemetryConfig, //nolint:unparam // Parameter is currently unused as callers always pass sqlquery.TelemetryConfig{}. cleanup in a follow-up PR.
	dbProviderFunc sqlquery.DbProviderFunc,
	clientProviderFunc sqlquery.ClientProviderFunc,
	params receiver.Settings,
	cfg *Config,
	cache *lru.Cache[string, int64],
) *sqlServerScraperHelper {
	// Compute service instance ID
	serviceInstanceID, err := computeServiceInstanceID(cfg)
	if err != nil {
		params.Logger.Warn("Failed to compute service.instance.id", zap.Error(err))
		serviceInstanceID = "unknown:1433"
	}

	// Resolve the network location of the monitored instance for server.address and server.port.
	serverAddress, serverPort, err := resolveServerEndpoint(cfg)
	if err != nil {
		params.Logger.Warn("Failed to resolve server.address and server.port, using the configured values", zap.Error(err))
		serverAddress, serverPort = cfg.Server, int(cfg.Port)
		if serverPort == 0 {
			serverPort = defaultSQLServerPort
		}
	}

	return &sqlServerScraperHelper{
		id:                        id,
		config:                    cfg,
		sqlQuery:                  query,
		logger:                    params.Logger,
		telemetry:                 telemetry,
		dbProviderFunc:            dbProviderFunc,
		clientProviderFunc:        withDeadlineCheck(clientProviderFunc),
		mb:                        metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, params),
		lb:                        metadata.NewLogsBuilder(cfg.LogsBuilderConfig, params),
		cache:                     cache,
		performanceCounterSamples: make(map[performanceCounterKey]performanceCounterSample),
		lastExecutionTimestamp:    time.Unix(0, 0),
		now:                       time.Now,
		obfuscator:                newObfuscator(),
		serviceInstanceID:         serviceInstanceID,
		serverAddress:             serverAddress,
		serverPort:                int64(serverPort),
		databaseFilter:            newDatabaseFilter(cfg),
	}
}

func (s *sqlServerScraperHelper) ID() component.ID {
	return s.id
}

func (s *sqlServerScraperHelper) Start(_ context.Context, host component.Host) error {
	// Resolve the auth extension credential (no-op when auth is not configured).
	if s.startProviderFunc != nil {
		if err := s.startProviderFunc(host); err != nil {
			return fmt.Errorf("failed to initialize auth extension: %w", err)
		}
	}
	// The connection pool is owned by the receiver and shared across all
	// scrapers. Fetch the shared pool (opened once by the provider) rather than
	// opening a new one here.
	var err error
	s.db, err = s.dbProviderFunc()
	if err != nil {
		return fmt.Errorf("failed to open Db connection: %w", err)
	}
	s.client = s.clientProviderFunc(sqlquery.DbWrapper{Db: s.db}, s.databaseFilter.apply(s.sqlQuery), s.logger, s.telemetry)

	return nil
}

// engineEditionToString maps SERVERPROPERTY('Edition') and SERVERPROPERTY('EngineEdition')
// to the lowercase enum values declared in metadata.yaml.
// Both Azure SQL Database (EngineEdition=5) and Managed Instance (EngineEdition=8) return
// "SQL Azure" from Edition, so engineEdition is required to distinguish them.
func engineEditionToString(edition string, engineEdition int) string {
	switch {
	case strings.HasPrefix(edition, "Enterprise"):
		return "enterprise"
	case strings.HasPrefix(edition, "Standard"):
		return "standard"
	case strings.HasPrefix(edition, "Express"):
		return "express"
	case strings.HasPrefix(edition, "SQL Azure"):
		if engineEdition == 8 {
			return "managed_instance"
		}
		return "azure_sql_database"
	default:
		return "unknown"
	}
}

// detectSQLServerInstanceInfo queries ProductVersion, Edition and EngineEdition in a single round-trip.
// Returns (version, edition *string, error) — both non-nil when resolved (empty string
// for NULL), nil on transient error (caller may retry), nil+nil when db is not yet connected.
// Declared as a var so tests can stub it.
var detectSQLServerInstanceInfo = func(ctx context.Context, db *sql.DB) (*string, *string, error) {
	if db == nil {
		return nil, nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, versionQueryTimeout)
	defer cancel()

	var version, edition sql.NullString
	var engineEdition sql.NullInt64
	row := db.QueryRowContext(ctx,
		"SELECT CAST(SERVERPROPERTY('ProductVersion') AS NVARCHAR(128)), CAST(SERVERPROPERTY('Edition') AS NVARCHAR(128)), CAST(SERVERPROPERTY('EngineEdition') AS INT)")
	if err := row.Scan(&version, &edition, &engineEdition); err != nil {
		return nil, nil, err
	}

	var v, e string
	if version.Valid {
		v = version.String
	}
	if edition.Valid {
		ee := 0
		if engineEdition.Valid {
			ee = int(engineEdition.Int64)
		}
		e = engineEditionToString(edition.String, ee)
	}
	return &v, &e, nil
}

// ensureInstanceInfo resolves version and edition lazily in a single DB round-trip.
func (s *sqlServerScraperHelper) ensureInstanceInfo(ctx context.Context) {
	if s.instanceInfoFunc != nil {
		version, edition, resolved := s.instanceInfoFunc(ctx, s.logger)
		s.dbVersion = version
		s.dbEdition = edition
		if resolved {
			s.instanceInfoFunc = nil
		}
	}
}

func (s *sqlServerScraperHelper) ScrapeMetrics(ctx context.Context) (pmetric.Metrics, error) {
	ctx, cancel := queryContext(ctx, s.config.QueryTimeout)
	defer cancel()

	s.ensureInstanceInfo(ctx)
	var err error

	switch s.sqlQuery {
	case getSQLServerAvailabilityGroupQuery(s.config.InstanceName):
		err = s.recordAvailabilityGroupMetrics(ctx)
	case getSQLServerDatabaseIOQuery(s.config.InstanceName):
		err = s.recordDatabaseIOMetrics(ctx)
	case getSQLServerPerformanceCounterQuery(s.config.InstanceName):
		err = s.recordDatabasePerfCounterMetrics(ctx)
	case getSQLServerPropertiesQuery(s.config.InstanceName):
		err = s.recordDatabaseStatusMetrics(ctx)
	case getSQLServerWaitStatsQuery(s.config.InstanceName):
		err = s.recordDatabaseWaitMetrics(ctx)
	case getSQLServerDatabaseSizeQuery(s.config.InstanceName):
		err = s.recordDatabaseSizeMetrics(ctx)
	case getSQLServerOSMemoryQuery(s.config.InstanceName):
		err = s.recordOSMemoryMetrics(ctx)
	case getSQLServerOSDiskQuery(s.config.InstanceName):
		err = s.recordOSDiskMetrics(ctx)
	case getSQLServerOSSchedulerRunnableTasksQuery(s.config.InstanceName):
		err = s.recordOSSchedulerMetrics(ctx)
	case getSQLServerProcessCountQuery(s.config.InstanceName):
		err = s.recordProcessCountMetrics(ctx)
	case getSQLServerThreadPoolQuery(s.config.InstanceName):
		err = s.recordThreadPoolMetrics(ctx)
	case getSQLServerWorkerThreadsQuery(s.config.InstanceName):
		err = s.recordWorkerThreadMetrics(ctx)
	case getSQLServerTempDBQuery(s.config.InstanceName):
		err = s.recordTempDBMetrics(ctx)
	case getSQLServerTempDBFileQuery(s.config.InstanceName):
		err = s.recordTempDBFileMetrics(ctx)
	case getSQLServerTempDBSpaceQuery():
		err = s.recordTempDBSpaceMetrics(ctx)
	case getSQLServerTempDBContentionQuery():
		err = s.recordTempDBContentionMetrics(ctx)
	case getSQLServerFailoverClusterAGQuery(s.config.InstanceName):
		err = s.recordFailoverClusterAGMetrics(ctx)
	case getSQLServerFailoverClusterReplicaQuery(s.config.InstanceName):
		err = s.recordFailoverClusterReplicaMetrics(ctx)
	case getSQLServerFailoverClusterReplicaDatabaseQuery(s.config.InstanceName):
		err = s.recordFailoverClusterReplicaDatabaseMetrics(ctx)
	case getSQLServerLongestRunningTransactionQuery(s.config.InstanceName):
		err = s.recordLongestRunningTransactionMetrics(ctx)
	case getSQLServerIndexPhysicalStatsQuery(s.config.InstanceName):
		err = s.recordIndexPhysicalMetrics(ctx)
	case getSQLServerCPUMemoryQuery(s.config.InstanceName):
		err = s.recordCPUMemoryMetrics(ctx)
	case getSQLServerDiskIOQuery(s.config.InstanceName):
		err = s.recordDiskIOMetrics(ctx)
	default:
		return pmetric.Metrics{}, fmt.Errorf("Attempted to get metrics from unsupported query: %s", s.sqlQuery)
	}

	if err != nil {
		// Reset the builder so that records from this failed run are not emitted with the next one.
		_ = s.mb.Emit()
		return pmetric.Metrics{}, err
	}

	return s.mb.Emit(), nil
}

// scrapeQuerySamples runs one query sample under the configured timeout and records
// when the run ended, so that the next run is paced from that point.
func (s *sqlServerScraperHelper) scrapeQuerySamples(ctx context.Context) (pcommon.Resource, error) {
	ctx, cancel := queryContext(ctx, s.config.QuerySample.QueryTimeout)
	defer cancel()
	defer func() { s.lastSampleEnd = time.Now() }()
	return s.recordDatabaseSampleQuery(ctx)
}

func (s *sqlServerScraperHelper) ScrapeLogs(ctx context.Context) (plog.Logs, error) {
	s.ensureInstanceInfo(ctx)
	var err error
	var resources pcommon.Resource
	var isQuerySample bool
	switch s.sqlQuery {
	case getSQLServerQueryTextAndPlanQuery():
		if int(math.Ceil(time.Since(s.lastExecutionTimestamp).Seconds())) < int(s.config.TopQueryCollection.CollectionInterval.Seconds()) {
			s.logger.Debug("Skipping the collection of top queries because the current time has not yet exceeded the last execution time plus the specified collection interval")
			return plog.NewLogs(), nil
		}
		queryCtx, cancel := queryContext(ctx, s.config.TopQueryCollection.QueryTimeout)
		resources, err = s.recordDatabaseQueryTextAndPlan(queryCtx)
		cancel()
	case getSQLServerQuerySamplesQuery():
		isQuerySample = true
		// A run that is slower than the interval leaves a tick waiting, and the loop would
		// start the next run straight away. Skip such a tick: the next run starts on the
		// first tick at least a tenth of the interval after the previous run ended. The
		// margin is small so that a run which finishes just after a tick keeps the
		// normal cadence instead of waiting for the tick after that.
		if time.Since(s.lastSampleEnd) < s.config.CollectionInterval/10 {
			s.logger.Debug("Skipping the collection of query samples because the previous run ended too recently")
			return plog.NewLogs(), nil
		}
		resources, err = s.scrapeQuerySamples(ctx)
	case getSQLServerTopProcedureQuery(s.config.InstanceName):
		if int(math.Ceil(time.Since(s.lastExecutionTimestamp).Seconds())) < int(s.config.TopProcedureCollection.CollectionInterval.Seconds()) {
			s.logger.Debug("Skipping the collection of top procedures because the current time has not yet exceeded the last execution time plus the specified collection interval")
			return plog.NewLogs(), nil
		}
		queryCtx, cancel := queryContext(ctx, s.config.TopProcedureCollection.QueryTimeout)
		resources, err = s.recordDatabaseTopProcedure(queryCtx)
		cancel()
	default:
		return plog.Logs{}, fmt.Errorf("Attempted to get logs from unsupported query: %s", s.sqlQuery)
	}

	logs := s.lb.Emit(metadata.WithLogsResource(resources))
	if isQuerySample {
		sanitizeQuerySampleOptionalAttributes(logs)
	}
	if s.config.Events.DbServerQueryPlan.Enabled {
		removeQueryPlanFromTopQuery(logs)
	}

	return logs, err
}

// removeQueryPlanFromTopQuery drops sqlserver.query_plan from db.server.top_query records, so the
// plan is carried only by db.server.query_plan. An execution plan can be a large XML payload, and
// keeping it out of db.server.top_query means an oversized plan cannot take the lightweight query
// statistics down with it. mdatagen always sets every attribute declared for an event, so the
// attribute has to be removed after the fact rather than skipped while recording.
//
// The event name must be checked: db.server.query_plan records sit in the same scope and have to
// keep their sqlserver.query_plan.
func removeQueryPlanFromTopQuery(logs plog.Logs) {
	resourceLogs := logs.ResourceLogs()
	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			logRecords := scopeLogs.At(j).LogRecords()
			for k := 0; k < logRecords.Len(); k++ {
				if logRecord := logRecords.At(k); logRecord.EventName() == "db.server.top_query" {
					logRecord.Attributes().Remove("sqlserver.query_plan")
				}
			}
		}
	}
}

func sanitizeQuerySampleOptionalAttributes(logs plog.Logs) {
	resourceLogs := logs.ResourceLogs()
	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			logRecords := scopeLogs.At(j).LogRecords()
			for k := 0; k < logRecords.Len(); k++ {
				logRecord := logRecords.At(k)
				if logRecord.EventName() != "db.server.query_sample" {
					continue
				}

				blockingSessionIDAttr, hasBlockingSession := logRecord.Attributes().Get("sqlserver.blocking_session_id")
				blockingStartTimeAttr, hasBlockingStartTime := logRecord.Attributes().Get("sqlserver.blocking.start_time")
				if !hasBlockingSession || !hasBlockingStartTime || blockingSessionIDAttr.Int() <= 0 || blockingStartTimeAttr.Str() == "" {
					logRecord.Attributes().Remove("sqlserver.blocking.start_time")
				}
				resourceTypeAttr, hasResourceType := logRecord.Attributes().Get("sqlserver.wait.resource.type")
				if !hasResourceType || resourceTypeAttr.Str() == "" {
					logRecord.Attributes().Remove("sqlserver.wait.resource.type")
				}
				resourceIDAttr, hasResourceID := logRecord.Attributes().Get("sqlserver.wait.resource.id")
				if !hasResourceID || resourceIDAttr.Str() == "" {
					logRecord.Attributes().Remove("sqlserver.wait.resource.id")
				}
			}
		}
	}
}

func parseWaitResource(waitResource string) (resourceType, resourceID string) {
	if waitResource == "" {
		return "", ""
	}
	waitResource = strings.TrimSpace(waitResource)
	if waitResource == "" {
		return "", ""
	}

	sep := strings.IndexByte(waitResource, ':')
	if sep <= 0 {
		return "", ""
	}
	resourceType = waitResource[:sep]
	rest := strings.TrimSpace(waitResource[sep+1:])
	if rest == "" {
		return "", ""
	}
	if space := strings.IndexByte(rest, ' '); space >= 0 {
		rest = rest[:space]
	}
	if rest == "" {
		return "", ""
	}

	switch resourceType {
	case "DATABASE":
		if !isDigits(rest) {
			return "", ""
		}
		return resourceType, rest
	case "FILE", "KEY":
		_, second, ok := splitTwoSegments(rest)
		if !ok || !isDigits(second) {
			return "", ""
		}
		return resourceType, second
	case "PAGE", "OBJECT":
		tail, ok := splitAfterFirstSegment(rest)
		if !ok || !isTwoNumericSegments(tail) {
			return "", ""
		}
		return resourceType, tail
	case "RID":
		tail, ok := splitAfterFirstSegment(rest)
		if !ok || !isThreeNumericSegments(tail) {
			return "", ""
		}
		return resourceType, tail
	default:
		return "", ""
	}
}

func splitTwoSegments(s string) (first, second string, ok bool) {
	sep := strings.IndexByte(s, ':')
	if sep <= 0 || sep >= len(s)-1 {
		return "", "", false
	}
	if strings.IndexByte(s[sep+1:], ':') >= 0 {
		return "", "", false
	}
	first, second = s[:sep], s[sep+1:]
	if !isDigits(first) {
		return "", "", false
	}
	return first, second, true
}

func splitAfterFirstSegment(s string) (tail string, ok bool) {
	sep := strings.IndexByte(s, ':')
	if sep <= 0 || sep >= len(s)-1 {
		return "", false
	}
	first := s[:sep]
	tail = s[sep+1:]
	if !isDigits(first) {
		return "", false
	}
	return tail, true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isTwoNumericSegments(s string) bool {
	first, second, ok := splitTwoSegments(s)
	return ok && isDigits(first) && isDigits(second)
}

func isThreeNumericSegments(s string) bool {
	firstSep := strings.IndexByte(s, ':')
	if firstSep <= 0 || firstSep >= len(s)-1 {
		return false
	}
	secondSepRel := strings.IndexByte(s[firstSep+1:], ':')
	if secondSepRel <= 0 {
		return false
	}
	secondSep := firstSep + 1 + secondSepRel
	if secondSep >= len(s)-1 {
		return false
	}
	if strings.IndexByte(s[secondSep+1:], ':') >= 0 {
		return false
	}
	return isDigits(s[:firstSep]) && isDigits(s[firstSep+1:secondSep]) && isDigits(s[secondSep+1:])
}

func (*sqlServerScraperHelper) Shutdown(context.Context) error {
	// The connection pool is owned and closed by the receiver, not the scraper,
	// so that a single shared pool's lifecycle is not tied to any one scraper.
	return nil
}

// setupResourceBuilder configures common resource attributes for metrics and logs.
func (s *sqlServerScraperHelper) setupResourceBuilder(rb *metadata.ResourceBuilder, row sqlquery.StringMap) *metadata.ResourceBuilder {
	rb.SetSqlserverComputerName(row[computerNameKey])
	rb.SetSqlserverInstanceName(row[instanceNameKey])

	hostName := s.config.Server

	if s.config.DataSource != "" {
		config, err := parseDataSource(s.config.DataSource)
		if err != nil {
			s.logger.Warn("Failed to parse datasource for host.name attribute, using fallback", zap.Error(err))
		} else {
			hostName = config.Host
		}
	}

	rb.SetHostName(hostName)
	rb.SetSqlserverTargetHost(hostName)
	rb.SetServiceInstanceID(s.serviceInstanceID)
	rb.SetServiceName(defaultServiceName)
	rb.SetServiceNamespace("")

	rb.SetServerAddress(s.serverAddress)
	rb.SetServerPort(s.serverPort)
	if s.dbVersion != "" {
		rb.SetDbSystemVersion(s.dbVersion)
	}
	switch s.dbEdition {
	case "standard":
		rb.SetSqlserverDbEditionStandard()
	case "enterprise":
		rb.SetSqlserverDbEditionEnterprise()
	case "express":
		rb.SetSqlserverDbEditionExpress()
	case "azure_sql_database":
		rb.SetSqlserverDbEditionAzureSQLDatabase()
	case "managed_instance":
		rb.SetSqlserverDbEditionManagedInstance()
	case "unknown":
		rb.SetSqlserverDbEditionUnknown()
	}

	return rb
}

func (s *sqlServerScraperHelper) recordAvailabilityGroupMetrics(ctx context.Context) error {
	const (
		agNameKey           = "availability_group_name"
		logSendQueueSizeKey = "log_send_queue_size"
		logSendRateKey      = "log_send_rate"
		redoQueueSizeKey    = "redo_queue_size"
		redoRateKey         = "redo_rate"
		replicaNameKey      = "replica_name"
		secondaryLagKey     = "secondary_lag"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Debug("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	var val any
	for i, row := range rows {
		if !s.databaseFilter.allows(row[databaseNameKey]) {
			continue
		}
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		rb.SetSqlserverDatabaseName(row[databaseNameKey])

		agName := row[agNameKey]
		replicaName := row[replicaNameKey]

		if row[logSendQueueSizeKey] != "" {
			val, err = retrieveInt(row, logSendQueueSizeKey)
			if err != nil {
				errs = append(errs, fmt.Errorf("row %d: %w", i, err))
			} else {
				s.mb.RecordSqlserverAvailabilityGroupDatabaseReplicaQueueSizeDataPoint(now, val.(int64)*1024, agName, replicaName, metadata.AttributeSqlserverAvailabilityGroupQueueTypeLogSend)
			}
		}

		if row[logSendRateKey] != "" {
			val, err = retrieveInt(row, logSendRateKey)
			if err != nil {
				errs = append(errs, fmt.Errorf("row %d: %w", i, err))
			} else {
				s.mb.RecordSqlserverAvailabilityGroupDatabaseReplicaQueueRateDataPoint(now, val.(int64)*1024, agName, replicaName, metadata.AttributeSqlserverAvailabilityGroupQueueTypeLogSend)
			}
		}

		if row[redoQueueSizeKey] != "" {
			val, err = retrieveInt(row, redoQueueSizeKey)
			if err != nil {
				errs = append(errs, fmt.Errorf("row %d: %w", i, err))
			} else {
				s.mb.RecordSqlserverAvailabilityGroupDatabaseReplicaQueueSizeDataPoint(now, val.(int64)*1024, agName, replicaName, metadata.AttributeSqlserverAvailabilityGroupQueueTypeRedo)
			}
		}

		if row[redoRateKey] != "" {
			val, err = retrieveInt(row, redoRateKey)
			if err != nil {
				errs = append(errs, fmt.Errorf("row %d: %w", i, err))
			} else {
				s.mb.RecordSqlserverAvailabilityGroupDatabaseReplicaQueueRateDataPoint(now, val.(int64)*1024, agName, replicaName, metadata.AttributeSqlserverAvailabilityGroupQueueTypeRedo)
			}
		}

		// secondary_lag_seconds is NULL on SQL Server < 2016
		if row[secondaryLagKey] != "" {
			val, err = retrieveFloat(row, secondaryLagKey)
			if err != nil {
				errs = append(errs, fmt.Errorf("row %d: %w", i, err))
			} else {
				s.mb.RecordSqlserverAvailabilityGroupDatabaseReplicaSecondaryLagDataPoint(now, val.(float64), agName, replicaName)
			}
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	if len(rows) == 0 {
		s.logger.Info("SQLServerScraperHelper: No rows found by query")
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordDatabaseIOMetrics(ctx context.Context) error {
	const physicalFilenameKey = "physical_filename"
	const logicalFilenameKey = "logical_filename"
	const fileTypeKey = "file_type"
	const readLatencyMsKey = "read_latency_ms"
	const writeLatencyMsKey = "write_latency_ms"
	const readCountKey = "reads"
	const writeCountKey = "writes"
	const readBytesKey = "read_bytes"
	const writeBytesKey = "write_bytes"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	var val any
	for i, row := range rows {
		if !s.databaseFilter.allows(row[databaseNameKey]) {
			continue
		}
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		rb.SetSqlserverDatabaseName(row[databaseNameKey])

		val, err = retrieveFloat(row, readLatencyMsKey)
		if err != nil {
			err = fmt.Errorf("row %d: %w", i, err)
			errs = append(errs, err)
		} else {
			s.mb.RecordSqlserverDatabaseLatencyDataPoint(now, val.(float64)/1e3, row[physicalFilenameKey], row[logicalFilenameKey], row[fileTypeKey], metadata.AttributeDirectionRead)
		}

		val, err = retrieveFloat(row, writeLatencyMsKey)
		if err != nil {
			err = fmt.Errorf("row %d: %w", i, err)
			errs = append(errs, err)
		} else {
			s.mb.RecordSqlserverDatabaseLatencyDataPoint(now, val.(float64)/1e3, row[physicalFilenameKey], row[logicalFilenameKey], row[fileTypeKey], metadata.AttributeDirectionWrite)
		}

		errs = append(errs,
			s.mb.RecordSqlserverDatabaseOperationsDataPoint(now, row[readCountKey], row[physicalFilenameKey], row[logicalFilenameKey], row[fileTypeKey], metadata.AttributeDirectionRead),
			s.mb.RecordSqlserverDatabaseOperationsDataPoint(now, row[writeCountKey], row[physicalFilenameKey], row[logicalFilenameKey], row[fileTypeKey], metadata.AttributeDirectionWrite),
			s.mb.RecordSqlserverDatabaseIoDataPoint(now, row[readBytesKey], row[physicalFilenameKey], row[logicalFilenameKey], row[fileTypeKey], metadata.AttributeDirectionRead),
			s.mb.RecordSqlserverDatabaseIoDataPoint(now, row[writeBytesKey], row[physicalFilenameKey], row[logicalFilenameKey], row[fileTypeKey], metadata.AttributeDirectionWrite))

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	if len(rows) == 0 {
		s.logger.Info("SQLServerScraperHelper: No rows found by query")
	}

	return errors.Join(errs...)
}

// averageBulkBaseCounters pairs each PERF_AVERAGE_BULK counter with the base counter
// holding the denominator of its average.
var averageBulkBaseCounters = map[string]string{
	"Average Wait Time (ms)": "Average Wait Time Base",
}

func isPerformanceCounterAverageBulk(counterType, counterName string) bool {
	if counterType != perfCounterAverageBulkType {
		return false
	}
	_, ok := averageBulkBaseCounters[counterName]
	return ok
}

// isPerformanceCounterAverageBulkBase reports whether a counter is the base of a
// PERF_AVERAGE_BULK counter. Those rows carry a denominator rather than a value worth
// reporting, so they are read for the average and otherwise ignored.
func isPerformanceCounterAverageBulkBase(counterName string) bool {
	for _, base := range averageBulkBaseCounters {
		if counterName == base {
			return true
		}
	}
	return false
}

// averageBulkBaseValues indexes the base counters in a result set so each
// PERF_AVERAGE_BULK row can find its denominator, which arrives as a separate row.
func averageBulkBaseValues(rows []sqlquery.StringMap) map[performanceCounterKey]int64 {
	bases := make(map[performanceCounterKey]int64)
	for _, row := range rows {
		if !isPerformanceCounterAverageBulkBase(row["counter"]) {
			continue
		}
		val, err := retrieveInt(row, "raw_value")
		if err != nil {
			continue
		}
		bases[performanceCounterKeyFromRow(row)] = val.(int64)
	}
	return bases
}

func isPerformanceCounterRate(counterType, counterName string) bool {
	switch counterType {
	case perfCounterCounterType, perfCounterBulkCountType:
	default:
		return false
	}

	switch counterName {
	case "Auto-Param Attempts/sec",
		"Backup/Restore Throughput/sec",
		"Batch Requests/sec",
		"Bytes Received from Replica/sec",
		"Bytes Sent to Replica/sec",
		"Connection Reset/sec",
		"Cursor Requests/sec",
		"Disk Read IO Throttled/sec",
		"Disk Read IO/sec",
		"Disk Write IO Throttled/sec",
		"Disk Write IO/sec",
		"Errors/sec",
		"Extent Deallocations/sec",
		"Extents Allocated/sec",
		"Failed Auto-Params/sec",
		"Forced Parameterizations/sec",
		"Free list stalls/sec",
		"FreeSpace Scans/sec",
		"Full Scans/sec",
		"Guided plan executions/sec",
		"Index Searches/sec",
		"Latch Waits/sec",
		"Lazy writes/sec",
		"Lock Requests/sec",
		"Lock Timeouts (timeout > 0)/sec",
		"Lock Timeouts/sec",
		"Lock Waits/sec",
		"Logins/sec",
		"Logouts/sec",
		"Mirrored Write Transactions/sec",
		"Misguided plan executions/sec",
		"Mixed page allocations/sec",
		"Number of Deadlocks/sec",
		"Page Compression Attempts/sec",
		"Page Deallocations/sec",
		"Page lookups/sec",
		"Page reads/sec",
		"Page writes/sec",
		"Pages Allocated/sec",
		"Pages Compressed/sec",
		"Probe Scans/sec",
		"Range Scans/sec",
		"Readahead pages/sec",
		"SQL Attention rate",
		"SQL Compilations/sec",
		"SQL Re-Compilations/sec",
		"Safe Auto-Params/sec",
		"Scan Point Revalidations/sec",
		"Skipped Ghosted Records/sec",
		"Stored Procedures Invoked/sec",
		"SuperLatch Demotions/sec",
		"SuperLatch Promotions/sec",
		"Table Lock Escalations/sec",
		"Tasks Aborted/sec",
		"Tasks Started/sec",
		"Transactions/sec",
		"Unsafe Auto-Params/sec":
		return true
	default:
		return false
	}
}

func performanceCounterKeyFromRow(row sqlquery.StringMap) performanceCounterKey {
	// Key on the unmodified instance name so the _Total aggregate and a database that
	// happens to be called Total keep separate samples. [instance] renames the former
	// to the latter, which would make the two share a key and corrupt both deltas.
	instance := row[instanceRawKey]
	if instance == "" {
		instance = row["instance"]
	}
	return performanceCounterKey{
		object:   row["object"],
		counter:  row["counter"],
		instance: instance,
	}
}

// calculatePerformanceCounterAverage converts a PERF_AVERAGE_BULK counter into the
// average over the interval since the previous scrape. The raw value accumulates a
// total rather than holding an average, so the average is the change in that total
// divided by the change in its base counter, which counts what went into it. Dividing
// by elapsed time instead, as the rate counters do, would not give an average.
func (s *sqlServerScraperHelper) calculatePerformanceCounterAverage(
	row sqlquery.StringMap,
	bases map[performanceCounterKey]int64,
	now time.Time,
) (float64, bool, error) {
	val, err := retrieveInt(row, "raw_value")
	if err != nil {
		return 0, false, err
	}
	current := val.(int64)

	numeratorKey := performanceCounterKeyFromRow(row)
	baseKey := numeratorKey
	baseKey.counter = averageBulkBaseCounters[numeratorKey.counter]

	currentBase, found := bases[baseKey]
	if !found {
		return 0, false, nil
	}

	previous, haveNumerator := s.performanceCounterSamples[numeratorKey]
	previousBase, haveBase := s.performanceCounterSamples[baseKey]

	s.performanceCounterSamples[numeratorKey] = performanceCounterSample{value: current, timestamp: now}
	s.performanceCounterSamples[baseKey] = performanceCounterSample{value: currentBase, timestamp: now}

	// The first sample establishes a baseline, and a counter reset re-seeds instead of
	// reporting a value derived from a drop.
	if !haveNumerator || !haveBase || current < previous.value || currentBase < previousBase.value {
		return 0, false, nil
	}

	// No base movement means nothing was measured in this interval.
	baseDelta := currentBase - previousBase.value
	if baseDelta <= 0 {
		return 0, false, nil
	}

	return float64(current-previous.value) / float64(baseDelta), true, nil
}

func (s *sqlServerScraperHelper) calculatePerformanceCounterRate(
	row sqlquery.StringMap,
	now time.Time,
) (float64, bool, error) {
	val, err := retrieveInt(row, "raw_value")
	if err != nil {
		return 0, false, err
	}
	current := val.(int64)

	key := performanceCounterKeyFromRow(row)

	previous, found := s.performanceCounterSamples[key]
	if !found {
		s.performanceCounterSamples[key] = performanceCounterSample{
			value:     current,
			timestamp: now,
		}
		return 0, false, nil
	}

	if current < previous.value {
		s.performanceCounterSamples[key] = performanceCounterSample{
			value:     current,
			timestamp: now,
		}
		return 0, false, nil
	}

	elapsed := now.Sub(previous.timestamp).Seconds()
	if elapsed <= 0 {
		return 0, false, nil
	}

	s.performanceCounterSamples[key] = performanceCounterSample{
		value:     current,
		timestamp: now,
	}

	return float64(current-previous.value) / elapsed, true, nil
}

func (s *sqlServerScraperHelper) recordDatabasePerfCounterMetrics(ctx context.Context) error {
	const counterKey = "counter"
	const instanceKey = "instance"
	const valueKey = "value"
	const objectKey = "object"
	// Direct-connect counters for metrics that were previously only wired on the
	// Windows PDH path (ported from upstream sqlserverreceiver #51471).
	const lockWaitTimeAvgMS = "Average Wait Time (ms)"
	const lazyWritesPerSec = "Lazy writes/sec"
	const pageReadsPerSec = "Page reads/sec"
	const pageWritesPerSec = "Page writes/sec"
	const transactionsPerSec = "Transactions/sec"
	const logGrowths = "Log Growths"
	// Ported upstream perf-counter names (sqlserver.access/connection/error/extent/ghost_record/lock/page/scan_point/worktable metrics).
	const connectionResetPerSec = "Connection Reset/sec"
	const extentDeallocationsPerSec = "Extent Deallocations/sec"
	const extentsAllocatedPerSec = "Extents Allocated/sec"
	const freeSpaceScansPerSec = "FreeSpace Scans/sec"
	const lockBlocks = "Lock Blocks"
	const lockBlocksAllocated = "Lock Blocks Allocated"
	const lockMemoryKB = "Lock Memory (KB)"
	const lockOwnerBlocks = "Lock Owner Blocks"
	const lockOwnerBlocksAllocated = "Lock Owner Blocks Allocated"
	const lockRequestsPerSec = "Lock Requests/sec"
	const lockWaitTimeMS = "Lock Wait Time (ms)"
	const mixedPageAllocationsPerSec = "Mixed page allocations/sec"
	const pageCompressionAttemptsPerSec = "Page Compression Attempts/sec"
	const pageDeallocationsPerSec = "Page Deallocations/sec"
	const pagesAllocatedPerSec = "Pages Allocated/sec"
	const pagesCompressedPerSec = "Pages Compressed/sec"
	const probeScansPerSec = "Probe Scans/sec"
	const rangeScansPerSec = "Range Scans/sec"
	const readaheadPagesPerSec = "Readahead pages/sec"
	const scanPointRevalidationsPerSec = "Scan Point Revalidations/sec"
	const skippedGhostedRecordsPerSec = "Skipped Ghosted Records/sec"
	const tableLockEscalationsPerSec = "Table Lock Escalations/sec"
	const worktablesFromCacheRatio = "Worktables From Cache Ratio"
	const activeCursors = "Active cursors"
	const cachedCursorCounts = "Cached Cursor Counts"
	const cursorMemoryUsage = "Cursor memory usage"
	const cursorRequestsPerSec = "Cursor Requests/sec"
	const numberOfActiveCursorPlans = "Number of active cursor plans"
	const clrExecution = "CLR Execution"
	const tasksRunning = "Tasks Running"
	const taskLimitReached = "Task Limit Reached"
	const tasksStartedPerSec = "Tasks Started/sec"
	const tasksAbortedPerSec = "Tasks Aborted/sec"
	const storedProceduresInvokedPerSec = "Stored Procedures Invoked/sec"
	// Constants are the columns for metrics from query
	const activeTempTables = "Active Temp Tables"
	const activeTransactions = "Active Transactions"
	const autoParamAttemptsPerSec = "Auto-Param Attempts/sec"
	const backupRestoreThroughputPerSec = "Backup/Restore Throughput/sec"
	const batchRequestRate = "Batch Requests/sec"
	const bufferCacheHitRatio = "Buffer cache hit ratio"
	const bytesReceivedFromReplicaPerSec = "Bytes Received from Replica/sec"
	const bytesSentForReplicaPerSec = "Bytes Sent to Replica/sec"
	const flowControlTimePerSec = "Flow Control Time (ms/sec)"
	const diskReadIOSec = "Disk Read IO/sec"
	const diskReadIOThrottled = "Disk Read IO Throttled/sec"
	const diskWriteIOSec = "Disk Write IO/sec"
	const diskWriteIOThrottled = "Disk Write IO Throttled/sec"
	const errorsPerSec = "Errors/sec"
	const executionErrors = "Execution Errors"
	const failedAutoParamsPerSec = "Failed Auto-Params/sec"
	const forcedParameterizationsPerSec = "Forced Parameterizations/sec"
	const freeListStalls = "Free list stalls/sec"
	const fullScansPerSec = "Full Scans/sec"
	const guidedPlanExecutionsPerSec = "Guided plan executions/sec"
	const indexSearchesPerSec = "Index Searches/sec"
	const lockTimeoutsPerSec = "Lock Timeouts/sec"
	const lockTimeoutsNonzeroPerSec = "Lock Timeouts (timeout > 0)/sec"
	const lockWaitCount = "Lock Wait Count"
	const lockWaits = "Lock Waits/sec"
	const loginsPerSec = "Logins/sec"
	const logoutPerSec = "Logouts/sec"
	const misguidedPlanExecutionsPerSec = "Misguided plan executions/sec"
	const numberOfDeadlocksPerSec = "Number of Deadlocks/sec"
	const mirrorWritesTransactionPerSec = "Mirrored Write Transactions/sec"
	const memoryGrantsPending = "Memory Grants Pending"
	const pageLifeExpectancy = "Page life expectancy"
	const pageLookupsPerSec = "Page lookups/sec"
	const pageSplitsPerSec = "Page Splits/sec"
	const processesBlocked = "Processes blocked"
	const safeAutoParamsPerSec = "Safe Auto-Params/sec"
	const sqlAttentionRate = "SQL Attention rate"
	const sqlCompilationRate = "SQL Compilations/sec"
	const sqlReCompilationsRate = "SQL Re-Compilations/sec"
	const transactionDelay = "Transaction Delay"
	const unsafeAutoParamsPerSec = "Unsafe Auto-Params/sec"
	const userConnCount = "User Connections"
	const usedMemory = "Used memory (KB)"
	const versionStoreSize = "Version Store Size (KB)"
	const versionGenerationRate = "Version Generation rate (KB/s)"
	const versionCleanupRate = "Version Cleanup rate (KB/s)"
	const sqlCacheMemory = "SQL Cache Memory (KB)"
	const optimizerMemory = "Optimizer Memory (KB)"
	const connectionMemory = "Connection Memory (KB)"
	const grantedWorkspaceMemory = "Granted Workspace Memory (KB)"
	const maximumWorkspaceMemory = "Maximum Workspace Memory (KB)"
	const targetServerMemory = "Target Server Memory (KB)"
	const totalServerMemory = "Total Server Memory (KB)"
	const cachePages = "Cache Pages"
	const totalPages = "Total Pages"
	const targetPages = "Target pages"
	const databasePages = "Database pages"
	const stolenPages = "Stolen Pages"
	const reservedPages = "Reserved Pages"
	const freePages = "Free Pages"
	const cacheObjectCounts = "Cache Object Counts"
	const cacheObjectsInUse = "Cache Objects in use"
	const latchWaitsPerSec = "Latch Waits/sec"
	const averageLatchWaitTime = "Average Latch Wait Time (ms)"
	const totalLatchWaitTime = "Total Latch Wait Time (ms)"
	const numberOfSuperLatches = "Number of SuperLatches"
	const superLatchPromotionsPerSec = "SuperLatch Promotions/sec"
	const superLatchDemotionsPerSec = "SuperLatch Demotions/sec"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	scrapeTime := s.now()
	now := pcommon.NewTimestampFromTime(scrapeTime)

	// Track SQL compilation and recompilation rates so the derived
	// sqlserver.recompilation.ratio metric can be emitted after the row loop.
	var (
		compRate, recompRate float64
		compSeen, recompSeen bool
		recompRatioRow       sqlquery.StringMap
	)

	// Source rates for the batch.*.utilization derived metrics; emitted after the loop.
	var (
		batchRate, pageSplitRate float64
		batchSeen, pageSplitSeen bool
		utilizationRow           sqlquery.StringMap
	)

	averageBases := averageBulkBaseValues(rows)
	seenPerformanceCounterKeys := make(map[performanceCounterKey]struct{})

	for i, row := range rows {
		// Counters on the Databases object carry the database in instance. Skipping
		// them before the rate and average calculations lets their samples age out.
		if strings.HasSuffix(row[objectKey], ":Databases") && row[instanceRawKey] != totalInstanceName && !s.databaseFilter.allows(row[instanceKey]) {
			continue
		}
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		if isPerformanceCounterAverageBulk(row["counter_type"], row[counterKey]) {
			average, emit, err := s.calculatePerformanceCounterAverage(row, averageBases, scrapeTime)
			if err != nil {
				errs = append(errs, fmt.Errorf("failed to calculate performance counter average for row %d: %w", i, err))
				continue
			}

			numeratorKey := performanceCounterKeyFromRow(row)
			baseKey := numeratorKey
			baseKey.counter = averageBulkBaseCounters[numeratorKey.counter]
			seenPerformanceCounterKeys[numeratorKey] = struct{}{}
			seenPerformanceCounterKeys[baseKey] = struct{}{}

			if !emit {
				continue
			}
			row[valueKey] = strconv.FormatFloat(average, 'f', -1, 64)
		}

		if isPerformanceCounterRate(row["counter_type"], row[counterKey]) {
			rate, emit, err := s.calculatePerformanceCounterRate(row, scrapeTime)
			if err != nil {
				errs = append(errs, fmt.Errorf("failed to calculate performance counter rate for row %d: %w", i, err))
				continue
			}

			key := performanceCounterKeyFromRow(row)
			seenPerformanceCounterKeys[key] = struct{}{}

			if !emit {
				continue
			}
			row[valueKey] = strconv.FormatFloat(rate, 'f', -1, 64)
		}

		// Counters on the Databases object are reported once per database plus a
		// _Total aggregate. Keep only the per-database rows, attributed with the
		// database name as the Windows PDH path does: the aggregate is exactly the
		// sum of the others, so emitting both would double-count any aggregation,
		// and without the name every database would collapse into one series.
		if strings.HasSuffix(row[objectKey], ":Databases") {
			// Match on the unmodified instance name: the query renames the aggregate
			// from _Total to Total, which is also a legal database name.
			if row[instanceRawKey] == totalInstanceName {
				continue
			}
			if instance := row[instanceKey]; instance != "" {
				rb.SetSqlserverDatabaseName(instance)
			}
		}

		switch row[counterKey] {
		case activeTempTables:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, activeTempTables)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTableCountDataPoint(now, val.(int64), metadata.AttributeTableStateActive, metadata.AttributeTableStatusTemporary)
			}
		case activeTransactions:
			// Per-database counter; skip the "_Total" rollup row.
			dbName := row[instanceKey]
			if dbName == "" || dbName == "Total" {
				break
			}
			errs = append(errs, s.mb.RecordSqlserverDatabaseTransactionsActiveDataPoint(now, row[valueKey], dbName))
		case backupRestoreThroughputPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, backupRestoreThroughputPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverDatabaseBackupOrRestoreRateDataPoint(now, val.(float64))
			}
		case batchRequestRate:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, batchRequestRate)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverBatchRequestRateDataPoint(now, val.(float64))
				batchRate = val.(float64)
				batchSeen = true
				utilizationRow = row
			}
		case bufferCacheHitRatio:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, bufferCacheHitRatio)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageBufferCacheHitRatioDataPoint(now, val.(float64))
			}
		case bytesReceivedFromReplicaPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, bytesReceivedFromReplicaPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverReplicaDataRateDataPoint(now, val.(float64), metadata.AttributeReplicaDirectionReceive)
			}
		case bytesSentForReplicaPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, bytesReceivedFromReplicaPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverReplicaDataRateDataPoint(now, val.(float64), metadata.AttributeReplicaDirectionTransmit)
			}
		case flowControlTimePerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, flowControlTimePerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverFailoverClusterReplicaFlowControlTimeDataPoint(now, val.(float64))
			}
		case versionGenerationRate:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, versionGenerationRate)
				errs = append(errs, err)
			} else {
				// Convert KB/s to By/s.
				s.mb.RecordSqlserverTransactionVersionGenerationRateDataPoint(now, val.(float64)*1024)
			}
		case versionCleanupRate:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, versionCleanupRate)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTransactionVersionCleanupRateDataPoint(now, val.(float64)*1024)
			}
		case diskReadIOSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, diskReadIOSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverResourcePoolDiskOperationsDataPoint(now, val.(float64), metadata.AttributeDirectionRead)
			}
		case diskReadIOThrottled:
			errs = append(errs, s.mb.RecordSqlserverResourcePoolDiskThrottledReadRateDataPoint(now, row[valueKey]))
		case diskWriteIOSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, diskWriteIOSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverResourcePoolDiskOperationsDataPoint(now, val.(float64), metadata.AttributeDirectionWrite)
			}
		case diskWriteIOThrottled:
			errs = append(errs, s.mb.RecordSqlserverResourcePoolDiskThrottledWriteRateDataPoint(now, row[valueKey]))
		case executionErrors:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, executionErrors)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverDatabaseExecutionErrorsDataPoint(now, val.(int64))
			}
		case errorsPerSec:
			// Errors/sec has multiple instances (User Errors, Kill Connection Errors, DB Offline
			// Errors, Info Errors, ...). sqlserver.error.rate reports every known category via
			// the sqlserver.error.category attribute.
			category, categoryOK := errorCategoryAttr(row[instanceKey])
			if !categoryOK {
				break
			}
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s/%s", i, err, errorsPerSec, row[instanceKey])
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverErrorRateDataPoint(now, val.(float64), category)
			}
		case freeListStalls:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, freeListStalls)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageBufferCacheFreeListStallsRateDataPoint(now, val.(float64))
			}
		case fullScansPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, fullScansPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverDatabaseFullScanRateDataPoint(now, val.(float64))
			}
		case indexSearchesPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, indexSearchesPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverIndexSearchRateDataPoint(now, val.(float64))
			}
		case lockTimeoutsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockTimeoutsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockTimeoutRateDataPoint(now, val.(float64), metadata.AttributeSqlserverLockTimeoutTypeAll)
			}
		case lockTimeoutsNonzeroPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockTimeoutsNonzeroPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockTimeoutRateDataPoint(now, val.(float64), metadata.AttributeSqlserverLockTimeoutTypeNonzero)
			}
		case activeCursors:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, activeCursors)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverCursorCountDataPoint(now, val.(int64), metadata.AttributeCursorStateActive)
			}
		case cachedCursorCounts:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, cachedCursorCounts)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverCursorCountDataPoint(now, val.(int64), metadata.AttributeCursorStateCached)
			}
		case numberOfActiveCursorPlans:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, numberOfActiveCursorPlans)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverCursorPlanCountDataPoint(now, val.(int64))
			}
		case cursorMemoryUsage:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, cursorMemoryUsage)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverCursorMemoryUsageDataPoint(now, val.(int64)*1024)
			}
		case cursorRequestsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, cursorRequestsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverCursorRequestRateDataPoint(now, val.(float64))
			}
		case clrExecution:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, clrExecution)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverClrExecutionTimeDataPoint(now, float64(val.(int64))/1_000_000.0)
			}
		case tasksRunning:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, tasksRunning)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTaskCountDataPoint(now, val.(int64), metadata.AttributeTaskStateRunning)
			}
		case taskLimitReached:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, taskLimitReached)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTaskCountDataPoint(now, val.(int64), metadata.AttributeTaskStateLimitReached)
			}
		case tasksStartedPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, tasksStartedPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTaskRateDataPoint(now, val.(float64), metadata.AttributeTaskResultStarted)
			}
		case tasksAbortedPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, tasksAbortedPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTaskRateDataPoint(now, val.(float64), metadata.AttributeTaskResultAborted)
			}
		case storedProceduresInvokedPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, storedProceduresInvokedPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverStoredProcedureInvocationRateDataPoint(now, val.(float64))
			}
		case lockWaitCount:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockWaitCount)
				errs = append(errs, err)
			} else {
				wgAttr := metadata.MapAttributeWorkloadGroupName[row[instanceKey]]
				s.mb.RecordSqlserverLockWaitCountDataPoint(now, val.(int64), wgAttr)
			}
		case lockWaits:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockWaits)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockWaitRateDataPoint(now, val.(float64))
			}
		case loginsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, loginsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLoginRateDataPoint(now, val.(float64))
			}
		case logoutPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, logoutPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLogoutRateDataPoint(now, val.(float64))
			}
		case memoryGrantsPending:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, memoryGrantsPending)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryGrantsPendingCountDataPoint(now, val.(int64))
			}
		case mirrorWritesTransactionPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, mirrorWritesTransactionPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTransactionMirrorWriteRateDataPoint(now, val.(float64))
			}
		case numberOfDeadlocksPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, numberOfDeadlocksPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverDeadlockRateDataPoint(now, val.(float64))
			}
		case pageLifeExpectancy:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pageLifeExpectancy)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageLifeExpectancyDataPoint(now, val.(int64), row["object"])
			}
		case pageLookupsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pageLookupsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageLookupRateDataPoint(now, val.(float64))
			}
		case pageSplitsPerSec:
			// Captured here only to derive batch.page_split.utilization after the loop.
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pageSplitsPerSec)
				errs = append(errs, err)
			} else {
				pageSplitRate = val.(float64)
				pageSplitSeen = true
				if utilizationRow == nil {
					utilizationRow = row
				}
			}
		case processesBlocked:
			errs = append(errs, s.mb.RecordSqlserverProcessesBlockedDataPoint(now, row[valueKey]))
		case sqlCompilationRate:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, sqlCompilationRate)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverBatchSQLCompilationRateDataPoint(now, val.(float64))
				compRate = val.(float64)
				compSeen = true
				recompRatioRow = row
				if utilizationRow == nil {
					utilizationRow = row
				}
			}
		case sqlReCompilationsRate:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, sqlReCompilationsRate)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverBatchSQLRecompilationRateDataPoint(now, val.(float64))
				recompRate = val.(float64)
				recompSeen = true
				if recompRatioRow == nil {
					recompRatioRow = row
				}
			}
		case sqlAttentionRate:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, sqlAttentionRate)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverAttentionRateDataPoint(now, val.(float64))
			}
		case autoParamAttemptsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, autoParamAttemptsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverParameterizationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverParameterizationResultAutoAttempted)
			}
		case safeAutoParamsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, safeAutoParamsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverParameterizationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverParameterizationResultSafe)
			}
		case unsafeAutoParamsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, unsafeAutoParamsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverParameterizationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverParameterizationResultUnsafe)
			}
		case failedAutoParamsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, failedAutoParamsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverParameterizationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverParameterizationResultFailed)
			}
		case forcedParameterizationsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, forcedParameterizationsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverParameterizationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverParameterizationResultForced)
			}
		case guidedPlanExecutionsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, guidedPlanExecutionsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPlanExecutionRateDataPoint(now, val.(float64), metadata.AttributeSqlserverPlanGuidanceResultGuided)
			}
		case misguidedPlanExecutionsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, misguidedPlanExecutionsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPlanExecutionRateDataPoint(now, val.(float64), metadata.AttributeSqlserverPlanGuidanceResultMisguided)
			}
		case transactionDelay:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, transactionDelay)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTransactionDelayDataPoint(now, val.(float64))
			}
		case userConnCount:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, userConnCount)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverUserConnectionCountDataPoint(now, val.(int64))
			}
		case usedMemory:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, usedMemory)
				errs = append(errs, err)
			} else {
				wgAttr := metadata.MapAttributeWorkloadGroupName[row[instanceKey]]
				s.mb.RecordSqlserverMemoryUsageDataPoint(now, val.(float64), wgAttr)
			}
		case versionStoreSize:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, versionStoreSize)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverDatabaseTempdbVersionStoreSizeDataPoint(now, val.(float64))
			}
		case sqlCacheMemory:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, sqlCacheMemory)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryAreaDataPoint(now, val.(int64)*1024, metadata.AttributeMemoryPoolSQLCache)
			}
		case optimizerMemory:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, optimizerMemory)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryAreaDataPoint(now, val.(int64)*1024, metadata.AttributeMemoryPoolOptimizer)
			}
		case connectionMemory:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, connectionMemory)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryAreaDataPoint(now, val.(int64)*1024, metadata.AttributeMemoryPoolConnection)
			}
		case grantedWorkspaceMemory:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, grantedWorkspaceMemory)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryAreaDataPoint(now, val.(int64)*1024, metadata.AttributeMemoryPoolGrantedWorkspace)
			}
		case maximumWorkspaceMemory:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, maximumWorkspaceMemory)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryAreaDataPoint(now, val.(int64)*1024, metadata.AttributeMemoryPoolMaxWorkspace)
			}
		case targetServerMemory:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, targetServerMemory)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryAreaDataPoint(now, val.(int64)*1024, metadata.AttributeMemoryPoolTarget)
			}
		case totalServerMemory:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, totalServerMemory)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryAreaDataPoint(now, val.(int64)*1024, metadata.AttributeMemoryPoolTotal)
			}
		case cachePages:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, cachePages)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryPageCountDataPoint(now, val.(int64), metadata.AttributePagePoolCache)
			}
		case totalPages:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, totalPages)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryPageCountDataPoint(now, val.(int64), metadata.AttributePagePoolTotal)
			}
		case targetPages:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, targetPages)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryPageCountDataPoint(now, val.(int64), metadata.AttributePagePoolTarget)
			}
		case databasePages:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, databasePages)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryPageCountDataPoint(now, val.(int64), metadata.AttributePagePoolDatabase)
			}
		case stolenPages:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, stolenPages)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryPageCountDataPoint(now, val.(int64), metadata.AttributePagePoolStolen)
			}
		case reservedPages:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, reservedPages)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryPageCountDataPoint(now, val.(int64), metadata.AttributePagePoolReserved)
			}
		case freePages:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, freePages)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryPageCountDataPoint(now, val.(int64), metadata.AttributePagePoolFree)
			}
		case cacheObjectCounts:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, cacheObjectCounts)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryCacheObjectCountDataPoint(now, val.(int64), metadata.AttributeCacheStateTotal)
			}
		case cacheObjectsInUse:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, cacheObjectsInUse)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverMemoryCacheObjectCountDataPoint(now, val.(int64), metadata.AttributeCacheStateInUse)
			}
		case latchWaitsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, latchWaitsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLatchWaitRateDataPoint(now, val.(float64))
			}
		case averageLatchWaitTime:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, averageLatchWaitTime)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLatchWaitTimeAvgDataPoint(now, val.(float64)/1000.0)
			}
		case totalLatchWaitTime:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, totalLatchWaitTime)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLatchWaitTimeTotalDataPoint(now, val.(float64)/1000.0)
			}
		case numberOfSuperLatches:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, numberOfSuperLatches)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLatchSuperlatchCountDataPoint(now, val.(int64))
			}
		case superLatchPromotionsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, superLatchPromotionsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLatchSuperlatchTransitionRateDataPoint(now, val.(float64), metadata.AttributeTransitionDirectionPromotion)
			}
		case superLatchDemotionsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, superLatchDemotionsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLatchSuperlatchTransitionRateDataPoint(now, val.(float64), metadata.AttributeTransitionDirectionDemotion)
			}
		case connectionResetPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, connectionResetPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverConnectionResetRateDataPoint(now, val.(float64))
			}
		case freeSpaceScansPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, freeSpaceScansPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverAccessScanRateDataPoint(now, val.(float64), metadata.AttributeSqlserverAccessScanTypeFreeSpace)
			}
		case probeScansPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, probeScansPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverAccessScanRateDataPoint(now, val.(float64), metadata.AttributeSqlserverAccessScanTypeProbe)
			}
		case rangeScansPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, rangeScansPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverAccessScanRateDataPoint(now, val.(float64), metadata.AttributeSqlserverAccessScanTypeRange)
			}
		case extentsAllocatedPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, extentsAllocatedPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverExtentOperationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverExtentOperationTypeAllocated)
			}
		case extentDeallocationsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, extentDeallocationsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverExtentOperationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverExtentOperationTypeDeallocated)
			}
		case skippedGhostedRecordsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, skippedGhostedRecordsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverGhostRecordSkippedRateDataPoint(now, val.(float64))
			}
		case lockBlocks:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockBlocks)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockBlockCountDataPoint(now, val.(int64), metadata.AttributeSqlserverLockBlockTypeBlocks)
			}
		case lockBlocksAllocated:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockBlocksAllocated)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockBlockCountDataPoint(now, val.(int64), metadata.AttributeSqlserverLockBlockTypeAllocated)
			}
		case lockOwnerBlocks:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockOwnerBlocks)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockBlockCountDataPoint(now, val.(int64), metadata.AttributeSqlserverLockBlockTypeOwner)
			}
		case lockOwnerBlocksAllocated:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockOwnerBlocksAllocated)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockBlockCountDataPoint(now, val.(int64), metadata.AttributeSqlserverLockBlockTypeOwnerAllocated)
			}
		case lockMemoryKB:
			val, err := retrieveInt(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockMemoryKB)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockMemoryDataPoint(now, val.(int64)*1024)
			}
		case lockRequestsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockRequestsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockRequestRateDataPoint(now, val.(float64))
			}
		case lockWaitTimeMS:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockWaitTimeMS)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockWaitTimeTotalDataPoint(now, val.(float64)/1000.0)
			}
		case tableLockEscalationsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, tableLockEscalationsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockEscalationRateDataPoint(now, val.(float64))
			}
		case mixedPageAllocationsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, mixedPageAllocationsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageAllocationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverPageAllocationTypeMixed)
			}
		case pagesAllocatedPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pagesAllocatedPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageAllocationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverPageAllocationTypeAllocated)
			}
		case pageDeallocationsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pageDeallocationsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageAllocationRateDataPoint(now, val.(float64), metadata.AttributeSqlserverPageAllocationTypeDeallocated)
			}
		case pageCompressionAttemptsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pageCompressionAttemptsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageCompressionRateDataPoint(now, val.(float64), metadata.AttributeSqlserverPageCompressionTypeAttempted)
			}
		case pagesCompressedPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pagesCompressedPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageCompressionRateDataPoint(now, val.(float64), metadata.AttributeSqlserverPageCompressionTypeSucceeded)
			}
		case readaheadPagesPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, readaheadPagesPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageReadAheadRateDataPoint(now, val.(float64))
			}
		case scanPointRevalidationsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, scanPointRevalidationsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverScanPointRevalidationRateDataPoint(now, val.(float64))
			}
		case worktablesFromCacheRatio:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, worktablesFromCacheRatio)
				errs = append(errs, err)
			} else {
				// The query returns this ratio counter as a percentage (0-100); emit it as a 0-1 fraction.
				s.mb.RecordSqlserverWorktableCacheHitRatioDataPoint(now, val.(float64)/100)
			}
		case lockWaitTimeAvgMS:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lockWaitTimeAvgMS)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverLockWaitTimeAvgDataPoint(now, val.(float64))
			}
		case lazyWritesPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, lazyWritesPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageLazyWriteRateDataPoint(now, val.(float64))
			}
		case pageReadsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pageReadsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageOperationRateDataPoint(now, val.(float64), metadata.AttributePageOperationsRead)
			}
		case pageWritesPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, pageWritesPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverPageOperationRateDataPoint(now, val.(float64), metadata.AttributePageOperationsWrite)
			}
		case transactionsPerSec:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, transactionsPerSec)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTransactionRateDataPoint(now, val.(float64))
			}
		case logGrowths:
			val, err := retrieveFloat(row, valueKey)
			if err != nil {
				err = fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, logGrowths)
				errs = append(errs, err)
			} else {
				s.mb.RecordSqlserverTransactionLogGrowthCountDataPoint(now, int64(val.(float64)))
			}
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	for key := range s.performanceCounterSamples {
		if _, seen := seenPerformanceCounterKeys[key]; !seen {
			delete(s.performanceCounterSamples, key)
		}
	}

	// Emit derived sqlserver.recompilation.ratio metric (recomp / comp * 100)
	// once both source counters have been observed in this scrape cycle.
	if compSeen && recompSeen && compRate > 0 {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), recompRatioRow)
		s.mb.RecordSqlserverRecompilationRatioDataPoint(now, recompRate/compRate*100)
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	// Emit derived batch.*.utilization once batch request rate is nonzero.
	if batchSeen && batchRate > 0 {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), utilizationRow)
		emitted := false
		if compSeen {
			s.mb.RecordSqlserverBatchCompilationUtilizationDataPoint(now, compRate/batchRate)
			emitted = true
		}
		if pageSplitSeen {
			s.mb.RecordSqlserverBatchPageSplitUtilizationDataPoint(now, pageSplitRate/batchRate)
			emitted = true
		}
		if emitted {
			s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
		}
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordDatabaseStatusMetrics(ctx context.Context) error {
	// Constants are the column names of the database status
	const dbOnline = "db_online"
	const dbRestoring = "db_restoring"
	const dbRecovering = "db_recovering"
	const dbPendingRecovery = "db_recoveryPending"
	const dbSuspect = "db_suspect"
	const dbOffline = "db_offline"
	const cpuCount = "cpu_count"
	const computerUptime = "computer_uptime"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper failed getting metric rows: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		errs = append(
			errs,
			s.mb.RecordSqlserverDatabaseCountDataPoint(now, row[dbOnline], metadata.AttributeDatabaseStatusOnline),
			s.mb.RecordSqlserverDatabaseCountDataPoint(now, row[dbRestoring], metadata.AttributeDatabaseStatusRestoring),
			s.mb.RecordSqlserverDatabaseCountDataPoint(now, row[dbRecovering], metadata.AttributeDatabaseStatusRecovering),
			s.mb.RecordSqlserverDatabaseCountDataPoint(now, row[dbPendingRecovery], metadata.AttributeDatabaseStatusPendingRecovery),
			s.mb.RecordSqlserverDatabaseCountDataPoint(now, row[dbSuspect], metadata.AttributeDatabaseStatusSuspect),
			s.mb.RecordSqlserverDatabaseCountDataPoint(now, row[dbOffline], metadata.AttributeDatabaseStatusOffline),
			s.mb.RecordSqlserverCPUCountDataPoint(now, row[cpuCount]),
			s.mb.RecordSqlserverComputerUptimeDataPoint(now, row[computerUptime]),
		)

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordDatabaseWaitMetrics(ctx context.Context) error {
	// Constants are the columns for metrics from query
	const (
		waitCategory      = "wait_category"
		waitTimeMs        = "wait_time_ms"
		waitType          = "wait_type"
		waitingTasksCount = "waiting_tasks_count"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	var val any
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		rb.SetSqlserverDatabaseName(row[databaseNameKey])

		val, err = retrieveFloat(row, waitTimeMs)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse valueKey for row %d: %w in %s", i, err, waitTimeMs))
		} else {
			// The value is divided here because it's stored in SQL Server in ms, need to convert to s
			s.mb.RecordSqlserverOsWaitDurationDataPoint(now, val.(float64)/1e3, row[waitCategory], row[waitType])
		}

		errs = append(errs, s.mb.RecordSqlserverOsWaitTasksCountDataPoint(now, row[waitingTasksCount], row[waitCategory], row[waitType]))

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordDatabaseSizeMetrics(ctx context.Context) error {
	const (
		databaseName = "database_name"
		fileType     = "file_type"
		sizeBytes    = "size_bytes"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		rb.SetSqlserverDatabaseName(row[databaseName])

		if err := s.mb.RecordSqlserverDatabaseFileSizeDataPoint(now, row[sizeBytes], row[fileType], row[databaseName]); err != nil {
			errs = append(errs, fmt.Errorf("failed to parse database file size for row %d: %w", i, err))
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordOSMemoryMetrics(ctx context.Context) error {
	const (
		totalBytes     = "total_physical_memory_bytes"
		availableBytes = "available_physical_memory_bytes"
		utilization    = "memory_utilization"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		errs = append(
			errs,
			s.mb.RecordSqlserverOsMemoryUsageDataPoint(now, row[totalBytes], metadata.AttributeMemoryStateTotal),
			s.mb.RecordSqlserverOsMemoryUsageDataPoint(now, row[availableBytes], metadata.AttributeMemoryStateAvailable),
		)

		if utilStr := row[utilization]; utilStr != "" {
			val, parseErr := retrieveFloat(row, utilization)
			if parseErr != nil {
				errs = append(errs, fmt.Errorf("failed to parse %s: %w", utilization, parseErr))
			} else {
				s.mb.RecordSqlserverOsMemoryUtilizationDataPoint(now, val.(float64))
			}
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordOSDiskMetrics(ctx context.Context) error {
	const totalDiskBytes = "total_disk_space_bytes"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		v := row[totalDiskBytes]
		if v == "" {
			// dm_os_volume_stats can return NULL total_bytes on FCI / cluster nodes
			// for volumes the local node cannot enumerate. Skip rather than emit a fake 0.
			continue
		}
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		errs = append(errs, s.mb.RecordSqlserverOsDiskSizeDataPoint(now, v))
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordOSSchedulerMetrics(ctx context.Context) error {
	const runnableTasksCount = "runnable_tasks_count"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		errs = append(errs, s.mb.RecordSqlserverOsSchedulerRunnableTasksCountDataPoint(now, row[runnableTasksCount]))
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordProcessCountMetrics(ctx context.Context) error {
	statusColumns := []struct {
		name  string
		value metadata.AttributeProcessStatus
	}{
		{"background", metadata.AttributeProcessStatusBackground},
		{"dormant", metadata.AttributeProcessStatusDormant},
		{"preconnect", metadata.AttributeProcessStatusPreconnect},
		{"runnable", metadata.AttributeProcessStatusRunnable},
		{"running", metadata.AttributeProcessStatusRunning},
		{"sleeping", metadata.AttributeProcessStatusSleeping},
		{"suspended", metadata.AttributeProcessStatusSuspended},
	}

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		for _, col := range statusColumns {
			errs = append(errs, s.mb.RecordSqlserverProcessCountDataPoint(now, row[col.name], col.value))
		}
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordWorkerThreadMetrics(ctx context.Context) error {
	const activeThreads = "active_threads"
	const availableThreads = "available_threads"
	const currentTasks = "current_tasks"
	const requestsWaitingForThreads = "requests_waiting_for_threads"
	const tasksWaitingForThreadpool = "tasks_waiting_for_threadpool"
	const totalThreads = "total_threads"
	const waitingForCPUThreads = "waiting_for_cpu_threads"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		val, err := retrieveInt(row, requestsWaitingForThreads)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", requestsWaitingForThreads, i, err))
		} else {
			s.mb.RecordSqlserverWorkerRequestCountDataPoint(now, val.(int64), metadata.AttributeRequestStateWaiting)
		}

		val, err = retrieveInt(row, activeThreads)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", activeThreads, i, err))
		} else {
			s.mb.RecordSqlserverWorkerThreadCountDataPoint(now, val.(int64), metadata.AttributeWorkerStateActive)
		}

		val, err = retrieveInt(row, availableThreads)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", availableThreads, i, err))
		} else {
			s.mb.RecordSqlserverWorkerThreadCountDataPoint(now, val.(int64), metadata.AttributeWorkerStateAvailable)
		}

		val, err = retrieveInt(row, totalThreads)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", totalThreads, i, err))
		} else {
			s.mb.RecordSqlserverWorkerThreadCountDataPoint(now, val.(int64), metadata.AttributeWorkerStateMaximum)
		}

		val, err = retrieveInt(row, waitingForCPUThreads)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", waitingForCPUThreads, i, err))
		} else {
			s.mb.RecordSqlserverWorkerThreadCountDataPoint(now, val.(int64), metadata.AttributeWorkerStateWaitingForCPU)
		}

		currentTasksVal, currentTasksErr := retrieveInt(row, currentTasks)
		if currentTasksErr != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", currentTasks, i, currentTasksErr))
		}

		waitingForThreadpoolVal, waitingForThreadpoolErr := retrieveInt(row, tasksWaitingForThreadpool)
		if waitingForThreadpoolErr != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", tasksWaitingForThreadpool, i, waitingForThreadpoolErr))
		}

		if waitingForThreadpoolErr == nil {
			s.mb.RecordSqlserverThreadPoolTaskCountDataPoint(now, waitingForThreadpoolVal.(int64), metadata.AttributeSqlserverThreadPoolTaskStateWaitingForThreadpool)
		}

		// current_tasks_count already includes the tasks counted as waiting_for_threadpool,
		// so subtract them to make the two attribute values partition the total instead of
		// double-counting every waiting task.
		if currentTasksErr == nil && waitingForThreadpoolErr == nil {
			current := max(currentTasksVal.(int64)-waitingForThreadpoolVal.(int64), 0)
			s.mb.RecordSqlserverThreadPoolTaskCountDataPoint(now, current, metadata.AttributeSqlserverThreadPoolTaskStateCurrent)
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordThreadPoolMetrics(ctx context.Context) error {
	const (
		workersRunning             = "workers_running"
		workersSuspendedOrSleeping = "workers_suspended_or_sleeping"
		workersMax                 = "workers_max"
		workersUtilization         = "workers_utilization"
		tasksCurrent               = "tasks_current"
		tasksQueued                = "tasks_queued"
		tasksWaitingForThreadpool  = "tasks_waiting_for_threadpool"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		errs = append(
			errs,
			s.mb.RecordSqlserverThreadPoolWorkersCountDataPoint(now, row[workersRunning], metadata.AttributeWorkerStateRunning),
			s.mb.RecordSqlserverThreadPoolWorkersCountDataPoint(now, row[workersSuspendedOrSleeping], metadata.AttributeWorkerStateSuspendedOrSleeping),
			s.mb.RecordSqlserverThreadPoolWorkersMaxDataPoint(now, row[workersMax]),
			s.mb.RecordSqlserverThreadPoolTasksCountDataPoint(now, row[tasksCurrent], metadata.AttributeTaskStateCurrent),
			s.mb.RecordSqlserverThreadPoolTasksCountDataPoint(now, row[tasksQueued], metadata.AttributeTaskStateQueued),
			s.mb.RecordSqlserverThreadPoolTasksCountDataPoint(now, row[tasksWaitingForThreadpool], metadata.AttributeTaskStateWaitingForThreadpool),
		)

		if utilStr := row[workersUtilization]; utilStr != "" {
			val, parseErr := retrieveFloat(row, workersUtilization)
			if parseErr != nil {
				errs = append(errs, fmt.Errorf("failed to parse %s: %w", workersUtilization, parseErr))
			} else {
				s.mb.RecordSqlserverThreadPoolWorkersUtilizationDataPoint(now, val.(float64))
			}
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordTempDBMetrics(ctx context.Context) error {
	const (
		bytesUserObjects     = "bytes_user_objects"
		bytesInternalObjects = "bytes_internal_objects"
		bytesVersionStore    = "bytes_version_store"
		bytesFree            = "bytes_free"
		dataFileCount        = "data_file_count"
		pagelatchWaiters     = "pagelatch_waiters"
		gamMs                = "gam_ms"
		sgamMs               = "sgam_ms"
		pfsMs                = "pfs_ms"
		otherMs              = "other_ms"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		errs = append(
			errs,
			s.mb.RecordSqlserverTempdbSpaceUsageDataPoint(now, row[bytesUserObjects], metadata.AttributeTempdbSpaceKindUserObjects),
			s.mb.RecordSqlserverTempdbSpaceUsageDataPoint(now, row[bytesInternalObjects], metadata.AttributeTempdbSpaceKindInternalObjects),
			s.mb.RecordSqlserverTempdbSpaceUsageDataPoint(now, row[bytesVersionStore], metadata.AttributeTempdbSpaceKindVersionStore),
			s.mb.RecordSqlserverTempdbSpaceUsageDataPoint(now, row[bytesFree], metadata.AttributeTempdbSpaceKindFree),
			s.mb.RecordSqlserverTempdbDataFilesCountDataPoint(now, row[dataFileCount]),
			s.mb.RecordSqlserverTempdbContentionWaitersCountDataPoint(now, row[pagelatchWaiters]),
		)

		for _, w := range []struct {
			col   string
			value metadata.AttributeAllocationPageType
		}{
			{gamMs, metadata.AttributeAllocationPageTypeGam},
			{sgamMs, metadata.AttributeAllocationPageTypeSgam},
			{pfsMs, metadata.AttributeAllocationPageTypePfs},
			{otherMs, metadata.AttributeAllocationPageTypeOther},
		} {
			val, parseErr := retrieveFloat(row, w.col)
			if parseErr != nil {
				errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", w.col, i, parseErr))
				continue
			}
			s.mb.RecordSqlserverTempdbAllocationWaitTimeTotalDataPoint(now, val.(float64)/1e3, w.value)
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordTempDBFileMetrics(ctx context.Context) error {
	const (
		fileID    = "file_id"
		fileType  = "file_type"
		sizeBytes = "size_bytes"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		idVal, parseErr := retrieveInt(row, fileID)
		if parseErr != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", fileID, i, parseErr))
			continue
		}
		errs = append(errs, s.mb.RecordSqlserverTempdbFileSizeDataPoint(now, row[sizeBytes], row[fileType], idVal.(int64)))
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

// recordTempDBSpaceMetrics records the tempdb space-usage breakdown by allocation category.
func (s *sqlServerScraperHelper) recordTempDBSpaceMetrics(ctx context.Context) error {
	const (
		kbUserObjects     = "kb_user_objects"
		kbInternalObjects = "kb_internal_objects"
		kbVersionStore    = "kb_version_store"
		kbFree            = "kb_free"
		kbMixedExtents    = "kb_mixed_extents"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		for _, w := range []struct {
			col   string
			value metadata.AttributeTempdbState
		}{
			{kbUserObjects, metadata.AttributeTempdbStateUserObjects},
			{kbInternalObjects, metadata.AttributeTempdbStateInternalObjects},
			{kbVersionStore, metadata.AttributeTempdbStateVersionStore},
			{kbFree, metadata.AttributeTempdbStateFree},
			{kbMixedExtents, metadata.AttributeTempdbStateMixedExtents},
		} {
			val, parseErr := retrieveInt(row, w.col)
			if parseErr != nil {
				errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", w.col, i, parseErr))
				continue
			}
			s.mb.RecordSqlserverDatabaseTempdbSpaceDataPoint(now, val.(int64), w.value)
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

// recordTempDBContentionMetrics records the number of tasks currently waiting on tempdb
// page latches (PAGELATCH_* waits), classified by allocation page type.
func (s *sqlServerScraperHelper) recordTempDBContentionMetrics(ctx context.Context) error {
	const (
		gamWaiters   = "gam_waiters"
		sgamWaiters  = "sgam_waiters"
		pfsWaiters   = "pfs_waiters"
		otherWaiters = "other_waiters"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		for _, w := range []struct {
			col   string
			value metadata.AttributeSqlserverTempdbAllocationPageType
		}{
			{gamWaiters, metadata.AttributeSqlserverTempdbAllocationPageTypeGam},
			{sgamWaiters, metadata.AttributeSqlserverTempdbAllocationPageTypeSgam},
			{pfsWaiters, metadata.AttributeSqlserverTempdbAllocationPageTypePfs},
			{otherWaiters, metadata.AttributeSqlserverTempdbAllocationPageTypeOther},
		} {
			errs = append(errs, s.mb.RecordSqlserverTempdbAllocationWaitersCountDataPoint(now, row[w.col], w.value))
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

var failoverClusterAGClusterTypeMap = map[string]metadata.AttributeAgClusterType{
	"wsfc":     metadata.AttributeAgClusterTypeWsfc,
	"external": metadata.AttributeAgClusterTypeExternal,
	"none":     metadata.AttributeAgClusterTypeNone,
}

var failoverClusterReplicaRoleMap = map[string]metadata.AttributeReplicaRole{
	"primary":   metadata.AttributeReplicaRolePrimary,
	"secondary": metadata.AttributeReplicaRoleSecondary,
	"resolving": metadata.AttributeReplicaRoleResolving,
}

var failoverClusterReplicaSyncHealthMap = map[string]metadata.AttributeReplicaSyncHealth{
	"healthy":           metadata.AttributeReplicaSyncHealthHealthy,
	"partially_healthy": metadata.AttributeReplicaSyncHealthPartiallyHealthy,
	"not_healthy":       metadata.AttributeReplicaSyncHealthNotHealthy,
}

func (s *sqlServerScraperHelper) recordFailoverClusterAGMetrics(ctx context.Context) error {
	const (
		agName                  = "ag_name"
		clusterType             = "cluster_type"
		failureConditionLevel   = "failure_condition_level"
		healthCheckTimeout      = "health_check_timeout"
		requiredSyncSecondaries = "required_sync_secondaries"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		ct, ok := failoverClusterAGClusterTypeMap[row[clusterType]]
		if !ok {
			ct = metadata.AttributeAgClusterTypeUnknown
		}
		errs = append(
			errs,
			s.mb.RecordSqlserverFailoverClusterAgClusterTypeDataPoint(now, "1", row[agName], ct),
			s.mb.RecordSqlserverFailoverClusterAgFailureConditionLevelDataPoint(now, row[failureConditionLevel], row[agName]),
			s.mb.RecordSqlserverFailoverClusterAgHealthCheckTimeoutDataPoint(now, row[healthCheckTimeout], row[agName]),
			s.mb.RecordSqlserverFailoverClusterAgRequiredSyncSecondariesDataPoint(now, row[requiredSyncSecondaries], row[agName]),
		)

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordFailoverClusterReplicaMetrics(ctx context.Context) error {
	const (
		agName            = "ag_name"
		replicaServerName = "replica_server_name"
		role              = "role"
		syncHealth        = "sync_health"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		r, ok := failoverClusterReplicaRoleMap[row[role]]
		if !ok {
			r = metadata.AttributeReplicaRoleUnknown
		}
		sh, ok := failoverClusterReplicaSyncHealthMap[row[syncHealth]]
		if !ok {
			sh = metadata.AttributeReplicaSyncHealthUnknown
		}

		errs = append(
			errs,
			s.mb.RecordSqlserverFailoverClusterReplicaRoleDataPoint(now, "1", row[agName], row[replicaServerName], r),
			s.mb.RecordSqlserverFailoverClusterReplicaSynchronizationHealthDataPoint(now, "1", row[agName], row[replicaServerName], sh),
		)

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordFailoverClusterReplicaDatabaseMetrics(ctx context.Context) error {
	const (
		agName              = "ag_name"
		replicaServerName   = "replica_server_name"
		databaseName        = "db_name"
		logSendQueueBytes   = "log_send_queue_bytes"
		redoQueueBytes      = "redo_queue_bytes"
		redoRateBytesPerSec = "redo_rate_bytes_per_sec"
	)

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		rb.SetSqlserverDatabaseName(row[databaseName])

		errs = append(
			errs,
			s.mb.RecordSqlserverFailoverClusterReplicaDatabaseQueueSizeDataPoint(now, row[logSendQueueBytes], row[agName], row[replicaServerName], row[databaseName], metadata.AttributeReplicaQueueKindLogSend),
			s.mb.RecordSqlserverFailoverClusterReplicaDatabaseQueueSizeDataPoint(now, row[redoQueueBytes], row[agName], row[replicaServerName], row[databaseName], metadata.AttributeReplicaQueueKindRedo),
		)

		rateVal, parseErr := retrieveFloat(row, redoRateBytesPerSec)
		if parseErr != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", redoRateBytesPerSec, i, parseErr))
		} else {
			s.mb.RecordSqlserverFailoverClusterReplicaDatabaseRedoRateDataPoint(now, rateVal.(float64), row[agName], row[replicaServerName], row[databaseName])
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordLongestRunningTransactionMetrics(ctx context.Context) error {
	const longestSeconds = "longest_running_seconds"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		val, parseErr := retrieveFloat(row, longestSeconds)
		if parseErr != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", longestSeconds, i, parseErr))
		} else {
			s.mb.RecordSqlserverTransactionLongestRunningTimeDataPoint(now, val.(float64))
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordIndexPhysicalMetrics(ctx context.Context) error {
	const (
		fragKey             = "avg_fragmentation_in_percent"
		indexIDKey          = "index_id"
		objectNameKey       = "object_name"
		pageCountKey        = "page_count"
		pageSpaceUsedKey    = "avg_page_space_used_in_percent"
		recordCountKey      = "record_count"
		schemaNameKey       = "schema_name"
		sqlServerPageSizeBy = int64(8192) // SQL Server pages are 8 KB
	)

	rows, err := s.client.QueryRows(ctx, s.databaseFilter.args()...)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting index physical stats rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		// The query only scans the allowed databases, except on Azure SQL Database,
		// where it reports the connected database without consulting the filter.
		if !s.databaseFilter.allows(row[databaseNameKey]) {
			continue
		}
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		rb.SetSqlserverDatabaseName(row[databaseNameKey])

		indexID, err := retrieveInt(row, indexIDKey)
		if err != nil {
			errs = append(errs, fmt.Errorf("row %d: failed to parse %s: %w", i, indexIDKey, err))
			continue
		}

		val, err := retrieveFloat(row, fragKey)
		if err != nil {
			errs = append(errs, fmt.Errorf("row %d: failed to parse %s: %w", i, fragKey, err))
		} else {
			s.mb.RecordSqlserverIndexFragmentationDataPoint(now, val.(float64), row[databaseNameKey], indexID.(int64), row[objectNameKey], row[schemaNameKey])
		}

		pageCount, err := retrieveInt(row, pageCountKey)
		if err != nil {
			errs = append(errs, fmt.Errorf("row %d: failed to parse %s: %w", i, pageCountKey, err))
		} else {
			errs = append(
				errs,
				s.mb.RecordSqlserverIndexPageCountDataPoint(now, row[pageCountKey], row[databaseNameKey], indexID.(int64), row[objectNameKey], row[schemaNameKey]),
				s.mb.RecordSqlserverIndexSizeDataPoint(now, strconv.FormatInt(pageCount.(int64)*sqlServerPageSizeBy, 10), row[databaseNameKey], indexID.(int64), row[objectNameKey], row[schemaNameKey]),
			)
		}

		val, err = retrieveFloat(row, pageSpaceUsedKey)
		if err != nil {
			errs = append(errs, fmt.Errorf("row %d: failed to parse %s: %w", i, pageSpaceUsedKey, err))
		} else {
			s.mb.RecordSqlserverIndexPageUtilizationDataPoint(now, val.(float64), row[databaseNameKey], indexID.(int64), row[objectNameKey], row[schemaNameKey])
		}

		errs = append(
			errs,
			s.mb.RecordSqlserverIndexRecordCountDataPoint(now, row[recordCountKey], row[databaseNameKey], indexID.(int64), row[objectNameKey], row[schemaNameKey]),
		)

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	if len(rows) == 0 {
		s.logger.Info("SQLServerScraperHelper: No rows found by index physical stats query")
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordCPUMemoryMetrics(ctx context.Context) error {
	const cpuUtilization = "cpu_utilization"
	const memoryLimitBytes = "memory_limit_bytes"
	const memoryUsedBytes = "memory_used_bytes"
	const memoryFreeBytes = "memory_free_bytes"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)

		val, err := retrieveFloat(row, cpuUtilization)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", cpuUtilization, i, err))
		} else {
			s.mb.RecordSqlserverCPUUtilizationDataPoint(now, val.(float64))
		}

		val, err = retrieveInt(row, memoryLimitBytes)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", memoryLimitBytes, i, err))
		} else {
			s.mb.RecordSqlserverHostMemoryLimitDataPoint(now, val.(int64))
		}

		val, err = retrieveInt(row, memoryUsedBytes)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", memoryUsedBytes, i, err))
		} else {
			s.mb.RecordSqlserverHostMemoryUsageDataPoint(now, val.(int64), metadata.AttributeSystemMemoryStateUsed)
		}

		val, err = retrieveInt(row, memoryFreeBytes)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", memoryFreeBytes, i, err))
		} else {
			s.mb.RecordSqlserverHostMemoryUsageDataPoint(now, val.(int64), metadata.AttributeSystemMemoryStateFree)
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) recordDiskIOMetrics(ctx context.Context) error {
	const diskDrive = "disk_drive"
	const readOps = "read_ops"
	const writeOps = "write_ops"
	const readBytes = "read_bytes"
	const writeBytes = "write_bytes"

	rows, err := s.client.QueryRows(ctx)
	if err != nil {
		if !errors.Is(err, sqlquery.ErrNullValueWarning) {
			return fmt.Errorf("sqlServerScraperHelper: %w", err)
		}
		s.logger.Warn("problems encountered getting metric rows", zap.Error(err))
	}

	var errs []error
	now := pcommon.NewTimestampFromTime(time.Now())
	for i, row := range rows {
		rb := s.setupResourceBuilder(s.mb.NewResourceBuilder(), row)
		drive := row[diskDrive]

		rOps, err := retrieveInt(row, readOps)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", readOps, i, err))
		} else {
			s.mb.RecordSqlserverDiskOperationsDataPoint(now, rOps.(int64), metadata.AttributeDiskIoDirectionRead, drive)
		}

		wOps, err := retrieveInt(row, writeOps)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", writeOps, i, err))
		} else {
			s.mb.RecordSqlserverDiskOperationsDataPoint(now, wOps.(int64), metadata.AttributeDiskIoDirectionWrite, drive)
		}

		rBytes, err := retrieveInt(row, readBytes)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", readBytes, i, err))
		} else {
			s.mb.RecordSqlserverDiskIoDataPoint(now, rBytes.(int64), metadata.AttributeDiskIoDirectionRead, drive)
		}

		wBytes, err := retrieveInt(row, writeBytes)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for row %d: %w", writeBytes, i, err))
		} else {
			s.mb.RecordSqlserverDiskIoDataPoint(now, wBytes.(int64), metadata.AttributeDiskIoDirectionWrite, drive)
		}

		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}

	return errors.Join(errs...)
}

func (s *sqlServerScraperHelper) procedureLookbackSeconds() int {
	const schedulingBuffer = 10 * time.Second
	if s.lastExecutionTimestamp.Equal(time.Unix(0, 0)) {
		return int(s.config.TopProcedureCollection.CollectionInterval.Seconds())
	}
	return int(math.Ceil(time.Since(s.lastExecutionTimestamp).Seconds())) + int(schedulingBuffer.Seconds())
}

func (s *sqlServerScraperHelper) recordDatabaseTopProcedure(ctx context.Context) (pcommon.Resource, error) {
	const (
		colDatabaseName     = "database_name"
		colSchemaName       = "schema_name"
		colProcedureName    = "procedure_name"
		colProcedureID      = "procedure_id"
		colDatabaseID       = "database_id"
		colExecutionCount   = "execution_count"
		colTotalWorkerTime  = "total_worker_time"
		colTotalElapsedTime = "total_elapsed_time"
		colTotalPhysReads   = "total_physical_reads"
		colTotalLogReads    = "total_logical_reads"
		colTotalLogWrites   = "total_logical_writes"
		colTotalSpills      = "total_spills"
		colMinElapsedTime   = "min_elapsed_time"
		colMaxElapsedTime   = "max_elapsed_time"
		colLastExecTime     = "last_execution_time"
		colDefinition       = "definition"

		dbSystemNameVal = "microsoft.sql_server"
	)

	// cacheAndDiff builds its key from the first three arguments. The database and
	// procedure IDs together identify a procedure; the literal "0" opts out of the extra
	// stored-procedure key prefix that the query-level events need.
	const noProcedurePrefix = "0"

	deltaColumns := []string{
		colExecutionCount, colTotalWorkerTime, colTotalElapsedTime, colTotalPhysReads,
		colTotalLogReads, colTotalLogWrites, colTotalSpills,
	}

	rows, err := s.client.QueryRows(ctx,
		append([]any{
			sql.Named("lookbackTime", -s.procedureLookbackSeconds()),
			sql.Named("maxSampleCount", s.config.TopProcedureCollection.MaxProcedureSampleCount),
		}, s.databaseFilter.args()...)...)
	var partialErr error
	if err != nil {
		switch {
		case scrapererror.IsPartialScrapeError(err):
			// The rows read before the deadline are exported, and the error marks the set as partial.
			partialErr = err
		case !errors.Is(err, sqlquery.ErrNullValueWarning):
			// A failed run still paces the next one, so it is not retried on every tick.
			s.lastExecutionTimestamp = time.Now()
			return pcommon.NewResource(), fmt.Errorf("sqlServerScraperHelper failed getting rows: %w", err)
		default:
			s.logger.Warn("problems encountered getting log rows", zap.Error(err))
		}
	}

	var errs []error

	type procedureRow struct {
		row    sqlquery.StringMap
		deltas map[string]int64
	}

	// The query orders by cumulative elapsed time, which covers the whole period the plan
	// has been cached rather than this interval, so it is only a prefilter. Rank the
	// candidates by their elapsed-time delta instead so the procedures reported are the
	// ones that were actually active since the last scrape.
	candidates := make([]procedureRow, 0, len(rows))
	for _, row := range rows {
		procedureID := row[colProcedureID]
		databaseID := row[colDatabaseID]

		deltas := make(map[string]int64, len(deltaColumns))
		seeded, parseFailed := false, false
		for _, column := range deltaColumns {
			value, err := retrieveInt(row, column)
			if err != nil {
				errs = append(errs, fmt.Errorf("failed to parse %s for procedure %s: %w", column, procedureID, err))
				parseFailed = true
				break
			}
			cached, delta := s.cacheAndDiff(databaseID, procedureID, noProcedurePrefix, column, value.(int64))
			if !cached {
				seeded = true
			}
			deltas[column] = delta
		}

		// An uncached counter means this is the first scrape for the procedure, so there is
		// no prior value to diff against and the row only seeds the cache. A zero execution
		// delta means the procedure has not run since the last scrape.
		if parseFailed || seeded || deltas[colExecutionCount] == 0 {
			continue
		}

		candidates = append(candidates, procedureRow{row: row, deltas: deltas})
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].deltas[colTotalElapsedTime] > candidates[j].deltas[colTotalElapsedTime]
	})
	if len(candidates) > int(s.config.TopProcedureCollection.TopProcedureCount) {
		candidates = candidates[:s.config.TopProcedureCollection.TopProcedureCount]
	}

	var resources pcommon.Resource
	var resourcesAdded bool
	now := time.Now()
	timestamp := pcommon.NewTimestampFromTime(now)
	// Set even on a seeding scrape so the next run's delta window matches the interval.
	s.lastExecutionTimestamp = now

	for _, candidate := range candidates {
		row, deltas := candidate.row, candidate.deltas
		procedureID := row[colProcedureID]

		// min/max elapsed time are lifetime values from the DMV rather than deltas, so a
		// parse failure on them must not discard the row's delta counters.
		minElapsedTime, err := retrieveInt(row, colMinElapsedTime)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for procedure %s: %w", colMinElapsedTime, procedureID, err))
		}
		maxElapsedTime, err := retrieveInt(row, colMaxElapsedTime)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to parse %s for procedure %s: %w", colMaxElapsedTime, procedureID, err))
		}

		execCountDelta := deltas[colExecutionCount]
		totalWorkerTimeSec := float64(deltas[colTotalWorkerTime]) / 1_000_000
		totalElapsedTimeSec := float64(deltas[colTotalElapsedTime]) / 1_000_000

		if !resourcesAdded {
			resources = s.setupResourceBuilder(s.lb.NewResourceBuilder(), row).Emit()
			resourcesAdded = true
		}

		s.lb.RecordDbServerTopProcedureEvent(
			context.Background(),
			timestamp,
			dbSystemNameVal,
			row[colDatabaseName],
			procedureID,
			row[colProcedureName],
			row[colSchemaName],
			execCountDelta,
			totalWorkerTimeSec,
			totalElapsedTimeSec,
			deltas[colTotalLogReads],
			deltas[colTotalLogWrites],
			deltas[colTotalPhysReads],
			deltas[colTotalSpills],
			float64(maxElapsedTime.(int64))/1_000_000,
			float64(minElapsedTime.(int64))/1_000_000,
			row[colLastExecTime],
		)

		if s.config.Events.DbServerProcedureDefinition.Enabled {
			s.lb.RecordDbServerProcedureDefinitionEvent(
				context.Background(),
				timestamp,
				dbSystemNameVal,
				row[colDatabaseName],
				procedureID,
				row[colProcedureName],
				row[colDefinition],
			)
		}
	}

	if !resourcesAdded {
		resources = pcommon.NewResource()
	}
	return resources, errors.Join(partialErr, errors.Join(errs...))
}

func (s *sqlServerScraperHelper) recordDatabaseQueryTextAndPlan(ctx context.Context) (pcommon.Resource, error) {
	// Constants are the column names of the database status
	const (
		databaseName         = "database_name"
		executionCount       = "execution_count"
		lastExecutionTime    = "last_execution_time"
		planCreationTime     = "plan_creation_time"
		logicalReads         = "total_logical_reads"
		logicalWrites        = "total_logical_writes"
		physicalReads        = "total_physical_reads"
		queryHash            = "query_hash"
		queryPlan            = "query_plan"
		queryPlanHash        = "query_plan_hash"
		queryText            = "query_text"
		fullQueryText        = "full_query_text"
		statementStartOffset = "statement_start_offset"
		statementEndOffset   = "statement_end_offset"
		rowsReturned         = "total_rows"
		// the time returned from mssql is in microsecond
		totalElapsedTime = "total_elapsed_time"
		totalGrant       = "total_grant_kb"
		// the time returned from mssql is in microsecond
		totalWorkerTime = "total_worker_time"

		dbSystemNameVal = "microsoft.sql_server"

		// stored procedure columns
		storedProcedureID             = "procedure_id"
		storedProcedureName           = "procedure_name"
		storedProcedureExecutionCount = "procedure_execution_count"
	)

	resources := pcommon.NewResource()

	topQueryArgs := append([]any{
		sql.Named("lookbackTime", -int(s.config.EffectiveLookbackTime().Seconds())),
		sql.Named("maxSampleCount", s.config.TopQueryCollection.MaxQuerySampleCount),
	}, fullQueryTextArgs(s.config.TopQueryCollection.CollectFullQueryText)...)
	rows, err := s.client.QueryRows(
		ctx,
		append(topQueryArgs, s.databaseFilter.args()...)...,
	)
	var partialErr error
	if err != nil {
		switch {
		case scrapererror.IsPartialScrapeError(err):
			// The rows read before the deadline are exported, and the error marks the set as partial.
			partialErr = err
		case !errors.Is(err, sqlquery.ErrNullValueWarning):
			// A failed run still paces the next one, so it is not retried on every tick.
			s.lastExecutionTimestamp = time.Now()
			return resources, fmt.Errorf("sqlServerScraperHelper failed getting rows: %w", err)
		default:
			s.logger.Warn("problems encountered getting log rows", zap.Error(err))
		}
	}
	var errs []error

	totalElapsedTimeDiffsMicrosecond := make([]int64, len(rows))

	for i, row := range rows {
		queryHashVal := hex.EncodeToString([]byte(row[queryHash]))
		queryPlanHashVal := hex.EncodeToString([]byte(row[queryPlanHash]))
		procID := row[storedProcedureID] // defaulted to '0' if not present

		elapsedTimeMicrosecond, err := strconv.ParseInt(row[totalElapsedTime], 10, 64)
		if err != nil {
			s.logger.Warn(fmt.Sprintf("sqlServerScraperHelper failed getting rows: %s", err))
			errs = append(errs, err)
		} else {
			// we're trying to get the queries that used the most time.
			// caching the total elapsed time (in microsecond) and compare in the next scrape.
			if cached, diff := s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, totalElapsedTime, elapsedTimeMicrosecond); cached && diff > 0 {
				totalElapsedTimeDiffsMicrosecond[i] = diff
			}
		}
	}
	// sort the rows based on the totalElapsedTimeDiffs in descending order,
	// only report first T(T=topQueryCount) rows.
	rows = sortRows(rows, totalElapsedTimeDiffsMicrosecond, s.config.TopQueryCollection.TopQueryCount)

	// sort the totalElapsedTimeDiffs in descending order as well
	sort.Slice(totalElapsedTimeDiffsMicrosecond, func(i, j int) bool { return totalElapsedTimeDiffsMicrosecond[i] > totalElapsedTimeDiffsMicrosecond[j] })

	resourcesAdded := false
	now := time.Now()
	timestamp := pcommon.NewTimestampFromTime(now)
	s.lastExecutionTimestamp = now
	for i, row := range rows {
		// reporting human-readable query hash and query hash plan
		queryHashVal := hex.EncodeToString([]byte(row[queryHash]))
		queryPlanHashVal := hex.EncodeToString([]byte(row[queryPlanHash]))
		procID := row[storedProcedureID]

		trimmedQueryText := strings.TrimSpace(row[queryText])
		if trimmedQueryText == "" || strings.HasPrefix(trimmedQueryText, "--") {
			s.logger.Debug(fmt.Sprintf("skipping empty or comment-only SQL statement: %v", row[queryText]))
			continue
		}

		queryTextVal := s.retrieveValue(row, queryText, &errs, func(row sqlquery.StringMap, columnName string) (any, error) {
			statement := row[columnName]
			obfuscated, err := s.obfuscator.obfuscateSQLString(statement)
			if err != nil {
				s.logger.Error(fmt.Sprintf("failed to obfuscate SQL statement, skipping event: %v, error: %v", statement, err))
				return "", nil
			}

			return obfuscated, nil
		})

		if queryTextVal.(string) == "" {
			continue
		}

		databaseNameVal := row[databaseName]

		var fullQueryTextVal, dbSQLCommentsVal, nrServiceGUIDVal string
		if s.config.TopQueryCollection.CollectFullQueryText {
			rawFullText := row[fullQueryText]
			if rawFullText != "" {
				stmtStartOff, _ := strconv.Atoi(row[statementStartOffset])
				stmtEndOff, _ := strconv.Atoi(row[statementEndOffset])
				commentText := commentSourceText(rawFullText, row[colFullQueryTextHead], stmtStartOff)
				dbSQLCommentsVal = sqlcomments.ExtractAndFilterComments(commentText, s.config.TopQueryCollection.AllowedCommentKeys)
				nrServiceGUIDVal = sqlcomments.ExtractValueForKey(dbSQLCommentsVal, "nr_service_guid")
				obfuscated, err := s.obfuscator.obfuscateFullSQLString(rawFullText, stmtStartOff, stmtEndOff)
				if err != nil {
					s.logger.Error(fmt.Sprintf("failed to obfuscate full SQL text: %v", err))
				} else {
					fullQueryTextVal = obfuscated
				}
			}
		}
		// db.query.text.normalized.hash is built from the statement text only, so every record gets one whether or
		// not collect_full_query_text is on. The full text above is used for db.query.full_text and the comment
		// tags, never for the hash.
		dbQueryTextNormalizedHashVal := s.statementTextHash(row[queryText])

		var cached bool

		executionCountVal := s.retrieveValue(row, executionCount, &errs, retrieveInt)
		cached, executionCountVal = s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, executionCount, executionCountVal.(int64))
		if !cached {
			executionCountVal = int64(0)
		}

		logicalReadsVal := s.retrieveValue(row, logicalReads, &errs, retrieveInt)
		cached, logicalReadsVal = s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, logicalReads, logicalReadsVal.(int64))
		if !cached {
			logicalReadsVal = int64(0)
		}

		logicalWritesVal := s.retrieveValue(row, logicalWrites, &errs, retrieveInt)
		cached, logicalWritesVal = s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, logicalWrites, logicalWritesVal.(int64))
		if !cached {
			logicalWritesVal = int64(0)
		}

		physicalReadsVal := s.retrieveValue(row, physicalReads, &errs, retrieveInt)
		cached, physicalReadsVal = s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, physicalReads, physicalReadsVal.(int64))
		if !cached {
			physicalReadsVal = int64(0)
		}

		queryPlanVal := s.retrieveValue(row, queryPlan, &errs, func(row sqlquery.StringMap, columnName string) (any, error) {
			return s.obfuscator.obfuscateXMLPlan(row[columnName], s.logger, queryPlanHashVal)
		})

		rowsReturnedVal := s.retrieveValue(row, rowsReturned, &errs, retrieveInt)
		cached, rowsReturnedVal = s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, rowsReturned, rowsReturnedVal.(int64))
		if !cached {
			rowsReturnedVal = int64(0)
		}

		totalGrantVal := s.retrieveValue(row, totalGrant, &errs, retrieveInt)
		cached, totalGrantVal = s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, totalGrant, totalGrantVal.(int64))
		if !cached {
			totalGrantVal = int64(0)
		}

		totalWorkerTimeVal := s.retrieveValue(row, totalWorkerTime, &errs, retrieveInt)
		cached, totalWorkerTimeVal = s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, totalWorkerTime, totalWorkerTimeVal.(int64))
		totalWorkerTimeInSecVal := float64(0)
		if cached {
			totalWorkerTimeInSecVal = float64(totalWorkerTimeVal.(int64)) / 1_000_000
		}

		procExecCountVal := s.retrieveValue(row, storedProcedureExecutionCount, &errs, retrieveInt)
		cached, procExecCountVal = s.cacheAndDiff(queryHashVal, queryPlanHashVal, procID, storedProcedureExecutionCount, procExecCountVal.(int64))
		if !cached {
			procExecCountVal = int64(0)
		}

		lastExecutionTimeVal := row[lastExecutionTime]
		planCreationTimeVal := row[planCreationTime]

		totalElapsedTimeVal := float64(totalElapsedTimeDiffsMicrosecond[i]) / 1_000_000
		if count, ok := executionCountVal.(int64); !ok || count == 0 || totalElapsedTimeVal == 0 {
			continue
		}

		// Guard: formatting the row (incl. full query text) is costly even when debug is disabled.
		if s.logger.Core().Enabled(zap.DebugLevel) {
			s.logger.Debug(fmt.Sprintf("QueryHash: %v, PlanHash: %v, DataRow: %v", queryHashVal, queryPlanHashVal, row))
		}

		if !resourcesAdded {
			resources = s.setupResourceBuilder(s.lb.NewResourceBuilder(), row).Emit()
			resourcesAdded = true
		}
		s.lb.RecordDbServerTopQueryEvent(
			context.Background(),
			timestamp,
			totalWorkerTimeInSecVal,
			queryTextVal.(string),
			databaseNameVal,
			executionCountVal.(int64),
			logicalReadsVal.(int64),
			logicalWritesVal.(int64),
			physicalReadsVal.(int64),
			queryHashVal,
			queryPlanVal.(string),
			queryPlanHashVal,
			rowsReturnedVal.(int64),
			totalElapsedTimeVal,
			totalGrantVal.(int64),
			dbSystemNameVal,
			procExecCountVal.(int64),
			row[storedProcedureID],
			row[storedProcedureName],
			lastExecutionTimeVal,
			planCreationTimeVal,
			fullQueryTextVal,
			nrServiceGUIDVal,
			dbQueryTextNormalizedHashVal,
		)
		s.lb.RecordDbServerQueryPlanEvent(
			context.Background(),
			timestamp,
			databaseNameVal,
			dbSystemNameVal,
			queryHashVal,
			queryPlanVal.(string),
			queryPlanHashVal,
		)
	}
	return resources, errors.Join(partialErr, errors.Join(errs...))
}

func (s *sqlServerScraperHelper) retrieveValue(
	row sqlquery.StringMap,
	column string,
	errs *[]error,
	valueRetriever func(sqlquery.StringMap, string) (any, error),
) any {
	value, err := valueRetriever(row, column)
	if err != nil {
		s.logger.Error(fmt.Sprintf("sqlServerScraperHelper failed parsing %s. original value: %s, err: %s", column, row[column], err))
		*errs = append(*errs, err)
	}

	return value
}

// cacheAndDiff store row(in int) with query hash and query plan hash variables
// (1) returns true if the key is cached before
// (2) returns positive value if the value is larger than the cached value
func (s *sqlServerScraperHelper) cacheAndDiff(queryHash, queryPlanHash, procedureID, column string, val int64) (bool, int64) {
	if val < 0 {
		return false, 0
	}

	key := queryHash + "-" + queryPlanHash + "-" + column
	if procedureID != "0" { // procedureID is '0' when not a stored procedure
		key = procedureID + "-" + key
	}
	cached, ok := s.cache.Get(key)
	s.cache.Add(key, val)
	if !ok {
		return false, val
	}

	if val > cached {
		return true, val - cached
	}
	return true, 0
}

// sortRows sorts the rows based on the `values` slice in descending order and return the first M(M=maximum) rows
// Input: (row: [row1, row2, row3], values: [100, 10, 1000], maximum: 2
// Expected Output: (row: [row3, row1]
func sortRows(rows []sqlquery.StringMap, values []int64, maximum uint) []sqlquery.StringMap {
	results := make([]sqlquery.StringMap, 0)

	if len(rows) == 0 ||
		len(values) == 0 ||
		len(rows) != len(values) ||
		maximum <= 0 {
		return []sqlquery.StringMap{}
	}
	pq := make(priorityqueue.PriorityQueue[sqlquery.StringMap, int64], len(rows))
	for i, row := range rows {
		value := values[i]
		pq[i] = &priorityqueue.QueueItem[sqlquery.StringMap, int64]{
			Value:    row,
			Priority: value,
			Index:    i,
		}
	}
	heap.Init(&pq)

	for pq.Len() > 0 && len(results) < int(maximum) {
		item := heap.Pop(&pq).(*priorityqueue.QueueItem[sqlquery.StringMap, int64])
		results = append(results, item.Value)
	}
	return results
}

// errorCategoryAttr maps a sys.dm_os_performance_counters "Errors/sec" instance
// name to the sqlserver.error.category attribute. Returns ok=false for instances
// that do not map to a known category.
func errorCategoryAttr(instance string) (category metadata.AttributeSqlserverErrorCategory, ok bool) {
	const (
		dbOfflineErrors      = "DB Offline Errors"
		infoErrors           = "Info Errors"
		killConnectionErrors = "Kill Connection Errors"
		userErrors           = "User Errors"
	)
	switch instance {
	case dbOfflineErrors:
		return metadata.AttributeSqlserverErrorCategoryDbOffline, true
	case infoErrors:
		return metadata.AttributeSqlserverErrorCategoryInfo, true
	case killConnectionErrors:
		return metadata.AttributeSqlserverErrorCategoryKillConnection, true
	case userErrors:
		return metadata.AttributeSqlserverErrorCategoryUser, true
	default:
		return 0, false
	}
}

func retrieveInt(row sqlquery.StringMap, columnName string) (any, error) {
	var err error
	var result int64
	if row[columnName] != "" {
		result, err = strconv.ParseInt(row[columnName], 10, 64)
		if err != nil {
			// SQL Server stores large integers in scientific e notation
			// (eg 123456 is stored as 1.23456e+5)
			// This value cannot be parsed by strconv.ParseInt, but is successfully
			// parsed by strconv.ParseFloat. The goal is here to convert to int
			// even if the stored value is in scientific e notation.
			var resultFloat float64
			resultFloat, err = strconv.ParseFloat(row[columnName], 64)
			if err == nil {
				result = int64(resultFloat)
			}
		}
	} else {
		err = fmt.Errorf("no value found for column %s", columnName)
	}
	return result, err
}

func retrieveIntAndConvert(convert func(int64) any) func(row sqlquery.StringMap, columnName string) (any, error) {
	return func(row sqlquery.StringMap, columnName string) (any, error) {
		result, err := retrieveInt(row, columnName)
		// need to convert even if it failed
		return convert(result.(int64)), err
	}
}

func retrieveFloat(row sqlquery.StringMap, columnName string) (any, error) {
	var err error
	var result float64
	if row[columnName] != "" {
		result, err = strconv.ParseFloat(row[columnName], 64)
	} else {
		err = fmt.Errorf("no value found for column %s", columnName)
	}
	return result, err
}

func (s *sqlServerScraperHelper) recordDatabaseSampleQuery(ctx context.Context) (pcommon.Resource, error) {
	const blockingSessionID = "blocking_session_id"
	const blockingStartTime = "blocking_start_time"
	const clientAddress = "client_address"
	const clientAppName = "client_app_name"
	const clientPort = "client_port"
	const command = "command"
	const contextInfo = "context_info"
	const cpuTimeMillisecond = "cpu_time"
	const dbName = "db_name"
	const deadlockPriority = "deadlock_priority"
	const estimatedCompletionTimeMillisecond = "estimated_completion_time"
	const hostName = "host_name"
	const lockTimeoutMillisecond = "lock_timeout"
	const logicalReads = "logical_reads"
	const openTransactionCount = "open_transaction_count"
	const percentComplete = "percent_complete"
	const queryHash = "query_hash"
	const queryPlanHash = "query_plan_hash"
	const queryStart = "query_start"
	const reads = "reads"
	const requestStatus = "request_status"
	const rowCount = "row_count"
	const sessionDurationSecond = "session_duration"
	const sessionID = "session_id"
	const sessionStartTime = "session_start_time"
	const sessionStatus = "session_status"
	const statementText = "statement_text"
	const fullQueryTextCol = "full_query_text"
	const stmtStartOffsetCol = "statement_start_offset"
	const stmtEndOffsetCol = "statement_end_offset"
	const totalElapsedTimeMillisecond = "total_elapsed_time"
	const transactionID = "transaction_id"
	const transactionIsolationLevel = "transaction_isolation_level"
	const username = "username"
	const waitResource = "wait_resource"
	const waitStartTime = "wait_start_time"
	const waitTimeMillisecond = "wait_time"
	const waitType = "wait_type"
	const writes = "writes"
	// stored procedure columns
	const storedProcedureID = "procedure_id"
	const storedProcedureName = "procedure_name"

	querySampleArgs := append(
		[]any{sql.Named("top", s.config.QuerySample.MaxRowsPerQuery)},
		fullQueryTextArgs(s.config.QuerySample.CollectFullQueryText)...,
	)
	rows, err := s.client.QueryRows(
		ctx,
		append(querySampleArgs, s.databaseFilter.args()...)...,
	)
	resources := pcommon.NewResource()
	var partialErr error
	if err != nil {
		switch {
		case scrapererror.IsPartialScrapeError(err):
			// The rows read before the deadline are exported, and the error marks the set as partial.
			partialErr = err
		case !errors.Is(err, sqlquery.ErrNullValueWarning):
			return resources, fmt.Errorf("sqlServerScraperHelper failed getting log rows: %w", err)
		default:
			// in case the sql returned rows contains null value, we just log a warning and continue
			s.logger.Warn("problems encountered getting log rows", zap.Error(err))
		}
	}

	activeSessionIDs := make(map[int64]struct{})
	blockingSessionIDs := make(map[int64]struct{})
	for _, row := range rows {
		sessionVal, parseErr := retrieveInt(row, sessionID)
		if parseErr == nil {
			activeSessionIDs[sessionVal.(int64)] = struct{}{}
		}

		blockingVal, parseErr := retrieveInt(row, blockingSessionID)
		if parseErr == nil && blockingVal.(int64) > 0 {
			blockingSessionIDs[blockingVal.(int64)] = struct{}{}
		}
	}

	missingBlockingSessionIDs := make(map[int64]struct{})
	for blockerSessionID := range blockingSessionIDs {
		if _, ok := activeSessionIDs[blockerSessionID]; !ok {
			missingBlockingSessionIDs[blockerSessionID] = struct{}{}
		}
	}

	if len(missingBlockingSessionIDs) > 0 && s.db != nil {
		idleBlockingQuery := fmt.Sprintf(
			getSQLServerIdleBlockingSessionsQuery(),
			formatSQLServerSessionIDsParam(missingBlockingSessionIDs),
		)
		idleBlockingClient := s.clientProviderFunc(
			sqlquery.DbWrapper{Db: s.db},
			idleBlockingQuery,
			s.logger,
			s.telemetry,
		)

		idleRows, idleErr := idleBlockingClient.QueryRows(
			ctx,
			sql.Named("top", s.config.QuerySample.MaxRowsPerQuery),
		)
		if idleErr != nil {
			s.logger.Warn("problems encountered getting idle blocker log rows", zap.Error(idleErr))
		}
		if idleErr == nil || errors.Is(idleErr, sqlquery.ErrNullValueWarning) {
			for _, idleRow := range idleRows {
				idleSessionVal, parseErr := retrieveInt(idleRow, sessionID)
				if parseErr == nil {
					if _, ok := missingBlockingSessionIDs[idleSessionVal.(int64)]; ok {
						rows = append(rows, idleRow)
					}
				} else {
					s.logger.Debug("failed to parse idle blocker session id", zap.String("column", sessionID), zap.String("value", idleRow[sessionID]), zap.Error(parseErr))
				}
			}
		}
	}

	var errs []error

	resourcesAdded := false
	propagator := propagation.TraceContext{}
	timestamp := pcommon.NewTimestampFromTime(time.Now())
	dbSystemNameVal := "microsoft.sql_server"

	for _, row := range rows {
		queryHashVal := hex.EncodeToString([]byte(row[queryHash]))
		if queryHashVal == "0000000000000000" {
			continue
		}
		trimmedStatementText := strings.TrimSpace(row[statementText])
		if row[command] != "IDLE_BLOCKER" && (trimmedStatementText == "" || strings.HasPrefix(trimmedStatementText, "--")) {
			s.logger.Debug(fmt.Sprintf("skipping empty or comment-only SQL statement: %v", row[statementText]))
			continue
		}
		queryPlanHashVal := hex.EncodeToString([]byte(row[queryPlanHash]))

		clientPortVal := s.retrieveValue(row, clientPort, &errs, retrieveInt).(int64)
		dbNamespaceVal := row[dbName]
		queryTextVal := s.retrieveValue(row, statementText, &errs, func(row sqlquery.StringMap, columnName string) (any, error) {
			statement := row[columnName]
			obfuscated, err := s.obfuscator.obfuscateSQLString(statement)
			if err != nil {
				s.logger.Error(fmt.Sprintf("failed to obfuscate SQL statement, skipping event: %v, error: %v", statement, err))
				return "", nil
			}
			return obfuscated, nil
		}).(string)

		if queryTextVal == "" && row[command] != "IDLE_BLOCKER" {
			continue
		}

		var fullQueryTextVal, dbSQLCommentsVal, nrServiceGUIDVal string
		if s.config.QuerySample.CollectFullQueryText {
			rawFullText := row[fullQueryTextCol]
			if rawFullText != "" {
				stmtStartOff, _ := strconv.Atoi(row[stmtStartOffsetCol])
				stmtEndOff, _ := strconv.Atoi(row[stmtEndOffsetCol])
				commentText := commentSourceText(rawFullText, row[colFullQueryTextHead], stmtStartOff)
				dbSQLCommentsVal = sqlcomments.ExtractAndFilterComments(commentText, s.config.QuerySample.AllowedCommentKeys)
				nrServiceGUIDVal = sqlcomments.ExtractValueForKey(dbSQLCommentsVal, "nr_service_guid")
				obfuscated, err := s.obfuscator.obfuscateFullSQLString(rawFullText, stmtStartOff, stmtEndOff)
				if err != nil {
					s.logger.Error(fmt.Sprintf("failed to obfuscate full SQL text: %v", err))
				} else {
					fullQueryTextVal = obfuscated
				}
			}
		}
		// db.query.text.normalized.hash is built from the statement text only, so every record gets one whether or
		// not collect_full_query_text is on. The full text above is used for db.query.full_text and the comment
		// tags, never for the hash.
		dbQueryTextNormalizedHashVal := s.statementTextHash(row[statementText])

		networkPeerAddressVal := row[clientAddress]
		networkPeerPortVal := s.retrieveValue(row, clientPort, &errs, retrieveInt).(int64)
		blockSessionIDVal := s.retrieveValue(row, blockingSessionID, &errs, retrieveInt).(int64)
		commandVal := row[command]
		cpuTimeSecondVal := s.retrieveValue(row, cpuTimeMillisecond, &errs, retrieveIntAndConvert(func(i int64) any {
			return float64(i) / 1000.0
		})).(float64)
		deadlockPriorityVal := s.retrieveValue(row, deadlockPriority, &errs, retrieveInt).(int64)
		estimatedCompletionTimeSecondVal := s.retrieveValue(row, estimatedCompletionTimeMillisecond, &errs, retrieveIntAndConvert(func(i int64) any {
			return float64(i) / 1000.0
		})).(float64)
		lockTimeoutSecondVal := s.retrieveValue(row, lockTimeoutMillisecond, &errs, retrieveIntAndConvert(func(i int64) any {
			return float64(i) / 1000.0
		})).(float64)
		logicalReadsVal := s.retrieveValue(row, logicalReads, &errs, retrieveInt).(int64)
		openTransactionCountVal := s.retrieveValue(row, openTransactionCount, &errs, retrieveInt).(int64)
		percentCompleteVal := s.retrieveValue(row, percentComplete, &errs, retrieveFloat).(float64)
		queryStartVal := row[queryStart]
		readsVal := s.retrieveValue(row, reads, &errs, retrieveInt).(int64)
		requestStatusVal := row[requestStatus]
		rowCountVal := s.retrieveValue(row, rowCount, &errs, retrieveInt).(int64)
		sessionIDVal := s.retrieveValue(row, sessionID, &errs, retrieveInt).(int64)
		sessionStatusVal := row[sessionStatus]
		sessionDurationSecondVal := s.retrieveValue(row, sessionDurationSecond, &errs, retrieveIntAndConvert(func(i int64) any {
			return float64(i)
		})).(float64)
		totalElapsedTimeSecondVal := s.retrieveValue(row, totalElapsedTimeMillisecond, &errs, retrieveIntAndConvert(func(i int64) any {
			return float64(i) / 1000.0
		})).(float64)
		transactionIDVal := s.retrieveValue(row, transactionID, &errs, retrieveInt).(int64)
		transactionIsolationLevelVal := s.retrieveValue(row, transactionIsolationLevel, &errs, retrieveInt).(int64)
		usernameVal := row[username]
		waitResourceVal := row[waitResource]
		waitTimeMillisecondVal := s.retrieveValue(row, waitTimeMillisecond, &errs, retrieveInt).(int64)
		waitTimeSecondVal := float64(waitTimeMillisecondVal) / 1000.0
		resourceTypeVal, resourceIDVal := parseWaitResource(waitResourceVal)
		blockingStartTimeVal := row[blockingStartTime]
		waitStartTimeVal := row[waitStartTime]
		clientAppNameVal := row[clientAppName]
		sessionStartTimeVal := row[sessionStartTime]
		waitTypeVal := row[waitType]
		writesVal := s.retrieveValue(row, writes, &errs, retrieveInt).(int64)

		contextFromQuery := propagator.Extract(context.Background(), propagation.MapCarrier{
			"traceparent": row[contextInfo],
		})

		spanContext := trace.SpanContextFromContext(contextFromQuery)
		contextInfoVal := ""

		if !spanContext.IsValid() {
			contextInfoVal = hex.EncodeToString([]byte(row[contextInfo]))
		}

		// client.address: use host_name if it has value, if not, use client_net_address.
		// this value may not be accurate if
		// - there is proxy in the middle of sql client and sql server. Or
		// - host_name value is empty or not accurate.
		var clientAddressVal string
		if row[hostName] != "" {
			clientAddressVal = row[hostName]
		} else {
			clientAddressVal = row[clientAddress]
		}
		if s.logger.Level() == zap.DebugLevel && row[storedProcedureID] != "0" {
			s.logger.Debug("Stored proc data", zap.String("id", row[storedProcedureID]), zap.String("name", row[storedProcedureName]))
		}
		s.lb.RecordDbServerQuerySampleEvent(
			contextFromQuery,
			timestamp, clientAddressVal, clientPortVal,
			dbNamespaceVal, queryTextVal, dbSystemNameVal,
			networkPeerAddressVal, networkPeerPortVal,
			blockSessionIDVal, blockingStartTimeVal, clientAppNameVal, contextInfoVal,
			commandVal, cpuTimeSecondVal,
			deadlockPriorityVal, estimatedCompletionTimeSecondVal,
			lockTimeoutSecondVal, logicalReadsVal,
			openTransactionCountVal, percentCompleteVal, queryHashVal, queryPlanHashVal,
			queryStartVal, readsVal,
			requestStatusVal, resourceIDVal, resourceTypeVal, rowCountVal,
			sessionDurationSecondVal, sessionStartTimeVal, sessionIDVal, sessionStatusVal,
			totalElapsedTimeSecondVal, transactionIDVal, transactionIsolationLevelVal,
			waitResourceVal, waitStartTimeVal, waitTimeSecondVal, waitTypeVal, writesVal, usernameVal,
			row[storedProcedureID], row[storedProcedureName],
			fullQueryTextVal,
			nrServiceGUIDVal, dbQueryTextNormalizedHashVal,
		)

		if !resourcesAdded {
			resources = s.setupResourceBuilder(s.lb.NewResourceBuilder(), row).Emit()
			resourcesAdded = true
		}
	}
	return resources, errors.Join(partialErr, errors.Join(errs...))
}

// statementTextHash returns db.query.text.normalized.hash for one statement, as an MD5 string.
//
// Steps:
//  1. Obfuscate the raw statement with the same settings as the full query text. This replaces literals with
//     placeholders and replaces any comment with "?". It does not use the db.query.text obfuscation, because that
//     strips aliases (AS x) and APM keeps them, so the hashes would differ for every query with an alias.
//  2. Normalize and hash the result (normalizedQueryTextHash). That step uppercases, removes whitespace, drops
//     every "?" and takes the MD5, so a leading comment such as an APM tag does not change the hash.
//
// The statement is the SUBSTRING of the batch between the statement offsets, so a statement that is one of
// several in a batch is hashed on its own. APM hashes the whole SQL string it sent, so such a statement can
// differ from APM. It returns an empty string when the statement is empty or cannot be obfuscated (the failure
// is logged).
func (s *sqlServerScraperHelper) statementTextHash(rawStatement string) string {
	if strings.TrimSpace(rawStatement) == "" {
		return ""
	}
	obfuscated, err := s.obfuscator.obfuscateFullSQLString(rawStatement, 0, 0)
	if err != nil {
		s.logger.Warn("failed to obfuscate SQL statement for the normalized hash", zap.Error(err))
		return ""
	}
	return normalizedQueryTextHash(obfuscated)
}

// normalizedQueryTextHash returns the MD5 hash of the normalized, already obfuscated SQL text.
// It returns an empty string when the text is empty or normalizes to nothing.
func normalizedQueryTextHash(obfuscatedSQL string) string {
	if obfuscatedSQL == "" {
		return ""
	}
	_, hash := sqlnormalizer.NormalizeSQLAndHash(obfuscatedSQL)
	return hash
}
