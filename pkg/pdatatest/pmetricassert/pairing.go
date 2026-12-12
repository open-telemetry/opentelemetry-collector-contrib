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
	seen       []int
	round      int
	needMoved  uint8
}

// pairItems returns, per expected item, the index of its actual item (or -1) and what differs between the two.
func pairItems(nExpected, nActual int, identifies func(e, a int) bool, mismatch func(e, a int) error) ([]int, []error) {
	p := newPairer(nExpected, nActual, identifies, mismatch)
	p.run()
	diffs := make([]error, nExpected)
	for e, a := range p.actualOf {
		diffs[e] = p.diffs[[2]int{e, a}]
	}
	return p.actualOf, diffs
}

func newPairer(nExpected, nActual int, identifies func(e, a int) bool, mismatch func(e, a int) error) *pairer {
	p := &pairer{
		identifies: identifies,
		mismatch:   mismatch,
		state:      make([][]uint8, nExpected),
		diffs:      map[[2]int]error{},
		actualOf:   make([]int, nExpected),
		expectedOf: make([]int, nActual),
		seen:       make([]int, nActual),
	}
	for e := range p.actualOf {
		p.actualOf[e] = -1
	}
	for a := range p.expectedOf {
		p.expectedOf[a] = -1
	}
	return p
}

func (p *pairer) run() {
	// Each pass is less strict: satisfied pairs only, then a leftover item may differ, then moved pairs may too.
	for _, pass := range [][2]uint8{{pairSatisfied, pairSatisfied}, {pairDiffers, pairSatisfied}, {pairDiffers, pairDiffers}} {
		for e := range p.actualOf {
			if p.actualOf[e] < 0 {
				p.round++
				p.needMoved = pass[1]
				p.assign(e, pass[0])
			}
		}
	}
}

func (p *pairer) eval(e, a int) uint8 {
	if a < len(p.state[e]) && p.state[e][a] != pairUnknown {
		return p.state[e][a]
	}
	state := pairNoCandidate
	if p.identifies(e, a) {
		state = pairSatisfied
		if err := p.mismatch(e, a); err != nil {
			state = pairDiffers
			p.diffs[[2]int{e, a}] = err
		}
	}
	if a < len(p.state[e]) {
		p.state[e][a] = state
	}
	return state
}

// assign pairs e with an actual item of at least the needed state, moving earlier pairs aside if that frees one.
func (p *pairer) assign(e int, need uint8) bool {
	for a := range p.expectedOf {
		if p.expectedOf[a] < 0 && p.seen[a] != p.round && p.eval(e, a) >= need {
			p.actualOf[e], p.expectedOf[a] = a, e
			return true
		}
	}
	// Results are cached only from here on, so a comparison without contention stays linear in memory.
	if p.state[e] == nil {
		p.state[e] = make([]uint8, len(p.expectedOf))
	}
	for a := range p.expectedOf {
		if p.expectedOf[a] < 0 || p.seen[a] == p.round || p.eval(e, a) < need {
			continue
		}
		p.seen[a] = p.round
		if p.assign(p.expectedOf[a], p.needMoved) {
			p.actualOf[e], p.expectedOf[a] = a, e
			return true
		}
	}
	return false
}
