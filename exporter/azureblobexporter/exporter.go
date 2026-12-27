// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/azureblobexporter"

import (
	"bytes"
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/appendblob"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pipeline"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression"
)

type azureBlobExporter struct {
	config           *Config
	logger           *zap.Logger
	client           azblobClient
	signal           pipeline.Signal
	marshaller       *marshaller
	blobNameTemplate *blobNameTemplate
	timeLocation     *time.Location
	writer           xcompression.Writer
}

type blobNameTemplate struct {
	marker  []byte
	metrics *template.Template
	logs    *template.Template
	traces  *template.Template
}

func getAttrStandalone(attrs pcommon.Map, key string) any {
	if val, ok := attrs.Get(key); ok {
		return val.AsRaw()
	}
	return nil
}

// tempFuncs take the template's root object, which is the whole payload with
// template_scope request, or a view of one resource entry with template_scope
// resource.
var tempFuncs = template.FuncMap{
	"getResourceSpanAttr": func(traces any, rmIndex int, key string) (any, error) {
		rs, ok, err := resourceSpansAt(traces, rmIndex)
		if !ok {
			return nil, err
		}
		return getAttrStandalone(rs.Resource().Attributes(), key), nil
	},
	"getResourceMetricAttr": func(metrics any, rmIndex int, key string) (any, error) {
		rm, ok, err := resourceMetricsAt(metrics, rmIndex)
		if !ok {
			return nil, err
		}
		return getAttrStandalone(rm.Resource().Attributes(), key), nil
	},
	"getResourceLogAttr": func(logs any, rlIndex int, key string) (any, error) {
		rl, ok, err := resourceLogsAt(logs, rlIndex)
		if !ok {
			return nil, err
		}
		return getAttrStandalone(rl.Resource().Attributes(), key), nil
	},
	"getScopeSpanAttr": func(traces any, rmIndex, ilsIndex int, key string) (any, error) {
		rs, ok, err := resourceSpansAt(traces, rmIndex)
		if !ok {
			return nil, err
		}
		if rs.ScopeSpans().Len() > 0 {
			ils := rs.ScopeSpans().At(ilsIndex)
			return getAttrStandalone(ils.Scope().Attributes(), key), nil
		}
		return nil, nil
	},
	"getScopeMetricAttr": func(metrics any, rmIndex, ilsIndex int, key string) (any, error) {
		rm, ok, err := resourceMetricsAt(metrics, rmIndex)
		if !ok {
			return nil, err
		}
		if rm.ScopeMetrics().Len() > 0 {
			ils := rm.ScopeMetrics().At(ilsIndex)
			return getAttrStandalone(ils.Scope().Attributes(), key), nil
		}
		return nil, nil
	},
	"getScopeLogAttr": func(logs any, rlIndex, ilsIndex int, key string) (any, error) {
		rl, ok, err := resourceLogsAt(logs, rlIndex)
		if !ok {
			return nil, err
		}
		if rl.ScopeLogs().Len() > 0 {
			ils := rl.ScopeLogs().At(ilsIndex)
			return getAttrStandalone(ils.Scope().Attributes(), key), nil
		}
		return nil, nil
	},
	"getSpan": func(traces any, rmIndex, ilsIndex, spanIndex int) (any, error) {
		rs, ok, err := resourceSpansAt(traces, rmIndex)
		if err != nil {
			return nil, err
		}
		if ok && rs.ScopeSpans().Len() > 0 {
			ils := rs.ScopeSpans().At(ilsIndex)
			if ils.Spans().Len() > 0 {
				return ils.Spans().At(spanIndex), nil
			}
		}
		return ptrace.Span{}, nil
	},
	"getMetric": func(metrics any, rmIndex, ilsIndex, metricIndex int) (any, error) {
		rm, ok, err := resourceMetricsAt(metrics, rmIndex)
		if err != nil {
			return nil, err
		}
		if ok && rm.ScopeMetrics().Len() > 0 {
			ils := rm.ScopeMetrics().At(ilsIndex)
			if ils.Metrics().Len() > 0 {
				return ils.Metrics().At(metricIndex), nil
			}
		}
		return pmetric.Metric{}, nil
	},
	"getLogRecord": func(logs any, rlIndex, ilsIndex, logIndex int) (any, error) {
		rl, ok, err := resourceLogsAt(logs, rlIndex)
		if err != nil {
			return nil, err
		}
		if ok && rl.ScopeLogs().Len() > 0 {
			ils := rl.ScopeLogs().At(ilsIndex)
			if ils.LogRecords().Len() > 0 {
				return ils.LogRecords().At(logIndex), nil
			}
		}
		return plog.LogRecord{}, nil
	},
}

