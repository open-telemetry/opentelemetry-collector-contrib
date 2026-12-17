// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package fileconsumer

import (
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

func TestNormalizePath(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "Absolute path",
			input:    "/var/log/app.log",
			expected: "/var/log/app.log",
		},
		{
			name:     "Path with dots",
			input:    "/var/log/../log/app.log",
			expected: "/var/log/app.log",
		},
		{
			name:     "Relative path",
			input:    "./test/file.txt",
			expected: "test/file.txt",
		},
		{
			name:     "Path with trailing slash",
			input:    "/var/log/",
			expected: "/var/log",
		},
		{
			name:     "Path with multiple slashes",
			input:    "/var//log///app.log",
			expected: "/var/log/app.log",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, _ := normalizePath(tt.input)
			require.Equal(t, tt.expected, result)
		})
	}
}

// TestFIFOPollAndStopDoNotHang verifies that the background poller completes
// a poll matching both a FIFO and a regular file (the FIFO is skipped, the
// regular file is still read), and that Stop returns promptly afterwards
// instead of hanging on a poller blocked in open(2).
func TestFIFOPollAndStopDoNotHang(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.PollInterval = 10 * time.Millisecond
	operator, sink := testManager(t, cfg)

	logPath := filepath.Join(tempDir, "app.log")
	require.NoError(t, os.WriteFile(logPath, []byte("hello-fifo\n"), 0o600))
	fifoPath := filepath.Join(tempDir, "pipe.log")
	require.NoError(t, syscall.Mkfifo(fifoPath, 0o600))

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))

	// Receiving the token proves a full poll completed with the FIFO
	// present in the matched set; Stop must then return promptly instead
	// of hanging on a poller blocked in open(2).
	sink.ExpectToken(t, []byte("hello-fifo"))

	require.NoError(t, operator.Stop())
}

// TestSpecialFilesSkipped verifies that sockets and device files matched by
// the special-file mask are skipped before open, while the skip is logged at
// debug level and produces no fingerprint.
func TestSpecialFilesSkipped(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	sockPath := filepath.Join(tempDir, "sock.log")
	listener, err := net.Listen("unix", sockPath)
	require.NoError(t, err)
	defer func() { require.NoError(t, listener.Close()) }()

	// /dev/null is a character device on unix systems.
	devPath := "/dev/null"

	cfg := NewConfig().includeDir(tempDir)
	operator, _ := testManager(t, cfg)
	operator.unreadable = make(map[string]struct{})
	core, obs := observer.New(zapcore.DebugLevel)
	operator.set.Logger = zap.New(core)

	for _, path := range []string{sockPath, devPath} {
		fp, file := operator.makeFingerprint(path)
		require.Nil(t, fp, "expected no fingerprint for %s", path)
		require.Nil(t, file, "expected no open file for %s", path)
	}

	skipped := 0
	for _, e := range obs.All() {
		if e.Level == zapcore.DebugLevel && e.Message == "Skipping special file" {
			skipped++
		}
		require.NotEqual(t, zapcore.ErrorLevel, e.Level, "unexpected error log for special file")
	}
	require.Equal(t, 2, skipped, "expected socket and device to be skipped")
}

// TestSymlinkToRegularFileFingerprinted verifies that the special-file check
// follows symlinks: a symlink pointing at a regular file is still
// fingerprinted and opened normally.
func TestSymlinkToRegularFileFingerprinted(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	operator, _ := testManager(t, cfg)
	operator.unreadable = make(map[string]struct{})

	targetPath := filepath.Join(tempDir, "target.log")
	require.NoError(t, os.WriteFile(targetPath, []byte("abc\n"), 0o600))
	linkPath := filepath.Join(tempDir, "link.log")
	require.NoError(t, os.Symlink(targetPath, linkPath))

	fp, file := operator.makeFingerprint(linkPath)
	require.NotNil(t, fp, "expected fingerprint through symlink to regular file")
	require.NotNil(t, file)
	require.NoError(t, file.Close())
}

// TestMakeFingerprintWithInfoReusesProvidedStat verifies that a caller-provided
// os.FileInfo is used for the special-file check without any additional stat
// call, including through a symlink to a FIFO. Regular files are still opened
// and fingerprinted, missing files still surface the open error, and a nil
// info falls back to stat'ing the normalized path.
// Not parallel: it overrides the statFile seam.
func TestMakeFingerprintWithInfoReusesProvidedStat(t *testing.T) {
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	operator, _ := testManager(t, cfg)
	operator.unreadable = make(map[string]struct{})

	fifoPath := filepath.Join(tempDir, "pipe.log")
	require.NoError(t, syscall.Mkfifo(fifoPath, 0o600))
	fifoLink := filepath.Join(tempDir, "pipe-link.log")
	require.NoError(t, os.Symlink(fifoPath, fifoLink))
	logPath := filepath.Join(tempDir, "app.log")
	require.NoError(t, os.WriteFile(logPath, []byte("abc\n"), 0o600))

	orig := statFile
	var mu sync.Mutex
	stats := 0
	statFile = func(name string) (os.FileInfo, error) {
		mu.Lock()
		stats++
		mu.Unlock()
		return orig(name)
	}
	defer func() { statFile = orig }()

	// Provided FileInfo for a FIFO and a symlink to a FIFO: skipped with no stat.
	for _, p := range []string{fifoPath, fifoLink} {
		info, err := orig(p)
		require.NoError(t, err)
		fp, file := operator.makeFingerprintWithInfo(p, info)
		require.Nil(t, fp, "expected no fingerprint for %s", p)
		require.Nil(t, file, "expected no open file for %s", p)
	}
	require.Equal(t, 0, stats, "provided FileInfo must avoid the special-file stat")

	// Provided FileInfo for a regular file: opened and fingerprinted, no stat.
	info, err := orig(logPath)
	require.NoError(t, err)
	fp, file := operator.makeFingerprintWithInfo(logPath, info)
	require.NotNil(t, fp)
	require.NotNil(t, file)
	require.NoError(t, file.Close())
	require.Equal(t, 0, stats)

	// Nil FileInfo stats the normalized path once, then opens.
	fp, file = operator.makeFingerprint(logPath)
	require.NotNil(t, fp)
	require.NotNil(t, file)
	require.NoError(t, file.Close())
	require.Equal(t, 1, stats)

	// Missing file: stat fails, open fails, both handled without panic.
	fp, file = operator.makeFingerprintWithInfo(filepath.Join(tempDir, "missing.log"), nil)
	require.Nil(t, fp)
	require.Nil(t, file)
}
