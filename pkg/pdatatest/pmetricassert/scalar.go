// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pmetricassert // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetricassert"

import (
	"fmt"
	"math"
	"regexp"
	"slices"
)

// scalarOp is the operator of a key[/op] entry that asserts one scalar.
type scalarOp int

const (
	opExact scalarOp = iota // no suffix
	opExists
	opRegex
	opPrecision
	opGt
	opGte
	opLt
	opLte
)

// Suffix of each operator, indexed by scalarOp.
var scalarOpNames = [...]string{"exact", "exists", "regex", "precision", "gt", "gte", "lt", "lte"}

func (op scalarOp) String() string { return scalarOpNames[op] }

// lookupScalarOp resolves a suffix; /precision<n> carries a number and is matched by prefix instead.
func lookupScalarOp(suffix string) (scalarOp, bool) {
	op := scalarOp(slices.Index(scalarOpNames[:], suffix))
	if op == opExists || op == opRegex || op.numeric() {
		return op, true
	}
	return opExact, false
}

func (op scalarOp) numeric() bool {
	return op == opGt || op == opGte || op == opLt || op == opLte
}

// scalarMatcher is one operator applied to one scalar: a scope version, an attribute value or a datapoint value.
type scalarMatcher struct {
	subject   string // names the scalar in messages, e.g. int_value
	op        scalarOp
	value     any
	re        *regexp.Regexp // compiled once, for opRegex
	precision int            // decimal places, for opPrecision
}

// canonValue is an operand compared in canonical form, which is computed once.
type canonValue struct {
	raw   any
	canon string
}

func (v canonValue) String() string { return fmt.Sprint(v.raw) }

// newScalarMatcher validates the operand of an operator read from an assertion file.
func newScalarMatcher(subject string, op scalarOp, operand any) (scalarMatcher, error) {
	m := scalarMatcher{subject: subject, op: op, value: operand}
	switch op {
	case opExists:
		if operand != true {
			return scalarMatcher{}, fmt.Errorf("%s/exists must be true (the only supported value)", subject)
		}
	case opRegex:
		pattern, ok := operand.(string)
		if !ok {
			return scalarMatcher{}, fmt.Errorf("%s/regex must be a string pattern", subject)
		}
		re, err := regexp.Compile("^(?:" + pattern + ")$")
		if err != nil {
			return scalarMatcher{}, fmt.Errorf("%s/regex has invalid pattern %q: %w", subject, pattern, err)
		}
		m.re = re
	case opGt, opGte, opLt, opLte:
		if _, ok := toFloat64(operand); !ok {
			return scalarMatcher{}, fmt.Errorf("%s/%s must be a numeric value", subject, op)
		}
	}
	return m, nil
}

// match checks a value that is present.
func (m scalarMatcher) match(actual any) error {
	switch m.op {
	case opExists:
		return nil
	case opRegex:
		s, ok := actual.(string)
		if !ok {
			return fmt.Errorf("%s must be a string to match /regex (got %T)", m.subject, actual)
		}
		if !m.re.MatchString(s) {
			return fmt.Errorf("%s value %q does not match regex %q", m.subject, s, m.value)
		}
		return nil
	case opPrecision:
		expected, _ := toFloat64(m.value)
		got, _ := toFloat64(actual)
		if roundTo(expected, m.precision) != roundTo(got, m.precision) {
			return fmt.Errorf("%s mismatch at %d decimal places: expected %v, got %v", m.subject, m.precision, m.value, actual)
		}
		return nil
	case opGt, opGte, opLt, opLte:
		return compareNumericOp(m.subject, m.op, m.value, actual)
	}
	if !equalValue(m.value, actual) {
		return fmt.Errorf("%s mismatch: expected %v, got %v", m.subject, m.value, actual)
	}
	return nil
}

// missing is the error for a value that is absent.
func (m scalarMatcher) missing() error {
	if m.op == opExact || m.op == opPrecision {
		return fmt.Errorf("missing %s", m.subject)
	}
	return fmt.Errorf("missing %s required by /%s", m.subject, m.op)
}

// equalValue compares an attribute value, which may be a list or a map, in canonical form and any other scalar directly.
func equalValue(expected, actual any) bool {
	if c, ok := expected.(canonValue); ok {
		return c.canon == canonKey(actual)
	}
	return expected == actual
}

// roundTo matches how pmetrictest's IgnoreMetricFloatPrecision rounds.
func roundTo(v float64, n int) float64 {
	factor := math.Pow(10, float64(n))
	return math.Round(v*factor) / factor
}

// compareNumericOp compares integers exactly and falls back to float64 otherwise.
func compareNumericOp(subject string, op scalarOp, expectedValue, actualValue any) error {
	expInt, expIsInt := toInt64(expectedValue)
	actInt, actIsInt := toInt64(actualValue)

	var ok bool
	if expIsInt && actIsInt {
		ok = numericOpHolds(op, actInt, expInt)
	} else {
		expFloat, _ := toFloat64(expectedValue)
		actFloat, actIsFloat := toFloat64(actualValue)
		if !actIsFloat {
			return fmt.Errorf("%s must be a numeric value to match /%s (got %T)", subject, op, actualValue)
		}
		ok = numericOpHolds(op, actFloat, expFloat)
	}
	if !ok {
		return fmt.Errorf("%s %v is not %s %v", subject, actualValue, scalarOpSymbols[op], expectedValue)
	}
	return nil
}

var scalarOpSymbols = map[scalarOp]string{opGt: ">", opGte: ">=", opLt: "<", opLte: "<="}

func numericOpHolds[T int64 | float64](op scalarOp, actual, expected T) bool {
	switch op {
	case opGt:
		return actual > expected
	case opGte:
		return actual >= expected
	case opLt:
		return actual < expected
	case opLte:
		return actual <= expected
	default:
		return false
	}
}
