// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package verifyprocessor

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pipeline"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/filestorage"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/storagetest"
)

type memStorage struct {
	mu     sync.Mutex
	items  map[string][]byte
	setErr error
	closed bool
}

func newMemStorage() *memStorage {
	return &memStorage{items: map[string][]byte{}}
}

func (m *memStorage) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, ok := m.items[key]
	if !ok {
		return nil, nil
	}
	return append([]byte(nil), value...), nil
}

func (m *memStorage) Set(_ context.Context, key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.setErr != nil {
		return m.setErr
	}
	m.items[key] = append([]byte(nil), value...)
	return nil
}

func (m *memStorage) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, key)
	return nil
}

func (m *memStorage) Batch(ctx context.Context, ops ...*storage.Operation) error {
	for _, op := range ops {
		switch op.Type {
		case storage.Get:
			value, err := m.Get(ctx, op.Key)
			if err != nil {
				return err
			}
			op.Value = value
		case storage.Set:
			if err := m.Set(ctx, op.Key, op.Value); err != nil {
				return err
			}
		case storage.Delete:
			if err := m.Delete(ctx, op.Key); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown storage operation %d", op.Type)
		}
	}
	return nil
}

func (m *memStorage) Close(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

func (m *memStorage) values() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]byte, 0, len(m.items))
	for _, value := range m.items {
		out = append(out, append([]byte(nil), value...))
	}
	return out
}

func (m *memStorage) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.items))
	for key := range m.items {
		out = append(out, key)
	}
	return out
}

func dlqProc(t *testing.T, mode string, dl DeadLetterConfig, store storage.Client) *verifyProcessor {
	t.Helper()
	dl.Enabled = true
	if dl.KeyPrefix == "" {
		dl.KeyPrefix = "dlq/"
	}
	if dl.MaxEntrySizeBytes == 0 {
		dl.MaxEntrySizeBytes = defaultMaxEntrySizeBytes
	}
	p := newVerifyProc(t, &Config{
		FailureMode:         mode,
		VerificationProfile: "default",
		DeadLetter:          dl,
	}, &staticProvider{hmacKey: []byte("test-hmac")})
	p.storageClient = store
	return p
}

func failedLogs(id, body string) plog.Logs {
	attrs := map[string]string{}
	if id != "" {
		attrs[attrRecordID] = id
	}
	return makeLogs(body, attrs, algorithmHMACSHA256, "", "")
}

func TestDeadLetterWritesFailure(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink

	ld := failedLogs("rec-1", "missing-body")
	require.NoError(t, p.ConsumeLogs(t.Context(), ld))
	require.Equal(t, 1, sink.LogRecordCount())

	values := store.values()
	require.Len(t, values, 1)
	var entry deadLetterEntry
	require.NoError(t, json.Unmarshal(values[0], &entry))
	assert.Equal(t, reasonMissingIntegrityValue, entry.Reason)
	assert.Equal(t, failureModeMark, entry.FailureMode)
	assert.Equal(t, "default", entry.Profile)
	assert.Equal(t, "rec-1", entry.LogID)
	assert.Equal(t, algorithmHMACSHA256, entry.Algorithm)
	assert.False(t, entry.Truncated)
	assert.Contains(t, string(entry.Logs), "missing-body")
	assert.NotContains(t, string(entry.Logs), "audit.integrity.algorithm")
}

func TestDeadLetterSkipsSuccessfulRecord(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeStrict, DeadLetterConfig{}, store)
	hmacKey := []byte("test-hmac")
	ld := makeLogs("ok", nil, algorithmHMACSHA256, "", "")
	lr := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	payload, err := p.serializeLogRecord(lr)
	require.NoError(t, err)
	mac := hmac.New(sha256.New, hmacKey)
	_, err = mac.Write(payload)
	require.NoError(t, err)
	lr.Attributes().PutStr(attrIntegrityValue, base64.StdEncoding.EncodeToString(mac.Sum(nil)))

	require.NoError(t, p.ConsumeLogs(t.Context(), ld))
	assert.Empty(t, store.values())
}

func TestDeadLetterFilters(t *testing.T) {
	t.Run("reason", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{Reasons: []string{reasonIntegrityMismatch}}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))
		assert.Empty(t, store.values())
	})

	t.Run("failure mode", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{FailureModes: []string{failureModeDrop}}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))
		assert.Empty(t, store.values())
	})

	t.Run("include resource", func(t *testing.T) {
		store := newMemStorage()
		includeRecord := false
		includeResource := true
		p := dlqProc(t, failureModeMark, DeadLetterConfig{
			IncludeRecord:   &includeRecord,
			IncludeResource: &includeResource,
		}, store)
		ld := failedLogs("rec-1", "secret-body")
		ld.ResourceLogs().At(0).Resource().Attributes().PutStr("tenant", "acme")
		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		values := store.values()
		require.Len(t, values, 1)
		assert.Contains(t, string(values[0]), "acme")
		assert.NotContains(t, string(values[0]), "secret-body")
	})

	t.Run("omit record", func(t *testing.T) {
		store := newMemStorage()
		include := false
		p := dlqProc(t, failureModeStrict, DeadLetterConfig{IncludeRecord: &include}, store)
		err := p.ConsumeLogs(t.Context(), failedLogs("rec-1", "secret-body"))
		require.Error(t, err)
		assert.True(t, consumererror.IsPermanent(err))
		values := store.values()
		require.Len(t, values, 1)
		assert.NotContains(t, string(values[0]), "secret-body")
		assert.NotContains(t, string(values[0]), `"logs"`)
	})
}

