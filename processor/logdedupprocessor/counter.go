// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package logdedupprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/logdedupprocessor"

import (
	"context"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/xpdata/xhash"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/logdedupprocessor/internal/metadata"
)

// Attribute names added to each emitted log record.
const (
	firstObservedTSAttr = "first_observed_timestamp"
	lastObservedTSAttr  = "last_observed_timestamp"
	firstEventTSAttr    = "first_event_timestamp"
	lastEventTSAttr     = "last_event_timestamp"

	numAddedAttributesAggregated = 5 // log_count, first_observed_timestamp, last_observed_timestamp, first_event_timestamp, last_event_timestamp
	numAddedAttributesPreserved  = 4 // log_count, first_observed_timestamp, last_observed_timestamp, last_event_timestamp
)

// timeNow can be reassigned for testing
var timeNow = time.Now

// logAggregator tracks the number of times a specific logRecord has been seen.
type logAggregator struct {
	resources         map[uint64]*resourceAggregator
	logCountAttribute string
	timezone          *time.Location
	telemetryBuilder  *metadata.TelemetryBuilder
	dedupFields       []string
	timestampMode     TimestampMode
}

// newLogAggregator creates a new LogCounter.
func newLogAggregator(logCountAttribute string, timezone *time.Location, telemetryBuilder *metadata.TelemetryBuilder, dedupFields []string, timestampMode TimestampMode) *logAggregator {
	return &logAggregator{
		resources:         make(map[uint64]*resourceAggregator),
		logCountAttribute: logCountAttribute,
		timezone:          timezone,
		telemetryBuilder:  telemetryBuilder,
		dedupFields:       dedupFields,
		timestampMode:     timestampMode,
	}
}

// Export exports the counter as a Logs
func (l *logAggregator) Export(ctx context.Context) plog.Logs {
	logs := plog.NewLogs()

	for _, resourceAggregator := range l.resources {
		rl := logs.ResourceLogs().AppendEmpty()
		resourceAggregator.resource.CopyTo(rl.Resource())

		for _, scopeAggregator := range resourceAggregator.scopeCounters {
			sl := rl.ScopeLogs().AppendEmpty()
			scopeAggregator.scope.CopyTo(sl.Scope())

			for _, logAggregator := range scopeAggregator.logCounters {
				// Record aggregated logs records
				l.telemetryBuilder.DedupProcessorAggregatedLogs.Record(ctx, logAggregator.count)

				lr := sl.LogRecords().AppendEmpty()
				logAggregator.logRecord.CopyTo(lr)

				// Set ObservedTimestamp to when the first record in this window was observed by the processor.
				lr.SetObservedTimestamp(pcommon.NewTimestampFromTime(logAggregator.firstObservedTimestamp))

				// Capture the original event timestamp from the first record. It may be unset (zero).
				firstEventTimestamp := lr.Timestamp()

				// In aggregated mode (the default), overwrite the event Timestamp with the batch export time
				// and include first_event_timestamp. In preserved mode, the original event Timestamp is
				// retained and first_event_timestamp is omitted as it is redundant. If the first record has
				// no Timestamp, preserved mode falls back to the export time.
				numAttrs := numAddedAttributesPreserved
				if l.timestampMode != TimestampModePreserved {
					lr.SetTimestamp(pcommon.NewTimestampFromTime(timeNow()))
					numAttrs = numAddedAttributesAggregated
				} else if firstEventTimestamp == 0 {
					lr.SetTimestamp(pcommon.NewTimestampFromTime(timeNow()))
				}

				// Add attributes for log count, first/last observed timestamps, and first/last event timestamps
				lr.Attributes().EnsureCapacity(lr.Attributes().Len() + numAttrs)
				lr.Attributes().PutInt(l.logCountAttribute, logAggregator.count)
				firstTimestampStr := logAggregator.firstObservedTimestamp.In(l.timezone).Format(time.RFC3339)
				lr.Attributes().PutStr(firstObservedTSAttr, firstTimestampStr)
				lastTimestampStr := logAggregator.lastObservedTimestamp.In(l.timezone).Format(time.RFC3339)
				lr.Attributes().PutStr(lastObservedTSAttr, lastTimestampStr)

				// Event timestamp attributes are omitted when the source Timestamp is unset.
				if l.timestampMode != TimestampModePreserved && firstEventTimestamp != 0 {
					firstEventTimestampStr := firstEventTimestamp.AsTime().In(l.timezone).Format(time.RFC3339)
					lr.Attributes().PutStr(firstEventTSAttr, firstEventTimestampStr)
				}
				if logAggregator.lastEventTimestamp != 0 {
					lastEventTimestampStr := logAggregator.lastEventTimestamp.AsTime().In(l.timezone).Format(time.RFC3339)
					lr.Attributes().PutStr(lastEventTSAttr, lastEventTimestampStr)
				}
			}
		}
	}

	return logs
}

// Add adds the logRecord to the resource aggregator that is identified by the resource attributes
func (l *logAggregator) Add(resource pcommon.Resource, scope pcommon.InstrumentationScope, logRecord plog.LogRecord) {
	key := getResourceKey(resource)
	resourceAggregator, ok := l.resources[key]
	if !ok {
		resourceAggregator = newResourceAggregator(resource, l.dedupFields)
		l.resources[key] = resourceAggregator
	}
	resourceAggregator.Add(scope, logRecord)
}

// Reset resets the counter.
func (l *logAggregator) Reset() {
	l.resources = make(map[uint64]*resourceAggregator)
}

// resourceAggregator dimensions the counter by resource.
type resourceAggregator struct {
	resource      pcommon.Resource
	scopeCounters map[uint64]*scopeAggregator
	dedupFields   []string
}

