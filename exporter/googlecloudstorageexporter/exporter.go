// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudstorageexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/googlecloudstorageexporter"

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"cloud.google.com/go/storage"
	"github.com/google/uuid"
	"github.com/lestrrat-go/strftime"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
	"google.golang.org/api/option"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression"
)

type signalType string

const (
	signalTypeLogs    signalType = "logs"
	signalTypeTraces  signalType = "traces"
	signalTypeMetrics signalType = "metrics"
)

var (
	errNotLogsMarshaler    = errors.New("extension is not a logs marshaler")
	errNotTracesMarshaler  = errors.New("extension is not a traces marshaler")
	errNotMetricsMarshaler = errors.New("extension is not a metrics marshaler")
)

var validSignals = []signalType{signalTypeLogs, signalTypeTraces, signalTypeMetrics}

type storageExporter struct {
	cfg              *Config
	logsMarshaler    plog.Marshaler
	tracesMarshaler  ptrace.Marshaler
	metricsMarshaler pmetric.Marshaler
	storageClient    *storage.Client
	bucketHandle     *storage.BucketHandle
	logger           *zap.Logger
	partitionFormat  *strftime.Strftime
	writer           xcompression.Writer
	signal           signalType
}

var (
	_ exporter.Logs    = (*storageExporter)(nil)
	_ exporter.Traces  = (*storageExporter)(nil)
	_ exporter.Metrics = (*storageExporter)(nil)
)

func newGCSExporter(
	ctx context.Context,
	cfg *Config,
	logger *zap.Logger,
	signal signalType,
) (*storageExporter, error) {
	return newStorageExporter(
		ctx,
		cfg,
		metadata.ZoneWithContext,
		metadata.ProjectIDWithContext,
		logger,
		signal,
	)
}

func newStorageExporter(
	ctx context.Context,
	cfg *Config,
	getZone func(context.Context) (string, error),
	getProjectID func(context.Context) (string, error),
	logger *zap.Logger,
	signal signalType,
) (*storageExporter, error) {
	// Validate signal type
	switch signal {
	case signalTypeLogs, signalTypeTraces, signalTypeMetrics: // valid
	default:
		return nil, fmt.Errorf("signal type %q not recognized, valid values are %v", signal, validSignals)
	}

	errMsg := "failed to determine %s: not set in exporter config '%s' and unable to retrieve from metadata: %w"

	if cfg.Bucket.Region == "" {
		var err error
		if cfg.Bucket.Region, err = getZone(ctx); err != nil {
			return nil, fmt.Errorf(errMsg, "region", "bucket.region", err)
		}
	}

	if cfg.Bucket.ProjectID == "" {
		var err error
		if cfg.Bucket.ProjectID, err = getProjectID(ctx); err != nil {
			return nil, fmt.Errorf(errMsg, "project ID", "bucket.project_id", err)
		}
	}

	var partitionFormat *strftime.Strftime
	if cfg.Bucket.Partition.Format != "" {
		var err error
		partitionFormat, err = strftime.New(cfg.Bucket.Partition.Format)
		if err != nil {
			// should not happen here, prevented by config.Validate
			return nil, fmt.Errorf("failed to parse partition format: %w", err)
		}
	}

	var writer xcompression.Writer
	if cfg.Bucket.Compression.IsCompressed() {
		var err error
		writer, err = xcompression.NewWriterFactory().NewWriter(cfg.Bucket.Compression, compressionParams(cfg.Bucket.Compression))
		if err != nil {
			return nil, fmt.Errorf("failed to create compression writer: %w", err)
		}
	}

	return &storageExporter{
		cfg:             cfg,
		logger:          logger,
		partitionFormat: partitionFormat,
		signal:          signal,
		writer:          writer,
	}, nil
}

// compressionParams returns the default level of the compression type.
func compressionParams(compression configcompression.Type) configcompression.CompressionParams {
	if compression == configcompression.TypeZstd {
		return configcompression.CompressionParams{Level: 3}
	}
	return configcompression.CompressionParams{Level: configcompression.DefaultCompressionLevel}
}

