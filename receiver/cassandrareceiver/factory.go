// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cassandrareceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cassandrareceiver"

import (
	"context"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper/scraperhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cassandrareceiver/internal/metadata"
)

// NewFactory creates a receiver factory for Cassandra.
func NewFactory() receiver.Factory {
	return receiver.NewFactory(metadata.Type, createDefaultConfig, receiver.WithMetrics(createMetricsReceiver, metadata.MetricsStability))
}

func createDefaultConfig() component.Config {
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 10 * time.Second
	return &Config{
		ControllerConfig:     cfg,
		Endpoint:             "localhost:9042",
		CQL:                  CQLConfig{},
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	}
}

func createMetricsReceiver(_ context.Context, set receiver.Settings, cfg component.Config, next consumer.Metrics) (receiver.Metrics, error) {
	cc := cfg.(*Config)
	metricsScraper, err := newCQLMetricsScraper(cc, set)
	if err != nil {
		return nil, err
	}
	return scraperhelper.NewMetricsController(&cc.ControllerConfig, set, next,
		scraperhelper.AddMetricsScraper(metadata.Type, metricsScraper),
	)
}
