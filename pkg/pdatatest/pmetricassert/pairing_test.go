// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pmetricassert

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

const pairingHeader = "version: 1\nsignal: metrics\n"

func notUnique(int) bool { return false }

func twoSeriesMetrics(values ...int64) pmetric.Metrics {
	m := pmetric.NewMetrics()
	sm := m.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
	sm.Scope().SetName("scope")
	metric := sm.Metrics().AppendEmpty()
	metric.SetName("m")
	gauge := metric.SetEmptyGauge()
	for i, b := range []string{"1", "2"} {
		dp := gauge.DataPoints().AppendEmpty()
		dp.Attributes().PutStr("a", "1")
		dp.Attributes().PutStr("b", b)
		dp.SetIntValue(values[i])
	}
	return m
}

func twoResourcesMetrics() pmetric.Metrics {
	m := pmetric.NewMetrics()
	for _, b := range []string{"1", "2"} {
		rm := m.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("a", "1")
		rm.Resource().Attributes().PutStr("b", b)
		sm := rm.ScopeMetrics().AppendEmpty()
		sm.Scope().SetName("scope-" + b)
		metric := sm.Metrics().AppendEmpty()
		metric.SetName("m")
		metric.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
	}
	return m
}

func twoScopeVersionsMetrics() pmetric.Metrics {
	m := pmetric.NewMetrics()
	rm := m.ResourceMetrics().AppendEmpty()
	for _, version := range []string{"v1", "v2"} {
		sm := rm.ScopeMetrics().AppendEmpty()
		sm.Scope().SetName("scope")
		sm.Scope().SetVersion(version)
		metric := sm.Metrics().AppendEmpty()
		metric.SetName("m")
		metric.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
	}
	return m
}

func TestAssertMetrics_EntryOrderDoesNotMatter(t *testing.T) {
	datapointsPrefix := `resources:
  - scopes:
      - name: scope
        metrics:
          - name: m
            type: gauge
            datapoints:
`
	scopeMetrics := `        metrics:
          - name: m
            type: gauge
`
	tests := map[string]struct {
		actual  pmetric.Metrics
		prefix  string
		entries [2]string
	}{
		"datapoints: loose and exact attributes": {
			actual: twoSeriesMetrics(5, 7),
			prefix: datapointsPrefix,
			entries: [2]string{
				"              - attributes/include:\n                  a: \"1\"\n",
				"              - attributes:\n                  a: \"1\"\n                  b: \"1\"\n",
			},
		},
		"datapoints: same loose attributes, different values": {
			actual: twoSeriesMetrics(5, 7),
			prefix: datapointsPrefix,
			entries: [2]string{
				"              - attributes/include:\n                  a: \"1\"\n                int_value: 7\n",
				"              - attributes/include:\n                  a: \"1\"\n                int_value: 5\n",
			},
		},
		"resources: loose and exact attributes": {
			actual: twoResourcesMetrics(),
			prefix: "resources:\n",
			entries: [2]string{
				"  - attributes/include:\n      a: \"1\"\n    scopes/include: []\n",
				"  - attributes:\n      a: \"1\"\n      b: \"1\"\n    scopes/include: []\n",
			},
		},
		"resources: same loose attributes, different scopes": {
			actual: twoResourcesMetrics(),
			prefix: "resources:\n",
			entries: [2]string{
				"  - attributes/include:\n      a: \"1\"\n    scopes:\n      - name: scope-2\n" + scopeMetrics,
				"  - attributes/include:\n      a: \"1\"\n    scopes:\n      - name: scope-1\n" + scopeMetrics,
			},
		},
		"scopes: any version and exact version": {
			actual: twoScopeVersionsMetrics(),
			prefix: "resources:\n  - scopes:\n",
			entries: [2]string{
				"      - name: scope\n        version/exists: true\n" + scopeMetrics,
				"      - name: scope\n        version: v1\n" + scopeMetrics,
			},
		},
	}

	for name, tt := range tests {
		for _, order := range [][2]int{{0, 1}, {1, 0}} {
			t.Run(name+"/"+string(rune('a'+order[0]))+string(rune('a'+order[1])), func(t *testing.T) {
				body := pairingHeader + tt.prefix + tt.entries[order[0]] + tt.entries[order[1]]
				require.NoError(t, AssertMetrics(writeAssertionYAML(t, body), tt.actual))
			})
		}
	}
}

