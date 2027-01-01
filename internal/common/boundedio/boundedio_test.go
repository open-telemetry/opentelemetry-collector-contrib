// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package boundedio

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestReadAllMaxInt64(t *testing.T) {
	got, err := ReadAll(strings.NewReader("hello"), math.MaxInt64)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(got))
}

func TestReadAll(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		limit    int64
		want     string
		tooLarge bool
	}{
		{name: "empty", input: "", limit: 10, want: ""},
		{name: "empty with zero limit", input: "", limit: 0, want: ""},
		{name: "below limit", input: "hello", limit: 10, want: "hello"},
		{name: "at limit", input: "hello", limit: 5, want: "hello"},
		{name: "one over limit", input: "hello!", limit: 5, want: "hello", tooLarge: true},
		{name: "far over limit", input: strings.Repeat("a", 100_000), limit: 10, want: "aaaaaaaaaa", tooLarge: true},
		{name: "zero limit", input: "a", limit: 0, want: "", tooLarge: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := &countingReader{r: strings.NewReader(tt.input)}
			got, err := ReadAll(cr, tt.limit)
			if tt.tooLarge {
				require.ErrorIs(t, err, ErrTooLarge)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, string(got))
			assert.LessOrEqual(t, cr.n, tt.limit+1)
		})
	}
}

func TestReadAllPropagatesErrors(t *testing.T) {
	errRead := errors.New("read failed")
	got, err := ReadAll(io.MultiReader(strings.NewReader("ab"), iotest.ErrReader(errRead)), 10)
	require.ErrorIs(t, err, errRead)
	assert.Equal(t, "ab", string(got))
}

func TestLimitReader(t *testing.T) {
	tests := []struct {
		name     string
		reader   func(io.Reader) io.Reader
		input    string
		limit    int64
		want     string
		tooLarge bool
	}{
		{name: "below limit", reader: identity, input: "abc", limit: 4, want: "abc"},
		{name: "at limit", reader: identity, input: "abcd", limit: 4, want: "abcd"},
		{name: "over limit", reader: identity, input: "abcde", limit: 4, want: "abcd", tooLarge: true},
		{name: "over limit one byte reads", reader: iotest.OneByteReader, input: "abcde", limit: 4, want: "abcd", tooLarge: true},
		{name: "at limit one byte reads", reader: iotest.OneByteReader, input: "abcd", limit: 4, want: "abcd"},
		{name: "negative limit", reader: identity, input: "", limit: -1, want: "", tooLarge: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lr := LimitReader(tt.reader(strings.NewReader(tt.input)), tt.limit)
			got, err := io.ReadAll(lr)
			if tt.tooLarge {
				require.ErrorIs(t, err, ErrTooLarge)
				n, readErr := lr.Read(make([]byte, 1))
				assert.Zero(t, n)
				require.ErrorIs(t, readErr, ErrTooLarge)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, string(got))
		})
	}
}

func identity(r io.Reader) io.Reader { return r }

type lineResult struct {
	line     string
	tooLarge bool
	eof      bool
}

func TestReadLine(t *testing.T) {
	// Minimum size for bufio.NewReaderSize.
	const bufSize = 16
	long := strings.Repeat("x", 3*bufSize)
	tests := []struct {
		name  string
		input string
		limit int
		want  []lineResult
	}{
		{
			name:  "lines within limit",
			input: "a\nbb\n",
			limit: 3,
			want:  []lineResult{{line: "a\n"}, {line: "bb\n"}, {eof: true}},
		},
		{
			name:  "line at limit including delimiter",
			input: "abc\n",
			limit: 4,
			want:  []lineResult{{line: "abc\n"}, {eof: true}},
		},
		{
			name:  "line one byte over limit is discarded",
			input: "abcd\nok\n",
			limit: 4,
			want:  []lineResult{{tooLarge: true}, {line: "ok\n"}, {eof: true}},
		},
		{
			name:  "line longer than buffer within limit",
			input: long + "\nok\n",
			limit: 1000,
			want:  []lineResult{{line: long + "\n"}, {line: "ok\n"}, {eof: true}},
		},
		{
			name:  "line longer than buffer and limit is discarded",
			input: long + "\nok\n",
			limit: bufSize + 1,
			want:  []lineResult{{tooLarge: true}, {line: "ok\n"}, {eof: true}},
		},
		{
			name:  "unterminated final line within limit",
			input: "a\nbc",
			limit: 10,
			want:  []lineResult{{line: "a\n"}, {line: "bc", eof: true}},
		},
		{
			name:  "unterminated line over limit",
			input: long,
			limit: 10,
			want:  []lineResult{{tooLarge: true, eof: true}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			br := bufio.NewReaderSize(strings.NewReader(tt.input), bufSize)
			for i, want := range tt.want {
				got, err := ReadLine(br, tt.limit)
				assert.Equal(t, want.tooLarge, errors.Is(err, ErrTooLarge), "call %d: %v", i, err)
				assert.Equal(t, want.eof, errors.Is(err, io.EOF), "call %d: %v", i, err)
				if !want.tooLarge && !want.eof {
					require.NoError(t, err, "call %d", i)
				}
				if want.tooLarge {
					assert.Nil(t, got, "call %d", i)
				} else {
					assert.Equal(t, want.line, string(got), "call %d", i)
				}
				assert.LessOrEqual(t, len(got), tt.limit, "call %d", i)
			}
		})
	}
}

func TestReadLineReturnsCopy(t *testing.T) {
	br := bufio.NewReaderSize(bytes.NewBufferString("first\nsecond\n"), 16)
	first, err := ReadLine(br, 100)
	require.NoError(t, err)
	_, err = ReadLine(br, 100)
	require.NoError(t, err)
	assert.Equal(t, "first\n", string(first))
}
