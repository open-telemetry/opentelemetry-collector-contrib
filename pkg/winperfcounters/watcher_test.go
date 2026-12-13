// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package winperfcounters // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/winperfcounters"

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/winperfcounters/internal/third_party/telegraf/win_perf_counters"
)

type failingCollectQuery struct {
	win_perf_counters.PerformanceQuery
	err   error
	calls int
}

func (q *failingCollectQuery) CollectData() error {
	q.calls++
	return q.err
}

func TestCollectDataForScrapeNegativeDenominator(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		query := &failingCollectQuery{
			err: &win_perf_counters.PdhError{ErrorCode: win_perf_counters.PDH_CALC_NEGATIVE_DENOMINATOR},
		}
		core, logs := observer.New(zap.DebugLevel)
		pc := perfCounter{path: "test counter", query: query, logger: zap.New(core)}

		start := time.Now()
		hasData, err := pc.collectDataForScrape()
		assert.Zero(t, time.Since(start))
		assert.Equal(t, 1, query.calls)
		assert.False(t, hasData)
		assert.ErrorContains(t, err, "failed to collect data for performance counter 'test counter'")
		assert.ErrorIs(t, err, query.err)
		assert.True(t, IsIgnorableError(err))
		entries := logs.All()
		require.Len(t, entries, 1)
		assert.Equal(t, zap.DebugLevel, entries[0].Level)
		assert.Equal(t, pc.path, entries[0].ContextMap()["counter"])
	})
}

func TestCounterPath(t *testing.T) {
	testCases := []struct {
		name         string
		object       string
		instance     string
		counterName  string
		expectedPath string
	}{
		{
			name:         "basicPath",
			object:       "Memory",
			counterName:  "Committed Bytes",
			expectedPath: "\\Memory\\Committed Bytes",
		},
		{
			name:         "basicPathWithInstance",
			object:       "Web Service",
			instance:     "_Total",
			counterName:  "Current Connections",
			expectedPath: "\\Web Service(_Total)\\Current Connections",
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			path := counterPath(test.object, test.instance, test.counterName)
			require.Equal(t, test.expectedPath, path)
		})
	}
}

// Test_Scraping_Wildcard tests that wildcard instances pull out values
func Test_Scraping_Wildcard(t *testing.T) {
	watcher, err := NewWatcher("LogicalDisk", "*", "Free Megabytes")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, watcher.Close())
	}()

	values, err := watcher.ScrapeData()
	require.NoError(t, err)

	// windows.GetLogicalDrives() returns a bitmask of all available logical drives. However,
	// some of these drives may permanently lack the LogicalDisk performance counter
	// (e.g., drives with no media or disconnected mounts). This is a deterministic
	// property of the environment and is unrelated to transient PDH errors or IsIgnorableError.
	// Thus, we assert that at least one drive is returned rather than matching the exact count.
	require.GreaterOrEqual(t, len(values), 1, "expected at least 1 drive instance returned by the wildcard query")
	t.Logf("Wildcard query returned %d instances: %v", len(values), values)
}

func TestWatcher_ScrapeRawValue(t *testing.T) {
	watcher, err := NewWatcher("Memory", "", "Page Reads/Sec")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, watcher.Close())
	}()

	var rawValue int64
	hasValue, err := watcher.ScrapeRawValue(&rawValue)
	require.NoError(t, err)
	require.True(t, hasValue)
	assert.Positive(t, rawValue)
}

func TestWatcher_ScrapeRawValue_NoData(t *testing.T) {
	watcher, err := NewWatcher("Process", "NonExistingInstance", "% Processor Time")
	require.NoError(t, err)
	defer func() {
		require.NoError(t, watcher.Close())
	}()

	var rawValue int64
	hasValue, err := watcher.ScrapeRawValue(&rawValue)
	require.NoError(t, err)
	assert.False(t, hasValue)
	assert.Zero(t, rawValue)
}

func TestNewPerfCounter_InvalidPath(t *testing.T) {
	_, err := newPerfCounter("Invalid Counter Path", false)
	if assert.Error(t, err) {
		assert.Regexp(t, "^Unable to parse the counter path", err.Error())
	}
}

func TestPdhEnumObjectsRefresh(t *testing.T) {
	// Enumerating objects with a nil buffer is expected to return
	// PDH_MORE_DATA while refreshing PDH's per-process object cache.
	ret := win_perf_counters.PdhEnumObjects(win_perf_counters.PERF_DETAIL_WIZARD)
	assert.Equal(t, uint32(win_perf_counters.PDH_MORE_DATA), ret)
}

