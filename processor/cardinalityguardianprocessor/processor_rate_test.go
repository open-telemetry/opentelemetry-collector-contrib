// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cardinalityguardianprocessor

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/processor/processortest"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// TestTracker_ConstantRateDetected is the regression test for #50403: a
// constant number of new values per epoch must be enforced in every epoch,
// not only the first. With 64 new values against a limit of 50, exactly the
// 51st onward are over the limit in each epoch.
func TestTracker_ConstantRateDetected(t *testing.T) {
	const newPerEpoch, limit = 64, 50
	tracker := newTracker(time.Time{})

	for epoch := range 4 {
		dropped := 0
		for v := range newPerEpoch {
			if tracker.insert(rotationBenchmarkHash(epoch, v), limit, time.Now) {
				dropped++
			}
		}
		require.Equal(t, newPerEpoch-limit, dropped,
			"epoch %d: 64 new values at limit 50 must drop exactly the 14 past the limit", epoch)
		require.False(t, tracker.rotate())
	}
}

// TestTracker_StableSetNotEnforced: a large but unchanging value set has zero
// growth after its first epoch and is never enforced, however small the limit.
func TestTracker_StableSetNotEnforced(t *testing.T) {
	const stableValues, limit = 1000, 10
	tracker := newTracker(time.Time{})

	for epoch := range 4 {
		dropped := 0
		for v := range stableValues {
			if tracker.insert(rotationBenchmarkHash(0, v), limit, time.Now) {
				dropped++
			}
		}
		if epoch > 0 {
			require.Zero(t, dropped, "epoch %d: a stable set must not be enforced", epoch)
			require.InDelta(t, stableValues, tracker.cachedPrevEpoch, 2)
		}
		require.False(t, tracker.rotate())
	}
}

// TestCardinalityProcessor_ConstantRateEnforced reproduces the #50403 field
// report: a steady emitter of new values was enforced in epoch 1 and never
// again. It must be enforced in every epoch. (Epoch 1 enforcing is #50406.)
func TestCardinalityProcessor_ConstantRateEnforced(t *testing.T) {
	cfg := &Config{
		MaxCardinalityDeltaPerEpoch: 10,
		EpochDurationSeconds:        300, // rotation is driven manually below
	}
	set := processortest.NewNopSettings(component.MustNewType("cardinality_guardian"))
	proc, err := newCardinalityProcessor(t.Context(), cfg, set, consumertest.NewNop())
	require.NoError(t, err)
	p := proc.(*cardinalityProcessor)

	const newPerEpoch = 60
	droppedByEpoch := make([]int, 4)
	for epoch := range 4 {
		for i := range newPerEpoch {
			if p.shouldDrop("api.request", "session_id", pcommon.NewValueStr(fmt.Sprintf("e%d-%d", epoch, i))) {
				droppedByEpoch[epoch]++
			}
		}
		p.rotate()
	}

	// Epoch 0 is not asserted: its baseline is zero, which is #50406's
	// territory. Epochs 1-3 are the regression for #50403.
	for epoch := 1; epoch < 4; epoch++ {
		assert.InDelta(t, newPerEpoch-cfg.MaxCardinalityDeltaPerEpoch, droppedByEpoch[epoch], 3,
			"epoch %d: constant-rate growth must be enforced every epoch (dropped %v)", epoch, droppedByEpoch)
	}
}

// TestRefreshBackoff pins the backoff ladder.
func TestRefreshBackoff(t *testing.T) {
	for _, test := range []struct{ limit, want uint64 }{
		// Below 16 the backoff is 1: nothing passes unchecked.
		{limit: 0, want: 1},
		{limit: 1, want: 1},
		{limit: 15, want: 1},
		{limit: 16, want: 2},
		{limit: 100, want: 12},
		{limit: 511, want: 63},
		{limit: 512, want: maxRefreshBackoff},
		{limit: 10000, want: maxRefreshBackoff},
	} {
		require.Equal(t, test.want, refreshBackoff(test.limit), "limit %d", test.limit)
	}
}

