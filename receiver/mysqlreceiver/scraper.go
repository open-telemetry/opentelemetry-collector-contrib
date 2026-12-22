// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver"

import (
	"container/heap"
	"context"
	"crypto/fips140"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/priorityqueue"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver/internal/metadata"
)

const (
	defaultServiceName                  = "unknown_service:mysql"
	innodbRedoLogCurrentLSNStatusKey    = "Innodb_redo_log_current_lsn"
	innodbRedoLogCheckpointLSNStatusKey = "Innodb_redo_log_checkpoint_lsn"
	// sessionStatusIdleBlocker is the mysql.session.status value querySample.tmpl
	// reports for a session that is idle itself but holds a row lock another
	// session waits on.
	sessionStatusIdleBlocker = "idle_blocker"
)

// otelUUIDv5Namespace is the UUID v5 namespace for deriving service.instance.id,
// as defined by the OpenTelemetry specification.
var otelUUIDv5Namespace = uuid.MustParse("4d63009a-8d0f-11ee-aad7-4c796ed8e320")

// newServiceInstanceID derives the UUID v5 service.instance.id from the seed.
func newServiceInstanceID(seed string) string {
	// UUID v5 is defined over SHA-1, which FIPS 140-3 does not approve for new uses.
	// The hash only derives a stable identifier and is not a security function, so it
	// runs outside strict enforcement (GODEBUG=fips140=only) instead of panicking there.
	var id uuid.UUID
	fips140.WithoutEnforcement(func() {
		id = uuid.NewSHA1(otelUUIDv5Namespace, []byte(seed))
	})
	return id.String()
}

type mySQLScraper struct {
	sqlclient              client
	clientFactory          mySQLClientFactory
	logger                 *zap.Logger
	config                 *Config
	mb                     *metadata.MetricsBuilder
	lb                     *metadata.LogsBuilder
	cache                  *lru.Cache[string, int64]
	queryPlanCache         *expirable.LRU[string, string]
	obfuscator             *obfuscator
	lastExecutionTimestamp time.Time
	serviceInstanceID      string
	serverEndpoint         resolvedEndpoint

	// detectedVersion is the database product and version detected at Connect time.
	// It is set once during start() and used to stamp the db.system.name and
	// db.system.version resource attributes on emitted data.
	detectedVersion dbVersion

	// warnedHiddenDefinitions limits the missing SHOW_ROUTINE warning to once per scraper.
	warnedHiddenDefinitions bool
	// procedureStatementEnd is the highest timer_end seen in events_statements_history on any routine,
	// so history rows from an earlier scrape are not counted twice. It advances over every row each
	// scrape, reported or not, so a routine's statements are emitted only for the interval in which the
	// routine itself was reported. It is keyed on timer_end because a statement appears in the history
	// only when it finishes, which can be after a later-starting statement finished.
	procedureStatementEnd uint64
	// procedureUptime and procedureUptimeAt are the last server uptime read and when it was read, used
	// to detect a restart.
	procedureUptime   time.Duration
	procedureUptimeAt time.Time

	// Feature gates regarding resource attributes
	renameCommands bool
}

func newMySQLScraper(
	settings receiver.Settings,
	config *Config,
	clientFactory mySQLClientFactory,
	cache *lru.Cache[string, int64],
	queryPlanCache *expirable.LRU[string, string],
) (*mySQLScraper, error) {
	if clientFactory == nil {
		var err error
		clientFactory, err = newClientFactory(config, settings.ID)
		if err != nil {
			return nil, err
		}
	}
	serverEndpoint := resolveServerEndpoint(config, settings.Logger)
	serviceInstanceID := newServiceInstanceID(serverEndpoint.instanceIDSeed)
	return &mySQLScraper{
		logger:                 settings.Logger,
		config:                 config,
		clientFactory:          clientFactory,
		mb:                     metadata.NewMetricsBuilder(config.MetricsBuilderConfig, settings),
		lb:                     metadata.NewLogsBuilder(config.LogsBuilderConfig, settings),
		cache:                  cache,
		queryPlanCache:         queryPlanCache,
		obfuscator:             newObfuscator(),
		lastExecutionTimestamp: time.Unix(0, 0),
		serviceInstanceID:      serviceInstanceID,
		serverEndpoint:         serverEndpoint,
	}, nil
}

// start starts the scraper by initializing the db client connection.
func (m *mySQLScraper) start(ctx context.Context, host component.Host) error {
	var extensions map[component.ID]component.Component
	if host != nil {
		extensions = host.GetExtensions()
	}
	provider, err := m.config.resolveCredentialProvider(extensions)
	if err != nil {
		return err
	}
	if provider != nil {
		m.clientFactory.setCredentialProvider(provider)
	}

	sqlclient, err := m.clientFactory.connect(ctx)
	if err != nil {
		return err
	}

	m.sqlclient = sqlclient
	m.detectedVersion = m.sqlclient.getDBVersion()
	m.logDetectedVersion(m.detectedVersion)
	return nil
}

// logDetectedVersion logs the detected database product and version, including
// capability flags and an end-of-life warning for MySQL <8.
func (m *mySQLScraper) logDetectedVersion(dbVer dbVersion) {
	if dbVer.version == nil {
		m.logger.Warn("database version could not be detected at startup; receiver will use MySQL <8/MariaDB fallback behavior for its entire lifetime",
			zap.Bool("supports_query_sample_text", false),
			zap.Bool("supports_innodb_redo_log_stats", false),
			zap.Bool("requires_backup_admin_for_innodb_redo_log_stats", false),
		)
		return
	}
	m.logger.Info("detected database version",
		zap.String("product", dbVer.productString()),
		zap.String("version", dbVer.version.String()),
		zap.Bool("supports_query_sample_text", dbVer.supportsQuerySampleText()),
		zap.Bool("supports_innodb_redo_log_stats", dbVer.supportsInnodbRedoLogStats()),
		zap.Bool("requires_backup_admin_for_innodb_redo_log_stats", dbVer.requiresBackupAdminForInnodbRedoLogStats()),
	)
	if dbVer.product == dbProductMySQL && dbVer.version.Segments()[0] < 8 {
		m.logger.Warn("detected MySQL version is past end-of-life and may not be supported by this receiver in a future release",
			zap.String("version", dbVer.version.String()),
		)
	}
}

// shutdown closes the db connection
func (m *mySQLScraper) shutdown(context.Context) error {
	if m.sqlclient == nil {
		return nil
	}
	return m.sqlclient.Close()
}

// scrape scrapes the mysql db metric stats, transforms them and labels them into a metric slices.
func (m *mySQLScraper) scrape(context.Context) (pmetric.Metrics, error) {
	if m.sqlclient == nil {
		return pmetric.Metrics{}, errors.New("failed to connect to http client")
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	errs := &scrapererror.ScrapeErrors{}

	m.scrapeHealth(now)

	// collect innodb metrics.
	m.scrapeInnodbStats(now, errs)
	m.scrapeInnodbTransactionStats(now, errs)

	// collect io_waits metrics.
	m.scrapeTableIoWaitsStats(now, errs)
	m.scrapeIndexIoWaitsStats(now, errs)

	// collect table size metrics.

	m.scrapeTableStats(now, errs)
	m.scrapeAutoIncrementStats(now, errs)

	// collect performance event statements metrics.
	m.scrapeStatementEventsStats(now, errs)
	m.scrapeQueryExecutionTime(now, errs)
	m.scrapeActiveSessionCount(now, errs)
	// collect lock table events metrics
	m.scrapeTableLockWaitEventStats(now, errs)

	// collect global status metrics.
	m.scrapeGlobalStats(now, errs)

	// collect replicas status metrics.
	m.scrapeReplicaStatusStats(now)

	rb := m.mb.NewResourceBuilder()
	m.setResourceAttributes(rb)
	m.mb.EmitForResource(metadata.WithResource(rb.Emit()))

	return m.mb.Emit(), errs.Combine()
}

// emitLogs emits accumulated log records, stamps the resource
// endpoint, applies resource-level version attributes, and returns the result.
func (m *mySQLScraper) emitLogs(errs *scrapererror.ScrapeErrors) (plog.Logs, error) {
	rb := m.lb.NewResourceBuilder()
	m.setResourceAttributes(rb)
	logs := m.lb.Emit(metadata.WithLogsResource(rb.Emit()))
	return logs, errs.Combine()
}

func (m *mySQLScraper) setResourceAttributes(rb *metadata.ResourceBuilder) {
	rb.SetMysqlInstanceEndpoint(m.config.AddrConfig.Endpoint)
	if m.serverEndpoint.address != "" {
		rb.SetServerAddress(m.serverEndpoint.address)
	}
	if m.serverEndpoint.hasPort {
		rb.SetServerPort(m.serverEndpoint.port)
	}
	rb.SetServiceInstanceID(m.serviceInstanceID)
	rb.SetServiceName(defaultServiceName)
	rb.SetServiceNamespace("")
	if m.detectedVersion.version != nil {
		rb.SetDbSystemName(m.detectedVersion.systemName())
		rb.SetDbSystemVersion(m.detectedVersion.version.String())
	}
}

func (m *mySQLScraper) scrapeTopQueryFunc(_ context.Context) (plog.Logs, error) {
	if m.sqlclient == nil {
		return plog.NewLogs(), errors.New("failed to connect to MySQL client")
	}

	errs := &scrapererror.ScrapeErrors{}

	now := pcommon.NewTimestampFromTime(time.Now())

	if int(math.Ceil(time.Since(m.lastExecutionTimestamp).Seconds())) < int(m.config.TopQueryCollection.CollectionInterval.Seconds()) {
		m.logger.Debug("Skipping top queries scrape, not enough time has passed since last execution")
	} else {
		m.scrapeTopQueries(now, errs)
	}

	logs, err := m.emitLogs(errs)
	if m.config.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled {
		removeInlineQueryPlan(logs, "db.server.top_query")
	}
	return logs, err
}

// removeInlineQueryPlan drops mysql.query_plan from the records of eventName, so the plan is carried
// only by db.server.query_plan. mdatagen sets every attribute declared for an event, so the attribute
// has to be removed after the fact rather than skipped while recording. This mirrors
// removeQueryPlanFromTopQuery in the sqlserver receiver.
//
// The event name must be checked: db.server.query_plan records sit in the same scope and have to keep
// their mysql.query_plan.
func removeInlineQueryPlan(logs plog.Logs, eventName string) {
	resourceLogs := logs.ResourceLogs()
	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			logRecords := scopeLogs.At(j).LogRecords()
			for k := 0; k < logRecords.Len(); k++ {
				if logRecord := logRecords.At(k); logRecord.EventName() == eventName {
					logRecord.Attributes().Remove("mysql.query_plan")
				}
			}
		}
	}
}

