// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package spanmetricsconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/spanmetricsconnector"

import (
	"errors"
	"fmt"
	"time"

	"github.com/gobwas/glob"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/spanmetricsconnector/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/spanmetricsconnector/internal/metrics"
)

const (
	delta      = "AGGREGATION_TEMPORALITY_DELTA"
	cumulative = "AGGREGATION_TEMPORALITY_CUMULATIVE"

	deltaStartTimePreviousDataPoint = "previous_data_point"
	deltaStartTimePreviousFlush     = "previous_flush"
)

var defaultHistogramBucketsMs = []float64{
	2, 4, 6, 8, 10, 50, 100, 200, 400, 800, 1000, 1400, 2000, 5000, 10_000, 15_000,
}

const (
	minDefaultDeltaTimestampCacheSize        = 1000
	defaultDeltaTimestampCacheSizeMultiplier = 10
)

// Dimension defines a single dimension entry. Exactly one of Name (with optional Default) or Glob must be set.
// If Name is set, Default value will be used if dimension is missing form a span attribute.
type Dimension struct {
	Name    string  `mapstructure:"name"`
	Default *string `mapstructure:"default"`
	Glob    string  `mapstructure:"glob"`
	// prevent unkeyed literal initialization
	_ struct{}
}

// Config defines the configuration options for spanmetricsconnector.
type Config struct {
	// Dimensions defines the list of additional dimensions on top of the provided:
	// - service.name
	// - span.name
	// - span.kind
	// - status.code
	// - collector.instance.id
	// The dimensions will be fetched from the span's attributes. Examples of some conventionally used attributes:
	// https://github.com/open-telemetry/opentelemetry-collector/blob/main/model/semconv/opentelemetry.go.
	Dimensions        []Dimension `mapstructure:"dimensions"`
	CallsDimensions   []Dimension `mapstructure:"calls_dimensions"`
	ExcludeDimensions []string    `mapstructure:"exclude_dimensions"`

	// DimensionsCacheSize defines the size of cache for storing Dimensions, which helps to avoid cache memory growing
	// indefinitely over the lifetime of the collector.
	// Optional. See defaultDimensionsCacheSize in connector.go for the default value.
	// Deprecated [v0.130.0]:  Please use AggregationCardinalityLimit instead
	DimensionsCacheSize int `mapstructure:"dimensions_cache_size"`

	// ResourceMetricsCacheSize defines the size of the cache holding metrics for a service. This is mostly relevant for
	// cumulative temporality to avoid memory leaks and correct metric timestamp resets.
	// For delta temporality, the default timestamp cache size is 10 times this value, with a minimum of 1000.
	// Optional. See defaultResourceMetricsCacheSize in connector.go for the default value.
	ResourceMetricsCacheSize int `mapstructure:"resource_metrics_cache_size"`

	// ResourceMetricsKeyAttributes filters the resource attributes used to create the resource metrics key hash.
	// This can be used to avoid situations where resource attributes may change across service restarts, causing
	// metric counters to break (and duplicate). A resource does not need to have all of the attributes. The list
	// must include enough attributes to properly identify unique resources or risk aggregating data from more
	// than one service and span.
	// e.g. ["service.name", "telemetry.sdk.language", "telemetry.sdk.name"]
	// See https://opentelemetry.io/docs/specs/semconv/resource/ for possible attributes.
	ResourceMetricsKeyAttributes []string `mapstructure:"resource_metrics_key_attributes"`

	AggregationTemporality string `mapstructure:"aggregation_temporality"`

	// DeltaStartTime determines the start timestamp used for delta metrics.
	// "previous_data_point" (default) keeps each series contiguous with its last
	// exported point, which delta-to-cumulative converters such as the Prometheus
	// exporter need to avoid treating gaps as counter resets.
	// "previous_flush" uses the previous flush time, matching the OpenTelemetry SDK,
	// for backends that use start_time_unix_nano as the point timestamp.
	// Only applies to delta temporality.
	DeltaStartTime string `mapstructure:"delta_start_time"`

	Histogram HistogramConfig `mapstructure:"histogram"`

	// MetricsEmitInterval is the time period between when metrics are flushed or emitted to the configured MetricsExporter.
	MetricsFlushInterval time.Duration `mapstructure:"metrics_flush_interval"`

	// MetricsExpiration is the time period after which, if no new spans are received, metrics are considered stale and will no longer be exported.
	// Default value (0) means that the metrics will never expire.
	MetricsExpiration time.Duration `mapstructure:"metrics_expiration"`

	// SeriesExpiration is the time period after which individual metric series are considered stale and will no longer be exported.
	// Default value (0) means that individual metric series will never expire.
	SeriesExpiration time.Duration `mapstructure:"series_expiration"`

	// TimestampCacheSize controls the size of the cache used to keep track of delta metrics' TimestampUnixNano the last time it was flushed.
	// Each resource-and-dimension combination uses one cache entry.
	// If unset, defaults to 10 times ResourceMetricsCacheSize, with a minimum of 1000.
	TimestampCacheSize *int `mapstructure:"metric_timestamp_cache_size"`

	// Namespace is the namespace of the metrics emitted by the connector.
	Namespace string `mapstructure:"namespace"`

	// Exemplars defines the configuration for exemplars.
	Exemplars ExemplarsConfig `mapstructure:"exemplars"`

	// Events defines the configuration for events section of spans.
	Events EventsConfig `mapstructure:"events"`

	IncludeInstrumentationScope []string `mapstructure:"include_instrumentation_scope"`

	AggregationCardinalityLimit int `mapstructure:"aggregation_cardinality_limit"`

	// Add the resource attributes to the resulting metrics (disabled by default)
	// This option enables the old behavior
	// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/42103
	AddResourceAttributes bool `mapstructure:"add_resource_attributes"`

	// EnableMetricsSamplingMethod adds the sampling.method attribute ("extrapolated" or "counted") to metrics.
	// When false (default), the attribute is not added.
	EnableMetricsSamplingMethod bool `mapstructure:"enable_metrics_sampling_method"`
}

