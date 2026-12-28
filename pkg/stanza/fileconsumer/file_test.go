// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileconsumer

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/unicode"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/attrs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/emit"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/emittest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/reader"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/matcher"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

// TestDefaultBehaviors
// - Files are read starting from the end.
// - Logs are tokenized based on newlines.
// - Leading and trailing whitespace is trimmed.
// - log.file.name is included as an attribute.
// - Incomplete logs are flushed after a default flush period.
func TestDefaultBehaviors(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	tempName := filepath.Base(temp.Name())
	filetest.WriteString(t, temp, " testlog1 \n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	// Should not emit the pre-existing token, even after flush period
	sink.ExpectNoCallsUntil(t, reader.DefaultFlushPeriod)

	// Complete token should be emitted quickly
	filetest.WriteString(t, temp, " testlog2 \n")
	token, attributes := sink.NextCall(t)
	assert.Equal(t, []byte("testlog2"), token)
	assert.Len(t, attributes, 1)
	assert.Equal(t, tempName, attributes[attrs.LogFileName])

	// Incomplete token should not be emitted until after flush period
	filetest.WriteString(t, temp, " testlog3 ")
	sink.ExpectNoCallsUntil(t, reader.DefaultFlushPeriod/2)
	time.Sleep(reader.DefaultFlushPeriod)

	token, attributes = sink.NextCall(t)
	assert.Equal(t, []byte("testlog3"), token)
	assert.Len(t, attributes, 1)
	assert.Equal(t, tempName, attributes[attrs.LogFileName])
}

// ReadExistingLogs tests that, when starting from beginning, we
// read all the lines that are already there
func TestReadExistingLogs(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	// Create a file, then start
	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog1\ntestlog2\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectToken(t, []byte("testlog1"))
	sink.ExpectToken(t, []byte("testlog2"))
}

// TestReadUsingNopEncoding tests when nop encoding is set, that the splitfunction returns all bytes unchanged.
func TestReadUsingNopEncoding(t *testing.T) {
	tcs := []struct {
		testName string
		input    []byte
		test     func(*testing.T, *emittest.Sink)
	}{
		{
			"simple",
			[]byte("testlog1"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("testlog1"))
			},
		},
		{
			"longer than maxlogsize",
			[]byte("testlog1testlog2testlog3"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("testlog1"))
				sink.ExpectToken(t, []byte("testlog2"))
				sink.ExpectToken(t, []byte("testlog3"))
			},
		},
		{
			"doesn't hit max log size before eof",
			[]byte("testlog1testlog2test"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("testlog1"))
				sink.ExpectToken(t, []byte("testlog2"))
				sink.ExpectToken(t, []byte("test"))
			},
		},
		{
			"special characters",
			[]byte("testlog1\n\ttestlog2\n\t"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("testlog1"))
				sink.ExpectToken(t, []byte("\n\ttestlo"))
				sink.ExpectToken(t, []byte("g2\n\t"))
			},
		},
	}

	t.Parallel()

	for _, tc := range tcs {
		t.Run(tc.testName, func(t *testing.T) {
			tempDir := t.TempDir()
			cfg := NewConfig().includeDir(tempDir)
			cfg.StartAt = "beginning"
			cfg.MaxLogSize = 8
			cfg.Encoding = "nop"
			operator, sink := testManager(t, cfg)

			// Create a file, then start
			temp := filetest.OpenTemp(t, tempDir)
			bytesWritten, err := temp.Write(tc.input)
			require.Positive(t, bytesWritten)
			require.NoError(t, err)
			require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
			defer func() {
				require.NoError(t, operator.Stop())
			}()

			tc.test(t, sink)
		})
	}
}

func TestNopEncodingDifferentLogSizes(t *testing.T) {
	tcs := []struct {
		testName   string
		input      []byte
		test       func(*testing.T, *emittest.Sink)
		maxLogSize helper.ByteSize
	}{
		{
			"same size",
			[]byte("testlog1"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("testlog1"))
			},
			8,
		},
		{
			"massive log size",
			[]byte("testlog1"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("testlog1"))
			},
			8000000,
		},
		{
			"slightly larger log size",
			[]byte("testlog1"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("testlog1"))
			},
			9,
		},
		{
			"slightly smaller log size",
			[]byte("testlog1"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("testlog"))
				sink.ExpectToken(t, []byte("1"))
			},
			7,
		},
		{
			"tiny log size",
			[]byte("testlog1"),
			func(t *testing.T, sink *emittest.Sink) {
				sink.ExpectToken(t, []byte("t"))
				sink.ExpectToken(t, []byte("e"))
				sink.ExpectToken(t, []byte("s"))
				sink.ExpectToken(t, []byte("t"))
				sink.ExpectToken(t, []byte("l"))
				sink.ExpectToken(t, []byte("o"))
				sink.ExpectToken(t, []byte("g"))
				sink.ExpectToken(t, []byte("1"))
			},
			1,
		},
	}

	t.Parallel()

	for _, tc := range tcs {
		t.Run(tc.testName, func(t *testing.T) {
			tempDir := t.TempDir()
			cfg := NewConfig().includeDir(tempDir)
			cfg.StartAt = "beginning"
			cfg.MaxLogSize = tc.maxLogSize
			cfg.Encoding = "nop"
			operator, sink := testManager(t, cfg)

			// Create a file, then start
			temp := filetest.OpenTemp(t, tempDir)
			bytesWritten, err := temp.Write(tc.input)
			require.Positive(t, bytesWritten)
			require.NoError(t, err)
			require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
			defer func() {
				require.NoError(t, operator.Stop())
			}()

			tc.test(t, sink)
		})
	}
}

// ReadNewLogs tests that, after starting, if a new file is created
// all the entries in that file are read from the beginning
func TestReadNewLogs(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	// Poll once so we know this isn't a new file
	operator.poll(t.Context())

	// Create a new file
	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog\n")

	// Poll a second time after the file has been created
	operator.poll(t.Context())

	// Expect the message to come through
	sink.ExpectToken(t, []byte("testlog"))
}

// ReadExistingAndNewLogs tests that, on startup, if start_at
// is set to `beginning`, we read the logs that are there, and
// we read any additional logs that are written after startup
func TestReadExistingAndNewLogs(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	// Start with a file with an entry in it, and expect that entry
	// to come through when we poll for the first time
	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog1\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog1"))

	// Write a second entry, and expect that entry to come through
	// as well
	filetest.WriteString(t, temp, "testlog2\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog2"))
}

// StartAtEnd tests that when `start_at` is configured to `end`,
// we don't read any entries that were in the file before startup
func TestStartAtEnd(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog1\n")

	// Expect no entries on the first poll
	operator.poll(t.Context())
	sink.ExpectNoCalls(t)

	// Expect any new entries after the first poll
	filetest.WriteString(t, temp, "testlog2\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog2"))
}

// TestSymlinkedFiles tests reading from a single file that's actually a symlink
// to another file, while the symlink target is changed frequently, reads all
// the logs from all the files ever targeted by that symlink.
func TestSymlinkedFiles(t *testing.T) {
	if runtime.GOARCH == "arm64" {
		t.Skip("Failing consistently on ARM64. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/34494")
	}

	if runtime.GOOS == "windows" {
		t.Skip("Time sensitive tests disabled for now on Windows. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/32715#issuecomment-2107737828")
	}

	t.Parallel()

	// tokenBatch is a slice of file lines in []byte.
	type tokenBatch [][]byte

	// Create 30 files with a predictable naming scheme, each containing
	// 100 log lines.
	const numFiles = 30
	const logLinesPerFile = 100
	const pollInterval = 10 * time.Millisecond
	const testTickInterval = pollInterval + 1*time.Millisecond
	tempDir := t.TempDir()
	expectedTokenMap := map[string]tokenBatch{}
	for i := 1; i <= numFiles; i++ {
		filePath, expectedTokensBatch := symlinkTestCreateLogFile(t, tempDir, i, logLinesPerFile)
		expectedTokenMap[filePath] = expectedTokensBatch
	}

	targetTempDir := t.TempDir()
	symlinkFilePath := filepath.Join(targetTempDir, "sym.log")
	cfg := NewConfig().includeDir(targetTempDir)
	cfg.StartAt = "beginning"
	cfg.PollInterval = pollInterval
	sink := emittest.NewSink(emittest.WithCallBuffer(numFiles * logLinesPerFile))
	operator := testManagerWithSink(t, cfg, sink)

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectNoCalls(t)

	// Create and update symlink to each of the files over time.
	for targetLogFilePath, expectedTokens := range expectedTokenMap {
		require.NoError(t, os.Symlink(targetLogFilePath, symlinkFilePath))

		require.Eventually(t, func() bool {
			sink.ExpectTokens(t, expectedTokens...)
			return true
		}, 3*testTickInterval, testTickInterval)

		require.NoError(t, os.Remove(symlinkFilePath))
	}
}

