// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package memoryscraper

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/memoryscraper/internal/metadata"
)

// linuxOnlyMetricToggles returns the enabled flag of every metric that only Linux records, keyed by metric name.
func linuxOnlyMetricToggles(m *metadata.MetricsConfig) map[string]*bool {
	return map[string]*bool{
		"system.linux.memory.available":             &m.SystemLinuxMemoryAvailable.Enabled,
		"system.linux.memory.dirty":                 &m.SystemLinuxMemoryDirty.Enabled,
		"system.memory.linux.hugepages.limit":       &m.SystemMemoryLinuxHugepagesLimit.Enabled,
		"system.memory.linux.hugepages.page_size":   &m.SystemMemoryLinuxHugepagesPageSize.Enabled,
		"system.memory.linux.hugepages.reserved":    &m.SystemMemoryLinuxHugepagesReserved.Enabled,
		"system.memory.linux.hugepages.surplus":     &m.SystemMemoryLinuxHugepagesSurplus.Enabled,
		"system.memory.linux.hugepages.usage":       &m.SystemMemoryLinuxHugepagesUsage.Enabled,
		"system.memory.linux.hugepages.utilization": &m.SystemMemoryLinuxHugepagesUtilization.Enabled,
		"system.memory.linux.shared":                &m.SystemMemoryLinuxShared.Enabled,
	}
}

func TestValidatePlatformEnabledMetrics(t *testing.T) {
	for _, goos := range []string{"linux", "android", "windows", "darwin", "freebsd", "openbsd", "netbsd", "aix", "solaris"} {
		for name := range linuxOnlyMetricToggles(&metadata.MetricsConfig{}) {
			t.Run(goos+"/"+name, func(t *testing.T) {
				core, logs := observer.New(zap.WarnLevel)
				cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
				*linuxOnlyMetricToggles(&cfg.MetricsBuilderConfig.Metrics)[name] = true

				validatePlatformEnabledMetrics(goos, cfg, zap.New(core))

				enabled := *linuxOnlyMetricToggles(&cfg.MetricsBuilderConfig.Metrics)[name]
				if goos == "linux" || goos == "android" {
					assert.True(t, enabled, "%s should stay enabled on %s", name, goos)
					assert.Equal(t, 0, logs.Len())
					return
				}
				assert.False(t, enabled, "%s should be disabled on %s", name, goos)
				require.Equal(t, 1, logs.Len(), "expected one warning")
				assert.Equal(t, name+" is only supported on Linux; disabling metric on this platform", logs.All()[0].Message)
			})
		}
	}
}

func TestValidatePlatformEnabledMetrics_DefaultConfigNoWarnings(t *testing.T) {
	for _, goos := range []string{"linux", "windows", "darwin", "freebsd"} {
		core, logs := observer.New(zap.WarnLevel)
		cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}

		validatePlatformEnabledMetrics(goos, cfg, zap.New(core))

		assert.Equal(t, 0, logs.Len(), "no warning for the default config on %s", goos)
		assert.Equal(t, metadata.NewDefaultMetricsBuilderConfig(), cfg.MetricsBuilderConfig, "default config unchanged on %s", goos)
	}
}

func TestValidatePlatformEnabledMetrics_LeavesPortableMetrics(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
	m := &cfg.MetricsBuilderConfig.Metrics
	m.SystemMemoryLimit.Enabled = true
	m.SystemMemoryPageSize.Enabled = true
	m.SystemMemoryUtilization.Enabled = true

	validatePlatformEnabledMetrics("darwin", cfg, zap.New(core))

	assert.True(t, m.SystemMemoryLimit.Enabled)
	assert.True(t, m.SystemMemoryPageSize.Enabled)
	assert.True(t, m.SystemMemoryUsage.Enabled)
	assert.True(t, m.SystemMemoryUtilization.Enabled)
	assert.Equal(t, 0, logs.Len())
}

func TestInactiveMemoryPlatforms(t *testing.T) {
	tests := map[string]bool{
		"darwin":    true,
		"freebsd":   true,
		"openbsd":   true,
		"netbsd":    true,
		"plan9":     false,
		"aix":       false,
		"solaris":   false,
		"dragonfly": false,
		"linux":     false,
		"windows":   false,
	}
	for goos, want := range tests {
		assert.Equal(t, want, inactiveMemoryPlatforms[goos], "inactive memory on %s", goos)
	}
}
