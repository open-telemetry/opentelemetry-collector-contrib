// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package funcutil

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl"
)

func activateTestLambda(t *testing.T, expr *xottl.LambdaExpression[any], arity int) *xottl.LambdaActivation[any] {
	t.Helper()
	require.NoError(t, expr.ValidateArity(arity))
	lb, err := expr.Activate(t.Context())
	require.NoError(t, err)
	t.Cleanup(lb.Close)
	return lb
}

func TestEvaluateBiPredicate(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"k", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		k := resolveBinding("k")
		v := resolveBinding("v")
		return k.(string) == "match" && v.(int64) > 0, nil
	})
	lb := activateTestLambda(t, expr, 2)

	got, err := EvaluateBiPredicate[any](nil, lb, "match", int64(1))
	require.NoError(t, err)
	assert.True(t, got)

	got, err = EvaluateBiPredicate[any](nil, lb, "other", int64(1))
	require.NoError(t, err)
	assert.False(t, got)
}

func TestEvaluateBiPredicate_normalizesPcommonValue(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"k", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		k := resolveBinding("k")
		v := resolveBinding("v")
		return k.(string) == "key" && v.(int64) == 7, nil
	})
	lb := activateTestLambda(t, expr, 2)

	got, err := EvaluateBiPredicate[any](nil, lb, pcommon.NewValueStr("key"), pcommon.NewValueInt(7))
	require.NoError(t, err)
	assert.True(t, got)
}

func TestEvaluateBiFunction(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"k", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		k := resolveBinding("k")
		v := resolveBinding("v")
		return k.(string) + v.(string), nil
	})
	lb := activateTestLambda(t, expr, 2)

	got, err := EvaluateBiFunction[any, string](nil, lb, "hello", " world")
	require.NoError(t, err)
	assert.Equal(t, "hello world", got)
}

func TestEvaluateBiFunction_unwrapsPcommonValueResult(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"_", "_"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
		return pcommon.NewValueStr("from-value"), nil
	})
	lb := activateTestLambda(t, expr, 2)

	got, err := EvaluateBiFunction[any, string](nil, lb, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "from-value", got)
}

func TestEvaluateLambdaActivation_directType(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"v"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
		return int64(42), nil
	})
	lb := activateTestLambda(t, expr, 1)
	require.NoError(t, lb.SetArg(0, int64(0)))

	got, err := EvaluateLambdaActivation[any, int64](nil, lb)
	require.NoError(t, err)
	assert.Equal(t, int64(42), got)
}

func TestEvaluateLambdaActivation_evalError(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"a"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
		return nil, errors.New("eval failed")
	})
	lb := activateTestLambda(t, expr, 1)
	require.NoError(t, lb.SetArg(0, "x"))

	_, err := EvaluateLambdaActivation[any, bool](nil, lb)
	require.Error(t, err)
	assert.ErrorContains(t, err, "eval failed")
}

func TestEvaluateLambdaActivation_typeError(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"_"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
		return 123, nil
	})
	lb := activateTestLambda(t, expr, 1)
	require.NoError(t, lb.SetArg(0, nil))

	_, err := EvaluateLambdaActivation[any, string](nil, lb)
	require.Error(t, err)
	assert.ErrorContains(t, err, "lambda expression must return a value of type string")
}

func TestSetLambdaArg(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"_", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		return resolveBinding("v"), nil
	})
	lb := activateTestLambda(t, expr, 2)

	// unbound argument is accepted and discarded
	require.NoError(t, SetLambdaArg[any](lb, 0, pcommon.NewValueStr("ignored")))
	// bound argument is normalized
	require.NoError(t, SetLambdaArg[any](lb, 1, pcommon.NewValueStr("b")))

	got, err := EvaluateLambdaActivation[any, string](nil, lb)
	require.NoError(t, err)
	assert.Equal(t, "b", got)

	assert.Panics(t, func() {
		_ = SetLambdaArg[any](lb, 2, "out of range")
	})
}

func TestSetLambdaArgs_normalizesBoundArguments(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"k", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		k := resolveBinding("k")
		v := resolveBinding("v")
		return k.(string) + v.(string), nil
	})
	lb := activateTestLambda(t, expr, 2)

	err := SetLambdaArgs[any](lb, pcommon.NewValueStr("a"), pcommon.NewValueStr("b"))
	require.NoError(t, err)

	got, err := EvaluateLambdaActivation[any, string](nil, lb)
	require.NoError(t, err)
	assert.Equal(t, "ab", got)
}

func TestSetLambdaArgs_tooManyArgumentsPanics(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"a", "b"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
		return nil, nil
	})
	lb := activateTestLambda(t, expr, 2)

	assert.Panics(t, func() {
		_ = SetLambdaArgs[any](lb, "one", "two", "three")
	})
}

func TestEvaluateFunction(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"k", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		k := resolveBinding("k")
		v := resolveBinding("v")
		return k.(int64) + v.(int64), nil
	})
	lb := activateTestLambda(t, expr, 2)

	got, err := EvaluateFunction[any, int64](nil, lb, int64(1), int64(2))
	require.NoError(t, err)
	assert.Equal(t, int64(3), got)
}

func TestEvaluateFunction_withUnboundArgument(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"k", "_", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		acc := resolveBinding("k")
		v := resolveBinding("v")
		return acc.(string) + v.(string), nil
	})
	lb := activateTestLambda(t, expr, 3)

	got, err := EvaluateFunction[any, string](nil, lb, "seed", "ignored", "suffix")
	require.NoError(t, err)
	assert.Equal(t, "seedsuffix", got)
}

func TestEvaluateFunction_normalizesArguments(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"k", "v"}, func(_ context.Context, _ any, resolveBinding func(string) any) (any, error) {
		k := resolveBinding("k")
		v := resolveBinding("v")
		return k.(int64) + v.(int64), nil
	})
	lb := activateTestLambda(t, expr, 2)

	got, err := EvaluateFunction[any, int64](nil, lb, pcommon.NewValueInt(1), pcommon.NewValueInt(2))
	require.NoError(t, err)
	assert.Equal(t, int64(3), got)
}

func TestEvaluateFunction_evalError(t *testing.T) {
	expr := xottl.NewTestingLambdaExpression[any]([]string{"a"}, func(_ context.Context, _ any, _ func(string) any) (any, error) {
		return nil, errors.New("eval failed")
	})
	lb := activateTestLambda(t, expr, 1)

	_, err := EvaluateFunction[any, bool](nil, lb, "x")
	require.Error(t, err)
	assert.ErrorContains(t, err, "eval failed")
}
