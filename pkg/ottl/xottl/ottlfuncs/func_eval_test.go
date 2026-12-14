// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlfuncs

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl"
)

func Test_eval(t *testing.T) {
	asGetter := func(v any) ottl.Getter[any] {
		return &ottl.StandardGetSetter[any]{Getter: func(context.Context, any) (any, error) {
			return v, nil
		}}
	}

	tests := []struct {
		name    string
		formals []string
		body    func(resolve func(string) any) (any, error)
		params  []ottl.Getter[any]
		want    any
	}{
		{
			name:    "no params",
			formals: []string{},
			body:    func(func(string) any) (any, error) { return "result", nil },
			params:  []ottl.Getter[any]{},
			want:    "result",
		},
		{
			name:    "nil result",
			formals: []string{},
			body:    func(func(string) any) (any, error) { return nil, nil },
			params:  []ottl.Getter[any]{},
			want:    nil,
		},
		{
			name:    "single param",
			formals: []string{"v"},
			body:    func(resolve func(string) any) (any, error) { return resolve("v"), nil },
			params:  []ottl.Getter[any]{asGetter("hello")},
			want:    "hello",
		},
		{
			name:    "multiple params keep their order",
			formals: []string{"a", "b"},
			body: func(resolve func(string) any) (any, error) {
				return resolve("a").(int64) - resolve("b").(int64), nil
			},
			params: []ottl.Getter[any]{asGetter(int64(5)), asGetter(int64(3))},
			want:   int64(2),
		},
		{
			name:    "pcommon values are normalized",
			formals: []string{"v"},
			body:    func(resolve func(string) any) (any, error) { return resolve("v"), nil },
			params:  []ottl.Getter[any]{asGetter(pcommon.NewValueStr("foo"))},
			want:    "foo",
		},
		{
			name:    "blank formals are discarded",
			formals: []string{"_", "b"},
			body:    func(resolve func(string) any) (any, error) { return resolve("b"), nil },
			params:  []ottl.Getter[any]{asGetter("ignored"), asGetter("kept")},
			want:    "kept",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expr := xottl.NewTestingLambdaExpression[any](tt.formals, func(_ context.Context, _ any, resolve func(string) any) (any, error) {
				return tt.body(resolve)
			})
			exprFunc, err := eval(expr, tt.params)
			require.NoError(t, err)
			got, err := exprFunc(t.Context(), nil)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func Test_eval_errors(t *testing.T) {
	asGetter := func(v any) ottl.Getter[any] {
		return &ottl.StandardGetSetter[any]{Getter: func(context.Context, any) (any, error) {
			return v, nil
		}}
	}

	t.Run("arity mismatch", func(t *testing.T) {
		tests := []struct {
			name    string
			formals []string
			params  []ottl.Getter[any]
			wantErr string
		}{
			{
				name:    "more params than formals",
				formals: []string{"a"},
				params:  []ottl.Getter[any]{asGetter(1), asGetter(2)},
				wantErr: "lambda should be defined with exactly 2 formal(s), but has 1",
			},
			{
				name:    "fewer params than formals",
				formals: []string{"a", "b"},
				params:  []ottl.Getter[any]{asGetter(1)},
				wantErr: "lambda should be defined with exactly 1 formal(s), but has 2",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				expr := xottl.NewTestingLambdaExpression[any](tt.formals, func(_ context.Context, _ any, _ func(string) any) (any, error) {
					return nil, nil
				})
				_, err := eval(expr, tt.params)
				assert.EqualError(t, err, tt.wantErr)
			})
		}
	})

	t.Run("param getter error", func(t *testing.T) {
		expr := xottl.NewTestingLambdaExpression[any]([]string{"a"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
			return nil, nil
		})
		failing := &ottl.StandardGetSetter[any]{Getter: func(context.Context, any) (any, error) {
			return nil, errors.New("param failed")
		}}
		exprFunc, err := eval(expr, []ottl.Getter[any]{failing})
		require.NoError(t, err)
		_, err = exprFunc(t.Context(), nil)
		assert.ErrorContains(t, err, "param failed")
	})

	t.Run("lambda eval error", func(t *testing.T) {
		expr := xottl.NewTestingLambdaExpression[any]([]string{}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
			return nil, errors.New("eval failed")
		})
		exprFunc, err := eval(expr, []ottl.Getter[any]{})
		require.NoError(t, err)
		_, err = exprFunc(t.Context(), nil)
		assert.ErrorContains(t, err, "error while evaluating lambda function")
		assert.ErrorContains(t, err, "eval failed")
	})
}

func Test_EvalFactory(t *testing.T) {
	t.Run("factory creation", func(t *testing.T) {
		factory := NewEvalFactory[any]()
		assert.Equal(t, "Eval", factory.Name())
		assert.True(t, factory.Experimental())
	})

	t.Run("default arguments", func(t *testing.T) {
		factory := NewEvalFactory[any]()
		args := factory.CreateDefaultArguments()

		assert.IsType(t, &evalArguments[any]{}, args)
		assertArgumentFieldNames(t, args, []string{"Expr", "Params"})
	})

	t.Run("function creation", func(t *testing.T) {
		factory := NewEvalFactory[any]()
		args := factory.CreateDefaultArguments()
		evalArgs, ok := args.(*evalArguments[any])
		require.True(t, ok)
		evalArgs.Expr = xottl.NewTestingLambdaExpression[any]([]string{}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
			return true, nil
		})
		evalArgs.Params = []ottl.Getter[any]{}

		fn, err := factory.CreateFunction(ottl.FunctionContext{}, args)
		require.NoError(t, err)
		assert.NotNil(t, fn)
	})

	t.Run("invalid arguments type", func(t *testing.T) {
		_, err := createEvalFunction[any](ottl.FunctionContext{}, "invalid args")
		assert.ErrorContains(t, err, "EvalFactory args must be of type *evalArguments[K]")
	})
}

func BenchmarkEval(b *testing.B) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"v"}, func(_ context.Context, _ any, resolve func(string) any) (any, error) {
		return resolve("v"), nil
	})
	params := []ottl.Getter[any]{&ottl.StandardGetSetter[any]{Getter: func(context.Context, any) (any, error) {
		return "value", nil
	}}}
	exprFunc, err := eval(expr, params)
	require.NoError(b, err)
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := exprFunc(ctx, nil); err != nil {
			b.Fatal(err)
		}
	}
}
