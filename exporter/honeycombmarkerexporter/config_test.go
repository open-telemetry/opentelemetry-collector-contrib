// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package honeycombmarkerexporter

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/honeycombmarkerexporter/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.ResponseBody = configoptional.Some(confighttp.ResponseBody{MaxSize: defaultMaxResponseBodySize, MaxSizeHandler: "truncate"})
	defaultQueueSettings := createDefaultConfig().(*Config).QueueSettings

	tests := []struct {
		id       component.ID
		expected component.Config
	}{
		{
			id: component.NewIDWithName(metadata.Type, ""),
			expected: &Config{
				ClientConfig:  clientConfig,
				QueueSettings: defaultQueueSettings,
				APIKey:        "test-apikey",
				APIURL:        "https://api.honeycomb.io",
				Markers: []Marker{
					{
						Type: "fooType",
						Rules: Rules{
							LogConditions: []string{
								`body == "test"`,
							},
						},
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "all_fields"),
			expected: &Config{
				ClientConfig: clientConfig,
				QueueSettings: func() configoptional.Optional[exporterhelper.QueueBatchConfig] {
					queue := *createDefaultConfig().(*Config).QueueSettings.GetOrInsertDefault()
					queue.NumConsumers = 10
					queue.QueueSize = 1000
					queue.Sizer = exporterhelper.RequestSizerTypeRequests
					return configoptional.Some(queue)
				}(),
				BackOffConfig: configretry.NewDefaultBackOffConfig(),
				APIKey:        "test-apikey",
				APIURL:        "https://api.testhost.io",
				Markers: []Marker{
					{
						Type:       "fooType",
						MessageKey: "test message",
						URLKey:     "https://api.testhost.io",
						Rules: Rules{
							LogConditions: []string{
								`body == "test"`,
							},
						},
						DatasetSlug:    "testing",
						UseServiceName: true,
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "bad_syntax_log"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "no_conditions"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "no_api_key"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "no_markers_supplied"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "path_context_log"),
			expected: &Config{
				ClientConfig:  clientConfig,
				QueueSettings: defaultQueueSettings,
				APIKey:        "test-apikey",
				APIURL:        "https://api.honeycomb.io",
				Markers: []Marker{
					{
						Type: "fooType",
						Rules: Rules{
							LogConditions: []string{
								`log.body == "test"`,
								`log.attributes["level"] == "ERROR"`,
							},
						},
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "path_context_mixed"),
			expected: &Config{
				ClientConfig:  clientConfig,
				QueueSettings: defaultQueueSettings,
				APIKey:        "test-apikey",
				APIURL:        "https://api.honeycomb.io",
				Markers: []Marker{
					{
						Type: "fooType",
						Rules: Rules{
							LogConditions: []string{
								`body == "test"`,
								`resource.attributes["service.name"] == "checkout"`,
							},
						},
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "path_context_invalid"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			if tt.expected == nil {
				err = confmap.Validate(cfg)
				assert.Error(t, err)
				return
			}

			assert.NoError(t, confmap.Validate(cfg))
			assert.Equal(t, tt.expected, cfg)
		})
	}
}

func withDefaultConfig(fns ...func(*Config)) *Config {
	cfg := createDefaultConfig().(*Config)
	for _, fn := range fns {
		fn(cfg)
	}
	return cfg
}
