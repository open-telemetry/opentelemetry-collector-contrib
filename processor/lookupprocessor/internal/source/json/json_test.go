// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package json

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

func TestNewFactory(t *testing.T) {
	factory := NewFactory()
	require.NotNil(t, factory)
	assert.Equal(t, "json", factory.Type())
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		config  *Config
		wantErr bool
	}{
		{
			name:    "empty path",
			config:  &Config{},
			wantErr: true,
		},
		{
			name:    "valid path",
			config:  &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: "/path/to/file.json"}},
			wantErr: false,
		},
		{
			name:    "valid reload interval",
			config:  &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: "/path/to/file.json", ReloadInterval: 5 * time.Minute}},
			wantErr: false,
		},
		{
			name:    "negative reload interval",
			config:  &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: "/path/to/file.json", ReloadInterval: -1}},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func startSource(t *testing.T, path string, reloadInterval time.Duration) lookupsource.Source {
	t.Helper()

	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: path, ReloadInterval: reloadInterval}}
	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)
	require.NoError(t, source.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, source.Shutdown(t.Context())) })
	return source
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mappings.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestJSONSourceLookup(t *testing.T) {
	source := startSource(t, writeFile(t, `{
		"user001": "Alice Johnson",
		"user002": "Bob Smith",
		"svc-frontend": "Frontend Web App",
		"numeric_key": 42,
		"float_key": 3.14,
		"bool_key": true
	}`), 0)

	tests := []struct {
		key      string
		expected any
		found    bool
	}{
		{"user001", "Alice Johnson", true},
		{"user002", "Bob Smith", true},
		{"svc-frontend", "Frontend Web App", true},
		{"numeric_key", int64(42), true},
		{"float_key", 3.14, true},
		{"bool_key", true, true},
		{"nonexistent", nil, false},
	}

	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			val, found, err := source.Lookup(t.Context(), tt.key)
			require.NoError(t, err)
			assert.Equal(t, tt.found, found)
			if tt.found {
				assert.Equal(t, tt.expected, val)
			}
		})
	}
}

func TestJSONSourceMapLookup(t *testing.T) {
	source := startSource(t, writeFile(t, `{
		"user001": {"name": "Alice Johnson", "email": "alice@example.com", "role": "admin"},
		"user002": {"name": "Bob Smith", "role": "viewer"}
	}`), 0)

	val, found, err := source.Lookup(t.Context(), "user001")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, map[string]any{"name": "Alice Johnson", "email": "alice@example.com", "role": "admin"}, val)

	// Entries may carry a different number of fields.
	val, found, err = source.Lookup(t.Context(), "user002")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, map[string]any{"name": "Bob Smith", "role": "viewer"}, val)

	_, found, err = source.Lookup(t.Context(), "user999")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestParseValueTypes(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want any
	}{
		{"string", `{"k": "hi"}`, "hi"},
		{"int", `{"k": 42}`, int64(42)},
		{"negative int", `{"k": -7}`, int64(-7)},
		{"max int64", `{"k": 9223372036854775807}`, int64(9223372036854775807)},
		{"int beyond int64 becomes float", `{"k": 10000000000000000001}`, float64(10000000000000000001)},
		{"float", `{"k": 3.14}`, 3.14},
		{"integral float notation stays float", `{"k": 1.0}`, 1.0},
		{"exponent", `{"k": 1e3}`, 1000.0},
		{"bool true", `{"k": true}`, true},
		{"bool false", `{"k": false}`, false},
		{"null", `{"k": null}`, nil},
		{"empty object", `{"k": {}}`, map[string]any{}},
		{
			"nested object keeps types",
			`{"k": {"n": 1, "f": 1.5, "o": {"a": "b", "m": 2}}}`,
			map[string]any{"n": int64(1), "f": 1.5, "o": map[string]any{"a": "b", "m": int64(2)}},
		},
		{"array keeps types", `{"k": [1, 2.5, "x", [3]]}`, []any{int64(1), 2.5, "x", []any{int64(3)}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := parse([]byte(tt.in))
			require.NoError(t, err)
			require.Contains(t, data, "k")
			assert.Equal(t, tt.want, data["k"])
		})
	}
}