// TestTracker_OvershootBoundedByBackoff checks how many new values
// pass before enforcement: at least the allowance, at most
// allowance+refreshBackoff(limit)-1. The worst cases reach it.
func TestTracker_OvershootBoundedByBackoff(t *testing.T) {
	for _, limit := range []uint64{1, 10, 100, 1000} {
		for _, interleaveRepeats := range []bool{false, true} {
			name := fmt.Sprintf("limit_%d_repeats_%t", limit, interleaveRepeats)
			t.Run(name, func(t *testing.T) {
				tracker := newTracker(time.Time{})
				tracker.rotate() // the next insert takes a zero baseline

				passed := 0
				for v := range int(limit) * 4 {
					if interleaveRepeats {
						// Advances sinceRefresh without growing the window.
						tracker.insert(rotationBenchmarkHash(0, 0), limit, time.Now)
					}
					if !tracker.insert(rotationBenchmarkHash(1, v), limit, time.Now) {
						passed++
					}
				}

				// The repeated value is new once, so it uses one.
				allowance := limit
				if interleaveRepeats {
					allowance--
				}
				require.GreaterOrEqual(t, uint64(passed), allowance,
					"only %d new values passed; the first %d must never be enforced", passed, allowance)
				bound := allowance + refreshBackoff(limit) - 1
				require.LessOrEqual(t, uint64(passed), bound,
					"%d new values passed unenforced, bound is allowance+backoff-1 = %d", passed, bound)
				if refreshBackoff(limit) == 1 {
					require.Equal(t, allowance, uint64(passed),
						"a backoff of 1 leaves no unchecked window, so the count is exact")
				}
			})
		}
	}

	// Literal values, so a wrong backoff fails the test.
	for _, test := range []struct{ limit, want uint64 }{
		{limit: 10, want: 10},
		{limit: 100, want: 111},
		{limit: 1000, want: 1063},
	} {
		limit := test.limit
		t.Run(fmt.Sprintf("worst_case_limit_%d", limit), func(t *testing.T) {
			tracker := newTracker(time.Time{})
			tracker.rotate() // the next insert takes a zero baseline

			passed := uint64(0)
			for v := range limit {
				require.False(t, tracker.insert(rotationBenchmarkHash(1, int(v)), limit, time.Now),
					"the first %d new values are the allowance and must pass", limit)
				passed++
			}

			// A repeat forces a refresh at exactly the limit.
			require.False(t, tracker.insert(rotationBenchmarkHash(1, 0), limit, time.Now),
				"a repeat is not growth and must never be enforced")
			require.Equal(t, limit, tracker.delta(),
				"the construction must land growth exactly on the limit, or this is not the worst case")

			for v := limit; !tracker.insert(rotationBenchmarkHash(1, int(v)), limit, time.Now); v++ {
				passed++
				require.Less(t, passed, limit*2, "enforcement never began")
			}

			require.Equal(t, test.want, passed,
				"the backoff window here is entirely unchecked, so this is the bound exactly")
		})
	}
}

// TestTracker_RepeatsThenGrowthEnforced is the #52339 review case:
// re-sent values, a duplicate, then new values, every epoch.
func TestTracker_RepeatsThenGrowthEnforced(t *testing.T) {
	const limit, baseValues, newPerEpoch = 10, 10, 60
	// 64 repeats rules out exempting only the first 64 inserts.
	for _, repeats := range []int{baseValues, 64} {
		t.Run(fmt.Sprintf("repeats_%d", repeats), func(t *testing.T) {
			tracker := newTracker(time.Time{})
			for v := range baseValues {
				tracker.insert(rotationBenchmarkHash(0, v), limit, time.Now)
			}
			require.False(t, tracker.rotate())

			for epoch := 1; epoch <= 3; epoch++ {
				dropped := 0
				for i := range repeats {
					tracker.insert(rotationBenchmarkHash(epoch-1, i%baseValues), limit, time.Now)
				}
				tracker.insert(rotationBenchmarkHash(epoch-1, 0), limit, time.Now) // duplicate
				for v := range newPerEpoch {
					if tracker.insert(rotationBenchmarkHash(epoch, v), limit, time.Now) {
						dropped++
					}
				}

				// At limit 10 the backoff is 1, so exactly limit values pass.
				require.Equal(t, newPerEpoch-limit, dropped,
					"epoch %d: %d new values against limit %d must drop exactly %d",
					epoch, newPerEpoch, limit, newPerEpoch-limit)
				require.False(t, tracker.rotate())
			}
		})
	}
}

