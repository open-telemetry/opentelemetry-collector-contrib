// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:generate make mdatagen

package azuremonitorexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/azuremonitorexporter"

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/microsoft/ApplicationInsights-Go/appinsights"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/xexporter"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/azuremonitorexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
)

var (
	errUnexpectedConfigurationType = errors.New("failed to cast configuration to Azure Monitor Config")
	exporters                      = sharedcomponent.NewSharedComponents()
)

// NewFactory returns a factory for Azure Monitor exporter.
func NewFactory() exporter.Factory {
	f := &factory{
		loggerInitOnce: sync.Once{},
	}
	return xexporter.NewFactory(
		metadata.Type,
		createDefaultConfig,
		xexporter.WithTraces(f.createTracesExporter, metadata.TracesStability),
		xexporter.WithLogs(f.createLogsExporter, metadata.LogsStability),
		xexporter.WithMetrics(f.createMetricsExporter, metadata.MetricsStability),
		xexporter.WithDeprecatedTypeAlias(metadata.DeprecatedType),
	)
}

// Implements the interface from go.opentelemetry.io/collector/exporter/factory.go
type factory struct {
	loggerInitOnce sync.Once
}

func createDefaultConfig() component.Config {
	clientConfig := confighttp.NewDefaultClientConfig()
	return &Config{
		ClientConfig:        clientConfig,
		MaxBatchSize:        1024,
		MaxBatchInterval:    10 * time.Second,
		SpanEventsEnabled:   false,
		QueueSettings:       metadata.NewDefaultSendingQueueConfig(),
		ShutdownTimeout:     1 * time.Second,
		CustomEventsEnabled: false,
		TagMappings: TagMappingsConfig{
			CloudRoleInstance:  []string{string(conventions.ServiceInstanceIDKey)},
			ApplicationVersion: []string{string(conventions.ServiceVersionKey)},
		},
	}
}

func (f *factory) createTracesExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Traces, error) {
	f.initLogger(set.Logger)
	config, ok := cfg.(*Config)
	if !ok || config == nil {
		return nil, errUnexpectedConfigurationType
	}
	ame, origComp, err := getOrCreateAzureMonitorExporter(config, set)
	if err != nil {
		return nil, err
	}
	shutdown := newSharedShutdown(ame, origComp)

	exp, err := exporterhelper.NewTraces(
		ctx,
		set,
		cfg,
		origComp.consumeTraces,
		exporterhelper.WithQueue(config.QueueSettings),
		exporterhelper.WithStart(ame.Start),
		exporterhelper.WithShutdown(shutdown),
	)
	if err != nil {
		return nil, errors.Join(err, shutdown(ctx))
	}
	return exp, nil
}

func (f *factory) createLogsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Logs, error) {
	f.initLogger(set.Logger)
	config, ok := cfg.(*Config)
	if !ok || config == nil {
		return nil, errUnexpectedConfigurationType
	}
	ame, origComp, err := getOrCreateAzureMonitorExporter(config, set)
	if err != nil {
		return nil, err
	}
	shutdown := newSharedShutdown(ame, origComp)

	exp, err := exporterhelper.NewLogs(
		ctx,
		set,
		cfg,
		origComp.consumeLogs,
		exporterhelper.WithQueue(config.QueueSettings),
		exporterhelper.WithStart(ame.Start),
		exporterhelper.WithShutdown(shutdown),
	)
	if err != nil {
		return nil, errors.Join(err, shutdown(ctx))
	}
	return exp, nil
}

func (f *factory) createMetricsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Metrics, error) {
	f.initLogger(set.Logger)
	config, ok := cfg.(*Config)
	if !ok || config == nil {
		return nil, errUnexpectedConfigurationType
	}
	ame, origComp, err := getOrCreateAzureMonitorExporter(config, set)
	if err != nil {
		return nil, err
	}
	shutdown := newSharedShutdown(ame, origComp)

	exp, err := exporterhelper.NewMetrics(
		ctx,
		set,
		cfg,
		origComp.consumeMetrics,
		exporterhelper.WithQueue(config.QueueSettings),
		exporterhelper.WithStart(ame.Start),
		exporterhelper.WithShutdown(shutdown),
	)
	if err != nil {
		return nil, errors.Join(err, shutdown(ctx))
	}
	return exp, nil
}

func getOrCreateAzureMonitorExporter(conf *Config, set exporter.Settings) (*sharedcomponent.SharedComponent, *azureMonitorExporter, error) {
	ame := exporters.GetOrAdd(set.ID, func() component.Component {
		return &azureMonitorExporter{
			config:   conf,
			logger:   set.Logger,
			packer:   newMetricPacker(set.Logger, conf),
			settings: set.TelemetrySettings,
		}
	})

	underlying := ame.Unwrap()
	exp, ok := underlying.(*azureMonitorExporter)
	if !ok || exp == nil {
		return nil, nil, fmt.Errorf("expected a non-nil Azure Monitor exporter, got %T", underlying)
	}
	return ame, exp, nil
}

// newSharedShutdown registers one more signal exporter as a user of the shared
// exporter and returns that signal's Shutdown. The shared exporter, and the
// transport channel it owns, only shuts down once its last user has. The
// service stops each signal's exporter in turn, and each one flushes its queue
// and batch into the channel before its Shutdown func runs.
func newSharedShutdown(ame *sharedcomponent.SharedComponent, exp *azureMonitorExporter) component.ShutdownFunc {
	exp.users.Add(1)
	var once sync.Once
	return func(ctx context.Context) error {
		var err error
		once.Do(func() {
			if exp.users.Add(-1) == 0 {
				err = ame.Shutdown(ctx)
			}
		})
		return err
	}
}

func (f *factory) initLogger(logger *zap.Logger) {
	f.loggerInitOnce.Do(func() {
		if checkedEntry := logger.Check(zap.DebugLevel, ""); checkedEntry != nil {
			appinsights.NewDiagnosticsMessageListener(func(msg string) error {
				logger.Debug(msg)
				return nil
			})
		}
	})
}
