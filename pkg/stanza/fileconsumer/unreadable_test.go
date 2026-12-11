// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileconsumer

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

// newObservedManager builds a Manager watching tempDir with a zap observer
// logger, starts it, and registers cleanup. It returns the manager and the
// observed log buffer.
func newObservedManager(t *testing.T, tempDir string) (*Manager, *observer.ObservedLogs) {
	t.Helper()

	operator, _ := testManager(t, NewConfig().includeDir(tempDir))

	core, obs := observer.New(zapcore.DebugLevel)
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zap.New(core)

	operator.set.Logger = set.Logger
	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	t.Cleanup(func() {
		require.NoError(t, operator.Stop())
	})
	return operator, obs
}

func countLogMessages(obs *observer.ObservedLogs, level zapcore.Level, msg string) int {
	count := 0
	entries := obs.All()
	for i := range entries {
		e := &entries[i]
		if e.Level == level && e.Message == msg {
			count++
		}
	}
	return count
}

// TestUnreadableFileLoggedOnce verifies that permission-denied errors when
// opening files are logged only once per file per process run, and that an
// informational message is emitted when the file later becomes readable.
func TestUnreadableFileLoggedOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission manipulation tests are not reliable on Windows")
	}

	t.Parallel()

	tempDir := t.TempDir()
	operator, obs := newObservedManager(t, tempDir)

	// Create a file and remove permissions so open will fail
	f := filetest.OpenTemp(t, tempDir)
	_, err := f.WriteString("abc\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.NoError(t, os.Chmod(f.Name(), 0))

	// First poll should attempt to open and log an error once
	operator.poll(t.Context())

	require.Eventually(t, func() bool {
		return len(operator.unreadable) == 1
	}, 2*time.Second, 10*time.Millisecond, "expected unreadable map to have one entry after first poll")
	require.Equal(t, 1, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable"),
		"expected exactly one 'Failed to open file - unreadable' error after first poll")

	// Second poll should not add another error-level log for the same path
	operator.poll(t.Context())

	require.Equal(t, 1, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable"),
		"expected still exactly one 'Failed to open file - unreadable' error after second poll")
	require.Len(t, operator.unreadable, 1, "expected unreadable map to still have one entry after second poll")

	// Now make the file readable again and poll; should emit an info message
	require.NoError(t, os.Chmod(f.Name(), 0o644))
	operator.poll(t.Context())

	require.Eventually(t, func() bool {
		return countLogMessages(obs, zapcore.InfoLevel, "Previously unreadable file is now readable") == 1
	}, 2*time.Second, 10*time.Millisecond, "expected info message when file becomes readable")
}

// TestNonPersistentErrorsAlwaysLogged verifies that errors which are not
// expected to persist (e.g., invalid arguments) are always logged and not
// suppressed by the once-per-path tracking used for persistent open errors.
func TestNonPersistentErrorsAlwaysLogged(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	operator, obs := newObservedManager(t, tempDir)

	// Directly call makeFingerprint with a path containing a NUL byte.
	// This produces an invalid-argument error, which is not a persistent
	// open error and must be logged on every call.
	invalidPath := tempDir + "/bad\x00file.log"

	// First call should log an error
	fp, file := operator.makeFingerprint(invalidPath)
	require.Nil(t, fp)
	require.Nil(t, file)

	require.Eventually(t, func() bool {
		return countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file") > 0
	}, 2*time.Second, 10*time.Millisecond, "expected an error log on first call for invalid path")

	countBeforeSecondCall := countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file")

	// Second call should also log an error (not suppressed like persistent errors)
	fp, file = operator.makeFingerprint(invalidPath)
	require.Nil(t, fp)
	require.Nil(t, file)

	require.Eventually(t, func() bool {
		return countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file") > countBeforeSecondCall
	}, 2*time.Second, 10*time.Millisecond, "expected another error log on second call for non-persistent errors")

	// Verify the unreadable map is empty (non-persistent errors shouldn't be tracked)
	require.Empty(t, operator.unreadable, "expected unreadable map to be empty for non-persistent errors")
}

