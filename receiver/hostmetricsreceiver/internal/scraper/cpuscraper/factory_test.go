// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cpuscraper

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/scraper/scrapertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/cpuscraper/internal/metadata"
)

func TestCreateDefaultConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	assert.IsType(t, &Config{}, cfg)
}

func TestCreateMetrics(t *testing.T) {
	factory := NewFactory()
	cfg := &Config{}

	scraper, err := factory.CreateMetrics(t.Context(), scrapertest.NewNopSettings(metadata.Type), cfg)

	assert.NoError(t, err)
	assert.NotNil(t, scraper)
}

func TestCreateMetrics_ValidatesPlatformMetrics(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.SystemCPUFrequency.Enabled = true

	_, err := factory.CreateMetrics(t.Context(), scrapertest.NewNopSettings(metadata.Type), cfg)
	assert.NoError(t, err)

	switch runtime.GOOS {
	case "windows", "netbsd":
		assert.False(t, cfg.MetricsBuilderConfig.Metrics.SystemCPUFrequency.Enabled)
	default:
		assert.True(t, cfg.MetricsBuilderConfig.Metrics.SystemCPUFrequency.Enabled)
	}
}

func TestIsSupportedOS(t *testing.T) {
	for goos, want := range map[string]bool{
		"linux":     true,
		"windows":   true,
		"darwin":    true,
		"aix":       true,
		"freebsd":   true,
		"openbsd":   true,
		"netbsd":    true,
		"solaris":   true,
		"illumos":   true,
		"dragonfly": false,
	} {
		t.Run(goos, func(t *testing.T) {
			assert.Equal(t, want, isSupportedOS(goos))
		})
	}
}

func TestCreateMetricsUnsupportedOS(t *testing.T) {
	orig := supportedOS
	supportedOS = false
	t.Cleanup(func() { supportedOS = orig })

	core, logs := observer.New(zap.WarnLevel)
	settings := scrapertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)

	s, err := NewFactory().CreateMetrics(t.Context(), settings, createDefaultConfig())
	require.NoError(t, err)
	require.NotNil(t, s)
	require.Equal(t, 1, logs.Len())
	assert.Contains(t, logs.All()[0].Message, "the cpu scraper is not supported on "+runtime.GOOS)

	require.NoError(t, s.Start(t.Context(), componenttest.NewNopHost()))
	md, err := s.ScrapeMetrics(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 0, md.MetricCount())
	require.NoError(t, s.Shutdown(t.Context()))
}
