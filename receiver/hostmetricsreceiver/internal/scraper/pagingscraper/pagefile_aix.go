// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build aix

package pagingscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/pagingscraper"

import (
	"fmt"

	"github.com/shirou/gopsutil/v4/mem"
)

func getPageFileStats() ([]*pageFileStats, error) {
	vmem, err := mem.VirtualMemory()
	if err != nil {
		return nil, err
	}

	return pageFileStatsFromSwap(vmem.SwapTotal, vmem.SwapFree)
}

func pageFileStatsFromSwap(totalBytes, freeBytes uint64) ([]*pageFileStats, error) {
	if freeBytes > totalBytes {
		return nil, fmt.Errorf("swap free bytes (%d) exceed total bytes (%d)", freeBytes, totalBytes)
	}
	if totalBytes == 0 {
		return nil, nil
	}

	return []*pageFileStats{{
		usedBytes:  totalBytes - freeBytes,
		freeBytes:  freeBytes,
		totalBytes: totalBytes,
	}}, nil
}
