# Changelog — nr-prefixed receivers

User-facing changes for the `nr`-prefixed receivers (`nrsqlserverreceiver`, `nroracledbreceiver`, ...),
including confirmation of which breaking changes from [CHANGELOG.md](./CHANGELOG.md) apply to them.

<!-- next version -->

## v0.166.0

Synced with upstream contrib v0.166.0. All `nr` modules now use collector v1.72.0 / v0.166.0.
Other upstream v0.166.0 items for these receivers were already ported in v0.165.2 (below).

### 🛑 Breaking changes 🛑

- `receiver/nrsqlserver` (upstream [#52681](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52681)):
  the `workload_group.name` attribute is replaced by `sqlserver.workload_group.name` on
  `sqlserver.lock.wait.count`, and by `sqlserver.resource_pool.name` on `sqlserver.memory.usage`
  (memory is reported per resource pool). Both take any group or pool name, not only `default` and
  `internal`. Dashboards, alerts and queries that read `workload_group.name` must use the new names.
  Ported.

- `receiver/nrsqlserver` (upstream [#53316](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/53316))
  and `internal/nrsqlquery` (upstream [#53317](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/53317)):
  the `datasource` option is now `configopaque.String`, so it is redacted when the configuration is
  printed. YAML configurations are unaffected; only Go code that sets or reads `Config.DataSource`
  must convert the type. Ported.

### 💡 Enhancements 💡

- `receiver/nrsqlserver`: added `query_timeout` to cancel a slow query on the server. Set it under
  `query_sample_collection`, `top_query_collection` and `top_procedure_collection`, and at the top
  level for metric queries. All default to `0s` (no limit). Query samples now run at most once per
  `collection_interval`, measured from the end of the previous run, so a slow sample no longer runs
  back to back with the next one.

- `receiver/nrsqlserver`: `db.query.text.normalized.hash` on `db.server.top_query` and
  `db.server.query_sample` records is now always set, whether or not `collect_full_query_text` is
  enabled. It was empty when the option was off.

### 🧰 Bug fixes 🧰

- `receiver/nrmysql`: a `sum_timer_wait` digest above the `int64` maximum made the whole top query
  collection fail and drop every top query. The query now divides `sum_timer_wait` by 1000
  (picoseconds to nanoseconds) before scanning, so every value fits.

Already matched, no fork change needed:

- `receiver/nrsqlserver`: `sqlserver.thread_pool.task.count` and the `sqlserver.wait.start_time`
  attribute (upstream [#52413](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52413),
  [#52460](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52460)), and the
  `Target pages` fix (upstream [#52699](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52699)).
- `receiver/nroracledb`: `datasource` and `password` as `configopaque.String` (upstream #53261) and the
  query result error and close handling (upstream [#49705](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/49705)).
- `receiver/nrmysql`: the `mysql.table.auto_increment.*` metrics and blocker attributes (upstream
  [#52287](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52287),
  [#51307](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51307)).

Deliberate divergence from upstream:

- `receiver/nroracledb` keeps `oracledb.pga_memory` as a gauge.

## v0.165.2

Synced with upstream contrib v0.165.1, which also covers v0.165.0 and the changes merged to `main`
after the v0.165.1 release. Upstream v0.165.0 and v0.165.1 have no breaking changes for the YAML
configuration of these receivers; the breaking changes below are one Go API change and
attribute renames made to match upstream.

### 🛑 Breaking changes 🛑

- `receiver/nrsqlserver`: the `sqlserver.tempdb.file.size` attribute `tempdb.file.id` is renamed to
  `sqlserver.tempdb.file.id`, matching upstream. Dashboards, alerts and queries that read
  `tempdb.file.id` must use the new name. This ends the divergence recorded under v0.164.1.

- `receiver/nrmysql` (upstream [#51432](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51432),
  [#51307](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51307)): three
  `db.server.query_sample` attributes are renamed to match upstream: `mysql.wait_event_type` to
  `mysql.wait_event.type`, `mysql.wait_event` to `mysql.wait_event.name`, and
  `mysql.blocking.blockers` to `mysql.blocking.blocker.details`. Dashboards, alerts and queries
  that read the old names must use the new ones. The `db.namespace`, `mysql.client.name` and
  `mysql.blocking.blocker.count` descriptions now match upstream.

- `receiver/nroracledb` (upstream [#53261](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/53261)):
  the `datasource` and `password` options are now `configopaque.String`, so they are redacted when
  the configuration is printed. YAML configurations are unaffected; only Go code that sets or reads
  `Config.DataSource` or `Config.Password` must convert the type. Ported.

### 💡 Enhancements 💡

- `receiver/nrsqlserver` (upstream [#50294](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50294)):
  `db_auth` takes the component ID of an extension that supplies database credentials, such as
  Microsoft Entra / managed identity for Azure SQL, and is mutually exclusive with `password`.
  `internal/nrsqlquery` gains the `azuresql` driver, for which `port` is optional. Ported.

- `receiver/nrsqlserver` (upstream [#52529](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52529)):
  added the `databases` and `exclude_databases` options to limit the databases that metrics and
  events report on over a direct connection. A database in both lists is excluded. Ported.

- `receiver/nrsqlserver` (upstream [#52413](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52413)):
  added `sqlserver.thread_pool.task.count` (disabled by default), reporting scheduler task-queueing
  state by the new `sqlserver.thread_pool.task.state` attribute (`current`, `waiting_for_threadpool`).
  The fork's own `sqlserver.thread_pool.tasks.count` is unchanged. Ported.

- `receiver/nrsqlserver` (upstream [#52460](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52460)):
  added the `sqlserver.wait.start_time` attribute to `db.server.query_sample`, the time the current
  wait started. Ported.

- `receiver/nroracledb` (upstream [#52770](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52770)):
  added the `oracledb.wait.start_time` attribute to `db.server.query_sample`, the time the current
  wait started. Ported.

- `receiver/nrpostgresql` (upstream [#52615](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/52615)):
  added the `postgresql.backend.type` attribute to `db.server.query_sample`. Ported.

- `receiver/nrpostgresql` (upstream [#52227](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/52227)):
  `db.server.query_sample` records take their trace context from a SQLCommenter `traceparent`
  comment in the sampled query. Ported.

- `receiver/nrmysql` (upstream [#52287](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52287)):
  added `mysql.table.auto_increment.limit`, `mysql.table.auto_increment.usage` and
  `mysql.table.auto_increment.utilization` (all disabled by default), showing how close each table's
  auto-increment column is to its integer limit, with the new `mysql.column.name` attribute. Ported.

### 🧰 Bug fixes 🧰

- `receiver/nrsqlserver`: fixed high memory use, `memory_limiter` refusals and a slow, hanging service
  stop on SQL Server instances with large stored procedures. Top query and query sample events no
  longer load the full text and plan of the whole batch for every statement. For these statements,
  `query_plan` is now the plan of the statement, and `db.query.full_text` holds the statement with
  only the text just before it. `db.query.text.normalized.hash` and `nr_service_guid` do not change.

- `receiver/nrmysql` and `receiver/nrpostgresql` (upstream [#52539](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52539)):
  the receivers derive the UUID v5 `service.instance.id` outside FIPS 140-3 strict enforcement, so
  they no longer panic under `GODEBUG=fips140=only`. Ported.

- `receiver/nrsqlserver` (upstream [#52699](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52699)):
  `sqlserver.memory.page.count` never recorded its `target` data point, because of a `Target pages`
  counter name casing mismatch. Ported.

- `receiver/nroracledb` (upstream [#49705](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/49705)):
  errors that occur while reading query results are reported instead of returning partial metrics,
  and the query results are always closed. Ported.

- `receiver/nrmysql` (upstream [#51307](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51307)):
  on MariaDB and MySQL before 8.0.11, which have no `performance_schema.data_lock_waits`, the
  blockers lookup is skipped, so `db.server.query_sample` no longer fails there. `mysql.blocking.blocker.details`
  is then `''`, which stays distinguishable from `"[]"` (not blocked), and `mysql.blocking.blocker.count`
  is 0. Ported.

Confirmed already matched, no fork change needed:

- `receiver/nrmysql`'s `PROCESS`-free blocker query, which avoids the `INNODB_TRX` join
  (upstream [#51307](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51307)).

Deliberate divergence from upstream:

- `receiver/nroracledb` keeps `oracledb.pga_memory` as a gauge.

## v0.164.1

Synced with upstream contrib v0.164.1. Upstream v0.164.x has no breaking changes for these receivers,
and the fork has no fork-authored breaking changes this cycle.

### 💡 Enhancements 💡

- `receiver/nrsqlserver` (upstream [#52059](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/52059)):
  added `sqlserver.tempdb.allocation.waiters.count` (disabled by default), the number of tasks waiting
  on a tempdb page latch, broken down by the new `sqlserver.tempdb.allocation.page_type` attribute
  (`gam`, `sgam`, `pfs`, `other`). Ported.

- `receiver/nrsqlserver` (upstream [#52059](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/52059)):
  `sqlserver.database.tempdb.space` (disabled by default) reports a data point for each of the
  mutually exclusive `tempdb.state` values `free`, `user_objects`, `internal_objects`,
  `version_store` and `mixed_extents`, read from `tempdb.sys.dm_db_file_space_usage`, where it
  previously reported only `free` from the `Free Space in tempdb (KB)` performance counter. Summing the
  metric across `tempdb.state` gives total tempdb space. The `used` enum value stays defined for
  compatibility but is not emitted. Ported.

- `receiver/nrsqlserver` (upstream [#51947](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/51947)):
  added the `db.server.procedure_definition` event (disabled by default), carrying the SQL source of
  each stored procedure observed in `db.server.top_procedure` as `sqlserver.procedure.definition`. It
  emits nothing unless `db.server.top_procedure` is also enabled, and the receiver logs a warning at
  startup in that case. Requires `VIEW ANY DEFINITION`. Ported.

### 🧰 Bug fixes 🧰

- `receiver/nrpostgresql` (upstream [#52042](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/52042),
  fixes [#52041](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52041)):
  a table or index dropped while the receiver was collecting made the scrape fail with
  `converting NULL to int64 is unsupported` and discarded every metric for that table, or every
  index metric in that database. Only `postgresql.table.size` / `postgresql.index.size` is now
  skipped for the dropped relation. Ported.

- `receiver/nrsqlserver` (upstream [#52059](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/52059)):
  `sqlserver.tempdb.file.size` reported each file's configured startup size from `sys.master_files`.
  It now reads `tempdb.sys.database_files`, which reflects the current size after autogrowth. Ported.

- `receiver/nrsqlserver` (upstream [#51048](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51048)):
  on Windows, a PDH query handle leaked when adding a performance counter failed. Picked up through
  the `pkg/winperfcounters` v0.164.1 dependency.

Confirmed already matched, no fork change needed:

- `receiver/nrmysql`'s `mysql.client.name` attribute on `db.server.query_sample` (upstream
  [#51317](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51317)). The
  upstream `COMPATIBILITY.md` section on `session_connect_attrs` was ported.

Deliberate divergence from upstream:

- `receiver/nrsqlserver`'s `sqlserver.tempdb.file.size` keeps the `tempdb.file.id` attribute; upstream
  names it `sqlserver.tempdb.file.id`.

## v0.163.0

Synced with upstream contrib v0.163.0.

### 🛑 Breaking changes 🛑

- `receiver/nrpostgresql` (upstream [#51448](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/51448)):
  default scrape `timeout` increased to 60s, to cancel blocked PostgreSQL queries. **Already
  matched — no fork change was needed**; the fork's default was already `time.Minute`.

- `receiver/nrsqlserver` (upstream [#51471](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/51471)):
  performance counters read from the SQL Server `Databases` object on a direct database connection
  now carry the `sqlserver.database.name` resource attribute and no longer emit an unlabeled
  `_Total` aggregate, which changes the series identity of `sqlserver.database.backup_or_restore.rate`
  and other per-database counters on this path. Previously every database produced a data point with
  an identical, unlabeled resource, so the values collapsed into a single series (only one database's
  value survived) while the `_Total` aggregate double-counted alongside them. Ported.

### 🧰 Bug fixes 🧰

- `receiver/nrsqlserver` (upstream [#50844](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/50844),
  fixes [#50773](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50773)):
  removed an `AND @@SERVERNAME = '<instance_name>'` predicate that the direct-connection path added
  to every query whenever `instance_name` was configured. For a named instance, `@@SERVERNAME`
  returns a qualified name (e.g. `SQL04\DB13`) while `instance_name` is just `DB13` — the values
  never matched, so the predicate silently filtered out every row of every query, with no error (the
  scrape still reported success). A direct connection is already scoped to one instance, so the
  predicate was redundant even when it did match. Ported, along with the README's prior claim that
  omitting `instance_name` scrapes metrics from all instances, which is not possible through a
  connection bound to one.

- `receiver/nrsqlserver` (upstream [#51231](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/51231),
  fixes [#50772](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50772)):
  direct-connection performance-counter rate metrics (`Batch Requests/sec`, `Free list stalls/sec`,
  and ~50 others) were emitting SQL Server's raw cumulative counter value instead of a per-second
  rate — the Windows PDH path already computed this correctly, the direct-connection path did not.
  `sqlserver.page.buffer_cache.free_list.stalls.rate` also changes from an integer-valued gauge to a
  double-valued gauge, since the corrected rate can be fractional even when both raw samples are
  integers. Ported.

- `receiver/nrsqlserver` (upstream [#51415](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/51415)):
  `sqlserver.db.edition` now reports a normalized enum (`standard`, `enterprise`, `express`,
  `azure_sql_database`, `managed_instance`, `unknown`) instead of the raw
  `SERVERPROPERTY('Edition')` string (e.g. `"Enterprise Edition (64-bit)"`), matching base and
  distinguishing Azure SQL Database from Managed Instance via `SERVERPROPERTY('EngineEdition')`.
  The fork had ported the resource attribute itself in an earlier cycle but not this normalization.

- `receiver/nrmysql` (upstream [#49597](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/49597)):
  fixed `mysql.index.io.wait.count` and `mysql.index.io.wait.time` being reported under the wrong
  `operation` attribute (e.g. delete counts appearing under `operation=fetch`) — the query's
  `COUNT_`/`SUM_TIMER_` columns were listed in `FETCH, INSERT, UPDATE, DELETE` order but scanned into
  `DELETE, FETCH, INSERT, UPDATE` fields. Ported.

- `receiver/nrmysql`: fixed a typo in the `mysql.events_statements_summary_by_digest.examined_rows`
  and `.returned_rows` attribute descriptions ("report in delta value" → "reported as a delta
  value"). Documentation only, no behavior change.

Confirmed already matched, no fork change needed:

- `receiver/nroracledb`'s Kerberos authentication support (upstream
  [#50401](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50401)).
- `receiver/nrpostgresql`'s `postgresql.userid`-based top-query/plan cache keying (upstream
  [#51319](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51319)).
- `receiver/nrpostgresql`'s `connect_database` config option (upstream
  [#50920](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50920)).
- `receiver/nrmysql`'s row-count and database-namespace context on the top query event (upstream
  [#51312](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51312)) — the
  `count_star`, `examined_rows` and `returned_rows` attributes on `db.server.top_query`.
- `receiver/nrsqlserver`'s direct-connection fix for 5 metrics that previously only emitted via the
  Windows PDH path (`sqlserver.lock.wait_time.avg`, `sqlserver.transaction.rate`,
  `sqlserver.page.operation.rate`, `sqlserver.page.lazy_write.rate`,
  `sqlserver.transaction_log.growth.count`) — upstream
  [#51384](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51384), part of
  the same PR as the `database.name` attribution fix above. Ported in an earlier cycle.
- `receiver/nrsqlserver`'s `sqlserver.session.duration` already reports whole seconds since login via
  `DATEDIFF(SECOND, s.login_time, GETDATE())` (upstream
  [#51419](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51419)), not the
  millisecond `total_elapsed_time` value that overflowed after ~25 days.

`receiver/sqlserver`'s rename to `sql_server` (upstream, kept as a deprecated alias) is a
base-receiver-only naming-convention change and does not apply to this fork's own `nrsqlserver`
naming. No other breaking or bug-fix change in upstream v0.163.0 applies to these receivers beyond
what's listed above.

## v0.162.1

Patch release — no new upstream contrib version this cycle. `receiver/nroracledb` and
`receiver/nrsqlserver` have fixes below; `receiver/nrpostgresql` and `receiver/nrmysql` are
re-tagged at this version with no functional change, to keep every `nr`-prefixed receiver on the
same version.

### 🛑 Breaking changes 🛑

- `receiver/nroracledb` (upstream [#50230](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/50230)):
  `db.query.text` is now produced using the obfuscator's `ObfuscateAndNormalize` mode directly,
  instead of `obfuscate_only` plus a separate pass that manually anonymized collected comments.
  Comments and formatting (whitespace, line breaks) are now stripped from the text in addition to
  literals, so the same Oracle `sql_id` no longer yields different `query_text`/
  `db.query.text.normalized.hash` values purely from formatting differences — but the text format
  itself changes for every query. `KeepIdentifierQuotation` is also enabled, so a quoted identifier
  such as `"a b"` is no longer collapsed into the unquoted `a b`. Ported.

- `receiver/nroracledb`: `oracledb.sga.usage` changed from a non-monotonic cumulative sum to a gauge.
  Values are unchanged; only the metric type/aggregation temporality changes.

- `receiver/nroracledb`: upgraded `github.com/DataDog/datadog-agent/pkg/obfuscate` to v0.83.2.

### 🧰 Bug fixes 🧰

- `receiver/nroracledb`: the `V$SYSSTAT` and `V$SYSMETRIC` queries now also run when only a metric
  added in a previous cycle (e.g. the JVM/OS/session/lock/recovery `v$sysstat` metrics, or the
  `*.rate` `v$sysmetric` metrics) is enabled on its own. Previously the shared "is anything enabled"
  check for each query had not been updated when those metrics were ported, so enabling only one of
  them silently collected nothing.

- `receiver/nroracledb`: `oracle.db.pdb` now falls back to the connected PDB name when a row's
  `PDB_NAME` column is empty but the connection is to a specific PDB (e.g. direct-PDB connections such
  as on AWS RDS Oracle), instead of leaving the attribute blank.

- `receiver/nroracledb`: errors fetching execution-plan data for `db.server.top_query` are now
  surfaced as scrape errors instead of being silently discarded.

- `receiver/nrsqlserver`: fixed `sqlserver.session.duration` to prevent query failure
  caused by overflow when session `login_time` is a sentinel value like `1900-01-01`.

## v0.162.0

Synced with upstream contrib v0.162.0.

### 🛑 Breaking changes 🛑

- `receiver/nrsqlserver`: `collect_full_query_text` and `allowed_comment_keys` moved from the top
  level of the config into `top_query_collection` and `query_sample_collection`, so the two events
  are configured independently. A config that still sets either key at the top level now fails at
  startup with an unknown-key error instead of silently dropping the attributes.

- `receiver/nrsqlserver`: removed the `sqlserver.database.page_file.size` metric (disabled by
  default) and its `page_file.state` attribute.

- `receiver/nrsqlserver`: `sqlserver.session.duration` on `db.server.query_sample` now measures
  seconds since the session logged in, instead of the elapsed time of the session's active request,
  matching `nroracledb`. Values for idle or long-lived sessions will be much larger.

- `receiver/nrmysql`: three event attributes are renamed to match upstream `receiver/mysql`:
  `mysql.session.client_name` → `mysql.client.name` on `db.server.query_sample`, and
  `mysql.events_statements_summary_by_digest.sum_rows_examined` / `.sum_rows_sent` → `.examined_rows`
  / `.returned_rows` on `db.server.top_query`. Values are unchanged.

- `receiver/nrpostgresql`: `receiver.nrpostgresql.useOTelSemconv` is now Beta and **enabled by
  default** (was Alpha, disabled). Resource attributes emitted by default switch from the legacy
  per-entity model (`postgresql.database.name`, `.table.name`, `.index.name`, `.schema.name`, one
  resource per database/table/index) to a single per-server resource with `server.address`,
  `server.port`, and a UUID v5 `service.instance.id`, aligning with OpenTelemetry semantic
  conventions. To keep the legacy shape, disable the gate explicitly:
  `--feature-gates=-receiver.nrpostgresql.useOTelSemconv`.

- `receiver/nrpostgresql`: the `db.server.query_sample` log event's `postgresql.backend_start` and
  `postgresql.session_duration` attributes are renamed to `postgresql.backend.connection.start` and
  `postgresql.session.duration`, matching this receiver's existing dotted-namespace attribute
  convention (e.g. `postgresql.blocking.start_time`).

- `receiver/nrsqlserver`, `receiver/nroracledb`, `receiver/nrpostgresql`, `receiver/nrmysql`: the SQL
  normalizer now matches New Relic APM's, so `db.query.text.normalized.hash` can change for the same
  statement. `TRUE`/`FALSE`/`NULL` keyword literals, hex literals and PostgreSQL `EXTRACT` field
  names are now replaced with `?`; MySQL `@@` system variables are no longer treated as bind
  parameters; and invisible Unicode format characters are stripped. Anything keyed on the hash
  (dashboards, joins with APM data) sees new values for affected statements.

- `receiver/nroracledb` (upstream [#45270](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/45270)):
  units on 39 metrics moved to singular form, e.g. `{gets}` → `{get}`, `{sessions}` → `{session}`,
  `{parses}/s` → `{parse}/s`. Values are unchanged. Ported.

- `receiver/nroracledb` (upstream [#50882](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50882), [#50951](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50951)):
  `oracledb.plan.first_load` and `oracledb.plan.last_load` on `db.server.top_query` are now ISO 8601
  UTC timestamps (`2026-09-29T10:15:00Z`) instead of Oracle's native `YYYY-MM-DD/HH:MM:SS` in the
  server's local timezone, on both CDB-root and non-CDB connections. Ported.

- `receiver/nroracledb` (upstream [#50724](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50724)):
  when the configured target has no parseable port, `service.instance.id` now resolves to
  `host:1521/service` instead of `unknown:1521/service`, which changes the resource identity for
  those configs. Targets with no parseable host at all (e.g. TNS descriptors) are unchanged. Ported.

- `receiver/nrsqlserver` (upstream [#50384](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50384)):
  `server.address` and `server.port` removed from `db.server.top_query` log record attributes, kept
  as resource attributes enabled by default, and the `receiver.sqlserver.RemoveServerResourceAttribute`
  feature gate removed. **Already matched — no fork change was needed**; the fork never carried
  those log attributes or the gate. Its stale README section for the gate was removed.

No other breaking change in upstream v0.161.0 or v0.162.0 applies to these receivers. The two `all`
entries — removal of the deprecated mezmo exporter (#49953) and of the wavefront receiver (#51397) —
concern components these receivers do not use.

### 🚩 New components 🚩

- `receiver/nrsqlserver`, `receiver/nroracledb`, `receiver/nrpostgresql`, `receiver/nrmysql`: new
  `db.server.query_plan` event that reports the execution plan on a record of its own, so it can be
  filtered, routed or dropped independently of the query statistics. Disabled by default; while it is
  disabled nothing changes. Enabling it moves the plan off `db.server.top_query` (and, for `nrmysql`,
  `db.server.query_sample`, which keeps `mysql.query_plan.hash` as the join key; `nrmysql` also adds
  the `mysql.query_plan.source` attribute). It needs `db.server.top_query` enabled (`nrmysql`: top
  query or query sample): `nroracledb`, `nrpostgresql` and `nrmysql` reject a config that enables it
  alone, and `nrsqlserver` accepts it but collects nothing. From upstream (#50629, #51065, #51301,
  #51281).

- `receiver/nrsqlserver`, `receiver/nroracledb`: new `db.server.top_procedure` event reporting
  per-interval deltas of stored-procedure statistics, ranked by elapsed time. Disabled by default;
  configured through the new `top_procedure_collection` block (`max_procedure_sample_count`,
  `top_procedure_count`, `collection_interval`). From upstream (#50799, #50796).

- `receiver/nrmysql`: 3 opt-in InnoDB redo-log metrics — `mysql.innodb.redo_log.lsn.current`,
  `mysql.innodb.redo_log.lsn.checkpoint` and `mysql.innodb.redo_log.checkpoint.age` (#50650).

- `receiver/nrmysql`: 3 opt-in KPI metrics — `mysql.server.healthy`, `mysql.session.active.count` and
  `mysql.query.execution.time` (#50726).

- `receiver/nroracledb`: system and resource-limit metrics are now also collected when connected
  directly to a PDB, such as on AWS RDS Oracle (#50147).

### 🧰 Bug fixes 🧰

- `receiver/nroracledb`: `db.server.top_query` and `db.server.top_procedure` no longer run before
  their configured collection interval has elapsed (#50888).

- `receiver/nroracledb`: on CDB-root connections, dictionary joins are qualified by `CON_ID`, so
  procedure names and blocked-object owner/name are attributed to the correct PDB and procedure
  execution counts are no longer merged across PDBs. Uses `CDB_PROCEDURES`/`CDB_OBJECTS` when those
  grants are present and falls back otherwise (#50797).

- `receiver/nrmysql`: a connection lost part-way through a scrape is now reported as an error,
  instead of returning partial results that looked like a successful collection (#51125).

- `receiver/nrpostgresql`: fixed wrong top-query counter deltas and top-N ranking caused by an
  undersized counter cache (#51066), and by cache entries shared across databases and roles that ran
  the same query ID (#51067). Cache entries are keyed on the role OID (`userid`) rather than its name,
  so a dropped and re-created role no longer collides.

- `receiver/nrpostgresql`: query plans are now collected for top queries that use `EXTRACT(field
  FROM ...)` or a typed literal such as `interval '1 day'`, instead of failing EXPLAIN (#50670).

- `receiver/nrpostgresql`: `postgresql.table.size` now reports a table's total disk usage, including
  its indexes and TOAST storage, instead of only the main data heap. Adopted from upstream
  `receiver/postgresql` (#50918).

### 💡 Enhancements 💡

- `receiver/nroracledb`, `receiver/nrmysql`: `server.address` and `server.port` resource attributes,
  **enabled by default** (#50724, #50967).

- `receiver/nrsqlserver`, `receiver/nroracledb`, `receiver/nrpostgresql`, `receiver/nrmysql`: when
  the receiver connects over loopback (e.g. `localhost`, `127.0.0.1`), `server.address` reports the
  host name of the machine running the collector instead of `localhost`, matching how
  `service.instance.id` already resolves (#49885, #50724, #50889, #50967).

- `receiver/nrpostgresql`: `server.address` and `server.port` are emitted in both resource models,
  regardless of `receiver.nrpostgresql.useOTelSemconv` (#50889).

- `receiver/nrsqlserver`, `receiver/nrpostgresql`: `db.system.version` resource attribute, disabled
  by default (#51194, #51288).

- `receiver/nrsqlserver`: `sqlserver.db.edition` resource attribute, disabled by default.

- `receiver/nroracledb`: `oracle.db.edition` resource attribute, disabled by default (#51292).

- `receiver/nroracledb`: `db.system.name` attribute on `db.server.session.wait_sample` (#51065).

- `receiver/nrpostgresql`: `postgresql.userid` attribute (role OID) on `db.server.top_query` and
  `db.server.query_plan`; stays set even after the role is dropped (#51331).

- `receiver/nrpostgresql`: added a `connect_database` config option controlling which database the
  receiver connects to for cluster-wide queries (discovery, `pg_stat_statements`, bgwriter/WAL/
  replication stats, query samples, top query). Defaults to `postgres`, so existing configs are
  unaffected. Independent of `databases` — useful when `pg_stat_statements` is installed in a
  database other than `postgres`, or when connecting through a dedicated monitoring-only database.
  Adopted from upstream `receiver/postgresql` (#50921).

## v0.160.0

Synced with upstream contrib v0.160.0.

### 🛑 Breaking changes 🛑

- `receiver/nroracledb`: `oracledb.plan_hash_value` is now the raw Oracle numeric value instead of a
  hex-encoded string — e.g. `3123456789` where it previously emitted `33313233343536373839`. Anything
  decoding the hex form must be updated. Adopted from upstream `receiver/oracledb` (#50307).

- `receiver/nrpostgresql`: the `relation` attribute on `postgresql.database.locks` is now the relation
  NAME (e.g. `orders`) rather than the relation OID, and is an empty string rather than null when the
  lock target is not a relation. The metric also now reports locks that belong to no single database —
  transaction-ID locks and other non-relation targets — which were previously dropped entirely, so
  counts can rise and new series carrying an empty `relation` can appear. Adopted from upstream
  `receiver/postgresql` (#50008).

- `receiver/nrpostgresql`: `exclude_databases` now also filters the `db.server.query_sample` and
  `db.server.top_query` collectors. Those two previously ignored it, so excluded databases still
  produced samples and top queries; they no longer do. Adopted from upstream `receiver/postgresql`
  (#50056).

- `receiver/nrsqlserver`: `service.instance.id` now uses `host\instance` when the connection is
  configured through `datasource` with a named instance, instead of collapsing every instance on a
  host to `host:port`. Deployments monitoring named instances will see the resource identity change.
  Adopted from upstream `receiver/sqlserver` (#50535).

- `receiver/nrsqlserver`: `sqlserver.lock.timeout.rate`'s unit changed from `{timeouts}/s` to
  `{timeout}/s`, and its description from "Total number of lock timeouts." to "Number of lock timeouts
  per second." The emitted value was already per-second — only the unit string and description were
  wrong. Now matches `sqlserverreceiver`.

- `all`: minimum Go version raised to 1.26 (upstream #50394). **Already matched — no fork change was
  needed**; every `nr`-prefixed module declares `go 1.26.0`.

No other breaking change in upstream v0.159.0 or v0.160.0 applies to these receivers: neither release
carried a breaking entry scoped to `receiver/sqlserver`, `receiver/oracledb`, `receiver/postgresql`
or `receiver/mysql`.

### 🚩 New components 🚩

- `receiver/nroracledb`: 5 opt-in ASM metrics — `oracledb.asm.disk.errors` and
  `oracledb.asm.disk_group.{capacity,free,offline_disks,usable_free}` — with the
  `oracledb.asm.disk.name` / `oracledb.asm.disk_group.name` attributes. Both underlying queries
  return zero rows rather than erroring on instances that do not use ASM. Requires
  `GRANT SELECT ON V_$ASM_DISKGROUP_STAT` and `V_$ASM_DISK_STAT`. From upstream (#50489).

- `receiver/nrmysql`: 3 opt-in InnoDB row-lock wait metrics —
  `mysql.innodb.row_lock.wait.count` and `mysql.innodb.row_lock.wait.duration.{avg,max}` (#50172).

- `receiver/nrmysql`: 4 opt-in MyISAM key-cache metrics —
  `mysql.myisam.key_cache.{block.unused,block.used.max,disk.operation,request}` — with the
  `mysql.myisam.key_cache.operation.type` (read/write) attribute (#50247).

- `receiver/nrmysql`: 3 opt-in InnoDB transaction metrics — `mysql.innodb.history_list.length`,
  `mysql.innodb.transaction.active.count` and `mysql.innodb.transaction.active.duration.max`. The
  query that feeds them is skipped entirely when all three are disabled (#50380).

- `receiver/nrmysql`: `db_auth` configuration for AWS IAM authentication against RDS/Aurora MySQL,
  via a `dbauth` provider extension. Mutually exclusive with `password` and requires TLS
  (`tls.insecure: false`). Brings `nrmysql` in line with `nrpostgresql`, which already had it (#50411).

### 🧰 Bug fixes 🧰

- `receiver/nrmysql`: `mysql.commands` now also reports the `alter_table`, `create_index`,
  `create_table` and `optimize` command types. Only 6 of upstream's 10 `Com_*` counters were being
  emitted, so those four command counts were silently missing.

- `receiver/nrsqlserver`: `db.server.query_sample` no longer drops sessions whose SQL text is
  unavailable — including sessions blocked on schema locks. The query now falls back to
  `sys.dm_exec_input_buffer` instead of inner-joining `sys.dm_exec_sql_text`. Adopted from upstream
  (#49984).

- `receiver/nrpostgresql`: top-query collection no longer panics on a type assertion when
  `pg_stat_statements` still holds rows for a dropped database. Adopted from upstream (#49820).

- `receiver/nrmysql`: Disabling every metric fed by the table stats, statement events, table
  lock-wait, replica status, InnoDB, table io_waits, or index io_waits query groups now also
  skips the underlying query, instead of still running it and discarding the result.

- `receiver/nrpostgresql`: Disabling a per-table or per-index metric now also skips the query
  that fed it, instead of still running the query and discarding the result.

### 💡 Enhancements 💡

- `receiver/nrpostgresql`: `postgresql.table.count` alone now uses a cheap `COUNT(*)` instead of
  the full per-table query.

- `receiver/nroracledb`: added the `service.name` and `service.namespace` resource attributes, both
  disabled by default, matching the other `nr`-prefixed receivers and `oracledbreceiver`. When
  enabled, `service.name` defaults to `unknown_service:oracle`.

## v0.158.3

### 🧰 Bug fixes 🧰

- `receiver/nrsqlserver`: Skip emitting `db.server.query_sample`/`db.server.top_query` rows whose
  query text is empty, instead of emitting an empty-text record.

- `receiver/nrpostgresql`: `postgresql.backend_start` was emitted in the session's local timezone
  instead of UTC, making it non-comparable to `postgresql.blocking.start_time` (which is UTC). Both
  are now UTC.

- `receiver/nrmysql`: `mysql.events_waits_current.timer_wait` could report implausible values
  (millions of seconds) for the `redo_log_flush` wait event on Aurora MySQL. Readings above a sanity
  ceiling are now discarded instead of emitted as-is.

### 💡 Enhancements 💡

- `receiver/nrsqlserver`: `server.address` and `server.port` are now emitted by default.

## v0.158.0

### 🛑 Breaking changes 🛑

- `receiver/nroracledb` (upstream [#48643](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/48643)):
  `oracle.db.pdb` moved from a resource attribute to an opt-in data-point attribute. Already defined
  as a data-point attribute in the fork's `metadata.yaml` — no fork change was required.

- `receiver/nrpostgresql` (upstream [#49206](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/49206)):
  `postgresql.database.locks` is now collected per configured database via a dedicated
  `getSharedRelationLocks` query for shared catalogs plus a database-scoped `getDatabaseLocks`
  query, and the lock count switched from `COUNT(pid)` to `COUNT(*)` so locks held by prepared
  transactions (NULL `pid`) are counted. Also adds an opt-in `db.namespace` attribute. Ported.

### 🚩 New components 🚩

- `receiver/nrpostgresql`: First tagged release. Forked from upstream `receiver/postgresql`; adds
  `db_auth` credential provider support (e.g. AWS IAM), EXPLAIN-via-`SECURITY DEFINER`-function
  support with per-database probe caching, pgvector similarity-search metrics, NR correlation
  attribute extraction from SQL comments, and the `postgresql.query.execution.time` metric.

- `receiver/nrmysql`: First tagged release. Forked from upstream `receiver/mysql`; adds NR
  correlation attribute extraction and redaction on `db.query.text`, blocking-session detection and
  client program name on `db.server.query_sample`, `explain_mode` for EXPLAIN-via-definer-procedure,
  and rows examined/sent on `db.server.top_query`.

## v0.157.1

### 🛑 Breaking changes 🛑

- `receiver/nrsqlserver`: Removed `sqlserver.memory.target` and `sqlserver.kill_connection.error.rate`,
  duplicates of `sqlserver.memory.area{memory.pool="target"}` and
  `sqlserver.error.rate{sqlserver.error.category="kill_connection"}` respectively. Users with either
  metric `enabled: true` should switch to the equivalent above; the data was already being collected
  under the other name.

- `receiver/nrsqlserver` (upstream [#49453](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/49453)):
  Metric units were fixed to comply with the UCUM specification. Already matched upstream's corrected
  values — no fork change was required.

- `receiver/nrsqlserver` (upstream [#48927](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/48927)):
  `sqlserver.lock.timeout.rate` now requires a `sqlserver.lock.timeout.type` attribute (`all`,
  `nonzero`) and emits one data point per type instead of one aggregate value. Already emitted both
  data points — no fork change was required.

- `receiver/nroracledb` (upstream [#49329](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/49329)):
  SQL query plan details are now retrieved from `V$SQL_PLAN_STATISTICS_ALL` instead of `V$SQL_PLAN`.
  Requires the collector's database user to have access to `V$SQL_PLAN_STATISTICS_ALL`; deployments
  that only grant access to `V$SQL_PLAN` may see query plan collection failures until the appropriate
  privilege is granted. Already used `V$SQL_PLAN_STATISTICS_ALL` — no fork change was required.

### 🚩 New components 🚩

- `receiver/nrsqlserver`: Added opt-in host-level metrics for CPU, memory, and disk I/O as observed by SQL Server
  (`sqlserver.cpu.utilization`, `sqlserver.host.memory.limit`, `sqlserver.host.memory.usage`, `sqlserver.disk.io`,
  `sqlserver.disk.operations`), ported from upstream `receiver/sqlserver` ([#49862](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/49862)).

- `receiver/nroracledb`: Query-sample collection now uses a two-pass approach — session data is collected first,
  then SQL text/plan/child-address are fetched in a single batched lookup keyed by the SQL IDs seen in that pass
  (batched in groups of 1000 to stay under Oracle's `IN`-list limit) — avoiding a full V$SQL cursor-cache scan.
  Ported from upstream `receiver/oracledb` ([#49875](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/49875)).
