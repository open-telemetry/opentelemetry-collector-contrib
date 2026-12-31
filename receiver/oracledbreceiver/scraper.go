// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oracledbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/oracledbreceiver"

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.opentelemetry.io/otel/propagation"
	"go.uber.org/multierr"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/sqlcomments"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/oracledbreceiver/internal/metadata"
)

const (
	statsSQL     = "select * from v$sysstat"
	sysmetricSQL = "SELECT metric_name, value FROM v$sysmetric WHERE group_id = 2"
	// sysmetricCDBSQL queries V$CON_SYSMETRIC for per-PDB sysmetric values.
	// Note: unlike V$SYSMETRIC, V$CON_SYSMETRIC only exposes short-interval (60s)
	// rows, so no group_id filter is required.
	sysmetricCDBSQL = "SELECT s.metric_name AS METRIC_NAME, s.value AS VALUE, c.name AS PDB_NAME FROM v$con_sysmetric s, v$containers c WHERE s.con_id = c.con_id(+)"

	// containerGrantsProbeSQL detects whether the user has the grants needed
	// for per-PDB collection. On failure the receiver falls back to the
	// single-container query set.
	containerGrantsProbeSQL = "SELECT 1 FROM v$con_sysstat WHERE ROWNUM = 1"
	// A missing grant raises ORA-00942 at parse time, so this is a permission check, not a data check.
	// top_query and top_procedure only join against CDB_PROCEDURES, so they are probed separately from
	// query_sample, which additionally needs CDB_OBJECTS.
	cdbProceduresGrantProbeSQL  = "SELECT 1 FROM CDB_PROCEDURES WHERE ROWNUM = 1"
	cdbDictionaryGrantsProbeSQL = "SELECT COUNT(*) FROM (SELECT 1 FROM CDB_PROCEDURES WHERE ROWNUM = 1 UNION ALL SELECT 1 FROM CDB_OBJECTS WHERE ROWNUM = 1)"
	containerGrantsProbeTimeout = 5 * time.Second

	// V$SYSMETRIC metric_name values (group_id=2, 60-second interval)
	sysmetricBufferCacheHitRatio      = "Buffer Cache Hit Ratio"
	sysmetricHostCPUUtilization       = "Host CPU Utilization (%)"
	sysmetricDatabaseCPUTimeRatio     = "Database CPU Time Ratio"
	sysmetricLibraryCacheHitRatio     = "Library Cache Hit Ratio"
	sysmetricSharedPoolFreePct        = "Shared Pool Free %"
	sysmetricDatabaseWaitTimeRatio    = "Database Wait Time Ratio"
	sysmetricSoftParseRatio           = "Soft Parse Ratio"
	sysmetricSQLServiceResponseTime   = "SQL Service Response Time"
	sysmetricMemorySortsRatio         = "Memory Sorts Ratio"
	sysmetricRedoAllocationHitRatio   = "Redo Allocation Hit Ratio"
	sysmetricParseFailureCount        = "Parse Failure Count Per Sec"
	sysmetricExecuteWithoutParseRatio = "Execute Without Parse Ratio"

	// V$SYSMETRIC health & efficiency indicators (group_id=2, ~60s interval)
	sysmetricAverageActiveSessions  = "Average Active Sessions"
	sysmetricCPUUsagePerSec         = "CPU Usage Per Sec"
	sysmetricCursorCacheHitRatio    = "Cursor Cache Hit Ratio"
	sysmetricHostCPUUsagePerSec     = "Host CPU Usage Per Sec"
	sysmetricPGACacheHitPct         = "PGA Cache Hit %"
	sysmetricResponseTimePerTxn     = "Response Time Per Txn"
	sysmetricSingleBlockReadLatency = "Average Synchronous Single-Block Read Latency"

	// V$SYSMETRIC I/O rates (group_id=2, ~60s interval)
	sysmetricDBBlockChangesPerSec               = "DB Block Changes Per Sec"
	sysmetricIOMegabytesPerSecond               = "I/O Megabytes per Second"
	sysmetricIORequestsPerSecond                = "I/O Requests per Second"
	sysmetricLogicalReadsPerSec                 = "Logical Reads Per Sec"
	sysmetricPhysicalReadTotalBytesPerSec       = "Physical Read Total Bytes Per Sec"
	sysmetricPhysicalReadTotalIORequestsPerSec  = "Physical Read Total IO Requests Per Sec"
	sysmetricPhysicalReadsPerSec                = "Physical Reads Per Sec"
	sysmetricPhysicalWriteTotalBytesPerSec      = "Physical Write Total Bytes Per Sec"
	sysmetricPhysicalWriteTotalIORequestsPerSec = "Physical Write Total IO Requests Per Sec"
	sysmetricPhysicalWritesPerSec               = "Physical Writes Per Sec"
	sysmetricRedoGeneratedPerSec                = "Redo Generated Per Sec" // #nosec G101 -- Oracle V$SYSMETRIC metric name, not a credential

	// V$SYSMETRIC workload rates (group_id=2, ~60s interval)
	sysmetricEnqueueDeadlocksPerSec = "Enqueue Deadlocks Per Sec"
	sysmetricEnqueueTimeoutsPerSec  = "Enqueue Timeouts Per Sec"
	sysmetricExecutionsPerSec       = "Executions Per Sec"
	sysmetricHardParseCountPerSec   = "Hard Parse Count Per Sec"
	sysmetricLogonsPerSec           = "Logons Per Sec"
	sysmetricOpenCursorsPerSec      = "Open Cursors Per Sec"
	sysmetricUserCommitsPerSec      = "User Commits Per Sec"
	sysmetricUserRollbacksPerSec    = "User Rollbacks Per Sec"

	consistentGets                 = "consistent gets"
	cpuTime                        = "CPU used by this session"
	dbBlockGets                    = "db block gets"
	ddlStatementsParallelized      = "DDL statements parallelized"
	dmlStatementsParallelized      = "DML statements parallelized"
	enqueueDeadlocks               = "enqueue deadlocks"
	exchangeDeadlocks              = "exchange deadlocks"
	executeCount                   = "execute count"
	logons                         = "logons cumulative"
	parallelOpsDowngraded1To25Pct  = "Parallel operations downgraded 1 to 25 pct"
	parallelOpsDowngraded25To50Pct = "Parallel operations downgraded 25 to 50 pct"
	parallelOpsDowngraded50To75Pct = "Parallel operations downgraded 50 to 75 pct"
	parallelOpsDowngraded75To99Pct = "Parallel operations downgraded 75 to 99 pct"
	parallelOpsDowngradedToSerial  = "Parallel operations downgraded to serial"
	parallelOpsNotDowngraded       = "Parallel operations not downgraded"
	parseCountHard                 = "parse count (hard)"
	parseCountTotal                = "parse count (total)"
	pgaMemory                      = "session pga memory"
	physicalReadIORequests         = "physical read IO requests"
	physicalReads                  = "physical reads"
	physicalReadsDirect            = "physical reads direct"
	physicalWriteIORequests        = "physical write IO requests"
	physicalWrites                 = "physical writes"
	physicalWritesDirect           = "physical writes direct"
	queriesParallelized            = "queries parallelized"
	sessionLogicalReads            = "session logical reads"
	userCommits                    = "user commits"
	userRollbacks                  = "user rollbacks"

	// Buffer cache and DBWR v$sysstat names
	dbBlockChanges               = "db block changes"
	dbBlockGetsFromCache         = "db block gets from cache"
	dbwrCheckpointBuffersWritten = "DBWR checkpoint buffers written"
	dbwrCheckpoints              = "DBWR checkpoints"
	dirtyBuffersInspected        = "dirty buffers inspected"
	freeBufferInspected          = "free buffer inspected"
	freeBufferRequested          = "free buffer requested"

	// Redo log v$sysstat names
	redoBlocksWritten      = "redo blocks written"
	redoBufferAllocRetries = "redo buffer allocation retries"
	redoLogSpaceRequests   = "redo log space requests"
	redoLogSpaceWaitTime   = "redo log space wait time"
	redoSize               = "redo size"
	redoSynchTime          = "redo synch time"
	redoWriteTime          = "redo write time"
	redoWrites             = "redo writes"

	// I/O performance v$sysstat names
	physicalReadBytesStat            = "physical read bytes"
	physicalReadMultiBlockReqStat    = "physical read total multi block requests"
	physicalReadTotalBytesStat       = "physical read total bytes"
	physicalReadTotalIORequestsStat  = "physical read total IO requests"
	physicalWriteBytesStat           = "physical write bytes"
	physicalWriteMultiBlockReqStat   = "physical write total multi block requests"
	physicalWritesFromCacheStat      = "physical writes from cache"
	physicalWriteTotalBytesStat      = "physical write total bytes"
	physicalWriteTotalIORequestsStat = "physical write total IO requests"
	sqlnetBytesRecvFromClient        = "bytes received via SQL*Net from client"
	sqlnetBytesRecvFromDBLink        = "bytes received via SQL*Net from dblink"
	sqlnetBytesSentToClient          = "bytes sent via SQL*Net to client"
	sqlnetBytesSentToDBLink          = "bytes sent via SQL*Net to dblink"

	dbTimeStat                    = "DB time"
	enqueueConversionsStat        = "enqueue conversions"
	enqueueReleasesStat           = "enqueue releases"
	enqueueRequestsStat           = "enqueue requests"
	enqueueTimeoutsStat           = "enqueue timeouts"
	enqueueWaitsStat              = "enqueue waits"
	gcCurrentBlockReceiveTime     = "gc current block receive time"
	indexFastFullScansDirectStat  = "index fast full scans (direct read)"
	indexFastFullScansFullStat    = "index fast full scans (full)"
	indexFastFullScansRowidStat   = "index fast full scans (rowid ranges)"
	javaCallHeapLiveSize          = "java call heap live size"
	javaCallHeapTotalSize         = "java call heap total size"
	javaCallHeapUsedSize          = "java call heap used size"
	lobReadsStat                  = "lob reads"
	lobWritesStat                 = "lob writes"
	openedCursorsCurrentStat      = "opened cursors current"
	osSwaps                       = "OS Swaps"
	parseTimeCPUStat              = "parse time cpu"
	parseTimeElapsedStat          = "parse time elapsed"
	recoveryBlocksRead            = "recovery blocks read"
	recursiveCallsStat            = "recursive calls"
	recursiveCPUUsageStat         = "recursive cpu usage"
	sessionCursorCacheCountStat   = "session cursor cache count"
	sessionCursorCacheHitsStat    = "session cursor cache hits"
	sessionNonIdleWaitCount       = "non-idle wait count"
	sessionNonIdleWaitTime        = "non-idle wait time"
	sessionStoredProcedureSpace   = "session stored procedure space"
	smonInstanceRecoveryPosts     = "SMON posted for instance recovery"
	smonTxnRecoveryPosts          = "SMON posted for txn recovery for other instances"
	sortsDiskStat                 = "sorts (disk)"
	sortsMemoryStat               = "sorts (memory)"
	sortsRowsStat                 = "sorts (rows)"
	tableScanRowsGottenStat       = "table scan rows gotten"
	tableScansDirectReadStat      = "table scans (direct read)"
	tableScansLongTablesStat      = "table scans (long tables)"
	tableScansRowidRangesStat     = "table scans (rowid ranges)"
	transactionLockBackgroundTime = "transaction lock background get time"
	transactionLockForegroundTime = "transaction lock foreground wait time"
	transactionRollbacks          = "transaction rollbacks"
	userCallsStat                 = "user calls"

	sessionCountSQL = "select status, type, count(*) as VALUE FROM v$session GROUP BY status, type"
	// sessionCountCDBSQL extends sessionCountSQL with per-PDB breakdown via v$containers join.
	sessionCountCDBSQL      = "select s.status, s.type, c.name as PDB_NAME, count(*) as VALUE FROM v$session s, v$containers c WHERE s.con_id = c.con_id(+) GROUP BY s.status, s.type, c.name"
	systemResourceLimitsSQL = "select RESOURCE_NAME, CURRENT_UTILIZATION, LIMIT_VALUE, CASE WHEN TRIM(INITIAL_ALLOCATION) LIKE 'UNLIMITED' THEN '-1' ELSE TRIM(INITIAL_ALLOCATION) END as INITIAL_ALLOCATION, CASE WHEN TRIM(LIMIT_VALUE) LIKE 'UNLIMITED' THEN '-1' ELSE TRIM(LIMIT_VALUE) END as LIMIT_VALUE from v$resource_limit"
	// systemResourceLimitsPDBSQL derives resource limits for PDB connections (e.g. RDS Oracle) where
	// v$resource_limit returns no rows. Limits from v$parameter; usage from v$process, v$session,
	// v$transaction, v$lock. enqueue_locks and enqueue_resources are auto-managed in Oracle 19c and
	// not exposed as init parameters, so they are omitted.
	//
	// Caveat: transactions and dml_locks are auto-tuned when left at their
	// Oracle-computed default, so v$resource_limit reports them as UNLIMITED
	// (-1) from a root/standalone connection, while this query reports the
	// real computed value (e.g. 354, 1416) from a PDB connection. Same metric
	// name, different meaning depending on connection type.
	systemResourceLimitsPDBSQL = `SELECT
    RESOURCE_NAME,
    CURRENT_UTILIZATION,
    CASE
        WHEN LIMIT_VALUE IS NULL OR TRIM(LIMIT_VALUE) = 'UNLIMITED' THEN '-1'
        ELSE TRIM(LIMIT_VALUE)
    END AS LIMIT_VALUE
FROM (
  SELECT 'processes' AS RESOURCE_NAME,
         (SELECT COUNT(*) FROM v$process) AS CURRENT_UTILIZATION,
         (SELECT value FROM v$parameter WHERE name = 'processes') AS LIMIT_VALUE
  FROM dual
  UNION ALL
  SELECT 'sessions',
         (SELECT COUNT(*) FROM v$session),
         (SELECT value FROM v$parameter WHERE name = 'sessions')
  FROM dual
  UNION ALL
  SELECT 'transactions',
         (SELECT COUNT(*) FROM v$transaction),
         (SELECT value FROM v$parameter WHERE name = 'transactions')
  FROM dual
  UNION ALL
  SELECT 'dml_locks',
         (SELECT COUNT(*) FROM v$lock WHERE type = 'TM'),
         (SELECT value FROM v$parameter WHERE name = 'dml_locks')
  FROM dual
)`
	tablespaceUsageSQL = `
		select um.TABLESPACE_NAME, um.USED_SPACE, um.TABLESPACE_SIZE, ts.BLOCK_SIZE, ts.STATUS
		FROM DBA_TABLESPACE_USAGE_METRICS um INNER JOIN DBA_TABLESPACES ts
		ON um.TABLESPACE_NAME = ts.TABLESPACE_NAME`
	// tablespaceUsageWithMaxSQL extends tablespaceUsageSQL with autoextend max size from DBA_DATA_FILES.
	tablespaceUsageWithMaxSQL = `
		select um.TABLESPACE_NAME, um.USED_SPACE, um.TABLESPACE_SIZE, ts.BLOCK_SIZE, ts.STATUS,
		       NVL(mxb.MAX_BYTES, 0) as MAX_BYTES
		FROM DBA_TABLESPACE_USAGE_METRICS um
		INNER JOIN DBA_TABLESPACES ts ON um.TABLESPACE_NAME = ts.TABLESPACE_NAME
		LEFT JOIN (SELECT TABLESPACE_NAME, SUM(NVL(MAXBYTES, 0)) as MAX_BYTES FROM DBA_DATA_FILES GROUP BY TABLESPACE_NAME) mxb
		    ON um.TABLESPACE_NAME = mxb.TABLESPACE_NAME`
	// tablespaceUsageCDBSQL extends tablespaceUsageSQL for CDB root, using CDB_ views to cover all PDBs.
	tablespaceUsageCDBSQL = `
		SELECT c.name AS PDB_NAME, t.TABLESPACE_NAME, m.USED_SPACE, m.TABLESPACE_SIZE, t.BLOCK_SIZE, t.STATUS
		FROM CDB_TABLESPACE_USAGE_METRICS m, CDB_TABLESPACES t, v$containers c
		WHERE m.con_id(+) = t.con_id AND t.con_id = c.con_id AND m.TABLESPACE_NAME(+) = t.TABLESPACE_NAME`
	// tablespaceUsageCDBWithMaxSQL extends tablespaceUsageCDBSQL with autoextend max size from CDB_DATA_FILES.
	// Uses ANSI join syntax throughout (Oracle rejects mixing old-style (+) outer joins with ANSI joins).
	tablespaceUsageCDBWithMaxSQL = `
		SELECT c.name AS PDB_NAME, t.TABLESPACE_NAME, m.USED_SPACE, m.TABLESPACE_SIZE, t.BLOCK_SIZE, t.STATUS,
		       NVL(mxb.MAX_BYTES, 0) as MAX_BYTES
		FROM CDB_TABLESPACES t
		JOIN v$containers c ON t.con_id = c.con_id
		LEFT JOIN CDB_TABLESPACE_USAGE_METRICS m ON m.con_id = t.con_id AND m.TABLESPACE_NAME = t.TABLESPACE_NAME
		LEFT JOIN (SELECT TABLESPACE_NAME, CON_ID, SUM(NVL(MAXBYTES, 0)) as MAX_BYTES FROM CDB_DATA_FILES GROUP BY TABLESPACE_NAME, CON_ID) mxb
		    ON t.TABLESPACE_NAME = mxb.TABLESPACE_NAME AND t.con_id = mxb.CON_ID`
	// statsCDBSQL extends statsSQL for CDB root using v$con_sysstat (a Container Data Object)
	// which returns per-PDB rows with correct CON_IDs; v$sysstat always returns CON_ID=0 from CDB root.
	statsCDBSQL = `
		SELECT s.name AS NAME, s.value AS VALUE, c.name AS PDB_NAME
		FROM v$con_sysstat s
		JOIN v$containers c ON s.con_id = c.con_id`
	// asmDiskgroupSQL and asmDiskSQL are queried from the regular RDBMS connection (no +ASM instance
	// connection required) and return zero rows, not an error, on instances that don't use ASM.
	asmDiskgroupSQL = `
		SELECT NAME, TOTAL_MB, FREE_MB, USABLE_FILE_MB, OFFLINE_DISKS
		FROM V$ASM_DISKGROUP_STAT`
	asmDiskSQL = `
		SELECT dg.NAME AS DISKGROUP_NAME, d.NAME AS DISK_NAME,
		       d.READ_ERRS, d.WRITE_ERRS
		FROM V$ASM_DISK_STAT d
		JOIN V$ASM_DISKGROUP_STAT dg ON d.GROUP_NUMBER = dg.GROUP_NUMBER`
	dataDictHitRatioSQL = "SELECT (1-(SUM(getmisses)/SUM(gets))) * 100 as DATA_DICTIONARY_HIT_RATIO FROM v$rowcache WHERE getmisses + gets <> 0"
	osStatSQL           = "SELECT STAT_NAME, VALUE FROM v$osstat WHERE STAT_NAME IN ('LOAD', 'NUM_CPUS', 'PHYSICAL_MEMORY_BYTES')"
	recycleBinSizeSQL   = "SELECT nvl(SUM(SPACE*(SELECT value FROM v$parameter WHERE name = 'db_block_size')),0) as RECYCLE_BIN_SIZE_BYTES FROM dba_recyclebin"
	sgaInfoSQL          = "SELECT NAME, BYTES FROM v$sgainfo"
	storageUsageSQL     = "WITH total_bytes AS (SELECT SUM(bytes) AS total FROM dba_data_files) SELECT (total - (SELECT SUM(bytes) FROM dba_free_space)) AS USED_DB_SIZE, total AS ALLOCATED_DB_SIZE FROM total_bytes"

	osStatNameLoad           = "LOAD"
	osStatNameNumCPUs        = "NUM_CPUS"
	osStatNamePhysicalMemory = "PHYSICAL_MEMORY_BYTES"

	colAllocatedDBSize      = "ALLOCATED_DB_SIZE"
	colASMDiskgroupName     = "NAME"
	colASMFreeMB            = "FREE_MB"
	colASMTotalMB           = "TOTAL_MB"
	colASMUsableFreeMB      = "USABLE_FILE_MB"
	colASMOfflineDisks      = "OFFLINE_DISKS"
	colASMDiskDiskgroupName = "DISKGROUP_NAME"
	colASMDiskName          = "DISK_NAME"
	colASMDiskReadErrs      = "READ_ERRS"
	colASMDiskWriteErrs     = "WRITE_ERRS"
	colDataDictHitRatio     = "DATA_DICTIONARY_HIT_RATIO"
	colMetricName           = "METRIC_NAME"
	colName                 = "NAME"
	colOSStatName           = "STAT_NAME"
	colRecycleBinSizeBytes  = "RECYCLE_BIN_SIZE_BYTES"
	colSGAInfoBytes         = "BYTES"
	colSGAInfoName          = "NAME"
	colUsedDBSize           = "USED_DB_SIZE"
	colValue                = "VALUE"

	// sgaMaxSize is the row name routed to oracledb.sga.limit; other rows
	// are looked up in sgaComponentNames.
	sgaMaxSize = "Maximum SGA Size"

	sqlIDAttr        = "SQL_ID"
	childAddressAttr = "CHILD_ADDRESS"
	childNumberAttr  = "CHILD_NUMBER"
	sqlTextAttr      = "SQL_FULLTEXT"
	serviceAttr      = "SERVICE"
	dbNamespaceAttr  = "DB_NAMESPACE"
	dbSystemNameVal  = "oracle"

	defaultServiceName = "unknown_service:oracle"

	// defaultOraclePort is the port the Oracle driver connects to when the target omits one.
	defaultOraclePort = int64(1521)

	queryExecutionMetric        = "EXECUTIONS"
	elapsedTimeMetric           = "ELAPSED_TIME"
	cpuTimeMetric               = "CPU_TIME"
	applicationWaitTimeMetric   = "APPLICATION_WAIT_TIME"
	concurrencyWaitTimeMetric   = "CONCURRENCY_WAIT_TIME"
	userIoWaitTimeMetric        = "USER_IO_WAIT_TIME"
	clusterWaitTimeMetric       = "CLUSTER_WAIT_TIME"
	rowsProcessedMetric         = "ROWS_PROCESSED"
	bufferGetsMetric            = "BUFFER_GETS"
	physicalReadRequestsMetric  = "PHYSICAL_READ_REQUESTS"
	physicalWriteRequestsMetric = "PHYSICAL_WRITE_REQUESTS"
	physicalReadBytesMetric     = "PHYSICAL_READ_BYTES"
	physicalWriteBytesMetric    = "PHYSICAL_WRITE_BYTES"
	queryDiskReadsMetric        = "DISK_READS"
	queryDirectReadsMetric      = "DIRECT_READS"
	queryDirectWritesMetric     = "DIRECT_WRITES"
	procedureExecutionsMetric   = "PROCEDURE_EXECUTIONS"

	// Stored procedure columns
	objectIDAttr    = "PROGRAM_ID"
	objectNameAttr  = "PROCEDURE_NAME"
	objectTypeAttr  = "PROCEDURE_TYPE"
	commandTypeAttr = "COMMAND_TYPE"
	schemaNameAttr  = "SCHEMA_NAME"

	// Plan metadata columns
	firstLoadTimeAttr = "FIRST_LOAD_TIME"
	lastLoadTimeAttr  = "LAST_LOAD_TIME"
	planHashValueAttr = "PLAN_HASH_VALUE"

	// Procedure metrics columns
	connectionIDAttr    = "CON_ID"
	innerObjectNameAttr = "OBJECT_NAME"
	lastActiveTimeAttr  = "LAST_ACTIVE_TIME"

	// Procedure source columns
	procNameAttr  = "NAME"
	procOwnerAttr = "OWNER"
	procTextAttr  = "TEXT"
	procTypeAttr  = "TYPE"
)