func TestDeadLetterTruncatesOversizedEntry(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{MaxEntrySizeBytes: 400}, store)
	body := strings.Repeat("x", 2048)
	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", body)))
	values := store.values()
	require.Len(t, values, 1)
	var entry deadLetterEntry
	require.NoError(t, json.Unmarshal(values[0], &entry))
	assert.True(t, entry.Truncated)
	assert.Empty(t, entry.Logs)
	assert.NotContains(t, string(values[0]), body)
}

func TestDeadLetterStorageErrors(t *testing.T) {
	setErr := errors.New("storage down")

	t.Run("continue", func(t *testing.T) {
		store := newMemStorage()
		store.setErr = setErr
		p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
		sink := &consumertest.LogsSink{}
		p.nextConsumer = sink
		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))
		require.Equal(t, 1, sink.LogRecordCount())
		assert.Empty(t, store.values())
	})

	t.Run("continue logs once per batch", func(t *testing.T) {
		store := newMemStorage()
		store.setErr = setErr
		p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
		core, logs := observer.New(zap.ErrorLevel)
		p.settings.Logger = zap.New(core)
		ld := failedLogs("rec-1", "one")
		records := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
		records.AppendEmpty().Body().SetStr("two")
		records.AppendEmpty().Body().SetStr("three")

		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		entries := logs.All()
		require.Len(t, entries, 1)
		fields := entries[0].ContextMap()
		assert.Equal(t, int64(3), fields["failed_entries"])
		assert.Equal(t, reasonMissingIntegrityValue, fields["first_reason"])
		assert.Equal(t, setErr.Error(), fields["error"])
	})

	t.Run("fail closed", func(t *testing.T) {
		store := newMemStorage()
		store.setErr = setErr
		failClosed := true
		p := dlqProc(t, failureModeMark, DeadLetterConfig{FailOnStorageError: &failClosed}, store)
		sink := &consumertest.LogsSink{}
		p.nextConsumer = sink
		err := p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body"))
		require.ErrorIs(t, err, setErr)
		assert.Equal(t, 0, sink.LogRecordCount())
	})

	t.Run("fail closed leaves batch unstamped", func(t *testing.T) {
		store := newMemStorage()
		store.setErr = setErr
		failClosed := true
		p := dlqProc(t, failureModeMark, DeadLetterConfig{FailOnStorageError: &failClosed}, store)
		ld := failedLogs("rec-1", "body")
		err := p.ConsumeLogs(t.Context(), ld)
		require.ErrorIs(t, err, setErr)
		requireNoStatus(t, ld.ResourceLogs().At(0).Resource().Attributes())
		requireNoStatus(t, ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes())
	})
}

func TestDeadLetterDropStillStoresRecord(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeDrop, DeadLetterConfig{}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink

	err := p.ConsumeLogs(t.Context(), failedLogs("rec-1", "dropped-body"))
	require.Error(t, err)
	assert.True(t, consumererror.IsPermanent(err))
	assert.Equal(t, 0, sink.LogRecordCount())
	values := store.values()
	require.Len(t, values, 1)
	assert.Contains(t, string(values[0]), "dropped-body")
	assert.Contains(t, string(values[0]), failureModeDrop)
}

func tooLargeBatch() (plog.Logs, string) {
	longID := strings.Repeat("i", 2048)
	ld := failedLogs(longID, "big-body")
	second := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().AppendEmpty()
	second.Body().SetStr("small-body")
	second.Attributes().PutStr(attrRecordID, "small-id")
	return ld, longID
}

func TestDeadLetterTooLargeContinuesBatch(t *testing.T) {
	t.Run("fail closed", func(t *testing.T) {
		ld, longID := tooLargeBatch()
		store := newMemStorage()
		failClosed := true
		p := dlqProc(t, failureModeMark, DeadLetterConfig{
			MaxEntrySizeBytes:  minEntrySizeBytes,
			FailOnStorageError: &failClosed,
		}, store)
		sink := &consumertest.LogsSink{}
		p.nextConsumer = sink

		err := p.ConsumeLogs(t.Context(), ld)
		require.ErrorIs(t, err, errDeadLetterTooLarge)
		assert.True(t, consumererror.IsPermanent(err))
		assert.Equal(t, 0, sink.LogRecordCount())
		requireNoStatus(t, ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(1).Attributes())

		values := store.values()
		require.Len(t, values, 1)
		assert.Contains(t, string(values[0]), "small-id")
		assert.NotContains(t, string(values[0]), longID)
	})

	t.Run("fail open", func(t *testing.T) {
		ld, _ := tooLargeBatch()
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{MaxEntrySizeBytes: minEntrySizeBytes}, store)
		sink := &consumertest.LogsSink{}
		p.nextConsumer = sink

		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		require.Equal(t, 2, sink.LogRecordCount())
		values := store.values()
		require.Len(t, values, 1)
		assert.Contains(t, string(values[0]), "small-id")
	})
}

func TestDeadLetterKeyIncludesInstance(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
	ld := failedLogs("rec-1", "one")
	second := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().AppendEmpty()
	second.Body().SetStr("two")
	second.Attributes().PutStr(attrRecordID, "rec-2")

	require.NoError(t, p.ConsumeLogs(t.Context(), ld))
	keys := store.keys()
	require.Len(t, keys, 2)
	assert.NotEqual(t, keys[0], keys[1])
	_, err := hex.DecodeString(p.dlqInstance)
	require.NoError(t, err)
	assert.Len(t, p.dlqInstance, 16)
	for _, key := range keys {
		assert.True(t, strings.HasPrefix(key, "dlq/"+p.dlqInstance+"-"), key)
	}
}

