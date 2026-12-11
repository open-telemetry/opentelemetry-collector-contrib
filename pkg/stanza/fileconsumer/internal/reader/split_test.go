// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package reader

import (
	"compress/gzip"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.uber.org/zap/zaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/textutils"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/fingerprint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/header"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/parser/regex"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/split"
)

func TestPersistFlusher(t *testing.T) {
	flushPeriod := 100 * time.Millisecond
	f, sink := testFactory(t, withFlushPeriod(flushPeriod))

	temp := filetest.OpenTemp(t, t.TempDir())
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	_, err = temp.WriteString("log with newline\nlog without newline")
	require.NoError(t, err)

	// ReadToEnd will return when we hit eof, but we shouldn't emit the unfinished log yet
	r.ReadToEnd(t.Context())
	sink.ExpectToken(t, []byte("log with newline"))

	// Even trying again shouldn't produce the log yet because the flush period still hasn't expired.
	r.ReadToEnd(t.Context())
	sink.ExpectNoCallsUntil(t, 2*flushPeriod)

	// A copy of the reader should remember that we last emitted about 200ms ago.
	copyReader, err := f.NewReaderFromMetadata(temp, r.Metadata)
	assert.NoError(t, err)

	// This time, the flusher will kick in and we should emit the unfinished log.
	// If the copy did not remember when we last emitted a log, then the flushPeriod
	// will not be expired at this point so we won't see the unfinished log.
	copyReader.ReadToEnd(t.Context())
	sink.ExpectToken(t, []byte("log without newline"))
}

func TestTokenization(t *testing.T) {
	testCases := []struct {
		testName    string
		fileContent []byte
		expected    [][]byte
	}{
		{
			"simple",
			[]byte("testlog1\ntestlog2\n"),
			[][]byte{
				[]byte("testlog1"),
				[]byte("testlog2"),
			},
		},
		{
			"empty_only",
			[]byte("\n"),
			[][]byte{
				[]byte(""),
			},
		},
		{
			"empty_first",
			[]byte("\ntestlog1\ntestlog2\n"),
			[][]byte{
				[]byte(""),
				[]byte("testlog1"),
				[]byte("testlog2"),
			},
		},
		{
			"empty_between_lines",
			[]byte("testlog1\n\ntestlog2\n"),
			[][]byte{
				[]byte("testlog1"),
				[]byte(""),
				[]byte("testlog2"),
			},
		},
		{
			"multiple_empty",
			[]byte("\n\ntestlog1\n\n\ntestlog2\n"),
			[][]byte{
				[]byte(""),
				[]byte(""),
				[]byte("testlog1"),
				[]byte(""),
				[]byte(""),
				[]byte("testlog2"),
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.testName, func(t *testing.T) {
			f, sink := testFactory(t)

			temp := filetest.OpenTemp(t, t.TempDir())
			_, err := temp.Write(tc.fileContent)
			require.NoError(t, err)

			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)

			r, err := f.NewReader(temp, fp)
			require.NoError(t, err)

			r.ReadToEnd(t.Context())

			for _, expected := range tc.expected {
				require.Equal(t, expected, sink.NextToken(t))
			}
		})
	}
}

func TestTokenizationTooLong(t *testing.T) {
	fileContent := []byte("aaaaaaaaaaaaaaaaaaaaaa\naaa\n")
	expected := [][]byte{
		[]byte("aaaaaaaaaa"),
		[]byte("aaaaaaaaaa"),
		[]byte("aa"),
		[]byte("aaa"),
	}

	f, sink := testFactory(t, withMaxLogSize(10))

	temp := filetest.OpenTemp(t, t.TempDir())
	_, err := temp.Write(fileContent)
	require.NoError(t, err)

	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	r.ReadToEnd(t.Context())

	for _, expected := range expected {
		require.Equal(t, expected, sink.NextToken(t))
	}
}

