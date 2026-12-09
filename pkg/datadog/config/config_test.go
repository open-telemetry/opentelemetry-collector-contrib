// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package config // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/config"

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configauth"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
)

func TestValidate(t *testing.T) {
	maxConnPerHost := 250
	ty, err := component.NewType("ty")
	assert.NoError(t, err)
	someAuth := configoptional.Some(configauth.Config{AuthenticatorID: component.NewID(ty)})

	tlsClientConfig := confighttp.NewDefaultClientConfig()
	tlsClientConfig.ForceAttemptHTTP2 = false
	tlsClientConfig.TLS = configtls.ClientConfig{
		InsecureSkipVerify: true,
	}

	httpClientConfig := confighttp.NewDefaultClientConfig()
	httpClientConfig.ForceAttemptHTTP2 = false
	httpClientConfig.ReadBufferSize = 100
	httpClientConfig.WriteBufferSize = 200
	httpClientConfig.Timeout = 10 * time.Second
	httpClientConfig.MaxConnsPerHost = maxConnPerHost
	httpClientConfig.TLS = configtls.ClientConfig{InsecureSkipVerify: true}

	unsupportedClientConfig := confighttp.NewDefaultClientConfig()
	unsupportedClientConfig.ForceAttemptHTTP2 = false
	unsupportedClientConfig.Endpoint = "endpoint"
	unsupportedClientConfig.Compression = "gzip"
	unsupportedClientConfig.Auth = someAuth
	unsupportedClientConfig.Headers = configopaque.MapList{
		{Name: "key", Value: "val"},
	}
	unsupportedClientConfig.HTTP2ReadIdleTimeout = 250
	unsupportedClientConfig.HTTP2PingTimeout = 200

	tests := []struct {
		name string
		cfg  *Config
		err  string
	}{
		{
			name: "no api::key",
			cfg: &Config{
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
			err: ErrUnsetAPIKey.Error(),
		},
		{
			name: "invalid hostname",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				TagsConfig:   TagsConfig{Hostname: "invalid_host"},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
			err: "hostname field is invalid: invalid_host is not RFC1123 compliant",
		},
		{
			name: "no metadata",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				OnlyMetadata: true,
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
			err: ErrNoMetadata.Error(),
		},
		{
			name: "span name remapping valid",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				Traces:       TracesExporterConfig{TracesConfig: TracesConfig{SpanNameRemappings: map[string]string{"old.opentelemetryspan.name": "updated.name"}}},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
		},
		{
			name: "span name remapping empty val",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				Traces:       TracesExporterConfig{TracesConfig: TracesConfig{SpanNameRemappings: map[string]string{"oldname": ""}}},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
			err: "'' is not valid value for span name remapping",
		},
		{
			name: "span name remapping empty key",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				Traces:       TracesExporterConfig{TracesConfig: TracesConfig{SpanNameRemappings: map[string]string{"": "newname"}}},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
			err: "'' is not valid key for span name remapping",
		},
		{
			name: "ignore resources valid",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				Traces:       TracesExporterConfig{TracesConfig: TracesConfig{IgnoreResources: []string{"[123]"}}},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
		},
		{
			name: "ignore resources missing bracket",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				Traces:       TracesExporterConfig{TracesConfig: TracesConfig{IgnoreResources: []string{"[123"}}},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
			err: "'[123' is not valid resource filter regular expression",
		},
		{
			name: "invalid histogram settings",
			cfg: &Config{
				API: APIConfig{Key: "aaaaaaa"},
				Metrics: MetricsConfig{
					ExporterConfig: MetricsExporterConfig{
						InstrumentationScopeMetadataAsTags: true,
					},
					HistConfig: HistogramConfig{
						Mode:             HistogramModeNoBuckets,
						SendAggregations: false,
					},
				},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
			err: "'nobuckets' mode and `send_aggregation_metrics` set to false will send no histogram metrics",
		},
		{
			name: "TLS settings are valid",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				ClientConfig: tlsClientConfig,
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
		},
		{
			name: "With trace_buffer",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				Traces:       TracesExporterConfig{TraceBuffer: 10},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
		},
		{
			name: "With peer_tags",
			cfg: &Config{
				API: APIConfig{Key: "aaaaaaa"},
				Traces: TracesExporterConfig{
					TracesConfig: TracesConfig{
						PeerTags: []string{"tag1", "tag2"},
					},
				},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
		},
		{
			name: "With confighttp client configs",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				ClientConfig: httpClientConfig,
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
		},

		{
			name: "unsupported confighttp client configs",
			cfg: &Config{
				API:          APIConfig{Key: "aaaaaaa"},
				ClientConfig: unsupportedClientConfig,
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
			},
			err: "these confighttp client configs are currently not respected by Datadog exporter: auth, endpoint, compression, headers, http2_read_idle_timeout, http2_ping_timeout",
		},
		{
			name: "Invalid reporter_period",
			cfg: &Config{
				API:          APIConfig{Key: "abcdef0"},
				HostMetadata: HostMetadataConfig{Enabled: true, ReporterPeriod: 4 * time.Minute},
			},
			err: "reporter_period must be 5 minutes or higher",
		},
		{
			name: "valid hostname_detection::detectors",
			cfg: &Config{
				API:               APIConfig{Key: "abcdef0"},
				HostMetadata:      HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
				HostnameDetection: HostnameDetectionConfig{Detectors: []string{"config", "ec2", "kubernetes", "system"}},
			},
		},
		{
			name: "invalid hostname_detection::detectors",
			cfg: &Config{
				API:               APIConfig{Key: "abcdef0"},
				HostMetadata:      HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
				HostnameDetection: HostnameDetectionConfig{Detectors: []string{"config", "alibaba"}},
			},
			err: `hostname_detection::detectors contains invalid detector "alibaba", valid values are: config, azure, ecs, ec2, gcp, kubernetes, system`,
		},
		{
			name: "empty hostname_detection::detectors",
			cfg: &Config{
				API:               APIConfig{Key: "abcdef0"},
				HostMetadata:      HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
				HostnameDetection: HostnameDetectionConfig{Detectors: []string{}},
			},
			err: "hostname_detection::detectors must contain at least one detector",
		},
		{
			name: "duplicate hostname_detection::detectors",
			cfg: &Config{
				API:               APIConfig{Key: "abcdef0"},
				HostMetadata:      HostMetadataConfig{Enabled: true, ReporterPeriod: 10 * time.Minute},
				HostnameDetection: HostnameDetectionConfig{Detectors: []string{"ec2", "system", "ec2"}},
			},
			err: `hostname_detection::detectors contains duplicate detector "ec2"`,
		},
	}
	for _, testInstance := range tests {
		t.Run(testInstance.name, func(t *testing.T) {
			err := testInstance.cfg.Validate()
			if testInstance.err != "" {
				assert.ErrorContains(t, err, testInstance.err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateConnectorComponentConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  *ConnectorComponentConfig
		err  string
	}{
		{
			name: "valid connector",
			cfg: &ConnectorComponentConfig{
				Traces: TracesConnectorConfig{
					TracesConfig: TracesConfig{
						IgnoreResources: []string{},
						PeerTags:        []string{"tag1", "tag2"},
					},
					BucketInterval: 10 * time.Second,
					TraceBuffer:    1000,
				},
			},
		},
		{
			name: "unsupported ignore_missing_datadog_fields in connector",
			cfg: &ConnectorComponentConfig{
				Traces: TracesConnectorConfig{
					IgnoreMissingDatadogFields: true,
				},
			},
			err: "ignore_missing_datadog_fields is not yet supported in the connector",
		},
		{
			name: "valid ignore_missing_datadog_fields in connector",
			cfg: &ConnectorComponentConfig{
				Traces: TracesConnectorConfig{
					IgnoreMissingDatadogFields: false,
				},
			},
		},
		{
			name: "invalid trace_buffer in connector",
			cfg: &ConnectorComponentConfig{
				Traces: TracesConnectorConfig{
					TraceBuffer: -1,
				},
			},
			err: "trace buffer must be non-negative",
		},
		{
			name: "invalid bucket_interval in connector",
			cfg: &ConnectorComponentConfig{
				Traces: TracesConnectorConfig{
					BucketInterval: -1,
				},
			},
			err: "bucket interval must be non-negative",
		},
	}
	for _, testInstance := range tests {
		t.Run(testInstance.name, func(t *testing.T) {
			err := testInstance.cfg.Validate()
			if testInstance.err != "" {
				assert.ErrorContains(t, err, testInstance.err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestUnmarshal(t *testing.T) {
	httpConfigs := map[string]any{
		"read_buffer_size":  100,
		"write_buffer_size": 200,
		"timeout":           "10s",
		"keepalive": map[string]any{
			"idle_conn_timeout":       "30s",
			"max_idle_conns":          300,
			"max_idle_conns_per_host": 150,
		},
		"max_conns_per_host": 250,
		"tls":                map[string]any{"insecure_skip_verify": true},
	}
	// Create confighttp.ClientConfig via unmarshaling to preserve internal state.
	cfgWithHTTPConfigs := CreateDefaultConfig().(*Config)
	require.NoError(t, confmap.NewFromStringMap(httpConfigs).Unmarshal(&cfgWithHTTPConfigs.ClientConfig))
	cfgWithHTTPConfigs.warnings = nil

	tests := []struct {
		name      string
		configMap *confmap.Conf
		cfg       *Config
		err       string
		field     string
	}{
		{
			name: "invalid cumulative monotonic mode",
			configMap: confmap.NewFromStringMap(map[string]any{
				"metrics": map[string]any{
					"sums": map[string]any{
						"cumulative_monotonic_mode": "invalid_mode",
					},
				},
			}),
			err:   "invalid cumulative monotonic sum mode \"invalid_mode\"",
			field: "metrics.sums.cumulative_monotonic_mode",
		},
		{
			name: "invalid host metadata hostname source",
			configMap: confmap.NewFromStringMap(map[string]any{
				"host_metadata": map[string]any{
					"hostname_source": "invalid_source",
				},
			}),
			err:   "invalid host metadata hostname source \"invalid_source\"",
			field: "host_metadata.hostname_source",
		},
		{
			name: "invalid summary mode",
			configMap: confmap.NewFromStringMap(map[string]any{
				"metrics": map[string]any{
					"summaries": map[string]any{
						"mode": "invalid_mode",
					},
				},
			}),
			err:   "invalid summary mode \"invalid_mode\"",
			field: "metrics.summaries.mode",
		},
		{
			name: "metrics::send_monotonic_counter custom error",
			configMap: confmap.NewFromStringMap(map[string]any{
				"metrics": map[string]any{
					"send_monotonic_counter": true,
				},
			}),
			err: "\"metrics::send_monotonic_counter\" was removed in favor of \"metrics::sums::cumulative_monotonic_mode\". See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/8489",
		},
		{
			name: "tags custom error",
			configMap: confmap.NewFromStringMap(map[string]any{
				"tags": []string{},
			}),
			err: "\"tags\" was removed in favor of \"host_metadata::tags\". See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/9099",
		},
		{
			name: "send_metadata custom error",
			configMap: confmap.NewFromStringMap(map[string]any{
				"send_metadata": false,
			}),
			err: "\"send_metadata\" was removed in favor of \"host_metadata::enabled\". See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/9099",
		},
		{
			name: "use_resource_metadata custom error",
			configMap: confmap.NewFromStringMap(map[string]any{
				"use_resource_metadata": false,
			}),
			err: "\"use_resource_metadata\" was removed in favor of \"host_metadata::hostname_source\". See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/9099",
		},
		{
			name: "metrics::report_quantiles custom error",
			configMap: confmap.NewFromStringMap(map[string]any{
				"metrics": map[string]any{
					"report_quantiles": true,
				},
			}),
			err: "\"metrics::report_quantiles\" was removed in favor of \"metrics::summaries::mode\". See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/8845",
		},
		{
			name: "instrumentation_library_metadata_as_tags custom error",
			configMap: confmap.NewFromStringMap(map[string]any{
				"metrics": map[string]any{
					"instrumentation_library_metadata_as_tags": true,
				},
			}),
			err: "\"metrics::instrumentation_library_metadata_as_tags\" was removed in favor of \"metrics::instrumentation_scope_as_tags\". See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/11135",
		},
		{
			name: "Empty metric endpoint",
			configMap: confmap.NewFromStringMap(map[string]any{
				"metrics": map[string]any{
					"endpoint": "",
				},
			}),
			err: ErrEmptyEndpoint.Error(),
		},
		{
			name: "Empty trace endpoint",
			configMap: confmap.NewFromStringMap(map[string]any{
				"traces": map[string]any{
					"endpoint": "",
				},
			}),
			err: ErrEmptyEndpoint.Error(),
		},
		{
			name: "Empty log endpoint",
			configMap: confmap.NewFromStringMap(map[string]any{
				"logs": map[string]any{
					"endpoint": "",
				},
			}),
			err: ErrEmptyEndpoint.Error(),
		},
		{
			name: "invalid initial cumulative monotonic value mode",
			configMap: confmap.NewFromStringMap(map[string]any{
				"metrics": map[string]any{
					"sums": map[string]any{
						"initial_cumulative_monotonic_value": "invalid_mode",
					},
				},
			}),
			err:   "invalid initial value mode \"invalid_mode\"",
			field: "metrics.sums.initial_cumulative_monotonic_value",
		},
		{
			name: "initial cumulative monotonic value mode set with raw_value",
			configMap: confmap.NewFromStringMap(map[string]any{
				"metrics": map[string]any{
					"sums": map[string]any{
						"cumulative_monotonic_mode":          "raw_value",
						"initial_cumulative_monotonic_value": "drop",
					},
				},
			}),
			err: "\"metrics::sums::initial_cumulative_monotonic_value\" can only be configured when \"metrics::sums::cumulative_monotonic_mode\" is set to \"to_delta\"",
		},

		{
			name: "custom hostname_detection::detectors",
			configMap: confmap.NewFromStringMap(map[string]any{
				"hostname_detection": map[string]any{
					"detectors": []any{"kubernetes", "ec2", "system"},
				},
			}),
			cfg: func() *Config {
				cfg := CreateDefaultConfig().(*Config)
				cfg.HostnameDetection.Detectors = []string{"kubernetes", "ec2", "system"}
				return cfg
			}(),
		},
		{
			name:      "unmarshall confighttp client configs",
			configMap: confmap.NewFromStringMap(httpConfigs),
			cfg:       cfgWithHTTPConfigs,
		},
	}

	for _, testInstance := range tests {
		t.Run(testInstance.name, func(t *testing.T) {
			cfg := CreateDefaultConfig().(*Config)
			err := cfg.Unmarshal(testInstance.configMap)
			if err != nil || testInstance.err != "" {
				assert.ErrorContains(t, err, testInstance.err)
				if testInstance.field != "" {
					assert.ErrorContains(t, err, testInstance.field)
				}
			} else {
				assert.Equal(t, testInstance.cfg, cfg)
			}
		})
	}
}

func TestHostnameDetectionDetectorsFromYAML(t *testing.T) {
	tests := []struct {
		name     string
		input    any
		expected []string
		err      string
	}{
		{name: "empty list is rejected", input: []any{}, err: "hostname_detection::detectors must contain at least one detector"},
		{name: "null keeps defaults", input: nil, expected: DefaultHostnameDetectors()},
		{name: "custom list", input: []any{"gcp", "system"}, expected: []string{"gcp", "system"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := CreateDefaultConfig().(*Config)
			cm := confmap.NewFromStringMap(map[string]any{
				"api":                map[string]any{"key": "abcdef0"},
				"hostname_detection": map[string]any{"detectors": tt.input},
			})
			require.NoError(t, cm.Unmarshal(cfg))
			err := confmap.Validate(cfg)
			if tt.err != "" {
				assert.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, cfg.HostnameDetection.Detectors)
		})
	}
}

func TestUnmarshalHostnameWhitespace(t *testing.T) {
	cfg := CreateDefaultConfig().(*Config)

	configMap := confmap.NewFromStringMap(map[string]any{
		"hostname": " my-hostname\n",
	})

	require.NoError(t, cfg.Unmarshal(configMap))
	assert.Equal(t, "my-hostname", cfg.Hostname)
}

// Test that the factory creates the default configuration
func TestCreateDefaultConfig(t *testing.T) {
	cfg := CreateDefaultConfig()

	assert.Equal(t, &Config{
		ClientConfig:  defaultClientConfig(),
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
		QueueSettings: defaultQueueSettings(),

		API: APIConfig{
			Site: "datadoghq.com",
		},

		Metrics: MetricsConfig{
			ExporterConfig: MetricsExporterConfig{
				InstrumentationScopeMetadataAsTags: true,
			},
			TCPAddrConfig: confignet.TCPAddrConfig{
				Endpoint: "https://api.datadoghq.com",
			},
			DeltaTTL: 3600,
			HistConfig: HistogramConfig{
				Mode:             "distributions",
				SendAggregations: false,
			},
			SumConfig: SumConfig{
				CumulativeMonotonicMode:        CumulativeMonotonicSumModeToDelta,
				InitialCumulativeMonotonicMode: InitialValueModeAuto,
			},
			SummaryConfig: SummaryConfig{
				Mode: SummaryModeGauges,
			},
		},

		Traces: TracesExporterConfig{
			TCPAddrConfig: confignet.TCPAddrConfig{
				Endpoint: "https://trace.agent.datadoghq.com",
			},
			TracesConfig: TracesConfig{
				IgnoreResources:        []string{},
				PeerServiceAggregation: true,
				PeerTagsAggregation:    true,
				ComputeStatsBySpanKind: true,
			},
		},
		Logs: LogsConfig{
			TCPAddrConfig: confignet.TCPAddrConfig{
				Endpoint: "https://http-intake.logs.datadoghq.com",
			},
			UseCompression:   true,
			CompressionLevel: 6,
			BatchWait:        5,
		},

		HostMetadata: HostMetadataConfig{
			Enabled:        true,
			HostnameSource: HostnameSourceConfigOrSystem,
			ReporterPeriod: 30 * time.Minute,
		},
		HostnameDetectionTimeout: 25 * time.Second,
		HostnameDetection:        HostnameDetectionConfig{Detectors: DefaultHostnameDetectors()},
		OnlyMetadata:             false,
		OrchestratorExplorer: OrchestratorExplorerConfig{
			TCPAddrConfig: confignet.TCPAddrConfig{
				Endpoint: "https://orchestrator.datadoghq.com/api/v2/orchmanif",
			},
			Enabled: false,
		},
	}, cfg, "failed to create default config")

	assert.NoError(t, componenttest.CheckConfigStruct(cfg))
}

func TestCreateDefaultConfigMarshalRoundTrip(t *testing.T) {
	cfg := CreateDefaultConfig().(*Config)

	cm := confmap.New()
	require.NoError(t, cm.Marshal(cfg))
	assert.False(t, cm.IsSet("metrics::histograms::send_count_sum_metrics"))
	assert.True(t, cm.IsSet("metrics::histograms::send_aggregation_metrics"))
	assert.False(t, cm.IsSet("traces::peer_service_aggregation"))
	assert.True(t, cm.IsSet("traces::peer_tags_aggregation"))

	roundTrip := CreateDefaultConfig().(*Config)
	require.NoError(t, roundTrip.Unmarshal(cm))
	assert.True(t, roundTrip.Traces.PeerServiceAggregation)
	assert.Equal(t, cfg.Traces.PeerTagsAggregation, roundTrip.Traces.PeerTagsAggregation)
	assert.Equal(t, cfg.Metrics.HistConfig.SendAggregations, roundTrip.Metrics.HistConfig.SendAggregations)

	roundTripMap := confmap.New()
	require.NoError(t, roundTripMap.Marshal(roundTrip))
	assert.False(t, roundTripMap.IsSet("metrics::histograms::send_count_sum_metrics"))
	assert.True(t, roundTripMap.IsSet("metrics::histograms::send_aggregation_metrics"))
	assert.False(t, roundTripMap.IsSet("traces::peer_service_aggregation"))
	assert.True(t, roundTripMap.IsSet("traces::peer_tags_aggregation"))
}

var ddtype = component.MustNewType("datadog")

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	tests := []struct {
		id       component.ID
		expected component.Config
	}{
		{
			id: component.NewIDWithName(ddtype, "default"),
			expected: &Config{
				ClientConfig:  defaultClientConfig(),
				BackOffConfig: configretry.NewDefaultBackOffConfig(),
				QueueSettings: defaultQueueSettings(),
				API: APIConfig{
					Key:              "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					Site:             "datadoghq.com",
					FailOnInvalidKey: false,
				},

				Metrics: MetricsConfig{
					ExporterConfig: MetricsExporterConfig{
						InstrumentationScopeMetadataAsTags: true,
					},
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://api.datadoghq.com",
					},
					DeltaTTL: 3600,
					HistConfig: HistogramConfig{
						Mode:             "distributions",
						SendAggregations: false,
					},
					SumConfig: SumConfig{
						CumulativeMonotonicMode:        CumulativeMonotonicSumModeToDelta,
						InitialCumulativeMonotonicMode: InitialValueModeAuto,
					},
					SummaryConfig: SummaryConfig{
						Mode: SummaryModeGauges,
					},
				},

				Traces: TracesExporterConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://trace.agent.datadoghq.com",
					},
					TracesConfig: TracesConfig{
						IgnoreResources:        []string{},
						PeerServiceAggregation: true,
						PeerTagsAggregation:    true,
						ComputeStatsBySpanKind: true,
					},
				},
				Logs: LogsConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://http-intake.logs.datadoghq.com",
					},
					UseCompression:   true,
					CompressionLevel: 6,
					BatchWait:        5,
				},
				HostMetadata: HostMetadataConfig{
					Enabled:        true,
					HostnameSource: HostnameSourceConfigOrSystem,
					ReporterPeriod: 30 * time.Minute,
				},
				HostnameDetectionTimeout: 25 * time.Second,
				HostnameDetection:        HostnameDetectionConfig{Detectors: DefaultHostnameDetectors()},
				OnlyMetadata:             false,
				OrchestratorExplorer: OrchestratorExplorerConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://orchestrator.datadoghq.com/api/v2/orchmanif",
					},
					Enabled: false,
				},
			},
		},
		{
			id: component.NewIDWithName(ddtype, "api"),
			expected: &Config{
				ClientConfig:  defaultClientConfig(),
				BackOffConfig: configretry.NewDefaultBackOffConfig(),
				QueueSettings: defaultQueueSettings(),
				TagsConfig: TagsConfig{
					Hostname: "customhostname",
				},
				API: APIConfig{
					Key:              "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					Site:             "datadoghq.eu",
					FailOnInvalidKey: true,
				},
				Metrics: MetricsConfig{
					ExporterConfig: MetricsExporterConfig{
						InstrumentationScopeMetadataAsTags: true,
					},
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://api.datadoghq.eu",
					},
					DeltaTTL: 3600,
					HistConfig: HistogramConfig{
						Mode:             "distributions",
						SendAggregations: false,
					},
					SumConfig: SumConfig{
						CumulativeMonotonicMode:        CumulativeMonotonicSumModeToDelta,
						InitialCumulativeMonotonicMode: InitialValueModeAuto,
					},
					SummaryConfig: SummaryConfig{
						Mode: SummaryModeGauges,
					},
				},
				Traces: TracesExporterConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://trace.agent.datadoghq.eu",
					},
					TracesConfig: TracesConfig{
						SpanNameRemappings: map[string]string{
							"old_name1": "new_name1",
							"old_name2": "new_name2",
						},
						SpanNameAsResourceName: true,
						IgnoreResources:        []string{},
						PeerServiceAggregation: true,
						PeerTagsAggregation:    true,
						ComputeStatsBySpanKind: true,
					},
					TraceBuffer: 10,
				},
				Logs: LogsConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://http-intake.logs.datadoghq.eu",
					},
					UseCompression:   true,
					CompressionLevel: 6,
					BatchWait:        5,
				},
				OnlyMetadata: false,
				HostMetadata: HostMetadataConfig{
					Enabled:        true,
					HostnameSource: HostnameSourceConfigOrSystem,
					ReporterPeriod: 30 * time.Minute,
				},
				HostnameDetectionTimeout: 25 * time.Second,
				HostnameDetection:        HostnameDetectionConfig{Detectors: DefaultHostnameDetectors()},
				OrchestratorExplorer: OrchestratorExplorerConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://orchestrator.datadoghq.eu/api/v2/orchmanif",
					},
					Enabled: false,
				},
			},
		},
		{
			id: component.NewIDWithName(ddtype, "api2"),
			expected: &Config{
				ClientConfig:  defaultClientConfig(),
				BackOffConfig: configretry.NewDefaultBackOffConfig(),
				QueueSettings: defaultQueueSettings(),
				TagsConfig: TagsConfig{
					Hostname: "customhostname",
				},
				API: APIConfig{
					Key:              "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					Site:             "datadoghq.eu",
					FailOnInvalidKey: false,
				},
				Metrics: MetricsConfig{
					ExporterConfig: MetricsExporterConfig{
						InstrumentationScopeMetadataAsTags: true,
					},
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://api.datadoghq.test",
					},
					DeltaTTL: 3600,
					HistConfig: HistogramConfig{
						Mode:             "distributions",
						SendAggregations: false,
					},
					SumConfig: SumConfig{
						CumulativeMonotonicMode:        CumulativeMonotonicSumModeToDelta,
						InitialCumulativeMonotonicMode: InitialValueModeAuto,
					},
					SummaryConfig: SummaryConfig{
						Mode: SummaryModeGauges,
					},
				},
				Traces: TracesExporterConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://trace.agent.datadoghq.test",
					},
					TracesConfig: TracesConfig{
						SpanNameRemappings: map[string]string{
							"old_name3": "new_name3",
							"old_name4": "new_name4",
						},
						IgnoreResources:        []string{},
						PeerServiceAggregation: true,
						PeerTagsAggregation:    true,
						ComputeStatsBySpanKind: true,
					},
				},
				Logs: LogsConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://http-intake.logs.datadoghq.test",
					},
					UseCompression:   true,
					CompressionLevel: 6,
					BatchWait:        5,
				},
				HostMetadata: HostMetadataConfig{
					Enabled:        true,
					HostnameSource: HostnameSourceConfigOrSystem,
					Tags:           []string{"example:tag"},
					ReporterPeriod: 30 * time.Minute,
				},
				HostnameDetectionTimeout: 25 * time.Second,
				HostnameDetection:        HostnameDetectionConfig{Detectors: DefaultHostnameDetectors()},
				OrchestratorExplorer: OrchestratorExplorerConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://orchestrator.datadoghq.test/api/v2/orchmanif",
					},
					Enabled: false,
				},
			},
		},
		{
			id: component.NewIDWithName(ddtype, "customReporterPeriod"),
			expected: &Config{
				ClientConfig:  defaultClientConfig(),
				BackOffConfig: configretry.NewDefaultBackOffConfig(),
				QueueSettings: defaultQueueSettings(),
				API: APIConfig{
					Key:              "abc",
					Site:             "datadoghq.com",
					FailOnInvalidKey: false,
				},

				Metrics: MetricsConfig{
					ExporterConfig: MetricsExporterConfig{
						InstrumentationScopeMetadataAsTags: true,
					},
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://api.datadoghq.com",
					},
					DeltaTTL: 3600,
					HistConfig: HistogramConfig{
						Mode:             "distributions",
						SendAggregations: false,
					},
					SumConfig: SumConfig{
						CumulativeMonotonicMode:        CumulativeMonotonicSumModeToDelta,
						InitialCumulativeMonotonicMode: InitialValueModeAuto,
					},
					SummaryConfig: SummaryConfig{
						Mode: SummaryModeGauges,
					},
				},

				Traces: TracesExporterConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://trace.agent.datadoghq.com",
					},
					TracesConfig: TracesConfig{
						IgnoreResources:        []string{},
						ComputeStatsBySpanKind: true,
						PeerServiceAggregation: true,
						PeerTagsAggregation:    true,
					},
				},
				Logs: LogsConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://http-intake.logs.datadoghq.com",
					},
					UseCompression:   true,
					CompressionLevel: 6,
					BatchWait:        5,
				},
				HostMetadata: HostMetadataConfig{
					Enabled:        true,
					HostnameSource: HostnameSourceConfigOrSystem,
					ReporterPeriod: 10 * time.Minute,
				},
				HostnameDetectionTimeout: 25 * time.Second,
				HostnameDetection:        HostnameDetectionConfig{Detectors: DefaultHostnameDetectors()},
				OnlyMetadata:             false,
				OrchestratorExplorer: OrchestratorExplorerConfig{
					TCPAddrConfig: confignet.TCPAddrConfig{
						Endpoint: "https://orchestrator.datadoghq.com/api/v2/orchmanif",
					},
					Enabled: false,
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			cfg := CreateDefaultConfig()

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			assert.NoError(t, confmap.Validate(cfg))
			assert.Equal(t, tt.expected, cfg)
		})
	}
}