type azblobClient interface {
	UploadStream(ctx context.Context, containerName, blobName string, body io.Reader, o *azblob.UploadStreamOptions) (azblob.UploadStreamResponse, error)
	URL() string
	AppendBlock(ctx context.Context, containerName, blobName string, data []byte, o *appendblob.AppendBlockOptions) error
}

type azblobClientImpl struct {
	client *azblob.Client
}

func (c *azblobClientImpl) UploadStream(ctx context.Context, containerName, blobName string, body io.Reader, o *azblob.UploadStreamOptions) (azblob.UploadStreamResponse, error) {
	return c.client.UploadStream(ctx, containerName, blobName, body, o)
}

func (c *azblobClientImpl) URL() string {
	return c.client.URL()
}

func (c *azblobClientImpl) AppendBlock(ctx context.Context, containerName, blobName string, data []byte, o *appendblob.AppendBlockOptions) error {
	containerClient := c.client.ServiceClient().NewContainerClient(containerName)
	appendBlobClient := containerClient.NewAppendBlobClient(blobName)

	_, err := appendBlobClient.AppendBlock(ctx, newReadSeekCloserWrapper(data), o)
	if err == nil {
		return nil
	}

	// Handle BlobNotFound error by creating the blob and retrying
	var cerr *azcore.ResponseError
	if errors.As(err, &cerr) && cerr.ErrorCode == "BlobNotFound" {
		if _, err = appendBlobClient.Create(ctx, nil); err != nil {
			return fmt.Errorf("failed to create append blob: %w", err)
		}

		_, err = appendBlobClient.AppendBlock(ctx, newReadSeekCloserWrapper(data), o)
		if err != nil {
			return fmt.Errorf("failed to append block after creation: %w", err)
		}
		return nil
	}

	return fmt.Errorf("failed to append block: %w", err)
}

func newAzureBlobExporter(config *Config, logger *zap.Logger, signal pipeline.Signal) (*azureBlobExporter, error) {
	var w xcompression.Writer
	if config.Compression.IsCompressed() {
		writer, err := xcompression.NewWriterFactory().NewWriter(config.Compression, config.CompressionSettings)
		if err != nil {
			return nil, fmt.Errorf("failed to create compression writer: %w", err)
		}
		w = writer
	}

	return &azureBlobExporter{
		config:           config,
		logger:           logger,
		signal:           signal,
		blobNameTemplate: &blobNameTemplate{},
		writer:           w,
	}, nil
}

func randomInRange(low, hi int) int {
	return low + rand.IntN(hi-low)
}