func TestTokenizationTooLongWithLineStartPattern(t *testing.T) {
	fileContent := []byte("aaa2023-01-01aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 2023-01-01 2 2023-01-01")
	expected := [][]byte{
		[]byte("aaa"),
		[]byte("2023-01-01aaaaa"),
		[]byte("aaaaaaaaaaaaaaa"),
		[]byte("aaaaaaaaaaaaaaa"),
		[]byte("aaaaa"),
		[]byte("2023-01-01 2"),
	}

	sCfg := split.Config{LineStartPattern: `\d+-\d+-\d+`}
	f, sink := testFactory(t, withSplitConfig(sCfg), withMaxLogSize(15))

	temp := filetest.OpenTemp(t, t.TempDir())
	_, err := temp.Write(fileContent)
	require.NoError(t, err)

	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	r.ReadToEnd(t.Context())

	for _, expected := range expected {
		require.Equal(t, expected, sink.NextToken(t))
	}
}

// TestTokenizationTooLongWithTruncate tests truncation behavior (not split) for oversized entries.
func TestTokenizationTooLongWithTruncate(t *testing.T) {
	fileContent := []byte("aaaaaaaaaaaaaaaaaaaaaa\naaa\n")
	// With truncate mode, the oversized first line is truncated to 10 bytes
	// and the remainder is skipped. Only one token from the first line.
	expected := [][]byte{
		[]byte("aaaaaaaaaa"),
		[]byte("aaa"),
	}

	f, sink := testFactory(t, withMaxLogSize(10), withTruncateOnMaxLogSize())

	temp := filetest.OpenTemp(t, t.TempDir())
	_, err := temp.Write(fileContent)
	require.NoError(t, err)

	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	r.ReadToEnd(t.Context())

	for _, expected := range expected {
		require.Equal(t, expected, sink.NextToken(t))
	}
}

// TestTokenizationMultilineWithTruncate tests that multiline patterns work correctly
// with truncate mode. This is a regression test for the issue where the truncate
// function incorrectly assumed newlines mark entry boundaries.
func TestTokenizationMultilineWithTruncate(t *testing.T) {
	// Log entries using ">" as line start pattern with OmitPattern=true
	// Entry 1: ">first\nsecond\nthird\n" (multiline entry, ">" omitted from output)
	// Entry 2: ">short\n"
	// Entry 3: ">end\n" (needed because flushAtEOF=false in test factory)
	fileContent := []byte(">first\nsecond\nthird\n>short\n>end\n")

	// With max_log_size=100, entries fit without truncation
	expected := [][]byte{
		[]byte("first\nsecond\nthird"),
		[]byte("short"),
	}

	sCfg := split.Config{LineStartPattern: `>`, OmitPattern: true}
	f, sink := testFactory(t, withSplitConfig(sCfg), withMaxLogSize(100), withTruncateOnMaxLogSize())

	temp := filetest.OpenTemp(t, t.TempDir())
	_, err := temp.Write(fileContent)
	require.NoError(t, err)

	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	r.ReadToEnd(t.Context())

	for _, expected := range expected {
		require.Equal(t, expected, sink.NextToken(t))
	}
}

