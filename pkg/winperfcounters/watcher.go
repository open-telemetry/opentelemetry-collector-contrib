// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package winperfcounters // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/winperfcounters"

import (
	"errors"
	"fmt"

	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/winperfcounters/internal/third_party/telegraf/win_perf_counters"
)

const defaultAggregationName = "_Total"

var _ PerfCounterWatcher = (*perfCounter)(nil)

// PerfCounterWatcher represents how to scrape data
type PerfCounterWatcher interface {
	// Path returns the counter path
	Path() string
	// ScrapeData collects a measurement and returns the value(s).
	ScrapeData() ([]CounterValue, error)
	// ScrapeRawValue collects a measurement and returns the raw value.
	ScrapeRawValue(rawValue *int64) (bool, error)
	// ScrapeRawValues collects a measurement and returns the raw value(s) for all instances.
	ScrapeRawValues() ([]RawCounterValue, error)
	// Resets the perfcounter query.
	Reset() error
	// Close all counters/handles related to the query and free all associated memory.
	Close() error
}

type (
	CounterValue    = win_perf_counters.CounterValue
	RawCounterValue = win_perf_counters.RawCounterValue
)

// WithAggregationName sets the instance name treated as the aggregate of all
// other instances. By default, the aggregate is omitted when it is returned
// with other instances and its name is cleared when it is the only returned
// instance. Watchers use "_Total" when name is empty.
func WithAggregationName(name string) WatcherOption {
	return func(pc *perfCounter) {
		if name != "" {
			pc.aggregationName = name
		}
	}
}

// WithIncludeAggregationInstance configures the watcher to retain the
// aggregation instance and its name when it is returned by a query.
func WithIncludeAggregationInstance() WatcherOption {
	return func(pc *perfCounter) {
		pc.includeAggregationInstance = true
	}
}

type perfCounter struct {
	path                       string
	query                      win_perf_counters.PerformanceQuery
	handle                     win_perf_counters.PDH_HCOUNTER
	aggregationName            string
	logger                     *zap.Logger
	includeAggregationInstance bool
}

type WatcherOption func(*perfCounter)

func WithLogger(l *zap.Logger) WatcherOption {
	return func(pc *perfCounter) { pc.logger = l }
}

// NewWatcher creates new PerfCounterWatcher by provided parts of its path.
func NewWatcher(object, instance, counterName string, opts ...WatcherOption) (PerfCounterWatcher, error) {
	return NewWatcherFromPath(counterPath(object, instance, counterName), opts...)
}

// NewWatcherFromPath creates new PerfCounterWatcher by provided path.
func NewWatcherFromPath(path string, opts ...WatcherOption) (PerfCounterWatcher, error) {
	counter, err := newPerfCounter(path, true, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create perf counter with path %v: %w", path, err)
	}
	return counter, nil
}

func counterPath(object, instance, counterName string) string {
	if instance != "" {
		instance = fmt.Sprintf("(%s)", instance)
	}

	return fmt.Sprintf("\\%s%s\\%s", object, instance, counterName)
}

// newPerfCounter returns a new performance counter for the specified descriptor.
func newPerfCounter(counterPath string, collectOnStartup bool, opts ...WatcherOption) (*perfCounter, error) {
	query, handle, err := initQuery(counterPath, collectOnStartup)
	if err != nil {
		return nil, err
	}

	counter := &perfCounter{
		path:            counterPath,
		query:           query,
		handle:          *handle,
		aggregationName: defaultAggregationName,
	}
	for _, option := range opts {
		option(counter)
	}

	return counter, nil
}

func initQuery(counterPath string, collectOnStartup bool) (win_perf_counters.PerformanceQuery, *win_perf_counters.PDH_HCOUNTER, error) {
	return defaultQueryDeps.initQuery(counterPath, collectOnStartup)
}

// queryDeps abstracts the PDH operations used while initializing a counter
// query so tests can exercise the refresh-and-retry logic deterministically.
type queryDeps struct {
	newQuery func() win_perf_counters.PerformanceQuery
	refresh  func()
}

var defaultQueryDeps = queryDeps{
	newQuery: func() win_perf_counters.PerformanceQuery {
		return &win_perf_counters.PerformanceQueryImpl{}
	},
	refresh: sharedPdhRefresher.refresh,
}

