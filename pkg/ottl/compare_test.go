// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottl

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
)

// Our types are bool, int, float, string, Bytes, nil, so we compare all types in both directions.
var (
	ta   = false
	tb   = true
	sa   = "1"
	sb   = "2"
	sn   = ""
	ba   = []byte("1")
	bb   = []byte("2")
	bn   []byte
	i64a = int64(1)
	i64b = int64(2)
	f64a = float64(1)
	f64b = float64(2)

	m1 = map[string]any{
		"test": true,
	}
	m2 = map[string]any{
		"test": false,
	}

	sl1 = []any{"value1"}
	sl2 = []any{"value2"}
)

type testA struct {
	Value string
}

type testB struct {
	Value string
}

// This is one giant table-driven test that is designed to check almost all of the possibilities for
// comparing two different kinds of items. Each test compares two objects of any type using all
// of the comparison operators, and has a hand-constructed list of expected values.
// The test is not *quite* exhaustive, but it does attempt to check every basic type against
// every other basic type, and includes a pretty good set of tests on the pointers to all the
// basic types as well.
func Test_comparison(t *testing.T) {
	pm1 := pcommon.NewMap()
	pm1.PutBool("test", true)

	pm2 := pcommon.NewMap()
	pm2.PutBool("test", false)

	psl1 := pcommon.NewSlice()
	psl1.AppendEmpty().SetStr("value1")

	psl2 := pcommon.NewSlice()
	psl2.AppendEmpty().SetStr("value2")

	// pcommon.Value test values (only those requiring multi-step setup)
	pvBytes1 := pcommon.NewValueBytes()
	pvBytes1.Bytes().FromRaw([]byte("1"))
	pvBytes2 := pcommon.NewValueBytes()
	pvBytes2.Bytes().FromRaw([]byte("2"))
	pvMap1 := pcommon.NewValueMap()
	pm1.CopyTo(pvMap1.Map())
	pvMap2 := pcommon.NewValueMap()
	pm2.CopyTo(pvMap2.Map())
	pvSlice1 := pcommon.NewValueSlice()
	psl1.CopyTo(pvSlice1.Slice())
	pvSlice2 := pcommon.NewValueSlice()
	psl2.CopyTo(pvSlice2.Slice())

	type interfaceField struct {
		Value any
	}

	tests := []struct {
		name string
		a    any
		b    any
		want []bool // in order of eq, ne, lt, lte, gte, gt.
	}{
		{"identity string", sa, sa, []bool{true, false, false, true, true, false}},
		{"identity int64", i64a, i64a, []bool{true, false, false, true, true, false}},
		{"identity float64", f64a, f64a, []bool{true, false, false, true, true, false}},
		{"identity bytes", ba, ba, []bool{true, false, false, true, true, false}},
		{"identity nil", nil, nil, []bool{true, false, false, true, true, false}},

		{"diff strings", sa, sb, []bool{false, true, true, true, false, false}},
		{"string bytes", sa, ba, []bool{false, true, false, false, false, false}},
		{"string int64", sa, i64a, []bool{false, true, false, false, false, false}},
		{"string float64", sa, f64a, []bool{false, true, false, false, false, false}},
		{"string nil", sa, nil, []bool{false, true, false, false, false, false}},

		{"diff bytes", ba, bb, []bool{false, true, true, true, false, false}},
		{"bytes string", ba, sa, []bool{false, true, false, false, false, false}},
		{"bytes int64", ba, i64a, []bool{false, true, false, false, false, false}},
		{"bytes float64", ba, f64a, []bool{false, true, false, false, false, false}},
		{"bytes nil", ba, nil, []bool{false, true, false, false, false, false}},
		{"bytes nilbytes", ba, bn, []bool{false, true, false, false, false, false}},

		{"false true", ta, tb, []bool{false, true, true, true, false, false}},
		{"true false", tb, ta, []bool{false, true, false, false, true, true}},
		{"true true", ta, ta, []bool{true, false, false, true, true, false}},
		{"false false", ta, ta, []bool{true, false, false, true, true, false}},

		{"bool string", ta, sa, []bool{false, true, false, false, false, false}},
		{"bool int64", ta, i64a, []bool{false, true, false, false, false, false}},
		{"bool float64", ta, f64a, []bool{false, true, false, false, false, false}},
		{"bool and nil bytes", ta, bn, []bool{false, true, false, false, false, false}},
		{"bool and empty string", ta, sn, []bool{false, true, false, false, false, false}},

		{"nil string", nil, sa, []bool{false, true, false, false, false, false}},
		{"nil int64", nil, i64a, []bool{false, true, false, false, false, false}},
		{"nil float64", nil, f64a, []bool{false, true, false, false, false, false}},
		{"nil and nil bytes", nil, bn, []bool{true, false, false, true, true, false}},
		{"nil and empty string", nil, sn, []bool{false, true, false, false, false, false}},

		{"int64 string", i64a, sa, []bool{false, true, false, false, false, false}},
		{"int64 bytes", i64a, ba, []bool{false, true, false, false, false, false}},
		{"int64 nil", i64a, nil, []bool{false, true, false, false, false, false}},
		{"int64 int64", i64a, i64b, []bool{false, true, true, true, false, false}},
		{"int64 float64", i64a, f64b, []bool{false, true, true, true, false, false}},

		{"diff float64s", f64a, f64b, []bool{false, true, true, true, false, false}},
		{"float64 string", f64a, sa, []bool{false, true, false, false, false, false}},
		{"float64 bytes", f64a, ba, []bool{false, true, false, false, false, false}},
		{"float64 nil", f64a, nil, []bool{false, true, false, false, false, false}},
		{"float64 int64", f64a, i64b, []bool{false, true, true, true, false, false}},

		{"non-prim, same type, equal", testA{"hi"}, testA{"hi"}, []bool{true, false, false, false, false, false}},
		{"non-prim, same type, not equal", testA{"hi"}, testA{"byte"}, []bool{false, true, false, false, false, false}},
		{"non-prim, diff type", testA{"hi"}, testB{"hi"}, []bool{false, true, false, false, false, false}},
		{"non-prim, int type", testA{"hi"}, 5, []bool{false, true, false, false, false, false}},
		{"int, non-prim", 5, testA{"hi"}, []bool{false, true, false, false, false, false}},

		{"maps diff", m1, m2, []bool{false, true, false, false, false, false}},
		{"maps same", m1, m1, []bool{true, false, false, false, false, false}},
		{"pmaps diff", pm1, pm2, []bool{false, true, false, false, false, false}},
		{"pmaps same", pm1, pm1, []bool{true, false, false, false, false, false}},
		{"mixed map diff pmap", m1, pm2, []bool{false, true, false, false, false, false}},
		{"mixed pmap diff map", pm2, m1, []bool{false, true, false, false, false, false}},
		{"mixed map same pmap", m1, pm1, []bool{true, false, false, false, false, false}},
		{"mixed pmap same map", pm1, m1, []bool{true, false, false, false, false, false}},
		{"map and other type", m1, sa, []bool{false, true, false, false, false, false}},
		{"pmap and other type", pm1, sa, []bool{false, true, false, false, false, false}},

		{"slice diff", sl1, sl2, []bool{false, true, false, false, false, false}},
		{"slice same", sl1, sl1, []bool{true, false, false, false, false, false}},
		{"pslice diff", psl1, psl2, []bool{false, true, false, false, false, false}},
		{"pslice same", psl1, psl1, []bool{true, false, false, false, false, false}},
		{"mixed slice diff pslice", sl1, psl2, []bool{false, true, false, false, false, false}},
		{"mixed pslice diff slice", psl2, sl1, []bool{false, true, false, false, false, false}},
		{"mixed slice same pslice", sl1, psl1, []bool{true, false, false, false, false, false}},
		{"mixed pslice same slice", psl1, sl1, []bool{true, false, false, false, false, false}},
		{"slice and other type", sl1, sa, []bool{false, true, false, false, false, false}},
		{"pslice and other type", psl1, sa, []bool{false, true, false, false, false, false}},

		// pcommon.Value vs pcommon.Value (same underlying type)
		{"pvalue int identity", pcommon.NewValueInt(1), pcommon.NewValueInt(1), []bool{true, false, false, true, true, false}},
		{"pvalue int diff", pcommon.NewValueInt(1), pcommon.NewValueInt(2), []bool{false, true, true, true, false, false}},
		{"pvalue float identity", pcommon.NewValueDouble(1), pcommon.NewValueDouble(1), []bool{true, false, false, true, true, false}},
		{"pvalue float diff", pcommon.NewValueDouble(1), pcommon.NewValueDouble(2), []bool{false, true, true, true, false, false}},
		{"pvalue string identity", pcommon.NewValueStr("1"), pcommon.NewValueStr("1"), []bool{true, false, false, true, true, false}},
		{"pvalue string diff", pcommon.NewValueStr("1"), pcommon.NewValueStr("2"), []bool{false, true, true, true, false, false}},
		{"pvalue bool false true", pcommon.NewValueBool(false), pcommon.NewValueBool(true), []bool{false, true, true, true, false, false}},
		{"pvalue bool true false", pcommon.NewValueBool(true), pcommon.NewValueBool(false), []bool{false, true, false, false, true, true}},
		{"pvalue bool identity", pcommon.NewValueBool(true), pcommon.NewValueBool(true), []bool{true, false, false, true, true, false}},
		{"pvalue bytes identity", pvBytes1, pvBytes1, []bool{true, false, false, true, true, false}},
		{"pvalue bytes diff", pvBytes1, pvBytes2, []bool{false, true, true, true, false, false}},
		{"pvalue map same", pvMap1, pvMap1, []bool{true, false, false, false, false, false}},
		{"pvalue map diff", pvMap1, pvMap2, []bool{false, true, false, false, false, false}},
		{"pvalue slice same", pvSlice1, pvSlice1, []bool{true, false, false, false, false, false}},
		{"pvalue slice diff", pvSlice1, pvSlice2, []bool{false, true, false, false, false, false}},
		{"pvalue empty identity", pcommon.NewValueEmpty(), pcommon.NewValueEmpty(), []bool{true, false, false, true, true, false}},

		// pcommon.Value vs pcommon.Value (cross-type)
		{"pvalue int vs pvalue float", pcommon.NewValueInt(1), pcommon.NewValueDouble(2), []bool{false, true, true, true, false, false}},
		{"pvalue int vs pvalue float equal", pcommon.NewValueInt(0), pcommon.NewValueDouble(0), []bool{true, false, false, true, true, false}},
		{"pvalue int vs pvalue float lt", pcommon.NewValueInt(1), pcommon.NewValueDouble(1.5), []bool{false, true, true, true, false, false}},
		{"pvalue int vs pvalue float gt", pcommon.NewValueInt(2), pcommon.NewValueDouble(1.5), []bool{false, true, false, false, true, true}},
		{"pvalue float vs pvalue int equal", pcommon.NewValueDouble(1), pcommon.NewValueInt(1), []bool{true, false, false, true, true, false}},
		{"pvalue int vs pvalue string", pcommon.NewValueInt(1), pcommon.NewValueStr("1"), []bool{false, true, false, false, false, false}},
		{"pvalue string vs pvalue int", pcommon.NewValueStr("1"), pcommon.NewValueInt(1), []bool{false, true, false, false, false, false}},

		// pcommon.Value vs raw type
		{"pvalue int vs raw int64", pcommon.NewValueInt(1), i64a, []bool{true, false, false, true, true, false}},
		{"pvalue int vs raw int64 diff", pcommon.NewValueInt(1), i64b, []bool{false, true, true, true, false, false}},
		{"pvalue float vs raw float64", pcommon.NewValueDouble(1), f64a, []bool{true, false, false, true, true, false}},
		{"pvalue float vs raw float64 diff", pcommon.NewValueDouble(1), f64b, []bool{false, true, true, true, false, false}},
		{"pvalue int vs raw float64", pcommon.NewValueInt(1), f64b, []bool{false, true, true, true, false, false}},
		{"pvalue float vs raw int64", pcommon.NewValueDouble(1), i64a, []bool{true, false, false, true, true, false}},
		{"pvalue float vs raw int64 diff", pcommon.NewValueDouble(1), i64b, []bool{false, true, true, true, false, false}},
		{"pvalue string vs raw string", pcommon.NewValueStr("1"), sa, []bool{true, false, false, true, true, false}},
		{"pvalue string vs raw string diff", pcommon.NewValueStr("1"), sb, []bool{false, true, true, true, false, false}},
		{"pvalue bool vs raw bool", pcommon.NewValueBool(true), tb, []bool{true, false, false, true, true, false}},
		{"pvalue bytes vs raw bytes", pvBytes1, ba, []bool{true, false, false, true, true, false}},
		{"pvalue bytes vs raw bytes diff", pvBytes1, bb, []bool{false, true, true, true, false, false}},
		{"pvalue map vs pcommon.Map same", pvMap1, pm1, []bool{true, false, false, false, false, false}},
		{"pvalue map vs pcommon.Map diff", pvMap1, pm2, []bool{false, true, false, false, false, false}},
		{"pvalue map vs raw map same", pvMap1, m1, []bool{true, false, false, false, false, false}},
		{"pvalue map vs raw map diff", pvMap1, m2, []bool{false, true, false, false, false, false}},
		{"pvalue slice vs pcommon.Slice same", pvSlice1, psl1, []bool{true, false, false, false, false, false}},
		{"pvalue slice vs pcommon.Slice diff", pvSlice1, psl2, []bool{false, true, false, false, false, false}},
		{"pvalue slice vs raw slice same", pvSlice1, sl1, []bool{true, false, false, false, false, false}},
		{"pvalue slice vs raw slice diff", pvSlice1, sl2, []bool{false, true, false, false, false, false}},
		{"pvalue empty vs nil", pcommon.NewValueEmpty(), nil, []bool{true, false, false, true, true, false}},
		{"pvalue int vs nil", pcommon.NewValueInt(1), nil, []bool{false, true, false, false, false, false}},
		{"pvalue empty-bytes vs nil", pcommon.NewValueBytes(), nil, []bool{true, false, false, true, true, false}},
		{"nil vs pvalue empty-bytes", nil, pcommon.NewValueBytes(), []bool{true, false, false, true, true, false}},
		{"pvalue empty-bytes vs raw nil bytes", pcommon.NewValueBytes(), []byte(nil), []bool{true, false, false, true, true, false}},
		{"pvalue empty vs raw nil bytes", pcommon.NewValueEmpty(), []byte(nil), []bool{true, false, false, true, true, false}},

		// raw type vs pcommon.Value (swap direction)
		{"raw int64 vs pvalue int", i64a, pcommon.NewValueInt(1), []bool{true, false, false, true, true, false}},
		{"raw int64 vs pvalue int diff", i64b, pcommon.NewValueInt(1), []bool{false, true, false, false, true, true}},
		{"raw float64 vs pvalue float", f64a, pcommon.NewValueDouble(1), []bool{true, false, false, true, true, false}},
		{"raw string vs pvalue string", sa, pcommon.NewValueStr("1"), []bool{true, false, false, true, true, false}},
		{"raw string vs pvalue string diff", sb, pcommon.NewValueStr("1"), []bool{false, true, false, false, true, true}},
		{"raw bool vs pvalue bool", tb, pcommon.NewValueBool(true), []bool{true, false, false, true, true, false}},
		{"raw bytes vs pvalue bytes", ba, pvBytes1, []bool{true, false, false, true, true, false}},
		{"raw map vs pvalue map same", m1, pvMap1, []bool{true, false, false, false, false, false}},
		{"raw map vs pvalue map diff", m2, pvMap1, []bool{false, true, false, false, false, false}},
		{"pcommon.Map vs pvalue map same", pm1, pvMap1, []bool{true, false, false, false, false, false}},
		{"pcommon.Map vs pvalue map diff", pm2, pvMap1, []bool{false, true, false, false, false, false}},
		{"raw slice vs pvalue slice same", sl1, pvSlice1, []bool{true, false, false, false, false, false}},
		{"pcommon.Slice vs pvalue slice same", psl1, pvSlice1, []bool{true, false, false, false, false, false}},
		{"nil vs pvalue empty", nil, pcommon.NewValueEmpty(), []bool{true, false, false, true, true, false}},
		{"nil vs pvalue int", nil, pcommon.NewValueInt(1), []bool{false, true, false, false, false, false}},

		// pcommon.Value type mismatches (invalidComparison via compareX functions)
		{"compareBool pvalue type mismatch", true, pcommon.NewValueInt(1), []bool{false, true, false, false, false, false}},
		{"compareByte pvalue type mismatch", ba, pcommon.NewValueInt(1), []bool{false, true, false, false, false, false}},
		{"compareFloat64 pvalue type mismatch", f64a, pcommon.NewValueStr("1"), []bool{false, true, false, false, false, false}},
		{"compareMap pvalue type mismatch", m1, pcommon.NewValueInt(1), []bool{false, true, false, false, false, false}},
		{"comparePMap pvalue type mismatch", pm1, pcommon.NewValueInt(1), []bool{false, true, false, false, false, false}},
		{"compareSlice pvalue type mismatch", sl1, pcommon.NewValueInt(1), []bool{false, true, false, false, false, false}},
		{"comparePSlice pvalue type mismatch", psl1, pcommon.NewValueInt(1), []bool{false, true, false, false, false, false}},
		{"uncomparable []string equal", []string{"a", "b"}, []string{"a", "b"}, []bool{true, false, false, false, false, false}},
		{"uncomparable []int64 equal", []int64{1, 2}, []int64{1, 2}, []bool{true, false, false, false, false, false}},
		{"uncomparable []float64 equal", []float64{1.5}, []float64{1.5}, []bool{true, false, false, false, false, false}},
		{"uncomparable map[string]string equal", map[string]string{"k": "v"}, map[string]string{"k": "v"}, []bool{true, false, false, false, false, false}},
		{"uncomparable []string differ", []string{"a"}, []string{"b"}, []bool{false, true, false, false, false, false}},
		{"uncomparable []string vs nil", []string{"a"}, nil, []bool{false, true, false, false, false, false}},
		{"interface field containing slice", interfaceField{[]string{"a"}}, interfaceField{[]string{"a"}}, []bool{true, false, false, false, false, false}},
		{"interface array containing map", [1]any{map[string]string{"k": "v"}}, [1]any{map[string]string{"k": "x"}}, []bool{false, true, false, false, false, false}},
		{"nil vs empty typed slice", []string(nil), []string{}, []bool{false, true, false, false, false, false}},
		{"nil typed slice vs nil literal slice", []string(nil), []any(nil), []bool{true, false, false, false, false, false}},
	}
	ops := []compareOp{eq, ne, lt, lte, gte, gt}
	comp := NewValueComparator()
	for _, tt := range tests {
		for _, op := range ops {
			t.Run(fmt.Sprintf("%s %v", tt.name, op), func(t *testing.T) {
				if got := comp.compare(tt.a, tt.b, op); got != tt.want[op] {
					t.Errorf("compare(%v, %v, %v) = %v, want %v", tt.a, tt.b, op, got, tt.want[op])
				}
				var got bool
				var funcName string
				switch op {
				case eq:
					funcName = "Equal"
					got = comp.Equal(tt.a, tt.b)
				case ne:
					funcName = "NotEqual"
					got = comp.NotEqual(tt.a, tt.b)
				case gt:
					funcName = "Greater"
					got = comp.Greater(tt.a, tt.b)
				case gte:
					funcName = "GreaterEqual"
					got = comp.GreaterEqual(tt.a, tt.b)
				case lt:
					funcName = "Less"
					got = comp.Less(tt.a, tt.b)
				case lte:
					funcName = "LessEqual"
					got = comp.LessEqual(tt.a, tt.b)
				default:
					t.Fatalf("unknown compare operator: %v", op)
				}
				if got != tt.want[op] {
					t.Errorf("%s(%v, %v) = %v, want %v, op %v", funcName, tt.a, tt.b, got, tt.want[op], op)
				}
			})
		}
	}
}

