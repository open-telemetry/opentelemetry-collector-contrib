// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package fileconsumer

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"golang.org/x/sys/windows"
)

func TestIsPersistentOpenErrorWindows(t *testing.T) {
	loopPath := filepath.Join(t.TempDir(), "a.log")

	tests := []struct {
		name     string
		err      error
		path     string
		expected bool
	}{
		{
			name:     "cant resolve filename is persistent",
			err:      &fs.PathError{Op: "open", Path: loopPath, Err: windows.ERROR_CANT_RESOLVE_FILENAME},
			path:     loopPath,
			expected: true,
		},
		{
			name:     "wrapped cant resolve filename is persistent",
			err:      fmt.Errorf("open failed: %w", &fs.PathError{Op: "open", Path: loopPath, Err: windows.ERROR_CANT_RESOLVE_FILENAME}),
			path:     loopPath,
			expected: true,
		},
		{
			name:     "eloop is persistent",
			err:      &fs.PathError{Op: "open", Path: loopPath, Err: syscall.ELOOP},
			path:     loopPath,
			expected: true,
		},
		{
			name:     "unrelated windows error is not persistent",
			err:      &fs.PathError{Op: "open", Path: loopPath, Err: windows.ERROR_INVALID_FUNCTION},
			path:     loopPath,
			expected: false,
		},
		{
			name:     "generic error is not persistent",
			err:      errors.New("boom"),
			path:     loopPath,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, isPersistentOpenError(tt.err, tt.path))
		})
	}
}

// TestWindowsSymlinkLoopOpenErrorLoggedOnce verifies that a real symlink loop
// on Windows is classified as a persistent open error: logged once, tracked in
// the unreadable map, and reported when the path becomes readable. Creating
// symlinks requires elevated privileges or developer mode, so the test skips
// when the OS refuses.
func TestWindowsSymlinkLoopOpenErrorLoggedOnce(t *testing.T) {
	tempDir := t.TempDir()
	operator, obs := newObservedManager(t, tempDir)

	pathA := filepath.Join(tempDir, "a.log")
	pathB := filepath.Join(tempDir, "b.log")
	if err := os.Symlink(pathB, pathA); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if err := os.Symlink(pathA, pathB); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	// Sanity: opening the loop produces an error that must classify as persistent.
	_, openErr := openFile(pathA)
	require.Error(t, openErr)
	require.True(t, isPersistentOpenError(openErr, pathA),
		"expected symlink loop open error to be persistent, got %v", openErr)

	// Both links in the loop fail to open, so the first poll logs one
	// persistent error per path.
	operator.poll(t.Context())
	require.Equal(t, 2, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable"))
	require.Contains(t, operator.unreadable, pathA)
	require.Contains(t, operator.unreadable, pathB)

	operator.poll(t.Context())
	require.Equal(t, 2, countLogMessages(obs, zapcore.ErrorLevel, "Failed to open file - unreadable"),
		"persistent open error must only be logged once per path")

	// Replace pathA with a regular file; pathB resolves through it, so the
	// next poll must report recovery for both.
	require.NoError(t, os.Remove(pathA))
	require.NoError(t, os.WriteFile(pathA, []byte("abc\n"), 0o600))

	operator.poll(t.Context())
	require.Equal(t, 2, countLogMessages(obs, zapcore.InfoLevel, "Previously unreadable file is now readable"))
	require.Empty(t, operator.unreadable)
}
