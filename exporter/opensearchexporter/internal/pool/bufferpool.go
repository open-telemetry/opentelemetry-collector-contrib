// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Inspired from : "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/pool/bufferpool.go"

package pool // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/opensearchexporter/internal/pool"

import (
	"bytes"
	"io"
	"sync"
)

type BufferPool struct {
	pool *sync.Pool
}

func NewBufferPool() *BufferPool {
	return &BufferPool{pool: &sync.Pool{New: func() any { return &bytes.Buffer{} }}}
}

func (w *BufferPool) NewPooledBuffer() PooledBuffer {
	buf, ok := w.pool.Get().(*bytes.Buffer)
	if !ok {
		buf = &bytes.Buffer{}
	}
	return PooledBuffer{
		Buffer: buf,
		pool:   w.pool,
	}
}

type PooledBuffer struct {
	Buffer *bytes.Buffer
	pool   *sync.Pool
}

func (p PooledBuffer) Recycle() {
	p.Buffer.Reset()
	p.pool.Put(p.Buffer)
}

func (p PooledBuffer) WriteTo(w io.Writer) (n int64, err error) {
	defer p.Recycle()
	return p.Buffer.WriteTo(w)
}
