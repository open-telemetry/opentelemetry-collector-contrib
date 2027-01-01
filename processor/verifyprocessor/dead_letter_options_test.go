// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package verifyprocessor

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/storagetest"
)

func (m *memStorage) Walk(_ context.Context, fn storage.WalkFunc) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("storage is closed")
	}
	var pending []*storage.Operation
	for _, key := range slices.Sorted(maps.Keys(m.items)) {
		ops, err := fn(key, m.items[key])
		if err != nil {
			if errors.Is(err, storage.SkipAll) {
				pending = append(pending, ops...)
				break
			}
			return err
		}
		pending = append(pending, ops...)
	}
	for _, op := range pending {
		switch op.Type {
		case storage.Set:
			m.items[op.Key] = append([]byte(nil), op.Value...)
		case storage.Delete:
			delete(m.items, op.Key)
		case storage.Get:
		}
	}
	return nil
}

type noWalkClient struct {
	storage.Client
}

type fixedStorageExtension struct {
	component.StartFunc
	component.ShutdownFunc
	client storage.Client
}

func (e *fixedStorageExtension) GetClient(context.Context, component.Kind, component.ID, string) (storage.Client, error) {
	return e.client, nil
}

func failedLogsForTenant(id, body, tenant string) plog.Logs {
	ld := failedLogs(id, body)
	ld.ResourceLogs().At(0).Resource().Attributes().PutStr("tenant", tenant)
	return ld
}

func deadLetterEntryAt(t *testing.T, recordedAt time.Time) []byte {
	t.Helper()
	payload, err := json.Marshal(deadLetterEntry{
		Reason:      reasonIntegrityMismatch,
		FailureMode: failureModeMark,
		Profile:     "default",
		RecordedAt:  recordedAt.UTC().Format(time.RFC3339Nano),
		Logs:        json.RawMessage(`{"resourceLogs":[]}`),
	})
	require.NoError(t, err)
	return payload
}

