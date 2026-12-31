// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cpuscraper

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/cpuscraper/internal/metadata"
)

func TestValidatePlatformEnabledMetrics_Frequency(t *testing.T) {
	supported := map[string]bool{
		"linux": true, "freebsd": true, "openbsd": true,
		"darwin": true, "aix": true, "solaris": true, "illumos": true,
	}
	for _, goos := range []string{"linux", "freebsd", "openbsd", "dragonfly", "darwin", "aix", "solaris", "illumos", "netbsd", "windows"} {
		t.Run(goos, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
			cfg.MetricsBuilderConfig.Metrics.SystemCPUFrequency.Enabled = true

			validatePlatformEnabledMetrics(goos, true, cfg, zap.New(core))

			if supported[goos] {
				assert.True(t, cfg.MetricsBuilderConfig.Metrics.SystemCPUFrequency.Enabled)
				assert.Equal(t, 0, logs.Len())
				return
			}
			assert.False(t, cfg.MetricsBuilderConfig.Metrics.SystemCPUFrequency.Enabled)
			require.Equal(t, 1, logs.Len(), "expected one warning")
			assert.Equal(t, "system.cpu.frequency is not supported on "+goos+"; disabling metric on this platform", logs.All()[0].Message)
		})
	}
}

func TestValidatePlatformEnabledMetrics_AIXWithoutCgo(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
	m := &cfg.MetricsBuilderConfig.Metrics
	m.SystemCPUTime.Enabled = true
	m.SystemCPUUtilization.Enabled = true
	m.SystemCPUFrequency.Enabled = true
	m.SystemCPULogicalCount.Enabled = true
	m.SystemCPUPhysicalCount.Enabled = true

	validatePlatformEnabledMetrics("aix", false, cfg, zap.New(core))

	assert.False(t, m.SystemCPUTime.Enabled)
	assert.False(t, m.SystemCPUUtilization.Enabled)
	assert.True(t, m.SystemCPUFrequency.Enabled)
	assert.True(t, m.SystemCPULogicalCount.Enabled)
	assert.True(t, m.SystemCPUPhysicalCount.Enabled)
	require.Equal(t, 2, logs.Len())
	assert.Equal(t, "system.cpu.time is not supported on AIX builds without cgo; disabling metric on this platform", logs.All()[0].Message)
	assert.Equal(t, "system.cpu.utilization is not supported on AIX builds without cgo; disabling metric on this platform", logs.All()[1].Message)
}

func TestValidatePlatformEnabledMetrics_AIXWithCgo(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
	cfg.MetricsBuilderConfig.Metrics.SystemCPUUtilization.Enabled = true

	validatePlatformEnabledMetrics("aix", true, cfg, zap.New(core))

	assert.True(t, cfg.MetricsBuilderConfig.Metrics.SystemCPUTime.Enabled)
	assert.True(t, cfg.MetricsBuilderConfig.Metrics.SystemCPUUtilization.Enabled)
	assert.Equal(t, 0, logs.Len())
}

func TestValidatePlatformEnabledMetrics_DefaultConfigNoWarnings(t *testing.T) {
	for _, goos := range []string{"linux", "windows", "darwin", "freebsd", "netbsd", "solaris"} {
		core, logs := observer.New(zap.WarnLevel)
		cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}

		validatePlatformEnabledMetrics(goos, false, cfg, zap.New(core))

		assert.Equal(t, 0, logs.Len(), "no warning for the default config on %s", goos)
		assert.Equal(t, metadata.NewDefaultMetricsBuilderConfig(), cfg.MetricsBuilderConfig, "default config unchanged on %s", goos)
	}
}
