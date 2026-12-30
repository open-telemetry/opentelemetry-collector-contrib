// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sematextexporter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/influxdata/influxdb-observability/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/sematextexporter/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	content, err := os.ReadFile(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	contentStr := strings.ReplaceAll(string(content), "<METRICS_APP_TOKEN>", string(metricsAppToken))
	contentStr = strings.ReplaceAll(contentStr, "<LOGS_APP_TOKEN>", string(logsAppToken))

	tmpConfigPath := filepath.Join("testdata", "config_tmp.yaml")
	err = os.WriteFile(tmpConfigPath, []byte(contentStr), 0o600)
	require.NoError(t, err)
	defer os.Remove(tmpConfigPath)
	cm, err := confmaptest.LoadConf(tmpConfigPath)
	require.NoError(t, err)

	defaultClientConfig := confighttp.NewDefaultClientConfig()
	defaultClientConfig.ResponseBody = configoptional.Some(confighttp.ResponseBody{MaxSize: defaultMaxResponseBodySize, MaxSizeHandler: "truncate"})
	defaultClientConfig.Timeout = 5 * time.Second
	defaultClientConfig.Headers = configopaque.MapList{
		{Name: "User-Agent", Value: "OpenTelemetry -> Sematext"},
	}

	overrideClientConfig := confighttp.NewDefaultClientConfig()
	overrideClientConfig.ResponseBody = configoptional.Some(confighttp.ResponseBody{MaxSize: defaultMaxResponseBodySize, MaxSizeHandler: "truncate"})
	overrideClientConfig.Timeout = 500 * time.Millisecond
	overrideClientConfig.Headers = configopaque.MapList{
		{Name: "User-Agent", Value: "OpenTelemetry -> Sematext"},
	}

	tests := []struct {
		id       component.ID
		expected component.Config
	}{
		{
			id: component.NewIDWithName(metadata.Type, "default-config"),
			expected: &Config{
				ClientConfig:  defaultClientConfig,
				QueueSettings: metadata.NewDefaultSendingQueueConfig(),
				MetricsConfig: MetricsConfig{
					MetricsEndpoint: usMetricsEndpoint,
					AppToken:        metricsAppToken,
					MetricsSchema:   common.MetricsSchemaTelegrafPrometheusV2.String(),
					PayloadMaxLines: 1_000,
					PayloadMaxBytes: 300_000,
				},
				LogsConfig: LogsConfig{
					LogsEndpoint: usLogsEndpoint,
				},
				BackOffConfig: configretry.NewDefaultBackOffConfig(),
				Region:        usRegion,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "override-config"),
			expected: &Config{
				ClientConfig: overrideClientConfig,
				QueueSettings: func() configoptional.Optional[exporterhelper.QueueBatchConfig] {
					queue := metadata.NewDefaultSendingQueueConfig()
					queue.Get().NumConsumers = 3
					queue.Get().QueueSize = 10
					return queue
				}(),
				MetricsConfig: MetricsConfig{
					MetricsEndpoint: usMetricsEndpoint,
					AppToken:        metricsAppToken,
					MetricsSchema:   common.MetricsSchemaTelegrafPrometheusV2.String(),
					PayloadMaxLines: 72,
					PayloadMaxBytes: 27,
				},
				LogsConfig: LogsConfig{
					LogsEndpoint: usLogsEndpoint,
					AppToken:     logsAppToken,
				},

				BackOffConfig: configretry.BackOffConfig{
					Enabled:             true,
					InitialInterval:     1 * time.Second,
					MaxInterval:         3 * time.Second,
					MaxElapsedTime:      10 * time.Second,
					RandomizationFactor: backoff.DefaultRandomizationFactor,
					Multiplier:          backoff.DefaultMultiplier,
				},
				Region: usRegion,
			},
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

func TestConfigValidation(t *testing.T) {
	tests := []struct {
		name        string
		config      *Config
		expectError bool
	}{
		{
			name: "Valid configuration 1",
			config: &Config{
				Region: usRegion,
				MetricsConfig: MetricsConfig{
					AppToken: metricsAppToken,
				},
				LogsConfig: LogsConfig{
					AppToken: logsAppToken,
				},
			},
			expectError: false,
		},
		{
			name: "Valid configuration 2",
			config: &Config{
				Region: euRegion,
				MetricsConfig: MetricsConfig{
					AppToken: metricsAppToken,
				},
				LogsConfig: LogsConfig{
					AppToken: logsAppToken,
				},
			},
			expectError: false,
		},
		{
			name: "Invalid region",
			config: &Config{
				Region: "ASIA",
				MetricsConfig: MetricsConfig{
					AppToken: metricsAppToken,
				},
				LogsConfig: LogsConfig{
					AppToken: logsAppToken,
				},
			},
			expectError: true,
		},
		{
			name: "Invalid metrics AppToken",
			config: &Config{
				Region: usRegion,
				MetricsConfig: MetricsConfig{
					AppToken: "short-token",
				},
			},
			expectError: true,
		},
		{
			name: "Invalid logs AppToken",
			config: &Config{
				Region: usRegion,
				LogsConfig: LogsConfig{
					AppToken: "short-token",
				},
			},
			expectError: true,
		},
		{
			name: "Missing region",
			config: &Config{
				MetricsConfig: MetricsConfig{
					AppToken: metricsAppToken,
				},
			},
			expectError: true,
		},
		{
			name: "Missing app tokens",
			config: &Config{
				Region: usRegion,
			},
			expectError: true,
		},
		{
			name: "Valid configuration with only metrics token",
			config: &Config{
				Region: usRegion,
				MetricsConfig: MetricsConfig{
					AppToken: metricsAppToken,
				},
			},
			expectError: false,
		},
		{
			name: "Valid configuration with only logs token",
			config: &Config{
				Region: euRegion,
				LogsConfig: LogsConfig{
					AppToken: logsAppToken,
				},
			},
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.expectError {
				assert.Error(t, err, "Expected an error for invalid configuration")
			} else {
				assert.NoError(t, err, "Expected no error for valid configuration")
			}
		})
	}
}

func TestValidateDoesNotLeakAppToken(t *testing.T) {
	const secret = "not-a-uuid-secret-token"
	cfg := &Config{
		Region:        usRegion,
		MetricsConfig: MetricsConfig{AppToken: secret},
		LogsConfig:    LogsConfig{AppToken: secret},
	}
	err := cfg.Validate()
	require.Error(t, err)
	assert.NotContains(t, err.Error(), secret)

	cfg.MetricsConfig.AppToken = metricsAppToken
	err = cfg.Validate()
	require.Error(t, err)
	assert.NotContains(t, err.Error(), secret)
}