// TestCardinalityProcessor_RepeatsThenGrowthEnforced is the same case
// through shouldDrop.
func TestCardinalityProcessor_RepeatsThenGrowthEnforced(t *testing.T) {
	cfg := &Config{
		MaxCardinalityDeltaPerEpoch: 10,
		EpochDurationSeconds:        300, // rotation is driven manually below
	}
	set := processortest.NewNopSettings(component.MustNewType("cardinality_guardian"))
	proc, err := newCardinalityProcessor(t.Context(), cfg, set, consumertest.NewNop())
	require.NoError(t, err)
	p := proc.(*cardinalityProcessor)

	const baseValues, newPerEpoch = 10, 60
	send := func(epoch, i int) bool {
		return p.shouldDrop("api.request", "session_id",
			pcommon.NewValueStr(fmt.Sprintf("e%d-%d", epoch, i)))
	}
	for i := range baseValues {
		send(0, i)
	}
	p.rotate()

	for epoch := 1; epoch <= 3; epoch++ {
		dropped := 0
		for i := range baseValues {
			send(epoch-1, i)
		}
		send(epoch-1, 0) // duplicate
		for i := range newPerEpoch {
			if send(epoch, i) {
				dropped++
			}
		}
		// The backoff is 1 at limit 10, so exactly 10 pass per epoch.
		assert.Equal(t, newPerEpoch-cfg.MaxCardinalityDeltaPerEpoch, dropped,
			"epoch %d: a steady %d new values per epoch must be enforced", epoch, newPerEpoch)
		p.rotate()
	}
}

// TestTracker_WarmupExpiresByTime verifies that a tracker collects values
// without enforcing during warmup, snapshots the baseline once warmup_seconds
// elapses, stops calling now() in steady state, and enforces subsequent growth.
func TestTracker_WarmupExpiresByTime(t *testing.T) {
	const stableValues, limit, extraValues = 500, 10, 25

	var clockMu sync.Mutex
	current := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	var nowCalls atomic.Int64
	now := func() time.Time {
		nowCalls.Add(1)
		clockMu.Lock()
		defer clockMu.Unlock()
		return current
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		current = current.Add(d)
		clockMu.Unlock()
	}

	tr := newTracker(current.Add(30 * time.Second))

	// During warmup (0s..29s), a large stable set must never be enforced.
	for v := range stableValues {
		if v == stableValues/2 {
			advance(29 * time.Second)
		}
		require.False(t, tr.insert(rotationBenchmarkHash(0, v), limit, now),
			"value %d must not be enforced during warmup", v)
	}
	require.True(t, tr.warming)

	// Warmup expires at 30s: first insert snapshots baseline and clears warming.
	advance(1 * time.Second)
	for v := range stableValues {
		require.False(t, tr.insert(rotationBenchmarkHash(0, v), limit, now),
			"stable value %d must not be enforced after warmup expires", v)
	}
	require.False(t, tr.warming)
	require.InDelta(t, stableValues, tr.cachedPrevEpoch, 5)

	// Steady-state inserts must never call now().
	callsAfterWarmup := nowCalls.Load()
	dropped := 0
	for v := range extraValues {
		if tr.insert(rotationBenchmarkHash(1, v), limit, now) {
			dropped++
		}
	}
	assert.Equal(t, callsAfterWarmup, nowCalls.Load(),
		"steady-state inserts must not call now() once warmed")
	assert.InDelta(t, extraValues-limit, dropped, 3,
		"post-warmup growth beyond limit must be enforced")
}