var (
	//go:embed templates/oracleQuerySampleSql.tmpl
	samplesQuery string
	//go:embed templates/oracleQuerySampleCDBSql.tmpl
	samplesCDBQuery string
	//go:embed templates/oracleQuerySampleStatsSql.tmpl
	samplesStatsQuery string
	//go:embed templates/oracleQueryMetricsAndTextSql.tmpl
	oracleQueryMetricsSQL string
	//go:embed templates/oracleQueryMetricsAndTextCDBSql.tmpl
	oracleQueryMetricsCDBSQL string
	//go:embed templates/oracleQueryPlanSql.tmpl
	oracleQueryPlanDataSQL string
	//go:embed templates/oracleSessionEventSql.tmpl
	sessionEventQuery string
	//go:embed templates/oracleProcedureMetricsSql.tmpl
	oracleProcedureMetricsSQL string
	//go:embed templates/oracleProcedureMetricsCDBSql.tmpl
	oracleProcedureMetricsCDBSQL string
	//go:embed templates/oracleProcedureSourceSql.tmpl
	oracleProcedureSourceSQL string
	//go:embed templates/oracleProcedureSourceCDBSql.tmpl
	oracleProcedureSourceCDBSQL string
)

// sgaComponentNames maps V$SGAINFO.NAME values to the snake_case enum keys
// declared for oracledb.sga.component.name in metadata.yaml. Rows whose name
// is not in this map are skipped so that sum(oracledb.sga.usage) stays
// consistent with oracledb.sga.limit.
var sgaComponentNames = map[string]metadata.AttributeOracledbSgaComponentName{
	"Buffer Cache Size":        metadata.AttributeOracledbSgaComponentNameBufferCache,
	"Data Transfer Cache Size": metadata.AttributeOracledbSgaComponentNameDataTransferCache,
	"Fixed SGA Size":           metadata.AttributeOracledbSgaComponentNameFixedSga,
	"In-Memory Area Size":      metadata.AttributeOracledbSgaComponentNameInMemoryArea,
	"Java Pool Size":           metadata.AttributeOracledbSgaComponentNameJavaPool,
	"Large Pool Size":          metadata.AttributeOracledbSgaComponentNameLargePool,
	"Redo Buffers":             metadata.AttributeOracledbSgaComponentNameRedoBuffers,
	"Shared IO Pool Size":      metadata.AttributeOracledbSgaComponentNameSharedIoPool,
	"Shared Pool Size":         metadata.AttributeOracledbSgaComponentNameSharedPool,
	"Streams Pool Size":        metadata.AttributeOracledbSgaComponentNameStreamsPool,
}

type dbProviderFunc func() (*sql.DB, error)

type clientProviderFunc func(*sql.DB, string, *zap.Logger) dbClient

type oracleScraper struct {
	statsClient                   dbClient
	tablespaceUsageClient         dbClient
	systemResourceLimitsClient    dbClient
	systemResourceLimitsPDBClient dbClient
	sessionCountClient            dbClient
	// isCDBRoot is true when connected to a CDB root (Oracle 12c+); enables per-PDB queries.
	isCDBRoot bool
	// useCDBProceduresView enables the CDB_PROCEDURES-qualified join for top_query and top_procedure. Separate
	// from isCDBRoot because the per-PDB metric views and the cross-container dictionary views are granted
	// separately.
	useCDBProceduresView bool
	// useCDBDictionaryViews additionally enables the CDB_OBJECTS-qualified join needed by query_sample. It
	// requires CDB_PROCEDURES and CDB_OBJECTS, a strict superset of useCDBProceduresView's grant.
	useCDBDictionaryViews    bool
	oracleQueryMetricsClient dbClient
	oraclePlanDataClient     dbClient
	samplesQueryClient       dbClient
	sessionEventClient       dbClient
	dataDictHitRatioClient   dbClient
	osStatClient             dbClient
	recycleBinSizeClient     dbClient
	sgaInfoClient            dbClient
	storageUsageClient       dbClient
	asmDiskgroupClient       dbClient
	asmDiskClient            dbClient
	sysmetricClient          dbClient
	sysmetricCDBClient       dbClient
	db                       *sql.DB
	// dbCleanup, if set, releases resources tied to the db connection (e.g. the
	// gokrb5 client and its TGT-renewal goroutine for Kerberos auth). Called on
	// shutdown after the db is closed.
	dbCleanup              func()
	clientProviderFunc     clientProviderFunc
	mb                     *metadata.MetricsBuilder
	lb                     *metadata.LogsBuilder
	dbProviderFunc         dbProviderFunc
	logger                 *zap.Logger
	id                     component.ID
	instanceName           string
	hostName               string
	scrapeCfg              scraperhelper.ControllerConfig
	startTime              pcommon.Timestamp
	metricsBuilderConfig   metadata.MetricsBuilderConfig
	logsBuilderConfig      metadata.LogsBuilderConfig
	metricCache            *lru.Cache[string, map[string]int64]
	planCache              *lru.Cache[planCacheKey, planSnapshot]
	topQueryCollectCfg     TopQueryCollection
	obfuscator             *obfuscator
	querySampleCfg         QuerySample
	sessionWaitEventCfg    SessionWaitEvent
	serviceInstanceID      string
	serverAddress          string
	serverPort             int64
	lastExecutionTimestamp time.Time

	oracleProcedureMetricsClient  dbClient
	procedureMetricCache          *lru.Cache[string, map[string]int64]
	procedureMetricsCfg           ProcedureMetrics
	lastProcedureMetricsTimestamp time.Time
	// instanceInfo holds Oracle deployment metadata detected once at start().
	// All fields are best-effort: detection failures are logged and leave the
	// field at its zero value; they never prevent the receiver from starting.
	instanceInfo oracleInstanceInfo
}

func newScraper(metricsBuilder *metadata.MetricsBuilder, metricsBuilderConfig metadata.MetricsBuilderConfig, scrapeCfg scraperhelper.ControllerConfig, logger *zap.Logger, providerFunc dbProviderFunc, clientProviderFunc clientProviderFunc, instanceName, hostName string, dbCleanup func()) (scraper.Metrics, error) {
	serverAddress, serverPort, serviceInstanceID := resolveInstanceIdentity(hostName, instanceName, logger)
	s := &oracleScraper{
		mb:                   metricsBuilder,
		metricsBuilderConfig: metricsBuilderConfig,
		scrapeCfg:            scrapeCfg,
		logger:               logger,
		dbProviderFunc:       providerFunc,
		dbCleanup:            dbCleanup,
		clientProviderFunc:   clientProviderFunc,
		instanceName:         instanceName,
		hostName:             hostName,
		serviceInstanceID:    serviceInstanceID,
		serverAddress:        serverAddress,
		serverPort:           serverPort,
	}
	return scraper.NewMetrics(s.scrape, scraper.WithShutdown(s.shutdown), scraper.WithStart(s.start))
}

func newLogsScraper(logsBuilder *metadata.LogsBuilder, logsBuilderConfig metadata.LogsBuilderConfig, scrapeCfg scraperhelper.ControllerConfig,
	logger *zap.Logger, providerFunc dbProviderFunc, clientProviderFunc clientProviderFunc, instanceName string, metricCache *lru.Cache[string, map[string]int64],
	topQueryCollectCfg TopQueryCollection, querySampleCfg QuerySample, sessionWaitEventCfg SessionWaitEvent, hostName string, dbCleanup func(),
	procedureMetricCache *lru.Cache[string, map[string]int64], procedureMetricsCfg ProcedureMetrics,
) (scraper.Logs, error) {
	serverAddress, serverPort, serviceInstanceID := resolveInstanceIdentity(hostName, instanceName, logger)
	s := &oracleScraper{
		lb:                   logsBuilder,
		logsBuilderConfig:    logsBuilderConfig,
		scrapeCfg:            scrapeCfg,
		logger:               logger,
		dbProviderFunc:       providerFunc,
		dbCleanup:            dbCleanup,
		clientProviderFunc:   clientProviderFunc,
		instanceName:         instanceName,
		metricCache:          metricCache,
		topQueryCollectCfg:   topQueryCollectCfg,
		querySampleCfg:       querySampleCfg,
		sessionWaitEventCfg:  sessionWaitEventCfg,
		hostName:             hostName,
		obfuscator:           newObfuscator(),
		serviceInstanceID:    serviceInstanceID,
		serverAddress:        serverAddress,
		serverPort:           serverPort,
		procedureMetricCache: procedureMetricCache,
		procedureMetricsCfg:  procedureMetricsCfg,
	}
	return scraper.NewLogs(s.scrapeLogs, scraper.WithShutdown(s.shutdown), scraper.WithStart(s.start))
}

// buildTablespaceSQL selects the tablespace query variant for the connection type,
// including the DBA_DATA_FILES/CDB_DATA_FILES join only when needed.
func (s *oracleScraper) buildTablespaceSQL() string {
	withMax := s.metricsBuilderConfig.Metrics.OracledbTablespaceLimit.Enabled
	switch {
	case s.isCDBRoot && withMax:
		return tablespaceUsageCDBWithMaxSQL
	case s.isCDBRoot:
		return tablespaceUsageCDBSQL
	case withMax:
		return tablespaceUsageWithMaxSQL
	default:
		return tablespaceUsageSQL
	}
}

func (s *oracleScraper) buildProcedureMetricsSQL() string {
	if s.useCDBProceduresView {
		return oracleProcedureMetricsCDBSQL
	}
	return oracleProcedureMetricsSQL
}

type procedureSourceQuery struct {
	sql  string
	args []any
}

func (q procedureSourceQuery) SQL() string { return q.sql }
func (q procedureSourceQuery) Args() []any { return q.args }

