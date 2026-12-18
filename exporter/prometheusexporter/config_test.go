// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusexporter

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/featuregate"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	tests := []struct {
		id       component.ID
		expected component.Config
	}{
		{
			id:       component.NewIDWithName(metadata.Type, ""),
			expected: createDefaultConfig(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "2"),
			expected: func() component.Config {
				serverConfig := confighttp.NewDefaultServerConfig()
				serverConfig.NetAddr.Endpoint = "1.2.3.4:1234"
				serverConfig.TLS = configoptional.Some(configtls.ServerConfig{
					Config: configtls.Config{
						CertFile: "certs/server.crt",
						KeyFile:  "certs/server.key",
					},
					ClientCAFile: "certs/ca.crt",
				})

				return &Config{
					ServerConfig: serverConfig,
					Namespace:    "test-space",
					ConstLabels: map[string]string{
						"label1":        "value1",
						"another label": "spaced value",
					},
					SendTimestamps:      true,
					MetricExpiration:    60 * time.Minute,
					TranslationStrategy: TranslationStrategyUnderscoreEscapingWithSuffixes,
					QueueBatchConfig:    createDefaultConfig().(*Config).QueueBatchConfig,
				}
			}(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "3"),
			expected: func() component.Config {
				cfg := createDefaultConfig().(*Config)
				cfg.ResourceConstantLabels = resourcetotelemetry.Config{
					Included: []string{"service.name", "k8s.pod.name"},
				}
				return cfg
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			assert.NoError(t, confmap.Validate(cfg))
			assert.Equal(t, tt.expected, cfg)
		})
	}
}

func TestConfigValidate(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.ResourceConstantLabels = resourcetotelemetry.Config{Included: []string{"foo"}}
	require.NoError(t, cfg.Validate())

	invalidCfg := createDefaultConfig().(*Config)
	invalidCfg.ResourceConstantLabels.Enabled = true //nolint:staticcheck // testing deprecated field rejection
	require.ErrorContains(t, invalidCfg.Validate(), "enabled and exclude_service_attributes are not supported under resource_constant_labels")

	err := featuregate.GlobalRegistry().Set(metadata.ExporterPrometheusDisableResourceToTelemetryConversionFeatureGate.ID(), false)
	if err == nil {
		t.Cleanup(func() {
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ExporterPrometheusDisableResourceToTelemetryConversionFeatureGate.ID(), true))
		})
	}
	require.ErrorContains(t, err, "is stable, can not be disabled")

	for _, r2t := range []resourcetotelemetry.Config{
		{Included: []string{"*"}},
		{Excluded: []string{"service.name"}},
		{Enabled: true},
		{ExcludeServiceAttributes: true},
	} {
		cfg = createDefaultConfig().(*Config)
		cfg.ResourceToTelemetrySettings = r2t
		require.ErrorContains(t, cfg.Validate(), "resource_to_telemetry_conversion is disabled by the exporter.prometheus.DisableResourceToTelemetryConversion feature gate")
	}

	cfg.ResourceConstantLabels = resourcetotelemetry.Config{Included: []string{"foo"}}
	require.ErrorContains(t, cfg.Validate(), "resource_to_telemetry_conversion is disabled by the exporter.prometheus.DisableResourceToTelemetryConversion feature gate")

	cfg.ResourceToTelemetrySettings = resourcetotelemetry.Config{}
	require.NoError(t, cfg.Validate())
}

func TestConfigValidate_SendingQueue(t *testing.T) {
	// Default config (HasValue() == false) must be valid when the feature gate is enabled by default.
	cfg := createDefaultConfig().(*Config)
	require.NoError(t, cfg.Validate())

	// Explicitly disabling sending_queue in YAML leaves HasValue() == false and remains valid.
	disabledQueueCfg := createDefaultConfig().(*Config)
	cmDisabled := confmap.NewFromStringMap(map[string]any{
		"sending_queue": map[string]any{"enabled": false},
	})
	require.NoError(t, cmDisabled.Unmarshal(disabledQueueCfg))
	require.NoError(t, disabledQueueCfg.Validate())

	// Setting sending_queue explicitly must fail when the feature gate is enabled by default.
	queueCfg := exporterhelper.NewDefaultQueueConfig()
	cfg.QueueBatchConfig = configoptional.Some(queueCfg)
	require.ErrorContains(t, cfg.Validate(), "sending_queue is disabled by the exporter.prometheus.DisableSendingQueue feature gate")

	enabledQueueCfg := createDefaultConfig().(*Config)
	cmEnabled := confmap.NewFromStringMap(map[string]any{
		"sending_queue": map[string]any{"enabled": true},
	})
	require.NoError(t, cmEnabled.Unmarshal(enabledQueueCfg))
	require.ErrorContains(t, enabledQueueCfg.Validate(), "sending_queue is disabled by the exporter.prometheus.DisableSendingQueue feature gate")

	emptyQueueCfg := createDefaultConfig().(*Config)
	cmEmpty := confmap.NewFromStringMap(map[string]any{
		"sending_queue": map[string]any{},
	})
	require.NoError(t, cmEmpty.Unmarshal(emptyQueueCfg))
	require.ErrorContains(t, emptyQueueCfg.Validate(), "sending_queue is disabled by the exporter.prometheus.DisableSendingQueue feature gate")

	// Disabling the feature gate allows explicitly setting sending_queue again.
	defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusDisableSendingQueueFeatureGate, false)()
	require.NoError(t, cfg.Validate())
	require.NoError(t, enabledQueueCfg.Validate())
	require.NoError(t, emptyQueueCfg.Validate())

	defaultCfg := createDefaultConfig().(*Config)
	require.NoError(t, defaultCfg.Validate())
}

