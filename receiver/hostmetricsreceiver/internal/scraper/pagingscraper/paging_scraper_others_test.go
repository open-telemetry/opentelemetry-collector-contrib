// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package pagingscraper

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/shirou/gopsutil/v4/mem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.opentelemetry.io/collector/scraper/scrapertest"

	hostmetricsmetadata "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/pagingscraper/internal/metadata"
)

func TestScrape_FixedLinuxPagingUnitsFeatureGate(t *testing.T) {
	gate := hostmetricsmetadata.ReceiverHostMetricsUseFixedLinuxPagingUnitsFeatureGate

	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			prev := gate.IsEnabled()
			require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
			t.Cleanup(func() {
				require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), prev))
			})

			var optIn any
			scraper := newPagingScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), &Config{})
			scraper.getPageFileStats = func() ([]*pageFileStats, error) { return nil, nil }
			scraper.swapMemory = func(ctx context.Context) (*mem.SwapMemoryStat, error) {
				optIn = ctx.Value(mem.WillBeDeletedOptInLinuxSwapVmstatUnits)
				return &mem.SwapMemoryStat{}, nil
			}
			require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))

			_, err := scraper.scrape(t.Context())
			require.NoError(t, err)

			if enabled {
				assert.Equal(t, true, optIn)
			} else {
				assert.Nil(t, optIn)
			}
		})
	}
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
