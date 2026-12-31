// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileconsumer

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

const windowsOS = "windows"

func TestCopyTruncate(t *testing.T) {
	if runtime.GOOS == windowsOS {
		t.Skip("Rotation tests have been flaky on Windows. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/16331")
	}
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.PollInterval = 10 * time.Millisecond
	operator, sink := testManager(t, cfg)

	getMessage := func(f, k, m int) string { return fmt.Sprintf("file %d-%d, message %d", f, k, m) }
	fileName := func(f, k int) string { return filepath.Join(tempDir, fmt.Sprintf("file%d.rot%d.log", f, k)) }
	baseFileName := func(f int) string { return filepath.Join(tempDir, fmt.Sprintf("file%d.log", f)) }

	numFiles := 3
	numMessages := 300
	numRotations := 3

	expected := make([][]byte, 0, numFiles*numMessages*numRotations)
	for i := range numFiles {
		for j := range numMessages {
			for k := range numRotations {
				expected = append(expected, []byte(getMessage(i, k, j)))
			}
		}
	}

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	var wg sync.WaitGroup
	for fileNum := range numFiles {
		wg.Add(1)
		go func(fn int) {
			defer wg.Done()

			file := filetest.OpenFile(t, baseFileName(fn))
			for rotationNum := range numRotations {
				for messageNum := range numMessages {
					filetest.WriteString(t, file, getMessage(fn, rotationNum, messageNum)+"\n")
					time.Sleep(10 * time.Millisecond)
				}
				assert.NoError(t, file.Sync())
				_, err := file.Seek(0, 0)
				assert.NoError(t, err)
				dst := filetest.OpenFile(t, fileName(fn, rotationNum))
				_, err = io.Copy(dst, file)
				assert.NoError(t, err)
				assert.NoError(t, dst.Close())
				assert.NoError(t, file.Truncate(0))
				_, err = file.Seek(0, 0)
				assert.NoError(t, err)
			}
		}(fileNum)
	}

	sink.ExpectTokens(t, expected...)
	wg.Wait()
}

func TestMoveCreate(t *testing.T) {
	if runtime.GOOS == windowsOS {
		t.Skip("Rotation tests have been flaky on Windows. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/16331")
	}
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	getMessage := func(f, k, m int) string { return fmt.Sprintf("file %d-%d, message %d", f, k, m) }
	fileName := func(f, k int) string { return filepath.Join(tempDir, fmt.Sprintf("file%d.rot%d.log", f, k)) }
	baseFileName := func(f int) string { return filepath.Join(tempDir, fmt.Sprintf("file%d.log", f)) }

	numFiles := 3
	numMessages := 30
	numRotations := 3

	expected := make([][]byte, 0, numFiles*numMessages*numRotations)
	for i := range numFiles {
		for j := range numMessages {
			for k := range numRotations {
				expected = append(expected, []byte(getMessage(i, k, j)))
			}
		}
	}

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	var wg sync.WaitGroup
	for fileNum := range numFiles {
		wg.Add(1)
		go func(fn int) {
			defer wg.Done()

			for rotationNum := range numRotations {
				file := filetest.OpenFile(t, baseFileName(fn))
				for messageNum := range numMessages {
					filetest.WriteString(t, file, getMessage(fn, rotationNum, messageNum)+"\n")
					time.Sleep(10 * time.Millisecond)
				}
				assert.NoError(t, file.Close())
				assert.NoError(t, os.Rename(baseFileName(fn), fileName(fn, rotationNum)))
			}
		}(fileNum)
	}

	sink.ExpectTokens(t, expected...)
	wg.Wait()
}

func TestMoveFile(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	temp1 := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp1, "testlog1\n")
	temp1.Close()

	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog1"))

	// Wait until all goroutines are finished before renaming
	operator.wg.Wait()
	err := os.Rename(temp1.Name(), fmt.Sprintf("%s.2", temp1.Name()))
	require.NoError(t, err)

	operator.poll(t.Context())
	sink.ExpectNoCalls(t)
}