type HistogramConfig struct {
	Disable     bool                                                `mapstructure:"disable"`
	Unit        metrics.Unit                                        `mapstructure:"unit"`
	Exponential configoptional.Optional[ExponentialHistogramConfig] `mapstructure:"exponential"`
	Explicit    configoptional.Optional[ExplicitHistogramConfig]    `mapstructure:"explicit"`
	Dimensions  []Dimension                                         `mapstructure:"dimensions"`
	// SelfTime enables the optional self-time histogram metric. When enabled, the
	// connector computes exclusive/self time from parent-child span timing in each
	// trace batch and emits a separate histogram that shares the settings of the
	// duration histogram. Complete traces must be present in each batch.
	SelfTime bool `mapstructure:"self_time"`
	// prevent unkeyed literal initialization
	_ struct{}
}

type ExemplarsConfig struct {
	Enabled         bool `mapstructure:"enabled"`
	MaxPerDataPoint int  `mapstructure:"max_per_data_point"`
	// prevent unkeyed literal initialization
	_ struct{}
}

type ExponentialHistogramConfig struct {
	MaxSize int32 `mapstructure:"max_size"`
	// prevent unkeyed literal initialization
	_ struct{}
}

type ExplicitHistogramConfig struct {
	// Buckets is the list of durations representing explicit histogram buckets.
	Buckets []time.Duration `mapstructure:"buckets"`
	// prevent unkeyed literal initialization
	_ struct{}
}

type EventsConfig struct {
	// Enabled is a flag to enable events.
	Enabled bool `mapstructure:"enabled"`
	// Dimensions defines the list of dimensions to add to the events metric.
	Dimensions []Dimension `mapstructure:"dimensions"`
	// prevent unkeyed literal initialization
	_ struct{}
}

var _ confmap.Validator = (*Config)(nil)