func TestDeadLetterPartitionByStream(t *testing.T) {
	t.Run("keys are grouped by resource attributes", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{PartitionByStream: true}, store)

		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("a1", "one", "acme")))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("a2", "two", "acme")))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("b1", "three", "globex")))

		byStream := map[string]int{}
		for _, key := range store.keys() {
			require.True(t, strings.HasPrefix(key, "dlq/"), key)
			rest := strings.TrimPrefix(key, "dlq/")
			stream, name, ok := strings.Cut(rest, "/")
			require.True(t, ok, key)
			assert.Len(t, stream, 2*deadLetterHashBytes)
			assert.True(t, strings.HasPrefix(name, p.dlqInstance+"-"), key)
			byStream[stream]++
		}
		require.Len(t, byStream, 2)
		counts := slices.Sorted(maps.Values(byStream))
		assert.Equal(t, []int{1, 2}, counts)
	})

	t.Run("attribute order does not change the stream", func(t *testing.T) {
		first := plog.NewResourceLogs()
		first.Resource().Attributes().PutStr("a", "1")
		first.Resource().Attributes().PutStr("b", "2")
		second := plog.NewResourceLogs()
		second.Resource().Attributes().PutStr("b", "2")
		second.Resource().Attributes().PutStr("a", "1")

		assert.Equal(t, deadLetterStreamID(first.Resource()), deadLetterStreamID(second.Resource()))
	})

	t.Run("attribute type and value change the stream", func(t *testing.T) {
		str := plog.NewResourceLogs()
		str.Resource().Attributes().PutStr("n", "1")
		num := plog.NewResourceLogs()
		num.Resource().Attributes().PutInt("n", 1)
		other := plog.NewResourceLogs()
		other.Resource().Attributes().PutStr("n", "2")
		empty := plog.NewResourceLogs()

		ids := map[string]struct{}{}
		for _, rl := range []plog.ResourceLogs{str, num, other, empty} {
			ids[deadLetterStreamID(rl.Resource())] = struct{}{}
		}
		assert.Len(t, ids, 4)
	})

	t.Run("nested map int and double stay distinct", func(t *testing.T) {
		intRes := plog.NewResourceLogs()
		intRes.Resource().Attributes().PutEmptyMap("nested").PutInt("n", 1)
		dblRes := plog.NewResourceLogs()
		dblRes.Resource().Attributes().PutEmptyMap("nested").PutDouble("n", 1.0)

		assert.NotEqual(t, deadLetterStreamID(intRes.Resource()), deadLetterStreamID(dblRes.Resource()))
	})

	t.Run("nested slice int and double stay distinct", func(t *testing.T) {
		intRes := plog.NewResourceLogs()
		intRes.Resource().Attributes().PutEmptySlice("nested").AppendEmpty().SetInt(1)
		dblRes := plog.NewResourceLogs()
		dblRes.Resource().Attributes().PutEmptySlice("nested").AppendEmpty().SetDouble(1.0)

		assert.NotEqual(t, deadLetterStreamID(intRes.Resource()), deadLetterStreamID(dblRes.Resource()))
	})

	t.Run("nested bytes bool and empty stay distinct", func(t *testing.T) {
		bytesRes := plog.NewResourceLogs()
		bytesRes.Resource().Attributes().PutEmptySlice("nested").AppendEmpty().SetEmptyBytes().FromRaw([]byte("1"))
		boolRes := plog.NewResourceLogs()
		boolRes.Resource().Attributes().PutEmptySlice("nested").AppendEmpty().SetBool(true)
		emptyRes := plog.NewResourceLogs()
		emptyRes.Resource().Attributes().PutEmptySlice("nested").AppendEmpty()

		ids := map[string]struct{}{}
		for _, rl := range []plog.ResourceLogs{bytesRes, boolRes, emptyRes} {
			ids[deadLetterStreamID(rl.Resource())] = struct{}{}
		}
		assert.Len(t, ids, 3)
	})

	t.Run("nested map key order does not change the stream", func(t *testing.T) {
		first := plog.NewResourceLogs()
		firstMap := first.Resource().Attributes().PutEmptyMap("nested")
		firstMap.PutStr("b", "2")
		firstMap.PutInt("a", 1)
		second := plog.NewResourceLogs()
		secondMap := second.Resource().Attributes().PutEmptyMap("nested")
		secondMap.PutInt("a", 1)
		secondMap.PutStr("b", "2")

		assert.Equal(t, deadLetterStreamID(first.Resource()), deadLetterStreamID(second.Resource()))
	})

	t.Run("separators in values cannot merge streams", func(t *testing.T) {
		a := plog.NewResourceLogs()
		a.Resource().Attributes().PutStr("k", "v|Str|1:x")
		b := plog.NewResourceLogs()
		b.Resource().Attributes().PutStr("k", "v")
		b.Resource().Attributes().PutStr("x", "")
		assert.NotEqual(t, deadLetterStreamID(a.Resource()), deadLetterStreamID(b.Resource()))
	})

	t.Run("scalar values cannot run into the next key", func(t *testing.T) {
		a := plog.NewResourceLogs()
		a.Resource().Attributes().PutInt("a", 1)
		a.Resource().Attributes().PutStr("xx:Str:14:ab", "hello")
		b := plog.NewResourceLogs()
		b.Resource().Attributes().PutInt("a", 11)
		b.Resource().Attributes().PutStr("xx", "ab:Str:5:hello")
		assert.NotEqual(t, deadLetterStreamID(a.Resource()), deadLetterStreamID(b.Resource()))
	})

	t.Run("verification stamps do not change the stream", func(t *testing.T) {
		plain := plog.NewResourceLogs()
		plain.Resource().Attributes().PutStr("tenant", "acme")
		stamped := plog.NewResourceLogs()
		stamped.Resource().Attributes().PutStr("tenant", "acme")
		stamped.Resource().Attributes().PutStr(attrVerificationStatus, statusFailed)
		stamped.Resource().Attributes().PutStr(attrVerificationProfile, "default")

		assert.Equal(t, deadLetterStreamID(plain.Resource()), deadLetterStreamID(stamped.Resource()))
	})

	t.Run("disabled keeps flat keys", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("a1", "one", "acme")))
		keys := store.keys()
		require.Len(t, keys, 1)
		assert.NotContains(t, strings.TrimPrefix(keys[0], "dlq/"), "/")
	})
}