func (d queryDeps) initQuery(counterPath string, collectOnStartup bool) (win_perf_counters.PerformanceQuery, *win_perf_counters.PDH_HCOUNTER, error) {
	query := d.newQuery()
	err := query.Open()
	if err != nil {
		return nil, nil, err
	}

	var handle win_perf_counters.PDH_HCOUNTER
	handle, err = query.AddEnglishCounterToQuery(counterPath)
	if err != nil && isPdhNoObjectError(err) {
		// PDH caches the list of registered counter objects per process. When a
		// Windows feature or service registers new objects after PDH was first
		// used in this process (e.g. IIS installed while the Collector runs),
		// adding a counter for them fails with PDH_CSTATUS_NO_OBJECT. Refreshing
		// the object cache and retrying once recovers such counters. The refresh
		// is coordinated process-wide and may be skipped by the cooldown; the
		// retry still runs because a recent refresh may have resolved the object.
		d.refresh()
		handle, err = query.AddEnglishCounterToQuery(counterPath)
	}
	if err != nil {
		_ = query.Close()
		return nil, nil, err
	}

	// Some perf counters (e.g. cpu) return the usage stats since the last measure.
	// We collect data on startup to avoid an invalid initial reading
	if collectOnStartup {
		err = query.CollectData()
		if err != nil {
			// Ignore PDH_NO_DATA error, it is expected when there are no
			// matching instances.
			var pdhErr *win_perf_counters.PdhError
			if !errors.As(err, &pdhErr) || pdhErr.ErrorCode != win_perf_counters.PDH_NO_DATA {
				_ = query.Close()
				return nil, nil, err
			}
		}
	}

	return query, &handle, nil
}

// Reset re-creates the PerformanceCounter query and if the operation succeeds, closes the previous query.
// This is useful when scraping wildcard counters.
func (pc *perfCounter) Reset() error {
	query, handle, err := initQuery(pc.path, true)
	if err != nil {
		return err
	}
	_ = pc.Close()
	pc.query = query
	pc.handle = *handle
	return nil
}

func (pc *perfCounter) Close() error {
	return pc.query.Close()
}

func (pc *perfCounter) Path() string {
	return pc.path
}

func (pc *perfCounter) ScrapeData() ([]CounterValue, error) {
	hasData, err := pc.collectDataForScrape()
	if err != nil {
		return nil, err
	}
	if !hasData {
		return nil, nil
	}

	vals, err := pc.query.GetFormattedCounterArrayDouble(pc.handle)
	if err != nil {
		if IsIgnorableError(err) {
			if pc.logger != nil {
				pc.logger.Debug("Transient error scraping performance counter", zap.String("counter", pc.path), zap.Error(err))
			}
			return nil, err
		}

		return nil, fmt.Errorf("failed to format data for performance counter '%s': %w", pc.path, err)
	}

	vals = cleanupScrapedValues(vals, pc.aggregationName, pc.includeAggregationInstance)
	return vals, nil
}

func (pc *perfCounter) ScrapeRawValues() ([]RawCounterValue, error) {
	hasData, err := pc.collectDataForScrape()
	if err != nil {
		return nil, err
	}
	if !hasData {
		return nil, nil
	}

	vals, err := pc.query.GetRawCounterArray(pc.handle)
	if err != nil {
		if IsIgnorableError(err) {
			if pc.logger != nil {
				pc.logger.Debug("Transient error scraping raw performance counter", zap.String("counter", pc.path), zap.Error(err))
			}
			return nil, err
		}

		return nil, fmt.Errorf("failed to get raw data for performance counter '%s': %w", pc.path, err)
	}

	vals = cleanupScrapedValues(vals, pc.aggregationName, pc.includeAggregationInstance)
	return vals, nil
}

func (pc *perfCounter) ScrapeRawValue(rawValue *int64) (bool, error) {
	*rawValue = 0
	hasData, err := pc.collectDataForScrape()
	if err != nil {
		return false, err
	}
	if !hasData {
		return false, nil
	}

	*rawValue, err = pc.query.GetRawCounterValue(pc.handle)
	if err != nil {
		if IsIgnorableError(err) {
			if pc.logger != nil {
				pc.logger.Debug("Transient error scraping raw performance counter value", zap.String("counter", pc.path), zap.Error(err))
			}
			return false, err
		}

		return false, fmt.Errorf("failed to get raw data for performance counter '%s': %w", pc.path, err)
	}

	return true, nil
}

