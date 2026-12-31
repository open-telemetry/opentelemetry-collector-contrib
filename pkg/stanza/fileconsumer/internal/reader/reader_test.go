// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package reader

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/unicode"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/attrs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/emit"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/fingerprint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/scanner"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/stanzatime"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/split"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/trim"
)

func TestGetBufPtrFromPoolWithUnexpectedEntry(t *testing.T) {
	r := &Reader{
		bufPool:           &sync.Pool{New: func() any { return "unexpected" }},
		initialBufferSize: 128,
	}

	buf := r.getBufPtrFromPool()
	require.NotNil(t, buf)
	require.Empty(t, *buf)
	require.Equal(t, r.initialBufferSize, cap(*buf))
}

func TestFileReader_FingerprintUpdated(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	temp := filetest.OpenTemp(t, tempDir)
	tempCopy := filetest.OpenFile(t, temp.Name())

	f, sink := testFactory(t)
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	reader, err := f.NewReader(tempCopy, fp)
	require.NoError(t, err)
	defer reader.Close()

	filetest.WriteString(t, temp, "testlog1\n")
	reader.ReadToEnd(t.Context())
	sink.ExpectToken(t, []byte("testlog1"))
	require.Equal(t, fingerprint.New([]byte("testlog1\n")), reader.Fingerprint)
}

// Test that a fingerprint:
// - Starts empty
// - Updates as a file is read
// - Stops updating when the max fingerprint size is reached
// - Stops exactly at max fingerprint size, regardless of content
func TestFingerprintGrowsAndStops(t *testing.T) {
	t.Parallel()

	// Use a number with many factors.
	// Sometimes fingerprint length will align with
	// the end of a line, sometimes not. Test both.
	fpSize := 360

	// Use prime numbers to ensure variation in
	// whether or not they are factors of fpSize
	lineLens := []int{3, 5, 7, 11, 13, 17, 19, 23, 27}

	for _, lineLen := range lineLens {
		t.Run(fmt.Sprintf("%d", lineLen), func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			temp := filetest.OpenTemp(t, tempDir)
			tempCopy := filetest.OpenFile(t, temp.Name())

			f, _ := testFactory(t, withSinkChanSize(3*fpSize/lineLen), withFingerprintSize(fpSize))
			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			require.Equal(t, fingerprint.New([]byte("")), fp)

			reader, err := f.NewReader(tempCopy, fp)
			require.NoError(t, err)
			defer reader.Close()

			// keep track of what has been written to the file
			var fileContent []byte

			// keep track of expected fingerprint size
			expectedFP := 0

			// Write lines until file is much larger than the length of the fingerprint
			for len(fileContent) < 2*fpSize {
				expectedFP += lineLen
				if expectedFP > fpSize {
					expectedFP = fpSize
				}

				line := string(filetest.TokenWithLength(lineLen-1)) + "\n"
				fileContent = append(fileContent, []byte(line)...)

				filetest.WriteString(t, temp, line)
				reader.ReadToEnd(t.Context())
				require.Equal(t, fingerprint.New(fileContent[:expectedFP]), reader.Fingerprint)
			}
		})
	}
}

// This is same test like TestFingerprintGrowsAndStops, but with additional check for fingerprint size check
// Test that a fingerprint:
// - Starts empty
// - Updates as a file is read
// - Stops updating when the max fingerprint size is reached
// - Stops exactly at max fingerprint size, regardless of content
// - Do not change size after fingerprint configuration change
func TestFingerprintChangeSize(t *testing.T) {
	t.Parallel()

	// Use a number with many factors.
	// Sometimes fingerprint length will align with
	// the end of a line, sometimes not. Test both.
	fpSize := 360

	// Use prime numbers to ensure variation in
	// whether or not they are factors of fpSize
	lineLens := []int{3, 4, 5, 6, 7, 8, 11, 12, 13, 17, 19, 23, 27, 36}

	for _, lineLen := range lineLens {
		t.Run(fmt.Sprintf("%d", lineLen), func(t *testing.T) {
			t.Parallel()

			f, _ := testFactory(t, withSinkChanSize(3*fpSize/lineLen), withFingerprintSize(fpSize))

			tempDir := t.TempDir()
			temp := filetest.OpenTemp(t, tempDir)

			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			require.Equal(t, fingerprint.New([]byte("")), fp)

			reader, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
			require.NoError(t, err)

			// keep track of what has been written to the file
			var fileContent []byte

			// keep track of expected fingerprint size
			expectedFP := 0

			// Write lines until file is much larger than the length of the fingerprint
			for len(fileContent) < 2*fpSize {
				expectedFP += lineLen
				if expectedFP > fpSize {
					expectedFP = fpSize
				}

				line := string(filetest.TokenWithLength(lineLen-1)) + "\n"
				fileContent = append(fileContent, []byte(line)...)

				filetest.WriteString(t, temp, line)
				reader.ReadToEnd(t.Context())
				require.Equal(t, fingerprint.New(fileContent[:expectedFP]), reader.Fingerprint)
			}

			// Recreate the factory with a larger fingerprint size
			fpSizeUp := fpSize * 2
			f, _ = testFactory(t, withSinkChanSize(3*fpSize/lineLen), withFingerprintSize(fpSizeUp))

			// Recreate the reader with the new factory
			reader, err = f.NewReaderFromMetadata(filetest.OpenFile(t, temp.Name()), reader.Close())
			require.NoError(t, err)

			line := string(filetest.TokenWithLength(lineLen-1)) + "\n"
			fileContent = append(fileContent, []byte(line)...)

			filetest.WriteString(t, temp, line)
			reader.ReadToEnd(t.Context())
			require.Equal(t, fingerprint.New(fileContent[:fpSizeUp]), reader.Fingerprint)

			// Recreate the factory with a smaller fingerprint size
			fpSizeDown := fpSize / 2
			f, _ = testFactory(t, withSinkChanSize(3*fpSize/lineLen), withFingerprintSize(fpSizeDown))

			// Recreate the reader with the new factory
			reader, err = f.NewReaderFromMetadata(filetest.OpenFile(t, temp.Name()), reader.Close())
			require.NoError(t, err)

			line = string(filetest.TokenWithLength(lineLen-1)) + "\n"
			fileContent = append(fileContent, []byte(line)...)

			filetest.WriteString(t, temp, line)
			reader.ReadToEnd(t.Context())
			require.Equal(t, fingerprint.New(fileContent[:fpSizeDown]), reader.Fingerprint)
		})
	}
}

func TestFlushPeriodEOF(t *testing.T) {
	tempDir := t.TempDir()
	temp := filetest.OpenTemp(t, tempDir)

	// Create a long enough initial token, so the scanner can't read the whole file at once
	aContentLength := 2 * 16 * 1024
	content := []byte(strings.Repeat("a", aContentLength))
	content = append(content, '\n', 'b')
	_, err := temp.WriteString(string(content))
	require.NoError(t, err)

	flushPeriod := time.Millisecond
	f, sink := testFactory(t, withFlushPeriod(flushPeriod))
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)
	assert.Equal(t, int64(0), r.Offset)

	clock := stanzatime.NewAlwaysIncreasingClock()
	stanzatime.Now = clock.Now
	stanzatime.Since = clock.Since
	defer func() {
		stanzatime.Now = time.Now
		stanzatime.Since = time.Since
	}()

	// First ReadToEnd should not emit only the terminated token
	r.ReadToEnd(t.Context())
	sink.ExpectToken(t, content[0:aContentLength])

	// Advance time past the flush period
	clock.Advance(2 * flushPeriod)

	// Second ReadToEnd should emit the unterminated token because of flush timeout
	r.ReadToEnd(t.Context())
	sink.ExpectToken(t, []byte{'b'})
}

func TestUntermintedLongLogEntry(t *testing.T) {
	tempDir := t.TempDir()
	temp := filetest.OpenTemp(t, tempDir)

	// Create a log entry longer than DefaultBufferSize (16KB) but shorter than maxLogSize
	content := filetest.TokenWithLength(20 * 1024) // 20KB
	_, err := temp.WriteString(string(content))    // no newline
	require.NoError(t, err)

	// Use a controlled clock. It advances by 1ns each time Now() is called, which may happen
	// a few times during a call to ReadToEnd.
	clock := stanzatime.NewAlwaysIncreasingClock()
	stanzatime.Now = clock.Now
	stanzatime.Since = clock.Since
	defer func() {
		stanzatime.Now = time.Now
		stanzatime.Since = time.Since
	}()

	// Use a long flush period to ensure it does not expire DURING a ReadToEnd
	flushPeriod := time.Second

	f, sink := testFactory(t, withFlushPeriod(flushPeriod))
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)
	assert.Equal(t, int64(0), r.Offset)

	// First ReadToEnd should not emit anything as flush period hasn't expired
	r.ReadToEnd(t.Context())
	sink.ExpectNoCalls(t)

	// Advance time past the flush period to test behavior after timer is expired
	clock.Advance(2 * flushPeriod)

	// Second ReadToEnd should emit the full untruncated token
	r.ReadToEnd(t.Context())
	sink.ExpectToken(t, content)

	sink.ExpectNoCalls(t)
}

func TestUntermintedLogEntryGrows(t *testing.T) {
	tempDir := t.TempDir()
	temp := filetest.OpenTemp(t, tempDir)

	// Create a log entry longer than DefaultBufferSize (16KB) but shorter than maxLogSize
	content := filetest.TokenWithLength(20 * 1024) // 20KB
	_, err := temp.WriteString(string(content))    // no newline
	require.NoError(t, err)

	// Use a controlled clock. It advances by 1ns each time Now() is called, which may happen
	// a few times during a call to ReadToEnd.
	clock := stanzatime.NewAlwaysIncreasingClock()
	stanzatime.Now = clock.Now
	stanzatime.Since = clock.Since
	defer func() {
		stanzatime.Now = time.Now
		stanzatime.Since = time.Since
	}()

	// Use a long flush period to ensure it does not expire DURING a ReadToEnd
	flushPeriod := time.Second

	f, sink := testFactory(t, withFlushPeriod(flushPeriod))
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)
	assert.Equal(t, int64(0), r.Offset)

	// First ReadToEnd should not emit anything as flush period hasn't expired
	r.ReadToEnd(t.Context())
	sink.ExpectNoCalls(t)

	// Advance time past the flush period to test behavior after timer is expired
	clock.Advance(2 * flushPeriod)

	// Write additional unterminated content to ensure all is picked up in the same token
	// The flusher should notice new data and not return anything on the next call
	additionalContext := filetest.TokenWithLength(1024)
	_, err = temp.WriteString(string(additionalContext)) // no newline
	require.NoError(t, err)

	r.ReadToEnd(t.Context())
	sink.ExpectNoCalls(t)

	// Advance time past the flush period to test behavior after timer is expired
	clock.Advance(2 * flushPeriod)

	// Finally, since we haven't seen new data, flusher should emit the token
	r.ReadToEnd(t.Context())
	sink.ExpectToken(t, append(content, additionalContext...))

	sink.ExpectNoCalls(t)
}

// TestFileCacheAdvise verifies that enabling file_cache_advise does not affect the
// correctness of token emission.
func TestFileCacheAdvise(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	temp := filetest.OpenTemp(t, tempDir)

	const numLines = 10
	for i := range numLines {
		filetest.WriteString(t, temp, fmt.Sprintf("log line %d\n", i))
	}

	f, sink := testFactory(t)
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)
	defer r.Close()

	r.fileCacheAdvise = true
	r.maxBatchSize = 3

	r.ReadToEnd(t.Context())

	for i := range numLines {
		sink.ExpectToken(t, fmt.Appendf(nil, "log line %d", i))
	}
	sink.ExpectNoCalls(t)
}

func BenchmarkFileReadASCII(b *testing.B) {
	benchmarkFileRead(b, unicode.UTF8, string(filetest.TokenWithLength(999)))
}

func BenchmarkFileReadUTF8(b *testing.B) {
	benchmarkFileRead(b, unicode.UTF8, strings.Repeat("hello é✨🌍🚀!", 50))
}

func BenchmarkFileReadInvalidUTF8(b *testing.B) {
	line := string(filetest.TokenWithLength(998)) + "\xff"
	require.False(b, utf8.ValidString(line))
	benchmarkFileRead(b, unicode.UTF8, line)
}

func BenchmarkFileReadUTF16(b *testing.B) {
	utf16le := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)
	benchmarkFileRead(b, utf16le, strings.Repeat("hello é✨🌍🚀!", 50))
}

