// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pmetricassert

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func mustScalarMatcher(t *testing.T, op scalarOp, operand any) scalarMatcher {
	t.Helper()
	m, err := newScalarMatcher("field", op, operand)
	require.NoError(t, err)
	return m
}

func TestLookupScalarOp(t *testing.T) {
	for suffix, want := range map[string]scalarOp{
		"exists": opExists, "regex": opRegex, "gt": opGt, "gte": opGte, "lt": opLt, "lte": opLte,
	} {
		op, ok := lookupScalarOp(suffix)
		require.True(t, ok, suffix)
		require.Equal(t, want, op)
		require.Equal(t, suffix, op.String())
	}
	// These have no suffix form of their own, so an attribute key may end in them.
	for _, suffix := range []string{"exact", "precision", "precision2", "gtee", ""} {
		_, ok := lookupScalarOp(suffix)
		require.False(t, ok, suffix)
	}
}

func TestNewScalarMatcher_RejectsInvalidOperands(t *testing.T) {
	for name, tt := range map[string]struct {
		op      scalarOp
		operand any
		wantErr string
	}{
		"exists false":         {opExists, false, "field/exists must be true (the only supported value)"},
		"exists not a bool":    {opExists, "true", "field/exists must be true (the only supported value)"},
		"regex not a string":   {opRegex, 5, "field/regex must be a string pattern"},
		"regex does not parse": {opRegex, "[", `field/regex has invalid pattern "["`},
		"gt not a number":      {opGt, "a", "field/gt must be a numeric value"},
		"lte null":             {opLte, nil, "field/lte must be a numeric value"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := newScalarMatcher("field", tt.op, tt.operand)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestScalarMatcher_Match(t *testing.T) {
	precision := scalarMatcher{subject: "field", op: opPrecision, value: 1.234, precision: 2}
	for name, tt := range map[string]struct {
		matcher scalarMatcher
		actual  any
		wantErr string
	}{
		"exact int":                 {scalarMatcher{subject: "field", value: int64(5)}, int64(5), ""},
		"exact int differs":         {scalarMatcher{subject: "field", value: int64(5)}, int64(6), "field mismatch: expected 5, got 6"},
		"exact string":              {scalarMatcher{subject: "field", value: "1.0"}, "1.0", ""},
		"exact negative zero":       {scalarMatcher{subject: "field", value: 0.0}, negativeZero(), ""},
		"canonical int and int64":   {scalarMatcher{subject: "field", value: canonical(5)}, int64(5), ""},
		"canonical list":            {scalarMatcher{subject: "field", value: canonical([]any{"a", "b"})}, []any{"a", "b"}, ""},
		"canonical differs":         {scalarMatcher{subject: "field", value: canonical("GET")}, "PUT", "field mismatch: expected GET, got PUT"},
		"exists":                    {mustScalarMatcher(t, opExists, true), "anything", ""},
		"regex":                     {mustScalarMatcher(t, opRegex, "worker-[0-9]+"), "worker-42", ""},
		"regex matches whole value": {mustScalarMatcher(t, opRegex, "worker-[0-9]+"), "worker-42-extra", `field value "worker-42-extra" does not match regex "worker-[0-9]+"`},
		"regex on a non-string":     {mustScalarMatcher(t, opRegex, ".*"), int64(1), "field must be a string to match /regex (got int64)"},
		"precision within":          {precision, 1.2349, ""},
		"precision outside":         {precision, 1.239, "field mismatch at 2 decimal places: expected 1.234, got 1.239"},
		"gt":                        {mustScalarMatcher(t, opGt, 5), int64(6), ""},
		"gt fails on equal":         {mustScalarMatcher(t, opGt, 5), int64(5), "field 5 is not > 5"},
		"gte":                       {mustScalarMatcher(t, opGte, 5), int64(5), ""},
		"gte fails":                 {mustScalarMatcher(t, opGte, 5), int64(4), "field 4 is not >= 5"},
		"lt":                        {mustScalarMatcher(t, opLt, 1.5), 1.25, ""},
		"lt fails":                  {mustScalarMatcher(t, opLt, 1.5), 1.5, "field 1.5 is not < 1.5"},
		"lte":                       {mustScalarMatcher(t, opLte, 1.5), 1.5, ""},
		"lte fails":                 {mustScalarMatcher(t, opLte, 1.5), int64(2), "field 2 is not <= 1.5"},
		"numeric on a non-number":   {mustScalarMatcher(t, opLte, 1.5), "2", "field must be a numeric value to match /lte (got string)"},
	} {
		t.Run(name, func(t *testing.T) {
			err := tt.matcher.match(tt.actual)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}

func TestScalarMatcher_Missing(t *testing.T) {
	require.EqualError(t, scalarMatcher{subject: "field"}.missing(), "missing field")
	require.EqualError(t, scalarMatcher{subject: "field", op: opPrecision}.missing(), "missing field")
	require.EqualError(t, mustScalarMatcher(t, opExists, true).missing(), "missing field required by /exists")
	require.EqualError(t, mustScalarMatcher(t, opRegex, ".*").missing(), "missing field required by /regex")
	require.EqualError(t, mustScalarMatcher(t, opGte, 1).missing(), "missing field required by /gte")
}

func TestParseAttributes(t *testing.T) {
	matchers, err := parseAttributes(map[string]any{
		"queue.depth/lt":         10,
		"queue.depth/gte":        1,
		"host.name/regex":        "worker-[0-9]+",
		"app.kubernetes.io/name": "node-1",
		"method/gtee":            "GET",
		"id/exists":              true,
		"id.sub":                 1,
	})
	require.NoError(t, err)

	var got []string
	for _, m := range matchers {
		got = append(got, m.key+" "+m.op.String())
	}
	require.Equal(t, []string{
		"app.kubernetes.io/name exact",
		"host.name regex",
		"id exists",
		"id.sub exact",
		"method/gtee exact",
		"queue.depth gte",
		"queue.depth lt",
	}, got)
	require.NotNil(t, matchers[1].re)
	require.Equal(t, `attribute "host.name"`, matchers[1].subject)
}

func canonical(v any) canonValue { return canonValue{raw: v, canon: canonKey(v)} }

func negativeZero() float64 {
	zero := 0.0
	return -zero
}
