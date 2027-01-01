// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package libhoneyevent // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/libhoneyreceiver/internal/libhoneyevent"

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/vmihailenco/msgpack/v5"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"
	trc "go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/libhoneyreceiver/internal/eventtime"
)

// FieldMapConfig is used to map the fields from the LibhoneyEvent to PData formats
type FieldMapConfig struct {
	Resources  ResourcesConfig  `mapstructure:"resources"`
	Scopes     ScopesConfig     `mapstructure:"scopes"`
	Attributes AttributesConfig `mapstructure:"attributes"`
}

// ResourcesConfig is used to map the fields from the LibhoneyEvent to PData formats
type ResourcesConfig struct {
	ServiceName string `mapstructure:"service_name"`
}

// ScopesConfig is used to map the fields from the LibhoneyEvent to PData formats
type ScopesConfig struct {
	LibraryName    string `mapstructure:"library_name"`
	LibraryVersion string `mapstructure:"library_version"`
}

// AttributesConfig is used to map the fields from the LibhoneyEvent to PData formats
type AttributesConfig struct {
	TraceID        string   `mapstructure:"trace_id"`
	ParentID       string   `mapstructure:"parent_id"`
	SpanID         string   `mapstructure:"span_id"`
	Name           string   `mapstructure:"name"`
	Error          string   `mapstructure:"error"`
	SpanKind       string   `mapstructure:"spankind"`
	DurationFields []string `mapstructure:"durationFields"`
}

// LibhoneyEvent is the event structure from libhoney
type LibhoneyEvent struct {
	Samplerate       int            `json:"samplerate" msgpack:"samplerate"`
	MsgPackTimestamp *time.Time     `msgpack:"time"`
	Time             string         `json:"time"` // should not be trusted. use MsgPackTimestamp
	Data             map[string]any `json:"data" msgpack:"data"`
}

// UnmarshalJSON overrides the unmarshall to make sure the MsgPackTimestamp is set
func (l *LibhoneyEvent) UnmarshalJSON(j []byte) error {
	type _libhoneyEvent LibhoneyEvent
	tstr := eventtime.GetEventTimeDefaultString()
	tzero := time.Time{}
	tmp := _libhoneyEvent{Time: "none", MsgPackTimestamp: &tzero, Samplerate: 1}

	err := json.Unmarshal(j, &tmp)
	if err != nil {
		return err
	}
	if tmp.MsgPackTimestamp == nil || tmp.MsgPackTimestamp.IsZero() {
		if tmp.Time == "none" {
			tmp.Time = tstr
			tnow := time.Now()
			tmp.MsgPackTimestamp = &tnow
		} else {
			propertime := eventtime.GetEventTime(tmp.Time)
			tmp.MsgPackTimestamp = &propertime
		}
	}

	*l = LibhoneyEvent(tmp)
	return nil
}

// UnmarshalMsgpack overrides the unmarshall to make sure the MsgPackTimestamp is set
func (l *LibhoneyEvent) UnmarshalMsgpack(data []byte) error {
	type _libhoneyEvent LibhoneyEvent
	tstr := eventtime.GetEventTimeDefaultString()
	tzero := time.Time{}
	tmp := _libhoneyEvent{Time: "none", MsgPackTimestamp: &tzero, Samplerate: 1}

	// Use a temporary struct to avoid recursion
	type tempEvent struct {
		Samplerate       int            `msgpack:"samplerate"`
		MsgPackTimestamp *time.Time     `msgpack:"time"`
		Time             string         `msgpack:"-"` // Ignore during msgpack unmarshal
		Data             map[string]any `msgpack:"data"`
	}

	var tmpEvent tempEvent
	// First unmarshal into the temp struct
	decoder := msgpack.NewDecoder(bytes.NewReader(data))
	decoder.UseLooseInterfaceDecoding(true)
	err := decoder.Decode(&tmpEvent)
	if err != nil {
		return err
	}

	// Copy fields to our tmp struct
	tmp.Samplerate = tmpEvent.Samplerate
	tmp.MsgPackTimestamp = tmpEvent.MsgPackTimestamp
	tmp.Data = tmpEvent.Data

	// Check if Time field exists in Data and extract it
	if timeStr, ok := tmpEvent.Data["time"].(string); ok {
		tmp.Time = timeStr
	}

	if tmp.MsgPackTimestamp == nil || tmp.MsgPackTimestamp.IsZero() {
		if tmp.Time == "none" {
			tmp.Time = tstr
			tnow := time.Now()
			tmp.MsgPackTimestamp = &tnow
		} else {
			propertime := eventtime.GetEventTime(tmp.Time)
			tmp.MsgPackTimestamp = &propertime
		}
	}

	*l = LibhoneyEvent(tmp)
	return nil
}

