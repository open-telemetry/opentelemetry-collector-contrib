// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filesystemscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/filesystemscraper"

import (
	"go.uber.org/zap"
)

// validatePlatformEnabledMetrics disables metrics that are not supported on this platform
// and logs a warning once so the user can correct their config.
//
// Hand-written fallback pending mdatagen `supported_os` annotation support.
// See https://github.com/open-telemetry/opentelemetry-collector/issues/15020;
// replace this with the generated equivalent once it lands.
func validatePlatformEnabledMetrics(cfg *Config, logger *zap.Logger, inodesSupported bool) {
	if !inodesSupported && cfg.MetricsBuilderConfig.Metrics.SystemFilesystemInodesUsage.Enabled {
		logger.Warn("system.filesystem.inodes.usage is only supported on Linux, macOS, FreeBSD, OpenBSD, NetBSD, Solaris and AIX; disabling metric on this platform")
		cfg.MetricsBuilderConfig.Metrics.SystemFilesystemInodesUsage.Enabled = false
	}
}