func benchmarkFileRead(b *testing.B, enc encoding.Encoding, line string) {
	fileName, f, counter := setupBenchmark(b, enc, line)
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; b.Loop(); i++ {
		file, err := os.OpenFile(fileName, os.O_CREATE|os.O_RDWR, 0o600)
		require.NoError(b, err)
		fp, err := f.NewFingerprint(file)
		require.NoError(b, err)
		reader, err := f.NewReader(file, fp)
		require.NoError(b, err)
		reader.ReadToEnd(b.Context())
		assert.EqualValues(b, (i+1)*101, counter.Load())
		reader.Close()
	}
}

func BenchmarkReadContentsASCII(b *testing.B) {
	benchmarkReadContents(b, unicode.UTF8, string(filetest.TokenWithLength(999)))
}

func BenchmarkReadContentsUTF8(b *testing.B) {
	benchmarkReadContents(b, unicode.UTF8, strings.Repeat("hello é✨🌍🚀!", 50))
}

func BenchmarkReadContentsInvalidUTF8(b *testing.B) {
	line := string(filetest.TokenWithLength(998)) + "\xff"
	require.False(b, utf8.ValidString(line))
	benchmarkReadContents(b, unicode.UTF8, line)
}

func BenchmarkReadContentsUTF16(b *testing.B) {
	utf16le := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)
	benchmarkReadContents(b, utf16le, strings.Repeat("hello é✨🌍🚀!", 50))
}

func benchmarkReadContents(b *testing.B, enc encoding.Encoding, line string) {
	fileName, f, counter := setupBenchmark(b, enc, line)

	file, err := os.OpenFile(fileName, os.O_RDONLY, 0o600)
	require.NoError(b, err)
	defer file.Close()

	fp, err := f.NewFingerprint(file)
	require.NoError(b, err)
	reader, err := f.NewReader(file, fp)
	require.NoError(b, err)
	defer reader.Close()

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; b.Loop(); i++ {
		reader.Offset = 0
		reader.RecordNum = 0
		reader.ReadToEnd(b.Context())
		assert.EqualValues(b, (i+1)*101, counter.Load())
	}
}

func setupBenchmark(b *testing.B, enc encoding.Encoding, line string) (string, *Factory, *atomic.Int64) {
	tempDir := b.TempDir()
	temp := filetest.OpenTemp(b, tempDir)

	firstLine := temp.Name() + "\n"
	encodedLine := line + "\n"
	if enc != unicode.UTF8 {
		encoder := enc.NewEncoder()
		var err error
		firstLine, err = encoder.String(firstLine)
		require.NoError(b, err)
		encodedLine, err = encoder.String(encodedLine)
		require.NoError(b, err)
	}
	_, err := temp.WriteString(firstLine)
	require.NoError(b, err)

	for range 100 {
		_, err = temp.WriteString(encodedLine)
		require.NoError(b, err)
	}

	counter := &atomic.Int64{}
	f := newTestFactoryWithEncoding(b, enc, func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
		counter.Add(int64(len(tokens)))
		return nil
	})
	return temp.Name(), f, counter
}

func newTestFactory(tb testing.TB, callback emit.Callback) *Factory {
	return newTestFactoryWithEncoding(tb, unicode.UTF8, callback)
}

func newTestFactoryWithEncoding(tb testing.TB, enc encoding.Encoding, callback emit.Callback) *Factory {
	splitFunc, err := split.Config{}.Func(enc, false, defaultMaxLogSize)
	require.NoError(tb, err)

	return &Factory{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
		FromBeginning:     true,
		FingerprintSize:   fingerprint.DefaultSize,
		InitialBufferSize: scanner.DefaultBufferSize,
		MaxLogSize:        defaultMaxLogSize,
		Encoding:          enc,
		SplitFunc:         splitFunc,
		TrimFunc:          trim.Whitespace,
		FlushTimeout:      defaultFlushPeriod,
		EmitFunc:          callback,
		Attributes: attrs.Resolver{
			IncludeFileName: true,
		},
	}
}

func TestReadContentsCancelledDuringEmit(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name              string
		content           string
		maxBatchSize      int
		cancelOnCall      int
		expectedOffset    int64
		expectedRecordNum int64
	}{
		{
			name:              "full_batch",
			content:           "line1\nline2\nline3\nline4\n",
			maxBatchSize:      2,
			cancelOnCall:      2,
			expectedOffset:    int64(len("line1\nline2\n")),
			expectedRecordNum: 2,
		},
		{
			name:              "end_of_file",
			content:           "line1\nline2\n",
			maxBatchSize:      100,
			cancelOnCall:      1,
			expectedOffset:    0,
			expectedRecordNum: 0,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			temp := filetest.OpenTemp(t, t.TempDir())
			filetest.WriteString(t, temp, tc.content)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var calls int
			f := newTestFactory(t, func(ctx context.Context, _ [][]byte, _ map[string]any, _ int64, _ []int64) error {
				calls++
				if calls == tc.cancelOnCall {
					// Simulate Stop() canceling the context while the emit is blocked.
					cancel()
					return ctx.Err()
				}
				return nil
			})

			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			reader, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
			require.NoError(t, err)
			defer reader.Close()
			reader.maxBatchSize = tc.maxBatchSize

			reader.ReadToEnd(ctx)

			assert.Equal(t, tc.cancelOnCall, calls)
			assert.Equal(t, tc.expectedOffset, reader.Offset)
			assert.Equal(t, tc.expectedRecordNum, reader.RecordNum)
		})
	}
}

func TestReadContentsEmitErrorAdvancesOffset(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name          string
		content       string
		maxBatchSize  int
		expectedCalls int
	}{
		{
			name:          "full_batch",
			content:       "line1\nline2\nline3\nline4\n",
			maxBatchSize:  2,
			expectedCalls: 2,
		},
		{
			name:          "end_of_file",
			content:       "line1\nline2\n",
			maxBatchSize:  100,
			expectedCalls: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			temp := filetest.OpenTemp(t, t.TempDir())
			filetest.WriteString(t, temp, tc.content)

			var calls int
			f := newTestFactory(t, func(context.Context, [][]byte, map[string]any, int64, []int64) error {
				calls++
				return errors.New("emit failed")
			})

			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			reader, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
			require.NoError(t, err)
			defer reader.Close()
			reader.maxBatchSize = tc.maxBatchSize

			reader.ReadToEnd(t.Context())

			// The context is still live, so a failed emit is not retried: the offset moves past the batch.
			assert.Equal(t, tc.expectedCalls, calls)
			assert.Equal(t, int64(len(tc.content)), reader.Offset)
			assert.Equal(t, int64(strings.Count(tc.content, "\n")), reader.RecordNum)

			// A later poll must not emit the failed batches again.
			reader.ReadToEnd(t.Context())
			assert.Equal(t, tc.expectedCalls, calls)
		})
	}
}

// errAfterCallsCtx reports cancellation once Err has been called more than n times. It cancels
// deterministically at a point that has no other hook, e.g. after the last emit has been checked.
type errAfterCallsCtx struct {
	context.Context
	n     int
	calls int
}

func (c *errAfterCallsCtx) Err() error {
	c.calls++
	if c.calls > c.n {
		return context.Canceled
	}
	return nil
}

func TestGzipCanceledAfterLastEmit(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "test.log.gz")
	gzipFile, err := os.Create(path)
	require.NoError(t, err)
	gzipWriter := gzip.NewWriter(gzipFile)
	_, err = gzipWriter.Write([]byte("line1\nline2\nline3\nline4\n"))
	require.NoError(t, err)
	require.NoError(t, gzipWriter.Close())
	require.NoError(t, gzipFile.Close())
	info, err := os.Stat(path)
	require.NoError(t, err)

	var calls int
	f := newTestFactory(t, func(context.Context, [][]byte, map[string]any, int64, []int64) error {
		calls++
		return nil
	})
	f.Compression = "gzip"

	file, err := os.Open(path)
	require.NoError(t, err)
	fp, err := f.NewFingerprint(file)
	require.NoError(t, err)
	reader, err := f.NewReader(file, fp)
	require.NoError(t, err)
	defer reader.Close()
	reader.maxBatchSize = 2

	// Each emitted batch checks the context once, so with 2 batches the context is reported as
	// canceled only after the last batch has been emitted successfully.
	ctx := &errAfterCallsCtx{Context: t.Context(), n: 2}
	reader.ReadToEnd(ctx)

	require.Equal(t, 2, calls)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	// Every batch was emitted before the cancellation, so the chunk is checkpointed instead of being
	// rolled back and read again.
	assert.Equal(t, info.Size(), reader.Offset)
	assert.Equal(t, int64(4), reader.RecordNum)
}

func TestDeleteAtEOFCancelledDuringEmit(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name           string
		cancel         bool
		expectDeleted  bool
		expectedOffset int64
	}{
		{
			name:           "emit_cancelled",
			cancel:         true,
			expectDeleted:  false,
			expectedOffset: 0,
		},
		{
			name:           "emit_succeeded",
			cancel:         false,
			expectDeleted:  true,
			expectedOffset: int64(len("line1\nline2\n")),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			temp := filetest.OpenTemp(t, t.TempDir())
			filetest.WriteString(t, temp, "line1\nline2\n")

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			f := newTestFactory(t, func(ctx context.Context, _ [][]byte, _ map[string]any, _ int64, _ []int64) error {
				if tc.cancel {
					// Simulate Stop() canceling the context while the emit is blocked.
					cancel()
					return ctx.Err()
				}
				return nil
			})
			f.DeleteAtEOF = true

			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			require.NoError(t, temp.Close())
			reader, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
			require.NoError(t, err)
			defer reader.Close()

			reader.ReadToEnd(ctx)

			assert.Equal(t, tc.expectedOffset, reader.Offset)
			if tc.expectDeleted {
				assert.NoFileExists(t, temp.Name())
			} else {
				assert.FileExists(t, temp.Name())
			}
		})
	}
}

func TestGzipCancelledDuringEmit(t *testing.T) {
	t.Parallel()

	for _, deleteAtEOF := range []bool{false, true} {
		t.Run(fmt.Sprintf("delete_at_eof_%t", deleteAtEOF), func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "test.log.gz")
			gzipFile, err := os.Create(path)
			require.NoError(t, err)
			gzipWriter := gzip.NewWriter(gzipFile)
			_, err = gzipWriter.Write([]byte("line1\nline2\nline3\nline4\n"))
			require.NoError(t, err)
			require.NoError(t, gzipWriter.Close())
			require.NoError(t, gzipFile.Close())

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var calls int
			f := newTestFactory(t, func(ctx context.Context, _ [][]byte, _ map[string]any, _ int64, _ []int64) error {
				calls++
				if calls == 2 {
					// Simulate Stop() canceling the context while the emit is blocked.
					cancel()
					return ctx.Err()
				}
				return nil
			})
			f.Compression = "gzip"
			f.DeleteAtEOF = deleteAtEOF

			file, err := os.Open(path)
			require.NoError(t, err)
			fp, err := f.NewFingerprint(file)
			require.NoError(t, err)
			reader, err := f.NewReader(file, fp)
			require.NoError(t, err)
			reader.maxBatchSize = 2

			reader.ReadToEnd(ctx)
			metadata := reader.Close()

			// The interrupted chunk must not be checkpointed.
			assert.Equal(t, int64(0), metadata.Offset)
			assert.Equal(t, int64(0), metadata.RecordNum)
			assert.FileExists(t, path)

			// After a restart the whole chunk is read again.
			restarted, sink := testFactory(t, withCompression("gzip"))
			restarted.DeleteAtEOF = deleteAtEOF
			file, err = os.Open(path)
			require.NoError(t, err)
			reader, err = restarted.NewReaderFromMetadata(file, metadata)
			require.NoError(t, err)

			reader.ReadToEnd(t.Context())
			sink.ExpectTokens(t, []byte("line1"), []byte("line2"), []byte("line3"), []byte("line4"))
			assert.Equal(t, int64(4), reader.RecordNum)
			reader.Close()

			if deleteAtEOF {
				assert.NoFileExists(t, path)
			} else {
				assert.FileExists(t, path)
			}
		})
	}
}

