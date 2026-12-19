// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package logparsingfuncs

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
)

func Test_parseELF(t *testing.T) {
	tests := []struct {
		name        string
		target      ottl.StringGetter[*ottllog.TransformContext]
		maxFields   int
		expected    map[string]any
		errContains string
	}{
		{
			name: "basic W3C ELF block",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Date: 12-Jan-1996 00:00:00\n#Fields: time cs-method cs-uri\n00:34:23 GET /foo/bar.html\n12:21:16 GET /baz/index.html", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.date":    "12-Jan-1996 00:00:00",
				"elf.fields":  []any{"time", "cs-method", "cs-uri"},
				"elf.entries": []any{
					map[string]any{"time": "00:34:23", "cs-method": "GET", "cs-uri": "/foo/bar.html"},
					map[string]any{"time": "12:21:16", "cs-method": "GET", "cs-uri": "/baz/index.html"},
				},
			},
		},
		{
			name: "IIS W3C extended log with all header directives",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Software: Microsoft Internet Information Services 6.0\n#Version: 1.0\n#Date: 2002-05-24 20:18:01\n#Fields: date time c-ip cs-username s-ip cs-method cs-uri-stem cs-uri-query sc-status\n2002-05-24 20:18:01 172.224.24.114 - 206.73.118.24 GET /Default.htm - 200", nil
				},
			},
			expected: map[string]any{
				"elf.version":  "1.0",
				"elf.software": "Microsoft Internet Information Services 6.0",
				"elf.date":     "2002-05-24 20:18:01",
				"elf.fields":   []any{"date", "time", "c-ip", "cs-username", "s-ip", "cs-method", "cs-uri-stem", "cs-uri-query", "sc-status"},
				"elf.entries": []any{
					map[string]any{
						"date":         "2002-05-24",
						"time":         "20:18:01",
						"c-ip":         "172.224.24.114",
						"cs-username":  "-",
						"s-ip":         "206.73.118.24",
						"cs-method":    "GET",
						"cs-uri-stem":  "/Default.htm",
						"cs-uri-query": "-",
						"sc-status":    "200",
					},
				},
			},
		},
		{
			name: "data line with fewer values than fields",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: a b c d\nval1 val2", nil
				},
			},
			errContains: "data line has 2 values but #Fields declares 4 fields",
		},
		{
			name: "short data line after a valid one",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: a b\nval1 val2\nval3", nil
				},
			},
			errContains: "data line has 1 values but #Fields declares 2 fields",
		},
		{
			name: "quoted field values",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: cs-method cs-uri cs(User-Agent)\nGET /page.html \"Mozilla/5.0 (Windows NT 10.0)\"", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  []any{"cs-method", "cs-uri", "cs(User-Agent)"},
				"elf.entries": []any{
					map[string]any{
						"cs-method":      "GET",
						"cs-uri":         "/page.html",
						"cs(User-Agent)": "Mozilla/5.0 (Windows NT 10.0)",
					},
				},
			},
		},
		{
			name: "multiple #Fields directives",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: time cs-method\n10:00:00 GET\n#Fields: time sc-status\n10:01:00 200", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  []any{"time", "sc-status"}, // last #Fields
				"elf.entries": []any{
					map[string]any{"time": "10:00:00", "cs-method": "GET"},
					map[string]any{"time": "10:01:00", "sc-status": "200"},
				},
			},
		},
		{
			name: "start_date and end_date directives",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Start-Date: 2024-01-01 00:00:00\n#End-Date: 2024-01-01 23:59:59\n#Fields: time\n12:00:00", nil
				},
			},
			expected: map[string]any{
				"elf.version":    "1.0",
				"elf.start_date": "2024-01-01 00:00:00",
				"elf.end_date":   "2024-01-01 23:59:59",
				"elf.fields":     []any{"time"},
				"elf.entries":    []any{map[string]any{"time": "12:00:00"}},
			},
		},
		{
			name: "remark directive",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Remark: test log file\n#Fields: time\n00:00:01", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.remark":  "test log file",
				"elf.fields":  []any{"time"},
				"elf.entries": []any{map[string]any{"time": "00:00:01"}},
			},
		},
		{
			name: "blank lines and CRLF line endings",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\r\n\r\n#Fields: time\r\n00:00:01\r\n", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  []any{"time"},
				"elf.entries": []any{map[string]any{"time": "00:00:01"}},
			},
		},
		{
			name: "no data entries, only directives",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: time cs-method", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  []any{"time", "cs-method"},
				"elf.entries": []any{},
			},
		},
		{
			name: "empty input",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "", nil
				},
			},
			errContains: "cannot parse empty ELF message",
		},
		{
			name: "missing #Version directive",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Fields: time\n00:00:01", nil
				},
			},
			errContains: "missing #Version directive",
		},
		{
			name: "data line before #Fields directive",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n00:00:01 GET /foo", nil
				},
			},
			errContains: "data entry found before #Fields directive",
		},
		{
			name: "unterminated quoted value",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: method uri\nGET \"/unterminated", nil
				},
			},
			errContains: "unterminated quoted value in data line",
		},
		{
			name: "malformed #Fields directive",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					// #Fields with no colon is a hard error — it would poison subsequent data lines.
					return "#Version: 1.0\n#Fields\n00:00:01", nil
				},
			},
			errContains: "malformed #Fields directive",
		},
		{
			name: "malformed lowercase #fields directive",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					// lowercase "#fields" without colon must also be a hard error
					return "#Version: 1.0\n#fields\n00:00:01", nil
				},
			},
			errContains: "malformed #Fields directive",
		},
		{
			name: "tab-separated data line",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: time cs-method cs-uri\n00:34:23\tGET\t/foo/bar.html", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  []any{"time", "cs-method", "cs-uri"},
				"elf.entries": []any{
					map[string]any{"time": "00:34:23", "cs-method": "GET", "cs-uri": "/foo/bar.html"},
				},
			},
		},
		{
			name: "multiple #Version directives, last one wins",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Version: 1.1\n#Fields: time\n12:00:00", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.1",
				"elf.fields":  []any{"time"},
				"elf.entries": []any{
					map[string]any{"time": "12:00:00"},
				},
			},
		},
		{
			name: "data line with more values than fields",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: a b\nval1 val2 val3 val4", nil
				},
			},
			errContains: "data line has 4 values but #Fields declares 2 fields",
		},
		{
			name: "#Fields at the default maximum",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: " + elfFieldNames(defaultELFMaxFields), nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  elfFieldNamesAny(defaultELFMaxFields),
				"elf.entries": []any{},
			},
		},
		{
			name: "#Fields above the default maximum",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: " + elfFieldNames(defaultELFMaxFields+1) + "\nv", nil
				},
			},
			errContains: "#Fields directive declares 1025 fields, exceeding the maximum of 1024",
		},
		{
			name:      "#Fields above a custom maximum",
			maxFields: 2,
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: a b\n1 2\n#Fields: a b c\n1 2 3", nil
				},
			},
			errContains: "#Fields directive declares 3 fields, exceeding the maximum of 2",
		},
		{
			name: "#Fields name at the maximum length",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: a " + strings.Repeat("x", maxELFFieldNameLength) + "\n1 2", nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  []any{"a", strings.Repeat("x", maxELFFieldNameLength)},
				"elf.entries": []any{
					map[string]any{"a": "1", strings.Repeat("x", maxELFFieldNameLength): "2"},
				},
			},
		},
		{
			name: "#Fields name above the maximum length",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: a " + strings.Repeat("x", maxELFFieldNameLength+1) + "\n1 2", nil
				},
			},
			errContains: "#Fields name at position 1 is 257 bytes, exceeding the maximum of 256",
		},
		{
			name: "long #Fields name in a later directive",
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: a\n1\n#Fields: " + strings.Repeat("y", 1000) + "\n2", nil
				},
			},
			errContains: "#Fields name at position 0 is 1000 bytes, exceeding the maximum of 256",
		},
		{
			name:      "custom maximum raised above the default",
			maxFields: defaultELFMaxFields + 1,
			target: ottl.StandardStringGetter[*ottllog.TransformContext]{
				Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
					return "#Version: 1.0\n#Fields: " + elfFieldNames(defaultELFMaxFields+1), nil
				},
			},
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  elfFieldNamesAny(defaultELFMaxFields + 1),
				"elf.entries": []any{},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			maxFields := tt.maxFields
			if maxFields == 0 {
				maxFields = defaultELFMaxFields
			}
			exprFunc := parseELF(tt.target, maxFields)
			result, err := exprFunc(t.Context(), &ottllog.TransformContext{})
			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
				return
			}
			require.NoError(t, err)

			m, ok := result.(pcommon.Map)
			require.True(t, ok, "result must be pcommon.Map")
			assertELFMapEqual(t, tt.expected, m)
		})
	}
}

