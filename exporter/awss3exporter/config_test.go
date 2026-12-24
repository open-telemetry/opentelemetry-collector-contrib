// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awss3exporter

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/otelcol/otelcoltest"
	"go.uber.org/multierr"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awss3exporter/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[metadata.Type] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(filepath.Join("testdata", "default.yaml"), factories)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)
	encoding := component.MustNewIDWithName("foo", "bar")

	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	backoffConfig := configretry.NewDefaultBackOffConfig()

	assert.Equal(t, &Config{
		QueueSettings:         queueCfg,
		TimeoutSettings:       timeoutCfg,
		Encoding:              &encoding,
		EncodingFileExtension: "baz",
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		MarshalerName: "otlp_json",
		BackOffConfig: backoffConfig,
	}, e,
	)
}

func TestConfig(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	queueCfg := configoptional.Some(func() exporterhelper.QueueBatchConfig {
		defaultQueue := metadata.NewDefaultSendingQueueConfig()
		queue := *defaultQueue.Get()
		queue.NumConsumers = 23
		queue.QueueSize = 42
		return queue
	}())

	timeoutCfg := exporterhelper.TimeoutConfig{
		Timeout: 8,
	}

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:              "us-east-1",
			S3Bucket:            "foo",
			S3Prefix:            "bar",
			S3PartitionFormat:   "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			S3PartitionTimezone: "Europe/London",
			Endpoint:            "http://endpoint.com",
			StorageClass:        "STANDARD",
			RetryMode:           DefaultRetryMode,
			RetryMaxAttempts:    DefaultRetryMaxAttempts,
			RetryMaxBackoff:     DefaultRetryMaxBackoff,
		},
		MarshalerName: "otlp_json",
		BackOffConfig: configretry.BackOffConfig{
			Enabled:             true,
			InitialInterval:     5 * time.Second,
			RandomizationFactor: 0.3,
			Multiplier:          1.5,
			MaxInterval:         30 * time.Second,
			MaxElapsedTime:      5 * time.Minute,
		},
	}, e,
	)
}