// StartAtEndNewFile tests that when `start_at` is configured to `end`,
// a file created after the operator has been started is read from the
// beginning
func TestStartAtEndNewFile(t *testing.T) {
	if runtime.GOOS == windowsOS {
		t.Skip("Rotation tests have been flaky on Windows. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/16331")
	}
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	operator.poll(t.Context())
	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog1\ntestlog2\n")

	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog1"))
	sink.ExpectToken(t, []byte("testlog2"))
}

// NoNewline tests that an entry will still be sent eventually
// even if the file doesn't end in a newline
func TestNoNewline(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.FlushPeriod = time.Nanosecond
	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog1\ntestlog2")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectToken(t, []byte("testlog1"))
	sink.ExpectToken(t, []byte("testlog2"))
}

// TestEmptyLine tests that the any empty lines are consumed
func TestEmptyLine(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog1\n\ntestlog2\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectToken(t, []byte("testlog1"))
	sink.ExpectToken(t, []byte(""))
	sink.ExpectToken(t, []byte("testlog2"))
}

// TestMultipleEmpty tests that multiple empty lines
// can be consumed without the operator becoming stuck
func TestMultipleEmpty(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "\n\ntestlog1\n\n\ntestlog2\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectToken(t, []byte(""))
	sink.ExpectToken(t, []byte(""))
	sink.ExpectToken(t, []byte("testlog1"))
	sink.ExpectToken(t, []byte(""))
	sink.ExpectToken(t, []byte(""))
	sink.ExpectToken(t, []byte("testlog2"))
	sink.ExpectNoCallsUntil(t, time.Second)
}

// TestLeadingEmpty tests that the operator handles a leading
// newline, and does not read the file multiple times
func TestLeadingEmpty(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "\ntestlog1\ntestlog2\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectToken(t, []byte(""))
	sink.ExpectToken(t, []byte("testlog1"))
	sink.ExpectToken(t, []byte("testlog2"))
	sink.ExpectNoCallsUntil(t, time.Second)
}

// SplitWrite tests a line written in two writes
// close together still is read as a single entry
func TestSplitWrite(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog1")

	operator.poll(t.Context())

	filetest.WriteString(t, temp, "testlog2\n")

	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog1testlog2"))
}

func TestIgnoreEmptyFiles(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	temp := filetest.OpenTemp(t, tempDir)
	temp2 := filetest.OpenTemp(t, tempDir)
	temp3 := filetest.OpenTemp(t, tempDir)
	temp4 := filetest.OpenTemp(t, tempDir)

	filetest.WriteString(t, temp, "testlog1\n")
	filetest.WriteString(t, temp3, "testlog2\n")
	operator.poll(t.Context())

	sink.ExpectTokens(t, []byte("testlog1"), []byte("testlog2"))

	filetest.WriteString(t, temp2, "testlog3\n")
	filetest.WriteString(t, temp4, "testlog4\n")
	operator.poll(t.Context())

	sink.ExpectTokens(t, []byte("testlog3"), []byte("testlog4"))
}

func TestDecodeBufferIsResized(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	temp := filetest.OpenTemp(t, tempDir)
	expected := filetest.TokenWithLength(1<<12 + 1)
	filetest.WriteString(t, temp, string(expected)+"\n")

	sink.ExpectToken(t, expected)
}