func TestDeadLetterDeduplicateByRecordID(t *testing.T) {
	t.Run("same id keeps the latest entry", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true}, store)

		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "first")))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "second")))

		entries := decodeEntries(t, store)
		require.Len(t, entries, 1)
		assert.Equal(t, "rec-1", entries[0].LogID)
		assert.Contains(t, string(entries[0].Logs), "second")
		assert.NotContains(t, string(entries[0].Logs), "first")
		require.Len(t, store.keys(), 1)
		assert.True(t, strings.HasPrefix(store.keys()[0], "dlq/"+deadLetterIDKeyPart), store.keys()[0])
	})

	t.Run("different ids stay separate", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "one")))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-2", "two")))
		assert.Len(t, store.keys(), 2)
	})

	t.Run("records without an id are never merged", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("", "one")))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("", "two")))
		keys := store.keys()
		require.Len(t, keys, 2)
		for _, key := range keys {
			assert.True(t, strings.HasPrefix(key, "dlq/"+p.dlqInstance+"-"), key)
		}
	})

	t.Run("two records with one id in one batch", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true}, store)
		ld := failedLogs("rec-1", "one")
		second := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().AppendEmpty()
		second.Body().SetStr("two")
		second.Attributes().PutStr(attrRecordID, "rec-1")
		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		entries := decodeEntries(t, store)
		require.Len(t, entries, 1)
		assert.Contains(t, string(entries[0].Logs), "two")
	})

	t.Run("key is stable across processor instances", func(t *testing.T) {
		storeA := newMemStorage()
		storeB := newMemStorage()
		a := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true}, storeA)
		b := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true}, storeB)
		require.NotEqual(t, a.dlqInstance, b.dlqInstance)
		require.NoError(t, a.ConsumeLogs(t.Context(), failedLogs("rec-1", "x")))
		require.NoError(t, b.ConsumeLogs(t.Context(), failedLogs("rec-1", "x")))
		assert.Equal(t, storeA.keys(), storeB.keys())
	})

	t.Run("long and unusual ids give bounded keys", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true}, store)
		id := strings.Repeat("i/../", 4096)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs(id, "x")))
		keys := store.keys()
		require.Len(t, keys, 1)
		assert.Len(t, keys[0], len("dlq/")+len(deadLetterIDKeyPart)+2*deadLetterHashBytes)
	})

	t.Run("with partitioning the same id in two streams is kept twice", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true, PartitionByStream: true}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-1", "a", "acme")))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-1", "b", "globex")))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-1", "c", "globex")))
		entries := decodeEntries(t, store)
		require.Len(t, entries, 2)
		joined := string(entries[0].Logs) + string(entries[1].Logs)
		assert.Contains(t, joined, `"a"`)
		assert.Contains(t, joined, `"c"`)
		assert.NotContains(t, joined, `"b"`)
	})

	t.Run("with partitioning nested int and double keep separate entries", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{DeduplicateByRecordID: true, PartitionByStream: true}, store)

		intLogs := failedLogs("rec-1", "int-body")
		intLogs.ResourceLogs().At(0).Resource().Attributes().PutEmptyMap("nested").PutInt("n", 1)
		dblLogs := failedLogs("rec-1", "dbl-body")
		dblLogs.ResourceLogs().At(0).Resource().Attributes().PutEmptyMap("nested").PutDouble("n", 1.0)

		require.NoError(t, p.ConsumeLogs(t.Context(), intLogs))
		require.NoError(t, p.ConsumeLogs(t.Context(), dblLogs))

		entries := decodeEntries(t, store)
		require.Len(t, entries, 2)
		joined := string(entries[0].Logs) + string(entries[1].Logs)
		assert.Contains(t, joined, "int-body")
		assert.Contains(t, joined, "dbl-body")
	})
}