// Benchmarks -- these benchmarks compare the performance of comparisons of a variety of data types.
// It's not attempting to be exhaustive, but again, it hits most of the major types and combinations.
// The summary is that they're pretty fast; all the calls to compare are 12 ns/op or less on a 2019 intel
// mac pro laptop, and none of them have any allocations.
func BenchmarkCompareEQInt64(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(i64a, i64b, eq)
	}
}

func BenchmarkCompareEQFloat(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(f64a, f64b, eq)
	}
}

func BenchmarkCompareEQString(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(sa, sb, eq)
	}
}

func BenchmarkCompareEQPString(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(&sa, &sb, eq)
	}
}

func BenchmarkCompareEQBytes(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(ba, bb, eq)
	}
}

func BenchmarkCompareEQNil(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(nil, nil, eq)
	}
}

func BenchmarkCompareNEInt(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(i64a, i64b, ne)
	}
}

func BenchmarkCompareNEFloat(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(f64a, f64b, ne)
	}
}

func BenchmarkCompareNEString(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(sa, sb, ne)
	}
}

func BenchmarkCompareLTFloat(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(f64a, f64b, lt)
	}
}

func BenchmarkCompareLTString(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(sa, sb, lt)
	}
}

func BenchmarkCompareLTNil(b *testing.B) {
	c := NewValueComparator()
	b.ReportAllocs()

	for b.Loop() {
		c.compare(nil, nil, lt)
	}
}