func TestMultiFileSimple(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	temp1 := filetest.OpenTemp(t, tempDir)
	temp2 := filetest.OpenTemp(t, tempDir)

	filetest.WriteString(t, temp1, "testlog1\n")
	filetest.WriteString(t, temp2, "testlog2\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectTokens(t, []byte("testlog1"), []byte("testlog2"))
}

func TestMultiFileSort(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	topN := 1
	cfg.OrderingCriteria = matcher.OrderingCriteria{
		Regex: `.*(?P<value>\d)`,
		TopN:  &topN,
		SortBy: []matcher.Sort{
			{
				SortType: "numeric",
				RegexKey: "value",
			},
		},
	}

	operator, sink := testManager(t, cfg)

	temp1 := filetest.OpenTempWithPattern(t, tempDir, ".*log1")
	temp2 := filetest.OpenTempWithPattern(t, tempDir, ".*log2")

	filetest.WriteString(t, temp1, "testlog1\n")
	filetest.WriteString(t, temp2, "testlog2\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectTokens(t, []byte("testlog2"))
	sink.ExpectNoCalls(t)
}

func TestMultiFileSortTimestamp(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	topN := 1
	cfg.OrderingCriteria = matcher.OrderingCriteria{
		Regex: `.(?P<value>\d{10})\.log`,
		TopN:  &topN,
		SortBy: []matcher.Sort{
			{
				SortType: "timestamp",
				RegexKey: `value`,
				Layout:   "%Y%m%d%H",
			},
		},
	}

	operator, sink := testManager(t, cfg)

	temp1 := filetest.OpenTempWithPattern(t, tempDir, ".*2023020602.log")
	temp2 := filetest.OpenTempWithPattern(t, tempDir, ".*2023020603.log")

	filetest.WriteString(t, temp1, "testlog1\n")
	filetest.WriteString(t, temp2, "testlog2\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectTokens(t, []byte("testlog2"))
	sink.ExpectNoCalls(t)
}

func TestMultiFileParallel_PreloadedFiles(t *testing.T) {
	t.Parallel()

	getMessage := func(f, m int) string { return fmt.Sprintf("file %d, message %d", f, m) }

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	numFiles := 10
	numMessages := 100

	expected := make([][]byte, 0, numFiles*numMessages)
	for i := range numFiles {
		for j := range numMessages {
			expected = append(expected, []byte(getMessage(i, j)))
		}
	}

	var wg sync.WaitGroup
	for i := range numFiles {
		temp := filetest.OpenTemp(t, tempDir)
		wg.Add(1)
		go func(tf *os.File, f int) {
			defer wg.Done()
			for j := range numMessages {
				filetest.WriteString(t, tf, getMessage(f, j)+"\n")
			}
		}(temp, i)
	}

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectTokens(t, expected...)
	wg.Wait()
}

func TestMultiFileParallel_LiveFiles(t *testing.T) {
	t.Parallel()

	getMessage := func(f, m int) string { return fmt.Sprintf("file %d, message %d", f, m) }

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	numFiles := 10
	numMessages := 100

	expected := make([][]byte, 0, numFiles*numMessages)
	for i := range numFiles {
		for j := range numMessages {
			expected = append(expected, []byte(getMessage(i, j)))
		}
	}

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	temps := make([]*os.File, 0, numFiles)
	for range numFiles {
		temps = append(temps, filetest.OpenTemp(t, tempDir))
	}

	var wg sync.WaitGroup
	for i, temp := range temps {
		wg.Add(1)
		go func(tf *os.File, f int) {
			defer wg.Done()
			for j := range numMessages {
				filetest.WriteString(t, tf, getMessage(f, j)+"\n")
			}
		}(temp, i)
	}

	sink.ExpectTokens(t, expected...)
	wg.Wait()
}

func TestRestartOffsets(t *testing.T) {
	testCases := []struct {
		name       string
		startAt    string
		lineLength int
	}{
		{"start_at_beginning_short", "beginning", 20},
		{"start_at_end_short", "end", 20},
		{"start_at_beginning_long", "beginning", 2000},
		{"start_at_end_long", "end", 2000},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			cfg := NewConfig().includeDir(tempDir)
			cfg.StartAt = tc.startAt

			persister := testutil.NewUnscopedMockPersister()

			logFile := filetest.OpenTemp(t, tempDir)

			before1stRun := filetest.TokenWithLength(tc.lineLength)
			during1stRun := filetest.TokenWithLength(tc.lineLength)
			duringRestart := filetest.TokenWithLength(tc.lineLength)
			during2ndRun := filetest.TokenWithLength(tc.lineLength)

			operatorOne, sink1 := testManager(t, cfg)
			operatorOne.persister = persister
			filetest.WriteString(t, logFile, string(before1stRun)+"\n")
			operatorOne.poll(t.Context())
			if tc.startAt == "beginning" {
				sink1.ExpectToken(t, before1stRun)
			} else {
				sink1.ExpectNoCalls(t)
			}
			filetest.WriteString(t, logFile, string(during1stRun)+"\n")
			operatorOne.poll(t.Context())
			sink1.ExpectToken(t, during1stRun)
			require.NoError(t, operatorOne.Stop())

			filetest.WriteString(t, logFile, string(duringRestart)+"\n")

			operatorTwo, sink2 := testManager(t, cfg)
			require.NoError(t, operatorTwo.Start(persister))
			sink2.ExpectToken(t, duringRestart)
			filetest.WriteString(t, logFile, string(during2ndRun)+"\n")
			sink2.ExpectToken(t, during2ndRun)
			require.NoError(t, operatorTwo.Stop())
		})
	}
}

func TestManyLogsDelivered(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	count := 1000
	expectedTokens := make([]string, 0, count)
	for i := range count {
		expectedTokens = append(expectedTokens, strconv.Itoa(i))
	}

	// Start the operator
	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	// Write lots of logs
	temp := filetest.OpenTemp(t, tempDir)
	for _, message := range expectedTokens {
		_, err := temp.WriteString(message + "\n")
		require.NoError(t, err)
	}

	// Expect each of them to come through once
	for _, message := range expectedTokens {
		sink.ExpectToken(t, []byte(message))
	}
	sink.ExpectNoCalls(t)
}

func TestFileBatching(t *testing.T) {
	t.Parallel()

	files := 100
	linesPerFile := 10
	maxConcurrentFiles := 20
	// Explicitly setting maxBatches to ensure a value of 0 does not enforce a limit
	maxBatches := 0

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.MaxConcurrentFiles = maxConcurrentFiles
	cfg.MaxBatches = maxBatches
	sink := emittest.NewSink(emittest.WithCallBuffer(files * linesPerFile))
	operator := testManagerWithSink(t, cfg, sink)
	operator.persister = testutil.NewUnscopedMockPersister()

	temps := make([]*os.File, 0, files)
	for range files {
		temps = append(temps, filetest.OpenTemp(t, tempDir))
	}

	// Write logs to each file
	expectedTokens := make([][]byte, 0, files*linesPerFile)
	for i, temp := range temps {
		for j := range linesPerFile {
			message := fmt.Sprintf("%s %d %d", filetest.TokenWithLength(100), i, j)
			_, err := temp.WriteString(message + "\n")
			require.NoError(t, err)
			expectedTokens = append(expectedTokens, []byte(message))
		}
	}

	// Poll and wait for all lines
	operator.poll(t.Context())
	actualTokens := make([][]byte, 0, files*linesPerFile)
	actualTokens = append(actualTokens, sink.NextTokens(t, len(expectedTokens))...)
	require.ElementsMatch(t, expectedTokens, actualTokens)

	// Write more logs to each file so we can validate that all files are still known
	expectedTokens = make([][]byte, 0, files*linesPerFile)
	for i, temp := range temps {
		for j := range linesPerFile {
			message := fmt.Sprintf("%s %d %d", filetest.TokenWithLength(20), i, j)
			_, err := temp.WriteString(message + "\n")
			require.NoError(t, err)
			expectedTokens = append(expectedTokens, []byte(message))
		}
	}

	// Poll again and wait for all new lines
	operator.poll(t.Context())
	actualTokens = make([][]byte, 0, files*linesPerFile)
	actualTokens = append(actualTokens, sink.NextTokens(t, len(expectedTokens))...)
	require.ElementsMatch(t, expectedTokens, actualTokens)
}

func TestMaxConcurrentFilesOne(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	temp1 := filetest.OpenTemp(t, tempDir)
	_, err := temp1.WriteString("file 0: written before start\n")
	require.NoError(t, err)

	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.MaxConcurrentFiles = 1

	sink := emittest.NewSink()
	operator := testManagerWithSink(t, cfg, sink)
	operator.persister = testutil.NewUnscopedMockPersister()
	operator.poll(t.Context())
	sink.ExpectTokens(t, []byte("file 0: written before start"))
}

func TestFileBatchingRespectsStartAtEnd(t *testing.T) {
	t.Parallel()

	initFiles := 10
	moreFiles := 10
	maxConcurrentFiles := 2

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "end"
	cfg.MaxConcurrentFiles = maxConcurrentFiles

	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	temps := make([]*os.File, 0, initFiles+moreFiles)
	for range initFiles {
		temps = append(temps, filetest.OpenTemp(t, tempDir))
	}

	// Write one log to each file
	for i, temp := range temps {
		message := fmt.Sprintf("file %d: %s", i, "written before start")
		_, err := temp.WriteString(message + "\n")
		require.NoError(t, err)
	}

	// Poll and expect no logs
	operator.poll(t.Context())
	sink.ExpectNoCalls(t)

	// Create some more files
	for range moreFiles {
		temps = append(temps, filetest.OpenTemp(t, tempDir))
	}

	// Write a log to each file
	expectedTokens := make([][]byte, 0, initFiles+moreFiles)
	for i, temp := range temps {
		message := fmt.Sprintf("file %d: %s", i, "written after start")
		_, err := temp.WriteString(message + "\n")
		require.NoError(t, err)
		expectedTokens = append(expectedTokens, []byte(message))
	}

	// Poll again and expect one line from each file.
	operator.poll(t.Context())
	sink.ExpectTokens(t, expectedTokens...)
}

func TestEncodings(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		contents []byte
		encoding string
		expected [][]byte
	}{
		{
			"Nop",
			[]byte{0xc5, '\n'},
			"nop",
			[][]byte{{0xc5, '\n'}},
		},
		{
			"InvalidUTFReplacement",
			[]byte{0xc5, '\n'},
			"utf8",
			[][]byte{{0xef, 0xbf, 0xbd}},
		},
		{
			"InvalidUTFWithoutReplacement",
			[]byte{0xc5, '\n'},
			"utf8-raw",
			[][]byte{{0xc5}},
		},
		{
			"ValidUTF8",
			[]byte("foo\n"),
			"utf8",
			[][]byte{[]byte("foo")},
		},
		{
			"ChineseCharacter",
			[]byte{230, 138, 152, '\n'}, // 折\n
			"utf8",
			[][]byte{{230, 138, 152}},
		},
		{
			"SmileyFaceUTF16",
			[]byte{216, 61, 222, 0, 0, 10}, // 😀\n
			"utf-16be",
			[][]byte{{240, 159, 152, 128}},
		},
		{
			"SmileyFaceNewlineUTF16",
			[]byte{216, 61, 222, 0, 0, 10, 0, 102, 0, 111, 0, 111}, // 😀\nfoo
			"utf-16be",
			[][]byte{{240, 159, 152, 128}, {102, 111, 111}},
		},
		{
			"SmileyFaceNewlineUTF16LE",
			[]byte{61, 216, 0, 222, 10, 0, 102, 0, 111, 0, 111, 0}, // 😀\nfoo
			"utf-16le",
			[][]byte{{240, 159, 152, 128}, {102, 111, 111}},
		},
		{
			"ChineseCharacterBig5",
			[]byte{167, 233, 10}, // 折\n
			"big5",
			[][]byte{{230, 138, 152}},
		},
		{
			"UTF8BOM",
			[]byte("\xef\xbb\xbffirst\nsecond\n"),
			"utf-8",
			[][]byte{[]byte("first"), []byte("second")},
		},
		{
			"UTF8BOMRawPreserved",
			[]byte("\xef\xbb\xbffirst\nsecond\n"),
			"utf-8-raw",
			[][]byte{[]byte("\xef\xbb\xbffirst"), []byte("second")},
		},
		{
			// nop encoding does not split lines; the whole file is one token.
			"UTF8BOMNopPreserved",
			[]byte("\xef\xbb\xbffirst\nsecond\n"),
			"nop",
			[][]byte{[]byte("\xef\xbb\xbffirst\nsecond\n")},
		},
		{
			"UTF8MidFileBOMPreserved",
			[]byte("first\n\xef\xbb\xbfsecond\n"),
			"utf-8",
			[][]byte{[]byte("first"), []byte("\xef\xbb\xbfsecond")},
		},
		{
			// The BOM is stripped before whitespace trimming so the spaces
			// after it are trimmed like any other leading whitespace.
			"UTF8BOMLeadingWhitespace",
			[]byte("\xef\xbb\xbf  first\nsecond\n"),
			"utf-8",
			[][]byte{[]byte("first"), []byte("second")},
		},
		{
			"UTF8MidFileBOMWhitespacePreserved",
			[]byte("first\n\xef\xbb\xbf  second\n"),
			"utf-8",
			[][]byte{[]byte("first"), []byte("\xef\xbb\xbf  second")},
		},
		{
			"UTF8BOMWhitespaceRawPreserved",
			[]byte("\xef\xbb\xbf  first\nsecond\n"),
			"utf-8-raw",
			[][]byte{[]byte("\xef\xbb\xbf  first"), []byte("second")},
		},
		{
			// nop encoding does not split lines; the whole file is one token.
			"UTF8BOMWhitespaceNopPreserved",
			[]byte("\xef\xbb\xbf  first\nsecond\n"),
			"nop",
			[][]byte{[]byte("\xef\xbb\xbf  first\nsecond\n")},
		},
		{
			// UTF-16LE BOM (FF FE) followed by "first\nsecond\n"
			"UTF16LEBOM",
			[]byte{0xff, 0xfe, 0x66, 0x00, 0x69, 0x00, 0x72, 0x00, 0x73, 0x00, 0x74, 0x00, 0x0a, 0x00, 0x73, 0x00, 0x65, 0x00, 0x63, 0x00, 0x6f, 0x00, 0x6e, 0x00, 0x64, 0x00, 0x0a, 0x00},
			"utf-16le",
			[][]byte{[]byte("first"), []byte("second")},
		},
		{
			// Same bytes as UTF16LEBOM; "utf-16" is configured as UTF-16LE.
			"UTF16BOM",
			[]byte{0xff, 0xfe, 0x66, 0x00, 0x69, 0x00, 0x72, 0x00, 0x73, 0x00, 0x74, 0x00, 0x0a, 0x00, 0x73, 0x00, 0x65, 0x00, 0x63, 0x00, 0x6f, 0x00, 0x6e, 0x00, 0x64, 0x00, 0x0a, 0x00},
			"utf-16",
			[][]byte{[]byte("first"), []byte("second")},
		},
		{
			// UTF-16BE BOM (FE FF) followed by "first\nsecond\n"
			"UTF16BEBOM",
			[]byte{0xfe, 0xff, 0x00, 0x66, 0x00, 0x69, 0x00, 0x72, 0x00, 0x73, 0x00, 0x74, 0x00, 0x0a, 0x00, 0x73, 0x00, 0x65, 0x00, 0x63, 0x00, 0x6f, 0x00, 0x6e, 0x00, 0x64, 0x00, 0x0a},
			"utf-16be",
			[][]byte{[]byte("first"), []byte("second")},
		},
		{
			// UTF-16LE BOM, then "a\n", then a mid-file U+FEFF (FF FE) before "b\n".
			// Only the leading BOM is stripped; the mid-file one is preserved.
			"UTF16LEMidFileBOMPreserved",
			[]byte{0xff, 0xfe, 0x61, 0x00, 0x0a, 0x00, 0xff, 0xfe, 0x62, 0x00, 0x0a, 0x00},
			"utf-16le",
			[][]byte{[]byte("a"), []byte("\ufeffb")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			cfg := NewConfig().includeDir(tempDir)
			cfg.StartAt = "beginning"
			cfg.Encoding = tc.encoding
			operator, sink := testManager(t, cfg)

			// Populate the file
			temp := filetest.OpenTemp(t, tempDir)
			_, err := temp.Write(tc.contents)
			require.NoError(t, err)

			require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
			defer func() {
				require.NoError(t, operator.Stop())
			}()

			sink.ExpectTokens(t, tc.expected...)
		})
	}
}

