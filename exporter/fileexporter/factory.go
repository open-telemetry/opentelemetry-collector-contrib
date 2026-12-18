// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/fileexporter"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/DeRuina/timberjack"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.opentelemetry.io/collector/exporter/xexporter"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/fileexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
)

const (
	// the number of old log files to retain
	defaultMaxBackups = 100

	// the format of encoded telemetry data
	formatTypeJSON  = "json"
	formatTypeProto = "proto"

	// the type of compression codec
	compressionZSTD = "zstd"

	defaultMaxOpenFiles = 100

	defaultResourceAttribute = "fileexporter.path_segment"

	// Permissions used when creating new export files.
	defaultFilePermissions = 0o644
)

type FileExporter interface {
	component.Component
	consumeTraces(_ context.Context, td ptrace.Traces) error
	consumeMetrics(_ context.Context, md pmetric.Metrics) error
	consumeLogs(_ context.Context, ld plog.Logs) error
	consumeProfiles(_ context.Context, pd pprofile.Profiles) error
}

// NewFactory creates a factory for OTLP exporter.
func NewFactory() exporter.Factory {
	return xexporter.NewFactory(
		metadata.Type,
		createDefaultConfig,
		xexporter.WithTraces(createTracesExporter, metadata.TracesStability),
		xexporter.WithMetrics(createMetricsExporter, metadata.MetricsStability),
		xexporter.WithLogs(createLogsExporter, metadata.LogsStability),
		xexporter.WithProfiles(createProfilesExporter, metadata.ProfilesStability),
	)
}

func createDefaultConfig() component.Config {
	return &Config{
		FormatType: formatTypeJSON,
		Rotation:   &Rotation{MaxBackups: defaultMaxBackups},
		GroupBy: &GroupBy{
			ResourceAttribute: defaultResourceAttribute,
			MaxOpenFiles:      defaultMaxOpenFiles,
		},
	}
}

func createTracesExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Traces, error) {
	fe, err := getOrCreateFileExporter(cfg, set.Logger)
	if err != nil {
		return nil, err
	}
	return exporterhelper.NewTraces(
		ctx,
		set,
		cfg,
		fe.consumeTraces,
		exporterhelper.WithStart(fe.Start),
		exporterhelper.WithShutdown(fe.Shutdown),
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}),
	)
}

func createMetricsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Metrics, error) {
	fe, err := getOrCreateFileExporter(cfg, set.Logger)
	if err != nil {
		return nil, err
	}
	return exporterhelper.NewMetrics(
		ctx,
		set,
		cfg,
		fe.consumeMetrics,
		exporterhelper.WithStart(fe.Start),
		exporterhelper.WithShutdown(fe.Shutdown),
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}),
	)
}

func createLogsExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (exporter.Logs, error) {
	fe, err := getOrCreateFileExporter(cfg, set.Logger)
	if err != nil {
		return nil, err
	}
	return exporterhelper.NewLogs(
		ctx,
		set,
		cfg,
		fe.consumeLogs,
		exporterhelper.WithStart(fe.Start),
		exporterhelper.WithShutdown(fe.Shutdown),
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}),
	)
}

func createProfilesExporter(
	ctx context.Context,
	set exporter.Settings,
	cfg component.Config,
) (xexporter.Profiles, error) {
	fe, err := getOrCreateFileExporter(cfg, set.Logger)
	if err != nil {
		return nil, err
	}
	return xexporterhelper.NewProfiles(
		ctx,
		set,
		cfg,
		fe.consumeProfiles,
		exporterhelper.WithStart(fe.Start),
		exporterhelper.WithShutdown(fe.Shutdown),
		exporterhelper.WithCapabilities(consumer.Capabilities{MutatesData: false}),
	)
}

// getOrCreateFileExporter creates a FileExporter and caches it for a particular configuration,
// or returns the already cached one. Caching is required because the factory is asked trace and
// metric receivers separately when it gets CreateTraces() and CreateMetrics()
// but they must not create separate objects, they must use one Exporter object per configuration.
func getOrCreateFileExporter(cfg component.Config, logger *zap.Logger) (FileExporter, error) {
	conf := cfg.(*Config)
	fe := exporters.GetOrAdd(cfg, func() component.Component {
		return newFileExporter(conf, logger)
	})

	c := fe.Unwrap()
	file, ok := c.(FileExporter)
	if !ok {
		return nil, fmt.Errorf("expected a shared file exporter, got %T", c)
	}
	return file, nil
}

func newFileExporter(conf *Config, logger *zap.Logger) FileExporter {
	if conf.GroupBy == nil || !conf.GroupBy.Enabled {
		return &fileExporter{
			conf:   conf,
			logger: logger,
		}
	}

	return &groupingFileExporter{
		conf:   conf,
		logger: logger,
	}
}

func newFileWriter(path string, shouldAppend bool, rotation *Rotation, flushInterval time.Duration, export exportFunc, compression string, compressionLevel int, logger *zap.Logger) (*fileWriter, error) {
	var baseWriter io.WriteCloser
	var wc io.WriteCloser

	if rotation == nil {
		if !shouldAppend {
			if err := truncateRegularFile(path); err != nil {
				return nil, err
			}
		}
		// Always append so a writer that still holds the file open never
		// overwrites data written by another writer.
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, defaultFilePermissions)
		if err != nil {
			return nil, err
		}
		baseWriter = f
	} else {
		baseWriter = &timberjack.Logger{
			Filename:    path,
			MaxSize:     rotation.MaxMegabytes,
			MaxAge:      rotation.MaxDays,
			MaxBackups:  rotation.MaxBackups,
			LocalTime:   rotation.LocalTime,
			FileMode:    defaultFilePermissions,
			Compression: "none", // ensure compression is handled by the collector
		}
	}

	switch {
	case compression != "" && metadata.ExporterFileNativeCompressionFeatureGate.IsEnabled():
		var err error
		wc, err = newCompressingWriter(baseWriter, compression, compressionLevel, rotation)
		if err != nil {
			baseWriter.Close()
			return nil, err
		}
	case rotation == nil:
		wc = newBufferedWriteCloser(baseWriter)
	default:
		wc = baseWriter
	}

	return &fileWriter{
		path:          path,
		file:          wc,
		logger:        logger,
		exporter:      export,
		flushInterval: flushInterval,
	}, nil
}

// truncateRegularFile empties path if it is an existing regular file.
// It is done separately from opening the file because on Windows,
// O_TRUNC|O_APPEND opens the file with write access that does not force
// writes to the end. Other files, such as /dev/stdout or a FIFO, are left
// alone, as O_TRUNC would ignore them.
func truncateRegularFile(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	return os.Truncate(path, 0)
}

// This is the map of already created File exporters for particular configurations.
// We maintain this map because the Factory is asked trace and metric receivers separately
// when it gets CreateTraces() and CreateMetrics() but they must not
// create separate objects, they must use one Exporter object per configuration.
var exporters = sharedcomponent.NewSharedComponents()
