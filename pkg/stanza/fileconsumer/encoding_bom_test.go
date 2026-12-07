// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileconsumer

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

// TestFirstLineBOMStripped covers a byte order mark at the beginning of a file.
// The mark is metadata, so the first emitted line must not carry a leading U+FEFF,
// while raw encodings keep returning the file bytes unchanged and a U+FEFF that
// appears after offset 0 is left alone.
func TestFirstLineBOMStripped(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		contents []byte
		encoding string
		expected [][]byte
	}{
		{
			"UTF8BOM",
			append([]byte{0xef, 0xbb, 0xbf}, []byte("foo\n")...),
			"utf8",
			[][]byte{[]byte("foo")},
		},
		{
			"UTF8BOMOnlyFirstLineStripped",
			append([]byte{0xef, 0xbb, 0xbf}, []byte("foo\n\ufeffbar\n")...),
			"utf8",
			[][]byte{[]byte("foo"), []byte("\ufeffbar")},
		},
		{
			"UTF8BOMRawPreserved",
			append([]byte{0xef, 0xbb, 0xbf}, []byte("foo\n")...),
			"utf8-raw",
			[][]byte{{0xef, 0xbb, 0xbf, 'f', 'o', 'o'}},
		},
		{
			"NopBOMRawPreserved",
			append([]byte{0xef, 0xbb, 0xbf}, []byte("foo\n")...),
			"nop",
			[][]byte{{0xef, 0xbb, 0xbf, 'f', 'o', 'o', '\n'}},
		},
		{
			"UTF16LEBOM",
			[]byte{0xff, 0xfe, 'f', 0, 'o', 0, 'o', 0, '\n', 0},
			"utf-16le",
			[][]byte{[]byte("foo")},
		},
		{
			"UTF16BOM",
			[]byte{0xff, 0xfe, 'f', 0, 'o', 0, 'o', 0, '\n', 0},
			"utf-16",
			[][]byte{[]byte("foo")},
		},
		{
			"UTF16BEBOM",
			[]byte{0xfe, 0xff, 0, 'f', 0, 'o', 0, 'o', 0, '\n'},
			"utf-16be",
			[][]byte{[]byte("foo")},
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
