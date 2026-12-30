// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package yaml

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.yaml.in/yaml/v4"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

func TestNewFactory(t *testing.T) {
	factory := NewFactory()
	require.NotNil(t, factory)
	assert.Equal(t, "yaml", factory.Type())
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
			config:  &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: "/path/to/file.yaml"}},
			wantErr: false,
		},
		{
			name:    "valid reload interval",
			config:  &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: "/path/to/file.yaml", ReloadInterval: 5 * time.Minute}},
			wantErr: false,
		},
		{
			name:    "negative reload interval",
			config:  &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: "/path/to/file.yaml", ReloadInterval: -1}},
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

func TestYAMLSourceLookup(t *testing.T) {
	// Create a temporary YAML file
	tmpDir := t.TempDir()
	yamlPath := filepath.Join(tmpDir, "mappings.yaml")

	yamlContent := `
user001: "Alice Johnson"
user002: "Bob Smith"
user003: "Charlie Brown"
svc-frontend: "Frontend Web App"
svc-backend: "Backend API Service"
numeric_key: 42
bool_key: true
`
	err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600)
	require.NoError(t, err)

	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: yamlPath}}

	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)
	require.NotNil(t, source)

	// Start the source to load the file
	host := componenttest.NewNopHost()
	require.NoError(t, source.Start(t.Context(), host))

	// Test lookups
	tests := []struct {
		key      string
		expected any
		found    bool
	}{
		{"user001", "Alice Johnson", true},
		{"user002", "Bob Smith", true},
		{"user003", "Charlie Brown", true},
		{"svc-frontend", "Frontend Web App", true},
		{"svc-backend", "Backend API Service", true},
		{"numeric_key", 42, true},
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

	// Shutdown
	require.NoError(t, source.Shutdown(t.Context()))
}

func TestYAMLSourceMapLookup(t *testing.T) {
	tmpDir := t.TempDir()
	yamlPath := filepath.Join(tmpDir, "users.yaml")

	yamlContent := `
user001:
  name: "Alice Johnson"
  email: "alice@example.com"
  role: "admin"
user002:
  name: "Bob Smith"
  email: "bob@example.com"
  role: "viewer"
`
	err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600)
	require.NoError(t, err)

	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: yamlPath}}

	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)

	host := componenttest.NewNopHost()
	require.NoError(t, source.Start(t.Context(), host))
	defer func() { _ = source.Shutdown(t.Context()) }()

	// Lookup should return map[string]any for nested YAML
	val, found, err := source.Lookup(t.Context(), "user001")
	require.NoError(t, err)
	require.True(t, found)

	m, ok := val.(map[string]any)
	require.True(t, ok, "expected map[string]any, got %T", val)
	assert.Equal(t, "Alice Johnson", m["name"])
	assert.Equal(t, "alice@example.com", m["email"])
	assert.Equal(t, "admin", m["role"])

	// Second entry
	val, found, err = source.Lookup(t.Context(), "user002")
	require.NoError(t, err)
	require.True(t, found)

	m, ok = val.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Bob Smith", m["name"])
	assert.Equal(t, "viewer", m["role"])

	// Not found
	_, found, err = source.Lookup(t.Context(), "user999")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestYAMLSourceFileNotFound(t *testing.T) {
	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: "/nonexistent/path/to/file.yaml"}}

	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)

	host := componenttest.NewNopHost()
	err = source.Start(t.Context(), host)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read file")
}

func TestYAMLSourceInvalidYAML(t *testing.T) {
	tmpDir := t.TempDir()
	yamlPath := filepath.Join(tmpDir, "invalid.yaml")

	// Write invalid YAML
	err := os.WriteFile(yamlPath, []byte("not: valid: yaml: content: ["), 0o600)
	require.NoError(t, err)

	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: yamlPath}}

	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)

	host := componenttest.NewNopHost()
	err = source.Start(t.Context(), host)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse file")
}