// TestPersistentSymlinkOpenErrorLoggedOnce verifies that open errors caused
// by dangling symlinks (ENOENT) and symlink loops (ELOOP) are treated as
// persistent: logged once per path, tracked in the unreadable map, and
// reported when the path later becomes readable.
func TestPersistentSymlinkOpenErrorLoggedOnce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, dir string) (path string, wantErr error)
		recover func(t *testing.T, path string)
	}{
		{
			name: "dangling symlink",
			setup: func(t *testing.T, dir string) (string, error) {
				target := filepath.Join(dir, "missing-target.log")
				link := filepath.Join(dir, "dangling.log")
				if err := os.Symlink(target, link); err != nil {
					t.Skipf("cannot create symlink: %v", err)
				}
				// Sanity: Lstat sees the link itself, Stat and Open see ENOENT.
				info, err := os.Lstat(link)
				require.NoError(t, err)
				require.NotZero(t, info.Mode()&os.ModeSymlink)
				_, err = os.Stat(link)
				require.ErrorIs(t, err, fs.ErrNotExist)
				return link, fs.ErrNotExist
			},
			recover: func(t *testing.T, path string) {
				target, err := os.Readlink(path)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(target, []byte("abc\n"), 0o600))
			},
		},
		{
			name: "symlink loop",
			setup: func(t *testing.T, dir string) (string, error) {
				if runtime.GOOS == "windows" {
					t.Skip("Windows reports symlink loops as ERROR_CANT_RESOLVE_FILENAME, not ELOOP")
				}
				pathA := filepath.Join(dir, "a.log")
				pathB := filepath.Join(dir, "b.log")
				if err := os.Symlink(pathB, pathA); err != nil {
					t.Skipf("cannot create symlink: %v", err)
				}
				if err := os.Symlink(pathA, pathB); err != nil {
					t.Skipf("cannot create symlink: %v", err)
				}
				return pathA, syscall.ELOOP
			},
			recover: func(t *testing.T, path string) {
				// Replace the loop at path with a regular file.
				require.NoError(t, os.Remove(path))
				require.NoError(t, os.WriteFile(path, []byte("abc\n"), 0o600))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			operator, obs := newObservedManager(t, tempDir)

			path, wantErr := tt.setup(t, tempDir)

			// Sanity: opening the fixture produces the expected underlying error.
			_, openErr := os.Open(path)
			require.ErrorIs(t, openErr, wantErr)

			fp, file := operator.makeFingerprint(path)
			require.Nil(t, fp)
			require.Nil(t, file)

			require.Eventually(t, func() bool {
				return countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable") == 1
			}, 2*time.Second, 10*time.Millisecond, "expected exactly one 'Failed to open file - unreadable' error after first call")

			// Second call for the same path must not log another error
			fp, file = operator.makeFingerprint(path)
			require.Nil(t, fp)
			require.Nil(t, file)

			require.Len(t, operator.unreadable, 1, "expected unreadable map to track the path")
			require.Equal(t, 1, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable"),
				"expected still exactly one error after second call")

			// Make the path readable; expect recovery message and map cleanup.
			tt.recover(t, path)

			fp, file = operator.makeFingerprint(path)
			if file != nil {
				require.NoError(t, file.Close())
			}
			require.NotNil(t, fp, "expected fingerprint for newly readable file")

			require.Eventually(t, func() bool {
				return countLogMessages(obs, zapcore.InfoLevel, "Previously unreadable file is now readable") == 1
			}, 2*time.Second, 10*time.Millisecond, "expected info message when file becomes readable")
			require.Empty(t, operator.unreadable, "expected unreadable map entry removed after recovery")
		})
	}
}

