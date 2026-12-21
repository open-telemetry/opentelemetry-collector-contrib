// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFloat64RateCalculator(t *testing.T) {
	mKey := NewKey("rate", nil)
	initTime := time.Now()
	c := newFloat64RateCalculator()
	r, ok := c.Calculate(mKey, float64(50), initTime)
	assert.False(t, ok)
	assert.Equal(t, float64(0), r)

	nextTime := initTime.Add(100 * time.Millisecond)
	r, ok = c.Calculate(mKey, float64(100), nextTime)
	assert.True(t, ok)
	assert.InDelta(t, 0.5, r, 0.1)
	require.NoError(t, c.Shutdown())
}

func TestFloat64RateCalculatorWithTooFrequentUpdate(t *testing.T) {
	mKey := NewKey("rate", nil)
	initTime := time.Now()
	c := newFloat64RateCalculator()
	r, ok := c.Calculate(mKey, float64(50), initTime)
	assert.False(t, ok)
	assert.Equal(t, float64(0), r)

	nextTime := initTime
	for range 10 {
		nextTime = nextTime.Add(5 * time.Millisecond)
		r, ok = c.Calculate(mKey, float64(105), nextTime)
		assert.False(t, ok)
		assert.Equal(t, float64(0), r)
	}

	nextTime = nextTime.Add(5 * time.Millisecond)
	r, ok = c.Calculate(mKey, float64(105), nextTime)
	assert.True(t, ok)
	assert.InDelta(t, 1, r, 0.1)
	require.NoError(t, c.Shutdown())
}

func newFloat64RateCalculator() MetricCalculator {
	return NewMetricCalculator(func(prev *MetricValue, val any, timestampMs time.Time) (any, bool) {
		if prev != nil {
			deltaTimestampMs := timestampMs.Sub(prev.Timestamp).Milliseconds()
			deltaValue := val.(float64) - prev.RawValue.(float64)
			if deltaTimestampMs > 50*time.Millisecond.Milliseconds() && deltaValue >= 0 {
				return deltaValue / float64(deltaTimestampMs), true
			}
		}
		return float64(0), false
	})
}

func TestFloat64DeltaCalculator(t *testing.T) {
	mKey := NewKey("delta", nil)
	initTime := time.Now()
	c := NewFloat64DeltaCalculator()

	testCases := []float64{0.1, 0.1, 0.5, 1.3, 1.9, 2.5, 5, 24.2, 103}
	for i, f := range testCases {
		r, ok := c.Calculate(mKey, f, initTime)
		assert.Equal(t, i > 0, ok)
		if i == 0 {
			assert.Equal(t, float64(0), r)
		} else {
			assert.InDelta(t, f-testCases[i-1], r, f/10)
		}
	}
	require.NoError(t, c.Shutdown())
}

func TestFloat64DeltaCalculatorWithDecreasingValues(t *testing.T) {
	mKey := NewKey("delta", nil)
	initTime := time.Now()
	c := NewFloat64DeltaCalculator()

	testCases := []float64{108, 106, 56.2, 28.8, 10, 10, 3, -1, -100}
	for i, f := range testCases {
		r, ok := c.Calculate(mKey, f, initTime)
		assert.Equal(t, i > 0, ok)
		if ok {
			assert.Equal(t, testCases[i]-testCases[i-1], r)
		}
	}
	require.NoError(t, c.Shutdown())
}

func TestCalculateDeltaInvalidValues(t *testing.T) {
	tests := []struct {
		name string
		prev any
		val  any
	}{
		{name: "invalid current value", prev: float64(1), val: int64(2)},
		{name: "invalid previous value", prev: int64(1), val: float64(2)},
		{name: "nil current value", prev: float64(1), val: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, ok := calculateDelta(&MetricValue{RawValue: tt.prev}, tt.val, time.Now())
			assert.False(t, ok)
			assert.Equal(t, float64(0), r)
		})
	}
}

func TestMapWithExpiryAdd(t *testing.T) {
	store := NewMapWithExpiry(time.Second)
	value1 := rand.Float64()
	store.Lock()
	store.Set(Key{MetricMetadata: "key1"}, MetricValue{RawValue: value1})
	val, ok := store.Get(Key{MetricMetadata: "key1"})
	store.Unlock()
	assert.True(t, ok)
	assert.Equal(t, value1, val.RawValue)

	store.Lock()
	defer store.Unlock()
	val, ok = store.Get(Key{MetricMetadata: "key2"})
	assert.False(t, ok)
	assert.Nil(t, val)
	require.NoError(t, store.Shutdown())
}