// Validate checks if the processor configuration is valid
func (c Config) Validate() error {
	if err := validateDimensions(c.Dimensions); err != nil {
		return fmt.Errorf("failed validating dimensions: %w", err)
	}
	if err := validateDimensions(c.CallsDimensions); err != nil {
		return fmt.Errorf("failed validating calls dimensions: %w", err)
	}
	if err := validateDimensions(c.Histogram.Dimensions); err != nil {
		return fmt.Errorf("failed validating histogram dimensions: %w", err)
	}
	if err := validateEventDimensions(c.Events.Enabled, c.Events.Dimensions); err != nil {
		return fmt.Errorf("failed validating event dimensions: %w", err)
	}

	if c.Histogram.Explicit.HasValue() && c.Histogram.Exponential.HasValue() {
		return errors.New("use either `explicit` or `exponential` buckets histogram")
	}

	if c.MetricsFlushInterval < 0 {
		return fmt.Errorf("invalid metrics_flush_interval: %v, the duration should be positive", c.MetricsFlushInterval)
	}

	if c.MetricsExpiration < 0 {
		return fmt.Errorf("invalid metrics_expiration: %v, the duration should be positive", c.MetricsExpiration)
	}

	if c.SeriesExpiration < 0 {
		return fmt.Errorf("invalid series_expiration: %v, the duration should be positive", c.SeriesExpiration)
	}

	if c.GetAggregationTemporality() == pmetric.AggregationTemporalityDelta &&
		c.GetDeltaStartTime() == deltaStartTimePreviousDataPoint &&
		c.GetDeltaTimestampCacheSize() <= 0 {
		return fmt.Errorf(
			"invalid delta timestamp cache size: %v, the maximum number of the items in the cache should be positive",
			c.GetDeltaTimestampCacheSize(),
		)
	}

	if c.AggregationCardinalityLimit < 0 {
		return fmt.Errorf("invalid aggregation_cardinality_limit: %v, the limit should be positive", c.AggregationCardinalityLimit)
	}

	if c.Exemplars.Enabled && c.Exemplars.MaxPerDataPoint < 0 {
		return fmt.Errorf("invalid max_per_data_point: %v, the value should be positive", c.Exemplars.MaxPerDataPoint)
	}

	switch c.GetDeltaStartTime() {
	case deltaStartTimePreviousDataPoint, deltaStartTimePreviousFlush:
	default:
		return fmt.Errorf("invalid delta_start_time: %q, must be one of %q or %q", c.DeltaStartTime, deltaStartTimePreviousDataPoint, deltaStartTimePreviousFlush)
	}

	return nil
}

// GetAggregationTemporality converts the string value given in the config into a AggregationTemporality.
// Returns cumulative, unless delta is correctly specified.
func (c Config) GetAggregationTemporality() pmetric.AggregationTemporality {
	if c.AggregationTemporality == delta {
		return pmetric.AggregationTemporalityDelta
	}
	return pmetric.AggregationTemporalityCumulative
}

func (c Config) GetDeltaTimestampCacheSize() int {
	if c.TimestampCacheSize != nil {
		return *c.TimestampCacheSize
	}
	return max(minDefaultDeltaTimestampCacheSize, c.ResourceMetricsCacheSize*defaultDeltaTimestampCacheSizeMultiplier)
}

// GetDeltaStartTime returns the configured delta start time strategy, defaulting to previous_data_point
func (c Config) GetDeltaStartTime() string {
	if c.DeltaStartTime == "" {
		return deltaStartTimePreviousDataPoint
	}
	return c.DeltaStartTime
}

// validateDimensions checks duplicates for reserved dimensions and additional dimensions, and
// enforces that each entry sets exactly one of Name or Glob.
func validateDimensions(dimensions []Dimension) error {
	labelNames := make(map[string]struct{})
	intervalLabels := []string{serviceNameKey, spanKindKey, statusCodeKey, spanNameKey}
	if metadata.ConnectorSpanmetricsIncludeCollectorInstanceIDFeatureGate.IsEnabled() {
		intervalLabels = append(intervalLabels, collectorInstanceKey)
	}

	for _, key := range intervalLabels {
		labelNames[key] = struct{}{}
	}

	globs := make(map[string]glob.Pattern)
	for _, d := range dimensions {
		switch {
		case d.Name != "" && d.Glob != "":
			return fmt.Errorf("dimension entry must set only one of `name` or `glob`, got both: name=%q glob=%q", d.Name, d.Glob)
		case d.Name == "" && d.Glob == "":
			return errors.New("dimension entry must set one of `name` or `glob`")
		case d.Name != "":
			if _, ok := labelNames[d.Name]; ok {
				return fmt.Errorf("duplicate dimension name %q", d.Name)
			}
			labelNames[d.Name] = struct{}{}
		default: // Glob != ""
			if d.Default != nil {
				return fmt.Errorf("`default` is not supported on `glob` dimension %q", d.Glob)
			}
			compiledGlob, err := glob.Compile(d.Glob, '.')
			if err != nil {
				return fmt.Errorf("invalid dimension glob %q: %w", d.Glob, err)
			}
			globs[d.Glob] = *compiledGlob
		}
	}

	for name := range labelNames {
		for stringGlob, compiledGlob := range globs {
			if compiledGlob.Match(name) {
				return fmt.Errorf("duplicate dimension name %q conflicting with glob %q", name, stringGlob)
			}
		}
	}

	return nil
}

// validateEventDimensions checks for empty and duplicates for the dimensions configured.
func validateEventDimensions(enabled bool, dimensions []Dimension) error {
	if !enabled {
		return nil
	}
	if len(dimensions) == 0 {
		return errors.New("no dimensions configured for events")
	}
	return validateDimensions(dimensions)
}