// IsIgnorableError checks if an error is a transient PDH error that can be safely ignored.
func IsIgnorableError(err error) bool {
	var pdhErr *win_perf_counters.PdhError
	if errors.As(err, &pdhErr) && (pdhErr.ErrorCode == win_perf_counters.PDH_INVALID_DATA || pdhErr.ErrorCode == win_perf_counters.PDH_NO_DATA || pdhErr.ErrorCode == win_perf_counters.PDH_CALC_NEGATIVE_DENOMINATOR) {
		return true
	}
	type ignorable interface {
		IsIgnorable() bool
	}
	var ignErr ignorable
	if errors.As(err, &ignErr) {
		return ignErr.IsIgnorable()
	}
	return false
}

// ExpandWildCardPath examines the local computer and returns those counter paths that match the given counter path which contains wildcard characters.
func ExpandWildCardPath(counterPath string) ([]string, error) {
	return expandWildCardPath(counterPath, win_perf_counters.ExpandWildCardPath, sharedPdhRefresher.refresh)
}

// expandWildCardPath retries the expansion once after a PDH object cache
// refresh when it fails with PDH_CSTATUS_NO_OBJECT, mirroring the recovery
// applied to counter queries in initQuery. Other errors are returned
// unchanged and do not trigger a refresh.
func expandWildCardPath(counterPath string, expand func(string) ([]string, error), refresh func()) ([]string, error) {
	paths, err := expand(counterPath)
	if err != nil && isPdhNoObjectError(err) {
		refresh()
		return expand(counterPath)
	}
	return paths, err
}

// isPdhNoObjectError reports whether err is a PDH_CSTATUS_NO_OBJECT failure,
// which indicates the counter object is missing from PDH's cached object list.
func isPdhNoObjectError(err error) bool {
	var pdhErr *win_perf_counters.PdhError
	return errors.As(err, &pdhErr) && pdhErr.ErrorCode == win_perf_counters.PDH_CSTATUS_NO_OBJECT
}

func getInstanceName(ctr any) string {
	switch v := ctr.(type) {
	case win_perf_counters.CounterValue:
		return v.InstanceName
	case win_perf_counters.RawCounterValue:
		return v.InstanceName
	default:
		panic(fmt.Sprintf("unexpected type %T", v))
	}
}

func setInstanceName(ctr any, name string) {
	switch v := ctr.(type) {
	case *win_perf_counters.CounterValue:
		v.InstanceName = name
	case *win_perf_counters.RawCounterValue:
		v.InstanceName = name
	default:
		panic(fmt.Sprintf("unexpected type %T", v))
	}
}

// cleanupScrapedValues handles instance name collisions and standardizes names.
// It cleans up the list in-place to avoid unnecessary copies.
func cleanupScrapedValues[C CounterValue | RawCounterValue](vals []C, aggregationName string, includeAggregationInstance bool) []C {
	if len(vals) == 0 {
		return vals
	}

	// If there is only one aggregation instance, clear the instance name.
	if !includeAggregationInstance && len(vals) == 1 && getInstanceName(vals[0]) == aggregationName {
		setInstanceName(&vals[0], "")
		return vals
	}

	occurrences := map[string]int{}
	aggregationIndex := -1

	for i := range vals {
		instanceName := getInstanceName(vals[i])

		if !includeAggregationInstance && instanceName == aggregationName {
			// Remember if the aggregation instance was present.
			aggregationIndex = i
		}

		if n, ok := occurrences[instanceName]; ok {
			// Append indices to duplicate instance names.
			occurrences[instanceName]++
			setInstanceName(&vals[i], fmt.Sprintf("%s#%d", instanceName, n))
		} else {
			occurrences[instanceName] = 1
		}
	}

	// Remove the aggregation instance, as it can be computed with an aggregation.
	if aggregationIndex >= 0 {
		return removeItemAt(vals, aggregationIndex)
	}

	return vals
}

func removeItemAt[C CounterValue | RawCounterValue](vals []C, idx int) []C {
	vals[idx] = vals[len(vals)-1]
	var zeroValue C
	vals[len(vals)-1] = zeroValue
	return vals[:len(vals)-1]
}

func (pc *perfCounter) collectDataForScrape() (bool, error) {
	if err := pc.query.CollectData(); err != nil {
		if pc.logger != nil && IsIgnorableError(err) {
			pc.logger.Debug("Transient error collecting data for performance counter", zap.String("counter", pc.path), zap.Error(err))
		}

		var pdhErr *win_perf_counters.PdhError
		if !errors.As(err, &pdhErr) || pdhErr.ErrorCode != win_perf_counters.PDH_NO_DATA {
			return false, fmt.Errorf("failed to collect data for performance counter '%s': %w", pc.path, err)
		}

		// No data is available for the counter, so no error but also no data
		return false, nil
	}

	return true, nil
}