func (e *azureBlobExporter) start(_ context.Context, host component.Host) error {
	var err error

	// create marshaller
	e.marshaller, err = newMarshaller(e.config, host)
	if err != nil {
		return err
	}

	// create client based on auth type
	authType := e.config.Auth.Type
	azblobClient := &azblobClientImpl{}
	e.client = azblobClient
	switch authType {
	case ConnectionString:
		azblobClient.client, err = azblob.NewClientFromConnectionString(string(e.config.Auth.ConnectionString), nil)
		if err != nil {
			return fmt.Errorf("failed to create client from connection string: %w", err)
		}
	case ServicePrincipal:
		cred, err := azidentity.NewClientSecretCredential(
			e.config.Auth.TenantID,
			e.config.Auth.ClientID,
			string(e.config.Auth.ClientSecret),
			nil,
		)
		if err != nil {
			return fmt.Errorf("failed to create service principal credential: %w", err)
		}
		azblobClient.client, err = azblob.NewClient(e.config.URL, cred, nil)
		if err != nil {
			return fmt.Errorf("failed to create client with service principal: %w", err)
		}
	case SystemManagedIdentity:
		cred, err := azidentity.NewManagedIdentityCredential(nil)
		if err != nil {
			return fmt.Errorf("failed to create system managed identity credential: %w", err)
		}
		azblobClient.client, err = azblob.NewClient(e.config.URL, cred, nil)
		if err != nil {
			return fmt.Errorf("failed to create client with system managed identity: %w", err)
		}
	case UserManagedIdentity:
		cred, err := azidentity.NewManagedIdentityCredential(&azidentity.ManagedIdentityCredentialOptions{
			ID: azidentity.ClientID(e.config.Auth.ClientID),
		})
		if err != nil {
			return fmt.Errorf("failed to create user managed identity credential: %w", err)
		}
		azblobClient.client, err = azblob.NewClient(e.config.URL, cred, nil)
		if err != nil {
			return fmt.Errorf("failed to create client with user managed identity: %w", err)
		}
	case WorkloadIdentity:
		cred, err := azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{
			ClientID:      e.config.Auth.ClientID,
			TenantID:      e.config.Auth.TenantID,
			TokenFilePath: e.config.Auth.FederatedTokenFile,
		})
		if err != nil {
			return fmt.Errorf("failed to create workload identity credential: %w", err)
		}
		azblobClient.client, err = azblob.NewClient(e.config.URL, cred, nil)
		if err != nil {
			return fmt.Errorf("failed to create client with workload identity: %w", err)
		}
	default:
		return fmt.Errorf("unsupported authentication type: %s", authType)
	}

	if e.config.BlobNameFormat.TemplateEnabled {
		// pre-parse templates to catch error early
		e.blobNameTemplate = &blobNameTemplate{}
		if e.config.BlobNameFormat.TimeParserEnabled {
			// Use a per-exporter delimiter independent of the rendered data.
			e.blobNameTemplate.marker = make([]byte, 16)
			_, _ = cryptorand.Read(e.blobNameTemplate.marker)
		}
		var err error

		e.blobNameTemplate.metrics, err = e.blobNameTemplate.parse("metrics", e.config.BlobNameFormat.MetricsFormat)
		if err != nil {
			return fmt.Errorf("failed to parse metrics blob name template: %w", err)
		}

		e.blobNameTemplate.logs, err = e.blobNameTemplate.parse("logs", e.config.BlobNameFormat.LogsFormat)
		if err != nil {
			return fmt.Errorf("failed to parse logs blob name template: %w", err)
		}

		e.blobNameTemplate.traces, err = e.blobNameTemplate.parse("traces", e.config.BlobNameFormat.TracesFormat)
		if err != nil {
			return fmt.Errorf("failed to parse traces blob name template: %w", err)
		}
	}

	if tz := strings.TrimSpace(e.config.BlobNameFormat.Timezone); tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return fmt.Errorf("failed to load timezone: %w", err)
		}
		e.timeLocation = loc
	} else {
		e.timeLocation = nil
	}

	return nil
}

func (e *azureBlobExporter) generateBlobNameWithCompression(signal pipeline.Signal, telemetryData any) (string, error) {
	var format string
	switch signal {
	case pipeline.SignalMetrics:
		format = e.config.BlobNameFormat.MetricsFormat
	case pipeline.SignalLogs:
		format = e.config.BlobNameFormat.LogsFormat
	case pipeline.SignalTraces:
		format = e.config.BlobNameFormat.TracesFormat
	default:
		return "", fmt.Errorf("unsupported signal type: %v", signal)
	}

	layout := blobNameLayout{text: format}
	if e.config.BlobNameFormat.TemplateEnabled {
		// Render template with telemetry data
		rendered, err := e.renderBlobNameTemplate(signal, telemetryData)
		if err != nil {
			e.logger.Warn("Failed to execute blob name template, using default blob name format", zap.Error(err))
		} else {
			layout = rendered
		}
	}

	return e.finalizeBlobName(e.resolveBlobName(e.now(), layout)), nil
}

func (e *azureBlobExporter) now() time.Time {
	now := time.Now()
	if e.timeLocation != nil {
		now = now.In(e.timeLocation)
	}
	return now
}

// resolvedBlobName is a blob name with every deterministic part applied. The
// final name is prefix + suffix, with the random serial number inserted
// between them when enabled.
type resolvedBlobName struct {
	prefix string
	suffix string
}