func TestNewPerfCounter_NoObjectStillFails(t *testing.T) {
	// A counter object that does not exist must still fail after the PDH
	// cache refresh and retry, with PDH_CSTATUS_NO_OBJECT.
	_, err := newPerfCounter(`\DefinitelyNotARealObject\DefinitelyNotARealCounter`, false)
	require.Error(t, err)
	var pdhErr *win_perf_counters.PdhError
	require.ErrorAs(t, err, &pdhErr)
	assert.Equal(t, uint32(win_perf_counters.PDH_CSTATUS_NO_OBJECT), pdhErr.ErrorCode)
}

func TestNewPerfCounter(t *testing.T) {
	pc, err := newPerfCounter(`\Memory\Committed Bytes`, false)
	require.NoError(t, err, "Failed to create performance counter: %v", err)
	defer func() {
		require.NoError(t, pc.Close())
	}()

	assert.NotNil(t, pc.query)
	assert.NotNil(t, pc.handle)

	// the first collection will return a zero value
	var vals []CounterValue
	vals, err = pc.query.GetFormattedCounterArrayDouble(pc.handle)
	require.NoError(t, err)
	assert.Equal(t, []CounterValue{{InstanceName: "", Value: 0}}, vals)
}

func TestNewPerfCounter_CollectOnStartup(t *testing.T) {
	pc, err := newPerfCounter(`\Memory\Committed Bytes`, true)
	require.NoError(t, err, "Failed to create performance counter: %v", err)
	defer func() {
		require.NoError(t, pc.Close())
	}()

	assert.NotNil(t, pc.query)
	assert.NotNil(t, pc.handle)

	// since we collected on startup, the next collection will return a measured value
	var vals []CounterValue
	vals, err = pc.query.GetFormattedCounterArrayDouble(pc.handle)
	require.NoError(t, err)
	assert.Greater(t, vals[0].Value, float64(0))
}

func TestPerfCounter_Close(t *testing.T) {
	pc, err := newPerfCounter(`\Memory\Committed Bytes`, false)
	require.NoError(t, err)

	err = pc.Close()
	require.NoError(t, err, "Failed to close initialized performance counter query: %v", err)

	err = pc.Close()
	if assert.Error(t, err) {
		assert.Equal(t, "uninitialised query", err.Error())
	}
}

func TestPerfCounter_NonExistentInstance_NoError(t *testing.T) {
	pc, err := newPerfCounter(`\Process(NonExistentInstance)\% Processor Time`, true)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, pc.Close())
	}()

	data, err := pc.ScrapeData()
	require.NoError(t, err)

	assert.Empty(t, data)
}

func TestPerfCounter_Reset(t *testing.T) {
	pc, err := newPerfCounter(
		`\Memory\Committed Bytes`,
		false,
		WithAggregationName("_Global_"),
		WithIncludeAggregationInstance(),
	)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, pc.Close())
	}()

	path, handle, query := pc.Path(), pc.handle, pc.query
	assert.Equal(t, "_Global_", pc.aggregationName)
	assert.True(t, pc.includeAggregationInstance)

	err = pc.Reset()

	// new query is different instance of same counter.
	require.NoError(t, err)
	assert.NotEqual(t, handle, pc.handle)
	assert.NotSame(t, query, pc.query)
	assert.Equal(t, path, pc.Path())
	assert.Equal(t, "_Global_", pc.aggregationName)
	assert.True(t, pc.includeAggregationInstance)

	err = query.Close() // previous query is closed
	if assert.Error(t, err) {
		assert.Equal(t, "uninitialised query", err.Error())
	}
}

