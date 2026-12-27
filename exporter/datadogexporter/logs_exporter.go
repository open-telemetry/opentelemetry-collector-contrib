// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !solaris && !freebsd

package datadogexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/datadogexporter"

import (
	"context"
	"fmt"

	"github.com/DataDog/datadog-agent/comp/logs/agent/config"
	"github.com/DataDog/datadog-agent/comp/otelcol/logsagentpipeline"
	pipelineimpl "github.com/DataDog/datadog-agent/comp/otelcol/logsagentpipeline/impl"
	"github.com/DataDog/datadog-agent/comp/otelcol/logsagentpipeline/logsagentpipelineimpl"
	"github.com/DataDog/datadog-agent/comp/otelcol/otlp/components/exporter/logsagentexporter"
	logscompressionimpl "github.com/DataDog/datadog-agent/comp/serializer/logscompression/impl"
	"github.com/DataDog/datadog-agent/pkg/logs/sources"
	"github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes"
	"github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes/source"
	"go.opentelemetry.io/collector/exporter"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/datadogexporter/internal/logs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/agentcomponents"
	datadogconfig "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/config"
)

const (
	// logSourceName specifies the Datadog source tag value to be added to logs sent from the Datadog exporter.
	logSourceName = "otlp_log_ingestion"
	// otelSource specifies a source to be added to all logs sent from the Datadog exporter. The tag has key `otel_source` and the value specified on this constant.
	otelSource = "datadog_exporter"
)

// newLogsAgentExporter creates new instances of the logs agent and the logs agent exporter.
//
// When the logsagentexporter UseSyncSender feature gate is enabled, the exporter sends logs with a sync
// sender instead: no logs agent is started, so the returned logs agent is nil.
func newLogsAgentExporter(
	ctx context.Context,
	params exporter.Settings,
	cfg *datadogconfig.Config,
	sourceProvider source.Provider,
	_ *attributes.GatewayUsage,
) (logsagentpipeline.LogsAgent, *logsagentexporter.Exporter, error) {
	logComponent := agentcomponents.NewLogComponent(params.TelemetrySettings)
	cfgComponent := agentcomponents.NewConfigComponent(
		agentcomponents.WithAPIConfig(cfg),
		agentcomponents.WithLogsEnabled(),
		agentcomponents.WithLogLevel(params.TelemetrySettings),
		agentcomponents.WithLogsConfig(cfg),
		agentcomponents.WithLogsDefaults(),
		agentcomponents.WithProxy(cfg),
		agentcomponents.WithTLSSetting(cfg),
	)
	hostnameComponent := logs.NewHostnameService(sourceProvider)
	logsAgentConfig := &logsagentexporter.Config{
		OtelSource:    otelSource,
		LogSourceName: logSourceName,
		OrchestratorConfig: logsagentexporter.OrchestratorConfig{
			Hostname: hostnameComponent,
			Key:      string(cfg.API.Key),
			Site:     cfg.API.Site,
			Endpoint: cfg.OrchestratorExplorer.Endpoint,
			Enabled:  cfg.OrchestratorExplorer.Enabled,
		},
	}
	deps := logsagentpipelineimpl.Dependencies{
		Log:          logComponent,
		Config:       cfgComponent,
		Hostname:     hostnameComponent,
		Compression:  logscompressionimpl.NewComponent(),
		IntakeOrigin: config.OTelCollectorIntakeOrigin,
	}
	logSource := sources.NewLogSource(logsAgentConfig.LogSourceName, &config.LogsConfig{})
	attributesTranslator, err := attributes.NewTranslator(params.TelemetrySettings)
	if err != nil {
		return nil, &logsagentexporter.Exporter{}, fmt.Errorf("failed to create attribute translator: %w", err)
	}

	if logsagentexporter.IsSyncSenderEnabled() {
		return newSyncLogsAgentExporter(params, logsAgentConfig, logSource, attributesTranslator, deps)
	}

	logsAgent := logsagentpipelineimpl.NewLogsAgent(deps)
	err = logsAgent.Start(ctx)
	if err != nil {
		return nil, &logsagentexporter.Exporter{}, fmt.Errorf("failed to create logs agent: %w", err)
	}

	pipelineChan := logsAgent.GetPipelineProvider().NextPipelineChan()
	logsAgentExporter, err := logsagentexporter.NewExporter(params.TelemetrySettings, logsAgentConfig, logSource, pipelineChan, attributesTranslator)
	if err != nil {
		return nil, &logsagentexporter.Exporter{}, fmt.Errorf("failed to create logs agent exporter: %w", err)
	}
	return logsAgent, logsAgentExporter, nil
}

// newSyncLogsAgentExporter creates an exporter that sends logs with a sync sender, which reports delivery
// errors to exporterhelper, so the asynchronous logs agent is not started.
func newSyncLogsAgentExporter(
	params exporter.Settings,
	logsAgentConfig *logsagentexporter.Config,
	logSource *sources.LogSource,
	attributesTranslator *attributes.Translator,
	deps pipelineimpl.Dependencies,
) (logsagentpipeline.LogsAgent, *logsagentexporter.Exporter, error) {
	syncSender, err := pipelineimpl.NewSyncSender(deps)
	if err != nil {
		return nil, &logsagentexporter.Exporter{}, fmt.Errorf("failed to create logs sync sender: %w", err)
	}
	logsAgentExporter, err := logsagentexporter.NewExporterWithSyncSender(params.TelemetrySettings, logsAgentConfig, logSource, syncSender, attributesTranslator)
	if err != nil {
		return nil, &logsagentexporter.Exporter{}, fmt.Errorf("failed to create logs agent exporter: %w", err)
	}
	return nil, logsAgentExporter, nil
}