func TestOverrideEndpoints(t *testing.T) {
	tests := []struct {
		componentID                          string
		expectedSite                         string
		expectedMetricsEndpoint              string
		expectedTracesEndpoint               string
		expectedLogsEndpoint                 string
		expectedOrchestratorExplorerEndpoint string
	}{
		{
			componentID:                          "nositeandnoendpoints",
			expectedSite:                         "datadoghq.com",
			expectedMetricsEndpoint:              "https://api.datadoghq.com",
			expectedTracesEndpoint:               "https://trace.agent.datadoghq.com",
			expectedLogsEndpoint:                 "https://http-intake.logs.datadoghq.com",
			expectedOrchestratorExplorerEndpoint: "https://orchestrator.datadoghq.com/api/v2/orchmanif",
		},
		{
			componentID:                          "nositeandmetricsendpoint",
			expectedSite:                         "datadoghq.com",
			expectedMetricsEndpoint:              "metricsendpoint:1234",
			expectedTracesEndpoint:               "https://trace.agent.datadoghq.com",
			expectedLogsEndpoint:                 "https://http-intake.logs.datadoghq.com",
			expectedOrchestratorExplorerEndpoint: "https://orchestrator.datadoghq.com/api/v2/orchmanif",
		},
		{
			componentID:                          "nositeandtracesendpoint",
			expectedSite:                         "datadoghq.com",
			expectedMetricsEndpoint:              "https://api.datadoghq.com",
			expectedTracesEndpoint:               "tracesendpoint:1234",
			expectedLogsEndpoint:                 "https://http-intake.logs.datadoghq.com",
			expectedOrchestratorExplorerEndpoint: "https://orchestrator.datadoghq.com/api/v2/orchmanif",
		},
		{
			componentID:                          "nositeandlogsendpoint",
			expectedSite:                         "datadoghq.com",
			expectedMetricsEndpoint:              "https://api.datadoghq.com",
			expectedTracesEndpoint:               "https://trace.agent.datadoghq.com",
			expectedLogsEndpoint:                 "logsendpoint:1234",
			expectedOrchestratorExplorerEndpoint: "https://orchestrator.datadoghq.com/api/v2/orchmanif",
		},
		{
			componentID:                          "nositeandallendpoints",
			expectedSite:                         "datadoghq.com",
			expectedMetricsEndpoint:              "metricsendpoint:1234",
			expectedTracesEndpoint:               "tracesendpoint:1234",
			expectedLogsEndpoint:                 "logsendpoint:1234",
			expectedOrchestratorExplorerEndpoint: "orchestratorexplorerendpoint:1234",
		},

		{
			componentID:                          "siteandnoendpoints",
			expectedSite:                         "datadoghq.eu",
			expectedMetricsEndpoint:              "https://api.datadoghq.eu",
			expectedTracesEndpoint:               "https://trace.agent.datadoghq.eu",
			expectedLogsEndpoint:                 "https://http-intake.logs.datadoghq.eu",
			expectedOrchestratorExplorerEndpoint: "https://orchestrator.datadoghq.eu/api/v2/orchmanif",
		},
		{
			componentID:                          "siteandmetricsendpoint",
			expectedSite:                         "datadoghq.eu",
			expectedMetricsEndpoint:              "metricsendpoint:1234",
			expectedTracesEndpoint:               "https://trace.agent.datadoghq.eu",
			expectedLogsEndpoint:                 "https://http-intake.logs.datadoghq.eu",
			expectedOrchestratorExplorerEndpoint: "https://orchestrator.datadoghq.eu/api/v2/orchmanif",
		},
		{
			componentID:                          "siteandtracesendpoint",
			expectedSite:                         "datadoghq.eu",
			expectedMetricsEndpoint:              "https://api.datadoghq.eu",
			expectedTracesEndpoint:               "tracesendpoint:1234",
			expectedLogsEndpoint:                 "https://http-intake.logs.datadoghq.eu",
			expectedOrchestratorExplorerEndpoint: "https://orchestrator.datadoghq.eu/api/v2/orchmanif",
		},
		{
			componentID:                          "siteandallendpoints",
			expectedSite:                         "datadoghq.eu",
			expectedMetricsEndpoint:              "metricsendpoint:1234",
			expectedTracesEndpoint:               "tracesendpoint:1234",
			expectedLogsEndpoint:                 "logsendpoint:1234",
			expectedOrchestratorExplorerEndpoint: "orchestratorexplorerendpoint:1234",
		},
		{
			componentID:                          "siteandorchestratorexplorerendpoint",
			expectedSite:                         "datadoghq.eu",
			expectedMetricsEndpoint:              "https://api.datadoghq.eu",
			expectedTracesEndpoint:               "https://trace.agent.datadoghq.eu",
			expectedLogsEndpoint:                 "https://http-intake.logs.datadoghq.eu",
			expectedOrchestratorExplorerEndpoint: "orchestratorexplorerendpoint:1234",
		},
	}

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "unmarshal.yaml"))
	require.NoError(t, err)

	for _, testInstance := range tests {
		t.Run(testInstance.componentID, func(t *testing.T) {
			cfg := CreateDefaultConfig()
			sub, err := cm.Sub(component.NewIDWithName(ddtype, testInstance.componentID).String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			componentCfg, ok := cfg.(*Config)
			require.True(t, ok, "component.Config is not a Datadog exporter config (wrong ID?)")
			assert.Equal(t, testInstance.expectedSite, componentCfg.API.Site)
			assert.Equal(t, testInstance.expectedMetricsEndpoint, componentCfg.Metrics.Endpoint)
			assert.Equal(t, testInstance.expectedTracesEndpoint, componentCfg.Traces.Endpoint)
			assert.Equal(t, testInstance.expectedLogsEndpoint, componentCfg.Logs.Endpoint)
		})
	}
}
