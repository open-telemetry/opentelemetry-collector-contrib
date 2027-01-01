// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package verifyprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/verifyprocessor"

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pipeline"
	"go.opentelemetry.io/collector/processor"
	"go.uber.org/zap"
)

const (
	deadLetterStorageClient    = "dead_letter"
	deadLetterIndexSegment     = "index/"
	deadLetterIDKeyPart        = "id-"
	deadLetterHashBytes        = 16
	deadLetterMaxSnapshotDepth = 128
	deadLetterHashChunk        = 4096
	deadLetterMaxNumberLen     = 32
)

var (
	errDeadLetterClient   = errors.New("dead letter storage client is not started")
	errDeadLetterTooLarge = errors.New("dead letter entry exceeds max_entry_size_bytes")
)

type deadLetterEntry struct {
	Reason        string          `json:"reason"`
	Error         string          `json:"error,omitempty"`
	FailureMode   string          `json:"failure_mode"`
	Profile       string          `json:"profile"`
	LogID         string          `json:"log_id,omitempty"`
	ResourceIndex int             `json:"resource_index"`
	ScopeIndex    int             `json:"scope_index"`
	RecordIndex   int             `json:"record_index"`
	Algorithm     string          `json:"algorithm,omitempty"`
	RecordedAt    string          `json:"recorded_at"`
	Truncated     bool            `json:"truncated,omitempty"`
	Logs          json.RawMessage `json:"logs,omitempty"`
}

type deadLetterIndexEntry struct {
	RecordedAt  string `json:"recorded_at"`
	Key         string `json:"key"`
	Reason      string `json:"reason"`
	FailureMode string `json:"failure_mode"`
	LogID       string `json:"log_id,omitempty"`
	Stream      string `json:"stream,omitempty"`
	SizeBytes   int    `json:"size_bytes"`
}

func deadLetterStorageName(pipelineID pipeline.ID) string {
	if pipelineID.String() == "" {
		return deadLetterStorageClient
	}
	return deadLetterStorageClient + "-" + pipelineID.String()
}

func getStorageClient(ctx context.Context, host component.Host, storageID component.ID, settings processor.Settings) (storage.Client, error) {
	if host == nil {
		return nil, fmt.Errorf("storage extension %q not found", storageID)
	}
	ext, ok := host.GetExtensions()[storageID]
	if !ok {
		return nil, fmt.Errorf("storage extension %q not found", storageID)
	}
	storageExt, ok := ext.(storage.Extension)
	if !ok {
		return nil, fmt.Errorf("extension %q is not a storage extension", storageID)
	}
	return storageExt.GetClient(ctx, component.KindProcessor, settings.ID, deadLetterStorageName(settings.PipelineID))
}

func (dl DeadLetterConfig) includeRecord() bool {
	if dl.IncludeRecord == nil {
		return true
	}
	return *dl.IncludeRecord
}

func (dl DeadLetterConfig) includeResource() bool {
	if dl.IncludeResource == nil {
		return false
	}
	return *dl.IncludeResource
}

func (dl DeadLetterConfig) failOnStorageError() bool {
	if dl.FailOnStorageError == nil {
		return false
	}
	return *dl.FailOnStorageError
}

func (dl DeadLetterConfig) matchesFailure(mode, reason string) bool {
	if len(dl.FailureModes) > 0 && !slices.Contains(dl.FailureModes, mode) {
		return false
	}
	if len(dl.Reasons) > 0 && !slices.Contains(dl.Reasons, reason) {
		return false
	}
	return true
}

