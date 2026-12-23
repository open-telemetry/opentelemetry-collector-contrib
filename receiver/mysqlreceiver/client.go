// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver"

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"net"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"

	// also registers the mysql driver
	"github.com/go-sql-driver/mysql"
	"github.com/hashicorp/go-version"
	"go.opentelemetry.io/collector/component"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"
)

// dbProduct identifies the database product (MySQL or MariaDB).
type dbProduct int

const (
	dbProductMySQL dbProduct = iota
	dbProductMariaDB
)

// minMySQLReplicaStatusVersion is the MySQL version at which SHOW REPLICA STATUS
// replaced SHOW SLAVE STATUS. Initialized at package load; panics on bad literal.
var minMySQLReplicaStatusVersion = version.Must(version.NewVersion("8.0.22"))

// minMySQLPerfSchemaLogStatusVersion is the MySQL version at which
// performance_schema.log_status was introduced.
var minMySQLPerfSchemaLogStatusVersion = version.Must(version.NewVersion("8.0.11"))

// minMySQLGlobalStatusRedoLogVersion is the MySQL version at which the
// structured InnoDB redo-log status variables were added to SHOW GLOBAL STATUS.
var minMySQLGlobalStatusRedoLogVersion = version.Must(version.NewVersion("8.0.30"))

// minMySQLDataLockWaitsVersion is the first MySQL version on which the
// data_lock_waits blocker query in querySample.tmpl can run. data_lock_waits
// itself exists from 8.0.11, but the query correlates a derived table with the
// outer thread row, and MySQL only supports outer references inside derived
// tables from 8.0.14. On 8.0.11-8.0.13 the whole query sample statement fails
// at prepare time with "Unknown column 'thread.thread_id'". Absent on all
// MariaDB versions.
var minMySQLDataLockWaitsVersion = version.Must(version.NewVersion("8.0.14"))

type innodbRedoLogStatsSource int

const (
	innodbRedoLogStatsSourceUnsupported innodbRedoLogStatsSource = iota
	innodbRedoLogStatsSourceGlobalStatus
	innodbRedoLogStatsSourceLogStatus
)

// dbVersion holds the parsed database version and product identity.
// Capability predicates keep version-specific branching out of callers.
type dbVersion struct {
	product dbProduct
	version *version.Version
}

// isValid reports whether a version was successfully detected.
func (v dbVersion) isValid() bool {
	return v.version != nil
}

// productString returns a human-readable product name for logging.
func (v dbVersion) productString() string {
	if v.product == dbProductMariaDB {
		return "MariaDB"
	}
	return "MySQL"
}

// systemName returns the db.system.name value following OpenTelemetry semantic
// conventions, sourced from the semconv package so the values stay tied to the
// spec. This is distinct from productString, which is intended for
// human-readable logging.
func (v dbVersion) systemName() string {
	if v.product == dbProductMariaDB {
		return semconv.DBSystemNameMariaDB.Value.AsString()
	}
	return semconv.DBSystemNameMySQL.Value.AsString()
}

// supportsQuerySampleText reports whether the server's
// performance_schema.events_statements_summary_by_digest table includes the
// query_sample_text column, introduced in MySQL 8.0.3. Absent on MySQL <8.0.3
// and all MariaDB versions.
var minMySQLQuerySampleTextVersion = version.Must(version.NewVersion("8.0.3"))

func (v dbVersion) supportsQuerySampleText() bool {
	if !v.isValid() {
		return false
	}
	return v.product == dbProductMySQL && !v.version.LessThan(minMySQLQuerySampleTextVersion)
}

// supportsStatementDigest reports whether the server has the STATEMENT_DIGEST()
// function, introduced in MySQL 8.0.4. Absent on MySQL <8.0.4 and all MariaDB
// versions.
var minMySQLStatementDigestVersion = version.Must(version.NewVersion("8.0.4"))

func (v dbVersion) supportsStatementDigest() bool {
	if !v.isValid() {
		return false
	}
	return v.product == dbProductMySQL && !v.version.LessThan(minMySQLStatementDigestVersion)
}

// supportsReplicaStatus reports whether the server uses SHOW REPLICA STATUS
// (MySQL 8.0.22+). Older MySQL versions and all MariaDB versions use the
// deprecated SHOW SLAVE STATUS syntax.
func (v dbVersion) supportsReplicaStatus() bool {
	if !v.isValid() {
		return false
	}
	return v.product == dbProductMySQL && !v.version.LessThan(minMySQLReplicaStatusVersion)
}

// supportsProcesslist reports whether performance_schema.processlist is available
// (MySQL 8.0.22+). This table exposes HOST as "host:port" for TCP/IP connections,
// enabling population of client.port and network.peer.port on query sample events.
//
// The only alternative source that exposes host:port is information_schema.PROCESSLIST,
// but it is not used: its implementation iterates active threads while holding a global
// mutex (same as SHOW PROCESSLIST), which has negative performance consequences on busy
// systems. It was also deprecated in MySQL 8.0, removed in MySQL 9.0, and was already
// removed from this receiver in a prior change. performance_schema.processlist is
// lock-free and reads directly from Performance Schema data structures.
//
// As a result, client.port and network.peer.port remain 0 on MariaDB (all versions)
// and MySQL < 8.0.22, where this table is not available.
func (v dbVersion) supportsProcesslist() bool {
	if !v.isValid() {
		return false
	}
	return v.product == dbProductMySQL && !v.version.LessThan(minMySQLReplicaStatusVersion)
}

// supportsDataLockWaits reports whether the data_lock_waits blocker query can
// run (MySQL 8.0.14+ only, never on MariaDB; see minMySQLDataLockWaitsVersion
// for why not 8.0.11). This gates the
// mysql.blocking.blocker.details/blocker.count attributes on
// db.server.query_sample: on MySQL <8.0.14 and all MariaDB versions,
// identifying a blocking session's thread/session ID requires
// information_schema.INNODB_TRX/INNODB_LOCK_WAITS, both of which require the
// global PROCESS privilege (confirmed via live testing against MySQL 5.7.44
// and MariaDB 10.5.29) -- the same class of dependency this receiver already
// avoids for data_lock_waits itself. Rather than reintroduce that failure
// mode for unprivileged monitoring users, blocker.details reports an empty
// string ("not measured") and blocker.count reports 0 on those versions.
func (v dbVersion) supportsDataLockWaits() bool {
	if !v.isValid() {
		return false
	}
	if v.product == dbProductMariaDB {
		return false
	}
	return !v.version.LessThan(minMySQLDataLockWaitsVersion)
}

func (v dbVersion) supportsInnodbRedoLogStats() bool {
	return v.innodbRedoLogStatsSource() != innodbRedoLogStatsSourceUnsupported
}

func (v dbVersion) requiresBackupAdminForInnodbRedoLogStats() bool {
	return v.innodbRedoLogStatsSource() == innodbRedoLogStatsSourceLogStatus
}

func (v dbVersion) innodbRedoLogStatsSource() innodbRedoLogStatsSource {
	if !v.isValid() || v.product != dbProductMySQL {
		return innodbRedoLogStatsSourceUnsupported
	}
	if !v.version.LessThan(minMySQLGlobalStatusRedoLogVersion) {
		return innodbRedoLogStatsSourceGlobalStatus
	}
	if !v.version.LessThan(minMySQLPerfSchemaLogStatusVersion) {
		return innodbRedoLogStatsSourceLogStatus
	}
	return innodbRedoLogStatsSourceUnsupported
}