func TestDeadLetterMaintainIndex(t *testing.T) {
	decodeIndex := func(t *testing.T, store *memStorage) map[string]deadLetterIndexEntry {
		t.Helper()
		out := map[string]deadLetterIndexEntry{}
		for _, key := range store.keys() {
			if !strings.HasPrefix(key, "dlq/"+deadLetterIndexSegment) {
				continue
			}
			value, err := store.Get(t.Context(), key)
			require.NoError(t, err)
			var entry deadLetterIndexEntry
			require.NoError(t, json.Unmarshal(value, &entry))
			out[key] = entry
		}
		return out
	}

	t.Run("index record is written next to the entry", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{MaintainIndex: true}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))

		keys := store.keys()
		require.Len(t, keys, 2)
		index := decodeIndex(t, store)
		require.Len(t, index, 1)
		for indexKey, idx := range index {
			entryKey := strings.Replace(indexKey, deadLetterIndexSegment, "", 1)
			assert.Equal(t, entryKey, idx.Key)
			assert.Contains(t, keys, idx.Key)
			assert.Equal(t, reasonMissingIntegrityValue, idx.Reason)
			assert.Equal(t, failureModeMark, idx.FailureMode)
			assert.Equal(t, "rec-1", idx.LogID)
			assert.Empty(t, idx.Stream)
			value, err := store.Get(t.Context(), idx.Key)
			require.NoError(t, err)
			assert.Equal(t, len(value), idx.SizeBytes)
			var entry deadLetterEntry
			require.NoError(t, json.Unmarshal(value, &entry))
			assert.Equal(t, entry.RecordedAt, idx.RecordedAt)
		}
	})

	t.Run("index does not hold the log content", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{MaintainIndex: true}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "secret-body")))
		for key := range decodeIndex(t, store) {
			value, err := store.Get(t.Context(), key)
			require.NoError(t, err)
			assert.NotContains(t, string(value), "secret-body")
		}
	})

	t.Run("one index record per deduplicated entry", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{MaintainIndex: true, DeduplicateByRecordID: true}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "one")))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "two")))
		assert.Len(t, store.keys(), 2)
		assert.Len(t, decodeIndex(t, store), 1)
	})

	t.Run("stream is recorded when partitioning", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{MaintainIndex: true, PartitionByStream: true}, store)
		ld := failedLogsForTenant("rec-1", "body", "acme")
		stream := deadLetterStreamID(ld.ResourceLogs().At(0).Resource())
		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		index := decodeIndex(t, store)
		require.Len(t, index, 1)
		for key, idx := range index {
			assert.Equal(t, stream, idx.Stream)
			assert.True(t, strings.HasPrefix(key, "dlq/"+deadLetterIndexSegment+stream+"/"), key)
			assert.True(t, strings.HasPrefix(idx.Key, "dlq/"+stream+"/"), idx.Key)
		}
	})

	t.Run("disabled writes no index", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))
		assert.Empty(t, decodeIndex(t, store))
		assert.Len(t, store.keys(), 1)
	})

	t.Run("storage error fails closed and writes nothing", func(t *testing.T) {
		store := newMemStorage()
		store.setErr = errors.New("storage down")
		failClosed := true
		p := dlqProc(t, failureModeMark, DeadLetterConfig{MaintainIndex: true, FailOnStorageError: &failClosed}, store)
		err := p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body"))
		require.ErrorIs(t, err, store.setErr)
		assert.Empty(t, store.keys())
	})

	t.Run("storage error fails open", func(t *testing.T) {
		store := newMemStorage()
		store.setErr = errors.New("storage down")
		p := dlqProc(t, failureModeMark, DeadLetterConfig{MaintainIndex: true}, store)
		sink := &consumertest.LogsSink{}
		p.nextConsumer = sink
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))
		assert.Equal(t, 1, sink.LogRecordCount())
		assert.Empty(t, store.keys())
	})

	t.Run("oversized entry writes neither entry nor index", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{MaintainIndex: true, MaxEntrySizeBytes: minEntrySizeBytes}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs(strings.Repeat("i", 2048), "body")))
		assert.Empty(t, store.keys())
	})
}

func TestDeadLetterRecordedAt(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	formatted := at.Format(time.RFC3339Nano)

	t.Run("real entry", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
		before := time.Now().Add(-time.Second)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", strings.Repeat("x", 4096))))
		values := store.values()
		require.Len(t, values, 1)
		got, ok := deadLetterRecordedAt(values[0])
		require.True(t, ok)
		assert.True(t, got.After(before))
		assert.False(t, got.After(time.Now().Add(time.Second)))
	})

	t.Run("field order and nesting", func(t *testing.T) {
		got, ok := deadLetterRecordedAt([]byte(`{"logs":{"recorded_at":"2000-01-01T00:00:00Z"},"x":[1,{"a":null}],"recorded_at":"` + formatted + `"}`))
		require.True(t, ok)
		assert.True(t, got.Equal(at))
	})

	t.Run("nanosecond precision", func(t *testing.T) {
		got, ok := deadLetterRecordedAt([]byte(`{"recorded_at":"` + formatted + `"}`))
		require.True(t, ok)
		assert.Equal(t, at.UnixNano(), got.UnixNano())
	})

	for name, value := range map[string]string{
		"empty":           ``,
		"not json":        `hello`,
		"array":           `[1,2]`,
		"string":          `"recorded_at"`,
		"empty object":    `{}`,
		"missing":         `{"reason":"x"}`,
		"wrong type":      `{"recorded_at":5}`,
		"bad time":        `{"recorded_at":"yesterday"}`,
		"truncated":       `{"reason":"x","recorded_at":`,
		"truncated value": `{"reason":{"a":`,
		"null":            `null`,
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			_, ok := deadLetterRecordedAt([]byte(value))
			assert.False(t, ok)
		})
	}
}

