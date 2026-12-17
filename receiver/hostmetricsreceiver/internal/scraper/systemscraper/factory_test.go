// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package systemscraper

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/scraper/scrapertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/systemscraper/internal/metadata"
)

func TestCreateSystemScraper(t *testing.T) {
	factory := NewFactory()
	cfg := &Config{}

	scraper, err := factory.CreateMetrics(t.Context(), scrapertest.NewNopSettings(metadata.Type), cfg)

	if supportedOS {
		assert.NoError(t, err)
		assert.NotNil(t, scraper)
	} else {
		assert.ErrorIs(t, err, errUnsupportedOS)
		assert.Nil(t, scraper)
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
		"dragonfly": false,
		"solaris":   false,
	} {
		t.Run(goos, func(t *testing.T) {
			assert.Equal(t, want, isSupportedOS(goos))
		})
	}
}
