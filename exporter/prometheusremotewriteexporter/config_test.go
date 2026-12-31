// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewriteexporter

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/cenkalti/backoff/v7"
	remoteapi "github.com/prometheus/client_golang/exp/api/remote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry"
)

// TestLoadConfig subtests mutate global feature gates and must run serially.
func TestLoadConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	clientConfigWithoutHeaders := confighttp.NewDefaultClientConfig()
	clientConfigWithoutHeaders.Endpoint = "localhost:8888"
	clientConfigWithoutHeaders.TLS = configtls.ClientConfig{
		Config: configtls.Config{
			CAFile: "/var/lib/mycert.pem", // This is subject to change, but currently I have no idea what else to put here lol
		},
		Insecure: false,
	}
	clientConfigWithoutHeaders.ReadBufferSize = 0
	clientConfigWithoutHeaders.WriteBufferSize = 512 * 1024
	clientConfigWithoutHeaders.Timeout = 5 * time.Second

	clientConfigWithHeaders := clientConfigWithoutHeaders
	clientConfigWithHeaders.Headers = configopaque.MapList{
		{Name: "Prometheus-Remote-Write-Version", Value: "0.1.0"},
		{Name: "X-Scope-OrgID", Value: "234"},
	}
	tests := []struct {
		id                             component.ID
		expected                       component.Config
		errorMessage                   string
		enableSendingRW2               bool
		disableResourceToTelemetryGate bool
	}{
		{
			id: component.NewIDWithName(metadata.Type, ""),
			expected: func() *Config {
				cfg := createDefaultConfig().(*Config)
				cfg.ClientConfig = confighttp.ClientConfig{}
				return cfg
			}(),
		},
		{
			id:                             component.NewIDWithName(metadata.Type, "2"),
			disableResourceToTelemetryGate: true,
			expected: &Config{
				MaxBatchSizeBytes:          3000000,
				MaxBatchRequestParallelism: new(10),
				TimeoutSettings:            exporterhelper.NewDefaultTimeoutConfig(),
				BackOffConfig: configretry.BackOffConfig{
					Enabled:             true,
					InitialInterval:     10 * time.Second,
					MaxInterval:         1 * time.Minute,
					MaxElapsedTime:      10 * time.Minute,
					RandomizationFactor: backoff.DefaultRandomizationFactor,
					Multiplier:          backoff.DefaultMultiplier,
				},
				RemoteWriteQueue: RemoteWriteQueue{
					Enabled:      true,
					QueueSize:    2000,
					NumConsumers: 10,
				},
				TranslationStrategy: underscoreEscapingWithSuffixes,
				Namespace:           "test-space",
				ExternalLabels:      map[string]string{"key1": "value1", "key2": "value2"},
				ClientConfig:        confighttp.ClientConfig{},
				HTTP:                clientConfigWithHeaders,
				flatHTTPClientKeys:  []string{"endpoint", "headers", "tls", "write_buffer_size"},
				//nolint:staticcheck // test deprecated field
				ResourceToTelemetrySettings: resourcetotelemetry.Config{Enabled: true},
				TargetInfo: TargetInfo{
					Enabled: true,
				},
				RemoteWriteProtoMsg: remoteapi.WriteV1MessageType,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "translation_strategy"),
			expected: &Config{
				MaxBatchSizeBytes:          3000000,
				MaxBatchRequestParallelism: nil,
				TimeoutSettings:            exporterhelper.NewDefaultTimeoutConfig(),
				BackOffConfig: configretry.BackOffConfig{
					Enabled:             true,
					InitialInterval:     50 * time.Millisecond,
					RandomizationFactor: 0.5,
					Multiplier:          1.5,
					MaxInterval:         30 * time.Second,
					MaxElapsedTime:      5 * time.Minute,
				},
				RemoteWriteQueue: RemoteWriteQueue{
					Enabled:      true,
					QueueSize:    10000,
					NumConsumers: 5,
				},
				ExternalLabels:      map[string]string{},
				TranslationStrategy: "NoTranslation",
				ClientConfig:        confighttp.ClientConfig{},
				HTTP: func() confighttp.ClientConfig {
					cc := confighttp.NewDefaultClientConfig()
					cc.Endpoint = "localhost:8888"
					cc.WriteBufferSize = 512 * 1024
					cc.Timeout = 5 * time.Second
					return cc
				}(),
				RemoteWriteProtoMsg: remoteapi.WriteV2MessageType,
				flatHTTPClientKeys:  []string{"endpoint"},
				TargetInfo: TargetInfo{
					Enabled: true,
				},
			},
			enableSendingRW2: true,
		},

		{
			id:           component.NewIDWithName(metadata.Type, "negative_queue_size"),
			errorMessage: "remote write queue size can't be negative",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "negative_num_consumers"),
			errorMessage: "remote write consumer number can't be negative",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "less_than_1_max_batch_request_parallelism"),
			errorMessage: "max_batch_request_parallelism can't be set to below 1",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "non_snappy_compression_type"),
			errorMessage: "compression type must be snappy",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "unknown_protobuf_message"),
			errorMessage: "unknown type for remote write protobuf message io.prometheus.write.v4.Request, supported: prometheus.WriteRequest, io.prometheus.write.v2.Request",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "invalid_translation_strategy"),
			errorMessage: "invalid translation_strategy: invalid_strategy",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "v1_no_utf8"),
			errorMessage: "translation strategy NoUTF8EscapingWithSuffixes requires Prometheus Remote Write 2.0",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "v1_no_translation"),
			errorMessage: "translation strategy NoTranslation requires Prometheus Remote Write 2.0",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "reserved_metadata_keys"),
			errorMessage: "include_metadata_keys entry \"content-type\" collides with a reserved remote write header",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "negative_max_batch_size_bytes"),
			errorMessage: "max_batch_size_bytes must be greater than 0",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "negative_wal_segment_cache_size"),
			errorMessage: "wal.segment_cache_size can't be negative",
		},
		{
			id: component.NewIDWithName(metadata.Type, "include_metadata_keys"),
			expected: &Config{
				MaxBatchSizeBytes:          3000000,
				MaxBatchRequestParallelism: nil,
				TimeoutSettings:            exporterhelper.NewDefaultTimeoutConfig(),
				BackOffConfig: configretry.BackOffConfig{
					Enabled:             true,
					InitialInterval:     50 * time.Millisecond,
					RandomizationFactor: 0.5,
					Multiplier:          1.5,
					MaxInterval:         30 * time.Second,
					MaxElapsedTime:      5 * time.Minute,
				},
				RemoteWriteQueue: RemoteWriteQueue{
					Enabled:      true,
					QueueSize:    1000,
					NumConsumers: 5,
				},
				IncludeMetadataKeys: []string{"target-id", "x-org-id"},
				ExternalLabels:      map[string]string{},
				TranslationStrategy: underscoreEscapingWithSuffixes,
				ClientConfig:        confighttp.ClientConfig{},
				HTTP: func() confighttp.ClientConfig {
					cc := confighttp.NewDefaultClientConfig()
					cc.Endpoint = "localhost:8888"
					cc.WriteBufferSize = 512 * 1024
					cc.Timeout = 5 * time.Second
					return cc
				}(),
				RemoteWriteProtoMsg: remoteapi.WriteV1MessageType,
				flatHTTPClientKeys:  []string{"endpoint"},
				TargetInfo: TargetInfo{
					Enabled: true,
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "resource_constant_labels"),
			expected: func() component.Config {
				cfg := createDefaultConfig().(*Config)
				cfg.ClientConfig = confighttp.ClientConfig{}
				cfg.HTTP.Endpoint = "localhost:8888"
				cfg.flatHTTPClientKeys = []string{"endpoint"}
				cfg.ResourceConstantLabels = resourcetotelemetry.Config{
					Included: []string{"service*"},
					Excluded: []string{"service.attr1"},
				}
				return cfg
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			if tt.enableSendingRW2 {
				defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusremotewritexporterEnableSendingRW2FeatureGate, true)()
			}
			if tt.disableResourceToTelemetryGate {
				defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusremotewriteDisableResourceToTelemetryConversionFeatureGate, false)()
			}

			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			if tt.expected == nil {
				assert.ErrorContains(t, confmap.Validate(cfg), tt.errorMessage)
				return
			}
			assert.NoError(t, confmap.Validate(cfg))
			assert.Equal(t, tt.expected, cfg)
		})
	}
}

func TestWALSegmentCacheSizeConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "wal_segment_cache_size").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	require.True(t, cfg.(*Config).WAL.HasValue())
	assert.Equal(t, 10, cfg.(*Config).WAL.Get().SegmentCacheSize)
}

func TestDisabledQueue(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "disabled_queue").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	assert.False(t, cfg.(*Config).RemoteWriteQueue.Enabled)
}

func TestDisabledTargetInfo(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "disabled_target_info").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	assert.False(t, cfg.(*Config).TargetInfo.Enabled)
}

func TestHTTPOverridesFlatConfig(t *testing.T) {
	flatEndpoint := "http://flat.example.com"
	httpEndpoint := "http://http.example.com"
	flatTimeout := 15 * time.Second
	httpTimeout := 10 * time.Second

	testCases := []struct {
		name                string
		featureGateEnabled  bool
		conf                map[string]any
		wantErr             string
		wantEndpoint        string
		wantTimeout         time.Duration
		wantExporterTimeout time.Duration
		checkExporterZero   bool
		checkDefaults       bool
	}{
		{
			name:               "gate disabled, flat endpoint with http block rejected",
			featureGateEnabled: false,
			conf: map[string]any{
				"endpoint": flatEndpoint,
				"timeout":  flatTimeout.String(),
				"http": map[string]any{
					"endpoint": httpEndpoint,
				},
			},
			wantErr: "top-level HTTP client settings (endpoint) cannot be combined with the 'http' block",
		},
		{
			name:               "gate disabled, partial http block with flat endpoint rejected",
			featureGateEnabled: false,
			conf: map[string]any{
				"endpoint": flatEndpoint,
				"http": map[string]any{
					"headers": map[string]any{
						"Authorization": "ApiKey token",
					},
				},
			},
			wantErr: "top-level HTTP client settings (endpoint) cannot be combined with the 'http' block",
		},
		{
			name:               "gate disabled, flat headers with http endpoint rejected",
			featureGateEnabled: false,
			conf: map[string]any{
				"headers": map[string]any{
					"Authorization": "ApiKey token",
				},
				"http": map[string]any{
					"endpoint": httpEndpoint,
				},
			},
			wantErr: "top-level HTTP client settings (headers) cannot be combined with the 'http' block",
		},
		{
			name:               "gate disabled, timeout syncs to http block without flat settings",
			featureGateEnabled: false,
			conf: map[string]any{
				"timeout": flatTimeout.String(),
				"http": map[string]any{
					"endpoint": httpEndpoint,
				},
			},
			wantEndpoint:        httpEndpoint,
			wantTimeout:         flatTimeout,
			wantExporterTimeout: flatTimeout,
			checkDefaults:       true,
		},
		{
			name:               "gate disabled, http.timeout set without timeout",
			featureGateEnabled: false,
			conf: map[string]any{
				"http": map[string]any{
					"endpoint": httpEndpoint,
					"timeout":  httpTimeout.String(),
				},
			},
			wantEndpoint: httpEndpoint,
			wantTimeout:  httpTimeout,
			// The exporter timeout follows http.timeout when only http.timeout is set.
			wantExporterTimeout: httpTimeout,
		},
		{
			name:               "gate disabled, timeout and http.timeout both set",
			featureGateEnabled: false,
			conf: map[string]any{
				"timeout": flatTimeout.String(),
				"http": map[string]any{
					"endpoint": httpEndpoint,
					"timeout":  httpTimeout.String(),
				},
			},
			wantEndpoint:        httpEndpoint,
			wantTimeout:         httpTimeout,
			wantExporterTimeout: flatTimeout,
		},
		{
			name:               "gate disabled, neither timeout set",
			featureGateEnabled: false,
			conf: map[string]any{
				"http": map[string]any{
					"endpoint": httpEndpoint,
				},
			},
			wantEndpoint:        httpEndpoint,
			wantTimeout:         getDefaultHTTPClientConfig().Timeout,
			wantExporterTimeout: exporterhelper.NewDefaultTimeoutConfig().Timeout,
		},
		{
			name:               "gate disabled, timeout 0 leaves http.timeout at its default",
			featureGateEnabled: false,
			conf: map[string]any{
				"timeout": "0s",
				"http": map[string]any{
					"endpoint": httpEndpoint,
				},
			},
			wantEndpoint:        httpEndpoint,
			wantTimeout:         getDefaultHTTPClientConfig().Timeout,
			wantExporterTimeout: 0,
			checkExporterZero:   true,
		},
		{
			name:               "gate disabled, http.timeout 0 leaves timeout at its default",
			featureGateEnabled: false,
			conf: map[string]any{
				"http": map[string]any{
					"endpoint": httpEndpoint,
					"timeout":  "0s",
				},
			},
			wantEndpoint:        httpEndpoint,
			wantTimeout:         0,
			wantExporterTimeout: exporterhelper.NewDefaultTimeoutConfig().Timeout,
		},
		{
			name:               "gate enabled, timeout is not a flat HTTP setting",
			featureGateEnabled: true,
			conf: map[string]any{
				"timeout": flatTimeout.String(),
				"http": map[string]any{
					"endpoint": httpEndpoint,
				},
			},
			wantEndpoint:        httpEndpoint,
			wantTimeout:         flatTimeout,
			wantExporterTimeout: flatTimeout,
		},
		{
			name:               "gate disabled, http block unset keeps flat",
			featureGateEnabled: false,
			conf: map[string]any{
				"endpoint": flatEndpoint,
				"timeout":  flatTimeout.String(),
			},
			wantEndpoint: flatEndpoint,
			wantTimeout:  flatTimeout,
		},
		{
			name:               "gate enabled, http block set without flat",
			featureGateEnabled: true,
			conf: map[string]any{
				"http": map[string]any{
					"endpoint": httpEndpoint,
					"timeout":  httpTimeout.String(),
				},
			},
			wantEndpoint:  httpEndpoint,
			wantTimeout:   httpTimeout,
			checkDefaults: true,
		},
		{
			name:               "gate disabled, conflicting keys reported in deterministic order",
			featureGateEnabled: false,
			conf: map[string]any{
				"tls": map[string]any{
					"insecure": true,
				},
				"endpoint": flatEndpoint,
				"headers": map[string]any{
					"X-Test": "value",
				},
				"http": map[string]any{
					"endpoint": httpEndpoint,
				},
			},
			wantErr: "top-level HTTP client settings (endpoint, headers, tls) cannot be combined with the 'http' block",
		},
		{
			name:               "gate disabled, newly derived keys rejected with http block",
			featureGateEnabled: false,
			conf: map[string]any{
				"keepalive": map[string]any{
					"max_idle_conns": 10,
				},
				"response_body": map[string]any{
					"max_size": 1048576,
				},
				"http": map[string]any{
					"endpoint": httpEndpoint,
				},
			},
			wantErr: "top-level HTTP client settings (keepalive, response_body) cannot be combined with the 'http' block",
		},
		{
			name:               "gate enabled, flat settings rejected even when http is set",
			featureGateEnabled: true,
			conf: map[string]any{
				"endpoint": flatEndpoint,
				"http": map[string]any{
					"endpoint": httpEndpoint,
					"timeout":  httpTimeout.String(),
				},
			},
			wantErr: "top-level HTTP client settings are not allowed",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusremotewritexporterRemoveTopLevelHTTPSettingsFeatureGate, tc.featureGateEnabled)()

			cfg := createDefaultConfig().(*Config)
			err := confmap.NewFromStringMap(tc.conf).Unmarshal(cfg)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantEndpoint, cfg.HTTP.Endpoint)
			require.Equal(t, tc.wantTimeout, cfg.HTTP.Timeout)
			if tc.wantExporterTimeout != 0 || tc.checkExporterZero {
				require.Equal(t, tc.wantExporterTimeout, cfg.TimeoutSettings.Timeout)
			}
			if tc.checkDefaults {
				require.Equal(t, getDefaultHTTPClientConfig().WriteBufferSize, cfg.HTTP.WriteBufferSize)
			}
		})
	}
}