func TestDeadLetterSweepInterval(t *testing.T) {
	assert.Equal(t, minDeadLetterSweepEvery, deadLetterSweepInterval(minDeadLetterTTL))
	assert.Equal(t, minDeadLetterSweepEvery, deadLetterSweepInterval(time.Second))
	assert.Equal(t, 5*time.Minute, deadLetterSweepInterval(20*time.Minute))
	assert.Equal(t, maxDeadLetterSweepEvery, deadLetterSweepInterval(40*time.Minute))
	assert.Equal(t, maxDeadLetterSweepEvery, deadLetterSweepInterval(time.Hour))
	assert.Equal(t, maxDeadLetterSweepEvery, deadLetterSweepInterval(24*time.Hour))
	assert.Equal(t, maxDeadLetterSweepEvery, deadLetterSweepInterval(1<<62))
}

func TestDeadLetterSweepExpired(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	ttl := time.Hour

	newSweepProc := func(store *memStorage, dl DeadLetterConfig) *verifyProcessor {
		dl.TTL = ttl
		return dlqProc(t, failureModeMark, dl, store)
	}
	seed := func(store *memStorage, key string, value []byte) {
		require.NoError(t, store.Set(t.Context(), key, value))
	}

	t.Run("removes only expired entries under the prefix", func(t *testing.T) {
		store := newMemStorage()
		p := newSweepProc(store, DeadLetterConfig{})
		seed(store, "dlq/old", deadLetterEntryAt(t, now.Add(-ttl-time.Second)))
		seed(store, "dlq/fresh", deadLetterEntryAt(t, now.Add(-ttl+time.Second)))
		seed(store, "dlq/future", deadLetterEntryAt(t, now.Add(time.Hour)))
		seed(store, "other/old", deadLetterEntryAt(t, now.Add(-48*time.Hour)))
		seed(store, "dlq/garbage", []byte("not json"))
		seed(store, "dlq/no-time", []byte(`{"reason":"x"}`))

		removed, err := p.sweepExpiredDeadLetters(t.Context(), store, now)
		require.NoError(t, err)
		assert.Equal(t, 1, removed)
		assert.ElementsMatch(t, []string{"dlq/fresh", "dlq/future", "other/old", "dlq/garbage", "dlq/no-time"}, store.keys())
	})

	t.Run("entry exactly ttl old is removed", func(t *testing.T) {
		store := newMemStorage()
		p := newSweepProc(store, DeadLetterConfig{})
		seed(store, "dlq/edge", deadLetterEntryAt(t, now.Add(-ttl)))
		seed(store, "dlq/almost", deadLetterEntryAt(t, now.Add(-ttl+time.Nanosecond)))

		removed, err := p.sweepExpiredDeadLetters(t.Context(), store, now)
		require.NoError(t, err)
		assert.Equal(t, 1, removed)
		assert.Equal(t, []string{"dlq/almost"}, store.keys())
	})

	t.Run("index records expire with their entries", func(t *testing.T) {
		store := newMemStorage()
		p := newSweepProc(store, DeadLetterConfig{MaintainIndex: true})
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))
		require.Len(t, store.keys(), 2)

		removed, err := p.sweepExpiredDeadLetters(t.Context(), store, time.Now().UTC())
		require.NoError(t, err)
		assert.Zero(t, removed)
		assert.Len(t, store.keys(), 2)

		removed, err = p.sweepExpiredDeadLetters(t.Context(), store, time.Now().UTC().Add(ttl+time.Minute))
		require.NoError(t, err)
		assert.Equal(t, 2, removed)
		assert.Empty(t, store.keys())
	})

	t.Run("deduplicated entry age restarts on overwrite", func(t *testing.T) {
		store := newMemStorage()
		p := newSweepProc(store, DeadLetterConfig{DeduplicateByRecordID: true})
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "one")))
		key := store.keys()[0]
		seed(store, key, deadLetterEntryAt(t, now.Add(-24*time.Hour)))
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "two")))

		removed, err := p.sweepExpiredDeadLetters(t.Context(), store, time.Now().UTC().Add(time.Minute))
		require.NoError(t, err)
		assert.Zero(t, removed)
		assert.Equal(t, []string{key}, store.keys())
	})

	t.Run("walk error removes nothing", func(t *testing.T) {
		store := newMemStorage()
		p := newSweepProc(store, DeadLetterConfig{})
		seed(store, "dlq/old", deadLetterEntryAt(t, now.Add(-48*time.Hour)))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		removed, err := p.sweepExpiredDeadLetters(ctx, store, now)
		require.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, removed)
		assert.Equal(t, []string{"dlq/old"}, store.keys())
	})

	t.Run("works with the in-memory test storage client", func(t *testing.T) {
		client := storagetest.NewInMemoryClient(component.KindProcessor, component.MustNewID("verify"), "dead_letter")
		p := newSweepProc(newMemStorage(), DeadLetterConfig{})
		require.NoError(t, client.Set(t.Context(), "dlq/old", deadLetterEntryAt(t, now.Add(-48*time.Hour))))
		require.NoError(t, client.Set(t.Context(), "dlq/new", deadLetterEntryAt(t, now)))
		require.NoError(t, client.Set(t.Context(), "client_creator_id", []byte("file_storage")))

		removed, err := p.sweepExpiredDeadLetters(t.Context(), client, now)
		require.NoError(t, err)
		assert.Equal(t, 1, removed)
		old, err := client.Get(t.Context(), "dlq/old")
		require.NoError(t, err)
		assert.Nil(t, old)
		kept, err := client.Get(t.Context(), "dlq/new")
		require.NoError(t, err)
		assert.NotNil(t, kept)
		creator, err := client.Get(t.Context(), "client_creator_id")
		require.NoError(t, err)
		assert.NotNil(t, creator)
	})
}

