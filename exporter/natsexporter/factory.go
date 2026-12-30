// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package natsexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/natsexporter"

import (
	"context"
	"fmt"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/natsexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/natsclient"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
)

const (
	defaultLogsSubject    = `"otel_logs"`
	defaultMetricsSubject = `"otel_metrics"`
	defaultTracesSubject  = `"otel_traces"`
)

// NewFactory creates a factory for the NATS exporter.
func NewFactory() exporter.Factory {
	return exporter.NewFactory(
		metadata.Type,
		createDefaultConfig,
		exporter.WithLogs(createLogsExporter, metadata.LogsStability),
		exporter.WithMetrics(createMetricsExporter, metadata.MetricsStability),
		exporter.WithTraces(createTracesExporter, metadata.TracesStability),
	)
}

func createDefaultConfig() component.Config {
	return &Config{
		ClientConfig: natsclient.NewDefaultClientConfig(),
		Logs:         SignalConfig{Subject: defaultLogsSubject},
		Metrics:      SignalConfig{Subject: defaultMetricsSubject},
		Traces:       SignalConfig{Subject: defaultTracesSubject},
	}
}

// exporters caches one natsExporter per configuration so the logs, metrics, and
// traces pipelines share a single instance (and a single NATS connection)
// instead of creating one per signal.
var exporters = sharedcomponent.NewSharedComponents()

func getOrCreateExporter(set exporter.Settings, cfg component.Config) (*sharedcomponent.SharedComponent, *natsExporter, error) {
	sc := exporters.GetOrAdd(cfg, func() component.Component {
		return newExporter(set, cfg.(*Config))
	})
	instance, ok := sc.Unwrap().(*natsExporter)
	if !ok || instance == nil {
		return nil, nil, fmt.Errorf("unexpected shared NATS exporter type %T", sc.Unwrap())
	}
	return sc, instance, nil
}

func createLogsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Logs, error) {
	sc, instance, err := getOrCreateExporter(set, cfg)
	if err != nil {
		return nil, err
	}

	return exporterhelper.NewLogs(
		ctx,
		set,
		cfg,
		instance.pushLogs,
		exporterhelper.WithStart(sc.Start),
		exporterhelper.WithShutdown(sc.Shutdown),
	)
}

func createMetricsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Metrics, error) {
	sc, instance, err := getOrCreateExporter(set, cfg)
	if err != nil {
		return nil, err
	}

	return exporterhelper.NewMetrics(
		ctx,
		set,
		cfg,
		instance.pushMetrics,
		exporterhelper.WithStart(sc.Start),
		exporterhelper.WithShutdown(sc.Shutdown),
	)
}

func createTracesExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Traces, error) {
	sc, instance, err := getOrCreateExporter(set, cfg)
	if err != nil {
		return nil, err
	}

	return exporterhelper.NewTraces(
		ctx,
		set,
		cfg,
		instance.pushTraces,
		exporterhelper.WithStart(sc.Start),
		exporterhelper.WithShutdown(sc.Shutdown),
	)
}
