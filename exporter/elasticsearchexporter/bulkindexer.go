// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/elastic/elastic-transport-go/v8/elastictransport"
	"github.com/elastic/go-docappender/v2"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/logging"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadata"
)

type bulkIndexer interface {
	// StartSession starts a new bulk indexing session.
	StartSession(context.Context) bulkIndexerSession

	// Close closes the bulk indexer, ending any in-progress
	// sessions and stopping any background processing.
	Close(ctx context.Context) error
}

type bulkIndexerSession interface {
	// Add adds a document to the bulk indexing session.
	Add(ctx context.Context, index, docID, pipeline string, document io.WriterTo, dynamicTemplates map[string]string, action string) error

	// AddBuffer adds documents that are already encoded as bulk request
	// entries, i.e. an action line followed by a document line for every
	// document, to the bulk indexing session.
	AddBuffer(ctx context.Context, buf docappender.BulkIndexerBuffer) error

	// End must be called on the session object once it is no longer
	// needed, in order to release any associated resources.
	//
	// Note that ending the session does _not_ implicitly flush
	// documents. Call Flush before calling End as needed.
	//
	// Calling other methods (including End) after End may panic.
	End()

	// Flush flushes any documents added to the bulk indexing session.
	Flush(context.Context) error
}

const defaultMaxRetries = 2

const (
	// errorHintKnownIssues is the hint message for errors that are documented in the Known issues section.
	errorHintKnownIssues = "check the \"Known issues\" section of Elasticsearch Exporter docs"
	// errorHintOTelMappingMode is the hint message for illegal_argument_exception
	// related to require_data_stream with incompatible Elasticsearch versions in OTel mode.
	errorHintOTelMappingMode = "OTel mapping mode requires Elasticsearch 8.12+ (see Known issues in README)"
	// errorHintECSMappingMode is the hint message for illegal_argument_exception
	// related to require_data_stream with incompatible Elasticsearch versions in ECS mode.
	errorHintECSMappingMode = "ECS mapping mode requires Elasticsearch 8.12+ (see Known issues in README)"
)

func newBulkIndexer(
	client elastictransport.Interface,
	config *Config,
	requireDataStream bool,
	tb *metadata.TelemetryBuilder,
	logger *zap.Logger,
	getErrorHintFunc func(index, errorType string) string,
) bulkIndexer {
	return newSyncBulkIndexer(client, config, requireDataStream, tb, logger, getErrorHintFunc)
}

func bulkIndexerConfig(client elastictransport.Interface, config *Config, requireDataStream bool, logger *zap.Logger) docappender.BulkIndexerConfig {
	var maxDocRetries int
	if config.Retry.Enabled {
		maxDocRetries = defaultMaxRetries
		if config.Retry.MaxRetries != 0 {
			maxDocRetries = config.Retry.MaxRetries
		}
	}
	// go-docappender treats an empty RetryOnDocumentStatus as [429] and retries
	// while MaxDocumentRetries is greater than zero. An empty list disables
	// document retries.
	if len(config.Retry.RetryOnDocumentStatus) == 0 {
		maxDocRetries = 0
	}
	var compressionLevel int
	if config.ClientConfig.Compression == configcompression.TypeGzip {
		compressionLevel = int(config.ClientConfig.CompressionParams.Level)
	}
	return docappender.BulkIndexerConfig{
		Client:                  client,
		MaxDocumentRetries:      maxDocRetries,
		Pipeline:                config.Pipeline,
		RetryOnDocumentStatus:   config.Retry.RetryOnDocumentStatus,
		RequireDataStream:       requireDataStream,
		CompressionLevel:        compressionLevel,
		PopulateFailedDocsInput: config.TelemetrySettings.LogFailedDocsInput,
		PopulateIndexStats:      config.TelemetrySettings.IncludeDestinationIndex,
		IncludeSourceOnError:    bulkIndexerIncludeSourceOnError(config.IncludeSourceOnError),
		QueryParams:             getQueryParamsFromEndpoint(config, logger),
		FilterPath:              config.BulkResponseFilterPath,
	}
}

