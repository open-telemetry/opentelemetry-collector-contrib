// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusexporter"

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry"
)

// NewFactory creates a new Prometheus exporter factory.
func NewFactory() exporter.Factory {
	return exporter.NewFactory(
		metadata.Type,
		createDefaultConfig,
		exporter.WithMetrics(createMetricsExporter, metadata.MetricsStability),
	)
}

func createDefaultConfig() component.Config {
	queueCfg := exporterhelper.NewDefaultQueueConfig()
	batchCfg := *queueCfg.Batch.GetOrInsertDefault()
	queueCfg.Batch = configoptional.Default(batchCfg)

	return &Config{
		ServerConfig:        confighttp.NewDefaultServerConfig(),
		ConstLabels:         map[string]string{},
		SendTimestamps:      false,
		MetricExpiration:    time.Minute * 5,
		EnableOpenMetrics:   false,
		TranslationStrategy: TranslationStrategyUnderscoreEscapingWithSuffixes,
		QueueBatchConfig:    configoptional.Default(queueCfg),
	}
}

func createMetricsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Metrics, error) {
	pcfg, ok := cfg.(*Config)
	if !ok || pcfg == nil {
		return nil, fmt.Errorf("expected a non-nil *Config, got %T", cfg)
	}

	prometheus, err := newPrometheusExporter(pcfg, set)
	if err != nil {
		return nil, err
	}

	opts := []exporterhelper.Option{
		exporterhelper.WithStart(prometheus.Start),
		exporterhelper.WithShutdown(prometheus.Shutdown),
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: true}),
	}
	if !metadata.ExporterPrometheusDisableSendingQueueFeatureGate.IsEnabled() {
		if pcfg.QueueBatchConfig.HasValue() {
			set.Logger.Warn("sending_queue is deprecated and will be removed in a future release; the Prometheus exporter is pull-based and does not support queuing")
		}
		opts = append(opts, exporterhelper.WithQueue(pcfg.QueueBatchConfig))
	}

	exporter, err := exporterhelper.NewMetrics(
		ctx,
		set,
		cfg,
		prometheus.ConsumeMetrics,
		opts...,
	)
	if err != nil {
		if shutdownErr := prometheus.Shutdown(ctx); shutdownErr != nil {
			err = errors.Join(err, fmt.Errorf("shut down Prometheus exporter after creation failed: %w", shutdownErr))
		}
		return nil, err
	}

	return &wrapMetricsExporter{
		Metrics:  resourcetotelemetry.WrapMetricsExporter(pcfg.ResourceConstantLabels, exporter),
		exporter: prometheus,
	}, nil
}

type wrapMetricsExporter struct {
	exporter.Metrics
	exporter *prometheusExporter
}

// ExporterHelperBatchingEnabled reports whether the wrapped exporter batches requests.
func (e *wrapMetricsExporter) ExporterHelperBatchingEnabled() bool {
	b, ok := e.Metrics.(interface{ ExporterHelperBatchingEnabled() bool })
	return ok && b.ExporterHelperBatchingEnabled()
}