func BenchmarkComparePValueInt(b *testing.B) {
	c := NewValueComparator()
	pvInt1 := pcommon.NewValueInt(1)
	pvInt2 := pcommon.NewValueInt(2)

	benchmarks := []struct {
		name string
		a    any
		b    any
		op   compareOp
	}{
		{"EQ/PValue_vs_PValue", pvInt1, pvInt2, eq},
		{"EQ/PValue_vs_Raw", pvInt1, i64b, eq},
		{"EQ/Raw_vs_PValue", i64a, pvInt2, eq},
		{"LT/PValue_vs_PValue", pvInt1, pvInt2, lt},
		{"LT/PValue_vs_Raw", pvInt1, i64b, lt},
		{"LT/Raw_vs_PValue", i64a, pvInt2, lt},
	}
	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.compare(bm.a, bm.b, bm.op)
			}
		})
	}
}

func BenchmarkComparePValueFloat(b *testing.B) {
	c := NewValueComparator()
	pvFloat1 := pcommon.NewValueDouble(1)
	pvFloat2 := pcommon.NewValueDouble(2)

	benchmarks := []struct {
		name string
		a    any
		b    any
		op   compareOp
	}{
		{"EQ/PValue_vs_PValue", pvFloat1, pvFloat2, eq},
		{"EQ/PValue_vs_Raw", pvFloat1, f64b, eq},
		{"EQ/Raw_vs_PValue", f64a, pvFloat2, eq},
		{"LT/PValue_vs_PValue", pvFloat1, pvFloat2, lt},
		{"LT/PValue_vs_Raw", pvFloat1, f64b, lt},
		{"LT/Raw_vs_PValue", f64a, pvFloat2, lt},
	}
	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.compare(bm.a, bm.b, bm.op)
			}
		})
	}
}

