// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlprofilesample

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
)

type failArguments struct{}

func newFailingParser(t *testing.T) ottl.Parser[*TransformContext] {
	createFail := func(ottl.FunctionContext, ottl.Arguments) (ottl.ExprFunc[*TransformContext], error) {
		return func(context.Context, *TransformContext) (any, error) { return nil, errors.New("test") }, nil
	}
	parser, err := NewParser(
		ottl.CreateFactoryMap(
			ottl.NewFactory("fail", &failArguments{}, createFail),
			ottl.NewFactory("Fail", &failArguments{}, createFail),
		),
		componenttest.NewNopTelemetrySettings(),
	)
	require.NoError(t, err)
	return parser
}

func TestStatementSequenceOnFailure(t *testing.T) {
	parser := newFailingParser(t)
	statements, err := parser.ParseStatements([]string{"fail()"})
	require.NoError(t, err)

	var count int
	seq := NewStatementSequence(
		statements,
		componenttest.NewNopTelemetrySettings(),
		WithStatementSequenceErrorMode(ottl.IgnoreError),
		WithStatementSequenceOnFailure(func(context.Context, error) { count++ }),
	)
	require.NoError(t, seq.Execute(t.Context(), nil))
	assert.Equal(t, 1, count)
}

func TestConditionSequenceOnFailure(t *testing.T) {
	parser := newFailingParser(t)
	conditions, err := parser.ParseConditions([]string{"Fail()"})
	require.NoError(t, err)

	var count int
	seq := NewConditionSequence(
		conditions,
		componenttest.NewNopTelemetrySettings(),
		WithConditionSequenceErrorMode(ottl.IgnoreError),
		WithConditionSequenceOnFailure(func(context.Context, error) { count++ }),
	)
	_, err = seq.Eval(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}
