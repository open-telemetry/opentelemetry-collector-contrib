// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottl // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"

import (
	"bytes"
	"cmp"
	"maps"
	"reflect"
	"slices"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/ottlcommon"
)

// ValueComparator defines methods for comparing values using the OTTL comparison rules
// (https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/pkg/ottl/LANGUAGE.md#comparison-rules)
type ValueComparator interface {
	// Equal compares two values for equality, returning true if they are equals
	// according to the OTTL comparison rules.
	Equal(a, b any) bool
	// NotEqual compares two values for equality, returning true if they are different
	// according to the OTTL comparison rules.
	NotEqual(a, b any) bool
	// Less compares two values, returning true if the first value is less than the second
	// value, using the OTTL comparison rules.
	Less(a, b any) bool
	// LessEqual compares two values, returning true if the first value is less or equal
	// to the second value, using the OTTL comparison rules.
	LessEqual(a, b any) bool
	// Greater compares two values, returning true if the first value is greater than the
	// second value, using the OTTL comparison rules.
	Greater(a, b any) bool
	// GreaterEqual compares two values, returning true if the first value is greater or
	// equal to the second value, using the OTTL comparison rules.
	GreaterEqual(a, b any) bool
	// compare is a private method that compares two values using the grammar compareOp,
	// it also restricts custom implementations outside of this package.
	compare(a, b any, op compareOp) bool
}

// ottlValueComparator is the default implementation of the ValueComparator
type ottlValueComparator struct{}

// The functions in this file implement a general-purpose comparison of two
// values of type any, which for the purposes of OTTL mean values that are one of
// int, float, string, bool, or pointers to those, or []byte, or nil.

// invalidComparison returns false for everything except ne (where it returns true to indicate that the
// objects were definitely not equivalent).
func (*ottlValueComparator) invalidComparison(op compareOp) bool {
	return op == ne
}

// comparePrimitives implements a generic comparison helper for all Ordered types (derived from Float, Int, or string).
// According to benchmarks, it's faster than explicit comparison functions for these types.
func comparePrimitives[T cmp.Ordered](a, b T, op compareOp) bool {
	switch op {
	case eq:
		return a == b
	case ne:
		return a != b
	case lt:
		return a < b
	case lte:
		return a <= b
	case gte:
		return a >= b
	case gt:
		return a > b
	default:
		return false
	}
}

func (*ottlValueComparator) compareBools(a, b bool, op compareOp) bool {
	switch op {
	case eq:
		return a == b
	case ne:
		return a != b
	case lt:
		return !a && b
	case lte:
		return !a || b
	case gte:
		return a || !b
	case gt:
		return a && !b
	default:
		return false
	}
}

func (*ottlValueComparator) compareBytes(a, b []byte, op compareOp) bool {
	switch op {
	case eq:
		return bytes.Equal(a, b)
	case ne:
		return !bytes.Equal(a, b)
	case lt:
		return bytes.Compare(a, b) < 0
	case lte:
		return bytes.Compare(a, b) <= 0
	case gte:
		return bytes.Compare(a, b) >= 0
	case gt:
		return bytes.Compare(a, b) > 0
	default:
		return false
	}
}

func (p *ottlValueComparator) compareBool(a bool, b any, op compareOp) bool {
	switch v := b.(type) {
	case bool:
		return p.compareBools(a, v, op)
	case pcommon.Value:
		if v.Type() != pcommon.ValueTypeBool {
			return p.invalidComparison(op)
		}
		return p.compareBools(a, v.Bool(), op)
	default:
		return p.invalidComparison(op)
	}
}

func (p *ottlValueComparator) compareString(a string, b any, op compareOp) bool {
	switch v := b.(type) {
	case string:
		return comparePrimitives(a, v, op)
	case pcommon.Value:
		if v.Type() != pcommon.ValueTypeStr {
			return p.invalidComparison(op)
		}
		return comparePrimitives(a, v.Str(), op)
	default:
		return p.invalidComparison(op)
	}
}

func (p *ottlValueComparator) compareByte(a []byte, b any, op compareOp) bool {
	if a == nil {
		return p.compare(b, nil, op)
	}
	switch v := b.(type) {
	case nil:
		return op == ne
	case []byte:
		if v == nil {
			return op == ne
		}
		return p.compareBytes(a, v, op)
	case pcommon.Value:
		if v.Type() != pcommon.ValueTypeBytes {
			return p.invalidComparison(op)
		}
		return p.compareBytes(a, v.Bytes().AsRaw(), op)
	default:
		return p.invalidComparison(op)
	}
}

