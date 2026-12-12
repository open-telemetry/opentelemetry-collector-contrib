// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filterprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor"

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottllog"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlresource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/metadata"
)

func Test_mergeFunctionsToMap_MergeToEmptyMap(t *testing.T) {
	emptyMap := map[string]ottl.Factory[bool]{}
	functions := []ottl.Factory[bool]{
		createTestFuncFactory[bool]("TestFunc1"),
	}
	expected := map[string]ottl.Factory[bool]{
		"TestFunc1": createTestFuncFactory[bool]("TestFunc1"),
	}

	actual := mergeFunctionsToMap(emptyMap, functions)

	for k, v := range expected {
		assert.Contains(t, actual, k)
		assert.Equal(t, v.Name(), actual[k].Name())
	}
}

func Test_mergeFunctionsToMap_MergeNoFunctionsToDefaultFunctions(t *testing.T) {
	functionsMap := map[string]ottl.Factory[bool]{
		"DefaultFunc1": createTestFuncFactory[bool]("DefaultFunc1"),
		"DefaultFunc2": createTestFuncFactory[bool]("DefaultFunc2"),
		"DefaultFunc3": createTestFuncFactory[bool]("DefaultFunc3"),
	}
	functions := []ottl.Factory[bool]{}
	expected := map[string]ottl.Factory[bool]{
		"DefaultFunc1": createTestFuncFactory[bool]("DefaultFunc1"),
		"DefaultFunc2": createTestFuncFactory[bool]("DefaultFunc2"),
		"DefaultFunc3": createTestFuncFactory[bool]("DefaultFunc3"),
	}

	actual := mergeFunctionsToMap(functionsMap, functions)

	for k, v := range expected {
		assert.Contains(t, actual, k)
		assert.Equal(t, v.Name(), actual[k].Name())
	}
}

func Test_mergeFunctionsToMap_MergeOneFunctionToDefaultFunctions(t *testing.T) {
	functionsMap := map[string]ottl.Factory[bool]{
		"DefaultFunc1": createTestFuncFactory[bool]("DefaultFunc1"),
		"DefaultFunc2": createTestFuncFactory[bool]("DefaultFunc2"),
		"DefaultFunc3": createTestFuncFactory[bool]("DefaultFunc3"),
	}
	functions := []ottl.Factory[bool]{
		createTestFuncFactory[bool]("TestFunc1"),
	}
	expected := map[string]ottl.Factory[bool]{
		"DefaultFunc1": createTestFuncFactory[bool]("DefaultFunc1"),
		"DefaultFunc2": createTestFuncFactory[bool]("DefaultFunc2"),
		"DefaultFunc3": createTestFuncFactory[bool]("DefaultFunc3"),
		"TestFunc1":    createTestFuncFactory[bool]("TestFunc1"),
	}

	actual := mergeFunctionsToMap(functionsMap, functions)

	for k, v := range expected {
		assert.Contains(t, actual, k)
		assert.Equal(t, v.Name(), actual[k].Name())
	}
}

func Test_mergeFunctionsToMap_MergeMultipleFunctionToDefaultFunctions(t *testing.T) {
	functionsMap := map[string]ottl.Factory[bool]{
		"DefaultFunc1": createTestFuncFactory[bool]("DefaultFunc1"),
		"DefaultFunc2": createTestFuncFactory[bool]("DefaultFunc2"),
		"DefaultFunc3": createTestFuncFactory[bool]("DefaultFunc3"),
	}
	functions := []ottl.Factory[bool]{
		createTestFuncFactory[bool]("TestFunc1"),
		createTestFuncFactory[bool]("TestFunc2"),
		createTestFuncFactory[bool]("TestFunc3"),
	}
	expected := map[string]ottl.Factory[bool]{
		"DefaultFunc1": createTestFuncFactory[bool]("DefaultFunc1"),
		"DefaultFunc2": createTestFuncFactory[bool]("DefaultFunc2"),
		"DefaultFunc3": createTestFuncFactory[bool]("DefaultFunc3"),
		"TestFunc1":    createTestFuncFactory[bool]("TestFunc1"),
		"TestFunc2":    createTestFuncFactory[bool]("TestFunc2"),
		"TestFunc3":    createTestFuncFactory[bool]("TestFunc3"),
	}

	actual := mergeFunctionsToMap(functionsMap, functions)

	for k, v := range expected {
		assert.Contains(t, actual, k)
		assert.Equal(t, v.Name(), actual[k].Name())
	}
}

