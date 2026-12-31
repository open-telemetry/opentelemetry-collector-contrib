// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows && !linux && !aix && !freebsd && !openbsd && !netbsd && !solaris

package pagingscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/pagingscraper"

import "github.com/shirou/gopsutil/v4/mem"

func getPageFileStats() ([]*pageFileStats, error) {
	// mem.SwapDevices is not implemented on these platforms, so report the total without a device name.
	swap, err := mem.SwapMemory()
	if err != nil {
		return nil, err
	}
	if swap.Total == 0 {
		return nil, nil
	}

	return []*pageFileStats{{
		usedBytes:  swap.Used,
		freeBytes:  swap.Free,
		totalBytes: swap.Total,
	}}, nil
}
