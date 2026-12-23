// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opensearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/opensearchexporter"

import (
	"context"
	"net/http"
	"time"

	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
)

type ssoTracesExporter struct {
	client        *opensearchapi.Client
	Namespace     string
	Dataset       string
	bulkAction    string
	model         mappingModel
	httpSettings  confighttp.ClientConfig
	telemetry     component.TelemetrySettings
	config        *Config
	indexResolver *indexResolver
}

func newSSOTracesExporter(cfg *Config, set exporter.Settings) *ssoTracesExporter {
	model := &encodeModel{
		dataset:   cfg.Dataset,
		namespace: cfg.Namespace,
		otelV1:    cfg.MappingsSettings.Mode == MappingOTelV1.String(),
	}

	defaultPrefix := "ss4o_traces"
	dataset := cfg.Dataset
	namespace := cfg.Namespace
	if cfg.MappingsSettings.Mode == MappingOTelV1.String() {
		defaultPrefix = otelV1SpanIndexAlias
		dataset = ""
		namespace = ""
	}

	return &ssoTracesExporter{
		telemetry:     set.TelemetrySettings,
		Namespace:     cfg.Namespace,
		Dataset:       cfg.Dataset,
		bulkAction:    cfg.BulkAction,
		model:         model,
		httpSettings:  cfg.ClientConfig,
		config:        cfg,
		indexResolver: newIndexResolver(defaultPrefix, dataset, namespace, set.Logger),
	}
}

func (s *ssoTracesExporter) Start(ctx context.Context, host component.Host) error {
	httpClient, err := s.httpSettings.ToClient(ctx, host.GetExtensions(), s.telemetry)
	if err != nil {
		return err
	}

	client, err := newOpenSearchClient(
		s.httpSettings.Endpoint,
		httpClient,
		s.telemetry.Logger,
		s.config,
	)
	if err != nil {
		return err
	}

	s.client = client

	if s.config.MappingsSettings.ManageIndexTemplate {
		tm, tmErr := newTemplateManager(client, s.telemetry.Logger, s.config.MappingsSettings.IndexTemplateFile)
		if tmErr != nil {
			return tmErr
		}
		tm.ensureTemplates(ctx)
	}

	if s.config.MappingsSettings.ISM.Enabled {
		im, imErr := newISMManager(s.httpSettings.Endpoint, httpClient.Transport, client, s.config.MappingsSettings.ISM, s.telemetry.Logger)
		if imErr != nil {
			return imErr
		}
		im.setupISM(ctx, otelV1SpanIndexAlias)
	}

	return nil
}

func (s *ssoTracesExporter) pushTraceData(ctx context.Context, td ptrace.Traces) error {
	indexer := newTraceBulkIndexer(s.bulkAction, s.model, s.config.Pipeline)
	startErr := indexer.start(s.client)
	if startErr != nil {
		return startErr
	}
	// Use timestamp for index resolution
	traceTimestamp := time.Now()
	indexer.submit(ctx, td, s.indexResolver, s.config, traceTimestamp)
	indexer.close(ctx)
	return indexer.joinedError()
}

func newOpenSearchClient(
	endpoint string,
	httpClient *http.Client,
	logger *zap.Logger,
	cfg *Config,
) (*opensearchapi.Client, error) {
	warnAboutBodyLogging(logger, cfg.TelemetrySettings)

	return opensearchapi.NewClient(opensearchapi.Config{
		Client: opensearch.Config{
			Transport: httpClient.Transport,

			// configure connection setup
			Addresses:    []string{endpoint},
			DisableRetry: true,

			// configure internal metrics reporting and logging
			EnableMetrics:     false, // TODO
			EnableDebugLogger: false, // TODO
			Logger: newClientLogger(
				logger,
				cfg.TelemetrySettings.LogRequestBody,
				cfg.TelemetrySettings.LogResponseBody,
			),
		},
	})
}