func buildProcedureSourceQuery(identities []procedureIdentity, isCDB bool) procedureSourceQuery {
	tuples := make([]string, len(identities))
	argsPerIdentity := 3
	if isCDB {
		argsPerIdentity = 4
	}
	args := make([]any, 0, len(identities)*argsPerIdentity)

	for i, id := range identities {
		n := strconv.Itoa(i)
		if isCDB {
			tuples[i] = fmt.Sprintf("(:owner%s, :name%s, :type%s, :connectionid%s)", n, n, n, n)
			args = append(args,
				sql.Named("owner"+n, id.owner),
				sql.Named("name"+n, id.name),
				sql.Named("type"+n, id.procType),
				sql.Named("connectionid"+n, id.connectionID),
			)
		} else {
			tuples[i] = fmt.Sprintf("(:owner%s, :name%s, :type%s)", n, n, n)
			args = append(args,
				sql.Named("owner"+n, id.owner),
				sql.Named("name"+n, id.name),
				sql.Named("type"+n, id.procType),
			)
		}
	}

	tmpl := oracleProcedureSourceSQL
	if isCDB {
		tmpl = oracleProcedureSourceCDBSQL
	}
	return procedureSourceQuery{
		sql:  fmt.Sprintf(tmpl, strings.Join(tuples, ",")),
		args: args,
	}
}

func isWrappedDefinition(definition string) bool {
	firstLine := definition
	if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	return strings.HasSuffix(strings.TrimSpace(firstLine), " wrapped")
}

func groupSourceRowsByIdentity(rows []metricRow, isCDB bool) map[procedureIdentity]string {
	builders := make(map[procedureIdentity]*strings.Builder)
	for _, row := range rows {
		if _, ok := row[procOwnerAttr]; !ok {
			continue
		}
		if _, ok := row[procNameAttr]; !ok {
			continue
		}
		if _, ok := row[procTypeAttr]; !ok {
			continue
		}
		if isCDB {
			if _, ok := row[connectionIDAttr]; !ok {
				continue
			}
		}
		id := procedureIdentity{owner: row[procOwnerAttr], name: row[procNameAttr], procType: row[procTypeAttr], connectionID: row[connectionIDAttr]}
		if builders[id] == nil {
			builders[id] = &strings.Builder{}
		}
		builders[id].WriteString(row[procTextAttr])
	}
	result := make(map[procedureIdentity]string, len(builders))
	for id, b := range builders {
		def := b.String()
		if isWrappedDefinition(def) {
			def = ""
		}
		result[id] = def
	}
	return result
}

func (s *oracleScraper) fetchProcedureDefinitions(ctx context.Context, hits []procedureMetricCacheHit) (map[procedureIdentity]string, error) {
	if len(hits) == 0 {
		return nil, nil
	}

	identities := make([]procedureIdentity, len(hits))
	for i := range hits {
		identities[i] = hits[i].identity()
	}
	q := buildProcedureSourceQuery(identities, s.useCDBProceduresView)

	rawRows, err := s.clientProviderFunc(s.db, q.SQL(), s.logger).metricRows(ctx, q.Args()...)
	if err != nil {
		return nil, err
	}

	return groupSourceRowsByIdentity(rawRows, s.useCDBProceduresView), nil
}

func (s *oracleScraper) buildTopQuerySQL() string {
	if s.useCDBProceduresView {
		return oracleQueryMetricsCDBSQL
	}
	return oracleQueryMetricsSQL
}

func (s *oracleScraper) buildQuerySampleSQL() string {
	if s.useCDBDictionaryViews {
		return samplesCDBQuery
	}
	return samplesQuery
}

func (s *oracleScraper) start(ctx context.Context, _ component.Host) error {
	s.startTime = pcommon.NewTimestampFromTime(time.Now())
	var err error
	if s.logsBuilderConfig.Events.DbServerTopQuery.Enabled && s.topQueryCollectCfg.QueryPlanCacheTTL > 0 {
		s.planCache, err = lru.New[planCacheKey, planSnapshot](s.topQueryCollectCfg.QueryPlanCacheSize)
		if err != nil {
			return fmt.Errorf("failed to create query plan cache: %w", err)
		}
	}
	s.db, err = s.dbProviderFunc()
	if err != nil {
		return fmt.Errorf("failed to open db connection: %w", err)
	}
	if s.db != nil {
		versionSQL := instanceVersionSQL
		if s.metricsBuilderConfig.ResourceAttributes.OracleDbEdition.Enabled ||
			s.logsBuilderConfig.ResourceAttributes.OracleDbEdition.Enabled {
			versionSQL = instanceVersionEditionSQL
		}
		s.instanceInfo = detectInstanceInfo(
			ctx,
			s.clientProviderFunc(s.db, versionSQL, s.logger),
			s.clientProviderFunc(s.db, instanceCDBSQL, s.logger),
			s.clientProviderFunc(s.db, instanceConTypeSQL, s.logger),
			s.clientProviderFunc(s.db, instanceConNameSQL, s.logger),
			s.clientProviderFunc(s.db, instanceRDSSQL, s.logger),
			s.clientProviderFunc(s.db, instanceOCISQL, s.logger),
			s.clientProviderFunc(s.db, instanceOCICDBServicesSQL, s.logger),
			s.logger,
		)
	}
	// Enable CDB-aware queries only when connected to a CDB root and the user
	// has the grants for per-PDB collection; otherwise use single-container
	// queries so upgrades without the new grants keep working.
	s.isCDBRoot = s.instanceInfo.isCDB && !s.instanceInfo.connectedToPDB &&
		s.hasContainerGrants(ctx, s.clientProviderFunc(s.db, containerGrantsProbeSQL, s.logger))
	if s.isCDBRoot {
		s.logger.Info("oracledbreceiver: connected to CDB root; using CDB-aware queries for per-PDB metrics")
		s.statsClient = s.clientProviderFunc(s.db, statsCDBSQL, s.logger)
		s.sessionCountClient = s.clientProviderFunc(s.db, sessionCountCDBSQL, s.logger)
	} else {
		s.statsClient = s.clientProviderFunc(s.db, statsSQL, s.logger)
		s.sessionCountClient = s.clientProviderFunc(s.db, sessionCountSQL, s.logger)
	}
	// Granted separately from the per-PDB metric views probed above; without them the DBA_* variants still work.
	s.useCDBProceduresView = s.instanceInfo.isCDB && !s.instanceInfo.connectedToPDB &&
		s.hasCDBDictionaryGrants(ctx, s.clientProviderFunc(s.db, cdbProceduresGrantProbeSQL, s.logger),
			"oracledbreceiver: CDB_PROCEDURES not readable; falling back to DBA_PROCEDURES, which cannot attribute PDB-owned procedures from a CDB root. See the receiver README 'CDB-root connections' section.")
	if s.useCDBProceduresView {
		s.logger.Debug("oracledbreceiver: using CDB_PROCEDURES for container-qualified procedure lookups")
	}
	// query_sample additionally joins CDB_OBJECTS, so it is gated on a separate, stricter probe.
	s.useCDBDictionaryViews = s.instanceInfo.isCDB && !s.instanceInfo.connectedToPDB &&
		s.hasCDBDictionaryGrants(ctx, s.clientProviderFunc(s.db, cdbDictionaryGrantsProbeSQL, s.logger),
			"oracledbreceiver: CDB_PROCEDURES/CDB_OBJECTS not readable; falling back to DBA_* dictionary views, which cannot attribute PDB-owned objects from a CDB root. See the receiver README 'CDB-root connections' section.")
	if s.useCDBDictionaryViews {
		s.logger.Debug("oracledbreceiver: using container-qualified dictionary joins for query-sample collection")
	}
	if s.logsBuilderConfig.Events.DbServerProcedureDefinition.Enabled &&
		!s.logsBuilderConfig.Events.DbServerTopProcedure.Enabled {
		s.logger.Warn("db.server.procedure_definition is enabled but db.server.top_procedure is not — no definition events will be emitted")
	}

	s.tablespaceUsageClient = s.clientProviderFunc(s.db, s.buildTablespaceSQL(), s.logger)
	s.systemResourceLimitsClient = s.clientProviderFunc(s.db, systemResourceLimitsSQL, s.logger)
	if s.instanceInfo.connectedToPDB {
		s.systemResourceLimitsPDBClient = s.clientProviderFunc(s.db, systemResourceLimitsPDBSQL, s.logger)
	}
	s.samplesQueryClient = s.clientProviderFunc(s.db, s.buildQuerySampleSQL(), s.logger)
	s.sessionEventClient = s.clientProviderFunc(s.db, sessionEventQuery, s.logger)
	s.dataDictHitRatioClient = s.clientProviderFunc(s.db, dataDictHitRatioSQL, s.logger)
	s.osStatClient = s.clientProviderFunc(s.db, osStatSQL, s.logger)
	s.recycleBinSizeClient = s.clientProviderFunc(s.db, recycleBinSizeSQL, s.logger)
	s.sgaInfoClient = s.clientProviderFunc(s.db, sgaInfoSQL, s.logger)
	s.storageUsageClient = s.clientProviderFunc(s.db, storageUsageSQL, s.logger)
	s.asmDiskgroupClient = s.clientProviderFunc(s.db, asmDiskgroupSQL, s.logger)
	s.asmDiskClient = s.clientProviderFunc(s.db, asmDiskSQL, s.logger)
	s.sysmetricClient = s.clientProviderFunc(s.db, sysmetricSQL, s.logger)
	// sysmetricCDBSQL works from both CDB root and PDB connections (v$containers is accessible in both).
	// For PDB connections (e.g. RDS Oracle), it returns the sysmetric metrics available in PDB context.
	if s.isCDBRoot || (s.instanceInfo.isCDB && s.instanceInfo.connectedToPDB) {
		s.sysmetricCDBClient = s.clientProviderFunc(s.db, sysmetricCDBSQL, s.logger)
	}
	return nil
}

