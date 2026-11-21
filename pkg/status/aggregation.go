// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package status // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/status"

import (
	"errors"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/pdata/pcommon"
)

// statusEvent contains a status and timestamp, and can contain an error. Note:
// this is duplicated from core because we need to be able to "rewrite" the
// timestamps of some events during aggregation.
type statusEvent struct {
	status     componentstatus.Status
	err        error
	timestamp  time.Time
	attributes pcommon.Map
}

var _ Event = (*statusEvent)(nil)

// Status returns the Status (enum) associated with the StatusEvent
func (ev *statusEvent) Status() componentstatus.Status {
	return ev.status
}

// Err returns the error associated with the StatusEvent.
func (ev *statusEvent) Err() error {
	return ev.err
}

// Timestamp returns the timestamp associated with the StatusEvent
func (ev *statusEvent) Timestamp() time.Time {
	return ev.timestamp
}

func (ev *statusEvent) Attributes() pcommon.Map {
	return ev.attributes
}

type ErrorPriority int

const (
	PriorityPermanent ErrorPriority = iota
	PriorityRecoverable
)

type aggregationFunc func(*AggregateStatus) Event

var errAllExportersStopped = errors.New("pipeline has no running exporters")

// The purpose of aggregation is to ensure that the most relevant status bubbles
// upwards in the aggregate status. This aggregation func prioritizes lifecycle
// events (including FatalError) over PermanentError and RecoverableError
// events. The priority argument determines the priority of PermanentError
// events vs RecoverableError events. Lifecycle events will have the timestamp
// of the most recent event and error events will have the timestamp of the
// first occurrence. We use the first occurrence of an error event as this marks
// the beginning of a possible failure. This is important for two reasons:
// recovery duration and causality. We expect a RecoverableError to recover
// before the RecoveryDuration elapses. We need to use the earliest timestamp so
// that a later RecoverableError does not shadow an earlier event in the
// aggregate status. Additionally, this makes sense in the case where a
// RecoverableError in one component cascades to other components; the earliest
// error event is likely to be correlated with the cause. For non-error stauses
// we use the latest event as it represents the last time a successful status was
// reported.
func newAggregationFunc(priority ErrorPriority) aggregationFunc {
	return newScopedAggregationFunc(priority, false)
}

func newPipelineAggregationFunc(priority ErrorPriority) aggregationFunc {
	return newScopedAggregationFunc(priority, true)
}

func newScopedAggregationFunc(priority ErrorPriority, isPipeline bool) aggregationFunc {
	statusFunc := func(st *AggregateStatus) componentstatus.Status {
		seen := make(map[componentstatus.Status]struct{})
		// Partial reloads retain stopped receivers and exporters in the status map. Once a receiver
		// is healthy, those stale entries should not affect the status of the remaining pipeline.
		ignoreStopped := isPipeline && hasRunningReceiver(st)
		allExportersStopped := ignoreStopped && hasOnlyStoppedExporters(st)
		for key, cs := range st.ComponentStatusMap {
			if ignoreStopped && (isReceiver(key) || isExporter(key)) && cs.Status() == componentstatus.StatusStopped {
				continue
			}
			seen[cs.Status()] = struct{}{}
		}
		if allExportersStopped {
			seen[componentstatus.StatusPermanentError] = struct{}{}
		}

		// All statuses are the same. Note, this will handle StatusOK and StatusStopped as these two
		// cases require all components be in the same state.
		if len(seen) == 1 {
			for st := range seen {
				return st
			}
		}

		// Handle mixed status cases
		if _, isFatal := seen[componentstatus.StatusFatalError]; isFatal {
			return componentstatus.StatusFatalError
		}

		if _, isStarting := seen[componentstatus.StatusStarting]; isStarting {
			return componentstatus.StatusStarting
		}

		if _, isStopping := seen[componentstatus.StatusStopping]; isStopping {
			return componentstatus.StatusStopping
		}

		if _, isStopped := seen[componentstatus.StatusStopped]; isStopped {
			return componentstatus.StatusStopping
		}

		if priority == PriorityPermanent {
			if _, isPermanent := seen[componentstatus.StatusPermanentError]; isPermanent {
				return componentstatus.StatusPermanentError
			}
			if _, isRecoverable := seen[componentstatus.StatusRecoverableError]; isRecoverable {
				return componentstatus.StatusRecoverableError
			}
		} else {
			if _, isRecoverable := seen[componentstatus.StatusRecoverableError]; isRecoverable {
				return componentstatus.StatusRecoverableError
			}
			if _, isPermanent := seen[componentstatus.StatusPermanentError]; isPermanent {
				return componentstatus.StatusPermanentError
			}
		}

		return componentstatus.StatusNone
	}

	return func(st *AggregateStatus) Event {
		var ev, lastEvent, matchingEvent Event
		status := statusFunc(st)
		isError := componentstatus.StatusIsError(status)

		for _, cs := range st.ComponentStatusMap {
			ev = cs.Event
			if lastEvent == nil || lastEvent.Timestamp().Before(ev.Timestamp()) {
				lastEvent = ev
			}
			if status == ev.Status() {
				switch {
				case matchingEvent == nil:
					matchingEvent = ev
				case isError:
					// Use earliest to mark beginning of a failure
					if ev.Timestamp().Before(matchingEvent.Timestamp()) {
						matchingEvent = ev
					}
				case ev.Timestamp().After(matchingEvent.Timestamp()):
					// Use most recent for last successful status
					matchingEvent = ev
				}
			}
		}

		// the error status will be the first matching event
		if isError {
			if matchingEvent == nil && isPipeline && hasRunningReceiver(st) && hasOnlyStoppedExporters(st) {
				return &statusEvent{
					status:     status,
					err:        errAllExportersStopped,
					timestamp:  lastEvent.Timestamp(),
					attributes: pcommon.NewMap(),
				}
			}
			return matchingEvent
		}

		// the aggregate status matches an existing event
		if lastEvent.Status() == status {
			return lastEvent
		}

		// the aggregate status requires a synthetic event
		return &statusEvent{
			status:     status,
			timestamp:  lastEvent.Timestamp(),
			attributes: pcommon.NewMap(),
		}
	}
}

func hasRunningReceiver(st *AggregateStatus) bool {
	for key, cs := range st.ComponentStatusMap {
		if isReceiver(key) && cs.Status() == componentstatus.StatusOK {
			return true
		}
	}
	return false
}

func isReceiver(componentKey string) bool {
	receiverPrefix := strings.ToLower(component.KindReceiver.String()) + ":"
	return strings.HasPrefix(componentKey, receiverPrefix)
}

func hasOnlyStoppedExporters(st *AggregateStatus) bool {
	foundExporter := false
	for key, cs := range st.ComponentStatusMap {
		if !isExporter(key) {
			continue
		}
		foundExporter = true
		if cs.Status() != componentstatus.StatusStopped {
			return false
		}
	}
	return foundExporter
}

func isExporter(componentKey string) bool {
	exporterPrefix := strings.ToLower(component.KindExporter.String()) + ":"
	return strings.HasPrefix(componentKey, exporterPrefix)
}
