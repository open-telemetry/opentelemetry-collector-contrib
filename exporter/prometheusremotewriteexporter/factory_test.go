// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewriteexporter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry"
)

// Tests whether or not the default Exporter factory can instantiate a properly interfaced Exporter with default conditions
func Test_createDefaultConfig(t *testing.T) {
	cfg := createDefaultConfig()
	assert.NotNil(t, cfg, "failed to create default config")
	assert.NoError(t, componenttest.CheckConfigStruct(cfg))
}

// Tests whether or not a correct Metrics Exporter from the default Config parameters
func Test_createMetricsExporter(t *testing.T) {
	invalidConfig := createDefaultConfig().(*Config)
	invalidConfig.HTTP = confighttp.NewDefaultClientConfig()
	invalidTLSConfig := createDefaultConfig().(*Config)
	invalidTLSConfig.HTTP.TLS = configtls.ClientConfig{
		Config: configtls.Config{
			CAFile:   "nonexistent file",
			CertFile: "",
			KeyFile:  "",
		},
		Insecure:   false,
		ServerName: "",
	}
	tests := []struct {
		name                string
		cfg                 component.Config
		set                 exporter.Settings
		returnErrorOnCreate bool
		returnErrorOnStart  bool
	}{
		{
			"success_case",
			createDefaultConfig(),
			exportertest.NewNopSettings(metadata.Type),
			false,
			false,
		},
		{
			"fail_case",
			nil,
			exportertest.NewNopSettings(metadata.Type),
			true,
			false,
		},
		{
			"invalid_config_case",
			invalidConfig,
			exportertest.NewNopSettings(metadata.Type),
			true,
			false,
		},
		{
			"invalid_tls_config_case",
			invalidTLSConfig,
			exportertest.NewNopSettings(metadata.Type),
			false,
			true,
		},
		{
			"resource_constant_labels_case",
			func() component.Config {
				cfg := createDefaultConfig().(*Config)
				cfg.ResourceConstantLabels = resourcetotelemetry.Config{
					Included: []string{"service*"},
				}
				return cfg
			}(),
			exportertest.NewNopSettings(metadata.Type),
			false,
			false,
		},
	}
	// run tests
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exp, err := createMetricsExporter(t.Context(), tt.set, tt.cfg)
			if tt.returnErrorOnCreate {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.NotNil(t, exp)
			err = exp.Start(t.Context(), componenttest.NewNopHost())
			if tt.returnErrorOnStart {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.NoError(t, exp.Shutdown(t.Context()))
		})
	}
}

func Test_createMetricsExporter_disableResourceToTelemetryConversion(t *testing.T) {
	require.True(t, metadata.ExporterPrometheusremotewriteDisableResourceToTelemetryConversionFeatureGate.IsEnabled())

	cfg := createDefaultConfig().(*Config)
	//nolint:staticcheck // test deprecated field
	cfg.ResourceToTelemetrySettings = resourcetotelemetry.Config{Enabled: true}

	exp, err := createMetricsExporter(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	require.NotNil(t, exp)
	assert.False(t, exp.Capabilities().MutatesData)

	defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusremotewriteDisableResourceToTelemetryConversionFeatureGate, false)()
	legacyExp, err := createMetricsExporter(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	require.NotNil(t, legacyExp)
	assert.True(t, legacyExp.Capabilities().MutatesData)
}

func TestTopLevelHTTPSettingsDeprecationWarning(t *testing.T) {
	t.Parallel()

	const endpoint = "https://example.com/api/v1/write"
	tests := []struct {
		name     string
		conf     map[string]any
		wantKeys []any
	}{
		{
			name: "flat-only configuration",
			conf: map[string]any{
				"endpoint": endpoint,
				"headers":  map[string]any{"Authorization": "Bearer example"},
				"timeout":  "15s",
			},
			wantKeys: []any{"endpoint", "headers"},
		},
		{
			name: "nested HTTP with exporter timeout",
			conf: map[string]any{
				"http":    map[string]any{"endpoint": endpoint},
				"timeout": "15s",
			},
		},
		{
			name: "exporter timeout only",
			conf: map[string]any{"timeout": "15s"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()
			require.NoError(t, confmap.NewFromStringMap(tt.conf).Unmarshal(cfg))

			core, logs := observer.New(zap.WarnLevel)
			set := exportertest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)
			exp, err := factory.CreateMetrics(t.Context(), set, cfg)
			require.NoError(t, err)
			require.NoError(t, exp.Shutdown(t.Context()))

			warnings := logs.FilterMessageSnippet("Top-level HTTP client settings are deprecated").All()
			if len(tt.wantKeys) == 0 {
				assert.Empty(t, warnings)
				return
			}
			require.Len(t, warnings, 1)
			assert.Equal(t, zap.WarnLevel, warnings[0].Level)
			assert.Equal(t, tt.wantKeys, warnings[0].ContextMap()["settings"])
		})
	}
}