// newResourceAggregator creates a new ResourceCounter.
func newResourceAggregator(resource pcommon.Resource, dedupFields []string) *resourceAggregator {
	cloneResource := pcommon.NewResource()
	resource.CopyTo(cloneResource)
	return &resourceAggregator{
		resource:      cloneResource,
		scopeCounters: make(map[uint64]*scopeAggregator),
		dedupFields:   dedupFields,
	}
}

// Add increments the counter that the logRecord matches.
func (r *resourceAggregator) Add(scope pcommon.InstrumentationScope, logRecord plog.LogRecord) {
	key := getScopeKey(scope)
	scopeAggregator, ok := r.scopeCounters[key]
	if !ok {
		scopeAggregator = newScopeAggregator(scope, r.dedupFields)
		r.scopeCounters[key] = scopeAggregator
	}
	scopeAggregator.Add(logRecord)
}

// scopeAggregator dimensions the counter by scope.
type scopeAggregator struct {
	scope       pcommon.InstrumentationScope
	logCounters map[uint64]*logCounter
	dedupFields []string
}

// newScopeAggregator creates a new ScopeCounter.
func newScopeAggregator(scope pcommon.InstrumentationScope, dedupFields []string) *scopeAggregator {
	cloneScope := pcommon.NewInstrumentationScope()
	scope.CopyTo(cloneScope)
	return &scopeAggregator{
		scope:       cloneScope,
		logCounters: make(map[uint64]*logCounter),
		dedupFields: dedupFields,
	}
}

// Add increments the counter that the logRecord matches.
func (s *scopeAggregator) Add(logRecord plog.LogRecord) {
	key := getLogKey(logRecord, s.dedupFields)
	lc, ok := s.logCounters[key]
	if !ok {
		lc = newLogCounter(logRecord)
		s.logCounters[key] = lc
	} else {
		lc.lastEventTimestamp = logRecord.Timestamp()
	}
	lc.Increment()
}

// logCounter is a counter for a log record.
type logCounter struct {
	logRecord              plog.LogRecord
	firstObservedTimestamp time.Time
	lastObservedTimestamp  time.Time
	lastEventTimestamp     pcommon.Timestamp
	count                  int64
}

// newLogCounter creates a new AttributeCounter.
func newLogCounter(logRecord plog.LogRecord) *logCounter {
	// Since we always remove the logRecord if we got to this point, we can move it instead of copying.
	movedLogRecord := plog.NewLogRecord()
	logRecord.MoveTo(movedLogRecord)
	return &logCounter{
		logRecord:              movedLogRecord,
		count:                  0,
		firstObservedTimestamp: timeNow().UTC(),
		lastObservedTimestamp:  timeNow().UTC(),
		lastEventTimestamp:     movedLogRecord.Timestamp(),
	}
}

// Increment increments the counter.
func (a *logCounter) Increment() {
	a.lastObservedTimestamp = timeNow().UTC()
	a.count++
}

// getResourceKey creates a unique hash for the resource to use as a map key
func getResourceKey(resource pcommon.Resource) uint64 {
	return xhash.Hash64(
		xhash.WithMap(resource.Attributes()),
	)
}

// getScopeKey creates a unique hash for the scope to use as a map key
func getScopeKey(scope pcommon.InstrumentationScope) uint64 {
	return xhash.Hash64(
		xhash.WithMap(scope.Attributes()),
		xhash.WithString(scope.Name()),
		xhash.WithString(scope.Version()),
	)
}

// getLogKey creates a unique hash for the log record to use as a map key.
// If dedupFields is non-empty, it is used to determine the fields whose values are hashed.
// If no dedupFields are found in the log record, all fields are hashed.
func getLogKey(logRecord plog.LogRecord, dedupFields []string) uint64 {
	if len(dedupFields) > 0 {
		opts := make([]xhash.HashOption, 0, len(dedupFields))
		found := false

		for _, field := range dedupFields {
			parts := splitField(field)
			if m, ok := getMap(logRecord, parts[0]); ok {
				if value, ok := getKeyValue(m, parts[1:]); ok {
					opts = append(opts, xhash.WithString(value.AsString()))
					found = true
					continue
				}
			}
			// Keep each field's position so one value under different fields hashes differently.
			opts = append(opts, xhash.WithValue(pcommon.NewValueEmpty()))
		}

		if found {
			return xhash.Hash64(opts...)
		}
	}

	return xhash.Hash64(
		xhash.WithMap(logRecord.Attributes()),
		xhash.WithValue(logRecord.Body()),
		xhash.WithString(logRecord.SeverityNumber().String()),
		xhash.WithString(logRecord.SeverityText()),
	)
}

func getMap(logRecord plog.LogRecord, leadingPart string) (pcommon.Map, bool) {
	switch leadingPart {
	case bodyField:
		if logRecord.Body().Type() == pcommon.ValueTypeMap {
			return logRecord.Body().Map(), true
		}
	case attributeField:
		return logRecord.Attributes(), true
	}

	var m pcommon.Map
	return m, false
}

func getKeyValue(valueMap pcommon.Map, keyParts []string) (pcommon.Value, bool) {
	nextKeyPart, remainingParts := keyParts[0], keyParts[1:]

	// Look for the value associated with the next key part.
	// If we don't find it then return
	value, ok := valueMap.Get(nextKeyPart)
	if !ok {
		return pcommon.NewValueEmpty(), false
	}

	// No more key parts that means we have found the value
	if len(remainingParts) == 0 {
		return valueMap.Get(nextKeyPart)
	}

	// If the value is a map then recurse through with the remaining parts
	if value.Type() == pcommon.ValueTypeMap {
		return getKeyValue(value.Map(), remainingParts)
	}

	return pcommon.NewValueEmpty(), false
}
