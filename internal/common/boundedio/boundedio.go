// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package boundedio provides size-limited replacements for [io.ReadAll],
// [bufio.Reader.ReadBytes] and unbounded readers.
package boundedio // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"

import (
	"bufio"
	"errors"
	"io"
)

// ErrTooLarge is returned when an input exceeds the limit. Check for it with [errors.Is].
var ErrTooLarge = errors.New("input exceeds size limit")

// ReadAll is like [io.ReadAll], but past limit bytes it returns the first limit
// bytes and [ErrTooLarge].
func ReadAll(r io.Reader, limit int64) ([]byte, error) {
	return io.ReadAll(LimitReader(r, limit)) //nolint:forbidigo // bounded by LimitReader
}

// LimitReader returns a reader that returns [ErrTooLarge], not [io.EOF], once r
// yields more than limit bytes. A negative limit always errors.
func LimitReader(r io.Reader, limit int64) io.Reader {
	return &limitedReader{r: r, remaining: limit}
}

type limitedReader struct {
	r io.Reader
	// remaining is negative once the limit is exceeded.
	remaining int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.remaining < 0 {
		return 0, ErrTooLarge
	}
	if len(p) == 0 {
		return 0, nil
	}
	// One extra byte tells exactly limit bytes apart from more.
	if int64(len(p)) > l.remaining+1 {
		p = p[:l.remaining+1]
	}
	n, err := l.r.Read(p)
	if int64(n) > l.remaining {
		n = int(l.remaining)
		l.remaining = -1
		return n, ErrTooLarge
	}
	l.remaining -= int64(n)
	return n, err
}

// ReadLine is like [bufio.Reader.ReadBytes] with '\n', but returns
// [ErrTooLarge] for a line over limit bytes and skips the rest of it so the
// next call continues. The error may be joined with the read error that
// stopped the skip.
func ReadLine(br *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(line)+len(frag) > limit {
			return nil, discardLine(br, err)
		}
		line = append(line, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// discardLine skips the rest of the line; err is from the
// [bufio.Reader.ReadSlice] call that exceeded the limit.
func discardLine(br *bufio.Reader, err error) error {
	for errors.Is(err, bufio.ErrBufferFull) {
		_, err = br.ReadSlice('\n')
	}
	if err != nil {
		return errors.Join(ErrTooLarge, err)
	}
	return ErrTooLarge
}