func (p *verifyProcessor) writeDeadLetter(
	ctx context.Context,
	rl plog.ResourceLogs,
	sl plog.ScopeLogs,
	lr plog.LogRecord,
	resourceIdx, scopeIdx, recordIdx int,
	algorithm, logID, stream string,
	fail *verifyFailure,
) error {
	dl := p.config.DeadLetter
	if !dl.Enabled || !dl.matchesFailure(p.config.FailureMode, fail.reason) {
		return nil
	}
	if p.storageClient == nil {
		return errDeadLetterClient
	}
	now := time.Now().UTC()
	payload, err := buildDeadLetterPayload(dl, p.config.FailureMode, p.config.VerificationProfile, rl, sl, lr, resourceIdx, scopeIdx, recordIdx, algorithm, logID, fail, now)
	if err != nil {
		return err
	}
	seq := p.dlqSeq.Add(1)
	suffix := dl.keySuffix(p.dlqInstance, now, seq, stream, logID)
	key := dl.KeyPrefix + suffix
	if !dl.MaintainIndex {
		return p.storageClient.Set(ctx, key, payload)
	}
	index, err := json.Marshal(deadLetterIndexEntry{
		RecordedAt:  now.Format(time.RFC3339Nano),
		Key:         key,
		Reason:      fail.reason,
		FailureMode: p.config.FailureMode,
		LogID:       logID,
		Stream:      stream,
		SizeBytes:   len(payload),
	})
	if err != nil {
		return consumererror.NewPermanent(fmt.Errorf("marshal dead letter index entry: %w", err))
	}
	return p.storageClient.Batch(ctx,
		storage.SetOperation(key, payload),
		storage.SetOperation(dl.KeyPrefix+deadLetterIndexSegment+suffix, index),
	)
}

func (dl DeadLetterConfig) keySuffix(instance string, now time.Time, seq uint64, stream, logID string) string {
	name := fmt.Sprintf("%s-%020d-%08d", instance, now.UnixNano(), seq)
	if dl.DeduplicateByRecordID && logID != "" {
		name = deadLetterIDKeyPart + shortHash([]byte(logID))
	}
	if dl.PartitionByStream {
		return stream + "/" + name
	}
	return name
}

func shortHash(data []byte) string {
	return hex.EncodeToString(sha256Sum(data)[:deadLetterHashBytes])
}

func (dl DeadLetterConfig) needsStream(mode, reason string) bool {
	return dl.Enabled && dl.PartitionByStream && dl.matchesFailure(mode, reason)
}

// deadLetterStreamID hashes a type-preserving encoding of the resource
// attributes. Strings, bytes, maps and slices carry a length prefix and other
// values end with a separator, so different attribute sets cannot encode to the
// same input. The encoding is streamed to keep memory use independent of the
// size of the attribute values.
func deadLetterStreamID(res pcommon.Resource) string {
	e := &streamEncoder{h: sha256.New(), buf: make([]byte, 0, deadLetterHashChunk)}
	e.writeMap(res.Attributes(), attrVerificationPrefix, 0)
	e.flush()
	return hex.EncodeToString(e.h.Sum(nil)[:deadLetterHashBytes])
}

// streamEncoder buffers writes to h in a fixed-capacity buffer.
type streamEncoder struct {
	h   hash.Hash
	buf []byte
}

func (e *streamEncoder) flush() {
	e.h.Write(e.buf)
	e.buf = e.buf[:0]
}

func (e *streamEncoder) reserve(n int) {
	if cap(e.buf)-len(e.buf) < n {
		e.flush()
	}
}

func (e *streamEncoder) writeByte(b byte) {
	e.reserve(1)
	e.buf = append(e.buf, b)
}

func (e *streamEncoder) writeString(s string) {
	for s != "" {
		e.reserve(1)
		n := min(cap(e.buf)-len(e.buf), len(s))
		e.buf = append(e.buf, s[:n]...)
		s = s[n:]
	}
}

func (e *streamEncoder) writeInt(v int64) {
	e.reserve(deadLetterMaxNumberLen)
	e.buf = strconv.AppendInt(e.buf, v, 10)
}

func (e *streamEncoder) writeFloat(v float64) {
	e.reserve(deadLetterMaxNumberLen)
	e.buf = strconv.AppendFloat(e.buf, v, 'g', -1, 64)
}

func (e *streamEncoder) writeHeader(kind string, length int) {
	e.writeString(kind)
	e.writeInt(int64(length))
	e.writeByte(':')
}

func (e *streamEncoder) writeMap(attrs pcommon.Map, skipPrefix string, depth int) {
	if depth > deadLetterMaxSnapshotDepth {
		e.writeString("MaxDepth;")
		return
	}
	type entry struct {
		key   string
		value pcommon.Value
	}
	entries := make([]entry, 0, attrs.Len())
	attrs.Range(func(k string, v pcommon.Value) bool {
		if skipPrefix == "" || !strings.HasPrefix(k, skipPrefix) {
			entries = append(entries, entry{key: k, value: v})
		}
		return true
	})
	slices.SortStableFunc(entries, func(a, b entry) int {
		return strings.Compare(a.key, b.key)
	})
	e.writeHeader("Map:", len(entries))
	for _, item := range entries {
		e.writeHeader("Key:", len(item.key))
		e.writeString(item.key)
		e.writeValue(item.value, depth+1)
	}
}