func BenchmarkComparePValueString(b *testing.B) {
	c := NewValueComparator()
	pvStr1 := pcommon.NewValueStr("1")
	pvStr2 := pcommon.NewValueStr("2")

	benchmarks := []struct {
		name string
		a    any
		b    any
		op   compareOp
	}{
		{"EQ/PValue_vs_PValue", pvStr1, pvStr2, eq},
		{"EQ/PValue_vs_Raw", pvStr1, sb, eq},
		{"EQ/Raw_vs_PValue", sa, pvStr2, eq},
		{"LT/PValue_vs_PValue", pvStr1, pvStr2, lt},
		{"LT/PValue_vs_Raw", pvStr1, sb, lt},
		{"LT/Raw_vs_PValue", sa, pvStr2, lt},
	}
	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.compare(bm.a, bm.b, bm.op)
			}
		})
	}
}

// this is only used for benchmarking, and is a rough equivalent of the original compare function
// before adding lt, lte, gte, and gt.
func compareEq(a, b any, op compareOp) bool {
	switch op {
	case eq:
		return a == b
	case ne:
		return a != b
	default:
		return false
	}
}

func BenchmarkCompareEQFunction(b *testing.B) {
	for b.Loop() {
		compareEq(sa, sb, eq)
	}
}

func TestCompareMixedCollections(t *testing.T) {
	stringMap := pcommon.NewValueMap()
	stringMap.Map().PutStr("k", "v")
	intSlice := pcommon.NewValueSlice()
	intSlice.Slice().AppendEmpty().SetInt(1)
	bytesValue := pcommon.NewValueBytes()
	bytesValue.Bytes().FromRaw([]byte{42})

	for _, tt := range []struct {
		name         string
		typed, other any
		equal        bool
	}{
		{"slice and literal", []string{"a", "b"}, []any{"a", "b"}, true},
		{"slice order differs", []string{"b", "a"}, []any{"a", "b"}, false},
		{"slice length differs", []string{"a"}, []any{"a", "b"}, false},
		{"slice and pdata slice", []int64{1}, intSlice.Slice(), true},
		{"slice and pdata value", []int64{1}, intSlice, true},
		{"slice element type differs", []float64{1}, intSlice, false},
		{"bytes and list", []byte{1}, []any{byte(1)}, false},
		{"bools and literal", []bool{false}, []any{false}, true},
		{"floats and literal", []float64{1}, []any{float64(1)}, true},
		{"two empty typed slices", []bool{}, []int64{}, true},
		{"different nonempty typed slices", []int64{1}, []float64{1}, false},
		{"two nil typed maps", map[string]bool(nil), map[string]float64(nil), true},
		{"empty and nil typed maps", map[string]bool{}, map[string]float64(nil), false},
		{"nil slice and empty pdata", []string(nil), pcommon.NewSlice(), false},
		{"map with bools", map[string]bool{"k": true}, map[string]any{"k": true}, true},
		{"map with integers", map[string]int64{"k": 1}, map[string]any{"k": int64(1)}, true},
		{"map with doubles", map[string]float64{"k": 1}, map[string]any{"k": float64(2)}, false},
		{"different scalar types in maps", map[string]int64{"k": 1}, map[string]float64{"k": 1}, false},
		{"nested pdata integer", []int64{1}, []any{pcommon.NewValueInt(1)}, true},
		{"nested pdata bytes", []any{[]byte{42}}, []any{bytesValue}, true},
		{"missing key holding nil", map[string]any{"a": nil}, map[string]any{"b": nil}, false},
		{"unsupported slice and literal", []uint32{1}, []any{uint32(1)}, false},
		{"unsupported map and literal", map[string]int{"k": 1}, map[string]any{"k": 1}, false},
		{"unsupported same-type slices", []uint32{1}, []uint32{1}, true},
		{"map and literal", map[string]string{"k": "v"}, map[string]any{"k": "v"}, true},
		{"map and pdata map", map[string]string{"k": "v"}, stringMap.Map(), true},
		{"map and pdata value", map[string]string{"k": "v"}, stringMap, true},
		{"map key differs", map[string]string{"other": "v"}, stringMap, false},
		{"map value differs", map[string]string{"k": "x"}, stringMap, false},
		{"nil map and empty literal", map[string]string(nil), map[string]any{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := NewValueComparator()
			for _, pair := range [][2]any{{tt.typed, tt.other}, {tt.other, tt.typed}} {
				a, b := pair[0], pair[1]
				if c.Equal(a, b) != tt.equal || c.NotEqual(a, b) == tt.equal {
					t.Errorf("equality of %T(%v) and %T(%v) should be %t", a, a, b, b, tt.equal)
				}
				if c.Less(a, b) || c.LessEqual(a, b) || c.Greater(a, b) || c.GreaterEqual(a, b) {
					t.Errorf("ordering should be unsupported for %T and %T", a, b)
				}
			}
		})
	}
}