func TestConfigS3StorageClass(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/33594
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3_storage_class.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)
	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	assert.Equal(t, &Config{
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "http://endpoint.com",
			StorageClass:      "STANDARD_IA",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		MarshalerName:   "otlp_json",
		BackOffConfig:   configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestConfigS3ACL(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/33594
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3_acl.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)
	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	assert.Equal(t, &Config{
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "http://endpoint.com",
			StorageClass:      "STANDARD",
			ACL:               "bucket-owner-read",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		MarshalerName:   "otlp_json",
		BackOffConfig:   configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestConfigS3ACLDefined(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/33594
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3_canned-acl.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)
	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	assert.Equal(t, &Config{
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "http://endpoint.com",
			StorageClass:      "STANDARD",
			ACL:               "bucket-owner-full-control",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		MarshalerName:   "otlp_json",
		BackOffConfig:   configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestConfigForS3CompatibleSystems(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3-compatible-systems.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "alternative-s3-system.example.com",
			S3ForcePathStyle:  true,
			DisableSSL:        true,
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		MarshalerName: "otlp_json",
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name        string
		config      *Config
		errExpected error
	}{
		{
			// endpoint overrides region and bucket name.
			name: "valid with endpoint and region",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Endpoint = "http://example.com"
				c.S3Uploader.Region = "foo"
				return c
			}(),
			errExpected: nil,
		},
		{
			// Endpoint will be built from bucket and region.
			// https://docs.aws.amazon.com/AmazonS3/latest/userguide/VirtualHosting.html
			name: "valid with S3Bucket and region",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "foo"
				c.S3Uploader.S3Bucket = "bar"
				return c
			}(),
			errExpected: nil,
		},
		{
			name: "missing all",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = ""
				c.S3Uploader.S3Bucket = ""
				c.S3Uploader.Endpoint = ""
				return c
			}(),
			errExpected: multierr.Append(errors.New("region is required"),
				errors.New("bucket or endpoint is required")),
		},
		{
			name: "region only",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "foo"
				c.S3Uploader.S3Bucket = ""
				return c
			}(),
			errExpected: errors.New("bucket or endpoint is required"),
		},
		{
			name: "bucket only",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.S3Bucket = "foo"
				c.S3Uploader.Region = ""
				return c
			}(),
			errExpected: errors.New("region is required"),
		},
		{
			name: "endpoint only",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Endpoint = "http://example.com"
				c.S3Uploader.Region = ""
				return c
			}(),
			errExpected: errors.New("region is required"),
		},
		{
			name: "valid storage class GLACIER_IR",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.StorageClass = "GLACIER_IR"
				return c
			}(),
			errExpected: nil,
		},
		{
			name: "valid storage class REDUCED_REDUNDANCY",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.StorageClass = "REDUCED_REDUNDANCY"
				return c
			}(),
			errExpected: nil,
		},
		{
			name: "valid storage class EXPRESS_ONEZONE",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.StorageClass = "EXPRESS_ONEZONE"
				return c
			}(),
			errExpected: nil,
		},
		{
			name: "invalid storage class FAKE_CLASS",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.StorageClass = "FAKE_CLASS"
				return c
			}(),
			errExpected: errors.New("invalid StorageClass"),
		},
		{
			name: "valid sse AES256",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.SSE = "AES256"
				return c
			}(),
			errExpected: nil,
		},
		{
			name: "valid sse aws:kms with key id",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.SSE = "aws:kms"
				c.S3Uploader.SSEKMSKeyID = "arn:aws:kms:us-east-1:111122223333:key/abc"
				return c
			}(),
			errExpected: nil,
		},
		{
			name: "valid sse aws:kms:dsse without key id",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.SSE = "aws:kms:dsse"
				return c
			}(),
			errExpected: nil,
		},
		{
			name: "invalid sse",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.SSE = "FAKE"
				return c
			}(),
			errExpected: errors.New("invalid SSE"),
		},
		{
			name: "sse_kms_key_id without sse",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.SSEKMSKeyID = "key"
				return c
			}(),
			errExpected: errors.New("sse_kms_key_id requires sse to be aws:kms or aws:kms:dsse"),
		},
		{
			name: "sse_kms_key_id with AES256",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.Region = "us-east-1"
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.SSE = "AES256"
				c.S3Uploader.SSEKMSKeyID = "key"
				return c
			}(),
			errExpected: errors.New("sse_kms_key_id requires sse to be aws:kms or aws:kms:dsse"),
		},
		{
			name: "valid static credentials",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.AccessKey = "access"
				c.S3Uploader.SecretKey = "secret"
				return c
			}(),
			errExpected: nil,
		},
		{
			name: "access_key without secret_key",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.AccessKey = "access"
				return c
			}(),
			errExpected: errors.New("both access_key and secret_key must either be set together or left empty"),
		},
		{
			name: "secret_key without access_key",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.SecretKey = "secret"
				return c
			}(),
			errExpected: errors.New("both access_key and secret_key must either be set together or left empty"),
		},
		{
			name: "static credentials with role_arn",
			config: func() *Config {
				c := createDefaultConfig().(*Config)
				c.S3Uploader.S3Bucket = "mybucket"
				c.S3Uploader.AccessKey = "access"
				c.S3Uploader.SecretKey = "secret"
				c.S3Uploader.RoleArn = "arn:aws:iam::123456789012:role/my-role"
				return c
			}(),
			errExpected: errors.New("cannot use both static credentials (access_key/secret_key) and role_arn"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			require.Equal(t, tt.errExpected, err)
		})
	}
}

func TestStaticCredentialsRedacted(t *testing.T) {
	c := createDefaultConfig().(*Config)
	c.S3Uploader.AccessKey = "my-access-key"
	c.S3Uploader.SecretKey = "my-secret-key"

	conf := confmap.New()
	require.NoError(t, conf.Marshal(c))

	assert.Equal(t, "[REDACTED]", conf.Get("s3uploader::access_key"))
	assert.Equal(t, "[REDACTED]", conf.Get("s3uploader::secret_key"))
}