func (m *mySQLScraper) scrapeTopProcedureFunc(_ context.Context) (plog.Logs, error) {
	if m.sqlclient == nil {
		return plog.NewLogs(), errors.New("failed to connect to MySQL client")
	}

	errs := &scrapererror.ScrapeErrors{}

	now := pcommon.NewTimestampFromTime(time.Now())

	switch {
	case !m.detectedVersion.supportsProcedureStats():
		m.logger.Debug("Skipping top procedures scrape, performance_schema.events_statements_summary_by_program is not supported by this server")
	case int(math.Ceil(time.Since(m.lastExecutionTimestamp).Seconds())) < int(m.config.TopProcedureCollection.CollectionInterval.Seconds()):
		m.logger.Debug("Skipping top procedures scrape, not enough time has passed since last execution")
	default:
		m.scrapeTopProcedures(now, errs)
	}

	return m.emitLogs(errs)
}

func (m *mySQLScraper) scrapeTopProcedures(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	procedures, err := m.sqlclient.getTopProcedures(m.config.TopProcedureCollection.MaxProcedureSampleCount)
	if err != nil {
		m.logger.Error("Failed to fetch top procedures", zap.Error(err))
		errs.AddPartial(1, err)
		return
	}

	type candidate struct {
		p                                                                           topProcedure
		count, elapsed, cpu, errCount, affected, examined, sent, tmpDisk, sortMerge int64
	}
	candidates := make([]candidate, 0, len(procedures))
	for i := range procedures {
		p := procedures[i]
		// A routine is keyed by its type as well: a procedure and a function may share a name.
		key := p.objectType + "." + p.name
		diff := func(column string, val int64) int64 {
			if cached, d := m.cacheAndDiff(p.schemaName, key, column, val); cached {
				return d
			}
			return 0
		}
		candidates = append(candidates, candidate{
			p:         p,
			count:     diff("count_star", p.countStar),
			elapsed:   diff("sum_timer_wait", p.sumTimerWaitNs),
			cpu:       diff("sum_cpu_time", p.sumCPUTimeNs),
			errCount:  diff("sum_errors", p.sumErrors),
			affected:  diff("sum_rows_affected", p.sumRowsAffected),
			examined:  diff("sum_rows_examined", p.sumRowsExamined),
			sent:      diff("sum_rows_sent", p.sumRowsSent),
			tmpDisk:   diff("sum_created_tmp_disk_tables", p.sumTmpDiskTables),
			sortMerge: diff("sum_sort_merge_passes", p.sumSortMergePasses),
		})
	}

	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].elapsed > candidates[j].elapsed })
	if uint64(len(candidates)) > m.config.TopProcedureCollection.TopProcedureCount {
		candidates = candidates[:m.config.TopProcedureCollection.TopProcedureCount]
	}

	m.lastExecutionTimestamp = now.AsTime()

	const nanosPerSecond = 1_000_000_000.0
	var reported []topProcedure
	for i := range candidates {
		c := &candidates[i]
		// Idle routines, and the seeding scrape that only primes the delta cache, report nothing.
		if c.count == 0 && c.elapsed == 0 && c.errCount == 0 {
			continue
		}
		procType, ok := metadata.MapAttributeMysqlProcedureType[c.p.objectType]
		if !ok {
			continue
		}
		m.lb.RecordDbServerTopProcedureEvent(
			context.Background(),
			now,
			metadata.AttributeDbSystemNameMysql,
			c.p.schemaName,
			c.p.name,
			procType,
			c.count,
			float64(c.elapsed)/nanosPerSecond,
			float64(c.cpu)/nanosPerSecond,
			c.errCount,
			float64(c.p.maxTimerWaitNs)/nanosPerSecond,
			c.affected,
			c.examined,
			c.sent,
			c.sortMerge,
			c.tmpDisk,
		)
		reported = append(reported, c.p)
	}

	if len(reported) > 0 && m.config.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled {
		m.scrapeProcedureDefinitions(now, reported, errs)
	}
	// Runs even when nothing was reported, so the first (seeding) scrape and idle intervals still move
	// the watermark past rows that belong to intervals the routines were not reported in.
	if m.config.LogsBuilderConfig.Events.DbServerProcedureStatement.Enabled {
		m.scrapeProcedureStatements(now, reported, errs)
	}
}

// routineKey identifies a stored routine. MySQL has no numeric routine ID, and a procedure and a
// function may share a name, so the type is part of the key.
type routineKey struct{ schema, typ, name string }

// maxProcedureStatementRows caps how many history rows one scrape reads. The history table holds
// events_statements_history_size rows per thread, so this is only reached on very busy servers.
const maxProcedureStatementRows = 10000

// scrapeProcedureStatements emits db.server.procedure_statement for statements run inside the routines
// just reported on db.server.top_procedure. Rows come from events_statements_history, which is a
// sample (last N statements per thread), so counts are not exact. Statements have no digest inside a
// routine, so they are grouped by obfuscated text. A statement that cannot be obfuscated is dropped.
func (m *mySQLScraper) scrapeProcedureStatements(now pcommon.Timestamp, reported []topProcedure, errs *scrapererror.ScrapeErrors) {
	stmts, err := m.sqlclient.getProcedureStatements(maxProcedureStatementRows)
	if err != nil {
		m.logger.Error("Failed to fetch procedure statements", zap.Error(err))
		errs.AddPartial(1, err)
		return
	}

	wanted := make(map[routineKey]struct{}, len(reported))
	for i := range reported {
		r := &reported[i]
		wanted[routineKey{r.schemaName, r.objectType, r.name}] = struct{}{}
	}

	if m.serverRestarted() {
		m.procedureStatementEnd = 0
	}
	var newest uint64
	for _, st := range stmts {
		newest = max(newest, st.timerEnd)
	}

	type groupKey struct {
		routineKey
		text string
	}
	type group struct {
		count                                  int64
		elapsed, cpu, examined, sent, affected int64
	}
	groups := map[groupKey]*group{}
	var order []groupKey
	for _, st := range stmts {
		rk := routineKey{st.schemaName, st.objectType, st.name}
		if _, ok := wanted[rk]; !ok || st.timerEnd <= m.procedureStatementEnd {
			continue
		}
		text, obfErr := m.obfuscator.obfuscateSQLString(st.sqlText)
		if obfErr != nil {
			m.logger.Error("Failed to obfuscate procedure statement", zap.String("procedure", st.name), zap.Error(obfErr))
			continue
		}
		if maxLen := int(m.config.TopProcedureCollection.DefinitionMaxLength); len([]rune(text)) > maxLen {
			text = string([]rune(text)[:maxLen])
		}
		gk := groupKey{rk, text}
		g, ok := groups[gk]
		if !ok {
			g = &group{}
			groups[gk] = g
			order = append(order, gk)
		}
		g.count++
		g.elapsed += st.timerWait
		g.cpu += st.cpuTime
		g.examined += st.rowsExamined
		g.sent += st.rowsSent
		g.affected += st.rowsAffected
	}
	// Advance only after every row is judged against the old value.
	m.procedureStatementEnd = max(m.procedureStatementEnd, newest)

	const picosPerSecond = 1_000_000_000_000.0
	for _, gk := range order {
		procType, ok := metadata.MapAttributeMysqlProcedureType[gk.typ]
		if !ok {
			continue
		}
		g := groups[gk]
		m.lb.RecordDbServerProcedureStatementEvent(
			context.Background(),
			now,
			metadata.AttributeDbSystemNameMysql,
			gk.schema,
			gk.name,
			procType,
			gk.text,
			g.count,
			float64(g.elapsed)/picosPerSecond,
			float64(g.cpu)/picosPerSecond,
			g.examined,
			g.sent,
			g.affected,
		)
	}
}

// uptimeRestartTolerance absorbs the whole-second resolution of Uptime and scheduling jitter.
const uptimeRestartTolerance = 5 * time.Second

// serverRestarted reports whether the server restarted since the previous call, in which case its
// timers start again from 0 and the timer_end watermark no longer applies. It compares how far Uptime
// moved with how much time passed on this host's monotonic clock, so it does not depend on which
// threads are connected (a disconnecting thread takes its history rows with it) or on wall-clock jumps.
// When Uptime cannot be read the watermark is kept.
func (m *mySQLScraper) serverRestarted() bool {
	uptime, err := m.sqlclient.getServerUptime()
	if err != nil {
		m.logger.Warn("Failed to read server uptime, cannot detect a server restart", zap.Error(err))
		return false
	}
	at := time.Now()
	restarted := !m.procedureUptimeAt.IsZero() &&
		uptime+uptimeRestartTolerance < m.procedureUptime+at.Sub(m.procedureUptimeAt)
	m.procedureUptime, m.procedureUptimeAt = uptime, at
	return restarted
}

// scrapeProcedureDefinitions emits db.server.procedure_definition for the routines just reported on
// db.server.top_procedure. Bodies can embed literals, so they are obfuscated, and an obfuscation
// failure drops the body rather than reporting it raw.
func (m *mySQLScraper) scrapeProcedureDefinitions(now pcommon.Timestamp, reported []topProcedure, errs *scrapererror.ScrapeErrors) {
	defs, err := m.sqlclient.getProcedureDefinitions(reported)
	if err != nil {
		m.logger.Error("Failed to fetch procedure definitions", zap.Error(err))
		errs.AddPartial(1, err)
		return
	}

	hidden := len(reported) - len(defs)
	for _, d := range defs {
		procType, ok := metadata.MapAttributeMysqlProcedureType[d.objectType]
		if !ok {
			continue
		}
		if d.definition == "" {
			hidden++
			continue
		}
		body, obfErr := m.obfuscator.obfuscateSQLString(d.definition)
		if obfErr != nil {
			m.logger.Error("Failed to obfuscate procedure definition", zap.String("procedure", d.name), zap.Error(obfErr))
			continue
		}
		if maxLen := int(m.config.TopProcedureCollection.DefinitionMaxLength); len([]rune(body)) > maxLen {
			body = string([]rune(body)[:maxLen])
		}
		m.lb.RecordDbServerProcedureDefinitionEvent(
			context.Background(),
			now,
			metadata.AttributeDbSystemNameMysql,
			d.schemaName,
			d.name,
			procType,
			body,
		)
	}
	if hidden > 0 && !m.warnedHiddenDefinitions {
		m.warnedHiddenDefinitions = true
		m.logger.Warn("procedure definitions are not visible for some routines; grant SHOW_ROUTINE (MySQL 8.0.20+) to the monitoring user",
			zap.Int("routines_without_definition", hidden))
	}
}

func (m *mySQLScraper) scrapeQuerySampleFunc(ctx context.Context) (plog.Logs, error) {
	if m.sqlclient == nil {
		return plog.NewLogs(), errors.New("failed to connect to MySQL client")
	}

	errs := &scrapererror.ScrapeErrors{}

	now := pcommon.NewTimestampFromTime(time.Now())

	m.scrapeQuerySamples(ctx, now, errs)

	logs, err := m.emitLogs(errs)
	if m.config.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled {
		removeInlineQueryPlan(logs, "db.server.query_sample")
	}
	return logs, err
}