func TestMapWithExpiryCleanup(t *testing.T) {
	// This test is meant to explicitly test the CleanUp method. We do not need to use NewMapWithExpiry().
	// Instead, manually create a Map Object, sleep, and then call cleanup to ensure that entries are erased.
	// The sweep method is tested in a later unit test.
	// Explicitly testing CleanUp allows us to avoid test race conditions when the sweep ticker may not fire within
	// the allotted sleep time.
	store := &MapWithExpiry{
		ttl:     time.Millisecond,
		entries: make(map[any]*MetricValue),
		lock:    &sync.Mutex{},
	}
	value1 := rand.Float64()
	store.Lock()
	store.Set(Key{MetricMetadata: "key1"}, MetricValue{RawValue: value1, Timestamp: time.Now()})

	val, ok := store.Get(Key{MetricMetadata: "key1"})

	assert.True(t, ok)
	assert.Equal(t, value1, val.RawValue.(float64))
	assert.Equal(t, 1, store.Size())
	store.Unlock()

	time.Sleep(time.Millisecond * 2)
	store.CleanUp(time.Now())
	store.Lock()
	val, ok = store.Get(Key{MetricMetadata: "key1"})
	assert.False(t, ok)
	assert.Nil(t, val)
	assert.Equal(t, 0, store.Size())
	store.Unlock()
}

func TestMapWithExpiryConcurrency(t *testing.T) {
	store := NewMapWithExpiry(time.Second)
	store.Lock()
	store.Set(Key{MetricMetadata: "sum"}, MetricValue{RawValue: 0})
	store.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		for range 30 {
			store.Lock()
			sum, _ := store.Get(Key{MetricMetadata: "sum"})
			newSum := MetricValue{
				RawValue: sum.RawValue.(int) + 1,
			}
			store.Set(Key{MetricMetadata: "sum"}, newSum)
			store.Unlock()
		}
		wg.Done()
	}()

	go func() {
		for range 30 {
			store.Lock()
			sum, _ := store.Get(Key{MetricMetadata: "sum"})
			newSum := MetricValue{
				RawValue: sum.RawValue.(int) - 1,
			}
			store.Set(Key{MetricMetadata: "sum"}, newSum)
			store.Unlock()
		}
		wg.Done()
	}()
	wg.Wait()
	sum, _ := store.Get(Key{MetricMetadata: "sum"})
	assert.Equal(t, 0, sum.RawValue.(int))
	require.NoError(t, store.Shutdown())
}

type mockKey struct {
	name  string
	index int64
}

func TestMapKeyEquals(t *testing.T) {
	labelMap1 := make(map[string]string)
	labelMap1["k1"] = "v1"
	labelMap1["k2"] = "v2"

	labelMap2 := make(map[string]string)
	labelMap2["k2"] = "v2"
	labelMap2["k1"] = "v1"

	mKey1 := NewKey("name", labelMap1)
	mKey2 := NewKey("name", labelMap2)
	assert.Equal(t, mKey1, mKey2)

	mKey1 = NewKey(mockKey{
		name:  "name",
		index: 1,
	}, labelMap1)
	mKey2 = NewKey(mockKey{
		name:  "name",
		index: 1,
	}, labelMap2)
	assert.Equal(t, mKey1, mKey2)
}

func TestMapKeyNotEqualOnName(t *testing.T) {
	labelMap1 := make(map[string]string)
	labelMap1["k1"] = "v1"
	labelMap1["k2"] = "v2"

	labelMap2 := make(map[string]string)
	labelMap2["k2"] = "v2"
	labelMap2["k1"] = "v1"

	mKey1 := NewKey("name1", labelMap1)
	mKey2 := NewKey("name2", labelMap2)
	assert.NotEqual(t, mKey1, mKey2)

	mKey1 = NewKey(mockKey{
		name:  "name",
		index: 1,
	}, labelMap1)
	mKey2 = NewKey(mockKey{
		name:  "name",
		index: 2,
	}, labelMap2)
	assert.NotEqual(t, mKey1, mKey2)

	mKey2 = NewKey(mockKey{
		name:  "name0",
		index: 1,
	}, labelMap2)
	assert.NotEqual(t, mKey1, mKey2)
}

func TestSweep(t *testing.T) {
	sweepEvent := make(chan time.Time, 2)
	fakeTicker, push := newFakeTicker()
	closed := &atomic.Bool{}
	onSweep := func(now time.Time) {
		sweepEvent <- now
	}

	mwe := &MapWithExpiry{
		ttl:       0,
		lock:      &sync.Mutex{},
		doneChan:  make(chan struct{}),
		newTicker: func(time.Duration) Ticker { return fakeTicker },
	}

	go func() {
		mwe.sweep(onSweep)
		closed.Store(true)
		close(sweepEvent)
	}()

	push(time.Unix(100, 0))
	push(time.Unix(200, 0))

	t1 := <-sweepEvent
	t2 := <-sweepEvent
	assert.False(t, closed.Load())
	assert.Equal(t, time.Unix(100, 0), t1)
	assert.Equal(t, time.Unix(200, 0), t2)

	require.NoError(t, mwe.Shutdown())
	for range sweepEvent {
	}
	assert.True(t, closed.Load(), "Sweeper did not terminate.")
}

type fakeTicker struct {
	ch chan time.Time
}

func (f *fakeTicker) C() <-chan time.Time { return f.ch }
func (*fakeTicker) Stop()                 {}

func newFakeTicker() (*fakeTicker, func(time.Time)) {
	ch := make(chan time.Time, 10)
	ft := &fakeTicker{ch: ch}
	push := func(t time.Time) { ch <- t }
	return ft, push
}
