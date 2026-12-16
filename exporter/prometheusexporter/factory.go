// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusexporter"

import (
	"context"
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
	pcfg := cfg.(*Config)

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
		_ = prometheus.Shutdown(ctx)
		return nil, err
	}

	settings := pcfg.ResourceConstantLabels
	if settings.IsEmpty() && !metadata.ExporterPrometheusDisableResourceToTelemetryConversionFeatureGate.IsEnabled() && !pcfg.ResourceToTelemetrySettings.IsEmpty() {
		set.Logger.Warn("resource_to_telemetry_conversion is deprecated; use resource_constant_labels instead")
		settings = pcfg.ResourceToTelemetrySettings
	}

	return &wrapMetricsExporter{
		Metrics:  resourcetotelemetry.WrapMetricsExporter(settings, exporter),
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