// TestBOMWhitespaceTrimming verifies that a leading BOM is removed before
// whitespace trimming for UTF-8, so whitespace after the BOM is trimmed like
// any other. UTF-16 trimming still operates on raw bytes and can remove the
// 0x20 byte from a UTF-16 space, leaving the line misaligned. The leading
// BOM's non-space bytes shield the following whitespace from that trim, so the
// spaces survive while the BOM itself is stripped after decoding.
func TestBOMWhitespaceTrimming(t *testing.T) {
	t.Parallel()

	utf16le := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)
	utf16be := unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM)

	cases := []struct {
		name             string
		encoding         string
		contentEncoding  encoding.Encoding
		contents         string
		preserveLeading  bool
		preserveTrailing bool
		expected         [][]byte
	}{
		{
			name:     "utf-8 default trim",
			encoding: "utf-8",
			contents: "\ufeff  first\nsecond\n",
			expected: [][]byte{[]byte("first"), []byte("second")},
		},
		{
			name:            "utf-8 preserve leading",
			encoding:        "utf-8",
			contents:        "\ufeff  first \nsecond\n",
			preserveLeading: true,
			expected:        [][]byte{[]byte("  first"), []byte("second")},
		},
		{
			name:             "utf-8 preserve trailing",
			encoding:         "utf-8",
			contents:         "\ufeff  first \nsecond\n",
			preserveTrailing: true,
			expected:         [][]byte{[]byte("first "), []byte("second")},
		},
		{
			name:             "utf-8 preserve both",
			encoding:         "utf-8",
			contents:         "\ufeff  first \nsecond\n",
			preserveLeading:  true,
			preserveTrailing: true,
			expected:         [][]byte{[]byte("  first "), []byte("second")},
		},
		{
			name:            "utf-16le bom followed by whitespace",
			encoding:        "utf-16le",
			contentEncoding: utf16le,
			contents:        "\ufeff  first\nsecond\n",
			expected:        [][]byte{[]byte("  first"), []byte("second")},
		},
		{
			name:            "utf-16be bom followed by whitespace",
			encoding:        "utf-16be",
			contentEncoding: utf16be,
			contents:        "\ufeff  first\nsecond\n",
			expected:        [][]byte{[]byte("  first"), []byte("second")},
		},
		{
			name:     "utf-8-raw preserves bom and whitespace",
			encoding: "utf-8-raw",
			contents: "\ufeff  first\nsecond\n",
			expected: [][]byte{[]byte("\ufeff  first"), []byte("second")},
		},
		{
			name:     "nop preserves bom and whitespace",
			encoding: "nop",
			contents: "\ufeff  first\nsecond\n",
			expected: [][]byte{[]byte("\ufeff  first\nsecond\n")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			cfg := NewConfig().includeDir(tempDir)
			cfg.StartAt = "beginning"
			cfg.Encoding = tc.encoding
			cfg.TrimConfig.PreserveLeading = tc.preserveLeading
			cfg.TrimConfig.PreserveTrailing = tc.preserveTrailing
			operator, sink := testManager(t, cfg)

			temp := filetest.OpenTemp(t, tempDir)
			var contents []byte
			if tc.contentEncoding != nil {
				var err error
				contents, err = tc.contentEncoding.NewEncoder().Bytes([]byte(tc.contents))
				require.NoError(t, err)
			} else {
				contents = []byte(tc.contents)
			}
			_, err := temp.Write(contents)
			require.NoError(t, err)

			operator.poll(t.Context())
			sink.ExpectTokens(t, tc.expected...)
			sink.ExpectNoCalls(t)
		})
	}
}

// TestBOMWhitespaceResumedRead verifies that a BOM appearing after a
// nonzero resume offset is not treated as a file-start BOM: it and the
// whitespace after it are preserved.
func TestBOMWhitespaceResumedRead(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.Encoding = "utf-8"
	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "a\n")

	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("a"))

	filetest.WriteString(t, temp, "\ufeff  b\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("\ufeff  b"))
	sink.ExpectNoCalls(t)
}

// TestBOMLineStartPatternOmitPattern verifies that a leading BOM does not
// prevent line_start_pattern from matching the first record, so omit_pattern
// removes the prefix from the first and subsequent records consistently.
func TestBOMLineStartPatternOmitPattern(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.Encoding = "utf-8"
	cfg.SplitConfig.LineStartPattern = "^START "
	cfg.SplitConfig.OmitPattern = true
	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "\ufeffSTART first\nSTART second\nSTART third\nEND\n")

	operator.poll(t.Context())
	sink.ExpectTokens(t, []byte("first"), []byte("second"))
	sink.ExpectNoCalls(t)
}

