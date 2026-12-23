// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter

import (
	"compress/gzip"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadata"
)

func TestConfig(t *testing.T) {
	t.Parallel()

	defaultCfg := createDefaultConfig()
	defaultCfg.(*Config).Endpoints = []string{"https://elastic.example.com:9200"}

	defaultLogstashFormatCfg := createDefaultConfig()
	defaultLogstashFormatCfg.(*Config).Endpoints = []string{"http://localhost:9200"}
	defaultLogstashFormatCfg.(*Config).LogstashFormat.Enabled = true

	defaultCompression := configcompression.TypeGzip

	tests := []struct {
		configFile string
		id         component.ID
		expected   component.Config
	}{
		{
			id:         component.NewIDWithName(metadata.Type, ""),
			configFile: "config.yaml",
			expected:   defaultCfg,
		},
		{
			configFile: "config.yaml",
			id:         component.NewIDWithName(metadata.Type, "trace"),
			expected: &Config{
				QueueBatchConfig: configoptional.Some(func() exporterhelper.QueueBatchConfig {
					qs := exporterhelper.NewDefaultQueueConfig()
					qs.QueueSize = 10
					qs.BlockOnOverflow = true
					batch := qs.Batch.GetOrInsertDefault()
					batch.FlushTimeout = 10 * time.Second
					batch.Sizer = exporterhelper.RequestSizerTypeBytes
					batch.MinSize = 1000000
					batch.MaxSize = 5000000
					return qs
				}()),
				Endpoints: []string{
					"https://elastic.example.com:9200",
				},
				TracesIndex: "trace_index",
				LogsDynamicID: DynamicIDSettings{
					Enabled: false,
				},
				TracesDynamicID: DynamicIDSettings{
					Enabled: false,
				},
				LogsDynamicPipeline: DynamicPipelineSettings{
					Enabled: false,
				},
				Pipeline: "mypipeline",
				ClientConfig: withDefaultHTTPClientConfig(func(cfg *confighttp.ClientConfig) {
					cfg.Timeout = 2 * time.Minute
					cfg.Headers = configopaque.MapList{
						{Name: "myheader", Value: "test"},
					}
					cfg.Compression = defaultCompression
					cfg.CompressionParams.Level = gzip.BestSpeed
				},
				),
				Authentication: AuthenticationSettings{
					User:     "elastic",
					Password: "search",
					APIKey:   "AvFsEiPs==",
				},
				Discovery: DiscoverySettings{
					OnStart: true,
				},
				Retry: RetrySettings{
					Enabled:         true,
					MaxRetries:      5,
					InitialInterval: 100 * time.Millisecond,
					MaxInterval:     1 * time.Minute,
					RetryOnStatus: []int{
						http.StatusTooManyRequests,
						http.StatusInternalServerError,
					},
					RetryOnDocumentStatus: []int{
						http.StatusTooManyRequests,
						http.StatusInternalServerError,
						http.StatusBadGateway,
						http.StatusServiceUnavailable,
						http.StatusGatewayTimeout,
					},
				},
				Mapping: MappingsSettings{
					AllowedModes: []string{
						"bodymap",
						"ecs",
						"none",
						"otel",
						"raw",
					},
				},
				LogstashFormat: LogstashFormatSettings{
					Enabled:         false,
					PrefixSeparator: "-",
					DateFormat:      "%Y.%m.%d",
				},
				TelemetrySettings: TelemetrySettings{
					LogFailedDocsInputRateLimit: time.Second,
				},
				VersionDetection: VersionDetectionSettings{
					Enabled: true,
				},
				LoadBalance: LoadBalanceSettings{Enabled: true},
			},
		},
		{
			id:         component.NewIDWithName(metadata.Type, "log"),
			configFile: "config.yaml",
			expected: &Config{
				QueueBatchConfig: configoptional.Some(func() exporterhelper.QueueBatchConfig {
					qs := exporterhelper.NewDefaultQueueConfig()
					qs.QueueSize = 10
					qs.BlockOnOverflow = true
					batch := qs.Batch.GetOrInsertDefault()
					batch.FlushTimeout = 10 * time.Second
					batch.Sizer = exporterhelper.RequestSizerTypeBytes
					batch.MinSize = 1000000
					batch.MaxSize = 5000000
					return qs
				}()),
				Endpoints: []string{"http://localhost:9200"},
				LogsIndex: "my_log_index",
				LogsDynamicID: DynamicIDSettings{
					Enabled: false,
				},
				TracesDynamicID: DynamicIDSettings{
					Enabled: false,
				},
				LogsDynamicPipeline: DynamicPipelineSettings{
					Enabled: false,
				},
				Pipeline: "mypipeline",
				ClientConfig: withDefaultHTTPClientConfig(func(cfg *confighttp.ClientConfig) {
					cfg.Timeout = 2 * time.Minute
					cfg.Headers = configopaque.MapList{
						{Name: "myheader", Value: "test"},
					}
					cfg.Compression = defaultCompression
					cfg.CompressionParams.Level = gzip.BestSpeed
				}),
				Authentication: AuthenticationSettings{
					User:     "elastic",
					Password: "search",
					APIKey:   "AvFsEiPs==",
				},
				Discovery: DiscoverySettings{
					OnStart: true,
				},
				Retry: RetrySettings{
					Enabled:         true,
					MaxRetries:      5,
					InitialInterval: 100 * time.Millisecond,
					MaxInterval:     1 * time.Minute,
					RetryOnStatus:   []int{http.StatusTooManyRequests, http.StatusInternalServerError},
					RetryOnDocumentStatus: []int{
						http.StatusTooManyRequests,
						http.StatusInternalServerError,
						http.StatusBadGateway,
						http.StatusServiceUnavailable,
						http.StatusGatewayTimeout,
					},
				},
				Mapping: MappingsSettings{
					AllowedModes: []string{"bodymap", "ecs", "none", "otel", "raw"},
				},
				LogstashFormat: LogstashFormatSettings{
					Enabled:         false,
					PrefixSeparator: "-",
					DateFormat:      "%Y.%m.%d",
				},
				TelemetrySettings: TelemetrySettings{
					LogFailedDocsInputRateLimit: time.Second,
				},
				VersionDetection: VersionDetectionSettings{
					Enabled: true,
				},
				LoadBalance: LoadBalanceSettings{Enabled: true},
			},
		},
		{
			id:         component.NewIDWithName(metadata.Type, "metric"),
			configFile: "config.yaml",
			expected: &Config{
				QueueBatchConfig: configoptional.Some(func() exporterhelper.QueueBatchConfig {
					qs := exporterhelper.NewDefaultQueueConfig()
					qs.QueueSize = 10
					qs.BlockOnOverflow = true
					batch := qs.Batch.GetOrInsertDefault()
					batch.FlushTimeout = 10 * time.Second
					batch.Sizer = exporterhelper.RequestSizerTypeBytes
					batch.MinSize = 1000000
					batch.MaxSize = 5000000
					return qs
				}()),
				Endpoints:    []string{"http://localhost:9200"},
				MetricsIndex: "my_metric_index",
				LogsDynamicID: DynamicIDSettings{
					Enabled: false,
				},
				TracesDynamicID: DynamicIDSettings{
					Enabled: false,
				},
				LogsDynamicPipeline: DynamicPipelineSettings{
					Enabled: false,
				},
				Pipeline: "mypipeline",
				ClientConfig: withDefaultHTTPClientConfig(func(cfg *confighttp.ClientConfig) {
					cfg.Timeout = 2 * time.Minute
					cfg.Headers = configopaque.MapList{
						{Name: "myheader", Value: "test"},
					}
					cfg.Compression = defaultCompression
					cfg.CompressionParams.Level = gzip.BestSpeed
				}),
				Authentication: AuthenticationSettings{
					User:     "elastic",
					Password: "search",
					APIKey:   "AvFsEiPs==",
				},
				Discovery: DiscoverySettings{
					OnStart: true,
				},
				Retry: RetrySettings{
					Enabled:         true,
					MaxRetries:      5,
					InitialInterval: 100 * time.Millisecond,
					MaxInterval:     1 * time.Minute,
					RetryOnStatus:   []int{http.StatusTooManyRequests, http.StatusInternalServerError},
					RetryOnDocumentStatus: []int{
						http.StatusTooManyRequests,
						http.StatusInternalServerError,
						http.StatusBadGateway,
						http.StatusServiceUnavailable,
						http.StatusGatewayTimeout,
					},
				},
				Mapping: MappingsSettings{
					AllowedModes: []string{"bodymap", "ecs", "none", "otel", "raw"},
				},
				LogstashFormat: LogstashFormatSettings{
					Enabled:         false,
					PrefixSeparator: "-",
					DateFormat:      "%Y.%m.%d",
				},
				TelemetrySettings: TelemetrySettings{
					LogFailedDocsInputRateLimit: time.Second,
				},
				VersionDetection: VersionDetectionSettings{
					Enabled: true,
				},
				LoadBalance: LoadBalanceSettings{Enabled: true},
			},
		},
		{
			id:         component.NewIDWithName(metadata.Type, "logstash_format"),
			configFile: "config.yaml",
			expected:   defaultLogstashFormatCfg,
		},
		{
			id:         component.NewIDWithName(metadata.Type, "cloudid"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.CloudID = "foo:YmFyLmNsb3VkLmVzLmlvJGFiYzEyMyRkZWY0NTY="
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "confighttp_endpoint"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "compression_none"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"

				cfg.ClientConfig.Compression = "none"
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "compression_gzip"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"

				cfg.ClientConfig.Compression = "gzip"
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "include_source_on_error"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"
				includeSource := true
				cfg.IncludeSourceOnError = &includeSource
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "metadata_keys"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"

				cfg.MetadataKeys = []string{"x-test-1", "x-test-2"}
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "sendingqueue_disabled"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"

				cfg.QueueBatchConfig = configoptional.None[exporterhelper.QueueBatchConfig]()
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "sendingqueue_enabled"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"

				cfg.QueueBatchConfig.Get().NumConsumers = 100
				batch := cfg.QueueBatchConfig.Get().Batch.GetOrInsertDefault()
				batch.Sizer = exporterhelper.RequestSizerTypeItems
				batch.FlushTimeout = time.Second
				batch.MinSize = 1000
				batch.MaxSize = 5000
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "suppress_conflict_errors"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"

				cfg.SuppressConflictErrors = true
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "retry_on_document_status"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"
				cfg.Retry.RetryOnStatus = []int{http.StatusTooManyRequests, http.StatusInternalServerError}
				cfg.Retry.RetryOnDocumentStatus = []int{http.StatusBadRequest, http.StatusConflict}
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "retry_on_document_status_empty"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "https://elastic.example.com:9200"
				cfg.Retry.RetryOnStatus = []int{http.StatusTooManyRequests, http.StatusInternalServerError}
				cfg.Retry.RetryOnDocumentStatus = []int{}
			}),
		},
		{
			id:         component.NewIDWithName(metadata.Type, "loadbalance_disabled"),
			configFile: "config.yaml",
			expected: withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{"https://primary.example.com:9200", "https://secondary.example.com:9200"}
				cfg.LoadBalance.Enabled = false
			}),
		},
	}

	for _, tt := range tests {
		t.Run(strings.ReplaceAll(tt.id.String(), "/", "_"), func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			cm, err := confmaptest.LoadConf(filepath.Join("testdata", tt.configFile))
			require.NoError(t, err)

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			assert.NoError(t, confmap.Validate(cfg))

			assert.Equal(t, tt.expected, cfg)
		})
	}
}

