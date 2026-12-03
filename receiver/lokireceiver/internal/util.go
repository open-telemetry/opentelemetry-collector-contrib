// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/lokireceiver/internal"

import (
	"bytes"
	"fmt"
	"io"
	"math"

	"github.com/gogo/protobuf/proto"
	"github.com/golang/snappy"
)

const (
	messageSizeLargerErrFmt = "received message larger than max (%d vs %d)"

	// maxInitialBufferSize caps upfront buffer preallocation derived from
	// Content-Length so a spoofed header cannot trigger a large allocation
	// before body bytes arrive.
	maxInitialBufferSize = 64 * 1024
)

type maxSizeReader struct {
	r         io.Reader
	remaining int64
	maxSize   int64
}

func newMaxSizeReader(r io.Reader, maxSize int64) *maxSizeReader {
	return &maxSizeReader{
		r:         r,
		remaining: maxSize,
		maxSize:   maxSize,
	}
}

func (m *maxSizeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if m.remaining <= 0 {
		var buf [1]byte
		n, err := m.r.Read(buf[:])
		if n > 0 {
			if m.maxSize < math.MaxInt64 {
				return 0, fmt.Errorf(messageSizeLargerErrFmt, m.maxSize+1, m.maxSize)
			}
			return 0, fmt.Errorf(messageSizeLargerErrFmt, m.maxSize, m.maxSize)
		}
		return 0, err
	}
	if int64(len(p)) > m.remaining {
		p = p[:m.remaining]
	}
	n, err := m.r.Read(p)
	m.remaining -= int64(n)
	return n, err
}

// parseProtoReader parses a compressed proto from an io.Reader.
func parseProtoReader(reader io.Reader, expectedSize, maxSize int64, req proto.Message) error {
	body, err := decompressRequest(reader, expectedSize, maxSize)
	if err != nil {
		return err
	}

	// We re-implement proto.Unmarshal here as it calls XXX_Unmarshal first,
	// which we can't override without upsetting golint.
	req.Reset()
	if u, ok := req.(proto.Unmarshaler); ok {
		err = u.Unmarshal(body)
	} else {
		err = proto.NewBuffer(body).Unmarshal(req)
	}
	if err != nil {
		return err
	}

	return nil
}

func decompressRequest(reader io.Reader, expectedSize, maxSize int64) (body []byte, err error) {
	defer func() {
		if err != nil && int64(len(body)) > maxSize {
			err = fmt.Errorf(messageSizeLargerErrFmt, len(body), maxSize)
		}
	}()
	if expectedSize > maxSize {
		return nil, fmt.Errorf(messageSizeLargerErrFmt, expectedSize, maxSize)
	}
	buffer, ok := tryBufferFromReader(reader)
	if ok {
		body, err = decompressFromBuffer(buffer, maxSize)
		return body, err
	}
	body, err = decompressFromReader(reader, expectedSize, maxSize)
	return body, err
}

func decompressFromReader(reader io.Reader, expectedSize, maxSize int64) ([]byte, error) {
	var buf bytes.Buffer
	if expectedSize > 0 {
		initialSize := int(min(expectedSize, maxInitialBufferSize))
		buf.Grow(initialSize + bytes.MinRead) // extra space guarantees no reallocation for small payloads
	}
	// Read from LimitReader with limit max+1. So if the underlying
	// reader is over limit, the result will be bigger than max.
	limit := maxSize
	if limit < math.MaxInt64 {
		limit++
	}
	reader = io.LimitReader(reader, limit)
	if _, err := buf.ReadFrom(reader); err != nil {
		return nil, err
	}
	return decompressFromBuffer(&buf, maxSize)
}

func decompressFromBuffer(buffer *bytes.Buffer, maxSize int64) ([]byte, error) {
	if int64(len(buffer.Bytes())) > maxSize {
		return nil, fmt.Errorf(messageSizeLargerErrFmt, len(buffer.Bytes()), maxSize)
	}
	size, err := snappy.DecodedLen(buffer.Bytes())
	if err != nil {
		return nil, err
	}
	if int64(size) > maxSize {
		return nil, fmt.Errorf(messageSizeLargerErrFmt, size, maxSize)
	}
	body, err := snappy.Decode(nil, buffer.Bytes())
	if err != nil {
		return nil, err
	}
	return body, nil
}

// tryBufferFromReader attempts to cast the reader to a `*bytes.Buffer` this is possible when using httpgrpc.
// If it fails it will return nil and false.
func tryBufferFromReader(reader io.Reader) (*bytes.Buffer, bool) {
	if bufReader, ok := reader.(interface {
		BytesBuffer() *bytes.Buffer
	}); ok && bufReader != nil {
		return bufReader.BytesBuffer(), true
	}
	return nil, false
}
