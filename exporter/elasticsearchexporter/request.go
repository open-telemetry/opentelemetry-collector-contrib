// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"

	"github.com/elastic/go-docappender/v2"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/esrequest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadata"
)

// This file holds the path that is used for logs and traces when the
// exporter.elasticsearch.ExactBatchSizing feature gate is enabled.
//
// Without the feature gate, exporterhelper queues and batches pdata, which is
// encoded into documents only when a batch is sent to Elasticsearch.
//
// With the feature gate, the converters encode pdata into documents as soon as
// the exporter receives it, and exporterhelper queues and batches the encoded
// documents instead. The pusher then only has to send them.

// errPersistentQueueNotSupported is returned when creating an exporter that
// has both the feature gate enabled and a persistent sending queue configured.
var errPersistentQueueNotSupported = fmt.Errorf(
	"the %q feature gate does not support a persistent sending queue yet: "+
		"unset `sending_queue::storage` or disable the feature gate",
	metadata.ExporterElasticsearchExactBatchSizingFeatureGate.ID(),
)

// validateRequestQueue returns an error if the sending queue is configured in
// a way that the exporters that send esrequest.Request do not support.
//
// These exporters set no encoding for their requests in the settings of the
// sending queue, so the queue cannot be persistent.
func validateRequestQueue(cfg *Config) error {
	if queueConfig := cfg.QueueBatchConfig.Get(); queueConfig != nil && queueConfig.StorageID.HasValue() {
		return errPersistentQueueNotSupported
	}
	return nil
}

// logsToRequest encodes the log records into the documents of a request.
//
// The mapping mode is resolved here, from the context that the logs were
// received with, and it is kept with every document.
func (e *elasticsearchExporter) logsToRequest(ctx context.Context, ld plog.Logs) (xexporterhelper.Request, error) {
	var builder requestBuilder
	items := ld.LogRecordCount()
	builder.Grow(e.requestSizes.estimate(items))
	errs, err := e.encodeLogs(ctx, ld, builder.documentAdder)
	if err != nil {
		return nil, converterError(err)
	}
	e.reportDroppedDocuments(ctx, errs, "log records")
	req := builder.Build()
	e.requestSizes.observe(items, req.BytesSize())
	e.reportOversizedDocuments(req)
	return req, nil
}

// tracesToRequest encodes the spans and their events into the documents of a
// request.
//
// The mapping mode is resolved here, from the context that the traces were
// received with, and it is kept with every document.
func (e *elasticsearchExporter) tracesToRequest(ctx context.Context, td ptrace.Traces) (xexporterhelper.Request, error) {
	var builder requestBuilder
	items := td.SpanCount()
	builder.Grow(e.requestSizes.estimate(items))
	errs, err := e.encodeTraces(ctx, td, builder.documentAdder)
	if err != nil {
		return nil, converterError(err)
	}
	e.reportDroppedDocuments(ctx, errs, "spans or span events")
	req := builder.Build()
	e.requestSizes.observe(items, req.BytesSize())
	e.reportOversizedDocuments(req)
	return req, nil
}

// converterError prepares an error to be returned by a converter.
//
// exporterhelper marks every error of a converter as permanent. An error that
// is already permanent is unwrapped, so that it is not marked twice and reads
// the same as when the feature gate is disabled.
func converterError(err error) error {
	if !consumererror.IsPermanent(err) {
		return err
	}
	if inner := errors.Unwrap(err); inner != nil && !consumererror.IsPermanent(inner) {
		return inner
	}
	return err
}

// reportDroppedDocuments logs and counts the items that could not be encoded.
// They are dropped, and the items that could be encoded are still sent.
func (e *elasticsearchExporter) reportDroppedDocuments(ctx context.Context, errs []error, items string) {
	if len(errs) == 0 {
		return
	}
	e.telemetryBuilder.ElasticsearchDocsDropped.Add(ctx, int64(len(errs)))
	e.set.Logger.Error(
		"Failed to encode some "+items+". Dropping them.",
		zap.Int("dropped", len(errs)),
		zap.NamedError("first_error", errs[0]),
	)
}

// reportOversizedDocuments logs the documents of the request that are larger
// than the maximum size of a batch.
//
// A document cannot be split, so each of these documents is sent in a bulk
// request of its own, which exceeds the maximum size.
func (e *elasticsearchExporter) reportOversizedDocuments(req *esrequest.Request) {
	maxBytes := maxBatchBytes(e.config)
	if maxBytes <= 0 {
		return
	}
	count, largest := req.CountLargerThan(maxBytes)
	if count == 0 {
		return
	}
	e.set.Logger.Warn(
		"Documents are larger than `sending_queue::batch::max_size`. Each of them is sent in a bulk request of its own.",
		zap.Int("documents", count),
		zap.Int("largest_document_bytes", largest),
		zap.Int("max_size_bytes", maxBytes),
	)
}