// elfFieldNames returns n space-separated field names for a #Fields directive.
func elfFieldNames(n int) string {
	names := make([]string, n)
	for i := range names {
		names[i] = "f" + strconv.Itoa(i)
	}
	return strings.Join(names, " ")
}

// elfFieldNamesAny returns the names elfFieldNames(n) produces, as an expected slice.
func elfFieldNamesAny(n int) []any {
	names := make([]any, n)
	for i := range names {
		names[i] = "f" + strconv.Itoa(i)
	}
	return names
}

// assertELFMapEqual compares a pcommon.Map against an expected map[string]any,
// supporting nested maps and slices of strings / maps.
func assertELFMapEqual(t *testing.T, expected map[string]any, actual pcommon.Map) {
	t.Helper()
	assert.Equal(t, len(expected), actual.Len(), "map length mismatch")
	for k, wantRaw := range expected {
		v, ok := actual.Get(k)
		require.True(t, ok, "key %q missing from result", k)

		switch want := wantRaw.(type) {
		case string:
			assert.Equal(t, want, v.Str(), "key %q", k)
		case []any:
			s := v.Slice()
			require.Equal(t, len(want), s.Len(), "slice length for key %q", k)
			for i, elem := range want {
				sv := s.At(i)
				switch e := elem.(type) {
				case string:
					assert.Equal(t, e, sv.Str(), "key %q index %d", k, i)
				case map[string]any:
					assertELFMapEqual(t, e, sv.Map())
				default:
					t.Errorf("assertELFMapEqual: unsupported slice element type %T at key %q index %d", elem, k, i)
				}
			}
		default:
			t.Errorf("assertELFMapEqual: unsupported expected value type %T for key %q", wantRaw, k)
		}
	}
}

