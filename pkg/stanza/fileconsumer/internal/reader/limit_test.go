// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package reader

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/emit"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/stanzatime"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/split"
)

func TestReadWithLimitResumesAtRecordBoundary(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, 1, 99, 100, 101, 201} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			t.Parallel()
			temp := filetest.OpenTemp(t, t.TempDir())
			var content strings.Builder
			for i := range 207 {
				fmt.Fprintf(&content, "record-%03d\n", i)
			}
			filetest.WriteString(t, temp, content.String())
			f, sink := testFactory(t, withSinkChanSize(300))
			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
			require.NoError(t, err)
			t.Cleanup(func() { r.Close() })
			for consumed := 0; consumed < 207; {
				want := min(limit, 207-consumed)
				if limit == 0 {
					want = 207
				}
				limited := r.ReadWithLimit(t.Context(), limit)
				require.Equal(t, limit > 0 && want == limit, limited)
				for i := range want {
					sink.ExpectToken(t, fmt.Appendf(nil, "record-%03d", consumed+i))
				}
				consumed += want
				require.EqualValues(t, consumed, r.RecordNum)
				require.EqualValues(t, consumed*len("record-000\n"), r.Offset)
			}
			require.False(t, r.ReadWithLimit(t.Context(), limit))
		})
	}
}

func TestReadWithLimitDoesNotDeleteBeforeEOF(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "test.log")
	require.NoError(t, os.WriteFile(path, []byte("first\nsecond\n"), 0o600))
	temp := filetest.OpenFile(t, path)
	f, sink := testFactory(t)
	f.DeleteAtEOF = true
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)
	defer r.Close()
	require.True(t, r.ReadWithLimit(t.Context(), 1))
	sink.ExpectToken(t, []byte("first"))
	require.FileExists(t, temp.Name())
	require.True(t, r.ReadWithLimit(t.Context(), 1))
	sink.ExpectToken(t, []byte("second"))
	require.False(t, r.ReadWithLimit(t.Context(), 1))
	_, err = os.Stat(temp.Name())
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestReadWithLimitCancellationDoesNotCheckpointBatch(t *testing.T) {
	t.Parallel()
	temp := filetest.OpenTemp(t, t.TempDir())
	filetest.WriteString(t, temp, "first\nsecond\n")
	f, sink := testFactory(t)
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
	require.NoError(t, err)
	defer r.Close()
	ctx, cancel := context.WithCancel(t.Context())
	r.emitFunc = func(context.Context, [][]byte, map[string]any, int64, []int64) error {
		cancel()
		return context.Canceled
	}
	require.True(t, r.ReadWithLimit(ctx, 1))
	require.Zero(t, r.Offset)
	require.Zero(t, r.RecordNum)
	r.emitFunc = sink.Callback
	require.True(t, r.ReadWithLimit(t.Context(), 1))
	sink.ExpectToken(t, []byte("first"))
	require.EqualValues(t, 6, r.Offset)
}

func TestReadWithLimitPartialLine(t *testing.T) {
	t.Parallel()
	temp := filetest.OpenTemp(t, t.TempDir())
	filetest.WriteString(t, temp, "first\nsec")
	f, sink := testFactory(t)
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
	require.NoError(t, err)
	defer r.Close()
	require.True(t, r.ReadWithLimit(t.Context(), 1))
	sink.ExpectToken(t, []byte("first"))
	filetest.WriteString(t, temp, "ond\n")
	require.True(t, r.ReadWithLimit(t.Context(), 1))
	sink.ExpectToken(t, []byte("second"))
	require.EqualValues(t, 13, r.Offset)
}

func TestReadWithLimitPreservesMultilineRecords(t *testing.T) {
	t.Parallel()
	temp := filetest.OpenTemp(t, t.TempDir())
	filetest.WriteString(t, temp, ">first\ncontinuation\n>second\ncontinuation\n>third\n")
	f, sink := testFactory(t, withSplitConfig(split.Config{LineStartPattern: `>`, OmitPattern: true}))
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
	require.NoError(t, err)
	defer r.Close()
	require.True(t, r.ReadWithLimit(t.Context(), 1))
	sink.ExpectToken(t, []byte("first\ncontinuation"))
	require.True(t, r.ReadWithLimit(t.Context(), 1))
	sink.ExpectToken(t, []byte("second\ncontinuation"))
	require.EqualValues(t, 2, r.RecordNum)
	require.EqualValues(t, len(">first\ncontinuation\n>second\ncontinuation\n"), r.Offset)
}