func getQueryParamsFromEndpoint(config *Config, logger *zap.Logger) (queryParams map[string][]string) {
	endpoints, _ := config.endpoints()

	if len(endpoints) != 0 {
		// we check the query params set on the first endpoint only
		// this is enough to replicate to all requests
		parsedURL, err := url.Parse(endpoints[0])
		if err != nil {
			logger.Warn("Failed to parse URL from endpoint", zap.Error(err))
			return nil
		}

		rawQuery := parsedURL.RawQuery
		queryParams, err = url.ParseQuery(rawQuery)
		if err != nil {
			logger.Warn("Failed to parse query parameters from endpoint", zap.Error(err))
		}
		return queryParams
	}
	return nil
}

func bulkIndexerIncludeSourceOnError(includeSourceOnError *bool) docappender.Value {
	if includeSourceOnError == nil {
		return docappender.Unset
	}
	if *includeSourceOnError {
		return docappender.True
	}
	return docappender.False
}

func newSyncBulkIndexer(
	client elastictransport.Interface,
	config *Config,
	requireDataStream bool,
	tb *metadata.TelemetryBuilder,
	logger *zap.Logger,
	getErrorHintFunc func(index, errorType string) string,
) *syncBulkIndexer {
	var maxFlushBytes int64
	if config.QueueBatchConfig.HasValue() && config.QueueBatchConfig.Get().Batch.HasValue() {
		batch := config.QueueBatchConfig.Get().Batch.Get()
		if batch.Sizer == exporterhelper.RequestSizerTypeBytes {
			maxFlushBytes = batch.MaxSize
		}
	}
	return &syncBulkIndexer{
		config:                 bulkIndexerConfig(client, config, false, logger),
		maxFlushBytes:          maxFlushBytes,
		retryConfig:            config.Retry,
		metadataKeys:           config.MetadataKeys,
		telemetryBuilder:       tb,
		logger:                 logger,
		failedDocsInputLogger:  newFailedDocsInputLogger(logger, config),
		getErrorHintFunc:       getErrorHintFunc,
		requireDataStream:      requireDataStream,
		suppressConflictErrors: config.SuppressConflictErrors,
	}
}

type syncBulkIndexer struct {
	config                 docappender.BulkIndexerConfig
	maxFlushBytes          int64
	retryConfig            RetrySettings
	metadataKeys           []string
	telemetryBuilder       *metadata.TelemetryBuilder
	logger                 *zap.Logger
	failedDocsInputLogger  *zap.Logger
	getErrorHintFunc       func(index, errorType string) string
	requireDataStream      bool
	suppressConflictErrors bool
}

// StartSession creates a new docappender.BulkIndexer, and wraps
// it with a syncBulkIndexerSession.
func (s *syncBulkIndexer) StartSession(ctx context.Context) bulkIndexerSession {
	bi, err := docappender.NewBulkIndexer(s.config)
	if err != nil {
		// This should never happen in practice:
		// NewBulkIndexer should only fail if the
		// config is invalid, and we expect it to
		// always be valid at this point.
		return errBulkIndexerSession{err: err}
	}
	// Compute the docs received attribute set once per session.
	// Metadata keys are constant within a single request context,
	// so recomputing them per document is wasteful.
	docsReceivedAttr := metric.WithAttributeSet(attribute.NewSet(
		getAttributesFromMetadataKeys(ctx, s.metadataKeys)...,
	))
	return &syncBulkIndexerSession{s: s, bi: bi, docsReceivedAttr: docsReceivedAttr}
}

// Close is a no-op.
func (*syncBulkIndexer) Close(context.Context) error {
	return nil
}

type syncBulkIndexerSession struct {
	s                *syncBulkIndexer
	bi               *docappender.BulkIndexer
	docsReceivedAttr metric.MeasurementOption
}

