// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver"

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	lru "github.com/hashicorp/golang-lru/v2"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

const (
	// minSQLStandardBodyVersion is the first server version (PostgreSQL 14) that keeps SQL-standard
	// function bodies apart from prosrc.
	minSQLStandardBodyVersion = 140000
	// minFunctionStatsResetVersion is the first server version (PostgreSQL 19) that keeps a reset time
	// per function.
	minFunctionStatsResetVersion = 190000

	procedureCallsCounter     = "calls"
	procedureTotalTimeCounter = "total_time"
	procedureSelfTimeCounter  = "self_time"
)

// procedureDelta is one routine's activity over the collection interval.
type procedureDelta struct {
	database     string
	stat         procedureStat
	calls        int64
	totalSeconds float64
	selfSeconds  float64
}

func (p *postgreSQLScraper) scrapeTopProcedures(ctx context.Context) (plog.Logs, error) {
	var errs errsMux
	collectionTime := time.Now()
	if p.isCollectionDue(collectionTime, p.config.TopProcedureCollection.CollectionInterval) {
		p.collectTopProcedures(ctx, pcommon.NewTimestampFromTime(collectionTime), &errs)
		p.lastExecutionTimestamp = collectionTime
	}

	rb := p.setupLogsResourceBuilder(p.lb.NewResourceBuilder())
	return p.lb.Emit(metadata.WithLogsResource(rb.Emit())), errs.combine()
}

func (p *postgreSQLScraper) collectTopProcedures(ctx context.Context, timestamp pcommon.Timestamp, errs *errsMux) {
	databases, err := p.procedureDatabases(ctx)
	if err != nil {
		errs.addPartial(err)
		return
	}

	if p.procedureStates == nil {
		p.procedureStates = make(map[string]*lru.Cache[string, statementSnapshot])
	}
	clients := make(map[string]client, len(databases))
	defer func() {
		for _, c := range clients {
			_ = c.Close()
		}
	}()

	var deltas []procedureDelta
	sqlStandardBodies := make(map[string]bool, len(databases))
	monitored := make(map[string]struct{}, len(databases))
	for _, database := range databases {
		monitored[database] = struct{}{}
		dbClient, err := p.clientFactory.getClient(ctx, database)
		if err != nil {
			errs.addPartial(fmt.Errorf("failed to connect to database %q for function statistics: %w", database, err))
			continue
		}
		clients[database] = dbClient
		p.ensureDBVersion(ctx, dbClient)

		info, err := dbClient.getProcedureStatsInfo(ctx)
		if err != nil {
			errs.addPartial(fmt.Errorf("failed to read function statistics settings from database %q: %w", database, err))
			continue
		}
		sqlStandardBodies[database] = info.serverVersionNum >= minSQLStandardBodyVersion

		stats, err := dbClient.getTopProcedures(ctx, p.config.TopProcedureCollection.MaxProcedureSampleCount, info.serverVersionNum >= minFunctionStatsResetVersion)
		if err != nil {
			errs.addPartial(fmt.Errorf("failed to read function statistics from database %q: %w", database, err))
			continue
		}
		p.warnUntrackedFunctions(database, info.trackFunctions, len(stats) > 0)
		deltas = append(deltas, p.procedureDeltas(database, stats)...)
	}
	for database := range p.procedureStates {
		if _, ok := monitored[database]; !ok {
			delete(p.procedureStates, database)
		}
	}
	for database := range p.warnedTrackFunctions {
		if _, ok := monitored[database]; !ok {
			delete(p.warnedTrackFunctions, database)
		}
	}

	// Rank across all databases by the time spent in the interval.
	slices.SortStableFunc(deltas, func(a, b procedureDelta) int {
		return cmp.Compare(b.totalSeconds, a.totalSeconds)
	})
	if limit := p.config.TopProcedureCollection.TopProcedureCount; uint64(len(deltas)) > limit {
		deltas = deltas[:limit]
	}

	for i := range deltas {
		d := &deltas[i]
		p.lb.RecordDbServerTopProcedureEvent(
			context.Background(),
			timestamp,
			metadata.AttributeDbSystemNamePostgresql,
			formatNamespace(d.database, d.stat.schema),
			d.stat.name,
			d.stat.id,
			procedureType(d.stat),
			d.stat.arguments,
			d.stat.language,
			d.calls,
			d.totalSeconds,
			d.selfSeconds,
		)
	}

	if p.config.LogsBuilderConfig.Events.DbServerProcedureDefinition.Enabled {
		p.collectProcedureDefinitions(ctx, timestamp, deltas, clients, sqlStandardBodies, errs)
	}
}

// procedureDatabases returns the databases whose routines are reported: the configured databases, or
// every database when none are configured, without the excluded ones.
func (p *postgreSQLScraper) procedureDatabases(ctx context.Context) ([]string, error) {
	databases := p.config.Databases
	if len(databases) == 0 {
		listClient, err := p.clientFactory.getClient(ctx, p.config.ConnectDatabase)
		if err != nil {
			return nil, fmt.Errorf("failed to connect to connect_database %q: %w", p.config.ConnectDatabase, err)
		}
		defer listClient.Close()
		databases, err = listClient.listDatabases(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list databases: %w", err)
		}
	}
	return slices.DeleteFunc(slices.Clone(databases), p.isExcluded), nil
}

