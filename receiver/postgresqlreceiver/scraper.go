// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver"

import (
	"container/heap"
	"context"
	"crypto/fips140"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/priorityqueue"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

const (
	readmeURL                 = "https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/v0.88.0/receiver/postgresqlreceiver/README.md"
	defaultPostgreSQLDatabase = "postgres"

	defaultServiceName  = "unknown_service:postgresql"
	versionQueryTimeout = 5 * time.Second
)

// otelNamespaceUUID is the official OTel namespace UUID for deterministic UUID v5 generation,
// as recommended by the semantic conventions for service.instance.id.
// See: https://opentelemetry.io/docs/specs/semconv/registry/attributes/service/
var otelNamespaceUUID = uuid.MustParse("4d63009a-8d0f-11ee-aad7-4c796ed8e320")

// newServiceInstanceID derives the UUID v5 service.instance.id from the seed.
func newServiceInstanceID(seed string) string {
	// UUID v5 is defined over SHA-1, which FIPS 140-3 does not approve for new uses.
	// The hash only derives a stable identifier and is not a security function, so it
	// runs outside strict enforcement (GODEBUG=fips140=only) instead of panicking there.
	var id uuid.UUID
	fips140.WithoutEnforcement(func() {
		id = uuid.NewSHA1(otelNamespaceUUID, []byte(seed))
	})
	return id.String()
}

type postgreSQLScraper struct {
	logger        *zap.Logger
	config        *Config
	clientFactory postgreSQLClientFactory
	mb            *metadata.MetricsBuilder
	lb            *metadata.LogsBuilder
	// excludedDatabases and excludes are the canonical exclusion config, built
	// together at construction: the slice feeds the collection-query templates,
	// the filter answers membership checks. Read these, not config.ExcludeDatabases.
	excludedDatabases []string
	excludes          databaseFilter
	cache             *lru.Cache[string, statementSnapshot]
	// includes matches config.Databases entries; see metricDatabases and isIncluded.
	includes databaseFilter
	// if enabled, uses a separated attribute for the schema
	separateSchemaAttr     bool
	useOTelSemconv         bool
	queryPlanCache         *expirable.LRU[string, string]
	explainFunctionCache   *lru.Cache[string, explainSetupState]
	newestQueryTimestamp   float64
	serviceInstanceID      string
	serverEndpoint         serverEndpoint
	lastExecutionTimestamp time.Time
	dbVersion              string
	// backendGrouping follows the attributes enabled on postgresql.backends.
	backendGrouping backendGrouping
}

type errsMux struct {
	sync.RWMutex
	errs scrapererror.ScrapeErrors
}

func (e *errsMux) add(err error) {
	e.Lock()
	defer e.Unlock()
	e.errs.Add(err)
}

func (e *errsMux) addPartial(err error) {
	e.Lock()
	defer e.Unlock()
	e.errs.AddPartial(1, err)
}

func (e *errsMux) combine() error {
	e.Lock()
	defer e.Unlock()
	return e.errs.Combine()
}

func newPostgreSQLScraper(
	settings receiver.Settings,
	config *Config,
	clientFactory postgreSQLClientFactory,
	cache *lru.Cache[string, statementSnapshot],
	queryPlanCache *expirable.LRU[string, string],
) (*postgreSQLScraper, error) {
	excludedDatabases := config.ExcludeDatabases
	separateSchemaAttr := metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate.IsEnabled()
	useOTelSemconv := metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate.IsEnabled()

	if separateSchemaAttr && useOTelSemconv {
		return nil, fmt.Errorf("feature gates %s and %s are mutually exclusive and cannot both be enabled",
			metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate.ID(),
			metadata.ReceiverPostgresqlUseOTelSemconvFeatureGate.ID())
	}

	if !separateSchemaAttr && !useOTelSemconv {
		settings.Logger.Warn(
			fmt.Sprintf("Feature gate %s is not enabled. Please see the README for more information: %s", metadata.ReceiverPostgresqlSeparateSchemaAttrFeatureGate.ID(), readmeURL),
		)
	}
	var serviceInstanceID string
	if useOTelSemconv {
		serviceInstanceID = newServiceInstanceID(resolveServiceInstanceSeed(config, settings.Logger))
	} else {
		serviceInstanceID = getInstanceID(config.AddrConfig.Endpoint, settings.Logger)
	}
	endpoint := newServerEndpoint(config, settings.Logger)
	mbConfig := metricsBuilderConfigForFeatureGate(config.MetricsBuilderConfig, useOTelSemconv)
	explainFunctionCache, _ := lru.New[string, explainSetupState](max(1, config.TopQueryCollection.QueryPlanCacheSize))
	return &postgreSQLScraper{
		logger:               settings.Logger,
		config:               config,
		clientFactory:        clientFactory,
		mb:                   metadata.NewMetricsBuilder(mbConfig, settings),
		lb:                   metadata.NewLogsBuilder(config.LogsBuilderConfig, settings),
		excludedDatabases:    excludedDatabases,
		excludes:             newDatabaseFilter(excludedDatabases),
		includes:             newDatabaseFilter(config.Databases),
		cache:                cache,
		queryPlanCache:       queryPlanCache,
		explainFunctionCache: explainFunctionCache,
		separateSchemaAttr:   separateSchemaAttr,
		serviceInstanceID:    serviceInstanceID,
		serverEndpoint:       endpoint,
		useOTelSemconv:       useOTelSemconv,
		backendGrouping:      backendGroupingFor(mbConfig.Metrics.PostgresqlBackends.EnabledAttributes),
	}, nil
}

var semconvModeMetricAttributeNames = [...]string{
	string(conventions.DBNamespaceKey),
	string(conventions.DBCollectionNameKey),
	string(metadata.PostgresqlIndexScansMetricAttributeKeyPostgresqlIndexName),
}

// isExcluded reports whether the database matches an exclude_databases entry.
func (p *postgreSQLScraper) isExcluded(database string) bool {
	return p.excludes.matches(database)
}

// isIncluded reports whether the database matches a databases entry, or
// databases is empty.
func (p *postgreSQLScraper) isIncluded(database string) bool {
	return len(p.config.Databases) == 0 || p.includes.matches(database)
}

// metricDatabases resolves the databases to collect metrics for. Without
// wildcards in databases the configured names are used as given; patterns are
// matched against the listed databases, and literal names are kept as given
// alongside them.
func (p *postgreSQLScraper) metricDatabases(ctx context.Context, listClient client) ([]string, error) {
	databases := p.config.Databases
	if len(databases) == 0 || p.includes.hasPatterns() {
		dbList, err := listClient.listDatabases(ctx)
		if err != nil {
			return nil, err
		}
		if len(databases) == 0 {
			databases = dbList
		} else {
			literals, _ := splitDatabasePatterns(databases)
			databases = literals
			for _, db := range dbList {
				if p.includes.matchesPattern(db) && !slices.Contains(literals, db) {
					databases = append(databases, db)
				}
			}
		}
	}
	var filteredDatabases []string
	for _, db := range databases {
		if !p.isExcluded(db) {
			filteredDatabases = append(filteredDatabases, db)
		}
	}
	return filteredDatabases, nil
}

func metricsBuilderConfigForFeatureGate(config metadata.MetricsBuilderConfig, useOTelSemconv bool) metadata.MetricsBuilderConfig {
	if useOTelSemconv {
		return config
	}

	metrics := &config.Metrics
	metrics.PostgresqlBackends.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlBackends.EnabledAttributes)
	metrics.PostgresqlBlksHit.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlBlksHit.EnabledAttributes)
	metrics.PostgresqlBlksRead.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlBlksRead.EnabledAttributes)
	metrics.PostgresqlBlocksRead.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlBlocksRead.EnabledAttributes)
	metrics.PostgresqlCommits.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlCommits.EnabledAttributes)
	metrics.PostgresqlDatabaseLocks.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlDatabaseLocks.EnabledAttributes)
	metrics.PostgresqlDbSize.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlDbSize.EnabledAttributes)
	metrics.PostgresqlDeadlocks.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlDeadlocks.EnabledAttributes)
	metrics.PostgresqlFunctionCalls.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlFunctionCalls.EnabledAttributes)
	metrics.PostgresqlIndexScans.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlIndexScans.EnabledAttributes)
	metrics.PostgresqlIndexSize.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlIndexSize.EnabledAttributes)
	metrics.PostgresqlOperations.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlOperations.EnabledAttributes)
	metrics.PostgresqlQueryConflicts.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlQueryConflicts.EnabledAttributes)
	metrics.PostgresqlRollbacks.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlRollbacks.EnabledAttributes)
	metrics.PostgresqlRows.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlRows.EnabledAttributes)
	metrics.PostgresqlSequentialScans.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlSequentialScans.EnabledAttributes)
	metrics.PostgresqlTableCount.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTableCount.EnabledAttributes)
	metrics.PostgresqlTableSize.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTableSize.EnabledAttributes)
	metrics.PostgresqlTableVacuumCount.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTableVacuumCount.EnabledAttributes)
	metrics.PostgresqlTempIo.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTempIo.EnabledAttributes)
	metrics.PostgresqlTempFiles.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTempFiles.EnabledAttributes)
	metrics.PostgresqlTupDeleted.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTupDeleted.EnabledAttributes)
	metrics.PostgresqlTupFetched.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTupFetched.EnabledAttributes)
	metrics.PostgresqlTupInserted.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTupInserted.EnabledAttributes)
	metrics.PostgresqlTupReturned.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTupReturned.EnabledAttributes)
	metrics.PostgresqlTupUpdated.EnabledAttributes = legacyMetricAttributes(metrics.PostgresqlTupUpdated.EnabledAttributes)

	return config
}