func TestTrackMovedAwayFiles(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	// Reading a file that was moved out of the matching pattern relies on keeping the
	// handle open between polls, which is opt-in on Windows.
	operator, sink := testManagerKeepFilesOpen(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	temp1 := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp1, "testlog1\n")
	temp1.Close()

	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog1"))

	// Wait until all goroutines are finished before renaming
	operator.wg.Wait()

	newDir := fmt.Sprintf("%s%s", tempDir[:len(tempDir)-1], "_new/")
	err := os.Mkdir(newDir, 0o777)
	require.NoError(t, err)
	newFileName := fmt.Sprintf("%s%s", newDir, "newfile.log")

	err = os.Rename(temp1.Name(), newFileName)
	require.NoError(t, err)

	movedFile, err := os.OpenFile(newFileName, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	filetest.WriteString(t, movedFile, "testlog2\n")
	// Close our write handle before the poll. On Windows os.OpenFile does not set
	// FILE_SHARE_DELETE, so leaving it open would block temp dir cleanup.
	require.NoError(t, movedFile.Close())
	operator.poll(t.Context())

	sink.ExpectToken(t, []byte("testlog2"))
}

// Check if we read log lines from a rotated file before lines from the newly created file
// Note that we don't guarantee ordering based on file identity - only that we read from rotated files first
func TestTrackRotatedFilesLogOrder(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	// Reading from a rotated-away file relies on keeping the handle open between
	// polls, which is opt-in on Windows.
	operator, sink := testManagerKeepFilesOpen(t, cfg)
	core, observedLogs := observer.New(zap.DebugLevel)
	logger := zap.New(core)
	operator.set.Logger = logger

	originalFile := filetest.OpenTemp(t, tempDir)
	orginalName := originalFile.Name()
	filetest.WriteString(t, originalFile, "testlog1\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectToken(t, []byte("testlog1"))
	filetest.WriteString(t, originalFile, "testlog2\n")
	originalFile.Close()

	newDir := fmt.Sprintf("%s%s", tempDir[:len(tempDir)-1], "_new/")
	require.NoError(t, os.Mkdir(newDir, 0o777))
	movedFileName := fmt.Sprintf("%s%s", newDir, "newfile.log")

	require.NoError(t, os.Rename(orginalName, movedFileName))

	newFile, err := os.OpenFile(orginalName, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	filetest.WriteString(t, newFile, "testlog3\n")
	// Close our write handle so it does not block temp dir cleanup on Windows,
	// where os.OpenFile does not set FILE_SHARE_DELETE.
	require.NoError(t, newFile.Close())

	sink.ExpectTokens(t, []byte("testlog2"), []byte("testlog3"))

	// verify that proper logging has taken place
	allLogs := observedLogs.All()
	foundLog := false
	for _, actualLog := range allLogs {
		if actualLog.Message == "File has been rotated(moved)" {
			foundLog = true
		}
	}
	assert.True(t, foundLog)
}

// When a file it rotated out of pattern via move/create, we should
// detect that our old handle is still valid attempt to read from it.
func TestRotatedOutOfPatternMoveCreate(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig()
	cfg.Include = append(cfg.Include, fmt.Sprintf("%s/*.log1", tempDir))
	cfg.StartAt = "beginning"
	// Detecting that our old handle is still valid after a file is rotated out of the
	// pattern relies on keeping the handle open between polls, which is opt-in on Windows.
	operator, sink := testManagerKeepFilesOpen(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()
	core, observedLogs := observer.New(zap.DebugLevel)
	logger := zap.New(core)
	operator.set.Logger = logger

	originalFile := filetest.OpenTempWithPattern(t, tempDir, "*.log1")
	originalFileName := originalFile.Name()

	filetest.WriteString(t, originalFile, "testlog1\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog1"))

	// write more log, before next poll() begins
	filetest.WriteString(t, originalFile, "testlog2\n")

	// move the file so it no longer matches
	require.NoError(t, originalFile.Close())
	require.NoError(t, os.Rename(originalFileName, originalFileName+".old"))

	newFile := filetest.OpenFile(t, originalFileName)
	_, err := newFile.WriteString("testlog4\ntestlog5\n")
	require.NoError(t, err)

	// poll again
	operator.poll(t.Context())

	// expect remaining log from old file as well as all from new file
	sink.ExpectTokens(t, []byte("testlog2"), []byte("testlog4"), []byte("testlog5"))

	// verify that proper logging has taken place
	allLogs := observedLogs.All()
	expectedLogs := map[string]string{
		"File has been rotated(moved)": "",
		"Reading lost file":            "",
	}
	foundLogs := 0
	for _, actualLog := range allLogs {
		if _, ok := expectedLogs[actualLog.Message]; ok {
			foundLogs++
		}
	}
	assert.Equal(t, 2, foundLogs)
}

func TestRotatedFileWithReplacedContent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfg := NewConfig()
	cfg.Include = []string{filepath.Join(dir, "*.log")}
	cfg.StartAt = "beginning"
	manager, sink := testManagerKeepFilesOpen(t, cfg)

	const prefix = "first\n"
	path := filepath.Join(dir, "app.log")
	require.NoError(t, os.WriteFile(path, []byte(prefix), 0o600))
	manager.poll(t.Context())
	sink.ExpectToken(t, []byte("first"))

	// The retained handle now points to different content outside the include pattern.
	require.NoError(t, os.Rename(path, path+".old"))
	require.NoError(t, os.WriteFile(path+".old", []byte("other\nreplacement\n"), 0o600))
	manager.poll(t.Context())
	sink.ExpectToken(t, []byte("replacement"))

	// The original fingerprint must keep its own position when the prefix reappears.
	stored := manager.tracker.GetMetadata()
	require.Len(t, stored, 1)
	assert.Equal(t, []byte(prefix), stored[0].Fingerprint.Bytes())
	assert.Equal(t, int64(len(prefix)), stored[0].Offset)
	assert.Equal(t, int64(1), stored[0].RecordNum)

	require.NoError(t, os.WriteFile(path, []byte(prefix+"next\n"), 0o600))
	manager.poll(t.Context())
	sink.ExpectToken(t, []byte("next"))
}

// When a file it rotated out of pattern via copy/truncate, we should
// detect that our old handle is stale and not attempt to read from it.
func TestRotatedOutOfPatternCopyTruncate(t *testing.T) {
	if runtime.GOOS == windowsOS {
		t.Skip("Rotation tests have been flaky on Windows. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/16331")
	}
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig()
	cfg.Include = append(cfg.Include, fmt.Sprintf("%s/*.log1", tempDir))
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()
	core, observedLogs := observer.New(zap.DebugLevel)
	logger := zap.New(core)
	operator.set.Logger = logger

	originalFile := filetest.OpenTempWithPattern(t, tempDir, "*.log1")
	filetest.WriteString(t, originalFile, "testlog1\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog1"))

	// write more log, before next poll() begins
	filetest.WriteString(t, originalFile, "testlog2\n")
	// copy the file to another file i.e. rotate, out of pattern
	newFile := filetest.OpenTempWithPattern(t, tempDir, "*.log2")
	_, err := originalFile.Seek(0, 0)
	require.NoError(t, err)
	_, err = io.Copy(newFile, originalFile)
	require.NoError(t, err)

	_, err = originalFile.Seek(0, 0)
	require.NoError(t, err)
	require.NoError(t, originalFile.Truncate(0))
	_, err = originalFile.WriteString("testlog4\ntestlog5\n")
	require.NoError(t, err)

	// poll again
	operator.poll(t.Context())

	sink.ExpectTokens(t, []byte("testlog4"), []byte("testlog5"))

	// verify that proper logging has taken place
	allLogs := observedLogs.All()
	foundLog := false
	for _, actualLog := range allLogs {
		if actualLog.Message == "File has been rotated(truncated)" {
			foundLog = true
		}
	}
	assert.True(t, foundLog)
}

// TruncateThenWrite tests that, after a file has been truncated,
// any new writes are picked up
func TestTruncateThenWrite(t *testing.T) {
	if runtime.GOOS == windowsOS {
		t.Skip("Rotation tests have been flaky on Windows. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/16331")
	}
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()
	core, observedLogs := observer.New(zap.DebugLevel)
	logger := zap.New(core)
	operator.set.Logger = logger

	temp1 := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp1, "testlog1\ntestlog2\n")

	operator.poll(t.Context())
	sink.ExpectTokens(t, []byte("testlog1"), []byte("testlog2"))

	require.NoError(t, temp1.Truncate(0))
	_, err := temp1.Seek(0, 0)
	require.NoError(t, err)

	filetest.WriteString(t, temp1, "testlog3\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog3"))
	sink.ExpectNoCalls(t)

	// verify that proper logging has taken place
	allLogs := observedLogs.All()
	foundLog := false
	for _, actualLog := range allLogs {
		if actualLog.Message == "File has been rotated(truncated)" {
			foundLog = true
		}
	}
	assert.True(t, foundLog)
}

