// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileconsumer

import (
	"os"
	"runtime"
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

// TestUnreadableFileLoggedOnce verifies that permission-denied errors when
// opening files are logged only once per file per process run, and that an
// informational message is emitted when the file later becomes readable.
func TestUnreadableFileLoggedOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission manipulation tests are not reliable on Windows")
	}

	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	operator, _ := testManager(t, cfg)

	// Create a file and remove permissions so open will fail
	f := filetest.OpenTemp(t, tempDir)
	_, err := f.WriteString("abc\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.NoError(t, os.Chmod(f.Name(), 0))

	core, obs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = logger

	operator.set.Logger = set.Logger
	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	// First poll should attempt to open and log an error once
	operator.poll(t.Context())

	// Verify the unreadable map recorded the path and exactly one error was logged
	require.Eventually(t, func() bool {
		return len(operator.unreadable) == 1
	}, 2*time.Second, 10*time.Millisecond, "expected unreadable map to have one entry after first poll")

	require.Eventually(t, func() bool {
		countErrMsgs := 0
		for _, e := range obs.All() {
			if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file - unreadable" {
				countErrMsgs++
			}
		}
		return countErrMsgs == 1
	}, 2*time.Second, 10*time.Millisecond, "expected exactly one 'Failed to open file - unreadable' error after first poll")

	// Second poll should not add another error-level log for the same path
	operator.poll(t.Context())

	require.Eventually(t, func() bool {
		countErrMsgs := 0
		for _, e := range obs.All() {
			if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file - unreadable" {
				countErrMsgs++
			}
		}
		return countErrMsgs == 1
	}, 2*time.Second, 10*time.Millisecond, "expected still exactly one 'Failed to open file - unreadable' error after second poll")

	// Verify the unreadable map still contains the entry (no reinitialization)
	require.Len(t, operator.unreadable, 1, "expected unreadable map to still have one entry after second poll")

	// Now make the file readable again and poll; should emit an info message
	require.NoError(t, os.Chmod(f.Name(), 0o644))
	operator.poll(t.Context())

	require.Eventually(t, func() bool {
		for _, e := range obs.All() {
			if e.Level == zapcore.InfoLevel && e.Message == "Previously unreadable file is now readable" {
				return true
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "expected at least one info message when file becomes readable")
}

// TestNonPersistentErrorsAlwaysLogged verifies that errors which are not
// expected to persist (e.g., invalid arguments) are always logged and not
// suppressed by the once-per-path tracking used for persistent open errors.
func TestNonPersistentErrorsAlwaysLogged(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	operator, _ := testManager(t, cfg)

	core, obs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = logger

	operator.set.Logger = set.Logger
	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	// Directly call makeFingerprint with a path containing a NUL byte.
	// This produces an invalid-argument error, which is not a persistent
	// open error and must be logged on every call.
	invalidPath := tempDir + "/bad\x00file.log"

	// First call should log an error
	fp, file := operator.makeFingerprint(invalidPath)
	require.Nil(t, fp)
	require.Nil(t, file)

	require.Eventually(t, func() bool {
		for _, e := range obs.All() {
			if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file" {
				return true
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "expected an error log on first call for invalid path")

	countBeforeSecondCall := 0
	for _, e := range obs.All() {
		if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file" {
			countBeforeSecondCall++
		}
	}

	// Second call should also log an error (not suppressed like persistent errors)
	fp, file = operator.makeFingerprint(invalidPath)
	require.Nil(t, fp)
	require.Nil(t, file)

	require.Eventually(t, func() bool {
		countAfterSecondCall := 0
		for _, e := range obs.All() {
			if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file" {
				countAfterSecondCall++
			}
		}
		// Should have at least one more error than before
		return countAfterSecondCall > countBeforeSecondCall
	}, 2*time.Second, 10*time.Millisecond, "expected another error log on second call for non-persistent errors")

	// Verify the unreadable map is empty (non-persistent errors shouldn't be tracked)
	require.Empty(t, operator.unreadable, "expected unreadable map to be empty for non-persistent errors")
}

// TestNotExistErrorLoggedOnce verifies that a persistent ENOENT open error
// (e.g., a dangling symlink whose target does not exist) is logged only once
// per path and that an informational message is emitted when the path later
// becomes readable.
func TestNotExistErrorLoggedOnce(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	operator, _ := testManager(t, cfg)

	core, obs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = logger

	operator.set.Logger = set.Logger
	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	// A path that does not exist produces ENOENT on open. This simulates a
	// dangling symlink matched by the poll but whose target is missing.
	missingPath := tempDir + "/missing.log"

	fp, file := operator.makeFingerprint(missingPath)
	require.Nil(t, fp)
	require.Nil(t, file)

	require.Eventually(t, func() bool {
		count := 0
		for _, e := range obs.All() {
			if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file - unreadable" {
				count++
			}
		}
		return count == 1
	}, 2*time.Second, 10*time.Millisecond, "expected exactly one 'Failed to open file - unreadable' error after first call")

	// Second call for the same path must not log another error
	fp, file = operator.makeFingerprint(missingPath)
	require.Nil(t, fp)
	require.Nil(t, file)

	require.Eventually(t, func() bool {
		return len(operator.unreadable) == 1
	}, 2*time.Second, 10*time.Millisecond, "expected unreadable map to track the ENOENT path")

	countErrMsgs := 0
	for _, e := range obs.All() {
		if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file - unreadable" {
			countErrMsgs++
		}
	}
	require.Equal(t, 1, countErrMsgs, "expected still exactly one error after second call")

	// Create the file so the path becomes readable; expect recovery message
	require.NoError(t, os.WriteFile(missingPath, []byte("abc\n"), 0o644))

	fp, file = operator.makeFingerprint(missingPath)
	if file != nil {
		require.NoError(t, file.Close())
	}
	require.NotNil(t, fp, "expected fingerprint for newly readable file")

	require.Eventually(t, func() bool {
		for _, e := range obs.All() {
			if e.Level == zapcore.InfoLevel && e.Message == "Previously unreadable file is now readable" {
				return true
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "expected info message when file becomes readable")
	require.Empty(t, operator.unreadable, "expected unreadable map entry removed after recovery")
}

// TestSymlinkLoopLoggedOnce verifies that a symlink loop (ELOOP) is treated
// as a persistent open error and logged only once per path.
func TestSymlinkLoopLoggedOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}

	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	operator, _ := testManager(t, cfg)

	core, obs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)
	set := componenttest.NewNopTelemetrySettings()
	set.Logger = logger

	operator.set.Logger = set.Logger
	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	// Create a symlink loop: a.log -> b.log -> a.log
	pathA := tempDir + "/a.log"
	pathB := tempDir + "/b.log"
	require.NoError(t, os.Symlink(pathB, pathA))
	require.NoError(t, os.Symlink(pathA, pathB))

	fp, file := operator.makeFingerprint(pathA)
	require.Nil(t, fp)
	require.Nil(t, file)

	require.Eventually(t, func() bool {
		count := 0
		for _, e := range obs.All() {
			if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file - unreadable" {
				count++
			}
		}
		return count == 1
	}, 2*time.Second, 10*time.Millisecond, "expected exactly one 'Failed to open file - unreadable' error for symlink loop")

	// Second call for the same path must not log another error
	fp, file = operator.makeFingerprint(pathA)
	require.Nil(t, fp)
	require.Nil(t, file)

	countErrMsgs := 0
	for _, e := range obs.All() {
		if e.Level == zapcore.ErrorLevel && e.Message == "Failed to open file - unreadable" {
			countErrMsgs++
		}
	}
	require.Equal(t, 1, countErrMsgs, "expected still exactly one error after second call for symlink loop")
	require.Len(t, operator.unreadable, 1, "expected unreadable map to track the ELOOP path")
}