// backendGroupingFor returns the grouping that gives one row per postgresql.backends data point,
// so aggregation_strategy never merges rows.
func backendGroupingFor(attributes []metadata.PostgresqlBackendsMetricAttributeKey) backendGrouping {
	return backendGrouping{
		backendType:   slices.Contains(attributes, metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendType),
		state:         slices.Contains(attributes, metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendState),
		waitEventType: slices.Contains(attributes, metadata.PostgresqlBackendsMetricAttributeKeyPostgresqlBackendWaitEventType),
	}
}

func legacyMetricAttributes[T ~string](attributes []T) []T {
	filtered := slices.DeleteFunc(slices.Clone(attributes), func(attr T) bool {
		return slices.Contains(semconvModeMetricAttributeNames[:], string(attr))
	})
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

type dbRetrieval struct {
	sync.RWMutex
	backendStateMap  map[databaseName][]backendStateCount
	dbSizeMap        map[databaseName]int64
	dbStats          map[databaseName]databaseStats
	dbConflictStats  map[databaseName]databaseConflictStats
	sessionStats     map[databaseName]databaseSessionStats
	executionTimeMap map[databaseName]float64
}

// scrape scrapes the metric stats, transforms them and attributes them into a metric slices.
func (p *postgreSQLScraper) scrape(ctx context.Context) (pmetric.Metrics, error) {
	listClient, err := p.clientFactory.getClient(ctx, p.config.ConnectDatabase)
	if err != nil {
		p.logger.Error("Failed to initialize connection to configured connect_database", zap.String("connect_database", p.config.ConnectDatabase), zap.Error(err))
		return pmetric.NewMetrics(), err
	}
	defer listClient.Close()

	p.ensureDBVersion(ctx, listClient)

	databases, dbErr := p.metricDatabases(ctx, listClient)
	if dbErr != nil {
		p.logger.Error("Failed to request list of databases from configured connect_database", zap.String("connect_database", p.config.ConnectDatabase), zap.Error(dbErr))
		return pmetric.NewMetrics(), dbErr
	}

	now := pcommon.NewTimestampFromTime(time.Now())

	var errs errsMux
	r := &dbRetrieval{
		backendStateMap:  make(map[databaseName][]backendStateCount),
		dbSizeMap:        make(map[databaseName]int64),
		dbStats:          make(map[databaseName]databaseStats),
		dbConflictStats:  make(map[databaseName]databaseConflictStats),
		executionTimeMap: make(map[databaseName]float64),
	}
	// Without database names the queries would read every database, so a
	// pattern that matches none, or excludes that leave none, runs no query.
	if len(databases) > 0 {
		p.retrieveDBMetrics(ctx, listClient, databases, r, &errs)
	}

	for _, database := range databases {
		dbClient, dbErr := p.clientFactory.getClient(ctx, database)
		if dbErr != nil {
			errs.add(dbErr)
			p.logger.Error("Failed to initialize connection to postgres", zap.String("database", database), zap.Error(dbErr))
			continue
		}
		defer dbClient.Close()
		numTables := p.collectTables(ctx, now, dbClient, database, &errs)

		// Must run before recordDatabase, whose emit attaches these
		// data points to the per-database resource.
		p.collectDatabaseLocks(ctx, now, dbClient, database, &errs)
		p.recordDatabase(now, database, r, numTables)
		p.collectIndexes(ctx, now, dbClient, database, &errs)
		p.collectFunctions(ctx, now, dbClient, database, &errs)
		p.collectVectorStats(ctx, now, dbClient, database, &errs)
	}

	p.mb.RecordPostgresqlDatabaseCountDataPoint(now, int64(len(databases)))
	p.collectBGWriterStats(ctx, now, listClient, &errs)
	p.collectWalAge(ctx, now, listClient, &errs)
	p.collectArchiverStats(ctx, now, listClient, &errs)
	p.collectReplicationStats(ctx, now, listClient, &errs)
	p.collectMaxConnections(ctx, now, listClient, &errs)
	p.collectServerScopedLocks(ctx, now, listClient, &errs)

	if p.useOTelSemconv {
		rb := p.setupSemconvResourceBuilder(p.mb.NewResourceBuilder())
		return p.mb.Emit(metadata.WithResource(rb.Emit())), errs.combine()
	}
	rb := p.setupLegacyResourceBuilder(p.mb.NewResourceBuilder(), "", "", "", "")
	return p.mb.Emit(metadata.WithResource(rb.Emit())), errs.combine()
}

func (p *postgreSQLScraper) scrapeQuerySamples(ctx context.Context, maxRowsPerQuery int64) (plog.Logs, error) {
	dbClient, err := p.clientFactory.getClient(ctx, p.config.ConnectDatabase)
	if err != nil {
		p.logger.Error("Failed to initialize connection to configured connect_database", zap.String("connect_database", p.config.ConnectDatabase), zap.Error(err))
		return plog.NewLogs(), err
	}

	p.ensureDBVersion(ctx, dbClient)

	var errs errsMux

	p.collectQuerySamples(ctx, dbClient, maxRowsPerQuery, &errs, p.logger)

	defer dbClient.Close()

	rb := p.setupLogsResourceBuilder(p.lb.NewResourceBuilder())
	return p.lb.Emit(metadata.WithLogsResource(rb.Emit())), nil
}

func (p *postgreSQLScraper) scrapeTopQuery(ctx context.Context, maxRowsPerQuery, topNQuery, maxExplainEachInterval int64, collectionInterval time.Duration) (plog.Logs, error) {
	var errs errsMux
	currentCollectionTime := time.Now()

	if p.isCollectionDue(currentCollectionTime, collectionInterval) {
		p.collectTopQuery(ctx, p.clientFactory, maxRowsPerQuery, topNQuery, maxExplainEachInterval, &errs, p.logger, currentCollectionTime)
		p.lastExecutionTimestamp = currentCollectionTime
	}

	rb := p.setupLogsResourceBuilder(p.lb.NewResourceBuilder())
	logs := p.lb.Emit(metadata.WithLogsResource(rb.Emit()))

	if p.config.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled {
		removeQueryPlanFromTopQuery(logs)
	}

	return logs, nil
}

// removeQueryPlanFromTopQuery drops postgresql.query_plan from db.server.top_query records once
// db.server.query_plan carries it instead. mdatagen sets every declared attribute, so this has to
// run after recording rather than be skipped during it; the event name check keeps it off
// db.server.query_plan's own records, which share the scope.
func removeQueryPlanFromTopQuery(logs plog.Logs) {
	resourceLogs := logs.ResourceLogs()
	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			logRecords := scopeLogs.At(j).LogRecords()
			for k := 0; k < logRecords.Len(); k++ {
				if logRecord := logRecords.At(k); logRecord.EventName() == "db.server.top_query" {
					logRecord.Attributes().Remove(dbAttributePrefix + "query_plan")
				}
			}
		}
	}
}

func (p *postgreSQLScraper) isCollectionDue(collectionTime time.Time, interval time.Duration) bool {
	if p.lastExecutionTimestamp.IsZero() {
		// This is the first collection
		return true
	}

	if time.Duration(math.Ceil(collectionTime.Sub(p.lastExecutionTimestamp).Seconds()))*time.Second >= interval {
		return true
	}

	p.logger.Debug("Skipping the collection of top queries because collection interval has not yet elapsed." +
		"last collection time: " + p.lastExecutionTimestamp.String() + ", current collection time: " + collectionTime.String() +
		", collection interval: " + interval.String())
	return false
}