// CopyTruncateWriteBoth tests that when a file is copied
// with unread logs on the end, then the original is truncated,
// we get the unread logs on the copy as well as any new logs
// written to the truncated file
func TestCopyTruncateWriteBoth(t *testing.T) {
	if runtime.GOOS == windowsOS {
		t.Skip("Rotation tests have been flaky on Windows. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/16331")
	}
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	temp1 := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp1, "testlog1\ntestlog2\n")

	operator.poll(t.Context())
	sink.ExpectTokens(t, []byte("testlog1"), []byte("testlog2"))
	operator.wg.Wait() // wait for all goroutines to finish

	// Copy the first file to a new file, and add another log
	temp2 := filetest.OpenTemp(t, tempDir)
	_, err := io.Copy(temp2, temp1)
	require.NoError(t, err)

	// Truncate original file
	require.NoError(t, temp1.Truncate(0))
	_, err = temp1.Seek(0, 0)
	require.NoError(t, err)

	// Write to original and new file
	filetest.WriteString(t, temp2, "testlog3\n")
	filetest.WriteString(t, temp1, "testlog4\n")

	// Expect both messages to come through
	operator.poll(t.Context())
	sink.ExpectTokens(t, []byte("testlog3"), []byte("testlog4"))
}

func TestFileMovedWhileOff_BigFiles(t *testing.T) {
	if runtime.GOOS == windowsOS {
		t.Skip("Rotation tests have been flaky on Windows. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/16331")
	}
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	persister := testutil.NewUnscopedMockPersister()

	log1 := filetest.TokenWithLength(1001)
	log2 := filetest.TokenWithLength(1002)
	log3 := filetest.TokenWithLength(1003)

	temp := filetest.OpenTemp(t, tempDir)
	tempName := temp.Name()
	filetest.WriteString(t, temp, string(log1)+"\n")

	// Run the operator to read the first log
	operator.persister = persister
	operator.poll(t.Context())
	sink.ExpectToken(t, log1)
	require.NoError(t, operator.Stop())

	// Write one more log to the original file
	filetest.WriteString(t, temp, string(log2)+"\n")
	require.NoError(t, temp.Close())

	// Rename the file and open another file in the same location
	require.NoError(t, os.Rename(tempName, fmt.Sprintf("%s2", tempName)))

	// Write a different log to the new file
	temp2 := filetest.ReopenTemp(t, tempName)
	filetest.WriteString(t, temp2, string(log3)+"\n")

	// Expect the message written to the new log to come through
	operator2, sink2 := testManager(t, cfg)
	require.NoError(t, operator2.Start(persister))
	sink2.ExpectTokens(t, log2, log3)
	require.NoError(t, operator2.Stop())
}

