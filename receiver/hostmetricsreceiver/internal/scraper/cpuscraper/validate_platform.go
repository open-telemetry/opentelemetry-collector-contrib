// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cpuscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/cpuscraper"

import "go.uber.org/zap"

// frequencySupported lists the operating systems where the scraper records system.cpu.frequency.
var frequencySupported = map[string]bool{
	"linux":   true,
	"freebsd": true,
	"openbsd": true,
	"darwin":  true,
	"aix":     true,
	"solaris": true,
	"illumos": true,
}

// validatePlatformEnabledMetrics disables metrics that are not supported on the given OS
// and logs a warning once so the user can correct their config.
//
// On AIX builds without cgo, gopsutil reads CPU times from sar, which reports percentages
// of a sampling interval instead of cumulative seconds, so the time metrics are disabled there.
//
// Hand-written fallback pending mdatagen `supported_os` annotation support.
// See https://github.com/open-telemetry/opentelemetry-collector/issues/15020;
// replace this with the generated equivalent once it lands.
func validatePlatformEnabledMetrics(goos string, cgo bool, cfg *Config, logger *zap.Logger) {
	m := &cfg.MetricsBuilderConfig.Metrics
	if !frequencySupported[goos] && m.SystemCPUFrequency.Enabled {
		logger.Warn("system.cpu.frequency is not supported on " + goos + "; disabling metric on this platform")
		m.SystemCPUFrequency.Enabled = false
	}
	if goos == "aix" && !cgo {
		for _, metric := range []struct {
			name    string
			enabled *bool
		}{
			{"system.cpu.time", &m.SystemCPUTime.Enabled},
			{"system.cpu.utilization", &m.SystemCPUUtilization.Enabled},
		} {
			if *metric.enabled {
				logger.Warn(metric.name + " is not supported on AIX builds without cgo; disabling metric on this platform")
				*metric.enabled = false
			}
		}
	}
}