func attrString(atts map[string]any, key string) string {
	if v, ok := atts[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func attrInt64(atts map[string]any, key string) int64 {
	if v, ok := atts[key]; ok {
		if i, ok := v.(int64); ok {
			return i
		}
	}
	return 0
}

func attrFloat64(atts map[string]any, key string) float64 {
	if v, ok := atts[key]; ok {
		if f, ok := v.(float64); ok {
			return f
		}
	}
	return 0
}

func (p *postgreSQLScraper) collectQuerySamples(ctx context.Context, dbClient client, limit int64, mux *errsMux, logger *zap.Logger) {
	timestamp := pcommon.NewTimestampFromTime(time.Now())

	attributes, newestQueryTimestamp, err := dbClient.getQuerySamples(ctx, limit, p.newestQueryTimestamp, p.config.Databases, p.excludedDatabases, p.config.ExcludeUsers, logger)
	p.newestQueryTimestamp = newestQueryTimestamp
	if err != nil {
		mux.addPartial(err)
		return
	}
	for _, atts := range attributes {
		// Use a background context so query-sample logs are not automatically linked to the scrape context.
		logCtx := context.Background()
		if ctxFromQuery, ok := atts[querySampleTraceContextKey]; ok {
			if ctx, ok := ctxFromQuery.(context.Context); ok {
				logCtx = ctx
			}
		}
		p.lb.RecordDbServerQuerySampleEvent(
			logCtx,
			timestamp,
			metadata.AttributeDbSystemNamePostgresql,
			attrString(atts, string(conventions.DBNamespaceKey)),
			attrString(atts, string(conventions.DBQueryTextKey)),
			attrString(atts, string(conventions.UserNameKey)),
			attrString(atts, dbAttributePrefix+querySampleColumnState),
			attrInt64(atts, dbAttributePrefix+querySampleColumnPID),
			attrString(atts, dbAttributePrefix+querySampleColumnBackendStart),
			attrString(atts, dbAttributePrefix+querySampleColumnApplicationName),
			attrString(atts, dbAttributePrefix+querySampleColumnBackendType),
			attrString(atts, string(conventions.NetworkPeerAddressKey)),
			attrInt64(atts, string(conventions.NetworkPeerPortKey)),
			attrString(atts, dbAttributePrefix+querySampleColumnClientHostname),
			attrString(atts, dbAttributePrefix+querySampleColumnQueryStart),
			attrString(atts, dbAttributePrefix+querySampleColumnWaitEvent),
			attrString(atts, dbAttributePrefix+querySampleColumnWaitEventType),
			attrString(atts, dbAttributePrefix+querySampleColumnQueryID),
			attrFloat64(atts, postgresqlTotalExecTimeAttributeName),
			attrString(atts, dbAttributePrefix+querySampleColumnBlockingPIDs),
			attrString(atts, dbAttributePrefix+querySampleColumnBlockingStartTime),
			attrInt64(atts, dbAttributePrefix+querySampleColumnBlockingWaitDuration),
			attrString(atts, dbAttributePrefix+querySampleColumnBlockingLockMode),
			attrString(atts, dbAttributePrefix+querySampleColumnBlockingLockType),
			attrString(atts, dbAttributePrefix+querySampleColumnBlockingLockRelation),
			attrString(atts, dbAttributePrefix+querySampleColumnBlockingTxnStartTime),
		)
	}
}

func (p *postgreSQLScraper) collectTopQuery(ctx context.Context, clientFactory postgreSQLClientFactory, limit, topNQuery, maxExplainEachInterval int64, mux *errsMux, logger *zap.Logger, collectionTime time.Time) {
	timestamp := pcommon.NewTimestampFromTime(collectionTime)

	defaultDbClient, err := clientFactory.getClient(ctx, p.config.ConnectDatabase)
	if err != nil {
		logger.Error("failed to create db client for configured connect_database", zap.String("connect_database", p.config.ConnectDatabase), zap.Error(err))
		mux.addPartial(err)
		return
	}

	defer defaultDbClient.Close()

	p.ensureDBVersion(ctx, defaultDbClient)

	rows, statsReset, err := defaultDbClient.getTopQuery(ctx, limit, p.config.Databases, p.excludedDatabases, p.config.ExcludeUsers, logger)
	if err != nil {
		logger.Error("failed to get top query", zap.Error(err))
		mux.addPartial(err)
		return
	}

	convertToInt := func(f float64) any {
		return int64(f)
	}

	updatedOnly := map[string]func(float64) any{
		totalExecTimeColumnName:     nil,
		totalPlanTimeColumnName:     nil,
		rowsColumnName:              convertToInt,
		callsColumnName:             convertToInt,
		sharedBlksDirtiedColumnName: convertToInt,
		sharedBlksHitColumnName:     convertToInt,
		sharedBlksReadColumnName:    convertToInt,
		sharedBlksWrittenColumnName: convertToInt,
		tempBlksReadColumnName:      convertToInt,
		tempBlksWrittenColumnName:   convertToInt,
	}

	queries := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		// The template filters the databases server side; this guards the EXPLAIN
		// connection below in case a row slips through, before the row touches the cache.
		if database, _ := row[string(conventions.DBNamespaceKey)].(string); !p.isIncluded(database) || p.isExcluded(database) {
			continue
		}

		queryID := row[dbAttributePrefix+queryidColumnName]

		if queryID == nil {
			// this should not happen, but in case
			logger.Error("queryid is nil", zap.Any("atts", row))
			mux.addPartial(errors.New("queryid is nil"))
			continue
		}

		// A dropped database can leave stats in pg_stat_statements with a NULL
		// db.namespace; the template's WHERE/INNER JOIN filters these, but skip
		// defensively so a regression cannot re-trigger the type-assertion panic.
		if row[string(conventions.DBNamespaceKey)] == nil {
			logger.Debug("skipping top query row with nil db.namespace (database may have been dropped)")
			continue
		}

		// userid is oid NOT NULL in pg_stat_statements, so this should never be nil;
		// skip defensively rather than silently fall back to "" and collapse the
		// cache key, which depends on userid being unique per role.
		if row[dbAttributePrefix+"userid"] == nil {
			logger.Debug("skipping top query row with nil userid")
			continue
		}

		database, _ := row[string(conventions.DBNamespaceKey)].(string)
		userid, _ := row[dbAttributePrefix+"userid"].(string)
		// pg_stat_statements is keyed on (userid, dbid, queryid, toplevel). userid is
		// used here instead of rolname because rolname is empty once the role is
		// dropped, which would collide two different dropped roles onto one key.
		statementKey := database + "\x00" + userid + "\x00" + queryID.(string)
		cacheKey := statementKey
		if toplevel, ok := row[dbAttributePrefix+"toplevel"]; ok {
			cacheKey += "\x00" + toplevel.(string)
		}

		current := make(statementCounters, len(updatedOnly))
		for columnName := range updatedOnly {
			var valInAtts float64
			_val := row[dbAttributePrefix+columnName]
			if i, ok := _val.(int64); ok {
				valInAtts = float64(i)
			} else {
				valInAtts = _val.(float64)
			}
			current[columnName] = valInAtts
		}
		previous, _ := p.cache.Get(cacheKey)
		snapshot := statementSnapshot{counters: current, statsReset: statsReset}
		deltas := statementDelta(previous, snapshot)
		p.cache.Add(cacheKey, snapshot)
		merged, exists := queries[statementKey]
		if !exists {
			merged = row
			queries[statementKey] = merged
		}
		for columnName := range updatedOnly {
			value := deltas[columnName]
			if exists {
				value += merged[dbAttributePrefix+columnName].(float64)
			}
			merged[dbAttributePrefix+columnName] = value
		}
	}

	pq := make(priorityqueue.PriorityQueue[map[string]any, float64], 0, len(queries))
	for _, row := range queries {
		for columnName, convert := range updatedOnly {
			if convert != nil {
				row[dbAttributePrefix+columnName] = convert(row[dbAttributePrefix+columnName].(float64))
			}
		}
		if row[dbAttributePrefix+totalExecTimeColumnName] == 0.0 {
			continue
		}
		item := priorityqueue.QueueItem[map[string]any, float64]{
			Value:    row,
			Priority: row[dbAttributePrefix+totalExecTimeColumnName].(float64),
			Index:    len(pq),
		}
		pq.Push(&item)
	}

	heap.Init(&pq)
	explained := int64(0)
	count := 0
	for pq.Len() > 0 && count < int(topNQuery) {
		item := heap.Pop(&pq).(*priorityqueue.QueueItem[map[string]any, float64])
		query := item.Value[string(conventions.DBQueryTextKey)].(string)
		queryID := item.Value[dbAttributePrefix+queryidColumnName].(string)
		database := item.Value[string(conventions.DBNamespaceKey)].(string)
		rolname := item.Value[dbAttributePrefix+"rolname"].(string)
		userid, _ := item.Value[dbAttributePrefix+"userid"].(string)
		// userid, not rolname: rolname is empty for a dropped role and would
		// collide two dropped roles onto one cached plan.
		planCacheKey := database + "\x00" + userid + "\x00" + queryID
		// Use raw query (with $1, $2 placeholders) for EXPLAIN, not the obfuscated one (with ?)
		rawQuery, _ := item.Value[dbAttributePrefix+"raw_query"].(string)
		plan, ok := p.queryPlanCache.Get(planCacheKey)
		if !ok && explained < maxExplainEachInterval {
			dbClient, err := clientFactory.getClient(ctx, database)
			if err != nil {
				logger.Warn("query plan unavailable", zap.String("query_id", queryID), zap.String("database", database), zap.Error(err))
				p.queryPlanCache.Add(planCacheKey, "")
			} else {
				explainFunction := p.explainFunction(ctx, database, dbClient)
				plan, err = dbClient.explainQuery(ctx, rawQuery, queryID, explainFunction, logger)
				if err != nil {
					logger.Warn("query plan unavailable", zap.String("query_id", queryID), zap.String("database", database), zap.Error(err))
				}
				// to avoid flood the error message. there are some internal queries meant to not be
				// explained. we wait for the cache to expire and report the error again.
				p.queryPlanCache.Add(planCacheKey, plan)
				err = dbClient.Close()
				if err != nil {
					logger.Error("failed to close", zap.Error(err))
				}
			}
			explained++
		}

		p.lb.RecordDbServerTopQueryEvent(
			context.Background(),
			timestamp,
			metadata.AttributeDbSystemNamePostgresql,
			database,
			query,
			item.Value[dbAttributePrefix+callsColumnName].(int64),
			item.Value[dbAttributePrefix+rowsColumnName].(int64),
			item.Value[dbAttributePrefix+sharedBlksDirtiedColumnName].(int64),
			item.Value[dbAttributePrefix+sharedBlksHitColumnName].(int64),
			item.Value[dbAttributePrefix+sharedBlksReadColumnName].(int64),
			item.Value[dbAttributePrefix+sharedBlksWrittenColumnName].(int64),
			item.Value[dbAttributePrefix+tempBlksReadColumnName].(int64),
			item.Value[dbAttributePrefix+tempBlksWrittenColumnName].(int64),
			queryID,
			userid,
			rolname,
			item.Value[dbAttributePrefix+totalExecTimeColumnName].(float64),
			item.Value[dbAttributePrefix+totalPlanTimeColumnName].(float64),
			plan,
		)

		// Requires db.server.top_query, and skips a query with no plan yet (not explained,
		// or EXPLAIN failed) rather than record one with an empty plan.
		if p.config.LogsBuilderConfig.Events.DbServerTopQuery.Enabled && plan != "" {
			p.lb.RecordDbServerQueryPlanEvent(
				context.Background(),
				timestamp,
				metadata.AttributeDbSystemNamePostgresql,
				queryID,
				database,
				userid,
				rolname,
				plan,
			)
		}
		count++
	}
}

// start resolves the credential provider (if a db_auth block is configured)
// from the host extension map — only available now, at Start — and injects
// it into the client factory. It also detects the server version once at
// startup so it can be stamped on every emitted resource as db.system.version.
func (p *postgreSQLScraper) start(ctx context.Context, host component.Host) error {
	provider, err := p.config.resolveCredentialProvider(host.GetExtensions())
	if err != nil {
		return err
	}
	if provider != nil {
		p.clientFactory.setCredentialProvider(provider)
		// lib/pq disables TLS on unix sockets, so there is no certificate to verify there.
		if p.config.ClientConfig.InsecureSkipVerify && p.config.AddrConfig.Transport != confignet.TransportTypeUnix {
			// The connection is encrypted but the server certificate is not checked,
			// so an impostor server could receive the db_auth credential. This stays
			// a warning because insecure_skip_verify defaults to true.
			p.logger.Warn("db_auth is configured with tls.insecure_skip_verify enabled; the server certificate is not verified and the credential could be sent to an impostor server. Set tls.insecure_skip_verify: false and tls.ca_file")
		}
	}

	if p.metricsVersionEnabled() || p.logsVersionEnabled() {
		vctx, cancel := context.WithTimeout(ctx, versionQueryTimeout)
		defer cancel()
		if c, err := p.clientFactory.getClient(vctx, defaultPostgreSQLDatabase); err != nil {
			p.logger.Warn("failed to connect for version detection. db.system.version will not be set", zap.Error(err))
		} else {
			defer c.Close()
			if v, err := c.getVersion(vctx); err != nil {
				p.logger.Warn("failed to detect PostgreSQL version. db.system.version will not be set", zap.Error(err))
			} else {
				p.dbVersion = v
			}
		}
	}

	return nil
}

func (p *postgreSQLScraper) shutdown(_ context.Context) error {
	if p.clientFactory != nil {
		p.clientFactory.close()
	}
	return nil
}

func (p *postgreSQLScraper) metricsVersionEnabled() bool {
	return p.config.MetricsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled
}

func (p *postgreSQLScraper) logsVersionEnabled() bool {
	return p.config.LogsBuilderConfig.ResourceAttributes.DbSystemVersion.Enabled
}

func (p *postgreSQLScraper) ensureDBVersion(ctx context.Context, c client) {
	if p.dbVersion == "" && (p.metricsVersionEnabled() || p.logsVersionEnabled()) {
		if v, err := c.getVersion(ctx); err == nil {
			p.dbVersion = v
		} else {
			p.logger.Debug("failed to detect PostgreSQL version. db.system.version will not be set", zap.Error(err))
		}
	}
}

func (p *postgreSQLScraper) backendsMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlBackends.Enabled
}