func TestConfigRejectsRemovedBatchSettings(t *testing.T) {
	t.Parallel()

	tests := map[string]map[string]any{
		"flush": {
			"flush": map[string]any{
				"bytes":    1001,
				"interval": "11s",
			},
		},
		"num_workers": {
			"num_workers": 11,
		},
	}

	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := createDefaultConfig()
			err := confmap.NewFromStringMap(input).Unmarshal(cfg)
			require.ErrorContains(t, err, "has invalid keys: "+name+", use sending_queue instead")
		})
	}
}

// TestConfig_Validate tests the error cases of Config.Validate.
//
// Successful validation should be covered by TestConfig above.
func TestConfig_Validate(t *testing.T) {
	tests := map[string]struct {
		config *Config
		err    string
	}{
		"no endpoints": {
			config: withDefaultConfig(),
			err:    "exactly one of [endpoint, endpoints, cloudid] must be specified",
		},
		"empty endpoint": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{""}
			}),
			err: `invalid endpoint "": endpoint must not be empty`,
		},
		"invalid endpoint": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{"*:!"}
			}),
			err: `invalid endpoint "*:!": parse "*:!": first path segment in URL cannot contain colon`,
		},
		"invalid cloudid": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.CloudID = "invalid"
			}),
			err: `invalid CloudID "invalid"`,
		},
		"invalid decoded cloudid": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.CloudID = "foo:YWJj"
			}),
			err: `invalid decoded CloudID "abc"`,
		},
		"endpoints and cloudid both set": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{"http://test:9200"}
				cfg.CloudID = "foo:YmFyLmNsb3VkLmVzLmlvJGFiYzEyMyRkZWY0NTY="
			}),
			err: "exactly one of [endpoint, endpoints, cloudid] must be specified",
		},
		"endpoint and endpoints both set": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.ClientConfig.Endpoint = "http://test:9200"
				cfg.Endpoints = []string{"http://test:9200"}
			}),
			err: "exactly one of [endpoint, endpoints, cloudid] must be specified",
		},
		"invalid allowed mapping modes": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{"http://test:9200"}
				cfg.Mapping.AllowedModes = []string{"foo"}
			}),
			err: `unknown allowed mapping mode name "foo"`,
		},
		"invalid scheme": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{"without_scheme"}
			}),
			err: `invalid endpoint "without_scheme": invalid scheme "", expected "http" or "https"`,
		},
		"compression unsupported": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{"http://test:9200"}
				cfg.ClientConfig.Compression = configcompression.TypeSnappy
			}),
			err: `compression must be one of [none, gzip]`,
		},
		"duplicate metadata_keys specified": {
			config: withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{"http://test:9200"}
				cfg.MetadataKeys = []string{"x-test-1", "x-test-2", "x-test-1"}
			}),
			err: `metadata_keys must be case-insenstive and unique, found duplicate: x-test-1`,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.ErrorContains(t, confmap.Validate(tt.config), tt.err)
		})
	}
}