// Add adds an item to the sync bulk indexer session.
func (s *syncBulkIndexerSession) Add(ctx context.Context, index, docID, pipeline string, document io.WriterTo, dynamicTemplates map[string]string, action string) error {
	doc := docappender.BulkIndexerItem{
		Index:             index,
		Body:              document,
		DocumentID:        docID,
		DynamicTemplates:  dynamicTemplates,
		Action:            action,
		Pipeline:          pipeline,
		RequireDataStream: s.s.requireDataStream,
	}
	err := s.bi.Add(doc)
	if err != nil {
		return err
	}
	s.s.telemetryBuilder.ElasticsearchDocsReceived.Add(ctx, 1, s.docsReceivedAttr)
	// sending_queue operates on flush sizes based on pdata model whereas bulk
	// indexers operate on ndjson. Force a flush if the ndjson size is too large.
	// when the uncompressed length exceeds the configured max flush size.
	if s.s.maxFlushBytes > 0 && int64(s.bi.UncompressedLen()) >= s.s.maxFlushBytes {
		return s.Flush(ctx)
	}
	return nil
}

// AddBuffer adds already encoded items to the sync bulk indexer session.
//
// Unlike Add, it never flushes the session: the caller is expected to have
// limited the size of the buffer already.
func (s *syncBulkIndexerSession) AddBuffer(ctx context.Context, buf docappender.BulkIndexerBuffer) error {
	if err := s.bi.AddBuffer(buf); err != nil {
		return err
	}
	s.s.telemetryBuilder.ElasticsearchDocsReceived.Add(ctx, int64(buf.ItemCount()), s.docsReceivedAttr)
	return nil
}

// End is a no-op.
func (*syncBulkIndexerSession) End() {
	// TODO acquire docappender.BulkIndexer from pool in StartSession, release here
}

