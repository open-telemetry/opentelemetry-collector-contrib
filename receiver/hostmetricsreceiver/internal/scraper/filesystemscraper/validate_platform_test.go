// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filesystemscraper

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/scraper/scrapertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/filesystemscraper/internal/metadata"
)

func TestValidatePlatformEnabledMetrics(t *testing.T) {
	tests := []struct {
		name             string
		inodesSupported  bool
		inodesEnabled    bool
		wantInodesEnable bool
		wantWarning      bool
	}{
		{name: "supported and enabled", inodesSupported: true, inodesEnabled: true, wantInodesEnable: true},
		{name: "supported and disabled", inodesSupported: true},
		{name: "unsupported and enabled", inodesEnabled: true, wantWarning: true},
		{name: "unsupported and disabled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
			cfg.MetricsBuilderConfig.Metrics.SystemFilesystemInodesUsage.Enabled = tt.inodesEnabled

			validatePlatformEnabledMetrics(cfg, zap.New(core), tt.inodesSupported)

			assert.Equal(t, tt.wantInodesEnable, cfg.MetricsBuilderConfig.Metrics.SystemFilesystemInodesUsage.Enabled)
			if !tt.wantWarning {
				assert.Equal(t, 0, logs.Len())
				return
			}
			require.Equal(t, 1, logs.Len())
			assert.Contains(t, logs.All()[0].Message, "system.filesystem.inodes.usage")
		})
	}
}

func TestCreateMetricsValidatesPlatform(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	settings := scrapertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	cfg := createDefaultConfig().(*Config)

	_, err := NewFactory().CreateMetrics(t.Context(), settings, cfg)
	require.NoError(t, err)

	assert.Equal(t, isUnix(), cfg.MetricsBuilderConfig.Metrics.SystemFilesystemInodesUsage.Enabled)
	wantWarnings := 0
	if !isUnix() {
		wantWarnings = 1
	}
	assert.Equal(t, wantWarnings, logs.Filter(func(e observer.LoggedEntry) bool {
		return strings.Contains(e.Message, "system.filesystem.inodes.usage")
	}).Len())
}
