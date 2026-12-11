// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ctxotelcol

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/pathtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/metadata"
)

func newResourceTestSettings() component.TelemetrySettings {
	res := pcommon.NewResource()
	attrs := res.Attributes()
	attrs.PutStr("str", "value")
	attrs.PutInt("int", 42)
	attrs.PutDouble("double", 1.5)
	attrs.PutBool("bool", true)
	attrs.PutEmptyBytes("bytes").FromRaw([]byte{1, 2, 3})
	m := attrs.PutEmptyMap("m")
	m.PutStr("k", "mv")
	m.PutEmptyMap("inner").PutStr("x", "y")
	s := attrs.PutEmptySlice("s")
	s.AppendEmpty().SetStr("first")
	s.AppendEmpty().SetInt(2)
	return component.TelemetrySettings{Resource: res, ResourceSchemaURL: "https://example.com/schemas/1.0.0"}
}

func resourcePath(name string, keys ...ottl.Key[testContext]) *pathtest.Path[testContext] {
	return &pathtest.Path[testContext]{
		N: "telemetry",
		NextPath: &pathtest.Path[testContext]{
			N: "resource",
			NextPath: &pathtest.Path[testContext]{
				N:        name,
				KeySlice: keys,
			},
		},
	}
}

func strKey(s string) ottl.Key[testContext] {
	return &pathtest.Key[testContext]{S: &s}
}

func intKey(i int64) ottl.Key[testContext] {
	return &pathtest.Key[testContext]{I: &i}
}

func resourceGetter(t *testing.T, set component.TelemetrySettings, path ottl.Path[testContext]) ottl.GetSetter[testContext] {
	t.Helper()
	gs, err := PathExpressionParser[testContext](set)(path)
	require.NoError(t, err)
	return gs
}

func TestContextResourceValues(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	set := newResourceTestSettings()

	t.Run("schema_url", func(t *testing.T) {
		val, err := resourceGetter(t, set, resourcePath("schema_url")).Get(t.Context(), testContext{})
		require.NoError(t, err)
		assert.Equal(t, "https://example.com/schemas/1.0.0", val)
	})

	t.Run("attributes", func(t *testing.T) {
		val, err := resourceGetter(t, set, resourcePath("attributes")).Get(t.Context(), testContext{})
		require.NoError(t, err)
		m, ok := val.(pcommon.Map)
		require.True(t, ok)
		assert.Equal(t, set.Resource.Attributes().AsRaw(), m.AsRaw())
	})
}

func TestContextResourceAttributesKey(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	set := newResourceTestSettings()
	tests := []struct {
		name string
		keys []ottl.Key[testContext]
		want any
	}{
		{name: "str", keys: []ottl.Key[testContext]{strKey("str")}, want: "value"},
		{name: "int", keys: []ottl.Key[testContext]{strKey("int")}, want: int64(42)},
		{name: "double", keys: []ottl.Key[testContext]{strKey("double")}, want: 1.5},
		{name: "bool", keys: []ottl.Key[testContext]{strKey("bool")}, want: true},
		{name: "bytes", keys: []ottl.Key[testContext]{strKey("bytes")}, want: []byte{1, 2, 3}},
		{name: "missing", keys: []ottl.Key[testContext]{strKey("missing")}, want: nil},
		{name: "nested map key", keys: []ottl.Key[testContext]{strKey("m"), strKey("k")}, want: "mv"},
		{name: "nested slice index", keys: []ottl.Key[testContext]{strKey("s"), intKey(0)}, want: "first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			val, err := resourceGetter(t, set, resourcePath("attributes", tt.keys...)).Get(t.Context(), testContext{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, val)
		})
	}

	t.Run("map", func(t *testing.T) {
		val, err := resourceGetter(t, set, resourcePath("attributes", strKey("m"))).Get(t.Context(), testContext{})
		require.NoError(t, err)
		m, ok := val.(pcommon.Map)
		require.True(t, ok)
		assert.Equal(t, map[string]any{"k": "mv", "inner": map[string]any{"x": "y"}}, m.AsRaw())
	})

	t.Run("slice", func(t *testing.T) {
		val, err := resourceGetter(t, set, resourcePath("attributes", strKey("s"))).Get(t.Context(), testContext{})
		require.NoError(t, err)
		s, ok := val.(pcommon.Slice)
		require.True(t, ok)
		assert.Equal(t, []any{"first", int64(2)}, s.AsRaw())
	})
}

func TestContextResourceReadOnly(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	set := newResourceTestSettings()

	tests := []struct {
		name    string
		path    *pathtest.Path[testContext]
		errName string
	}{
		{"attributes", resourcePath("attributes"), "otelcol.telemetry.resource.attributes"},
		{"attributes key", resourcePath("attributes", strKey("str")), "otelcol.telemetry.resource.attributes"},
		{"schema_url", resourcePath("schema_url"), "otelcol.telemetry.resource.schema_url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := resourceGetter(t, set, tt.path).Set(t.Context(), testContext{}, nil)
			require.ErrorContains(t, err, tt.errName)
			assert.ErrorContains(t, err, "read-only")
		})
	}
}

func TestContextResourceIsolation(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))
	set := newResourceTestSettings()
	original := set.Resource.Attributes().AsRaw()

	t.Run("whole map", func(t *testing.T) {
		gs := resourceGetter(t, set, resourcePath("attributes"))
		val, err := gs.Get(t.Context(), testContext{})
		require.NoError(t, err)
		m := val.(pcommon.Map)
		m.Remove("str")
		m.PutStr("added", "x")
		m.PutStr("new", "x")

		val2, err := gs.Get(t.Context(), testContext{})
		require.NoError(t, err)
		assert.Equal(t, original, val2.(pcommon.Map).AsRaw())
		assert.Equal(t, original, set.Resource.Attributes().AsRaw())
	})

	t.Run("nested map", func(t *testing.T) {
		gs := resourceGetter(t, set, resourcePath("attributes", strKey("m")))
		val, err := gs.Get(t.Context(), testContext{})
		require.NoError(t, err)
		val.(pcommon.Map).Remove("k")

		val2, err := gs.Get(t.Context(), testContext{})
		require.NoError(t, err)
		assert.Equal(t, original["m"], val2.(pcommon.Map).AsRaw())
		assert.Equal(t, original, set.Resource.Attributes().AsRaw())
	})

	t.Run("nested slice", func(t *testing.T) {
		gs := resourceGetter(t, set, resourcePath("attributes", strKey("s")))
		val, err := gs.Get(t.Context(), testContext{})
		require.NoError(t, err)
		val.(pcommon.Slice).AppendEmpty().SetStr("extra")
		val.(pcommon.Slice).At(0).SetStr("changed")

		val2, err := gs.Get(t.Context(), testContext{})
		require.NoError(t, err)
		assert.Equal(t, original["s"], val2.(pcommon.Slice).AsRaw())
		assert.Equal(t, original, set.Resource.Attributes().AsRaw())
	})
}

func TestContextResourceUninitialized(t *testing.T) {
	t.Cleanup(testutil.SetFeatureGateForTest(t, metadata.PkgOttlOtelcolEnableResourcePathsFeatureGate, true))

	for _, path := range []*pathtest.Path[testContext]{
		resourcePath("attributes"),
		resourcePath("attributes", strKey("str")),
		resourcePath("schema_url"),
	} {
		t.Run(path.String(), func(t *testing.T) {
			_, err := PathExpressionParser[testContext](component.TelemetrySettings{})(path)
			require.ErrorIs(t, err, errResourceUninitialized)
		})
	}
}