func TestDeadLetterFileStorageNamespaces(t *testing.T) {
	t.Run("one processor shared by two pipelines", func(t *testing.T) {
		storageID, host, dir := newFileStorage(t)
		proc := startDeadLetterProc(t, component.MustNewID("verify"), storageID, host)
		require.NoError(t, proc.ConsumeLogs(t.Context(), failedLogs("rec-a", "pipeline-a")))
		require.NoError(t, proc.ConsumeLogs(t.Context(), failedLogs("rec-b", "pipeline-b")))

		bodies := deadLetterBodies(t, proc.storageClient)
		require.Len(t, bodies, 2)
		joined := strings.Join(bodies, "\n")
		assert.Contains(t, joined, "pipeline-a")
		assert.Contains(t, joined, "pipeline-b")
		assert.Equal(t, []string{"processor_verify__dead_letter"}, storageFiles(t, dir))
	})

	t.Run("two component ids", func(t *testing.T) {
		storageID, host, dir := newFileStorage(t)
		a := startDeadLetterProc(t, component.MustNewIDWithName("verify", "a"), storageID, host)
		b := startDeadLetterProc(t, component.MustNewIDWithName("verify", "b"), storageID, host)
		require.NoError(t, a.ConsumeLogs(t.Context(), failedLogs("rec-a", "body-a")))
		require.NoError(t, b.ConsumeLogs(t.Context(), failedLogs("rec-b", "body-b")))

		aBodies := deadLetterBodies(t, a.storageClient)
		bBodies := deadLetterBodies(t, b.storageClient)
		require.Len(t, aBodies, 1)
		require.Len(t, bBodies, 1)
		assert.Contains(t, aBodies[0], "body-a")
		assert.NotContains(t, aBodies[0], "body-b")
		assert.Contains(t, bBodies[0], "body-b")
		assert.NotContains(t, bBodies[0], "body-a")
		assert.ElementsMatch(t, []string{
			"processor_verify_a_dead_letter",
			"processor_verify_b_dead_letter",
		}, storageFiles(t, dir))
	})

	t.Run("second open of the same component id fails", func(t *testing.T) {
		storageID, host, dir := newFileStorage(t)
		id := component.MustNewID("verify")
		first := startDeadLetterProc(t, id, storageID, host)
		require.NoError(t, first.ConsumeLogs(t.Context(), failedLogs("rec-a", "kept")))

		second, err := NewFactory().CreateLogs(t.Context(), deadLetterSettings(id), deadLetterFileConfig(storageID), consumertest.NewNop())
		require.NoError(t, err)
		err = second.Start(t.Context(), host)
		require.Error(t, err)
		assert.ErrorContains(t, err, "dead letter storage")
		require.NoError(t, second.Shutdown(t.Context()))

		assert.Equal(t, []string{"processor_verify__dead_letter"}, storageFiles(t, dir))
		bodies := deadLetterBodies(t, first.storageClient)
		require.Len(t, bodies, 1)
		assert.Contains(t, bodies[0], "kept")
	})
}

func TestDeadLetterSameComponentInDistinctPipelines(t *testing.T) {
	storageID, host, dir := newFileStorage(t)
	id := component.MustNewID("verify")
	cfg := deadLetterFileConfig(storageID)
	require.NoError(t, cfg.Validate())

	procs := make([]*verifyProcessor, 0, 2)
	for _, name := range []string{"a", "b"} {
		settings := deadLetterSettings(id)
		settings.PipelineID = pipeline.NewIDWithName(pipeline.SignalLogs, name)
		proc, err := NewFactory().CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
		require.NoError(t, err)
		t.Cleanup(func() {
			require.NoError(t, proc.Shutdown(context.WithoutCancel(t.Context())))
		})
		require.NoError(t, proc.Start(t.Context(), host), "pipeline logs/%s should start", name)
		procs = append(procs, proc.(*verifyProcessor))
	}

	require.NoError(t, procs[0].ConsumeLogs(t.Context(), failedLogs("rec-a", "body-a")))
	require.NoError(t, procs[1].ConsumeLogs(t.Context(), failedLogs("rec-b", "body-b")))

	aBodies := deadLetterBodies(t, procs[0].storageClient)
	bBodies := deadLetterBodies(t, procs[1].storageClient)
	require.Len(t, aBodies, 1)
	require.Len(t, bBodies, 1)
	assert.Contains(t, aBodies[0], "body-a")
	assert.NotContains(t, aBodies[0], "body-b")
	assert.Contains(t, bBodies[0], "body-b")
	assert.NotContains(t, bBodies[0], "body-a")
	assert.ElementsMatch(t, []string{
		"processor_verify__dead_letter-logs~002Fa",
		"processor_verify__dead_letter-logs~002Fb",
	}, storageFiles(t, dir))
}

func TestDeadLetterFileStoragePersistsAcrossRestart(t *testing.T) {
	storageID, host, dir := newFileStorage(t)
	id := component.MustNewID("verify")
	first := startDeadLetterProc(t, id, storageID, host)
	require.NoError(t, first.ConsumeLogs(t.Context(), failedLogs("rec-1", "stored-body")))

	snapshot := map[string][]byte{}
	require.NoError(t, first.storageClient.(storage.Walker).Walk(t.Context(), func(key string, value []byte) ([]*storage.Operation, error) {
		snapshot[key] = append([]byte(nil), value...)
		return nil, nil
	}))
	require.Len(t, snapshot, 1)

	require.NoError(t, first.Shutdown(t.Context()))
	require.Nil(t, first.storageClient)

	second := startDeadLetterProc(t, id, storageID, host)
	reopened := map[string][]byte{}
	require.NoError(t, second.storageClient.(storage.Walker).Walk(t.Context(), func(key string, value []byte) ([]*storage.Operation, error) {
		reopened[key] = append([]byte(nil), value...)
		return nil, nil
	}))
	require.Equal(t, snapshot, reopened)
	for _, value := range reopened {
		assert.Contains(t, string(value), "rec-1")
		assert.Contains(t, string(value), "stored-body")
	}
	assert.Equal(t, []string{"processor_verify__dead_letter"}, storageFiles(t, dir))
}