func (p *ottlValueComparator) compareInt64(a int64, b any, op compareOp) bool {
	switch v := b.(type) {
	case int64:
		return comparePrimitives(a, v, op)
	case float64:
		return comparePrimitives(float64(a), v, op)
	case pcommon.Value:
		switch v.Type() {
		case pcommon.ValueTypeInt:
			return comparePrimitives(a, v.Int(), op)
		case pcommon.ValueTypeDouble:
			return comparePrimitives(float64(a), v.Double(), op)
		default:
			return p.invalidComparison(op)
		}
	default:
		return p.invalidComparison(op)
	}
}

func (p *ottlValueComparator) compareFloat64(a float64, b any, op compareOp) bool {
	switch v := b.(type) {
	case int64:
		return comparePrimitives(a, float64(v), op)
	case float64:
		return comparePrimitives(a, v, op)
	case pcommon.Value:
		switch v.Type() {
		case pcommon.ValueTypeInt:
			return comparePrimitives(a, float64(v.Int()), op)
		case pcommon.ValueTypeDouble:
			return comparePrimitives(a, v.Double(), op)
		default:
			return p.invalidComparison(op)
		}
	default:
		return p.invalidComparison(op)
	}
}

func (p *ottlValueComparator) compareDuration(a time.Duration, b any, op compareOp) bool {
	switch v := b.(type) {
	case time.Duration:
		ansecs := a.Nanoseconds()
		vnsecs := v.Nanoseconds()
		return comparePrimitives(ansecs, vnsecs, op)
	default:
		return p.invalidComparison(op)
	}
}

func (p *ottlValueComparator) compareTime(a time.Time, b any, op compareOp) bool {
	switch v := b.(type) {
	case time.Time:
		switch op {
		case eq:
			return a.Equal(v)
		case ne:
			return !a.Equal(v)
		case lt:
			return a.Before(v)
		case lte:
			return a.Before(v) || a.Equal(v)
		case gte:
			return a.After(v) || a.Equal(v)
		case gt:
			return a.After(v)
		default:
			return p.invalidComparison(op)
		}
	default:
		return p.invalidComparison(op)
	}
}

func (p *ottlValueComparator) comparePValue(a pcommon.Value, b any, op compareOp) bool {
	//exhaustive:enforce
	switch a.Type() {
	case pcommon.ValueTypeInt:
		return p.compareInt64(a.Int(), b, op)
	case pcommon.ValueTypeDouble:
		return p.compareFloat64(a.Double(), b, op)
	case pcommon.ValueTypeStr:
		return p.compareString(a.Str(), b, op)
	case pcommon.ValueTypeBool:
		return p.compareBool(a.Bool(), b, op)
	case pcommon.ValueTypeBytes:
		return p.compareByte(a.Bytes().AsRaw(), b, op)
	case pcommon.ValueTypeMap:
		return compareCollection(a.Map(), b, op)
	case pcommon.ValueTypeSlice:
		return compareCollection(a.Slice(), b, op)
	case pcommon.ValueTypeEmpty:
		return p.compare(b, nil, op)
	}
	return p.invalidComparison(op)
}

// a and b are the return values from a Getter; we try to compare them
// according to the given operator.
func (p *ottlValueComparator) compare(a, b any, op compareOp) bool {
	// nils are equal to each other and never equal to anything else,
	// so if they're both nil, report equality.
	if a == nil && b == nil {
		return op == eq || op == lte || op == gte
	}
	// Anything else, we switch on the left side first.
	switch v := a.(type) {
	case nil:
		// If a was nil, it means b wasn't and inequalities don't apply,
		// so let's swap and give it the chance to get evaluated.
		return p.compare(b, nil, op)
	case bool:
		return p.compareBool(v, b, op)
	case int64:
		return p.compareInt64(v, b, op)
	case float64:
		return p.compareFloat64(v, b, op)
	case string:
		return p.compareString(v, b, op)
	case []byte:
		return p.compareByte(v, b, op)
	case time.Duration:
		return p.compareDuration(v, b, op)
	case time.Time:
		return p.compareTime(v, b, op)
	case []any, []string, []int64, []float64, []bool, pcommon.Slice,
		map[string]any, map[string]string, map[string]int64, map[string]float64, map[string]bool, pcommon.Map:
		return compareCollection(a, b, op)
	case pcommon.Value:
		return p.comparePValue(v, b, op)
	default:
		// Go equality can panic for values with uncomparable dynamic types.
		switch op {
		case eq:
			return equalUnknown(a, b)
		case ne:
			return !equalUnknown(a, b)
		default:
			return p.invalidComparison(op)
		}
	}
}

