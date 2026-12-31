// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pagingscraper

import (
	"context"
	"errors"
	"math"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/scraper/scrapertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/pagingscraper/internal/metadata"
)

func TestScrape(t *testing.T) {
	type testCase struct {
		name              string
		config            *Config
		expectedStartTime pcommon.Timestamp
		initializationErr string
		mutateScraper     func(*pagingScraper)
	}

	config := metadata.NewDefaultMetricsBuilderConfig()
	config.Metrics.SystemPagingUtilization.Enabled = true

	testCases := []testCase{
		{
			name:   "Standard",
			config: &Config{MetricsBuilderConfig: config},
		},
		{
			name:   "Standard with direction removed",
			config: &Config{MetricsBuilderConfig: config},
		},
		{
			name:   "Validate Start Time",
			config: &Config{MetricsBuilderConfig: config},
			mutateScraper: func(s *pagingScraper) {
				s.bootTime = func(context.Context) (uint64, error) { return 100, nil }
			},
			expectedStartTime: 100 * 1e9,
		},
		{
			name:   "Boot Time Error",
			config: &Config{MetricsBuilderConfig: config},
			mutateScraper: func(s *pagingScraper) {
				s.bootTime = func(context.Context) (uint64, error) { return 0, errors.New("err1") }
			},
			initializationErr: "err1",
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			scraper := newPagingScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), test.config)
			if test.mutateScraper != nil {
				test.mutateScraper(scraper)
			}

			err := scraper.start(t.Context(), componenttest.NewNopHost())
			if test.initializationErr != "" {
				assert.EqualError(t, err, test.initializationErr)
				return
			}
			require.NoError(t, err, "Failed to initialize paging scraper: %v", err)

			md, err := scraper.scrape(t.Context())
			require.NoError(t, err)
			metrics := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()

			pageFiles, err := getPageFileStats()
			require.NoError(t, err)
			// Usage and utilization are not emitted on a host without swap space or a paging file.
			hasPageFile := len(pageFiles) > 0
			expectedMetrics := 2
			if hasPageFile {
				expectedMetrics = 4
			}
			assert.Equal(t, expectedMetrics, md.MetricCount())

			var pagingUsageMetricIdx, pagingUtilizationMetricIdx, pagingOperationsMetricIdx, pagingFaultsMetricIdx int
			for i := 0; i < metrics.Len(); i++ {
				metric := metrics.At(i)
				switch metric.Name() {
				case "system.paging.faults":
					pagingFaultsMetricIdx = i
				case "system.paging.operations":
					pagingOperationsMetricIdx = i
				case "system.paging.usage":
					pagingUsageMetricIdx = i
				case "system.paging.utilization":
					pagingUtilizationMetricIdx = i
				default:
					assert.Fail(t, "Unexpected metric found", metric.Name())
				}
			}

			// This test historically ensured that some metrics had the same timestamp, keeping this legacy behavior.

			assertPageFaultsMetricValid(t, metrics.At(pagingFaultsMetricIdx), test.expectedStartTime)

			assertPagingOperationsMetricValid(t, []pmetric.Metric{metrics.At(pagingOperationsMetricIdx)},
				test.expectedStartTime, false)

			if hasPageFile {
				internal.AssertSameTimeStampForMetrics(t, metrics, pagingUsageMetricIdx, pagingUsageMetricIdx+2)
				assertPagingUsageMetricValid(t, metrics.At(pagingUsageMetricIdx))
				assertPagingUtilizationMetricValid(t, metrics.At(pagingUtilizationMetricIdx))
			}
			if runtime.GOOS != "windows" {
				// On Windows, page faults do not have the same timestamp as paging operations
				internal.AssertSameTimeStampForMetrics(t, metrics, pagingFaultsMetricIdx, pagingFaultsMetricIdx+2)
			}
		})
	}
}

func assertPagingUsageMetricValid(t *testing.T, hostPagingUsageMetric pmetric.Metric) {
	expected := pmetric.NewMetric()
	expected.SetName("system.paging.usage")
	expected.SetDescription("Swap (unix) or pagefile (windows) usage.")
	expected.SetUnit("By")
	expected.SetEmptySum()
	internal.AssertDescriptorEqual(t, expected, hostPagingUsageMetric)

	// Expect a used and a free datapoint per device.
	require.GreaterOrEqual(t, hostPagingUsageMetric.Sum().DataPoints().Len(), 2)
	for _, dp := range hostPagingUsageMetric.Sum().DataPoints().All() {
		state, _ := dp.Attributes().Get("state")
		assert.NotEqual(t, metadata.AttributeStateCached.String(), state.Str())
	}
	internal.AssertSumMetricHasAttributeValue(t, hostPagingUsageMetric, 0, "state",
		pcommon.NewValueStr(metadata.AttributeStateUsed.String()))
	internal.AssertSumMetricHasAttributeValue(t, hostPagingUsageMetric, 1, "state",
		pcommon.NewValueStr(metadata.AttributeStateFree.String()))

	// on Windows and Linux, also expect the page file device name label
	if runtime.GOOS == "windows" || runtime.GOOS == "linux" {
		internal.AssertSumMetricHasAttribute(t, hostPagingUsageMetric, 0, "device")
		internal.AssertSumMetricHasAttribute(t, hostPagingUsageMetric, 1, "device")
	}
}