func TestPerfCounter_Scrape(t *testing.T) {
	type testCase struct {
		name              string
		path              string
		options           []WatcherOption
		assertExpected    func(t *testing.T, data []CounterValue)
		assertExpectedRaw func(t *testing.T, data []RawCounterValue)
	}

	testCases := []testCase{
		{
			name: "no instances",
			path: `\Memory\Committed Bytes`,
			assertExpected: func(t *testing.T, data []CounterValue) {
				assert.Len(t, data, 1)
				assert.Empty(t, data[0].InstanceName)
			},
			assertExpectedRaw: func(t *testing.T, raw []RawCounterValue) {
				assert.Len(t, raw, 1)
				assert.Empty(t, raw[0].InstanceName)
			},
		},
		{
			name: "total instance",
			path: `\LogicalDisk(_Total)\Free Megabytes`,
			assertExpected: func(t *testing.T, data []CounterValue) {
				assert.Len(t, data, 1)
				assert.Empty(t, data[0].InstanceName)
			},
			assertExpectedRaw: func(t *testing.T, raw []RawCounterValue) {
				assert.Len(t, raw, 1)
				assert.Empty(t, raw[0].InstanceName)
			},
		},
		{
			name: "all instances except default aggregation",
			path: `\LogicalDisk(*)\Free Megabytes`,
			assertExpected: func(t *testing.T, data []CounterValue) {
				assert.GreaterOrEqual(t, len(data), 1)
				for _, d := range data {
					assert.NotEmpty(t, d.InstanceName)
					assert.NotEqual(t, defaultAggregationName, d.InstanceName)
				}
			},
			assertExpectedRaw: func(t *testing.T, raw []RawCounterValue) {
				assert.GreaterOrEqual(t, len(raw), 1)
				for _, r := range raw {
					assert.NotEmpty(t, r.InstanceName)
					assert.NotEqual(t, defaultAggregationName, r.InstanceName)
				}
			},
		},
		{
			name:    "all instances including default aggregation",
			path:    `\LogicalDisk(*)\Free Megabytes`,
			options: []WatcherOption{WithIncludeAggregationInstance()},
			assertExpected: func(t *testing.T, data []CounterValue) {
				assert.GreaterOrEqual(t, len(data), 2)
				assert.Contains(t, instanceNames(data), defaultAggregationName)
			},
			assertExpectedRaw: func(t *testing.T, raw []RawCounterValue) {
				assert.GreaterOrEqual(t, len(raw), 2)
				assert.Contains(t, instanceNames(raw), defaultAggregationName)
			},
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			pc, err := newPerfCounter(test.path, false, test.options...)
			require.NoError(t, err)
			defer func() {
				require.NoError(t, pc.Close())
			}()

			data, err := pc.ScrapeData()
			require.NoError(t, err, "Failed to scrape data: %v", err)
			test.assertExpected(t, data)

			raw, err := pc.ScrapeRawValues()
			require.NoError(t, err, "Failed to scrape raw data: %v", err)
			test.assertExpectedRaw(t, raw)
		})
	}
}

func instanceNames[C CounterValue | RawCounterValue](values []C) []string {
	names := make([]string, 0, len(values))
	for _, value := range values {
		names = append(names, getInstanceName(value))
	}
	return names
}

