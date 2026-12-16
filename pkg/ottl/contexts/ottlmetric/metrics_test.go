// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlmetric

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/cachetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/ctxmetric"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/internal/pathtest"
)

func Test_newPathGetSetter(t *testing.T) {
	refMetric := createTelemetry()

	newCache := pcommon.NewMap()
	newCache.PutStr("temp", "value")

	newMetadata := pcommon.NewMap()
	newMetadata.PutStr("new_k", "new_v")

	newMetric := pmetric.NewMetric()
	newMetric.SetName("new name")

	newDataPoints := pmetric.NewNumberDataPointSlice()
	dataPoint := newDataPoints.AppendEmpty()
	dataPoint.SetIntValue(1)

	tests := []struct {
		name     string
		path     ottl.Path[*TransformContext]
		orig     any
		newVal   any
		modified func(metric pmetric.Metric, cache pcommon.Map)
	}{
		{
			name: "metric name",
			path: &pathtest.Path[*TransformContext]{
				N: "name",
			},
			orig:   "name",
			newVal: "new name",
			modified: func(metric pmetric.Metric, _ pcommon.Map) {
				metric.SetName("new name")
			},
		},
		{
			name: "metric description",
			path: &pathtest.Path[*TransformContext]{
				N: "description",
			},
			orig:   "description",
			newVal: "new description",
			modified: func(metric pmetric.Metric, _ pcommon.Map) {
				metric.SetDescription("new description")
			},
		},
		{
			name: "metric unit",
			path: &pathtest.Path[*TransformContext]{
				N: "unit",
			},
			orig:   "unit",
			newVal: "new unit",
			modified: func(metric pmetric.Metric, _ pcommon.Map) {
				metric.SetUnit("new unit")
			},
		},
		{
			name: "metric type",
			path: &pathtest.Path[*TransformContext]{
				N: "type",
			},
			orig:   int64(pmetric.MetricTypeSum),
			newVal: int64(pmetric.MetricTypeSum),
			modified: func(_ pmetric.Metric, _ pcommon.Map) {
			},
		},
		{
			name: "metric aggregation_temporality",
			path: &pathtest.Path[*TransformContext]{
				N: "aggregation_temporality",
			},
			orig:   int64(2),
			newVal: int64(1),
			modified: func(metric pmetric.Metric, _ pcommon.Map) {
				metric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
			},
		},
		{
			name: "metric is_monotonic",
			path: &pathtest.Path[*TransformContext]{
				N: "is_monotonic",
			},
			orig:   true,
			newVal: false,
			modified: func(metric pmetric.Metric, _ pcommon.Map) {
				metric.Sum().SetIsMonotonic(false)
			},
		},
		{
			name: "metric data points",
			path: &pathtest.Path[*TransformContext]{
				N: "data_points",
			},
			orig:   refMetric.Sum().DataPoints(),
			newVal: newDataPoints,
			modified: func(metric pmetric.Metric, _ pcommon.Map) {
				newDataPoints.CopyTo(metric.Sum().DataPoints())
			},
		},
		{
			name: "metadata",
			path: &pathtest.Path[*TransformContext]{
				N: "metadata",
			},
			orig:   pcommon.NewMap(),
			newVal: newMetadata,
			modified: func(metric pmetric.Metric, _ pcommon.Map) {
				newMetadata.CopyTo(metric.Metadata())
			},
		},
		{
			name: "metadata access",
			path: &pathtest.Path[*TransformContext]{
				N: "metadata",
				KeySlice: []ottl.Key[*TransformContext]{
					&pathtest.Key[*TransformContext]{
						S: new("temp"),
					},
				},
			},
			orig:   nil,
			newVal: "new value",
			modified: func(metric pmetric.Metric, _ pcommon.Map) {
				metric.Metadata().PutStr("temp", "new value")
			},
		},
		{
			name: "cache",
			path: &pathtest.Path[*TransformContext]{
				N: "cache",
			},
			orig:   pcommon.NewMap(),
			newVal: newCache,
			modified: func(_ pmetric.Metric, cache pcommon.Map) {
				newCache.CopyTo(cache)
			},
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
			orig:   nil,
			newVal: "new value",
			modified: func(_ pmetric.Metric, cache pcommon.Map) {
				cache.PutStr("temp", "new value")
			},
		},
	}
	// Copy all tests cases and sets the path.Context value to the generated ones.
	// It ensures all exiting field access also work when the path context is set.
	for _, tt := range slices.Clone(tests) {
		testWithContext := tt
		testWithContext.name = "with_path_context:" + tt.name
		pathWithContext := *tt.path.(*pathtest.Path[*TransformContext])
		pathWithContext.C = ctxmetric.Name
		testWithContext.path = ottl.Path[*TransformContext](&pathWithContext)
		tests = append(tests, testWithContext)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a controlled test cache
			testCache := pcommon.NewMap()
			cacheGetter := func(*TransformContext) pcommon.Map {
				return testCache
			}

			accessor, err := pathExpressionParser(cacheGetter, componenttest.NewNopTelemetrySettings())(tt.path)
			require.NoError(t, err)

			metric := createTelemetry()

			ctx := NewTransformContext(pmetric.NewResourceMetrics(), pmetric.NewScopeMetrics(), metric)
			defer ctx.Close()

			got, err := accessor.Get(t.Context(), ctx)
			require.NoError(t, err)
			assert.Equal(t, tt.orig, got)

			err = accessor.Set(t.Context(), ctx, tt.newVal)
			require.NoError(t, err)

			exMetric := createTelemetry()
			exCache := pcommon.NewMap()
			tt.modified(exMetric, exCache)

			assert.Equal(t, exMetric, metric)
			assert.Equal(t, exCache, testCache)
		})
	}
}

