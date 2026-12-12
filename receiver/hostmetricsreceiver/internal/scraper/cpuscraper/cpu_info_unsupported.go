// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !freebsd && !openbsd && !darwin && !aix && !solaris

package cpuscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/cpuscraper"

// getCPUInfo reports no CPU frequency. On NetBSD, gopsutil's cpu.Info fails on hosts that don't
// expose machdep.dmi.processor-version, which would fail every scrape with frequency enabled.
func (*cpuScraper) getCPUInfo() ([]cpuInfo, error) {
	return nil, nil
}
