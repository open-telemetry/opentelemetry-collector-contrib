// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/azuremonitorexporter"

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
)

type azureMonitorExporter struct {
	config           *Config
	transportChannel appinsights.TelemetryChannel
	settings         component.TelemetrySettings
	logger           *zap.Logger
	packer           *metricPacker

	// users counts the signal exporters (traces, metrics, logs) that share
	// this instance and its transport channel. See newSharedShutdown.
	users atomic.Int32
}

func (exporter *azureMonitorExporter) Start(ctx context.Context, host component.Host) (err error) {
	connectionVars, err := parseConnectionString(exporter.config)
	if err != nil {
		return err
	}

	exporter.config.InstrumentationKey = configopaque.String(connectionVars.InstrumentationKey)
	exporter.config.ClientConfig.Endpoint = connectionVars.IngestionURL
	telemetryConfiguration := appinsights.NewTelemetryConfiguration(connectionVars.InstrumentationKey)
	telemetryConfiguration.Client, err = exporter.config.ClientConfig.ToClient(ctx, host.GetExtensions(), exporter.settings)
	if err != nil {
		return err
	}
	telemetryConfiguration.EndpointUrl = connectionVars.IngestionURL
	telemetryConfiguration.MaxBatchSize = exporter.config.MaxBatchSize
	telemetryConfiguration.MaxBatchInterval = exporter.config.MaxBatchInterval

	telemetryClient := appinsights.NewTelemetryClientFromConfig(telemetryConfiguration)
	exporter.transportChannel = telemetryClient.Channel()

	return nil
}

func (exporter *azureMonitorExporter) Shutdown(ctx context.Context) error {
	if exporter.transportChannel == nil {
		return nil
	}

	// Close sends what is still buffered. The channel it returns is closed
	// once everything has been submitted, so wait for it, up to shutdown_timeout.
	done := exporter.transportChannel.Close(exporter.config.ShutdownTimeout)
	if done == nil {
		return nil
	}
	timer := time.NewTimer(exporter.config.ShutdownTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		exporter.logger.Warn("Timed out waiting for buffered telemetry to be sent", zap.Duration("shutdown_timeout", exporter.config.ShutdownTimeout))
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func (exporter *azureMonitorExporter) consumeLogs(_ context.Context, logData plog.Logs) error {
	resourceLogs := logData.ResourceLogs()
	logPacker := newLogPacker(exporter.logger, exporter.config)

	for i := 0; i < resourceLogs.Len(); i++ {
		scopeLogs := resourceLogs.At(i).ScopeLogs()
		resource := resourceLogs.At(i).Resource()
		for j := 0; j < scopeLogs.Len(); j++ {
			logs := scopeLogs.At(j).LogRecords()
			scope := scopeLogs.At(j).Scope()
			for k := 0; k < logs.Len(); k++ {
				envelope := logPacker.LogRecordToEnvelope(logs.At(k), resource, scope)
				envelope.IKey = string(exporter.config.InstrumentationKey)
				exporter.transportChannel.Send(envelope)
			}
		}
	}
	// Flush the transport channel to force the telemetry to be sent
	exporter.transportChannel.Flush()
	return nil
}

func (exporter *azureMonitorExporter) consumeMetrics(_ context.Context, metricData pmetric.Metrics) error {
	resourceMetrics := metricData.ResourceMetrics()

	for i := 0; i < resourceMetrics.Len(); i++ {
		scopeMetrics := resourceMetrics.At(i).ScopeMetrics()
		resource := resourceMetrics.At(i).Resource()
		for j := 0; j < scopeMetrics.Len(); j++ {
			metrics := scopeMetrics.At(j).Metrics()
			scope := scopeMetrics.At(j).Scope()
			for k := 0; k < metrics.Len(); k++ {
				for _, envelope := range exporter.packer.MetricToEnvelopes(metrics.At(k), resource, scope) {
					envelope.IKey = string(exporter.config.InstrumentationKey)
					exporter.transportChannel.Send(envelope)
				}
			}
		}
	}

	// Flush the transport channel to force the telemetry to be sent
	exporter.transportChannel.Flush()
	return nil
}

type traceVisitor struct {
	processed int
	failed    int
	err       error
	exporter  *azureMonitorExporter
}

// Called for each tuple of Resource, InstrumentationScope, and Span
func (v *traceVisitor) visit(
	resource pcommon.Resource,
	scope pcommon.InstrumentationScope,
	span ptrace.Span,
) (ok bool) {
	httpSuccessMapping := v.exporter.config.TelemetryMappings.Traces.HTTP.Success
	httpSuccessConfig := httpStatusCodeSuccessConfig{
		NonErrorHTTPStatusCodes:                   httpSuccessMapping.AdditionalSuccessStatusCodes,
		AlignHTTPServerRequestSuccessWithOTelSpec: httpSuccessMapping.ServerPolicy == "otel",
	}
	envelopes, err := spanToEnvelopes(resource, scope, span, v.exporter.config.SpanEventsEnabled, httpSuccessConfig, &v.exporter.config.TagMappings, v.exporter.logger)
	if err != nil {
		// Record the error and keep going. With batching, the spans after
		// this one can come from other, unrelated requests.
		if v.err == nil {
			v.err = err
		}
		v.failed++
		return true
	}

	for _, envelope := range envelopes {
		envelope.IKey = string(v.exporter.config.InstrumentationKey)

		// This is a fire and forget operation
		v.exporter.transportChannel.Send(envelope)
	}

	v.processed++

	return true
}

func (exporter *azureMonitorExporter) consumeTraces(_ context.Context, traceData ptrace.Traces) error {
	spanCount := traceData.SpanCount()
	if spanCount == 0 {
		return nil
	}

	visitor := &traceVisitor{exporter: exporter}
	accept(traceData, visitor)

	// Flush the transport channel to force the telemetry to be sent
	if visitor.processed > 0 {
		exporter.transportChannel.Flush()
	}

	if visitor.err != nil {
		return consumererror.NewPermanent(fmt.Errorf("failed to convert %d of %d spans: %w", visitor.failed, spanCount, visitor.err))
	}
	return nil
}