func TestCompareNestedTypedCollections(t *testing.T) {
	// attributes["nested"] = [["a", "b"]]
	nestedSlice := pcommon.NewValueSlice()
	require.NoError(t, nestedSlice.Slice().AppendEmpty().SetEmptySlice().FromRaw([]any{"a", "b"}))
	// attributes["nested"] = {"k": ["a", "b"]}
	nestedMap := pcommon.NewValueMap()
	require.NoError(t, nestedMap.Map().PutEmptySlice("k").FromRaw([]any{"a", "b"}))

	split := []string{"a", "b"} // Split("a|b", "|")

	for _, tt := range []struct {
		name         string
		typed, other any
	}{
		// [Split("a|b", "|")] == [["a", "b"]]
		{"list literal and list literal", []any{split}, []any{[]any{"a", "b"}}},
		// [Split("a|b", "|")] == attributes["nested"]
		{"list literal and pdata slice", []any{split}, nestedSlice.Slice()},
		{"list literal and pdata value", []any{split}, nestedSlice},
		// {"k": Split("a|b", "|")} == {"k": ["a", "b"]}
		{"map literal and map literal", map[string]any{"k": split}, map[string]any{"k": []any{"a", "b"}}},
		// {"k": Split("a|b", "|")} == attributes["nested"]
		{"map literal and pdata map", map[string]any{"k": split}, nestedMap.Map()},
		{"map literal and pdata value", map[string]any{"k": split}, nestedMap},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := NewValueComparator()
			for _, pair := range [][2]any{{tt.typed, tt.other}, {tt.other, tt.typed}} {
				assert.True(t, c.Equal(pair[0], pair[1]), "Equal(%T, %T)", pair[0], pair[1])
				assert.False(t, c.NotEqual(pair[0], pair[1]), "NotEqual(%T, %T)", pair[0], pair[1])
			}
		})
	}
}

