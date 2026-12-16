// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package xcompression

import (
	"io"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInvalidPoolEntries(t *testing.T) {
	invalid := func() any { return struct{}{} }
	reader := &compressReaderPool[ResettableReader]{
		readers: sync.Pool{New: invalid},
		buffers: sync.Pool{New: invalid},
	}
	writer := &compressWriterPool[ResettableWriter]{
		writers: sync.Pool{New: invalid},
		buffers: sync.Pool{New: invalid},
	}

	_, err := reader.Decompress(io.Discard, nil)
	require.ErrorContains(t, err, "reader readers pool")
	_, err = reader.DecompressBytes(io.Discard, nil)
	require.ErrorContains(t, err, "reader buffers pool")
	require.ErrorContains(t, reader.LeaseReader(nil), "reader readers pool")

	_, err = writer.Compress(io.Discard, nil)
	require.ErrorContains(t, err, "writer writers pool")
	_, err = writer.CompressBytes(io.Discard, nil)
	require.ErrorContains(t, err, "writer buffers pool")
	require.ErrorContains(t, writer.LeaseWriter(nil), "writer writers pool")
}