// DebugString returns a string representation of the LibhoneyEvent
func (l *LibhoneyEvent) DebugString() string {
	return fmt.Sprintf("%#v", l)
}

// SignalType returns the type of signal this event represents. Only log is implemented for now.
func (l *LibhoneyEvent) SignalType(logger zap.Logger) string {
	if sig, ok := l.Data["meta.signal_type"]; ok {
		switch sig {
		case "trace":
			if atype, ok := l.Data["meta.annotation_type"]; ok {
				switch atype {
				case "span_event":
					return "span_event"
				case "link":
					return "span_link"
				}
				logger.Debug("invalid annotation type", zap.Any("meta.annotation_type", atype))
				return "span"
			}
			return "span"
		case "log":
			return "log"
		default:
			logger.Debug("invalid meta.signal_type", zap.Any("meta.signal_type", sig))
			return "log"
		}
	}
	logger.Debug("missing meta.signal_type and meta.annotation_type")
	return "log"
}

// GetService returns the service name from the event or the dataset name if no service name is found.
func (l *LibhoneyEvent) GetService(fields FieldMapConfig, seen *ServiceHistory, dataset string) (string, error) {
	if serviceName, ok := l.Data[fields.Resources.ServiceName].(string); ok {
		seen.NameCount[serviceName]++
		return serviceName, nil
	}
	return dataset, errors.New("no service.name found in event")
}

// GetScope returns the scope key for the event. If the scope has not been seen before, it creates a new one.
func (l *LibhoneyEvent) GetScope(fields FieldMapConfig, seen *ScopeHistory, serviceName string) (string, error) {
	if scopeLibraryName, ok := l.Data[fields.Scopes.LibraryName].(string); ok {
		scopeKey := serviceName + scopeLibraryName
		if _, ok := seen.Scope[scopeKey]; ok {
			// if we've seen it, we don't expect it to be different right away so we'll just return it.
			return scopeKey, nil
		}
		// otherwise, we need to make a new found scope
		scopeLibraryVersion := "unset"
		if scopeLibVer, ok := l.Data[fields.Scopes.LibraryVersion].(string); ok {
			scopeLibraryVersion = scopeLibVer
		}
		newScope := SimpleScope{
			ServiceName:    serviceName,
			LibraryName:    scopeLibraryName,
			LibraryVersion: scopeLibraryVersion,
			ScopeSpans:     ptrace.NewSpanSlice(),
			ScopeLogs:      plog.NewLogRecordSlice(),
		}
		seen.Scope[scopeKey] = newScope
		return scopeKey, nil
	}
	// Create a per-service default scope instead of using a global default
	defaultScopeKey := serviceName + "-libhoney.receiver"
	if _, ok := seen.Scope[defaultScopeKey]; !ok {
		// Create a default scope for this specific service
		newScope := SimpleScope{
			ServiceName:    serviceName,
			LibraryName:    "libhoney.receiver",
			LibraryVersion: "1.0.0",
			ScopeSpans:     ptrace.NewSpanSlice(),
			ScopeLogs:      plog.NewLogRecordSlice(),
		}
		seen.Scope[defaultScopeKey] = newScope
	}
	return defaultScopeKey, errors.New("library name not found")
}