func TestUTF16CodeUnitAlignment(t *testing.T) {
	for _, tc := range []struct {
		name    string
		order   unicode.Endianness
		falseLF string
	}{
		{"LE", unicode.LittleEndian, "a\u0a05\u3000b"},
		{"BE", unicode.BigEndian, "a\u3000\u0a05b"},
	} {
		enc := unicode.UTF16(tc.order, unicode.IgnoreBOM)
		for _, size := range []int{1, scanner.DefaultBufferSize} {
			line := "ABC"
			if size > 1 {
				line = strings.Repeat("A", size/2+1)
			}
			limit := len(line)*2 - 1
			prefix := line[:len(line)-1]
			longLine := line + strings.Repeat("X", limit*2)
			for _, test := range []struct {
				name     string
				line     string
				buffer   int
				limit    int
				truncate bool
				flushAt  int
				want     []string
			}{
				{"aligned", line + tc.falseLF, size, defaultMaxLogSize, false, 0, []string{line + tc.falseLF}},
				{"start", line, size, defaultMaxLogSize, false, 0, []string{line}},
				{"checkpoint", line, size, defaultMaxLogSize, false, 0, []string{line}},
				{"flush", line, size, defaultMaxLogSize, false, 1, []string{line}},
				{"flushPrefix", line, size, defaultMaxLogSize, false, 3, []string{line[:1], line[1:]}},
				{"split", line, size, limit, false, 0, []string{prefix, line[len(prefix):]}},
				{"truncate", line, size, limit, true, 0, []string{prefix}},
				{"discard", longLine, size, limit, true, 0, []string{prefix}},
				{"oddBuffer", longLine, limit + 2, limit, true, 0, []string{prefix}},
			} {
				t.Run(fmt.Sprintf("%s/%d/%s", tc.name, size, test.name), func(t *testing.T) {
					f, sink := testFactory(t, func(c *testFactoryCfg) {
						c.encoding = enc
						c.initialBufferSize = test.buffer
						c.fromBeginning = test.name != "start"
						c.flushPeriod = time.Hour
						c.maxLogSize = test.limit
						c.truncateOnMaxLogSize = test.truncate
					})
					b, err := enc.NewEncoder().Bytes([]byte(test.line + "\nD\nE\n"))
					require.NoError(t, err)
					file := filetest.OpenTemp(t, t.TempDir())
					cut := 0
					if test.name == "start" || test.name == "checkpoint" {
						cut = 1
						_, err = file.Write(b[:cut])
						require.NoError(t, err)
					}
					fp, err := f.NewFingerprint(file)
					require.NoError(t, err)
					r, err := f.NewReader(file, fp)
					require.NoError(t, err)
					if test.name == "checkpoint" {
						m := r.Close()
						m.Offset = 1
						file = filetest.OpenFile(t, file.Name())
						r, err = f.NewReaderFromMetadata(file, m)
						require.NoError(t, err)
					}
					defer r.Close()
					if test.flushAt > 0 {
						cut = test.flushAt
						_, err = file.Write(b[:cut])
						require.NoError(t, err)
						r.ReadToEnd(t.Context())
						r.FlushState.LastDataChange = time.Now().Add(-2 * time.Hour)
						r.ReadToEnd(t.Context())
						require.Equal(t, int64(cut-1), r.Offset)
					}
					_, err = file.WriteAt(b[cut:], int64(cut))
					require.NoError(t, err)
					r.ReadToEnd(t.Context())
					require.Equal(t, int64(len(b)), r.Offset)
					require.Equal(t, int64(len(test.want)+2), r.RecordNum)
					for _, record := range test.want {
						sink.ExpectToken(t, []byte(record))
					}
					sink.ExpectToken(t, []byte("D"))
					sink.ExpectToken(t, []byte("E"))
				})
			}
		}
	}
}

func TestUTF16TruncateBufferedRecords(t *testing.T) {
	for _, order := range []unicode.Endianness{unicode.LittleEndian, unicode.BigEndian} {
		enc := unicode.UTF16(order, unicode.IgnoreBOM)
		for _, tc := range []struct {
			name  string
			input string
			limit int
			first string
		}{
			{"newline", strings.Repeat("A", 5000) + "\nD\nE\n", 1024, strings.Repeat("A", 512)},
			{"regex", "ABCXYDXYEXY", 8, "ABC"},
			{"custom", "AXYDXYEXY", 4, "A"},
		} {
			t.Run(fmt.Sprintf("%v/%s", enc, tc.name), func(t *testing.T) {
				f, sink := testFactory(t, func(c *testFactoryCfg) {
					c.encoding = enc
					c.initialBufferSize = scanner.DefaultBufferSize
					c.flushPeriod = time.Hour
					c.maxLogSize = tc.limit
					c.truncateOnMaxLogSize = true
					if tc.name == "regex" {
						c.splitCfg = split.Config{LineEndPattern: "XY", OmitPattern: true}
					}
				})
				if tc.name == "custom" {
					f.SplitFunc = func(data []byte, _ bool) (int, []byte, error) {
						if len(data) < 6 {
							return 0, nil, nil
						}
						return 6, data[:2], nil
					}
				}
				b, err := enc.NewEncoder().Bytes([]byte(tc.input))
				require.NoError(t, err)
				file := filetest.OpenTemp(t, t.TempDir())
				_, err = file.Write(b)
				require.NoError(t, err)
				fp, err := f.NewFingerprint(file)
				require.NoError(t, err)
				r, err := f.NewReader(file, fp)
				require.NoError(t, err)
				defer r.Close()

				r.ReadToEnd(t.Context())
				require.Equal(t, int64(len(b)), r.Offset)
				require.Equal(t, int64(3), r.RecordNum)
				require.False(t, r.TruncateSkipping)
				sink.ExpectToken(t, []byte(tc.first))
				sink.ExpectToken(t, []byte("D"))
				sink.ExpectToken(t, []byte("E"))
			})
		}
	}
}

type testChunkReader struct {
	chunks [][]byte
	idx    int
}

func (c *testChunkReader) Read(p []byte) (int, error) {
	if c.idx >= len(c.chunks) {
		return 0, io.EOF
	}
	ch := c.chunks[c.idx]
	n := copy(p, ch)
	if n < len(ch) {
		c.chunks[c.idx] = ch[n:]
	} else {
		c.idx++
	}
	return n, nil
}

func TestUTF16OddPartialReads(t *testing.T) {
	scanChunks := func(t *testing.T, r *Reader, enc encoding.Encoding, chunks [][]byte) ([]string, int64, error, bool) {
		t.Helper()
		buf := make([]byte, 0, r.initialBufferSize)
		s := scanner.New(&testChunkReader{chunks: chunks}, r.maxLogSize, buf, r.Offset, r.contentSplitFunc, false)
		dec := enc.NewDecoder()
		var toks []string
		for range 1000 {
			if !s.Scan() {
				return toks, s.Pos(), s.Error(), r.TruncateSkipping
			}
			out, err := dec.Bytes(bytes.Clone(s.Bytes()))
			require.NoError(t, err, "raw=%x", s.Bytes())
			toks = append(toks, string(out))
		}
		t.Fatal("infinite scan loop")
		return nil, 0, nil, false
	}

	newUTF16Reader := func(t *testing.T, enc encoding.Encoding, cfgFn func(*testFactoryCfg), customSplit bufio.SplitFunc) *Reader {
		t.Helper()
		f, _ := testFactory(t, func(c *testFactoryCfg) {
			c.encoding = enc
			c.initialBufferSize = scanner.DefaultBufferSize
			c.truncateOnMaxLogSize = true
			cfgFn(c)
		})
		if customSplit != nil {
			f.SplitFunc = customSplit
		}
		file := filetest.OpenTemp(t, t.TempDir())
		_, err := file.WriteString("0123456789abcdef")
		require.NoError(t, err)
		fp, err := f.NewFingerprint(file)
		require.NoError(t, err)
		r, err := f.NewReader(file, fp)
		require.NoError(t, err)
		t.Cleanup(func() {
			if r.Metadata != nil {
				r.Close()
			}
		})
		return r
	}

	for _, order := range []unicode.Endianness{unicode.LittleEndian, unicode.BigEndian} {
		enc := unicode.UTF16(order, unicode.IgnoreBOM)
		endianName := "LE"
		if order == unicode.BigEndian {
			endianName = "BE"
		}
		customDelim, err := enc.NewEncoder().Bytes([]byte("WXYZ"))
		require.NoError(t, err)
		prefix511 := strings.Repeat("A", 511)

		for _, tc := range []struct {
			name        string
			input       string
			limit       int
			flushPeriod time.Duration
			splitCfg    split.Config
			customSplit bool
			skipStart   bool
			chunks      func([]byte) [][]byte
			wantPos     func([]byte) int64
			wantToks    []string
		}{
			{
				name:     "LineEnd3Char_XYZ_Flush0",
				input:    "ABCXYZDXYZEXYZ",
				limit:    8,
				splitCfg: split.Config{LineEndPattern: "XYZ", OmitPattern: true},
				chunks:   func(b []byte) [][]byte { return [][]byte{b[:10], b[10:11], b[11:]} },
				wantToks: []string{"ABC", "D", "E"},
			},
			{
				name:     "LineEnd3Char_XYZ_EvenControl",
				input:    "ABCXYZDXYZEXYZ",
				limit:    8,
				splitCfg: split.Config{LineEndPattern: "XYZ", OmitPattern: true},
				chunks:   func(b []byte) [][]byte { return [][]byte{b[:10], b[10:12], b[12:]} },
				wantToks: []string{"ABC", "D", "E"},
			},
			{
				name:        "LineEnd3Char_XYZ_Limit1024",
				input:       prefix511 + "XYZDXYZEXYZ",
				limit:       1024,
				flushPeriod: time.Hour,
				splitCfg:    split.Config{LineEndPattern: "XYZ", OmitPattern: true},
				chunks:      func(b []byte) [][]byte { return [][]byte{b[:1026], b[1026:1027], b[1027:]} },
				wantToks:    []string{prefix511, "D", "E"},
			},
			{
				name:     "LineStart_OmitFalse_Flush0",
				input:    "STARTASTARTBSTARTC",
				limit:    14,
				splitCfg: split.Config{LineStartPattern: "START", OmitPattern: false},
				chunks:   func(b []byte) [][]byte { return [][]byte{b[:16], b[16:17], b[17:]} },
				wantPos:  func(b []byte) int64 { return int64(len(b) - 12) },
				wantToks: []string{"STARTA", "STARTB"},
			},
			{
				name:     "LineStart_OmitTrue_Flush0",
				input:    "STARTASTARTBSTARTC",
				limit:    14,
				splitCfg: split.Config{LineStartPattern: "START", OmitPattern: true},
				chunks:   func(b []byte) [][]byte { return [][]byte{b[:16], b[16:17], b[17:]} },
				wantPos:  func(b []byte) int64 { return int64(len(b) - 12) },
				wantToks: []string{"A", "B"},
			},
			{
				name:        "SkipMode_LineEnd2Char_XY",
				input:       "AAAAAAXYDXYEXY",
				limit:       4,
				flushPeriod: time.Hour,
				splitCfg:    split.Config{LineEndPattern: "XY", OmitPattern: true},
				chunks:      func(b []byte) [][]byte { return [][]byte{b[:10], b[10:11], b[11:14], b[14:15], b[15:]} },
				wantToks:    []string{"AA", "D", "E"},
			},
			{
				name:      "SkipMode_LineEnd2Char_XY_Flush0",
				input:     "AAAAAAXYDXYEXY",
				limit:     4,
				splitCfg:  split.Config{LineEndPattern: "XY", OmitPattern: true},
				skipStart: true,
				chunks:    func(b []byte) [][]byte { return [][]byte{b[:14], b[14:15], b[15:]} },
				wantToks:  []string{"D", "E"},
			},
			{
				name:      "SkipMode_LineEnd2Char_XY_EvenControl",
				input:     "AAAAAAXYDXYEXY",
				limit:     4,
				splitCfg:  split.Config{LineEndPattern: "XY", OmitPattern: true},
				skipStart: true,
				chunks:    func(b []byte) [][]byte { return [][]byte{b[:14], b[14:16], b[16:]} },
				wantToks:  []string{"D", "E"},
			},
			{
				name:        "SkipMode_LineEnd2Char_XY_Limit1024",
				input:       strings.Repeat("A", 600) + "XYDXYEXY",
				limit:       1024,
				flushPeriod: time.Hour,
				splitCfg:    split.Config{LineEndPattern: "XY", OmitPattern: true},
				skipStart:   true,
				chunks:      func(b []byte) [][]byte { return [][]byte{b[:1202], b[1202:1203], b[1203:]} },
				wantToks:    []string{"D", "E"},
			},
			{
				name:        "CustomSplitter_OddPartialRead_Flush0",
				input:       "AWXYZDWXYZEWXYZ",
				limit:       6,
				customSplit: true,
				chunks:      func(b []byte) [][]byte { return [][]byte{b[:8], b[8:9], b[9:]} },
				wantToks:    []string{"A", "D", "E"},
			},
			{
				name:     "LineEnd3Char_XYZ_OddThenEOF",
				input:    "ABCXYZDXYZEXYZ",
				limit:    8,
				splitCfg: split.Config{LineEndPattern: "XYZ", OmitPattern: true},
				chunks:   func(b []byte) [][]byte { return [][]byte{b[:10], b[10:11]} },
				wantPos:  func([]byte) int64 { return 0 },
				wantToks: nil,
			},
			{
				name:        "MaxLogSizeZero_Unlimited",
				input:       "ABCXYZDXYZEXYZ",
				limit:       0,
				flushPeriod: time.Hour,
				splitCfg:    split.Config{LineEndPattern: "XYZ", OmitPattern: true},
				chunks:      func(b []byte) [][]byte { return [][]byte{b[:10], b[10:11], b[11:]} },
				wantToks:    []string{"ABC", "D", "E"},
			},
			{
				name:        "MaxLogSizeNeg1_Unlimited",
				input:       "ABCXYZDXYZEXYZ",
				limit:       -1,
				flushPeriod: time.Hour,
				splitCfg:    split.Config{LineEndPattern: "XYZ", OmitPattern: true},
				chunks:      func(b []byte) [][]byte { return [][]byte{b[:10], b[10:11], b[11:]} },
				wantToks:    []string{"ABC", "D", "E"},
			},
		} {
			t.Run(endianName+"/"+tc.name, func(t *testing.T) {
				var custom bufio.SplitFunc
				if tc.customSplit {
					custom = func(data []byte, _ bool) (int, []byte, error) {
						idx := bytes.Index(data, customDelim)
						if idx >= 0 && idx%2 == 0 {
							return idx + len(customDelim), data[:idx], nil
						}
						return 0, nil, nil
					}
				}
				r := newUTF16Reader(t, enc, func(c *testFactoryCfg) {
					c.flushPeriod = tc.flushPeriod
					c.maxLogSize = tc.limit
					c.splitCfg = tc.splitCfg
				}, custom)
				r.TruncateSkipping = tc.skipStart
				b, encodeErr := enc.NewEncoder().Bytes([]byte(tc.input))
				require.NoError(t, encodeErr)

				toks, pos, scanErr, skip := scanChunks(t, r, enc, tc.chunks(b))
				require.NoError(t, scanErr)
				require.False(t, skip)
				wantPos := int64(len(b))
				if tc.wantPos != nil {
					wantPos = tc.wantPos(b)
				}
				require.Equal(t, wantPos, pos)
				require.Equal(t, tc.wantToks, toks)
			})
		}

		t.Run(endianName+"/Buf16383_NoNewline", func(t *testing.T) {
			f, sink := testFactory(t, func(c *testFactoryCfg) {
				c.encoding = enc
				c.initialBufferSize = scanner.DefaultBufferSize
				c.flushPeriod = time.Hour
				c.maxLogSize = 1024
				c.truncateOnMaxLogSize = true
			})
			full, encodeErr := enc.NewEncoder().Bytes([]byte(strings.Repeat("A", 8192) + "\nD\n"))
			require.NoError(t, encodeErr)
			file := filetest.OpenTemp(t, t.TempDir())
			_, err = file.Write(full[:16383])
			require.NoError(t, err)
			fp, err := f.NewFingerprint(file)
			require.NoError(t, err)
			r, err := f.NewReader(file, fp)
			require.NoError(t, err)
			defer r.Close()

			r.ReadToEnd(t.Context())
			require.Equal(t, int64(0), r.Offset)
			require.False(t, r.TruncateSkipping)

			_, err = file.WriteAt(full[16383:], 16383)
			require.NoError(t, err)
			r.ReadToEnd(t.Context())
			require.Equal(t, int64(len(full)), r.Offset)
			require.Equal(t, int64(2), r.RecordNum)
			require.False(t, r.TruncateSkipping)
			sink.ExpectToken(t, []byte(strings.Repeat("A", 512)))
			sink.ExpectToken(t, []byte("D"))
		})

		t.Run(endianName+"/GzipTransition_OddOffset_And_LineEnd", func(t *testing.T) {
			f, sink := testFactory(t, func(c *testFactoryCfg) {
				c.encoding = enc
				c.compression = "auto"
				c.flushPeriod = time.Hour
			})
			encoded, encodeErr := enc.NewEncoder().Bytes([]byte("ABCD\nE\n"))
			require.NoError(t, encodeErr)
			gzPath := filepath.Join(t.TempDir(), "test.log.gz")
			gzFile, err := os.Create(gzPath)
			require.NoError(t, err)
			gzWriter := gzip.NewWriter(gzFile)
			_, err = gzWriter.Write(encoded)
			require.NoError(t, err)
			require.NoError(t, gzWriter.Close())
			require.NoError(t, gzFile.Close())

			gzRead, err := os.Open(gzPath)
			require.NoError(t, err)
			fp, err := f.NewFingerprint(gzRead)
			require.NoError(t, err)
			r, err := f.NewReaderFromMetadata(gzRead, &Metadata{
				Fingerprint: fp,
				Offset:      5,
				FileType:    "",
			})
			require.NoError(t, err)
			require.Equal(t, int64(4), r.decompressedBytesToSkip)
			require.Equal(t, int64(0), r.Offset)
			require.Equal(t, gzipExtension, r.FileType)
			r.ReadToEnd(t.Context())
			r.Close()
			sink.ExpectToken(t, []byte("CD"))
			sink.ExpectToken(t, []byte("E"))

			gzRead2, err := os.Open(gzPath)
			require.NoError(t, err)
			r2, err := f.NewReaderFromMetadata(gzRead2, &Metadata{
				Fingerprint: fp,
				Offset:      5,
				FileType:    gzipExtension,
			})
			require.NoError(t, err)
			defer r2.Close()
			require.Equal(t, int64(5), r2.Offset)
			require.Equal(t, gzipExtension, r2.FileType)
		})
	}
}

