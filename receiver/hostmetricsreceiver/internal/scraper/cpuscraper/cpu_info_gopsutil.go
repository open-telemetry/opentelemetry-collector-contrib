// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build freebsd || openbsd || darwin || aix || solaris

package cpuscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/cpuscraper"

import (
	"github.com/shirou/gopsutil/v4/cpu"
	"go.opentelemetry.io/collector/scraper/scrapererror"
)

func (*cpuScraper) getCPUInfo() ([]cpuInfo, error) {
	stats, err := cpu.Info()
	if err != nil {
		return nil, scrapererror.NewPartialScrapeError(err, metricsLen)
	}
	logical, err := cpu.Counts(true)
	if err != nil {
		return nil, scrapererror.NewPartialScrapeError(err, metricsLen)
	}
	return cpuInfosFromStats(stats, logical), nil
}

// cpuInfosFromStats returns one cpuInfo per logical CPU. On these platforms gopsutil reports one
// clock rate for the system or for each physical package, not for each logical CPU, so every
// logical CPU gets the frequency of the first entry. It returns nil when no frequency is reported.
func cpuInfosFromStats(stats []cpu.InfoStat, logical int) []cpuInfo {
	if len(stats) == 0 || stats[0].Mhz <= 0 {
		return nil
	}
	var cpuInfos []cpuInfo
	for i := range logical {
		cpuInfos = append(cpuInfos, cpuInfo{frequency: stats[0].Mhz, processor: uint(i)})
	}
	return cpuInfos
}