func spanIDFrom(s string) trc.SpanID {
	hash := fnv.New64a()
	hash.Write([]byte(s))
	n := hash.Sum64()
	sid := trc.SpanID{}
	binary.LittleEndian.PutUint64(sid[:], n)
	return sid
}

func traceIDFrom(s string) trc.TraceID {
	hash := fnv.New64a()
	hash.Write([]byte(s))
	n1 := hash.Sum64()
	hash.Write([]byte(s))
	n2 := hash.Sum64()
	tid := trc.TraceID{}
	binary.LittleEndian.PutUint64(tid[:], n1)
	binary.LittleEndian.PutUint64(tid[8:], n2)
	return tid
}

func generateAnID(length int) []byte {
	token := make([]byte, length)
	_, err := rand.Read(token)
	if err != nil {
		return []byte{}
	}
	return token
}

// SimpleScope is a simple struct to hold the scope data
type SimpleScope struct {
	ServiceName    string
	LibraryName    string
	LibraryVersion string
	ScopeSpans     ptrace.SpanSlice
	ScopeLogs      plog.LogRecordSlice
}

// ScopeHistory is a map of scope keys to the SimpleScope object
type ScopeHistory struct {
	Scope map[string]SimpleScope // key here is service.name+library.name
}

// ServiceHistory is a map of service names to the number of times they've been seen
type ServiceHistory struct {
	NameCount map[string]int
}

// ToPLogRecord converts a LibhoneyEvent to a Pdata LogRecord
func (l *LibhoneyEvent) ToPLogRecord(newLog *plog.LogRecord, alreadyUsedFields *[]string, logger zap.Logger) error {
	// Handle cases where MsgPackTimestamp might be nil (e.g., JSON data from Refinery)
	var timeNs int64
	if l.MsgPackTimestamp != nil {
		timeNs = l.MsgPackTimestamp.UnixNano()
	} else {
		// Parse time from Time field or use current time
		if l.Time != "" {
			parsedTime, err := time.Parse(time.RFC3339, l.Time)
			if err == nil {
				timeNs = parsedTime.UnixNano()
			} else {
				timeNs = time.Now().UnixNano()
			}
		} else {
			timeNs = time.Now().UnixNano()
		}
	}
	logger.Debug("processing log with", zap.Int64("timestamp", timeNs))
	newLog.SetTimestamp(pcommon.Timestamp(timeNs))

	if logSevCode, ok := l.Data["severity_code"]; ok {
		var logSevInt int32
		switch v := logSevCode.(type) {
		case int64:
			logSevInt = int32(v)
		case uint64:
			logSevInt = int32(v)
		}
		newLog.SetSeverityNumber(plog.SeverityNumber(logSevInt))
	}

	if logSevText, ok := l.Data["severity_text"].(string); ok {
		newLog.SetSeverityText(logSevText)
	}

	if logFlags, ok := l.Data["flags"]; ok {
		var logFlagsUint uint32
		switch v := logFlags.(type) {
		case int64:
			logFlagsUint = uint32(v)
		case uint64:
			logFlagsUint = uint32(v)
		}
		newLog.SetFlags(plog.LogRecordFlags(logFlagsUint))
	}

	// undoing this is gonna be complicated: https://github.com/honeycombio/husky/blob/91c0498333cd9f5eed1fdb8544ca486db7dea565/otlp/logs.go#L61
	if logBody, ok := l.Data["body"]; ok && logBody != nil {
		if bodyStr, isStr := logBody.(string); isStr {
			newLog.Body().SetStr(bodyStr)
		} else if err := newLog.Body().FromRaw(logBody); err != nil {
			newLog.Body().SetStr(fmt.Sprint(logBody))
		}
	}

	newLog.Attributes().PutInt("SampleRate", int64(l.Samplerate))

	logFieldsAlready := []string{"severity_text", "severity_code", "flags", "body"}
	for k, v := range l.Data {
		if slices.Contains(*alreadyUsedFields, k) {
			continue
		}
		if slices.Contains(logFieldsAlready, k) {
			continue
		}
		switch v := v.(type) {
		case string:
			newLog.Attributes().PutStr(k, v)
		case int:
			newLog.Attributes().PutInt(k, int64(v))
		case int64:
			newLog.Attributes().PutInt(k, v)
		case int32:
			newLog.Attributes().PutInt(k, int64(v))
		case int16:
			newLog.Attributes().PutInt(k, int64(v))
		case uint64:
			newLog.Attributes().PutInt(k, int64(v))
		case float64:
			newLog.Attributes().PutDouble(k, v)
		case bool:
			newLog.Attributes().PutBool(k, v)
		default:
			logger.Debug("Span data type issue", zap.Int64("timestamp", timeNs), zap.String("key", k))
		}
	}
	return nil
}

