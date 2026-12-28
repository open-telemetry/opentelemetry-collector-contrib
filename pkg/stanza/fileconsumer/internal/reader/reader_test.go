// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package reader

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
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

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/textutils"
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

// TestBOMHandling verifies that a leading BOM is stripped only for the first
// token read at file offset zero with a decoded text encoding. Resumed reads
// at nonzero offsets and raw encodings must preserve the original bytes.
func TestBOMHandling(t *testing.T) {
	t.Parallel()

	t.Run("leading BOM stripped at offset zero", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "\ufefffirst\nsecond\n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectTokens(t, []byte("first"), []byte("second"))
		assert.Equal(t, int64(len("\ufefffirst\nsecond\n")), r.Offset)
	})

	t.Run("resumed read at nonzero offset preserves BOM", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "a\n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectToken(t, []byte("a"))
		md := r.Close()

		filetest.WriteString(t, temp, "\ufeffb\n")
		r, err = f.NewReaderFromMetadata(filetest.OpenFile(t, temp.Name()), md)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectToken(t, []byte("\ufeffb"))
		sink.ExpectNoCalls(t)
		assert.Equal(t, int64(len("a\n\ufeffb\n")), r.Offset)
	})

	t.Run("raw encodings preserve BOM bytes", func(t *testing.T) {
		t.Parallel()

		for name, enc := range map[string]encoding.Encoding{
			"utf-8-raw": textutils.UTF8Raw,
			"nop":       encoding.Nop,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				f, sink := testFactory(t, withEncoding(enc))
				temp := filetest.OpenTemp(t, t.TempDir())
				filetest.WriteString(t, temp, "\ufefffirst\nsecond\n")

				fp, err := f.NewFingerprint(temp)
				require.NoError(t, err)
				r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
				require.NoError(t, err)

				r.ReadToEnd(t.Context())
				if enc == encoding.Nop {
					// nop does not split lines; the whole file is one token.
					sink.ExpectToken(t, []byte("\ufefffirst\nsecond"))
				} else {
					sink.ExpectTokens(t, []byte("\ufefffirst"), []byte("second"))
				}
				sink.ExpectNoCalls(t)
			})
		}
	})

	// The BOM must be removed before whitespace trimming runs, otherwise its
	// non-space bytes prevent the trim func from seeing the whitespace that
	// follows it and "  first" keeps its leading spaces.
	t.Run("leading BOM stripped before whitespace trimming", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "\ufeff  first\nsecond\n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectTokens(t, []byte("first"), []byte("second"))
		assert.Equal(t, int64(len("\ufeff  first\nsecond\n")), r.Offset)
	})

	t.Run("leading BOM stripped before trimming tabs and trailing space", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "\ufeff\t first \n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectToken(t, []byte("first"))
		assert.Equal(t, int64(len("\ufeff\t first \n")), r.Offset)
	})

	t.Run("mid-file BOM preserves following whitespace", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "first\n\ufeff  second\n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectTokens(t, []byte("first"), []byte("\ufeff  second"))
	})

	t.Run("preserve leading whitespace still applies after BOM strip", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8), withTrimFunc(trim.Trailing))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "\ufeff  first \n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectToken(t, []byte("  first"))
	})

	t.Run("preserve trailing whitespace still applies after BOM strip", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8), withTrimFunc(trim.Leading))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "\ufeff  first \n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectToken(t, []byte("first "))
	})

	t.Run("resumed read at nonzero offset preserves BOM and whitespace", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "a\n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectToken(t, []byte("a"))
		md := r.Close()

		filetest.WriteString(t, temp, "\ufeff  b\n")
		r, err = f.NewReaderFromMetadata(filetest.OpenFile(t, temp.Name()), md)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectToken(t, []byte("\ufeff  b"))
		sink.ExpectNoCalls(t)
		assert.Equal(t, int64(len("a\n\ufeff  b\n")), r.Offset)
	})

	t.Run("double BOM preserves second", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "\ufeff\ufefffirst\nsecond\n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectTokens(t, []byte("\ufefffirst"), []byte("second"))
	})

	t.Run("line start pattern omits prefix after BOM", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8), withSplitConfig(split.Config{
			LineStartPattern: "^START ",
			OmitPattern:      true,
		}))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "\ufeffSTART first\nSTART second\nSTART third\nEND\n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectTokens(t, []byte("first"), []byte("second"))
		sink.ExpectNoCalls(t)
	})

	// UTF-16 decoders surface the BOM as U+FEFF, which is stripped after
	// decoding. Trimming still operates on raw bytes and can remove the 0x20
	// byte from a UTF-16 space, leaving the line misaligned. The leading BOM's
	// non-space bytes shield the following whitespace from that trim, so the
	// spaces are preserved.
	for name, enc := range map[string]encoding.Encoding{
		"utf-16le": unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM),
		"utf-16be": unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM),
	} {
		t.Run("UTF-16 BOM followed by whitespace/"+name, func(t *testing.T) {
			t.Parallel()

			f, sink := testFactory(t, withEncoding(enc))
			temp := filetest.OpenTemp(t, t.TempDir())
			contents, err := enc.NewEncoder().String("\ufeff  first\nsecond\n")
			require.NoError(t, err)
			filetest.WriteString(t, temp, contents)

			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
			require.NoError(t, err)

			r.ReadToEnd(t.Context())
			sink.ExpectTokens(t, []byte("  first"), []byte("second"))
			assert.Equal(t, int64(len(contents)), r.Offset)
		})
	}

	// The BOM bytes still count toward scanner advancement: with a small
	// max_log_size the first truncated token loses the BOM but keeps the
	// correct file offsets for the tokens that follow.
	t.Run("small max log size preserves offsets after BOM strip", func(t *testing.T) {
		t.Parallel()

		f, sink := testFactory(t, withEncoding(unicode.UTF8), withMaxLogSize(8))
		temp := filetest.OpenTemp(t, t.TempDir())
		filetest.WriteString(t, temp, "\ufeff  firstlong\nsecond\n")

		fp, err := f.NewFingerprint(temp)
		require.NoError(t, err)
		r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
		require.NoError(t, err)

		r.ReadToEnd(t.Context())
		sink.ExpectTokens(t, []byte("firstl"), []byte("ong"), []byte("second"))
		assert.Equal(t, int64(len("\ufeff  firstlong\nsecond\n")), r.Offset)
	})
}