func (s *oracleScraper) scrape(ctx context.Context) (pmetric.Metrics, error) {
	s.logger.Debug("Begin scrape")

	var scrapeErrors []error

	runStats := s.metricsBuilderConfig.Metrics.OracledbEnqueueDeadlocks.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbExchangeDeadlocks.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbExecutions.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParseCalls.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbHardParses.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbUserCommits.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbUserRollbacks.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalReads.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalReadsDirect.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalReadIoRequests.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalWrites.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalWritesDirect.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalWriteIoRequests.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbQueriesParallelized.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbDdlStatementsParallelized.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbDmlStatementsParallelized.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParallelOperationsNotDowngraded.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParallelOperationsDowngradedToSerial.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParallelOperationsDowngraded1To25Pct.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParallelOperationsDowngraded25To50Pct.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParallelOperationsDowngraded50To75Pct.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParallelOperationsDowngraded75To99Pct.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbLogicalReads.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCPUTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPgaMemory.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbDbBlockGets.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbConsistentGets.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbLogons.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalIoCacheWrites.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalIoRequests.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalIoTransferred.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSqlnetIoTransferred.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCallCount.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCallRecursiveCPUTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCursorCacheHits.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCursorCacheSize.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCursorOpen.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbDbTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbEnqueueOperations.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbGcCurrentBlockTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbJvmMemoryCommitted.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbJvmMemoryLive.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbJvmMemoryUsed.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbLobOperations.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbLockTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbOsSwaps.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParseCPUTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParseElapsedTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRecoveryBlocks.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbScanCount.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbScanTableRows.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSessionStoredProcedureMemory.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSessionWaitTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSessionWaits.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSmonPosts.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSortOperations.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSortRows.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbTransactionRollbacks.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbBufferCacheBlockChanges.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbBufferCacheBlockGets.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbBufferInspected.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbBufferRequests.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCheckpointBuffers.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCheckpointCompleted.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRedoTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRedoSize.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRedoOperations.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRedoBlocks.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRedoRequests.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRedoRetries.Enabled
	if runStats {
		now := pcommon.NewTimestampFromTime(time.Now())
		statsQueryName := statsSQL
		if s.isCDBRoot {
			statsQueryName = statsCDBSQL
		}
		rows, execError := s.statsClient.metricRows(ctx)
		if execError != nil {
			scrapeErrors = append(scrapeErrors, fmt.Errorf("error executing %s: %w", statsQueryName, execError))
		}

		for _, row := range rows {
			pdbName := s.pdbNameForRow(row)
			switch row[colName] {
			case enqueueDeadlocks:
				err := s.mb.RecordOracledbEnqueueDeadlocksDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case exchangeDeadlocks:
				err := s.mb.RecordOracledbExchangeDeadlocksDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case executeCount:
				err := s.mb.RecordOracledbExecutionsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parseCountTotal:
				err := s.mb.RecordOracledbParseCallsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parseCountHard:
				err := s.mb.RecordOracledbHardParsesDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case userCommits:
				err := s.mb.RecordOracledbUserCommitsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case userRollbacks:
				err := s.mb.RecordOracledbUserRollbacksDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalReads:
				err := s.mb.RecordOracledbPhysicalReadsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalReadsDirect:
				err := s.mb.RecordOracledbPhysicalReadsDirectDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalReadIORequests:
				err := s.mb.RecordOracledbPhysicalReadIoRequestsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalWrites:
				err := s.mb.RecordOracledbPhysicalWritesDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalWritesDirect:
				err := s.mb.RecordOracledbPhysicalWritesDirectDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalWriteIORequests:
				err := s.mb.RecordOracledbPhysicalWriteIoRequestsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case queriesParallelized:
				err := s.mb.RecordOracledbQueriesParallelizedDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case ddlStatementsParallelized:
				err := s.mb.RecordOracledbDdlStatementsParallelizedDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case dmlStatementsParallelized:
				err := s.mb.RecordOracledbDmlStatementsParallelizedDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parallelOpsNotDowngraded:
				err := s.mb.RecordOracledbParallelOperationsNotDowngradedDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parallelOpsDowngradedToSerial:
				err := s.mb.RecordOracledbParallelOperationsDowngradedToSerialDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parallelOpsDowngraded1To25Pct:
				err := s.mb.RecordOracledbParallelOperationsDowngraded1To25PctDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parallelOpsDowngraded25To50Pct:
				err := s.mb.RecordOracledbParallelOperationsDowngraded25To50PctDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parallelOpsDowngraded50To75Pct:
				err := s.mb.RecordOracledbParallelOperationsDowngraded50To75PctDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parallelOpsDowngraded75To99Pct:
				err := s.mb.RecordOracledbParallelOperationsDowngraded75To99PctDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sessionLogicalReads:
				err := s.mb.RecordOracledbLogicalReadsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case cpuTime:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", cpuTime, row[colValue], err))
				} else {
					value /= 100
					s.mb.RecordOracledbCPUTimeDataPoint(now, value, pdbName)
				}
			case pgaMemory:
				err := s.mb.RecordOracledbPgaMemoryDataPoint(pcommon.NewTimestampFromTime(time.Now()), row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case dbBlockGets:
				err := s.mb.RecordOracledbDbBlockGetsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case consistentGets:
				err := s.mb.RecordOracledbConsistentGetsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case logons:
				err := s.mb.RecordOracledbLogonsDataPoint(now, row[colValue], pdbName)
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalReadBytesStat:
				if err := s.mb.RecordOracledbPhysicalIoTransferredDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionRead, metadata.AttributeDiskIoTypeBuffered, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalWriteBytesStat:
				if err := s.mb.RecordOracledbPhysicalIoTransferredDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionWrite, metadata.AttributeDiskIoTypeBuffered, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalReadTotalBytesStat:
				if err := s.mb.RecordOracledbPhysicalIoTransferredDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionRead, metadata.AttributeDiskIoTypeTotal, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalWriteTotalBytesStat:
				if err := s.mb.RecordOracledbPhysicalIoTransferredDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionWrite, metadata.AttributeDiskIoTypeTotal, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalReadTotalIORequestsStat:
				if err := s.mb.RecordOracledbPhysicalIoRequestsDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionRead, metadata.AttributeDiskIoBlockSizeAll, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalWriteTotalIORequestsStat:
				if err := s.mb.RecordOracledbPhysicalIoRequestsDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionWrite, metadata.AttributeDiskIoBlockSizeAll, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalReadMultiBlockReqStat:
				if err := s.mb.RecordOracledbPhysicalIoRequestsDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionRead, metadata.AttributeDiskIoBlockSizeMulti, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalWriteMultiBlockReqStat:
				if err := s.mb.RecordOracledbPhysicalIoRequestsDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionWrite, metadata.AttributeDiskIoBlockSizeMulti, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case physicalWritesFromCacheStat:
				if err := s.mb.RecordOracledbPhysicalIoCacheWritesDataPoint(now, row[colValue], pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sqlnetBytesRecvFromClient:
				if err := s.mb.RecordOracledbSqlnetIoTransferredDataPoint(now, row[colValue], metadata.AttributeNetworkIoDirectionReceive, metadata.AttributeDestinationTypeClient, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sqlnetBytesSentToClient:
				if err := s.mb.RecordOracledbSqlnetIoTransferredDataPoint(now, row[colValue], metadata.AttributeNetworkIoDirectionTransmit, metadata.AttributeDestinationTypeClient, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sqlnetBytesRecvFromDBLink:
				if err := s.mb.RecordOracledbSqlnetIoTransferredDataPoint(now, row[colValue], metadata.AttributeNetworkIoDirectionReceive, metadata.AttributeDestinationTypeDblink, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sqlnetBytesSentToDBLink:
				if err := s.mb.RecordOracledbSqlnetIoTransferredDataPoint(now, row[colValue], metadata.AttributeNetworkIoDirectionTransmit, metadata.AttributeDestinationTypeDblink, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case tableScansDirectReadStat:
				if err := s.mb.RecordOracledbScanCountDataPoint(now, row[colValue], metadata.AttributeOracledbScanTypeTable, metadata.AttributeOracledbScanModeDirectRead); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case tableScansLongTablesStat:
				if err := s.mb.RecordOracledbScanCountDataPoint(now, row[colValue], metadata.AttributeOracledbScanTypeTable, metadata.AttributeOracledbScanModeLongTables); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case tableScansRowidRangesStat:
				if err := s.mb.RecordOracledbScanCountDataPoint(now, row[colValue], metadata.AttributeOracledbScanTypeTable, metadata.AttributeOracledbScanModeRowidRanges); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case tableScanRowsGottenStat:
				if err := s.mb.RecordOracledbScanTableRowsDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case indexFastFullScansDirectStat:
				if err := s.mb.RecordOracledbScanCountDataPoint(now, row[colValue], metadata.AttributeOracledbScanTypeIndexFastFull, metadata.AttributeOracledbScanModeDirectRead); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case indexFastFullScansFullStat:
				if err := s.mb.RecordOracledbScanCountDataPoint(now, row[colValue], metadata.AttributeOracledbScanTypeIndexFastFull, metadata.AttributeOracledbScanModeFull); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case indexFastFullScansRowidStat:
				if err := s.mb.RecordOracledbScanCountDataPoint(now, row[colValue], metadata.AttributeOracledbScanTypeIndexFastFull, metadata.AttributeOracledbScanModeRowidRanges); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case enqueueConversionsStat:
				if err := s.mb.RecordOracledbEnqueueOperationsDataPoint(now, row[colValue], metadata.AttributeOracledbEnqueueTypeConversions); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case enqueueReleasesStat:
				if err := s.mb.RecordOracledbEnqueueOperationsDataPoint(now, row[colValue], metadata.AttributeOracledbEnqueueTypeReleases); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case enqueueRequestsStat:
				if err := s.mb.RecordOracledbEnqueueOperationsDataPoint(now, row[colValue], metadata.AttributeOracledbEnqueueTypeRequests); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case enqueueTimeoutsStat:
				if err := s.mb.RecordOracledbEnqueueOperationsDataPoint(now, row[colValue], metadata.AttributeOracledbEnqueueTypeTimeouts); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case enqueueWaitsStat:
				if err := s.mb.RecordOracledbEnqueueOperationsDataPoint(now, row[colValue], metadata.AttributeOracledbEnqueueTypeWaits); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case lobReadsStat:
				if err := s.mb.RecordOracledbLobOperationsDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionRead); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case lobWritesStat:
				if err := s.mb.RecordOracledbLobOperationsDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionWrite); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case parseTimeCPUStat:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", parseTimeCPUStat, row[colValue], err))
				} else {
					value /= 100
					s.mb.RecordOracledbParseCPUTimeDataPoint(now, value)
				}
			case parseTimeElapsedStat:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", parseTimeElapsedStat, row[colValue], err))
				} else {
					value /= 100
					s.mb.RecordOracledbParseElapsedTimeDataPoint(now, value)
				}
			case sortsDiskStat:
				if err := s.mb.RecordOracledbSortOperationsDataPoint(now, row[colValue], metadata.AttributeOracledbSortTypeDisk); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sortsMemoryStat:
				if err := s.mb.RecordOracledbSortOperationsDataPoint(now, row[colValue], metadata.AttributeOracledbSortTypeMemory); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sortsRowsStat:
				if err := s.mb.RecordOracledbSortRowsDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sessionCursorCacheHitsStat:
				if err := s.mb.RecordOracledbCursorCacheHitsDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sessionCursorCacheCountStat:
				if err := s.mb.RecordOracledbCursorCacheSizeDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case openedCursorsCurrentStat:
				if err := s.mb.RecordOracledbCursorOpenDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case userCallsStat:
				if err := s.mb.RecordOracledbCallCountDataPoint(now, row[colValue], metadata.AttributeOracledbCallTypeUser); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case recursiveCallsStat:
				if err := s.mb.RecordOracledbCallCountDataPoint(now, row[colValue], metadata.AttributeOracledbCallTypeRecursive); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case recursiveCPUUsageStat:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", recursiveCPUUsageStat, row[colValue], err))
				} else {
					value /= 100
					s.mb.RecordOracledbCallRecursiveCPUTimeDataPoint(now, value)
				}
			case dbTimeStat:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", dbTimeStat, row[colValue], err))
				} else {
					value /= 100
					s.mb.RecordOracledbDbTimeDataPoint(now, value, metadata.AttributeOracledbSessionTypeForeground)
				}
			// Buffer cache and DBWR v$sysstat statistics
			case dbBlockChanges:
				if err := s.mb.RecordOracledbBufferCacheBlockChangesDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case dbBlockGetsFromCache:
				if err := s.mb.RecordOracledbBufferCacheBlockGetsDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case dbwrCheckpointBuffersWritten:
				if err := s.mb.RecordOracledbCheckpointBuffersDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case dbwrCheckpoints:
				if err := s.mb.RecordOracledbCheckpointCompletedDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case dirtyBuffersInspected:
				if err := s.mb.RecordOracledbBufferInspectedDataPoint(now, row[colValue], metadata.AttributeOracledbBufferStateDirty); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case freeBufferInspected:
				if err := s.mb.RecordOracledbBufferInspectedDataPoint(now, row[colValue], metadata.AttributeOracledbBufferStateFree); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case freeBufferRequested:
				if err := s.mb.RecordOracledbBufferRequestsDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			// Redo log v$sysstat statistics
			case redoBlocksWritten:
				if err := s.mb.RecordOracledbRedoBlocksDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionWrite); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case redoBufferAllocRetries:
				if err := s.mb.RecordOracledbRedoRetriesDataPoint(now, row[colValue], metadata.AttributeOracledbRedoRetryTypeBufferAllocation); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case redoLogSpaceRequests:
				if err := s.mb.RecordOracledbRedoRequestsDataPoint(now, row[colValue], metadata.AttributeOracledbRedoRequestTypeLogSpace); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case redoLogSpaceWaitTime:
				// redo time is reported in centiseconds; convert to seconds.
				if value, err := parseFloat("oracledb.redo.time", row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				} else {
					s.mb.RecordOracledbRedoTimeDataPoint(now, value/100, metadata.AttributeOracledbRedoTypeLogSpaceWait)
				}
			case redoSize:
				if err := s.mb.RecordOracledbRedoSizeDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case redoSynchTime:
				// redo time is reported in centiseconds; convert to seconds.
				if value, err := parseFloat("oracledb.redo.time", row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				} else {
					s.mb.RecordOracledbRedoTimeDataPoint(now, value/100, metadata.AttributeOracledbRedoTypeSync)
				}
			case redoWriteTime:
				// redo time is reported in centiseconds; convert to seconds.
				if value, err := parseFloat("oracledb.redo.time", row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				} else {
					s.mb.RecordOracledbRedoTimeDataPoint(now, value/100, metadata.AttributeOracledbRedoTypeWrite)
				}
			case redoWrites:
				if err := s.mb.RecordOracledbRedoOperationsDataPoint(now, row[colValue], metadata.AttributeDiskIoDirectionWrite); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			// Session, JVM & OS resources
			case javaCallHeapLiveSize:
				if err := s.mb.RecordOracledbJvmMemoryLiveDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case javaCallHeapTotalSize:
				if err := s.mb.RecordOracledbJvmMemoryCommittedDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case javaCallHeapUsedSize:
				if err := s.mb.RecordOracledbJvmMemoryUsedDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case osSwaps:
				if err := s.mb.RecordOracledbOsSwapsDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sessionNonIdleWaitCount:
				if err := s.mb.RecordOracledbSessionWaitsDataPoint(now, row[colValue], metadata.AttributeOracledbSessionWaitStateNonIdle, pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case sessionNonIdleWaitTime:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", sessionNonIdleWaitTime, row[colValue], err))
				} else {
					s.mb.RecordOracledbSessionWaitTimeDataPoint(now, value/100, metadata.AttributeOracledbSessionWaitStateNonIdle, pdbName)
				}
			case sessionStoredProcedureSpace:
				if err := s.mb.RecordOracledbSessionStoredProcedureMemoryDataPoint(now, row[colValue], pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			// Transactions, Locks & Recovery
			case gcCurrentBlockReceiveTime:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", gcCurrentBlockReceiveTime, row[colValue], err))
				} else {
					s.mb.RecordOracledbGcCurrentBlockTimeDataPoint(now, value/100, metadata.AttributeNetworkIoDirectionReceive)
				}
			case recoveryBlocksRead:
				if err := s.mb.RecordOracledbRecoveryBlocksDataPoint(now, row[colValue]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case smonInstanceRecoveryPosts:
				if err := s.mb.RecordOracledbSmonPostsDataPoint(now, row[colValue], metadata.AttributeOracledbSmonTypeInstance); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case smonTxnRecoveryPosts:
				if err := s.mb.RecordOracledbSmonPostsDataPoint(now, row[colValue], metadata.AttributeOracledbSmonTypeTransaction); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case transactionLockBackgroundTime:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", transactionLockBackgroundTime, row[colValue], err))
				} else {
					s.mb.RecordOracledbLockTimeDataPoint(now, value/100, pdbName, metadata.AttributeOracledbSessionTypeBackground)
				}
			case transactionLockForegroundTime:
				value, err := strconv.ParseFloat(row[colValue], 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("%s value: %q, %w", transactionLockForegroundTime, row[colValue], err))
				} else {
					s.mb.RecordOracledbLockTimeDataPoint(now, value/100, pdbName, metadata.AttributeOracledbSessionTypeForeground)
				}
			case transactionRollbacks:
				if err := s.mb.RecordOracledbTransactionRollbacksDataPoint(now, row[colValue], pdbName); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			}
		}
	}

	if s.metricsBuilderConfig.Metrics.OracledbSessionsUsage.Enabled {
		sessionQueryName := sessionCountSQL
		if s.isCDBRoot {
			sessionQueryName = sessionCountCDBSQL
		}
		rows, err := s.sessionCountClient.metricRows(ctx)
		if err != nil {
			scrapeErrors = append(scrapeErrors, fmt.Errorf("error executing %s: %w", sessionQueryName, err))
		}
		for _, row := range rows {
			err := s.mb.RecordOracledbSessionsUsageDataPoint(pcommon.NewTimestampFromTime(time.Now()), row[colValue],
				row["TYPE"], row["STATUS"], s.pdbNameForRow(row))
			if err != nil {
				scrapeErrors = append(scrapeErrors, err)
			}
		}
	}

	if s.metricsBuilderConfig.Metrics.OracledbSessionsLimit.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbProcessesUsage.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbProcessesLimit.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbEnqueueResourcesUsage.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbEnqueueResourcesLimit.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbEnqueueLocksLimit.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbEnqueueLocksUsage.Enabled {
		// For PDB connections (e.g. RDS), v$resource_limit returns no rows; use derived query instead.
		resourceLimitsQueryName := systemResourceLimitsSQL
		resourceLimitsClient := s.systemResourceLimitsClient
		if s.instanceInfo.connectedToPDB && s.systemResourceLimitsPDBClient != nil {
			resourceLimitsQueryName = systemResourceLimitsPDBSQL
			resourceLimitsClient = s.systemResourceLimitsPDBClient
		}
		rows, err := resourceLimitsClient.metricRows(ctx)
		if err != nil {
			scrapeErrors = append(scrapeErrors, fmt.Errorf("error executing %s: %w", resourceLimitsQueryName, err))
		}
		for _, row := range rows {
			resourceName := row["RESOURCE_NAME"]
			switch resourceName {
			case "processes":
				if err := s.mb.RecordOracledbProcessesUsageDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["CURRENT_UTILIZATION"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
				if err := s.mb.RecordOracledbProcessesLimitDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["LIMIT_VALUE"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case "sessions":
				err := s.mb.RecordOracledbSessionsLimitDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["LIMIT_VALUE"])
				if err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case "enqueue_locks":
				if err := s.mb.RecordOracledbEnqueueLocksUsageDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["CURRENT_UTILIZATION"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
				if err := s.mb.RecordOracledbEnqueueLocksLimitDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["LIMIT_VALUE"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case "dml_locks":
				if err := s.mb.RecordOracledbDmlLocksUsageDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["CURRENT_UTILIZATION"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
				if err := s.mb.RecordOracledbDmlLocksLimitDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["LIMIT_VALUE"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case "enqueue_resources":
				if err := s.mb.RecordOracledbEnqueueResourcesUsageDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["CURRENT_UTILIZATION"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
				if err := s.mb.RecordOracledbEnqueueResourcesLimitDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["LIMIT_VALUE"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			case "transactions":
				if err := s.mb.RecordOracledbTransactionsUsageDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["CURRENT_UTILIZATION"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
				if err := s.mb.RecordOracledbTransactionsLimitDataPoint(pcommon.NewTimestampFromTime(time.Now()),
					row["LIMIT_VALUE"]); err != nil {
					scrapeErrors = append(scrapeErrors, err)
				}
			}
		}
	}

	if s.metricsBuilderConfig.Metrics.OracledbTablespaceSizeUsage.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbTablespaceSizeLimit.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbTablespaceUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbTablespaceStatus.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbTablespaceLimit.Enabled {
		tablespaceQueryName := s.buildTablespaceSQL()
		rows, err := s.tablespaceUsageClient.metricRows(ctx)
		if err != nil {
			scrapeErrors = append(scrapeErrors, fmt.Errorf("error executing %s: %w", tablespaceQueryName, err))
		} else {
			now := pcommon.NewTimestampFromTime(time.Now())
			for _, row := range rows {
				tablespaceName := row["TABLESPACE_NAME"]
				pdbName := s.pdbNameForRow(row)
				usedSpaceBlockCount, err := strconv.ParseInt(row["USED_SPACE"], 10, 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbTablespaceSizeUsage, value was %s: %w", row["USED_SPACE"], err))
					continue
				}

				tablespaceSizeOriginal := row["TABLESPACE_SIZE"]
				var tablespaceSizeBlockCount int64
				// Tablespace size should never be empty using the DBA_TABLESPACE_USAGE_METRICS query. This logic is done
				// to preserve backward compatibility for with the original metric gathered from querying DBA_TABLESPACES
				if tablespaceSizeOriginal == "" {
					tablespaceSizeBlockCount = -1
				} else {
					tablespaceSizeBlockCount, err = strconv.ParseInt(tablespaceSizeOriginal, 10, 64)
					if err != nil {
						scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbTablespaceSizeLimit, value was %s: %w", tablespaceSizeOriginal, err))
						continue
					}
				}

				blockSize, err := strconv.ParseInt(row["BLOCK_SIZE"], 10, 64)
				if err != nil {
					scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbBlockSize, value was %s: %w", row["BLOCK_SIZE"], err))
					continue
				}

				s.mb.RecordOracledbTablespaceSizeUsageDataPoint(now, usedSpaceBlockCount*blockSize, tablespaceName, pdbName)

				if tablespaceSizeBlockCount < 0 {
					s.mb.RecordOracledbTablespaceSizeLimitDataPoint(now, -1, tablespaceName, pdbName)
				} else {
					s.mb.RecordOracledbTablespaceSizeLimitDataPoint(now, tablespaceSizeBlockCount*blockSize, tablespaceName, pdbName)
				}

				if s.metricsBuilderConfig.Metrics.OracledbTablespaceUtilization.Enabled && tablespaceSizeBlockCount > 0 {
					utilization := float64(usedSpaceBlockCount) / float64(tablespaceSizeBlockCount)
					s.mb.RecordOracledbTablespaceUtilizationDataPoint(now, utilization, tablespaceName, pdbName)
				}

				if s.metricsBuilderConfig.Metrics.OracledbTablespaceStatus.Enabled {
					state := strings.ToLower(strings.TrimSpace(row["STATUS"]))
					if tablespaceState, ok := metadata.MapAttributeOracledbTablespaceState[state]; ok {
						s.mb.RecordOracledbTablespaceStatusDataPoint(now, 1, tablespaceName, tablespaceState, pdbName)
					}
				}

				if s.metricsBuilderConfig.Metrics.OracledbTablespaceLimit.Enabled {
					maxBytes, err := strconv.ParseInt(row["MAX_BYTES"], 10, 64)
					if err != nil {
						scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbTablespaceLimit, value was %s: %w", row["MAX_BYTES"], err))
						continue
					}
					s.mb.RecordOracledbTablespaceLimitDataPoint(now, maxBytes, tablespaceName, pdbName)
				}
			}
		}
	}

	s.collectDataDictHitRatio(ctx, &scrapeErrors)
	if s.metricsBuilderConfig.Metrics.OracledbSystemCPUCount.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSystemMemoryLimit.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSystemProcessCount.Enabled {
		s.collectOSStat(ctx, &scrapeErrors)
	}
	s.collectRecycleBinSize(ctx, &scrapeErrors)
	if s.metricsBuilderConfig.Metrics.OracledbSgaUsage.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSgaLimit.Enabled {
		s.collectSGAInfo(ctx, &scrapeErrors)
	}
	s.collectStorageUsage(ctx, &scrapeErrors)
	s.collectASMDiskgroupMetrics(ctx, &scrapeErrors)
	s.collectASMDiskMetrics(ctx, &scrapeErrors)
	s.collectSysMetrics(ctx, &scrapeErrors)

	rb := s.setupResourceBuilder(s.mb.NewResourceBuilder())

	out := s.mb.Emit(metadata.WithResource(rb.Emit()))
	s.logger.Debug("Done scraping")
	if len(scrapeErrors) > 0 {
		return out, scrapererror.NewPartialScrapeError(multierr.Combine(scrapeErrors...), len(scrapeErrors))
	}
	return out, nil
}

func parseFloat(metricName, rawValue string) (float64, error) {
	value, err := strconv.ParseFloat(rawValue, 64)
	if err != nil {
		return 0, fmt.Errorf("%s value: %q, %w", metricName, rawValue, err)
	}
	return value, nil
}

func (s *oracleScraper) collectDataDictHitRatio(ctx context.Context, scrapeErrors *[]error) {
	if !s.metricsBuilderConfig.Metrics.OracledbDataDictionaryHitRatio.Enabled {
		return
	}
	now := pcommon.NewTimestampFromTime(time.Now())
	rows, err := s.dataDictHitRatioClient.metricRows(ctx)
	if err != nil {
		*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", dataDictHitRatioSQL, err))
		return
	}
	for _, row := range rows {
		val, err := strconv.ParseFloat(row[colDataDictHitRatio], 64)
		if err != nil {
			*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse float64 for OracledbDataDictionaryHitRatio, value was %s: %w", row[colDataDictHitRatio], err))
			continue
		}
		s.mb.RecordOracledbDataDictionaryHitRatioDataPoint(now, val)
	}
}

func (s *oracleScraper) collectOSStat(ctx context.Context, scrapeErrors *[]error) {
	now := pcommon.NewTimestampFromTime(time.Now())
	rows, err := s.osStatClient.metricRows(ctx)
	if err != nil {
		*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", osStatSQL, err))
		return
	}
	for _, row := range rows {
		statName := row[colOSStatName]
		statValue := row[colValue]
		switch statName {
		case osStatNameLoad:
			val, err := strconv.ParseFloat(statValue, 64)
			if err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse float64 for OracledbSystemProcessCount, value was %s: %w", statValue, err))
				continue
			}
			s.mb.RecordOracledbSystemProcessCountDataPoint(now, val)
		case osStatNameNumCPUs:
			val, err := strconv.ParseInt(statValue, 10, 64)
			if err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbSystemCPUCount, value was %s: %w", statValue, err))
				continue
			}
			s.mb.RecordOracledbSystemCPUCountDataPoint(now, val)
		case osStatNamePhysicalMemory:
			val, err := strconv.ParseInt(statValue, 10, 64)
			if err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbSystemMemoryLimit, value was %s: %w", statValue, err))
				continue
			}
			s.mb.RecordOracledbSystemMemoryLimitDataPoint(now, val)
		}
	}
}

func (s *oracleScraper) collectRecycleBinSize(ctx context.Context, scrapeErrors *[]error) {
	if !s.metricsBuilderConfig.Metrics.OracledbRecycleBinLimit.Enabled {
		return
	}
	now := pcommon.NewTimestampFromTime(time.Now())
	rows, err := s.recycleBinSizeClient.metricRows(ctx)
	if err != nil {
		*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", recycleBinSizeSQL, err))
		return
	}
	for _, row := range rows {
		val, err := strconv.ParseFloat(row[colRecycleBinSizeBytes], 64)
		if err != nil {
			*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse float64 for OracledbRecycleBinLimit, value was %s: %w", row[colRecycleBinSizeBytes], err))
			continue
		}
		s.mb.RecordOracledbRecycleBinLimitDataPoint(now, val)
	}
}

func (s *oracleScraper) collectSGAInfo(ctx context.Context, scrapeErrors *[]error) {
	now := pcommon.NewTimestampFromTime(time.Now())
	rows, err := s.sgaInfoClient.metricRows(ctx)
	if err != nil {
		*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", sgaInfoSQL, err))
		return
	}
	for _, row := range rows {
		name := row[colSGAInfoName]
		isLimit := name == sgaMaxSize
		component, isComponent := sgaComponentNames[name]
		if !isLimit && !isComponent {
			// Not an allocated component and not the limit row; skip without
			// parsing so sum(oracledb.sga.usage) stays consistent with the limit.
			continue
		}
		val, err := strconv.ParseInt(row[colSGAInfoBytes], 10, 64)
		if err != nil {
			*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse int64 for SGA row %q, value was %q: %w", name, row[colSGAInfoBytes], err))
			continue
		}
		if isLimit {
			s.mb.RecordOracledbSgaLimitDataPoint(now, val)
			continue
		}
		s.mb.RecordOracledbSgaUsageDataPoint(now, val, component)
	}
}

func (s *oracleScraper) collectStorageUsage(ctx context.Context, scrapeErrors *[]error) {
	if !s.metricsBuilderConfig.Metrics.OracledbStorageUsage.Enabled &&
		!s.metricsBuilderConfig.Metrics.OracledbStorageUtilization.Enabled {
		return
	}
	now := pcommon.NewTimestampFromTime(time.Now())
	rows, err := s.storageUsageClient.metricRows(ctx)
	if err != nil {
		*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", storageUsageSQL, err))
		return
	}
	for _, row := range rows {
		allocatedBytes, err := strconv.ParseFloat(row[colAllocatedDBSize], 64)
		if err != nil {
			*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse float64 for OracledbStorageUsage, value was %s: %w", row[colAllocatedDBSize], err))
			continue
		}
		usedBytes, err := strconv.ParseFloat(row[colUsedDBSize], 64)
		if err != nil {
			*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse float64 for OracledbStorageUtilization, value was %s: %w", row[colUsedDBSize], err))
			continue
		}
		if s.metricsBuilderConfig.Metrics.OracledbStorageUsage.Enabled {
			s.mb.RecordOracledbStorageUsageDataPoint(now, usedBytes)
		}
		if s.metricsBuilderConfig.Metrics.OracledbStorageUtilization.Enabled && allocatedBytes > 0 {
			utilization := usedBytes / allocatedBytes
			s.mb.RecordOracledbStorageUtilizationDataPoint(now, utilization)
		}
	}
}

// collectASMDiskgroupMetrics collects Automatic Storage Management diskgroup capacity and health
// metrics. Returns zero rows, not an error, on instances that don't use ASM.
func (s *oracleScraper) collectASMDiskgroupMetrics(ctx context.Context, scrapeErrors *[]error) {
	if !s.metricsBuilderConfig.Metrics.OracledbAsmDiskGroupFree.Enabled &&
		!s.metricsBuilderConfig.Metrics.OracledbAsmDiskGroupCapacity.Enabled &&
		!s.metricsBuilderConfig.Metrics.OracledbAsmDiskGroupUsableFree.Enabled &&
		!s.metricsBuilderConfig.Metrics.OracledbAsmDiskGroupOfflineDisks.Enabled {
		return
	}
	now := pcommon.NewTimestampFromTime(time.Now())
	rows, err := s.asmDiskgroupClient.metricRows(ctx)
	if err != nil {
		*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", asmDiskgroupSQL, err))
		return
	}
	for _, row := range rows {
		diskgroupName := row[colASMDiskgroupName]

		if s.metricsBuilderConfig.Metrics.OracledbAsmDiskGroupFree.Enabled {
			freeMB, err := strconv.ParseInt(row[colASMFreeMB], 10, 64)
			if err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbAsmDiskGroupFree, value was %s: %w", row[colASMFreeMB], err))
			} else {
				s.mb.RecordOracledbAsmDiskGroupFreeDataPoint(now, freeMB*1024*1024, diskgroupName)
			}
		}

		if s.metricsBuilderConfig.Metrics.OracledbAsmDiskGroupCapacity.Enabled {
			totalMB, err := strconv.ParseInt(row[colASMTotalMB], 10, 64)
			if err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbAsmDiskGroupCapacity, value was %s: %w", row[colASMTotalMB], err))
			} else {
				s.mb.RecordOracledbAsmDiskGroupCapacityDataPoint(now, totalMB*1024*1024, diskgroupName)
			}
		}

		if s.metricsBuilderConfig.Metrics.OracledbAsmDiskGroupUsableFree.Enabled {
			usableFreeMB, err := strconv.ParseInt(row[colASMUsableFreeMB], 10, 64)
			if err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbAsmDiskGroupUsableFree, value was %s: %w", row[colASMUsableFreeMB], err))
			} else {
				s.mb.RecordOracledbAsmDiskGroupUsableFreeDataPoint(now, usableFreeMB*1024*1024, diskgroupName)
			}
		}

		if s.metricsBuilderConfig.Metrics.OracledbAsmDiskGroupOfflineDisks.Enabled {
			offlineDisks, err := strconv.ParseInt(row[colASMOfflineDisks], 10, 64)
			if err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to parse int64 for OracledbAsmDiskGroupOfflineDisks, value was %s: %w", row[colASMOfflineDisks], err))
			} else {
				s.mb.RecordOracledbAsmDiskGroupOfflineDisksDataPoint(now, offlineDisks, diskgroupName)
			}
		}
	}
}