func Test_mergeFunctionsToMap_OverridingExistingFunction(t *testing.T) {
	functionsMap := map[string]ottl.Factory[bool]{
		"DefaultFunc1": createTestFuncFactory[bool]("DefaultFunc1"),
		"DefaultFunc2": createTestFuncFactory[bool]("DefaultFunc2"),
		"DefaultFunc3": createTestFuncFactory[bool]("DefaultFunc3"),
	}
	functions := []ottl.Factory[bool]{
		createTestFuncFactory[bool]("TestFunc1"),
		createTestFuncFactory[bool]("DefaultFunc2"),
		createTestFuncFactory[bool]("TestFunc3"),
	}
	expected := map[string]ottl.Factory[bool]{
		"DefaultFunc1": createTestFuncFactory[bool]("DefaultFunc1"),
		"DefaultFunc2": createTestFuncFactory[bool]("DefaultFunc2"),
		"DefaultFunc3": createTestFuncFactory[bool]("DefaultFunc3"),
		"TestFunc1":    createTestFuncFactory[bool]("TestFunc1"),
		"TestFunc3":    createTestFuncFactory[bool]("TestFunc3"),
	}

	actual := mergeFunctionsToMap(functionsMap, functions)

	for k, v := range expected {
		assert.Contains(t, actual, k)
		assert.Equal(t, v.Name(), actual[k].Name())
	}
}

const experimentalGateDisabledErr = "function \"Experimental\" is experimental and requires the `processor.filter.enableExperimentalFunctions` feature gate to be enabled"

func newTestExperimentalFactory[K any]() ottl.Factory[K] {
	return newExperimentalFactory(ottl.NewFactory("Experimental", nil, func(ottl.FunctionContext, ottl.Arguments) (ottl.ExprFunc[K], error) {
		return func(context.Context, K) (any, error) {
			return true, nil
		}, nil
	}))
}

func TestNewExperimentalFactory(t *testing.T) {
	tests := []struct {
		name        string
		gateEnabled bool
		wantErr     string
	}{
		{
			name:        "gate disabled",
			gateEnabled: false,
			wantErr:     experimentalGateDisabledErr,
		},
		{
			name:        "gate enabled",
			gateEnabled: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setExperimentalFunctionsFeatureGate(t, tt.gateEnabled)

			functions := defaultResourceFunctionsMap()
			experimental := newTestExperimentalFactory[*ottlresource.TransformContext]()
			functions[experimental.Name()] = experimental

			core, observedLogs := observer.New(zap.WarnLevel)
			settings := componenttest.NewNopTelemetrySettings()
			settings.Logger = zap.New(core)
			parser, err := ottlresource.NewParser(functions, settings)
			require.NoError(t, err)

			cond, err := parser.ParseCondition(`Experimental()`)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				assert.Zero(t, observedLogs.Len())
				return
			}
			require.NoError(t, err)

			require.Equal(t, 1, observedLogs.Len())
			assert.Equal(t, "Experimental", observedLogs.All()[0].ContextMap()["function"])

			match, err := cond.Eval(t.Context(), ottlresource.NewTransformContext(pcommon.NewResource(), plog.NewResourceLogs()))
			require.NoError(t, err)
			assert.True(t, match)
		})
	}
}

func TestExperimentalFunctionInProcessorConfig(t *testing.T) {
	tests := []struct {
		name        string
		gateEnabled bool
		wantErr     string
	}{
		{
			name:        "gate disabled",
			gateEnabled: false,
			wantErr:     experimentalGateDisabledErr,
		},
		{
			name:        "gate enabled",
			gateEnabled: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setExperimentalFunctionsFeatureGate(t, tt.gateEnabled)

			factory := NewFactoryWithOptions(
				WithLogFunctions(DefaultLogFunctions()),
				WithLogFunctions([]ottl.Factory[*ottllog.TransformContext]{newTestExperimentalFactory[*ottllog.TransformContext]()}),
			)
			cfg := factory.CreateDefaultConfig().(*Config)
			cfg.LogConditions = []ContextConditions{
				{Conditions: []string{`log.attributes["drop"] == true and Experimental()`}},
			}

			validateErr := cfg.Validate()
			_, createErr := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
			if tt.wantErr != "" {
				assert.ErrorContains(t, validateErr, tt.wantErr)
				assert.ErrorContains(t, createErr, tt.wantErr)
				return
			}
			assert.NoError(t, validateErr)
			assert.NoError(t, createErr)
		})
	}
}

func setExperimentalFunctionsFeatureGate(t *testing.T, enabled bool) {
	gate := metadata.ProcessorFilterEnableExperimentalFunctionsFeatureGate
	original := gate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), original))
	})
}
