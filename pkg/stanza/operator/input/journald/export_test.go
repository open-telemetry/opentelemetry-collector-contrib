// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package journald

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exportBinaryField returns a field in the binary form of the export format.
func exportBinaryField(name string, data []byte) string {
	var size [8]byte
	binary.LittleEndian.PutUint64(size[:], uint64(len(data)))
	return name + "\n" + string(size[:]) + string(data) + "\n"
}

func readAllExportEntries(t *testing.T, in string) []map[string]any {
	t.Helper()
	r := bufio.NewReader(strings.NewReader(in))
	var entries []map[string]any
	for {
		fields, err := readExportEntry(r)
		if errors.Is(err, io.EOF) {
			return entries
		}
		require.NoError(t, err)
		entries = append(entries, fields)
	}
}

func TestReadExportEntry(t *testing.T) {
	testCases := []struct {
		name     string
		input    string
		expected []map[string]any
	}{
		{
			name:  "text fields and several entries",
			input: "__CURSOR=s=1;i=2\nMESSAGE=a=b\n\n__CURSOR=s=1;i=3\nMESSAGE=second\n\n",
			expected: []map[string]any{
				{"__CURSOR": "s=1;i=2", "MESSAGE": "a=b"},
				{"__CURSOR": "s=1;i=3", "MESSAGE": "second"},
			},
		},
		{
			name:     "extra blank lines between entries are ignored",
			input:    "\n\nA=1\n\n\n\nA=2\n\n",
			expected: []map[string]any{{"A": "1"}, {"A": "2"}},
		},
		{
			name:     "empty value",
			input:    "A=\nB=x\n\n",
			expected: []map[string]any{{"A": "", "B": "x"}},
		},
		{
			name:     "binary form of a UTF-8 value with new lines",
			input:    "A=1\n" + exportBinaryField("MESSAGE", []byte("line1\n\nline2")) + "\n",
			expected: []map[string]any{{"A": "1", "MESSAGE": "line1\n\nline2"}},
		},
		{
			name:     "value that is not UTF-8 is an array of bytes",
			input:    exportBinaryField("MESSAGE", []byte{0xff, 0x00, 0x41}) + "\n",
			expected: []map[string]any{{"MESSAGE": []any{float64(0xff), float64(0), float64(0x41)}}},
		},
		{
			name:     "repeated field is an array",
			input:    "K=1\nK=2\nM=x\n\n",
			expected: []map[string]any{{"K": []any{"1", "2"}, "M": "x"}},
		},
		{
			name:     "repeated field with a binary value keeps both values",
			input:    exportBinaryField("K", []byte{0xff}) + "K=2\n\n",
			expected: []map[string]any{{"K": []any{[]any{float64(0xff)}, "2"}}},
		},
		{
			name:     "no data",
			input:    "",
			expected: nil,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, readAllExportEntries(t, tt.input))
		})
	}
}

func TestReadExportEntryErrors(t *testing.T) {
	var hugeSize [8]byte
	binary.LittleEndian.PutUint64(hugeSize[:], 1<<63)
	var bigSize [8]byte
	binary.LittleEndian.PutUint64(bigSize[:], 1<<40)

	testCases := map[string]string{
		"entry without the closing blank line": "K=v\n",
		"field without a new line":             "K=v",
		"missing size":                         "B\n\x05\x00",
		"value shorter than its size":          "B\n\x05\x00\x00\x00\x00\x00\x00\x00ab",
		"missing new line after binary value":  exportBinaryField("B", []byte("ab"))[:len(exportBinaryField("B", []byte("ab")))-1],
		"wrong terminator after binary value":  "B\n\x02\x00\x00\x00\x00\x00\x00\x00abX\n",
		"size is too big":                      "B\n" + string(hugeSize[:]) + "data",
		"size is bigger than the data":         "B\n" + string(bigSize[:]) + "data",
		"empty field name":                     "=value\n\n",
	}

	for name, input := range testCases {
		t.Run(name, func(t *testing.T) {
			_, err := readExportEntry(bufio.NewReader(strings.NewReader(input)))
			require.Error(t, err)
			assert.NotErrorIs(t, err, io.EOF)
		})
	}
}