func startTTLProc(t *testing.T, client storage.Client, mutate func(*Config)) (*verifyProcessor, error) {
	t.Helper()
	storageID := component.MustNewID("fixed_storage")
	host := storagetest.NewStorageHost().WithExtension(storageID, &fixedStorageExtension{client: client})
	cfg := deadLetterFileConfig(storageID)
	cfg.DeadLetter.TTL = time.Hour
	if mutate != nil {
		mutate(cfg)
	}
	require.NoError(t, cfg.Validate())
	proc, err := NewFactory().CreateLogs(t.Context(), deadLetterSettings(component.MustNewID("verify")), cfg, consumertest.NewNop())
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, proc.Shutdown(context.WithoutCancel(t.Context())))
	})
	return proc.(*verifyProcessor), proc.Start(t.Context(), host)
}

func TestDeadLetterTTLSweeperLifecycle(t *testing.T) {
	t.Run("expired entries are removed at start", func(t *testing.T) {
		store := newMemStorage()
		require.NoError(t, store.Set(t.Context(), "dead_letter/old", deadLetterEntryAt(t, time.Now().Add(-48*time.Hour))))
		require.NoError(t, store.Set(t.Context(), "dead_letter/new", deadLetterEntryAt(t, time.Now())))

		p, err := startTTLProc(t, store, nil)
		require.NoError(t, err)
		require.NotNil(t, p.sweepCancel)

		require.Eventually(t, func() bool {
			return slices.Equal(store.keys(), []string{"dead_letter/new"})
		}, 5*time.Second, 10*time.Millisecond)

		require.NoError(t, p.Shutdown(t.Context()))
		assert.Nil(t, p.sweepCancel)
		assert.Nil(t, p.sweepDone)
		assert.Nil(t, p.storageClient)
		assert.True(t, store.closed)
		require.NoError(t, p.Shutdown(t.Context()))
	})

	t.Run("shutdown waits for the sweeper before closing storage", func(t *testing.T) {
		store := newMemStorage()
		p, err := startTTLProc(t, store, nil)
		require.NoError(t, err)
		done := p.sweepDone
		require.NoError(t, p.Shutdown(t.Context()))
		select {
		case <-done:
		default:
			t.Fatal("sweeper still running after Shutdown")
		}
		assert.True(t, store.closed)
	})

	t.Run("no sweeper without ttl", func(t *testing.T) {
		store := newMemStorage()
		p, err := startTTLProc(t, store, func(cfg *Config) { cfg.DeadLetter.TTL = 0 })
		require.NoError(t, err)
		assert.Nil(t, p.sweepCancel)
		assert.NotNil(t, p.storageClient)
	})

	t.Run("no sweeper when dead letter is disabled", func(t *testing.T) {
		store := newMemStorage()
		p, err := startTTLProc(t, store, func(cfg *Config) { cfg.DeadLetter.Enabled = false })
		require.NoError(t, err)
		assert.Nil(t, p.sweepCancel)
		assert.Nil(t, p.storageClient)
	})

	t.Run("storage without walk support is rejected", func(t *testing.T) {
		store := newMemStorage()
		p, err := startTTLProc(t, noWalkClient{Client: store}, nil)
		require.ErrorIs(t, err, errDeadLetterNoWalker)
		assert.Nil(t, p.storageClient)
		assert.Nil(t, p.sweepCancel)
		assert.True(t, store.closed)
	})

	t.Run("storage without walk support is fine without ttl", func(t *testing.T) {
		p, err := startTTLProc(t, noWalkClient{Client: newMemStorage()}, func(cfg *Config) { cfg.DeadLetter.TTL = 0 })
		require.NoError(t, err)
		assert.NotNil(t, p.storageClient)
	})
}

