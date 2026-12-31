// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector/internal/metadata"
)

func NewFactory() connector.Factory {
	return connector.NewFactory(
		metadata.Type,
		createDefaultConfig,
		connector.WithTracesToTraces(createTracesToTraces, metadata.TracesToTracesStability),
		connector.WithMetricsToMetrics(createMetricsToMetrics, metadata.MetricsToMetricsStability),
		connector.WithLogsToLogs(createLogsToLogs, metadata.LogsToLogsStability),
	)
}

func createDefaultConfig() component.Config {
	return &Config{
		QueueSettings: configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
		RetryInterval: 10 * time.Minute,
	}
}

func unexpectedConnectorType(ctx context.Context, conn component.Component) error {
	if conn == nil {
		return errors.New("expected a failover connector, got nil")
	}
	return errors.Join(fmt.Errorf("unexpected failover connector type %T", conn), conn.Shutdown(ctx))
}

func createTracesToTraces(
	ctx context.Context,
	set connector.Settings,
	cfg component.Config,
	traces consumer.Traces,
) (connector.Traces, error) {
	t, err := newTracesToTraces(set, cfg, traces)
	if err != nil {
		return nil, err
	}
	expSettings := exporter.Settings{
		ID:                set.ID,
		TelemetrySettings: set.TelemetrySettings,
		BuildInfo:         set.BuildInfo,
	}

	oCfg := cfg.(*Config)

	// If queue is disabled, return the raw failover connector
	if !oCfg.QueueSettings.HasValue() {
		return t, nil
	}

	core, ok := t.(*tracesFailover)
	if !ok {
		return nil, unexpectedConnectorType(ctx, t)
	}

	// If queue is enabled, wrap with exporterhelper.
	// Explicitly disable exporterhelper's default 5s timeout: this wrapper exists only to provide
	// the sending_queue, and any context deadline it imposes would silently cap downstream
	// exporters' configured timeouts. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/48567.
	wrapped, err := exporterhelper.NewTraces(ctx, expSettings, cfg,
		t.ConsumeTraces,
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}),
		exporterhelper.WithQueue(oCfg.QueueSettings),
		exporterhelper.WithTimeout(exporterhelper.TimeoutConfig{Timeout: 0}),
	)
	if err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}

	// Return testable wrapper that exposes internal failover router
	return newWrappedTracesConnector(wrapped, core), nil
}

func createMetricsToMetrics(
	ctx context.Context,
	set connector.Settings,
	cfg component.Config,
	metrics consumer.Metrics,
) (connector.Metrics, error) {
	t, err := newMetricsToMetrics(set, cfg, metrics)
	if err != nil {
		return nil, err
	}
	expSettings := exporter.Settings{
		ID:                set.ID,
		TelemetrySettings: set.TelemetrySettings,
		BuildInfo:         set.BuildInfo,
	}

	oCfg := cfg.(*Config)

	// If queue is disabled, return the raw failover connector directly (original behavior)
	if !oCfg.QueueSettings.HasValue() {
		return t, nil
	}

	core, ok := t.(*metricsFailover)
	if !ok {
		return nil, unexpectedConnectorType(ctx, t)
	}

	// If queue is enabled, wrap with exporterhelper. See WithTimeout note in createTracesToTraces.
	wrapped, err := exporterhelper.NewMetrics(ctx, expSettings, cfg,
		t.ConsumeMetrics,
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}),
		exporterhelper.WithQueue(oCfg.QueueSettings),
		exporterhelper.WithTimeout(exporterhelper.TimeoutConfig{Timeout: 0}),
	)
	if err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}

	// Return testable wrapper that exposes internal failover router
	return newWrappedMetricsConnector(wrapped, core), nil
}

func createLogsToLogs(
	ctx context.Context,
	set connector.Settings,
	cfg component.Config,
	logs consumer.Logs,
) (connector.Logs, error) {
	t, err := newLogsToLogs(set, cfg, logs)
	if err != nil {
		return nil, err
	}
	expSettings := exporter.Settings{
		ID:                set.ID,
		TelemetrySettings: set.TelemetrySettings,
		BuildInfo:         set.BuildInfo,
	}

	oCfg := cfg.(*Config)

	// If queue is disabled, return the raw failover connector directly (original behavior)
	if !oCfg.QueueSettings.HasValue() {
		return t, nil
	}

	core, ok := t.(*logsFailover)
	if !ok {
		return nil, unexpectedConnectorType(ctx, t)
	}

	// If queue is enabled, wrap with exporterhelper. See WithTimeout note in createTracesToTraces.
	wrapped, err := exporterhelper.NewLogs(ctx, expSettings, cfg,
		t.ConsumeLogs,
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}),
		exporterhelper.WithQueue(oCfg.QueueSettings),
		exporterhelper.WithTimeout(exporterhelper.TimeoutConfig{Timeout: 0}),
	)
	if err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}

	// Return testable wrapper that exposes internal failover router
	return newWrappedLogsConnector(wrapped, core), nil
}
