// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusrelabelprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/prometheusrelabelprocessor"

import (
	"context"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/prometheusrelabelprocessor/internal/metadata"
)

// NewFactory creates a Prometheus relabel processor factory.
func NewFactory() processor.Factory {
	return processor.NewFactory(
		metadata.Type,
		func() component.Config { return &Config{} },
		processor.WithMetrics(createMetrics, metadata.MetricsStability),
	)
}

func createMetrics(ctx context.Context, set processor.Settings, cfg component.Config, next consumer.Metrics) (processor.Metrics, error) {
	config := cfg.(*Config)
	rules, err := compileRules(config.MetricRelabelConfigs)
	if err != nil {
		return nil, err
	}
	counter, err := set.MeterProvider.Meter("prometheus_relabel").Int64Counter(
		"otelcol_processor_prometheus_relabel_dropped_data_points",
		metric.WithUnit("{datapoint}"),
		metric.WithDescription("Input data points dropped during Prometheus relabeling"),
	)
	if err != nil {
		return nil, err
	}
	p := &metricsProcessor{rules: rules, dropUnsupportedMetrics: config.DropUnsupportedMetrics, dropped: counter}
	for reason := ruleDrop; reason < reasonLimit; reason++ {
		p.attributes[reason] = metric.WithAttributeSet(attribute.NewSet(attribute.String("reason", reasonNames[reason])))
	}
	return processorhelper.NewMetrics(ctx, set, cfg, next, p.process,
		processorhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}))
}