func TestYAMLSourceReload(t *testing.T) {
	tmpDir := t.TempDir()
	yamlPath := filepath.Join(tmpDir, "mappings.yaml")

	require.NoError(t, os.WriteFile(yamlPath, []byte("store1010: open_store\n"), 0o600))

	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: yamlPath, ReloadInterval: 20 * time.Millisecond}}
	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)

	require.NoError(t, source.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, source.Shutdown(t.Context())) }()

	val, found, err := source.Lookup(t.Context(), "store1010")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "open_store", val)

	require.NoError(t, os.WriteFile(yamlPath, []byte("store1010: closed_store\n"), 0o600))

	require.Eventually(t, func() bool {
		v, ok, lookupErr := source.Lookup(t.Context(), "store1010")
		return lookupErr == nil && ok && v == "closed_store"
	}, 2*time.Second, 10*time.Millisecond)
}

func TestYAMLSourceReloadKeepsLastGoodOnError(t *testing.T) {
	tmpDir := t.TempDir()
	yamlPath := filepath.Join(tmpDir, "mappings.yaml")

	require.NoError(t, os.WriteFile(yamlPath, []byte("store1010: closed_store\n"), 0o600))

	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: yamlPath, ReloadInterval: 20 * time.Millisecond}}
	settings := lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}

	source, err := factory.CreateSource(t.Context(), settings, cfg)
	require.NoError(t, err)

	require.NoError(t, source.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, source.Shutdown(t.Context())) }()

	require.NoError(t, os.WriteFile(yamlPath, []byte("not: valid: yaml: ["), 0o600))

	require.Never(t, func() bool {
		v, ok, lookupErr := source.Lookup(t.Context(), "store1010")
		return lookupErr != nil || !ok || v != "closed_store"
	}, 200*time.Millisecond, 20*time.Millisecond)
}

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    map[string]any
		wantErr string
	}{
		{
			name:    "empty",
			content: "",
			want:    nil,
		},
		{
			name:    "null document",
			content: "~\n",
			want:    nil,
		},
		{
			name:    "scalars and nested maps",
			content: "a: 1\nb: x\n123: y\nc:\n  d: true\n",
			want:    map[string]any{"a": 1, "b": "x", "123": "y", "c": map[string]any{"d": true}},
		},
		{
			name:    "deeply nested maps",
			content: "a:\n  b:\n    c:\n      d: 1\n",
			want:    map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{"d": 1}}}},
		},
		{
			name:    "list value",
			content: "a: [1, x, true]\n",
			want:    map[string]any{"a": []any{1, "x", true}},
		},
		{
			name:    "maps in a list",
			content: "a:\n  - name: x\n    port: 80\n  - name: y\n",
			want: map[string]any{"a": []any{
				map[string]any{"name": "x", "port": 80},
				map[string]any{"name": "y"},
			}},
		},
		{
			name:    "anchors and merge keys",
			content: "base: &b {x: 1}\nother: *b\n<<: {m: 2}\n",
			want:    map[string]any{"base": map[string]any{"x": 1}, "other": map[string]any{"x": 1}, "m": 2},
		},
		{
			name:    "duplicate key",
			content: "a: 1\nb: 2\na: 3\n",
			wantErr: `mapping key "a" already defined at line 1`,
		},
		{
			name:    "not a map",
			content: "- a\n- b\n",
			wantErr: "cannot construct !!seq into map[string]interface {}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parse([]byte(tt.content))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseReportsAllDuplicateKeys(t *testing.T) {
	content := "a: 1\nb: 2\na: 3\nc: 4\nb: 5\na: 6\n"
	_, err := parse([]byte(content))
	require.EqualError(t, err, `duplicate lookup entries:
   line 3: mapping key "a" already defined at line 1
   line 5: mapping key "b" already defined at line 2
   line 6: mapping key "a" already defined at line 1`)
}

func TestHasMergeKey(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{name: "plain merge key", content: "<<: {m: 2}\na: 1\n", want: true},
		{name: "tagged merge key", content: "!!merge <<: {m: 2}\na: 1\n", want: true},
		{name: "double-quoted literal key", content: "\"<<\": x\na: 1\n", want: false},
		{name: "single-quoted literal key", content: "'<<': x\na: 1\n", want: false},
		{name: "string-tagged literal key", content: "!!str <<: x\na: 1\n", want: false},
		{name: "no merge key", content: "a: 1\n", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc yaml.Node
			require.NoError(t, yaml.Unmarshal([]byte(tt.content), &doc))
			assert.Equal(t, tt.want, hasMergeKey(doc.Content[0]))
		})
	}
}
