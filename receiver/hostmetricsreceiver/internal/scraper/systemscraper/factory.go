// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package systemscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/systemscraper"

import (
	"context"
	"runtime"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/scraper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/systemscraper/internal/metadata"
)

// Hardcoded supported-OS list pending mdatagen `supported_os` annotation support.
// See https://github.com/open-telemetry/opentelemetry-collector/issues/15020;
// migrate to a metadata.yaml declaration and drop the runtime.GOOS check once it lands.
var (
	supportedOS = isSupportedOS(runtime.GOOS)
)

func isSupportedOS(goos string) bool {
	switch goos {
	case "linux", "windows", "darwin", "aix", "freebsd", "openbsd", "netbsd":
		return true
	default:
		return false
	}
}

// NewFactory for System scraper.
func NewFactory() scraper.Factory {
	return scraper.NewFactory(metadata.Type, createDefaultConfig, scraper.WithMetrics(createMetricsScraper, metadata.MetricsStability))
}

// createDefaultConfig creates the default configuration for the Scraper.
func createDefaultConfig() component.Config {
	return &Config{
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
}

// createMetricsScraper creates a resource scraper based on provided config.
func createMetricsScraper(
	ctx context.Context,
	settings scraper.Settings,
	cfg component.Config,
) (scraper.Metrics, error) {
	if !supportedOS {
		return internal.NewUnsupportedScraper(settings.Logger, metadata.Type.String())
	}

	systemScraper := newSystemScraper(ctx, settings, cfg.(*Config))

	return scraper.NewMetrics(
		systemScraper.scrape,
		scraper.WithStart(systemScraper.start),
	)
}