// TestTracker_WarmupExpiresByFirstRotate verifies that a tracker becomes warmed
// when its first rotate() occurs before warmup_seconds elapses.
func TestTracker_WarmupExpiresByFirstRotate(t *testing.T) {
	const stableValues, limit, extraValues = 500, 10, 25

	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return start.Add(10 * time.Second) }

	tr := newTracker(start.Add(30 * time.Second))
	for v := range stableValues {
		require.False(t, tr.insert(rotationBenchmarkHash(0, v), limit, now))
	}
	require.True(t, tr.warming)

	// First rotation happens at 10s (< 30s warmup) and completes warmup.
	require.False(t, tr.rotate())
	require.False(t, tr.warming)
	require.True(t, tr.needBaseline)

	// Repeats of warmup values are allowed against the snapshotted baseline.
	for v := range stableValues {
		require.False(t, tr.insert(rotationBenchmarkHash(0, v), limit, now),
			"stable value %d must not be enforced after rotate warms tracker", v)
	}
	require.InDelta(t, stableValues, tr.cachedPrevEpoch, 5)

	// Growth past limit is enforced even though clock is still < warmupUntil.
	dropped := 0
	for v := range extraValues {
		if tr.insert(rotationBenchmarkHash(1, v), limit, now) {
			dropped++
		}
	}
	assert.InDelta(t, extraValues-limit, dropped, 3,
		"growth after rotate-completed warmup must be enforced")
}

// TestCardinalityProcessor_WarmupZeroEnforcesImmediately verifies that
// warmup_seconds: 0 restores enforce-immediately behavior and never calls now().
func TestCardinalityProcessor_WarmupZeroEnforcesImmediately(t *testing.T) {
	cfg := &Config{
		MaxCardinalityDeltaPerEpoch: 10,
		EpochDurationSeconds:        300,
		WarmupSeconds:               0,
	}
	set := processortest.NewNopSettings(component.MustNewType("cardinality_guardian"))
	proc, err := newCardinalityProcessor(t.Context(), cfg, set, consumertest.NewNop())
	require.NoError(t, err)
	p := proc.(*cardinalityProcessor)

	var nowCalls atomic.Int64
	p.now = func() time.Time {
		nowCalls.Add(1)
		return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	}

	const total = 60
	dropped := 0
	for i := range total {
		if p.shouldDrop("api.request", "session_id", pcommon.NewValueStr(fmt.Sprintf("v-%d", i))) {
			dropped++
		}
	}
	assert.Equal(t, total-cfg.MaxCardinalityDeltaPerEpoch, dropped)
	assert.Zero(t, nowCalls.Load(), "warmup_seconds=0 must never invoke now()")
}

// TestCardinalityProcessor_WarmupAfterStaleEviction verifies that when a
// tracker is evicted after staleSweepEpochs idle epochs and later returns with
// its stable high-cardinality set, it warms up again instead of falsely enforcing.
func TestCardinalityProcessor_WarmupAfterStaleEviction(t *testing.T) {
	cfg := &Config{
		MaxCardinalityDeltaPerEpoch: 10,
		EpochDurationSeconds:        300,
		WarmupSeconds:               30,
	}
	set := processortest.NewNopSettings(component.MustNewType("cardinality_guardian"))
	proc, err := newCardinalityProcessor(t.Context(), cfg, set, consumertest.NewNop())
	require.NoError(t, err)
	p := proc.(*cardinalityProcessor)

	current := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return current }

	const stableValues = 200
	sendStable := func() int {
		dropped := 0
		for i := range stableValues {
			if p.shouldDrop("api.request", "tenant_id", pcommon.NewValueStr(fmt.Sprintf("tenant-%d", i))) {
				dropped++
			}
		}
		return dropped
	}

	// Initial warmup and steady state.
	assert.Zero(t, sendStable(), "initial warmup must not enforce stable set")
	current = current.Add(30 * time.Second)
	assert.Zero(t, sendStable(), "post-warmup stable set must not be enforced")

	// Go idle across staleSweepEpochs + 1 rotations to evict the tracker.
	for range staleSweepEpochs + 1 {
		p.rotate()
	}
	require.Equal(t, int64(0), p.trackerCount.Load(), "tracker must be evicted after idle epochs")

	// Returning stable label creates a fresh tracker that warms up without false drops.
	current = current.Add(10 * time.Minute)
	assert.Zero(t, sendStable(), "re-created tracker after eviction must warm up without enforcing")
	require.Equal(t, int64(1), p.trackerCount.Load())

	// After warmup expires, repeats stay allowed and new growth is enforced.
	current = current.Add(30 * time.Second)
	assert.Zero(t, sendStable(), "stable values after second warmup must not be enforced")

	const extra = 25
	dropped := 0
	for i := range extra {
		if p.shouldDrop("api.request", "tenant_id", pcommon.NewValueStr(fmt.Sprintf("new-%d", i))) {
			dropped++
		}
	}
	assert.InDelta(t, extra-cfg.MaxCardinalityDeltaPerEpoch, dropped, 3)
}

