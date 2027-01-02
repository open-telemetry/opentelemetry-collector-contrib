// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filterprocessor

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/featuregate"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/condition"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/metadata"
)

func assertConfigContainsDefaultFunctions(t *testing.T, config Config) {
	t.Helper()
	for _, f := range DefaultLogFunctions() {
		assert.Contains(t, config.logFunctions, f.Name(), "missing log function %v", f.Name())
	}
	for _, f := range DefaultDataPointFunctions() {
		assert.Contains(t, config.dataPointFunctions, f.Name(), "missing data point function %v", f.Name())
	}
	for _, f := range DefaultMetricFunctions() {
		assert.Contains(t, config.metricFunctions, f.Name(), "missing metric function %v", f.Name())
	}
	for _, f := range DefaultSpanFunctions() {
		assert.Contains(t, config.spanFunctions, f.Name(), "missing span function %v", f.Name())
	}
	for _, f := range DefaultSpanEventFunctions() {
		assert.Contains(t, config.spanEventFunctions, f.Name(), "missing span event function %v", f.Name())
	}
	for _, f := range defaultProfileFunctionsMap() {
		assert.Contains(t, config.profileFunctions, f.Name(), "missing profile function %v", f.Name())
	}
}

func TestLoadingConfigOTTL(t *testing.T) {
	tests := []struct {
		id           component.ID
		expected     *Config
		errorMessage string
	}{
		{
			id: component.MustNewIDWithName("filter", "ottl"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				Traces: TraceFilters{
					ResourceConditions: []string{
						`attributes["test"] == "pass"`,
					},
					SpanConditions: []string{
						`attributes["test"] == "pass"`,
					},
					SpanEventConditions: []string{
						`attributes["test"] == "pass"`,
					},
				},
				Metrics: MetricFilters{
					ResourceConditions: []string{
						`attributes["test"] == "pass"`,
					},
					MetricConditions: []string{
						`name == "pass"`,
					},
					DataPointConditions: []string{
						`attributes["test"] == "pass"`,
					},
				},
				Logs: LogFilters{
					ResourceConditions: []string{
						`attributes["test"] == "pass"`,
					},
					LogConditions: []string{
						`attributes["test"] == "pass"`,
					},
				},
				Profiles: ProfileFilters{
					ResourceConditions: []string{
						`attributes["test"] == "pass"`,
					},
					ProfileConditions: []string{
						`attributes["test"] == "pass"`,
					},
				},
			},
		},
		{
			id: component.MustNewIDWithName("filter", "multiline"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				Traces: TraceFilters{
					SpanConditions: []string{
						`attributes["test"] == "pass"`,
						`attributes["test"] == "also pass"`,
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "bad_syntax_span"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "bad_syntax_spanevent"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "bad_syntax_metric"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "bad_syntax_datapoint"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "bad_syntax_log"),
		},
		{
			id: component.NewIDWithName(metadata.Type, "context_inferred_trace"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				TraceConditions: []ContextConditions{
					{
						Conditions: []string{`span.attributes["test"] == "pass"`},
						ErrorMode:  "",
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "context_inferred_metric"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				MetricConditions: []ContextConditions{
					{
						Conditions: []string{`metric.name == "pass"`},
						ErrorMode:  "",
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "context_inferred_log"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				LogConditions: []ContextConditions{
					{
						Conditions: []string{`log.attributes["test"] == "pass"`},
						ErrorMode:  "",
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "context_inferred_profile"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				ProfileConditions: []ContextConditions{
					{
						Conditions: []string{`profile.attributes["test"] == "pass"`},
						ErrorMode:  "",
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "context_inferred_with_error_mode"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				TraceConditions: []ContextConditions{
					{
						Conditions: []string{`span.attributes["test"] == "pass"`},
						ErrorMode:  "",
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "context_inferred_multiple_conditions"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				TraceConditions: []ContextConditions{
					{
						Conditions: []string{
							`span.attributes["test"] == "pass"`,
							`span.attributes["test2"] == "also pass"`,
						},
						ErrorMode: "",
					},
					{
						Conditions: []string{`span.attributes["event"] == "pass"`},
						ErrorMode:  "",
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "context_conditions_error_mode"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				TraceConditions: []ContextConditions{
					{
						Conditions: []string{`span.attributes["test"] == "pass"`},
						ErrorMode:  ottl.SilentError,
					},
				},
				MetricConditions: []ContextConditions{
					{
						Conditions: []string{`metric.name == "pass"`},
						ErrorMode:  ottl.SilentError,
					},
				},
				LogConditions: []ContextConditions{
					{
						Conditions: []string{`log.attributes["test"] == "pass"`},
						ErrorMode:  ottl.PropagateError,
					},
				},
				ProfileConditions: []ContextConditions{
					{
						Conditions: []string{`profile.attributes["test"] == "pass"`},
						ErrorMode:  ottl.SilentError,
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "flat_style"),
			expected: &Config{
				ErrorMode:         ottl.IgnoreError,
				TraceConditions:   getInferredContextConditions("span"),
				MetricConditions:  getInferredContextConditions("datapoint"),
				LogConditions:     getInferredContextConditions("log"),
				ProfileConditions: getInferredContextConditions("profile"),
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "advance_style"),
			expected: &Config{
				ErrorMode: ottl.IgnoreError,
				TraceConditions: []ContextConditions{
					getDefinedContextConditions("span"),
					getDefinedContextConditions("spanevent"),
					getDefinedContextConditions("scope"),
					getDefinedContextConditions("resource"),
				},
				MetricConditions: []ContextConditions{
					{
						Conditions: []string{`name == "pass"`},
						Context:    "metric",
					},
					getDefinedContextConditions("datapoint"),
					getDefinedContextConditions("scope"),
					getDefinedContextConditions("resource"),
				},
				LogConditions: []ContextConditions{
					getDefinedContextConditions("log"),
					getDefinedContextConditions("scope"),
					getDefinedContextConditions("resource"),
				},
				ProfileConditions: []ContextConditions{
					getDefinedContextConditions("profile"),
					getDefinedContextConditions("scope"),
					getDefinedContextConditions("resource"),
				},
			},
		},
		{
			id:           component.NewIDWithName(metadata.Type, "mix_trace_conditions"),
			errorMessage: `cannot use context inferred trace conditions "trace_conditions" and the settings "traces.resource", "traces.span", "traces.spanevent" at the same time`,
		},
		{
			id:           component.NewIDWithName(metadata.Type, "mix_metric_conditions"),
			errorMessage: `cannot use context inferred metric conditions "metric_conditions" and the settings "metrics.resource", "metrics.metric", "metrics.datapoint" at the same time`,
		},
		{
			id:           component.NewIDWithName(metadata.Type, "mix_log_conditions"),
			errorMessage: `cannot use context inferred log conditions "log_conditions" and the settings "logs.resource", "logs.log_record" at the same time`,
		},
		{
			id:           component.NewIDWithName(metadata.Type, "mix_profile_conditions"),
			errorMessage: `cannot use context inferred profile conditions "profile_conditions" and the settings "profiles.resource", "profiles.profile" at the same time`,
		},
		{
			id:           component.NewIDWithName(metadata.Type, "bad_syntax_context_inferred_trace"),
			errorMessage: `1:23: condition has invalid syntax: (expected Field ("." Field)*)`,
		},
		{
			id:           component.NewIDWithName(metadata.Type, "bad_syntax_context_inferred_metric"),
			errorMessage: "1:1: condition failed to parse near `invalid_fu`: converter names must start with an uppercase letter but got 'invalid_function'",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "bad_syntax_context_inferred_log"),
			errorMessage: "1:11: condition has invalid syntax near `condition`: (expected <opcomparison> Value)",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "bad_syntax_context_inferred_profile"),
			errorMessage: "1:11: condition has invalid syntax near `condition`: (expected <opcomparison> Value)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config_ottl.yaml"))
			require.NoError(t, err)

			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			if tt.expected == nil {
				err = confmap.Validate(cfg)
				assert.Error(t, err)

				if tt.errorMessage != "" {
					assert.EqualError(t, err, tt.errorMessage)
				}
			} else {
				assert.NoError(t, confmap.Validate(cfg))
				assert.EqualExportedValues(t, tt.expected, cfg)
				assertConfigContainsDefaultFunctions(t, *cfg.(*Config))
			}
		})
	}
}

func Test_UnknownErrorMode(t *testing.T) {
	id := component.NewIDWithName(metadata.Type, "unknown_error_mode")

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config_ottl.yaml"))
	require.NoError(t, err)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(id.String())
	require.NoError(t, err)
	assert.ErrorContains(t, sub.Unmarshal(cfg), "unknown error mode test")
}

func Test_UnknownContext(t *testing.T) {
	id := component.NewIDWithName(metadata.Type, "unknown_context")

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config_ottl.yaml"))
	require.NoError(t, err)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(id.String())
	require.NoError(t, err)
	assert.ErrorContains(t, sub.Unmarshal(cfg), "unknown context abc")
}

func Test_EmptyFlatStyle(t *testing.T) {
	id := component.NewIDWithName(metadata.Type, "empty_flat_style")

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config_ottl.yaml"))
	require.NoError(t, err)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(id.String())
	require.NoError(t, err)
	assert.ErrorContains(t, sub.Unmarshal(cfg), "condition cannot be empty")
}

func Test_InvalidConditionsType(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	conf := confmap.NewFromStringMap(map[string]any{"log_conditions": `log.body == "test"`})

	assert.EqualError(t, cfg.Unmarshal(conf), "invalid log_conditions type, expected: array, got: string")
}

func Test_MixedConfigurationStyles(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config_ottl.yaml"))
	require.NoError(t, err)

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "mixed_advance_and_flat_styles").String())
	require.NoError(t, err)
	assert.ErrorContains(t, sub.Unmarshal(cfg), "configuring multiple configuration styles is not supported")
}

func TestContextID_UnmarshalText(t *testing.T) {
	valid := []ContextID{ContextIDResource, ContextIDScope, ContextIDSpan, ContextIDSpanEvent, ContextIDMetric, ContextIDDataPoint, ContextIDLog, ContextIDProfile}
	for _, want := range valid {
		t.Run(string(want), func(t *testing.T) {
			var got ContextID
			require.NoError(t, got.UnmarshalText([]byte(want)))
			assert.Equal(t, want, got)
		})
	}

	t.Run("known to the condition package", func(t *testing.T) {
		for _, want := range valid {
			var got condition.ContextID
			require.NoError(t, got.UnmarshalText([]byte(want)))
			assert.Equal(t, condition.ContextID(want), got)
		}
	})

	t.Run("normalizes case", func(t *testing.T) {
		var got ContextID
		require.NoError(t, got.UnmarshalText([]byte("SPAN")))
		assert.Equal(t, ContextIDSpan, got)
	})

	t.Run("rejects unknown context", func(t *testing.T) {
		var got ContextID
		err := got.UnmarshalText([]byte("nonsense"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown context")
	})
}

func TestContextConditions_GetConditions(t *testing.T) {
	cc := ContextConditions{Conditions: []string{"a", "b"}}
	assert.Equal(t, []string{"a", "b"}, cc.GetConditions())
}

func TestContextConditions_MatchesCondition(t *testing.T) {
	public := reflect.TypeFor[ContextConditions]()
	internal := reflect.TypeFor[condition.ContextConditions]()
	require.Equal(t, internal.NumField(), public.NumField())
	for i := range public.NumField() {
		assert.Equal(t, internal.Field(i).Name, public.Field(i).Name)
		assert.Equal(t, internal.Field(i).Tag, public.Field(i).Tag)
	}
}

func TestContextConditions_toCondition(t *testing.T) {
	cc := ContextConditions{
		Context:    ContextIDSpan,
		Conditions: []string{"c"},
		ErrorMode:  ottl.PropagateError,
	}
	expected := condition.ContextConditions{
		Context:    condition.Span,
		Conditions: []string{"c"},
		ErrorMode:  ottl.PropagateError,
	}
	assert.Equal(t, expected, cc.toCondition())
}

func disableProfilesFeatureGate(t *testing.T) {
	original := metadata.ProcessorFilterEnableProfilesFeatureGate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorFilterEnableProfilesFeatureGate.ID(), false))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorFilterEnableProfilesFeatureGate.ID(), original))
	})
}

func Test_LoadConfig_ProfilesGateDisabled(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		id      component.ID
		wantErr error
	}{
		{
			name:    "profile_conditions",
			file:    "config_ottl.yaml",
			id:      component.NewIDWithName(metadata.Type, "context_inferred_profile"),
			wantErr: errProfileConditionsGateDisabled,
		},
		{
			name:    "profiles",
			file:    "config_profiles.yaml",
			id:      component.NewIDWithName(metadata.Type, "profiles"),
			wantErr: errProfilesConfigGateDisabled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			disableProfilesFeatureGate(t)

			cm, err := confmaptest.LoadConf(filepath.Join("testdata", tt.file))
			require.NoError(t, err)

			cfg := NewFactory().CreateDefaultConfig()
			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))
			assert.ErrorIs(t, confmap.Validate(cfg), tt.wantErr)
		})
	}
}

func Test_Validate_ProfilesGateDisabledSkipsParsing(t *testing.T) {
	tests := []struct {
		name    string
		cfg     func(*Config)
		wantErr error
	}{
		{
			name: "profile_conditions",
			cfg: func(cfg *Config) {
				cfg.ProfileConditions = []ContextConditions{
					{
						Context:    "profile",
						Conditions: []string{`attributes["test"] ==`},
					},
				}
			},
			wantErr: errProfileConditionsGateDisabled,
		},
		{
			name: "profiles.resource",
			cfg: func(cfg *Config) {
				cfg.Profiles.ResourceConditions = []string{`attributes["test"] ==`}
			},
			wantErr: errProfilesConfigGateDisabled,
		},
		{
			name: "profiles.profile",
			cfg: func(cfg *Config) {
				cfg.Profiles.ProfileConditions = []string{`attributes["test"] ==`}
			},
			wantErr: errProfilesConfigGateDisabled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			disableProfilesFeatureGate(t)

			cfg := NewFactory().CreateDefaultConfig().(*Config)
			tt.cfg(cfg)
			assert.Equal(t, tt.wantErr, cfg.Validate())
		})
	}
}

func Test_Validate_ProfilesGateDisabledOtherSignals(t *testing.T) {
	disableProfilesFeatureGate(t)

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.TraceConditions = []ContextConditions{
		{
			Conditions: []string{`span.attributes["test"] == "pass"`},
		},
	}
	cfg.Logs.LogConditions = []string{`attributes["test"] == "pass"`}
	assert.NoError(t, cfg.Validate())
}

func getInferredContextConditions(prefix string) []ContextConditions {
	return []ContextConditions{
		{
			Conditions: getConditionStrings(prefix),
		},
	}
}

func getDefinedContextConditions(prefix string) ContextConditions {
	return ContextConditions{
		Conditions: getConditionStrings(""),
		Context:    ContextID(prefix),
	}
}

func getConditionStrings(prefix string) []string {
	if prefix != "" && !strings.HasSuffix(prefix, ".") {
		prefix += "."
	}
	return []string{
		fmt.Sprintf(`%sattributes["test"] == "pass"`, prefix),
		fmt.Sprintf(`%sattributes["another"] == "pass"`, prefix),
	}
}
