// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package datasetexporter

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/exporter/exportertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/datasetexporter/internal/metadata"
)

func TestConfigUnmarshalUnknownAttributes(t *testing.T) {
	f := NewFactory()
	config := f.CreateDefaultConfig().(*Config)
	configMap := confmap.NewFromStringMap(map[string]any{
		"dataset_url":       "https://example.com",
		"api_key":           "secret",
		"unknown_attribute": "some value",
	})
	err := configMap.Unmarshal(config)

	assert.ErrorContains(t, err, "'datasetexporter.Config' has invalid keys: unknown_attribute")
}

func TestConfigUseDefaults(t *testing.T) {
	f := NewFactory()
	config := f.CreateDefaultConfig().(*Config)
	configMap := confmap.NewFromStringMap(map[string]any{
		"dataset_url": "https://example.com",
		"api_key":     "secret",
	})
	err := config.Unmarshal(configMap)
	assert.NoError(t, err)

	assert.Equal(t, "https://example.com", config.DatasetURL)
	assert.Equal(t, "secret", string(config.APIKey))
	assert.Equal(t, bufferMaxLifetime, config.BufferSettings.MaxLifetime)
	assert.Equal(t, logsExportResourceInfoDefault, config.LogsSettings.ExportResourceInfo)
	assert.Equal(t, logsExportResourcePrefixDefault, config.LogsSettings.ExportResourcePrefix)
	assert.Equal(t, logsExportScopeInfoDefault, config.LogsSettings.ExportScopeInfo)
	assert.Equal(t, logsExportScopePrefixDefault, config.LogsSettings.ExportScopePrefix)
	assert.Equal(t, logsDecomposeComplexMessageFieldDefault, config.LogsSettings.DecomposeComplexMessageField)
	assert.Equal(t, exportSeparatorDefault, config.LogsSettings.ExportSeparator)
	assert.Equal(t, exportDistinguishingSuffix, config.LogsSettings.ExportDistinguishingSuffix)
	assert.Equal(t, exportSeparatorDefault, config.TracesSettings.ExportSeparator)
	assert.Equal(t, exportDistinguishingSuffix, config.TracesSettings.ExportDistinguishingSuffix)
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected error
	}{
		{
			name: "valid config",
			config: Config{
				DatasetURL:         "https://example.com",
				APIKey:             "secret",
				ServerHostSettings: ServerHostSettings{UseHostName: true},
				BufferSettings: BufferSettings{
					MaxLifetime: 123 * time.Millisecond,
				},
			},
			expected: nil,
		},
		{
			name: "fixed server_host without use_hostname",
			config: Config{
				DatasetURL:         "https://example.com",
				APIKey:             "secret",
				ServerHostSettings: ServerHostSettings{UseHostName: false, ServerHost: "foo"},
			},
			expected: nil,
		},
		{
			name: "use_hostname and server_host both set",
			config: Config{
				DatasetURL:         "https://example.com",
				APIKey:             "secret",
				ServerHostSettings: ServerHostSettings{UseHostName: true, ServerHost: "foo"},
			},
			expected: nil,
		},
		{
			name: "no use_hostname and empty server_host",
			config: Config{
				DatasetURL: "https://example.com",
				APIKey:     "secret",
			},
			expected: errors.New("server_host.server_host is required when server_host.use_hostname is false"),
		},
		{
			name: "missing api_key",
			config: Config{
				DatasetURL: "https://example.com",
				BufferSettings: BufferSettings{
					MaxLifetime: bufferMaxLifetime,
				},
			},
			expected: errors.New("api_key is required"),
		},
		{
			name: "missing dataset_url",
			config: Config{
				APIKey: "1234",
				BufferSettings: BufferSettings{
					MaxLifetime: bufferMaxLifetime,
				},
			},
			expected: errors.New("dataset_url is required"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if err == nil {
				assert.NoError(t, tt.expected, tt.name)
			} else {
				assert.Equal(t, tt.expected.Error(), err.Error(), tt.name)
			}
		})
	}
}

func TestConfigUseProvidedExportResourceInfoValue(t *testing.T) {
	f := NewFactory()
	config := f.CreateDefaultConfig().(*Config)
	configMap := confmap.NewFromStringMap(map[string]any{
		"dataset_url": "https://example.com",
		"api_key":     "secret",
		"logs": map[string]any{
			"export_resource_info_on_event": true,
		},
	})
	err := config.Unmarshal(configMap)
	assert.NoError(t, err)
	assert.True(t, config.LogsSettings.ExportResourceInfo)
}

func TestConfigUseProvidedExportScopeInfoValue(t *testing.T) {
	f := NewFactory()
	config := f.CreateDefaultConfig().(*Config)
	configMap := confmap.NewFromStringMap(map[string]any{
		"dataset_url": "https://example.com",
		"api_key":     "secret",
		"logs": map[string]any{
			"export_scope_info_on_event": false,
		},
	})
	err := config.Unmarshal(configMap)
	assert.NoError(t, err)
	assert.False(t, config.LogsSettings.ExportScopeInfo)
}