// resolveBlobName applies every deterministic part of the blob name: time
// formatting at now, the position of the serial number, and the compression
// extension. Only the random serial number is left for finalizeBlobName.
// Partitioning groups by this result, so any new deterministic part of the
// name must be applied here; applying it later could give two groups the same
// final blob name, and the second upload would overwrite the first.
func (e *azureBlobExporter) resolveBlobName(now time.Time, layout blobNameLayout) resolvedBlobName {
	format := layout.text
	var resolved resolvedBlobName
	if e.config.BlobNameFormat.SerialNumEnabled && e.config.BlobNameFormat.SerialNumBeforeExtension {
		// The serial number goes before the file extension if there is one
		ext := filepath.Ext(format)
		resolved = resolvedBlobName{
			prefix: e.parseTimeInBlobName(now, strings.TrimSuffix(format, ext), layout.values),
			suffix: ext,
		}
	} else {
		// The serial number goes after any potential file extension to minimize performance impact when high throughput
		resolved = resolvedBlobName{prefix: e.parseTimeInBlobName(now, format, layout.values)}
	}

	resolved.suffix = xcompression.AppendFileExtension(resolved.suffix, e.config.Compression)
	return resolved
}

// finalizeBlobName adds the random serial number, if enabled, to a resolved blob name.
func (e *azureBlobExporter) finalizeBlobName(resolved resolvedBlobName) string {
	if !e.config.BlobNameFormat.SerialNumEnabled {
		return resolved.prefix + resolved.suffix
	}
	return fmt.Sprintf("%s_%d%s", resolved.prefix, randomInRange(0, int(e.config.BlobNameFormat.SerialNumRange)), resolved.suffix)
}

func (e *azureBlobExporter) parseTimeInBlobName(now time.Time, format string, values []nameRange) string {
	if !e.config.BlobNameFormat.TimeParserEnabled {
		return format
	}

	ranges := e.config.BlobNameFormat.TimeParserRanges
	if len(ranges) == 0 {
		if len(values) == 0 {
			return now.Format(format)
		}
		// A common layout is a resource attribute followed by a date path.
		if len(values) == 1 && values[0].start == 0 {
			end := min(values[0].end, len(format))
			return format[:end] + now.Format(format[end:])
		}
	}

	parsed := []nameRange{{0, len(format)}}
	if len(ranges) > 0 {
		parsed = make([]nameRange, 0, len(ranges))
	}
	for _, r := range ranges {
		start, end, err := parseRange(r)
		if err != nil {
			e.logger.Warn("Invalid time_parser_range, skipping", zap.String("range", r), zap.Error(err))
			continue
		}
		if start >= len(format) {
			continue
		}
		parsed = append(parsed, nameRange{start, min(end, len(format))})
	}
	slices.SortStableFunc(parsed, func(a, b nameRange) int {
		return cmp.Compare(a.start, b.start)
	})

	// Keep offsets in the original name even when formatting changes its length.
	var result strings.Builder
	result.Grow(len(format))
	cursor := 0
	for _, r := range parsed {
		start := max(cursor, r.start)
		if start >= r.end {
			continue
		}
		result.WriteString(format[cursor:start])
		// Copy action output verbatim, including values split across ranges.
		for len(values) > 0 && values[0].start < r.end {
			v := values[0]
			if v.end <= start {
				values = values[1:]
				continue
			}
			if start < v.start {
				result.WriteString(now.Format(format[start:v.start]))
				start = v.start
			}
			end := min(v.end, r.end)
			result.WriteString(format[start:end])
			start = end
			if v.end > r.end {
				break
			}
			values = values[1:]
		}
		if start < r.end {
			result.WriteString(now.Format(format[start:r.end]))
		}
		cursor = r.end
	}
	result.WriteString(format[cursor:])
	return result.String()
}

func parseRange(r string) (int, int, error) {
	parts := strings.SplitN(r, "-", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid range format: %s", r)
	}
	start, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid start index: %w", err)
	}
	end, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid end index: %w", err)
	}
	if start < 0 || end < start {
		return 0, 0, fmt.Errorf("invalid range: start=%d end=%d", start, end)
	}
	return start, end, nil
}

func (*azureBlobExporter) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: false}
}

