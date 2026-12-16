// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package reader

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/emit"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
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
	temp := filetest.OpenTemp(t, t.TempDir())
	filetest.WriteString(t, temp, "first\nsecond\n")
	f, sink := testFactory(t)
	f.DeleteAtEOF = true
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(filetest.OpenFile(t, temp.Name()), fp)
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
	require.False(t, r.ReadWithLimit(ctx, 1))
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
