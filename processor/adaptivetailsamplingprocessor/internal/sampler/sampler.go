// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package sampler provides sampler implementations used by the adaptive tail sampling
// processor. Each sampler returns a positive integer sample rate where rate N
// means "keep 1 in N traces."
package sampler // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/adaptivetailsamplingprocessor/internal/sampler"

import (
	"errors"
	"sync"
	"time"

	dynsampler "github.com/honeycombio/dynsampler-go"
)

// Sampler returns the sample rate that should apply to a trace.
// Rate 1 means keep every trace; higher rates mean keep 1-in-N.
type Sampler interface {
	// GetSampleRate returns the sample rate for the given key. spanCount is the
	// number of spans that triggered the lookup, used by adaptive samplers to
	// weight their observations.
	GetSampleRate(key string, spanCount int) int
	// Start initializes any background state. Safe to call multiple times.
	Start() error
	// Stop releases any resources. Safe to call multiple times.
	Stop() error
}

// AlwaysSample returns rate 1 for every key.
type AlwaysSample struct{}

// NewAlwaysSample returns a sampler that keeps every trace.
func NewAlwaysSample() Sampler { return AlwaysSample{} }

// GetSampleRate implements Sampler.
func (AlwaysSample) GetSampleRate(string, int) int { return 1 }

// Start implements Sampler.
func (AlwaysSample) Start() error { return nil }

// Stop implements Sampler.
func (AlwaysSample) Stop() error { return nil }

// ProbabilitySampler is implemented by samplers that keep a fixed fraction of
// traces which is not necessarily expressible as an integer 1-in-N rate (for
// example 75%). When a sampler implements it, the processor derives the
// sampling threshold from Probability instead of from GetSampleRate.
type ProbabilitySampler interface {
	// Probability returns the keep probability in (0, 1].
	Probability() float64
}

// Deterministic keeps a fixed percentage of traces.
type Deterministic struct {
	rate        int
	probability float64
}

// NewDeterministic constructs a deterministic sampler from a target percentage in (0, 100].
func NewDeterministic(percentage float64) (Sampler, error) {
	if percentage <= 0 || percentage > 100 {
		return nil, errors.New("probabilistic sampler: sampling_percentage must be in (0, 100]")
	}
	rate := max(int(100.0/percentage), 1)
	return &Deterministic{rate: rate, probability: percentage / 100}, nil
}

// GetSampleRate implements Sampler. The returned rate is the integer part of
// 100/percentage, so it is only exact for percentages that divide 100 evenly;
// Probability carries the exact configured value.
func (d *Deterministic) GetSampleRate(string, int) int { return d.rate }

// Probability implements ProbabilitySampler.
func (d *Deterministic) Probability() float64 { return d.probability }

// Start implements Sampler.
func (*Deterministic) Start() error { return nil }

// Stop implements Sampler.
func (*Deterministic) Stop() error { return nil }

// dynsamplerImpl is the subset of dynsampler-go's Sampler interface used by
// this package. Declared locally so test doubles do not need to satisfy the
// full upstream interface (SaveState, LoadState).
type dynsamplerImpl interface {
	Start() error
	Stop() error
	GetSampleRateMulti(key string, count int) int
	GetMetrics(prefix string) map[string]int64
}

// MetricsProvider returns a set of metric values that expose sampler's internal performance
// counters (request/event counts, keyspace size, burst/interval counts) via GetMetrics.
type MetricsProvider interface {
	// GetMetrics returns metric values with keys prefixed by the passed-in prefix.
	// Must use the same prefix value for every call for a given sampler instance.
	GetMetrics(prefix string) map[string]int64
}

// dynsamplerWrapper adapts any dynsampler-go sampler into our Sampler
// interface. Start/Stop are guarded by sync.Once so they are safe to call
// multiple times.
type dynsamplerWrapper struct {
	inner dynsamplerImpl
	// fallbackRate is applied when the inner sampler has no rate for a key
	// and signals it by returning a non-positive rate. The windowed
	// throughput sampler does this during cold start and for keys it is not
	// tracking (including max_keys overflow); without the fallback those
	// traces would all be kept. The EMA samplers return their own bootstrap
	// rates instead, so the fallback never fires for them.
	fallbackRate int
	startOnce    sync.Once
	startErr     error
	stopOnce     sync.Once
	stopErr      error
}

// GetSampleRate implements Sampler.
func (w *dynsamplerWrapper) GetSampleRate(key string, spanCount int) int {
	if spanCount <= 0 {
		spanCount = 1
	}
	rate := w.inner.GetSampleRateMulti(key, spanCount)
	if rate <= 0 {
		return max(w.fallbackRate, 1)
	}
	return rate
}

