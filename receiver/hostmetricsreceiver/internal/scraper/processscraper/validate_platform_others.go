// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !windows

package processscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/processscraper"

import (
	"runtime"

	"go.uber.org/zap"
)

// validatePlatformEnabledMetrics disables metrics that are not supported on this platform
// and logs a warning once so the user can correct their config.
//
// Hand-written fallback pending mdatagen `supported_os` annotation support.
// See https://github.com/open-telemetry/opentelemetry-collector/issues/15020;
// replace this with the generated equivalent once it lands.
func validatePlatformEnabledMetrics(cfg *Config, logger *zap.Logger) {
	if cfg.MetricsBuilderConfig.Metrics.ProcessContextSwitches.Enabled {
		logger.Warn("process.context_switches is only supported on Linux; disabling metric on this platform")
		cfg.MetricsBuilderConfig.Metrics.ProcessContextSwitches.Enabled = false
	}
	if cfg.MetricsBuilderConfig.Metrics.ProcessPagingFaults.Enabled {
		logger.Warn("process.paging.faults is only supported on Linux; disabling metric on this platform")
		cfg.MetricsBuilderConfig.Metrics.ProcessPagingFaults.Enabled = false
	}
	if cfg.MetricsBuilderConfig.Metrics.ProcessSignalsPending.Enabled {
		logger.Warn("process.signals_pending is only supported on Linux; disabling metric on this platform")
		cfg.MetricsBuilderConfig.Metrics.ProcessSignalsPending.Enabled = false
	}
	if cfg.MetricsBuilderConfig.Metrics.ProcessHandles.Enabled {
		logger.Warn("process.handles is only supported on Windows; disabling metric on this platform")
		cfg.MetricsBuilderConfig.Metrics.ProcessHandles.Enabled = false
	}
	disableUnsupportedDiskMetrics(runtime.GOOS, cfg, logger)
}