// GetParentID returns the parent id from the event or an error if it's not found
func (l *LibhoneyEvent) GetParentID(fieldName string) (trc.SpanID, error) {
	if pidVal, ok := l.Data[fieldName]; ok && pidVal != nil {
		pidStr, isStr := pidVal.(string)
		if !isStr {
			return trc.SpanID{}, errors.New("parent id is not a string")
		}
		if sid, ok := decodeSpanID(pidStr); ok {
			return sid, nil
		}
		return trc.SpanID{}, errors.New("parent id is not a valid span id")
	}
	return trc.SpanID{}, errors.New("parent id not found")
}

// ParentSpanID returns the span ID that the parent id field of the event refers to, converted like the span ID of
// the parent span, so it matches that span. It returns false if the field is missing or not a string.
func (l *LibhoneyEvent) ParentSpanID(fieldName string) (trc.SpanID, bool) {
	pidStr, ok := l.Data[fieldName].(string)
	if !ok {
		return trc.SpanID{}, false
	}
	return SpanIDFromString(pidStr), true
}

// decodeSpanID decodes a hex span ID, ignoring dashes. Only 8 bytes of hex, used as is, and 16 bytes of hex, such as a
// UUID, of which the last 8 bytes are used, are decoded. Other values return false, so that they are hashed in full
// instead of being cut to 8 bytes, which would give different IDs the same span ID.
func decodeSpanID(s string) (trc.SpanID, bool) {
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil {
		return trc.SpanID{}, false
	}
	var sid trc.SpanID
	switch len(b) {
	case 8:
		copy(sid[:], b)
	case 16:
		copy(sid[:], b[8:])
	default:
		return trc.SpanID{}, false
	}
	return sid, true
}

// SpanIDFromString converts the value of a span ID or parent ID field to a span ID. A value that decodeSpanID cannot
// decode is hashed after removing dashes. Span IDs and the parent IDs that refer to them must both be converted with
// it, so they match.
func SpanIDFromString(s string) trc.SpanID {
	if sid, ok := decodeSpanID(s); ok {
		return sid
	}
	return spanIDFrom(strings.ReplaceAll(s, "-", ""))
}

