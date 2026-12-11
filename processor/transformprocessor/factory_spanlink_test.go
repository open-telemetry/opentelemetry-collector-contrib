// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package transformprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xspanlink/ottlspanlink"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/transformprocessor/internal/metadata"
)

// experimentalContextsGateID is the pkg/ottl feature gate that experimental contexts require.
const experimentalContextsGateID = "pkg.ottl.contexts.enableExperimental"

func TestFactoryCreateSpanLinkProcessor(t *testing.T) {
	require.NoError(t, featuregate.GlobalRegistry().Set(experimentalContextsGateID, true))
	t.Cleanup(func() { require.NoError(t, featuregate.GlobalRegistry().Set(experimentalContextsGateID, false)) })

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.TraceStatements = []ContextStatements{{
		Context:    ContextID("spanlink"),
		Conditions: []string{`span.name == "operation"`},
		Statements: []string{`set(attributes["checked"], true)`},
	}}
	require.NoError(t, cfg.Validate())

	mp, err := factory.CreateTraces(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	require.NoError(t, err)

	td := ptrace.NewTraces()
	span := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("operation")
	link := span.Links().AppendEmpty()
	require.NoError(t, mp.ConsumeTraces(t.Context(), td))

	checked, ok := link.Attributes().Get("checked")
	require.True(t, ok)
	assert.True(t, checked.Bool())
}

func Test_FactoryWithFunctions_CreateTraces_SpanLink(t *testing.T) {
	require.NoError(t, featuregate.GlobalRegistry().Set(experimentalContextsGateID, true))
	t.Cleanup(func() { require.NoError(t, featuregate.GlobalRegistry().Set(experimentalContextsGateID, false)) })

	tests := []struct {
		name           string
		statement      string
		factoryOptions []FactoryOption
		wantErrorWith  string
	}{
		{
			name:      "statement with added span link func",
			statement: `set(cache["attr"], TestSpanLinkFunc())`,
			factoryOptions: []FactoryOption{
				WithSpanLinkFunctions(DefaultSpanLinkFunctions()),
				WithSpanLinkFunctions([]ottl.Factory[*ottlspanlink.TransformContext]{createTestFuncFactory[*ottlspanlink.TransformContext]("TestSpanLinkFunc")}),
			},
		},
		{
			name:           "statement with missing span link func",
			statement:      `set(cache["attr"], TestSpanLinkFunc())`,
			wantErrorWith:  `undefined function "TestSpanLinkFunc"`,
			factoryOptions: []FactoryOption{WithSpanLinkFunctions(DefaultSpanLinkFunctions())},
		},
		{
			name:      "only custom functions",
			statement: `testSpanLinkFunc()`,
			factoryOptions: []FactoryOption{
				WithSpanLinkFunctions([]ottl.Factory[*ottlspanlink.TransformContext]{createTestFuncFactory[*ottlspanlink.TransformContext]("testSpanLinkFunc")}),
			},
		},
		{
			name:          "missing default functions",
			statement:     `set(attributes["test"], "TestSpanLinkFunc()")`,
			wantErrorWith: `undefined function "set"`,
			factoryOptions: []FactoryOption{
				WithSpanLinkFunctions([]ottl.Factory[*ottlspanlink.TransformContext]{createTestFuncFactory[*ottlspanlink.TransformContext]("TestSpanLinkFunc")}),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := NewFactoryWithOptions(tt.factoryOptions...)
			cfg := factory.CreateDefaultConfig().(*Config)
			cfg.ErrorMode = ottl.IgnoreError
			cfg.TraceStatements = []ContextStatements{{Context: ContextID("spanlink"), Statements: []string{tt.statement}}}

			_, err := factory.CreateTraces(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
			if tt.wantErrorWith != "" {
				require.ErrorContains(t, err, tt.wantErrorWith)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfigValidate_SpanLinkRequiresExperimentalContextsGate(t *testing.T) {
	require.NoError(t, featuregate.GlobalRegistry().Set(experimentalContextsGateID, false))

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.TraceStatements = []ContextStatements{{
		Context:    ContextID("spanlink"),
		Conditions: []string{`span.name == "operation"`},
		Statements: []string{`set(attributes["checked"], true)`},
	}}
	require.ErrorContains(t, cfg.Validate(), experimentalContextsGateID)
}