func Test_InstanceNameIndexing(t *testing.T) {
	type testCase struct {
		name                       string
		vals                       []CounterValue
		aggregationName            string
		includeAggregationInstance bool
		expected                   []CounterValue
	}

	testCases := []testCase{
		{
			name:            "Multiple distinct instances",
			aggregationName: defaultAggregationName,
			vals: []CounterValue{
				{
					InstanceName: "A",
					Value:        1.0,
				},
				{
					InstanceName: "B",
					Value:        1.0,
				},
				{
					InstanceName: "C",
					Value:        1.0,
				},
			},
			expected: []CounterValue{
				{
					InstanceName: "A",
					Value:        1.0,
				},
				{
					InstanceName: "B",
					Value:        1.0,
				},
				{
					InstanceName: "C",
					Value:        1.0,
				},
			},
		},
		{
			name:            "Single repeated instance name",
			aggregationName: defaultAggregationName,
			vals: []CounterValue{
				{
					InstanceName: "A",
					Value:        1.0,
				},
				{
					InstanceName: "A",
					Value:        1.0,
				},
				{
					InstanceName: "A",
					Value:        1.0,
				},
			},
			expected: []CounterValue{
				{
					InstanceName: "A",
					Value:        1.0,
				},
				{
					InstanceName: "A#1",
					Value:        1.0,
				},
				{
					InstanceName: "A#2",
					Value:        1.0,
				},
			},
		},
		{
			name:            "Multiple repeated instance name",
			aggregationName: defaultAggregationName,
			vals: []CounterValue{
				{
					InstanceName: "A",
					Value:        1.0,
				},
				{
					InstanceName: "B",
					Value:        1.0,
				},
				{
					InstanceName: "A",
					Value:        1.0,
				},
				{
					InstanceName: "B",
					Value:        1.0,
				},
				{
					InstanceName: "B",
					Value:        1.0,
				},
				{
					InstanceName: "C",
					Value:        1.0,
				},
			},
			expected: []CounterValue{
				{
					InstanceName: "A",
					Value:        1.0,
				},
				{
					InstanceName: "B",
					Value:        1.0,
				},
				{
					InstanceName: "A#1",
					Value:        1.0,
				},
				{
					InstanceName: "B#1",
					Value:        1.0,
				},
				{
					InstanceName: "B#2",
					Value:        1.0,
				},
				{
					InstanceName: "C",
					Value:        1.0,
				},
			},
		},
		{
			name:            "Default aggregation instance only",
			aggregationName: defaultAggregationName,
			vals:            []CounterValue{{InstanceName: defaultAggregationName, Value: 1.0}},
			expected:        []CounterValue{{Value: 1.0}},
		},
		{
			name:            "Default aggregation among multiple instances",
			aggregationName: defaultAggregationName,
			vals: []CounterValue{
				{InstanceName: "0", Value: 1.0},
				{InstanceName: defaultAggregationName, Value: 2.0},
				{InstanceName: "1", Value: 3.0},
			},
			expected: []CounterValue{
				{InstanceName: "0", Value: 1.0},
				{InstanceName: "1", Value: 3.0},
			},
		},
		{
			name:            "Custom aggregation among multiple instances",
			aggregationName: "_Global_",
			vals: []CounterValue{
				{InstanceName: defaultAggregationName, Value: 1.0},
				{InstanceName: "_Global_", Value: 2.0},
				{InstanceName: "worker", Value: 3.0},
			},
			expected: []CounterValue{
				{InstanceName: defaultAggregationName, Value: 1.0},
				{InstanceName: "worker", Value: 3.0},
			},
		},
		{
			name:            "Custom aggregation instance only",
			aggregationName: "_Global_",
			vals:            []CounterValue{{InstanceName: "_Global_", Value: 1.0}},
			expected:        []CounterValue{{Value: 1.0}},
		},
		{
			name:            "Default aggregation is ordinary when aggregation is custom",
			aggregationName: "_Global_",
			vals:            []CounterValue{{InstanceName: defaultAggregationName, Value: 1.0}},
			expected:        []CounterValue{{InstanceName: defaultAggregationName, Value: 1.0}},
		},
		{
			name:                       "Included custom aggregation preserves all instances",
			aggregationName:            "_Global_",
			includeAggregationInstance: true,
			vals: []CounterValue{
				{InstanceName: "_Global_", Value: 1.0},
				{InstanceName: "worker", Value: 2.0},
			},
			expected: []CounterValue{
				{InstanceName: "_Global_", Value: 1.0},
				{InstanceName: "worker", Value: 2.0},
			},
		},
		{
			name:                       "Included aggregation preserves a single instance name",
			aggregationName:            defaultAggregationName,
			includeAggregationInstance: true,
			vals: []CounterValue{
				{InstanceName: defaultAggregationName, Value: 1.0},
			},
			expected: []CounterValue{
				{InstanceName: defaultAggregationName, Value: 1.0},
			},
		},
		{
			name:                       "Included aggregation preserves all instances",
			aggregationName:            defaultAggregationName,
			includeAggregationInstance: true,
			vals: []CounterValue{
				{InstanceName: defaultAggregationName, Value: 1.0},
				{InstanceName: "worker", Value: 2.0},
			},
			expected: []CounterValue{
				{InstanceName: defaultAggregationName, Value: 1.0},
				{InstanceName: "worker", Value: 2.0},
			},
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			actual := cleanupScrapedValues(test.vals, test.aggregationName, test.includeAggregationInstance)
			assert.Equal(t, test.expected, actual)
		})
	}
}

func TestCleanupScrapedRawValues(t *testing.T) {
	tests := []struct {
		name                       string
		values                     []RawCounterValue
		aggregationName            string
		includeAggregationInstance bool
		expected                   []RawCounterValue
	}{
		{
			name: "Default aggregation is removed",
			values: []RawCounterValue{
				{InstanceName: defaultAggregationName},
				{InstanceName: "worker"},
			},
			aggregationName: defaultAggregationName,
			expected:        []RawCounterValue{{InstanceName: "worker"}},
		},
		{
			name:                       "Included aggregation preserves all instances",
			aggregationName:            defaultAggregationName,
			includeAggregationInstance: true,
			values: []RawCounterValue{
				{InstanceName: defaultAggregationName},
				{InstanceName: "worker"},
			},
			expected: []RawCounterValue{
				{InstanceName: defaultAggregationName},
				{InstanceName: "worker"},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expected, cleanupScrapedValues(test.values, test.aggregationName, test.includeAggregationInstance))
		})
	}
}