// Flush flushes documents added to the bulk indexer session.
func (s *syncBulkIndexerSession) Flush(ctx context.Context) error {
	var retryBackoff func(int) time.Duration
	for attempts := 0; ; attempts++ {
		if err := flushBulkIndexer(
			ctx,
			s.bi,
			s.s.retryConfig.RetryOnStatus,
			s.s.metadataKeys,
			s.s.telemetryBuilder,
			s.s.logger,
			s.s.failedDocsInputLogger,
			s.s.getErrorHintFunc,
			s.s.suppressConflictErrors,
			s.s.config.PopulateIndexStats,
		); err != nil {
			return err
		}
		if s.bi.Items() == 0 {
			// No documents in buffer waiting for per-document retry, exit retry loop.
			return nil
		}
		if retryBackoff == nil {
			retryBackoff = createElasticsearchBackoffFunc(&s.s.retryConfig)
			if retryBackoff == nil {
				// BUG: This should never happen in practice.
				// When retry is disabled / document level retry limit is reached,
				// documents should go into FailedDocs instead of indexer buffer.
				return errors.New("bulk indexer contains documents pending retry but retry is disabled")
			}
		}
		backoff := retryBackoff(attempts + 1) // TODO: use exporterhelper retry_sender
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func flushBulkIndexer(
	ctx context.Context,
	bi *docappender.BulkIndexer,
	retryOnStatus []int,
	tMetaKeys []string,
	tb *metadata.TelemetryBuilder,
	logger *zap.Logger,
	failedDocsInputLogger *zap.Logger,
	getErrorHintFunc func(index, errorType string) string,
	suppressConflictErrors bool,
	includeDestinationIndex bool,
) error {
	itemsCount := bi.Items()
	if itemsCount == 0 {
		return nil
	}

	// Create context with attempt counter to track http requests
	ctxWithAttempts, counter := newAttemptContext(ctx)
	startTime := time.Now()
	stat, err := bi.Flush(ctxWithAttempts)
	latency := time.Since(startTime).Seconds()
	defaultMetaAttrs := getAttributesFromMetadataKeys(ctx, tMetaKeys)
	defaultAttrsSet := attribute.NewSet(defaultMetaAttrs...)
	if flushed := bi.BytesFlushed(); flushed > 0 {
		tb.ElasticsearchFlushedBytes.Add(ctx, int64(flushed), metric.WithAttributeSet(defaultAttrsSet))
	}
	if flushed := bi.BytesUncompressedFlushed(); flushed > 0 {
		tb.ElasticsearchFlushedUncompressedBytes.Add(
			ctx, int64(flushed), metric.WithAttributeSet(defaultAttrsSet),
		)
	}
	if retryCount := counter.Retries(); retryCount > 0 {
		tb.ElasticsearchDocsRetriedHTTPRequest.Add(ctx, int64(retryCount*itemsCount), metric.WithAttributeSet(defaultAttrsSet))
	}

	var fields []zap.Field
	// append metadata attributes to error log fields
	for _, kv := range defaultMetaAttrs {
		switch kv.Value.Type() {
		case attribute.STRINGSLICE:
			fields = append(fields, zap.Strings(string(kv.Key), kv.Value.AsStringSlice()))
		default:
			// For other types, convert to string
			fields = append(fields, zap.String(string(kv.Key), kv.Value.AsString()))
		}
	}
	if err != nil {
		logger.Error("bulk indexer flush error", append(fields, zap.Error(err))...)
		var bulkFailedErr docappender.ErrorFlushFailed
		switch {
		case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
			attrSet := metric.WithAttributeSet(attribute.NewSet(append(
				defaultMetaAttrs, withOutcome("timeout"),
			)...))
			tb.ElasticsearchDocsProcessed.Add(ctx, int64(itemsCount), attrSet)
			tb.ElasticsearchBulkRequestsCount.Add(ctx, int64(1), attrSet)
			tb.ElasticsearchBulkRequestsLatency.Record(ctx, latency, attrSet)
		case errors.As(err, &bulkFailedErr):
			code := bulkFailedErr.StatusCode()
			outcome := statusToOutcome(code)
			attrSet := metric.WithAttributeSet(attribute.NewSet(
				append(defaultMetaAttrs,
					conventions.HTTPResponseStatusCode(code),
					withOutcome(outcome),
				)...,
			))
			tb.ElasticsearchDocsProcessed.Add(ctx, int64(itemsCount), attrSet)
			tb.ElasticsearchBulkRequestsCount.Add(ctx, int64(1), attrSet)
			tb.ElasticsearchBulkRequestsLatency.Record(ctx, latency, attrSet)
		default:
			attrSet := metric.WithAttributeSet(attribute.NewSet(
				append(defaultMetaAttrs,
					withOutcome("internal_server_error"),
					conventions.HTTPResponseStatusCode(http.StatusInternalServerError),
				)...,
			))
			tb.ElasticsearchDocsProcessed.Add(ctx, int64(itemsCount), attrSet)
			tb.ElasticsearchBulkRequestsCount.Add(ctx, int64(1), attrSet)
			tb.ElasticsearchBulkRequestsLatency.Record(ctx, latency, attrSet)
		}
	} else {
		// Record a successful completed bulk request
		successAttrSet := metric.WithAttributeSet(attribute.NewSet(
			append(defaultMetaAttrs,
				withOutcome("success"),
				conventions.HTTPResponseStatusCode(http.StatusOK),
			)...,
		))

		tb.ElasticsearchBulkRequestsCount.Add(ctx, int64(1), successAttrSet)
		tb.ElasticsearchBulkRequestsLatency.Record(ctx, latency, successAttrSet)
	}

	addDocsProcessed := func(count int64, index string, attrs ...attribute.KeyValue) {
		if count == 0 {
			return
		}
		// Concat always copies, so the attributes of a series never share the
		// backing array of defaultMetaAttrs, which is used by all of them.
		kvs := slices.Concat(defaultMetaAttrs, attrs)
		if includeDestinationIndex {
			kvs = appendDestinationIndex(kvs, index)
		}
		tb.ElasticsearchDocsProcessed.Add(ctx, count, metric.WithAttributeSet(attribute.NewSet(kvs...)))
	}
	for _, resp := range stat.FailedDocs {
		// Collect telemetry
		addDocsProcessed(1, resp.Index,
			withOutcome(statusToOutcome(resp.Status)),
			conventions.HTTPResponseStatusCode(resp.Status),
			attribute.String("error.type", resp.Error.Type),
		)

		if resp.Error.Type == "version_conflict_engine_exception" {
			if suppressConflictErrors ||
				strings.HasPrefix(resp.Index, ".profiling-stackframes-") ||
				strings.HasPrefix(resp.Index, ".profiling-stacktraces-") ||
				strings.HasPrefix(resp.Index, ".ds-profiling-") {
				// Rejection of duplicates are either expected (Profiling indices)
				// or globally suppressed by the user. Do not log them.
				continue
			}
		}

		// Log failed docs
		// Build a fresh slice per document so fields do not accumulate across docs.
		docFields := slices.Concat(fields, []zap.Field{
			zap.String("index", resp.Index),
			zap.String("error.type", resp.Error.Type),
			zap.String("error.reason", resp.Error.Reason),
			zap.Int("http.response.status_code", resp.Status),
		})

		if getErrorHintFunc != nil {
			if hint := getErrorHintFunc(resp.Index, resp.Error.Type); hint != "" {
				docFields = append(docFields, zap.String("hint", hint))
			}
		}
		logger.Error("failed to index document", docFields...)

		if resp.Input != "" {
			docFields = append(docFields, zap.String("input", resp.Input))
		}
		failedDocsInputLogger.Debug("failed to index document; input may contain sensitive data", docFields...)
	}
	addIndexedAndFailureStoreDocs := func(index string, indexed int64, failureStore docappender.FailureStoreDocsStat) {
		addDocsProcessed(indexed, index,
			withOutcome("success"),
			conventions.HTTPResponseStatusCode(http.StatusOK),
		)
		for _, fs := range []struct {
			status docappender.FailureStoreStatus
			count  int64
		}{
			{docappender.FailureStoreStatusUsed, failureStore.Used},
			{docappender.FailureStoreStatusFailed, failureStore.Failed},
			{docappender.FailureStoreStatusNotEnabled, failureStore.NotEnabled},
		} {
			addDocsProcessed(fs.count, index,
				withOutcome("failure_store"),
				attribute.String("failure_store", string(fs.status)),
			)
		}
	}
	// stat.IndexStats is only populated when includeDestinationIndex is set, and
	// then replaces the aggregate counters, so the two must not be mixed.
	if includeDestinationIndex {
		for index, indexStat := range stat.IndexStats {
			addIndexedAndFailureStoreDocs(index, indexStat.Indexed, indexStat.FailureStoreDocs)
		}
	} else {
		addIndexedAndFailureStoreDocs("", stat.Indexed, stat.FailureStoreDocs)
	}
	if stat.RetriedDocs > 0 {
		tb.ElasticsearchDocsRetried.Add(ctx, stat.RetriedDocs,
			metric.WithAttributeSet(defaultAttrsSet),
		)
	}
	var bulkFailedErr docappender.ErrorFlushFailed
	if errors.As(err, &bulkFailedErr) && !retryableStatusCode(bulkFailedErr.StatusCode(), retryOnStatus) {
		return consumererror.NewPermanent(err)
	}
	return err
}

func retryableStatusCode(statusCode int, retryOnStatus []int) bool {
	return slices.Contains(retryOnStatus, statusCode)
}

func getAttributesFromMetadataKeys(ctx context.Context, keys []string) []attribute.KeyValue {
	clientInfo := client.FromContext(ctx)
	attrs := make([]attribute.KeyValue, 0, len(keys))
	for _, k := range keys {
		if values := clientInfo.Metadata.Get(k); len(values) != 0 {
			attrs = append(attrs, attribute.StringSlice(k, values))
		}
	}
	// Clip so that appending to the result never writes into the spare capacity
	// left by absent keys, which is shared by all the series built from it.
	return slices.Clip(attrs)
}

func getErrorHint(mode MappingMode, index, errorType string) string {
	if strings.HasPrefix(index, ".ds-metrics-") && errorType == "version_conflict_engine_exception" {
		return errorHintKnownIssues
	}
	if errorType == "illegal_argument_exception" {
		switch mode {
		case MappingOTel:
			return errorHintOTelMappingMode
		case MappingECS:
			return errorHintECSMappingMode
		default:
			//  no error hint for this mapping mode
		}
	}
	return ""
}

func newFailedDocsInputLogger(logger *zap.Logger, config *Config) *zap.Logger {
	if !config.TelemetrySettings.LogFailedDocsInput {
		return zap.NewNop()
	}
	return logger.WithOptions(logging.WithRateLimit(config.TelemetrySettings.LogFailedDocsInputRateLimit))
}

type bulkIndexers struct {
	// wg tracks active sessions
	wg sync.WaitGroup

	// NOTE(axw) we have removed async bulk indexer and there should be
	// no reason for having one per mode or for different document types.
	// Instead, the caller can create separate sessions as needed, and we
	// can either have one for required_data_stream=true and one for false,
	// or callers can set this per document.

	modes                [NumMappingModes]bulkIndexer
	profilingEvents      bulkIndexer // For profiling-events-*
	profilingStackTraces bulkIndexer // For profiling-stacktraces
	profilingStackFrames bulkIndexer // For profiling-stackframes
	profilingExecutables bulkIndexer // For profiling-executables

	telemetryBuilder *metadata.TelemetryBuilder

	client elastictransport.Interface
}

func (b *bulkIndexers) start(
	ctx context.Context,
	cfg *Config,
	set exporter.Settings,
	host component.Host,
	allowedMappingModes map[string]MappingMode,
) error {
	userAgent := fmt.Sprintf(
		"%s/%s (%s/%s)",
		set.BuildInfo.Description,
		set.BuildInfo.Version,
		runtime.GOOS,
		runtime.GOARCH,
	)

	var err error
	b.client, err = newElasticsearchClient(ctx, cfg, host, set.TelemetrySettings, userAgent)
	if err != nil {
		return err
	}

	for _, mode := range allowedMappingModes {
		requireDataStream := requireDataStream(mode)
		modeSpecificErrorHintFunc := func(index, errorType string) string {
			return getErrorHint(mode, index, errorType)
		}
		bi := newBulkIndexer(b.client, cfg, requireDataStream, b.telemetryBuilder, set.Logger, modeSpecificErrorHintFunc)
		b.modes[mode] = &wgTrackingBulkIndexer{bulkIndexer: bi, wg: &b.wg}
	}

	mappingModeNoneErrorHintFunc := func(index, errorType string) string {
		return getErrorHint(MappingNone, index, errorType)
	}

	profilingEvents := newBulkIndexer(b.client, cfg, true, b.telemetryBuilder, set.Logger, mappingModeNoneErrorHintFunc)
	b.profilingEvents = &wgTrackingBulkIndexer{bulkIndexer: profilingEvents, wg: &b.wg}

	profilingStackTraces := newBulkIndexer(b.client, cfg, false, b.telemetryBuilder, set.Logger, mappingModeNoneErrorHintFunc)
	b.profilingStackTraces = &wgTrackingBulkIndexer{bulkIndexer: profilingStackTraces, wg: &b.wg}

	profilingStackFrames := newBulkIndexer(b.client, cfg, false, b.telemetryBuilder, set.Logger, mappingModeNoneErrorHintFunc)
	b.profilingStackFrames = &wgTrackingBulkIndexer{bulkIndexer: profilingStackFrames, wg: &b.wg}

	profilingExecutables := newBulkIndexer(b.client, cfg, false, b.telemetryBuilder, set.Logger, mappingModeNoneErrorHintFunc)
	b.profilingExecutables = &wgTrackingBulkIndexer{bulkIndexer: profilingExecutables, wg: &b.wg}
	return nil
}

func (b *bulkIndexers) shutdown(ctx context.Context) error {
	for _, bi := range b.modes {
		if bi == nil {
			continue
		}
		if err := bi.Close(ctx); err != nil {
			return err
		}
	}
	if b.profilingEvents != nil {
		if err := b.profilingEvents.Close(ctx); err != nil {
			return err
		}
	}
	if b.profilingStackTraces != nil {
		if err := b.profilingStackTraces.Close(ctx); err != nil {
			return err
		}
	}
	if b.profilingStackFrames != nil {
		if err := b.profilingStackFrames.Close(ctx); err != nil {
			return err
		}
	}
	if b.profilingExecutables != nil {
		if err := b.profilingExecutables.Close(ctx); err != nil {
			return err
		}
	}

	doneCh := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(doneCh)
	}()

	// The transport rejects new attempts once closed, so wait for in-flight requests first.
	var err error
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case <-doneCh:
	}

	if c, ok := b.client.(elastictransport.Closeable); ok {
		if closeErr := c.Close(ctx); closeErr != nil && !errors.Is(closeErr, ctx.Err()) {
			err = errors.Join(err, closeErr)
		}
	}
	return err
}