// maxBatchBytes returns the maximum size of a batch in bytes, or zero if
// batches are not limited in bytes.
func maxBatchBytes(cfg *Config) int {
	queueConfig := cfg.QueueBatchConfig.Get()
	if queueConfig == nil {
		return 0
	}
	batchConfig := queueConfig.Batch.Get()
	if batchConfig == nil || batchConfig.Sizer != exporterhelper.RequestSizerTypeBytes {
		return 0
	}
	return int(batchConfig.MaxSize)
}

// requestSizeEstimator estimates the size of the request that pdata is
// encoded into, from the size of the request before it. The estimate is used
// to allocate the buffer of the request once, instead of growing it while
// the documents are encoded.
//
// Estimates are only a hint: a request that turns out to be larger still
// grows, and esrequest.Builder does not let a request keep a buffer that is
// much larger than it needs.
type requestSizeEstimator struct {
	// bytesPerItem is the size of the last request, divided by the number
	// of log records or spans that it was encoded from.
	bytesPerItem atomic.Int64
}

// maxRequestSizeEstimate limits the estimates, so that a request with few
// large items is not followed by a huge allocation for a request with many
// small ones.
const maxRequestSizeEstimate = 8 << 20

// estimate returns the estimated size in bytes of the request for the given
// number of log records or spans. It is zero until a request was observed.
func (s *requestSizeEstimator) estimate(items int) int {
	bytesPerItem := s.bytesPerItem.Load()
	if items <= 0 || bytesPerItem <= 0 {
		return 0
	}
	if int64(items) > maxRequestSizeEstimate/bytesPerItem {
		return maxRequestSizeEstimate
	}
	size := items * int(bytesPerItem)
	// Leave room for items that are somewhat larger than the last ones.
	return min(size+size/8, maxRequestSizeEstimate)
}

// observe records the size of the request that the given number of log
// records or spans was encoded into.
func (s *requestSizeEstimator) observe(items, size int) {
	if items <= 0 || size <= 0 {
		return
	}
	s.bytesPerItem.Store(int64((size + items - 1) / items))
}

// pushRequest sends the documents of a request to Elasticsearch.
func (e *elasticsearchExporter) pushRequest(ctx context.Context, req xexporterhelper.Request) error {
	esReq, ok := req.(*esrequest.Request)
	if !ok {
		return consumererror.NewPermanent(fmt.Errorf("unexpected request type %T, expected %T", req, esReq))
	}

	sessions := mappingModeSessions{indexers: &e.bulkIndexers.modes}
	defer sessions.End()

	// Documents are sent by the bulk indexer of the mapping mode that they
	// were encoded with. Most requests have a single mapping mode, and are
	// added to the bulk indexer in one go.
	for mode, documents := range esReq.Runs() {
		if int(mode) >= len(e.bulkIndexers.modes) || e.bulkIndexers.modes[mode] == nil {
			return consumererror.NewPermanent(
				fmt.Errorf("no bulk indexer for mapping mode %q: exporter not started or mapping mode not allowed", MappingMode(mode)),
			)
		}
		if err := sessions.StartSession(ctx, MappingMode(mode)).AddBuffer(ctx, documents); err != nil {
			return err
		}
	}

	if err := sessions.Flush(ctx); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	return nil
}

// requestBuilder builds an esrequest.Request out of the documents of all the
// mapping modes of a single Consume* call.
type requestBuilder struct {
	esrequest.Builder
	adders [NumMappingModes]requestDocumentAdder
}

// documentAdder returns the destination of the documents that are encoded
// with the given mapping mode. It is a documentAdderFunc.
func (b *requestBuilder) documentAdder(_ context.Context, mappingMode MappingMode) documentAdder {
	adder := &b.adders[mappingMode]
	adder.builder = &b.Builder
	adder.mappingMode = mappingMode
	return adder
}

// requestDocumentAdder adds the documents of a mapping mode to a request.
type requestDocumentAdder struct {
	builder     *esrequest.Builder
	mappingMode MappingMode
}

var _ documentAdder = (*requestDocumentAdder)(nil)

// Add encodes the bulk action of the document, and adds it to the request
// together with the document.
func (a *requestDocumentAdder) Add(
	_ context.Context,
	index, docID, pipeline string,
	document io.WriterTo,
	dynamicTemplates map[string]string,
	action string,
) error {
	if document == nil {
		return errors.New("document is nil")
	}
	return a.builder.Add(uint8(a.mappingMode), docappender.BulkIndexerItem{
		Index:             index,
		DocumentID:        docID,
		Pipeline:          pipeline,
		Action:            action,
		Body:              document,
		DynamicTemplates:  dynamicTemplates,
		RequireDataStream: requireDataStream(a.mappingMode),
	})
}
