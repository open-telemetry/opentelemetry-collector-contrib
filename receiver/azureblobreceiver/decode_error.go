// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"context"
	"errors"
	"io"
)

type blobDecodeError struct {
	err error
}

func (e *blobDecodeError) Error() string { return e.err.Error() }

func (e *blobDecodeError) Unwrap() error { return e.err }

// Track download failures separately: a decoder can wrap or replace an I/O error.
type downloadReader struct {
	io.Reader
	err error
}

func (r *downloadReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

func (r *downloadReader) decodingError(ctx context.Context, err error) error {
	if r.err != nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &blobDecodeError{err: err}
}
