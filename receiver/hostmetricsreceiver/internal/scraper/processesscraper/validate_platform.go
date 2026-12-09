// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package processesscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/processesscraper"

import (
	"go.uber.org/zap"
)

// validatePlatformEnabledMetrics disables metrics that are not supported on this platform
// and logs a warning once so the user can correct their config.
//
// Hand-written fallback pending mdatagen `supported_os` annotation support.
// See https://github.com/open-telemetry/opentelemetry-collector/issues/15020;
// replace this with the generated equivalent once it lands.
func validatePlatformEnabledMetrics(cfg *Config, logger *zap.Logger, countSupported, createdSupported bool) {
	if !countSupported && cfg.MetricsBuilderConfig.Metrics.SystemProcessesCount.Enabled {
		logger.Warn("system.processes.count is only supported on Linux, macOS, FreeBSD and OpenBSD; disabling metric on this platform")
		cfg.MetricsBuilderConfig.Metrics.SystemProcessesCount.Enabled = false
	}
	if !createdSupported && cfg.MetricsBuilderConfig.Metrics.SystemProcessesCreated.Enabled {
		logger.Warn("system.processes.created is only supported on Linux and OpenBSD; disabling metric on this platform")
		cfg.MetricsBuilderConfig.Metrics.SystemProcessesCreated.Enabled = false
	}
}