func TestDeleteAfterRead(t *testing.T) {
	t.Parallel()

	files := 10
	linesPerFile := 10
	totalLines := files * linesPerFile

	tempDir := t.TempDir()
	temps := make([]*os.File, 0, files)
	for range files {
		temps = append(temps, filetest.OpenTemp(t, tempDir))
	}

	expectedTokens := make([][]byte, 0, totalLines)
	actualTokens := make([][]byte, 0, totalLines)
	for i, temp := range temps {
		for j := range linesPerFile {
			line := filetest.TokenWithLength(100)
			message := fmt.Sprintf("%s %d %d", line, i, j)
			_, err := temp.WriteString(message + "\n")
			require.NoError(t, err)
			expectedTokens = append(expectedTokens, []byte(message))
		}
		require.NoError(t, temp.Close())
	}

	require.NoError(t, featuregate.GlobalRegistry().Set(metadata.FilelogAllowFileDeletionFeatureGate.ID(), true))

	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.DeleteAfterRead = true
	sink := emittest.NewSink(emittest.WithCallBuffer(totalLines))
	operator := testManagerWithSink(t, cfg, sink)
	operator.persister = testutil.NewUnscopedMockPersister()
	operator.poll(t.Context())
	actualTokens = append(actualTokens, sink.NextTokens(t, totalLines)...)

	require.ElementsMatch(t, expectedTokens, actualTokens)

	for _, temp := range temps {
		_, err := os.Stat(temp.Name())
		require.True(t, os.IsNotExist(err))
	}

	// Make more files to ensure deleted files do not cause problems on next poll
	temps = make([]*os.File, 0, files)
	for range files {
		temps = append(temps, filetest.OpenTemp(t, tempDir))
	}

	expectedTokens = make([][]byte, 0, totalLines)
	actualTokens = make([][]byte, 0, totalLines)
	for i, temp := range temps {
		for j := range linesPerFile {
			line := filetest.TokenWithLength(200)
			message := fmt.Sprintf("%s %d %d", line, i, j)
			_, err := temp.WriteString(message + "\n")
			require.NoError(t, err)
			expectedTokens = append(expectedTokens, []byte(message))
		}
		require.NoError(t, temp.Close())
	}

	operator.poll(t.Context())
	actualTokens = append(actualTokens, sink.NextTokens(t, totalLines)...)

	require.ElementsMatch(t, expectedTokens, actualTokens)

	for _, temp := range temps {
		_, err := os.Stat(temp.Name())
		require.True(t, os.IsNotExist(err))
	}
}

func TestMaxBatching(t *testing.T) {
	t.Parallel()

	files := 50
	linesPerFile := 10
	maxConcurrentFiles := 20
	maxBatchFiles := maxConcurrentFiles / 2
	maxBatches := 2

	expectedMaxFilesPerPoll := maxBatches * maxBatchFiles

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.MaxConcurrentFiles = maxConcurrentFiles
	cfg.MaxBatches = maxBatches
	sink := emittest.NewSink(emittest.WithCallBuffer(files * linesPerFile))
	operator := testManagerWithSink(t, cfg, sink)
	operator.persister = testutil.NewUnscopedMockPersister()

	temps := make([]*os.File, 0, files)
	for range files {
		temps = append(temps, filetest.OpenTemp(t, tempDir))
	}

	// Write logs to each file
	numExpectedTokens := expectedMaxFilesPerPoll * linesPerFile
	for i, temp := range temps {
		for j := range linesPerFile {
			message := fmt.Sprintf("%s %d %d", filetest.TokenWithLength(100), i, j)
			_, err := temp.WriteString(message + "\n")
			require.NoError(t, err)
		}
	}

	// Poll and wait for all lines
	operator.poll(t.Context())
	actualTokens := make([][]byte, 0, numExpectedTokens)
	actualTokens = append(actualTokens, sink.NextTokens(t, numExpectedTokens)...)
	require.Len(t, actualTokens, numExpectedTokens)

	// Write more logs to each file so we can validate that all files are still known
	for i, temp := range temps {
		for j := range linesPerFile {
			message := fmt.Sprintf("%s %d %d", filetest.TokenWithLength(20), i, j)
			_, err := temp.WriteString(message + "\n")
			require.NoError(t, err)
		}
	}

	// Poll again and wait for all new lines
	operator.poll(t.Context())
	actualTokens = make([][]byte, 0, numExpectedTokens)
	actualTokens = append(actualTokens, sink.NextTokens(t, numExpectedTokens)...)
	require.Len(t, actualTokens, numExpectedTokens)
}

// TestReadExistingLogsWithHeader tests that, when starting from beginning, we
// read all the lines that are already there, and parses the headers
func TestReadExistingLogsWithHeader(t *testing.T) {
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg = cfg.withHeader("^#", "(?P<header_key>[A-z]+): (?P<header_value>[A-z]+)")

	operator, sink := testManager(t, cfg)

	// Create a file, then start
	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "#headerField: headerValue\ntestlog\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectCall(t, []byte("testlog"), map[string]any{
		"header_key":      "headerField",
		"header_value":    "headerValue",
		attrs.LogFileName: filepath.Base(temp.Name()),
	})
}

// TestReadExistingLogsWithHeaderAndBOM tests that a leading BOM does not
// prevent an anchored header pattern from matching the first line.
func TestReadExistingLogsWithHeaderAndBOM(t *testing.T) {
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.Encoding = "utf-8"
	cfg = cfg.withHeader("^#", "(?P<header_key>[A-z]+): (?P<header_value>[A-z]+)")

	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "\ufeff#headerField: headerValue\ntestlog\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectCall(t, []byte("testlog"), map[string]any{
		"header_key":      "headerField",
		"header_value":    "headerValue",
		attrs.LogFileName: filepath.Base(temp.Name()),
	})
}

// TestResumedReadPreservesBOM verifies that a BOM appended mid-file is
// preserved when a later poll resumes reading from a nonzero offset.
func TestResumedReadPreservesBOM(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.Encoding = "utf-8"
	operator, sink := testManager(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "a\n")

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	// Let the background poller deliver the first record.
	sink.ExpectToken(t, []byte("a"))

	// The resumed read starts at a nonzero offset, so the U+FEFF is data,
	// not a file-start marker, and must be preserved.
	filetest.WriteString(t, temp, "\ufeffb\n")

	sink.ExpectToken(t, []byte("\ufeffb"))
	sink.ExpectNoCalls(t)
}

func TestDeleteAfterRead_SkipPartials(t *testing.T) {
	shortFileLine := "short file line"
	longFileLines := 100000

	require.NoError(t, featuregate.GlobalRegistry().Set(metadata.FilelogAllowFileDeletionFeatureGate.ID(), true))
	defer func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.FilelogAllowFileDeletionFeatureGate.ID(), false))
	}()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg.DeleteAfterRead = true

	shortFile := filetest.OpenTemp(t, tempDir)
	_, err := shortFile.WriteString(shortFileLine + "\n")
	require.NoError(t, err)
	require.NoError(t, shortFile.Close())

	longFile := filetest.OpenTemp(t, tempDir)
	for range longFileLines {
		_, err := longFile.WriteString(string(filetest.TokenWithLength(100)) + "\n")
		require.NoError(t, err)
	}
	require.NoError(t, longFile.Close())

	// Route emits per file so the assertions do not depend on Go's scheduling.
	// The short file emits its single line and its reader reaches EOF, which
	// deletes the file. The long file's reader signals once and then blocks on
	// ctx.Done(), so it can never reach EOF and its file is never deleted, no
	// matter how the reader goroutines are scheduled (e.g. on a single CPU).
	shortEmitted := make(chan struct{})
	longEmitted := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	callback := func(ctx context.Context, tokens [][]byte, attributes map[string]any, _ int64, _ []int64) error {
		switch attributes[attrs.LogFileName] {
		case filepath.Base(shortFile.Name()):
			assert.Len(t, tokens, 1)
			assert.Equal(t, shortFileLine, string(tokens[0]))
			close(shortEmitted)
		case filepath.Base(longFile.Name()):
			// Signal once, then block until the test cancels so the long file's
			// reader never reaches EOF and the file is never deleted.
			select {
			case longEmitted <- struct{}{}:
			case <-ctx.Done():
			}
			<-ctx.Done()
		}
		return ctx.Err()
	}

	operator := testManagerWithEmit(t, cfg, callback)
	operator.persister = testutil.NewUnscopedMockPersister()

	// Verify we have no checkpointed files
	require.Equal(t, 0, operator.tracker.TotalReaders())

	var wg sync.WaitGroup
	wg.Go(func() {
		operator.poll(ctx)
	})

	// Wait until both readers enter their emit callbacks.
	for _, ch := range []chan struct{}{shortEmitted, longEmitted} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for emit")
		}
	}

	// The short file is deleted only after its emit callback returns.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.NoFileExists(c, shortFile.Name())
	}, 5*time.Second, 10*time.Millisecond)

	// Stop consuming before long file has been fully consumed
	cancel()
	wg.Wait()

	// Long file was only partially consumed and should NOT have been deleted.
	require.FileExists(t, longFile.Name())
}