func TestUTF16BufferBoundaryAndLimitPlus1(t *testing.T) {
	scanChunks := func(t *testing.T, r *Reader, enc encoding.Encoding, chunks [][]byte) ([]string, int64, error, bool) {
		t.Helper()
		buf := make([]byte, 0, r.initialBufferSize)
		s := scanner.New(&testChunkReader{chunks: chunks}, r.maxLogSize, buf, r.Offset, r.contentSplitFunc, false)
		dec := enc.NewDecoder()
		var toks []string
		for range 1000 {
			if !s.Scan() {
				return toks, s.Pos(), s.Error(), r.TruncateSkipping
			}
			out, err := dec.Bytes(bytes.Clone(s.Bytes()))
			require.NoError(t, err, "raw=%x", s.Bytes())
			toks = append(toks, string(out))
		}
		t.Fatal("infinite scan loop")
		return nil, 0, nil, false
	}

	readFileAll := func(t *testing.T, enc encoding.Encoding, limit int, splitCfg split.Config, input string) ([]string, bool) {
		t.Helper()
		var emitted []string
		f, _ := testFactory(t, func(c *testFactoryCfg) {
			c.encoding = enc
			c.initialBufferSize = scanner.DefaultBufferSize
			c.flushPeriod = time.Hour
			c.maxLogSize = limit
			c.truncateOnMaxLogSize = true
			c.splitCfg = splitCfg
		})
		f.EmitFunc = func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
			for _, tok := range tokens {
				emitted = append(emitted, string(tok))
			}
			return nil
		}
		b, err := enc.NewEncoder().Bytes([]byte(input))
		require.NoError(t, err)
		file := filetest.OpenTemp(t, t.TempDir())
		_, err = file.Write(b)
		require.NoError(t, err)
		fp, err := f.NewFingerprint(file)
		require.NoError(t, err)
		r, err := f.NewReader(file, fp)
		require.NoError(t, err)
		defer r.Close()
		r.ReadToEnd(t.Context())
		require.Equal(t, int64(len(b)), r.Offset)
		return emitted, r.TruncateSkipping
	}

	newUTF16Reader := func(t *testing.T, enc encoding.Encoding, initBuf, limit int, flushPeriod time.Duration, splitCfg split.Config, customSplit bufio.SplitFunc) *Reader {
		t.Helper()
		f, _ := testFactory(t, func(c *testFactoryCfg) {
			c.encoding = enc
			c.initialBufferSize = initBuf
			c.flushPeriod = flushPeriod
			c.maxLogSize = limit
			c.truncateOnMaxLogSize = true
			c.splitCfg = splitCfg
		})
		if customSplit != nil {
			f.SplitFunc = customSplit
		}
		file := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, file, "0123456789abcdef")
		fp, err := f.NewFingerprint(file)
		require.NoError(t, err)
		r, err := f.NewReader(file, fp)
		require.NoError(t, err)
		t.Cleanup(func() {
			if r.Metadata != nil {
				r.Close()
			}
		})
		return r
	}

	for _, order := range []unicode.Endianness{unicode.LittleEndian, unicode.BigEndian} {
		enc := unicode.UTF16(order, unicode.IgnoreBOM)
		endianName := "LE"
		if order == unicode.BigEndian {
			endianName = "BE"
		}
		encode := func(t *testing.T, s string) []byte {
			t.Helper()
			b, err := enc.NewEncoder().Bytes([]byte(s))
			require.NoError(t, err)
			return b
		}

		// Non-full scanner buffers where s.start > 0 and s.end == cap(s.buf).
		t.Run(endianName+"/NonFullBuf_RecordShorterThanLimit_XYZ", func(t *testing.T) {
			rec1 := strings.Repeat("B", 7676)
			rec2 := strings.Repeat("A", 511)
			input := rec1 + "XYZ" + rec2 + "XYZDXYZEXYZ"
			got, skip := readFileAll(t, enc, 1024, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, input)
			require.False(t, skip)
			require.Equal(t, []string{strings.Repeat("B", 512), rec2, "D", "E"}, got)
		})

		t.Run(endianName+"/NonFullBuf_SkipMode_XY_StraddlesBufEnd", func(t *testing.T) {
			rec1 := strings.Repeat("B", 6998)
			rec2 := strings.Repeat("A", 1191)
			input := rec1 + "XY" + rec2 + "XYDXYEXY"
			got, skip := readFileAll(t, enc, 1024, split.Config{LineEndPattern: "XY", OmitPattern: true}, input)
			require.False(t, skip)
			require.Equal(t, []string{strings.Repeat("B", 512), strings.Repeat("A", 512), "D", "E"}, got)
		})

		t.Run(endianName+"/NonFullBuf_Limit100_Start16000_XYZ", func(t *testing.T) {
			rec1 := strings.Repeat("B", 7997)
			input := rec1 + "XYZ" + strings.Repeat("A", 191) + "XYZDXYZEXYZ"
			got, skip := readFileAll(t, enc, 100, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, input)
			require.False(t, skip)
			require.Equal(t, []string{strings.Repeat("B", 50), strings.Repeat("A", 50), "D", "E"}, got)
		})

		t.Run(endianName+"/NonFullBuf_LineStart_OmitTrue", func(t *testing.T) {
			rec1 := strings.Repeat("B", 7673)
			rec2 := strings.Repeat("A", 506)
			input := "START" + rec1 + "START" + rec2 + "STARTBSTARTC"
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 1024, time.Hour, split.Config{LineStartPattern: "START", OmitPattern: true}, nil)
			b := encode(t, input)
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)-12), pos)
			require.Equal(t, []string{strings.Repeat("B", 512), rec2, "B"}, toks)
		})

		t.Run(endianName+"/NonFullBuf_Tiny6ByteSlice_Limit4_XYZ", func(t *testing.T) {
			rec1 := strings.Repeat("B", 8186)
			input := rec1 + "XYZ" + "AXYZDXYZEXYZ"
			got, skip := readFileAll(t, enc, 4, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, input)
			require.False(t, skip)
			require.Equal(t, []string{"BB", "A", "D", "E"}, got)
		})

		// Odd partial reads of length limit+1 must wait instead of triggering len(data) == limit.
		t.Run(endianName+"/OddLenLimitPlus1_LineEnd3Char_XYZ_Limit8", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 8, 0, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, nil)
			b := encode(t, "ABCXYZDXYZEXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:9], b[9:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{"ABC", "D", "E"}, toks)
		})

		t.Run(endianName+"/OddLenLimitPlus1_LineEnd3Char_XYZ_Limit1024", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 1024, time.Hour, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, nil)
			prefix := strings.Repeat("A", 511)
			b := encode(t, prefix+"XYZDXYZEXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:1025], b[1025:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{prefix, "D", "E"}, toks)
		})

		t.Run(endianName+"/OddLenLimitPlus1_LineStart_OmitFalse_Limit14", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 14, 0, split.Config{LineStartPattern: "START", OmitPattern: false}, nil)
			b := encode(t, "STARTASTARTBSTARTC")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:15], b[15:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(24), pos)
			require.Equal(t, []string{"STARTA", "STARTB"}, toks)
		})

		t.Run(endianName+"/OddLenLimitPlus1_LineStart_OmitTrue_Limit14", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 14, 0, split.Config{LineStartPattern: "START", OmitPattern: true}, nil)
			b := encode(t, "STARTASTARTBSTARTC")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:15], b[15:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(24), pos)
			require.Equal(t, []string{"A", "B"}, toks)
		})

		t.Run(endianName+"/OddLenLimitPlus1_SkipMode_LineEnd2Char_XY_Limit4", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 4, 0, split.Config{LineEndPattern: "XY", OmitPattern: true}, nil)
			r.TruncateSkipping = true
			b := encode(t, "AXYDXYEXY")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:5], b[5:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{"D", "E"}, toks)
		})

		t.Run(endianName+"/OddLenLimitPlus1_CustomSplitter_Limit6", func(t *testing.T) {
			delim := encode(t, "WXYZ")
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 6, 0, split.Config{}, func(data []byte, _ bool) (int, []byte, error) {
				idx := bytes.Index(data, delim)
				if idx >= 0 && idx%2 == 0 {
					return idx + len(delim), data[:idx], nil
				}
				return 0, nil, nil
			})
			b := encode(t, "AWXYZDWXYZEWXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:7], b[7:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{"A", "D", "E"}, toks)
		})

		// Even-length limit control and odd EOF boundary.
		t.Run(endianName+"/EvenLenLimit_Control_LineEnd3Char_XYZ_Limit8", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 8, 0, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, nil)
			b := encode(t, "ABCXYZDXYZEXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:8], b[8:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{"ABCX", "E"}, toks)
		})

		t.Run(endianName+"/OddThenEOF_8_9_Limit8", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 8, 0, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, nil)
			b := encode(t, "ABCXYZDXYZEXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:8], b[8:9]})
			require.NoError(t, scanErr)
			require.True(t, skip)
			require.Equal(t, int64(8), pos)
			require.Equal(t, []string{"ABCX"}, toks)
		})

		// Truly full scanner buffers (s.start == 0 && s.end == cap(s.buf)) and shrinking buffers across polls.
		t.Run(endianName+"/FullBuf16384_XY_StraddleBufEnd", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 1024, time.Hour, split.Config{LineEndPattern: "XY", OmitPattern: true}, nil)
			b := encode(t, strings.Repeat("A", 8191)+"XYDXYEXY")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{strings.Repeat("A", 512), "D", "E"}, toks)
		})

		t.Run(endianName+"/FullBuf16384_SkipMode_XY_StraddleBufEnd", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 1024, time.Hour, split.Config{LineEndPattern: "XY", OmitPattern: true}, nil)
			r.TruncateSkipping = true
			b := encode(t, strings.Repeat("A", 8191)+"XYDXYEXY")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			// With s.start == 0 and a genuinely full 16384-byte buffer, skip mode
			// must discard all 16384 bytes (including "X") to avoid log entry too large.
			require.Equal(t, []string{"E"}, toks)
		})

		t.Run(endianName+"/OddCapBuf_16385_Full_And_Chunked", func(t *testing.T) {
			r := newUTF16Reader(t, enc, 16385, 1024, time.Hour, split.Config{}, nil)
			b := encode(t, strings.Repeat("A", 8193)+"\nD\nE\n")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:16384], b[16384:16385], b[16385:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{strings.Repeat("A", 512), "D", "E"}, toks)
		})

		t.Run(endianName+"/FullBuf16384_OddPartialBeforeFull", func(t *testing.T) {
			r := newUTF16Reader(t, enc, scanner.DefaultBufferSize, 1024, time.Hour, split.Config{}, nil)
			b := encode(t, strings.Repeat("A", 8193)+"\nD\nE\n")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:16382], b[16382:16383], b[16383:16384], b[16384:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{strings.Repeat("A", 512), "D", "E"}, toks)
		})

		t.Run(endianName+"/OddCapBuf_LimitPlus1_FullBuf_Limit8_Buf9", func(t *testing.T) {
			r := newUTF16Reader(t, enc, 9, 9, time.Hour, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, nil)
			b := encode(t, "AAAAAXYZDXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{"AAAA", "D"}, toks)
		})

		t.Run(endianName+"/CrossPoll_ShrinkingBuffer_Reset", func(t *testing.T) {
			var emitted []string
			f, _ := testFactory(t, func(c *testFactoryCfg) {
				c.encoding = enc
				c.initialBufferSize = scanner.DefaultBufferSize
				c.flushPeriod = time.Hour
				c.maxLogSize = 1024
				c.truncateOnMaxLogSize = true
			})
			f.EmitFunc = func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
				for _, tok := range tokens {
					emitted = append(emitted, string(tok))
				}
				return nil
			}
			part1 := encode(t, "FIRST\n")
			part2 := encode(t, strings.Repeat("B", 9000)+"\nC\n")
			file := filetest.OpenTemp(t, t.TempDir())
			_, err := file.Write(part1)
			require.NoError(t, err)
			fp, err := f.NewFingerprint(file)
			require.NoError(t, err)
			r, err := f.NewReader(file, fp)
			require.NoError(t, err)
			defer r.Close()

			// Force Poll 1 to allocate a 20001-byte buffer, then drop back to the pooled 16384-byte buffer on Poll 2.
			r.TokenLenState.MinimumLength = 20000
			r.ReadToEnd(t.Context())
			require.Equal(t, 20001, r.scannerBufCap)
			require.Equal(t, int64(len(part1)), r.Offset)
			require.Equal(t, []string{"FIRST"}, emitted)
			emitted = nil

			_, err = file.WriteAt(part2, int64(len(part1)))
			require.NoError(t, err)
			r.ReadToEnd(t.Context())
			require.Equal(t, scanner.DefaultBufferSize, r.scannerBufCap)
			require.Equal(t, int64(len(part1)+len(part2)), r.Offset)
			require.False(t, r.TruncateSkipping)
			require.Equal(t, []string{strings.Repeat("B", 512), "C"}, emitted)
		})

		t.Run(endianName+"/Flush_Grow10To11_ThenTimeout", func(t *testing.T) {
			clock := stanzatime.NewAlwaysIncreasingClock()
			oldNow, oldSince := stanzatime.Now, stanzatime.Since
			stanzatime.Now = clock.Now
			stanzatime.Since = clock.Since
			defer func() {
				stanzatime.Now = oldNow
				stanzatime.Since = oldSince
			}()

			var emitted []string
			f, _ := testFactory(t, func(c *testFactoryCfg) {
				c.encoding = enc
				c.initialBufferSize = scanner.DefaultBufferSize
				c.flushPeriod = 10 * time.Second
				c.maxLogSize = 1024
				c.truncateOnMaxLogSize = true
			})
			f.EmitFunc = func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
				for _, tok := range tokens {
					emitted = append(emitted, string(tok))
				}
				return nil
			}
			b := encode(t, "ABCDEF\nG\n")
			file := filetest.OpenTemp(t, t.TempDir())
			_, err := file.Write(b[:10])
			require.NoError(t, err)
			fp, err := f.NewFingerprint(file)
			require.NoError(t, err)
			r, err := f.NewReader(file, fp)
			require.NoError(t, err)
			r.FlushState.LastDataChange = clock.Now()
			defer r.Close()

			r.ReadToEnd(t.Context())
			require.Equal(t, int64(0), r.Offset)
			require.Equal(t, 10, r.FlushState.LastDataLength)
			require.Empty(t, emitted)

			// Byte 11 is an incomplete code unit, but raw byte length grew from 10 to 11,
			// so the flush timer must reset instead of prematurely emitting 10 bytes.
			_, err = file.WriteAt(b[10:11], 10)
			require.NoError(t, err)
			clock.Advance(20 * time.Second)
			r.ReadToEnd(t.Context())
			require.Equal(t, int64(0), r.Offset)
			require.Equal(t, 11, r.FlushState.LastDataLength)
			require.Empty(t, emitted)

			_, err = file.WriteAt(b[11:], 11)
			require.NoError(t, err)
			r.ReadToEnd(t.Context())
			require.Equal(t, int64(len(b)), r.Offset)
			require.Equal(t, 0, r.FlushState.LastDataLength)
			require.False(t, r.TruncateSkipping)
			require.Equal(t, []string{"ABCDEF", "G"}, emitted)
		})
	}
}

