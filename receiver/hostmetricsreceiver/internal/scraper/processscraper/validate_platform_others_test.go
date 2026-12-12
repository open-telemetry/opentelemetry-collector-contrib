// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !windows

package processscraper

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/processscraper/internal/metadata"
)

// newOthersTestConfig returns the default config with process.disk.io off, since FreeBSD disables it with a warning.
func newOthersTestConfig() *Config {
	cfg := &Config{
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
	cfg.MetricsBuilderConfig.Metrics.ProcessDiskIo.Enabled = false
	return cfg
}

func TestValidatePlatformEnabledMetrics_Others_DisablesContextSwitches(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	logger := zap.New(core)

	cfg := newOthersTestConfig()
	cfg.MetricsBuilderConfig.Metrics.ProcessContextSwitches.Enabled = true

	validatePlatformEnabledMetrics(cfg, logger)

	assert.False(t, cfg.MetricsBuilderConfig.Metrics.ProcessContextSwitches.Enabled, "process.context_switches should be disabled")
	assert.Equal(t, 1, logs.Len(), "expected one warning log entry")
	assert.Contains(t, logs.All()[0].Message, "process.context_switches")
}

func TestValidatePlatformEnabledMetrics_Others_DisablesPagingFaults(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	logger := zap.New(core)

	cfg := newOthersTestConfig()
	cfg.MetricsBuilderConfig.Metrics.ProcessPagingFaults.Enabled = true

	validatePlatformEnabledMetrics(cfg, logger)

	assert.False(t, cfg.MetricsBuilderConfig.Metrics.ProcessPagingFaults.Enabled, "process.paging.faults should be disabled")
	assert.Equal(t, 1, logs.Len(), "expected one warning log entry")
	assert.Contains(t, logs.All()[0].Message, "process.paging.faults")
}

func TestValidatePlatformEnabledMetrics_Others_DisablesSignalsPending(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	logger := zap.New(core)

	cfg := newOthersTestConfig()
	cfg.MetricsBuilderConfig.Metrics.ProcessSignalsPending.Enabled = true

	validatePlatformEnabledMetrics(cfg, logger)

	assert.False(t, cfg.MetricsBuilderConfig.Metrics.ProcessSignalsPending.Enabled, "process.signals_pending should be disabled")
	assert.Equal(t, 1, logs.Len(), "expected one warning log entry")
	assert.Contains(t, logs.All()[0].Message, "process.signals_pending")
}

func TestValidatePlatformEnabledMetrics_Others_DisablesHandles(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	logger := zap.New(core)

	cfg := newOthersTestConfig()
	cfg.MetricsBuilderConfig.Metrics.ProcessHandles.Enabled = true

	validatePlatformEnabledMetrics(cfg, logger)

	assert.False(t, cfg.MetricsBuilderConfig.Metrics.ProcessHandles.Enabled, "process.handles should be disabled")
	assert.Equal(t, 1, logs.Len(), "expected one warning log entry")
	assert.Contains(t, logs.All()[0].Message, "process.handles")
}

func TestValidatePlatformEnabledMetrics_Others_NoopWhenDisabled(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	logger := zap.New(core)

	cfg := newOthersTestConfig()

	validatePlatformEnabledMetrics(cfg, logger)

	assert.Equal(t, 0, logs.Len(), "no log when metrics are not enabled")
}

func TestValidatePlatformEnabledMetrics_Others_DisablesUnsupportedDiskMetrics(t *testing.T) {
	newCfg := func() *Config {
		cfg := &Config{
			MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
		}
		cfg.MetricsBuilderConfig.Metrics.ProcessDiskIo.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.ProcessDiskIoV1.Enabled = true
		cfg.MetricsBuilderConfig.Metrics.ProcessDiskOperations.Enabled = true
		return cfg
	}

	cfg := newCfg()
	validatePlatformEnabledMetrics(cfg, zap.NewNop())

	want := newCfg()
	disableUnsupportedDiskMetrics(runtime.GOOS, want, zap.NewNop())

	assert.Equal(t, want.MetricsBuilderConfig.Metrics.ProcessDiskIo.Enabled, cfg.MetricsBuilderConfig.Metrics.ProcessDiskIo.Enabled)
	assert.Equal(t, want.MetricsBuilderConfig.Metrics.ProcessDiskIoV1.Enabled, cfg.MetricsBuilderConfig.Metrics.ProcessDiskIoV1.Enabled)
	assert.Equal(t, want.MetricsBuilderConfig.Metrics.ProcessDiskOperations.Enabled, cfg.MetricsBuilderConfig.Metrics.ProcessDiskOperations.Enabled)
}
