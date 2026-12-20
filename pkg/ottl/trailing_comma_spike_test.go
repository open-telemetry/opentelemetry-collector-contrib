// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottl

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_spike_trailingComma(t *testing.T) {
	valid := []string{
		`set(attributes["a"], [1, 2,])`,
		`set(attributes["a"], [1,])`,
		`set(attributes["a"], [[1,], [2,],])`,
		`set(attributes["a"], [{"b": 1,},])`,
		`set(attributes["a"], "b",)`,
		`set(attributes["a"], Concat(["b", "c",], "-",),)`,
		`set(attributes["a"], Concat(values=["b"], delimiter="-",))`,
		"set(attributes[\"a\"], [\n  \"b\",\n  \"c\",\n])",
		`set(attributes["a"], Filter(attributes["b"], (k, v,) => v == 1,),)`,
		// maps already behave this way before the change
		`set(attributes["a"], {"b": 1,})`,
		`set(attributes["a"], {"b": 1 "c": 2})`,
	}
	for _, s := range valid {
		_, err := parseStatement(s)
		assert.NoError(t, err, s)
	}

	invalid := []string{
		`set(attributes["a"], [,])`,
		`set(attributes["a"], [1,,])`,
		`set(attributes["a"], [,1])`,
		`set(,)`,
		`set(attributes["a"],,)`,
		`set(attributes["a"], Concat(,))`,
		`set(attributes["a"], (1,))`,
		`set(attributes["a",], 1)`,
		`set(attributes["a"], 1),`,
	}
	for _, s := range invalid {
		_, err := parseStatement(s)
		assert.Error(t, err, s)
	}
}

func Test_spike_trailingCommaSameAST(t *testing.T) {
	want, err := parseValueExpression(`[1, 2]`)
	require.NoError(t, err)
	got, err := parseValueExpression(`[1, 2,]`)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
