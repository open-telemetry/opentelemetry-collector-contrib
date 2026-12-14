// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlotelcol

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/cachetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/pathtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/metadata"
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

func Test_newPathGetSetter(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	set := newResourceTelemetrySettings()
	resourceAttrs := pcommon.NewMap()
	set.Resource.Attributes().CopyTo(resourceAttrs)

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
		{
			name: "telemetry.resource.attributes",
			path: &pathtest.Path[*TransformContext]{
				N: "telemetry",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "resource",
					NextPath: &pathtest.Path[*TransformContext]{
						N: "attributes",
					},
				},
			},
			orig:         resourceAttrs,
			newVal:       pcommon.NewMap(),
			wantErrOnSet: true,
		},
		{
			name: `telemetry.resource.attributes["service.name"]`,
			path: &pathtest.Path[*TransformContext]{
				N: "telemetry",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "resource",
					NextPath: &pathtest.Path[*TransformContext]{
						N: "attributes",
						KeySlice: []ottl.Key[*TransformContext]{
							&pathtest.Key[*TransformContext]{
								S: new("service.name"),
							},
						},
					},
				},
			},
			orig:         "collector",
			newVal:       "other",
			wantErrOnSet: true,
		},
		{
			name: "telemetry.resource.schema_url",
			path: &pathtest.Path[*TransformContext]{
				N: "telemetry",
				NextPath: &pathtest.Path[*TransformContext]{
					N: "resource",
					NextPath: &pathtest.Path[*TransformContext]{
						N: "schema_url",
					},
				},
			},
			orig:         "https://example.com/schema",
			newVal:       "https://example.com/other",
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
			accessor, err := pathExpressionParser(cacheGetter, set)(tt.path)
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