func (p *postgreSQLScraper) dbSizeMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlDbSize.Enabled
}

func (p *postgreSQLScraper) databaseStatsMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlCommits.Enabled ||
		m.PostgresqlRollbacks.Enabled ||
		m.PostgresqlDeadlocks.Enabled ||
		m.PostgresqlTempFiles.Enabled ||
		m.PostgresqlTempIo.Enabled ||
		m.PostgresqlTupUpdated.Enabled ||
		m.PostgresqlTupReturned.Enabled ||
		m.PostgresqlTupFetched.Enabled ||
		m.PostgresqlTupInserted.Enabled ||
		m.PostgresqlTupDeleted.Enabled ||
		m.PostgresqlBlksHit.Enabled ||
		m.PostgresqlBlksRead.Enabled
}

// pg_stat_database_conflicts counters are only populated on standby servers, so
// this is checked separately to avoid an unnecessary query on primaries.
func (p *postgreSQLScraper) databaseConflictsMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlQueryConflicts.Enabled
}

// pg_stat_statements requires an extension that may not be installed, so this is
// checked separately to avoid an unnecessary erroring query when it's absent.
func (p *postgreSQLScraper) executionTimeMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlQueryExecutionTime.Enabled
}

// The session and checksum counters come from their own query because the columns depend on the
// server version, so it only runs when one of those metrics is enabled.
func (p *postgreSQLScraper) sessionStatsMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlSessionCount.Enabled ||
		m.PostgresqlSessionTerminated.Enabled ||
		m.PostgresqlSessionTime.Enabled ||
		m.PostgresqlSessionActiveTime.Enabled ||
		m.PostgresqlSessionIdleInTransactionTime.Enabled ||
		m.PostgresqlChecksumFailures.Enabled
}

func (p *postgreSQLScraper) retrieveDBMetrics(
	ctx context.Context,
	listClient client,
	databases []string,
	r *dbRetrieval,
	errs *errsMux,
) {
	wg := &sync.WaitGroup{}

	if p.backendsMetricsEnabled() {
		wg.Add(1)
		go p.retrieveBackends(ctx, wg, listClient, databases, r, errs)
	}

	if p.dbSizeMetricsEnabled() {
		wg.Add(1)
		go p.retrieveDatabaseSize(ctx, wg, listClient, databases, r, errs)
	}

	if p.databaseStatsMetricsEnabled() {
		wg.Add(1)
		go p.retrieveDatabaseStats(ctx, wg, listClient, databases, r, errs)
	}

	if p.databaseConflictsMetricsEnabled() {
		wg.Add(1)
		go p.retrieveDatabaseConflicts(ctx, wg, listClient, databases, r, errs)
	}

	if p.sessionStatsMetricsEnabled() {
		wg.Add(1)
		go p.retrieveDatabaseSessionStats(ctx, wg, listClient, databases, r, errs)
	}

	if p.executionTimeMetricsEnabled() {
		wg.Add(1)
		go p.retrieveExecutionTime(ctx, wg, listClient, databases, r, errs)
	}

	wg.Wait()
}