func (m *mySQLScraper) scrapeHealth(now pcommon.Timestamp) {
	if !m.config.MetricsBuilderConfig.Metrics.MysqlServerHealthy.Enabled {
		return
	}

	if err := m.sqlclient.checkDBAvailability(); err != nil {
		m.mb.RecordMysqlServerHealthyDataPoint(now, 0)
		return
	}
	m.mb.RecordMysqlServerHealthyDataPoint(now, 1)
}

func (m *mySQLScraper) scrapeGlobalStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	globalStats, err := m.sqlclient.getGlobalStats()
	if err != nil {
		m.logger.Error("Failed to fetch global stats", zap.Error(err))
		errs.AddPartial(66, err)
		m.scrapeInnodbRedoLogStats(now, nil, errs)
		return
	}

	m.scrapeInnodbRedoLogStats(now, globalStats, errs)
	m.recordDataPages(now, globalStats, errs)
	m.recordDataUsage(now, globalStats, errs)
	m.recordReplicaOpenTempTables(now, globalStats, errs)

	for k, v := range globalStats {
		switch k {
		// bytes transmission
		case "Bytes_received":
			addPartialIfError(errs, m.mb.RecordMysqlClientNetworkIoDataPoint(now, v, metadata.AttributeDirectionReceived))
		case "Bytes_sent":
			addPartialIfError(errs, m.mb.RecordMysqlClientNetworkIoDataPoint(now, v, metadata.AttributeDirectionSent))

		// buffer_pool.pages
		case "Innodb_buffer_pool_pages_data":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolPagesDataPoint(now, v,
				metadata.AttributeBufferPoolPagesData))
		case "Innodb_buffer_pool_pages_free":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolPagesDataPoint(now, v,
				metadata.AttributeBufferPoolPagesFree))
		case "Innodb_buffer_pool_pages_total":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolPagesDataPoint(now, v,
				metadata.AttributeBufferPoolPagesTotal))
		case "Innodb_buffer_pool_pages_misc":
			_, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				m.logger.Warn("Innodb_buffer_pool_pages_misc reports an out-of-bounds value and will be ignored. See https://bugs.mysql.com/bug.php?id=59550.")
				continue
			}
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolPagesDataPoint(now, v,
				metadata.AttributeBufferPoolPagesMisc))
		// buffer_pool.page_flushes
		case "Innodb_buffer_pool_pages_flushed":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolPageFlushesDataPoint(now, v))

		// buffer_pool.operations
		case "Innodb_buffer_pool_read_ahead_rnd":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolOperationsDataPoint(now, v,
				metadata.AttributeBufferPoolOperationsReadAheadRnd))
		case "Innodb_buffer_pool_read_ahead":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolOperationsDataPoint(now, v,
				metadata.AttributeBufferPoolOperationsReadAhead))
		case "Innodb_buffer_pool_read_ahead_evicted":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolOperationsDataPoint(now, v,
				metadata.AttributeBufferPoolOperationsReadAheadEvicted))
		case "Innodb_buffer_pool_read_requests":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolOperationsDataPoint(now, v,
				metadata.AttributeBufferPoolOperationsReadRequests))
		case "Innodb_buffer_pool_reads":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolOperationsDataPoint(now, v,
				metadata.AttributeBufferPoolOperationsReads))
		case "Innodb_buffer_pool_wait_free":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolOperationsDataPoint(now, v,
				metadata.AttributeBufferPoolOperationsWaitFree))
		case "Innodb_buffer_pool_write_requests":
			addPartialIfError(errs, m.mb.RecordMysqlBufferPoolOperationsDataPoint(now, v,
				metadata.AttributeBufferPoolOperationsWriteRequests))

		// connection.errors
		case "Connection_errors_accept":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorAccept))
		case "Connection_errors_internal":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorInternal))
		case "Connection_errors_max_connections":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorMaxConnections))
		case "Connection_errors_peer_address":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorPeerAddress))
		case "Connection_errors_select":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorSelect))
		case "Connection_errors_tcpwrap":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorTcpwrap))
		case "Aborted_clients":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorAbortedClients))
		case "Aborted_connects":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorAborted))
		case "Locked_connects":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionErrorsDataPoint(now, v,
				metadata.AttributeConnectionErrorLocked))

		// connection
		case "Connections":
			addPartialIfError(errs, m.mb.RecordMysqlConnectionCountDataPoint(now, v))
		case "Max_used_connections":
			addPartialIfError(errs, m.mb.RecordMysqlMaxUsedConnectionsDataPoint(now, v))

		// prepared_statements_commands
		case "Com_stmt_execute":
			addPartialIfError(errs, m.mb.RecordMysqlPreparedStatementsDataPoint(now, v,
				metadata.AttributePreparedStatementsCommandExecute))
		case "Com_stmt_close":
			addPartialIfError(errs, m.mb.RecordMysqlPreparedStatementsDataPoint(now, v,
				metadata.AttributePreparedStatementsCommandClose))
		case "Com_stmt_fetch":
			addPartialIfError(errs, m.mb.RecordMysqlPreparedStatementsDataPoint(now, v,
				metadata.AttributePreparedStatementsCommandFetch))
		case "Com_stmt_prepare":
			addPartialIfError(errs, m.mb.RecordMysqlPreparedStatementsDataPoint(now, v,
				metadata.AttributePreparedStatementsCommandPrepare))
		case "Com_stmt_reset":
			addPartialIfError(errs, m.mb.RecordMysqlPreparedStatementsDataPoint(now, v,
				metadata.AttributePreparedStatementsCommandReset))
		case "Com_stmt_send_long_data":
			addPartialIfError(errs, m.mb.RecordMysqlPreparedStatementsDataPoint(now, v,
				metadata.AttributePreparedStatementsCommandSendLongData))

		// commands
		case "Com_alter_table":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandAlterTable))
		case "Com_create_index":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandCreateIndex))
		case "Com_create_table":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandCreateTable))
		case "Com_delete":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandDelete))
		case "Com_delete_multi":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandDeleteMulti))
		case "Com_insert":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandInsert))
		case "Com_optimize":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandOptimize))
		case "Com_select":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandSelect))
		case "Com_update":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandUpdate))
		case "Com_update_multi":
			addPartialIfError(errs, m.mb.RecordMysqlCommandsDataPoint(now, v, metadata.AttributeCommandUpdateMulti))

		// created tmps
		case "Created_tmp_disk_tables":
			addPartialIfError(errs, m.mb.RecordMysqlTmpResourcesDataPoint(now, v, metadata.AttributeTmpResourceDiskTables))
		case "Created_tmp_files":
			addPartialIfError(errs, m.mb.RecordMysqlTmpResourcesDataPoint(now, v, metadata.AttributeTmpResourceFiles))
		case "Created_tmp_tables":
			addPartialIfError(errs, m.mb.RecordMysqlTmpResourcesDataPoint(now, v, metadata.AttributeTmpResourceTables))

		// handlers
		case "Handler_commit":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerCommit))
		case "Handler_delete":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerDelete))
		case "Handler_discover":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerDiscover))
		case "Handler_external_lock":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerExternalLock))
		case "Handler_mrr_init":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerMrrInit))
		case "Handler_prepare":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerPrepare))
		case "Handler_read_first":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerReadFirst))
		case "Handler_read_key":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerReadKey))
		case "Handler_read_last":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerReadLast))
		case "Handler_read_next":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerReadNext))
		case "Handler_read_prev":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerReadPrev))
		case "Handler_read_rnd":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerReadRnd))
		case "Handler_read_rnd_next":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerReadRndNext))
		case "Handler_rollback":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerRollback))
		case "Handler_savepoint":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerSavepoint))
		case "Handler_savepoint_rollback":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerSavepointRollback))
		case "Handler_update":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerUpdate))
		case "Handler_write":
			addPartialIfError(errs, m.mb.RecordMysqlHandlersDataPoint(now, v, metadata.AttributeHandlerWrite))

		// double_writes
		case "Innodb_dblwr_pages_written":
			addPartialIfError(errs, m.mb.RecordMysqlDoubleWritesDataPoint(now, v, metadata.AttributeDoubleWritesPagesWritten))
		case "Innodb_dblwr_writes":
			addPartialIfError(errs, m.mb.RecordMysqlDoubleWritesDataPoint(now, v, metadata.AttributeDoubleWritesWrites))

		// log_operations
		case "Innodb_log_waits":
			addPartialIfError(errs, m.mb.RecordMysqlLogOperationsDataPoint(now, v, metadata.AttributeLogOperationsWaits))
		case "Innodb_log_write_requests":
			addPartialIfError(errs, m.mb.RecordMysqlLogOperationsDataPoint(now, v, metadata.AttributeLogOperationsWriteRequests))
		case "Innodb_log_writes":
			addPartialIfError(errs, m.mb.RecordMysqlLogOperationsDataPoint(now, v, metadata.AttributeLogOperationsWrites))
		case "Innodb_os_log_fsyncs":
			addPartialIfError(errs, m.mb.RecordMysqlLogOperationsDataPoint(now, v, metadata.AttributeLogOperationsFsyncs))

		// myisam.key_cache
		case "Key_blocks_used":
			addPartialIfError(errs, m.mb.RecordMysqlMyisamKeyCacheBlockUsedMaxDataPoint(now, v))
		case "Key_blocks_unused":
			addPartialIfError(errs, m.mb.RecordMysqlMyisamKeyCacheBlockUnusedDataPoint(now, v))
		case "Key_read_requests":
			addPartialIfError(errs, m.mb.RecordMysqlMyisamKeyCacheRequestDataPoint(now, v, metadata.AttributeMysqlMyisamKeyCacheOperationTypeRead))
		case "Key_reads":
			addPartialIfError(errs, m.mb.RecordMysqlMyisamKeyCacheDiskOperationDataPoint(now, v, metadata.AttributeMysqlMyisamKeyCacheOperationTypeRead))
		case "Key_write_requests":
			addPartialIfError(errs, m.mb.RecordMysqlMyisamKeyCacheRequestDataPoint(now, v, metadata.AttributeMysqlMyisamKeyCacheOperationTypeWrite))
		case "Key_writes":
			addPartialIfError(errs, m.mb.RecordMysqlMyisamKeyCacheDiskOperationDataPoint(now, v, metadata.AttributeMysqlMyisamKeyCacheOperationTypeWrite))

		// innodb.data_file.io
		case "Innodb_data_read":
			addPartialIfError(errs, m.mb.RecordMysqlInnodbDataFileIoDataPoint(now, v, metadata.AttributeDiskIoDirectionRead))
		case "Innodb_data_written":
			addPartialIfError(errs, m.mb.RecordMysqlInnodbDataFileIoDataPoint(now, v, metadata.AttributeDiskIoDirectionWrite))

		// innodb.operation.pending
		case "Innodb_data_pending_fsyncs":
			addPartialIfError(errs, m.mb.RecordMysqlInnodbOperationPendingDataPoint(now, v, metadata.AttributeOperationsFsyncs))
		case "Innodb_data_pending_reads":
			addPartialIfError(errs, m.mb.RecordMysqlInnodbOperationPendingDataPoint(now, v, metadata.AttributeOperationsReads))
		case "Innodb_data_pending_writes":
			addPartialIfError(errs, m.mb.RecordMysqlInnodbOperationPendingDataPoint(now, v, metadata.AttributeOperationsWrites))

		// operations
		case "Innodb_data_fsyncs":
			addPartialIfError(errs, m.mb.RecordMysqlOperationsDataPoint(now, v, metadata.AttributeOperationsFsyncs))
		case "Innodb_data_reads":
			addPartialIfError(errs, m.mb.RecordMysqlOperationsDataPoint(now, v, metadata.AttributeOperationsReads))
		case "Innodb_data_writes":
			addPartialIfError(errs, m.mb.RecordMysqlOperationsDataPoint(now, v, metadata.AttributeOperationsWrites))

		// page_operations
		case "Innodb_pages_created":
			addPartialIfError(errs, m.mb.RecordMysqlPageOperationsDataPoint(now, v, metadata.AttributePageOperationsCreated))
		case "Innodb_pages_read":
			addPartialIfError(errs, m.mb.RecordMysqlPageOperationsDataPoint(now, v,
				metadata.AttributePageOperationsRead))
		case "Innodb_pages_written":
			addPartialIfError(errs, m.mb.RecordMysqlPageOperationsDataPoint(now, v,
				metadata.AttributePageOperationsWritten))

		// row_locks
		case "Innodb_row_lock_current_waits":
			addPartialIfError(errs, m.mb.RecordMysqlInnodbRowLockWaitCountDataPoint(now, v))
		case "Innodb_row_lock_time_avg":
			addPartialIfError(errs, m.recordInnodbRowLockWaitDurationAvg(now, v))
		case "Innodb_row_lock_time_max":
			addPartialIfError(errs, m.recordInnodbRowLockWaitDurationMax(now, v))
		case "Innodb_row_lock_waits":
			addPartialIfError(errs, m.mb.RecordMysqlRowLocksDataPoint(now, v, metadata.AttributeRowLocksWaits))
		case "Innodb_row_lock_time":
			addPartialIfError(errs, m.mb.RecordMysqlRowLocksDataPoint(now, v, metadata.AttributeRowLocksTime))

		// row_operations
		case "Innodb_rows_deleted":
			addPartialIfError(errs, m.mb.RecordMysqlRowOperationsDataPoint(now, v, metadata.AttributeRowOperationsDeleted))
		case "Innodb_rows_inserted":
			addPartialIfError(errs, m.mb.RecordMysqlRowOperationsDataPoint(now, v, metadata.AttributeRowOperationsInserted))
		case "Innodb_rows_read":
			addPartialIfError(errs, m.mb.RecordMysqlRowOperationsDataPoint(now, v,
				metadata.AttributeRowOperationsRead))
		case "Innodb_rows_updated":
			addPartialIfError(errs, m.mb.RecordMysqlRowOperationsDataPoint(now, v,
				metadata.AttributeRowOperationsUpdated))

		// locks
		case "Table_locks_immediate":
			addPartialIfError(errs, m.mb.RecordMysqlLocksDataPoint(now, v, metadata.AttributeLocksImmediate))
		case "Table_locks_waited":
			addPartialIfError(errs, m.mb.RecordMysqlLocksDataPoint(now, v, metadata.AttributeLocksWaited))

		// joins
		case "Select_full_join":
			addPartialIfError(errs, m.mb.RecordMysqlJoinsDataPoint(now, v, metadata.AttributeJoinKindFull))
		case "Select_full_range_join":
			addPartialIfError(errs, m.mb.RecordMysqlJoinsDataPoint(now, v, metadata.AttributeJoinKindFullRange))
		case "Select_range":
			addPartialIfError(errs, m.mb.RecordMysqlJoinsDataPoint(now, v, metadata.AttributeJoinKindRange))
		case "Select_range_check":
			addPartialIfError(errs, m.mb.RecordMysqlJoinsDataPoint(now, v, metadata.AttributeJoinKindRangeCheck))
		case "Select_scan":
			addPartialIfError(errs, m.mb.RecordMysqlJoinsDataPoint(now, v, metadata.AttributeJoinKindScan))

		// open cache
		case "Table_open_cache_hits":
			addPartialIfError(errs, m.mb.RecordMysqlTableOpenCacheDataPoint(now, v, metadata.AttributeCacheStatusHit))
		case "Table_open_cache_misses":
			addPartialIfError(errs, m.mb.RecordMysqlTableOpenCacheDataPoint(now, v, metadata.AttributeCacheStatusMiss))
		case "Table_open_cache_overflows":
			addPartialIfError(errs, m.mb.RecordMysqlTableOpenCacheDataPoint(now, v, metadata.AttributeCacheStatusOverflow))

		// queries
		case "Queries":
			addPartialIfError(errs, m.mb.RecordMysqlQueryCountDataPoint(now, v))
		case "Questions":
			addPartialIfError(errs, m.mb.RecordMysqlQueryClientCountDataPoint(now, v))
		case "Slow_queries":
			addPartialIfError(errs, m.mb.RecordMysqlQuerySlowCountDataPoint(now, v))

		// sorts
		case "Sort_merge_passes":
			addPartialIfError(errs, m.mb.RecordMysqlSortsDataPoint(now, v, metadata.AttributeSortsMergePasses))
		case "Sort_range":
			addPartialIfError(errs, m.mb.RecordMysqlSortsDataPoint(now, v, metadata.AttributeSortsRange))
		case "Sort_rows":
			addPartialIfError(errs, m.mb.RecordMysqlSortsDataPoint(now, v, metadata.AttributeSortsRows))
		case "Sort_scan":
			addPartialIfError(errs, m.mb.RecordMysqlSortsDataPoint(now, v, metadata.AttributeSortsScan))

		// slow launch threads
		case "Slow_launch_threads":
			addPartialIfError(errs, m.mb.RecordMysqlThreadSlowLaunchDataPoint(now, v))

		// threads
		case "Threads_cached":
			addPartialIfError(errs, m.mb.RecordMysqlThreadsDataPoint(now, v, metadata.AttributeThreadsCached))
		case "Threads_connected":
			addPartialIfError(errs, m.mb.RecordMysqlThreadsDataPoint(now, v, metadata.AttributeThreadsConnected))
		case "Threads_created":
			addPartialIfError(errs, m.mb.RecordMysqlThreadsDataPoint(now, v, metadata.AttributeThreadsCreated))
		case "Threads_running":
			addPartialIfError(errs, m.mb.RecordMysqlThreadsDataPoint(now, v, metadata.AttributeThreadsRunning))

		// open resources
		case "Open_files":
			addPartialIfError(errs, m.mb.RecordMysqlFileOpenDataPoint(now, v))
		case "Open_tables":
			addPartialIfError(errs, m.mb.RecordMysqlTableOpenDataPoint(now, v))

		// opened resources
		case "Opened_files":
			addPartialIfError(errs, m.mb.RecordMysqlOpenedResourcesDataPoint(now, v, metadata.AttributeOpenedResourcesFile))
		case "Opened_tables":
			addPartialIfError(errs, m.mb.RecordMysqlOpenedResourcesDataPoint(now, v, metadata.AttributeOpenedResourcesTable))
		case "Opened_table_definitions":
			addPartialIfError(errs, m.mb.RecordMysqlOpenedResourcesDataPoint(now, v, metadata.AttributeOpenedResourcesTableDefinition))

		// mysqlx_worker_threads
		case "Mysqlx_worker_threads":
			addPartialIfError(errs, m.mb.RecordMysqlMysqlxWorkerThreadsDataPoint(now, v, metadata.AttributeMysqlxThreadsAvailable))
		case "Mysqlx_worker_threads_active":
			addPartialIfError(errs, m.mb.RecordMysqlMysqlxWorkerThreadsDataPoint(now, v, metadata.AttributeMysqlxThreadsActive))

		// mysqlx_connections
		case "Mysqlx_connections_accepted":
			addPartialIfError(errs, m.mb.RecordMysqlMysqlxConnectionsDataPoint(now, v, metadata.AttributeConnectionStatusAccepted))
		case "Mysqlx_connections_closed":
			addPartialIfError(errs, m.mb.RecordMysqlMysqlxConnectionsDataPoint(now, v, metadata.AttributeConnectionStatusClosed))
		case "Mysqlx_connections_rejected":
			addPartialIfError(errs, m.mb.RecordMysqlMysqlxConnectionsDataPoint(now, v, metadata.AttributeConnectionStatusRejected))

		// uptime
		case "Uptime":
			addPartialIfError(errs, m.mb.RecordMysqlUptimeDataPoint(now, v))

		// page size
		case "Innodb_page_size":
			addPartialIfError(errs, m.mb.RecordMysqlPageSizeDataPoint(now, v))
		}
	}
}