func TestStripLeadingBOM(t *testing.T) {
	t.Parallel()

	withBOM := func(s string) []byte {
		data := append([]byte{}, utf8BOM...)
		return append(data, s...)
	}

	t.Run("waits for complete BOM", func(t *testing.T) {
		t.Parallel()

		calls := 0
		var seen [][]byte
		wrapped := stripLeadingBOM(func(data []byte, _ bool) (int, []byte, error) {
			calls++
			seen = append(seen, append([]byte(nil), data...))
			return len(data), data, nil
		})

		advance, token, err := wrapped([]byte{0xEF}, false)
		require.NoError(t, err)
		assert.Zero(t, advance)
		assert.Nil(t, token)
		assert.Zero(t, calls)

		advance, token, err = wrapped(withBOM("x\n"), true)
		require.NoError(t, err)
		assert.Equal(t, len("x\n")+len(utf8BOM), advance)
		assert.Equal(t, []byte("x\n"), token)
		require.Len(t, seen, 1)
		assert.Equal(t, []byte("x\n"), seen[0])
	})

	t.Run("keeps stripping while split func needs more data", func(t *testing.T) {
		t.Parallel()

		calls := 0
		var seen [][]byte
		wrapped := stripLeadingBOM(func(data []byte, _ bool) (int, []byte, error) {
			calls++
			seen = append(seen, append([]byte(nil), data...))
			if calls < 3 {
				return 0, nil, nil
			}
			return len(data), data, nil
		})

		for _, input := range []string{"a", "ab", "abc\n"} {
			advance, token, err := wrapped(withBOM(input), input == "abc\n")
			require.NoError(t, err)
			if input == "abc\n" {
				assert.Equal(t, len(input)+len(utf8BOM), advance)
				assert.Equal(t, []byte(input), token)
			} else {
				assert.Zero(t, advance)
				assert.Nil(t, token)
			}
		}
		assert.Equal(t, [][]byte{[]byte("a"), []byte("ab"), []byte("abc\n")}, seen)
	})

	t.Run("partial BOM at EOF is data", func(t *testing.T) {
		t.Parallel()

		var seen [][]byte
		wrapped := stripLeadingBOM(func(data []byte, _ bool) (int, []byte, error) {
			seen = append(seen, append([]byte(nil), data...))
			return len(data), data, nil
		})

		advance, token, err := wrapped([]byte{0xEF}, true)
		require.NoError(t, err)
		assert.Equal(t, 1, advance)
		assert.Equal(t, []byte{0xEF}, token)
		require.Len(t, seen, 1)
		assert.Equal(t, []byte{0xEF}, seen[0])
	})

	t.Run("non-BOM prefix is not stripped", func(t *testing.T) {
		t.Parallel()

		input := []byte{0xEF, 0x42, 'x'}
		wrapped := stripLeadingBOM(func(data []byte, _ bool) (int, []byte, error) {
			return len(data), data, nil
		})

		advance, token, err := wrapped(input, true)
		require.NoError(t, err)
		assert.Equal(t, len(input), advance)
		assert.Equal(t, input, token)
	})

	t.Run("second BOM is preserved", func(t *testing.T) {
		t.Parallel()

		wrapped := stripLeadingBOM(func(data []byte, _ bool) (int, []byte, error) {
			return len(data), data[:len(data)-1], nil
		})
		input := withBOM(string(utf8BOM) + "first\n")

		advance, token, err := wrapped(input, true)
		require.NoError(t, err)
		assert.Equal(t, len(input), advance)
		assert.Equal(t, []byte("\ufefffirst"), token)
	})

	t.Run("split error is propagated", func(t *testing.T) {
		t.Parallel()

		splitErr := errors.New("split failed")
		wrapped := stripLeadingBOM(func(_ []byte, _ bool) (int, []byte, error) {
			return 0, nil, splitErr
		})

		_, token, err := wrapped(withBOM("x"), false)
		require.ErrorIs(t, err, splitErr)
		assert.Nil(t, token)
	})
}
