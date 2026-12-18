// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package processscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/processscraper"

import (
	"go.uber.org/zap"
)

// disableUnsupportedDiskMetrics disables the disk metrics that the given OS cannot report
// and logs a warning once so the user can correct their config.
func disableUnsupportedDiskMetrics(goos string, cfg *Config, logger *zap.Logger) {
	if goos != "freebsd" {
		return
	}
	// FreeBSD only counts block operations per process, not bytes.
	metrics := &cfg.MetricsBuilderConfig.Metrics
	if metrics.ProcessDiskIo.Enabled {
		logger.Warn("process.disk.io is not supported on FreeBSD; disabling metric on this platform")
		metrics.ProcessDiskIo.Enabled = false
	}
	if metrics.ProcessDiskIoV1.Enabled {
		logger.Warn("process.disk.io@v1 is not supported on FreeBSD; disabling metric on this platform")
		metrics.ProcessDiskIoV1.Enabled = false
	}
}
