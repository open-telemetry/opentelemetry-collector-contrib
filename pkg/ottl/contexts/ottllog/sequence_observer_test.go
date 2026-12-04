// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottllog

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
)

type countingObserver struct {
	count int
}

func (o *countingObserver) OnError(context.Context, error) {
	o.count++
}

func TestSequenceObserver(t *testing.T) {
	fail := func(ottl.FunctionContext, ottl.Arguments) (ottl.ExprFunc[*TransformContext], error) {
		return func(context.Context, *TransformContext) (any, error) { return nil, errors.New("test") }, nil
	}
	type failArguments struct{}
	parser, err := NewParser(
		ottl.CreateFactoryMap(
			ottl.NewFactory("fail", &failArguments{}, fail),
			ottl.NewFactory("Fail", &failArguments{}, fail),
		),
		componenttest.NewNopTelemetrySettings(),
	)
	require.NoError(t, err)

	t.Run("statements", func(t *testing.T) {
		statements, err := parser.ParseStatements([]string{"fail()"})
		require.NoError(t, err)
		observer := &countingObserver{}
		seq := NewStatementSequence(
			statements,
			componenttest.NewNopTelemetrySettings(),
			WithStatementSequenceErrorMode(ottl.IgnoreError),
			StatementSequenceOption(ottl.WithStatementSequenceObserver[*TransformContext](observer)),
		)
		require.NoError(t, seq.Execute(t.Context(), nil))
		assert.Equal(t, 1, observer.count)
	})

	t.Run("conditions", func(t *testing.T) {
		conditions, err := parser.ParseConditions([]string{"Fail()"})
		require.NoError(t, err)
		observer := &countingObserver{}
		seq := NewConditionSequence(
			conditions,
			componenttest.NewNopTelemetrySettings(),
			WithConditionSequenceErrorMode(ottl.IgnoreError),
			ConditionSequenceOption(ottl.WithConditionSequenceObserver[*TransformContext](observer)),
		)
		_, err = seq.Eval(t.Context(), nil)
		require.NoError(t, err)
		assert.Equal(t, 1, observer.count)
	})
}