func TestMarshallerName(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "marshaler.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		MarshalerName: "sumo_ic",
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)

	e = cfg.Exporters[component.MustNewIDWithName("awss3", "proto")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		MarshalerName: "otlp_proto",
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestCompressionName(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "compression.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Compression:       "gzip",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		MarshalerName: "otlp_json",
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)

	e = cfg.Exporters[component.MustNewIDWithName("awss3", "proto")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Compression:       "none",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		MarshalerName: "otlp_proto",
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)

	e = cfg.Exporters[component.MustNewIDWithName("awss3", "zstd")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Compression:       "zstd",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		MarshalerName: "otlp_json",
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestCompressionSettings(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		compression string
		settings    map[string]any
		wantLevel   configcompression.Level
		wantError   string
	}{
		{name: "default gzip", compression: "gzip", wantLevel: 0},
		{name: "default zstd", compression: "zstd", wantLevel: 0},
		{name: "default zlib", compression: "zlib", wantLevel: 0},
		{name: "custom deflate", compression: "deflate", settings: map[string]any{"level": 1}, wantLevel: 1},
		{name: "empty settings", compression: "gzip", settings: map[string]any{}, wantLevel: 0},
		{name: "explicit zero", compression: "gzip", settings: map[string]any{"level": 0}, wantLevel: 0},
		{name: "custom zstd", compression: "zstd", settings: map[string]any{"level": 6}, wantLevel: 6},
		{name: "invalid gzip level", compression: "gzip", settings: map[string]any{"level": 10}, wantError: "unsupported parameters"},
		{name: "zero level without compression", compression: "none", settings: map[string]any{"level": 0}, wantLevel: 0},
		{name: "level with lz4", compression: "lz4", settings: map[string]any{"level": 1}, wantError: "unsupported parameters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			uploader := map[string]any{"s3_bucket": "foo", "compression": tc.compression}
			if tc.settings != nil {
				uploader["compression_settings"] = tc.settings
			}
			cfg := createDefaultConfig().(*Config)
			require.NoError(t, confmap.NewFromStringMap(map[string]any{"s3uploader": uploader}).Unmarshal(cfg))
			if tc.wantError != "" {
				require.ErrorContains(t, cfg.Validate(), tc.wantError)
				return
			}
			require.NoError(t, cfg.Validate())
			assert.Equal(t, tc.wantLevel, cfg.S3Uploader.CompressionSettings.Level)

			roundTrip := confmap.New()
			require.NoError(t, roundTrip.Marshal(cfg))
			decoded := createDefaultConfig().(*Config)
			require.NoError(t, roundTrip.Unmarshal(decoded))
			assert.Equal(t, tc.wantLevel, decoded.S3Uploader.CompressionSettings.Level)
		})
	}
}

