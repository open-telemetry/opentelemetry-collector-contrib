// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filterprocessor

import (
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/condition"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/metadata"
)

func TestDeprecatedConditionsWarning(t *testing.T) {
	newTraces := func(set processor.Settings, cfg *Config) error {
		_, err := newFilterSpansProcessor(set, cfg)
		return err
	}
	newMetrics := func(set processor.Settings, cfg *Config) error {
		_, err := newFilterMetricProcessor(set, cfg)
		return err
	}
	newLogs := func(set processor.Settings, cfg *Config) error {
		_, err := newFilterLogsProcessor(set, cfg)
		return err
	}
	newProfiles := func(set processor.Settings, cfg *Config) error {
		_, err := newFilterProfilesProcessor(set, cfg)
		return err
	}

	allKeys := []string{
		"traces.resource", "traces.span", "traces.spanevent",
		"metrics.resource", "metrics.metric", "metrics.datapoint",
		"logs.resource", "logs.log_record",
		"profiles.resource", "profiles.profile",
	}

	tests := []struct {
		name        string
		create      func(processor.Settings, *Config) error
		configure   func(*Config)
		wantKeys    []string
		replacement string
	}{
		{
			name:        "traces.resource",
			create:      newTraces,
			configure:   func(cfg *Config) { cfg.Traces.ResourceConditions = []string{"true"} },
			wantKeys:    []string{"traces.resource"},
			replacement: "trace_conditions",
		},
		{
			name:        "traces.span",
			create:      newTraces,
			configure:   func(cfg *Config) { cfg.Traces.SpanConditions = []string{"true"} },
			wantKeys:    []string{"traces.span"},
			replacement: "trace_conditions",
		},
		{
			name:        "traces.spanevent",
			create:      newTraces,
			configure:   func(cfg *Config) { cfg.Traces.SpanEventConditions = []string{"true"} },
			wantKeys:    []string{"traces.spanevent"},
			replacement: "trace_conditions",
		},
		{
			name:   "traces all",
			create: newTraces,
			configure: func(cfg *Config) {
				cfg.Traces.ResourceConditions = []string{"true"}
				cfg.Traces.SpanConditions = []string{"true"}
				cfg.Traces.SpanEventConditions = []string{"true"}
			},
			wantKeys:    []string{"traces.resource", "traces.span", "traces.spanevent"},
			replacement: "trace_conditions",
		},
		{
			name:   "trace_conditions only",
			create: newTraces,
			configure: func(cfg *Config) {
				cfg.TraceConditions = []condition.ContextConditions{{Conditions: []string{`span.name == "x"`}}}
			},
		},
		{
			name:        "metrics.resource",
			create:      newMetrics,
			configure:   func(cfg *Config) { cfg.Metrics.ResourceConditions = []string{"true"} },
			wantKeys:    []string{"metrics.resource"},
			replacement: "metric_conditions",
		},
		{
			name:        "metrics.metric",
			create:      newMetrics,
			configure:   func(cfg *Config) { cfg.Metrics.MetricConditions = []string{"true"} },
			wantKeys:    []string{"metrics.metric"},
			replacement: "metric_conditions",
		},
		{
			name:        "metrics.datapoint",
			create:      newMetrics,
			configure:   func(cfg *Config) { cfg.Metrics.DataPointConditions = []string{"true"} },
			wantKeys:    []string{"metrics.datapoint"},
			replacement: "metric_conditions",
		},
		{
			name:   "metrics all",
			create: newMetrics,
			configure: func(cfg *Config) {
				cfg.Metrics.ResourceConditions = []string{"true"}
				cfg.Metrics.MetricConditions = []string{"true"}
				cfg.Metrics.DataPointConditions = []string{"true"}
			},
			wantKeys:    []string{"metrics.resource", "metrics.metric", "metrics.datapoint"},
			replacement: "metric_conditions",
		},
		{
			name:   "metric_conditions only",
			create: newMetrics,
			configure: func(cfg *Config) {
				cfg.MetricConditions = []condition.ContextConditions{{Conditions: []string{`metric.name == "x"`}}}
			},
		},
		{
			name:        "logs.resource",
			create:      newLogs,
			configure:   func(cfg *Config) { cfg.Logs.ResourceConditions = []string{"true"} },
			wantKeys:    []string{"logs.resource"},
			replacement: "log_conditions",
		},
		{
			name:        "logs.log_record",
			create:      newLogs,
			configure:   func(cfg *Config) { cfg.Logs.LogConditions = []string{"true"} },
			wantKeys:    []string{"logs.log_record"},
			replacement: "log_conditions",
		},
		{
			name:   "logs all",
			create: newLogs,
			configure: func(cfg *Config) {
				cfg.Logs.ResourceConditions = []string{"true"}
				cfg.Logs.LogConditions = []string{"true"}
			},
			wantKeys:    []string{"logs.resource", "logs.log_record"},
			replacement: "log_conditions",
		},
		{
			name:   "log_conditions only",
			create: newLogs,
			configure: func(cfg *Config) {
				cfg.LogConditions = []condition.ContextConditions{{Conditions: []string{`log.body == "x"`}}}
			},
		},
		{
			name:        "profiles.resource",
			create:      newProfiles,
			configure:   func(cfg *Config) { cfg.Profiles.ResourceConditions = []string{"true"} },
			wantKeys:    []string{"profiles.resource"},
			replacement: "profile_conditions",
		},
		{
			name:        "profiles.profile",
			create:      newProfiles,
			configure:   func(cfg *Config) { cfg.Profiles.ProfileConditions = []string{"true"} },
			wantKeys:    []string{"profiles.profile"},
			replacement: "profile_conditions",
		},
		{
			name:   "profiles all",
			create: newProfiles,
			configure: func(cfg *Config) {
				cfg.Profiles.ResourceConditions = []string{"true"}
				cfg.Profiles.ProfileConditions = []string{"true"}
			},
			wantKeys:    []string{"profiles.resource", "profiles.profile"},
			replacement: "profile_conditions",
		},
		{
			name:   "profile_conditions only",
			create: newProfiles,
			configure: func(cfg *Config) {
				cfg.ProfileConditions = []condition.ContextConditions{{Conditions: []string{`profile.original_payload_format == "x"`}}}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := NewFactory().CreateDefaultConfig().(*Config)
			tt.configure(cfg)

			core, logs := observer.New(zapcore.WarnLevel)
			set := processortest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)

			require.NoError(t, tt.create(set, cfg))

			if len(tt.wantKeys) == 0 {
				assert.Zero(t, logs.Len(), "expected no warnings, got %v", logs.All())
				return
			}

			entries := logs.All()
			require.Len(t, entries, 1)
			entry := entries[0]
			assert.Equal(t, zapcore.WarnLevel, entry.Level)
			assert.Contains(t, entry.Message, strconv.Quote(tt.replacement))
			for _, key := range allKeys {
				if slices.Contains(tt.wantKeys, key) {
					assert.Contains(t, entry.Message, strconv.Quote(key))
				} else {
					assert.NotContains(t, entry.Message, strconv.Quote(key))
				}
			}

			fields := entry.ContextMap()
			assert.Equal(t, tt.replacement, fields["replacement"])
			assert.ElementsMatch(t, tt.wantKeys, fields["deprecated_options"])
		})
	}
}
