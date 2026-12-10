// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filterprocessor

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/collector/processor/xprocessor"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottldatapoint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlmetric"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlresource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspan"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlspanevent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile/ottlprofile"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/metadata"
)

func TestType(t *testing.T) {
	factory := NewFactory()
	pType := factory.Type()

	assert.Equal(t, pType, metadata.Type)
}

func TestCreateDefaultConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	assert.EqualExportedValues(t, &Config{
		ErrorMode: ottl.IgnoreError,
	}, cfg)
	assertConfigContainsDefaultFunctions(t, *cfg.(*Config))
	assert.NoError(t, componenttest.CheckConfigStruct(cfg))
}

func TestCreateProcessors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		configName     string
		id             string
		tracesSucceed  bool
		metricsSucceed bool
		logsSucceed    bool
	}{
		{
			configName:     "config_ottl.yaml",
			id:             "filter/ottl",
			tracesSucceed:  true,
			metricsSucceed: true,
			logsSucceed:    true,
		},
		{
			configName:     "config_ottl.yaml",
			id:             "filter/flat_style",
			tracesSucceed:  true,
			metricsSucceed: true,
			logsSucceed:    true,
		},
		{
			configName:     "config_ottl.yaml",
			id:             "filter/bad_syntax_span",
			tracesSucceed:  false,
			metricsSucceed: true,
			logsSucceed:    true,
		},
		{
			configName:     "config_ottl.yaml",
			id:             "filter/bad_syntax_metric",
			tracesSucceed:  true,
			metricsSucceed: false,
			logsSucceed:    true,
		},
		{
			configName:     "config_ottl.yaml",
			id:             "filter/bad_syntax_log",
			tracesSucceed:  true,
			metricsSucceed: true,
			logsSucceed:    false,
		},
		{
			configName:     "config_profiles.yaml",
			id:             "filter/profiles",
			tracesSucceed:  true,
			metricsSucceed: true,
			logsSucceed:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.configName+"/"+tt.id, func(t *testing.T) {
			cm, err := confmaptest.LoadConf(filepath.Join("testdata", tt.configName))
			require.NoError(t, err)

			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tt.id)
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			tp, tErr := factory.CreateTraces(
				t.Context(),
				processortest.NewNopSettings(metadata.Type),
				cfg,
				consumertest.NewNop(),
			)
			assert.Equal(t, tt.tracesSucceed, tp != nil)
			assert.Equal(t, tt.tracesSucceed, tErr == nil)

			mp, mErr := factory.CreateMetrics(
				t.Context(),
				processortest.NewNopSettings(metadata.Type),
				cfg,
				consumertest.NewNop(),
			)
			assert.Equal(t, tt.metricsSucceed, mp != nil)
			assert.Equal(t, tt.metricsSucceed, mErr == nil)

			lp, lErr := factory.CreateLogs(
				t.Context(),
				processortest.NewNopSettings(metadata.Type),
				cfg,
				consumertest.NewNop(),
			)
			assert.Equal(t, tt.logsSucceed, lp != nil)
			assert.Equal(t, tt.logsSucceed, lErr == nil)
		})
	}
}

func createTestFuncFactory[K any](name string) ottl.Factory[K] {
	type TestFuncArguments[K any] struct{}
	createFunc := func(_ ottl.FunctionContext, _ ottl.Arguments) (ottl.ExprFunc[K], error) {
		return func(_ context.Context, _ K) (any, error) {
			return nil, nil
		}, nil
	}
	return ottl.NewFactory(name, &TestFuncArguments[K]{}, createFunc)
}

