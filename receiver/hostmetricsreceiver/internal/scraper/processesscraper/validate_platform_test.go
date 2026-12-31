// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package processesscraper

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/scraper/scrapertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/processesscraper/internal/metadata"
)

func TestValidatePlatformEnabledMetrics(t *testing.T) {
	tests := []struct {
		name               string
		countSupported     bool
		countEnabled       bool
		createdSupported   bool
		createdEnabled     bool
		wantCountEnabled   bool
		wantCreatedEnabled bool
		wantWarnings       []string
	}{
		{
			name:           "supported and enabled",
			countSupported: true, countEnabled: true,
			createdSupported: true, createdEnabled: true,
			wantCountEnabled: true, wantCreatedEnabled: true,
		},
		{
			name:           "supported and disabled",
			countSupported: true, createdSupported: true,
		},
		{
			name:           "created unsupported and enabled",
			countSupported: true, countEnabled: true, createdEnabled: true,
			wantCountEnabled: true,
			wantWarnings:     []string{"system.processes.created"},
		},
		{
			name:         "count unsupported and enabled",
			countEnabled: true, createdSupported: true, createdEnabled: true,
			wantCreatedEnabled: true,
			wantWarnings:       []string{"system.processes.count"},
		},
		{
			name:         "both unsupported and enabled",
			countEnabled: true, createdEnabled: true,
			wantWarnings: []string{"system.processes.count", "system.processes.created"},
		},
		{
			name: "both unsupported and disabled",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
			cfg.MetricsBuilderConfig.Metrics.SystemProcessesCount.Enabled = tt.countEnabled
			cfg.MetricsBuilderConfig.Metrics.SystemProcessesCreated.Enabled = tt.createdEnabled

			validatePlatformEnabledMetrics(cfg, zap.New(core), tt.countSupported, tt.createdSupported)

			assert.Equal(t, tt.wantCountEnabled, cfg.MetricsBuilderConfig.Metrics.SystemProcessesCount.Enabled)
			assert.Equal(t, tt.wantCreatedEnabled, cfg.MetricsBuilderConfig.Metrics.SystemProcessesCreated.Enabled)
			require.Equal(t, len(tt.wantWarnings), logs.Len())
			for i, want := range tt.wantWarnings {
				assert.Contains(t, logs.All()[i].Message, want)
			}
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

	assert.Equal(t, enableProcessesCount, cfg.MetricsBuilderConfig.Metrics.SystemProcessesCount.Enabled)
	assert.Equal(t, enableProcessesCreated, cfg.MetricsBuilderConfig.Metrics.SystemProcessesCreated.Enabled)
	wantWarnings := 0
	if !enableProcessesCount {
		wantWarnings++
	}
	if !enableProcessesCreated {
		wantWarnings++
	}
	assert.Equal(t, wantWarnings, logs.Len())
}
