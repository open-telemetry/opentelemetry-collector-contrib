// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package rollingspanlatencyprocessor

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestSpanStats_HalfLifeForgetsOldSamples checks that the baseline follows a
// new latency level within a few half-lives, instead of weighting every
// sample since the key was created equally.
func TestSpanStats_HalfLifeForgetsOldSamples(t *testing.T) {
	const (
		v        = 100e6
		halfLife = time.Minute
	)
	s := &spanStats{}
	now := time.Now()
	for range 100 {
		now = now.Add(time.Second)
		s.update(v, now, halfLife)
	}
	// 600 samples at 1s intervals is 10 half-lives: the old level should
	// weigh about 2^-10 of the mean.
	for range 600 {
		now = now.Add(time.Second)
		s.update(2*v, now, halfLife)
	}
	mean, _, _ := s.snapshot()
	assert.InEpsilon(t, 2*v, mean, 0.01, "mean %.2fms", mean/1e6)
}