func Test_parseELFDataLine(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		expected    []string
		errContains string
	}{
		{
			name:     "simple tokens",
			input:    "GET /foo.html 200",
			expected: []string{"GET", "/foo.html", "200"},
		},
		{
			name:     "quoted string with spaces",
			input:    `GET /foo.html "Mozilla/5.0 (Windows NT)"`,
			expected: []string{"GET", "/foo.html", "Mozilla/5.0 (Windows NT)"},
		},
		{
			name:     "dash placeholder",
			input:    "GET /foo.html - 200",
			expected: []string{"GET", "/foo.html", "-", "200"},
		},
		{
			name:     "leading and trailing spaces",
			input:    "  GET /foo.html  ",
			expected: []string{"GET", "/foo.html"},
		},
		{
			name:     "empty string",
			input:    "",
			expected: nil,
		},
		{
			name:     "doubled double-quote escape inside quoted value",
			input:    `GET /page.html "He said ""hi"" today"`,
			expected: []string{"GET", "/page.html", `He said "hi" today`},
		},
		{
			name:     "tab-separated tokens",
			input:    "GET\t/foo.html\t200",
			expected: []string{"GET", "/foo.html", "200"},
		},
		{
			name:     "mixed tab and space separation",
			input:    "GET /foo.html\t200",
			expected: []string{"GET", "/foo.html", "200"},
		},
		{
			name:        "unterminated quoted value",
			input:       `GET "/unterminated`,
			errContains: "unterminated quoted value in data line",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseELFDataLine(tt.input, nil)
			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func Test_parseELFDirective(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantKey     string
		wantValue   string
		errContains string
	}{
		{
			name:      "version directive",
			input:     "#Version: 1.0",
			wantKey:   "Version",
			wantValue: "1.0",
		},
		{
			name:      "fields directive with multiple fields",
			input:     "#Fields: date time c-ip",
			wantKey:   "Fields",
			wantValue: "date time c-ip",
		},
		{
			name:      "software with colon in value",
			input:     "#Software: IIS/6.0: Logging",
			wantKey:   "Software",
			wantValue: "IIS/6.0: Logging",
		},
		{
			name:        "no colon separator",
			input:       "#Remark",
			errContains: "has no colon separator",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, value, err := parseELFDirective(tt.input)
			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantKey, key)
			assert.Equal(t, tt.wantValue, value)
		})
	}
}