func newFileStorage(t *testing.T) (component.ID, component.Host, string) {
	t.Helper()
	dir := t.TempDir()
	factory := filestorage.NewFactory()
	cfg := factory.CreateDefaultConfig().(*filestorage.Config)
	cfg.Directory = dir
	cfg.Timeout = 200 * time.Millisecond
	ext, err := factory.Create(t.Context(), extensiontest.NewNopSettings(factory.Type()), cfg)
	require.NoError(t, err)
	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, ext.Shutdown(context.WithoutCancel(t.Context())))
	})
	id := component.MustNewID("file_storage")
	return id, storagetest.NewStorageHost().WithExtension(id, ext), dir
}

func deadLetterFileConfig(storageID component.ID) *Config {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.FailureMode = failureModeMark
	cfg.VerificationProfile = "default"
	cfg.KeySource = KeySourceConfig{Type: keySourceFile, File: &FileKeyConfig{HMACKey: "testdata/dev_hmac_key.txt"}}
	cfg.DeadLetter.Enabled = true
	cfg.DeadLetter.StorageID = new(storageID)
	return cfg
}

func deadLetterSettings(id component.ID) processor.Settings {
	settings := processortest.NewNopSettings(typ)
	settings.ID = id
	return settings
}

func startDeadLetterProc(t *testing.T, id, storageID component.ID, host component.Host) *verifyProcessor {
	t.Helper()
	cfg := deadLetterFileConfig(storageID)
	require.NoError(t, cfg.Validate())
	proc, err := NewFactory().CreateLogs(t.Context(), deadLetterSettings(id), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, proc.Start(t.Context(), host))
	t.Cleanup(func() {
		require.NoError(t, proc.Shutdown(context.WithoutCancel(t.Context())))
	})
	return proc.(*verifyProcessor)
}

func deadLetterBodies(t *testing.T, client storage.Client) []string {
	t.Helper()
	var bodies []string
	require.NoError(t, client.(storage.Walker).Walk(t.Context(), func(_ string, value []byte) ([]*storage.Operation, error) {
		bodies = append(bodies, string(value))
		return nil, nil
	}))
	return bodies
}

func storageFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names
}

func TestDeadLetterRequiresClient(t *testing.T) {
	failClosed := true
	p := dlqProc(t, failureModeStrict, DeadLetterConfig{FailOnStorageError: &failClosed}, nil)
	err := p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body"))
	require.ErrorIs(t, err, errDeadLetterClient)
}

func TestDeadLetterStartShutdown(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.FailureMode = failureModeMark
	cfg.VerificationProfile = "default"
	cfg.KeySource = KeySourceConfig{Type: keySourceFile, File: &FileKeyConfig{HMACKey: "testdata/dev_hmac_key.txt"}}
	cfg.DeadLetter.Enabled = true
	cfg.DeadLetter.StorageID = new(storagetest.NewStorageID("dlq"))
	cfg.DeadLetter.KeyPrefix = "audit/"
	require.NoError(t, cfg.Validate())

	sink := &consumertest.LogsSink{}
	proc, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(typ), cfg, sink)
	require.NoError(t, err)

	require.Error(t, proc.Start(t.Context(), storagetest.NewStorageHost()))

	nonStorage := storagetest.NewStorageHost().WithNonStorageExtension("other")
	cfg.DeadLetter.StorageID = new(storagetest.NewNonStorageID("other"))
	proc, err = factory.CreateLogs(t.Context(), processortest.NewNopSettings(typ), cfg, sink)
	require.NoError(t, err)
	require.Error(t, proc.Start(t.Context(), nonStorage))

	cfg.DeadLetter.StorageID = new(storagetest.NewStorageID("dlq"))
	proc, err = factory.CreateLogs(t.Context(), processortest.NewNopSettings(typ), cfg, sink)
	require.NoError(t, err)
	host := storagetest.NewStorageHost().WithInMemoryStorageExtension("dlq")
	require.NoError(t, proc.Start(t.Context(), host))

	ld := failedLogs("rec-9", "stored-body")
	require.NoError(t, proc.ConsumeLogs(t.Context(), ld))
	require.Equal(t, 1, sink.LogRecordCount())

	vp := proc.(*verifyProcessor)
	var stored [][]byte
	require.NoError(t, vp.storageClient.(storage.Walker).Walk(t.Context(), func(key string, value []byte) ([]*storage.Operation, error) {
		if strings.HasPrefix(key, "audit/") {
			stored = append(stored, append([]byte(nil), value...))
		}
		return nil, nil
	}))
	require.Len(t, stored, 1)
	assert.Contains(t, string(stored[0]), "rec-9")
	assert.Contains(t, string(stored[0]), "stored-body")

	require.NoError(t, proc.Shutdown(t.Context()))
	require.Nil(t, vp.storageClient)
	require.NoError(t, proc.Shutdown(t.Context()))
}

func TestDeadLetterOversizedRecordMemoryBound(t *testing.T) {
	const bodySize = 16 << 20
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{MaxEntrySizeBytes: minEntrySizeBytes}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink
	ld := failedLogs("rec-1", strings.Repeat("x", bodySize))

	assertDeadLetterMemoryBound(t, p, sink, store, ld, bodySize, "body")
}