func TestCompareUnequalLengthCollections(t *testing.T) {
	// attributes["tags"] = ["a", "b"]
	tags := pcommon.NewSlice()
	require.NoError(t, tags.FromRaw([]any{"a", "b"}))
	// attributes["other"] = ["a"]
	other := pcommon.NewSlice()
	require.NoError(t, other.FromRaw([]any{"a"}))
	// body = {"k": ["a", "b"]}
	body := pcommon.NewMap()
	require.NoError(t, body.PutEmptySlice("k").FromRaw([]any{"a", "b"}))

	for _, tt := range []struct {
		name            string
		longer, shorter any
	}{
		// attributes["tags"] == ["a"]
		{"pdata slice and list literal", tags, []any{"a"}},
		// attributes["tags"] != []
		{"pdata slice and empty list literal", tags, []any{}},
		// attributes["tags"] == attributes["other"]
		{"pdata slice and pdata slice", tags, other},
		// body == {"k": ["a"]}
		{"slice nested in map", body, map[string]any{"k": []any{"a"}}},
		// Split("a|b", "|") == Split("a", "|")
		{"typed slice and typed slice", []string{"a", "b"}, []string{"a"}},
		{"two list literals", []any{"a", "b"}, []any{"a"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := NewValueComparator()
			for _, pair := range [][2]any{{tt.longer, tt.shorter}, {tt.shorter, tt.longer}} {
				assert.False(t, c.Equal(pair[0], pair[1]), "Equal(%T, %T)", pair[0], pair[1])
				assert.True(t, c.NotEqual(pair[0], pair[1]), "NotEqual(%T, %T)", pair[0], pair[1])
			}
		})
	}
}