func TestConfig_Validate_Environment(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		t.Setenv("ELASTICSEARCH_URL", "http://test:9200")
		config := withDefaultConfig()
		err := confmap.Validate(config)
		require.NoError(t, err)
	})
	t.Run("invalid", func(t *testing.T) {
		t.Setenv("ELASTICSEARCH_URL", "http://valid:9200, *:!")
		config := withDefaultConfig()
		err := confmap.Validate(config)
		assert.ErrorContains(t, err, `invalid endpoint "*:!": parse "*:!": first path segment in URL cannot contain colon`)
	})
}

func TestConfig_Validate_RedactsEndpointCredentials(t *testing.T) {
	tests := map[string]struct {
		endpoint string
		err      string
	}{
		"invalid scheme": {
			endpoint: "htp://elastic:s3cr3t@test:9200",
			err:      `invalid endpoint "htp://xxxxx@test:9200": invalid scheme "htp", expected "http" or "https"`,
		},
		"missing scheme": {
			endpoint: "elastic:s3cr3t@test:9200",
			err:      `invalid endpoint "xxxxx@test:9200": invalid scheme "elastic", expected "http" or "https"`,
		},
		"invalid port": {
			endpoint: "http://elastic:s3cr3t@test:92oo",
			err:      `invalid endpoint "http://xxxxx@test:92oo": endpoint is not a valid URL`,
		},
		"unescaped password": {
			endpoint: "http://elastic:s3cr3t/%zz@test:9200",
			err:      `invalid endpoint "http://xxxxx@test:9200": endpoint is not a valid URL`,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := confmap.Validate(withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{tt.endpoint}
			}))
			require.ErrorContains(t, err, tt.err)
			assert.NotContains(t, err.Error(), "s3cr3t")
		})
	}
}