// TestCardinalityProcessor_WarmupExcludedFromTopOffenders verifies that a
// warming tracker does not report its initial baseline as a top offender, while
// post-warmup growth is reported normally.
func TestCardinalityProcessor_WarmupExcludedFromTopOffenders(t *testing.T) {
	cfg := &Config{
		MaxCardinalityDeltaPerEpoch: 1000,
		EpochDurationSeconds:        300,
		TopOffendersCount:           5,
		WarmupSeconds:               30,
	}

	reader := sdkmetric.NewManualReader()
	sdkProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer func() {
		require.NoError(t, sdkProvider.Shutdown(t.Context()))
	}()

	set := processortest.NewNopSettings(component.MustNewType("cardinality_guardian"))
	set.MeterProvider = sdkProvider

	proc, err := newCardinalityProcessor(t.Context(), cfg, set, consumertest.NewNop())
	require.NoError(t, err)
	p := proc.(*cardinalityProcessor)

	current := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return current }

	// Populate 100 values during warmup, then rotate before warmup_seconds elapses.
	for i := range 100 {
		p.shouldDrop("warmup.metric", "label", pcommon.NewValueStr(fmt.Sprintf("base-%d", i)))
	}
	current = current.Add(10 * time.Second)
	p.rotate()

	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	for _, sm := range collected.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == "otelcol_processor_cardinality_top.offenders" {
				gaugeData, ok := m.Data.(metricdata.Gauge[int64])
				require.True(t, ok)
				assert.Empty(t, gaugeData.DataPoints,
					"warming tracker must not be reported as a top offender")
			}
		}
	}

	// Now warmed via first rotate: add 20 new values and rotate again.
	for i := range 20 {
		p.shouldDrop("warmup.metric", "label", pcommon.NewValueStr(fmt.Sprintf("new-%d", i)))
	}
	p.rotate()

	collected = metricdata.ResourceMetrics{}
	require.NoError(t, reader.Collect(t.Context(), &collected))
	topMetric := findMetricByName(t, collected, "otelcol_processor_cardinality_top.offenders")
	gaugeData, ok := topMetric.Data.(metricdata.Gauge[int64])
	require.True(t, ok)
	require.Len(t, gaugeData.DataPoints, 1)
	assert.InDelta(t, int64(20), gaugeData.DataPoints[0].Value, 2)
}

// TestCardinalityProcessor_WarmupConcurrent exercises concurrent shouldDrop,
// clock advancement across the warmup boundary, and rotate() under -race.
func TestCardinalityProcessor_WarmupConcurrent(t *testing.T) {
	cfg := &Config{
		MaxCardinalityDeltaPerEpoch: 20,
		EpochDurationSeconds:        300,
		TopOffendersCount:           5,
		WarmupSeconds:               30,
	}
	set := processortest.NewNopSettings(component.MustNewType("cardinality_guardian"))
	proc, err := newCardinalityProcessor(t.Context(), cfg, set, consumertest.NewNop())
	require.NoError(t, err)
	p := proc.(*cardinalityProcessor)

	var clockNanos atomic.Int64
	clockNanos.Store(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	p.now = func() time.Time {
		return time.Unix(0, clockNanos.Load()).UTC()
	}

	const (
		workers    = 16
		iterations = 200
	)
	var wg sync.WaitGroup
	for id := range workers {
		wg.Go(func() {
			for i := range iterations {
				if i == iterations/2 {
					clockNanos.Add(int64(5 * time.Second))
				}
				p.shouldDrop(
					fmt.Sprintf("metric_%d", id%4),
					"label",
					pcommon.NewValueStr(fmt.Sprintf("v_%d_%d", id, i)),
				)
			}
		})
	}
	wg.Go(func() {
		for range 10 {
			p.rotate()
		}
	})
	wg.Wait()
}
