// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package pagingscraper

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/shirou/gopsutil/v4/mem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.opentelemetry.io/collector/scraper/scrapertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/pagingscraper/internal/metadata"
)

func TestScrape_NonLinuxPagingCounts(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("gopsutil reports bytes on Linux, see TestScrape_LinuxPagingCounts")
	}

	swapMemory := func(context.Context) (*mem.SwapMemoryStat, error) {
		return &mem.SwapMemoryStat{Sin: 3, Sout: 4, PgIn: 5, PgOut: 6, PgFault: 107, PgMajFault: 7}, nil
	}

	assertPagingCounts(t, swapMemory, map[string]int64{
		"system.paging.operations/major/page_in":  3,
		"system.paging.operations/major/page_out": 4,
		"system.paging.operations/minor/page_in":  5,
		"system.paging.operations/minor/page_out": 6,
		"system.paging.faults/major":              7,
		"system.paging.faults/minor":              100,
	})
}

// assertPagingCounts scrapes and compares the paging counters, keyed by metric name, type and direction.
// A nil swapMemory uses the real one.
func assertPagingCounts(t *testing.T, swapMemory func(context.Context) (*mem.SwapMemoryStat, error), expected map[string]int64) {
	t.Helper()

	scraper := newPagingScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()})
	scraper.bootTime = func(context.Context) (uint64, error) { return 100, nil }
	scraper.getPageFileStats = func() ([]*pageFileStats, error) { return nil, nil }
	if swapMemory != nil {
		scraper.swapMemory = swapMemory
	}
	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))

	md, err := scraper.scrape(t.Context())
	require.NoError(t, err)

	got := map[string]int64{}
	for _, metric := range md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().All() {
		for _, dp := range metric.Sum().DataPoints().All() {
			key := metric.Name()
			for _, attr := range []string{"type", "direction"} {
				if value, ok := dp.Attributes().Get(attr); ok {
					key += "/" + value.Str()
				}
			}
			got[key] = dp.IntValue()
		}
	}
	assert.Equal(t, expected, got)
}

func TestScrape_Errors(t *testing.T) {
	type testCase struct {
		name              string
		virtualMemoryFunc func() ([]*pageFileStats, error)
		swapMemoryFunc    func(context.Context) (*mem.SwapMemoryStat, error)
		expectedError     string
		expectedErrCount  int
	}

	testCases := []testCase{
		{
			name:              "virtualMemoryError",
			virtualMemoryFunc: func() ([]*pageFileStats, error) { return nil, errors.New("err1") },
			expectedError:     "failed to read page file stats: err1",
			expectedErrCount:  pagingUsageMetricsLen,
		},
		{
			name:             "swapMemoryError",
			swapMemoryFunc:   func(context.Context) (*mem.SwapMemoryStat, error) { return nil, errors.New("err2") },
			expectedError:    "failed to read swap info: err2",
			expectedErrCount: pagingMetricsLen,
		},
		{
			name:              "multipleErrors",
			virtualMemoryFunc: func() ([]*pageFileStats, error) { return nil, errors.New("err1") },
			swapMemoryFunc:    func(context.Context) (*mem.SwapMemoryStat, error) { return nil, errors.New("err2") },
			expectedError:     "failed to read page file stats: err1; failed to read swap info: err2",
			expectedErrCount:  pagingUsageMetricsLen + pagingMetricsLen,
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			scraper := newPagingScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), &Config{})
			if test.virtualMemoryFunc != nil {
				scraper.getPageFileStats = test.virtualMemoryFunc
			}
			if test.swapMemoryFunc != nil {
				scraper.swapMemory = test.swapMemoryFunc
			}

			err := scraper.start(t.Context(), componenttest.NewNopHost())
			require.NoError(t, err, "Failed to initialize paging scraper: %v", err)

			_, err = scraper.scrape(t.Context())
			assert.EqualError(t, err, test.expectedError)

			isPartial := scrapererror.IsPartialScrapeError(err)
			assert.True(t, isPartial)
			if isPartial {
				var scraperErr scrapererror.PartialScrapeError
				require.ErrorAs(t, err, &scraperErr)
				assert.Equal(t, test.expectedErrCount, scraperErr.Failed)
			}
		})
	}
}