func TestHeaderPersistence(t *testing.T) {
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	cfg = cfg.withHeader("^#", "(?P<header_key>[A-z]+): (?P<header_value>[A-z]+)")

	op1, sink1 := testManager(t, cfg)

	// Create a file, then start
	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "#headerField: headerValue\nlog line\n")

	persister := testutil.NewUnscopedMockPersister()
	op1.persister = persister
	op1.poll(t.Context())
	sink1.ExpectCall(t, []byte("log line"), map[string]any{
		"header_key":      "headerField",
		"header_value":    "headerValue",
		attrs.LogFileName: filepath.Base(temp.Name()),
	})
	require.NoError(t, op1.Stop())

	filetest.WriteString(t, temp, "log line 2\n")

	op2, sink2 := testManager(t, cfg)

	require.NoError(t, op2.Start(persister))
	sink2.ExpectCall(t, []byte("log line 2"), map[string]any{
		"header_key":      "headerField",
		"header_value":    "headerValue",
		attrs.LogFileName: filepath.Base(temp.Name()),
	})
	require.NoError(t, op2.Stop())
}

func TestHeaderPersistenceInHeader(t *testing.T) {
	tempDir := t.TempDir()
	cfg1 := NewConfig().includeDir(tempDir)
	cfg1.StartAt = "beginning"
	cfg1 = cfg1.withHeader(`^\|`, "headerField1: (?P<header_value_1>[A-z0-9]+)")

	op1, _ := testManager(t, cfg1)

	// Create a file, then start
	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "|headerField1: headerValue1\n")

	persister := testutil.NewUnscopedMockPersister()
	op1.persister = persister
	op1.poll(t.Context())
	require.NoError(t, op1.Stop())

	filetest.WriteString(t, temp, "|headerField2: headerValue2\nlog line\n")

	cfg2 := NewConfig().includeDir(tempDir)
	cfg2.StartAt = "beginning"
	cfg2 = cfg2.withHeader(`^\|`, "headerField2: (?P<header_value_2>[A-z0-9]+)")

	op2, sink := testManager(t, cfg2)

	require.NoError(t, op2.Start(persister))
	sink.ExpectCall(t, []byte("log line"), map[string]any{
		"header_value_1":  "headerValue1",
		"header_value_2":  "headerValue2",
		attrs.LogFileName: filepath.Base(temp.Name()),
	})
	require.NoError(t, op2.Stop())
}

func TestStalePartialFingerprintDiscarded(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.FingerprintSize = 18
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewUnscopedMockPersister()

	// Both of they will be include
	file1 := filetest.OpenTempWithPattern(t, tempDir, "*.log1")
	file2 := filetest.OpenTempWithPattern(t, tempDir, "*.log2")

	// Two same fingerprint file , and smaller than config size
	content := "aaaaaaaaaaa"
	filetest.WriteString(t, file1, content+"\n")
	filetest.WriteString(t, file2, content+"\n")
	operator.poll(t.Context())
	// one file will be exclude, ingest only one content
	sink.ExpectToken(t, []byte(content))
	sink.ExpectNoCalls(t)
	operator.wg.Wait()
	if operator.keepFilesOpen {
		require.Len(t, operator.tracker.PreviousPollFiles(), 1)
	}

	// keep append data to file1 and file2
	newContent := "bbbbbbbbbbbb"
	newContent1 := "ddd"
	filetest.WriteString(t, file1, newContent1+"\n")
	filetest.WriteString(t, file2, newContent+"\n")
	operator.poll(t.Context())
	// We should have updated the offset for one of the files, so the second file should now
	// be ingested from the beginning
	sink.ExpectTokens(t, []byte(content), []byte(newContent1), []byte(newContent))
	operator.wg.Wait()
}

// TestKeepFilesOpenFeatureGate must not run in parallel because it sets a global feature gate.
func TestKeepFilesOpenFeatureGate(t *testing.T) {
	gate := metadata.FilelogWindowsKeepFilesOpenFeatureGate
	enabled := gate.IsEnabled()
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
	})

	for _, enable := range []bool{true, false} {
		require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enable))
		operator, _ := testManager(t, NewConfig().includeDir(t.TempDir()))
		require.Equal(t, enable || runtime.GOOS != windowsOS, operator.keepFilesOpen)
	}
}

// TestFilesKeptOpenBetweenPolls verifies that, when keep-files-open is enabled, file
// handles are kept open between poll cycles. It also verifies that the file can still
// be moved while we hold the handle (made possible by opening with FILE_SHARE_DELETE on
// Windows) and that the handle is released on the next poll once the file is no
// longer matched, so it is never held perpetually.
func TestFilesKeptOpenBetweenPolls(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManagerKeepFilesOpen(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog\n")
	require.NoError(t, temp.Close())

	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog"))
	operator.wg.Wait()

	// The handle should be kept open between polls so we can still read data
	// written to files that get rotated out of the matching pattern.
	require.Len(t, operator.tracker.PreviousPollFiles(), 1)

	// Even though we hold the handle, the file can be moved out of the include
	// pattern. On Windows this only works because we open with FILE_SHARE_DELETE.
	newDir := t.TempDir()
	require.NoError(t, os.Rename(temp.Name(), filepath.Join(newDir, "moved.log")))

	// After the file is no longer matched, the handle should be released on the
	// next poll rather than being held perpetually (which on Windows would leave
	// a cross-volume move stuck in a delete-pending state).
	operator.poll(t.Context())
	operator.wg.Wait()
	require.Empty(t, operator.tracker.PreviousPollFiles())
}

// TestFilesClosedImmediatelyBetweenPolls verifies the legacy behavior (keep-files-open
// disabled, i.e. the default on Windows): file handles are closed immediately after each
// poll, so nothing is retained between polls and the file can be moved right away.
func TestFilesClosedImmediatelyBetweenPolls(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	operator, sink := testManagerKeepFilesClosed(t, cfg)

	temp := filetest.OpenTemp(t, tempDir)
	filetest.WriteString(t, temp, "testlog\n")
	require.NoError(t, temp.Close())

	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog"))
	operator.wg.Wait()

	// Files are closed immediately after the poll, so nothing is retained.
	require.Empty(t, operator.tracker.PreviousPollFiles())

	// Because the handle was released, the file can be moved out of the pattern.
	require.NoError(t, os.Rename(temp.Name(), temp.Name()+"_renamed"))
}

func TestDelayedDisambiguation(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.FingerprintSize = 18
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewMockPersister("test")

	// Two identical files, smaller than fingerprint size
	file1 := filetest.OpenTempWithPattern(t, tempDir, "*.log1")
	file2 := filetest.OpenTempWithPattern(t, tempDir, "*.log2")

	sameContent := "aaaaaaaaaaa"
	filetest.WriteString(t, file1, sameContent+"\n")
	filetest.WriteString(t, file2, sameContent+"\n")
	operator.poll(t.Context())

	token, attributes := sink.NextCall(t)
	require.Equal(t, []byte(sameContent), token)
	sink.ExpectNoCallsUntil(t, 100*time.Millisecond)
	operator.wg.Wait()

	// Append different data
	newContent1 := "more content in file 1 only"
	newContent2 := "different content in file 2"
	filetest.WriteString(t, file1, newContent1+"\n")
	filetest.WriteString(t, file2, newContent2+"\n")
	operator.poll(t.Context())

	var sameTokenOtherFile emit.Token
	if attributes[attrs.LogFileName].(string) == filepath.Base(file1.Name()) {
		sameTokenOtherFile = emit.Token{Body: []byte(sameContent), Attributes: map[string]any{attrs.LogFileName: filepath.Base(file2.Name())}}
	} else {
		sameTokenOtherFile = emit.Token{Body: []byte(sameContent), Attributes: map[string]any{attrs.LogFileName: filepath.Base(file1.Name())}}
	}
	newFromFile1 := emit.Token{Body: []byte(newContent1), Attributes: map[string]any{attrs.LogFileName: filepath.Base(file1.Name())}}
	newFromFile2 := emit.Token{Body: []byte(newContent2), Attributes: map[string]any{attrs.LogFileName: filepath.Base(file2.Name())}}
	sink.ExpectCalls(t, sameTokenOtherFile, newFromFile1, newFromFile2)
}

func TestNoLostPartial(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.FingerprintSize = 18
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)
	operator.persister = testutil.NewMockPersister("test")

	// Two same fingerprint file , and smaller than config size
	file1 := filetest.OpenTempWithPattern(t, tempDir, "*.log1")
	file2 := filetest.OpenTempWithPattern(t, tempDir, "*.log2")

	sameContent := "aaaaaaaaaaa"
	filetest.WriteString(t, file1, sameContent+"\n")
	filetest.WriteString(t, file2, sameContent+"\n")
	operator.poll(t.Context())

	token, attributes := sink.NextCall(t)
	require.Equal(t, []byte(sameContent), token)
	sink.ExpectNoCallsUntil(t, 100*time.Millisecond)
	operator.wg.Wait()

	newContent1 := "additional content in file 1 only"
	filetest.WriteString(t, file1, newContent1+"\n")

	var otherFileName string
	if attributes[attrs.LogFileName].(string) == filepath.Base(file1.Name()) {
		otherFileName = filepath.Base(file2.Name())
	} else {
		otherFileName = filepath.Base(file1.Name())
	}

	var foundSameFromOtherFile, foundNewFromFileOne bool
	require.Eventually(t, func() bool {
		operator.poll(t.Context())
		defer operator.wg.Wait()

		token, attributes = sink.NextCall(t)
		switch {
		case string(token) == sameContent && attributes[attrs.LogFileName].(string) == otherFileName:
			foundSameFromOtherFile = true
		case string(token) == newContent1 && attributes[attrs.LogFileName].(string) == filepath.Base(file1.Name()):
			foundNewFromFileOne = true
		default:
			t.Errorf("unexpected token from file %q: %s", filepath.Base(attributes[attrs.LogFileName].(string)), token)
		}
		return foundSameFromOtherFile && foundNewFromFileOne
	}, time.Second, 100*time.Millisecond)
}