// Start implements Sampler.
func (w *dynsamplerWrapper) Start() error {
	w.startOnce.Do(func() { w.startErr = w.inner.Start() })
	return w.startErr
}

// Stop implements Sampler.
func (w *dynsamplerWrapper) Stop() error {
	w.stopOnce.Do(func() { w.stopErr = w.inner.Stop() })
	return w.stopErr
}

// GetMetrics implements MetricsProvider.
func (w *dynsamplerWrapper) GetMetrics(prefix string) map[string]int64 {
	return w.inner.GetMetrics(prefix)
}

// ThroughputGoalSetter is implemented by samplers whose throughput goal can
// be adjusted at runtime. Updating the goal never resets learned per-key
// state. No-op for samplers without a throughput goal.
type ThroughputGoalSetter interface {
	SetGoalThroughputPerSec(goalPerSec int)
}

// SetGoalThroughputPerSec implements ThroughputGoalSetter. A no-op for
// samplers without a throughput goal (e.g. adaptive_percentage).
func (w *dynsamplerWrapper) SetGoalThroughputPerSec(goalPerSec int) {
	if s, ok := w.inner.(interface{ SetGoalThroughputPerSec(int) }); ok {
		s.SetGoalThroughputPerSec(goalPerSec)
	}
}

// EMAPercentageConfig configures the EMA percentage (per-key) sampler.
type EMAPercentageConfig struct {
	GoalSamplingPercentage float64
	AdjustmentInterval     time.Duration
	Weight                 float64
	MaxKeys                int
}

// NewEMAPercentage constructs an EMA percentage sampler from the supplied config.
func NewEMAPercentage(cfg EMAPercentageConfig) (Sampler, error) {
	if cfg.GoalSamplingPercentage <= 0 || cfg.GoalSamplingPercentage > 100 {
		return nil, errors.New("adaptive_percentage sampler: goal_percentage must be in (0, 100]")
	}
	goalRate := max(int(100.0/cfg.GoalSamplingPercentage), 1)
	return &dynsamplerWrapper{
		inner: &dynsampler.EMASampleRate{
			GoalSampleRate:             goalRate,
			AdjustmentIntervalDuration: cfg.AdjustmentInterval,
			Weight:                     cfg.Weight,
			MaxKeys:                    cfg.MaxKeys,
		},
		fallbackRate: goalRate,
	}, nil
}

// EMAThroughputConfig configures the EMA throughput sampler, which targets a
// fixed spans-per-second rate while preserving per-key proportions via EMA.
type EMAThroughputConfig struct {
	GoalThroughputPerSec int
	InitialSamplingRate  int
	AdjustmentInterval   time.Duration
	Weight               float64
	MaxKeys              int
}

// NewEMAThroughput constructs an EMA throughput sampler.
func NewEMAThroughput(cfg EMAThroughputConfig) (Sampler, error) {
	if cfg.GoalThroughputPerSec <= 0 {
		return nil, errors.New("adaptive_throughput (ema) sampler: goal_throughput must be greater than zero")
	}
	return &dynsamplerWrapper{
		inner: &dynsampler.EMAThroughput{
			GoalThroughputPerSec: cfg.GoalThroughputPerSec,
			InitialSampleRate:    cfg.InitialSamplingRate,
			AdjustmentInterval:   cfg.AdjustmentInterval,
			Weight:               cfg.Weight,
			MaxKeys:              cfg.MaxKeys,
		},
		fallbackRate: cfg.InitialSamplingRate,
	}, nil
}

// WindowedThroughputConfig configures the windowed throughput sampler, which
// adjusts rates faster than EMA by decoupling the update frequency from the
// lookback window.
type WindowedThroughputConfig struct {
	GoalThroughputPerSec float64
	InitialSamplingRate  int
	UpdateFrequency      time.Duration
	LookbackFrequency    time.Duration
	MaxKeys              int
}

// NewWindowedThroughput constructs a windowed throughput sampler.
func NewWindowedThroughput(cfg WindowedThroughputConfig) (Sampler, error) {
	if cfg.GoalThroughputPerSec <= 0 {
		return nil, errors.New("adaptive_throughput (windowed) sampler: goal_throughput must be greater than zero")
	}
	// The windowed sampler has no bootstrap rate of its own: it returns 0 for
	// any key it has no computed rate for, which the wrapper's fallback maps
	// to InitialSamplingRate.
	return &dynsamplerWrapper{
		inner: &dynsampler.WindowedThroughput{
			GoalThroughputPerSec:      cfg.GoalThroughputPerSec,
			UpdateFrequencyDuration:   cfg.UpdateFrequency,
			LookbackFrequencyDuration: cfg.LookbackFrequency,
			MaxKeys:                   cfg.MaxKeys,
		},
		fallbackRate: cfg.InitialSamplingRate,
	}, nil
}
