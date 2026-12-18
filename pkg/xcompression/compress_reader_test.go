// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package xcompression

import (
	"bytes"
	"io"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/klauspost/compress/gzip"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configcompression"
)

func TestDecompressReader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name configcompression.Type
	}{
		{name: "none"},
		{name: configcompression.TypeGzip},
		{name: configcompression.TypeZlib},
		{name: configcompression.TypeDeflate},
		{name: configcompression.TypeLz4},
		{name: configcompression.TypeSnappy},
		{name: configcompression.TypeZstd},
	}

	writerFactory := NewWriterFactory()
	readerFactory := NewReaderFactory()

	expect := []byte("The quick brown fox jumped over the rabbit proof fence!")
	for _, test := range tests {
		t.Run(string(test.name), func(t *testing.T) {
			t.Parallel()
			params := configcompression.CompressionParams{}

			writer, err := writerFactory.NewWriter(test.name, params)
			require.NoError(t, err)
			reader, err := readerFactory.NewReader(test.name, params)
			require.NoError(t, err)

			var compressed bytes.Buffer
			written, err := writer.CompressBytes(&compressed, expect)
			require.NoError(t, err)
			assert.Equal(t, int64(len(expect)), written)

			var fromBytes bytes.Buffer
			read, err := reader.DecompressBytes(&fromBytes, compressed.Bytes())
			require.NoError(t, err)
			assert.Equal(t, int64(len(expect)), read)
			assert.Equal(t, expect, fromBytes.Bytes())

			var fromReader bytes.Buffer
			read, err = reader.Decompress(&fromReader, bytes.NewReader(compressed.Bytes()))
			require.NoError(t, err)
			assert.Equal(t, int64(len(expect)), read)
			assert.Equal(t, expect, fromReader.Bytes())
		})
	}
}

func TestDecompressBytesClearsPooledInput(t *testing.T) {
	t.Parallel()

	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write(bytes.Repeat([]byte("payload"), 32*1024))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	pool := newCompressReaderPool(func() *gzip.Reader { return new(gzip.Reader) })
	// Capture the reader supplied to this call. A later Get may allocate a different reader.
	var input *bytes.Reader
	pool.buffers.New = func() any {
		input = new(bytes.Reader)
		return input
	}

	_, err = pool.DecompressBytes(io.Discard, compressed.Bytes())
	require.NoError(t, err)
	require.NotNil(t, input)
	require.Zero(t, input.Size(), "the pooled reader still references the compressed payload")
}

func TestZstdLeaseCloseReleasesInput(t *testing.T) {
	t.Parallel()

	params := configcompression.CompressionParams{}
	writer, err := NewWriterFactory().NewWriter(configcompression.TypeZstd, params)
	require.NoError(t, err)
	payload := []byte("zstd payload")
	var compressed bytes.Buffer
	_, err = writer.CompressBytes(&compressed, payload)
	require.NoError(t, err)

	leaser, err := NewReaderFactory().NewReadLeaser(configcompression.TypeZstd, params)
	require.NoError(t, err)
	require.NoError(t, leaser.LeaseReader(func(reader ResettableReader) error {
		// Hide the buffer methods so the decoder uses its streaming path.
		src := &struct{ io.Reader }{bytes.NewReader(compressed.Bytes())}
		previous := weak.Make(src)
		require.NoError(t, reader.Reset(src))
		_, err := io.ReadFull(reader, make([]byte, 1))
		require.NoError(t, err)
		require.NoError(t, reader.Close())

		require.Eventually(t, func() bool {
			runtime.GC()
			return previous.Value() == nil
		}, time.Second, 10*time.Millisecond)
		require.NoError(t, reader.Reset(bytes.NewReader(compressed.Bytes())))
		defer func() { require.NoError(t, reader.Close()) }()
		got, err := io.ReadAll(reader)
		require.NoError(t, err)
		require.Equal(t, payload, got)
		return nil
	}))
}

func TestLeaseReaders(t *testing.T) {
	t.Parallel()

	f := NewReaderFactory()

	for _, tc := range []struct {
		name   string
		typ    configcompression.Type
		errVal string
	}{
		{
			name: "default",
			typ:  "",
		},
		{
			name: "none",
			typ:  "none",
		},
		{
			name: "gzip",
			typ:  configcompression.TypeGzip,
		},
		{
			name: "zlib",
			typ:  configcompression.TypeZlib,
		},
		{
			name: "deflate",
			typ:  configcompression.TypeDeflate,
		},
		{
			name: "lz4",
			typ:  configcompression.TypeLz4,
		},
		{
			name: "snappy",
			typ:  configcompression.TypeSnappy,
		},
		{
			name: "zstd",
			typ:  configcompression.TypeZstd,
		},
		{
			name:   "unsupported",
			typ:    "unsupported",
			errVal: `no configured compression writer for "unsupported"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl, err := f.NewReadLeaser(tc.typ, configcompression.CompressionParams{
				Level: configcompression.DefaultCompressionLevel,
			})
			if tc.errVal != "" {
				assert.EqualError(t, err, tc.errVal, "Must match the expected error value")
				return
			}
			err = rl.LeaseReader(func(r ResettableReader) error {
				assert.NotNil(t, r, "Must have a valid value provided")
				return nil
			})
			assert.NoError(t, err, "Must not return an error when checking lease is valid")
		})
	}
}