func TestDeadLetterOversizedScopeMemoryBound(t *testing.T) {
	const attrSize = 16 << 20
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{MaxEntrySizeBytes: minEntrySizeBytes}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink
	ld := failedLogs("rec-1", "small")
	ld.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes().PutStr("blob", strings.Repeat("s", attrSize))

	assertDeadLetterMemoryBound(t, p, sink, store, ld, attrSize, "scope")
}

func TestDeadLetterOversizedResourceMemoryBound(t *testing.T) {
	const attrSize = 16 << 20
	store := newMemStorage()
	includeResource := true
	p := dlqProc(t, failureModeMark, DeadLetterConfig{
		IncludeResource:   &includeResource,
		MaxEntrySizeBytes: minEntrySizeBytes,
	}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink
	ld := failedLogs("rec-1", "small")
	ld.ResourceLogs().At(0).Resource().Attributes().PutStr("blob", strings.Repeat("r", attrSize))

	assertDeadLetterMemoryBound(t, p, sink, store, ld, attrSize, "resource")
}

func TestDeadLetterOversizedEmptyScopeSliceMemoryBound(t *testing.T) {
	const emptyCount = 65536
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{MaxEntrySizeBytes: minEntrySizeBytes}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink
	ld := failedLogs("rec-1", "small")
	empties := ld.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes().PutEmptySlice("empties")
	for range emptyCount {
		empties.AppendEmpty().SetStr("")
	}

	assertDeadLetterMemoryBound(t, p, sink, store, ld, emptyCount, "empty-scope-slice")
}

func TestDeadLetterPartitionByStreamOversizedResourceMemoryBound(t *testing.T) {
	const attrSize = 16 << 20
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{
		PartitionByStream: true,
		MaxEntrySizeBytes: minEntrySizeBytes,
	}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink
	ld := failedLogs("rec-1", "small")
	ld.ResourceLogs().At(0).Resource().Attributes().PutStr("blob", strings.Repeat("r", attrSize))
	second := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().AppendEmpty()
	second.Body().SetStr("small-2")
	second.Attributes().PutStr(attrRecordID, "rec-2")

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := p.ConsumeLogs(t.Context(), ld)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)

	grown := after.TotalAlloc - before.TotalAlloc
	t.Logf("resource=%d MiB records=2 total_alloc_delta=%d KiB", attrSize>>20, grown>>10)
	assert.Less(t, grown, uint64(2<<20), "stream hashing must not copy the oversized resource for every failed record")
	assert.Equal(t, 2, sink.LogRecordCount())
	entries := decodeEntries(t, store)
	require.Len(t, entries, 2)
	for _, entry := range entries {
		assert.False(t, entry.Truncated)
		assert.NotContains(t, string(entry.Logs), "rrrr")
	}
}

func TestDeadLetterStreamIDMemoryBound(t *testing.T) {
	const attrSize = 16 << 20
	ld := failedLogs("rec-1", "small")
	ld.ResourceLogs().At(0).Resource().Attributes().PutStr("blob", strings.Repeat("r", attrSize))

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	id := deadLetterStreamID(ld.ResourceLogs().At(0).Resource())
	runtime.ReadMemStats(&after)

	grown := after.TotalAlloc - before.TotalAlloc
	t.Logf("resource=%d MiB total_alloc_delta=%d KiB", attrSize>>20, grown>>10)
	assert.Len(t, id, 2*deadLetterHashBytes)
	assert.Less(t, grown, uint64(2<<20), "stream hashing must not allocate a full copy of the resource attributes")
}

func TestDeadLetterStreamIDMemoryBoundByShape(t *testing.T) {
	const elements = 65536
	for name, fill := range map[string]func(pcommon.Map){
		"large bytes value": func(attrs pcommon.Map) {
			attrs.PutEmptyBytes("blob").FromRaw(make([]byte, 16<<20))
		},
		"many empty strings": func(attrs pcommon.Map) {
			vals := attrs.PutEmptySlice("vals")
			vals.EnsureCapacity(elements)
			for range elements {
				vals.AppendEmpty().SetStr("")
			}
		},
		"many ints": func(attrs pcommon.Map) {
			vals := attrs.PutEmptySlice("vals")
			vals.EnsureCapacity(elements)
			for i := range elements {
				vals.AppendEmpty().SetInt(int64(i))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			res := pcommon.NewResource()
			fill(res.Attributes())

			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			id := deadLetterStreamID(res)
			runtime.ReadMemStats(&after)

			grown := after.TotalAlloc - before.TotalAlloc
			t.Logf("total_alloc_delta=%d KiB", grown>>10)
			assert.Len(t, id, 2*deadLetterHashBytes)
			assert.Less(t, grown, uint64(1<<20))
		})
	}
}

func BenchmarkDeadLetterStreamIDWideMap(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			res := pcommon.NewResource()
			res.Attributes().EnsureCapacity(n)
			for i := range n {
				res.Attributes().PutInt("key-"+strconv.Itoa(i), int64(i))
			}
			b.ReportAllocs()
			for b.Loop() {
				deadLetterStreamID(res)
			}
		})
	}
}

func TestSnapshotLogsTooLargeEmptyStringsAndNesting(t *testing.T) {
	t.Run("empty scope strings exceed the budget", func(t *testing.T) {
		ld := failedLogs("rec-1", "small")
		empties := ld.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes().PutEmptySlice("empties")
		for range 2048 {
			empties.AppendEmpty().SetStr("")
		}
		rl, sl, lr := firstRecord(ld)
		assert.True(t, snapshotLogsTooLarge(rl, sl, lr, false, true, minEntrySizeBytes))
	})

	t.Run("deep nesting exceeds the budget", func(t *testing.T) {
		ld := failedLogs("rec-1", "small")
		attrs := ld.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes()
		nested := attrs.PutEmptyMap("n")
		for range deadLetterMaxSnapshotDepth + 2 {
			nested = nested.PutEmptyMap("n")
		}
		nested.PutStr("leaf", "x")
		rl, sl, lr := firstRecord(ld)
		assert.True(t, snapshotLogsTooLarge(rl, sl, lr, false, true, defaultMaxEntrySizeBytes))
	})
}

