// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal"

import (
	"context"
	"fmt"
	"runtime"

	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/scraper"
	"go.uber.org/zap"
)

// NewUnsupportedScraper logs a warning and returns a scraper that emits no metrics. Scrapers use it
// on platforms they cannot run on, so an unsupported scraper in the config doesn't stop the collector.
func NewUnsupportedScraper(logger *zap.Logger, name string) (scraper.Metrics, error) {
	logger.Warn(fmt.Sprintf("the %s scraper is not supported on %s; it will not emit metrics", name, runtime.GOOS))
	return scraper.NewMetrics(func(context.Context) (pmetric.Metrics, error) {
		return pmetric.NewMetrics(), nil
	})
}