// collectASMDiskMetrics collects Automatic Storage Management disk-level health metrics. Returns
// zero rows, not an error, on instances that don't use ASM.
func (s *oracleScraper) collectASMDiskMetrics(ctx context.Context, scrapeErrors *[]error) {
	if !s.metricsBuilderConfig.Metrics.OracledbAsmDiskErrors.Enabled {
		return
	}
	now := pcommon.NewTimestampFromTime(time.Now())
	rows, err := s.asmDiskClient.metricRows(ctx)
	if err != nil {
		*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", asmDiskSQL, err))
		return
	}
	for _, row := range rows {
		diskgroupName := row[colASMDiskDiskgroupName]
		diskName := row[colASMDiskName]

		if s.metricsBuilderConfig.Metrics.OracledbAsmDiskErrors.Enabled {
			if err := s.mb.RecordOracledbAsmDiskErrorsDataPoint(now, row[colASMDiskReadErrs], diskgroupName, diskName, metadata.AttributeDiskIoDirectionRead); err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to record OracledbAsmDiskErrors (read), value was %s: %w", row[colASMDiskReadErrs], err))
			}
			if err := s.mb.RecordOracledbAsmDiskErrorsDataPoint(now, row[colASMDiskWriteErrs], diskgroupName, diskName, metadata.AttributeDiskIoDirectionWrite); err != nil {
				*scrapeErrors = append(*scrapeErrors, fmt.Errorf("failed to record OracledbAsmDiskErrors (write), value was %s: %w", row[colASMDiskWriteErrs], err))
			}
		}
	}
}

func (s *oracleScraper) collectSysMetrics(ctx context.Context, scrapeErrors *[]error) {
	anySysmetricEnabled := s.metricsBuilderConfig.Metrics.OracledbBufferCacheUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbHostCPUUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbDatabaseCPUUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbLibraryCacheUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSharedPoolUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbDatabaseWaitUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParseUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSQLServiceResponseDuration.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSortRatio.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRedoAllocationUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbParseRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbExecutionUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCPUUsageRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCursorCacheUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbHostCPUUsageRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbIoSingleBlockReadLatency.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPgaCacheUtilization.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbSessionAverage.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbTransactionResponseTime.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbBufferCacheBlockChangesRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbIoRequestsRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbIoThroughputRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbLogicalReadsRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalIoRequestsRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalIoTransferredRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbPhysicalOperationsRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbRedoSizeRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbCursorOpenRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbEnqueueDeadlocksRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbEnqueueTimeoutsRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbExecutionsRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbHardParsesRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbLogonsRate.Enabled ||
		s.metricsBuilderConfig.Metrics.OracledbTransactionsRate.Enabled
	if !anySysmetricEnabled {
		return
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	seenInContainerMetrics := make(map[string]bool)

	// isCDBRoot: skip per-PDB rows when oracle.db.pdb is not enabled on any
	// sysmetric metric; otherwise the rows collapse to an average instead of
	// the instance-wide value. connectedToPDB (e.g. RDS Oracle): always query,
	// since a direct-PDB connection only ever returns rows for its own
	// container — there's no multi-PDB averaging risk to guard against.
	if s.sysmetricCDBClient != nil &&
		((s.isCDBRoot && s.anySysmetricPdbAttrEnabled()) ||
			(s.instanceInfo.isCDB && s.instanceInfo.connectedToPDB)) {
		rows, err := s.sysmetricCDBClient.metricRows(ctx)
		if err != nil {
			*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", sysmetricCDBSQL, err))
		} else {
			for _, row := range rows {
				metricName := row["METRIC_NAME"]
				rawVal := row["VALUE"]
				pdbName := s.pdbNameForRow(row)
				val, parseErr := strconv.ParseFloat(rawVal, 64)
				if parseErr != nil {
					*scrapeErrors = append(*scrapeErrors, fmt.Errorf("sysmetric %q: failed to parse float64 from %q: %w", metricName, rawVal, parseErr))
					continue
				}
				s.recordSysmetric(now, metricName, val, pdbName)
				seenInContainerMetrics[metricName] = true
			}
		}
	}

	// Query V$SYSMETRIC for metrics not already seen in V$CON_SYSMETRIC (or all 12 for non-CDB).
	// On a direct-PDB connection (e.g. RDS Oracle) this returns 0 rows in PDB
	// context; querying it anyway costs one empty round-trip but means a
	// V$CON_SYSMETRIC error above still leaves a path to whatever V$SYSMETRIC
	// can offer, instead of returning with no sysmetrics at all.
	rows, err := s.sysmetricClient.metricRows(ctx)
	if err != nil {
		*scrapeErrors = append(*scrapeErrors, fmt.Errorf("error executing %s: %w", sysmetricSQL, err))
		return
	}

	for _, row := range rows {
		metricName := row[colMetricName]
		rawVal := row[colValue]
		if _, alreadySeen := seenInContainerMetrics[metricName]; alreadySeen {
			continue
		}
		val, parseErr := strconv.ParseFloat(rawVal, 64)
		if parseErr != nil {
			*scrapeErrors = append(*scrapeErrors, fmt.Errorf("sysmetric %q: failed to parse float64 from %q: %w", metricName, rawVal, parseErr))
			continue
		}
		s.recordSysmetric(now, metricName, val, s.pdbNameForRow(row))
	}
}

// pdbNameForRow returns the PDB name to attach to a data point: the row's
// PDB_NAME when present (per-PDB queries), the connection's PDB name for
// direct-PDB connections, or empty otherwise. Ignored by Record* methods when
// the oracle.db.pdb attribute is not enabled.
func (s *oracleScraper) pdbNameForRow(row map[string]string) string {
	if name := row["PDB_NAME"]; name != "" {
		return name
	}
	if s.instanceInfo.connectedToPDB {
		return s.instanceInfo.pdbName
	}
	return ""
}

// anySysmetricPdbAttrEnabled reports whether oracle.db.pdb is enabled on any
// sysmetric-based metric.
func (s *oracleScraper) anySysmetricPdbAttrEnabled() bool {
	m := s.metricsBuilderConfig.Metrics
	return hasPdbAttr(m.OracledbBufferCacheUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbHostCPUUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbDatabaseCPUUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbLibraryCacheUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbSharedPoolUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbDatabaseWaitUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbParseUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbSQLServiceResponseDuration.EnabledAttributes) ||
		hasPdbAttr(m.OracledbSortRatio.EnabledAttributes) ||
		hasPdbAttr(m.OracledbRedoAllocationUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbParseRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbExecutionUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbSessionAverage.EnabledAttributes) ||
		hasPdbAttr(m.OracledbCPUUsageRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbCursorCacheUtilization.EnabledAttributes) ||
		hasPdbAttr(m.OracledbTransactionResponseTime.EnabledAttributes) ||
		hasPdbAttr(m.OracledbBufferCacheBlockChangesRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbLogicalReadsRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbPhysicalIoTransferredRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbPhysicalIoRequestsRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbPhysicalOperationsRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbRedoSizeRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbEnqueueDeadlocksRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbEnqueueTimeoutsRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbExecutionsRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbHardParsesRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbLogonsRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbCursorOpenRate.EnabledAttributes) ||
		hasPdbAttr(m.OracledbTransactionsRate.EnabledAttributes)
}

// hasPdbAttr reports whether the generated EnabledAttributes slice contains
// the oracle.db.pdb key. Generic over the per-metric string-typed key alias.
func hasPdbAttr[T ~string](keys []T) bool {
	return slices.Contains(keys, T("oracle.db.pdb"))
}

// hasContainerGrants reports whether the user has the grants required for
// per-PDB collection. Any error resolves to false and logs a warning that
// points operators at the README.
func (s *oracleScraper) hasContainerGrants(ctx context.Context, probe dbClient) bool {
	probeCtx, cancel := context.WithTimeout(ctx, containerGrantsProbeTimeout)
	defer cancel()
	if _, err := probe.metricRows(probeCtx); err != nil {
		s.logger.Warn("oracledbreceiver: per-PDB grants not available; using single-container queries. See the receiver README 'Per-PDB metrics' section.",
			zap.Error(err))
		return false
	}
	return true
}

// hasCDBDictionaryGrants reports whether the cross-container dictionary view(s) probed by probe are readable;
// any error means no, and logs warnMsg to point operators at the fallback and the README.
func (s *oracleScraper) hasCDBDictionaryGrants(ctx context.Context, probe dbClient, warnMsg string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, containerGrantsProbeTimeout)
	defer cancel()
	if _, err := probe.metricRows(probeCtx); err != nil {
		s.logger.Warn(warnMsg, zap.Error(err))
		return false
	}
	return true
}