func TestDeadLetterOversizedResourceIgnoredWhenExcluded(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{MaxEntrySizeBytes: defaultMaxEntrySizeBytes}, store)
	ld := failedLogs("rec-1", "small-body")
	ld.ResourceLogs().At(0).Resource().Attributes().PutStr("blob", strings.Repeat("r", 2<<20))

	require.NoError(t, p.ConsumeLogs(t.Context(), ld))

	entries := decodeEntries(t, store)
	require.Len(t, entries, 1)
	assert.False(t, entries[0].Truncated)
	assert.Contains(t, string(entries[0].Logs), "small-body")
	assert.NotContains(t, string(entries[0].Logs), "rrrr")
}

func assertDeadLetterMemoryBound(t *testing.T, p *verifyProcessor, sink *consumertest.LogsSink, store *memStorage, ld plog.Logs, payloadSize int, payloadName string) {
	t.Helper()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := p.ConsumeLogs(t.Context(), ld)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)

	grown := after.TotalAlloc - before.TotalAlloc
	t.Logf("%s=%d MiB total_alloc_delta=%d KiB", payloadName, payloadSize>>20, grown>>10)
	assert.Less(t, grown, uint64(2<<20), "ConsumeLogs must not allocate near the oversized payload size when dead-lettering")
	assert.Equal(t, 1, sink.LogRecordCount())
	entries := decodeEntries(t, store)
	require.Len(t, entries, 1)
	assert.True(t, entries[0].Truncated)
	assert.Empty(t, entries[0].Logs)
	assert.Equal(t, "rec-1", entries[0].LogID)
}

func TestDeadLetterWriteErrorsKeepsFirstTooLarge(t *testing.T) {
	var errs deadLetterWriteErrors
	other := errors.New("storage down")
	first := deadLetterEntryTooLarge(2048, minEntrySizeBytes)
	errs.add(reasonMissingIntegrityValue, other)
	errs.add(reasonIntegrityMismatch, first)
	errs.add(reasonMissingAlgorithm, deadLetterEntryTooLarge(4096, minEntrySizeBytes))

	assert.Equal(t, 3, errs.count)
	assert.Equal(t, 2, errs.tooLarge)
	assert.Equal(t, other, errs.first)
	assert.Equal(t, reasonMissingIntegrityValue, errs.firstReason)
	assert.Equal(t, first, errs.firstLarge)
}

func TestDeadLetterTooLargeReportsCount(t *testing.T) {
	longID := strings.Repeat("i", 2048)
	ld := failedLogs(longID, "one")
	second := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().AppendEmpty()
	second.Body().SetStr("two")
	second.Attributes().PutStr(attrRecordID, longID)

	failClosed := true
	p := dlqProc(t, failureModeMark, DeadLetterConfig{
		MaxEntrySizeBytes:  minEntrySizeBytes,
		FailOnStorageError: &failClosed,
	}, newMemStorage())

	err := p.ConsumeLogs(t.Context(), ld)
	require.ErrorIs(t, err, errDeadLetterTooLarge)
	assert.True(t, consumererror.IsPermanent(err))
	assert.Contains(t, err.Error(), "2 entries too large")
}

func decodeEntries(t *testing.T, store *memStorage) []deadLetterEntry {
	t.Helper()
	values := store.values()
	entries := make([]deadLetterEntry, 0, len(values))
	for _, v := range values {
		var entry deadLetterEntry
		require.NoError(t, json.Unmarshal(v, &entry))
		entries = append(entries, entry)
	}
	return entries
}

func firstRecord(ld plog.Logs) (plog.ResourceLogs, plog.ScopeLogs, plog.LogRecord) {
	rl := ld.ResourceLogs().At(0)
	sl := rl.ScopeLogs().At(0)
	return rl, sl, sl.LogRecords().At(0)
}

func TestDeadLetterIndexesAcrossResourcesAndScopes(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
	ld := failedLogs("a", "a")
	rl2 := ld.ResourceLogs().AppendEmpty()
	ld.ResourceLogs().At(0).Resource().CopyTo(rl2.Resource())
	rl2.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("x")
	sl2 := rl2.ScopeLogs().AppendEmpty()
	sl2.LogRecords().AppendEmpty().Body().SetStr("y")
	sl2.LogRecords().AppendEmpty().Body().SetStr("z")

	require.NoError(t, p.ConsumeLogs(t.Context(), ld))

	got := make([]string, 0, 4)
	for _, e := range decodeEntries(t, store) {
		got = append(got, fmt.Sprintf("%d,%d,%d", e.ResourceIndex, e.ScopeIndex, e.RecordIndex))
	}
	assert.ElementsMatch(t, []string{"0,0,0", "1,0,0", "1,1,0", "1,1,1"}, got)
}

func TestDeadLetterSnapshotOmitsStampsFromCurrentRun(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
	ld := failedLogs("rec-1", "body")

	require.NoError(t, p.ConsumeLogs(t.Context(), ld))

	_, stamped := ld.ResourceLogs().At(0).Resource().Attributes().Get(attrVerificationStatus)
	require.True(t, stamped)
	values := store.values()
	require.Len(t, values, 1)
	assert.NotContains(t, string(values[0]), attrVerificationPrefix)
}

