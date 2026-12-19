// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otelarrowexporter

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/config/configgrpc"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/otelarrowexporter/internal/arrow"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/otelarrowexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/otelarrow/compression/zstd"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/otelarrow/testutil"
)

func TestCreateDefaultConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	assert.NotNil(t, cfg, "failed to create default config")
	assert.NoError(t, componenttest.CheckConfigStruct(cfg))
	ocfg := factory.CreateDefaultConfig().(*Config)
	assert.Equal(t, ocfg.RetryConfig, configretry.NewDefaultBackOffConfig())

	// We customize the queue/batch settings.
	assert.NotEqual(t, ocfg.QueueSettings, exporterhelper.NewDefaultQueueConfig())

	assert.Equal(t, ocfg.TimeoutSettings, exporterhelper.NewDefaultTimeoutConfig())
	assert.Equal(t, configcompression.TypeZstd, ocfg.ClientConfig.Compression)
	assert.Equal(t, configoptional.Some(ArrowConfig{
		StreamRestartBackOff: arrow.NewDefaultStreamRestartConfig(),
		DowngradeEnabled:     true,
		NumStreams:           max(1, runtime.NumCPU()/2),
		MaxStreamLifetime:    30 * time.Second,
		PayloadCompression:   "zstd",
		Zstd:                 zstd.DefaultEncoderConfig(),
		Prioritizer:          arrow.DefaultPrioritizer,
	}), ocfg.Arrow)
}

func TestCreateMetrics(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.ClientConfig.Endpoint = testutil.GetAvailableLocalAddress(t)

	set := exportertest.NewNopSettings(metadata.Type)
	oexp, err := factory.CreateMetrics(t.Context(), set, cfg)
	require.NoError(t, err)
	require.NotNil(t, oexp)
}

func TestCreateTraces(t *testing.T) {
	endpoint := testutil.GetAvailableLocalAddress(t)
	tests := []struct {
		name             string
		config           Config
		mustFailOnCreate bool
		mustFailOnStart  bool
	}{
		{
			name: "NoEndpoint",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint: "",
				},
			},
			mustFailOnCreate: true,
		},
		{
			name: "UseSecure",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint: endpoint,
					TLS: configtls.ClientConfig{
						Insecure: false,
					},
				},
			},
		},
		{
			name: "Keepalive",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint: endpoint,
					Keepalive: configoptional.Some(configgrpc.KeepaliveClientConfig{
						Time:                30 * time.Second,
						Timeout:             25 * time.Second,
						PermitWithoutStream: true,
					}),
				},
			},
		},
		{
			name: "NoneCompression",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint:    endpoint,
					Compression: "none",
				},
			},
		},
		{
			name: "GzipCompression",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint:    endpoint,
					Compression: configcompression.TypeGzip,
				},
			},
		},
		{
			name: "SnappyCompression",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint:    endpoint,
					Compression: configcompression.TypeSnappy,
				},
			},
		},
		{
			name: "ZstdCompression",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint:    endpoint,
					Compression: configcompression.TypeZstd,
				},
			},
		},
		{
			name: "Headers",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint: endpoint,
					Headers: configopaque.MapList{
						{Name: "hdr1", Value: "val1"},
						{Name: "hdr2", Value: "val2"},
					},
				},
			},
		},
		{
			name: "NumConsumers",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint: endpoint,
				},
			},
		},
		{
			name: "CaCert",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint: endpoint,
					TLS: configtls.ClientConfig{
						Config: configtls.Config{
							CAFile: filepath.Join("testdata", "test_cert.pem"),
						},
					},
				},
			},
		},
		{
			name: "CertPemFileError",
			config: Config{
				ClientConfig: configgrpc.ClientConfig{
					Endpoint: endpoint,
					TLS: configtls.ClientConfig{
						Config: configtls.Config{
							CAFile: "nosuchfile",
						},
					},
				},
			},
			mustFailOnStart: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := NewFactory()
			set := exportertest.NewNopSettings(metadata.Type)
			cfg := tt.config
			consumer, err := factory.CreateTraces(t.Context(), set, &cfg)
			if tt.mustFailOnCreate {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.NotNil(t, consumer)
			err = consumer.Start(t.Context(), componenttest.NewNopHost())
			if tt.mustFailOnStart {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
			// Shutdown is called even when Start fails
			err = consumer.Shutdown(t.Context())
			if err != nil {
				// Since the endpoint of OTLP exporter doesn't actually exist,
				// exporter may already stop because it cannot connect.
				assert.Equal(t, "rpc error: code = Canceled desc = grpc: the client connection is closing", err.Error())
			}
		})
	}
}

func TestCreateLogs(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.ClientConfig.Endpoint = testutil.GetAvailableLocalAddress(t)

	set := exportertest.NewNopSettings(metadata.Type)
	oexp, err := factory.CreateLogs(t.Context(), set, cfg)
	require.NoError(t, err)
	require.NotNil(t, oexp)
}

func TestCreateArrowTracesExporter(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.ClientConfig.Endpoint = testutil.GetAvailableLocalAddress(t)
	cfg.Arrow.Get().NumStreams = 1
	set := exportertest.NewNopSettings(metadata.Type)
	oexp, err := factory.CreateTraces(t.Context(), set, cfg)
	require.NoError(t, err)
	require.NotNil(t, oexp)
}

func TestQueueSettingsWithMetadataKeys(t *testing.T) {
	t.Run("adds metadata_keys to partition keys when batching is enabled", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.MetadataKeys = []string{"tenant_id", "region"}

		got := queueSettingsWithMetadataKeys(cfg)
		require.True(t, got.HasValue())
		require.True(t, got.Get().Batch.HasValue())
		assert.Equal(t, []string{"tenant_id", "region"}, got.Get().Batch.Get().Partition.MetadataKeys)
		// Original config slice is not mutated.
		assert.Empty(t, cfg.QueueSettings.Get().Batch.Get().Partition.MetadataKeys)
	})

	t.Run("preserves existing partition keys and avoids case-insensitive duplicates", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		batch := cfg.QueueSettings.Get().Batch.Get()
		batch.Partition.MetadataKeys = []string{"existing_key", "Tenant_ID"}
		cfg.MetadataKeys = []string{"tenant_id", "region"}

		got := queueSettingsWithMetadataKeys(cfg)
		require.True(t, got.HasValue())
		assert.Equal(t, []string{"existing_key", "Tenant_ID", "region"}, got.Get().Batch.Get().Partition.MetadataKeys)
	})

	t.Run("no-op when queue is disabled", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.QueueSettings = configoptional.Default(*cfg.QueueSettings.Get())
		cfg.MetadataKeys = []string{"tenant_id"}

		got := queueSettingsWithMetadataKeys(cfg)
		assert.False(t, got.HasValue())
	})

	t.Run("no-op when batching is disabled", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		q := *cfg.QueueSettings.Get()
		q.Batch = configoptional.Default(*q.Batch.Get())
		cfg.QueueSettings = configoptional.Some(q)
		cfg.MetadataKeys = []string{"tenant_id"}

		got := queueSettingsWithMetadataKeys(cfg)
		require.True(t, got.HasValue())
		assert.False(t, got.Get().Batch.HasValue())
	})
}