// ToPTraceSpan converts a LibhoneyEvent to a Pdata Span
func (l *LibhoneyEvent) ToPTraceSpan(newSpan *ptrace.Span, alreadyUsedFields *[]string, cfg FieldMapConfig, logger zap.Logger) error {
	// Handle cases where MsgPackTimestamp might be nil (e.g., JSON data from Refinery)
	var timeNs int64
	if l.MsgPackTimestamp != nil {
		timeNs = l.MsgPackTimestamp.UnixNano()
	} else {
		// Parse time from Time field or use current time
		if l.Time != "" {
			parsedTime, err := time.Parse(time.RFC3339, l.Time)
			if err == nil {
				timeNs = parsedTime.UnixNano()
			} else {
				timeNs = time.Now().UnixNano()
			}
		} else {
			timeNs = time.Now().UnixNano()
		}
	}
	logger.Debug("processing trace with", zap.Int64("timestamp", timeNs))

	if parentID, ok := l.ParentSpanID(cfg.Attributes.ParentID); ok {
		newSpan.SetParentSpanID(pcommon.SpanID(parentID))
	}

	durationMs := 0.0
	for _, df := range cfg.Attributes.DurationFields {
		if duration, okay := numberToFloat64(l.Data[df]); okay {
			durationMs = duration
			break
		}
	}
	endTimestamp := timeNs + int64(durationMs*1000000)

	if tidStr, ok := l.Data[cfg.Attributes.TraceID].(string); ok {
		tid := strings.ReplaceAll(tidStr, "-", "")
		tidByteArray, err := hex.DecodeString(tid)
		if err == nil && len(tidByteArray) == 16 {
			// Convert slice to [16]byte array
			var traceIDArray [16]byte
			copy(traceIDArray[:], tidByteArray)
			newSpan.SetTraceID(pcommon.TraceID(traceIDArray))
		} else {
			newSpan.SetTraceID(pcommon.TraceID(traceIDFrom(tid)))
		}
	} else {
		newSpan.SetTraceID(pcommon.TraceID(generateAnID(16)))
	}

	if sidStr, ok := l.Data[cfg.Attributes.SpanID].(string); ok {
		newSpan.SetSpanID(pcommon.SpanID(SpanIDFromString(sidStr)))
	} else {
		newSpan.SetSpanID(pcommon.SpanID(generateAnID(8)))
	}

	newSpan.SetStartTimestamp(pcommon.Timestamp(timeNs))
	newSpan.SetEndTimestamp(pcommon.Timestamp(endTimestamp))

	if spanName, ok := l.Data[cfg.Attributes.Name].(string); ok {
		newSpan.SetName(spanName)
	}
	if spanStatusMessage, ok := l.Data["status_message"].(string); ok {
		newSpan.Status().SetMessage(spanStatusMessage)
	}
	newSpan.Status().SetCode(ptrace.StatusCodeUnset)

	if _, ok := l.Data[cfg.Attributes.Error]; ok {
		newSpan.Status().SetCode(ptrace.StatusCodeError)
	}

	if spanKind, ok := l.Data[cfg.Attributes.SpanKind].(string); ok {
		switch spanKind {
		case "server":
			newSpan.SetKind(ptrace.SpanKindServer)
		case "client":
			newSpan.SetKind(ptrace.SpanKindClient)
		case "producer":
			newSpan.SetKind(ptrace.SpanKindProducer)
		case "consumer":
			newSpan.SetKind(ptrace.SpanKindConsumer)
		case "internal":
			newSpan.SetKind(ptrace.SpanKindInternal)
		default:
			newSpan.SetKind(ptrace.SpanKindUnspecified)
		}
	}

	newSpan.Attributes().PutInt("SampleRate", int64(l.Samplerate))

	for k, v := range l.Data {
		if slices.Contains(*alreadyUsedFields, k) {
			continue
		}
		switch v := v.(type) {
		case string:
			newSpan.Attributes().PutStr(k, v)
		case int:
			newSpan.Attributes().PutInt(k, int64(v))
		case int64:
			newSpan.Attributes().PutInt(k, v)
		case int32:
			newSpan.Attributes().PutInt(k, int64(v))
		case int16:
			newSpan.Attributes().PutInt(k, int64(v))
		case uint64:
			newSpan.Attributes().PutInt(k, int64(v))
		case float64:
			newSpan.Attributes().PutDouble(k, v)
		case bool:
			newSpan.Attributes().PutBool(k, v)
		default:
			logger.Debug("Span data type issue", zap.String("trace.trace_id", newSpan.TraceID().String()), zap.String("trace.span_id", newSpan.SpanID().String()), zap.String("key", k))
		}
	}
	return nil
}

// numberToFloat64 converts a decoded numeric value to float64. JSON numbers are
// decoded as float64, while msgpack integers are decoded as int64 or uint64.
func numberToFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case int:
		return float64(n), true
	default:
		return 0, false
	}
}