func TestReadWithLimitCallbackMutatesBatch(t *testing.T) {
	t.Parallel()
	temp := filetest.OpenTemp(t, t.TempDir())
	filetest.WriteString(t, temp, "first\nsecond\nthird\n")
	f, _ := testFactory(t)
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
	require.NoError(t, err)
	defer r.Close()
	var got []string
	r.emitFunc = emit.Callback(func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
		for i, token := range tokens {
			got = append(got, string(token))
			tokens[i] = nil
		}
		return nil
	})
	require.True(t, r.ReadWithLimit(t.Context(), 2))
	require.EqualValues(t, 2, r.RecordNum)
	require.EqualValues(t, len("first\nsecond\n"), r.Offset)
	require.False(t, r.ReadWithLimit(t.Context(), 2))
	require.Equal(t, []string{"first", "second", "third"}, got)
}

func TestReadWithLimitCheckpointsDiscardedBytes(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, 1} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			t.Parallel()
			temp := filetest.OpenTemp(t, t.TempDir())
			content := "1234567890\n"
			filetest.WriteString(t, temp, content)
			f, sink := testFactory(t, withInitialBufferSize(5), withMaxLogSize(5), withTruncateOnMaxLogSize(true))
			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
			require.NoError(t, err)
			defer r.Close()
			r.maxBatchSize = 1
			for range 4 {
				r.ReadWithLimit(t.Context(), limit)
			}
			sink.ExpectToken(t, []byte("12345"))
			sink.ExpectNoCalls(t)
			require.EqualValues(t, len(content), r.Offset)
			require.EqualValues(t, 1, r.RecordNum)
		})
	}
}

func TestReadWithLimitCancellationRestoresTruncationState(t *testing.T) {
	t.Parallel()
	for _, truncate := range []bool{false, true} {
		t.Run(fmt.Sprint(truncate), func(t *testing.T) {
			t.Parallel()
			temp := filetest.OpenTemp(t, t.TempDir())
			filetest.WriteString(t, temp, "123456789\nnext\n")
			f, sink := testFactory(t, withInitialBufferSize(5), withMaxLogSize(5), withTruncateOnMaxLogSize(truncate))
			fp, err := f.NewFingerprint(temp)
			require.NoError(t, err)
			r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
			require.NoError(t, err)
			defer r.Close()
			ctx, cancel := context.WithCancel(t.Context())
			r.emitFunc = func(context.Context, [][]byte, map[string]any, int64, []int64) error {
				cancel()
				return context.Canceled
			}
			r.ReadWithLimit(ctx, 1)
			require.Zero(t, r.Offset)
			require.False(t, r.TruncateSkipping)
			r.emitFunc = sink.Callback
			want := []string{"12345", "6789", "next"}
			if truncate {
				want = []string{"12345", "next"}
			}
			for _, token := range want {
				require.True(t, r.ReadWithLimit(t.Context(), 1))
				sink.ExpectToken(t, []byte(token))
			}
			require.False(t, r.ReadWithLimit(t.Context(), 1))
			sink.ExpectNoCalls(t)
		})
	}
}

func TestReadWithLimitTruncationAcrossPolls(t *testing.T) {
	for _, limit := range []int{0, 1} {
		for _, flushPeriod := range []time.Duration{0, time.Second} {
			t.Run(fmt.Sprintf("limit=%d/flush=%s", limit, flushPeriod), func(t *testing.T) {
				clock := stanzatime.NewAlwaysIncreasingClock()
				oldNow, oldSince := stanzatime.Now, stanzatime.Since
				stanzatime.Now, stanzatime.Since = clock.Now, clock.Since
				t.Cleanup(func() { stanzatime.Now, stanzatime.Since = oldNow, oldSince })

				temp := filetest.OpenTemp(t, t.TempDir())
				filetest.WriteString(t, temp, "12345678")
				f, sink := testFactory(t, withInitialBufferSize(5), withMaxLogSize(5),
					withTruncateOnMaxLogSize(true), withFlushPeriod(flushPeriod))
				fp, err := f.NewFingerprint(temp)
				require.NoError(t, err)
				r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
				require.NoError(t, err)
				defer func() { r.Close() }()

				r.ReadWithLimit(t.Context(), limit)
				sink.ExpectToken(t, []byte("12345"))
				r.ReadWithLimit(t.Context(), limit)
				require.EqualValues(t, 8, r.Offset)
				clock.Advance(2 * time.Second)
				r.ReadWithLimit(t.Context(), limit)
				sink.ExpectNoCalls(t)

				filetest.WriteString(t, temp, "90\nnext")
				checkpoint := r.Close()
				r, err = f.NewReaderFromMetadata(filetest.OpenFile(t, temp.Name()), checkpoint)
				require.NoError(t, err)
				r.ReadWithLimit(t.Context(), limit)
				sink.ExpectNoCalls(t)
				require.EqualValues(t, len("1234567890\n"), r.Offset)
				filetest.WriteString(t, temp, "\n")
				r.ReadWithLimit(t.Context(), limit)
				sink.ExpectToken(t, []byte("next"))
				r.ReadWithLimit(t.Context(), limit)
				sink.ExpectNoCalls(t)
				require.EqualValues(t, len("1234567890\nnext\n"), r.Offset)
				require.EqualValues(t, 2, r.RecordNum)
			})
		}
	}
}