// TestTopLevelHTTPClientKeys verifies that the flat HTTP client keys are
// derived from confighttp.ClientConfig itself, so newly added HTTP client
// settings are covered without maintaining a separate list. The top-level
// timeout is excluded because it is also the exporter timeout setting.
func TestTopLevelHTTPClientKeys(t *testing.T) {
	want := []string{
		"auth",
		"compression",
		"compression_params",
		"cookies",
		"dialer_middleware",
		"endpoint",
		"force_attempt_http2",
		"headers",
		"http2_ping_timeout",
		"http2_read_idle_timeout",
		"keepalive",
		"max_conns_per_host",
		"middlewares",
		"proxy_url",
		"read_buffer_size",
		"response_body",
		"tls",
		"write_buffer_size",
	}
	require.Equal(t, want, topLevelHTTPClientKeys)
	require.NotContains(t, topLevelHTTPClientKeys, "timeout")
}

func TestResourceConstantLabelsValidation(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.ResourceConstantLabels = resourcetotelemetry.Config{
		Included: []string{"service*"},
	}
	require.NoError(t, cfg.Validate())

	invalidCfg := createDefaultConfig().(*Config)
	invalidCfg.ResourceConstantLabels.Enabled = true //nolint:staticcheck // testing deprecated field rejection
	require.ErrorContains(t, invalidCfg.Validate(), "enabled and exclude_service_attributes are not supported under resource_constant_labels")

	cfg = createDefaultConfig().(*Config)
	cfg.ResourceToTelemetrySettings.Enabled = true //nolint:staticcheck // ignore deprecated field
	require.ErrorContains(t, cfg.Validate(), "resource_to_telemetry_conversion is disabled by the exporter.prometheusremotewrite.DisableResourceToTelemetryConversion feature gate")

	defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusremotewriteDisableResourceToTelemetryConversionFeatureGate, false)()
	require.NoError(t, cfg.Validate())

	cfg.ResourceConstantLabels = resourcetotelemetry.Config{
		Included: []string{"service*"},
	}
	require.ErrorContains(t, cfg.Validate(), "cannot configure both resource_to_telemetry_conversion and resource_constant_labels")

	cfg.ResourceToTelemetrySettings = resourcetotelemetry.Config{}
	require.NoError(t, cfg.Validate())
}

func TestUnmarshal_AddMetricSuffixesRejected(t *testing.T) {
	t.Parallel()

	cfg := createDefaultConfig().(*Config)
	cm := confmap.NewFromStringMap(map[string]any{
		"http": map[string]any{
			"endpoint": "http://localhost:8888",
		},
		"add_metric_suffixes": false,
	})
	err := cm.Unmarshal(cfg)
	require.ErrorContains(t, err, "add_metric_suffixes")
}