// scrapeInnodbStats records the mysql.buffer_pool.limit metric from the InnoDB
// stats query. It is skipped entirely when that metric is disabled, since the
// query it issues feeds no other metric.
func (m *mySQLScraper) scrapeInnodbStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.innodbStatsMetricsEnabled() {
		return
	}

	innodbStats, err := m.sqlclient.getInnodbStats()
	if err != nil {
		m.logger.Error("Failed to fetch InnoDB stats", zap.Error(err))
	}

	for k, v := range innodbStats {
		if k != "buffer_pool_size" {
			continue
		}
		addPartialIfError(errs, m.mb.RecordMysqlBufferPoolLimitDataPoint(now, v))
	}
}

// innodbStatsMetricsEnabled reports whether any metric fed by the InnoDB stats
// query is enabled.
func (m *mySQLScraper) innodbStatsMetricsEnabled() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlBufferPoolLimit.Enabled
}

// tableStatsMetricsEnabled reports whether any metric fed by the table stats
// query is enabled.
func (m *mySQLScraper) tableStatsMetricsEnabled() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlTableRows.Enabled ||
		metrics.MysqlTableAverageRowLength.Enabled ||
		metrics.MysqlTableSize.Enabled
}

// autoIncrementStatsMetricsEnabled reports whether any metric fed by the
// auto_increment stats query is enabled.
func (m *mySQLScraper) autoIncrementStatsMetricsEnabled() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlTableAutoIncrementLimit.Enabled ||
		metrics.MysqlTableAutoIncrementUsage.Enabled ||
		metrics.MysqlTableAutoIncrementUtilization.Enabled
}

// tableIoWaitsMetricsEnabled reports whether any metric fed by the table
// io_waits query is enabled.
func (m *mySQLScraper) tableIoWaitsMetricsEnabled() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlTableIoWaitCount.Enabled ||
		metrics.MysqlTableIoWaitTime.Enabled
}

