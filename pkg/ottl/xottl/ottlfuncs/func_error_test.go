// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlfuncs

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
)

func errorArg(value any) ottl.Getter[any] {
	return ottl.StandardGetSetter[any]{Getter: func(context.Context, any) (any, error) {
		return value, nil
	}}
}

func Test_Error(t *testing.T) {
	tests := []struct {
		name   string
		format string
		args   []ottl.Getter[any]
		want   string
	}{
		{
			name:   "plain message",
			format: "missing region",
			want:   "missing region",
		},
		{
			name:   "empty message",
			format: "",
			args:   []ottl.Getter[any]{},
			want:   "",
		},
		{
			name:   "mixed arguments",
			format: "%s %04d %.1f%% active=%t",
			args:   []ottl.Getter[any]{errorArg("東京"), errorArg(int64(7)), errorArg(12.5), errorArg(true)},
			want:   "東京 0007 12.5% active=true",
		},
		{
			name:   "nil value",
			format: "region=%v",
			args:   []ottl.Getter[any]{errorArg(nil)},
			want:   "region=<nil>",
		},
		{
			name:   "missing argument",
			format: "region=%s",
			want:   "region=%!s(MISSING)",
		},
		{
			name:   "extra argument",
			format: "failed",
			args:   []ottl.Getter[any]{errorArg("east")},
			want:   "failed%!(EXTRA string=east)",
		},
		{
			name:   "wrong argument type",
			format: "count=%d",
			args:   []ottl.Getter[any]{errorArg("east")},
			want:   "count=%!d(string=east)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fn := errorFunc(tt.format, tt.args)
			result, err := fn(t.Context(), nil)
			require.EqualError(t, err, tt.want)
			assert.Nil(t, result)
		})
	}
}

func Test_Error_doesNotWrap(t *testing.T) {
	cause := errors.New("failed")
	fn := errorFunc("%w", []ottl.Getter[any]{errorArg(cause)})
	result, err := fn(t.Context(), nil)
	require.ErrorContains(t, err, "%!w(")
	assert.NotErrorIs(t, err, cause)
	assert.Nil(t, result)
}

func Test_Error_getterFailure(t *testing.T) {
	getterErr := errors.New("getter failed")
	failing := ottl.StandardGetSetter[any]{Getter: func(context.Context, any) (any, error) {
		return nil, getterErr
	}}
	unreachable := ottl.StandardGetSetter[any]{Getter: func(context.Context, any) (any, error) {
		t.Fatal("unexpected getter call after failure")
		return nil, nil
	}}

	for _, args := range [][]ottl.Getter[any]{
		{failing, unreachable},
		{errorArg("east"), failing, unreachable},
	} {
		fn := errorFunc("%s", args)
		result, err := fn(t.Context(), nil)
		require.ErrorIs(t, err, getterErr)
		assert.Nil(t, result)
	}
}

func Test_ErrorFactory(t *testing.T) {
	factory := NewErrorFactory[any]()
	assert.Equal(t, "Error", factory.Name())
	assert.True(t, factory.Experimental())

	t.Run("default arguments", func(t *testing.T) {
		args := factory.CreateDefaultArguments()
		assert.IsType(t, &errorArguments[any]{}, args)
		assertArgumentFieldNames(t, args, []string{"Format", "Args"})
	})

	t.Run("function creation", func(t *testing.T) {
		keyGetter := ottl.StandardGetSetter[any]{Getter: func(_ context.Context, tCtx any) (any, error) {
			return tCtx, nil
		}}
		args := &errorArguments[any]{
			Format: "conflicting key %s",
			Args:   []ottl.Getter[any]{keyGetter},
		}

		fn, err := factory.CreateFunction(ottl.FunctionContext{}, args)
		require.NoError(t, err)
		for _, key := range []string{"region", "zone"} {
			result, err := fn(t.Context(), key)
			require.EqualError(t, err, "conflicting key "+key)
			assert.Nil(t, result)
		}
	})

	t.Run("invalid arguments", func(t *testing.T) {
		for _, args := range []ottl.Arguments{nil, "invalid"} {
			_, err := factory.CreateFunction(ottl.FunctionContext{}, args)
			require.Error(t, err)
		}
	})
}