func (e *azureBlobExporter) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	return export(ctx, e, metricsOps, md, e.marshaller.marshalMetrics)
}

func (e *azureBlobExporter) ConsumeLogs(ctx context.Context, ld plog.Logs) error {
	return export(ctx, e, logsOps, ld, e.marshaller.marshalLogs)
}

func (e *azureBlobExporter) ConsumeTraces(ctx context.Context, td ptrace.Traces) error {
	return export(ctx, e, tracesOps, td, e.marshaller.marshalTraces)
}

// renderBlobNameTemplate executes the blob name template for the given signal
// against telemetryData and returns the rendered output.
func (e *azureBlobExporter) renderBlobNameTemplate(signal pipeline.Signal, telemetryData any) (blobNameLayout, error) {
	var tmpl *template.Template
	switch signal {
	case pipeline.SignalMetrics:
		tmpl = e.blobNameTemplate.metrics
	case pipeline.SignalLogs:
		tmpl = e.blobNameTemplate.logs
	case pipeline.SignalTraces:
		tmpl = e.blobNameTemplate.traces
	default:
		return blobNameLayout{}, fmt.Errorf("unsupported signal type: %v", signal)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, telemetryData); err != nil {
		return blobNameLayout{}, err
	}
	return e.blobNameTemplate.layout(buf.Bytes()), nil
}

func (e *azureBlobExporter) consumeData(ctx context.Context, blobName string, data []byte, signal pipeline.Signal) error {
	if e.config.AppendBlob.Enabled {
		// Keep the separator inside the frame so consecutive blocks form a decodable stream.
		data = append(data, e.config.AppendBlob.Separator...)
	}

	compressedData, err := e.compressContent(data)
	if err != nil {
		return fmt.Errorf("failed to compress content: %w", err)
	}
	data = compressedData

	var containerName string
	switch signal {
	case pipeline.SignalMetrics:
		containerName = e.config.Container.Metrics
	case pipeline.SignalLogs:
		containerName = e.config.Container.Logs
	case pipeline.SignalTraces:
		containerName = e.config.Container.Traces
	default:
		return fmt.Errorf("unsupported signal type: %v", signal)
	}

	if e.config.AppendBlob.Enabled {
		err = e.client.AppendBlock(ctx, containerName, blobName, data, nil)
	} else {
		blobContentReader := bytes.NewReader(data)
		_, err = e.client.UploadStream(ctx, containerName, blobName, blobContentReader, nil)
	}

	if err != nil {
		if e.config.Auth.Type == ConnectionString {
			err = sanitizeUploadError(err)
		}
		return fmt.Errorf("failed to upload data: %w", err)
	}

	account, _, _ := strings.Cut(e.client.URL(), "?")
	e.logger.Debug("Successfully exported data to Azure Blob Storage",
		zap.String("account", account),
		zap.String("container", containerName),
		zap.String("blob", blobName),
		zap.Int("size", len(data)))

	return nil
}

type uploadError struct {
	message string
	cause   error
}

func (e *uploadError) Error() string { return e.message }
func (e *uploadError) Unwrap() error { return e.cause }

func sanitizeUploadError(err error) error {
	var requestErr *url.Error
	if !errors.As(err, &requestErr) {
		return err
	}
	endpoint, _, found := strings.Cut(requestErr.URL, "?")
	if !found {
		return err
	}

	// Keep the operation context and original error chain without changing the SDK error.
	cleaned := *requestErr
	cleaned.URL = endpoint
	return &uploadError{
		message: strings.ReplaceAll(err.Error(), requestErr.Error(), cleaned.Error()),
		cause:   err,
	}
}

func (e *azureBlobExporter) compressContent(raw []byte) ([]byte, error) {
	if e.writer == nil {
		return raw, nil
	}
	data := bytes.NewBuffer(nil)
	if _, err := e.writer.CompressBytes(data, raw); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

func newReadSeekCloserWrapper(data []byte) *readSeekCloserWrapper {
	return &readSeekCloserWrapper{bytes.NewReader(data)}
}

// readSeekCloserWrapper wraps a bytes.Reader to implement io.ReadSeekCloser
type readSeekCloserWrapper struct {
	*bytes.Reader
}

func (readSeekCloserWrapper) Close() error {
	return nil
}