func TestUTF16FlushGrowthAndStall(t *testing.T) {
	newClock := func(t *testing.T) *stanzatime.AlwaysIncreasingClock {
		t.Helper()
		clock := stanzatime.NewAlwaysIncreasingClock()
		oldNow, oldSince := stanzatime.Now, stanzatime.Since
		stanzatime.Now, stanzatime.Since = clock.Now, clock.Since
		t.Cleanup(func() {
			stanzatime.Now, stanzatime.Since = oldNow, oldSince
		})
		return &clock
	}

	newCollectingFactory := func(t *testing.T, enc encoding.Encoding, initBuf, limit int, truncate bool, cfg split.Config) (*Factory, *[]string) {
		t.Helper()
		var out []string
		f, _ := testFactory(t, func(c *testFactoryCfg) {
			c.encoding = enc
			c.initialBufferSize = initBuf
			c.flushPeriod = 10 * time.Second
			c.maxLogSize = limit
			c.truncateOnMaxLogSize = truncate
			c.splitCfg = cfg
		})
		f.EmitFunc = func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
			for _, tok := range tokens {
				out = append(out, string(tok))
			}
			return nil
		}
		return f, &out
	}

	for _, order := range []unicode.Endianness{unicode.LittleEndian, unicode.BigEndian} {
		endianName := "LE"
		if order == unicode.BigEndian {
			endianName = "BE"
		}
		enc := unicode.UTF16(order, unicode.IgnoreBOM)
		encode := func(t *testing.T, s string) []byte {
			t.Helper()
			b, err := enc.NewEncoder().Bytes([]byte(s))
			require.NoError(t, err)
			return b
		}

		for _, tr := range []bool{true, false} {
			mode := fmt.Sprintf("%s/truncate_%t", endianName, tr)

			// All 12 AV-196 cases: odd-byte growth from 10 to 11 resets flush timeout.
			for _, tc := range []struct {
				name  string
				input string
				cut   int
				cfg   split.Config
				want  []string
			}{
				{"surrogate", "ABCD😀F\nG\n", 10, split.Config{}, []string{"ABCD😀F", "G"}},
				{"ascii", "ABCDEF\nG\n", 10, split.Config{}, []string{"ABCDEF", "G"}},
				{"lineEnd", "ABCDXYZGXYZ", 10, split.Config{LineEndPattern: "XYZ", OmitPattern: true}, []string{"ABCD", "G"}},
			} {
				t.Run(mode+"/Grow10To11/"+tc.name, func(t *testing.T) {
					clock := newClock(t)
					f, out := newCollectingFactory(t, enc, scanner.DefaultBufferSize, 1024, tr, tc.cfg)
					b := encode(t, tc.input)
					file := filetest.OpenTemp(t, t.TempDir())
					_, err := file.Write(b[:tc.cut])
					require.NoError(t, err)
					fp, err := f.NewFingerprint(file)
					require.NoError(t, err)
					r, err := f.NewReader(file, fp)
					require.NoError(t, err)
					defer r.Close()

					r.ReadToEnd(t.Context())
					require.Equal(t, int64(0), r.Offset)
					require.Equal(t, tc.cut, r.FlushState.LastDataLength)
					require.Empty(t, *out)

					_, err = file.WriteAt(b[tc.cut:tc.cut+1], int64(tc.cut))
					require.NoError(t, err)
					clock.Advance(20 * time.Second)
					r.ReadToEnd(t.Context())
					require.Equal(t, int64(0), r.Offset)
					require.Equal(t, tc.cut+1, r.FlushState.LastDataLength)
					require.Empty(t, *out)

					_, err = file.WriteAt(b[tc.cut+1:], int64(tc.cut+1))
					require.NoError(t, err)
					r.ReadToEnd(t.Context())
					require.Equal(t, int64(len(b)), r.Offset)
					require.Equal(t, 0, r.FlushState.LastDataLength)
					require.False(t, r.TruncateSkipping)
					require.Equal(t, tc.want, *out)
				})
			}

			t.Run(mode+"/StalledIncompleteSurrogate10", func(t *testing.T) {
				clock := newClock(t)
				f, out := newCollectingFactory(t, enc, scanner.DefaultBufferSize, 1024, tr, split.Config{})
				b := encode(t, "ABCD😀F\nG\n")
				file := filetest.OpenTemp(t, t.TempDir())
				_, err := file.Write(b[:10])
				require.NoError(t, err)
				fp, err := f.NewFingerprint(file)
				require.NoError(t, err)
				r, err := f.NewReader(file, fp)
				require.NoError(t, err)
				defer r.Close()

				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Equal(t, 10, r.FlushState.LastDataLength)
				require.Empty(t, *out)

				clock.Advance(20 * time.Second)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(10), r.Offset)
				require.Equal(t, 0, r.FlushState.LastDataLength)
				require.Equal(t, []string{"ABCD\ufffd"}, *out)
				*out = nil

				_, err = file.WriteAt(b[10:], 10)
				require.NoError(t, err)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(len(b)), r.Offset)
				require.Equal(t, 0, r.FlushState.LastDataLength)
				require.Equal(t, []string{"\ufffdF", "G"}, *out)
			})

			t.Run(mode+"/StalledIncompleteSurrogate11", func(t *testing.T) {
				clock := newClock(t)
				f, out := newCollectingFactory(t, enc, scanner.DefaultBufferSize, 1024, tr, split.Config{})
				b := encode(t, "ABCD😀F\nG\n")
				file := filetest.OpenTemp(t, t.TempDir())
				_, err := file.Write(b[:10])
				require.NoError(t, err)
				fp, err := f.NewFingerprint(file)
				require.NoError(t, err)
				r, err := f.NewReader(file, fp)
				require.NoError(t, err)
				defer r.Close()

				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Empty(t, *out)

				_, err = file.WriteAt(b[10:11], 10)
				require.NoError(t, err)
				clock.Advance(20 * time.Second)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Equal(t, 11, r.FlushState.LastDataLength)
				require.Empty(t, *out)

				// No further bytes arrive: flush only the 10 complete bytes and retain byte 11.
				clock.Advance(20 * time.Second)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(10), r.Offset)
				require.Equal(t, 1, r.FlushState.LastDataLength)
				require.Equal(t, []string{"ABCD\ufffd"}, *out)
				*out = nil

				// A lone trailing byte must never advance or emit an empty token on timeout.
				clock.Advance(20 * time.Second)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(10), r.Offset)
				require.Equal(t, 1, r.FlushState.LastDataLength)
				require.Empty(t, *out)

				_, err = file.WriteAt(b[11:], 11)
				require.NoError(t, err)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(len(b)), r.Offset)
				require.Equal(t, 0, r.FlushState.LastDataLength)
				require.Equal(t, []string{"\ufffdF", "G"}, *out)
			})

			t.Run(mode+"/StalledSingleByte", func(t *testing.T) {
				clock := newClock(t)
				f, out := newCollectingFactory(t, enc, scanner.DefaultBufferSize, 1024, tr, split.Config{})
				b := encode(t, "ABCD😀F\nG\n")
				file := filetest.OpenTemp(t, t.TempDir())
				_, err := file.Write(b[:1])
				require.NoError(t, err)
				fp, err := f.NewFingerprint(file)
				require.NoError(t, err)
				r, err := f.NewReader(file, fp)
				require.NoError(t, err)
				defer r.Close()

				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Equal(t, 1, r.FlushState.LastDataLength)
				require.Empty(t, *out)

				clock.Advance(20 * time.Second)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Equal(t, 1, r.FlushState.LastDataLength)
				require.Empty(t, *out)

				_, err = file.WriteAt(b[1:], 1)
				require.NoError(t, err)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(len(b)), r.Offset)
				require.Equal(t, 0, r.FlushState.LastDataLength)
				require.Equal(t, []string{"ABCD😀F", "G"}, *out)
			})

			t.Run(mode+"/FullInitialBuf10_Grow10To11", func(t *testing.T) {
				clock := newClock(t)
				f, out := newCollectingFactory(t, enc, 10, 1024, tr, split.Config{})
				b := encode(t, "ABCD😀F\nG\n")
				file := filetest.OpenTemp(t, t.TempDir())
				_, err := file.Write(b[:10])
				require.NoError(t, err)
				fp, err := f.NewFingerprint(file)
				require.NoError(t, err)
				r, err := f.NewReader(file, fp)
				require.NoError(t, err)
				defer r.Close()

				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Equal(t, 10, r.FlushState.LastDataLength)
				require.Empty(t, *out)

				_, err = file.WriteAt(b[10:11], 10)
				require.NoError(t, err)
				clock.Advance(20 * time.Second)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Equal(t, 11, r.FlushState.LastDataLength)
				require.Empty(t, *out)

				_, err = file.WriteAt(b[11:], 11)
				require.NoError(t, err)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(len(b)), r.Offset)
				require.Equal(t, []string{"ABCD😀F", "G"}, *out)
			})

			t.Run(mode+"/Unlimited_Grow10To11", func(t *testing.T) {
				clock := newClock(t)
				f, out := newCollectingFactory(t, enc, scanner.DefaultBufferSize, 0, tr, split.Config{})
				b := encode(t, "ABCD😀F\nG\n")
				file := filetest.OpenTemp(t, t.TempDir())
				_, err := file.Write(b[:10])
				require.NoError(t, err)
				fp, err := f.NewFingerprint(file)
				require.NoError(t, err)
				r, err := f.NewReader(file, fp)
				require.NoError(t, err)
				defer r.Close()

				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Empty(t, *out)

				_, err = file.WriteAt(b[10:11], 10)
				require.NoError(t, err)
				clock.Advance(20 * time.Second)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(0), r.Offset)
				require.Equal(t, 11, r.FlushState.LastDataLength)
				require.Empty(t, *out)

				_, err = file.WriteAt(b[11:], 11)
				require.NoError(t, err)
				r.ReadToEnd(t.Context())
				require.Equal(t, int64(len(b)), r.Offset)
				require.Equal(t, []string{"ABCD😀F", "G"}, *out)
			})
		}

		t.Run(endianName+"/SplitLimitResetsFlushState", func(t *testing.T) {
			clock := newClock(t)
			f, out := newCollectingFactory(t, enc, scanner.DefaultBufferSize, 8, false, split.Config{})
			b := encode(t, "ABCD😀F\nG\n")
			file := filetest.OpenTemp(t, t.TempDir())
			_, err := file.Write(b[:10])
			require.NoError(t, err)
			fp, err := f.NewFingerprint(file)
			require.NoError(t, err)
			r, err := f.NewReader(file, fp)
			require.NoError(t, err)
			defer r.Close()

			r.ReadToEnd(t.Context())
			require.Equal(t, int64(8), r.Offset)
			require.Equal(t, 2, r.FlushState.LastDataLength)
			require.Equal(t, []string{"ABCD"}, *out)
			*out = nil

			_, err = file.WriteAt(b[10:11], 10)
			require.NoError(t, err)
			clock.Advance(20 * time.Second)
			r.ReadToEnd(t.Context())
			require.Equal(t, int64(8), r.Offset)
			require.Equal(t, 3, r.FlushState.LastDataLength)
			require.Empty(t, *out)

			_, err = file.WriteAt(b[11:], 11)
			require.NoError(t, err)
			r.ReadToEnd(t.Context())
			require.Equal(t, int64(len(b)), r.Offset)
			require.Equal(t, []string{"😀F", "G"}, *out)
		})

		t.Run(endianName+"/SkipMode_Grow10To11_And_FullBufReset_And_Stall", func(t *testing.T) {
			clock := newClock(t)
			f, _ := newCollectingFactory(t, enc, scanner.DefaultBufferSize, 12, true, split.Config{LineEndPattern: "XY", OmitPattern: true})
			file := filetest.OpenTemp(t, t.TempDir())
			filetest.WriteString(t, file, "0123456789abcdef")
			fp, err := f.NewFingerprint(file)
			require.NoError(t, err)
			r, err := f.NewReader(file, fp)
			require.NoError(t, err)
			defer r.Close()

			b := encode(t, "AAAAAXYDXYEXY")
			r.TruncateSkipping = true
			r.scannerBufCap = 16

			// Odd growth 10 -> 11 while skipping must reset the flush timer and keep skipping.
			adv, tok, err := r.contentSplitFunc(b[:10], false)
			require.NoError(t, err)
			require.Zero(t, adv)
			require.Nil(t, tok)
			require.True(t, r.TruncateSkipping)
			require.Equal(t, 10, r.FlushState.LastDataLength)

			clock.Advance(20 * time.Second)
			adv, tok, err = r.contentSplitFunc(b[:11], false)
			require.NoError(t, err)
			require.Zero(t, adv)
			require.Nil(t, tok)
			require.True(t, r.TruncateSkipping)
			require.Equal(t, 11, r.FlushState.LastDataLength)

			// Stalling at 11 bytes discards only 10 complete bytes and leaves byte 11.
			clock.Advance(20 * time.Second)
			adv, tok, err = r.contentSplitFunc(b[:11], true)
			require.NoError(t, err)
			require.Equal(t, 10, adv)
			require.Nil(t, tok)
			require.False(t, r.TruncateSkipping)
			require.Equal(t, 0, r.FlushState.LastDataLength)

			// A full-buffer skip must reset LastDataLength so a shorter follow-up line waits.
			r.TruncateSkipping = true
			r.scannerBufCap = 16
			full := make([]byte, 16)
			copy(full, encode(t, "AAAAAAAA"))
			r.FlushState.LastDataLength = 16
			r.FlushState.LastDataChange = clock.Now()
			adv, tok, err = r.contentSplitFunc(full, false)
			require.NoError(t, err)
			require.Equal(t, 16, adv)
			require.Nil(t, tok)
			require.True(t, r.TruncateSkipping)
			require.Equal(t, 0, r.FlushState.LastDataLength)

			clock.Advance(20 * time.Second)
			adv, tok, err = r.contentSplitFunc(b[:6], false)
			require.NoError(t, err)
			require.Zero(t, adv)
			require.Nil(t, tok)
			require.Equal(t, 6, r.FlushState.LastDataLength)
		})
	}
}