func (e *streamEncoder) writeValue(v pcommon.Value, depth int) {
	if depth > deadLetterMaxSnapshotDepth {
		e.writeString("MaxDepth;")
		return
	}
	switch v.Type() {
	case pcommon.ValueTypeStr:
		e.writeHeader("Str:", len(v.Str()))
		e.writeString(v.Str())
	case pcommon.ValueTypeInt:
		e.writeString("Int:")
		e.writeInt(v.Int())
		e.writeByte(';')
	case pcommon.ValueTypeDouble:
		e.writeString("Double:")
		e.writeFloat(v.Double())
		e.writeByte(';')
	case pcommon.ValueTypeBool:
		e.writeString("Bool:")
		e.writeString(strconv.FormatBool(v.Bool()))
		e.writeByte(';')
	case pcommon.ValueTypeBytes:
		raw := v.Bytes()
		e.writeHeader("Bytes:", raw.Len())
		for i := 0; i < raw.Len(); i++ {
			e.writeByte(raw.At(i))
		}
	case pcommon.ValueTypeMap:
		e.writeMap(v.Map(), "", depth)
	case pcommon.ValueTypeSlice:
		vals := v.Slice()
		e.writeHeader("Slice:", vals.Len())
		for i := 0; i < vals.Len(); i++ {
			e.writeValue(vals.At(i), depth+1)
		}
	default:
		e.writeString("Empty;")
	}
}

// deadLetterWriteErrors collects dead letter write failures for one batch so
// they are logged once instead of once per record.
type deadLetterWriteErrors struct {
	count       int
	first       error
	firstReason string
	tooLarge    int
	firstLarge  error
}

func (d *deadLetterWriteErrors) add(reason string, err error) {
	d.count++
	if d.first == nil {
		d.first = err
		d.firstReason = reason
	}
	if errors.Is(err, errDeadLetterTooLarge) {
		d.tooLarge++
		if d.firstLarge == nil {
			d.firstLarge = err
		}
	}
}

func (d *deadLetterWriteErrors) log(logger *zap.Logger) {
	if d.count == 0 {
		return
	}
	logger.Error("failed to write verification failures to dead letter storage",
		zap.Int("failed_entries", d.count),
		zap.String("first_reason", d.firstReason),
		zap.Error(d.first),
	)
}

func newDeadLetterInstance() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func deadLetterEntryTooLarge(size, maxBytes int) error {
	return fmt.Errorf("%w: entry is %d bytes, max_entry_size_bytes is %d", errDeadLetterTooLarge, size, maxBytes)
}

func buildDeadLetterPayload(
	dl DeadLetterConfig,
	failureMode, profile string,
	rl plog.ResourceLogs,
	sl plog.ScopeLogs,
	lr plog.LogRecord,
	resourceIdx, scopeIdx, recordIdx int,
	algorithm, logID string,
	fail *verifyFailure,
	recordedAt time.Time,
) ([]byte, error) {
	maxBytes := dl.MaxEntrySizeBytes
	entry := deadLetterEntry{
		Reason:        fail.reason,
		FailureMode:   failureMode,
		Profile:       profile,
		LogID:         logID,
		ResourceIndex: resourceIdx,
		ScopeIndex:    scopeIdx,
		RecordIndex:   recordIdx,
		Algorithm:     algorithm,
		RecordedAt:    recordedAt.Format(time.RFC3339Nano),
	}
	if fail.err != nil {
		entry.Error = fail.err.Error()
	}
	includeRecord := dl.includeRecord()
	includeResource := dl.includeResource()
	snapshotTooLarge := (includeRecord || includeResource) && snapshotLogsTooLarge(rl, sl, lr, includeResource, includeRecord, maxBytes)
	if snapshotTooLarge {
		entry.Truncated = true
	} else if includeRecord || includeResource {
		logsJSON, err := snapshotLogs(rl, sl, lr, includeResource, includeRecord)
		if err != nil {
			return nil, consumererror.NewPermanent(fmt.Errorf("marshal dead letter logs: %w", err))
		}
		entry.Logs = logsJSON
	}
	payload, err := json.Marshal(entry)
	if err != nil {
		return nil, consumererror.NewPermanent(fmt.Errorf("marshal dead letter entry: %w", err))
	}
	if len(payload) <= maxBytes {
		return payload, nil
	}
	if len(entry.Logs) == 0 {
		return nil, deadLetterEntryTooLarge(len(payload), maxBytes)
	}
	entry.Logs = nil
	entry.Truncated = true
	payload, err = json.Marshal(entry)
	if err != nil {
		return nil, consumererror.NewPermanent(fmt.Errorf("marshal dead letter entry: %w", err))
	}
	if len(payload) > maxBytes {
		return nil, deadLetterEntryTooLarge(len(payload), maxBytes)
	}
	return payload, nil
}