func assertPagingUtilizationMetricValid(t *testing.T, hostPagingUtilizationMetric pmetric.Metric) {
	expected := pmetric.NewMetric()
	expected.SetName("system.paging.utilization")
	expected.SetDescription("Swap (unix) or pagefile (windows) utilization.")
	expected.SetUnit("1")
	expected.SetEmptyGauge()
	internal.AssertDescriptorEqual(t, expected, hostPagingUtilizationMetric)

	// Expect a used and a free datapoint per device.
	require.GreaterOrEqual(t, hostPagingUtilizationMetric.Gauge().DataPoints().Len(), 2)
	for _, dp := range hostPagingUtilizationMetric.Gauge().DataPoints().All() {
		state, _ := dp.Attributes().Get("state")
		assert.NotEqual(t, metadata.AttributeStateCached.String(), state.Str())
		assert.False(t, math.IsNaN(dp.DoubleValue()))
	}
	internal.AssertGaugeMetricHasAttributeValue(t, hostPagingUtilizationMetric, 0, "state",
		pcommon.NewValueStr(metadata.AttributeStateUsed.String()))
	internal.AssertGaugeMetricHasAttributeValue(t, hostPagingUtilizationMetric, 1, "state",
		pcommon.NewValueStr(metadata.AttributeStateFree.String()))

	// on Windows and Linux, also expect the page file device name label
	if runtime.GOOS == "windows" || runtime.GOOS == "linux" {
		internal.AssertGaugeMetricHasAttribute(t, hostPagingUtilizationMetric, 0, "device")
		internal.AssertGaugeMetricHasAttribute(t, hostPagingUtilizationMetric, 1, "device")
	}
}

func assertPagingOperationsMetricValid(t *testing.T, pagingMetric []pmetric.Metric, startTime pcommon.Timestamp, removeAttribute bool) {
	type test struct {
		name        string
		description string
		unit        string
	}

	tests := []test{
		{
			name:        "system.paging.operations",
			description: "The number of paging operations.",
			unit:        "{operations}",
		},
	}

	for idx, tt := range tests {
		expected := pmetric.NewMetric()
		expected.SetName(tt.name)
		expected.SetDescription(tt.description)
		expected.SetUnit(tt.unit)
		expected.SetEmptySum()
		internal.AssertDescriptorEqual(t, expected, pagingMetric[idx])

		if startTime != 0 {
			internal.AssertSumMetricStartTimeEquals(t, pagingMetric[idx], startTime)
		}

		expectedDataPoints := 4
		if runtime.GOOS == "windows" {
			expectedDataPoints = 2
		}
		if removeAttribute {
			expectedDataPoints /= 2
		}

		assert.Equal(t, expectedDataPoints, pagingMetric[idx].Sum().DataPoints().Len())

		if removeAttribute {
			internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 0, "type",
				pcommon.NewValueStr(metadata.AttributeTypeMajor.String()))
			if runtime.GOOS != "windows" {
				internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 1, "type",
					pcommon.NewValueStr(metadata.AttributeTypeMinor.String()))
			}
		} else {
			internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 0, "type",
				pcommon.NewValueStr(metadata.AttributeTypeMajor.String()))
			internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 0, "direction",
				pcommon.NewValueStr(metadata.AttributeDirectionPageIn.String()))
			internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 1, "type",
				pcommon.NewValueStr(metadata.AttributeTypeMajor.String()))
			internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 1, "direction",
				pcommon.NewValueStr(metadata.AttributeDirectionPageOut.String()))
			if runtime.GOOS != "windows" {
				internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 2, "type",
					pcommon.NewValueStr(metadata.AttributeTypeMinor.String()))
				internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 2, "direction",
					pcommon.NewValueStr(metadata.AttributeDirectionPageIn.String()))
				internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 3, "type",
					pcommon.NewValueStr(metadata.AttributeTypeMinor.String()))
				internal.AssertSumMetricHasAttributeValue(t, pagingMetric[idx], 3, "direction",
					pcommon.NewValueStr(metadata.AttributeDirectionPageOut.String()))
			}
		}
	}
}

func assertPageFaultsMetricValid(t *testing.T, pageFaultsMetric pmetric.Metric, startTime pcommon.Timestamp) {
	expected := pmetric.NewMetric()
	expected.SetName("system.paging.faults")
	expected.SetDescription("The number of page faults.")
	expected.SetUnit("{faults}")
	expected.SetEmptySum()
	internal.AssertDescriptorEqual(t, expected, pageFaultsMetric)

	if startTime != 0 {
		internal.AssertSumMetricStartTimeEquals(t, pageFaultsMetric, startTime)
	}

	assert.Equal(t, 2, pageFaultsMetric.Sum().DataPoints().Len())
	internal.AssertSumMetricHasAttributeValue(t, pageFaultsMetric, 0, "type",
		pcommon.NewValueStr(metadata.AttributeTypeMajor.String()))
	internal.AssertSumMetricHasAttributeValue(t, pageFaultsMetric, 1, "type",
		pcommon.NewValueStr(metadata.AttributeTypeMinor.String()))
}
