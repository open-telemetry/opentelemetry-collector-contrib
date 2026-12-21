// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlfuncs // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl/ottlfuncs"

import (
	"context"
	"errors"
	"fmt"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl/ottlfuncs/internal/funcutil"
)

type evalArguments[K any] struct {
	Expr   *xottl.LambdaExpression[K]
	Params []ottl.Getter[K]
}

// NewEvalFactory returns a factory for the Eval OTTL function.
// See https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/pkg/ottl/xottl/ottlfuncs/README.md#eval
//
// The function requires the pkg.ottl.functions.enableExperimental and
// ottl.functions.enableLambda feature gates to be enabled.
func NewEvalFactory[K any]() ottl.Factory[K] {
	return ottl.NewFactory("Eval", &evalArguments[K]{}, createEvalFunction[K], ottl.WithExperimental[K]())
}

func createEvalFunction[K any](_ ottl.FunctionContext, oArgs ottl.Arguments) (ottl.ExprFunc[K], error) {
	args, ok := oArgs.(*evalArguments[K])
	if !ok {
		return nil, errors.New("EvalFactory args must be of type *evalArguments[K]")
	}
	return eval(args.Expr, args.Params)
}

func eval[K any](expr *xottl.LambdaExpression[K], params []ottl.Getter[K]) (ottl.ExprFunc[K], error) {
	err := expr.ValidateArity(len(params))
	if err != nil {
		return nil, err
	}

	return func(ctx context.Context, tCtx K) (any, error) {
		lb, err := expr.Activate(ctx)
		if err != nil {
			return nil, err
		}
		defer lb.Close()

		for i, param := range params {
			var val any
			val, err = param.Get(ctx, tCtx)
			if err != nil {
				return nil, err
			}
			if argErr := funcutil.SetLambdaArg[K](lb, i, val); argErr != nil {
				return nil, argErr
			}
		}

		result, err := lb.Eval(tCtx)
		if err != nil {
			return nil, fmt.Errorf("error while evaluating lambda function: %w", err)
		}
		return result, nil
	}, nil
}