func TestWatcherOptions(t *testing.T) {
	pc := &perfCounter{aggregationName: defaultAggregationName}

	WithAggregationName("")(pc)
	assert.Equal(t, defaultAggregationName, pc.aggregationName)

	WithAggregationName("_Global_")(pc)
	assert.Equal(t, "_Global_", pc.aggregationName)

	WithIncludeAggregationInstance()(pc)
	assert.True(t, pc.includeAggregationInstance)
}

// fakePerformanceQuery implements win_perf_counters.PerformanceQuery with
// scripted AddEnglishCounterToQuery results so the refresh-and-retry logic
// can be tested without a real PDH query.
type fakePerformanceQuery struct {
	addErrs      []error
	addCalls     int
	collectErr   error
	openErr      error
	closed       bool
	collectCalls int
}

func (f *fakePerformanceQuery) Open() error { return f.openErr }

func (f *fakePerformanceQuery) Close() error {
	f.closed = true
	return nil
}

func (f *fakePerformanceQuery) AddEnglishCounterToQuery(string) (win_perf_counters.PDH_HCOUNTER, error) {
	f.addCalls++
	if f.addCalls <= len(f.addErrs) {
		return 0, f.addErrs[f.addCalls-1]
	}
	return win_perf_counters.PDH_HCOUNTER(1), nil
}

func (f *fakePerformanceQuery) AddCounterToQuery(string) (win_perf_counters.PDH_HCOUNTER, error) {
	return 0, nil
}

func (f *fakePerformanceQuery) GetCounterPath(win_perf_counters.PDH_HCOUNTER) (string, error) {
	return "", nil
}

func (f *fakePerformanceQuery) GetFormattedCounterValueDouble(win_perf_counters.PDH_HCOUNTER) (float64, error) {
	return 0, nil
}

func (f *fakePerformanceQuery) GetFormattedCounterArrayDouble(win_perf_counters.PDH_HCOUNTER) ([]win_perf_counters.CounterValue, error) {
	return nil, nil
}

func (f *fakePerformanceQuery) GetRawCounterValue(win_perf_counters.PDH_HCOUNTER) (int64, error) {
	return 0, nil
}

func (f *fakePerformanceQuery) GetRawCounterArray(win_perf_counters.PDH_HCOUNTER) ([]win_perf_counters.RawCounterValue, error) {
	return nil, nil
}

func (f *fakePerformanceQuery) CollectData() error {
	f.collectCalls++
	return f.collectErr
}

func (f *fakePerformanceQuery) CollectDataWithTime() (time.Time, error) {
	return time.Now(), f.collectErr
}

func (f *fakePerformanceQuery) IsVistaOrNewer() bool { return true }

func pdhError(code uint32) error {
	return &win_perf_counters.PdhError{ErrorCode: code}
}

func newTestRefresher(now *time.Time, enumCalls *atomic.Int32) *pdhRefresher {
	return newPdhRefresher(
		func() time.Time { return *now },
		func() uint32 {
			enumCalls.Add(1)
			return win_perf_counters.PDH_MORE_DATA
		},
	)
}

func TestInitQueryRefreshesAndRetriesOnNoObject(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)
	query := &fakePerformanceQuery{addErrs: []error{pdhError(win_perf_counters.PDH_CSTATUS_NO_OBJECT)}}
	deps := queryDeps{
		newQuery: func() win_perf_counters.PerformanceQuery { return query },
		refresh:  refresher.refresh,
	}

	q, handle, err := deps.initQuery(`\Test\Counter`, false)
	require.NoError(t, err)
	require.NotNil(t, q)
	require.NotNil(t, handle)
	assert.Equal(t, 2, query.addCalls, "counter add must be retried exactly once")
	assert.Equal(t, int32(1), enumCalls.Load(), "object cache must be refreshed exactly once")
	assert.False(t, query.closed)
}

