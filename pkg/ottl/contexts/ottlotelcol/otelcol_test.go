// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlotelcol

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/cachetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/pathtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/ottlfuncs"
)

func newResourceTelemetrySettings() component.TelemetrySettings {
	set := componenttest.NewNopTelemetrySettings()
	res := pcommon.NewResource()
	res.Attributes().PutStr("service.name", "collector")
	res.Attributes().PutStr("k", "orig")
	set.Resource = res
	set.ResourceSchemaURL = "https://example.com/schema"
	return set
}

func Test_NewParser_ResourcePaths(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	set := newResourceTelemetrySettings()
	parser, err := NewParser(map[string]ottl.Factory[*TransformContext]{}, set)
	require.NoError(t, err)

	tests := []struct {
		statement string
		want      any
	}{
		{`otelcol.resource.attributes["service.name"]`, "collector"},
		{`otelcol.resource.schema_url`, "https://example.com/schema"},
	}
	for _, tt := range tests {
		t.Run(tt.statement, func(t *testing.T) {
			expr, err := parser.ParseValueExpression(tt.statement)
			require.NoError(t, err)
			got, err := expr.Eval(t.Context(), NewTransformContext())
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func Test_NewParser_ResourcePaths_ReadOnly(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	set := newResourceTelemetrySettings()
	parser, err := NewParser(
		map[string]ottl.Factory[*TransformContext]{
			"delete_key": ottlfuncs.NewDeleteKeyFactory[*TransformContext](),
			"set":        ottlfuncs.NewSetFactory[*TransformContext](),
		},
		set,
	)
	require.NoError(t, err)

	for _, statement := range []string{
		`delete_key(otelcol.resource.attributes, "k")`,
		`set(otelcol.resource.attributes["k"], "v")`,
		`set(otelcol.resource.schema_url, "x")`,
	} {
		t.Run(statement, func(t *testing.T) {
			stmt, err := parser.ParseStatement(statement)
			require.NoError(t, err)
			tCtx := NewTransformContext()
			_, _, err = stmt.Execute(t.Context(), tCtx)
			require.Error(t, err)

			expr, err := parser.ParseValueExpression(`otelcol.resource.attributes["k"]`)
			require.NoError(t, err)
			got, err := expr.Eval(t.Context(), tCtx)
			require.NoError(t, err)
			assert.Equal(t, "orig", got)
			v, ok := set.Resource.Attributes().Get("k")
			require.True(t, ok)
			assert.Equal(t, "orig", v.Str())
		})
	}
}

func Test_newPathGetSetter(t *testing.T) {
	newCache := pcommon.NewMap()
	newCache.PutStr("temp", "value")

	tests := []struct {
		name         string
		path         ottl.Path[*TransformContext]
		orig         any
		newVal       any
		wantErrOnSet bool
	}{
		{
			name: "cache",
			path: &pathtest.Path[*TransformContext]{
				N: "cache",
			},
			orig:         pcommon.NewMap(),
			newVal:       newCache,
			wantErrOnSet: false,
		},
		{
			name: "cache access",
			path: &pathtest.Path[*TransformContext]{
				N: "cache",
				KeySlice: []ottl.Key[*TransformContext]{
					&pathtest.Key[*TransformContext]{
						S: new("temp"),
					},
				},
			},
			orig:         nil,
			newVal:       "new value",
			wantErrOnSet: false,
		},
		{
			name: "client.addr",
			path: &pathtest.Path[*TransformContext]{
				N: "client",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "addr",
				},
			},
			orig:         nil,
			newVal:       nil,
			wantErrOnSet: true,
		},
		{
			name: "client.metadata",
			path: &pathtest.Path[*TransformContext]{
				N: "client",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "metadata",
				},
			},
			orig:         pcommon.NewMap(),
			newVal:       nil,
			wantErrOnSet: true,
		},
		{
			name: `client.metadata["key"]`,
			path: &pathtest.Path[*TransformContext]{
				N: "client",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "metadata",
					KeySlice: []ottl.Key[*TransformContext]{
						&pathtest.Key[*TransformContext]{
							S: new("key"),
						},
					},
				},
			},
			orig:         nil,
			newVal:       nil,
			wantErrOnSet: true,
		},
		{
			name: `client.auth.attributes`,
			path: &pathtest.Path[*TransformContext]{
				N: "client",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "auth",
					NextPath: &pathtest.Path[*TransformContext]{
						N: "attributes",
					},
				},
			},
			orig:         pcommon.NewMap(),
			newVal:       nil,
			wantErrOnSet: true,
		},
		{
			name: `client.auth.attributes["key"]`,
			path: &pathtest.Path[*TransformContext]{
				N: "client",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "auth",
					NextPath: &pathtest.Path[*TransformContext]{
						N: "attributes",
						KeySlice: []ottl.Key[*TransformContext]{
							&pathtest.Key[*TransformContext]{
								S: new("key"),
							},
						},
					},
				},
			},
			orig:         nil,
			newVal:       nil,
			wantErrOnSet: true,
		},
		{
			name: `grpc.metadata`,
			path: &pathtest.Path[*TransformContext]{
				N: "grpc",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "metadata",
				},
			},
			orig:         pcommon.NewMap(),
			newVal:       nil,
			wantErrOnSet: true,
		},
		{
			name: `grpc.metadata["key"]`,
			path: &pathtest.Path[*TransformContext]{
				N: "grpc",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "metadata",
					KeySlice: []ottl.Key[*TransformContext]{
						&pathtest.Key[*TransformContext]{
							S: new("key"),
						},
					},
				},
			},
			orig:         nil,
			newVal:       nil,
			wantErrOnSet: true,
		},
	}
	// Copy all tests cases and sets the path.Context value to the generated ones.
	// It ensures all exiting field access also work when the path context is set.
	for _, tt := range slices.Clone(tests) {
		testWithContext := tt
		testWithContext.name = "with_path_context:" + tt.name
		pathWithContext := *tt.path.(*pathtest.Path[*TransformContext])
		pathWithContext.C = ContextName
		testWithContext.path = ottl.Path[*TransformContext](&pathWithContext)
		tests = append(tests, testWithContext)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cacheGetter := func(tCtx *TransformContext) pcommon.Map {
				return tCtx.cache
			}
			accessor, err := pathExpressionParser(cacheGetter, componenttest.NewNopTelemetrySettings())(tt.path)
			assert.NoError(t, err)

			tCtx := NewTransformContext()
			defer tCtx.Close()
			got, err := accessor.Get(t.Context(), tCtx)
			assert.NoError(t, err)
			assert.Equal(t, tt.orig, got)

			err = accessor.Set(t.Context(), tCtx, tt.newVal)
			if tt.wantErrOnSet {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func Test_WithCache(t *testing.T) {
	cachetest.TestWithCache(t, cachetest.Context[*TransformContext, TransformContextOption]{
		Name:                 ContextName,
		PathExpressionParser: pathExpressionParser(getCache, componenttest.NewNopTelemetrySettings()),
		NewTransformContext:  NewTransformContext,
		WithCache:            WithCache,
		LocalCache: func(tCtx *TransformContext) pcommon.Map {
			return tCtx.cache
		},
		ExternalCache: func(tCtx *TransformContext) *pcommon.Map {
			return tCtx.externalCache
		},
	})
}

func Test_NewParser_ResourcePaths_InvalidShapes(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	parser, err := NewParser(map[string]ottl.Factory[*TransformContext]{}, newResourceTelemetrySettings())
	require.NoError(t, err)

	tests := []struct {
		path    string
		wantErr string
	}{
		{`otelcol.resource`, ""},
		{`otelcol.resource.foo`, ""},
		{`otelcol.resource.schema_url["x"]`, "were not used by the context"},
		{`otelcol.resource.dropped_attributes_count`, ""},
		{`otelcol.resource.attributes.foo`, "was not used by the context"},
		{`otelcol.resource.schema_url.foo`, "was not used by the context"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			_, perr := parser.ParseValueExpression(tt.path)
			require.Error(t, perr)
			if tt.wantErr != "" {
				assert.ErrorContains(t, perr, tt.wantErr)
			}
		})
	}
}

func Test_NewParser_ResourcePaths_GateDisabled(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, false))
	parser, err := NewParser(map[string]ottl.Factory[*TransformContext]{}, newResourceTelemetrySettings())
	require.NoError(t, err)

	for _, path := range []string{
		`otelcol.resource.attributes`,
		`otelcol.resource.attributes["k"]`,
		`otelcol.resource.schema_url`,
	} {
		t.Run(path, func(t *testing.T) {
			_, perr := parser.ParseValueExpression(path)
			require.ErrorContains(t, perr, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate.ID())
		})
	}

	_, err = parser.ParseValueExpression(`otelcol.client.addr`)
	require.NoError(t, err)
}

func Test_NewParser_ResourcePaths_GateToggledAfterNewParser(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, false))
	parser, err := NewParser(map[string]ottl.Factory[*TransformContext]{}, newResourceTelemetrySettings())
	require.NoError(t, err)

	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	expr, err := parser.ParseValueExpression(`otelcol.resource.attributes["service.name"]`)
	require.NoError(t, err)
	got, err := expr.Eval(t.Context(), NewTransformContext())
	require.NoError(t, err)
	assert.Equal(t, "collector", got)
}