func Test_NewParseELFFactory(t *testing.T) {
	factory := NewParseELFFactory()
	assert.Equal(t, "ParseELF", factory.Name())
}

func Test_createParseELFFunction(t *testing.T) {
	target := ottl.StandardStringGetter[*ottllog.TransformContext]{
		Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
			return "#Version: 1.0\n#Fields: a b c\n1 2 3", nil
		},
	}
	tests := []struct {
		name        string
		maxFields   ottl.Optional[int64]
		errContains string
		parseErr    string
	}{
		{
			name: "default max fields",
		},
		{
			name:      "custom max fields",
			maxFields: ottl.NewTestingOptional[int64](3),
		},
		{
			name:      "custom max fields below field count",
			maxFields: ottl.NewTestingOptional[int64](2),
			parseErr:  "exceeding the maximum of 2",
		},
		{
			name:        "zero max fields",
			maxFields:   ottl.NewTestingOptional[int64](0),
			errContains: "invalid max_fields 0",
		},
		{
			name:        "negative max fields",
			maxFields:   ottl.NewTestingOptional[int64](-1),
			errContains: "invalid max_fields -1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exprFunc, err := createParseELFFunction(ottl.FunctionContext{}, &parseELFArguments{
				Target:    target,
				MaxFields: tt.maxFields,
			})
			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
				return
			}
			require.NoError(t, err)
			_, err = exprFunc(t.Context(), &ottllog.TransformContext{})
			if tt.parseErr != "" {
				require.ErrorContains(t, err, tt.parseErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

// benchELFMessage is a representative IIS W3C extended log block: full header
// directives followed by ten data lines of nine fields each, including a
// quoted User-Agent value with spaces and dash placeholders.
const benchELFMessage = "#Software: Microsoft Internet Information Services 10.0\n" +
	"#Version: 1.0\n" +
	"#Date: 2026-07-15 00:00:00\n" +
	"#Fields: date time c-ip cs-username cs-method cs-uri-stem cs-uri-query sc-status cs(User-Agent)\n" +
	"2026-07-15 00:00:01 172.224.24.114 - GET /Default.htm - 200 \"Mozilla/5.0 (Windows NT 10.0)\"\n" +
	"2026-07-15 00:00:02 172.224.24.115 admin GET /admin/index.html q=1 200 \"Mozilla/5.0 (Macintosh)\"\n" +
	"2026-07-15 00:00:03 172.224.24.116 - POST /api/login - 401 \"curl/8.4.0\"\n" +
	"2026-07-15 00:00:04 172.224.24.117 - GET /images/logo.png - 304 \"Mozilla/5.0 (Windows NT 10.0)\"\n" +
	"2026-07-15 00:00:05 172.224.24.118 svc_backup GET /reports/daily.csv date=today 200 \"PowerShell/7.4\"\n" +
	"2026-07-15 00:00:06 172.224.24.119 - GET /Default.htm - 200 \"Mozilla/5.0 (iPhone)\"\n" +
	"2026-07-15 00:00:07 172.224.24.120 - HEAD /health - 200 \"kube-probe/1.29\"\n" +
	"2026-07-15 00:00:08 172.224.24.121 - GET /search q=otel+collector 200 \"Mozilla/5.0 (X11; Linux)\"\n" +
	"2026-07-15 00:00:09 172.224.24.122 - PUT /api/items/42 - 204 \"Go-http-client/2.0\"\n" +
	"2026-07-15 00:00:10 172.224.24.123 - GET /favicon.ico - 404 \"Mozilla/5.0 (Windows NT 10.0)\"\n"

func BenchmarkParseELF(b *testing.B) {
	ctx := b.Context()
	b.ReportAllocs()

	exprFunc := parseELF(ottl.StandardStringGetter[*ottllog.TransformContext]{
		Getter: func(context.Context, *ottllog.TransformContext) (any, error) {
			return benchELFMessage, nil
		},
	}, defaultELFMaxFields)

	for b.Loop() {
		_, err := exprFunc(ctx, &ottllog.TransformContext{})
		require.NoError(b, err)
	}
}

func TestParseELF_EdgeCases(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		expected    map[string]any
		errContains string
	}{
		{
			name:        "trailing characters after closing quote on fast path",
			input:       "#Version: 1.0\n#Fields: ip ua status\n1.2.3.4 \"Mozilla\"Edge",
			errContains: "unexpected character after closing quote",
		},
		{
			name:        "trailing characters after closing quote on escaped slow path",
			input:       "#Version: 1.0\n#Fields: ip ua status\n1.2.3.4 \"He said \"\"hi\"\"\"Edge",
			errContains: "unexpected character after closing quote",
		},
		{
			name:  "unrecognized colon-less directive starting with fields is skipped",
			input: "#Version: 1.0\n#Fieldset\n#Fields: method\nGET",
			expected: map[string]any{
				"elf.version": "1.0",
				"elf.fields":  []any{"method"},
				"elf.entries": []any{
					map[string]any{"method": "GET"},
				},
			},
		},
		{
			name:        "malformed #Fields directive with non-colon separator after valid entries",
			input:       "#Version: 1.0\n#Fields: method status\nGET 200\n#Fields= status method\n404 POST",
			errContains: "malformed #Fields directive",
		},
		{
			name:        "malformed #Fields directive with space and no colon",
			input:       "#Version: 1.0\n#Fields time cs-method\n00:00:01 GET",
			errContains: "malformed #Fields directive",
		},
		{
			name:        "empty #Fields directive",
			input:       "#Version: 1.0\n#Fields:   \n",
			errContains: "#Fields directive declares no fields",
		},
		{
			name:        "empty #Fields directive after valid entries",
			input:       "#Version: 1.0\n#Fields: method\nGET\n#Fields:",
			errContains: "#Fields directive declares no fields",
		},
		{
			name:        "empty #Version directive",
			input:       "#Version:   \n#Fields: method\nGET",
			errContains: "empty #Version directive",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseELFMessage(tt.input, defaultELFMaxFields)
			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got.AsRaw())
		})
	}
}

func TestParseELFDataLine_ClosingQuoteBoundary(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		expected    []string
		errContains string
	}{
		{
			name:        "fast path trailing characters after closing quote",
			input:       `1.2.3.4 "Mozilla"Edge`,
			errContains: "unexpected character after closing quote",
		},
		{
			name:        "slow path trailing characters after closing quote",
			input:       `1.2.3.4 "He said ""hi"""extra`,
			errContains: "unexpected character after closing quote",
		},
		{
			name:        "escaped quote only followed by trailing char",
			input:       `""""x`,
			errContains: "unexpected character after closing quote",
		},
		{
			name:     "escaped quote only at end of line",
			input:    `""""`,
			expected: []string{`"`},
		},
		{
			name:     "quoted value followed by space",
			input:    `1.2.3.4 "Mozilla" 200`,
			expected: []string{"1.2.3.4", "Mozilla", "200"},
		},
		{
			name:     "escaped quoted value followed by tab",
			input:    "\"He said \"\"hi\"\"\"\t200",
			expected: []string{`He said "hi"`, "200"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseELFDataLine(tt.input, nil)
			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}