// The converted settings must pass dataset-go validation without the deprecated
// buffer MaxSize, which has no effect since dataset-go v0.22.0.
func TestConfigConvertToDatasetConfig(t *testing.T) {
	config := NewFactory().CreateDefaultConfig().(*Config)
	config.DatasetURL = "https://example.com"
	config.APIKey = "secret"

	converted := config.convert().datasetConfig
	assert.Equal(t, "https://example.com", converted.Endpoint)
	assert.Equal(t, "secret", converted.Tokens.WriteLog)
	assert.Zero(t, converted.BufferSettings.MaxSessions, "dataset-go applies its own default")
	assert.NoError(t, converted.BufferSettings.Validate())
}

func TestConfigDefaultMaxParallelOutgoing(t *testing.T) {
	config := NewFactory().CreateDefaultConfig().(*Config)
	assert.Equal(t, 4, config.BufferSettings.MaxParallelOutgoing)
	assert.Equal(t, 4, config.convert().datasetConfig.BufferSettings.MaxParallelOutgoing)

	// an explicit value is kept
	configMap := confmap.NewFromStringMap(map[string]any{
		"dataset_url": "https://example.com",
		"api_key":     "secret",
		"buffer":      map[string]any{"max_parallel_outgoing": 100},
	})
	require.NoError(t, config.Unmarshal(configMap))
	assert.Equal(t, 100, config.BufferSettings.MaxParallelOutgoing)
}

// The documented default must match the one in the code.
func TestReadmeDocumentsMaxParallelOutgoingDefault(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	require.NoError(t, err)
	assert.Contains(t, string(readme),
		fmt.Sprintf("`max_parallel_outgoing` (default = %d)", bufferMaxParallelOutgoing))
}

// Config.Validate only checks that dataset_url is not empty, dataset-go
// validates the rest when the client is created.
func TestNewDatasetExporterValidatesDatasetGoConfig(t *testing.T) {
	tests := []struct {
		name       string
		url        string
		useHost    bool
		serverHost string
		wantErr    string
	}{
		{name: "https", url: "https://example.com", useHost: true},
		{name: "http with port and path", url: "http://localhost:8080/base", useHost: true},
		{name: "fixed server host without hostname", url: "https://example.com", useHost: false, serverHost: "foo"},
		{name: "unsupported scheme", url: "ftp://example.com", useHost: true, wantErr: "http or https"},
		{name: "scheme only", url: "https://", useHost: true, wantErr: "http or https"},
		{name: "no scheme", url: "example.com", useHost: true, wantErr: "http or https"},
		{name: "query", url: "https://example.com?a=b", useHost: true, wantErr: "query or a fragment"},
		{name: "empty query marker", url: "https://example.com?", useHost: true, wantErr: "query or a fragment"},
		{name: "fragment", url: "https://example.com#f", useHost: true, wantErr: "query or a fragment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := NewFactory().CreateDefaultConfig().(*Config)
			config.DatasetURL = tt.url
			config.APIKey = "secret"
			config.ServerHostSettings.UseHostName = tt.useHost
			config.ServerHostSettings.ServerHost = tt.serverHost
			require.NoError(t, config.Validate(), "contrib validation must not reject it")

			exp, err := newDatasetExporter("logs", config, exportertest.NewNopSettings(metadata.Type))
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.NoError(t, exp.shutdown(t.Context()))
		})
	}
}

// Config.String is logged at startup, so it must never contain the API key.
func TestConfigStringDoesNotLeakAPIKey(t *testing.T) {
	config := NewFactory().CreateDefaultConfig().(*Config)
	config.DatasetURL = "https://example.com"
	config.APIKey = "super-secret-key"

	s := config.String()
	assert.NotContains(t, s, "super-secret-key")
	assert.Contains(t, s, "[REDACTED]")
}

// Seam: the YAML keys feed the same check as the struct fields.
func TestConfigValidateServerHostFromConfMap(t *testing.T) {
	for name, tc := range map[string]struct {
		serverHost map[string]any
		wantErr    string
	}{
		"use_hostname false, no server_host": {map[string]any{"use_hostname": false}, "server_host.server_host is required"},
		"use_hostname false, server_host":    {map[string]any{"use_hostname": false, "server_host": "foo"}, ""},
		"defaults":                           {map[string]any{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			config := NewFactory().CreateDefaultConfig().(*Config)
			require.NoError(t, config.Unmarshal(confmap.NewFromStringMap(map[string]any{
				"dataset_url": "https://example.com",
				"api_key":     "secret",
				"server_host": tc.serverHost,
			})))
			err := config.Validate()
			if tc.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

// Seam: contrib validation and dataset-go reject the same server host setup.
func TestServerHostRequiredWhenUseHostnameFalse(t *testing.T) {
	config := NewFactory().CreateDefaultConfig().(*Config)
	config.DatasetURL = "https://example.com"
	config.APIKey = "secret"
	config.ServerHostSettings.UseHostName = false
	config.ServerHostSettings.ServerHost = ""

	assert.EqualError(t, config.Validate(),
		"server_host.server_host is required when server_host.use_hostname is false")

	_, err := newDatasetExporter("logs", config, exportertest.NewNopSettings(metadata.Type))
	assert.ErrorContains(t, err, "ServerHost has to be set")
}
