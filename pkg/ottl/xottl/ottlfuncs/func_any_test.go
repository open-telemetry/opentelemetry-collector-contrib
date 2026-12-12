// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlfuncs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl"
)

func Test_anyMatch(t *testing.T) {
	tests := []struct {
		name      string
		source    ottl.Getter[any]
		predicate *xottl.LambdaExpression[any]
		want      bool
	}{
		{
			name: "any map value matches",
			source: ottl.StandardGetSetter[any]{
				Getter: func(_ context.Context, _ any) (any, error) {
					m := pcommon.NewMap()
					m.PutInt("a", 1)
					m.PutInt("b", 2)
					return m, nil
				},
			},
			predicate: xottl.NewTestingLambdaExpression[any]([]string{"_", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
				v := resolveBinding("v")
				return v.(int64) == 2, nil
			}),
			want: true,
		},
		{
			name: "no map value matches",
			source: ottl.StandardGetSetter[any]{
				Getter: func(_ context.Context, _ any) (any, error) {
					m := pcommon.NewMap()
					m.PutInt("a", 1)
					m.PutInt("b", 3)
					return m, nil
				},
			},
			predicate: xottl.NewTestingLambdaExpression[any]([]string{"_", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
				v := resolveBinding("v")
				return v.(int64) == 2, nil
			}),
			want: false,
		},
		{
			name: "empty map does not match",
			source: ottl.StandardGetSetter[any]{
				Getter: func(_ context.Context, _ any) (any, error) {
					return pcommon.NewMap(), nil
				},
			},
			predicate: xottl.NewTestingLambdaExpression[any]([]string{"k", "_"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
				return true, nil
			}),
			want: false,
		},
		{
			name: "any slice value matches",
			source: func() ottl.Getter[any] {
				s := pcommon.NewSlice()
				require.NoError(t, s.FromRaw([]any{int64(1), int64(2), int64(3)}))
				return ottl.StandardGetSetter[any]{
					Getter: func(_ context.Context, _ any) (any, error) {
						return s, nil
					},
				}
			}(),
			predicate: xottl.NewTestingLambdaExpression[any]([]string{"_", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
				v := resolveBinding("v")
				return v.(int64) == 2, nil
			}),
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exprFunc, err := anyMatch(tt.source, tt.predicate)
			require.NoError(t, err)
			got, err := exprFunc(t.Context(), nil)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func Test_anyMatch_eval_error(t *testing.T) {
	predicate := xottl.NewTestingLambdaExpression[any]([]string{"_", "v"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
		return 123, nil
	})

	t.Run("map", func(t *testing.T) {
		source := ottl.StandardGetSetter[any]{
			Getter: func(_ context.Context, _ any) (any, error) {
				m := pcommon.NewMap()
				m.PutInt("a", 1)
				return m, nil
			},
		}

		exprFunc, err := anyMatch(source, predicate)
		require.NoError(t, err)
		_, err = exprFunc(t.Context(), nil)
		require.Error(t, err)
		assert.ErrorContains(t, err, "error while evaluating lambda function on map item (a, 1)")
		assert.ErrorContains(t, err, "lambda expression must return a value of type bool")
	})

	t.Run("slice", func(t *testing.T) {
		s := pcommon.NewSlice()
		require.NoError(t, s.FromRaw([]any{int64(1)}))
		source := ottl.StandardGetSetter[any]{
			Getter: func(_ context.Context, _ any) (any, error) {
				return s, nil
			},
		}

		exprFunc, err := anyMatch(source, predicate)
		require.NoError(t, err)
		_, err = exprFunc(t.Context(), nil)
		require.Error(t, err)
		assert.ErrorContains(t, err, "error while evaluating lambda function on slice item (0, 1)")
		assert.ErrorContains(t, err, "lambda expression must return a value of type bool")
	})
}

func Test_AnyFactory(t *testing.T) {
	t.Run("factory creation", func(t *testing.T) {
		factory := NewAnyFactory[any]()
		assert.Equal(t, "Any", factory.Name())
	})

	t.Run("default arguments", func(t *testing.T) {
		factory := NewAnyFactory[any]()
		args := factory.CreateDefaultArguments()

		assert.IsType(t, &anyArguments[any]{}, args)
		assertArgumentFieldNames(t, args, []string{"Source", "Predicate"})
	})

	t.Run("function creation", func(t *testing.T) {
		factory := NewAnyFactory[any]()
		args := factory.CreateDefaultArguments()
		anyArgs, ok := args.(*anyArguments[any])
		require.True(t, ok)
		anyArgs.Source = ottl.StandardGetSetter[any]{
			Getter: func(context.Context, any) (any, error) {
				return pcommon.NewMap(), nil
			},
		}
		anyArgs.Predicate = xottl.NewTestingLambdaExpression[any]([]string{"k", "v"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
			return true, nil
		})

		fn, err := factory.CreateFunction(ottl.FunctionContext{}, args)
		require.NoError(t, err)
		assert.NotNil(t, fn)
	})

	t.Run("invalid arguments type", func(t *testing.T) {
		_, err := createAnyFunction[any](ottl.FunctionContext{}, "invalid args")
		assert.ErrorContains(t, err, "AnyFactory args must be of type *anyArguments[K]")
	})
}

func BenchmarkAnyMatch(b *testing.B) {
	source := func() ottl.Getter[any] {
		s := pcommon.NewSlice()
		require.NoError(b, s.FromRaw([]any{int64(1), int64(3), int64(5), int64(2)}))
		return ottl.StandardGetSetter[any]{
			Getter: func(context.Context, any) (any, error) {
				return s, nil
			},
		}
	}()
	predicate := xottl.NewTestingLambdaExpression[any]([]string{"_", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		v := resolveBinding("v")
		return v.(int64)%2 == 0, nil
	})
	exprFunc, err := anyMatch(source, predicate)
	require.NoError(b, err)
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := exprFunc(ctx, nil); err != nil {
			b.Fatal(err)
		}
	}
}