func (s *storageExporter) Start(ctx context.Context, host component.Host) error {
	// Initialize default marshalers
	s.logsMarshaler = &plog.JSONMarshaler{}
	s.tracesMarshaler = &ptrace.JSONMarshaler{}
	s.metricsMarshaler = &pmetric.JSONMarshaler{}

	// Load encoding extension if configured
	if s.cfg.Encoding != nil {
		switch s.signal {
		case signalTypeLogs:
			logsEncoding, err := loadExtension[plog.Marshaler](host, *s.cfg.Encoding, "logs marshaler", errNotLogsMarshaler)
			if err != nil {
				return fmt.Errorf("failed to load logs extension: %w", err)
			}
			s.logsMarshaler = logsEncoding
		case signalTypeTraces:
			tracesEncoding, err := loadExtension[ptrace.Marshaler](host, *s.cfg.Encoding, "traces marshaler", errNotTracesMarshaler)
			if err != nil {
				if !errors.Is(err, errNotTracesMarshaler) {
					return fmt.Errorf("failed to load traces extension: %w", err)
				}
				s.logger.Warn("Configured encoding extension does not support traces, falling back to JSON marshaler", zap.String("encoding", s.cfg.Encoding.String()))
			} else {
				s.tracesMarshaler = tracesEncoding
			}
		case signalTypeMetrics:
			metricsEncoding, err := loadExtension[pmetric.Marshaler](host, *s.cfg.Encoding, "metrics marshaler", errNotMetricsMarshaler)
			if err != nil {
				if !errors.Is(err, errNotMetricsMarshaler) {
					return fmt.Errorf("failed to load metrics extension: %w", err)
				}
				s.logger.Warn("Configured encoding extension does not support metrics, falling back to JSON marshaler", zap.String("encoding", s.cfg.Encoding.String()))
			} else {
				s.metricsMarshaler = metricsEncoding
			}
		}
	}

	// TODO Add option for authenticator
	var clientOpts []option.ClientOption
	if s.cfg.UniverseDomain != "" {
		clientOpts = append(clientOpts, option.WithUniverseDomain(s.cfg.UniverseDomain))
	}
	client, err := storage.NewClient(ctx, clientOpts...)
	if err != nil {
		return fmt.Errorf("failed to create storage client: %w", err)
	}

	bucketHandle := client.Bucket(s.cfg.Bucket.Name)

	if s.cfg.Bucket.ReuseIfExists {
		// Check if bucket exists without attempting to create it
		_, err = bucketHandle.Attrs(ctx)
		if err != nil {
			if errors.Is(err, storage.ErrBucketNotExist) {
				return fmt.Errorf("bucket %q does not exist and reuse_if_exists is true (bucket must be created externally): %w", s.cfg.Bucket.Name, err)
			}
			// Return error if it's a permission issue or network failure
			return fmt.Errorf("failed to get bucket attributes: %w", err)
		}
		s.logger.Info("Using existing bucket", zap.String("bucket", s.cfg.Bucket.Name))
	} else {
		// Attempt to create the bucket
		err = bucketHandle.Create(ctx, s.cfg.Bucket.ProjectID, &storage.BucketAttrs{
			Location: s.cfg.Bucket.Region,
		})
		if err != nil {
			return fmt.Errorf("failed to create storage bucket %q: %w", s.cfg.Bucket.Name, err)
		}
		s.logger.Info("Created bucket", zap.String("bucket", s.cfg.Bucket.Name))
	}

	s.bucketHandle = client.Bucket(s.cfg.Bucket.Name)
	s.storageClient = client
	return nil
}

func (s *storageExporter) Shutdown(_ context.Context) error {
	if s.storageClient != nil {
		return s.storageClient.Close()
	}
	return nil
}

func (*storageExporter) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

func (s *storageExporter) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	buf, err := s.logsMarshaler.MarshalLogs(ld)
	if err != nil {
		return consumererror.NewPermanent(fmt.Errorf("failed to marshal logs: %w", err))
	}

	attributePartition := ""
	if ld.ResourceLogs().Len() > 0 {
		attributePartition = s.attributePartition(ld.ResourceLogs().At(0).Resource())
	}

	if err = s.uploadFile(ctx, buf, attributePartition); err != nil {
		return fmt.Errorf("failed to upload logs: %w", err)
	}
	return nil
}

func (s *storageExporter) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	buf, err := s.tracesMarshaler.MarshalTraces(td)
	if err != nil {
		return consumererror.NewPermanent(fmt.Errorf("failed to marshal traces: %w", err))
	}

	attributePartition := ""
	if td.ResourceSpans().Len() > 0 {
		attributePartition = s.attributePartition(td.ResourceSpans().At(0).Resource())
	}

	if err = s.uploadFile(ctx, buf, attributePartition); err != nil {
		return fmt.Errorf("failed to upload traces: %w", err)
	}
	return nil
}

func (s *storageExporter) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	buf, err := s.metricsMarshaler.MarshalMetrics(md)
	if err != nil {
		return consumererror.NewPermanent(fmt.Errorf("failed to marshal metrics: %w", err))
	}

	attributePartition := ""
	if md.ResourceMetrics().Len() > 0 {
		attributePartition = s.attributePartition(md.ResourceMetrics().At(0).Resource())
	}

	if err = s.uploadFile(ctx, buf, attributePartition); err != nil {
		return fmt.Errorf("failed to upload metrics: %w", err)
	}
	return nil
}