func TestCompareSharedCollections(t *testing.T) {
	c := NewValueComparator()
	numbers := []float64{math.NaN()}
	assert.True(t, c.Equal(numbers, numbers))
	assert.False(t, c.Equal(numbers, slices.Clone(numbers)))

	// Overlapping views share a starting address but can have different lengths.
	leaf, other := []any{"a", "b"}, []any{"a", "c"}
	assert.False(t, c.Equal([]any{leaf[:1], leaf}, []any{other[:1], other}))

	// Go getters can return cyclic values even though OTTL literals are trees.
	a, b := map[string]any{}, map[string]any{}
	a["self"], b["self"] = []any{a}, []any{b}
	a["item"], b["item"] = []string{"a"}, []any{"a"}
	assert.True(t, c.Equal(a, b))
	b["item"] = []any{"b"}
	assert.True(t, c.NotEqual(b, a))
}

func BenchmarkCompareCollections(b *testing.B) {
	const size = 32
	typed, literal := make([]string, size), make([]any, size)
	rawMap := make(map[string]any, size)
	typedMap := make(map[string]string, size)
	list, m := pcommon.NewSlice(), pcommon.NewMap()
	for i := range size {
		s := strconv.Itoa(i)
		typed[i], literal[i], rawMap[s], typedMap[s] = s, s, s, s
		list.AppendEmpty().SetStr(s)
		m.PutStr(s, s)
	}
	otherList, otherMap := pcommon.NewSlice(), pcommon.NewMap()
	list.CopyTo(otherList)
	m.CopyTo(otherMap)
	different := slices.Clone(typed)
	different[len(different)-1] = "different"

	for _, tc := range []struct {
		name        string
		left, right any
		op          compareOp
	}{
		{"LiteralList", literal, slices.Clone(literal), eq},
		{"PdataList", list, otherList, eq},
		{"LiteralPdataList", literal, list, eq},
		{"TypedList", typed, slices.Clone(typed), eq},
		{"TypedLiteralList", typed, literal, eq},
		{"TypedPdataList", typed, list, eq},
		{"LiteralMap", rawMap, maps.Clone(rawMap), eq},
		{"PdataMap", m, otherMap, eq},
		{"LiteralPdataMap", rawMap, m, eq},
		{"NestedTyped", []any{typed}, []any{literal}, eq},
		{"TypedPdataMap", typedMap, m, eq},
		{"TypedPdataNotEqualLast", different, list, ne},
	} {
		b.Run(tc.name, func(b *testing.B) {
			c := NewValueComparator()
			b.ReportAllocs()
			for b.Loop() {
				c.compare(tc.left, tc.right, tc.op)
			}
		})
	}
}