func TestInitQueryRetryFailurePropagatesAndCloses(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)
	query := &fakePerformanceQuery{addErrs: []error{
		pdhError(win_perf_counters.PDH_CSTATUS_NO_OBJECT),
		pdhError(win_perf_counters.PDH_CSTATUS_NO_OBJECT),
	}}
	deps := queryDeps{
		newQuery: func() win_perf_counters.PerformanceQuery { return query },
		refresh:  refresher.refresh,
	}

	_, _, err := deps.initQuery(`\Test\Counter`, false)
	require.Error(t, err)
	var pdhErr *win_perf_counters.PdhError
	require.ErrorAs(t, err, &pdhErr)
	assert.Equal(t, uint32(win_perf_counters.PDH_CSTATUS_NO_OBJECT), pdhErr.ErrorCode)
	assert.Equal(t, 2, query.addCalls)
	assert.Equal(t, int32(1), enumCalls.Load())
	assert.True(t, query.closed, "failed query must be closed")
}

func TestInitQueryNoRefreshOnOtherError(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)
	query := &fakePerformanceQuery{addErrs: []error{pdhError(win_perf_counters.PDH_INVALID_HANDLE)}}
	deps := queryDeps{
		newQuery: func() win_perf_counters.PerformanceQuery { return query },
		refresh:  refresher.refresh,
	}

	_, _, err := deps.initQuery(`\Test\Counter`, false)
	require.Error(t, err)
	assert.Equal(t, 1, query.addCalls, "non-NO_OBJECT errors must not be retried")
	assert.Equal(t, int32(0), enumCalls.Load(), "non-NO_OBJECT errors must not refresh")
	assert.True(t, query.closed)
}

func TestInitQueryNoRefreshOnSuccess(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)
	query := &fakePerformanceQuery{}
	deps := queryDeps{
		newQuery: func() win_perf_counters.PerformanceQuery { return query },
		refresh:  refresher.refresh,
	}

	_, _, err := deps.initQuery(`\Test\Counter`, false)
	require.NoError(t, err)
	assert.Equal(t, 1, query.addCalls)
	assert.Equal(t, int32(0), enumCalls.Load())
	assert.False(t, query.closed)
}

func TestInitQueryRetriesWhenRefreshSkippedByCooldown(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)
	// Another caller recently refreshed the cache.
	refresher.refresh()
	require.Equal(t, int32(1), enumCalls.Load())

	query := &fakePerformanceQuery{addErrs: []error{pdhError(win_perf_counters.PDH_CSTATUS_NO_OBJECT)}}
	deps := queryDeps{
		newQuery: func() win_perf_counters.PerformanceQuery { return query },
		refresh:  refresher.refresh,
	}

	_, _, err := deps.initQuery(`\Test\Counter`, false)
	require.NoError(t, err)
	assert.Equal(t, int32(1), enumCalls.Load(), "cooldown must skip a redundant refresh")
	assert.Equal(t, 2, query.addCalls, "the add must still be retried after a skipped refresh")
}

func TestInitQueryPreservesCollectDataBehavior(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)

	t.Run("no data tolerated", func(t *testing.T) {
		query := &fakePerformanceQuery{collectErr: pdhError(win_perf_counters.PDH_NO_DATA)}
		deps := queryDeps{
			newQuery: func() win_perf_counters.PerformanceQuery { return query },
			refresh:  refresher.refresh,
		}
		_, _, err := deps.initQuery(`\Test\Counter`, true)
		require.NoError(t, err)
		assert.Equal(t, 1, query.collectCalls)
	})

	t.Run("other collect error fails and closes", func(t *testing.T) {
		query := &fakePerformanceQuery{collectErr: pdhError(win_perf_counters.PDH_INVALID_HANDLE)}
		deps := queryDeps{
			newQuery: func() win_perf_counters.PerformanceQuery { return query },
			refresh:  refresher.refresh,
		}
		_, _, err := deps.initQuery(`\Test\Counter`, true)
		require.Error(t, err)
		assert.True(t, query.closed)
	})
}

func TestInitQueryConcurrentRefreshBurst(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)
	deps := queryDeps{
		newQuery: func() win_perf_counters.PerformanceQuery {
			return &fakePerformanceQuery{addErrs: []error{pdhError(win_perf_counters.PDH_CSTATUS_NO_OBJECT)}}
		},
		refresh: refresher.refresh,
	}

	const callers = 30
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, errs[i] = deps.initQuery(`\Test\Counter`, false)
		}()
	}
	wg.Wait()

	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, int32(1), enumCalls.Load(), "a concurrent burst must trigger at most one OS-wide refresh")
}