// indexIoWaitsMetricsEnabled reports whether any metric fed by the index
// io_waits query is enabled.
func (m *mySQLScraper) indexIoWaitsMetricsEnabled() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlIndexIoWaitCount.Enabled ||
		metrics.MysqlIndexIoWaitTime.Enabled
}

// statementEventsMetricsEnabled reports whether any metric fed by the
// statement events query is enabled.
func (m *mySQLScraper) statementEventsMetricsEnabled() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlStatementEventCount.Enabled ||
		metrics.MysqlStatementEventWaitTime.Enabled
}

// tableLockWaitEventMetricsEnabled reports whether any metric fed by the
// table lock wait events query is enabled.
func (m *mySQLScraper) tableLockWaitEventMetricsEnabled() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlTableLockWaitReadCount.Enabled ||
		metrics.MysqlTableLockWaitReadTime.Enabled ||
		metrics.MysqlTableLockWaitWriteCount.Enabled ||
		metrics.MysqlTableLockWaitWriteTime.Enabled
}

// replicaStatusMetricsEnabled reports whether any metric fed by the replica
// status query is enabled.
func (m *mySQLScraper) replicaStatusMetricsEnabled() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlReplicaTimeBehindSource.Enabled ||
		metrics.MysqlReplicaSQLDelay.Enabled ||
		metrics.MysqlReplicaThreadRunning.Enabled
}

func (m *mySQLScraper) scrapeTableStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.tableStatsMetricsEnabled() {
		return
	}

	tableStats, err := m.sqlclient.getTableStats()
	if err != nil {
		m.logger.Error("Failed to fetch table size stats", zap.Error(err))
		errs.AddPartial(8, err)
		return
	}

	for i := range tableStats {
		s := tableStats[i]
		// counts
		m.mb.RecordMysqlTableRowsDataPoint(now, s.rows, s.name, s.schema)
		m.mb.RecordMysqlTableAverageRowLengthDataPoint(now, s.averageRowLength, s.name, s.schema)
		m.mb.RecordMysqlTableSizeDataPoint(now, s.dataLength, s.name, s.schema, metadata.AttributeTableSizeTypeData)
		m.mb.RecordMysqlTableSizeDataPoint(now, s.indexLength, s.name, s.schema, metadata.AttributeTableSizeTypeIndex)
	}
}

func (m *mySQLScraper) scrapeAutoIncrementStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.autoIncrementStatsMetricsEnabled() {
		return
	}

	autoIncrementStats, err := m.sqlclient.getAutoIncrementStats()
	if err != nil {
		m.logger.Error("Failed to fetch auto_increment stats", zap.Error(err))
		errs.AddPartial(3, err)
		return
	}

	for i := range autoIncrementStats {
		s := autoIncrementStats[i]
		m.mb.RecordMysqlTableAutoIncrementLimitDataPoint(now, s.maxValue, s.table, s.schema, s.column)
		m.mb.RecordMysqlTableAutoIncrementUsageDataPoint(now, s.currentValue, s.table, s.schema, s.column)
		m.mb.RecordMysqlTableAutoIncrementUtilizationDataPoint(now, s.utilizationRatio, s.table, s.schema, s.column)
	}
}

func (m *mySQLScraper) scrapeInnodbTransactionStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	metrics := m.config.MetricsBuilderConfig.Metrics
	if !metrics.MysqlInnodbHistoryListLength.Enabled &&
		!metrics.MysqlInnodbTransactionActiveCount.Enabled &&
		!metrics.MysqlInnodbTransactionActiveDurationMax.Enabled {
		return
	}

	stats, err := m.sqlclient.getInnodbTransactionStats()
	if err != nil {
		m.logger.Error("Failed to fetch InnoDB transaction stats", zap.Error(err))
		errs.AddPartial(1, err)
		return
	}

	if metrics.MysqlInnodbHistoryListLength.Enabled {
		m.mb.RecordMysqlInnodbHistoryListLengthDataPoint(now, stats.historyListLength)
	}
	if metrics.MysqlInnodbTransactionActiveCount.Enabled {
		m.mb.RecordMysqlInnodbTransactionActiveCountDataPoint(now, stats.activeTransactions)
	}
	if metrics.MysqlInnodbTransactionActiveDurationMax.Enabled {
		m.mb.RecordMysqlInnodbTransactionActiveDurationMaxDataPoint(now, stats.maxActiveTransactionDuration)
	}
}

func (m *mySQLScraper) scrapeInnodbRedoLogStats(now pcommon.Timestamp, globalStats map[string]string, errs *scrapererror.ScrapeErrors) {
	if !m.hasEnabledInnodbRedoLogMetric() {
		return
	}

	stats, ok, err := m.fetchInnodbRedoLogStats(globalStats)
	if err != nil {
		m.logger.Error("Failed to fetch InnoDB redo log stats", zap.Error(err))
		errs.AddPartial(1, err)
		return
	}
	if !ok {
		return
	}

	m.recordInnodbRedoLogStats(now, stats)
}

func (m *mySQLScraper) hasEnabledInnodbRedoLogMetric() bool {
	metrics := m.config.MetricsBuilderConfig.Metrics
	return metrics.MysqlInnodbRedoLogLsnCurrent.Enabled ||
		metrics.MysqlInnodbRedoLogLsnCheckpoint.Enabled ||
		metrics.MysqlInnodbRedoLogCheckpointAge.Enabled
}

func (m *mySQLScraper) fetchInnodbRedoLogStats(globalStats map[string]string) (innodbRedoLogStats, bool, error) {
	switch m.detectedVersion.innodbRedoLogStatsSource() {
	case innodbRedoLogStatsSourceGlobalStatus:
		if globalStats == nil {
			// The global status query failed earlier in the scrape and already
			// contributed the relevant partial error.
			return innodbRedoLogStats{}, false, nil
		}
		stats, err := innodbRedoLogStatsFromGlobalStatus(globalStats)
		return stats, err == nil, err
	case innodbRedoLogStatsSourceLogStatus:
		stats, err := m.sqlclient.getInnodbRedoLogStatsFromLogStatus()
		return stats, err == nil, err
	default:
		return innodbRedoLogStats{}, false, nil
	}
}

func (m *mySQLScraper) recordInnodbRedoLogStats(now pcommon.Timestamp, stats innodbRedoLogStats) {
	metrics := m.config.MetricsBuilderConfig.Metrics
	if metrics.MysqlInnodbRedoLogLsnCurrent.Enabled {
		m.mb.RecordMysqlInnodbRedoLogLsnCurrentDataPoint(now, stats.currentLSN)
	}
	if metrics.MysqlInnodbRedoLogLsnCheckpoint.Enabled {
		m.mb.RecordMysqlInnodbRedoLogLsnCheckpointDataPoint(now, stats.checkpointLSN)
	}
	if metrics.MysqlInnodbRedoLogCheckpointAge.Enabled {
		m.mb.RecordMysqlInnodbRedoLogCheckpointAgeDataPoint(now, stats.checkpointAge)
	}
}

func innodbRedoLogStatsFromGlobalStatus(globalStats map[string]string) (innodbRedoLogStats, error) {
	currentLSN, err := globalStatusInt(globalStats, innodbRedoLogCurrentLSNStatusKey)
	if err != nil {
		return innodbRedoLogStats{}, err
	}
	checkpointLSN, err := globalStatusInt(globalStats, innodbRedoLogCheckpointLSNStatusKey)
	if err != nil {
		return innodbRedoLogStats{}, err
	}
	return innodbRedoLogStats{
		currentLSN:    currentLSN,
		checkpointLSN: checkpointLSN,
		checkpointAge: currentLSN - checkpointLSN,
	}, nil
}

func globalStatusInt(globalStats map[string]string, key string) (int64, error) {
	value, ok := globalStats[key]
	if !ok {
		return 0, fmt.Errorf("missing global status variable %q", key)
	}
	parsed, err := parseInt(value)
	if err != nil {
		return 0, fmt.Errorf("failed to parse global status variable %q value %q: %w", key, value, err)
	}
	return parsed, nil
}

func (m *mySQLScraper) scrapeTableIoWaitsStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.tableIoWaitsMetricsEnabled() {
		return
	}

	tableIoWaitsStats, err := m.sqlclient.getTableIoWaitsStats()
	if err != nil {
		m.logger.Error("Failed to fetch table io_waits stats", zap.Error(err))
		errs.AddPartial(8, err)
		return
	}

	for i := range tableIoWaitsStats {
		s := tableIoWaitsStats[i]
		// counts
		m.mb.RecordMysqlTableIoWaitCountDataPoint(now, s.countDelete, metadata.AttributeIoWaitsOperationsDelete, s.name, s.schema)
		m.mb.RecordMysqlTableIoWaitCountDataPoint(now, s.countFetch, metadata.AttributeIoWaitsOperationsFetch, s.name, s.schema)
		m.mb.RecordMysqlTableIoWaitCountDataPoint(now, s.countInsert, metadata.AttributeIoWaitsOperationsInsert, s.name, s.schema)
		m.mb.RecordMysqlTableIoWaitCountDataPoint(now, s.countUpdate, metadata.AttributeIoWaitsOperationsUpdate, s.name, s.schema)

		// times
		m.mb.RecordMysqlTableIoWaitTimeDataPoint(
			now, s.timeDelete, metadata.AttributeIoWaitsOperationsDelete, s.name, s.schema,
		)
		m.mb.RecordMysqlTableIoWaitTimeDataPoint(
			now, s.timeFetch, metadata.AttributeIoWaitsOperationsFetch, s.name, s.schema,
		)
		m.mb.RecordMysqlTableIoWaitTimeDataPoint(
			now, s.timeInsert, metadata.AttributeIoWaitsOperationsInsert, s.name, s.schema,
		)
		m.mb.RecordMysqlTableIoWaitTimeDataPoint(
			now, s.timeUpdate, metadata.AttributeIoWaitsOperationsUpdate, s.name, s.schema,
		)
	}
}

func (m *mySQLScraper) scrapeIndexIoWaitsStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.indexIoWaitsMetricsEnabled() {
		return
	}

	indexIoWaitsStats, err := m.sqlclient.getIndexIoWaitsStats()
	if err != nil {
		m.logger.Error("Failed to fetch index io_waits stats", zap.Error(err))
		errs.AddPartial(8, err)
		return
	}

	for i := range indexIoWaitsStats {
		s := indexIoWaitsStats[i]
		// counts
		m.mb.RecordMysqlIndexIoWaitCountDataPoint(now, s.countDelete, metadata.AttributeIoWaitsOperationsDelete, s.name, s.schema, s.index)
		m.mb.RecordMysqlIndexIoWaitCountDataPoint(now, s.countFetch, metadata.AttributeIoWaitsOperationsFetch, s.name, s.schema, s.index)
		m.mb.RecordMysqlIndexIoWaitCountDataPoint(now, s.countInsert, metadata.AttributeIoWaitsOperationsInsert, s.name, s.schema, s.index)
		m.mb.RecordMysqlIndexIoWaitCountDataPoint(now, s.countUpdate, metadata.AttributeIoWaitsOperationsUpdate, s.name, s.schema, s.index)

		// times
		m.mb.RecordMysqlIndexIoWaitTimeDataPoint(
			now, s.timeDelete, metadata.AttributeIoWaitsOperationsDelete, s.name, s.schema, s.index,
		)
		m.mb.RecordMysqlIndexIoWaitTimeDataPoint(
			now, s.timeFetch, metadata.AttributeIoWaitsOperationsFetch, s.name, s.schema, s.index,
		)
		m.mb.RecordMysqlIndexIoWaitTimeDataPoint(
			now, s.timeInsert, metadata.AttributeIoWaitsOperationsInsert, s.name, s.schema, s.index,
		)
		m.mb.RecordMysqlIndexIoWaitTimeDataPoint(
			now, s.timeUpdate, metadata.AttributeIoWaitsOperationsUpdate, s.name, s.schema, s.index,
		)
	}
}