func TestAssertMetrics_PairingReportsTheDifferenceNotAMissingItem(t *testing.T) {
	body := pairingHeader + `resources:
  - scopes:
      - name: scope
        metrics:
          - name: m
            type: gauge
            datapoints:
              - attributes/include:
                  a: "1"
                int_value: 5
              - attributes:
                  a: "1"
                  b: "1"
                int_value: 9
`
	err := AssertMetrics(writeAssertionYAML(t, body), twoSeriesMetrics(5, 5))
	require.ErrorContains(t, err, "int_value mismatch: expected 9, got 5")
	require.NotContains(t, err.Error(), "missing datapoint")
	require.NotContains(t, err.Error(), "unexpected datapoint")
}

func TestAssertMetrics_DuplicateEntriesReportTheSameInAnyOrder(t *testing.T) {
	prefix := pairingHeader + `resources:
  - scopes:
      - name: scope
        metrics:
          - name: m
            type: gauge
            datapoints/include:
`
	entry := func(value string) string {
		return "              - attributes:\n                  a: \"1\"\n                  b: \"1\"\n                int_value: " + value + "\n"
	}
	for _, values := range [][2]string{{"9", "5"}, {"5", "9"}} {
		t.Run(values[0]+" then "+values[1], func(t *testing.T) {
			body := prefix + entry(values[0]) + entry(values[1])
			err := AssertMetrics(writeAssertionYAML(t, body), twoSeriesMetrics(5, 7))
			require.ErrorContains(t, err, `missing datapoint with attributes [["a","1"],["b","1"]]`)
			require.NotContains(t, err.Error(), "int_value mismatch")
		})
	}
}

func TestAssertMetrics_OneEntryPairsWithOneItem(t *testing.T) {
	loose := "              - attributes/include:\n                  a: \"1\"\n"
	prefix := pairingHeader + `resources:
  - scopes:
      - name: scope
        metrics:
          - name: m
            type: gauge
`
	tests := map[string]struct {
		datapoints string
		wantErr    string
	}{
		"exact list, one entry for two series": {
			datapoints: "            datapoints:\n" + loose,
			wantErr:    `unexpected datapoint with attributes [["a","1"],["b","2"]]`,
		},
		"include list, three entries for two series": {
			datapoints: "            datapoints/include:\n" + loose + loose + loose,
			wantErr:    `missing datapoint with attributes [["a","1"]]`,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := AssertMetrics(writeAssertionYAML(t, prefix+tt.datapoints), twoSeriesMetrics(5, 7))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}

	t.Run("include list, two entries for two series", func(t *testing.T) {
		body := prefix + "            datapoints/include:\n" + loose + loose
		require.NoError(t, AssertMetrics(writeAssertionYAML(t, body), twoSeriesMetrics(5, 7)))
	})
}

func TestPairItems(t *testing.T) {
	differs := errors.New("differs")
	tests := map[string]struct {
		candidates [][]int
		unique     []int
		differing  map[[2]int]bool
		nActual    int
		want       []int
		wantDiffs  []bool
	}{
		"a unique item takes its item back from a loose one": {
			candidates: [][]int{{0, 1}, {0}},
			unique:     []int{1},
			nActual:    2,
			want:       []int{1, 0},
		},
		"two unique items with the same identity": {
			candidates: [][]int{{0}, {0}},
			unique:     []int{0, 1},
			nActual:    1,
			want:       []int{0, -1},
		},
		"of two unique items with the same identity, the satisfied one is paired": {
			candidates: [][]int{{0}, {0}},
			unique:     []int{0, 1},
			differing:  map[[2]int]bool{{0, 0}: true},
			nActual:    1,
			want:       []int{-1, 0},
		},
		"a unique item without a candidate": {
			candidates: [][]int{{}, {0}},
			unique:     []int{0, 1},
			nActual:    1,
			want:       []int{-1, 0},
		},
		"a unique item that differs is still paired": {
			candidates: [][]int{{0}},
			unique:     []int{0},
			differing:  map[[2]int]bool{{0, 0}: true},
			nActual:    1,
			want:       []int{0},
			wantDiffs:  []bool{true},
		},
		"each takes its only candidate": {
			candidates: [][]int{{1}, {0}},
			nActual:    2,
			want:       []int{1, 0},
		},
		"an earlier pair moves aside": {
			candidates: [][]int{{0, 1}, {0}},
			nActual:    2,
			want:       []int{1, 0},
		},
		"a chain of pairs moves aside": {
			candidates: [][]int{{0, 1}, {1, 2}, {0}},
			nActual:    3,
			want:       []int{1, 2, 0},
		},
		"no candidate leaves the item unpaired": {
			candidates: [][]int{{0}, {}},
			nActual:    1,
			want:       []int{0, -1},
		},
		"two items compete for one candidate": {
			candidates: [][]int{{0}, {0}},
			nActual:    1,
			want:       []int{0, -1},
		},
		"a pair without a mismatch is preferred": {
			candidates: [][]int{{0, 1}},
			differing:  map[[2]int]bool{{0, 0}: true},
			nActual:    2,
			want:       []int{1},
		},
		"a differing candidate is still paired": {
			candidates: [][]int{{0}},
			differing:  map[[2]int]bool{{0, 0}: true},
			nActual:    1,
			want:       []int{0},
			wantDiffs:  []bool{true},
		},
		"a satisfied pair gives way only when nothing else works": {
			candidates: [][]int{{0, 2}, {1}, {0, 1}},
			differing:  map[[2]int]bool{{0, 2}: true, {2, 0}: true, {2, 1}: true},
			nActual:    3,
			want:       []int{2, 1, 0},
			wantDiffs:  []bool{true, false, true},
		},
		"satisfied pairs are kept when a leftover item takes a differing candidate": {
			candidates: [][]int{{0, 1}, {0}},
			differing:  map[[2]int]bool{{1, 0}: true},
			nActual:    2,
			want:       []int{1, 0},
			wantDiffs:  []bool{false, true},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			identifies := func(e, a int) bool { return slices.Contains(tt.candidates[e], a) }
			mismatch := func(e, a int) error {
				if tt.differing[[2]int{e, a}] {
					return differs
				}
				return nil
			}
			unique := func(e int) bool { return slices.Contains(tt.unique, e) }
			pairs, diffs := pairItems(len(tt.candidates), tt.nActual, unique, identifies, mismatch)
			require.Equal(t, tt.want, pairs)
			for e, diff := range diffs {
				if e < len(tt.wantDiffs) && tt.wantDiffs[e] {
					require.ErrorIs(t, diff, differs, "expected item %d", e)
				} else {
					require.NoError(t, diff, "expected item %d", e)
				}
			}
		})
	}
}

