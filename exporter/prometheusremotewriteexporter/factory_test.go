// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewriteexporter

import (
	"fmt"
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
	"go.uber.org/zap/zapcore"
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

// Test_createMetricsExporter_flatHTTPDeprecationWarning verifies that a
// startup warning is logged once when deprecated top-level HTTP client
// settings are explicitly configured while the feature gate is disabled,
// and that it is not logged for nested http blocks, top-level timeout, or
// defaults. Only setting names are logged, never configured values.
func Test_createMetricsExporter_flatHTTPDeprecationWarning(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusremotewritexporterRemoveTopLevelHTTPSettingsFeatureGate, false)()

	testCases := []struct {
		name        string
		conf        map[string]any
		wantWarning bool
		wantKeys    []string
	}{
		{
			name: "flat HTTP settings warn",
			conf: map[string]any{
				"endpoint": "http://flat.example.com",
				"headers": map[string]any{
					"Authorization": "ApiKey secret-token",
				},
			},
			wantWarning: true,
			wantKeys:    []string{"endpoint", "headers"},
		},
		{
			name: "http block only does not warn",
			conf: map[string]any{
				"http": map[string]any{
					"endpoint": "http://http.example.com",
				},
			},
		},
		{
			name: "top-level timeout alone does not warn",
			conf: map[string]any{
				"timeout": "15s",
				"http": map[string]any{
					"endpoint": "http://http.example.com",
				},
			},
		},
		{
			name: "default config does not warn",
			conf: map[string]any{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			set := exportertest.NewNopSettings(metadata.Type)
			core, obs := observer.New(zapcore.WarnLevel)
			set.Logger = zap.New(core)

			cfg := createDefaultConfig().(*Config)
			require.NoError(t, confmap.NewFromStringMap(tc.conf).Unmarshal(cfg))

			exp, err := createMetricsExporter(t.Context(), set, cfg)
			require.NoError(t, err)
			defer func() {
				require.NoError(t, exp.Shutdown(t.Context()))
			}()

			warnings := obs.FilterMessage("Top-level HTTP client settings are deprecated; move them under the 'http' block")
			if !tc.wantWarning {
				require.Empty(t, warnings.All())
				return
			}
			require.Len(t, warnings.All(), 1, "expected exactly one deprecation warning")
			require.Equal(t, tc.wantKeys, cfg.flatHTTPClientKeys)
			// Only setting names may be logged, never configured values.
			for _, v := range warnings.All()[0].ContextMap() {
				require.NotContains(t, fmt.Sprintf("%v", v), "secret-token")
			}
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