// TestTokenizationMultilineOversizedWithTruncate tests truncation of oversized
// multiline entries. The entry should be truncated at max_log_size and the
// remainder skipped until the next entry boundary (not the next newline).
func TestTokenizationMultilineOversizedWithTruncate(t *testing.T) {
	// Entry 1: ">first\nsecond\nthird\n" (">" omitted, 18 chars, exceeds max_log_size=10)
	// Entry 2: ">short\n"
	// Entry 3: ">end\n" (needed because flushAtEOF=false in test factory)
	fileContent := []byte(">first\nsecond\nthird\n>short\n>end\n")

	// With max_log_size=10 and truncate mode:
	// Entry 1 content "first\nsecond\nthird" (18 chars) gets truncated to 10 chars
	// The remainder is skipped until the next ">" pattern
	// Entry 2 "short" fits within limit
	expected := [][]byte{
		[]byte("first\nseco"), // First 10 chars of the multiline entry
		[]byte("short"),       // Second entry is within limit
	}

	sCfg := split.Config{LineStartPattern: `>`, OmitPattern: true}
	f, sink := testFactory(t, withSplitConfig(sCfg), withMaxLogSize(10), withTruncateOnMaxLogSize())

	temp := filetest.OpenTemp(t, t.TempDir())
	_, err := temp.Write(fileContent)
	require.NoError(t, err)

	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	r.ReadToEnd(t.Context())

	for _, expected := range expected {
		require.Equal(t, expected, sink.NextToken(t))
	}
}

