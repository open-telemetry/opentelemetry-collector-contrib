// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package journald // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/input/journald"

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

// maxExportFieldSize is a sanity limit for a single binary field, so that a
// corrupted size prefix cannot make the receiver try to read an absurd amount
// of data. It is not meant to be a user facing limit.
const maxExportFieldSize = 1 << 62

// readExportEntry reads one entry written by `journalctl --output=export`, see
// https://systemd.io/JOURNAL_EXPORT_FORMATS/, and returns its fields in the
// same shape as the entries read from `journalctl --output=json`:
//   - a field that is valid UTF-8 is a string,
//   - a field that is not valid UTF-8 is a []any of float64 byte values,
//   - a field that appears more than once is a []any with one item per value.
//
// io.EOF is returned only if the stream ended before any data of a new entry
// was read. A stream that ends in the middle of an entry results in
// io.ErrUnexpectedEOF.
func readExportEntry(r *bufio.Reader) (map[string]any, error) {
	values := map[string][]any{}
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && len(line) == 0 && len(values) == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("read journal export field: %w", unexpectedEOF(err))
		}
		line = line[:len(line)-1]

		if len(line) == 0 {
			if len(values) == 0 {
				// Extra separators between entries carry no data.
				continue
			}
			return collapseExportValues(values), nil
		}

		var name string
		var value []byte
		if i := bytes.IndexByte(line, '='); i >= 0 {
			// Text form: NAME=value
			name, value = string(line[:i]), line[i+1:]
		} else {
			// Binary form: NAME, newline, 64 bit little endian size, data, newline.
			name = string(line)
			value, err = readExportBinaryValue(r, name)
			if err != nil {
				return nil, err
			}
		}
		if name == "" {
			return nil, errors.New("journal export field with an empty name")
		}
		values[name] = append(values[name], convertExportValue(value))
	}
}

func readExportBinaryValue(r *bufio.Reader, name string) ([]byte, error) {
	var size uint64
	if err := binary.Read(r, binary.LittleEndian, &size); err != nil {
		return nil, fmt.Errorf("read size of journal export field %q: %w", name, unexpectedEOF(err))
	}
	if size > maxExportFieldSize {
		return nil, fmt.Errorf("journal export field %q has an invalid size: %d", name, size)
	}

	// CopyN grows the buffer as data arrives instead of allocating size bytes
	// up front, so a wrong size cannot cause a huge allocation.
	var buf bytes.Buffer
	if _, err := io.CopyN(&buf, r, int64(size)); err != nil {
		return nil, fmt.Errorf("read value of journal export field %q: %w", name, unexpectedEOF(err))
	}
	if b, err := r.ReadByte(); err != nil || b != '\n' {
		return nil, fmt.Errorf("journal export field %q is not terminated by a new line", name)
	}
	return buf.Bytes(), nil
}

func unexpectedEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// convertExportValue mimics how journalctl represents a field in its JSON output.
func convertExportValue(v []byte) any {
	if utf8.Valid(v) {
		return string(v)
	}
	arr := make([]any, len(v))
	for i, b := range v {
		arr[i] = float64(b)
	}
	return arr
}

// collapseExportValues returns a field seen once as its value and a field seen
// several times as a slice of its values, like the JSON output does.
func collapseExportValues(values map[string][]any) map[string]any {
	fields := make(map[string]any, len(values))
	for name, vs := range values {
		if len(vs) == 1 {
			fields[name] = vs[0]
		} else {
			fields[name] = vs
		}
	}
	return fields
}