func TestUTF16OddMaxLogSize(t *testing.T) {
	newClock := func(t *testing.T) *stanzatime.AlwaysIncreasingClock {
		t.Helper()
		clock := stanzatime.NewAlwaysIncreasingClock()
		oldNow, oldSince := stanzatime.Now, stanzatime.Since
		stanzatime.Now, stanzatime.Since = clock.Now, clock.Since
		t.Cleanup(func() {
			stanzatime.Now, stanzatime.Since = oldNow, oldSince
		})
		return &clock
	}

	scanChunks := func(t *testing.T, r *Reader, enc encoding.Encoding, chunks [][]byte) ([]string, int64, error, bool) {
		t.Helper()
		buf := make([]byte, 0, r.initialBufferSize)
		r.scannerBufCap = cap(buf)
		s := scanner.New(&testChunkReader{chunks: chunks}, r.maxLogSize, buf, r.Offset, r.contentSplitFunc, false)
		dec := enc.NewDecoder()
		var toks []string
		for range 1000 {
			if !s.Scan() {
				return toks, s.Pos(), s.Error(), r.TruncateSkipping
			}
			raw := bytes.Clone(s.Bytes())
			require.Zero(t, len(raw)%2, "odd raw token=%x", raw)
			out, err := dec.Bytes(raw)
			require.NoError(t, err, "raw=%x", raw)
			toks = append(toks, string(out))
		}
		t.Fatal("infinite scan loop")
		return nil, 0, nil, false
	}

	newCollectingFactory := func(t *testing.T, enc encoding.Encoding, initBuf, limit int, truncate bool, flushPeriod time.Duration, cfg split.Config) (*Factory, *[]string) {
		t.Helper()
		var out []string
		f, _ := testFactory(t, func(c *testFactoryCfg) {
			c.encoding = enc
			c.initialBufferSize = initBuf
			c.maxLogSize = limit
			c.truncateOnMaxLogSize = truncate
			c.flushPeriod = flushPeriod
			c.splitCfg = cfg
		})
		f.EmitFunc = func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
			for _, tok := range tokens {
				out = append(out, string(tok))
			}
			return nil
		}
		return f, &out
	}

	newReader := func(t *testing.T, enc encoding.Encoding, initBuf, limit int, truncate bool, flushPeriod time.Duration, cfg split.Config) *Reader {
		t.Helper()
		f, _ := newCollectingFactory(t, enc, initBuf, limit, truncate, flushPeriod, cfg)
		file := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, file, "0123456789abcdef")
		fp, err := f.NewFingerprint(file)
		require.NoError(t, err)
		r, err := f.NewReader(file, fp)
		require.NoError(t, err)
		t.Cleanup(func() {
			if r.Metadata != nil {
				r.Close()
			}
		})
		return r
	}

	for _, order := range []unicode.Endianness{unicode.LittleEndian, unicode.BigEndian} {
		endianName := "LE"
		if order == unicode.BigEndian {
			endianName = "BE"
		}
		enc := unicode.UTF16(order, unicode.IgnoreBOM)
		encode := func(t *testing.T, s string) []byte {
			t.Helper()
			b, err := enc.NewEncoder().Bytes([]byte(s))
			require.NoError(t, err)
			return b
		}
		xyzCfg := split.Config{LineEndPattern: "XYZ", OmitPattern: true}

		for _, limit := range []int{9, 1025} {
			for _, tr := range []bool{true, false} {
				prefix := fmt.Sprintf("%s/limit_%d/truncate_%t", endianName, limit, tr)
				first := strings.Repeat("A", (limit-9)/2) + "ABC"
				input := first + "XYZDXYZEXYZ"

				t.Run(prefix+"/TwoPollFile", func(t *testing.T) {
					f, out := newCollectingFactory(t, enc, scanner.DefaultBufferSize, limit, tr, defaultFlushPeriod, xyzCfg)
					b := encode(t, input)
					file := filetest.OpenTemp(t, t.TempDir())
					_, err := file.Write(b[:limit-1])
					require.NoError(t, err)
					fp, err := f.NewFingerprint(file)
					require.NoError(t, err)
					r, err := f.NewReader(file, fp)
					require.NoError(t, err)
					defer r.Close()
					require.Equal(t, limit, r.maxLogSize)

					r.ReadToEnd(t.Context())
					require.Equal(t, int64(0), r.Offset)
					require.Empty(t, *out)
					require.False(t, r.TruncateSkipping)

					_, err = file.WriteAt(b[limit-1:], int64(limit-1))
					require.NoError(t, err)
					r.ReadToEnd(t.Context())
					require.Equal(t, int64(len(b)), r.Offset)
					require.False(t, r.TruncateSkipping)
					require.Equal(t, []string{first, "D", "E"}, *out)
				})

				t.Run(prefix+"/TwoChunks", func(t *testing.T) {
					r := newReader(t, enc, scanner.DefaultBufferSize, limit, tr, defaultFlushPeriod, xyzCfg)
					require.Equal(t, limit, r.maxLogSize)
					b := encode(t, input)
					toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:limit-1], b[limit-1:]})
					require.NoError(t, scanErr)
					require.False(t, skip)
					require.Equal(t, int64(len(b)), pos)
					require.Equal(t, []string{first, "D", "E"}, toks)
				})
			}
		}

		for _, tr := range []bool{true, false} {
			mode := fmt.Sprintf("%s/truncate_%t", endianName, tr)

			// Odd limit 1 raises maxLogSize to 2 so a single UTF-16 code unit fits.
			for _, initBuf := range []int{1, scanner.DefaultBufferSize} {
				t.Run(fmt.Sprintf("%s/Limit1_Buf%d", mode, initBuf), func(t *testing.T) {
					r := newReader(t, enc, initBuf, 1, tr, time.Hour, split.Config{})
					require.Equal(t, 2, r.maxLogSize)
					b := encode(t, "A\nD\n")
					toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:1], b[1:]})
					require.NoError(t, scanErr)
					require.False(t, skip)
					require.Equal(t, int64(len(b)), pos)
					want := []string{"A", "D"}
					if !tr && initBuf == 1 {
						want = []string{"A", "", "D", ""}
					}
					require.Equal(t, want, toks)
				})
			}

			// Odd limits 3 and 5 hold records shorter than the configured threshold.
			for _, tc := range []struct {
				limit int
				input string
				want  []string
			}{
				{3, "A\nC\n", []string{"A", "C"}},
				{5, "AB\nC\n", []string{"AB", "C"}},
			} {
				t.Run(fmt.Sprintf("%s/Limit%d_UnderThreshold", mode, tc.limit), func(t *testing.T) {
					r := newReader(t, enc, scanner.DefaultBufferSize, tc.limit, tr, time.Hour, split.Config{})
					require.Equal(t, tc.limit, r.maxLogSize)
					b := encode(t, tc.input)
					toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:tc.limit-1], b[tc.limit-1:]})
					require.NoError(t, scanErr)
					require.False(t, skip)
					require.Equal(t, int64(len(b)), pos)
					require.Equal(t, tc.want, toks)
				})
			}

			// Buffer capacity smaller than, equal to, and slightly larger than odd limit 9.
			for _, initBuf := range []int{8, 9, 10} {
				t.Run(fmt.Sprintf("%s/Limit9_Buf%d", mode, initBuf), func(t *testing.T) {
					r := newReader(t, enc, initBuf, 9, tr, time.Hour, xyzCfg)
					require.Equal(t, 9, r.maxLogSize)
					b := encode(t, "ABCXYZDXYZEXYZ")
					toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:8], b[8:]})
					require.NoError(t, scanErr)
					require.False(t, skip)
					if initBuf == 8 {
						require.Equal(t, 9, r.scannerBufCap)
					}
					if tr {
						require.Equal(t, int64(len(b)), pos)
						require.Equal(t, []string{"ABCX"}, toks)
					} else {
						require.Equal(t, int64(24), pos)
						require.Equal(t, []string{"ABCX", "YZDX", "YZEX"}, toks)
					}
				})
			}

			// Exact odd-limit chunk (9 bytes) emits/consumes aligned 8 bytes, never 9.
			t.Run(mode+"/Limit9_ExactLimitChunk", func(t *testing.T) {
				r := newReader(t, enc, scanner.DefaultBufferSize, 9, tr, 0, xyzCfg)
				b := encode(t, "ABCXYZDXYZEXYZ")
				toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:9], b[9:]})
				require.NoError(t, scanErr)
				require.False(t, skip)
				require.Equal(t, int64(len(b)), pos)
				want := []string{"ABCX", "E"}
				if !tr {
					want = []string{"ABCX", "YZD", "E"}
				}
				require.Equal(t, want, toks)
			})

			// Surrogate pair fitting before odd limit 9 waits at 8 bytes and stays intact.
			t.Run(mode+"/Limit9_SurrogateBeforeDelimiter", func(t *testing.T) {
				r := newReader(t, enc, scanner.DefaultBufferSize, 9, tr, time.Hour, xyzCfg)
				b := encode(t, "A😀XYZEXYZ")
				toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:8], b[8:]})
				require.NoError(t, scanErr)
				require.False(t, skip)
				require.Equal(t, int64(len(b)), pos)
				require.Equal(t, []string{"A😀", "E"}, toks)
			})

			// Surrogate pair straddling odd limit 11 waits at 10 bytes and cuts on byte 10 (never 11).
			t.Run(mode+"/Limit11_SurrogateAtOddBoundary", func(t *testing.T) {
				r := newReader(t, enc, scanner.DefaultBufferSize, 11, tr, time.Hour, split.Config{})
				b := encode(t, "ABCD😀F\nG\n")
				toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:10], b[10:]})
				require.NoError(t, scanErr)
				require.False(t, skip)
				require.Equal(t, int64(len(b)), pos)
				want := []string{"ABCD\ufffd", "G"}
				if !tr {
					want = []string{"ABCD\ufffd", "\ufffdF", "G"}
				}
				require.Equal(t, want, toks)
			})
		}

		// Skip mode holds an 8-byte read when odd limit is 9 and clears skip on the full delimiter.
		t.Run(endianName+"/SkipMode_Limit9_HoldsUnderThreshold", func(t *testing.T) {
			r := newReader(t, enc, scanner.DefaultBufferSize, 9, true, 0, xyzCfg)
			r.TruncateSkipping = true
			b := encode(t, "ABCXYZDXYZEXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:8], b[8:]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Equal(t, []string{"D", "E"}, toks)
		})

		// Skip mode with cap == odd limit 9 discards 8 aligned bytes at a time without ErrTooLong.
		t.Run(endianName+"/SkipMode_Limit9_Buf9", func(t *testing.T) {
			r := newReader(t, enc, 9, 9, true, time.Hour, xyzCfg)
			r.TruncateSkipping = true
			b := encode(t, "ABCXYZDXYZEXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(len(b)), pos)
			require.Empty(t, toks)
		})

		// Exact odd-limit chunk followed by odd EOF stays aligned and clears skip only at EOF unit.
		t.Run(endianName+"/OddThenEOF_9_10_Limit9", func(t *testing.T) {
			r := newReader(t, enc, scanner.DefaultBufferSize, 9, true, 0, xyzCfg)
			b := encode(t, "ABCXYZDXYZEXYZ")
			toks, pos, scanErr, skip := scanChunks(t, r, enc, [][]byte{b[:9], b[9:10]})
			require.NoError(t, scanErr)
			require.False(t, skip)
			require.Equal(t, int64(10), pos)
			require.Equal(t, []string{"ABCX"}, toks)
		})

		// Full buffer of size 8 with odd limit 9 must wait to grow before flush timeout fires.
		t.Run(endianName+"/FlushTimeout_FullBuf8_WaitsForLimit9", func(t *testing.T) {
			clock := newClock(t)
			r := newReader(t, enc, 8, 9, false, 10*time.Second, xyzCfg)
			b := encode(t, "ABCXYZDXYZEXYZ")
			r.scannerBufCap = 8
			adv, tok, err := r.contentSplitFunc(b[:8:8], false)
			require.NoError(t, err)
			require.Zero(t, adv)
			require.Nil(t, tok)

			clock.Advance(20 * time.Second)
			adv, tok, err = r.contentSplitFunc(b[:8:8], false)
			require.NoError(t, err)
			require.Zero(t, adv)
			require.Nil(t, tok)
		})

		// Flush timeout in truncate mode when holding 11 bytes (above odd limit 9) emits 8 and enters skip mode.
		t.Run(endianName+"/FlushTimeout_OverOddLimit9_EntersSkipMode", func(t *testing.T) {
			clock := newClock(t)
			f, out := newCollectingFactory(t, enc, scanner.DefaultBufferSize, 9, true, 10*time.Second, xyzCfg)
			b := encode(t, "ABCXYZDXYZEXYZ")
			file := filetest.OpenTemp(t, t.TempDir())
			_, err := file.Write(b[:11])
			require.NoError(t, err)
			fp, err := f.NewFingerprint(file)
			require.NoError(t, err)
			r, err := f.NewReader(file, fp)
			require.NoError(t, err)
			defer r.Close()

			r.ReadToEnd(t.Context())
			require.Equal(t, int64(0), r.Offset)
			require.Empty(t, *out)

			clock.Advance(20 * time.Second)
			r.ReadToEnd(t.Context())
			require.Equal(t, int64(8), r.Offset)
			require.True(t, r.TruncateSkipping)
			require.Equal(t, []string{"ABCX"}, *out)

			_, err = file.WriteAt(b[11:], 11)
			require.NoError(t, err)
			r.ReadToEnd(t.Context())
			require.Equal(t, int64(len(b)), r.Offset)
			require.False(t, r.TruncateSkipping)
			require.Equal(t, []string{"ABCX", "E"}, *out)
		})
	}
}