func TestPairItems_KeepsSatisfiedPairsInAnyOrder(t *testing.T) {
	differs := errors.New("differs")
	tests := map[string]struct {
		candidates      [][]int
		satisfied       map[[2]int]bool
		wantDifferences int
	}{
		"a satisfied pair moves to another satisfying item": {
			candidates:      [][]int{{0, 2}, {1, 2}, {0, 1}},
			satisfied:       map[[2]int]bool{{0, 0}: true, {1, 1}: true, {1, 2}: true},
			wantDifferences: 1,
		},
		"a differing pair moves instead of a satisfied one": {
			candidates:      [][]int{{0, 1}, {1, 2}, {0, 1}},
			satisfied:       map[[2]int]bool{{0, 0}: true},
			wantDifferences: 2,
		},
		"two satisfied candidates for the same item": {
			candidates:      [][]int{{1, 2}, {1, 2}, {0, 2}},
			satisfied:       map[[2]int]bool{{1, 2}: true, {2, 2}: true},
			wantDifferences: 2,
		},
	}

	for name, tt := range tests {
		for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
			t.Run(fmt.Sprintf("%s/%v", name, order), func(t *testing.T) {
				pairs, diffs := pairItems(3, 3, notUnique,
					func(e, a int) bool { return slices.Contains(tt.candidates[order[e]], a) },
					func(e, a int) error {
						if tt.satisfied[[2]int{order[e], a}] {
							return nil
						}
						return differs
					})

				differences := 0
				for _, diff := range diffs {
					if diff != nil {
						differences++
					}
				}
				require.NotContains(t, pairs, -1)
				require.Equal(t, tt.wantDifferences, differences)
			})
		}
	}
}