// TestTokenizationTruncateAcrossPolls tests that the remainder of a truncated entry is skipped
// when the rest of the entry is written after the poll that truncated it.
func TestTokenizationTruncateAcrossPolls(t *testing.T) {
	lineStart := withSplitConfig(split.Config{LineStartPattern: "^START"})
	lineEnd := withSplitConfig(split.Config{LineEndPattern: "END\n"})
	testCases := []struct {
		name string
		opts []testFactoryOpt
		// writes holds the data written before each poll, and expected the tokens emitted by that poll.
		writes   []string
		expected [][]string
		// wait is the time between polls.
		wait time.Duration
	}{
		{
			name:     "RemainderInNextPoll",
			writes:   []string{strings.Repeat("a", 15), "bbbbb\nnext\n"},
			expected: [][]string{{"aaaaaaaaaa"}, {"next"}},
		},
		{
			name:     "RemainderInNextPollWithoutFlushPeriod",
			opts:     []testFactoryOpt{withFlushPeriod(0)},
			writes:   []string{strings.Repeat("a", 15), "bbbbb\nnext\n"},
			expected: [][]string{{"aaaaaaaaaa"}, {"next"}},
		},
		{
			name:     "RemainderEndsAtEndOfPoll",
			writes:   []string{strings.Repeat("a", 15), "bbbbb\n", "next\n"},
			expected: [][]string{{"aaaaaaaaaa"}, nil, {"next"}},
		},
		{
			name:     "RemainderLargerThanBuffer",
			opts:     []testFactoryOpt{withMaxLogSize(1024), withFlushPeriod(0)},
			writes:   []string{strings.Repeat("a", 2000), strings.Repeat("b", 8000), strings.Repeat("b", 8000), strings.Repeat("b", 8000), "\nnext\n"},
			expected: [][]string{{strings.Repeat("a", 1024)}, nil, nil, nil, {"next"}},
		},
		{
			// The flush period does not end the entry: only the next boundary does.
			name:     "RemainderAfterFlushPeriod",
			opts:     []testFactoryOpt{withFlushPeriod(100 * time.Millisecond)},
			writes:   []string{strings.Repeat("a", 15), "", "bbbbb\nnext\n"},
			expected: [][]string{{"aaaaaaaaaa"}, nil, {"next"}},
			wait:     200 * time.Millisecond,
		},
		{
			name:     "LineStartRemainderInNextPoll",
			opts:     []testFactoryOpt{lineStart},
			writes:   []string{"START " + strings.Repeat("a", 20) + "\nSTA", "RT bb\nSTART cc\n"},
			expected: [][]string{{"START aaaa"}, {"START bb"}},
		},
		{
			// An entry of exactly max_log_size at the end of a poll may be complete, so the next entry is kept.
			name:     "LineStartExactLength",
			opts:     []testFactoryOpt{lineStart},
			writes:   []string{"START ccc\n", "START dd\nSTART e\n"},
			expected: [][]string{{"START ccc"}, {"START dd"}},
		},
		{
			// A newline inside a multiline entry does not end it.
			name:     "LineStartRemainderWithNewlines",
			opts:     []testFactoryOpt{lineStart},
			writes:   []string{"START " + strings.Repeat("a", 20) + "\n", "bbb\nccc\n", "START bb\nSTART cc\n"},
			expected: [][]string{{"START aaaa"}, nil, {"START bb"}},
		},
		{
			// The next entry is held until the flush period expires, which restarts when the skip ends.
			name:     "LineStartRemainderAfterFlushPeriod",
			opts:     []testFactoryOpt{lineStart, withFlushPeriod(100 * time.Millisecond)},
			writes:   []string{"START " + strings.Repeat("a", 20) + "\n", "", "bbb\n", "START bb\n", ""},
			expected: [][]string{{"START aaaa"}, nil, nil, nil, {"START bb"}},
			wait:     200 * time.Millisecond,
		},
		{
			// An entry within max_log_size is still emitted once the flush period expires.
			name:     "LineStartPartialEntryFlushed",
			opts:     []testFactoryOpt{lineStart, withFlushPeriod(100 * time.Millisecond)},
			writes:   []string{"START ab\n", ""},
			expected: [][]string{nil, {"START ab"}},
			wait:     200 * time.Millisecond,
		},
		{
			name:     "LineEndRemainderWithNewlines",
			opts:     []testFactoryOpt{lineEnd},
			writes:   []string{strings.Repeat("a", 15) + "\n", "bbb\n", "cEND\nokEND\n"},
			expected: [][]string{{"aaaaaaaaaa"}, nil, {"okEND"}},
		},
		{
			name:     "LineEndPatternSplitAcrossPolls",
			opts:     []testFactoryOpt{lineEnd},
			writes:   []string{strings.Repeat("a", 15) + "E", "ND\nokEND\n"},
			expected: [][]string{{"aaaaaaaaaa"}, {"okEND"}},
		},
		{
			name:     "LineEndRemainderAfterFlushPeriod",
			opts:     []testFactoryOpt{lineEnd, withFlushPeriod(100 * time.Millisecond)},
			writes:   []string{strings.Repeat("a", 15) + "\n", "", "bbbEND\nokEND\n"},
			expected: [][]string{{"aaaaaaaaaa"}, nil, {"okEND"}},
			wait:     200 * time.Millisecond,
		},
		{
			// The line has no newline yet, so it continues even though the poll ends at max_log_size.
			name:     "PollEndsAtMaxLogSize",
			writes:   []string{strings.Repeat("a", 10), "bbbbb\nnext\n"},
			expected: [][]string{{"aaaaaaaaaa"}, {"next"}},
		},
		{
			name:     "LineEndPollEndsAtMaxLogSize",
			opts:     []testFactoryOpt{lineEnd},
			writes:   []string{strings.Repeat("a", 10), "bbbEND\nokEND\n"},
			expected: [][]string{{"aaaaaaaaaa"}, {"okEND"}},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f, sink := testFactory(t, append([]testFactoryOpt{withMaxLogSize(10), withTruncateOnMaxLogSize()}, tc.opts...)...)

			temp := filetest.OpenTemp(t, t.TempDir())
			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			r, err := f.NewReader(temp, fp)
			require.NoError(t, err)

			for i, data := range tc.writes {
				if i > 0 {
					time.Sleep(tc.wait)
					// Each poll reads with a new reader created from the metadata of the previous one.
					r, err = f.NewReaderFromMetadata(temp, r.Metadata)
					require.NoError(t, err)
				}
				filetest.WriteString(t, temp, data)
				r.ReadToEnd(t.Context())
				for _, token := range tc.expected[i] {
					require.Equal(t, token, string(sink.NextToken(t)))
				}
				sink.ExpectNoCallsUntil(t, 10*time.Millisecond)
			}
		})
	}
}

