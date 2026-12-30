// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package logparsingfuncs // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/transformprocessor/internal/logparsingfuncs"

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
)

// defaultELFMaxFields is the default cap on the number of field names a single
// #Fields directive may declare.
const defaultELFMaxFields = 1024

// maxELFFieldNameLength is the maximum length, in bytes, of a single field name
// in a #Fields directive. Each name becomes a key in every entry map, so a long
// name is repeated once per data line when the result is serialized.
const maxELFFieldNameLength = 256

type parseELFArguments struct {
	Target    ottl.StringGetter[*ottllog.TransformContext]
	MaxFields ottl.Optional[int64]
}

func NewParseELFFactory() ottl.Factory[*ottllog.TransformContext] {
	return ottl.NewFactory("ParseELF", &parseELFArguments{}, createParseELFFunction)
}

func createParseELFFunction(_ ottl.FunctionContext, oArgs ottl.Arguments) (ottl.ExprFunc[*ottllog.TransformContext], error) {
	args, ok := oArgs.(*parseELFArguments)
	if !ok {
		return nil, errors.New("parseELFFactory args must be of type *parseELFArguments")
	}
	maxFields := args.MaxFields.GetOr(defaultELFMaxFields)
	if maxFields < 1 {
		return nil, fmt.Errorf("invalid max_fields %d: must be greater than 0", maxFields)
	}
	return parseELF(args.Target, int(maxFields)), nil
}

func parseELF(target ottl.StringGetter[*ottllog.TransformContext], maxFields int) ottl.ExprFunc[*ottllog.TransformContext] {
	return func(ctx context.Context, tCtx *ottllog.TransformContext) (any, error) {
		source, err := target.Get(ctx, tCtx)
		if err != nil {
			return nil, err
		}
		if source == "" {
			return nil, errors.New("cannot parse empty ELF message")
		}
		return parseELFMessage(source, maxFields)
	}
}

// nextLine returns the next non-empty trimmed line from s starting at offset,
// along with the new offset after that line's ending. Returns ok=false when
// the end of s is reached. Handles \r\n, \r, and \n line endings without
// allocating a new string.
func nextLine(s string, offset int) (line string, next int, ok bool) {
	n := len(s)
	for offset < n {
		end := offset
		for end < n && s[end] != '\n' && s[end] != '\r' {
			end++
		}
		raw := strings.TrimSpace(s[offset:end])
		if end < n && s[end] == '\r' {
			end++
		}
		if end < n && s[end] == '\n' {
			end++
		}
		offset = end
		if raw != "" {
			return raw, offset, true
		}
	}
	return "", offset, false
}

// parseELFMessage parses a W3C Extended Log Format (ELF) text block and returns a
// pcommon.Map with the following keys (all prefixed with "elf."):
//
//   - elf.version    – value of #Version (required; returns error if absent)
//   - elf.software   – value of #Software (omitted if not present)
//   - elf.date       – value of #Date (omitted if not present)
//   - elf.start_date – value of #Start-Date (omitted if not present)
//   - elf.end_date   – value of #End-Date (omitted if not present)
//   - elf.remark     – value of #Remark (omitted if not present)
//   - elf.fields     – string slice from the last #Fields directive seen
//   - elf.entries    – slice of maps, one per data line, keyed by field name
//
// Multiple #Fields directives are supported; each applies to subsequent data lines.
// A #Fields directive declaring more than maxFields names, or any name longer
// than maxELFFieldNameLength bytes, is rejected. Each data
// line must carry exactly one value per field: per the ELF spec, the producer is
// responsible for writing "-" for missing values, so a line with too few or too
// many values is a parse error.
func parseELFMessage(input string, maxFields int) (pcommon.Map, error) {
	result := pcommon.NewMap()
	entriesSlice := result.PutEmptySlice("elf.entries")

	var hasVersion bool
	var currentFields []string
	var lastFields []string
	var values []string // scratch buffer reused across data lines

	offset := 0
	for {
		line, next, ok := nextLine(input, offset)
		if !ok {
			break
		}
		offset = next

		if strings.HasPrefix(line, "#") {
			key, value, err := parseELFDirective(line)
			if err != nil {
				// A malformed #Fields directive would silently poison subsequent data
				// lines, so treat it as a hard error.
				trimmed := strings.TrimSpace(line[1:])
				if len(trimmed) >= 6 && strings.EqualFold(trimmed[:6], "fields") &&
					(len(trimmed) == 6 || !isELFDirectiveNameByte(trimmed[6])) {
					return pcommon.Map{}, fmt.Errorf("invalid ELF: malformed #Fields directive %q: %w", line, err)
				}
				// Other unrecognized directives (e.g. bare #Remark) are skipped.
				continue
			}
			switch {
			case strings.EqualFold(key, "version"):
				if value == "" {
					return pcommon.Map{}, errors.New("invalid ELF: empty #Version directive")
				}
				hasVersion = true
				result.PutStr("elf.version", value)
			case strings.EqualFold(key, "fields"):
				currentFields = strings.Fields(value)
				if len(currentFields) == 0 {
					return pcommon.Map{}, errors.New("invalid ELF: #Fields directive declares no fields")
				}
				if len(currentFields) > maxFields {
					return pcommon.Map{}, fmt.Errorf("invalid ELF: #Fields directive declares %d fields, exceeding the maximum of %d", len(currentFields), maxFields)
				}
				for i, name := range currentFields {
					if len(name) > maxELFFieldNameLength {
						return pcommon.Map{}, fmt.Errorf("invalid ELF: #Fields name at position %d is %d bytes, exceeding the maximum of %d", i, len(name), maxELFFieldNameLength)
					}
				}
				lastFields = currentFields
			case strings.EqualFold(key, "software"):
				result.PutStr("elf.software", value)
			case strings.EqualFold(key, "date"):
				result.PutStr("elf.date", value)
			case strings.EqualFold(key, "start-date"):
				result.PutStr("elf.start_date", value)
			case strings.EqualFold(key, "end-date"):
				result.PutStr("elf.end_date", value)
			case strings.EqualFold(key, "remark"):
				result.PutStr("elf.remark", value)
			}
			continue
		}

		// Data line.
		if len(currentFields) == 0 {
			return pcommon.Map{}, errors.New("invalid ELF: data entry found before #Fields directive")
		}
		var err error
		values, err = parseELFDataLine(line, values[:0])
		if err != nil {
			return pcommon.Map{}, fmt.Errorf("invalid ELF: %w", err)
		}
		if len(values) != len(currentFields) {
			return pcommon.Map{}, fmt.Errorf("invalid ELF: data line has %d values but #Fields declares %d fields", len(values), len(currentFields))
		}
		m := entriesSlice.AppendEmpty().SetEmptyMap()
		m.EnsureCapacity(len(currentFields))
		for i, field := range currentFields {
			m.PutStr(field, values[i])
		}
	}

	if !hasVersion {
		return pcommon.Map{}, errors.New("invalid ELF: missing #Version directive")
	}

	fieldsSlice := result.PutEmptySlice("elf.fields")
	for _, f := range lastFields {
		fieldsSlice.AppendEmpty().SetStr(f)
	}

	return result, nil
}