// warnUntrackedFunctions warns once per database while it has no function statistics and
// track_functions is none for the receiver's session. The setting can also be enabled for the roles
// that run the routines, so statistics found despite it are still reported.
func (p *postgreSQLScraper) warnUntrackedFunctions(database, trackFunctions string, found bool) {
	if found || trackFunctions != "none" {
		delete(p.warnedTrackFunctions, database)
		return
	}
	if _, warned := p.warnedTrackFunctions[database]; warned {
		return
	}
	if p.warnedTrackFunctions == nil {
		p.warnedTrackFunctions = make(map[string]struct{})
	}
	p.warnedTrackFunctions[database] = struct{}{}
	p.logger.Warn("track_functions is none, so no functions or procedures are reported for this database; set it to pl or all",
		zap.String("database", database))
}

// procedureDeltas computes each routine's activity since it was last read and stores the current
// counters for the next run. A routine seen for the first time only seeds its counters, and idle
// routines are left out. Up to twice max_procedure_sample_count routines are kept per database, so a
// routine missing from a run, such as one not called since a statistics reset, keeps its counters.
//
// A reset shows as the routine's own reset time changing (PostgreSQL 19 and later) or its counters
// dropping. The database's reset time also moves when a single table or function is reset, so it
// can't tell which routines were reset.
func (p *postgreSQLScraper) procedureDeltas(database string, stats []procedureStat) []procedureDelta {
	states, ok := p.procedureStates[database]
	if !ok {
		states, _ = lru.New[string, statementSnapshot](max(1, 2*int(p.config.TopProcedureCollection.MaxProcedureSampleCount)))
		p.procedureStates[database] = states
	}
	var deltas []procedureDelta
	for i := range stats {
		stat := &stats[i]
		if p.isExplainHelper(stat.schema, stat.name) {
			continue
		}
		snapshot := statementSnapshot{
			counters: statementCounters{
				procedureCallsCounter:     float64(stat.calls),
				procedureTotalTimeCounter: stat.totalTime,
				procedureSelfTimeCounter:  stat.selfTime,
			},
			statsReset: stat.statsReset,
		}
		previous, _ := states.Get(stat.id)
		states.Add(stat.id, snapshot)
		delta := statementDelta(previous, snapshot)
		calls := int64(delta[procedureCallsCounter])
		totalTime := delta[procedureTotalTimeCounter]
		if calls == 0 && totalTime == 0 {
			continue
		}
		deltas = append(deltas, procedureDelta{
			database:     database,
			stat:         *stat,
			calls:        calls,
			totalSeconds: totalTime / 1000,
			selfSeconds:  delta[procedureSelfTimeCounter] / 1000,
		})
	}
	return deltas
}

// isExplainHelper reports whether the routine is the receiver's own explain helper. An unqualified
// helper name matches the routine in any schema, as the search_path may resolve it to any of them.
func (p *postgreSQLScraper) isExplainHelper(schema, name string) bool {
	helper := p.config.TopQueryCollection.ExplainFunctionName
	if helper == "" {
		return false
	}
	if helperSchema, helperName, qualified := strings.Cut(helper, "."); qualified {
		return schema == helperSchema && name == helperName
	}
	return name == helper
}

func (p *postgreSQLScraper) collectProcedureDefinitions(ctx context.Context, timestamp pcommon.Timestamp, reported []procedureDelta, clients map[string]client, sqlStandardBodies map[string]bool, errs *errsMux) {
	ids := make(map[string][]string)
	for i := range reported {
		ids[reported[i].database] = append(ids[reported[i].database], reported[i].stat.id)
	}
	definitions := make(map[string]map[string]string, len(ids))
	for database, databaseIDs := range ids {
		bodies, err := clients[database].getProcedureDefinitions(ctx, databaseIDs, sqlStandardBodies[database])
		if err != nil {
			errs.addPartial(fmt.Errorf("failed to read procedure definitions from database %q: %w", database, err))
			continue
		}
		definitions[database] = bodies
	}

	maxLength := int(p.config.TopProcedureCollection.DefinitionMaxLength)
	for i := range reported {
		d := &reported[i]
		body := definitions[d.database][d.stat.id]
		if body == "" {
			continue
		}
		obfuscated, err := obfuscateSQL(body)
		if err != nil {
			// Neither the body nor the error is logged: the error can quote the text it failed on.
			p.logger.Debug("dropping a procedure definition that could not be obfuscated",
				zap.String("database", d.database), zap.String("procedure", d.stat.schema+"."+d.stat.name))
			continue
		}
		p.lb.RecordDbServerProcedureDefinitionEvent(
			context.Background(),
			timestamp,
			metadata.AttributeDbSystemNamePostgresql,
			formatNamespace(d.database, d.stat.schema),
			d.stat.name,
			d.stat.id,
			procedureType(d.stat),
			truncateRunes(obfuscated, maxLength),
		)
	}
}

func procedureType(stat procedureStat) metadata.AttributePostgresqlProcedureType {
	if stat.isProcedure {
		return metadata.AttributePostgresqlProcedureTypeProcedure
	}
	return metadata.AttributePostgresqlProcedureTypeFunction
}

// truncateRunes shortens s to at most maxRunes characters without splitting a multi-byte character.
func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}
