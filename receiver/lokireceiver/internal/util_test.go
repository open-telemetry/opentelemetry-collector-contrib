// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"runtime"
	"testing"

	"github.com/golang/snappy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dummyProto struct {
	Value string
}

func (d *dummyProto) Reset()         { *d = dummyProto{} }
func (d *dummyProto) String() string { return d.Value }
func (*dummyProto) ProtoMessage()    {}
func (d *dummyProto) Unmarshal(b []byte) error {
	if string(b) == "fail" {
		return errors.New("unmarshal error")
	}
	d.Value = string(b)
	return nil
}

type bareProto struct {
	Value string
}

func (b *bareProto) Reset()         { *b = bareProto{} }
func (b *bareProto) String() string { return b.Value }
func (*bareProto) ProtoMessage()    {}

type bufReader struct{ *bytes.Buffer }

func (b *bufReader) BytesBuffer() *bytes.Buffer { return b.Buffer }

type errorReader struct{}

func (*errorReader) Read(_ []byte) (int, error) { return 0, errors.New("read error") }

func TestParseProtoReader_Success(t *testing.T) {
	msg := &dummyProto{}
	data := []byte("hello")
	compressed := snappy.Encode(nil, data)
	err := parseProtoReader(bytes.NewReader(compressed), int64(len(compressed)), 100, msg)

	require.NoError(t, err, "unexpected error while parsing proto reader")
	require.Equal(t, "hello", msg.Value, "unexpected value in parsed proto message")
}

func TestParseProtoReader_DecompressError(t *testing.T) {
	msg := &dummyProto{}
	data := []byte("not-snappy")
	// Not snappy data
	err := parseProtoReader(bytes.NewReader(data), 10, 100, msg)
	require.Error(t, err, "expected error from decompress, got nil")
}

func TestParseProtoReader_UnmarshalError(t *testing.T) {
	msg := &dummyProto{}
	data := []byte("fail")
	compressed := snappy.Encode(nil, data)
	err := parseProtoReader(bytes.NewReader(compressed), int64(len(compressed)), 100, msg)
	require.Error(t, err, "expected error from Unmarshal, got nil")
}

func TestParseProtoReader_UsesProtoNewBuffer(t *testing.T) {
	msg := &bareProto{}
	data := snappy.Encode(nil, []byte("not-a-real-proto"))

	require.Panics(t, func() {
		_ = parseProtoReader(bytes.NewReader(data), int64(len(data)), 100, msg)
	}, "expected panic from proto.NewBuffer.Unmarshal")
}

func TestDecompressRequest_SizeChecks(t *testing.T) {
	data := snappy.Encode(nil, []byte("abc"))
	_, err := decompressRequest(bytes.NewReader(data), 200, 100)
	require.Error(t, err, "expected error for expectedSize > maxSize")
}

func TestDecompressRequest_BufferPath(t *testing.T) {
	data := snappy.Encode(nil, []byte("abc"))
	br := &bufReader{bytes.NewBuffer(data)}
	body, err := decompressRequest(br, int64(len(data)), 100)

	require.NoError(t, err, "unexpected error during decompression: %v", err)
	require.Equal(t, "abc", string(body), "expected decompressed content to be 'abc', got %q", string(body))
}

func TestDecompressFromReader_Error(t *testing.T) {
	r := errorReader{}
	_, err := decompressFromReader(&r, 0, 100)
	require.Error(t, err, "expected error from reader, got nil")
}

func TestDecompressFromBuffer_SizeError(t *testing.T) {
	buf := bytes.NewBuffer(make([]byte, 101))
	_, err := decompressFromBuffer(buf, 100)
	require.Error(t, err, "expected error for buffer > maxSize")
}

