// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package statsdreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver"

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"go.opentelemetry.io/collector/config/confignet"
	"go.uber.org/multierr"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/expohisto/structure"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/protocol"
)

// Config defines configuration for StatsD receiver.
type Config struct {
	NetAddr                 confignet.AddrConfig `mapstructure:",squash"`
	AggregationInterval     time.Duration        `mapstructure:"aggregation_interval"`
	EnableIPOnlyAggregation bool                 `mapstructure:"enable_ip_only_aggregation"`
	IgnoreHost              bool                 `mapstructure:"ignore_host"`
	EnableMetricType        bool                 `mapstructure:"enable_metric_type"`
	EnableSimpleTags        bool                 `mapstructure:"enable_simple_tags"`
	IsMonotonicCounter      bool                 `mapstructure:"is_monotonic_counter"`
	// CounterType specifies how counter values are represented in exported metrics.
	// Valid values: "int" (default), "float", "stochastic_int".
	CounterType           protocol.CounterType             `mapstructure:"counter_type"`
	TimerHistogramMapping []protocol.TimerHistogramMapping `mapstructure:"timer_histogram_mapping"`
	// Will only be used when transport set to 'unixgram'.
	SocketPermissions os.FileMode `mapstructure:"socket_permissions"`
	// SocketBufferSize sets SO_RCVBUF on the listening socket (bytes).
	// Only used when transport is 'unixgram'. 0 = OS default.
	SocketBufferSize int `mapstructure:"socket_buffer_size"`
	// RateLimit configures optional per-client rate limiting on incoming StatsD lines.
	RateLimit RateLimitConfig `mapstructure:"rate_limit"`
}

// RateLimitConfig configures per-client rate limiting for the StatsD receiver.
type RateLimitConfig struct {
	// MaxLinesPerSecond caps accepted StatsD lines per second per client. 0 disables rate limiting.
	MaxLinesPerSecond int `mapstructure:"max_lines_per_second"`
	// Burst is the maximum burst of StatsD lines per client. Defaults to MaxLinesPerSecond when 0.
	Burst int `mapstructure:"burst"`
	// KeyTag optionally extracts the client key from a DogStatsD tag (for example, "k8s.pod.ip")
	// when traffic is forwarded through a local proxy or unixgram socket. When empty, the remote IP is used.
	KeyTag string `mapstructure:"key_tag"`
	// Enforce drops lines exceeding the limit when true. When false, lines are still processed and only counted/logged.
	Enforce bool `mapstructure:"enforce"`
	// MaxClients bounds the number of tracked per-client buckets (default 4096).
	MaxClients int `mapstructure:"max_clients"`
	// ClientTTL evicts idle client buckets after this duration (default 5m).
	ClientTTL time.Duration `mapstructure:"client_ttl"`
}