func compareCollection(a, b any, op compareOp) bool {
	if op != eq && op != ne {
		return false
	}
	return equalCollectionValue(a, b, nil) == (op == eq)
}

// Collection elements keep their scalar type, including the distinction between
// an integer and a double with the same numeric value.
type collectionScalar interface {
	string | int64 | float64 | bool
}

func equalScalar[T collectionScalar](left T, right any) bool {
	if value, ok := right.(pcommon.Value); ok {
		return equalPdataScalar(left, value)
	}
	value, ok := right.(T)
	return ok && left == value
}

func equalPdataScalar[T collectionScalar](left T, right pcommon.Value) bool {
	switch v := any(left).(type) {
	case string:
		return right.Type() == pcommon.ValueTypeStr && v == right.Str()
	case int64:
		return right.Type() == pcommon.ValueTypeInt && v == right.Int()
	case float64:
		return right.Type() == pcommon.ValueTypeDouble && v == right.Double()
	case bool:
		return right.Type() == pcommon.ValueTypeBool && v == right.Bool()
	}
	return false
}

func equalPdataSlice[T any](left []T, right pcommon.Slice, equal func(T, pcommon.Value) bool) bool {
	if left == nil || len(left) != right.Len() {
		return false
	}
	for i, v := range left {
		if !equal(v, right.At(i)) {
			return false
		}
	}
	return true
}

func equalPdataMap[T any](left map[string]T, right pcommon.Map, equal func(T, pcommon.Value) bool) bool {
	if left == nil || len(left) != right.Len() {
		return false
	}
	for k, v := range right.All() {
		if other, ok := left[k]; !ok || !equal(other, v) {
			return false
		}
	}
	return true
}

func equalTypedSlice[T collectionScalar](left []T, b any) bool {
	switch right := b.(type) {
	case []T:
		if len(left) != len(right) || (left == nil) != (right == nil) {
			return false
		}
		if len(left) > 0 && &left[0] == &right[0] {
			return true
		}
		return slices.Equal(left, right)
	case []any:
		return (left == nil) == (right == nil) && slices.EqualFunc(left, right, equalScalar[T])
	case pcommon.Slice:
		return equalPdataSlice(left, right, equalPdataScalar[T])
	case []string, []int64, []float64, []bool:
		return len(left) == 0 && equalEmptyCollection(left == nil, right)
	}
	return false
}

func equalTypedMap[T collectionScalar](left map[string]T, b any) bool {
	switch right := b.(type) {
	case map[string]T:
		if (left == nil) != (right == nil) {
			return false
		}
		if reflect.ValueOf(left).UnsafePointer() == reflect.ValueOf(right).UnsafePointer() {
			return true
		}
		return maps.Equal(left, right)
	case map[string]any:
		return (left == nil) == (right == nil) && maps.EqualFunc(left, right, equalScalar[T])
	case pcommon.Map:
		return equalPdataMap(left, right, equalPdataScalar[T])
	case map[string]string, map[string]int64, map[string]float64, map[string]bool:
		return len(left) == 0 && equalEmptyCollection(left == nil, right)
	}
	return false
}

// Collections with different scalar element types can only match when both are empty.
func equalEmptyCollection(leftNil bool, right any) bool {
	v := reflect.ValueOf(right)
	return v.Len() == 0 && leftNil == v.IsNil()
}

// OTTL literals are trees, but a Go getter can return a list or map that
// refers to itself. Only two Go literals can form a cycle on both sides.
type literalPair struct {
	parent      *literalPair
	left, right any // Pointers to the maps or the first slice elements.
	length      int
}

func (p *literalPair) visited() bool {
	if p.left == p.right {
		return true
	}
	for prev := p.parent; prev != nil; prev = prev.parent {
		if prev.left == p.left && prev.right == p.right && prev.length == p.length {
			return true
		}
	}
	return false
}

func equalLiteralSlices(left, right []any, parent *literalPair) bool {
	if len(left) != len(right) || (left == nil) != (right == nil) {
		return false
	}
	if len(left) == 0 {
		return true
	}
	pair := literalPair{parent, &left[0], &right[0], len(left)}
	return pair.visited() || slices.EqualFunc(left, right, func(a, b any) bool {
		return equalCollectionValue(a, b, &pair)
	})
}