func TestDeadLetterFailClosedKeepsBatchIntact(t *testing.T) {
	store := newMemStorage()
	store.setErr = errors.New("storage down")
	failClosed := true
	p := dlqProc(t, failureModeDrop, DeadLetterConfig{FailOnStorageError: &failClosed}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink
	ld := failedLogs("rec-1", "body")

	err := p.ConsumeLogs(t.Context(), ld)

	require.ErrorIs(t, err, store.setErr)
	assert.False(t, consumererror.IsPermanent(err))
	assert.Equal(t, 1, ld.LogRecordCount())
	assert.Equal(t, 0, sink.LogRecordCount())
}

func TestDeadLetterRetryStoresDuplicateEntries(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)

	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))
	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))

	assert.Len(t, store.keys(), 2)
}

func TestDeadLetterStrictOversizeFailOpenReturnsVerificationError(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeStrict, DeadLetterConfig{MaxEntrySizeBytes: minEntrySizeBytes}, store)
	ld := failedLogs(strings.Repeat("i", 2048), "body")

	err := p.ConsumeLogs(t.Context(), ld)

	require.Error(t, err)
	assert.True(t, consumererror.IsPermanent(err))
	assert.ErrorContains(t, err, "verification failed")
	assert.NotErrorIs(t, err, errDeadLetterTooLarge)
	assert.Empty(t, store.values())
}

func TestDeadLetterResourceKeyMaterialMismatch(t *testing.T) {
	newBatch := func() plog.Logs {
		ld := makeLogs("a", nil, algorithmRS256, "", "")
		ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().AppendEmpty().Body().SetStr("b")
		return ld
	}

	t.Run("every record of the resource is stored", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), newBatch()))
		entries := decodeEntries(t, store)
		require.Len(t, entries, 2)
		for _, e := range entries {
			assert.Equal(t, reasonKeyMaterialMismatch, e.Reason)
			assert.Equal(t, algorithmRS256, e.Algorithm)
			assert.NotEmpty(t, e.Error)
		}
	})

	t.Run("matching reason filter", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{Reasons: []string{reasonKeyMaterialMismatch}}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), newBatch()))
		assert.Len(t, store.values(), 2)
	})

	t.Run("other reason filter", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{Reasons: []string{reasonIntegrityMismatch}}, store)
		require.NoError(t, p.ConsumeLogs(t.Context(), newBatch()))
		assert.Empty(t, store.values())
	})
}

func TestDeadLetterNonStringRecordIDIsEmpty(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
	ld := failedLogs("", "body")
	_, _, lr := firstRecord(ld)
	lr.Attributes().PutInt(attrRecordID, 7)

	require.NoError(t, p.ConsumeLogs(t.Context(), ld))

	entries := decodeEntries(t, store)
	require.Len(t, entries, 1)
	assert.Empty(t, entries[0].LogID)
	assert.Equal(t, reasonMissingIntegrityValue, entries[0].Reason)
}

func TestDeadLetterPayloadSizeBoundary(t *testing.T) {
	rl, sl, lr := firstRecord(failedLogs("rec-1", strings.Repeat("b", 512)))
	fail := &verifyFailure{reason: reasonMissingIntegrityValue, err: errors.New("boom")}
	at := time.Unix(1700000000, 0).UTC()
	build := func(maxBytes int) ([]byte, error) {
		return buildDeadLetterPayload(DeadLetterConfig{MaxEntrySizeBytes: maxBytes}, failureModeMark, "default", rl, sl, lr, 0, 0, 0, algorithmHMACSHA256, "rec-1", fail, at)
	}

	full, err := build(defaultMaxEntrySizeBytes)
	require.NoError(t, err)
	var fullEntry deadLetterEntry
	require.NoError(t, json.Unmarshal(full, &fullEntry))
	require.False(t, fullEntry.Truncated)
	require.NotEmpty(t, fullEntry.Logs)

	exact, err := build(len(full))
	require.NoError(t, err)
	assert.Equal(t, full, exact)

	under, err := build(len(full) - 1)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(under), len(full)-1)
	var underEntry deadLetterEntry
	require.NoError(t, json.Unmarshal(under, &underEntry))
	assert.True(t, underEntry.Truncated)
	assert.Empty(t, underEntry.Logs)

	_, err = build(len(under) - 1)
	require.ErrorIs(t, err, errDeadLetterTooLarge)
}

func TestDeadLetterRecordFitsProtoButNotJSON(t *testing.T) {
	rl, sl, lr := firstRecord(failedLogs("rec-1", strings.Repeat("x", 2000)))
	protoSize := (&plog.ProtoMarshaler{}).LogRecordSize(lr)
	fail := &verifyFailure{reason: reasonMissingIntegrityValue}

	payload, err := buildDeadLetterPayload(DeadLetterConfig{MaxEntrySizeBytes: protoSize + 1}, failureModeMark, "default", rl, sl, lr, 0, 0, 0, "", "rec-1", fail, time.Now())

	require.NoError(t, err)
	assert.LessOrEqual(t, len(payload), protoSize+1)
	var entry deadLetterEntry
	require.NoError(t, json.Unmarshal(payload, &entry))
	assert.True(t, entry.Truncated)
	assert.Empty(t, entry.Logs)
}