// recordSysmetric records a single sysmetric data point based on the Oracle metric name.
func (s *oracleScraper) recordSysmetric(now pcommon.Timestamp, metricName string, val float64, pdbName string) {
	switch metricName {
	case sysmetricBufferCacheHitRatio:
		if s.metricsBuilderConfig.Metrics.OracledbBufferCacheUtilization.Enabled {
			s.mb.RecordOracledbBufferCacheUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricHostCPUUtilization:
		if s.metricsBuilderConfig.Metrics.OracledbHostCPUUtilization.Enabled {
			s.mb.RecordOracledbHostCPUUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricDatabaseCPUTimeRatio:
		if s.metricsBuilderConfig.Metrics.OracledbDatabaseCPUUtilization.Enabled {
			s.mb.RecordOracledbDatabaseCPUUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricLibraryCacheHitRatio:
		if s.metricsBuilderConfig.Metrics.OracledbLibraryCacheUtilization.Enabled {
			s.mb.RecordOracledbLibraryCacheUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricSharedPoolFreePct:
		if s.metricsBuilderConfig.Metrics.OracledbSharedPoolUtilization.Enabled {
			s.mb.RecordOracledbSharedPoolUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricDatabaseWaitTimeRatio:
		if s.metricsBuilderConfig.Metrics.OracledbDatabaseWaitUtilization.Enabled {
			s.mb.RecordOracledbDatabaseWaitUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricSoftParseRatio:
		if s.metricsBuilderConfig.Metrics.OracledbParseUtilization.Enabled {
			s.mb.RecordOracledbParseUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricSQLServiceResponseTime:
		if s.metricsBuilderConfig.Metrics.OracledbSQLServiceResponseDuration.Enabled {
			// Oracle reports SQL Service Response Time in centiseconds; convert to seconds.
			s.mb.RecordOracledbSQLServiceResponseDurationDataPoint(now, val/100, pdbName)
		}
	case sysmetricMemorySortsRatio:
		if s.metricsBuilderConfig.Metrics.OracledbSortRatio.Enabled {
			s.mb.RecordOracledbSortRatioDataPoint(now, val, metadata.AttributeOracledbSortTypeMemory, pdbName)
		}
	case sysmetricRedoAllocationHitRatio:
		if s.metricsBuilderConfig.Metrics.OracledbRedoAllocationUtilization.Enabled {
			s.mb.RecordOracledbRedoAllocationUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricParseFailureCount:
		if s.metricsBuilderConfig.Metrics.OracledbParseRate.Enabled {
			s.mb.RecordOracledbParseRateDataPoint(now, val, metadata.AttributeOracledbParseResultFailure, pdbName)
		}
	case sysmetricExecuteWithoutParseRatio:
		if s.metricsBuilderConfig.Metrics.OracledbExecutionUtilization.Enabled {
			s.mb.RecordOracledbExecutionUtilizationDataPoint(now, val, metadata.AttributeOracledbParseTypeSoft, pdbName)
		}
	case sysmetricAverageActiveSessions:
		if s.metricsBuilderConfig.Metrics.OracledbSessionAverage.Enabled {
			s.mb.RecordOracledbSessionAverageDataPoint(now, val, "active", pdbName)
		}
	case sysmetricCPUUsagePerSec:
		if s.metricsBuilderConfig.Metrics.OracledbCPUUsageRate.Enabled {
			s.mb.RecordOracledbCPUUsageRateDataPoint(now, val/100, pdbName)
		}
	case sysmetricCursorCacheHitRatio:
		if s.metricsBuilderConfig.Metrics.OracledbCursorCacheUtilization.Enabled {
			s.mb.RecordOracledbCursorCacheUtilizationDataPoint(now, val, pdbName)
		}
	case sysmetricHostCPUUsagePerSec:
		if s.metricsBuilderConfig.Metrics.OracledbHostCPUUsageRate.Enabled {
			s.mb.RecordOracledbHostCPUUsageRateDataPoint(now, val/100)
		}
	case sysmetricPGACacheHitPct:
		if s.metricsBuilderConfig.Metrics.OracledbPgaCacheUtilization.Enabled {
			s.mb.RecordOracledbPgaCacheUtilizationDataPoint(now, val)
		}
	case sysmetricResponseTimePerTxn:
		if s.metricsBuilderConfig.Metrics.OracledbTransactionResponseTime.Enabled {
			s.mb.RecordOracledbTransactionResponseTimeDataPoint(now, val/100, pdbName)
		}
	case sysmetricSingleBlockReadLatency:
		if s.metricsBuilderConfig.Metrics.OracledbIoSingleBlockReadLatency.Enabled {
			s.mb.RecordOracledbIoSingleBlockReadLatencyDataPoint(now, val/1000)
		}
	// V$SYSMETRIC I/O rates
	case sysmetricDBBlockChangesPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbBufferCacheBlockChangesRate.Enabled {
			s.mb.RecordOracledbBufferCacheBlockChangesRateDataPoint(now, val, pdbName)
		}
	case sysmetricIOMegabytesPerSecond:
		if s.metricsBuilderConfig.Metrics.OracledbIoThroughputRate.Enabled {
			// Oracle reports this rate in megabytes/sec; convert to bytes/sec.
			s.mb.RecordOracledbIoThroughputRateDataPoint(now, val*1048576)
		}
	case sysmetricIORequestsPerSecond:
		if s.metricsBuilderConfig.Metrics.OracledbIoRequestsRate.Enabled {
			s.mb.RecordOracledbIoRequestsRateDataPoint(now, val)
		}
	case sysmetricLogicalReadsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbLogicalReadsRate.Enabled {
			s.mb.RecordOracledbLogicalReadsRateDataPoint(now, val, pdbName)
		}
	case sysmetricPhysicalReadTotalBytesPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbPhysicalIoTransferredRate.Enabled {
			s.mb.RecordOracledbPhysicalIoTransferredRateDataPoint(now, val, metadata.AttributeDiskIoDirectionRead, pdbName)
		}
	case sysmetricPhysicalReadTotalIORequestsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbPhysicalIoRequestsRate.Enabled {
			s.mb.RecordOracledbPhysicalIoRequestsRateDataPoint(now, val, metadata.AttributeDiskIoDirectionRead, pdbName)
		}
	case sysmetricPhysicalReadsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbPhysicalOperationsRate.Enabled {
			s.mb.RecordOracledbPhysicalOperationsRateDataPoint(now, val, metadata.AttributeDiskIoDirectionRead, pdbName)
		}
	case sysmetricPhysicalWriteTotalBytesPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbPhysicalIoTransferredRate.Enabled {
			s.mb.RecordOracledbPhysicalIoTransferredRateDataPoint(now, val, metadata.AttributeDiskIoDirectionWrite, pdbName)
		}
	case sysmetricPhysicalWriteTotalIORequestsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbPhysicalIoRequestsRate.Enabled {
			s.mb.RecordOracledbPhysicalIoRequestsRateDataPoint(now, val, metadata.AttributeDiskIoDirectionWrite, pdbName)
		}
	case sysmetricPhysicalWritesPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbPhysicalOperationsRate.Enabled {
			s.mb.RecordOracledbPhysicalOperationsRateDataPoint(now, val, metadata.AttributeDiskIoDirectionWrite, pdbName)
		}
	case sysmetricRedoGeneratedPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbRedoSizeRate.Enabled {
			s.mb.RecordOracledbRedoSizeRateDataPoint(now, val, pdbName)
		}
	// V$SYSMETRIC workload rates
	case sysmetricEnqueueDeadlocksPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbEnqueueDeadlocksRate.Enabled {
			s.mb.RecordOracledbEnqueueDeadlocksRateDataPoint(now, val, pdbName)
		}
	case sysmetricEnqueueTimeoutsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbEnqueueTimeoutsRate.Enabled {
			s.mb.RecordOracledbEnqueueTimeoutsRateDataPoint(now, val, pdbName)
		}
	case sysmetricExecutionsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbExecutionsRate.Enabled {
			s.mb.RecordOracledbExecutionsRateDataPoint(now, val, pdbName)
		}
	case sysmetricHardParseCountPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbHardParsesRate.Enabled {
			s.mb.RecordOracledbHardParsesRateDataPoint(now, val, pdbName)
		}
	case sysmetricLogonsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbLogonsRate.Enabled {
			s.mb.RecordOracledbLogonsRateDataPoint(now, val, pdbName)
		}
	case sysmetricOpenCursorsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbCursorOpenRate.Enabled {
			s.mb.RecordOracledbCursorOpenRateDataPoint(now, val, pdbName)
		}
	case sysmetricUserCommitsPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbTransactionsRate.Enabled {
			s.mb.RecordOracledbTransactionsRateDataPoint(now, val, metadata.AttributeOracledbTransactionTypeCommit, pdbName)
		}
	case sysmetricUserRollbacksPerSec:
		if s.metricsBuilderConfig.Metrics.OracledbTransactionsRate.Enabled {
			s.mb.RecordOracledbTransactionsRateDataPoint(now, val, metadata.AttributeOracledbTransactionTypeRollback, pdbName)
		}
	}
}

type queryMetricCacheHit struct {
	sqlID         string
	childNumber   string
	childAddress  string
	queryText     string
	queryComments string
	metrics       map[string]int64
	objectID      int64
	objectName    string
	objectType    string
	commandType   int64
	firstLoadTime string
	lastLoadTime  string
	planHashValue string
	planCached    bool
	service       string
	dbNamespace   string
}

func (s *oracleScraper) scrapeLogs(ctx context.Context) (plog.Logs, error) {
	logs := plog.NewLogs()
	var scrapeErrors []error
	var collectedPlans []*queryMetricCacheHit
	var topQueryCollected bool

	if s.logsBuilderConfig.Events.DbServerTopQuery.Enabled {
		currentCollectionTime := time.Now()
		if !collectionIntervalElapsed(s.lastExecutionTimestamp, s.topQueryCollectCfg.CollectionInterval) {
			s.logger.Debug("Skipping the collection of top queries because collection interval has not yet elapsed.")
		} else {
			lookbackTimeCounter := calculateLookbackSeconds(s.lastExecutionTimestamp, s.topQueryCollectCfg.CollectionInterval)
			var err error
			collectedPlans, err = s.collectTopNMetricData(ctx, logs, currentCollectionTime, lookbackTimeCounter)
			if err != nil {
				scrapeErrors = append(scrapeErrors, err)
			}
			s.lastExecutionTimestamp = currentCollectionTime
			topQueryCollected = true
		}
	}

	if s.logsBuilderConfig.Events.DbServerQuerySample.Enabled {
		samplesCollectionErrors := s.collectQuerySamples(ctx, logs)
		if samplesCollectionErrors != nil {
			scrapeErrors = append(scrapeErrors, samplesCollectionErrors)
		}
	}

	if s.logsBuilderConfig.Events.DbServerSessionWaitSample.Enabled {
		sessionEventErrors := s.collectSessionWaitEvents(ctx, logs)
		if sessionEventErrors != nil {
			scrapeErrors = append(scrapeErrors, sessionEventErrors)
		}
	}

	if s.logsBuilderConfig.Events.DbServerTopProcedure.Enabled {
		currentCollectionTime := time.Now()
		if !collectionIntervalElapsed(s.lastProcedureMetricsTimestamp, s.procedureMetricsCfg.CollectionInterval) {
			s.logger.Debug("Skipping the collection of procedure metrics because collection interval has not yet elapsed.")
		} else {
			lookbackTimeCounter := calculateLookbackSeconds(s.lastProcedureMetricsTimestamp, s.procedureMetricsCfg.CollectionInterval)
			procedureCollectionErrors := s.collectProcedureMetrics(ctx, logs, currentCollectionTime, lookbackTimeCounter)
			if procedureCollectionErrors != nil {
				scrapeErrors = append(scrapeErrors, procedureCollectionErrors)
			}
			s.lastProcedureMetricsTimestamp = currentCollectionTime
		}
	}

	// The controller discards the logs on a failed scrape, even if the plan lookup succeeded.
	if len(scrapeErrors) == 0 && len(collectedPlans) > 0 {
		expiry := s.lastExecutionTimestamp.Add(s.topQueryCollectCfg.QueryPlanCacheTTL)
		// Insert from lowest to highest elapsed time so tighter cache capacities keep the slowest cursors.
		for _, hit := range slices.Backward(collectedPlans) {
			s.planCache.Add(hit.planKey(), planSnapshot{
				hash: hit.planHashValue, address: hit.childAddress, lastLoad: hit.lastLoadTime, expiresAt: expiry,
			})
		}
	}

	separatePlans := s.logsBuilderConfig.Events.DbServerQueryPlan.Enabled
	if topQueryCollected && (separatePlans || s.planCache != nil) {
		removeQueryPlanFromTopQuery(logs, separatePlans)
	}

	return logs, errors.Join(scrapeErrors...)
}

// mdatagen sets every declared attribute. Remove the empty placeholder on cache hits
// and all inline plans when db.server.query_plan carries them separately.
func removeQueryPlanFromTopQuery(logs plog.Logs, separatePlans bool) {
	resourceLogs := logs.ResourceLogs()
	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		for j := 0; j < scopeLogs.Len(); j++ {
			logRecords := scopeLogs.At(j).LogRecords()
			for k := 0; k < logRecords.Len(); k++ {
				if logRecord := logRecords.At(k); logRecord.EventName() == "db.server.top_query" {
					plan, _ := logRecord.Attributes().Get("oracledb.query_plan")
					if separatePlans || plan.Str() == "" {
						logRecord.Attributes().Remove("oracledb.query_plan")
					}
				}
			}
		}
	}
}

func (s *oracleScraper) collectTopNMetricData(ctx context.Context, logs plog.Logs, collectionTime time.Time, lookbackTimeSeconds int) ([]*queryMetricCacheHit, error) {
	var errs []error
	// get metrics and query texts from DB
	s.oracleQueryMetricsClient = s.clientProviderFunc(s.db, s.buildTopQuerySQL(), s.logger)
	metricRows, metricError := s.oracleQueryMetricsClient.metricRows(ctx, lookbackTimeSeconds, s.topQueryCollectCfg.MaxQuerySampleCount)

	if metricError != nil {
		return nil, fmt.Errorf("error executing oracleQueryMetricsSQL: %w", metricError)
	}
	if len(metricRows) == 0 {
		return nil, errors.New("no data returned from oracleQueryMetricsClient")
	}

	metricNames := s.getTopNMetricNames()
	var hits []queryMetricCacheHit
	var cacheUpdates, discardedHits int
	for _, row := range metricRows {
		newCacheVal := make(map[string]int64, len(metricNames))
		for _, columnName := range metricNames {
			val := row[columnName]
			valInt64, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				errs = append(errs, err)
			} else {
				newCacheVal[columnName] = valInt64
			}
		}

		cacheKey := fmt.Sprintf("%v:%v", row[sqlIDAttr], row[childNumberAttr])
		// if we have a cache hit and the query doesn't belong to top N, cache is updated anyway
		// as a result, once it finally makes its way to the top N queries, only the latest delta will be sent downstream
		if oldCacheVal, ok := s.metricCache.Get(cacheKey); ok {
			// Parse stored procedure PROGRAM_ID
			var objectID int64
			if row[objectIDAttr] != "" {
				objectID, _ = strconv.ParseInt(row[objectIDAttr], 10, 64)
			}

			var commandType int64
			if row[commandTypeAttr] != "" {
				commandType, _ = strconv.ParseInt(row[commandTypeAttr], 10, 64)
			}

			// Extract and filter comments from original SQL before obfuscation
			queryComments := sqlcomments.ExtractAndFilterComments(row[sqlTextAttr], s.topQueryCollectCfg.AllowedCommentKeys)

			hit := queryMetricCacheHit{
				sqlID:         row[sqlIDAttr],
				queryText:     row[sqlTextAttr],
				queryComments: queryComments,
				childNumber:   row[childNumberAttr],
				childAddress:  row[childAddressAttr],
				metrics:       make(map[string]int64, len(metricNames)),
				objectID:      objectID,
				objectName:    row[objectNameAttr],
				objectType:    row[objectTypeAttr],
				commandType:   commandType,
				firstLoadTime: row[firstLoadTimeAttr],
				lastLoadTime:  row[lastLoadTimeAttr],
				planHashValue: row[planHashValueAttr],
				service:       row[serviceAttr],
				dbNamespace:   row[dbNamespaceAttr],
			}

			var possiblePurge bool
			for _, columnName := range metricNames {
				delta := newCacheVal[columnName] - oldCacheVal[columnName]

				// if any of the deltas is less than zero, cursor was likely purged from the shared pool
				if delta < 0 {
					possiblePurge = true
					break
				}

				hit.metrics[columnName] = delta
			}

			// skip if possible purge or no new executions since last scrape
			if !possiblePurge && hit.metrics[queryExecutionMetric] > 0 {
				hits = append(hits, hit)
			} else {
				if possiblePurge && s.planCache != nil {
					s.planCache.Remove(hit.planKey())
				}
				discardedHits++
			}
		}
		s.metricCache.Add(cacheKey, newCacheVal)
		cacheUpdates++
	}

	// if cache updates is not equal to rows returned, that indicates there is problem somewhere
	s.logger.Debug("Cache update", zap.Int("update-count", cacheUpdates), zap.Int("new-size", s.metricCache.Len()))

	if len(hits) == 0 {
		s.logger.Info("No log records for this scrape")
		return nil, errors.Join(errs...)
	}

	s.logger.Debug("Cache hits", zap.Int("hit-count", len(hits)), zap.Int("discarded-hit-count", discardedHits))

	// order by elapsed time delta, descending
	sort.Slice(hits, func(i, j int) bool {
		return hits[i].metrics[elapsedTimeMetric] > hits[j].metrics[elapsedTimeMetric]
	})

	// keep at most maxHitSize
	maxHitsSize := min(len(hits), int(s.topQueryCollectCfg.TopQueryCount))
	hits = hits[:maxHitsSize]

	hits = s.obfuscateCacheHits(hits)
	childAddressToPlanMap, err := s.getChildAddressToPlanMap(ctx, hits, collectionTime)
	if err != nil {
		errs = append(errs, err)
	}

	rb := s.setupResourceBuilder(s.lb.NewResourceBuilder())

	var collectedPlans []*queryMetricCacheHit
	for i := range hits {
		hit := &hits[i]
		planString, hasPlan := s.encodeQueryPlan(hit, childAddressToPlanMap[hit.childAddress])
		if hasPlan && s.planCache != nil && hit.cacheablePlan() {
			collectedPlans = append(collectedPlans, hit)
		}

		s.lb.RecordDbServerTopQueryEvent(context.Background(),
			pcommon.NewTimestampFromTime(collectionTime),
			dbSystemNameVal,
			s.hostName,
			hit.dbNamespace,
			hit.service,
			hit.queryText,
			planString, hit.sqlID, hit.childNumber,
			hit.childAddress,
			asFloatInSeconds(hit.metrics[applicationWaitTimeMetric]),
			hit.metrics[bufferGetsMetric],
			asFloatInSeconds(hit.metrics[clusterWaitTimeMetric]),
			hit.commandType,
			asFloatInSeconds(hit.metrics[concurrencyWaitTimeMetric]),
			asFloatInSeconds(hit.metrics[cpuTimeMetric]),
			hit.metrics[queryDirectReadsMetric],
			hit.metrics[queryDirectWritesMetric],
			hit.metrics[queryDiskReadsMetric],
			asFloatInSeconds(hit.metrics[elapsedTimeMetric]),
			hit.metrics[queryExecutionMetric],
			hit.metrics[physicalReadBytesMetric],
			hit.metrics[physicalReadRequestsMetric],
			hit.metrics[physicalWriteBytesMetric],
			hit.metrics[physicalWriteRequestsMetric],
			hit.metrics[rowsProcessedMetric],
			asFloatInSeconds(hit.metrics[userIoWaitTimeMetric]),
			hit.metrics[procedureExecutionsMetric],
			hit.objectID,
			hit.objectName,
			hit.objectType,
			hit.queryComments,
			hit.planHashValue,
			hit.firstLoadTime,
			hit.lastLoadTime)

		// A cursor with no rows in V$SQL_PLAN_STATISTICS_ALL has no plan to report, so it gets no
		// record rather than one carrying the JSON encoding of an absent plan.
		if hasPlan {
			s.lb.RecordDbServerQueryPlanEvent(ctx,
				pcommon.NewTimestampFromTime(collectionTime),
				dbSystemNameVal,
				hit.sqlID,
				hit.childNumber,
				hit.childAddress,
				hit.planHashValue,
				hit.dbNamespace,
				planString)
		}
	}

	hitCount := len(hits)
	if hitCount > 0 {
		s.logger.Debug("Log records for this scrape", zap.Int("count", hitCount))
	}

	s.lb.Emit(metadata.WithLogsResource(rb.Emit())).ResourceLogs().MoveAndAppendTo(logs.ResourceLogs())

	return collectedPlans, errors.Join(errs...)
}

// procedureIdentity includes connectionID because the same owner/name/type combination
// can exist in multiple PDBs in a CDB; it is empty for direct-PDB connections.
type procedureIdentity struct {
	owner        string
	name         string
	procType     string
	connectionID string
}

type procedureMetricCacheHit struct {
	schemaName     string
	objectName     string
	procedureName  string
	procedureType  string
	programID      int64
	dbNamespace    string
	service        string
	connectionID   string
	firstLoadTime  string
	lastActiveTime string
	metrics        map[string]int64
}

func (h *procedureMetricCacheHit) identity() procedureIdentity {
	return procedureIdentity{
		owner:        h.schemaName,
		name:         h.objectName,
		procType:     h.procedureType,
		connectionID: h.connectionID,
	}
}

// getProcedureResourceMetricNames returns the SUM()-based counters, where a negative delta means a cursor purge.
func getProcedureResourceMetricNames() []string {
	return []string{
		cpuTimeMetric, elapsedTimeMetric, bufferGetsMetric,
		queryDiskReadsMetric, queryDirectWritesMetric, rowsProcessedMetric,
		physicalReadBytesMetric, physicalWriteBytesMetric,
	}
}

func getProcedureMetricNames() []string {
	return append(getProcedureResourceMetricNames(), queryExecutionMetric)
}

func (s *oracleScraper) collectProcedureMetrics(ctx context.Context, logs plog.Logs, collectionTime time.Time, lookbackTimeSeconds int) error {
	var errs []error
	// Pool is wider than the reported set: ranking happens below over deltas, not over lifetime totals in SQL.
	s.oracleProcedureMetricsClient = s.clientProviderFunc(s.db, s.buildProcedureMetricsSQL(), s.logger)
	metricRows, metricError := s.oracleProcedureMetricsClient.metricRows(ctx, lookbackTimeSeconds, s.procedureMetricsCfg.MaxProcedureSampleCount)

	if metricError != nil {
		return fmt.Errorf("error executing oracleProcedureMetricsSQL: %w", metricError)
	}
	// Nothing was active in the lookback window; normal on an idle instance, so not a scrape error.
	if len(metricRows) == 0 {
		return nil
	}

	metricNames := getProcedureMetricNames()
	resourceMetricNames := getProcedureResourceMetricNames()
	var discardedHits int
	var hits []procedureMetricCacheHit
	for _, row := range metricRows {
		newCacheVal := make(map[string]int64, len(metricNames))
		for _, columnName := range metricNames {
			val := row[columnName]
			valInt64, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				errs = append(errs, err)
			} else {
				newCacheVal[columnName] = valInt64
			}
		}

		// SERVICE is part of the row grain, so it must be in the key: one procedure driven through two services
		// returns two rows per result set, and a coarser key diffs them against each other.
		cacheKey := fmt.Sprintf("%v:%v:%v", row[objectIDAttr], row[dbNamespaceAttr], row[serviceAttr])
		// if we have a cache hit and the procedure doesn't belong to top N, cache is updated anyway
		// as a result, once it finally makes its way to the top N procedures, only the latest delta will be sent downstream
		if oldCacheVal, ok := s.procedureMetricCache.Get(cacheKey); ok {
			hit := procedureMetricCacheHit{
				schemaName:     row[schemaNameAttr],
				objectName:     row[innerObjectNameAttr],
				procedureName:  row[objectNameAttr],
				procedureType:  row[objectTypeAttr],
				dbNamespace:    row[dbNamespaceAttr],
				service:        row[serviceAttr],
				connectionID:   row[connectionIDAttr],
				firstLoadTime:  row[firstLoadTimeAttr],
				lastActiveTime: row[lastActiveTimeAttr],
				metrics:        make(map[string]int64, len(metricNames)),
			}
			if row[objectIDAttr] != "" {
				hit.programID, _ = strconv.ParseInt(row[objectIDAttr], 10, 64)
			}

			var possiblePurge bool
			for _, columnName := range resourceMetricNames {
				delta := newCacheVal[columnName] - oldCacheVal[columnName]

				// if any of the deltas is less than zero, a cursor belonging to this procedure was likely purged from the shared pool
				if delta < 0 {
					possiblePurge = true
					break
				}

				hit.metrics[columnName] = delta
			}

			// MIN() across cached statements, not a cumulative counter: a new child cursor starts at 1 and pulls
			// it down, which is not a purge. Clamped rather than discarding every metric for the procedure.
			execDelta := newCacheVal[queryExecutionMetric] - oldCacheVal[queryExecutionMetric]
			hit.metrics[queryExecutionMetric] = max(execDelta, 0)

			// Gated on the resource counters; gating on the execution heuristic drops procedures that burned CPU.
			switch {
			case possiblePurge:
				discardedHits++
			case hit.metrics[elapsedTimeMetric] > 0 || hit.metrics[cpuTimeMetric] > 0:
				hits = append(hits, hit)
			}
		}
		s.procedureMetricCache.Add(cacheKey, newCacheVal)
	}

	// The counters are a SUM() across a program unit's child cursors, so one cursor aging out of the
	// shared pool discards the procedure's whole interval. Logged before the early return, since an
	// all-discarded scrape is otherwise indistinguishable from no procedure having run.
	s.logger.Debug("Procedure cache hits", zap.Int("row-count", len(metricRows)),
		zap.Int("hit-count", len(hits)), zap.Int("discarded-hit-count", discardedHits))

	if len(hits) == 0 {
		return errors.Join(errs...)
	}

	// order by elapsed time delta, descending
	sort.Slice(hits, func(i, j int) bool {
		return hits[i].metrics[elapsedTimeMetric] > hits[j].metrics[elapsedTimeMetric]
	})

	// keep at most maxHitSize
	maxHitsSize := min(len(hits), int(s.procedureMetricsCfg.TopProcedureCount))
	hits = hits[:maxHitsSize]

	// nil definitions means fetch failed; don't emit events so empty definitions remain unambiguous.
	var definitions map[procedureIdentity]string
	if s.logsBuilderConfig.Events.DbServerProcedureDefinition.Enabled {
		var defErr error
		definitions, defErr = s.fetchProcedureDefinitions(ctx, hits)
		if defErr != nil {
			errs = append(errs, fmt.Errorf("failed to fetch procedure definitions: %w", defErr))
		}
	}

	rb := s.setupResourceBuilder(s.lb.NewResourceBuilder())

	for i := range hits {
		hit := &hits[i]

		s.lb.RecordDbServerTopProcedureEvent(context.Background(),
			pcommon.NewTimestampFromTime(collectionTime),
			dbSystemNameVal,
			hit.dbNamespace,
			s.hostName,
			hit.service,
			hit.programID,
			hit.procedureName,
			hit.procedureType,
			hit.schemaName,
			hit.metrics[queryExecutionMetric],
			asFloatInSeconds(hit.metrics[cpuTimeMetric]),
			asFloatInSeconds(hit.metrics[elapsedTimeMetric]),
			hit.metrics[bufferGetsMetric],
			hit.metrics[queryDiskReadsMetric],
			hit.metrics[queryDirectWritesMetric],
			hit.metrics[rowsProcessedMetric],
			hit.metrics[physicalReadBytesMetric],
			hit.metrics[physicalWriteBytesMetric],
			hit.firstLoadTime,
			hit.lastActiveTime)

		if definitions != nil {
			s.lb.RecordDbServerProcedureDefinitionEvent(ctx,
				pcommon.NewTimestampFromTime(collectionTime),
				dbSystemNameVal,
				hit.dbNamespace,
				hit.programID,
				hit.procedureName,
				definitions[hit.identity()])
		}
	}

	s.lb.Emit(metadata.WithLogsResource(rb.Emit())).ResourceLogs().MoveAndAppendTo(logs.ResourceLogs())

	return errors.Join(errs...)
}

func (s *oracleScraper) collectQuerySamples(ctx context.Context, logs plog.Logs) error {
	const action = "ACTION"
	const duration = "DURATION_SEC"
	const event = "EVENT"
	const hostName = "MACHINE"
	const module = "MODULE"
	const osUser = "OSUSER"
	const objectID = "PROCEDURE_ID"
	const objectName = "PROCEDURE_NAME"
	const objectType = "PROCEDURE_TYPE"
	const process = "PROCESS"
	const program = "PROGRAM"
	const planHashValue = "PLAN_HASH_VALUE"
	const sqlID = "SQL_ID"
	const schemaName = "SCHEMANAME"
	const sqlChildNumber = "SQL_CHILD_NUMBER"
	const childAddress = "CHILD_ADDRESS"
	const sid = "SID"
	const serialNumber = "SERIAL#"
	const status = "STATUS"
	const state = "STATE"
	const sqlText = "SQL_FULLTEXT"
	const username = "USERNAME"
	const waitclass = "WAIT_CLASS"
	const waitTimeSec = "WAIT_TIME_SEC"
	const port = "PORT"
	const serviceName = "SERVICE_NAME"
	const dbNamespaceCol = "DB_NAMESPACE"
	const sqlExecStart = "SQL_EXEC_START"
	const logonTime = "LOGON_TIME"
	const sessionDuration = "SESSION_DURATION_SEC"
	// Blocking session columns
	const blockingSession = "BLOCKING_SESSION"
	const finalBlockingSession = "FINAL_BLOCKING_SESSION"
	const blockingSessionStatus = "BLOCKING_SESSION_STATUS"
	const secondsInWait = "SECONDS_IN_WAIT"
	const waitStartTime = "WAIT_START_TIME"
	const blockingStartTime = "BLOCKING_START_TIME"
	const lockType = "LOCK_TYPE"
	const lockMode = "LOCK_MODE"
	const blockedObjectOwner = "BLOCKED_OBJECT_OWNER"
	const blockedObjectName = "BLOCKED_OBJECT_NAME"

	var scrapeErrors []error

	dbClients := s.samplesQueryClient
	propagator := propagation.TraceContext{}
	timestamp := pcommon.NewTimestampFromTime(time.Now())

	rows, err := dbClients.metricRows(ctx, s.querySampleCfg.MaxRowsPerQuery)
	if err != nil {
		scrapeErrors = append(scrapeErrors, fmt.Errorf("error executing %s: %w", samplesQuery, err))
	}

	if err := s.enrichSamplesWithSQLStats(ctx, rows); err != nil {
		scrapeErrors = append(scrapeErrors, err)
	}

	rb := s.setupResourceBuilder(s.lb.NewResourceBuilder())

	for _, row := range rows {
		if row[sqlText] == "" {
			continue
		}

		obfuscatedSQL, err := s.obfuscator.obfuscateSQLString(row[sqlText])
		if err != nil {
			s.logger.Error(fmt.Sprintf("oracleScraper failed updating this log record: %s", err))
			continue
		}

		queryPlanHashVal := row[planHashValue]

		queryDuration, err := strconv.ParseFloat(row[duration], 64)
		if err != nil {
			scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse int64 for Duration, value was %s: %w", row[duration], err))
		}

		sessionDurationSec, err := strconv.ParseFloat(row[sessionDuration], 64)
		if err != nil {
			sessionDurationSec = 0
		}

		clientPort, err := strconv.ParseInt(row[port], 10, 64)
		if err != nil {
			clientPort = 0
		}

		// Parse stored procedure PROCEDURE_ID
		var objID int64
		if row[objectID] != "" {
			objID, _ = strconv.ParseInt(row[objectID], 10, 64)
		}

		// Parse wait time in seconds
		waitTime, err := strconv.ParseFloat(row[waitTimeSec], 64)
		if err != nil {
			waitTime = 0
		}

		var secondsInWaitVal int64
		if row[secondsInWait] != "" {
			secondsInWaitVal, err = strconv.ParseInt(row[secondsInWait], 10, 64)
			if err != nil {
				scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse int64 for SECONDS_IN_WAIT, value was %s: %w", row[secondsInWait], err))
			}
		}

		queryContext := propagator.Extract(context.Background(), propagation.MapCarrier{
			"traceparent": row[action],
		})

		// Extract and filter query comments from original SQL (before obfuscation)
		queryComments := sqlcomments.ExtractAndFilterComments(row[sqlText], s.querySampleCfg.AllowedCommentKeys)

		s.lb.RecordDbServerQuerySampleEvent(queryContext, timestamp, obfuscatedSQL, dbSystemNameVal, row[username], row[dbNamespaceCol], row[serviceName], row[hostName],
			clientPort, row[hostName], clientPort, queryPlanHashVal, row[sqlID], row[sqlChildNumber], row[childAddress], row[sid], row[serialNumber], row[process],
			row[schemaName], row[program], row[module], row[status], row[state], row[waitclass], row[event], waitTime, row[waitStartTime], objID, row[objectName], row[objectType],
			row[osUser], queryDuration, queryComments, row[sqlExecStart], row[logonTime], sessionDurationSec,
			row[blockingSession], row[finalBlockingSession], row[blockingSessionStatus], row[blockingStartTime], secondsInWaitVal,
			row[lockMode], row[lockType], row[blockedObjectOwner], row[blockedObjectName])
	}

	s.lb.Emit(metadata.WithLogsResource(rb.Emit())).ResourceLogs().MoveAndAppendTo(logs.ResourceLogs())

	return errors.Join(scrapeErrors...)
}

func (s *oracleScraper) enrichSamplesWithSQLStats(ctx context.Context, rows []metricRow) error {
	const lookupSQLID = "LOOKUP_SQL_ID"
	const lookupChildNumber = "LOOKUP_CHILD_NUMBER"

	if len(rows) == 0 {
		return nil
	}

	seen := make(map[string]struct{})
	var ids []any
	for _, row := range rows {
		id := row[lookupSQLID]
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}

	// Oracle IN list is capped at 1000 expressions; batch to stay under it.
	// Build :1..:N once up to the max batch size and slice per batch.
	const oracleInLimit = 1000
	maxPlaceholders := make([]string, min(len(ids), oracleInLimit))
	for j := range maxPlaceholders {
		maxPlaceholders[j] = fmt.Sprintf(":%d", j+1)
	}
	stats := make(map[string]metricRow, len(ids))
	for i := 0; i < len(ids); i += oracleInLimit {
		end := min(i+oracleInLimit, len(ids))
		batchIDs := ids[i:end]
		sqlQuery := fmt.Sprintf(samplesStatsQuery, strings.Join(maxPlaceholders[:len(batchIDs)], ", "))
		statsRows, err := s.clientProviderFunc(s.db, sqlQuery, s.logger).metricRows(ctx, batchIDs...)
		if err != nil {
			return fmt.Errorf("failed to fetch V$SQL stats for query samples: %w", err)
		}
		for _, sr := range statsRows {
			stats[sr[sqlIDAttr]+":"+sr[childNumberAttr]] = sr
		}
	}

	for _, row := range rows {
		st, ok := stats[row[lookupSQLID]+":"+row[lookupChildNumber]]
		if !ok {
			continue
		}
		row[sqlTextAttr] = st[sqlTextAttr]
		row[childAddressAttr] = st[childAddressAttr]
		row[planHashValueAttr] = st[planHashValueAttr]
	}
	return nil
}

func (s *oracleScraper) collectSessionWaitEvents(ctx context.Context, logs plog.Logs) error {
	const sid = "SID"
	const serial = "SERIAL#"
	const event = "EVENT"
	const waitClass = "WAIT_CLASS"
	const totalWaits = "TOTAL_WAITS"
	const totalTimeouts = "TOTAL_TIMEOUTS"
	const totalTimeWaitedSecs = "TOTAL_TIME_WAITED_SECS"

	var scrapeErrors []error

	timestamp := pcommon.NewTimestampFromTime(time.Now())

	rows, err := s.sessionEventClient.metricRows(ctx, s.sessionWaitEventCfg.MaxRowsPerQuery)
	if err != nil {
		scrapeErrors = append(scrapeErrors, fmt.Errorf("error executing %s: %w", sessionEventQuery, err))
	}

	rb := s.setupResourceBuilder(s.lb.NewResourceBuilder())

	for _, row := range rows {
		totalWaitsVal, err := strconv.ParseInt(row[totalWaits], 10, 64)
		if err != nil {
			scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse int64 for oracledb.wait.count, value was %s: %w", row[totalWaits], err))
			continue
		}

		totalTimeoutsVal, err := strconv.ParseInt(row[totalTimeouts], 10, 64)
		if err != nil {
			scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse int64 for oracledb.wait.timeouts, value was %s: %w", row[totalTimeouts], err))
			continue
		}

		totalTimeWaitedSecsVal, err := strconv.ParseFloat(row[totalTimeWaitedSecs], 64)
		if err != nil {
			scrapeErrors = append(scrapeErrors, fmt.Errorf("failed to parse float64 for oracledb.wait.duration, value was %s: %w", row[totalTimeWaitedSecs], err))
			continue
		}

		s.lb.RecordDbServerSessionWaitSampleEvent(ctx, timestamp, dbSystemNameVal, row[sid], row[serial], row[event], row[waitClass], totalWaitsVal, totalTimeoutsVal, totalTimeWaitedSecsVal, row[dbNamespaceAttr])
	}

	s.lb.Emit(metadata.WithLogsResource(rb.Emit())).ResourceLogs().MoveAndAppendTo(logs.ResourceLogs())

	return errors.Join(scrapeErrors...)
}

func asFloatInSeconds(value int64) float64 {
	return float64(value) / 1_000_000
}

func (s *oracleScraper) obfuscateCacheHits(hits []queryMetricCacheHit) []queryMetricCacheHit {
	var obfuscatedHits []queryMetricCacheHit
	for i := range hits {
		hit := &hits[i]
		// obfuscate and normalize the query text
		obfuscatedSQL, err := s.obfuscator.obfuscateSQLString(hit.queryText)
		if err != nil {
			s.logger.Warn("oracleScraper failed to obfuscate SQL query, skipping entry", zap.String("sql_id", hit.sqlID), zap.Error(err))
		} else {
			hit.queryText = obfuscatedSQL
			obfuscatedHits = append(obfuscatedHits, *hit)
		}
	}
	return obfuscatedHits
}

type planCacheKey struct {
	namespace, sqlID, childNumber string
}

// Remember one version per cursor, without retaining the plan or the SQL text.
type planSnapshot struct {
	hash, address, lastLoad string
	expiresAt               time.Time
}

func (h *queryMetricCacheHit) planKey() planCacheKey {
	return planCacheKey{h.dbNamespace, h.sqlID, h.childNumber}
}

func (h *queryMetricCacheHit) cacheablePlan() bool {
	return h.dbNamespace != "" && h.sqlID != "" && h.childNumber != "" && h.childAddress != "" &&
		h.lastLoadTime != "" && h.planHashValue != "" && h.planHashValue != "0"
}

func (s *oracleScraper) hasFreshPlan(hit *queryMetricCacheHit, now time.Time) bool {
	key := hit.planKey()
	plan, ok := s.planCache.Get(key)
	if !ok {
		return false
	}
	if plan.hash != hit.planHashValue || plan.address != hit.childAddress ||
		plan.lastLoad != hit.lastLoadTime || !now.Before(plan.expiresAt) {
		// Invalidate before the lookup so a failed refresh cannot revive an old plan.
		s.planCache.Remove(key)
		return false
	}
	return true
}

func (s *oracleScraper) encodeQueryPlan(hit *queryMetricCacheHit, rows []metricRow) (string, bool) {
	if hit.planCached {
		return "", false
	}
	if s.planCache != nil {
		// An address can be reused between the two queries. Validate every row before
		// copying out the extra identity columns so shared childAddress slices stay intact.
		for _, row := range rows {
			if row[sqlIDAttr] != hit.sqlID || row[childNumberAttr] != hit.childNumber || row[planHashValueAttr] != hit.planHashValue {
				return "", false
			}
		}
		if len(rows) > 0 {
			sanitized := make([]metricRow, len(rows))
			for i, row := range rows {
				cloned := maps.Clone(row)
				delete(cloned, sqlIDAttr)
				delete(cloned, childNumberAttr)
				delete(cloned, planHashValueAttr)
				sanitized[i] = cloned
			}
			rows = sanitized
		}
	}
	// Keep the existing inline JSON null for a lookup that returned no rows.
	plan, err := json.Marshal(rows)
	if err != nil {
		s.logger.Error("Error marshaling plan data to JSON", zap.Error(err))
		return "", false
	}
	return string(plan), len(rows) > 0
}

func (s *oracleScraper) getChildAddressToPlanMap(ctx context.Context, hits []queryMetricCacheHit, now time.Time) (map[string][]metricRow, error) {
	childAddressToPlanMap := map[string][]metricRow{}
	childAddressSlice := make([]any, 0, len(hits))
	placeholders := make([]string, 0, len(hits))
	for i := range hits {
		hit := &hits[i]
		if s.planCache != nil && s.hasFreshPlan(hit, now) {
			hit.planCached = true
			continue
		}
		childAddressSlice = append(childAddressSlice, hit.childAddress)
		placeholders = append(placeholders, fmt.Sprintf("HEXTORAW(:%d)", len(childAddressSlice)))
	}
	if len(childAddressSlice) == 0 {
		return childAddressToPlanMap, nil
	}
	var identityColumns string
	if s.planCache != nil {
		identityColumns = ", SQL_ID, CHILD_NUMBER, PLAN_HASH_VALUE"
	}
	sqlQuery := fmt.Sprintf(oracleQueryPlanDataSQL, identityColumns, strings.Join(placeholders, ", "))

	s.logger.Debug("Fetching execution plans")
	s.oraclePlanDataClient = s.clientProviderFunc(s.db, sqlQuery, s.logger)
	planData, err := s.oraclePlanDataClient.metricRows(ctx, childAddressSlice...)
	if err != nil {
		return childAddressToPlanMap, fmt.Errorf("failed to fetch Oracle execution plan data: %w", err)
	}

	for _, row := range planData {
		currentChildAddress := row[childAddressAttr]
		jsonPlansSlice, ok := childAddressToPlanMap[currentChildAddress]
		// child address was for internal use only, it's not going to be used beyond this point
		delete(row, childAddressAttr)
		if ok {
			childAddressToPlanMap[currentChildAddress] = append(jsonPlansSlice, row)
		} else {
			childAddressToPlanMap[currentChildAddress] = []metricRow{row}
		}
	}

	return childAddressToPlanMap, nil
}

func (*oracleScraper) getTopNMetricNames() []string {
	return []string{
		elapsedTimeMetric, queryExecutionMetric, cpuTimeMetric, applicationWaitTimeMetric,
		concurrencyWaitTimeMetric, userIoWaitTimeMetric, clusterWaitTimeMetric, rowsProcessedMetric, bufferGetsMetric,
		physicalReadRequestsMetric, physicalWriteRequestsMetric, physicalReadBytesMetric, physicalWriteBytesMetric,
		queryDirectReadsMetric, queryDirectWritesMetric, queryDiskReadsMetric, procedureExecutionsMetric,
	}
}

func (s *oracleScraper) shutdown(_ context.Context) error {
	// Release auth resources (e.g. the gokrb5 client and its TGT-renewal
	// goroutine) after closing the db, regardless of whether the db was opened.
	if s.dbCleanup != nil {
		defer s.dbCleanup()
	}
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *oracleScraper) setupResourceBuilder(rb *metadata.ResourceBuilder) *metadata.ResourceBuilder {
	rb.SetOracledbInstanceName(s.instanceName)
	rb.SetHostName(s.hostName)
	rb.SetServiceInstanceID(s.serviceInstanceID)
	rb.SetServiceName(defaultServiceName)
	rb.SetServiceNamespace("")

	if s.serverAddress != "" {
		rb.SetServerAddress(s.serverAddress)
	}
	serverPort := s.serverPort
	if serverPort <= 0 {
		serverPort = defaultOraclePort
	}
	rb.SetServerPort(serverPort)

	if s.instanceInfo.dbVersion != "" {
		rb.SetOracleDbVersion(s.instanceInfo.dbVersion)
	}
	if s.instanceInfo.dbEdition != "" {
		rb.SetOracleDbEdition(s.instanceInfo.dbEdition)
	}
	if s.instanceInfo.databaseRole != "" {
		rb.SetOracleDbRole(s.instanceInfo.databaseRole)
	}
	if s.instanceInfo.openMode != "" {
		rb.SetOracleDbOpenMode(s.instanceInfo.openMode)
	}
	if s.instanceInfo.hostingType != "" {
		rb.SetOracleDbHostingType(s.instanceInfo.hostingType)
	}
	return rb
}

func resolveServerEndpoint(hostName string, logger *zap.Logger) (string, int64) {
	port := defaultOraclePort

	host, portStr, err := net.SplitHostPort(hostName)
	if err != nil {
		host = hostName
	} else if parsedPort, parseErr := strconv.ParseInt(portStr, 10, 32); parseErr == nil && parsedPort > 0 {
		port = parsedPort
	}

	host = strings.Trim(strings.TrimSpace(host), "[]")

	if host == "" {
		logger.Warn("Could not determine the Oracle host from the connection string; server.address will not be reported",
			zap.String("hostName", hostName))
		return "", port
	}

	if strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback() {
		hostname, hostnameErr := os.Hostname()
		if hostnameErr != nil {
			logger.Warn("Failed resolving loopback to machine hostname for server.address", zap.Error(hostnameErr))
		} else {
			host = hostname
		}
	}

	return host, port
}

// splitInstanceName splits a host[:port][/service] connection string into its target and service name.
func splitInstanceName(instanceString string, logger *zap.Logger) (target, service string) {
	target, service, found := strings.Cut(instanceString, "/")
	if !found {
		logger.Info("No service name found in the connection string", zap.String("instanceString", instanceString))
	}
	return target, service
}

func resolveInstanceIdentity(hostName, instanceName string, logger *zap.Logger) (address string, port int64, instanceID string) {
	address, port = resolveServerEndpoint(hostName, logger)
	_, service := splitInstanceName(instanceName, logger)

	return address, port, constructInstanceID(address, strconv.FormatInt(port, 10), service)
}

func constructInstanceID(host, port, service string) string {
	if strings.TrimSpace(host) == "" {
		host = "unknown"
	}
	if strings.TrimSpace(port) == "" {
		port = strconv.FormatInt(defaultOraclePort, 10)
	}

	if service != "" {
		return fmt.Sprintf("%s:%s/%s", host, port, service)
	}
	return fmt.Sprintf("%s:%s", host, port)
}

// vsqlRefreshLag is the buffer to account for v$sql maximum refresh latency (5 seconds) + 5 seconds to offset any collection delays.
// PS: https://docs.oracle.com/en/database/oracle/oracle-database/21/refrn/V-SQL.html
const vsqlRefreshLag = 10 * time.Second

// collectionIntervalElapsed reports whether the configured collection
// interval has elapsed since lastTimestamp.
func collectionIntervalElapsed(lastTimestamp time.Time, collectionInterval time.Duration) bool {
	if lastTimestamp.IsZero() {
		return true
	}
	return time.Since(lastTimestamp) >= collectionInterval
}

// calculateLookbackSeconds reports how far back the query window should reach. The vsqlRefreshLag
// buffer is included so rows whose V$SQL entry lagged the previous scrape are still picked up.
func calculateLookbackSeconds(lastTimestamp time.Time, collectionInterval time.Duration) int {
	if lastTimestamp.IsZero() {
		return int(collectionInterval.Seconds())
	}
	return int(math.Ceil(time.Now().Add(vsqlRefreshLag).Sub(lastTimestamp).Seconds()))
}