func equalLiteralMaps(left, right map[string]any, parent *literalPair) bool {
	if len(left) != len(right) || (left == nil) != (right == nil) {
		return false
	}
	pair := literalPair{parent, reflect.ValueOf(left).UnsafePointer(), reflect.ValueOf(right).UnsafePointer(), len(left)}
	return pair.visited() || maps.EqualFunc(left, right, func(a, b any) bool {
		return equalCollectionValue(a, b, &pair)
	})
}

func equalPdataElement(a any, b pcommon.Value) bool {
	switch v := a.(type) {
	case string:
		return equalPdataScalar(v, b)
	case int64:
		return equalPdataScalar(v, b)
	case float64:
		return equalPdataScalar(v, b)
	case bool:
		return equalPdataScalar(v, b)
	case pcommon.Value:
		return v.Equal(b)
	}
	return equalCollectionValue(a, ottlcommon.GetValue(b), nil)
}

func equalCollectionValue(a, b any, path *literalPair) bool {
	if v, ok := a.(pcommon.Value); ok {
		return equalPdataElement(b, v)
	}
	if v, ok := b.(pcommon.Value); ok {
		return equalPdataElement(a, v)
	}
	switch v := a.(type) {
	case []string:
		return equalTypedSlice(v, b)
	case []int64:
		return equalTypedSlice(v, b)
	case []float64:
		return equalTypedSlice(v, b)
	case []bool:
		return equalTypedSlice(v, b)
	case map[string]string:
		return equalTypedMap(v, b)
	case map[string]int64:
		return equalTypedMap(v, b)
	case map[string]float64:
		return equalTypedMap(v, b)
	case map[string]bool:
		return equalTypedMap(v, b)
	case []any:
		switch other := b.(type) {
		case []any:
			return equalLiteralSlices(v, other, path)
		case pcommon.Slice:
			return equalPdataSlice(v, other, equalPdataElement)
		}
	case map[string]any:
		switch other := b.(type) {
		case map[string]any:
			return equalLiteralMaps(v, other, path)
		case pcommon.Map:
			return equalPdataMap(v, other, equalPdataElement)
		}
	case pcommon.Slice:
		switch other := b.(type) {
		case pcommon.Slice:
			return v.Equal(other)
		case []any:
			return equalPdataSlice(other, v, equalPdataElement)
		}
	case pcommon.Map:
		switch other := b.(type) {
		case pcommon.Map:
			return v.Equal(other)
		case map[string]any:
			return equalPdataMap(other, v, equalPdataElement)
		}
	case string, int64, float64, bool, nil:
		return a == b
	case []byte:
		other, ok := b.([]byte)
		return ok && (v == nil) == (other == nil) && bytes.Equal(v, other)
	default:
		return reflect.DeepEqual(a, b)
	}
	// The typed helpers also handle a literal or pdata collection on the right.
	switch b.(type) {
	case []string, []int64, []float64, []bool, map[string]string, map[string]int64, map[string]float64, map[string]bool:
		return equalCollectionValue(b, a, path)
	}
	return false
}

func equalUnknown(a, b any) bool {
	switch v := reflect.ValueOf(a); v.Kind() {
	case reflect.Map, reflect.Slice, reflect.Func:
		return reflect.DeepEqual(a, b)
	case reflect.Array, reflect.Struct:
		// Interface fields and elements can hold uncomparable values.
		if !v.Comparable() || !reflect.ValueOf(b).Comparable() {
			return reflect.DeepEqual(a, b)
		}
	}
	return a == b
}

func (p *ottlValueComparator) Equal(a, b any) bool {
	return p.compare(a, b, eq)
}

func (p *ottlValueComparator) NotEqual(a, b any) bool {
	return p.compare(a, b, ne)
}

func (p *ottlValueComparator) Less(a, b any) bool {
	return p.compare(a, b, lt)
}

func (p *ottlValueComparator) LessEqual(a, b any) bool {
	return p.compare(a, b, lte)
}

func (p *ottlValueComparator) Greater(a, b any) bool {
	return p.compare(a, b, gt)
}

func (p *ottlValueComparator) GreaterEqual(a, b any) bool {
	return p.compare(a, b, gte)
}

// NewValueComparator creates a new ValueComparator instance that can be used to compare
// values using the OTTL comparison rules.
func NewValueComparator() ValueComparator {
	return &ottlValueComparator{}
}