func TestNoTracking(t *testing.T) {
	testCases := []struct {
		testName     string
		noTracking   bool
		expectReplay bool
	}{
		{"tracking_enabled", false, false},
		{"tracking_disabled", true, true},
	}

	for _, tc := range testCases {
		t.Run(tc.testName, func(t *testing.T) {
			tempDir := t.TempDir()
			cfg := NewConfig().includeDir(tempDir)
			cfg.StartAt = "beginning"
			cfg.PollInterval = 1000 * time.Hour // We control the polling within the test.

			opts := make([]Option, 0)
			if tc.noTracking {
				opts = append(opts, WithNoTracking())
			}
			operator, sink := testManager(t, cfg, opts...)

			temp := filetest.OpenTemp(t, tempDir)
			filetest.WriteString(t, temp, " testlog1 \n")

			require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
			defer func() {
				require.NoError(t, operator.Stop())
			}()

			operator.poll(t.Context())
			sink.ExpectToken(t, []byte("testlog1"))

			// Poll again and see if the file is replayed.
			operator.poll(t.Context())
			if tc.expectReplay {
				sink.ExpectToken(t, []byte("testlog1"))
			} else {
				sink.ExpectNoCalls(t)
			}
		})
	}
}

func symlinkTestCreateLogFile(t *testing.T, tempDir string, fileIdx, numLogLines int) (path string, tokens [][]byte) {
	logFilePath := fmt.Sprintf("%s/%d.log", tempDir, fileIdx)
	temp1 := filetest.OpenFile(t, logFilePath)
	for i := range numLogLines {
		msg := fmt.Sprintf("[fileIdx %2d] This is a simple log line with the number %3d", fileIdx, i)
		filetest.WriteString(t, temp1, msg+"\n")
		tokens = append(tokens, []byte(msg))
	}
	temp1.Close()
	return logFilePath, tokens
}

// TestReadGzipCompressedLogsFromBeginning tests that, when starting from beginning of a gzip compressed file, we
// read all the lines that are already there
func TestReadGzipCompressedLogsFromBeginning(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir).withGzip()
	cfg.StartAt = "beginning"
	operator, sink := testManager(t, cfg)

	// Create a file, then start
	temp := filetest.OpenTempWithPattern(t, tempDir, "*.gz")
	writer := gzip.NewWriter(temp)

	_, err := writer.Write([]byte("testlog1\ntestlog2\n"))
	require.NoError(t, err)

	require.NoError(t, writer.Close())

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	defer func() {
		require.NoError(t, operator.Stop())
	}()

	sink.ExpectToken(t, []byte("testlog1"))
	sink.ExpectToken(t, []byte("testlog2"))
}

// TestReadGzipCompressedLogsFromEnd tests that, when starting at the end of a gzip compressed file, we
// read all the lines that are added afterward
func TestReadGzipCompressedLogsFromEnd(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir).withGzip()
	cfg.StartAt = "end"
	operator, sink := testManager(t, cfg)

	// Create a file, then start
	temp := filetest.OpenTempWithPattern(t, tempDir, "*.gz")

	appendToLog := func(t *testing.T, content string) {
		writer := gzip.NewWriter(temp)
		_, err := writer.Write([]byte(content))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
	}

	appendToLog(t, "testlog1\ntestlog2\n")

	// poll for the first time - this should not lead to emitted
	// logs as those were already in the existing file
	operator.poll(t.Context())

	// append new content to the log and poll again - this should be picked up
	appendToLog(t, "testlog3\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog3"))

	// do another iteration to verify correct setting of compressed reader offset
	appendToLog(t, "testlog4\n")
	operator.poll(t.Context())
	sink.ExpectToken(t, []byte("testlog4"))
}

func TestArchive(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig().includeDir(tempDir)
	cfg.StartAt = "beginning"
	// store metadata of last 50 poll cycles
	cfg.PollsToArchive = 50

	temp := filetest.OpenTempWithPattern(t, tempDir, "file.log")
	filetest.WriteString(t, temp, "testlog1\n")
	require.NoError(t, temp.Close())

	operator, sink := testManager(t, cfg)
	operator.poll(t.Context())

	archiveFile := func(path string) {
		require.NoError(t, os.Remove(path))
		// Poll until the closed reader ages out of the three known-files generations into the archive
		for range 4 {
			operator.poll(t.Context())
		}
		require.Equal(t, 0, operator.tracker.TotalReaders())
	}

	sink.ExpectCall(t, []byte("testlog1"), map[string]any{
		attrs.LogFileName: filepath.Base(temp.Name()),
	})

	archiveFile(temp.Name())

	temp = filetest.OpenTempWithPattern(t, tempDir, "file.log")
	filetest.WriteString(t, temp, "testlog1\n")
	filetest.WriteString(t, temp, "testlog2\n")
	require.NoError(t, temp.Close())
	operator.poll(t.Context())

	sink.ExpectCall(t, []byte("testlog2"), map[string]any{
		attrs.LogFileName: filepath.Base(temp.Name()),
	})

	archiveFile(temp.Name())

	temp = filetest.OpenTempWithPattern(t, tempDir, "file.log")
	filetest.WriteString(t, temp, "testlog1\n")
	filetest.WriteString(t, temp, "testlog2\n")
	filetest.WriteString(t, temp, "testlog3\n")
	filetest.WriteString(t, temp, "testlog4\n")
	require.NoError(t, temp.Close())
	operator.poll(t.Context())

	log3 := emit.Token{Body: []byte("testlog3"), Attributes: map[string]any{attrs.LogFileName: filepath.Base(temp.Name())}}
	log4 := emit.Token{Body: []byte("testlog4"), Attributes: map[string]any{attrs.LogFileName: filepath.Base(temp.Name())}}

	sink.ExpectCalls(t, log3, log4)
}