type client interface {
	Connect() error
	checkDBAvailability() error
	getDBVersion() dbVersion
	getGlobalStats() (map[string]string, error)
	getInnodbStats() (map[string]string, error)
	getInnodbTransactionStats() (innodbTransactionStats, error)
	getQueryExecutionTime() (float64, error)
	getActiveSessionCount() (int64, error)
	getInnodbRedoLogStatsFromLogStatus() (innodbRedoLogStats, error)
	getTableStats() ([]tableStats, error)
	getAutoIncrementStats() ([]autoIncrementStats, error)
	getTableIoWaitsStats() ([]tableIoWaitsStats, error)
	getIndexIoWaitsStats() ([]indexIoWaitsStats, error)
	getStatementEventsStats() ([]statementEventStats, error)
	getTableLockWaitEventStats() ([]tableLockWaitEventStats, error)
	// supportsReplicaStatus controls whether SHOW REPLICA STATUS or the
	// deprecated SHOW SLAVE STATUS is used.
	getReplicaStatusStats(supportsReplicaStatus bool) ([]replicaStatusStats, error)
	// supportsSampleText controls top-query template selection (MySQL 8+ vs fallback).
	getTopQueries(topN, lookback uint64, supportsSampleText bool) ([]topQuery, int, error)
	// supportsProcesslist controls whether the performance_schema.processlist JOIN
	// is included to populate client.port and network.peer.port (MySQL 8.0.22+).
	// supportsDataLockWaits controls whether mysql.blocking.blocker.details/
	// blocker.count are populated from performance_schema.data_lock_waits
	// (MySQL 8.0.14+ only).
	getQuerySamples(limit uint64, supportsProcesslist, supportsDataLockWaits bool) ([]querySample, error)
	// getServerBootTime anchors the picosecond timers on query samples to wall clock.
	getServerBootTime() (time.Time, error)
	explainQuery(digestText, sampleStatement, schema, digest string, logger *zap.Logger) string
	Close() error
}

type mySQLClient struct {
	client                         *sql.DB
	database                       string
	explainProcedure               string
	statementEventsDigestTextLimit int
	statementEventsLimit           int
	statementEventsTimeLimit       time.Duration
	dbVersion                      dbVersion
	// serverBootTime is zero until first resolved; see getServerBootTime.
	serverBootTime time.Time
	// databaseFilter limits the statement events, top queries and query samples
	// to the allowed databases in the query, before it limits the rows.
	databaseFilter databaseFilter
}

// serverBootTimeDriftTolerance is how far a new boot time reading may sit from
// the cached one before replacing it. Readings of a running server agree to
// microseconds, so anything near this is a restart, which invalidates the old
// anchor.
const serverBootTimeDriftTolerance = 2 * time.Second

type ioWaitsStats struct {
	schema      string
	name        string
	countDelete int64
	countFetch  int64
	countInsert int64
	countUpdate int64
	timeDelete  int64
	timeFetch   int64
	timeInsert  int64
	timeUpdate  int64
}

type tableIoWaitsStats struct {
	ioWaitsStats
}

type indexIoWaitsStats struct {
	ioWaitsStats
	index string
}

type tableStats struct {
	schema           string
	name             string
	rows             int64
	averageRowLength int64
	dataLength       int64
	indexLength      int64
}

type autoIncrementStats struct {
	schema           string
	table            string
	column           string
	currentValue     float64
	maxValue         float64
	utilizationRatio float64
}

type innodbTransactionStats struct {
	historyListLength            int64
	activeTransactions           int64
	maxActiveTransactionDuration int64
}

type innodbRedoLogStats struct {
	currentLSN    int64
	checkpointLSN int64
	checkpointAge int64
}

type statementEventStats struct {
	schema                    string
	digest                    string
	digestText                string
	sumTimerWait              int64
	countErrors               int64
	countWarnings             int64
	countRowsAffected         int64
	countRowsSent             int64
	countRowsExamined         int64
	countCreatedTmpDiskTables int64
	countCreatedTmpTables     int64
	countSortMergePasses      int64
	countSortRows             int64
	countNoIndexUsed          int64
}

type tableLockWaitEventStats struct {
	schema                        string
	name                          string
	countReadNormal               int64
	countReadWithSharedLocks      int64
	countReadHighPriority         int64
	countReadNoInsert             int64
	countReadExternal             int64
	countWriteAllowWrite          int64
	countWriteConcurrentInsert    int64
	countWriteLowPriority         int64
	countWriteNormal              int64
	countWriteExternal            int64
	sumTimerReadNormal            int64
	sumTimerReadWithSharedLocks   int64
	sumTimerReadHighPriority      int64
	sumTimerReadNoInsert          int64
	sumTimerReadExternal          int64
	sumTimerWriteAllowWrite       int64
	sumTimerWriteConcurrentInsert int64
	sumTimerWriteLowPriority      int64
	sumTimerWriteNormal           int64
	sumTimerWriteExternal         int64
}

type replicaStatusStats struct {
	replicaIOState              string
	sourceHost                  string
	sourceUser                  string
	sourcePort                  int64
	connectRetry                int64
	sourceLogFile               string
	readSourceLogPos            int64
	relayLogFile                string
	relayLogPos                 int64
	relaySourceLogFile          string
	replicaIORunning            string
	replicaSQLRunning           string
	replicateDoDB               string
	replicateIgnoreDB           string
	replicateDoTable            string
	replicateIgnoreTable        string
	replicateWildDoTable        string
	replicateWildIgnoreTable    string
	lastErrno                   int64
	lastError                   string
	skipCounter                 int64
	execSourceLogPos            int64
	relayLogSpace               int64
	untilCondition              string
	untilLogFile                string
	untilLogPos                 string
	sourceSSLAllowed            string
	sourceSSLCAFile             string
	sourceSSLCAPath             string
	sourceSSLCert               string
	sourceSSLCipher             string
	sourceSSLKey                string
	secondsBehindSource         sql.NullInt64
	sourceSSLVerifyServerCert   string
	lastIOErrno                 int64
	lastIOError                 string
	lastSQLErrno                int64
	lastSQLError                string
	replicateIgnoreServerIDs    string
	sourceServerID              int64
	sourceUUID                  string
	sourceInfoFile              string
	sqlDelay                    int64
	sqlRemainingDelay           sql.NullInt64
	replicaSQLRunningState      string
	sourceRetryCount            int64
	sourceBind                  string
	lastIOErrorTimestamp        string
	lastSQLErrorTimestamp       string
	sourceSSLCrl                string
	sourceSSLCrlpath            string
	retrievedGtidSet            string
	executedGtidSet             string
	autoPosition                string
	replicateRewriteDB          string
	channelName                 string
	sourceTLSVersion            string
	sourcePublicKeyPath         string
	getSourcePublicKey          int64
	networkNamespace            string
	usingGtid                   string
	gtidIoPos                   string
	slaveDdlGroups              int64
	slaveNonTransactionalGroups int64
	slaveTransactionalGroups    int64
	retriedTransactions         int64
	maxRelayLogSize             int64
	executedLogEntries          int64
	slaveReceivedHeartbeats     int64
	slaveHeartbeatPeriod        int64
	gtidSlavePos                string
	masterLastEventTime         string
	slaveLastEventTime          string
	masterSlaveTimeDiff         string
	parallelMode                string
	replicateDoDomainIDs        string
	replicateIgnoreDomainIDs    string
}

type querySample struct {
	sessionID          int64
	threadID           int64
	processlistUser    string
	processlistHost    string
	clientPort         uint64
	processlistDB      string
	processlistCommand string
	processlistState   string
	digestText         string
	sqlText            string
	digest             string
	eventID            int64
	sessionStatus      string
	waitType           string
	waitEvent          string
	waitEventType      string
	waitTime           float64
	statementTimerWait float64
	traceparent        string
	// clientName is the client driver's self-reported identity
	// (session_connect_attrs, ATTR_NAME='_client_name'), e.g. "MySQL
	// Connector/J" or "libmysql". Empty if the client reported no connect
	// attributes.
	clientName string
	// blockerDetails is the raw "[{\"thread_id\":..,\"session_id\":..}, ...]"
	// JSON array produced by querySample.tmpl -- one entry per concurrent
	// InnoDB row-lock blocker for this thread, unordered. "[]" when measured
	// and not blocked, empty string when blocking isn't measurable on this
	// engine/version (MariaDB, MySQL <8.0.14).
	blockerDetails string
	// The lock this thread is waiting to acquire, from its own pending request
	// row in performance_schema.data_locks. Empty when not blocked or not
	// measurable on this engine/version.
	blockingLockMode     string
	blockingLockType     string
	blockingObjectSchema string
	blockingObjectName   string
	// blockingStatementTimerStart is picoseconds since server start at which the
	// waiting statement began; the scraper resolves it against the boot time.
	blockingStatementTimerStart uint64
	// statementEventID is statement.EVENT_ID from events_statements_current:
	// an internal counter scoped to this thread that increases monotonically
	// and changes only when a new statement begins. Paired with threadID,
	// forms a stable per-execution key. Distinct from eventID, which follows
	// the current wait event rather than the statement.
	statementEventID int64
}

type topQuery struct {
	schemaName      string
	digest          string
	digestText      string
	countStar       int64
	sumTimerWaitNs  int64
	querySampleText string
	// sumRowsExamined and sumRowsSent are raw cumulative counters from
	// events_statements_summary_by_digest, diffed the same way as countStar.
	sumRowsExamined int64
	sumRowsSent     int64
}