func (m *mySQLScraper) scrapeStatementEventsStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.statementEventsMetricsEnabled() {
		return
	}

	statementEventsStats, err := m.sqlclient.getStatementEventsStats()
	if err != nil {
		m.logger.Error("Failed to fetch statement events stats", zap.Error(err))
		errs.AddPartial(8, err)
		return
	}

	for i := range statementEventsStats {
		s := statementEventsStats[i]
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countCreatedTmpDiskTables, s.schema, s.digest, s.digestText, metadata.AttributeEventStateCreatedTmpDiskTables)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countCreatedTmpTables, s.schema, s.digest, s.digestText, metadata.AttributeEventStateCreatedTmpTables)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countErrors, s.schema, s.digest, s.digestText, metadata.AttributeEventStateErrors)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countNoIndexUsed, s.schema, s.digest, s.digestText, metadata.AttributeEventStateNoIndexUsed)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countRowsAffected, s.schema, s.digest, s.digestText, metadata.AttributeEventStateRowsAffected)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countRowsExamined, s.schema, s.digest, s.digestText, metadata.AttributeEventStateRowsExamined)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countRowsSent, s.schema, s.digest, s.digestText, metadata.AttributeEventStateRowsSent)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countSortMergePasses, s.schema, s.digest, s.digestText, metadata.AttributeEventStateSortMergePasses)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countSortRows, s.schema, s.digest, s.digestText, metadata.AttributeEventStateSortRows)
		m.mb.RecordMysqlStatementEventCountDataPoint(now, s.countWarnings, s.schema, s.digest, s.digestText, metadata.AttributeEventStateWarnings)

		m.mb.RecordMysqlStatementEventWaitTimeDataPoint(now, s.sumTimerWait, s.schema, s.digest, s.digestText)
	}
}

func (m *mySQLScraper) scrapeQueryExecutionTime(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.config.MetricsBuilderConfig.Metrics.MysqlQueryExecutionTime.Enabled {
		return
	}

	executionTime, err := m.sqlclient.getQueryExecutionTime()
	if err != nil {
		m.logger.Error("Failed to fetch query execution time", zap.Error(err))
		errs.AddPartial(1, err)
		return
	}
	m.mb.RecordMysqlQueryExecutionTimeDataPoint(now, executionTime)
}

func (m *mySQLScraper) scrapeActiveSessionCount(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.config.MetricsBuilderConfig.Metrics.MysqlSessionActiveCount.Enabled {
		return
	}

	activeSessionCount, err := m.sqlclient.getActiveSessionCount()
	if err != nil {
		m.logger.Error("Failed to fetch active session count", zap.Error(err))
		errs.AddPartial(1, err)
		return
	}
	m.mb.RecordMysqlSessionActiveCountDataPoint(now, activeSessionCount)
}

func (m *mySQLScraper) scrapeTableLockWaitEventStats(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	if !m.tableLockWaitEventMetricsEnabled() {
		return
	}

	tableLockWaitEventStats, err := m.sqlclient.getTableLockWaitEventStats()
	if err != nil {
		m.logger.Error("Failed to fetch index io_waits stats", zap.Error(err))
		errs.AddPartial(8, err)
		return
	}

	for i := range tableLockWaitEventStats {
		s := tableLockWaitEventStats[i]
		// read data points
		m.mb.RecordMysqlTableLockWaitReadCountDataPoint(now, s.countReadNormal, s.schema, s.name, metadata.AttributeReadLockTypeNormal)
		m.mb.RecordMysqlTableLockWaitReadCountDataPoint(now, s.countReadWithSharedLocks, s.schema, s.name, metadata.AttributeReadLockTypeWithSharedLocks)
		m.mb.RecordMysqlTableLockWaitReadCountDataPoint(now, s.countReadHighPriority, s.schema, s.name, metadata.AttributeReadLockTypeHighPriority)
		m.mb.RecordMysqlTableLockWaitReadCountDataPoint(now, s.countReadNoInsert, s.schema, s.name, metadata.AttributeReadLockTypeNoInsert)
		m.mb.RecordMysqlTableLockWaitReadCountDataPoint(now, s.countReadExternal, s.schema, s.name, metadata.AttributeReadLockTypeExternal)

		// read time data points
		m.mb.RecordMysqlTableLockWaitReadTimeDataPoint(now, s.sumTimerReadNormal, s.schema, s.name, metadata.AttributeReadLockTypeNormal)
		m.mb.RecordMysqlTableLockWaitReadTimeDataPoint(now, s.sumTimerReadWithSharedLocks, s.schema, s.name, metadata.AttributeReadLockTypeWithSharedLocks)
		m.mb.RecordMysqlTableLockWaitReadTimeDataPoint(now, s.sumTimerReadHighPriority, s.schema, s.name, metadata.AttributeReadLockTypeHighPriority)
		m.mb.RecordMysqlTableLockWaitReadTimeDataPoint(now, s.sumTimerReadNoInsert, s.schema, s.name, metadata.AttributeReadLockTypeNoInsert)
		m.mb.RecordMysqlTableLockWaitReadTimeDataPoint(now, s.sumTimerReadExternal, s.schema, s.name, metadata.AttributeReadLockTypeExternal)

		// write data points
		m.mb.RecordMysqlTableLockWaitWriteCountDataPoint(now, s.countWriteAllowWrite, s.schema, s.name, metadata.AttributeWriteLockTypeAllowWrite)
		m.mb.RecordMysqlTableLockWaitWriteCountDataPoint(now, s.countWriteConcurrentInsert, s.schema, s.name, metadata.AttributeWriteLockTypeConcurrentInsert)
		m.mb.RecordMysqlTableLockWaitWriteCountDataPoint(now, s.countWriteLowPriority, s.schema, s.name, metadata.AttributeWriteLockTypeLowPriority)
		m.mb.RecordMysqlTableLockWaitWriteCountDataPoint(now, s.countWriteNormal, s.schema, s.name, metadata.AttributeWriteLockTypeNormal)
		m.mb.RecordMysqlTableLockWaitWriteCountDataPoint(now, s.countWriteExternal, s.schema, s.name, metadata.AttributeWriteLockTypeExternal)

		// write time data points
		m.mb.RecordMysqlTableLockWaitWriteTimeDataPoint(now, s.sumTimerWriteAllowWrite, s.schema, s.name, metadata.AttributeWriteLockTypeAllowWrite)
		m.mb.RecordMysqlTableLockWaitWriteTimeDataPoint(now, s.sumTimerWriteConcurrentInsert, s.schema, s.name, metadata.AttributeWriteLockTypeConcurrentInsert)
		m.mb.RecordMysqlTableLockWaitWriteTimeDataPoint(now, s.sumTimerWriteLowPriority, s.schema, s.name, metadata.AttributeWriteLockTypeLowPriority)
		m.mb.RecordMysqlTableLockWaitWriteTimeDataPoint(now, s.sumTimerWriteNormal, s.schema, s.name, metadata.AttributeWriteLockTypeNormal)
		m.mb.RecordMysqlTableLockWaitWriteTimeDataPoint(now, s.sumTimerWriteExternal, s.schema, s.name, metadata.AttributeWriteLockTypeExternal)
	}
}

func (m *mySQLScraper) scrapeReplicaStatusStats(now pcommon.Timestamp) {
	if !m.replicaStatusMetricsEnabled() {
		return
	}

	replicaStatusStats, err := m.sqlclient.getReplicaStatusStats(m.detectedVersion.supportsReplicaStatus())
	if err != nil {
		m.logger.Info("Failed to fetch replica status stats", zap.Error(err))
		return
	}

	for i := range replicaStatusStats {
		s := replicaStatusStats[i]

		if s.secondsBehindSource.Valid {
			m.mb.RecordMysqlReplicaTimeBehindSourceDataPoint(now, s.secondsBehindSource.Int64)
		}

		m.mb.RecordMysqlReplicaSQLDelayDataPoint(now, s.sqlDelay)
		m.mb.RecordMysqlReplicaThreadRunningDataPoint(now, replicaThreadRunningValue(s.replicaIORunning), metadata.AttributeMysqlReplicaThreadTypeIo, s.channelName)
		m.mb.RecordMysqlReplicaThreadRunningDataPoint(now, replicaThreadRunningValue(s.replicaSQLRunning), metadata.AttributeMysqlReplicaThreadTypeSQL, s.channelName)
	}
}

func replicaThreadRunningValue(status string) int64 {
	if strings.EqualFold(status, "yes") {
		return 1
	}
	return 0
}

func (m *mySQLScraper) recordReplicaOpenTempTables(now pcommon.Timestamp, globalStats map[string]string, errs *scrapererror.ScrapeErrors) {
	if !m.config.MetricsBuilderConfig.Metrics.MysqlReplicaTempTableOpen.Enabled {
		return
	}
	for _, key := range []string{"Replica_open_temp_tables", "Slave_open_temp_tables"} {
		v, ok := globalStats[key]
		if !ok {
			continue
		}
		val, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			m.logger.Warn("Replica open temporary tables global status is not an integer", zap.String("key", key), zap.String("value", v), zap.Error(err))
			errs.AddPartial(1, err)
			return
		}
		m.mb.RecordMysqlReplicaTempTableOpenDataPoint(now, val)
		return
	}
}