// TestOnTruncateReadWholeFile tests that when on_truncate is set to "read_whole_file",
// the whole file is read from the beginning after truncation is detected
// (i.e. when the stored offset exceeds the current file size).
func TestOnTruncateReadWholeFile(t *testing.T) {
	t.Parallel()

	identicalPrefix := string(bytes.Repeat([]byte("x"), 100)) // 100 bytes of 'x'

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.OnTruncate = OnTruncateReadWholeFile
	cfg.FingerprintSize = 100 // Match the prefix size

	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	// Create file and write initial logs (same prefix ensures fingerprint match after truncation)
	temp := filetest.OpenTemp(t, tempDir)
	log1 := []byte(identicalPrefix + " - log line 1")
	log2 := []byte(identicalPrefix + " - log line 2")
	filetest.WriteString(t, temp, string(log1)+"\n")
	filetest.WriteString(t, temp, string(log2)+"\n")

	// First poll: read the existing logs
	operator.poll(t.Context())
	sink.ExpectTokens(t, log1, log2)

	// Truncate the file and write shorter content (same fingerprint prefix)
	require.NoError(t, temp.Truncate(0))
	_, err := temp.Seek(0, 0)
	require.NoError(t, err)

	log3 := []byte(identicalPrefix + " - new log 3")
	filetest.WriteString(t, temp, string(log3)+"\n")

	// Second poll: file has same fingerprint but smaller size than stored offset.
	// With read_whole_file, offset resets to 0, so log3 should be read.
	operator.poll(t.Context())
	sink.ExpectTokens(t, log3)

	// Verify continued reading works after truncation detection
	log4 := []byte(identicalPrefix + " - new log 4")
	filetest.WriteString(t, temp, string(log4)+"\n")
	operator.poll(t.Context())
	sink.ExpectTokens(t, log4)
}

