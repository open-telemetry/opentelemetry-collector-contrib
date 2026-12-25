// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build freebsd || openbsd || netbsd || solaris

package pagingscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/pagingscraper"

import (
	"errors"
	"os/exec"
	"runtime"

	"github.com/shirou/gopsutil/v4/mem"
)

func getPageFileStats() ([]*pageFileStats, error) {
	return pageFileStatsFromSwapDevices(mem.SwapDevices())
}

func pageFileStatsFromSwapDevices(devices []*mem.SwapDevice, err error) ([]*pageFileStats, error) {
	// Without swap devices, swapctl (OpenBSD and NetBSD) and swap (Solaris and illumos) exit with 1.
	// On FreeBSD, swapctl exits with 0 in that case, and with 1 only on errors.
	var exitErr *exec.ExitError
	if runtime.GOOS != "freebsd" && errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var stats []*pageFileStats
	for _, device := range devices {
		totalBytes := device.UsedBytes + device.FreeBytes
		// OpenBSD and NetBSD list a "Total" row when there are several devices, which gopsutil returns as a device.
		if totalBytes == 0 || device.Name == "Total" {
			continue
		}
		stats = append(stats, &pageFileStats{
			deviceName: device.Name,
			usedBytes:  device.UsedBytes,
			freeBytes:  device.FreeBytes,
			totalBytes: totalBytes,
		})
	}
	return stats, nil
}
