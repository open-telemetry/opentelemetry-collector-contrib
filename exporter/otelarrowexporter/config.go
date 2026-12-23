// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otelarrowexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/otelarrowexporter"

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/open-telemetry/otel-arrow/go/pkg/config"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/config/configgrpc"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"google.golang.org/grpc"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/otelarrowexporter/internal/arrow"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/otelarrow/compression/zstd"
)

// Config defines configuration for OTLP exporter.
type Config struct {
	// Timeout, Retry, Queue, and gRPC client settings are
	// inherited from exporterhelper using field names
	// intentionally identical to the core OTLP exporter.

	TimeoutSettings exporterhelper.TimeoutConfig                             `mapstructure:",squash"` // squash ensures fields are correctly decoded in embedded struct.
	QueueSettings   configoptional.Optional[exporterhelper.QueueBatchConfig] `mapstructure:"sending_queue"`

	RetryConfig configretry.BackOffConfig `mapstructure:"retry_on_failure"`

	ClientConfig configgrpc.ClientConfig `mapstructure:",squash"` // squash ensures fields are correctly decoded in embedded struct.

	// Arrow configures OTel Arrow streams. Set enabled to false to use only standard OTLP.
	Arrow configoptional.Optional[ArrowConfig] `mapstructure:"arrow"`

	// UserDialOptions cannot be configured via `mapstructure`
	// schemes.  This is useful for custom purposes where the
	// exporter is built and configured via code instead of yaml.
	// Uses include custom dialer, custom user-agent, etc.
	UserDialOptions []grpc.DialOption `mapstructure:"-"`

	// MetadataKeys is a list of client.Metadata keys that will be
	// used to form distinct exporters.  If this setting is empty,
	// a single exporter instance will be used.  When this setting
	// is not empty, one exporter will be used per distinct
	// combination of values for the listed metadata keys.
	//
	// Empty value and unset metadata are treated as distinct cases.
	//
	// Entries are case-insensitive.  Duplicated entries will
	// trigger a validation error.
	MetadataKeys []string `mapstructure:"metadata_keys"`

	// MetadataCardinalityLimit indicates the maximum number of
	// exporter instances that will be created through a distinct
	// combination of MetadataKeys.
	MetadataCardinalityLimit uint32 `mapstructure:"metadata_cardinality_limit"`

	deprecationWarnings []string
}

// ArrowConfig configures OTel Arrow streams.
type ArrowConfig struct {
	// StreamRestartBackOff controls retries of failed Arrow streams,
	// independently of retry_on_failure for individual data batches.
	StreamRestartBackOff configretry.BackOffConfig `mapstructure:"stream_restart_backoff"`

	// NumStreams determines the number of OTel Arrow streams.
	NumStreams int `mapstructure:"num_streams"`

	// MaxStreamLifetime should be set to less than the value of
	// grpc: keepalive: max_connection_age_grace plus the timeout.
	MaxStreamLifetime time.Duration `mapstructure:"max_stream_lifetime"`

	// Zstd settings apply to OTel-Arrow use of gRPC specifically.
	// Note that when multiple Otel-Arrow exporters are configured
	// their settings will be applied in arbitrary order.
	// Identical Zstd settings are recommended when multiple
	// OTel-Arrow exporters are in use.
	Zstd zstd.EncoderConfig `mapstructure:"zstd"`

	// PayloadCompression is applied on the Arrow IPC stream
	// internally and may have different results from using
	// gRPC-level compression.  This is disabled by default, since
	// gRPC-level compression is enabled by default.  This can be
	// set to "zstd" to turn on Arrow-Zstd compression.
	// Note that `Zstd` applies to gRPC, not Arrow compression.
	PayloadCompression configcompression.Type `mapstructure:"payload_compression"`

	// DowngradeEnabled allows fallback to standard OTLP when the server does not support Arrow.
	DowngradeEnabled bool `mapstructure:"downgrade_enabled"`

	// Prioritizer is a policy name for how load is distributed
	// across streams.
	Prioritizer arrow.PrioritizerName `mapstructure:"prioritizer"`
}

var _ component.Config = (*Config)(nil)

var (
	_ confmap.Unmarshaler = (*Config)(nil)
	_ confmap.Validator   = (*ArrowConfig)(nil)
)

