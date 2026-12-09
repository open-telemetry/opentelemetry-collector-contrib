// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build freebsd || openbsd || darwin || aix || solaris

package cpuscraper

import (
	"fmt"
	"testing"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/scraper/scrapertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/cpuscraper/internal/metadata"
)

func TestCPUInfosFromStats(t *testing.T) {
	tests := []struct {
		name    string
		stats   []cpu.InfoStat
		logical int
		want    []cpuInfo
	}{
		{name: "no info", logical: 2},
		{name: "one entry for the system", stats: []cpu.InfoStat{{Mhz: 2400}}, logical: 2, want: []cpuInfo{{frequency: 2400, processor: 0}, {frequency: 2400, processor: 1}}},
		{name: "one entry per package", stats: []cpu.InfoStat{{Mhz: 3000}, {Mhz: 3000}}, logical: 4, want: []cpuInfo{{frequency: 3000, processor: 0}, {frequency: 3000, processor: 1}, {frequency: 3000, processor: 2}, {frequency: 3000, processor: 3}}},
		{name: "no logical count", stats: []cpu.InfoStat{{Mhz: 2400}}},
		{name: "no frequency reported", stats: []cpu.InfoStat{{Mhz: 0}}, logical: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, cpuInfosFromStats(tt.stats, tt.logical))
		})
	}
}

func TestScrape_CpuFrequency(t *testing.T) {
	cfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg.Metrics.SystemCPUTime.Enabled = false
	cfg.Metrics.SystemCPULogicalCount.Enabled = false
	cfg.Metrics.SystemCPUFrequency.Enabled = true

	scraper := newCPUScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), &Config{MetricsBuilderConfig: cfg})
	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))

	md, err := scraper.scrape(t.Context())
	require.NoError(t, err)

	logical, err := cpu.Counts(true)
	require.NoError(t, err)
	stats, err := cpu.Info()
	require.NoError(t, err)
	require.NotEmpty(t, stats)
	if stats[0].Mhz <= 0 {
		// When gopsutil reports no frequency, the metric has no data points.
		require.Equal(t, 0, md.MetricCount())
		return
	}
	require.Equal(t, 1, md.MetricCount())
	metric := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	expected := pmetric.NewMetric()
	expected.SetName("system.cpu.frequency")
	expected.SetDescription("Current frequency of the CPU core in Hz.")
	expected.SetUnit("Hz")
	expected.SetEmptyGauge()
	internal.AssertDescriptorEqual(t, expected, metric)
	dps := metric.Gauge().DataPoints()
	require.Equal(t, logical, dps.Len())
	for i := 0; i < dps.Len(); i++ {
		assert.Positive(t, dps.At(i).DoubleValue())
		c, ok := dps.At(i).Attributes().Get("cpu")
		require.True(t, ok)
		assert.Equal(t, fmt.Sprintf("cpu%d", i), c.Str())
	}
}
