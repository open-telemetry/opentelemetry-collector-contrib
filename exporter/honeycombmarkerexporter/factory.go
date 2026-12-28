// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package honeycombmarkerexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/honeycombmarkerexporter"

import (
	"context"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/xexporter"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/honeycombmarkerexporter/internal/metadata"
)

func NewFactory() exporter.Factory {
	return xexporter.NewFactory(
		metadata.Type,
		createDefaultConfig,
		xexporter.WithLogs(createLogsExporter, metadata.LogsStability),
		xexporter.WithDeprecatedTypeAlias(metadata.DeprecatedType),
	)
}

func createDefaultConfig() component.Config {
	clientConfig := confighttp.NewDefaultClientConfig()
	// Response bodies are only drained or quoted in error messages, so cap how much is read.
	clientConfig.ResponseBody = configoptional.Some(confighttp.ResponseBody{
		MaxSize:        defaultMaxResponseBodySize,
		MaxSizeHandler: "truncate",
	})

	queueSettings := exporterhelper.NewDefaultQueueConfig()
	batchCfg := *queueSettings.Batch.GetOrInsertDefault()
	queueSettings.Batch = configoptional.Default(batchCfg)

	return &Config{
		ClientConfig:  clientConfig,
		APIURL:        "https://api.honeycomb.io",
		QueueSettings: configoptional.Default(queueSettings),
	}
}

func createLogsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Logs, error) {
	cf := cfg.(*Config)

	logsExp, err := newHoneycombLogsExporter(set, cf)
	if err != nil {
		return nil, err
	}

	return exporterhelper.NewLogs(
		ctx,
		set,
		cfg,
		logsExp.exportMarkers,
		exporterhelper.WithTimeout(exporterhelper.TimeoutConfig{Timeout: 0}),
		exporterhelper.WithRetry(cf.BackOffConfig),
		exporterhelper.WithQueue(cf.QueueSettings),
		exporterhelper.WithStart(logsExp.start),
	)
}

// defaultMaxResponseBodySize is the default limit, in bytes, on how much of a response body is read.
const defaultMaxResponseBodySize = 1 << 20 // 1 MiB
