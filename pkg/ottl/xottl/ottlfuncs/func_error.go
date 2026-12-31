// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlfuncs // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl/ottlfuncs"

import (
	"context"
	"errors"
	"fmt"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
)

type errorArguments[K any] struct {
	Format string
	Args   []ottl.Getter[K]
}

// NewErrorFactory returns a factory for the Error OTTL function.
// See https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/pkg/ottl/xottl/ottlfuncs/README.md#error
func NewErrorFactory[K any]() ottl.Factory[K] {
	return ottl.NewFactory("Error", &errorArguments[K]{}, createErrorFunction[K], ottl.WithExperimental[K]())
}

func createErrorFunction[K any](_ ottl.FunctionContext, oArgs ottl.Arguments) (ottl.ExprFunc[K], error) {
	args, ok := oArgs.(*errorArguments[K])
	if !ok {
		return nil, errors.New("ErrorFactory args must be of type *errorArguments[K]")
	}

	return errorFunc(args.Format, args.Args), nil
}

func errorFunc[K any](formatString string, args []ottl.Getter[K]) ottl.ExprFunc[K] {
	return func(ctx context.Context, tCtx K) (any, error) {
		values := make([]any, len(args))
		for i, arg := range args {
			value, err := arg.Get(ctx, tCtx)
			if err != nil {
				return nil, err
			}
			values[i] = value
		}

		message := fmt.Sprintf(formatString, values...)
		return nil, errors.New(message)
	}
}