// parseELFDirective parses a directive line of the form "#Key: value" and returns
// the key and trimmed value. Returns an error for lines without a colon separator.
func parseELFDirective(line string) (string, string, error) {
	body := line[1:] // strip leading '#'
	key, value, found := strings.Cut(body, ":")
	if !found {
		return "", "", fmt.Errorf("directive %q has no colon separator", line)
	}
	return strings.TrimSpace(key), strings.TrimSpace(value), nil
}

func isELFDirectiveNameByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

// parseELFDataLine splits a single ELF data line into tokens, appending them to
// values (which may be reused across calls) and honoring double-quoted strings
// as used by real-world ELF producers (e.g. Microsoft IIS).
// Whitespace (space or tab) separates tokens; embedded double-quotes inside a quoted
// string are represented by "" per the W3C ELF spec §2.
// Returns an error for unterminated quoted values.
func parseELFDataLine(line string, values []string) ([]string, error) {
	i, n := 0, len(line)
	for i < n {
		// skip leading whitespace (space or tab)
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if line[i] != '"' {
			start := i
			for i < n && line[i] != ' ' && line[i] != '\t' {
				i++
			}
			values = append(values, line[start:i])
			continue
		}
		i++ // skip opening '"'
		// Fast path: scan for the closing quote. Values without "" escapes
		// (the common case) are appended as substrings without copying.
		start := i
		for i < n && line[i] != '"' {
			i++
		}
		if i >= n {
			return nil, fmt.Errorf("unterminated quoted value in data line: %q", line)
		}
		if i+1 >= n || line[i+1] != '"' {
			if i+1 < n && line[i+1] != ' ' && line[i+1] != '\t' {
				return nil, fmt.Errorf("unexpected character after closing quote in data line: %q", line)
			}
			values = append(values, line[start:i])
			i++ // skip closing '"'
			continue
		}
		// Slow path: the value contains at least one "" escape ("" → ").
		var sb strings.Builder
		sb.WriteString(line[start:i])
		sb.WriteByte('"')
		i += 2
		closed := false
		for i < n {
			if line[i] != '"' {
				sb.WriteByte(line[i])
				i++
				continue
			}
			if i+1 >= n || line[i+1] != '"' {
				if i+1 < n && line[i+1] != ' ' && line[i+1] != '\t' {
					return nil, fmt.Errorf("unexpected character after closing quote in data line: %q", line)
				}
				i++ // skip closing '"'
				closed = true
				break
			}
			sb.WriteByte('"')
			i += 2
		}
		if !closed {
			return nil, fmt.Errorf("unterminated quoted value in data line: %q", line)
		}
		values = append(values, sb.String())
	}
	return values, nil
}
