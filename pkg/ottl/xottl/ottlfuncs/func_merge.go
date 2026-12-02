// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlfuncs // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl/ottlfuncs"

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/xpdata"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/ottlcommon"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl/ottlfuncs/internal/funcutil"
)

type mergeArguments[K any] struct {
	Maps     xottl.SliceGetter[K, ottl.PMapGetter[K]]
	Resolver ottl.Optional[*xottl.LambdaExpression[K]]
}

// NewMergeFactory returns a factory for the Merge OTTL function.
// See https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/pkg/ottl/xottl/ottlfuncs/README.md#merge
//
// The function requires the pkg.ottl.functions.enableExperimental feature gate to be enabled.
// The optional resolver argument additionally requires the ottl.functions.enableLambda feature gate to be enabled.
func NewMergeFactory[K any]() ottl.Factory[K] {
	return ottl.NewFactory("Merge", &mergeArguments[K]{}, createMergeFunction[K], ottl.WithExperimental[K]())
}

func createMergeFunction[K any](_ ottl.FunctionContext, oArgs ottl.Arguments) (ottl.ExprFunc[K], error) {
	args, ok := oArgs.(*mergeArguments[K])
	if !ok {
		return nil, errors.New("MergeFactory args must be of type *mergeArguments[K]")
	}
	return merge(&args.Maps, &args.Resolver)
}

func merge[K any](maps *xottl.SliceGetter[K, ottl.PMapGetter[K]], resolver *ottl.Optional[*xottl.LambdaExpression[K]]) (ottl.ExprFunc[K], error) {
	if !resolver.IsEmpty() {
		if err := resolver.Get().ValidateArity(3); err != nil {
			return nil, fmt.Errorf("invalid resolver: %w", err)
		}
	}

	return func(ctx context.Context, tCtx K) (any, error) {
		var lb *xottl.LambdaActivation[K]
		if !resolver.IsEmpty() {
			var err error
			lb, err = resolver.Get().Activate(ctx)
			if err != nil {
				return nil, err
			}
			defer lb.Close()
		}

		inputs, err := getMergeInputs(ctx, tCtx, maps)
		if err != nil {
			return nil, err
		}

		total := 0
		for _, m := range inputs {
			total += m.Len()
		}
		// Reserving capacity for every input key up front guarantees that the builder never
		// reallocates, so the values held in index stay valid for the whole merge.
		var builder xpdata.MapBuilder
		builder.EnsureCapacity(total)
		index := make(map[string]pcommon.Value, total)
		for _, m := range inputs {
			if err := mergeInto(tCtx, &builder, index, m, lb); err != nil {
				return nil, err
			}
		}

		result := pcommon.NewMap()
		builder.UnsafeIntoMap(result)
		return result, nil
	}, nil
}

// getMergeInputs resolves every element of maps.
func getMergeInputs[K any](ctx context.Context, tCtx K, maps *xottl.SliceGetter[K, ottl.PMapGetter[K]]) ([]pcommon.Map, error) {
	var inputs []pcommon.Map
	if n, ok := maps.Len(); ok {
		inputs = make([]pcommon.Map, 0, n)
	}
	var getErr error
	_, err := maps.Range(ctx, tCtx, func(getter ottl.PMapGetter[K]) bool {
		m, err := getter.Get(ctx, tCtx)
		if err != nil {
			getErr = fmt.Errorf("error getting map at index %d: %w", len(inputs), err)
			return false
		}
		inputs = append(inputs, m)
		return true
	})
	if err != nil {
		return nil, err
	}
	if getErr != nil {
		return nil, getErr
	}
	return inputs, nil
}

// mergeInto appends all entries of next to builder, using index to find keys that are already
// present. Conflicting keys are either overwritten or, when lb is not nil, resolved by evaluating
// the lambda with (key, merged, next).
func mergeInto[K any](tCtx K, builder *xpdata.MapBuilder, index map[string]pcommon.Value, next pcommon.Map, lb *xottl.LambdaActivation[K]) error {
	for k, v := range next.All() {
		existing, found := index[k]
		if !found {
			newValue := builder.AppendEmpty(k)
			v.CopyTo(newValue)
			index[k] = newValue
			continue
		}
		if lb == nil {
			v.CopyTo(existing)
			continue
		}
		// EvaluateFunction is not used here because it rejects nil results, which are valid for a resolver.
		err := funcutil.SetLambdaArgs(lb, k, existing, v)
		var resolved any
		if err == nil {
			resolved, err = lb.Eval(tCtx)
		}
		if err != nil {
			return fmt.Errorf("error while evaluating conflict resolver on key %q: %w", k, err)
		}
		// Scalar results cannot reference existing, so they are written to it directly.
		switch resolved.(type) {
		case nil, string, int64, float64, bool:
			if err = ottlcommon.CopyValueTo(resolved, existing); err != nil {
				return fmt.Errorf("error while converting conflict resolver result on key %q: %w", k, err)
			}
			continue
		}
		// Any other result may be or contain a view of existing (e.g. `(_, merged, _) => merged` with a
		// map or slice value). Copying directly into existing clears it before the copy, and when the
		// pdata.useProtoPooling feature gate is enabled the view then reads emptied pooled memory,
		// so the result is copied into a fresh value before replacing existing.
		fresh := pcommon.NewValueEmpty()
		if err = ottlcommon.CopyValueTo(resolved, fresh); err != nil {
			return fmt.Errorf("error while converting conflict resolver result on key %q: %w", k, err)
		}
		fresh.MoveTo(existing)
	}
	return nil
}
