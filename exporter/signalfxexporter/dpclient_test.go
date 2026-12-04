// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package signalfxexporter

import (
	"bytes"
	"compress/gzip"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression"
)

func newTestGzipWriter(tb testing.TB) xcompression.Writer {
	writer, err := newGzipWriter()
	require.NoError(tb, err)
	return writer
}

func TestGetReader(t *testing.T) {
	client := &sfxClientBase{writer: newTestGzipWriter(t)}

	small := bytes.Repeat([]byte("a"), 1500)
	reader, compressed, err := client.getReader(small)
	require.NoError(t, err)
	assert.False(t, compressed)
	body, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, small, body)

	// Two rounds so the second one runs on a reused writer.
	for _, payload := range [][]byte{
		bytes.Repeat([]byte("signalfx datapoint "), 100),
		bytes.Repeat([]byte("another signalfx datapoint "), 500),
	} {
		reader, compressed, err = client.getReader(payload)
		require.NoError(t, err)
		assert.True(t, compressed)
		body, err = io.ReadAll(reader)
		require.NoError(t, err)
		assert.Less(t, len(body), len(payload))

		gzipReader, err := gzip.NewReader(bytes.NewReader(body))
		require.NoError(t, err)
		decompressed, err := io.ReadAll(gzipReader)
		require.NoError(t, err)
		assert.Equal(t, payload, decompressed)
	}
}