// requireDataStream returns whether documents encoded with the given mapping
// mode must only be indexed into data streams.
func requireDataStream(mode MappingMode) bool {
	return mode == MappingOTel || mode == MappingECS
}

type wgTrackingBulkIndexer struct {
	bulkIndexer
	wg *sync.WaitGroup
}

func (w *wgTrackingBulkIndexer) StartSession(ctx context.Context) bulkIndexerSession {
	w.wg.Add(1)
	session := w.bulkIndexer.StartSession(ctx)
	return &wgTrackingBulkIndexerSession{bulkIndexerSession: session, wg: w.wg}
}

type wgTrackingBulkIndexerSession struct {
	bulkIndexerSession
	wg *sync.WaitGroup
}

func (w *wgTrackingBulkIndexerSession) End() {
	defer w.wg.Done()
	w.bulkIndexerSession.End()
}

type errBulkIndexerSession struct {
	err error
}

func (s errBulkIndexerSession) Add(context.Context, string, string, string, io.WriterTo, map[string]string, string) error {
	return fmt.Errorf("creating bulk indexer session failed, cannot add item: %w", s.err)
}

func (s errBulkIndexerSession) AddBuffer(context.Context, docappender.BulkIndexerBuffer) error {
	return fmt.Errorf("creating bulk indexer session failed, cannot add items: %w", s.err)
}