// TestTransientMissingFileLoggedEveryTime verifies that ENOENT for a regular
// file that vanished (e.g. deleted between matching and opening) is transient:
// logged on every occurrence and never tracked in the unreadable map, so
// disappearing files cannot consume suppression capacity.
func TestTransientMissingFileLoggedEveryTime(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	operator, obs := newObservedManager(t, tempDir)

	missingPath := filepath.Join(tempDir, "missing.log")

	// Sanity: the path is absent for Lstat and Open alike.
	_, err := os.Lstat(missingPath)
	require.ErrorIs(t, err, fs.ErrNotExist)
	_, err = os.Open(missingPath)
	require.ErrorIs(t, err, fs.ErrNotExist)

	for range 2 {
		fp, file := operator.makeFingerprint(missingPath)
		require.Nil(t, fp)
		require.Nil(t, file)
	}

	require.Equal(t, 2, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file"),
		"expected a 'Failed to open file' error on every call for a missing regular file")
	require.Equal(t, 0, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable"),
		"expected no 'unreadable' suppression for a missing regular file")
	require.Empty(t, operator.unreadable, "expected unreadable map to stay empty for transient ENOENT")

	// Many distinct transient paths must not consume unreadable-map capacity.
	for i := range 20 {
		fp, file := operator.makeFingerprint(filepath.Join(tempDir, "gone-"+strconv.Itoa(i)+".log"))
		require.Nil(t, fp)
		require.Nil(t, file)
	}
	require.Empty(t, operator.unreadable, "expected unreadable map to remain empty after transient ENOENT churn")
}

// TestUnreadableEntriesEvictedForVanishedPaths verifies that unreadable
// entries are dropped once their path stops matching the include patterns,
// while entries for still-matching persistent failures are retained and stay
// suppressed. It also verifies a new persistent error is still logged once
// after the churn.
func TestUnreadableEntriesEvictedForVanishedPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission manipulation tests are not reliable on Windows")
	}

	t.Parallel()

	tempDir := t.TempDir()
	operator, obs := newObservedManager(t, tempDir)

	makeUnreadable := func(name string) string {
		path := filepath.Join(tempDir, name)
		require.NoError(t, os.WriteFile(path, []byte("abc\n"), 0o600))
		require.NoError(t, os.Chmod(path, 0))
		return path
	}

	// One persistent failure stays matched; three rotate away.
	persistent := makeUnreadable("persistent.log")
	vanishing := []string{
		makeUnreadable("gone-1.log"),
		makeUnreadable("gone-2.log"),
		makeUnreadable("gone-3.log"),
	}

	operator.poll(t.Context())
	require.Eventually(t, func() bool {
		return len(operator.unreadable) == 4
	}, 2*time.Second, 10*time.Millisecond, "expected all four unreadable paths tracked after first poll")

	// Remove the three files; the next poll must evict their entries.
	for _, path := range vanishing {
		require.NoError(t, os.Remove(path))
	}
	operator.poll(t.Context())

	require.Eventually(t, func() bool {
		_, ok := operator.unreadable[persistent]
		return len(operator.unreadable) == 1 && ok
	}, 2*time.Second, 10*time.Millisecond, "expected only the still-matching path to remain tracked")

	// The persistent failure must still be suppressed: no new error logs.
	require.Equal(t, 4, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable"),
		"expected no additional error logs for still-tracked persistent failures")

	// A new persistent error after the churn is still tracked and logged once.
	makeUnreadable("newbad.log")
	operator.poll(t.Context())

	require.Eventually(t, func() bool {
		_, ok := operator.unreadable[filepath.Join(tempDir, "newbad.log")]
		return ok && len(operator.unreadable) == 2
	}, 2*time.Second, 10*time.Millisecond, "expected new persistent error tracked after churn")
	require.Equal(t, 5, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable"),
		"expected the new persistent error to be logged exactly once")
}

// TestEvictStaleUnreadable verifies the eviction helper directly: entries for
// paths absent from the poll's matches are removed, matched entries are kept,
// and a map filled to the cap is fully drained by vanished paths so the cap
// cannot permanently disable suppression.
func TestEvictStaleUnreadable(t *testing.T) {
	t.Parallel()

	m := &Manager{unreadable: make(map[string]struct{})}
	for i := range maxUnreadableEntries + 10 {
		m.unreadable[strconv.Itoa(i)] = struct{}{}
	}
	// Entries for paths still matched are retained.
	m.unreadable["keep.log"] = struct{}{}

	m.evictStaleUnreadable([]string{"keep.log", "other.log"})

	require.Len(t, m.unreadable, 1)
	require.Contains(t, m.unreadable, "keep.log")

	// With no matches at all, every stale entry is dropped.
	m.evictStaleUnreadable(nil)
	require.Empty(t, m.unreadable)
}
