// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package remotetapprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/remotetapprocessor"

import (
	"context"
	"fmt"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/remotetapprocessor/internal/metadata"
)

var processors = sharedcomponent.NewSharedComponents()

func NewFactory() processor.Factory {
	return processor.NewFactory(
		metadata.Type,
		createDefaultConfig,
		processor.WithTraces(createTraceProcessor, metadata.TracesStability),
		processor.WithMetrics(createMetricsProcessor, metadata.MetricsStability),
		processor.WithLogs(createLogsProcessor, metadata.LogsStability),
	)
}

func getOrCreateProcessor(set processor.Settings, cfg component.Config) (*sharedcomponent.SharedComponent, *wsprocessor, error) {
	sc := processors.GetOrAdd(cfg, func() component.Component { return newProcessor(set, cfg.(*Config)) })
	proc, ok := sc.Unwrap().(*wsprocessor)
	if !ok || proc == nil {
		return nil, nil, fmt.Errorf("unexpected shared remote tap processor type %T", sc.Unwrap())
	}
	return sc, proc, nil
}

func createMetricsProcessor(ctx context.Context, params processor.Settings, cfg component.Config, c consumer.Metrics) (processor.Metrics, error) {
	p, proc, err := getOrCreateProcessor(params, cfg)
	if err != nil {
		return nil, err
	}
	fn := proc.ConsumeMetrics
	return processorhelper.NewMetrics(ctx, params, cfg, c,
		fn,
		processorhelper.WithCapabilities(consumer.Capabilities{
			MutatesData: false,
		}),
		processorhelper.WithStart(p.Start),
		processorhelper.WithShutdown(p.Shutdown))
}

func createLogsProcessor(ctx context.Context, params processor.Settings, cfg component.Config, c consumer.Logs) (processor.Logs, error) {
	p, proc, err := getOrCreateProcessor(params, cfg)
	if err != nil {
		return nil, err
	}
	fn := proc.ConsumeLogs
	return processorhelper.NewLogs(ctx, params, cfg, c,
		fn,
		processorhelper.WithCapabilities(consumer.Capabilities{
			MutatesData: false,
		}),
		processorhelper.WithStart(p.Start),
		processorhelper.WithShutdown(p.Shutdown))
}

func createTraceProcessor(ctx context.Context, params processor.Settings, cfg component.Config, c consumer.Traces) (processor.Traces, error) {
	p, proc, err := getOrCreateProcessor(params, cfg)
	if err != nil {
		return nil, err
	}
	fn := proc.ConsumeTraces
	return processorhelper.NewTraces(ctx, params, cfg, c,
		fn,
		processorhelper.WithCapabilities(consumer.Capabilities{
			MutatesData: false,
		}),
		processorhelper.WithStart(p.Start),
		processorhelper.WithShutdown(p.Shutdown))
}