var _ client = (*mySQLClient)(nil)

func newMySQLClientFromDB(db *sql.DB, stmtEvents StatementEventsConfig, filter databaseFilter) *mySQLClient {
	return &mySQLClient{
		client:                         db,
		statementEventsDigestTextLimit: stmtEvents.DigestTextLimit,
		statementEventsLimit:           stmtEvents.Limit,
		statementEventsTimeLimit:       stmtEvents.TimeLimit,
		databaseFilter:                 filter,
	}
}

func newMySQLClient(conf *Config) (client, error) {
	f, err := newClientFactory(conf, component.MustNewID("mysql"))
	if err != nil {
		return nil, err
	}
	return f.connect(context.Background())
}

func (c *mySQLClient) Connect() error {
	if c.client != nil {
		c.populateDBVersion()
		return nil
	}
	return errors.New("mysql client has no database handle")
}

func (c *mySQLClient) populateDBVersion() {
	if dbVer, verErr := c.fetchDBVersion(); verErr == nil {
		c.dbVersion = dbVer
	}
}

func (c *mySQLClient) checkDBAvailability() error {
	const healthCheckTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), healthCheckTimeout)
	defer cancel()

	var result int
	if err := c.client.QueryRowContext(ctx, "/* otel-collector-ignore */ SELECT 1 FROM DUAL").Scan(&result); err != nil {
		return err
	}
	if result != 1 {
		return fmt.Errorf("unexpected database availability query result: %d", result)
	}
	return nil
}

// fetchDBVersion queries the database for its version string and parses it
// into a dbVersion. Called once during Connect. A short context timeout
// prevents a blackholed or slow endpoint from stalling collector startup.
func (c *mySQLClient) fetchDBVersion() (dbVersion, error) {
	const versionDetectTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), versionDetectTimeout)
	defer cancel()

	var versionStr string
	if err := c.client.QueryRowContext(ctx, "SELECT VERSION();").Scan(&versionStr); err != nil {
		return dbVersion{}, err
	}
	return parseDBVersion(versionStr)
}

// mariaDBVersionRe extracts the leading semver triplet from a MariaDB VERSION()
// string after the optional MySQL-compat "5.5.5-" prefix has been stripped.
// Examples handled:
//   - "10.11.6-MariaDB"                          → "10.11.6"
//   - "5.5.5-10.11.6-MariaDB"                    → "10.11.6"
//   - "10.6.14-MariaDB-1:10.6.14+maria~ubu2204"  → "10.6.14"
//   - "10.11.6-MariaDB-log"                      → "10.11.6"
var mariaDBVersionRe = regexp.MustCompile(`^(\d+\.\d+\.\d+)`)

// mysqlCompatPrefix is prepended by older MariaDB 10.x builds to fool
// MySQL clients that require a version >= 5.5.5. Strip it before parsing.
const mysqlCompatPrefix = "5.5.5-"

// parseDBVersion parses a raw VERSION() string into a dbVersion.
//
// MySQL strings (no "MariaDB" substring): the semver is everything before the
// first "-" (handles suffixes like "-log").
//
// MariaDB strings: strip the optional MySQL-compat "5.5.5-" prefix, then
// extract the leading dotted-decimal triplet via regex.
func parseDBVersion(versionStr string) (dbVersion, error) {
	if strings.Contains(versionStr, "MariaDB") {
		s := strings.TrimPrefix(versionStr, mysqlCompatPrefix)
		m := mariaDBVersionRe.FindStringSubmatch(s)
		if m == nil {
			return dbVersion{}, fmt.Errorf("failed to parse MariaDB version %q: no semver found", versionStr)
		}
		v, err := version.NewVersion(m[1])
		if err != nil {
			return dbVersion{}, fmt.Errorf("failed to parse MariaDB version %q: %w", versionStr, err)
		}
		return dbVersion{product: dbProductMariaDB, version: v}, nil
	}

	// MySQL: strip any suffix after the first "-"
	semverStr, _, _ := strings.Cut(versionStr, "-")
	v, err := version.NewVersion(semverStr)
	if err != nil {
		return dbVersion{}, fmt.Errorf("failed to parse db version %q: %w", versionStr, err)
	}
	return dbVersion{product: dbProductMySQL, version: v}, nil
}

// getDBVersion returns the cached database version established during Connect.
func (c *mySQLClient) getDBVersion() dbVersion {
	return c.dbVersion
}

// getGlobalStats queries the db for global status metrics.
func (c *mySQLClient) getGlobalStats() (map[string]string, error) {
	q := "SHOW GLOBAL STATUS;"
	return query(*c, q)
}

// getInnodbStats queries the db for innodb metrics.
func (c *mySQLClient) getInnodbStats() (map[string]string, error) {
	q := "SELECT name, count FROM information_schema.innodb_metrics WHERE name LIKE '%buffer_pool_size%';"
	return query(*c, q)
}

// getQueryExecutionTime queries the db for cumulative SQL statement execution time in seconds.
func (c *mySQLClient) getQueryExecutionTime() (float64, error) {
	q := "SELECT COALESCE(SUM(SUM_TIMER_WAIT), 0) / 1000000000000.0 " +
		"FROM performance_schema.events_statements_summary_by_digest"

	var executionTime float64
	err := c.client.QueryRow(q).Scan(&executionTime)
	return executionTime, err
}

// getActiveSessionCount queries the db for the number of active sessions.
func (c *mySQLClient) getActiveSessionCount() (int64, error) {
	q := "/* otel-collector-ignore */ SELECT COUNT(*) " +
		"FROM performance_schema.threads " +
		"WHERE PROCESSLIST_STATE IS NOT NULL " +
		"AND TRIM(PROCESSLIST_STATE) != '' " +
		"AND PROCESSLIST_COMMAND NOT IN ('Sleep', 'Daemon') " +
		"AND PROCESSLIST_ID != CONNECTION_ID() " +
		"AND COALESCE(PROCESSLIST_INFO, '') != '' " +
		"AND COALESCE(PROCESSLIST_INFO, '') NOT LIKE '/* otel-collector-ignore */%'"

	var activeSessionCount int64
	err := c.client.QueryRow(q).Scan(&activeSessionCount)
	return activeSessionCount, err
}

// getInnodbTransactionStats queries the db for InnoDB transaction metrics.
func (c *mySQLClient) getInnodbTransactionStats() (innodbTransactionStats, error) {
	q := "SELECT " +
		"COALESCE((SELECT count FROM information_schema.innodb_metrics WHERE name = 'trx_rseg_history_len'), 0), " +
		"COUNT(*), " +
		"COALESCE(MAX(TIMESTAMPDIFF(SECOND, trx_started, NOW())), 0) " +
		"FROM information_schema.innodb_trx"
	var stats innodbTransactionStats
	err := c.client.QueryRow(q).Scan(
		&stats.historyListLength,
		&stats.activeTransactions,
		&stats.maxActiveTransactionDuration,
	)
	return stats, err
}

// getInnodbRedoLogStatsFromLogStatus queries performance_schema.log_status for
// InnoDB redo log metrics on MySQL versions before the structured global status
// variables were introduced.
func (c *mySQLClient) getInnodbRedoLogStatsFromLogStatus() (innodbRedoLogStats, error) {
	q := "SELECT " +
		"CAST(JSON_UNQUOTE(JSON_EXTRACT(STORAGE_ENGINES, '$.InnoDB.LSN')) AS SIGNED), " +
		"CAST(JSON_UNQUOTE(JSON_EXTRACT(STORAGE_ENGINES, '$.InnoDB.LSN_checkpoint')) AS SIGNED) " +
		"FROM performance_schema.log_status"
	var currentLSN, checkpointLSN sql.NullInt64
	if err := c.client.QueryRow(q).Scan(&currentLSN, &checkpointLSN); err != nil {
		return innodbRedoLogStats{}, err
	}
	if !currentLSN.Valid {
		return innodbRedoLogStats{}, errors.New("missing InnoDB redo log current LSN in performance_schema.log_status")
	}
	if !checkpointLSN.Valid {
		return innodbRedoLogStats{}, errors.New("missing InnoDB redo log checkpoint LSN in performance_schema.log_status")
	}
	return innodbRedoLogStats{
		currentLSN:    currentLSN.Int64,
		checkpointLSN: checkpointLSN.Int64,
		checkpointAge: currentLSN.Int64 - checkpointLSN.Int64,
	}, nil
}