func TestUnmarshal_AddMetricSuffixesRejected(t *testing.T) {
	t.Parallel()

	cfg := createDefaultConfig().(*Config)
	cm := confmap.NewFromStringMap(map[string]any{
		"endpoint":            "1.2.3.4:1234",
		"add_metric_suffixes": false,
	})
	err := cm.Unmarshal(cfg)
	require.ErrorContains(t, err, "add_metric_suffixes")
}

func TestConfigValidate_TranslationStrategy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		strategy TranslationStrategy
		wantErr  string
	}{
		{
			name:     "empty falls back to default",
			strategy: "",
		},
		{
			name:     "UnderscoreEscapingWithSuffixes",
			strategy: TranslationStrategyUnderscoreEscapingWithSuffixes,
		},
		{
			name:     "UnderscoreEscapingWithoutSuffixes",
			strategy: TranslationStrategyUnderscoreEscapingWithoutSuffixes,
		},
		{
			name:     "NoUTF8EscapingWithSuffixes",
			strategy: TranslationStrategyNoUTF8EscapingWithSuffixes,
		},
		{
			name:     "NoTranslation",
			strategy: TranslationStrategyNoTranslation,
		},
		{
			name:     "invalid strategy",
			strategy: TranslationStrategy("InvalidStrategy"),
			wantErr:  "invalid translation_strategy: InvalidStrategy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := createDefaultConfig().(*Config)
			cfg.TranslationStrategy = tt.strategy
			err := cfg.Validate()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestUnmarshalConfigFields(t *testing.T) {
	t.Parallel()

	// Verify Config.ConstLabels is map[string]string rather than a named third-party type.
	var cfg Config
	require.Equal(t, reflect.TypeFor[map[string]string](), reflect.TypeOf(cfg.ConstLabels))

	tests := []struct {
		name            string
		raw             map[string]any
		wantStrategy    TranslationStrategy
		wantValidateErr string
	}{
		{
			name:         "unmarshal explicit translation_strategy",
			raw:          map[string]any{"translation_strategy": "NoTranslation"},
			wantStrategy: TranslationStrategyNoTranslation,
		},
		{
			name:         "unmarshal empty translation_strategy",
			raw:          map[string]any{"translation_strategy": ""},
			wantStrategy: "",
		},
		{
			name:            "reject invalid translation_strategy",
			raw:             map[string]any{"translation_strategy": "Unknown"},
			wantValidateErr: "invalid translation_strategy: Unknown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			factory := NewFactory()
			got := factory.CreateDefaultConfig().(*Config)
			cm := confmap.NewFromStringMap(tt.raw)
			require.NoError(t, cm.Unmarshal(got))

			err := confmap.Validate(got)
			if tt.wantValidateErr != "" {
				require.ErrorContains(t, err, tt.wantValidateErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantStrategy, got.TranslationStrategy)
		})
	}
}

func TestConfigValidate_MetricExpiration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		expiration time.Duration
		wantErr    string
	}{
		{
			name:       "negative duration",
			expiration: -time.Second,
			wantErr:    "metric_expiration must be greater than 0",
		},
		{
			name:       "zero duration",
			expiration: 0,
			wantErr:    "metric_expiration must be greater than 0",
		},
		{
			name:       "smallest positive duration",
			expiration: time.Nanosecond,
		},
		{
			name:       "default duration",
			expiration: 5 * time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := createDefaultConfig().(*Config)
			cfg.MetricExpiration = tt.expiration
			err := cfg.Validate()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestUnmarshal_MetricExpiration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		raw             map[string]any
		wantValidateErr string
	}{
		{
			name:            "reject zero metric_expiration",
			raw:             map[string]any{"metric_expiration": "0s"},
			wantValidateErr: "metric_expiration must be greater than 0",
		},
		{
			name:            "reject negative metric_expiration",
			raw:             map[string]any{"metric_expiration": "-5m"},
			wantValidateErr: "metric_expiration must be greater than 0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			factory := NewFactory()
			got := factory.CreateDefaultConfig().(*Config)
			cm := confmap.NewFromStringMap(tt.raw)
			require.NoError(t, cm.Unmarshal(got))
			require.ErrorContains(t, confmap.Validate(got), tt.wantValidateErr)
		})
	}
}
