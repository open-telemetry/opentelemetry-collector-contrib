// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pmetricassert // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetricassert"

import "math"

// anyActual marks an expected item that several actual items could satisfy.
const anyActual = -2

const (
	pairUnknown uint8 = iota
	pairNoCandidate
	pairDiffers
	pairSatisfied
)

type candidate struct {
	actual int
	state  uint8
}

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
	state [][]uint8
	seen  []int
	round int
	// Filled only for items that take part in placing a leftover item.
	candidates [][]candidate
	placed     []bool
	// Working space for place, reused so that many leftover items stay linear in memory.
	dist, from, via []int
	queue, reached  []int
	queued          []bool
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
		candidates: make([][]candidate, nExpected),
		placed:     make([]bool, nExpected),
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
	// Satisfied pairs first: when every item gets one, nothing else is evaluated.
	for e := range p.actualOf {
		p.round++
		p.placed[e] = p.assign(e)
	}
	for e := range p.actualOf {
		if !p.placed[e] {
			p.place(e)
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

func (p *pairer) span(e int) (first, end int) {
	if p.only[e] == anyActual {
		return 0, len(p.expectedOf)
	}
	return max(p.only[e], 0), p.only[e] + 1
}

// assign pairs e with an actual item that satisfies it, moving earlier satisfied pairs aside if that frees one.
func (p *pairer) assign(e int) bool {
	first, end := p.span(e)
	for a := first; a < end; a++ {
		if p.expectedOf[a] < 0 && p.seen[a] != p.round && p.eval(e, a) == pairSatisfied {
			p.pair(e, a, pairSatisfied)
			return true
		}
	}
	for a := first; a < end; a++ {
		if p.expectedOf[a] < 0 || p.seen[a] == p.round || p.eval(e, a) != pairSatisfied {
			continue
		}
		if p.state[e] == nil {
			p.state[e] = make([]uint8, len(p.expectedOf))
			p.state[e][a] = pairSatisfied
		}
		p.seen[a] = p.round
		if p.assign(p.expectedOf[a]) {
			p.pair(e, a, pairSatisfied)
			return true
		}
	}
	return false
}

func (p *pairer) candidatesOf(e int) []candidate {
	if p.candidates[e] == nil {
		p.candidates[e] = []candidate{}
		first, end := p.span(e)
		for a := first; a < end; a++ {
			if state := p.eval(e, a); state != pairNoCandidate {
				p.candidates[e] = append(p.candidates[e], candidate{a, state})
			}
		}
	}
	return p.candidates[e]
}

func cost(state uint8) int {
	if state == pairSatisfied {
		return 0
	}
	return 1
}

// place gives a leftover item the cheapest chain of moves: a differing pair costs 1, an unpaired item more than all pairs together.
func (p *pairer) place(start int) {
	n := len(p.actualOf)
	unpairedCost := n + 1
	if p.dist == nil {
		p.dist, p.from, p.via, p.queued = make([]int, n), make([]int, n), make([]int, n), make([]bool, n)
		for e := range p.dist {
			p.dist[e] = math.MaxInt
		}
	}

	p.dist[start] = 0
	p.queue, p.reached = append(p.queue[:0], start), append(p.reached[:0], start)
	bestCost, endItem, endActual := math.MaxInt, -1, -1
	for head := 0; head < len(p.queue); head++ {
		e := p.queue[head]
		p.queued[e] = false
		reach := func(next, d, column int) {
			if d >= p.dist[next] {
				return
			}
			if p.dist[next] == math.MaxInt {
				p.reached = append(p.reached, next)
			}
			p.dist[next], p.from[next], p.via[next] = d, e, column
			if !p.queued[next] {
				p.queue, p.queued[next] = append(p.queue, next), true
			}
		}
		if p.dist[e]+unpairedCost < bestCost {
			bestCost, endItem, endActual = p.dist[e]+unpairedCost, e, -1
		}
		for _, c := range p.candidatesOf(e) {
			owner := p.expectedOf[c.actual]
			switch {
			case owner < 0:
				if p.dist[e]+cost(c.state) < bestCost {
					bestCost, endItem, endActual = p.dist[e]+cost(c.state), e, c.actual
				}
			case owner != e:
				reach(owner, p.dist[e]+cost(c.state)-cost(p.pairState[owner]), c.actual)
			}
		}
	}

	e, a := endItem, endActual
	for {
		previous, column := p.from[e], p.via[e]
		if a < 0 {
			p.actualOf[e] = -1
		} else {
			state := pairDiffers
			for _, c := range p.candidatesOf(e) {
				if c.actual == a {
					state = c.state
				}
			}
			p.pair(e, a, state)
		}
		if e == start {
			break
		}
		e, a = previous, column
	}
	p.placed[start] = true
	for _, item := range p.reached {
		p.dist[item] = math.MaxInt
	}
}