// TestParseValuesConvertToAttributes guards the reason numbers are converted:
// pcommon.Value.FromRaw rejects json.Number, so every parsed value must be a
// type it accepts.
func TestParseValuesConvertToAttributes(t *testing.T) {
	data, err := parse([]byte(`{"k": {"i": 1, "f": 1.5, "s": "x", "b": true, "n": null, "a": [1, {"x": 2}]}}`))
	require.NoError(t, err)

	v := pcommon.NewValueEmpty()
	require.NoError(t, v.FromRaw(data["k"]))
	m := v.Map()

	i, _ := m.Get("i")
	assert.Equal(t, pcommon.ValueTypeInt, i.Type())
	f, _ := m.Get("f")
	assert.Equal(t, pcommon.ValueTypeDouble, f.Type())
	a, _ := m.Get("a")
	assert.Equal(t, pcommon.ValueTypeInt, a.Slice().At(0).Type())
	x, _ := a.Slice().At(1).Map().Get("x")
	assert.Equal(t, pcommon.ValueTypeInt, x.Type())
}

func TestParseEmptyObject(t *testing.T) {
	data, err := parse([]byte(`{}`))
	require.NoError(t, err)
	assert.Empty(t, data)
}

func TestParseTrailingWhitespaceIsAllowed(t *testing.T) {
	data, err := parse([]byte("{\"a\": \"1\"}\n\t \r\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"a": "1"}, data)
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name string
		in   string
	}{
		{"empty", ``},
		{"malformed", `{"k": {`},
		{"top level array", `[1, 2, 3]`},
		{"top level scalar", `"hello"`},
		{"top level null", `null`},
		{"trailing object", `{"a": 1} {"b": 2}`},
		{"trailing close brace", `{"a": 1}}`},
		{"trailing close bracket", `{"a": 1}]`},
		{"trailing non-JSON whitespace", "{\"a\": 1}\f"},
		{"number out of float64 range", `{"a": 1e400}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parse([]byte(tt.in))
			require.Error(t, err)
		})
	}
}

func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		`{}`, `{"a": "1"}`, `{"a": {"n": 1, "b": true, "o": {"k": "v"}, "arr": [1, 2]}}`,
		`{"a": null}`, `[1,2,3]`, `"x"`, `{bad`, ``,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(_ *testing.T, data []byte) {
		// Arbitrary bytes must produce an error or a map, never a panic.
		_, _ = parse(data)
	})
}

func TestJSONSourceFileNotFound(t *testing.T) {
	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: "/nonexistent/path/to/file.json"}}
	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)

	err = source.Start(t.Context(), componenttest.NewNopHost())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read file")
}

func TestJSONSourceInvalidJSON(t *testing.T) {
	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: writeFile(t, `{"k": [`)}}
	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)

	err = source.Start(t.Context(), componenttest.NewNopHost())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse file")
}

func TestJSONSourceReload(t *testing.T) {
	path := writeFile(t, `{"store1010": "open_store"}`)
	source := startSource(t, path, 20*time.Millisecond)

	val, found, err := source.Lookup(t.Context(), "store1010")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "open_store", val)

	require.NoError(t, os.WriteFile(path, []byte(`{"store1010": "closed_store"}`), 0o600))

	require.Eventually(t, func() bool {
		v, ok, lookupErr := source.Lookup(t.Context(), "store1010")
		return lookupErr == nil && ok && v == "closed_store"
	}, 2*time.Second, 10*time.Millisecond)
}

func TestJSONSourceReloadKeepsLastGoodOnError(t *testing.T) {
	path := writeFile(t, `{"store1010": "closed_store"}`)
	source := startSource(t, path, 20*time.Millisecond)

	require.NoError(t, os.WriteFile(path, []byte(`{"store1010": `), 0o600))

	require.Never(t, func() bool {
		v, ok, lookupErr := source.Lookup(t.Context(), "store1010")
		return lookupErr != nil || !ok || v != "closed_store"
	}, 200*time.Millisecond, 20*time.Millisecond)
}