func (p *postgreSQLScraper) recordDatabase(now pcommon.Timestamp, db string, r *dbRetrieval, numTables int64) {
	dbName := databaseName(db)
	p.mb.RecordPostgresqlTableCountDataPoint(now, numTables, db)
	for _, bs := range r.backendStateMap[dbName] {
		p.mb.RecordPostgresqlBackendsDataPoint(now, bs.count, db, bs.backendType, bs.state, bs.waitEventType)
	}
	if size, ok := r.dbSizeMap[dbName]; ok {
		p.mb.RecordPostgresqlDbSizeDataPoint(now, size, db)
	}
	if stats, ok := r.dbStats[dbName]; ok {
		p.mb.RecordPostgresqlCommitsDataPoint(now, stats.transactionCommitted, db)
		p.mb.RecordPostgresqlRollbacksDataPoint(now, stats.transactionRollback, db)
		p.mb.RecordPostgresqlDeadlocksDataPoint(now, stats.deadlocks, db)
		p.mb.RecordPostgresqlTempFilesDataPoint(now, stats.tempFiles, db)
		p.mb.RecordPostgresqlTempIoDataPoint(now, stats.tempIo, db)
		p.mb.RecordPostgresqlTupUpdatedDataPoint(now, stats.tupUpdated, db)
		p.mb.RecordPostgresqlTupReturnedDataPoint(now, stats.tupReturned, db)
		p.mb.RecordPostgresqlTupFetchedDataPoint(now, stats.tupFetched, db)
		p.mb.RecordPostgresqlTupInsertedDataPoint(now, stats.tupInserted, db)
		p.mb.RecordPostgresqlTupDeletedDataPoint(now, stats.tupDeleted, db)
		p.mb.RecordPostgresqlBlksHitDataPoint(now, stats.blksHit, db)
		p.mb.RecordPostgresqlBlksReadDataPoint(now, stats.blksRead, db)
	}
	if sessionStats, ok := r.sessionStats[dbName]; ok {
		p.recordSessionStats(now, db, sessionStats)
	}
	if executionTime, ok := r.executionTimeMap[dbName]; ok {
		p.mb.RecordPostgresqlQueryExecutionTimeDataPoint(now, executionTime, db)
	}
	if conflicts, ok := r.dbConflictStats[dbName]; ok {
		p.mb.RecordPostgresqlQueryConflictsDataPoint(now, conflicts.conflTablespace, metadata.AttributePostgresqlConflictTypeTablespace, db)
		p.mb.RecordPostgresqlQueryConflictsDataPoint(now, conflicts.conflLock, metadata.AttributePostgresqlConflictTypeLock, db)
		p.mb.RecordPostgresqlQueryConflictsDataPoint(now, conflicts.conflSnapshot, metadata.AttributePostgresqlConflictTypeSnapshot, db)
		p.mb.RecordPostgresqlQueryConflictsDataPoint(now, conflicts.conflBufferpin, metadata.AttributePostgresqlConflictTypeBufferpin, db)
		p.mb.RecordPostgresqlQueryConflictsDataPoint(now, conflicts.conflDeadlock, metadata.AttributePostgresqlConflictTypeDeadlock, db)
	}

	if !p.useOTelSemconv {
		rb := p.setupLegacyResourceBuilder(p.mb.NewResourceBuilder(), db, "", "", "")
		p.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}
}

func formatNamespace(database, schema string) string {
	if schema == "" {
		return database
	}
	return database + "|" + schema
}

func (p *postgreSQLScraper) blocksReadMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlBlocksRead.Enabled
}

func (p *postgreSQLScraper) perTableFieldsMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlRows.Enabled ||
		m.PostgresqlOperations.Enabled ||
		m.PostgresqlTableSize.Enabled ||
		m.PostgresqlTableVacuumCount.Enabled ||
		m.PostgresqlSequentialScans.Enabled
}

// Also true whenever perTableFieldsMetricsEnabled is, since the full per-table
// query already produces the count as a side effect.
func (p *postgreSQLScraper) tableCountMetricsEnabled() bool {
	return p.perTableFieldsMetricsEnabled() || p.config.MetricsBuilderConfig.Metrics.PostgresqlTableCount.Enabled
}

func (p *postgreSQLScraper) collectTables(ctx context.Context, now pcommon.Timestamp, dbClient client, db string, errs *errsMux) (numTables int64) {
	var blockReads map[tableIdentifier]tableIOStats
	if p.blocksReadMetricsEnabled() {
		var err error
		blockReads, err = dbClient.getBlocksReadByTable(ctx, db)
		if err != nil {
			errs.addPartial(err)
		}
	}

	needsPerTableFields := p.perTableFieldsMetricsEnabled()
	needsTableMetrics := p.tableCountMetricsEnabled()

	var tableMetrics map[tableIdentifier]tableStats
	switch {
	case needsPerTableFields:
		var err error
		tableMetrics, err = dbClient.getDatabaseTableMetrics(ctx, db)
		if err != nil {
			errs.addPartial(err)
		}
		numTables = int64(len(tableMetrics))
	case needsTableMetrics:
		// table.count is the only enabled table metric — use the cheap count.
		var err error
		numTables, err = dbClient.getTableCount(ctx)
		if err != nil {
			errs.addPartial(err)
		}
	}

	for tableKey, tm := range tableMetrics {
		namespace := formatNamespace(db, tm.schema)

		p.mb.RecordPostgresqlRowsDataPoint(now, tm.dead, metadata.AttributeStateDead, namespace, tm.table)
		p.mb.RecordPostgresqlRowsDataPoint(now, tm.live, metadata.AttributeStateLive, namespace, tm.table)
		p.mb.RecordPostgresqlOperationsDataPoint(now, tm.inserts, metadata.AttributeOperationIns, namespace, tm.table)
		p.mb.RecordPostgresqlOperationsDataPoint(now, tm.del, metadata.AttributeOperationDel, namespace, tm.table)
		p.mb.RecordPostgresqlOperationsDataPoint(now, tm.upd, metadata.AttributeOperationUpd, namespace, tm.table)
		p.mb.RecordPostgresqlOperationsDataPoint(now, tm.hotUpd, metadata.AttributeOperationHotUpd, namespace, tm.table)
		if tm.size >= 0 {
			p.mb.RecordPostgresqlTableSizeDataPoint(now, tm.size, namespace, tm.table)
		}
		p.mb.RecordPostgresqlTableVacuumCountDataPoint(now, tm.vacuumCount, namespace, tm.table)
		p.mb.RecordPostgresqlSequentialScansDataPoint(now, tm.seqScans, namespace, tm.table)

		br, ok := blockReads[tableKey]
		if ok {
			p.mb.RecordPostgresqlBlocksReadDataPoint(now, br.heapRead, metadata.AttributeSourceHeapRead, namespace, tm.table)
			p.mb.RecordPostgresqlBlocksReadDataPoint(now, br.heapHit, metadata.AttributeSourceHeapHit, namespace, tm.table)
			p.mb.RecordPostgresqlBlocksReadDataPoint(now, br.idxRead, metadata.AttributeSourceIdxRead, namespace, tm.table)
			p.mb.RecordPostgresqlBlocksReadDataPoint(now, br.idxHit, metadata.AttributeSourceIdxHit, namespace, tm.table)
			p.mb.RecordPostgresqlBlocksReadDataPoint(now, br.toastHit, metadata.AttributeSourceToastHit, namespace, tm.table)
			p.mb.RecordPostgresqlBlocksReadDataPoint(now, br.toastRead, metadata.AttributeSourceToastRead, namespace, tm.table)
			p.mb.RecordPostgresqlBlocksReadDataPoint(now, br.tidxRead, metadata.AttributeSourceTidxRead, namespace, tm.table)
			p.mb.RecordPostgresqlBlocksReadDataPoint(now, br.tidxHit, metadata.AttributeSourceTidxHit, namespace, tm.table)
		}

		if !p.useOTelSemconv {
			var schemaName string
			var tableName string
			if p.separateSchemaAttr {
				schemaName = tm.schema
				tableName = tm.table
			} else {
				tableName = fmt.Sprintf("%s.%s", tm.schema, tm.table)
			}
			rb := p.setupLegacyResourceBuilder(p.mb.NewResourceBuilder(), db, schemaName, tableName, "")
			p.mb.EmitForResource(metadata.WithResource(rb.Emit()))
		}
	}
	return numTables
}