func TestRedactEndpoint(t *testing.T) {
	for endpoint, expected := range map[string]string{
		"":                                     "",
		"http://test:9200":                     "http://test:9200",
		"https://elastic@test:9200/":           "https://xxxxx@test:9200/",
		"https://elastic:s3cr3t@test:9200":     "https://xxxxx@test:9200",
		"https://elastic:s3://cr3t@test:9200":  "https://xxxxx@test:9200",
		"https://elastic:s3cr@3t@test:9200":    "https://xxxxx@test:9200",
		"https://elastic:123/s3cr3t@test:9200": "https://xxxxx@test:9200",
		"http:elastic:s3cr3t@test:9200":        "xxxxx@test:9200",
		"elastic:s3://cr3t@test:9200":          "xxxxx@test:9200",
	} {
		assert.Equal(t, expected, redactEndpoint(endpoint), endpoint)
	}
}

func TestParseCloudID(t *testing.T) {
	tests := map[string]struct {
		input       string
		expectedURL string
		expectError bool
	}{
		"valid cloudid with multiple dollar signs": {
			input:       "foo:YmFyLmNsb3VkLmVzLmlvJGFiYzEyMyRkZWY0NTY=",
			expectedURL: "https://abc123.bar.cloud.es.io",
			expectError: false,
		},
		"valid cloudid with two parts": {
			input:       "test:ZG9tYWluLmNvbSRlcy1pZA==",
			expectedURL: "https://es-id.domain.com",
			expectError: false,
		},
		"missing colon": {
			input:       "invalid",
			expectError: true,
		},
		"invalid base64": {
			input:       "test:!!!invalid!!!",
			expectError: true,
		},
		"missing dollar sign": {
			input:       "test:YWJj",
			expectError: true,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			url, err := parseCloudID(tt.input)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expectedURL, url.String())
			}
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

func withDefaultHTTPClientConfig(fns ...func(config *confighttp.ClientConfig)) confighttp.ClientConfig {
	cfg := confighttp.NewDefaultClientConfig()
	for _, fn := range fns {
		fn(&cfg)
	}
	return cfg
}
