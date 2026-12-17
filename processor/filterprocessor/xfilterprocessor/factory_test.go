// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package xfilterprocessor

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/collector/processor/xprocessor"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter/filterottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlresource"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile/ottlprofile"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/internal/metadata"
)

func createTestFuncFactory[K any](name string) ottl.Factory[K] {
	type TestFuncArguments[K any] struct{}
	createFunc := func(_ ottl.FunctionContext, _ ottl.Arguments) (ottl.ExprFunc[K], error) {
		return func(_ context.Context, _ K) (any, error) {
			return nil, nil
		}, nil
	}
	return ottl.NewFactory(name, &TestFuncArguments[K]{}, createFunc)
}

func TestDefaultProfileFunctions(t *testing.T) {
	want := filterottl.StandardProfileFuncs()
	got := DefaultProfileFunctions()
	assert.Len(t, got, len(want))
	for _, f := range got {
		assert.Contains(t, want, f.Name())
	}
}

func Test_FactoryWithFunctions_CreateProfiles(t *testing.T) {
	type testCase struct {
		name           string
		conditions     []filterprocessor.ContextConditions
		factoryOptions []filterprocessor.FactoryOption
		wantErrorWith  string
	}

	tests := []testCase{
		{
			name: "with profile functions : statement with added profile func",
			conditions: []filterprocessor.ContextConditions{
				{
					Context:    filterprocessor.ContextIDProfile,
					Conditions: []string{`TestProfileFunc() and IsBool(true)`},
				},
			},
			factoryOptions: []filterprocessor.FactoryOption{
				WithProfileFunctions(DefaultProfileFunctions()),
				WithProfileFunctions([]ottl.Factory[*ottlprofile.TransformContext]{createTestFuncFactory[*ottlprofile.TransformContext]("TestProfileFunc")}),
			},
		},
		{
			name: "with profile functions : statement with missing profile func",
			conditions: []filterprocessor.ContextConditions{
				{
					Context:    filterprocessor.ContextIDProfile,
					Conditions: []string{`TestProfileFunc() and IsBool(true)`},
				},
			},
			wantErrorWith: `undefined function "TestProfileFunc"`,
			factoryOptions: []filterprocessor.FactoryOption{
				WithProfileFunctions(DefaultProfileFunctions()),
			},
		},
		{
			name: "with profile functions : only custom functions",
			conditions: []filterprocessor.ContextConditions{
				{
					Context:    filterprocessor.ContextIDProfile,
					Conditions: []string{`TestProfileFunc()`},
				},
			},
			factoryOptions: []filterprocessor.FactoryOption{
				WithProfileFunctions([]ottl.Factory[*ottlprofile.TransformContext]{createTestFuncFactory[*ottlprofile.TransformContext]("TestProfileFunc")}),
			},
		},
		{
			name: "with profile functions : missing default functions",
			conditions: []filterprocessor.ContextConditions{
				{
					Context:    filterprocessor.ContextIDProfile,
					Conditions: []string{`TestProfileFunc() and IsBool(true)`},
				},
			},
			wantErrorWith: `undefined function "IsBool"`,
			factoryOptions: []filterprocessor.FactoryOption{
				WithProfileFunctions([]ottl.Factory[*ottlprofile.TransformContext]{createTestFuncFactory[*ottlprofile.TransformContext]("TestProfileFunc")}),
			},
		},
		{
			name: "with profile functions : profile_conditions with added profile func",
			conditions: []filterprocessor.ContextConditions{
				{
					Conditions: []string{`TestProfileFunc() and profile.attributes["test"] == "pass"`},
				},
			},
			factoryOptions: []filterprocessor.FactoryOption{
				WithProfileFunctions(DefaultProfileFunctions()),
				WithProfileFunctions([]ottl.Factory[*ottlprofile.TransformContext]{createTestFuncFactory[*ottlprofile.TransformContext]("TestProfileFunc")}),
			},
		},
		{
			name: "with profile functions : profile_conditions with missing profile func",
			conditions: []filterprocessor.ContextConditions{
				{
					Conditions: []string{`TestProfileFunc() and profile.attributes["test"] == "pass"`},
				},
			},
			wantErrorWith: `inferred context "profile" does not support the function "TestProfileFunc"`,
			factoryOptions: []filterprocessor.FactoryOption{
				WithProfileFunctions(DefaultProfileFunctions()),
			},
		},
		{
			name: "with resource functions : profile_conditions with added resource func",
			conditions: []filterprocessor.ContextConditions{
				{
					Context:    filterprocessor.ContextIDResource,
					Conditions: []string{`TestResourceFunc() and attributes["test"] == "pass"`},
				},
			},
			factoryOptions: []filterprocessor.FactoryOption{
				filterprocessor.WithResourceFunctions(filterprocessor.DefaultResourceFunctions()),
				filterprocessor.WithResourceFunctions([]ottl.Factory[*ottlresource.TransformContext]{createTestFuncFactory[*ottlresource.TransformContext]("TestResourceFunc")}),
			},
		},
		{
			name: "with resource functions : profile_conditions with missing resource func",
			conditions: []filterprocessor.ContextConditions{
				{
					Context:    filterprocessor.ContextIDResource,
					Conditions: []string{`TestResourceFunc() and attributes["test"] == "pass"`},
				},
			},
			wantErrorWith: `undefined function "TestResourceFunc"`,
			factoryOptions: []filterprocessor.FactoryOption{
				filterprocessor.WithResourceFunctions(filterprocessor.DefaultResourceFunctions()),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := filterprocessor.NewFactoryWithOptions(tt.factoryOptions...).(xprocessor.Factory)
			cfg := factory.CreateDefaultConfig()
			oCfg := cfg.(*filterprocessor.Config)
			oCfg.ErrorMode = ottl.IgnoreError
			oCfg.ProfileConditions = tt.conditions

			validateErr := oCfg.Validate()
			_, createErr := factory.CreateProfiles(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
			if tt.wantErrorWith != "" {
				assert.ErrorContains(t, validateErr, tt.wantErrorWith)
				assert.ErrorContains(t, createErr, tt.wantErrorWith)
				return
			}
			require.NoError(t, validateErr)
			require.NoError(t, createErr)
		})
	}
}