// TestOnTruncateReadNew tests that when on_truncate is set to "read_new",
// the offset is set to the current file size when truncation is detected,
// so only data written after that point is read.
func TestOnTruncateReadNew(t *testing.T) {
	t.Parallel()

	identicalPrefix := string(bytes.Repeat([]byte("x"), 100)) // 100 bytes of 'x'

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.OnTruncate = OnTruncateReadNew
	cfg.FingerprintSize = 100 // Match the prefix size

	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	// Create file and write initial logs (same prefix ensures fingerprint match after truncation)
	temp := filetest.OpenTemp(t, tempDir)
	log1 := []byte(identicalPrefix + " - log line 1")
	log2 := []byte(identicalPrefix + " - log line 2")
	filetest.WriteString(t, temp, string(log1)+"\n")
	filetest.WriteString(t, temp, string(log2)+"\n")

	// First poll: read the existing logs
	operator.poll(t.Context())
	sink.ExpectTokens(t, log1, log2)

	// Truncate the file and write shorter content (same fingerprint prefix)
	require.NoError(t, temp.Truncate(0))
	_, err := temp.Seek(0, 0)
	require.NoError(t, err)

	log3 := []byte(identicalPrefix + " - new log 3")
	filetest.WriteString(t, temp, string(log3)+"\n")

	// Second poll: file has same fingerprint but smaller size than stored offset.
	// With read_new, offset is set to current file size, so log3 is NOT read
	// (it was written before the truncation was detected).
	operator.poll(t.Context())
	sink.ExpectNoCalls(t)

	// Write more data after the detection - only this should be read
	log4 := []byte(identicalPrefix + " - new log 4")
	filetest.WriteString(t, temp, string(log4)+"\n")
	operator.poll(t.Context())
	sink.ExpectTokens(t, log4)
}

// TestOnTruncateIgnore tests that when on_truncate is set to "ignore" (default),
// the old offset is kept, meaning no data is read until the file grows past it
func TestOnTruncateIgnore(t *testing.T) {
	t.Parallel()

	identicalPrefix := string(bytes.Repeat([]byte("x"), 100)) // 100 bytes of 'x'

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.OnTruncate = OnTruncateIgnore
	cfg.FingerprintSize = 100 // Match the prefix size

	// Manager #1 (manual polling)
	op1, sink1 := testManager(t, cfg)
	op1.persister = testutil.NewUnscopedMockPersister()

	// Create file and write initial logs
	temp := filetest.OpenTemp(t, tempDir)
	log1 := []byte(identicalPrefix + " - log line 1")
	log2 := []byte(identicalPrefix + " - log line 2")
	filetest.WriteString(t, temp, string(log1)+"\n")
	filetest.WriteString(t, temp, string(log2)+"\n")

	// First poll: read the existing logs
	op1.poll(t.Context())
	sink1.ExpectTokens(t, log1, log2)

	// Stop op1 and persist metadata
	require.NoError(t, op1.Stop())

	// Simulate copytruncate - truncate file and write new shorter content
	require.NoError(t, temp.Truncate(0))
	_, err := temp.Seek(0, 0)
	require.NoError(t, err)

	// Write the SAME prefix to maintain fingerprint, but with new shorter content
	log3 := []byte(identicalPrefix + " - new short log")
	filetest.WriteString(t, temp, string(log3)+"\n")

	// Manager #2 resumes from persisted metadata
	op2, sink2 := testManager(t, cfg)
	op2.persister = op1.persister

	// Load metadata from op1's tracker into op2's tracker
	metadata := op1.tracker.GetMetadata()
	op2.tracker.LoadMetadata(metadata)

	// On poll, with "ignore" mode, the old offset should be kept
	// Since the file is smaller than the old offset, nothing should be read
	op2.poll(t.Context())
	sink2.ExpectNoCalls(t)

	// Now grow the file past the stored offset by rewriting the original content
	// (log1 + log2, which is exactly the stored offset size) followed by new data.
	// This ensures the new data starts exactly at the stored offset boundary,
	// avoiding partial token issues.
	require.NoError(t, temp.Truncate(0))
	_, err = temp.Seek(0, 0)
	require.NoError(t, err)
	filetest.WriteString(t, temp, string(log1)+"\n")
	filetest.WriteString(t, temp, string(log2)+"\n")
	log4 := []byte(identicalPrefix + " - log line 4")
	filetest.WriteString(t, temp, string(log4)+"\n")

	op2.poll(t.Context())
	// Only data after the stored offset should be read
	sink2.ExpectTokens(t, log4)

	require.NoError(t, op2.Stop())
}