// Unmarshal translates the deprecated flags before configoptional consumes enabled.
func (cfg *Config) Unmarshal(conf *confmap.Conf) error {
	cfg.deprecationWarnings = nil
	for _, flag := range []struct{ old, replacement string }{
		{"disabled", "enabled"},
		{"disable_downgrade", "downgrade_enabled"},
	} {
		key := "arrow::" + flag.old
		if !conf.IsSet(key) {
			continue
		}
		if conf.IsSet("arrow::" + flag.replacement) {
			return fmt.Errorf("cannot specify both arrow.%s and arrow.%s", flag.old, flag.replacement)
		}
		value, ok := conf.Get(key).(bool)
		if !ok {
			return fmt.Errorf("arrow.%s must be a boolean", flag.old)
		}
		conf.Delete(key)
		if err := conf.Merge(confmap.NewFromStringMap(map[string]any{
			"arrow": map[string]any{flag.replacement: !value},
		})); err != nil {
			return err
		}
		cfg.deprecationWarnings = append(cfg.deprecationWarnings,
			fmt.Sprintf("arrow.%s is deprecated; use arrow.%s: %t instead", flag.old, flag.replacement, !value))
	}
	return conf.Unmarshal(cfg)
}

func (cfg *Config) Validate() error {
	if err := cfg.Arrow.Validate(); err != nil {
		return err
	}
	uniq := map[string]bool{}
	for _, k := range cfg.MetadataKeys {
		l := strings.ToLower(k)
		if _, has := uniq[l]; has {
			return fmt.Errorf("duplicate entry in metadata_keys: %q (case-insensitive)", l)
		}
		uniq[l] = true
	}

	return nil
}

// Validate returns an error when the number of streams is less than 1.
func (cfg *ArrowConfig) Validate() error {
	// confmap validates the nested configretry fields. These additional constraints
	// keep stream restarts continuous and prevent immediate retry loops.
	restart := cfg.StreamRestartBackOff
	if !restart.Enabled {
		return errors.New("stream_restart_backoff.enabled must be true")
	}
	if restart.MaxElapsedTime != 0 {
		return errors.New("stream_restart_backoff.max_elapsed_time must be 0")
	}
	if restart.InitialInterval <= 0 {
		return errors.New("stream_restart_backoff.initial_interval must be > 0")
	}
	if restart.MaxInterval < restart.InitialInterval {
		return errors.New("stream_restart_backoff.max_interval must be >= initial_interval")
	}
	if math.IsNaN(restart.RandomizationFactor) {
		return errors.New("stream_restart_backoff.randomization_factor must not be NaN")
	}
	if math.IsNaN(restart.Multiplier) || math.IsInf(restart.Multiplier, 0) || restart.Multiplier < 1 {
		return errors.New("stream_restart_backoff.multiplier must be finite and >= 1")
	}
	if cfg.NumStreams < 1 {
		return fmt.Errorf("stream count must be > 0: %d", cfg.NumStreams)
	}

	if cfg.MaxStreamLifetime.Seconds() < 1 {
		return fmt.Errorf("max stream life must be >= 1s: %d", cfg.MaxStreamLifetime)
	}

	if err := cfg.Zstd.Validate(); err != nil {
		return fmt.Errorf("zstd encoder: invalid configuration: %w", err)
	}

	if err := cfg.Prioritizer.Validate(); err != nil {
		return fmt.Errorf("invalid prioritizer: %w", err)
	}

	// The cfg.PayloadCompression field is validated by the underlying library,
	// but we only support Zstd or none.
	switch cfg.PayloadCompression {
	case "none", "", configcompression.TypeZstd:
	default:
		return fmt.Errorf("unsupported payload compression: %s", cfg.PayloadCompression)
	}
	return nil
}

func (cfg *ArrowConfig) toArrowProducerOptions() (arrowOpts []config.Option) {
	switch cfg.PayloadCompression {
	case configcompression.TypeZstd:
		arrowOpts = append(arrowOpts, config.WithZstd())
	case "none", "":
		arrowOpts = append(arrowOpts, config.WithNoZstd())
	default:
		// Should have failed in validate, nothing we can do.
	}
	return arrowOpts
}
