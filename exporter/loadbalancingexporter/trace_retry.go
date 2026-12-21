// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package loadbalancingexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/loadbalancingexporter"

import (
	"context"
	"errors"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pdata/ptrace"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/multierr"
	"go.uber.org/zap"
)

// traceRetryExporter can stop the retry helper before the sending queue drains.
type traceRetryExporter struct {
	exporter.Traces
	retryer exporter.Traces
}

func (e *traceRetryExporter) Shutdown(ctx context.Context) error {
	retryErr := e.retryer.Shutdown(ctx)
	return multierr.Append(retryErr, e.Traces.Shutdown(ctx))
}

func newTraceRetryExporter(ctx context.Context, params exporter.Settings, cfg *Config, exp *traceExporterImp) (exporter.Traces, error) {
	// Keep the queue outside the standard retry helper so its consumer can observe
	// the final retry result. Only the outer helper reports whole-request metrics.
	retrySettings := params
	retrySettings.MeterProvider = metricnoop.NewMeterProvider()
	retrySettings.TracerProvider = tracenoop.NewTracerProvider()
	retrySettings.Logger = params.Logger.With(zap.String("stage", "retry"))
	retryOptions := []exporterhelper.Option{exporterhelper.WithRetry(cfg.BackOffConfig)}
	if cfg.TimeoutSettings.Timeout > 0 {
		retryOptions = append(retryOptions, exporterhelper.WithTimeout(cfg.TimeoutSettings))
	}
	retryer, retryInitErr := exporterhelper.NewTraces(ctx, retrySettings, cfg, exp.ConsumeTraces, retryOptions...)
	if retryInitErr != nil {
		return nil, retryInitErr
	}

	consume := func(ctx context.Context, td ptrace.Traces) error {
		err := retryer.ConsumeTraces(ctx, td)
		if residual, ok := errors.AsType[consumererror.Traces](err); ok {
			exp.telemetry.LoadbalancerRetryFailedSpans.Add(ctx, int64(residual.Data().SpanCount()))
		}
		return err
	}
	options := []exporterhelper.Option{
		exporterhelper.WithStart(func(ctx context.Context, host component.Host) error {
			if err := retryer.Start(ctx, host); err != nil {
				return err
			}
			return exp.Start(ctx, host)
		}),
		exporterhelper.WithShutdown(exp.Shutdown),
		exporterhelper.WithCapabilities(exp.Capabilities()),
		// The inner helper applies the timeout to each attempt.
		exporterhelper.WithTimeout(exporterhelper.TimeoutConfig{}),
	}
	if cfg.QueueSettings.HasValue() {
		options = append(options, exporterhelper.WithQueue(cfg.QueueSettings))
	}
	queued, err := exporterhelper.NewTraces(ctx, params, cfg, consume, options...)
	if err != nil {
		return nil, multierr.Append(err, retryer.Shutdown(ctx))
	}
	return &traceRetryExporter{Traces: queued, retryer: retryer}, nil
}