func (p *postgreSQLScraper) indexMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlIndexScans.Enabled || m.PostgresqlIndexSize.Enabled
}

func (p *postgreSQLScraper) collectIndexes(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	database string,
	errs *errsMux,
) {
	if !p.indexMetricsEnabled() {
		return
	}

	idxStats, err := client.getIndexStats(ctx, database)
	if err != nil {
		errs.addPartial(err)
	}

	for _, stat := range idxStats {
		namespace := formatNamespace(database, stat.schema)

		p.mb.RecordPostgresqlIndexScansDataPoint(now, stat.scans, namespace, stat.table, stat.index)
		if stat.size >= 0 {
			p.mb.RecordPostgresqlIndexSizeDataPoint(now, stat.size, namespace, stat.table, stat.index)
		}

		if !p.useOTelSemconv {
			var schemaName string
			if p.separateSchemaAttr {
				schemaName = stat.schema
			}
			rb := p.setupLegacyResourceBuilder(p.mb.NewResourceBuilder(), database, schemaName, stat.table, stat.index)
			p.mb.EmitForResource(metadata.WithResource(rb.Emit()))
		}
	}
}

func (p *postgreSQLScraper) functionCallsMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlFunctionCalls.Enabled
}

func (p *postgreSQLScraper) collectFunctions(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	database string,
	errs *errsMux,
) {
	if !p.functionCallsMetricsEnabled() {
		return
	}

	funcStats, err := client.getFunctionStats(ctx, database)
	if err != nil {
		errs.addPartial(err)
		return
	}

	for _, stat := range funcStats {
		namespace := formatNamespace(database, stat.schema)

		p.mb.RecordPostgresqlFunctionCallsDataPoint(now, stat.calls, stat.function, namespace)

		if !p.useOTelSemconv {
			var schemaName string
			if p.separateSchemaAttr {
				schemaName = stat.schema
			}
			rb := p.setupLegacyResourceBuilder(p.mb.NewResourceBuilder(), database, schemaName, "", "")
			p.mb.EmitForResource(metadata.WithResource(rb.Emit()))
		}
	}
}

// collectVectorStats collects the pgvector search and insert metrics. Search and insert stats are
// gathered by dedicated helpers that record datapoints carrying the db.namespace attribute. In the
// legacy per-entity resource model the search and insert metrics share the same database-level
// resource, so this is the one place that builds that resource and emits them together; in OTel
// semconv mode they are flushed with the single server-level resource at the end of scrape.
func (p *postgreSQLScraper) collectVectorStats(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	database string,
	errs *errsMux,
) {
	searchRecorded := p.recordVectorSearchStats(ctx, now, client, database, errs)
	insertRecorded := p.recordVectorInsertStats(ctx, now, client, database, errs)

	if p.useOTelSemconv || (!searchRecorded && !insertRecorded) {
		return
	}

	rb := p.setupLegacyResourceBuilder(p.mb.NewResourceBuilder(), database, "", "", "")
	p.mb.EmitForResource(metadata.WithResource(rb.Emit()))
}

// vectorSearchMetricsEnabled reports whether any of the 3 metrics fed by
// getVectorSearchStats are enabled. All 3 are opt-in and derived from the same
// pg_stat_statements query, so the query is skipped entirely unless at least one
// of them is enabled.
func (p *postgreSQLScraper) vectorSearchMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlVectorSearchCalls.Enabled ||
		m.PostgresqlVectorSearchDuration.Enabled ||
		m.PostgresqlVectorSearchRowsReturned.Enabled
}

// recordVectorSearchStats records the vector search metrics into the metrics builder and reports
// whether any datapoints were recorded. It does not emit a ResourceMetrics itself; collectVectorStats
// performs the consolidated emit.
func (p *postgreSQLScraper) recordVectorSearchStats(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	database string,
	errs *errsMux,
) bool {
	if !p.vectorSearchMetricsEnabled() {
		return false
	}

	stats, err := client.getVectorSearchStats(ctx)
	if err != nil {
		errs.addPartial(err)
		return false
	}

	var recorded bool
	for _, stat := range stats {
		distanceFunction, ok := metadata.MapAttributePostgresqlDistanceFunctionName[stat.distanceFunction]
		if !ok {
			// A statement matched the vector filter but could not be classified into a known
			// distance function; skip it rather than emitting an invalid attribute value.
			p.logger.Debug("skipping unclassified vector distance function", zap.String("postgresql.distance.function.name", stat.distanceFunction))
			continue
		}
		p.mb.RecordPostgresqlVectorSearchCallsDataPoint(now, stat.calls, distanceFunction, database)
		p.mb.RecordPostgresqlVectorSearchDurationDataPoint(now, stat.totalExecTime, distanceFunction, database)
		p.mb.RecordPostgresqlVectorSearchRowsReturnedDataPoint(now, stat.rowsReturned, distanceFunction, database)
		recorded = true
	}

	return recorded
}

// vectorInsertMetricsEnabled reports whether either of the 2 metrics fed by
// getVectorInsertStats is enabled. Both are opt-in and derived from the same
// pg_stat_statements query, so the query is skipped entirely unless at least one
// of them is enabled.
func (p *postgreSQLScraper) vectorInsertMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlVectorInsertRows.Enabled || m.PostgresqlVectorInsertDuration.Enabled
}

// recordVectorInsertStats records the vector insert metrics into the metrics builder and reports
// whether any datapoints were recorded. Like recordVectorSearchStats it does not emit a
// ResourceMetrics itself; collectVectorStats performs the consolidated emit.
func (p *postgreSQLScraper) recordVectorInsertStats(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	database string,
	errs *errsMux,
) bool {
	if !p.vectorInsertMetricsEnabled() {
		return false
	}

	stats, err := client.getVectorInsertStats(ctx)
	if err != nil {
		errs.addPartial(err)
		return false
	}

	var recorded bool
	for _, stat := range stats {
		p.mb.RecordPostgresqlVectorInsertRowsDataPoint(now, stat.rows, database)
		p.mb.RecordPostgresqlVectorInsertDurationDataPoint(now, stat.totalExecTime, database)
		recorded = true
	}

	return recorded
}

func (p *postgreSQLScraper) bgWriterMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlBgwriterBuffersAllocated.Enabled ||
		m.PostgresqlBgwriterBuffersWrites.Enabled ||
		m.PostgresqlBgwriterCheckpointCount.Enabled ||
		m.PostgresqlBgwriterDuration.Enabled ||
		m.PostgresqlBgwriterMaxwritten.Enabled
}

func (p *postgreSQLScraper) collectBGWriterStats(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	errs *errsMux,
) {
	if !p.bgWriterMetricsEnabled() {
		return
	}

	bgStats, err := client.getBGWriterStats(ctx)
	if err != nil {
		errs.addPartial(err)
		return
	}

	p.mb.RecordPostgresqlBgwriterBuffersAllocatedDataPoint(now, bgStats.buffersAllocated)

	p.mb.RecordPostgresqlBgwriterBuffersWritesDataPoint(now, bgStats.bgWrites, metadata.AttributeBgBufferSourceBgwriter)
	if bgStats.bufferBackendWrites >= 0 {
		p.mb.RecordPostgresqlBgwriterBuffersWritesDataPoint(now, bgStats.bufferBackendWrites, metadata.AttributeBgBufferSourceBackend)
	}
	p.mb.RecordPostgresqlBgwriterBuffersWritesDataPoint(now, bgStats.bufferCheckpoints, metadata.AttributeBgBufferSourceCheckpoints)
	if bgStats.bufferFsyncWrites >= 0 {
		p.mb.RecordPostgresqlBgwriterBuffersWritesDataPoint(now, bgStats.bufferFsyncWrites, metadata.AttributeBgBufferSourceBackendFsync)
	}

	p.mb.RecordPostgresqlBgwriterCheckpointCountDataPoint(now, bgStats.checkpointsReq, metadata.AttributeBgCheckpointTypeRequested)
	p.mb.RecordPostgresqlBgwriterCheckpointCountDataPoint(now, bgStats.checkpointsScheduled, metadata.AttributeBgCheckpointTypeScheduled)

	p.mb.RecordPostgresqlBgwriterDurationDataPoint(now, bgStats.checkpointSyncTime, metadata.AttributeBgDurationTypeSync)
	p.mb.RecordPostgresqlBgwriterDurationDataPoint(now, bgStats.checkpointWriteTime, metadata.AttributeBgDurationTypeWrite)

	p.mb.RecordPostgresqlBgwriterMaxwrittenDataPoint(now, bgStats.maxWritten)
}

