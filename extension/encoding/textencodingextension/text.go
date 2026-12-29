// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package textencodingextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/textencodingextension"

import (
	"bufio"
	"bytes"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	txt "golang.org/x/text/encoding"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/textutils"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xstreamencoding"
)

type textLogCodec struct {
	decoder               *txt.Decoder
	marshalingSeparator   string
	unmarshalingSeparator *regexp.Regexp
	unmarshalingRegex     *regexp.Regexp
	fieldSeparator        string
	keyValueSeparator     string
}

func (r *textLogCodec) UnmarshalLogs(buf []byte) (plog.Logs, error) {
	// Decode as a stream but flush all at once using flush options
	decoder, err := r.NewLogsDecoder(bytes.NewReader(buf), encoding.WithOffset(0), encoding.WithFlushBytes(0), encoding.WithFlushItems(0))
	if err != nil {
		return plog.Logs{}, err
	}

	logs, err := decoder.DecodeLogs()
	if err != nil {
		return plog.Logs{}, err
	}

	return logs, nil
}

// NewLogsDecoder implements the encoding.LogsCodec interface. Tracks offset by bytes read from the stream.
func (r *textLogCodec) NewLogsDecoder(reader io.Reader, options ...encoding.DecoderOption) (encoding.LogsDecoder, error) {
	batchHelper := xstreamencoding.NewBatchHelper(options...)
	offsetTracker := batchHelper.Options().Offset

	// Discard non-zero offset from the reader before scanning for log records
	if offsetTracker > 0 {
		if _, err := io.CopyN(io.Discard, reader, offsetTracker); err != nil {
			return nil, err
		}
	}

	s := bufio.NewScanner(reader)

	const maxLogMessageSize = 10 * 1024 * 1024
	s.Buffer(make([]byte, 0, 64*1024), maxLogMessageSize+1)

	if r.unmarshalingSeparator != nil {
		s.Split(func(data []byte, atEOF bool) (advance int, token []byte, err error) {
			if atEOF && len(data) == 0 {
				return 0, nil, nil
			}
			if loc := r.unmarshalingSeparator.FindIndex(data); len(loc) > 0 && loc[0] >= 0 {
				offsetTracker += int64(loc[1])
				return loc[1], data[0:loc[0]], nil
			}
			if atEOF {
				offsetTracker += int64(len(data))
				return len(data), data, nil
			}
			return 0, nil, nil
		})
	} else {
		s.Split(func(data []byte, atEOF bool) (advance int, token []byte, err error) {
			if atEOF && len(data) == 0 {
				return 0, nil, nil
			}
			if atEOF {
				offsetTracker += int64(len(data))
				return len(data), data, nil
			}
			return 0, nil, nil // Request more data until EOF
		})
	}

	offsetF := func() int64 {
		return offsetTracker
	}

	decodeF := func() (plog.Logs, error) {
		p := plog.NewLogs()
		now := pcommon.NewTimestampFromTime(time.Now())

		for s.Scan() {
			l := p.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
			l.SetObservedTimestamp(now)

			b := s.Bytes()
			decoded, err := textutils.DecodeAsString(r.decoder, b)
			if err != nil {
				return p, err
			}
			r.populateLogBody(l.Body(), decoded)

			batchHelper.IncrementItems(1)
			batchHelper.IncrementBytes(int64(len(b)))

			if batchHelper.ShouldFlush() {
				batchHelper.Reset()
				return p, nil
			}
		}

		if err := s.Err(); err != nil {
			return p, err
		}

		// check for stream EOF which results in empty log batch
		if p.LogRecordCount() == 0 {
			return p, io.EOF
		}

		return p, nil
	}

	return xstreamencoding.NewLogsDecoderAdapter(decodeF, offsetF), nil
}

func (r *textLogCodec) MarshalLogs(ld plog.Logs) ([]byte, error) {
	var b []byte
	appendedLogRecord := false

	for i := 0; i < ld.ResourceLogs().Len(); i++ {
		rl := ld.ResourceLogs().At(i)
		for j := 0; j < rl.ScopeLogs().Len(); j++ {
			sl := rl.ScopeLogs().At(j)
			for k := 0; k < sl.LogRecords().Len(); k++ {
				lr := sl.LogRecords().At(k)
				if appendedLogRecord {
					b = append(b, []byte(r.marshalingSeparator)...)
				}
				b = append(b, []byte(r.formatLogBody(lr.Body()))...)
				appendedLogRecord = true
			}
		}
	}
	return b, nil
}

func (r *textLogCodec) populateLogBody(body pcommon.Value, decoded string) {
	if r.unmarshalingRegex != nil {
		if matches := r.unmarshalingRegex.FindStringSubmatch(decoded); matches != nil {
			m := body.SetEmptyMap()
			for i, name := range r.unmarshalingRegex.SubexpNames() {
				if name != "" && i < len(matches) {
					m.PutStr(name, matches[i])
				}
			}
			return
		}
	} else if r.fieldSeparator != "" && r.keyValueSeparator != "" {
		if fields := splitFieldsRespectingQuotes(decoded, r.fieldSeparator); len(fields) > 0 {
			m := body.SetEmptyMap()
			parsedAny := false
			for _, field := range fields {
				idx := indexOutsideQuotes(field, r.keyValueSeparator)
				if idx < 0 {
					continue
				}
				key := unquoteTrimmed(field[:idx])
				val := unquoteTrimmed(field[idx+len(r.keyValueSeparator):])
				if key != "" {
					m.PutStr(key, val)
					parsedAny = true
				}
			}
			if parsedAny {
				return
			}
		}
	}
	body.SetStr(decoded)
}

func (r *textLogCodec) formatLogBody(body pcommon.Value) string {
	if body.Type() == pcommon.ValueTypeMap && r.fieldSeparator != "" && r.keyValueSeparator != "" {
		m := body.Map()
		keys := make([]string, 0, m.Len())
		m.Range(func(k string, _ pcommon.Value) bool {
			keys = append(keys, k)
			return true
		})
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if v, ok := m.Get(k); ok {
				parts = append(parts, k+r.keyValueSeparator+" "+v.AsString())
			}
		}
		return strings.Join(parts, r.fieldSeparator+" ")
	}
	return body.AsString()
}

func splitFieldsRespectingQuotes(s, sep string) []string {
	var fields []string
	var quote byte
	escaped := false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && quote != 0 {
			escaped = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if strings.HasPrefix(s[i:], sep) {
			fields = append(fields, s[start:i])
			i += len(sep) - 1
			start = i + 1
		}
	}
	fields = append(fields, s[start:])
	return fields
}

func indexOutsideQuotes(s, sep string) int {
	var quote byte
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && quote != 0 {
			escaped = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if strings.HasPrefix(s[i:], sep) {
			return i
		}
	}
	return -1
}

func unquoteTrimmed(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}