func TestUTF16SplitAdvanceOmittedPrefix(t *testing.T) {
	newFactory := func(t *testing.T, enc encoding.Encoding, limit int, truncate bool, flushPeriod time.Duration, cfg split.Config) *Factory {
		t.Helper()
		f, _ := testFactory(t, func(c *testFactoryCfg) {
			c.encoding = enc
			c.initialBufferSize = scanner.DefaultBufferSize
			c.maxLogSize = limit
			c.truncateOnMaxLogSize = truncate
			c.flushPeriod = flushPeriod
			c.splitCfg = cfg
		})
		return f
	}

	readFile := func(t *testing.T, f *Factory, enc encoding.Encoding, input string) ([]string, int64, bool) {
		t.Helper()
		raw, err := enc.NewEncoder().Bytes([]byte(input))
		require.NoError(t, err)
		file := filetest.OpenTemp(t, t.TempDir())
		_, err = file.Write(raw)
		require.NoError(t, err)
		var out []string
		f.EmitFunc = func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
			for _, tok := range tokens {
				out = append(out, string(tok))
			}
			return nil
		}
		fp, err := f.NewFingerprint(file)
		require.NoError(t, err)
		r, err := f.NewReader(file, fp)
		require.NoError(t, err)
		defer r.Close()
		r.ReadToEnd(t.Context())
		return out, r.Offset, r.TruncateSkipping
	}

	for _, order := range []unicode.Endianness{unicode.LittleEndian, unicode.BigEndian} {
		endianName := "LE"
		if order == unicode.BigEndian {
			endianName = "BE"
		}
		enc := unicode.UTF16(order, unicode.IgnoreBOM)
		encode := func(t *testing.T, s string) []byte {
			t.Helper()
			b, err := enc.NewEncoder().Bytes([]byte(s))
			require.NoError(t, err)
			return b
		}
		decode := func(t *testing.T, b []byte) string {
			t.Helper()
			require.Zero(t, len(b)%2, "odd raw token=%x", b)
			out, err := enc.NewDecoder().Bytes(b)
			require.NoError(t, err)
			return string(out)
		}

		for _, limit := range []int{7, 8, 9, 1025} {
			body := strings.Repeat("A", limit/2-3) + "BCDEF"
			alignedChars := (limit &^ 1) / 2

			t.Run(fmt.Sprintf("%s/LineStart_OmitTrue/Split/limit_%d", endianName, limit), func(t *testing.T) {
				f := newFactory(t, enc, limit, false, 0, split.Config{LineStartPattern: "XYZ", OmitPattern: true})
				out, off, skip := readFile(t, f, enc, "XYZ"+body+"XYZGXYZ")
				require.False(t, skip)
				require.Equal(t, int64(2*(len(body)+7)), off)
				require.Equal(t, []string{body[:alignedChars], body[alignedChars:], "G"}, out)
				require.Equal(t, body+"G", strings.Join(out, ""))
			})

			t.Run(fmt.Sprintf("%s/LineStart_OmitTrue/Truncate/limit_%d", endianName, limit), func(t *testing.T) {
				f := newFactory(t, enc, limit, true, 0, split.Config{LineStartPattern: "XYZ", OmitPattern: true})
				out, off, skip := readFile(t, f, enc, "XYZ"+body+"XYZGXYZ")
				require.False(t, skip)
				require.Equal(t, int64(2*(len(body)+7)), off)
				require.Equal(t, []string{body[:alignedChars], "G"}, out)
			})

			t.Run(fmt.Sprintf("%s/LineStart_OmitFalse/Split/limit_%d", endianName, limit), func(t *testing.T) {
				f := newFactory(t, enc, limit, false, 0, split.Config{LineStartPattern: "XYZ", OmitPattern: false})
				out, off, skip := readFile(t, f, enc, "XYZ"+body+"XYZGXYZ")
				require.False(t, skip)
				require.Equal(t, int64(2*(len(body)+7)), off)
				require.Equal(t, "XYZ"+body+"XYZG", strings.Join(out, ""))
			})

			t.Run(fmt.Sprintf("%s/LineStart_OmitFalse/Truncate/limit_%d", endianName, limit), func(t *testing.T) {
				f := newFactory(t, enc, limit, true, 0, split.Config{LineStartPattern: "XYZ", OmitPattern: false})
				out, off, skip := readFile(t, f, enc, "XYZ"+body+"XYZGXYZ")
				require.False(t, skip)
				require.Equal(t, int64(2*(len(body)+7)), off)
				first := ("XYZ" + body)[:alignedChars]
				require.Equal(t, []string{first, "XYZG"[:min(4, alignedChars)]}, out)
			})

			t.Run(fmt.Sprintf("%s/LineEnd_OmitTrue/Split/limit_%d", endianName, limit), func(t *testing.T) {
				f := newFactory(t, enc, limit, false, 0, split.Config{LineEndPattern: "XYZ", OmitPattern: true})
				out, off, skip := readFile(t, f, enc, body+"XYZGXYZ")
				require.False(t, skip)
				require.Equal(t, int64(2*(len(body)+7)), off)
				require.Equal(t, []string{body[:alignedChars], body[alignedChars:], "G"}, out)
				require.Equal(t, body+"G", strings.Join(out, ""))
			})

			t.Run(fmt.Sprintf("%s/LineEnd_OmitTrue/Truncate/limit_%d", endianName, limit), func(t *testing.T) {
				f := newFactory(t, enc, limit, true, 0, split.Config{LineEndPattern: "XYZ", OmitPattern: true})
				out, off, skip := readFile(t, f, enc, body+"XYZGXYZ")
				require.False(t, skip)
				require.Equal(t, int64(2*(len(body)+7)), off)
				require.Equal(t, []string{body[:alignedChars], "G"}, out)
			})

			t.Run(fmt.Sprintf("%s/LineEnd_OmitFalse/Split/limit_%d", endianName, limit), func(t *testing.T) {
				f := newFactory(t, enc, limit, false, 0, split.Config{LineEndPattern: "XYZ", OmitPattern: false})
				out, off, skip := readFile(t, f, enc, body+"XYZGXYZ")
				require.False(t, skip)
				switch limit {
				case 7:
					require.Equal(t, int64(2*(len(body)+7)), off)
					require.Equal(t, []string{"BCD", "EFX", "YZG", "XYZ"}, out)
					require.Equal(t, body+"XYZGXYZ", strings.Join(out, ""))
				case 1025:
					require.Equal(t, int64(2*(len(body)+7)), off)
					require.Equal(t, []string{body[:alignedChars], body[alignedChars:] + "XYZ", "GXYZ"}, out)
					require.Equal(t, body+"XYZGXYZ", strings.Join(out, ""))
				default:
					wantOff := int64(2 * (len(body) + 7 - 1))
					require.Equal(t, wantOff, off)
					require.Equal(t, (body + "XYZGXYZ")[:wantOff/2], strings.Join(out, ""))
				}
			})

			t.Run(fmt.Sprintf("%s/LineEnd_OmitFalse/Truncate/limit_%d", endianName, limit), func(t *testing.T) {
				f := newFactory(t, enc, limit, true, 0, split.Config{LineEndPattern: "XYZ", OmitPattern: false})
				out, off, skip := readFile(t, f, enc, body+"XYZGXYZ")
				require.False(t, skip)
				require.Equal(t, int64(2*(len(body)+7)), off)
				second := "GXYZ"
				if len(second) > alignedChars {
					second = second[:alignedChars]
				}
				require.Equal(t, []string{body[:alignedChars], second}, out)
			})
		}

		// Multi-split oversized payload, omitted prefix longer than limit, and surrogate pair at boundary.
		t.Run(endianName+"/LineStart_OmitTrue/MultiSplit_Limit9", func(t *testing.T) {
			f := newFactory(t, enc, 9, false, 0, split.Config{LineStartPattern: "XYZ", OmitPattern: true})
			out, off, skip := readFile(t, f, enc, "XYZABCDEFGHIJXYZGXYZ")
			require.False(t, skip)
			require.Equal(t, int64(34), off)
			require.Equal(t, []string{"ABCD", "EFGH", "IJ", "G"}, out)
			require.Equal(t, "ABCDEFGHIJG", strings.Join(out, ""))
		})

		t.Run(endianName+"/LineStart_OmitTrue/LongPrefix_Limit7", func(t *testing.T) {
			f := newFactory(t, enc, 7, false, 0, split.Config{LineStartPattern: "START", OmitPattern: true})
			out, off, skip := readFile(t, f, enc, "STARTABCDEFSTARTGSTART")
			require.False(t, skip)
			// After emitting "ABC", "DEF", "G" (offset 34), the trailing 10-byte "START"
			// exceeds limit 7, so the pending buffer splits off "STA" (offset 40).
			require.Equal(t, int64(40), off)
			require.Equal(t, []string{"ABC", "DEF", "G", "STA"}, out)
		})

		t.Run(endianName+"/LineStart_OmitTrue/SurrogatePair_Limit9", func(t *testing.T) {
			f := newFactory(t, enc, 9, false, 0, split.Config{LineStartPattern: "XYZ", OmitPattern: true})
			out, off, skip := readFile(t, f, enc, "XYZAB😀CXYZGXYZ")
			require.False(t, skip)
			require.Equal(t, int64(24), off)
			require.Equal(t, []string{"AB😀", "C", "G"}, out)
			require.Equal(t, "AB😀CG", strings.Join(out, ""))
		})

		// Direct split-func checks for flushAtEOF=true and small odd limits 1 (promoted to 2), 3, 5.
		// When effectiveLimit <= 5, the trailing 6-byte "XYZ" also meets len(data) >= limit and splits.
		for _, tc := range []struct {
			limit int
			input string
			want  []string
		}{
			{1, "XYZABCXYZGXYZ", []string{"A", "B", "C", "G", "X", "Y", "Z"}},
			{3, "XYZABCXYZGXYZ", []string{"A", "B", "C", "G", "X", "Y"}},
			{5, "XYZABCXYZGXYZ", []string{"AB", "C", "G", "XY"}},
			{9, "XYZABCDEF", []string{"ABCD", "EF"}},
		} {
			t.Run(fmt.Sprintf("%s/LineStart_OmitTrue/Direct_Limit%d", endianName, tc.limit), func(t *testing.T) {
				flushAtEOF := !strings.HasSuffix(tc.input, "XYZ")
				sf, err := split.Config{LineStartPattern: "XYZ", OmitPattern: true}.Func(enc, flushAtEOF, tc.limit)
				require.NoError(t, err)
				effectiveLimit := tc.limit
				if effectiveLimit == 1 {
					effectiveLimit = 2
				}
				var bufCap int
				wrapped := wholeUTF16Units(sf, nil, 0, effectiveLimit, false, nil, &bufCap)
				data := encode(t, tc.input)
				var got []string
				pos := 0
				for range 20 {
					adv, tok, splitErr := wrapped(data[pos:], flushAtEOF)
					require.NoError(t, splitErr)
					if adv == 0 && tok == nil {
						break
					}
					require.Zero(t, adv%2, "odd advance=%d", adv)
					got = append(got, decode(t, tok))
					pos += adv
				}
				require.Equal(t, tc.want, got)
			})
		}

		// Custom split functions: non-aliasing copy, three-index subslice, short advance, odd prefix, zero advance.
		t.Run(endianName+"/CustomSplit_EdgeCases", func(t *testing.T) {
			data := encode(t, "XYZABCDEFXYZGXYZ")
			runOnce := func(t *testing.T, sf bufio.SplitFunc) (int, string) {
				t.Helper()
				var bufCap int
				wrapped := wholeUTF16Units(sf, nil, 0, 9, false, nil, &bufCap)
				adv, tok, err := wrapped(data, false)
				require.NoError(t, err)
				require.Zero(t, adv%2, "odd advance=%d", adv)
				return adv, decode(t, tok)
			}

			// Non-aliasing copy falls back to alignedLimit (8).
			adv, tok := runOnce(t, func(d []byte, _ bool) (int, []byte, error) {
				return 18, bytes.Clone(d[6:18]), nil
			})
			require.Equal(t, 8, adv)
			require.Equal(t, "ABCD", tok)

			// Three-index subslice still locates prefixLen (6) and advances 14.
			adv, tok = runOnce(t, func(d []byte, _ bool) (int, []byte, error) {
				return 18, d[6:18:18], nil
			})
			require.Equal(t, 14, adv)
			require.Equal(t, "ABCD", tok)

			// Short advance caps step at even advance (10) instead of consuming past it.
			adv, tok = runOnce(t, func(d []byte, _ bool) (int, []byte, error) {
				return 10, d[6:18], nil
			})
			require.Equal(t, 10, adv)
			require.Equal(t, "ABCD", tok)

			// Odd prefixLen keeps advance even (8) rather than shifting alignment odd.
			adv, _ = runOnce(t, func(d []byte, _ bool) (int, []byte, error) {
				return 13, d[1:13], nil
			})
			require.Equal(t, 8, adv)

			// Zero advance with aliasing token falls back to alignedLimit (8).
			adv, tok = runOnce(t, func(d []byte, _ bool) (int, []byte, error) {
				return 0, d[6:18], nil
			})
			require.Equal(t, 8, adv)
			require.Equal(t, "ABCD", tok)
		})
	}
}