// Shared by collectDatabaseLocks and collectServerScopedLocks, which both feed this one metric.
func (p *postgreSQLScraper) databaseLocksMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlDatabaseLocks.Enabled
}

// collectDatabaseLocks collects the locks whose target belongs to the connected database
func (p *postgreSQLScraper) collectDatabaseLocks(
	ctx context.Context,
	now pcommon.Timestamp,
	dbClient client,
	database string,
	errs *errsMux,
) {
	if !p.databaseLocksMetricsEnabled() {
		return
	}

	dbLocks, err := dbClient.getDatabaseLocks(ctx)
	if err != nil {
		p.logger.Error("Errors encountered while fetching database locks", zap.String("database", database), zap.Error(err))
		errs.addPartial(err)
		return
	}
	for _, dbLock := range dbLocks {
		p.mb.RecordPostgresqlDatabaseLocksDataPoint(now, dbLock.locks, dbLock.relation, dbLock.mode, dbLock.lockType, database)
	}
}

// collectServerScopedLocks collects the locks that belong to no single database:
// locks on shared catalogs and locks whose target is a transaction ID.
func (p *postgreSQLScraper) collectServerScopedLocks(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	errs *errsMux,
) {
	if !p.databaseLocksMetricsEnabled() {
		return
	}

	serverLocks, err := client.getServerScopedLocks(ctx)
	if err != nil {
		p.logger.Error("Errors encountered while fetching server-scoped locks", zap.Error(err))
		errs.addPartial(err)
		return
	}
	// These locks are not attributable to a database, so db.namespace is empty.
	for _, dbLock := range serverLocks {
		p.mb.RecordPostgresqlDatabaseLocksDataPoint(now, dbLock.locks, dbLock.relation, dbLock.mode, dbLock.lockType, "")
	}
}

func (p *postgreSQLScraper) maxConnectionsMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlConnectionMax.Enabled
}

func (p *postgreSQLScraper) collectMaxConnections(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	errs *errsMux,
) {
	if !p.maxConnectionsMetricsEnabled() {
		return
	}

	mc, err := client.getMaxConnections(ctx)
	if err != nil {
		errs.addPartial(err)
		return
	}
	p.mb.RecordPostgresqlConnectionMaxDataPoint(now, mc)
}

// wal.delay/wal.lag naming depends on a feature gate; both are checked here.
func (p *postgreSQLScraper) replicationMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlReplicationDataDelay.Enabled ||
		m.PostgresqlWalDelay.Enabled ||
		m.PostgresqlWalLag.Enabled
}

func (p *postgreSQLScraper) collectReplicationStats(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	errs *errsMux,
) {
	if !p.replicationMetricsEnabled() {
		return
	}

	rss, err := client.getReplicationStats(ctx)
	if err != nil {
		errs.addPartial(err)
		return
	}
	for _, rs := range rss {
		if rs.pendingBytes >= 0 {
			p.mb.RecordPostgresqlReplicationDataDelayDataPoint(now, rs.pendingBytes, rs.clientAddr)
		}
		if metadata.PostgresqlreceiverPreciselagmetricsFeatureGate.IsEnabled() {
			if rs.writeLag >= 0 {
				p.mb.RecordPostgresqlWalDelayDataPoint(now, rs.writeLag, metadata.AttributeWalOperationLagWrite, rs.clientAddr)
			}
			if rs.replayLag >= 0 {
				p.mb.RecordPostgresqlWalDelayDataPoint(now, rs.replayLag, metadata.AttributeWalOperationLagReplay, rs.clientAddr)
			}
			if rs.flushLag >= 0 {
				p.mb.RecordPostgresqlWalDelayDataPoint(now, rs.flushLag, metadata.AttributeWalOperationLagFlush, rs.clientAddr)
			}
		} else {
			if rs.writeLagInt >= 0 {
				p.mb.RecordPostgresqlWalLagDataPoint(now, rs.writeLagInt, metadata.AttributeWalOperationLagWrite, rs.clientAddr)
			}
			if rs.replayLagInt >= 0 {
				p.mb.RecordPostgresqlWalLagDataPoint(now, rs.replayLagInt, metadata.AttributeWalOperationLagReplay, rs.clientAddr)
			}
			if rs.flushLagInt >= 0 {
				p.mb.RecordPostgresqlWalLagDataPoint(now, rs.flushLagInt, metadata.AttributeWalOperationLagFlush, rs.clientAddr)
			}
		}
	}
}

func (p *postgreSQLScraper) walAgeMetricsEnabled() bool {
	return p.config.MetricsBuilderConfig.Metrics.PostgresqlWalAge.Enabled
}

func (p *postgreSQLScraper) collectWalAge(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	errs *errsMux,
) {
	if !p.walAgeMetricsEnabled() {
		return
	}

	walAge, err := client.getLatestWalAgeSeconds(ctx)
	if errors.Is(err, errNoLastArchive) {
		// return no error as there is no last archive to derive the value from
		return
	}
	if err != nil {
		errs.addPartial(fmt.Errorf("unable to determine latest WAL age: %w", err))
		return
	}
	p.mb.RecordPostgresqlWalAgeDataPoint(now, walAge)
}

func (p *postgreSQLScraper) archiverMetricsEnabled() bool {
	m := p.config.MetricsBuilderConfig.Metrics
	return m.PostgresqlArchiverArchived.Enabled || m.PostgresqlArchiverFailed.Enabled
}

func (p *postgreSQLScraper) collectArchiverStats(
	ctx context.Context,
	now pcommon.Timestamp,
	client client,
	errs *errsMux,
) {
	if !p.archiverMetricsEnabled() {
		return
	}

	stats, err := client.getArchiverStats(ctx)
	if err != nil {
		errs.addPartial(err)
		return
	}
	p.mb.RecordPostgresqlArchiverArchivedDataPoint(now, stats.archivedCount)
	p.mb.RecordPostgresqlArchiverFailedDataPoint(now, stats.failedCount)
}

func (p *postgreSQLScraper) retrieveDatabaseStats(
	ctx context.Context,
	wg *sync.WaitGroup,
	client client,
	databases []string,
	r *dbRetrieval,
	errs *errsMux,
) {
	defer wg.Done()
	dbStats, err := client.getDatabaseStats(ctx, databases)
	if err != nil {
		p.logger.Error("Errors encountered while fetching commits and rollbacks", zap.Error(err))
		errs.addPartial(err)
		return
	}
	r.Lock()
	r.dbStats = dbStats
	r.Unlock()
}

func (p *postgreSQLScraper) retrieveDatabaseSessionStats(
	ctx context.Context,
	wg *sync.WaitGroup,
	client client,
	databases []string,
	r *dbRetrieval,
	errs *errsMux,
) {
	defer wg.Done()
	sessionStats, err := client.getDatabaseSessionStats(ctx, databases)
	if err != nil {
		p.logger.Error("Errors encountered while fetching database session statistics", zap.Error(err))
		errs.addPartial(err)
		return
	}
	r.Lock()
	r.sessionStats = sessionStats
	r.Unlock()
}

func (p *postgreSQLScraper) recordSessionStats(now pcommon.Timestamp, db string, s databaseSessionStats) {
	if s.sessions.Valid {
		p.mb.RecordPostgresqlSessionCountDataPoint(now, s.sessions.Int64, db)
	}
	if s.sessionsAbandoned.Valid {
		p.mb.RecordPostgresqlSessionTerminatedDataPoint(now, s.sessionsAbandoned.Int64, db, metadata.AttributePostgresqlSessionTerminationReasonAbandoned)
	}
	if s.sessionsFatal.Valid {
		p.mb.RecordPostgresqlSessionTerminatedDataPoint(now, s.sessionsFatal.Int64, db, metadata.AttributePostgresqlSessionTerminationReasonFatal)
	}
	if s.sessionsKilled.Valid {
		p.mb.RecordPostgresqlSessionTerminatedDataPoint(now, s.sessionsKilled.Int64, db, metadata.AttributePostgresqlSessionTerminationReasonKilled)
	}
	if s.sessionTime.Valid {
		p.mb.RecordPostgresqlSessionTimeDataPoint(now, s.sessionTime.Float64, db)
	}
	if s.activeTime.Valid {
		p.mb.RecordPostgresqlSessionActiveTimeDataPoint(now, s.activeTime.Float64, db)
	}
	if s.idleInTransaction.Valid {
		p.mb.RecordPostgresqlSessionIdleInTransactionTimeDataPoint(now, s.idleInTransaction.Float64, db)
	}
	if s.checksumFailures.Valid {
		p.mb.RecordPostgresqlChecksumFailuresDataPoint(now, s.checksumFailures.Int64, db)
	}
}