func (errBulkIndexerSession) End() {}

func (s errBulkIndexerSession) Flush(context.Context) error {
	return fmt.Errorf("creating bulk indexer session failed, cannot flush: %w", s.err)
}

// backingIndexRE matches the name of Elasticsearch backing and failure store
// indices, e.g. ".ds-logs-app-default-2026.10.13-000001", capturing the data
// stream name. It must keep exactly one capture group: a match always has the
// data stream name at index 1.
var backingIndexRE = regexp.MustCompile(`^\.(?:ds|fs)-(.+)-\d{4}\.\d{2}\.\d{2}-\d{6,}$`)

// appendDestinationIndex appends the destination index attribute to attrs.
// The rollover prefix and suffix are stripped from the index name, so that it
// does not change every time the destination index rolls over. Names that are
// not in that format are used as is. The attribute is omitted if the index is
// unknown, e.g. when `_index` is missing from the bulk response filter path.
func appendDestinationIndex(attrs []attribute.KeyValue, index string) []attribute.KeyValue {
	if index == "" {
		return attrs
	}
	if m := backingIndexRE.FindStringSubmatch(index); m != nil {
		index = m[1]
	}
	return append(attrs, conventions.DBCollectionName(index))
}

func withOutcome(outcome string) attribute.KeyValue {
	return attribute.String("outcome", outcome)
}

func statusToOutcome(statusCode int) string {
	switch statusCode {
	case http.StatusTooManyRequests:
		return "too_many"
	case http.StatusOK:
		return "success"
	}
	switch {
	case statusCode >= 500:
		return "failed_server"
	case statusCode >= 400:
		return "failed_client"
	default:
		return "unknown"
	}
}