// getTableStats queries the db for information_schema table size metrics.
func (c *mySQLClient) getTableStats() ([]tableStats, error) {
	query := "SELECT TABLE_SCHEMA, TABLE_NAME, " +
		"COALESCE(TABLE_ROWS, 0) as TABLE_ROWS, " +
		"COALESCE(AVG_ROW_LENGTH, 0) as AVG_ROW_LENGTH, " +
		"COALESCE(DATA_LENGTH, 0) as DATA_LENGTH, " +
		"COALESCE(INDEX_LENGTH, 0) as  INDEX_LENGTH " +
		"FROM information_schema.TABLES " +
		"WHERE TABLE_SCHEMA NOT in ('information_schema', 'sys');"
	rows, err := c.client.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stats []tableStats
	for rows.Next() {
		var s tableStats
		err := rows.Scan(&s.schema, &s.name,
			&s.rows, &s.averageRowLength,
			&s.dataLength, &s.indexLength)
		if err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

// autoIncrementColumnMaxValueCase picks the max value an auto_increment
// column can hold, based on its integer type and whether it's unsigned.
// https://dev.mysql.com/doc/refman/8.4/en/integer-types.html
//
// The BIGINT UNSIGNED max is cast to DECIMAL(20,0): on MySQL 5.7 the CASE's
// result type is decided across all branches as a signed BIGINT, so the
// literal 18446744073709551615 overflows and comes back as -1 unless it's
// forced wider first.
const autoIncrementColumnMaxValueCase = `CASE
	WHEN c.DATA_TYPE = 'tinyint' THEN IF(c.COLUMN_TYPE LIKE '%unsigned%', 255, 127)
	WHEN c.DATA_TYPE = 'smallint' THEN IF(c.COLUMN_TYPE LIKE '%unsigned%', 65535, 32767)
	WHEN c.DATA_TYPE = 'mediumint' THEN IF(c.COLUMN_TYPE LIKE '%unsigned%', 16777215, 8388607)
	WHEN c.DATA_TYPE = 'int' THEN IF(c.COLUMN_TYPE LIKE '%unsigned%', 4294967295, 2147483647)
	WHEN c.DATA_TYPE = 'bigint' THEN IF(c.COLUMN_TYPE LIKE '%unsigned%', CAST(18446744073709551615 AS DECIMAL(20,0)), 9223372036854775807)
	ELSE NULL
END`

// getAutoIncrementStats queries the db for the current auto_increment value,
// the max value its type allows, and the resulting fraction (0 to 1) of
// range used, for every auto_increment column.
//
// This query is slower than most others in this file: MySQL/MariaDB have to
// look up every table's metadata to fill in AUTO_INCREMENT, no matter how we
// filter. Expect it to be noticeably slower on servers with many tables,
// especially right after a restart.
//
// MySQL 8.0 through 9.x have a stats cache bug: for a BIGINT UNSIGNED column
// whose auto_increment value is above 9223372036854775807 (signed BIGINT
// max), the cached AUTO_INCREMENT it hands back is wrong - it reports
// 9223372036854775807 instead of the real value. A fresh, uncached read gets
// it right. Since most servers run with caching on
// (information_schema_stats_expiry=86400), this metric can under-report for
// that one case. Confirmed fine on MySQL 5.7 and all MariaDB versions.
func (c *mySQLClient) getAutoIncrementStats() ([]autoIncrementStats, error) {
	query := "SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME, " +
		"t.AUTO_INCREMENT, " +
		"(" + autoIncrementColumnMaxValueCase + ") AS MAX_VALUE, " +
		"LEAST(t.AUTO_INCREMENT / (" + autoIncrementColumnMaxValueCase + "), 1) AS UTILIZATION_RATIO " +
		"FROM information_schema.COLUMNS c " +
		"JOIN information_schema.TABLES t " +
		"ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME " +
		"WHERE c.EXTRA LIKE '%auto_increment%' " +
		"AND t.AUTO_INCREMENT IS NOT NULL " +
		"AND c.DATA_TYPE IN ('tinyint', 'smallint', 'mediumint', 'int', 'bigint') " +
		"AND c.TABLE_SCHEMA NOT IN ('information_schema', 'mysql', 'performance_schema', 'sys');"
	rows, err := c.client.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var stats []autoIncrementStats
	for rows.Next() {
		var s autoIncrementStats
		if err := rows.Scan(&s.schema, &s.table, &s.column, &s.currentValue, &s.maxValue, &s.utilizationRatio); err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

// getTableIoWaitsStats queries the db for table_io_waits metrics.
func (c *mySQLClient) getTableIoWaitsStats() ([]tableIoWaitsStats, error) {
	query := "SELECT OBJECT_SCHEMA, OBJECT_NAME, " +
		"COUNT_DELETE, COUNT_FETCH, COUNT_INSERT, COUNT_UPDATE," +
		"FLOOR(SUM_TIMER_DELETE/1000), FLOOR(SUM_TIMER_FETCH/1000), FLOOR(SUM_TIMER_INSERT/1000), FLOOR(SUM_TIMER_UPDATE/1000) " +
		"FROM performance_schema.table_io_waits_summary_by_table " +
		"WHERE OBJECT_SCHEMA NOT IN ('mysql', 'performance_schema');"
	rows, err := c.client.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stats []tableIoWaitsStats
	for rows.Next() {
		var s tableIoWaitsStats
		err := rows.Scan(&s.schema, &s.name,
			&s.countDelete, &s.countFetch, &s.countInsert, &s.countUpdate,
			&s.timeDelete, &s.timeFetch, &s.timeInsert, &s.timeUpdate)
		if err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

// indexIoWaitsQuery lists the COUNT_ and SUM_TIMER_ columns in DELETE, FETCH, INSERT, UPDATE order so
// they line up with the fields scanned in getIndexIoWaitsStats (countDelete, countFetch, countInsert,
// countUpdate). The two must stay in sync, otherwise the mysql.index.io.wait.* metrics are reported
// under the wrong operation. This matches the ordering already used by getTableIoWaitsStats.
const indexIoWaitsQuery = "SELECT OBJECT_SCHEMA, OBJECT_NAME, ifnull(INDEX_NAME, 'NONE') as INDEX_NAME," +
	"COUNT_DELETE, COUNT_FETCH, COUNT_INSERT, COUNT_UPDATE," +
	"FLOOR(SUM_TIMER_DELETE/1000), FLOOR(SUM_TIMER_FETCH/1000), FLOOR(SUM_TIMER_INSERT/1000), FLOOR(SUM_TIMER_UPDATE/1000) " +
	"FROM performance_schema.table_io_waits_summary_by_index_usage " +
	"WHERE OBJECT_SCHEMA NOT IN ('mysql', 'performance_schema');"

// getIndexIoWaitsStats queries the db for index_io_waits metrics.
func (c *mySQLClient) getIndexIoWaitsStats() ([]indexIoWaitsStats, error) {
	rows, err := c.client.Query(indexIoWaitsQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stats []indexIoWaitsStats
	for rows.Next() {
		var s indexIoWaitsStats
		err := rows.Scan(&s.schema, &s.name, &s.index,
			&s.countDelete, &s.countFetch, &s.countInsert, &s.countUpdate,
			&s.timeDelete, &s.timeFetch, &s.timeInsert, &s.timeUpdate)
		if err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

func (c *mySQLClient) getStatementEventsStats() ([]statementEventStats, error) {
	rows, err := c.client.Query(c.statementEventsQuery(), c.databaseFilter.args()...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var stats []statementEventStats
	for rows.Next() {
		var s statementEventStats
		err := rows.Scan(&s.schema, &s.digest, &s.digestText,
			&s.sumTimerWait, &s.countErrors, &s.countWarnings,
			&s.countRowsAffected, &s.countRowsSent, &s.countRowsExamined, &s.countCreatedTmpDiskTables,
			&s.countCreatedTmpTables, &s.countSortMergePasses, &s.countSortRows, &s.countNoIndexUsed)
		if err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

// statementEventsQuery filters the databases in the query, so that the LIMIT
// only counts the digests of allowed databases.
func (c *mySQLClient) statementEventsQuery() string {
	databaseFilter := ""
	if condition := c.databaseFilter.condition("SCHEMA_NAME"); condition != "" {
		databaseFilter = "AND " + condition + " "
	}
	return fmt.Sprintf("SELECT ifnull(SCHEMA_NAME, 'NONE') as SCHEMA_NAME, DIGEST,"+
		"LEFT(DIGEST_TEXT, %d) as DIGEST_TEXT, FLOOR(SUM_TIMER_WAIT/1000), SUM_ERRORS,"+
		"SUM_WARNINGS, SUM_ROWS_AFFECTED, SUM_ROWS_SENT, SUM_ROWS_EXAMINED,"+
		"SUM_CREATED_TMP_DISK_TABLES, SUM_CREATED_TMP_TABLES, SUM_SORT_MERGE_PASSES,"+
		"SUM_SORT_ROWS, SUM_NO_INDEX_USED "+
		"FROM performance_schema.events_statements_summary_by_digest "+
		"WHERE SCHEMA_NAME NOT IN ('mysql', 'performance_schema', 'information_schema') "+
		"AND last_seen > DATE_SUB(NOW(), INTERVAL %d SECOND) "+
		"%s"+
		"ORDER BY SUM_TIMER_WAIT DESC "+
		"LIMIT %d",
		c.statementEventsDigestTextLimit,
		int64(c.statementEventsTimeLimit.Seconds()),
		databaseFilter,
		c.statementEventsLimit)
}

func (c *mySQLClient) getTableLockWaitEventStats() ([]tableLockWaitEventStats, error) {
	query := "SELECT OBJECT_SCHEMA, OBJECT_NAME, COUNT_READ_NORMAL, COUNT_READ_WITH_SHARED_LOCKS," +
		"COUNT_READ_HIGH_PRIORITY, COUNT_READ_NO_INSERT, COUNT_READ_EXTERNAL, COUNT_WRITE_ALLOW_WRITE," +
		"COUNT_WRITE_CONCURRENT_INSERT, COUNT_WRITE_LOW_PRIORITY, COUNT_WRITE_NORMAL," +
		"COUNT_WRITE_EXTERNAL, FLOOR(SUM_TIMER_READ_NORMAL/1000), FLOOR(SUM_TIMER_READ_WITH_SHARED_LOCKS/1000)," +
		"FLOOR(SUM_TIMER_READ_HIGH_PRIORITY/1000), FLOOR(SUM_TIMER_READ_NO_INSERT/1000), FLOOR(SUM_TIMER_READ_EXTERNAL/1000)," +
		"FLOOR(SUM_TIMER_WRITE_ALLOW_WRITE/1000), FLOOR(SUM_TIMER_WRITE_CONCURRENT_INSERT/1000), FLOOR(SUM_TIMER_WRITE_LOW_PRIORITY/1000)," +
		"FLOOR(SUM_TIMER_WRITE_NORMAL/1000), FLOOR(SUM_TIMER_WRITE_EXTERNAL/1000) " +
		"FROM performance_schema.table_lock_waits_summary_by_table " +
		"WHERE OBJECT_SCHEMA NOT IN ('mysql', 'performance_schema', 'information_schema')"

	rows, err := c.client.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var stats []tableLockWaitEventStats
	for rows.Next() {
		var s tableLockWaitEventStats
		err := rows.Scan(&s.schema, &s.name,
			&s.countReadNormal, &s.countReadWithSharedLocks, &s.countReadHighPriority, &s.countReadNoInsert, &s.countReadExternal,
			&s.countWriteAllowWrite, &s.countWriteConcurrentInsert, &s.countWriteLowPriority, &s.countWriteNormal, &s.countWriteExternal,
			&s.sumTimerReadNormal, &s.sumTimerReadWithSharedLocks, &s.sumTimerReadHighPriority, &s.sumTimerReadNoInsert, &s.sumTimerReadExternal,
			&s.sumTimerWriteAllowWrite, &s.sumTimerWriteConcurrentInsert, &s.sumTimerWriteLowPriority, &s.sumTimerWriteNormal, &s.sumTimerWriteExternal)
		if err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

func (c *mySQLClient) getReplicaStatusStats(supportsReplicaStatus bool) ([]replicaStatusStats, error) {
	query := "SHOW REPLICA STATUS"
	if !supportsReplicaStatus {
		query = "SHOW SLAVE STATUS"
	}

	rows, err := c.client.Query(query)
	if err != nil {
		return nil, err
	}

	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	var stats []replicaStatusStats
	for rows.Next() {
		var s replicaStatusStats
		dest := []any{}
		for _, col := range cols {
			switch strings.ToLower(col) {
			case "replica_io_state":
				dest = append(dest, &s.replicaIOState)
			case "slave_io_state":
				dest = append(dest, &s.replicaIOState)
			case "source_host":
				dest = append(dest, &s.sourceHost)
			case "master_host":
				dest = append(dest, &s.sourceHost)
			case "source_user":
				dest = append(dest, &s.sourceUser)
			case "master_user":
				dest = append(dest, &s.sourceUser)
			case "source_port":
				dest = append(dest, &s.sourcePort)
			case "master_port":
				dest = append(dest, &s.sourcePort)
			case "connect_retry":
				dest = append(dest, &s.connectRetry)
			case "source_log_file":
				dest = append(dest, &s.sourceLogFile)
			case "master_log_file":
				dest = append(dest, &s.sourceLogFile)
			case "read_source_log_pos":
				dest = append(dest, &s.readSourceLogPos)
			case "read_master_log_pos":
				dest = append(dest, &s.readSourceLogPos)
			case "relay_log_file":
				dest = append(dest, &s.relayLogFile)
			case "relay_log_pos":
				dest = append(dest, &s.relayLogPos)
			case "relay_source_log_file":
				dest = append(dest, &s.relaySourceLogFile)
			case "relay_master_log_file":
				dest = append(dest, &s.relaySourceLogFile)
			case "replica_io_running":
				dest = append(dest, &s.replicaIORunning)
			case "slave_io_running":
				dest = append(dest, &s.replicaIORunning)
			case "replica_sql_running":
				dest = append(dest, &s.replicaSQLRunning)
			case "slave_sql_running":
				dest = append(dest, &s.replicaSQLRunning)
			case "replicate_do_db":
				dest = append(dest, &s.replicateDoDB)
			case "replicate_ignore_db":
				dest = append(dest, &s.replicateIgnoreDB)
			case "replicate_do_table":
				dest = append(dest, &s.replicateDoTable)
			case "replicate_ignore_table":
				dest = append(dest, &s.replicateIgnoreTable)
			case "replicate_wild_do_table":
				dest = append(dest, &s.replicateWildDoTable)
			case "replicate_wild_ignore_table":
				dest = append(dest, &s.replicateWildIgnoreTable)
			case "last_errno":
				dest = append(dest, &s.lastErrno)
			case "last_error":
				dest = append(dest, &s.lastError)
			case "skip_counter":
				dest = append(dest, &s.skipCounter)
			case "exec_source_log_pos":
				dest = append(dest, &s.execSourceLogPos)
			case "exec_master_log_pos":
				dest = append(dest, &s.execSourceLogPos)
			case "relay_log_space":
				dest = append(dest, &s.relayLogSpace)
			case "until_condition":
				dest = append(dest, &s.untilCondition)
			case "until_log_file":
				dest = append(dest, &s.untilLogFile)
			case "until_log_pos":
				dest = append(dest, &s.untilLogPos)
			case "source_ssl_allowed":
				dest = append(dest, &s.sourceSSLAllowed)
			case "master_ssl_allowed":
				dest = append(dest, &s.sourceSSLAllowed)
			case "source_ssl_ca_file":
				dest = append(dest, &s.sourceSSLCAFile)
			case "master_ssl_ca_file":
				dest = append(dest, &s.sourceSSLCAFile)
			case "source_ssl_ca_path":
				dest = append(dest, &s.sourceSSLCAPath)
			case "master_ssl_ca_path":
				dest = append(dest, &s.sourceSSLCAPath)
			case "source_ssl_cert":
				dest = append(dest, &s.sourceSSLCert)
			case "master_ssl_cert":
				dest = append(dest, &s.sourceSSLCert)
			case "source_ssl_cipher":
				dest = append(dest, &s.sourceSSLCipher)
			case "master_ssl_cipher":
				dest = append(dest, &s.sourceSSLCipher)
			case "source_ssl_key":
				dest = append(dest, &s.sourceSSLKey)
			case "master_ssl_key":
				dest = append(dest, &s.sourceSSLKey)
			case "seconds_behind_source":
				dest = append(dest, &s.secondsBehindSource)
			case "seconds_behind_master":
				dest = append(dest, &s.secondsBehindSource)
			case "source_ssl_verify_server_cert":
				dest = append(dest, &s.sourceSSLVerifyServerCert)
			case "master_ssl_verify_server_cert":
				dest = append(dest, &s.sourceSSLVerifyServerCert)
			case "last_io_errno":
				dest = append(dest, &s.lastIOErrno)
			case "last_io_error":
				dest = append(dest, &s.lastIOError)
			case "last_sql_errno":
				dest = append(dest, &s.lastSQLErrno)
			case "last_sql_error":
				dest = append(dest, &s.lastSQLError)
			case "replicate_ignore_server_ids":
				dest = append(dest, &s.replicateIgnoreServerIDs)
			case "source_server_id":
				dest = append(dest, &s.sourceServerID)
			case "master_server_id":
				dest = append(dest, &s.sourceServerID)
			case "source_uuid":
				dest = append(dest, &s.sourceUUID)
			case "master_uuid":
				dest = append(dest, &s.sourceUUID)
			case "source_info_file":
				dest = append(dest, &s.sourceInfoFile)
			case "master_info_file":
				dest = append(dest, &s.sourceInfoFile)
			case "sql_delay":
				dest = append(dest, &s.sqlDelay)
			case "sql_remaining_delay":
				dest = append(dest, &s.sqlRemainingDelay)
			case "replica_sql_running_state":
				dest = append(dest, &s.replicaSQLRunningState)
			case "slave_sql_running_state":
				dest = append(dest, &s.replicaSQLRunningState)
			case "source_retry_count":
				dest = append(dest, &s.sourceRetryCount)
			case "master_retry_count":
				dest = append(dest, &s.sourceRetryCount)
			case "source_bind":
				dest = append(dest, &s.sourceBind)
			case "master_bind":
				dest = append(dest, &s.sourceBind)
			case "last_io_error_timestamp":
				dest = append(dest, &s.lastIOErrorTimestamp)
			case "last_sql_error_timestamp":
				dest = append(dest, &s.lastSQLErrorTimestamp)
			case "source_ssl_crl":
				dest = append(dest, &s.sourceSSLCrl)
			case "master_ssl_crl":
				dest = append(dest, &s.sourceSSLCrl)
			case "source_ssl_crlpath":
				dest = append(dest, &s.sourceSSLCrlpath)
			case "master_ssl_crlpath":
				dest = append(dest, &s.sourceSSLCrlpath)
			case "retrieved_gtid_set":
				dest = append(dest, &s.retrievedGtidSet)
			case "executed_gtid_set":
				dest = append(dest, &s.executedGtidSet)
			case "auto_position":
				dest = append(dest, &s.autoPosition)
			case "replicate_rewrite_db":
				dest = append(dest, &s.replicateRewriteDB)
			case "channel_name":
				dest = append(dest, &s.channelName)
			case "source_tls_version":
				dest = append(dest, &s.sourceTLSVersion)
			case "master_tls_version":
				dest = append(dest, &s.sourceTLSVersion)
			case "source_public_key_path":
				dest = append(dest, &s.sourcePublicKeyPath)
			case "master_public_key_path":
				dest = append(dest, &s.sourcePublicKeyPath)
			case "get_source_public_key":
				dest = append(dest, &s.getSourcePublicKey)
			case "get_master_public_key":
				dest = append(dest, &s.getSourcePublicKey)
			case "network_namespace":
				dest = append(dest, &s.networkNamespace)
			case "using_gtid":
				dest = append(dest, &s.usingGtid)
			case "gtid_io_pos":
				dest = append(dest, &s.gtidIoPos)
			case "slave_ddl_groups":
				dest = append(dest, &s.slaveDdlGroups)
			case "slave_non_transactional_groups":
				dest = append(dest, &s.slaveNonTransactionalGroups)
			case "slave_transactional_groups":
				dest = append(dest, &s.slaveTransactionalGroups)
			case "retried_transactions":
				dest = append(dest, &s.retriedTransactions)
			case "max_relay_log_size":
				dest = append(dest, &s.maxRelayLogSize)
			case "executed_log_entries":
				dest = append(dest, &s.executedLogEntries)
			case "slave_received_heartbeats":
				dest = append(dest, &s.slaveReceivedHeartbeats)
			case "slave_heartbeat_period":
				dest = append(dest, &s.slaveHeartbeatPeriod)
			case "gtid_slave_pos":
				dest = append(dest, &s.gtidSlavePos)
			case "master_last_event_time":
				dest = append(dest, &s.masterLastEventTime)
			case "slave_last_event_time":
				dest = append(dest, &s.slaveLastEventTime)
			case "master_slave_time_diff":
				dest = append(dest, &s.masterSlaveTimeDiff)
			case "parallel_mode":
				dest = append(dest, &s.parallelMode)
			case "replicate_do_domain_ids":
				dest = append(dest, &s.replicateDoDomainIDs)
			case "replicate_ignore_domain_ids":
				dest = append(dest, &s.replicateIgnoreDomainIDs)
			default:
				return nil, fmt.Errorf("unknown column name %s for replica status", col)
			}
		}
		err := rows.Scan(dest...)
		if err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

// templateFuncs lets a query template write the database filter condition with
// {{ databaseFilter "<database expression>" }}, before its LIMIT. Each condition
// has its own parameters, so the number returned counts the conditions the
// template wrote and filterArgs binds the parameters of that many.
func (c *mySQLClient) templateFuncs() (template.FuncMap, *int) {
	conditions := new(int)
	return template.FuncMap{"databaseFilter": func(expression string) string {
		condition := c.databaseFilter.condition(expression)
		if condition != "" {
			*conditions++
		}
		return condition
	}}, conditions
}

// filterArgs binds the database filter parameters of a query whose template
// wrote conditions database filter conditions, in the order they appear.
func (c *mySQLClient) filterArgs(conditions int) []any {
	args := c.databaseFilter.args()
	var bound []any
	for range conditions {
		bound = append(bound, args...)
	}
	return bound
}

//go:embed templates/topQuery.tmpl
var topQueryTemplate string

//go:embed templates/topQueryNoSampleText.tmpl
var topQueryNoSampleTextTemplate string

func (c *mySQLClient) getTopQueries(topNValue, lookbackTime uint64, supportsSampleText bool) ([]topQuery, int, error) {
	// Select the appropriate template based on version support.
	// MySQL <8 and all MariaDB versions lack query_sample_text in
	// events_statements_summary_by_digest, so we use the fallback template,
	// whose SELECT is a strict prefix of the primary one (see topQueryNoSampleText.tmpl).
	tmplSrc := topQueryTemplate
	if !supportsSampleText {
		tmplSrc = topQueryNoSampleTextTemplate
	}

	funcs, conditions := c.templateFuncs()
	tmpl, tmplErr := template.New("topQuery").Option("missingkey=error").Funcs(funcs).Parse(tmplSrc)
	if tmplErr != nil {
		return nil, 0, fmt.Errorf("failed to parse top query template: %w", tmplErr)
	}
	buf := bytes.Buffer{}

	if tmplErr = tmpl.Execute(&buf, map[string]any{
		"topNValue":    topNValue,
		"lookbackTime": lookbackTime,
	}); tmplErr != nil {
		return nil, 0, fmt.Errorf("failed to execute template: %w", tmplErr)
	}

	rows, err := c.client.Query(buf.String(), c.filterArgs(*conditions)...)
	if err != nil {
		return nil, 0, err
	}

	defer rows.Close()

	// scanRow is defined once outside the loop to avoid re-evaluating
	// supportsSampleText on every iteration.
	//
	// sum_timer_wait is fetched as FLOOR(sum_timer_wait / 1000) in SQL, converting
	// picoseconds to nanoseconds and ensuring the value fits in int64 (MySQL FLOOR
	// returns a signed BIGINT for any BIGINT UNSIGNED input divided by 1000).
	scanRow := func(tq *topQuery) error {
		if supportsSampleText {
			return rows.Scan(
				&tq.schemaName,
				&tq.digest,
				&tq.digestText,
				&tq.countStar,
				&tq.sumTimerWaitNs,
				&tq.sumRowsExamined,
				&tq.sumRowsSent,
				&tq.querySampleText,
			)
		}
		// querySampleText stays "" — sentinel for "no sample available"
		return rows.Scan(
			&tq.schemaName,
			&tq.digest,
			&tq.digestText,
			&tq.countStar,
			&tq.sumTimerWaitNs,
			&tq.sumRowsExamined,
			&tq.sumRowsSent,
		)
	}

	var topQueries []topQuery
	var scanErrs []error
	for rows.Next() {
		var tq topQuery
		if err := scanRow(&tq); err != nil {
			scanErrs = append(scanErrs, err)
			continue
		}
		topQueries = append(topQueries, tq)
	}

	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	return topQueries, len(scanErrs), errors.Join(scanErrs...)
}

// getServerBootTime returns the UTC time the server started, cached within
// serverBootTimeDriftTolerance so derived timestamps stay stable across scrapes.
func (c *mySQLClient) getServerBootTime() (time.Time, error) {
	var bootEpochSeconds float64
	// Anchored against this statement's own TIMER_START rather than the Uptime
	// status variable, which is whole seconds: flooring it puts the anchor up to
	// a second after the real origin, and adding a sample's picosecond timer to
	// a late anchor dates a wait in the future. MySQL evaluates NOW(6) as of
	// statement start, which is the instant TIMER_START records in the timer's
	// own domain, so subtracting the two cancels exactly. Evaluated server-side,
	// so collector clock skew doesn't matter, and UNIX_TIMESTAMP keeps it
	// time-zone neutral. The events_statements_current consumer this reads is
	// the same one query samples come from, so it is enabled whenever a sample
	// carries the timer this anchors.
	query := "/* otel-collector-ignore */ SELECT UNIX_TIMESTAMP(NOW(6)) - stmt.TIMER_START / 1e12 " +
		"FROM performance_schema.events_statements_current AS stmt " +
		"JOIN performance_schema.threads AS thd ON thd.THREAD_ID = stmt.THREAD_ID " +
		"WHERE thd.PROCESSLIST_ID = CONNECTION_ID()"
	if err := c.client.QueryRow(query).Scan(&bootEpochSeconds); err != nil {
		return c.serverBootTime, err
	}

	whole, fraction := math.Modf(bootEpochSeconds)
	candidate := time.Unix(int64(whole), int64(fraction*float64(time.Second))).UTC()

	if c.serverBootTime.IsZero() ||
		candidate.Sub(c.serverBootTime).Abs() > serverBootTimeDriftTolerance {
		c.serverBootTime = candidate
	}
	return c.serverBootTime, nil
}

//go:embed templates/querySample.tmpl
var querySampleTemplate string

// maxBlockerChainDepth is how many blockers deep the query samples query
// follows a chain of lock waits from a waiter of an allowed database, to sample
// its blockers whatever their database. It bounds the work around a lock cycle.
const maxBlockerChainDepth = 10

func (c *mySQLClient) getQuerySamples(limit uint64, supportsProcesslist, supportsDataLockWaits bool) ([]querySample, error) {
	funcs, conditions := c.templateFuncs()
	tmpl := template.Must(template.New("querySample").Option("missingkey=error").Funcs(funcs).Parse(querySampleTemplate))
	buf := bytes.Buffer{}

	if err := tmpl.Execute(&buf, map[string]any{
		"limit":                 limit,
		"supportsProcesslist":   supportsProcesslist,
		"supportsDataLockWaits": supportsDataLockWaits,
		"maxBlockerChainDepth":  maxBlockerChainDepth,
	}); err != nil {
		return nil, fmt.Errorf("failed to execute template: %w", err)
	}

	rows, err := c.client.Query(buf.String(), c.filterArgs(*conditions)...)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	var samples []querySample
	for rows.Next() {
		var s querySample
		dest := make([]any, 0, len(cols))
		for _, col := range cols {
			switch strings.ToLower(col) {
			case "session_id":
				dest = append(dest, &s.sessionID)
			case "internal_thread_id":
				dest = append(dest, &s.threadID)
			case "session_user":
				dest = append(dest, &s.processlistUser)
			case "client_address":
				dest = append(dest, &s.processlistHost)
			case "client_port":
				dest = append(dest, &s.clientPort)
			case "current_database":
				dest = append(dest, &s.processlistDB)
			case "session_command":
				dest = append(dest, &s.processlistCommand)
			case "session_state":
				dest = append(dest, &s.processlistState)
			case "digest_text":
				dest = append(dest, &s.digestText)
			case "sql_text":
				dest = append(dest, &s.sqlText)
			case "fingerprint":
				dest = append(dest, &s.digest)
			case "activity_event_id":
				dest = append(dest, &s.eventID)
			case "session_status":
				dest = append(dest, &s.sessionStatus)
			case "wait_type":
				dest = append(dest, &s.waitType)
			case "wait_event_type":
				dest = append(dest, &s.waitEventType)
			case "wait_event":
				dest = append(dest, &s.waitEvent)
			case "wait_time_seconds":
				dest = append(dest, &s.waitTime)
			case "statement_timer_wait_seconds":
				dest = append(dest, &s.statementTimerWait)
			case "traceparent":
				dest = append(dest, &s.traceparent)
			case "client_name":
				dest = append(dest, &s.clientName)
			case "blocker_details":
				dest = append(dest, &s.blockerDetails)
			case "blocking_lock_mode":
				dest = append(dest, &s.blockingLockMode)
			case "blocking_lock_type":
				dest = append(dest, &s.blockingLockType)
			case "blocking_object_schema":
				dest = append(dest, &s.blockingObjectSchema)
			case "blocking_object_name":
				dest = append(dest, &s.blockingObjectName)
			case "blocking_statement_timer_start":
				dest = append(dest, &s.blockingStatementTimerStart)
			case "statement_event_id":
				dest = append(dest, &s.statementEventID)
			default:
				return nil, fmt.Errorf("unknown column name %q for query samples", col)
			}
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}

		// pl.HOST from performance_schema.processlist uses "host:port" for IPv4 and
		// "[::1]:port" for IPv6, both parseable by net.SplitHostPort. When processlist
		// is not joined (supportsProcesslist=false), processlistHost is a bare hostname
		// from thread.processlist_host and SplitHostPort will return an error — in that
		// case we leave processlistHost as-is and clientPort as 0.
		if host, portStr, splitErr := net.SplitHostPort(s.processlistHost); splitErr == nil {
			if port, parseErr := strconv.ParseUint(portStr, 10, 64); parseErr == nil {
				s.processlistHost = host
				s.clientPort = port
			}
		}

		samples = append(samples, s)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return samples, nil
}

func (c *mySQLClient) explainQuery(digestText, sampleStatement, schema, digest string, logger *zap.Logger) string {
	if strings.HasSuffix(sampleStatement, "...") {
		logger.Debug("statement is truncated, skipping explain", zap.String("digest_text", digestText))
		return ""
	}
	if !isQueryExplainable(digestText) {
		logger.Debug("statement is not explainable, skipping explain query", zap.String("digest", digest))
		return ""
	}
	// A statement without a database is explained in the configured database:
	// the procedure is called there, and it is the connection's default database.
	if schema == "" && c.database != "" && !c.databaseFilter.allows(c.database) {
		logger.Debug("statement has no database and the configured database is filtered out, skipping explain", zap.String("digest", digest))
		return ""
	}

	ctx := context.Background()
	conn, err := c.client.Conn(ctx)
	if err != nil {
		logger.Warn("unable to acquire connection for explain", zap.String("digest", digest), zap.Error(err))
		return ""
	}
	defer conn.Close()

	statement := strings.TrimSpace(sampleStatement)
	procedureSchema := schema
	if procedureSchema == "" {
		procedureSchema = c.database
	}
	useProcedure := c.explainProcedure != "" && procedureSchema != ""
	if !useProcedure && schema != "" {
		if _, err = conn.ExecContext(ctx, "/* otel-collector-ignore */ USE "+quoteIdentifier(schema)+";"); err != nil {
			logger.Warn(fmt.Sprintf("unable to use schema: %s", schema), zap.String("digest", digest), zap.Error(err))
			return ""
		}
	}

	// The sample is the client's own text, but EXPLAIN parses it with this
	// connection's sql_mode. A client running with ANSI_QUOTES (the Medoo PHP
	// library sets it on its connections) puts identifiers in double quotes,
	// which are strings here, so the same text can be a syntax error or a
	// different query.
	var plan string
	switch {
	case useProcedure:
		// The procedure parses the statement with the sql_mode it was created
		// with. ANSI_QUOTES on this session doesn't change that.
		plan, err = explainWithProcedure(ctx, conn, procedureSchema, c.explainProcedure, statement)
	case !strings.Contains(statement, `"`):
		plan, err = explain(ctx, conn, statement)
	case digest != "" && c.dbVersion.supportsStatementDigest():
		plan, err = explainWithMatchingDigest(ctx, conn, statement, digest)
	default:
		// Without STATEMENT_DIGEST, retry a syntax error once with ANSI_QUOTES.
		plan, err = explain(ctx, conn, statement)
		if isMySQLError(err, erParseError) {
			plan, err = withANSIQuotes(ctx, conn, func() (string, error) { return explain(ctx, conn, statement) })
		}
	}
	// Only a custom procedure can return no rows, e.g. for statements it does not allow.
	if errors.Is(err, sql.ErrNoRows) {
		logger.Debug("explain procedure returned no plan", zap.String("digest", digest))
		return ""
	}
	if errors.Is(err, errDigestMismatch) {
		logger.Debug("statement doesn't match its digest with or without ANSI_QUOTES, skipping explain", zap.String("digest", digest))
		return ""
	}
	if errors.Is(err, errDigestAmbiguous) {
		logger.Debug("statement's digest may be cut and matches with and without ANSI_QUOTES, skipping explain", zap.String("digest", digest))
		return ""
	}
	if err != nil {
		logger.Warn("unable to execute explain statement", zap.String("digest", digest), zap.Error(err))
		return ""
	}
	if plan == "" {
		logger.Warn("explain query returned empty plan", zap.String("digest", digest))
	}
	return plan
}

const (
	erParseError                      = 1064 // ER_PARSE_ERROR
	erParseErrorInDigestFn            = 3676 // ER_PARSE_ERROR_IN_DIGEST_FN
	erUndisclosedParseErrorInDigestFn = 3677 // ER_UNDISCLOSED_PARSE_ERROR_IN_DIGEST_FN
)

// errDigestMismatch means the statement doesn't produce its recorded digest with
// the session's sql_mode or with ANSI_QUOTES added, so EXPLAIN would describe a
// different query from the one the client ran.
var errDigestMismatch = errors.New("statement doesn't match its digest")

// errDigestAmbiguous means the statement produces its recorded digest with and
// without ANSI_QUOTES, and the digest may be cut before the double quotes that
// the two read differently, so it doesn't tell which one the client used.
var errDigestAmbiguous = errors.New("statement's digest doesn't tell its sql_mode")

// isMySQLError reports whether err is the MySQL server error with the given number.
func isMySQLError(err error, number uint16) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == number
}

func explain(ctx context.Context, conn *sql.Conn, statement string) (string, error) {
	var plan string
	err := conn.QueryRowContext(ctx, "EXPLAIN FORMAT=json "+statement).Scan(&plan)
	return plan, err
}

// explainWithProcedure explains statement with the stored procedure in schema.
// MySQL uses the procedure's database to resolve unqualified names in the statement.
func explainWithProcedure(ctx context.Context, conn *sql.Conn, schema, procedure, statement string) (string, error) {
	var plan string
	// #nosec G202 - The identifiers are escaped and the sampled SQL is a bound argument.
	query := "/* otel-collector-ignore */ CALL " + quoteIdentifier(schema) + "." + quoteIdentifier(procedure) + "(?)"
	err := conn.QueryRowContext(ctx, query, statement).Scan(&plan)
	return plan, err
}

// explainWithMatchingDigest explains statement with the sql_mode in which it
// produces its recorded digest, i.e. is parsed as it was for the client: the
// session's own sql_mode, or with ANSI_QUOTES added. If neither matches, it
// returns errDigestMismatch.
//
// A digest covers a long statement only up to max_digest_length bytes of
// tokens, and if every double quote is past that point, both sql_modes produce
// it. So a match in the session's sql_mode is trusted when the digest has room
// left: then appending a ";" token changes it, and the whole statement is in
// it. Otherwise the digest must also differ with ANSI_QUOTES, or this returns
// errDigestAmbiguous. A digest full to the last byte but not cut looks cut too,
// which costs the plan of such a statement whose double quotes are all in
// strings or comments.
func explainWithMatchingDigest(ctx context.Context, conn *sql.Conn, statement, digest string) (string, error) {
	matches := func() (bool, error) {
		got, err := statementDigest(ctx, conn, statement)
		return got != "" && strings.EqualFold(got, digest), err
	}

	sessionMatch, err := matches()
	if err != nil {
		return "", err
	}
	if !sessionMatch {
		return withANSIQuotes(ctx, conn, func() (string, error) {
			ansiMatch, matchErr := matches()
			switch {
			case matchErr != nil:
				return "", matchErr
			case !ansiMatch:
				return "", errDigestMismatch
			}
			return explain(ctx, conn, statement)
		})
	}

	// The newline ends a trailing "--" or "#" comment. A statement that already
	// ends in ";" can't be parsed with another one, so it may be cut too.
	probe, err := statementDigest(ctx, conn, statement+"\n;")
	if err != nil {
		return "", err
	}
	if probe == "" || strings.EqualFold(probe, digest) {
		ansiMatch, err := withANSIQuotes(ctx, conn, matches)
		if err != nil {
			return "", err
		}
		if ansiMatch {
			return "", errDigestAmbiguous
		}
	}
	return explain(ctx, conn, statement)
}

// statementDigest returns STATEMENT_DIGEST of statement in conn's sql_mode, or
// "" if the server can't parse it.
func statementDigest(ctx context.Context, conn *sql.Conn, statement string) (string, error) {
	var digest string
	err := conn.QueryRowContext(ctx, "/* otel-collector-ignore */ SELECT STATEMENT_DIGEST(?)", statement).Scan(&digest)
	if isMySQLError(err, erParseErrorInDigestFn) || isMySQLError(err, erUndisclosedParseErrorInDigestFn) {
		return "", nil
	}
	return digest, err
}

// withANSIQuotes runs fn with ANSI_QUOTES added to the session's sql_mode, then
// restores it. conn goes back to the pool afterwards, so if the restore fails,
// conn is discarded instead of being reused with ANSI_QUOTES on.
func withANSIQuotes[T any](ctx context.Context, conn *sql.Conn, fn func() (T, error)) (T, error) {
	var sqlMode string
	var zero T
	if err := conn.QueryRowContext(ctx, "/* otel-collector-ignore */ SELECT @@SESSION.sql_mode").Scan(&sqlMode); err != nil {
		return zero, err
	}
	if _, err := conn.ExecContext(ctx, "/* otel-collector-ignore */ SET SESSION sql_mode = CONCAT(@@SESSION.sql_mode, ',ANSI_QUOTES')"); err != nil {
		return zero, err
	}
	defer func() {
		if _, err := conn.ExecContext(ctx, "/* otel-collector-ignore */ SET SESSION sql_mode = ?", sqlMode); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	return fn()
}

func quoteIdentifier(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// This function filters out queries that are unsupported by 'EXPLAIN'
// ref: https://dev.mysql.com/doc/refman/8.4/en/using-explain.html
func isQueryExplainable(query string) bool {
	sqlStartingKeywords := []string{
		"select",
		"delete",
		"insert",
		"replace",
		"update",
	}

	trimmedQuery := strings.TrimSpace(query)
	lowerQuery := strings.ToLower(stripLeadingSQLComments(trimmedQuery))

	for _, keyword := range sqlStartingKeywords {
		if strings.HasPrefix(lowerQuery, keyword) {
			return true
		}
	}
	return false
}

// stripLeadingSQLComments removes leading block (/* ... */)
// and line comments (-- ... and # ...) from a query.
func stripLeadingSQLComments(query string) string {
	for {
		switch {
		case strings.HasPrefix(query, "/*"):
			end := strings.Index(query, "*/")
			if end == -1 {
				return query
			}
			query = strings.TrimSpace(query[end+2:])
		case strings.HasPrefix(query, "--"), strings.HasPrefix(query, "#"):
			end := strings.Index(query, "\n")
			if end == -1 {
				// remaining text is a comment
				return ""
			}
			query = strings.TrimSpace(query[end+1:])
		default:
			return query
		}
	}
}

func query(c mySQLClient, query string) (map[string]string, error) {
	rows, err := c.client.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stats := map[string]string{}
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			return nil, err
		}
		stats[key] = val
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return stats, nil
}

func (c *mySQLClient) Close() error {
	if c.client != nil {
		return c.client.Close()
	}
	return nil
}
