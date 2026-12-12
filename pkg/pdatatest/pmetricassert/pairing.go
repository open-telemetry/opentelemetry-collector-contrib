// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pmetricassert // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetricassert"

const (
	pairUnknown uint8 = iota
	pairNoCandidate
	pairDiffers
	pairSatisfied
)

// pairer assigns each expected item to at most one actual item, and no actual item twice.
type pairer struct {
	identifies func(e, a int) bool
	mismatch   func(e, a int) error
	state      [][]uint8
	diffs      map[[2]int]error
	actualOf   []int
	expectedOf []int
}

// pairItems returns, per expected item, the index of its actual item (or -1) and what differs between the two.
func pairItems(nExpected, nActual int, identifies func(e, a int) bool, mismatch func(e, a int) error) ([]int, []error) {
	p := &pairer{
		identifies: identifies,
		mismatch:   mismatch,
		state:      make([][]uint8, nExpected),
		diffs:      map[[2]int]error{},
		actualOf:   make([]int, nExpected),
		expectedOf: make([]int, nActual),
	}
	for e := range p.actualOf {
		p.actualOf[e] = -1
	}
	for a := range p.expectedOf {
		p.expectedOf[a] = -1
	}
	// Pairs without a mismatch are assigned first; leftover items then take any candidate.
	for _, need := range []uint8{pairSatisfied, pairDiffers} {
		for e := range nExpected {
			if p.actualOf[e] < 0 {
				p.assign(e, need, make([]bool, nActual))
			}
		}
	}
	diffs := make([]error, nExpected)
	for e, a := range p.actualOf {
		diffs[e] = p.diffs[[2]int{e, a}]
	}
	return p.actualOf, diffs
}

func (p *pairer) eval(e, a int) uint8 {
	if p.state[e] == nil {
		p.state[e] = make([]uint8, len(p.expectedOf))
	}
	if p.state[e][a] == pairUnknown {
		p.state[e][a] = pairNoCandidate
		if p.identifies(e, a) {
			p.state[e][a] = pairSatisfied
			if err := p.mismatch(e, a); err != nil {
				p.state[e][a] = pairDiffers
				p.diffs[[2]int{e, a}] = err
			}
		}
	}
	return p.state[e][a]
}

// assign pairs e with an actual item of at least the needed state, moving earlier pairs aside if that frees one.
func (p *pairer) assign(e int, need uint8, seen []bool) bool {
	for a := range p.expectedOf {
		if p.expectedOf[a] < 0 && !seen[a] && p.eval(e, a) >= need {
			p.actualOf[e], p.expectedOf[a] = a, e
			return true
		}
	}
	for a := range p.expectedOf {
		if p.expectedOf[a] < 0 || seen[a] || p.eval(e, a) < need {
			continue
		}
		seen[a] = true
		if p.assign(p.expectedOf[a], need, seen) {
			p.actualOf[e], p.expectedOf[a] = a, e
			return true
		}
	}
	return false
}