func snapshotLogsTooLarge(rl plog.ResourceLogs, sl plog.ScopeLogs, lr plog.LogRecord, includeResource, includeRecord bool, maxBytes int) bool {
	size := 0
	if includeResource {
		size += encodedLen(rl.SchemaUrl())
		if size > maxBytes || mapSizeExceeds(rl.Resource().Attributes(), maxBytes, &size, 0) {
			return true
		}
	}
	if includeRecord {
		scope := sl.Scope()
		size += encodedLen(sl.SchemaUrl()) + encodedLen(scope.Name()) + encodedLen(scope.Version())
		if size > maxBytes || mapSizeExceeds(scope.Attributes(), maxBytes, &size, 0) {
			return true
		}
		size += (&plog.ProtoMarshaler{}).LogRecordSize(lr)
	}
	return size > maxBytes
}

func encodedLen(s string) int {
	if s == "" {
		return 1
	}
	return len(s)
}

func mapSizeExceeds(attrs pcommon.Map, maxBytes int, size *int, depth int) bool {
	if depth > deadLetterMaxSnapshotDepth {
		return true
	}
	*size++
	if *size > maxBytes {
		return true
	}
	exceeded := false
	attrs.Range(func(k string, v pcommon.Value) bool {
		*size += encodedLen(k)
		if *size > maxBytes || valueSizeExceeds(v, maxBytes, size, depth+1) {
			exceeded = true
			return false
		}
		return true
	})
	return exceeded
}

func valueSizeExceeds(v pcommon.Value, maxBytes int, size *int, depth int) bool {
	if depth > deadLetterMaxSnapshotDepth {
		return true
	}
	switch v.Type() {
	case pcommon.ValueTypeStr:
		*size += encodedLen(v.Str())
	case pcommon.ValueTypeBytes:
		n := v.Bytes().Len()
		if n == 0 {
			n = 1
		}
		*size += n
	case pcommon.ValueTypeMap:
		return mapSizeExceeds(v.Map(), maxBytes, size, depth)
	case pcommon.ValueTypeSlice:
		*size++
		if *size > maxBytes {
			return true
		}
		vals := v.Slice()
		for i := 0; i < vals.Len(); i++ {
			if valueSizeExceeds(vals.At(i), maxBytes, size, depth+1) {
				return true
			}
		}
		return false
	default:
		*size++
	}
	return *size > maxBytes
}

func snapshotLogs(rl plog.ResourceLogs, sl plog.ScopeLogs, lr plog.LogRecord, includeResource, includeRecord bool) ([]byte, error) {
	out := plog.NewLogs()
	dstRL := out.ResourceLogs().AppendEmpty()
	if includeResource {
		rl.Resource().CopyTo(dstRL.Resource())
		dstRL.SetSchemaUrl(rl.SchemaUrl())
	}
	if includeRecord {
		dstSL := dstRL.ScopeLogs().AppendEmpty()
		sl.Scope().CopyTo(dstSL.Scope())
		dstSL.SetSchemaUrl(sl.SchemaUrl())
		lr.CopyTo(dstSL.LogRecords().AppendEmpty())
	}
	return (&plog.JSONMarshaler{}).MarshalLogs(out)
}