func Test_FactoryWithFunctions_CreateTraces(t *testing.T) {
	type testCase struct {
		name           string
		conditions     TraceFilters
		factoryOptions []FactoryOption
		wantErrorWith  string
	}

	tests := []testCase{
		{
			name: "with resource functions : statement with added resource func",
			conditions: TraceFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithResourceFunctions(DefaultResourceFunctions()),
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : statement with missing resource func",
			conditions: TraceFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestResourceFunc"`,
			factoryOptions: []FactoryOption{
				WithResourceFunctions(DefaultResourceFunctions()),
			},
		},
		{
			name: "with resource functions : only custom functions",
			conditions: TraceFilters{
				ResourceConditions: []string{
					`TestResourceFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : missing default functions",
			conditions: TraceFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with span functions : statement with added span func",
			conditions: TraceFilters{
				SpanConditions: []string{
					`TestSpanFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithSpanFunctions(DefaultSpanFunctions()),
				WithSpanFunctions([]ottl.Factory[*ottlspan.TransformContext]{createTestFuncFactory[*ottlspan.TransformContext]("TestSpanFunc")}),
				WithSpanEventFunctions(DefaultSpanEventFunctions()),
			},
		},
		{
			name: "with span functions : statement with missing span func",
			conditions: TraceFilters{
				SpanConditions: []string{
					`TestSpanFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestSpanFunc"`,
			factoryOptions: []FactoryOption{
				WithSpanFunctions(DefaultSpanFunctions()),
				WithSpanEventFunctions(DefaultSpanEventFunctions()),
			},
		},
		{
			name: "with span functions : only custom functions",
			conditions: TraceFilters{
				SpanConditions: []string{
					`TestSpanFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithSpanFunctions([]ottl.Factory[*ottlspan.TransformContext]{createTestFuncFactory[*ottlspan.TransformContext]("TestSpanFunc")}),
			},
		},
		{
			name: "with span functions : missing default functions",
			conditions: TraceFilters{
				SpanConditions: []string{
					`TestSpanFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithSpanFunctions([]ottl.Factory[*ottlspan.TransformContext]{createTestFuncFactory[*ottlspan.TransformContext]("TestSpanFunc")}),
			},
		},
		{
			name: "with span event functions : statement with added span event func",
			conditions: TraceFilters{
				SpanEventConditions: []string{
					`TestSpanEventFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithSpanFunctions(DefaultSpanFunctions()),
				WithSpanEventFunctions(DefaultSpanEventFunctions()),
				WithSpanEventFunctions([]ottl.Factory[*ottlspanevent.TransformContext]{createTestFuncFactory[*ottlspanevent.TransformContext]("TestSpanEventFunc")}),
			},
		},
		{
			name: "with span event functions : statement with missing span event func",
			conditions: TraceFilters{
				SpanEventConditions: []string{
					`TestSpanEventFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestSpanEventFunc"`,
			factoryOptions: []FactoryOption{
				WithSpanFunctions(DefaultSpanFunctions()),
				WithSpanEventFunctions(DefaultSpanEventFunctions()),
			},
		},
		{
			name: "with span event functions : only custom functions",
			conditions: TraceFilters{
				SpanEventConditions: []string{
					`TestSpanEventFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithSpanEventFunctions([]ottl.Factory[*ottlspanevent.TransformContext]{createTestFuncFactory[*ottlspanevent.TransformContext]("TestSpanEventFunc")}),
			},
		},
		{
			name: "with span event functions : missing default functions",
			conditions: TraceFilters{
				SpanEventConditions: []string{
					`TestSpanEventFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithSpanEventFunctions([]ottl.Factory[*ottlspanevent.TransformContext]{createTestFuncFactory[*ottlspanevent.TransformContext]("TestSpanEventFunc")}),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := NewFactoryWithOptions(tt.factoryOptions...)
			cfg := factory.CreateDefaultConfig()
			oCfg := cfg.(*Config)
			oCfg.ErrorMode = ottl.IgnoreError
			oCfg.Traces = tt.conditions

			_, err := factory.CreateTraces(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
			if tt.wantErrorWith != "" {
				assert.ErrorContains(t, err, tt.wantErrorWith)
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_FactoryWithFunctions_CreateLogs(t *testing.T) {
	type testCase struct {
		name           string
		conditions     LogFilters
		factoryOptions []FactoryOption
		wantErrorWith  string
	}

	tests := []testCase{
		{
			name: "with resource functions : statement with added resource func",
			conditions: LogFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithResourceFunctions(DefaultResourceFunctions()),
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : statement with missing resource func",
			conditions: LogFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestResourceFunc"`,
			factoryOptions: []FactoryOption{
				WithResourceFunctions(DefaultResourceFunctions()),
			},
		},
		{
			name: "with resource functions : only custom functions",
			conditions: LogFilters{
				ResourceConditions: []string{
					`TestResourceFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : missing default functions",
			conditions: LogFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with log functions : statement with added log func",
			conditions: LogFilters{
				LogConditions: []string{
					`TestLogFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithLogFunctions(DefaultLogFunctions()),
				WithLogFunctions([]ottl.Factory[*ottllog.TransformContext]{createTestFuncFactory[*ottllog.TransformContext]("TestLogFunc")}),
			},
		},
		{
			name: "with log functions : statement with missing log func",
			conditions: LogFilters{
				LogConditions: []string{
					`TestLogFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestLogFunc"`,
			factoryOptions: []FactoryOption{
				WithLogFunctions(DefaultLogFunctions()),
			},
		},
		{
			name: "with log functions : only custom functions",
			conditions: LogFilters{
				LogConditions: []string{
					`TestLogFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithLogFunctions([]ottl.Factory[*ottllog.TransformContext]{createTestFuncFactory[*ottllog.TransformContext]("TestLogFunc")}),
			},
		},
		{
			name: "with log functions : missing default functions",
			conditions: LogFilters{
				LogConditions: []string{
					`TestLogFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithLogFunctions([]ottl.Factory[*ottllog.TransformContext]{createTestFuncFactory[*ottllog.TransformContext]("TestLogFunc")}),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := NewFactoryWithOptions(tt.factoryOptions...)
			cfg := factory.CreateDefaultConfig()
			oCfg := cfg.(*Config)
			oCfg.ErrorMode = ottl.IgnoreError
			oCfg.Logs = tt.conditions

			_, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
			if tt.wantErrorWith != "" {
				assert.ErrorContains(t, err, tt.wantErrorWith)
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_FactoryWithFunctions_CreateMetrics(t *testing.T) {
	type testCase struct {
		name           string
		conditions     MetricFilters
		factoryOptions []FactoryOption
		wantErrorWith  string
	}

	tests := []testCase{
		{
			name: "with resource functions : statement with added resource func",
			conditions: MetricFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithResourceFunctions(DefaultResourceFunctions()),
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : statement with missing resource func",
			conditions: MetricFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestResourceFunc"`,
			factoryOptions: []FactoryOption{
				WithResourceFunctions(DefaultResourceFunctions()),
			},
		},
		{
			name: "with resource functions : only custom functions",
			conditions: MetricFilters{
				ResourceConditions: []string{
					`TestResourceFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : missing default functions",
			conditions: MetricFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with metric functions : statement with added metric func",
			conditions: MetricFilters{
				MetricConditions: []string{
					`TestMetricFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithMetricFunctions(DefaultMetricFunctions()),
				WithMetricFunctions([]ottl.Factory[*ottlmetric.TransformContext]{createTestFuncFactory[*ottlmetric.TransformContext]("TestMetricFunc")}),
				WithDataPointFunctions(DefaultDataPointFunctions()),
			},
		},
		{
			name: "with metric functions : statement with missing metric func",
			conditions: MetricFilters{
				MetricConditions: []string{
					`TestMetricFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestMetricFunc"`,
			factoryOptions: []FactoryOption{
				WithMetricFunctions(DefaultMetricFunctions()),
				WithDataPointFunctions(DefaultDataPointFunctions()),
			},
		},
		{
			name: "with metric functions : only custom functions",
			conditions: MetricFilters{
				MetricConditions: []string{
					`TestMetricFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithMetricFunctions([]ottl.Factory[*ottlmetric.TransformContext]{createTestFuncFactory[*ottlmetric.TransformContext]("TestMetricFunc")}),
			},
		},
		{
			name: "with metric functions : missing default functions",
			conditions: MetricFilters{
				MetricConditions: []string{
					`TestMetricFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithMetricFunctions([]ottl.Factory[*ottlmetric.TransformContext]{createTestFuncFactory[*ottlmetric.TransformContext]("TestMetricFunc")}),
			},
		},
		{
			name: "with datapoint functions : statement with added datapoint func",
			conditions: MetricFilters{
				DataPointConditions: []string{
					`TestDataPointFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithMetricFunctions(DefaultMetricFunctions()),
				WithDataPointFunctions(DefaultDataPointFunctions()),
				WithDataPointFunctions([]ottl.Factory[*ottldatapoint.TransformContext]{createTestFuncFactory[*ottldatapoint.TransformContext]("TestDataPointFunc")}),
			},
		},
		{
			name: "with datapoint functions : statement with missing datapoint func",
			conditions: MetricFilters{
				DataPointConditions: []string{
					`TestDataPointFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestDataPointFunc"`,
			factoryOptions: []FactoryOption{
				WithMetricFunctions(DefaultMetricFunctions()),
				WithDataPointFunctions(DefaultDataPointFunctions()),
			},
		},
		{
			name: "with datapoint functions : only custom functions",
			conditions: MetricFilters{
				DataPointConditions: []string{
					`TestDataPointFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithDataPointFunctions([]ottl.Factory[*ottldatapoint.TransformContext]{createTestFuncFactory[*ottldatapoint.TransformContext]("TestDataPointFunc")}),
			},
		},
		{
			name: "with datapoint functions : missing default functions",
			conditions: MetricFilters{
				DataPointConditions: []string{
					`TestDataPointFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithDataPointFunctions([]ottl.Factory[*ottldatapoint.TransformContext]{createTestFuncFactory[*ottldatapoint.TransformContext]("TestDataPointFunc")}),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := NewFactoryWithOptions(tt.factoryOptions...)
			cfg := factory.CreateDefaultConfig()
			oCfg := cfg.(*Config)
			oCfg.ErrorMode = ottl.IgnoreError
			oCfg.Metrics = tt.conditions

			_, err := factory.CreateMetrics(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
			if tt.wantErrorWith != "" {
				assert.ErrorContains(t, err, tt.wantErrorWith)
				return
			}
			require.NoError(t, err)
		})
	}
}

func Test_FactoryWithFunctions_CreateProfiles(t *testing.T) {
	type testCase struct {
		name           string
		conditions     ProfileFilters
		factoryOptions []FactoryOption
		wantErrorWith  string
	}

	tests := []testCase{
		{
			name: "with resource functions : statement with added resource func",
			conditions: ProfileFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithResourceFunctions(DefaultResourceFunctions()),
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : statement with missing resource func",
			conditions: ProfileFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestResourceFunc"`,
			factoryOptions: []FactoryOption{
				WithResourceFunctions(DefaultResourceFunctions()),
			},
		},
		{
			name: "with resource functions : only custom functions",
			conditions: ProfileFilters{
				ResourceConditions: []string{
					`TestResourceFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : missing default functions",
			conditions: ProfileFilters{
				ResourceConditions: []string{
					`TestResourceFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with profile functions : statement with added profile func",
			conditions: ProfileFilters{
				ProfileConditions: []string{
					`TestProfileFunc() and IsBool(true)`,
				},
			},
			factoryOptions: []FactoryOption{
				WithProfileFunctions(DefaultProfileFunctions()),
				WithProfileFunctions([]ottl.Factory[*ottlprofile.TransformContext]{createTestFuncFactory[*ottlprofile.TransformContext]("TestProfileFunc")}),
			},
		},
		{
			name: "with profile functions : statement with missing profile func",
			conditions: ProfileFilters{
				ProfileConditions: []string{
					`TestProfileFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "TestProfileFunc"`,
			factoryOptions: []FactoryOption{
				WithProfileFunctions(DefaultProfileFunctions()),
			},
		},
		{
			name: "with profile functions : only custom functions",
			conditions: ProfileFilters{
				ProfileConditions: []string{
					`TestProfileFunc()`,
				},
			},
			factoryOptions: []FactoryOption{
				WithProfileFunctions([]ottl.Factory[*ottlprofile.TransformContext]{createTestFuncFactory[*ottlprofile.TransformContext]("TestProfileFunc")}),
			},
		},
		{
			name: "with profile functions : missing default functions",
			conditions: ProfileFilters{
				ProfileConditions: []string{
					`TestProfileFunc() and IsBool(true)`,
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []FactoryOption{
				WithProfileFunctions([]ottl.Factory[*ottlprofile.TransformContext]{createTestFuncFactory[*ottlprofile.TransformContext]("TestProfileFunc")}),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := NewFactoryWithOptions(tt.factoryOptions...).(xprocessor.Factory)
			cfg := factory.CreateDefaultConfig()
			oCfg := cfg.(*Config)
			oCfg.ErrorMode = ottl.IgnoreError
			oCfg.Profiles = tt.conditions

			_, err := factory.CreateProfiles(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
			if tt.wantErrorWith != "" {
				assert.ErrorContains(t, err, tt.wantErrorWith)
				return
			}
			require.NoError(t, err)
		})
	}
}