func TestPdhRefresherCooldown(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)

	refresher.refresh()
	assert.Equal(t, int32(1), enumCalls.Load(), "first call refreshes")

	refresher.refresh()
	assert.Equal(t, int32(1), enumCalls.Load(), "immediate second call is skipped")

	now = now.Add(pdhRefreshCooldown)
	refresher.refresh()
	assert.Equal(t, int32(2), enumCalls.Load(), "refresh available again after cooldown")
}

func TestPdhRefresherConcurrent(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)

	const callers = 30
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			refresher.refresh()
		}()
	}
	wg.Wait()

	assert.Equal(t, int32(1), enumCalls.Load())
}

func TestPdhRefresherTracksFailedAttempts(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newPdhRefresher(
		func() time.Time { return now },
		func() uint32 {
			enumCalls.Add(1)
			return win_perf_counters.PDH_INVALID_HANDLE
		},
	)

	refresher.refresh()
	assert.Equal(t, int32(1), enumCalls.Load())

	refresher.refresh()
	assert.Equal(t, int32(1), enumCalls.Load(), "a failed refresh attempt still counts for the cooldown")
}

func TestExpandWildCardPathRefreshAndRetry(t *testing.T) {
	var expandCalls, refreshCalls int
	expand := func(string) ([]string, error) {
		expandCalls++
		if expandCalls == 1 {
			return nil, pdhError(win_perf_counters.PDH_CSTATUS_NO_OBJECT)
		}
		return []string{`\HTTP Service Request Queues(*)\MaxQueueItemAge`}, nil
	}
	refresh := func() { refreshCalls++ }

	paths, err := expandWildCardPath(`\Test(*)\Counter`, expand, refresh)
	require.NoError(t, err)
	assert.Equal(t, []string{`\HTTP Service Request Queues(*)\MaxQueueItemAge`}, paths)
	assert.Equal(t, 2, expandCalls, "expansion must be retried exactly once")
	assert.Equal(t, 1, refreshCalls)
}

func TestExpandWildCardPathPersistentError(t *testing.T) {
	var expandCalls, refreshCalls int
	expand := func(string) ([]string, error) {
		expandCalls++
		return nil, pdhError(win_perf_counters.PDH_CSTATUS_NO_OBJECT)
	}
	refresh := func() { refreshCalls++ }

	_, err := expandWildCardPath(`\Test(*)\Counter`, expand, refresh)
	require.Error(t, err)
	var pdhErr *win_perf_counters.PdhError
	require.ErrorAs(t, err, &pdhErr)
	assert.Equal(t, uint32(win_perf_counters.PDH_CSTATUS_NO_OBJECT), pdhErr.ErrorCode)
	assert.Equal(t, 2, expandCalls)
	assert.Equal(t, 1, refreshCalls)
}

func TestExpandWildCardPathNoRefreshOnOtherError(t *testing.T) {
	var expandCalls, refreshCalls int
	expand := func(string) ([]string, error) {
		expandCalls++
		return nil, pdhError(win_perf_counters.PDH_INVALID_HANDLE)
	}
	refresh := func() { refreshCalls++ }

	_, err := expandWildCardPath(`\Test(*)\Counter`, expand, refresh)
	require.Error(t, err)
	assert.Equal(t, 1, expandCalls)
	assert.Equal(t, 0, refreshCalls)
}

func TestExpandWildCardPathRetriesWhenRefreshSkippedByCooldown(t *testing.T) {
	now := time.Now()
	var enumCalls atomic.Int32
	refresher := newTestRefresher(&now, &enumCalls)
	refresher.refresh()
	require.Equal(t, int32(1), enumCalls.Load())

	var expandCalls int
	expand := func(string) ([]string, error) {
		expandCalls++
		if expandCalls == 1 {
			return nil, pdhError(win_perf_counters.PDH_CSTATUS_NO_OBJECT)
		}
		return []string{`\A\B`}, nil
	}

	paths, err := expandWildCardPath(`\Test(*)\Counter`, expand, refresher.refresh)
	require.NoError(t, err)
	assert.Equal(t, []string{`\A\B`}, paths)
	assert.Equal(t, 2, expandCalls)
	assert.Equal(t, int32(1), enumCalls.Load(), "cooldown must skip the redundant refresh")
}