func TestPairer_StaysLinearWithoutContention(t *testing.T) {
	const n = 100
	differs := errors.New("differs")
	tests := map[string]struct {
		unique         func(e int) bool
		identifies     func(e, a int) bool
		mismatch       func(e, a int) error
		wantActual     func(e int) int
		wantDiffering  bool
		wantCompared   int
		wantIdentified int
	}{
		"aligned": {
			unique:       notUnique,
			identifies:   func(e, a int) bool { return e == a },
			mismatch:     func(int, int) error { return nil },
			wantActual:   func(e int) int { return e },
			wantCompared: n,
		},
		"shared identity, values in reverse order": {
			unique:     notUnique,
			identifies: func(int, int) bool { return true },
			mismatch: func(e, a int) error {
				if a == n-1-e {
					return nil
				}
				return differs
			},
			wantActual:   func(e int) int { return n - 1 - e },
			wantCompared: n * (n + 1) / 2,
		},
		"unique identity, every value differs": {
			unique:         func(int) bool { return true },
			identifies:     func(e, a int) bool { return e == a },
			mismatch:       func(int, int) error { return differs },
			wantActual:     func(e int) int { return e },
			wantDiffering:  true,
			wantCompared:   n,
			wantIdentified: n,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			compared := 0
			mismatch := func(e, a int) error {
				compared++
				return tt.mismatch(e, a)
			}
			identified := 0
			identifies := func(e, a int) bool {
				identified++
				return tt.identifies(e, a)
			}
			p := newPairer(n, n, tt.unique, identifies, mismatch)
			p.run()
			for e := range n {
				require.Equal(t, tt.wantActual(e), p.actualOf[e], "expected item %d", e)
				require.Nil(t, p.state[e], "expected item %d", e)
			}

			compared, identified = 0, 0
			pairs, diffs := pairItems(n, n, tt.unique, identifies, mismatch)
			require.Equal(t, tt.wantCompared, compared)
			if tt.wantIdentified > 0 {
				require.Equal(t, tt.wantIdentified, identified)
			}
			for e := range n {
				require.Equal(t, tt.wantActual(e), pairs[e])
				if tt.wantDiffering {
					require.ErrorIs(t, diffs[e], differs)
				} else {
					require.NoError(t, diffs[e])
				}
			}
		})
	}
}

// bestPairing tries every pairing and returns the most items that can be paired and, for that many, the fewest differing pairs.
func bestPairing(states [][]uint8, nActual int) (paired, differing int) {
	used := make([]bool, nActual)
	paired = -1
	var try func(e, pairedSoFar, differingSoFar int)
	try = func(e, pairedSoFar, differingSoFar int) {
		if e == len(states) {
			if pairedSoFar > paired || (pairedSoFar == paired && differingSoFar < differing) {
				paired, differing = pairedSoFar, differingSoFar
			}
			return
		}
		try(e+1, pairedSoFar, differingSoFar)
		for a := range nActual {
			if used[a] || states[e][a] == pairNoCandidate {
				continue
			}
			used[a] = true
			try(e+1, pairedSoFar+1, differingSoFar+cost(states[e][a]))
			used[a] = false
		}
	}
	try(0, 0, 0)
	return paired, differing
}

func TestPairItems_MatchesExhaustiveSearchInAnyOrder(t *testing.T) {
	differs := errors.New("differs")
	rng := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		nExpected, nActual := 1+rng.IntN(4), 1+rng.IntN(4)
		states := make([][]uint8, nExpected)
		unique := make([]bool, nExpected)
		for e := range states {
			states[e] = make([]uint8, nActual)
			unique[e] = rng.IntN(3) == 0
			for a := range states[e] {
				states[e][a] = pairNoCandidate
				if !unique[e] && rng.IntN(2) == 0 {
					states[e][a] = pairDiffers + uint8(rng.IntN(2))
				}
			}
			if unique[e] && rng.IntN(5) > 0 {
				states[e][rng.IntN(nActual)] = pairDiffers + uint8(rng.IntN(2))
			}
		}
		wantPaired, wantDiffering := bestPairing(states, nActual)

		order := rng.Perm(nExpected)
		pairs, diffs := pairItems(nExpected, nActual,
			func(e int) bool { return unique[order[e]] },
			func(e, a int) bool { return states[order[e]][a] != pairNoCandidate },
			func(e, a int) error {
				if states[order[e]][a] == pairDiffers {
					return differs
				}
				return nil
			})

		paired, differing := 0, 0
		taken := map[int]bool{}
		for e, a := range pairs {
			if a >= 0 {
				require.False(t, taken[a], "actual item %d is paired twice: %v", a, states)
				require.NotEqual(t, pairNoCandidate, states[order[e]][a], "%v", states)
				taken[a] = true
				paired++
			}
			if diffs[e] != nil {
				differing++
			}
		}
		require.Equal(t, wantPaired, paired, "states %v in order %v", states, order)
		require.Equal(t, wantDiffering, differing, "states %v in order %v", states, order)
	}
}