func TestCopyTruncateResetsOffsetOnRestart_IdenticalFirstKB(t *testing.T) {
	t.Parallel()

	line := string(bytes.Repeat([]byte("a"), 1024)) // identical 1024B lines

	tempDir := t.TempDir()

	// Create the log file first so we can scope the include to its exact path.
	log := filetest.OpenTemp(t, tempDir)

	cfg := NewConfig()
	cfg.Include = append(cfg.Include, log.Name())
	cfg.StartAt = "beginning"
	cfg.FingerprintSize = 1000 // identical prefix across rotations
	cfg.OnTruncate = OnTruncateReadWholeFile

	// Manager #1 (manual polling, no background goroutine)
	op1, sink1 := testManager(t, cfg)
	op1.persister = testutil.NewUnscopedMockPersister()

	// Write 20 lines
	for range 20 {
		filetest.WriteString(t, log, line+"\n")
	}

	// First poll: read the existing 20 lines
	op1.poll(t.Context())
	for range 20 {
		sink1.ExpectToken(t, []byte(line))
	}

	// Grab metadata before truncation -- this captures the stale offset
	// from reading the original 20 lines.
	metadata := op1.tracker.GetMetadata()
	require.NotEmpty(t, metadata)

	// Simulate truncation while op1 is "down" (no more polls)
	require.NoError(t, log.Truncate(0))
	_, err := log.Seek(0, 0)
	require.NoError(t, err)
	for range 10 {
		filetest.WriteString(t, log, line+"\n")
	}

	// Manager #2 (manual polling) resumes from persisted metadata
	op2, sink2 := testManager(t, cfg)
	op2.persister = testutil.NewUnscopedMockPersister()

	// Load stale metadata so op2 sees the old (large) offset
	op2.tracker.LoadMetadata(metadata)

	// On poll, stored offset > current file size is detected.
	// With read_whole_file, offset resets to 0, so all 10 lines are read.
	op2.poll(t.Context())
	for range 10 {
		sink2.ExpectToken(t, []byte(line))
	}
	sink2.ExpectNoCalls(t)
}

// TestTopNZeroNoDuplication verifies end-to-end that when top_n is explicitly
// set to 0, ordering_criteria.sort_by=mtime tracks all matching files without
// duplication. Before this fix, the zero value silently meant "default to 1",
// which caused massive duplication with multiple actively-written files (the
// 3-generation knownFiles window could not sustain all files, readers were
// discarded, and files were re-read from offset 0 when rediscovered).
// Regression test for #47444.
func TestTopNZeroNoDuplication(t *testing.T) {
	// NOT parallel — modifies the global mtime sort feature gate
	require.NoError(t, featuregate.GlobalRegistry().Set(metadata.FilelogMtimeSortTypeFeatureGate.ID(), true))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.FilelogMtimeSortTypeFeatureGate.ID(), false))
	})

	tempDir := t.TempDir()
	cfg := NewConfig()
	cfg.Include = []string{filepath.Join(tempDir, "*.log")}
	cfg.PollInterval = 50 * time.Millisecond
	cfg.StartAt = "beginning"
	topN := 0
	cfg.OrderingCriteria = matcher.OrderingCriteria{
		SortBy: []matcher.Sort{
			{SortType: "mtime"},
		},
		TopN: &topN, // Explicit 0 means "match all files"
	}

	sink := emittest.NewSink(emittest.WithCallBuffer(100000), emittest.WithTimeout(500*time.Millisecond))
	operator := testManagerWithSink(t, cfg, sink)

	// Create 10 files — more than the 3-generation knownFiles window can sustain
	// with top_n=1. Each file gets a unique initial line, and we use os.Chtimes
	// to set deterministically-staggered mtimes instead of relying on filesystem
	// time resolution and time.Sleep between operations.
	const numFiles = 10
	const rounds = 20
	baseTime := time.Now()
	files := make([]*os.File, numFiles)
	for i := range files {
		name := filepath.Join(tempDir, fmt.Sprintf("host%02d.log", i))
		f, err := os.Create(name)
		require.NoError(t, err)
		_, err = fmt.Fprintf(f, "init-host%02d\n", i)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		mtime := baseTime.Add(time.Duration(i) * time.Second)
		require.NoError(t, os.Chtimes(name, mtime, mtime))
		files[i], err = os.OpenFile(name, os.O_APPEND|os.O_WRONLY, 0o600)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		for _, f := range files {
			f.Close()
		}
	})

	require.NoError(t, operator.Start(testutil.NewUnscopedMockPersister()))
	t.Cleanup(func() { require.NoError(t, operator.Stop()) })

	// Write unique lines to each file in round-robin. After each write we chtimes
	// to a strictly-later mtime than any previous file's mtime, so different
	// files "win" the mtime competition on different polls without relying on
	// time.Sleep between writes.
	for round := 1; round <= rounds; round++ {
		for i, f := range files {
			msg := fmt.Sprintf("host%02d-round%02d", i, round)
			_, err := fmt.Fprintf(f, "%s\n", msg)
			require.NoError(t, err)
			require.NoError(t, f.Sync())
			mtime := baseTime.Add(time.Duration(numFiles+(round-1)*numFiles+i) * time.Second)
			require.NoError(t, os.Chtimes(f.Name(), mtime, mtime))
		}
	}

	// Wait until all unique tokens (init + each round per file) have been
	// emitted. EventuallyWithT replaces a fixed sleep so the test adapts to
	// the host's processing speed instead of relying on a brittle wall-clock
	// guess.
	const expectedUniqueTokens = numFiles * (1 + rounds)
	tokenCounts := make(map[string]int)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		for {
			token := sink.NextTokenWithin(0)
			if token == nil {
				break
			}
			tokenCounts[string(token)]++
		}
		assert.GreaterOrEqualf(c, len(tokenCounts), expectedUniqueTokens,
			"expected %d unique tokens, have %d", expectedUniqueTokens, len(tokenCounts))
	}, 30*time.Second, 100*time.Millisecond)

	// Drain a tail window so any duplicate emissions arriving after the last
	// unique token still get counted.
	for {
		token := sink.NextTokenWithin(500 * time.Millisecond)
		if token == nil {
			break
		}
		tokenCounts[string(token)]++
	}

	var duplicates []string
	for token, count := range tokenCounts {
		if count > 1 {
			duplicates = append(duplicates, fmt.Sprintf("%s (x%d)", token, count))
		}
	}

	assert.Empty(t, duplicates, "Expected no duplicates with top_n=0 (unlimited)")
}

// TestSkipUnmodifiedFiles verifies that with skip_unmodified_files enabled, a
// file whose path+mtime is unchanged between polls skips the
// open/fingerprint/read cycle on the second poll. Exercised by: first poll
// consumes the file and stamps LastObservedPath/LastObservedMtime; second poll
// sees the same path+mtime and the tracker's TryReuseByPathMtime handles reuse.
func TestSkipUnmodifiedFiles(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	cfg := NewConfig()
	cfg.Include = []string{filepath.Join(tempDir, "*.log")}
	cfg.StartAt = "beginning"
	cfg.SkipUnmodifiedFiles = true

	op, sink := testManager(t, cfg)
	op.persister = testutil.NewUnscopedMockPersister()

	path := filepath.Join(tempDir, "a.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	filetest.WriteString(t, f, "line1\n")
	require.NoError(t, f.Close())

	// First poll: file is new, opens and reads. Metadata should be stamped.
	op.poll(t.Context())
	sink.ExpectToken(t, []byte("line1"))

	// Inspect tracked metadata — one of the entries (the reader in
	// previousPollFiles or its closed metadata) should have LastObservedPath
	// set to our file and a non-zero LastObservedMtime.
	var stampedMd *reader.Metadata
	for _, md := range op.tracker.GetMetadata() {
		if md.LastObservedPath == path {
			stampedMd = md
			break
		}
	}
	require.NotNil(t, stampedMd, "expected at least one tracked metadata to carry LastObservedPath for the file")
	require.False(t, stampedMd.LastObservedMtime.IsZero(), "expected LastObservedMtime to be stamped")
	firstMtime := stampedMd.LastObservedMtime
	firstOffset := stampedMd.Offset

	// Second poll: file is unchanged. Because skip_unmodified_files is on and
	// mtime matches, the tracker should reuse the metadata without opening the
	// file again. No new tokens should appear.
	op.poll(t.Context())
	sink.ExpectNoCalls(t)

	// The metadata should still be tracked (reuse path promotes it into the
	// fresh generation). Offset and mtime should be unchanged.
	var postReuseMd *reader.Metadata
	for _, md := range op.tracker.GetMetadata() {
		if md.LastObservedPath == path {
			postReuseMd = md
			break
		}
	}
	require.NotNil(t, postReuseMd, "metadata should still be tracked after the skip poll")
	assert.Equal(t, firstMtime, postReuseMd.LastObservedMtime, "mtime should be unchanged since the file was not modified")
	assert.Equal(t, firstOffset, postReuseMd.Offset, "offset should be unchanged since no read happened")
}
