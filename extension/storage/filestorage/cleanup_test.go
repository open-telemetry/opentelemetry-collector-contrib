// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filestorage

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.etcd.io/bbolt"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.opentelemetry.io/collector/extension/xextension/storage"
)

func newCleanupTestStorage(t *testing.T, after time.Duration) *localFileStorage {
	f := NewFactory()
	cfg := f.CreateDefaultConfig().(*Config)
	cfg.Directory = t.TempDir()
	cfg.CleanupUnusedFilesAfter = after
	ext, err := f.Create(t.Context(), extensiontest.NewNopSettings(f.Type()), cfg)
	require.NoError(t, err)
	return ext.(*localFileStorage)
}

// age sets the time the file was last modified.
func age(t *testing.T, path string, modified time.Time) {
	require.NoError(t, os.Chtimes(path, modified, modified))
}

// writeDatabase creates a database file in the storage directory that was last modified at the given time.
func writeDatabase(t *testing.T, lfs *localFileStorage, name string, modified time.Time) string {
	path := filepath.Join(lfs.cfg.Directory, name)
	db, err := bbolt.Open(path, 0o600, nil)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	age(t, path, modified)
	return path
}

// writeFile creates a file that is not a database in the storage directory.
func writeFile(t *testing.T, lfs *localFileStorage, name string, modified time.Time) string {
	path := filepath.Join(lfs.cfg.Directory, name)
	require.NoError(t, os.WriteFile(path, []byte("data"), 0o600))
	age(t, path, modified)
	return path
}

func TestRemoveUnusedFiles(t *testing.T) {
	ctx := t.Context()
	lfs := newCleanupTestStorage(t, time.Hour)
	now := time.Now()
	old := now.Add(-2 * time.Hour)

	client, err := lfs.GetClient(ctx, component.KindReceiver, newTestEntity("open"), "")
	require.NoError(t, err)
	openFile := filepath.Join(lfs.cfg.Directory, "receiver_nop_open")
	age(t, openFile, old)

	unused := writeDatabase(t, lfs, "receiver_filelog_gone", old)
	unusedExporter := writeDatabase(t, lfs, "exporter_otlp_gone_queue", old)
	unusedHashed := writeDatabase(t, lfs, hash("receiver_with_a_long_name"), old)
	recent := writeDatabase(t, lfs, "receiver_filelog_recent", now.Add(-time.Minute))
	backup := writeDatabase(t, lfs, "receiver_filelog_gone.20260101T000000.000Z.backup", old)
	compactionTemp := writeDatabase(t, lfs, TempDbPrefix+"123", old)
	other := writeFile(t, lfs, "notes.txt", old)
	notDatabase := writeFile(t, lfs, "receiver_notes.txt", old)

	lfs.removeUnusedFiles(now)

	for _, removed := range []string{unused, unusedExporter, unusedHashed} {
		assert.NoFileExists(t, removed)
	}
	for _, kept := range []string{openFile, recent, backup, compactionTemp, other, notDatabase} {
		assert.FileExists(t, kept)
	}

	// Once its client is closed, the file of a component is removed like the others.
	require.NoError(t, client.Close(ctx))
	age(t, openFile, old)
	lfs.removeUnusedFiles(now)
	assert.NoFileExists(t, openFile)
}

func TestRemoveUnusedFilesKeepsFileOpenElsewhere(t *testing.T) {
	lfs := newCleanupTestStorage(t, time.Hour)
	old := time.Now().Add(-2 * time.Hour)
	path := writeDatabase(t, lfs, "receiver_filelog_other", old)

	// Another file_storage instance or another process that uses the same directory has the file open.
	db, err := bbolt.Open(path, 0o600, nil)
	require.NoError(t, err)
	age(t, path, old)

	lfs.removeUnusedFiles(time.Now())
	assert.FileExists(t, path)

	require.NoError(t, db.Close())
	lfs.removeUnusedFiles(time.Now())
	assert.NoFileExists(t, path)
}

func TestRemoveUnusedFilesClientHandover(t *testing.T) {
	ctx := t.Context()
	lfs := newCleanupTestStorage(t, time.Hour)
	entity := newTestEntity("restarted")
	path := filepath.Join(lfs.cfg.Directory, "receiver_nop_restarted")

	oldClient, err := lfs.GetClient(ctx, component.KindReceiver, entity, "")
	require.NoError(t, err)

	// A new client for the same component is requested while the old one is still open, as when a
	// receiver is restarted, and gets the file once the old client is closed.
	type result struct {
		client storage.Client
		err    error
	}
	newClient := make(chan result, 1)
	go func() {
		c, err := lfs.GetClient(ctx, component.KindReceiver, entity, "")
		newClient <- result{c, err}
	}()
	require.Eventually(t, func() bool {
		lfs.fileUsersMu.Lock()
		defer lfs.fileUsersMu.Unlock()
		return lfs.fileUsers[path] == 2
	}, 5*time.Second, time.Millisecond)
	require.NoError(t, oldClient.Close(ctx))
	got := <-newClient
	require.NoError(t, got.err)
	t.Cleanup(func() { require.NoError(t, got.client.Close(ctx)) })

	// The closing of the old client does not release the file of the new one.
	lfs.fileUsersMu.Lock()
	assert.Equal(t, 1, lfs.fileUsers[path])
	lfs.fileUsersMu.Unlock()
	age(t, path, time.Now().Add(-2*time.Hour))
	lfs.removeUnusedFiles(time.Now())
	assert.FileExists(t, path)
}

func TestRemoveUnusedFilesPeriodically(t *testing.T) {
	ctx := t.Context()
	lfs := newCleanupTestStorage(t, 100*time.Millisecond)
	require.NoError(t, lfs.Start(ctx, componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, lfs.Shutdown(ctx)) })

	client, err := lfs.GetClient(ctx, component.KindReceiver, newTestEntity("open"), "")
	require.NoError(t, err)
	openFile := filepath.Join(lfs.cfg.Directory, "receiver_nop_open")
	unused := writeDatabase(t, lfs, "receiver_filelog_gone", time.Now().Add(-time.Hour))

	require.Eventually(t, func() bool {
		_, err := os.Stat(unused)
		return os.IsNotExist(err)
	}, 5*time.Second, 10*time.Millisecond)
	assert.FileExists(t, openFile)

	require.NoError(t, client.Close(ctx))
	require.Eventually(t, func() bool {
		_, err := os.Stat(openFile)
		return os.IsNotExist(err)
	}, 5*time.Second, 10*time.Millisecond)
}

func TestRemoveUnusedFilesDisabledByDefault(t *testing.T) {
	ctx := t.Context()
	lfs := newCleanupTestStorage(t, 0)
	unused := writeDatabase(t, lfs, "receiver_filelog_gone", time.Now().Add(-24*time.Hour))

	require.NoError(t, lfs.Start(ctx, componenttest.NewNopHost()))
	assert.Nil(t, lfs.stopCleanup)
	require.NoError(t, lfs.Shutdown(ctx))
	assert.FileExists(t, unused)
}

func TestCleanupUnusedFilesAfterCannotBeNegative(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.Directory = t.TempDir()
	cfg.CleanupUnusedFilesAfter = -time.Second
	require.EqualError(t, cfg.Validate(), "cleanup_unused_files_after cannot be negative")
}
