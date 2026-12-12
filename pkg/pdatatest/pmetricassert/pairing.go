// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pmetricassert // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetricassert"

// anyActual marks an expected item that several actual items could satisfy.
const anyActual = -2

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
	actualOf   []int
	expectedOf []int
	pairState  []uint8
	// The one actual item an expected item can pair with, -1 for none, or anyActual.
	only []int
	// The last candidate evaluated per expected item, so a pair is usually compared once.
	lastActual []int
	lastState  []uint8
	lastDiff   []error
	// Rows exist only for items that had to move another pair aside.
	state     [][]uint8
	seen      []int
	round     int
	downgrade bool
}

// pairItems returns, per expected item, the index of its actual item (or -1) and what differs between the two.
func pairItems(nExpected, nActual int, unique func(e int) bool, identifies func(e, a int) bool, mismatch func(e, a int) error) ([]int, []error) {
	p := newPairer(nExpected, nActual, unique, identifies, mismatch)
	p.run()
	diffs := make([]error, nExpected)
	for e, a := range p.actualOf {
		switch {
		case a < 0 || p.pairState[e] == pairSatisfied:
		case p.lastActual[e] == a:
			diffs[e] = p.lastDiff[e]
		default:
			diffs[e] = mismatch(e, a)
		}
	}
	return p.actualOf, diffs
}

func newPairer(nExpected, nActual int, unique func(e int) bool, identifies func(e, a int) bool, mismatch func(e, a int) error) *pairer {
	p := &pairer{
		identifies: identifies,
		mismatch:   mismatch,
		actualOf:   make([]int, nExpected),
		expectedOf: make([]int, nActual),
		pairState:  make([]uint8, nExpected),
		only:       make([]int, nExpected),
		lastActual: make([]int, nExpected),
		lastState:  make([]uint8, nExpected),
		lastDiff:   make([]error, nExpected),
		state:      make([][]uint8, nExpected),
		seen:       make([]int, nActual),
	}
	for e := range p.actualOf {
		p.actualOf[e], p.lastActual[e] = -1, -1
	}
	for a := range p.expectedOf {
		p.expectedOf[a] = -1
	}
	// An item with a unique identity is located once, so it never searches for alternatives.
	claimed := make([]bool, nActual)
	for e := range p.only {
		p.only[e] = anyActual
		if !unique(e) {
			continue
		}
		p.only[e] = -1
		// Unclaimed items are tried first; a claimed one means two expected items share an identity.
		for _, taken := range []bool{false, true} {
			for a := 0; a < nActual && p.only[e] < 0; a++ {
				if claimed[a] == taken && identifies(e, a) {
					p.only[e], claimed[a] = a, true
				}
			}
		}
	}
	return p
}

func (p *pairer) run() {
	// Each pass is less strict: satisfied pairs only, then a leftover item may differ, then moved pairs may get worse.
	for _, pass := range []struct {
		need      uint8
		downgrade bool
	}{{pairSatisfied, false}, {pairDiffers, false}, {pairDiffers, true}} {
		p.downgrade = pass.downgrade
		for e := range p.actualOf {
			if p.actualOf[e] < 0 {
				p.round++
				p.assign(e, pass.need)
			}
		}
	}
}

func (p *pairer) eval(e, a int) uint8 {
	if a < len(p.state[e]) && p.state[e][a] != pairUnknown {
		return p.state[e][a]
	}
	state := pairNoCandidate
	switch {
	case p.lastActual[e] == a:
		state = p.lastState[e]
	case p.only[e] == a || (p.only[e] == anyActual && p.identifies(e, a)):
		state = pairSatisfied
		diff := p.mismatch(e, a)
		if diff != nil {
			state = pairDiffers
		}
		p.lastActual[e], p.lastState[e], p.lastDiff[e] = a, state, diff
	}
	if a < len(p.state[e]) {
		p.state[e][a] = state
	}
	return state
}

func (p *pairer) pair(e, a int, state uint8) {
	p.actualOf[e], p.expectedOf[a], p.pairState[e] = a, e, state
}

// assign pairs e with an actual item of at least the needed state, moving earlier pairs aside if that frees one.
func (p *pairer) assign(e int, need uint8) bool {
	first, end := 0, len(p.expectedOf)
	if p.only[e] != anyActual {
		first, end = max(p.only[e], 0), p.only[e]+1
	}
	for a := first; a < end; a++ {
		if p.expectedOf[a] >= 0 || p.seen[a] == p.round {
			continue
		}
		if state := p.eval(e, a); state >= need {
			p.pair(e, a, state)
			return true
		}
	}
	for a := first; a < end; a++ {
		if p.expectedOf[a] < 0 || p.seen[a] == p.round {
			continue
		}
		state := p.eval(e, a)
		if state < need {
			continue
		}
		if p.state[e] == nil {
			p.state[e] = make([]uint8, len(p.expectedOf))
			p.state[e][a] = state
		}
		p.seen[a] = p.round
		// A moved pair must stay as good as it was, until the last pass.
		owner := p.expectedOf[a]
		needOwner := p.pairState[owner]
		if p.downgrade {
			needOwner = pairDiffers
		}
		if p.assign(owner, needOwner) {
			p.pair(e, a, state)
			return true
		}
	}
	return false
}