func (m *mySQLScraper) scrapeTopQueries(now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	queries, skipped, err := m.sqlclient.getTopQueries(m.config.TopQueryCollection.MaxQuerySampleCount, m.config.TopQueryCollection.LookbackTime, m.detectedVersion.supportsQuerySampleText())
	if err != nil {
		if len(queries) == 0 {
			m.logger.Error("Failed to fetch top queries", zap.Error(err))
			errs.AddPartial(1, err)
			return
		}
		m.logger.Warn("some top query rows were skipped",
			zap.Int("skipped_rows", skipped),
			zap.Error(err))
		errs.AddPartial(skipped, err)
	}

	// Drop rows without digest_text before diffing and ranking. MySQL aggregates statements that
	// overflow performance_schema_digests_size into a single row with NULL schema, digest and
	// digest_text; that row cannot be obfuscated or attributed to a query and would otherwise
	// occupy a top_query_count slot.
	fetched := len(queries)
	queries = slices.DeleteFunc(queries, func(q topQuery) bool { return q.digestText == "" })
	if droppedQueries := fetched - len(queries); droppedQueries > 0 {
		m.logger.Debug("dropped top queries due to missing digest_text",
			zap.Int("count", droppedQueries))
	}

	sumTimerWaitNsDiff := make([]int64, len(queries))
	for i, q := range queries {
		if cached, diff := m.cacheAndDiff(q.schemaName, q.digest, "sum_timer_wait", q.sumTimerWaitNs); cached && diff > 0 {
			sumTimerWaitNsDiff[i] = diff
		}
	}

	// sort the rows based on the sumTimerWaitNsDiff in descending order,
	// only report first T(T=topQueryCount) rows.
	queries = sortTopQueries(queries, sumTimerWaitNsDiff, m.config.TopQueryCollection.TopQueryCount)

	// sort the totalElapsedTimeDiffs in descending order as well
	sort.Slice(sumTimerWaitNsDiff, func(i, j int) bool { return sumTimerWaitNsDiff[i] > sumTimerWaitNsDiff[j] })

	m.lastExecutionTimestamp = now.AsTime()

	for i, q := range queries {
		// skip the rest queries due to desc order
		if sumTimerWaitNsDiff[i] == 0 {
			break
		}

		sumTimerWaitVal := float64(sumTimerWaitNsDiff[i]) / 1_000_000_000.0 // convert nanoseconds to seconds

		cached, countStarVal := m.cacheAndDiff(q.schemaName, q.digest, "count_star", q.countStar)
		if !cached {
			countStarVal = 0
		}

		cachedExamined, rowsExaminedVal := m.cacheAndDiff(q.schemaName, q.digest, "sum_rows_examined", q.sumRowsExamined)
		if !cachedExamined {
			rowsExaminedVal = 0
		}
		cachedSent, rowsSentVal := m.cacheAndDiff(q.schemaName, q.digest, "sum_rows_sent", q.sumRowsSent)
		if !cachedSent {
			rowsSentVal = 0
		}

		obfuscatedQuery, err := m.obfuscator.obfuscateSQLString(q.digestText)
		if err != nil {
			m.logger.Error("Failed to obfuscate query", zap.Error(err))
		}

		var queryPlan string

		queryPlanCacheID := m.getQueryPlanCacheID(q.digest, q.digestText)

		// querySampleText is "" when the fallback template was used (MySQL <8 / MariaDB).
		// Skip EXPLAIN in that case — there is no sample statement to explain.
		if q.digest != "" && q.querySampleText != "" {
			queryPlan = m.retrieveQueryPlan(q.digestText, q.querySampleText, q.schemaName, q.digest, queryPlanCacheID)
		}

		queryPlanHash := ""
		if queryPlan != "" {
			queryPlanHash = queryPlanCacheID
		}

		m.lb.RecordDbServerTopQueryEvent(
			context.Background(),
			now,
			metadata.AttributeDbSystemNameMysql,
			q.schemaName,
			obfuscatedQuery,
			queryPlan,
			queryPlanHash,
			q.digest,
			countStarVal,
			sumTimerWaitVal,
			rowsExaminedVal,
			rowsSentVal,
		)

		// A statement with no plan available gets no record rather than one carrying an empty plan.
		// events_statements_summary_by_digest is keyed by schema and digest, so these rows cannot
		// repeat a plan and need no deduplication.
		if m.config.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled && queryPlan != "" {
			m.lb.RecordDbServerQueryPlanEvent(
				context.Background(),
				now,
				metadata.AttributeDbSystemNameMysql,
				queryPlanHash,
				q.schemaName,
				metadata.AttributeMysqlQueryPlanSourceDbServerTopQuery,
				queryPlan,
			)
		}
	}
}

func (m *mySQLScraper) scrapeQuerySamples(_ context.Context, now pcommon.Timestamp, errs *scrapererror.ScrapeErrors) {
	samples, err := m.sqlclient.getQuerySamples(m.config.QuerySampleCollection.MaxRowsPerQuery, m.detectedVersion.supportsProcesslist(), m.detectedVersion.supportsDataLockWaits())
	if err != nil {
		m.logger.Error("Failed to fetch query samples", zap.Error(err))
		errs.AddPartial(1, err)
		return
	}

	droppedSamples := 0

	// The boot time anchors every lock wait in this batch, so it is resolved
	// once per scrape, and only when a sample actually carries one -- engines
	// where blocking isn't measured never pay for the lookup. A failure leaves
	// mysql.blocking.start_time empty rather than failing the whole scrape.
	var serverBootTime time.Time
	if anyLockWaitSampled(samples) {
		bootTime, bootErr := m.sqlclient.getServerBootTime()
		if bootErr != nil {
			m.logger.Warn("Failed to resolve server boot time; mysql.blocking.start_time will be empty", zap.Error(bootErr))
		} else {
			serverBootTime = bootTime
		}
	}

	// Sessions running the same statement share a plan, and db.server.query_plan identifies a plan by
	// database and plan hash, so one record per key covers every sample that references it. Scoped to
	// this scrape so each emitted batch carries the plans its samples point at.
	var recordedPlans map[string]struct{}
	if m.config.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled {
		recordedPlans = make(map[string]struct{})
	}

	for i := range samples {
		sample := &samples[i]
		// An idle blocker is kept even with no statement text. Its last command
		// can be one that performance_schema records with a NULL SQL_TEXT --
		// COM_STMT_CLOSE, COM_INIT_DB, COM_PING, COM_RESET_CONNECTION -- and
		// COM_STMT_CLOSE in particular ends every prepared statement, so it is
		// the normal case for application drivers rather than an edge case.
		// These rows are sampled solely so waiters' blocker ids resolve to a
		// session, and session id, user and client identify the blocker even
		// when its text is unavailable; dropping them puts back the
		// "(unknown session)" the blocker branch in querySample.tmpl exists to
		// remove. Every other text-less row is still dropped, as it carries no
		// activity worth reporting.
		if sample.digestText == "" && sample.sessionStatus != sessionStatusIdleBlocker {
			droppedSamples++
			continue
		}

		clientAddress := sample.processlistHost
		clientPort := int64(sample.clientPort)
		networkPeerAddress := clientAddress
		networkPeerPort := clientPort

		// Skipped for a text-less idle blocker: there is nothing to obfuscate,
		// and the obfuscator reports empty input as an error.
		var obfuscatedQuery string
		if sample.digestText != "" {
			var obfErr error
			obfuscatedQuery, obfErr = m.obfuscator.obfuscateSQLString(sample.digestText)
			if obfErr != nil {
				m.logger.Error("Failed to obfuscate query", zap.Error(obfErr))
			}
		}

		// Use context.Background() as the default (not the scraper ctx) so that log
		// records carry empty trace/span IDs when no application traceparent is present.
		// This prevents the collector's own internal scrape span from being stamped onto
		// query-sample records. If the sample carries a W3C traceparent, extract the
		// application's trace context from it.
		recordCtx := context.Background()
		if sample.traceparent != "" {
			var tpErr error
			recordCtx, tpErr = contextWithTraceparent(sample.traceparent)
			if tpErr != nil {
				m.logger.Warn("Invalid traceparent; omitting trace context", zap.String("presented-traceparent", sample.traceparent), zap.String("db.query.digest", sample.digest), zap.Error(tpErr))
			}
		}

		var queryPlan string

		queryPlanCacheID := m.getQueryPlanCacheID(sample.digest, sample.digestText)

		if sample.digest != "" {
			queryPlan = m.retrieveQueryPlan(sample.digestText, sample.sqlText, sample.processlistDB, sample.digest, queryPlanCacheID)
		}

		queryPlanHash := ""
		if queryPlan != "" {
			queryPlanHash = queryPlanCacheID
		}

		waitTime := m.sanitizeWaitTime(sample.waitTime)
		blockerDetailsJSON, blockerCount := m.deriveBlockingCount(sample.blockerDetails)
		blockingStartTime := deriveBlockingStartTime(serverBootTime, now.AsTime(), sample.blockingStatementTimerStart)

		m.lb.RecordDbServerQuerySampleEvent(
			recordCtx,
			now,
			metadata.AttributeDbSystemNameMysql,
			sample.threadID,
			sample.processlistUser,
			sample.processlistDB,
			sample.processlistCommand,
			sample.processlistState,
			obfuscatedQuery,
			sample.digest,
			queryPlan,
			queryPlanHash,
			sample.eventID,
			sample.waitEventType,
			sample.waitEvent,
			sample.waitType,
			sample.sessionStatus,
			sample.sessionID,
			sample.statementTimerWait,
			waitTime,
			clientAddress,
			clientPort,
			networkPeerAddress,
			networkPeerPort,
			sample.clientName,
			blockerCount,
			blockerDetailsJSON,
			blockingStartTime,
			sample.blockingLockMode,
			sample.blockingLockType,
			sample.blockingObjectSchema,
			sample.blockingObjectName,
			sample.statementEventID,
		)

		// The plan describes the statement rather than this execution of it, so it carries neither the
		// sample's trace context nor its session attributes.
		if recordedPlans != nil && queryPlan != "" {
			planKey := createCacheKey(sample.processlistDB, queryPlanHash)
			if _, recorded := recordedPlans[planKey]; !recorded {
				recordedPlans[planKey] = struct{}{}
				m.lb.RecordDbServerQueryPlanEvent(
					context.Background(),
					now,
					metadata.AttributeDbSystemNameMysql,
					queryPlanHash,
					sample.processlistDB,
					metadata.AttributeMysqlQueryPlanSourceDbServerQuerySample,
					queryPlan,
				)
			}
		}
	}

	if droppedSamples > 0 {
		m.logger.Warn("dropped query samples due to missing digest_text",
			zap.Int("count", droppedSamples))
	}
}

func (m *mySQLScraper) getQueryPlanCacheID(digest, digestText string) string {
	if !m.detectedVersion.supportsQuerySampleText() {
		// Use the digestTextHash as plan key for MySQL versions < 8 and Mariadb since digest is not available consistently in those versions.
		return getDigestTextHash(digestText)
	}
	return digest
}

func (m *mySQLScraper) retrieveQueryPlan(queryDigestText, querySampleText, schemaOrDbName, digest, digestTextHash string) string {
	var queryPlan string
	var ok bool
	cacheKey := createCacheKey(schemaOrDbName, digestTextHash)
	if queryPlan, ok = m.queryPlanCache.Get(cacheKey); !ok {
		// attempt to explain the query
		queryPlan = m.sqlclient.explainQuery(queryDigestText, querySampleText, schemaOrDbName, digest, m.logger)
		if queryPlan == "" {
			m.logger.Debug("query plan not available", zap.String("digest", digest), zap.String("digest_text", queryDigestText))
		} else {
			// Obfuscate the plan
			var obfErr error
			queryPlan, obfErr = m.obfuscator.obfuscatePlan(queryPlan)
			if obfErr != nil {
				// Obfuscation returned an error, log it. We cannot publish the unobfuscated plan as it may contain sensitive data
				m.logger.Error("Failed to obfuscate query plan", zap.Error(obfErr))
			}
		}
		// add the obfuscated plan to the cache so we can use it again
		m.queryPlanCache.Add(cacheKey, queryPlan)
	}
	return queryPlan
}

