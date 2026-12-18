// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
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
		RetrySettings: defaultRetrySettings(),
	}
}

func defaultRetrySettings() configretry.BackOffConfig {
	retry := configretry.NewDefaultBackOffConfig()
	retry.Enabled = false
	return retry
}

// exporterHelperOptions returns the exporterhelper options for the configured queue and retry,
// or nil if neither is enabled and the connector does not need to be wrapped.
func exporterHelperOptions(cfg *Config) []exporterhelper.Option {
	if !cfg.QueueSettings.HasValue() && !cfg.RetrySettings.Enabled {
		return nil
	}

	// Explicitly disable exporterhelper's default 5s timeout: any context deadline it imposes
	// would silently cap downstream exporters' configured timeouts.
	// See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/48567.
	opts := []exporterhelper.Option{
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}),
		exporterhelper.WithTimeout(exporterhelper.TimeoutConfig{Timeout: 0}),
	}
	if cfg.QueueSettings.HasValue() {
		opts = append(opts, exporterhelper.WithQueue(cfg.QueueSettings))
	}
	if cfg.RetrySettings.Enabled {
		opts = append(opts, exporterhelper.WithRetry(cfg.RetrySettings))
	}
	return opts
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

	// If queue and retry are disabled, return the raw failover connector
	opts := exporterHelperOptions(cfg.(*Config))
	if opts == nil {
		return t, nil
	}

	wrapped, err := exporterhelper.NewTraces(ctx, expSettings, cfg, t.ConsumeTraces, opts...)
	if err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}

	// Return testable wrapper that exposes internal failover router
	return newWrappedTracesConnector(wrapped, t.(*tracesFailover)), nil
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

	// If queue and retry are disabled, return the raw failover connector
	opts := exporterHelperOptions(cfg.(*Config))
	if opts == nil {
		return t, nil
	}

	wrapped, err := exporterhelper.NewMetrics(ctx, expSettings, cfg, t.ConsumeMetrics, opts...)
	if err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}

	// Return testable wrapper that exposes internal failover router
	return newWrappedMetricsConnector(wrapped, t.(*metricsFailover)), nil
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

	// If queue and retry are disabled, return the raw failover connector
	opts := exporterHelperOptions(cfg.(*Config))
	if opts == nil {
		return t, nil
	}

	wrapped, err := exporterhelper.NewLogs(ctx, expSettings, cfg, t.ConsumeLogs, opts...)
	if err != nil {
		return nil, errors.Join(err, t.Shutdown(ctx))
	}

	// Return testable wrapper that exposes internal failover router
	return newWrappedLogsConnector(wrapped, t.(*logsFailover)), nil
}