func (p *postgreSQLScraper) retrieveDatabaseConflicts(
	ctx context.Context,
	wg *sync.WaitGroup,
	client client,
	databases []string,
	r *dbRetrieval,
	errs *errsMux,
) {
	defer wg.Done()
	dbConflictStats, err := client.getDatabaseConflicts(ctx, databases)
	if err != nil {
		p.logger.Error("Errors encountered while fetching database recovery conflicts", zap.Error(err))
		errs.addPartial(err)
		return
	}
	r.Lock()
	r.dbConflictStats = dbConflictStats
	r.Unlock()
}

func (p *postgreSQLScraper) retrieveExecutionTime(
	ctx context.Context,
	wg *sync.WaitGroup,
	client client,
	databases []string,
	r *dbRetrieval,
	errs *errsMux,
) {
	defer wg.Done()
	executionTime, err := client.getExecutionTimeStats(ctx, databases)
	if err != nil {
		p.logger.Error("Errors encountered while fetching execution time", zap.Error(err))
		errs.addPartial(err)
		return
	}
	r.Lock()
	r.executionTimeMap = executionTime
	r.Unlock()
}

func (p *postgreSQLScraper) retrieveDatabaseSize(
	ctx context.Context,
	wg *sync.WaitGroup,
	client client,
	databases []string,
	r *dbRetrieval,
	errs *errsMux,
) {
	defer wg.Done()
	databaseSizeMetrics, err := client.getDatabaseSize(ctx, databases)
	if err != nil {
		p.logger.Error("Errors encountered while fetching database size", zap.Error(err))
		errs.addPartial(err)
		return
	}
	r.Lock()
	r.dbSizeMap = databaseSizeMetrics
	r.Unlock()
}

func (p *postgreSQLScraper) retrieveBackends(
	ctx context.Context,
	wg *sync.WaitGroup,
	client client,
	databases []string,
	r *dbRetrieval,
	errs *errsMux,
) {
	defer wg.Done()
	backendStateByDB, err := client.getBackends(ctx, databases, p.backendGrouping)
	if err != nil {
		errs.addPartial(err)
		return
	}
	r.Lock()
	r.backendStateMap = backendStateByDB
	r.Unlock()
}

// setServerResourceAttributes sets the attributes that identify the monitored server. They describe
// the scraped endpoint rather than how telemetry is grouped into resources, so both resource models
// emit them.
func (p *postgreSQLScraper) setServerResourceAttributes(rb *metadata.ResourceBuilder) {
	rb.SetServiceName(defaultServiceName)
	rb.SetServiceNamespace("")
	rb.SetServiceInstanceID(p.serviceInstanceID)
	if p.serverEndpoint.resolved {
		rb.SetServerAddress(p.serverEndpoint.address)
		rb.SetServerPort(p.serverEndpoint.port)
	}
	if p.dbVersion != "" {
		rb.SetDbSystemVersion(p.dbVersion)
	}
}

// serverEndpoint is the resolved network location of the monitored server. An unresolved endpoint
// leaves both attributes unset rather than reporting empty values.
type serverEndpoint struct {
	address  string
	port     int64
	resolved bool
}

// newServerEndpoint resolves the endpoint at scraper construction rather than per resource, since
// the endpoint is immutable configuration and resolving it per resource would repeat an os.Hostname
// call for every database, table and index emitted in a scrape. The host goes through the same
// resolveLoopbackHost helper that service.instance.id uses, so the two cannot disagree about a
// given endpoint, and both are fixed for the lifetime of the scraper.
func newServerEndpoint(config *Config, logger *zap.Logger) serverEndpoint {
	address, port, err := serverEndpointAttributes(config, logger)
	if err != nil {
		logger.Warn("Failed to parse endpoint; server.address and server.port will not be reported",
			zap.String("endpoint", config.AddrConfig.Endpoint),
			zap.Error(err))
		return serverEndpoint{}
	}
	return serverEndpoint{address: address, port: port, resolved: true}
}

// setupSemconvResourceBuilder sets the single per-server resource used in semantic conventions mode,
// where service.instance.id is a UUID v5.
func (p *postgreSQLScraper) setupSemconvResourceBuilder(rb *metadata.ResourceBuilder) *metadata.ResourceBuilder {
	p.setServerResourceAttributes(rb)
	return rb
}

func serverEndpointAttributes(config *Config, logger *zap.Logger) (string, int64, error) {
	host, portString, err := net.SplitHostPort(config.AddrConfig.Endpoint)
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.ParseInt(portString, 10, 64)
	if err != nil {
		return "", 0, err
	}
	if config.AddrConfig.Transport == confignet.TransportTypeUnix {
		return path.Join("/", host, ".s.PGSQL."+portString), port, nil
	}
	return resolveLoopbackHost(host, logger), port, nil
}

// resolveLoopbackHost returns the name of the machine running the collector when host
// is a loopback address. A loopback endpoint is only reachable when the database is
// co-located with the collector, so the collector's host name identifies the instance,
// whereas "localhost" would be reported identically by every monitored host.
func resolveLoopbackHost(host string, logger *zap.Logger) string {
	parsedIP := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (parsedIP == nil || !parsedIP.IsLoopback()) {
		return host
	}

	hostname, err := os.Hostname()
	if err != nil {
		logger.Warn("Failed to resolve the collector host name; reporting the configured loopback address instead",
			zap.String("host", host),
			zap.Error(err))
		return host
	}
	return hostname
}

// setupLegacyResourceBuilder adds the legacy per-entity resource attributes on top of the server
// attributes, with a host:port service.instance.id.
func (p *postgreSQLScraper) setupLegacyResourceBuilder(rb *metadata.ResourceBuilder, database, schema, table, index string) *metadata.ResourceBuilder {
	p.setServerResourceAttributes(rb)
	if database != "" {
		rb.SetPostgresqlDatabaseName(database)
	}
	if schema != "" {
		rb.SetPostgresqlSchemaName(schema)
	}
	if table != "" {
		rb.SetPostgresqlTableName(table)
	}
	if index != "" {
		rb.SetPostgresqlIndexName(index)
	}
	return rb
}

// setupLogsResourceBuilder sets resource attributes for logs.
func (p *postgreSQLScraper) setupLogsResourceBuilder(rb *metadata.ResourceBuilder) *metadata.ResourceBuilder {
	if p.useOTelSemconv {
		return p.setupSemconvResourceBuilder(rb)
	}
	return p.setupLegacyResourceBuilder(rb, "", "", "", "")
}

// resolveServiceInstanceSeed returns the database endpoint used as the UUID v5 seed in semconv mode.
// Local TCP and Unix endpoints include the machine hostname so databases on different machines produce distinct IDs.
func resolveServiceInstanceSeed(config *Config, logger *zap.Logger) string {
	endpoint := config.AddrConfig.Endpoint
	if config.AddrConfig.Transport == confignet.TransportTypeUnix {
		address, _, err := serverEndpointAttributes(config, logger)
		if err != nil {
			logger.Warn("Failed to parse Unix endpoint for service.instance.id; using raw endpoint in UUID seed",
				zap.String("endpoint", endpoint),
				zap.Error(err))
			address = endpoint
		}

		hostname, err := os.Hostname()
		if err != nil {
			logger.Warn("Failed to resolve hostname for service.instance.id; UUID may not be unique for identical sockets on different machines",
				zap.String("endpoint", endpoint),
				zap.Error(err))
			hostname = ""
		}
		return strings.Join([]string{"unix", hostname, address}, "\x00")
	}

	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		logger.Warn("Failed to parse endpoint for service.instance.id; using raw endpoint as UUID seed",
			zap.String("endpoint", endpoint),
			zap.Error(err))
		return endpoint
	}

	// Returning the endpoint untouched when nothing was resolved keeps already
	// published UUIDs stable instead of round-tripping them through JoinHostPort.
	resolved := resolveLoopbackHost(host, logger)
	if resolved == host {
		return endpoint
	}
	return net.JoinHostPort(resolved, port)
}

func getInstanceID(instanceString string, logger *zap.Logger) string {
	const fallback = "unknown:5432"
	host, port, err := net.SplitHostPort(instanceString)
	if err != nil {
		logger.Warn("Unable to determine actual instance ID for constructing service.instance.id", zap.Error(err))
		return fallback
	}

	return resolveLoopbackHost(host, logger) + ":" + port
}