func createCacheKey(dbName, digestTextHash string) string {
	return dbName + "-" + digestTextHash
}

func getDigestTextHash(digestText string) string {
	sum := sha256.Sum256([]byte(digestText))
	return hex.EncodeToString(sum[:])
}

// maxPlausibleWaitSeconds bounds mysql.events_waits_current.timer_wait.
// Backstop for an observed Aurora MySQL overflow (redo_log_flush wait) where
// the reading is exactly 2^64 picoseconds: a small negative difference
// wrapping in unsigned arithmetic in the server-computed TIMER_WAIT of an
// in-progress wait. This is not a growth problem, so do not raise the ceiling
// for it; 0 is close to the true value. Set generously above any legitimate
// wait -- including long lock waits during real blocking incidents, which
// mysql.blocking.* surfaces and must not be zeroed -- so this only ever
// catches the wrap case, not slow-but-real waits.
const maxPlausibleWaitSeconds = 86400.0

// sanitizeWaitTime clamps an implausible mysql.events_waits_current.timer_wait
// reading to zero. Deliberately has no notion of wait category: it's a
// mechanism-agnostic plausibility backstop, not a diagnosis of why a given
// reading is wrong. Logged at Debug: the wrap is a server quirk operators
// cannot act on, and a stuck session would otherwise log every scrape.
func (m *mySQLScraper) sanitizeWaitTime(waitTime float64) float64 {
	if waitTime > maxPlausibleWaitSeconds {
		m.logger.Debug("Discarding implausible mysql.events_waits_current.timer_wait reading",
			zap.Float64("timer_wait_seconds", waitTime))
		return 0
	}
	return waitTime
}

// blockingStartTimeSkewAllowance is how far past the scrape time a derived
// blocking start time may land before it is treated as implausible rather than
// as clock skew between the collector and the database.
const blockingStartTimeSkewAllowance = time.Minute

// anyLockWaitSampled reports whether any sample in the batch is waiting on a
// lock, i.e. whether resolving the server boot time is worth a round trip.
func anyLockWaitSampled(samples []querySample) bool {
	for i := range samples {
		if samples[i].blockingStatementTimerStart > 0 {
			return true
		}
	}
	return false
}

// deriveBlockingStartTime converts the picosecond Performance Schema timer at
// which a waiting statement started into an absolute RFC3339 UTC timestamp,
// relative to the scrape time. Returns an empty string when the session isn't
// waiting on a lock, blocking isn't measurable on this engine/version, the boot
// time couldn't be resolved, or the result isn't a plausible timestamp -- all of
// which mysql.blocking.start_time documents as empty.
func deriveBlockingStartTime(serverBootTime, scrapeTime time.Time, statementTimerStart uint64) string {
	if statementTimerStart == 0 || serverBootTime.IsZero() {
		return ""
	}
	// Picoseconds to nanoseconds; the sub-nanosecond remainder is irrelevant at
	// the whole-second resolution consumers correlate on.
	elapsed := time.Duration(statementTimerStart/1000) * time.Nanosecond
	startTime := serverBootTime.Add(elapsed)
	// A statement cannot have started after the scrape read it. This happens
	// when the anchor and the timer disagree -- a clock step larger than
	// serverBootTimeDriftTolerance moved the anchor, or the picosecond timer
	// wrapped, which a BIGINT UNSIGNED does after roughly 213 days of uptime.
	// Reporting nothing beats reporting a timestamp consumers would key events
	// on. The scrape time is the collector's, so allow for modest skew against
	// the server clock rather than comparing exactly.
	if startTime.After(scrapeTime.Add(blockingStartTimeSkewAllowance)) {
		return ""
	}
	return startTime.Format(time.RFC3339)
}

// blockerJSONEntry is one element of the raw blockers JSON produced by
// querySample.tmpl. SessionID is nil when that blocker's PROCESSLIST_ID
// couldn't be resolved (a LEFT JOIN miss, e.g. the blocker disconnected
// between reads).
type blockerJSONEntry struct {
	ThreadID  int64  `json:"thread_id"`
	SessionID *int64 `json:"session_id"`
}

// deriveBlockingCount parses the raw blockers JSON and returns the
// normalized JSON to emit as mysql.blocking.blocker.details and the blocker
// count for mysql.blocking.blocker.count. An empty input means blocking
// isn't measurable on this engine/version (MariaDB, MySQL <8.0.14) and is
// passed through as-is rather than normalized to "[]", so "not measured"
// stays distinguishable from "measured and not blocked". Malformed JSON is
// treated as "not blocked" rather than propagated.
func (m *mySQLScraper) deriveBlockingCount(blockersJSON string) (normalizedBlockersJSON string, blockerCount int64) {
	if blockersJSON == "" {
		return "", 0
	}
	var blockers []blockerJSONEntry
	if err := json.Unmarshal([]byte(blockersJSON), &blockers); err != nil {
		m.logger.Warn("Failed to parse mysql.blocking.blocker.details; treating as not blocked", zap.Error(err))
		return "[]", 0
	}
	if len(blockers) == 0 {
		return "[]", 0
	}
	normalized, err := json.Marshal(blockers)
	if err != nil {
		m.logger.Warn("Failed to re-marshal mysql.blocking.blocker.details; treating as not blocked", zap.Error(err))
		return "[]", 0
	}
	return string(normalized), int64(len(blockers))
}

// contextWithTraceparent extracts a W3C TraceContext traceparent from the given
// string and returns a new context.Background()-based context carrying the
// resulting span context. On failure (invalid or absent traceparent), returns
// an undecorated context.Background() and a non-nil error.
func contextWithTraceparent(traceparent string) (context.Context, error) {
	newCtx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{
		"traceparent": traceparent,
	})
	if trace.SpanContextFromContext(newCtx).IsValid() {
		return newCtx, nil
	}
	return context.Background(), errors.New("no valid span context extracted from traceparent")
}

func addPartialIfError(errors *scrapererror.ScrapeErrors, err error) {
	if err != nil {
		errors.AddPartial(1, err)
	}
}

func (m *mySQLScraper) recordInnodbRowLockWaitDurationAvg(now pcommon.Timestamp, value string) error {
	waitTimeMillis, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fmt.Errorf("failed to parse float64 for MysqlInnodbRowLockWaitDurationAvg, value was %s: %w", value, err)
	}
	m.mb.RecordMysqlInnodbRowLockWaitDurationAvgDataPoint(now, waitTimeMillis/1000)
	return nil
}

func (m *mySQLScraper) recordInnodbRowLockWaitDurationMax(now pcommon.Timestamp, value string) error {
	waitTimeMillis, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fmt.Errorf("failed to parse float64 for MysqlInnodbRowLockWaitDurationMax, value was %s: %w", value, err)
	}
	m.mb.RecordMysqlInnodbRowLockWaitDurationMaxDataPoint(now, waitTimeMillis/1000)
	return nil
}

func (m *mySQLScraper) recordDataPages(now pcommon.Timestamp, globalStats map[string]string, errors *scrapererror.ScrapeErrors) {
	dirty, err := parseInt(globalStats["Innodb_buffer_pool_pages_dirty"])
	if err != nil {
		errors.AddPartial(2, err) // we need dirty to calculate free, so 2 data points lost here
		return
	}
	m.mb.RecordMysqlBufferPoolDataPagesDataPoint(now, dirty, metadata.AttributeBufferPoolDataDirty)

	data, err := parseInt(globalStats["Innodb_buffer_pool_pages_data"])
	if err != nil {
		errors.AddPartial(1, err)
		return
	}
	m.mb.RecordMysqlBufferPoolDataPagesDataPoint(now, data-dirty, metadata.AttributeBufferPoolDataClean)
}

func (m *mySQLScraper) recordDataUsage(now pcommon.Timestamp, globalStats map[string]string, errors *scrapererror.ScrapeErrors) {
	dirty, err := parseInt(globalStats["Innodb_buffer_pool_bytes_dirty"])
	if err != nil {
		errors.AddPartial(2, err) // we need dirty to calculate free, so 2 data points lost here
		return
	}
	m.mb.RecordMysqlBufferPoolUsageDataPoint(now, dirty, metadata.AttributeBufferPoolDataDirty)

	data, err := parseInt(globalStats["Innodb_buffer_pool_bytes_data"])
	if err != nil {
		errors.AddPartial(1, err)
		return
	}
	m.mb.RecordMysqlBufferPoolUsageDataPoint(now, data-dirty, metadata.AttributeBufferPoolDataClean)
}

// parseInt converts string to int64.
func parseInt(value string) (int64, error) {
	return strconv.ParseInt(value, 10, 64)
}

// cacheAndDiff store row(in int) with schema name and digest variables
// (1) returns true if the key is cached before
// (2) returns positive value if the value is larger than the cached value
func (m *mySQLScraper) cacheAndDiff(schemaName, digest, column string, val int64) (bool, int64) {
	if val < 0 {
		return false, 0
	}

	key := schemaName + "-" + digest + "-" + column

	cached, ok := m.cache.Get(key)
	if !ok {
		m.cache.Add(key, val)
		return false, val
	}

	if val > cached {
		m.cache.Add(key, val)
		return true, val - cached
	}

	// val < cached means the DB counter was reset (e.g. after a DB restart).
	// Treat the current value as the full diff since the reset and refresh the cache.
	if val < cached {
		m.cache.Add(key, val)
		return true, val
	}

	return true, 0
}

// sortTopQueries sorts the top queries based on the `values` slice in descending order and returns the first M(M=maximum) queries
// Input: (row: [query1, query2, query3], values: [100, 10, 1000], maximum: 2
// Expected Output: (row: [query3, query1])
func sortTopQueries(queries []topQuery, values []int64, maximum uint64) []topQuery {
	results := make([]topQuery, 0)

	if len(queries) == 0 ||
		len(values) == 0 ||
		len(queries) != len(values) ||
		maximum <= 0 {
		return []topQuery{}
	}
	pq := make(priorityqueue.PriorityQueue[topQuery, int64], len(queries))
	for i, q := range queries {
		value := values[i]
		pq[i] = &priorityqueue.QueueItem[topQuery, int64]{
			Value:    q,
			Priority: value,
			Index:    i,
		}
	}
	heap.Init(&pq)

	for pq.Len() > 0 && len(results) < int(maximum) {
		item, ok := heap.Pop(&pq).(*priorityqueue.QueueItem[topQuery, int64])
		if !ok {
			break
		}
		results = append(results, item.Value)
	}
	return results
}