func (c *Config) Validate() error {
	var errs error

	if c.AggregationInterval <= 0 {
		errs = multierr.Append(errs, errors.New("aggregation_interval must be a positive duration"))
	}

	if c.RateLimit.MaxLinesPerSecond < 0 {
		errs = multierr.Append(errs, errors.New("rate_limit.max_lines_per_second must be non-negative"))
	}
	if c.RateLimit.Burst < 0 {
		errs = multierr.Append(errs, errors.New("rate_limit.burst must be non-negative"))
	}
	if c.RateLimit.MaxClients < 0 {
		errs = multierr.Append(errs, errors.New("rate_limit.max_clients must be non-negative"))
	}
	if c.RateLimit.ClientTTL < 0 {
		errs = multierr.Append(errs, errors.New("rate_limit.client_ttl must be non-negative"))
	}
	if strings.ContainsAny(c.RateLimit.KeyTag, ":,|#") {
		errs = multierr.Append(errs, errors.New("rate_limit.key_tag must not contain ':', ',', '|', or '#'"))
	}

	switch c.CounterType {
	case "", protocol.CounterTypeInt, protocol.CounterTypeFloat, protocol.CounterTypeStochasticInt:
		// valid
	default:
		errs = multierr.Append(errs, fmt.Errorf("invalid counter_type: %s, must be one of: int, float, stochastic_int", c.CounterType))
	}

	var TimerHistogramMappingMissingObjectName bool
	for _, eachMap := range c.TimerHistogramMapping {
		if eachMap.StatsdType == "" {
			TimerHistogramMappingMissingObjectName = true
			break
		}

		switch eachMap.StatsdType {
		case protocol.TimingTypeName, protocol.TimingAltTypeName, protocol.HistogramTypeName, protocol.DistributionTypeName:
			// do nothing
		default:
			errs = multierr.Append(errs, fmt.Errorf("statsd_type is not a supported mapping for histogram and timing metrics: %s", eachMap.StatsdType))
		}

		if eachMap.ObserverType == "" {
			TimerHistogramMappingMissingObjectName = true
			break
		}

		switch eachMap.ObserverType {
		case protocol.GaugeObserver, protocol.SummaryObserver, protocol.HistogramObserver:
			// do nothing
		default:
			errs = multierr.Append(errs, fmt.Errorf("observer_type is not supported for histogram and timing metrics: %s", eachMap.ObserverType))
		}

		if eachMap.ObserverType == protocol.HistogramObserver {
			if eachMap.Histogram.MaxSize != 0 && (eachMap.Histogram.MaxSize < structure.MinSize || eachMap.Histogram.MaxSize > structure.MaximumMaxSize) {
				errs = multierr.Append(errs, fmt.Errorf("histogram max_size out of range: %v", eachMap.Histogram.MaxSize))
			}

			if eachMap.Histogram.ExplicitBuckets != nil {
				if err := c.validateExplicitBuckets(eachMap.Histogram.ExplicitBuckets); err != nil {
					errs = multierr.Append(errs, err)
				}
			}
		} else if eachMap.ObserverType != protocol.HistogramObserver {
			// Non-histogram observer w/ histogram config
			if eachMap.Histogram.MaxSize != 0 || eachMap.Histogram.ExplicitBuckets != nil {
				errs = multierr.Append(errs, errors.New("histogram configuration requires observer_type: histogram"))
			}
		}
		if len(eachMap.Summary.Percentiles) != 0 {
			for _, percentile := range eachMap.Summary.Percentiles {
				if percentile > 100 || percentile < 0 {
					errs = multierr.Append(errs, fmt.Errorf("summary percentiles out of [0, 100] range: %v", percentile))
				}
			}
			if eachMap.ObserverType != protocol.SummaryObserver {
				errs = multierr.Append(errs, errors.New("summary configuration requires observer_type: summary"))
			}
		}
	}

	if TimerHistogramMappingMissingObjectName {
		errs = multierr.Append(errs, errors.New("must specify object id for all TimerHistogramMappings"))
	}

	return errs
}

func (*Config) validateExplicitBuckets(explicitBuckets []protocol.ExplicitBucket) error {
	var errs error
	for i, eb := range explicitBuckets {
		if eb.MatcherPattern == "" {
			errs = multierr.Append(errs, fmt.Errorf("explicit bucket [%d] matcher_pattern must not be empty", i))
		}
		if _, err := regexp.Compile(eb.MatcherPattern); err != nil {
			errs = multierr.Append(errs, fmt.Errorf("explicit bucket [%d] matcher_pattern is not a valid regular expression: %w", i, err))
		}
		if len(eb.Buckets) == 0 {
			return multierr.Append(errs, fmt.Errorf("explicit bucket [%d] buckets must not be empty", i))
		}
		for j := 0; j < len(eb.Buckets)-1; j++ {
			if eb.Buckets[j] > eb.Buckets[j+1] {
				errs = multierr.Append(errs, fmt.Errorf("explicit bucket [%d] buckets are not unique or not ascendingly sorted %+v", i, eb.Buckets))
				break
			}
		}
	}
	return errs
}
