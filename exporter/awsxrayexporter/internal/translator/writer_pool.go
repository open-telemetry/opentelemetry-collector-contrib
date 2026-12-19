// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package translator // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsxrayexporter/internal/translator"

import (
	"bytes"
	"encoding/json"
	"sync"
)

const (
	maxBufSize = 65536
)

type writer struct {
	buffer  *bytes.Buffer
	encoder *json.Encoder
}

type writerPool struct {
	pool *sync.Pool
	size int
}

func newWriterPool(size int) *writerPool {
	pool := &sync.Pool{
		New: func() any { return newWriter(size) },
	}
	return &writerPool{pool: pool, size: size}
}

func newWriter(size int) *writer {
	buffer := bytes.NewBuffer(make([]byte, 0, size))
	return &writer{
		buffer:  buffer,
		encoder: json.NewEncoder(buffer),
	}
}

func (w *writer) Reset() {
	w.buffer.Reset()
}

func (w *writer) Encode(v any) error {
	return w.encoder.Encode(v)
}

func (w *writer) String() string {
	return w.buffer.String()
}

func (writerPool *writerPool) borrow() *writer {
	if w, ok := writerPool.pool.Get().(*writer); ok {
		return w
	}
	return newWriter(writerPool.size)
}

func (writerPool *writerPool) release(w *writer) {
	if w.buffer.Cap() < maxBufSize {
		w.buffer.Reset()
		writerPool.pool.Put(w)
	}
}