func Test_newPathGetSetter_higherContextPath(t *testing.T) {
	rm := pmetric.NewResourceMetrics()
	rm.Resource().Attributes().PutStr("foo", "bar")

	instrumentationScope := rm.ScopeMetrics().AppendEmpty().Scope()
	instrumentationScope.SetName("instrumentation_scope")

	ctx := NewTransformContext(rm, rm.ScopeMetrics().At(0), pmetric.NewMetric())
	defer ctx.Close()

	tests := []struct {
		name     string
		path     ottl.Path[*TransformContext]
		expected any
	}{
		{
			name: "resource",
			path: &pathtest.Path[*TransformContext]{C: "", N: "resource", NextPath: &pathtest.Path[*TransformContext]{
				N: "attributes",
				KeySlice: []ottl.Key[*TransformContext]{
					&pathtest.Key[*TransformContext]{
						S: new("foo"),
					},
				},
			}},
			expected: "bar",
		},
		{
			name: "resource with context",
			path: &pathtest.Path[*TransformContext]{C: "resource", N: "attributes", KeySlice: []ottl.Key[*TransformContext]{
				&pathtest.Key[*TransformContext]{
					S: new("foo"),
				},
			}},
			expected: "bar",
		},
		{
			name:     "instrumentation_scope",
			path:     &pathtest.Path[*TransformContext]{N: "instrumentation_scope", NextPath: &pathtest.Path[*TransformContext]{N: "name"}},
			expected: instrumentationScope.Name(),
		},
		{
			name:     "instrumentation_scope with context",
			path:     &pathtest.Path[*TransformContext]{C: "instrumentation_scope", N: "name"},
			expected: instrumentationScope.Name(),
		},
		{
			name:     "scope",
			path:     &pathtest.Path[*TransformContext]{N: "scope", NextPath: &pathtest.Path[*TransformContext]{N: "name"}},
			expected: instrumentationScope.Name(),
		},
		{
			name:     "scope with context",
			path:     &pathtest.Path[*TransformContext]{C: "scope", N: "name"},
			expected: instrumentationScope.Name(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accessor, err := pathExpressionParser(getCache, componenttest.NewNopTelemetrySettings())(tt.path)
			require.NoError(t, err)

			got, err := accessor.Get(t.Context(), ctx)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func createTelemetry() pmetric.Metric {
	metric := pmetric.NewMetric()
	metric.SetName("name")
	metric.SetDescription("description")
	metric.SetUnit("unit")
	metric.SetEmptySum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	metric.Sum().SetIsMonotonic(true)
	return metric
}

// Test_newPathGetSetter_RelaxedNames verifies that the OTTL `metric.name`
// path getter/setter accepts arbitrary UTF-8 strings, including names that
// are disallowed by the current OpenTelemetry instrument-name syntax (e.g.
// names containing `:`, `\`, spaces, or starting with non-alphabetic
// characters).
//
// This test exists to demonstrate that relaxing the instrument-name
// restrictions in the OpenTelemetry specification does not require any
// change to OTTL itself: the path is an opaque string passthrough.
//
// See https://github.com/open-telemetry/opentelemetry-specification/issues/4371
// and https://github.com/open-telemetry/opentelemetry-specification/issues/4736.
func Test_newPathGetSetter_RelaxedNames(t *testing.T) {
	relaxedNames := []string{
		"with:colon",
		"with space",
		"with/slash",
		`with\backslash`,
		"-leadingDash",
		".leadingDot",
		"with🦀utf8",
		"",
	}

	cacheGetter := func(*TransformContext) pcommon.Map {
		return pcommon.NewMap()
	}
	path := &pathtest.Path[*TransformContext]{N: "name"}
	accessor, err := pathExpressionParser(cacheGetter, componenttest.NewNopTelemetrySettings())(path)
	require.NoError(t, err)

	for _, name := range relaxedNames {
		t.Run(name, func(t *testing.T) {
			metric := pmetric.NewMetric()
			metric.SetName("original")

			ctx := NewTransformContext(pmetric.NewResourceMetrics(), pmetric.NewScopeMetrics(), metric)
			defer ctx.Close()

			err := accessor.Set(t.Context(), ctx, name)
			require.NoError(t, err)

			got, err := accessor.Get(t.Context(), ctx)
			require.NoError(t, err)
			assert.Equal(t, name, got)
			assert.Equal(t, name, metric.Name())
		})
	}
}

func Test_ParseEnum(t *testing.T) {
	tests := []struct {
		name string
		want ottl.Enum
	}{
		{
			name: "AGGREGATION_TEMPORALITY_UNSPECIFIED",
			want: ottl.Enum(pmetric.AggregationTemporalityUnspecified),
		},
		{
			name: "AGGREGATION_TEMPORALITY_DELTA",
			want: ottl.Enum(pmetric.AggregationTemporalityDelta),
		},
		{
			name: "AGGREGATION_TEMPORALITY_CUMULATIVE",
			want: ottl.Enum(pmetric.AggregationTemporalityCumulative),
		},
		{
			name: "METRIC_DATA_TYPE_NONE",
			want: ottl.Enum(pmetric.MetricTypeEmpty),
		},
		{
			name: "METRIC_DATA_TYPE_GAUGE",
			want: ottl.Enum(pmetric.MetricTypeGauge),
		},
		{
			name: "METRIC_DATA_TYPE_SUM",
			want: ottl.Enum(pmetric.MetricTypeSum),
		},
		{
			name: "METRIC_DATA_TYPE_HISTOGRAM",
			want: ottl.Enum(pmetric.MetricTypeHistogram),
		},
		{
			name: "METRIC_DATA_TYPE_EXPONENTIAL_HISTOGRAM",
			want: ottl.Enum(pmetric.MetricTypeExponentialHistogram),
		},
		{
			name: "METRIC_DATA_TYPE_SUMMARY",
			want: ottl.Enum(pmetric.MetricTypeSummary),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual, err := parseEnum((*ottl.EnumSymbol)(new(tt.name)))
			require.NoError(t, err)
			assert.Equal(t, tt.want, *actual)
		})
	}
}

func Test_ParseEnum_False(t *testing.T) {
	tests := []struct {
		name       string
		enumSymbol *ottl.EnumSymbol
	}{
		{
			name:       "unknown enum symbol",
			enumSymbol: (*ottl.EnumSymbol)(new("not an enum")),
		},
		{
			name:       "nil enum symbol",
			enumSymbol: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual, err := parseEnum(tt.enumSymbol)
			assert.Error(t, err)
			assert.Nil(t, actual)
		})
	}
}

func Test_WithCache(t *testing.T) {
	cachetest.TestWithCache(t, cachetest.Context[*TransformContext, TransformContextOption]{
		Name:                 ContextName,
		PathExpressionParser: pathExpressionParser(getCache, componenttest.NewNopTelemetrySettings()),
		NewTransformContext: func(options ...TransformContextOption) *TransformContext {
			return NewTransformContext(pmetric.NewResourceMetrics(), pmetric.NewScopeMetrics(), pmetric.NewMetric(), options...)
		},
		WithCache: WithCache,
		LocalCache: func(tCtx *TransformContext) pcommon.Map {
			return tCtx.cache
		},
		ExternalCache: func(tCtx *TransformContext) *pcommon.Map {
			return tCtx.externalCache
		},
	})
}
