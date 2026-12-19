// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package memoryscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/memoryscraper"

import (
	"go.uber.org/zap"
)

// inactiveMemoryPlatforms lists the platforms other than Linux where gopsutil measures inactive memory.
// Elsewhere it leaves the value unset, so the inactive state is not recorded.
var inactiveMemoryPlatforms = map[string]bool{"darwin": true, "freebsd": true, "openbsd": true, "netbsd": true}

// validatePlatformEnabledMetrics disables metrics that are not supported on the given OS
// and logs a warning once so the user can correct their config.
//
// Hand-written fallback pending mdatagen `supported_os` annotation support.
// See https://github.com/open-telemetry/opentelemetry-collector/issues/15020;
// replace this with the generated equivalent once it lands.
func validatePlatformEnabledMetrics(goos string, cfg *Config, logger *zap.Logger) {
	// Android matches the linux build tag, so the Linux scraper records these metrics there too.
	if goos == "linux" || goos == "android" {
		return
	}
	m := &cfg.MetricsBuilderConfig.Metrics
	linuxOnly := []struct {
		name    string
		enabled *bool
	}{
		{"system.linux.memory.available", &m.SystemLinuxMemoryAvailable.Enabled},
		{"system.linux.memory.dirty", &m.SystemLinuxMemoryDirty.Enabled},
		{"system.memory.linux.hugepages.limit", &m.SystemMemoryLinuxHugepagesLimit.Enabled},
		{"system.memory.linux.hugepages.page_size", &m.SystemMemoryLinuxHugepagesPageSize.Enabled},
		{"system.memory.linux.hugepages.reserved", &m.SystemMemoryLinuxHugepagesReserved.Enabled},
		{"system.memory.linux.hugepages.surplus", &m.SystemMemoryLinuxHugepagesSurplus.Enabled},
		{"system.memory.linux.hugepages.usage", &m.SystemMemoryLinuxHugepagesUsage.Enabled},
		{"system.memory.linux.hugepages.utilization", &m.SystemMemoryLinuxHugepagesUtilization.Enabled},
		{"system.memory.linux.shared", &m.SystemMemoryLinuxShared.Enabled},
	}
	for _, metric := range linuxOnly {
		if *metric.enabled {
			logger.Warn(metric.name + " is only supported on Linux; disabling metric on this platform")
			*metric.enabled = false
		}
	}
}