// TestTokenizationTruncateUnterminatedRemainder tests that a remainder that never gets its newline
// is not read again in full on every poll.
func TestTokenizationTruncateUnterminatedRemainder(t *testing.T) {
	f, sink := testFactory(t, withMaxLogSize(10), withTruncateOnMaxLogSize())

	temp := filetest.OpenTemp(t, t.TempDir())
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	filetest.WriteString(t, temp, strings.Repeat("a", 15))
	r.ReadToEnd(t.Context())
	require.Equal(t, strings.Repeat("a", 10), string(sink.NextToken(t)))

	size := int64(15)
	for range 3 {
		r, err = f.NewReaderFromMetadata(temp, r.Metadata)
		require.NoError(t, err)
		filetest.WriteString(t, temp, "bbbb")
		size += 4
		r.ReadToEnd(t.Context())
		sink.ExpectNoCallsUntil(t, 10*time.Millisecond)
		// Only the last half of max_log_size bytes, 4-byte aligned, is kept for the next poll.
		require.LessOrEqual(t, size-r.Offset, int64(8))
	}

	r, err = f.NewReaderFromMetadata(temp, r.Metadata)
	require.NoError(t, err)
	filetest.WriteString(t, temp, "b\nnext\n")
	r.ReadToEnd(t.Context())
	require.Equal(t, "next", string(sink.NextToken(t)))
	sink.ExpectNoCallsUntil(t, 10*time.Millisecond)
}

// TestTokenizationTruncateEmitCanceled tests that the skip state is not advanced without the offset.
func TestTokenizationTruncateEmitCanceled(t *testing.T) {
	f, _ := testFactory(t, withMaxLogSize(10), withTruncateOnMaxLogSize())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.EmitFunc = func(context.Context, [][]byte, map[string]any, int64, []int64) error {
		cancel()
		return nil
	}

	temp := filetest.OpenTemp(t, t.TempDir())
	filetest.WriteString(t, temp, strings.Repeat("a", 15))
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	r.ReadToEnd(ctx)
	require.Zero(t, r.Offset)
	require.False(t, r.TruncateSkipping)
}

// TestTokenizationTruncateGzip tests that the remainder of a truncated entry at the end of
// a gzip stream is not emitted.
func TestTokenizationTruncateGzip(t *testing.T) {
	f, sink := testFactory(t, withMaxLogSize(10), withTruncateOnMaxLogSize(), withCompression("gzip"))

	temp := filetest.OpenTempWithPattern(t, t.TempDir(), "*.gz")
	gzipWriter := gzip.NewWriter(temp)
	_, err := gzipWriter.Write([]byte("x\n" + strings.Repeat("a", 25)))
	require.NoError(t, err)
	require.NoError(t, gzipWriter.Close())

	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	r.ReadToEnd(t.Context())
	require.Equal(t, "x", string(sink.NextToken(t)))
	require.Equal(t, "aaaaaaaaaa", string(sink.NextToken(t)))
	sink.ExpectNoCallsUntil(t, 10*time.Millisecond)
}

func TestHeaderFingerprintIncluded(t *testing.T) {
	fileContent := []byte("#header-line\naaa\n")

	f, _ := testFactory(t, withMaxLogSize(10))

	regexConf := regex.NewConfig()
	regexConf.Regex = "^#(?P<header>.*)"

	enc, err := textutils.LookupEncoding("utf-8")
	require.NoError(t, err)

	set := componenttest.NewNopTelemetrySettings()
	set.Logger = zaptest.NewLogger(t)
	h, err := header.NewConfig(set, "^#", []operator.Config{{Builder: regexConf}}, enc)
	require.NoError(t, err)
	f.HeaderConfig = h

	temp := filetest.OpenTemp(t, t.TempDir())

	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	_, err = temp.Write(fileContent)
	require.NoError(t, err)

	r.ReadToEnd(t.Context())

	require.Equal(t, fingerprint.New([]byte("#header-line\naaa\n")), r.Fingerprint)
}