func TestDeadLetterAllOptionsTogether(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{
		PartitionByStream:     true,
		DeduplicateByRecordID: true,
		MaintainIndex:         true,
		TTL:                   time.Hour,
	}, store)

	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-1", "one", "acme")))
	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-1", "two", "acme")))
	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-2", "three", "acme")))

	keys := store.keys()
	require.Len(t, keys, 4)
	var entryKeys, indexKeys []string
	for _, key := range keys {
		if strings.HasPrefix(key, "dlq/"+deadLetterIndexSegment) {
			indexKeys = append(indexKeys, key)
		} else {
			entryKeys = append(entryKeys, key)
		}
	}
	assert.Len(t, entryKeys, 2)
	assert.Len(t, indexKeys, 2)

	removed, err := p.sweepExpiredDeadLetters(t.Context(), store, time.Now().Add(2*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 4, removed)
	assert.Empty(t, store.keys())
}

func TestDeadLetterOptionsWithFileStorage(t *testing.T) {
	storageID, host, _ := newFileStorage(t)
	cfg := deadLetterFileConfig(storageID)
	cfg.DeadLetter.TTL = time.Hour
	cfg.DeadLetter.PartitionByStream = true
	cfg.DeadLetter.DeduplicateByRecordID = true
	cfg.DeadLetter.MaintainIndex = true
	require.NoError(t, cfg.Validate())
	proc, err := NewFactory().CreateLogs(t.Context(), deadLetterSettings(component.MustNewID("verify")), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, proc.Start(t.Context(), host))
	t.Cleanup(func() {
		require.NoError(t, proc.Shutdown(context.WithoutCancel(t.Context())))
	})
	p := proc.(*verifyProcessor)
	require.NotNil(t, p.sweepCancel)

	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-1", "one", "acme")))
	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-1", "two", "acme")))
	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogsForTenant("rec-2", "three", "globex")))

	walker := p.storageClient.(storage.Walker)
	count := func() int {
		n := 0
		require.NoError(t, walker.Walk(t.Context(), func(string, []byte) ([]*storage.Operation, error) {
			n++
			return nil, nil
		}))
		return n
	}
	require.Equal(t, 4, count())

	removed, err := p.sweepExpiredDeadLetters(t.Context(), walker, time.Now().UTC())
	require.NoError(t, err)
	assert.Zero(t, removed)
	require.Equal(t, 4, count())

	removed, err = p.sweepExpiredDeadLetters(t.Context(), walker, time.Now().UTC().Add(2*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 4, removed)
	assert.Zero(t, count())
}
