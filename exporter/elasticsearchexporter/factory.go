// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:generate make mdatagen

package elasticsearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter"

import (
	"compress/gzip"
	"context"
	"maps"
	"net/http"
	"slices"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.opentelemetry.io/collector/exporter/xexporter"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadata"
)

// NewFactory creates a factory for Elastic exporter.
func NewFactory() exporter.Factory {
	return xexporter.NewFactory(
		metadata.Type,
		createDefaultConfig,
		xexporter.WithLogs(createLogsExporter, metadata.LogsStability),
		xexporter.WithMetrics(createMetricsExporter, metadata.MetricsStability),
		xexporter.WithTraces(createTracesExporter, metadata.TracesStability),
		xexporter.WithProfiles(createProfilesExporter, metadata.ProfilesStability),
	)
}

func createDefaultConfig() component.Config {
	qs := exporterhelper.NewDefaultQueueConfig()
	qs.QueueSize = 10
	qs.BlockOnOverflow = true
	batch := qs.Batch.GetOrInsertDefault()
	batch.FlushTimeout = 10 * time.Second
	batch.MinSize = 1e+6
	batch.MaxSize = 5e+6
	batch.Sizer = exporterhelper.RequestSizerTypeBytes

	httpClientConfig := confighttp.NewDefaultClientConfig()
	httpClientConfig.Timeout = 90 * time.Second
	httpClientConfig.Compression = configcompression.TypeGzip
	httpClientConfig.CompressionParams.Level = gzip.BestSpeed

	return &Config{
		QueueBatchConfig: configoptional.Some(qs),
		ClientConfig:     httpClientConfig,
		LogsDynamicID: DynamicIDSettings{
			Enabled: false,
		},
		LogsDynamicPipeline: DynamicPipelineSettings{
			Enabled: false,
		},
		Retry: RetrySettings{
			Enabled:         true,
			MaxRetries:      0, // default is set in exporter code
			InitialInterval: 100 * time.Millisecond,
			MaxInterval:     1 * time.Minute,
			// Request-level retries. A non-2xx bulk HTTP status has no per-document results.
			// Elasticsearch returns HTTP 200 for a parsed bulk body and reports a
			// document problem, such as a mapping error, as item status 400.
			// A request-level 400 is an unparseable bulk body, or a bad proxy.
			RetryOnStatus: []int{
				http.StatusBadRequest,
				http.StatusUnauthorized,
				http.StatusForbidden,
				http.StatusNotFound,
				http.StatusConflict,
				http.StatusTooManyRequests,
				http.StatusInternalServerError,
				http.StatusBadGateway,
				http.StatusServiceUnavailable,
				http.StatusGatewayTimeout,
			},
			// Document-level retries for item statuses inside an HTTP 200 bulk response.
			RetryOnDocumentStatus: []int{
				http.StatusTooManyRequests,
				http.StatusInternalServerError,
				http.StatusBadGateway,
				http.StatusServiceUnavailable,
				http.StatusGatewayTimeout,
			},
		},
		Mapping: MappingsSettings{
			AllowedModes: slices.Sorted(maps.Keys(canonicalMappingModes)),
		},
		LogstashFormat: LogstashFormatSettings{
			Enabled:         false,
			PrefixSeparator: "-",
			DateFormat:      "%Y.%m.%d",
		},
		TelemetrySettings: TelemetrySettings{
			LogRequestBody:              false,
			LogResponseBody:             false,
			LogFailedDocsInput:          false,
			LogFailedDocsInputRateLimit: time.Second,
		},
		IncludeSourceOnError: nil,
		VersionDetection: VersionDetectionSettings{
			Enabled: true,
		},
		LoadBalance: LoadBalanceSettings{Enabled: true},
	}
}

// createLogsExporter creates a new exporter for logs.
//
// Logs are directly indexed into Elasticsearch.
func createLogsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Logs, error) {
	cf := cfg.(*Config)

	handleTelemetryConfig(cf, set.Logger)

	exporter, err := newExporter(cf, set, cf.LogsIndex)
	if err != nil {
		return nil, err
	}

	exactBatchSizing := metadata.ExporterElasticsearchExactBatchSizingFeatureGate.IsEnabled()

	var qbs xexporterhelper.QueueBatchSettings
	if exactBatchSizing {
		if err := validateRequestQueue(cf); err != nil {
			return nil, err
		}
		// Use uninitialized qbs. The reference counter and the encoding
		// that NewLogsQueueBatchSettings sets only accept the pdata requests
		// of exporterhelper, and panic on any other request.
	} else {
		qbs = xexporterhelper.NewLogsQueueBatchSettings()
	}
	if len(cf.MetadataKeys) > 0 {
		partitioner := metadataKeysPartitioner{keys: cf.MetadataKeys}
		qbs.Partitioner = partitioner
		qbs.MergeCtx = partitioner.MergeCtx
	}

	if exactBatchSizing {
		return xexporterhelper.NewLogsRequest(
			ctx,
			set,
			exporter.logsToRequest,
			exporter.pushRequest,
			exporterhelperOptions(cf, exporter.Start, exporter.Shutdown, qbs)...,
		)
	}
	return exporterhelper.NewLogs(
		ctx,
		set,
		cfg,
		exporter.pushLogsData,
		exporterhelperOptions(cf, exporter.Start, exporter.Shutdown, qbs)...,
	)
}

func createMetricsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Metrics, error) {
	cf := cfg.(*Config)
	handleTelemetryConfig(cf, set.Logger)

	exporter, err := newExporter(cf, set, cf.MetricsIndex)
	if err != nil {
		return nil, err
	}

	qbs := xexporterhelper.NewMetricsQueueBatchSettings()
	if len(cf.MetadataKeys) > 0 {
		partitioner := metadataKeysPartitioner{keys: cf.MetadataKeys}
		qbs.Partitioner = partitioner
		qbs.MergeCtx = partitioner.MergeCtx
	}

	return exporterhelper.NewMetrics(
		ctx,
		set,
		cfg,
		exporter.pushMetricsData,
		exporterhelperOptions(cf, exporter.Start, exporter.Shutdown, qbs)...,
	)
}

func createTracesExporter(ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Traces, error) {
	cf := cfg.(*Config)
	handleTelemetryConfig(cf, set.Logger)

	exporter, err := newExporter(cf, set, cf.TracesIndex)
	if err != nil {
		return nil, err
	}

	exactBatchSizing := metadata.ExporterElasticsearchExactBatchSizingFeatureGate.IsEnabled()

	var qbs xexporterhelper.QueueBatchSettings
	if exactBatchSizing {
		if err := validateRequestQueue(cf); err != nil {
			return nil, err
		}
		// Use uninitialized qbs. The reference counter and the encoding
		// that NewTracesQueueBatchSettings sets only accept the pdata requests
		// of exporterhelper, and panic on any other request.
	} else {
		qbs = xexporterhelper.NewTracesQueueBatchSettings()
	}
	if len(cf.MetadataKeys) > 0 {
		partitioner := metadataKeysPartitioner{keys: cf.MetadataKeys}
		qbs.Partitioner = partitioner
		qbs.MergeCtx = partitioner.MergeCtx
	}

	if exactBatchSizing {
		return xexporterhelper.NewTracesRequest(
			ctx,
			set,
			exporter.tracesToRequest,
			exporter.pushRequest,
			exporterhelperOptions(cf, exporter.Start, exporter.Shutdown, qbs)...,
		)
	}
	return exporterhelper.NewTraces(
		ctx,
		set,
		cfg,
		exporter.pushTraceData,
		exporterhelperOptions(cf, exporter.Start, exporter.Shutdown, qbs)...,
	)
}

// createProfilesExporter creates a new exporter for profiles.
//
// Profiles are directly indexed into Elasticsearch.
func createProfilesExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (xexporter.Profiles, error) {
	cf := cfg.(*Config)

	handleTelemetryConfig(cf, set.Logger)

	exporter, err := newExporter(cf, set, "")
	if err != nil {
		return nil, err
	}

	qbs := xexporterhelper.NewProfilesQueueBatchSettings()
	if len(cf.MetadataKeys) > 0 {
		partitioner := metadataKeysPartitioner{keys: cf.MetadataKeys}
		qbs.Partitioner = partitioner
		qbs.MergeCtx = partitioner.MergeCtx
	}

	return xexporterhelper.NewProfiles(
		ctx,
		set,
		cfg,
		exporter.pushProfilesData,
		exporterhelperOptions(cf, exporter.Start, exporter.Shutdown, qbs)...,
	)
}

func exporterhelperOptions(
	cfg *Config,
	start component.StartFunc,
	shutdown component.ShutdownFunc,
	qbs xexporterhelper.QueueBatchSettings,
) []exporterhelper.Option {
	// not setting capabilities as they will default to non-mutating but will be updated
	// by the base-exporter to mutating if batching is enabled.
	return []exporterhelper.Option{
		exporterhelper.WithStart(start),
		exporterhelper.WithShutdown(shutdown),
		xexporterhelper.WithQueueBatch(cfg.QueueBatchConfig, qbs),
		// Effectively disable timeout_sender because timeout is enforced in bulk indexer.
		exporterhelper.WithTimeout(exporterhelper.TimeoutConfig{Timeout: 0}),
	}
}