func TestDecompressFromBuffer_DecodedLenExceedsMaxSize(t *testing.T) {
	t.Run("varint header claiming 2GiB rejected without large allocation", func(t *testing.T) {
		payload := make([]byte, binary.MaxVarintLen64)
		n := binary.PutUvarint(payload, math.MaxInt32)
		payload = payload[:n]

		var err error
		allocated := measureAllocatedBytes(func() {
			_, err = decompressFromBuffer(bytes.NewBuffer(payload), 1024)
		})

		require.ErrorContains(t, err, "received message larger than max (2147483647 vs 1024)")
		assert.Less(t, allocated, uint64(4*1024*1024), "must not allocate the declared snappy decoded length")
	})

	t.Run("snappy amplification exceeding maxSize", func(t *testing.T) {
		compressed := snappy.Encode(nil, make([]byte, 8*1024))
		require.Less(t, len(compressed), 1024)

		_, err := decompressFromBuffer(bytes.NewBuffer(compressed), 1024)
		require.ErrorContains(t, err, "received message larger than max (8192 vs 1024)")
	})

	t.Run("decoded length equal to maxSize succeeds", func(t *testing.T) {
		plain := bytes.Repeat([]byte("a"), 128)
		compressed := snappy.Encode(nil, plain)

		body, err := decompressFromBuffer(bytes.NewBuffer(compressed), int64(len(plain)))
		require.NoError(t, err)
		assert.Equal(t, plain, body)
	})

	t.Run("decoded length one byte over maxSize fails", func(t *testing.T) {
		plain := bytes.Repeat([]byte("a"), 129)
		compressed := snappy.Encode(nil, plain)

		_, err := decompressFromBuffer(bytes.NewBuffer(compressed), 128)
		require.ErrorContains(t, err, "received message larger than max (129 vs 128)")
	})
}

func TestDecompressFromReader_SpoofedContentLength(t *testing.T) {
	smallCompressed := snappy.Encode(nil, []byte("small"))

	t.Run("expectedSize exceeding maxSize rejected upfront without reading", func(t *testing.T) {
		var err error
		allocated := measureAllocatedBytes(func() {
			_, err = decompressRequest(bytes.NewReader(smallCompressed), math.MaxInt32, DefaultMaxRequestBodySize)
		})

		require.ErrorContains(t, err, "received message larger than max")
		assert.Less(t, allocated, uint64(1*1024*1024))
	})

	t.Run("large spoofed expectedSize within maxSize does not preallocate full size", func(t *testing.T) {
		var body []byte
		var err error
		allocated := measureAllocatedBytes(func() {
			body, err = decompressFromReader(bytes.NewReader(smallCompressed), DefaultMaxRequestBodySize, DefaultMaxRequestBodySize)
		})

		require.NoError(t, err)
		assert.Equal(t, []byte("small"), body)
		assert.Less(t, allocated, uint64(2*1024*1024), "must not preallocate full Content-Length buffer")
	})

	t.Run("unknown Content-Length (-1) enforces compressed and decoded limits", func(t *testing.T) {
		body, err := decompressRequest(bytes.NewReader(smallCompressed), -1, 100)
		require.NoError(t, err)
		assert.Equal(t, []byte("small"), body)

		_, err = decompressRequest(bytes.NewReader(make([]byte, 101)), -1, 100)
		require.ErrorContains(t, err, "received message larger than max (101 vs 100)")

		bomb := snappy.Encode(nil, make([]byte, 8*1024))
		_, err = decompressRequest(bytes.NewReader(bomb), -1, 1024)
		require.ErrorContains(t, err, "received message larger than max (8192 vs 1024)")
	})
}

func measureAllocatedBytes(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestTryBufferFromReader(t *testing.T) {
	br := &bufReader{bytes.NewBufferString("abc")}
	buf, ok := tryBufferFromReader(br)

	require.True(t, ok, "expected to extract buffer from reader of type *bufReader")
	require.Equal(t, "abc", buf.String(), "expected buffer to contain 'abc', got %q", buf.String())
	// Negative case
	_, ok = tryBufferFromReader(bytes.NewBufferString("abc"))
	require.False(t, ok, "expected false for non-*bufReader type")
}