func TestResourceAttrsToS3(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3_resource-attrs-to-s3.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "http://endpoint.com",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		MarshalerName: "otlp_json",
		ResourceAttrsToS3: ResourceAttrsToS3{
			S3Bucket: "com.awss3.bucket",
			S3Prefix: "com.awss3.prefix",
		},
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestRetry(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "retry.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)

	assert.Equal(t, &Config{
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "http://endpoint.com",
			StorageClass:      "STANDARD_IA",
			RetryMode:         "standard",
			RetryMaxAttempts:  5,
			RetryMaxBackoff:   30 * time.Second,
		},
		MarshalerName: "otlp_json",
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestConfigS3UniqueKeyFunc(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/33594
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3_unique_key_func.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)
	queueCfg := metadata.NewDefaultSendingQueueConfig()
	timeoutCfg := exporterhelper.NewDefaultTimeoutConfig()

	assert.Equal(t, &Config{
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "bar",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "http://endpoint.com",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
			StorageClass:      "STANDARD",
			UniqueKeyFuncName: "uuidv7",
		},
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		MarshalerName:   "otlp_json",
		BackOffConfig:   configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestConfigS3BasePrefix(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3_base_prefix.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)
	queueCfg := configoptional.None[exporterhelper.QueueBatchConfig]()
	timeoutCfg := exporterhelper.TimeoutConfig{
		Timeout: 5 * time.Second,
	}

	assert.Equal(t, &Config{
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "bar",
			S3BasePrefix:      "base/prefix",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "http://endpoint.com",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		MarshalerName:   "otlp_json",
		BackOffConfig:   configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestConfigS3BasePrefixWithResourceAttrs(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3_base_prefix_with_resource_attrs.yaml"), factories,
	)

	require.NoError(t, err)
	require.NotNil(t, cfg)

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)
	queueCfg := configoptional.None[exporterhelper.QueueBatchConfig]()
	timeoutCfg := exporterhelper.TimeoutConfig{
		Timeout: 5 * time.Second,
	}

	assert.Equal(t, &Config{
		S3Uploader: S3UploaderConfig{
			Region:            "us-east-1",
			S3Bucket:          "foo",
			S3Prefix:          "default-metric",
			S3BasePrefix:      "environment/prod",
			S3PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
			Endpoint:          "http://endpoint.com",
			StorageClass:      "STANDARD",
			RetryMode:         DefaultRetryMode,
			RetryMaxAttempts:  DefaultRetryMaxAttempts,
			RetryMaxBackoff:   DefaultRetryMaxBackoff,
		},
		QueueSettings:   queueCfg,
		TimeoutSettings: timeoutCfg,
		MarshalerName:   "otlp_json",
		ResourceAttrsToS3: ResourceAttrsToS3{
			S3Prefix: "com.awss3.prefix",
		},
		BackOffConfig: configretry.NewDefaultBackOffConfig(),
	}, e,
	)
}

func TestConfig_ValidateRoutingKeys(t *testing.T) {
	newCfg := func(bucketKey, prefixKey string, batch bool, metadataKeys ...string) *Config {
		c := createDefaultConfig().(*Config)
		c.S3Uploader.S3Bucket = "bar"
		c.S3Uploader.Region = "foo"
		c.ResourceAttrsToS3.S3Bucket = bucketKey
		c.ResourceAttrsToS3.S3Prefix = prefixKey
		if batch {
			enableQueueBatching(c)
			c.QueueSettings.Get().Batch.Get().Partition.MetadataKeys = metadataKeys
		}
		return c
	}

	tests := []struct {
		name   string
		config *Config
		errMsg string
	}{
		{
			name:   "no routing keys",
			config: newCfg("", "", true, "tenant"),
		},
		{
			name:   "distinct keys",
			config: newCfg("bucket_attr", "prefix_attr", true, "tenant"),
		},
		{
			name:   "same key for bucket and prefix",
			config: newCfg("attr", "attr", true),
		},
		{
			name:   "routing key equals metadata key exactly",
			config: newCfg("attr", "", true, "attr"),
		},
		{
			name:   "bucket and prefix differ only in case",
			config: newCfg("Attr", "attr", false),
			errMsg: "must not differ only in case",
		},
		{
			name:   "routing key differs from metadata key only in case",
			config: newCfg("Tenant", "", true, "tenant"),
			errMsg: "differ only in case",
		},
		{
			name:   "case-only difference with metadata keys is ignored without batching",
			config: newCfg("Tenant", "", false),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.errMsg == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.errMsg)
		})
	}
}

func TestConfigS3SSE(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	assert.NoError(t, err)

	factory := NewFactory()
	factories.Exporters[factory.Type()] = factory
	cfg, err := otelcoltest.LoadConfigAndValidate(
		filepath.Join("testdata", "config-s3_sse.yaml"), factories,
	)
	require.NoError(t, err)
	require.NotNil(t, cfg)

	e := cfg.Exporters[component.MustNewID("awss3")].(*Config)
	assert.Equal(t, "aws:kms", e.S3Uploader.SSE)
	assert.Equal(t, "arn:aws:kms:us-east-1:111122223333:key/abc", e.S3Uploader.SSEKMSKeyID)
}