// attributePartition returns the sanitized resource_attrs_to_gcs partition segment for the
// resource, or "" when the mapping is unset, the attribute is absent, or it sanitizes empty.
func (s *storageExporter) attributePartition(res pcommon.Resource) string {
	if key := s.cfg.ResourceAttrsToGCS.Prefix; key != "" {
		if value, ok := res.Attributes().Get(key); ok {
			return sanitizePartitionSegment(value.AsString())
		}
	}
	return ""
}

// sanitizePartitionSegment normalizes an untrusted attribute value for use in an object
// name via path.Clean (collapses "//", drops "."/".."/empty segments). The leading "/"
// prevents traversal above the root and is then trimmed.
func sanitizePartitionSegment(value string) string {
	return strings.TrimPrefix(path.Clean("/"+value), "/")
}

// generateFilename builds the object name with the layout (each segment optional, skipped
// when empty):
//
//	<partitionPrefix>/<attributePartition>/<partitionFormat>/<filePrefix>_<uniqueID>[.ext]
//
// filePrefix joins uniqueID with "_" (or "/" when it ends in "/"); attributePartition comes
// from resource_attrs_to_gcs; the .gz/.zst extension is appended when compression is set.
func generateFilename(
	uniqueID, filePrefix, partitionPrefix, attributePartition string,
	compression configcompression.Type,
	partitionFormat *strftime.Strftime,
	now time.Time,
) string {
	filename := uniqueID
	if filePrefix != "" {
		if strings.HasSuffix(filePrefix, "/") {
			filename = filePrefix + uniqueID
		} else {
			filename = filePrefix + "_" + uniqueID
		}
	}

	if partitionFormat != nil {
		partition := partitionFormat.FormatString(now)
		if !strings.HasSuffix(partition, "/") {
			partition += "/"
		}
		filename = partition + filename
	}

	if attributePartition != "" {
		if !strings.HasSuffix(attributePartition, "/") {
			attributePartition += "/"
		}
		filename = attributePartition + filename
	}

	if partitionPrefix != "" {
		if !strings.HasSuffix(partitionPrefix, "/") {
			partitionPrefix += "/"
		}
		filename = partitionPrefix + filename
	}

	return xcompression.AppendFileExtension(filename, compression)
}

func (s *storageExporter) uploadFile(ctx context.Context, content []byte, attributePartition string) (err error) {
	if len(content) == 0 {
		s.logger.Info("No content to upload")
		return nil
	}

	// Compress the content if compression is configured
	compressedContent, err := s.compressContent(content)
	if err != nil {
		return fmt.Errorf("failed to compress content: %w", err)
	}

	// if we have multiple files coming, we need to make sure the name is unique so they do
	// not overwrite each other
	uniqueID := uuid.New().String()
	filename := generateFilename(
		uniqueID,
		s.cfg.Bucket.FilePrefix,
		s.cfg.Bucket.Partition.Prefix,
		attributePartition,
		s.cfg.Bucket.Compression,
		s.partitionFormat,
		time.Now().UTC(),
	)

	writer := s.bucketHandle.Object(filename).NewWriter(ctx)
	_, err = writer.Write(compressedContent)
	// Close must always be called to release the writer. Small payloads are
	// buffered, so server-side failures are usually only reported by Close.
	// If Write already failed, Close reports the same failure.
	if closeErr := writer.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		s.logger.Error(
			"Failed to upload file",
			zap.Error(err),
			zap.String("filename", filename),
			zap.String("bucket", s.cfg.Bucket.Name),
		)
		err = fmt.Errorf("failed to write to file: %w", err)
		// A canceled or expired context says nothing about the payload, so
		// leave it retryable.
		if !storage.ShouldRetry(err) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			err = consumererror.NewPermanent(err)
		}
		return err
	}
	s.logger.Info(
		"New file uploaded",
		zap.String("filename", filename),
		zap.String("bucket", s.cfg.Bucket.Name),
		zap.Int("size", len(compressedContent)),
	)
	return nil
}

func (s *storageExporter) compressContent(raw []byte) ([]byte, error) {
	if s.writer == nil {
		return raw, nil
	}
	content := bytes.NewBuffer(nil)
	if _, err := s.writer.CompressBytes(content, raw); err != nil {
		return nil, err
	}
	return content.Bytes(), nil
}

// loadExtension tries to load an available extension for the given id.
func loadExtension[T any](host component.Host, id component.ID, _ string, errNotMarshaler error) (T, error) {
	var zero T
	ext, ok := host.GetExtensions()[id]
	if !ok {
		return zero, fmt.Errorf("unknown extension %q", id)
	}
	extT, ok := ext.(T)
	if !ok {
		return zero, fmt.Errorf("extension %q: %w", id, errNotMarshaler)
	}
	return extT, nil
}
