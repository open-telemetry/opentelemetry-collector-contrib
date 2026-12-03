// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottllog

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/ottlfuncs"
)

func Test_NewParser_OtelcolResourcePaths(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	set := componenttest.NewNopTelemetrySettings()
	res := pcommon.NewResource()
	res.Attributes().PutStr("service.name", "collector")
	res.Attributes().PutStr("k", "orig")
	set.Resource = res

	parser, err := NewParser(map[string]ottl.Factory[*TransformContext]{
		"set":        ottlfuncs.NewSetFactory[*TransformContext](),
		"delete_key": ottlfuncs.NewDeleteKeyFactory[*TransformContext](),
	}, set)
	require.NoError(t, err)

	newTCtx := func() *TransformContext {
		return NewTransformContext(plog.NewResourceLogs(), plog.NewScopeLogs(), plog.NewLogRecord())
	}

	t.Run("end to end", func(t *testing.T) {
		stmt, err := parser.ParseStatement(`set(log.attributes["x"], otelcol.resource.attributes["service.name"])`)
		require.NoError(t, err)
		tCtx := newTCtx()
		_, _, err = stmt.Execute(t.Context(), tCtx)
		require.NoError(t, err)
		v, ok := tCtx.GetLogRecord().Attributes().Get("x")
		require.True(t, ok)
		assert.Equal(t, "collector", v.Str())
	})

	for _, statement := range []string{
		`delete_key(otelcol.resource.attributes, "k")`,
		`set(otelcol.resource.attributes["k"], "v")`,
	} {
		t.Run(statement, func(t *testing.T) {
			stmt, err := parser.ParseStatement(statement)
			require.NoError(t, err)
			tCtx := newTCtx()
			_, _, err = stmt.Execute(t.Context(), tCtx)
			require.Error(t, err)

			expr, err := parser.ParseValueExpression(`otelcol.resource.attributes["k"]`)
			require.NoError(t, err)
			got, err := expr.Eval(t.Context(), tCtx)
			require.NoError(t, err)
			assert.Equal(t, "orig", got)
		})
	}
}

func Test_NewParser_OtelcolResourcePaths_GateDisabled(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, false))
	set := componenttest.NewNopTelemetrySettings()
	set.Resource = pcommon.NewResource()

	parser, err := NewParser(map[string]ottl.Factory[*TransformContext]{
		"set": ottlfuncs.NewSetFactory[*TransformContext](),
	}, set)
	require.NoError(t, err)

	_, err = parser.ParseStatement(`set(log.attributes["x"], otelcol.resource.attributes["k"])`)
	require.ErrorContains(t, err, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate.ID())

	_, err = parser.ParseStatement(`set(log.attributes["x"], otelcol.client.addr)`)
	require.NoError(t, err)
}