func TestDeadLetterTruncatedEntryKeepsMetadata(t *testing.T) {
	rl, sl, lr := firstRecord(failedLogs("rec-1", strings.Repeat("x", 8192)))
	fail := &verifyFailure{reason: reasonIntegrityMismatch, err: errors.New("signature mismatch")}

	payload, err := buildDeadLetterPayload(DeadLetterConfig{MaxEntrySizeBytes: minEntrySizeBytes}, failureModeDrop, "strict-profile", rl, sl, lr, 2, 3, 4, algorithmHMACSHA256, "rec-1", fail, time.Now())

	require.NoError(t, err)
	var entry deadLetterEntry
	require.NoError(t, json.Unmarshal(payload, &entry))
	assert.True(t, entry.Truncated)
	assert.Empty(t, entry.Logs)
	assert.Equal(t, reasonIntegrityMismatch, entry.Reason)
	assert.Equal(t, "signature mismatch", entry.Error)
	assert.Equal(t, failureModeDrop, entry.FailureMode)
	assert.Equal(t, "strict-profile", entry.Profile)
	assert.Equal(t, "rec-1", entry.LogID)
	assert.Equal(t, 2, entry.ResourceIndex)
	assert.Equal(t, 3, entry.ScopeIndex)
	assert.Equal(t, 4, entry.RecordIndex)
	assert.Equal(t, algorithmHMACSHA256, entry.Algorithm)
	assert.NotEmpty(t, entry.RecordedAt)
}

func TestDeadLetterResourceOnlyIgnoresRecordSize(t *testing.T) {
	store := newMemStorage()
	includeRecord := false
	includeResource := true
	p := dlqProc(t, failureModeMark, DeadLetterConfig{
		IncludeRecord:     &includeRecord,
		IncludeResource:   &includeResource,
		MaxEntrySizeBytes: minEntrySizeBytes,
	}, store)
	ld := failedLogs("rec-1", strings.Repeat("h", 4<<20))
	ld.ResourceLogs().At(0).Resource().Attributes().PutStr("tenant", "acme")

	require.NoError(t, p.ConsumeLogs(t.Context(), ld))

	entries := decodeEntries(t, store)
	require.Len(t, entries, 1)
	assert.False(t, entries[0].Truncated)
	assert.Contains(t, string(entries[0].Logs), "acme")
	assert.NotContains(t, string(entries[0].Logs), "hhhh")
}

func TestDeadLetterFailClosedOversizeRecordTruncatesAndContinues(t *testing.T) {
	store := newMemStorage()
	failClosed := true
	p := dlqProc(t, failureModeMark, DeadLetterConfig{
		MaxEntrySizeBytes:  minEntrySizeBytes,
		FailOnStorageError: &failClosed,
	}, store)
	sink := &consumertest.LogsSink{}
	p.nextConsumer = sink

	require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", strings.Repeat("x", 64<<10))))

	assert.Equal(t, 1, sink.LogRecordCount())
	entries := decodeEntries(t, store)
	require.Len(t, entries, 1)
	assert.True(t, entries[0].Truncated)
	assert.Empty(t, entries[0].Logs)
}

func TestDeadLetterTooLargeThenStorageErrorReturnsStorageError(t *testing.T) {
	store := newMemStorage()
	store.setErr = errors.New("storage down")
	failClosed := true
	p := dlqProc(t, failureModeMark, DeadLetterConfig{
		MaxEntrySizeBytes:  minEntrySizeBytes,
		FailOnStorageError: &failClosed,
	}, store)
	ld := failedLogs(strings.Repeat("i", 2048), "first")
	second := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().AppendEmpty()
	second.Body().SetStr("second")
	second.Attributes().PutStr(attrRecordID, "small")

	err := p.ConsumeLogs(t.Context(), ld)

	require.ErrorIs(t, err, store.setErr)
	assert.NotErrorIs(t, err, errDeadLetterTooLarge)
	assert.False(t, consumererror.IsPermanent(err))
}

func TestDeadLetterConcurrentWritesUseUniqueKeys(t *testing.T) {
	store := newMemStorage()
	p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
	const workers = 8
	const batches = 25

	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for b := range batches {
				assert.NoError(t, p.ConsumeLogs(t.Context(), failedLogs(fmt.Sprintf("w%d-b%d", w, b), "body")))
			}
		})
	}
	wg.Wait()

	keys := store.keys()
	assert.Len(t, keys, workers*batches)
	unique := map[string]struct{}{}
	for _, k := range keys {
		unique[k] = struct{}{}
	}
	assert.Len(t, unique, workers*batches)
}

func TestDeadLetterAfterShutdown(t *testing.T) {
	t.Run("fail open", func(t *testing.T) {
		store := newMemStorage()
		p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
		sink := &consumertest.LogsSink{}
		p.nextConsumer = sink
		require.NoError(t, p.Shutdown(t.Context()))

		require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))

		assert.Equal(t, 1, sink.LogRecordCount())
		assert.Empty(t, store.values())
	})

	t.Run("fail closed", func(t *testing.T) {
		store := newMemStorage()
		failClosed := true
		p := dlqProc(t, failureModeMark, DeadLetterConfig{FailOnStorageError: &failClosed}, store)
		require.NoError(t, p.Shutdown(t.Context()))

		err := p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body"))

		require.ErrorIs(t, err, errDeadLetterClient)
		assert.False(t, consumererror.IsPermanent(err))
	})
}

func TestDeadLetterKeyPrefixVariants(t *testing.T) {
	for name, prefix := range map[string]string{
		"empty":         "",
		"nested":        "a/b/",
		"parent dots":   "../x/",
		"spaces":        "my dlq ",
		"unicode":       "ÐºÐ»ÑŽÑ‡/",
		"trailing dash": "dlq-",
	} {
		t.Run(name, func(t *testing.T) {
			store := newMemStorage()
			p := dlqProc(t, failureModeMark, DeadLetterConfig{}, store)
			p.config.DeadLetter.KeyPrefix = prefix

			require.NoError(t, p.ConsumeLogs(t.Context(), failedLogs("rec-1", "body")))

			keys := store.keys()
			require.Len(t, keys, 1)
			assert.True(t, strings.HasPrefix(keys[0], prefix+p.dlqInstance+"-"), keys[0])
		})
	}
}
