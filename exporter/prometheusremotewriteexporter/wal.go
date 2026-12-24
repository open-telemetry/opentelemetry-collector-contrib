// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewriteexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter"

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gogo/protobuf/proto"
	"github.com/prometheus/prometheus/prompb"
	"github.com/tidwall/wal"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/multierr"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter/internal/metadata"
)

type prwWalTelemetry interface {
	recordWALWriteLatency(ctx context.Context, durationMs int64)
	recordWALWrites(ctx context.Context)
	recordWALWritesFailures(ctx context.Context)
	recordWALReadLatency(ctx context.Context, durationMs int64)
	recordWALReads(ctx context.Context)
	recordWALReadsFailures(ctx context.Context)
	recordWALBytesWritten(ctx context.Context, bytes int)
	recordWALBytesRead(ctx context.Context, bytes int)
	recordWALLag(ctx context.Context, lag int64)
	recordWALSendFailedBatches(ctx context.Context, batches int)
	recordWALSendFailedSamples(ctx context.Context, samples int)
}

type prwWalTelemetryOTel struct {
	telemetryBuilder *metadata.TelemetryBuilder
	otelAttrs        []attribute.KeyValue
}

func (p *prwWalTelemetryOTel) recordWALWriteLatency(ctx context.Context, durationMs int64) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalWriteLatency.Record(ctx, durationMs, metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALWrites(ctx context.Context) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalWrites.Add(ctx, 1, metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALWritesFailures(ctx context.Context) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalWritesFailures.Add(ctx, 1, metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALReadLatency(ctx context.Context, durationMs int64) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalReadLatency.Record(ctx, durationMs, metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALReads(ctx context.Context) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalReads.Add(ctx, 1, metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALReadsFailures(ctx context.Context) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalReadsFailures.Add(ctx, 1, metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALBytesWritten(ctx context.Context, bytes int) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalBytesWritten.Add(ctx, int64(bytes), metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALBytesRead(ctx context.Context, bytes int) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalBytesRead.Add(ctx, int64(bytes), metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALLag(ctx context.Context, lag int64) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalLag.Record(ctx, lag, metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALSendFailedBatches(ctx context.Context, batches int) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalSendFailedBatches.Add(ctx, int64(batches), metric.WithAttributes(p.otelAttrs...))
}

func (p *prwWalTelemetryOTel) recordWALSendFailedSamples(ctx context.Context, samples int) {
	p.telemetryBuilder.ExporterPrometheusremotewriteWalSendFailedSamples.Add(ctx, int64(samples), metric.WithAttributes(p.otelAttrs...))
}

func newPRWWalTelemetry(set exporter.Settings) (prwWalTelemetry, error) {
	telemetryBuilder, err := metadata.NewTelemetryBuilder(set.TelemetrySettings)
	if err != nil {
		return nil, err
	}
	return &prwWalTelemetryOTel{
		telemetryBuilder: telemetryBuilder,
		otelAttrs: []attribute.KeyValue{
			attribute.String("exporter", set.ID.String()),
		},
	}, nil
}

type prweWAL struct {
	wg        sync.WaitGroup // wg waits for the go routines to finish.
	mu        sync.Mutex     // mu protects the fields below.
	wal       *wal.Log
	walConfig *WALConfig
	walPath   string

	exportSink func(ctx context.Context, reqL []*prompb.WriteRequest) error

	// The reader and concurrent send workers can both expire requests. Publish
	// their counts only after truncation, since a failed batch is read again.
	sampleAgeLimit time.Duration
	expiredBatches atomic.Int64
	expiredSamples atomic.Int64
	recordExpired  func(context.Context, int64, int64)

	stopOnce  sync.Once
	stopChan  chan struct{}
	rNotify   chan struct{}
	rWALIndex *atomic.Uint64
	wWALIndex *atomic.Uint64

	telemetry prwWalTelemetry
}

const (
	defaultWALBufferSize         = 300
	defaultWALSegmentCacheSize   = 2
	defaultWALTruncateFrequency  = 1 * time.Minute
	defaultWALLagRecordFrequency = 15 * time.Second
)

type WALConfig struct {
	Directory          string        `mapstructure:"directory"`
	BufferSize         int           `mapstructure:"buffer_size"`
	SegmentCacheSize   int           `mapstructure:"segment_cache_size"`
	TruncateFrequency  time.Duration `mapstructure:"truncate_frequency"`
	LagRecordFrequency time.Duration `mapstructure:"lag_record_frequency"`
}

func (wc *WALConfig) bufferSize() int {
	if wc.BufferSize > 0 {
		return wc.BufferSize
	}
	return defaultWALBufferSize
}

func (wc *WALConfig) segmentCacheSize() int {
	if wc.SegmentCacheSize > 0 {
		return wc.SegmentCacheSize
	}
	return defaultWALSegmentCacheSize
}

func (wc *WALConfig) truncateFrequency() time.Duration {
	if wc.TruncateFrequency > 0 {
		return wc.TruncateFrequency
	}
	return defaultWALTruncateFrequency
}

func (wc *WALConfig) lagRecordInterval() time.Duration {
	if wc.LagRecordFrequency > 0 {
		return wc.LagRecordFrequency
	}
	return defaultWALLagRecordFrequency
}

func newWAL(walConfig *WALConfig, set exporter.Settings, exportSink func(context.Context, []*prompb.WriteRequest) error) (*prweWAL, error) {
	if walConfig == nil {
		// There are cases for which the WAL can be disabled.
		// TODO: Perhaps log that the WAL wasn't enabled.
		return nil, nil
	}

	telemetryPRWWal, err := newPRWWalTelemetry(set)
	if err != nil {
		return nil, err
	}

	return &prweWAL{
		exportSink: exportSink,
		walConfig:  walConfig,
		stopChan:   make(chan struct{}),
		// Buffered to avoid lost wake-ups when the writer signals before the
		// reader starts waiting on notifications.
		rNotify:   make(chan struct{}, 1),
		rWALIndex: &atomic.Uint64{},
		wWALIndex: &atomic.Uint64{},
		telemetry: telemetryPRWWal,
	}, nil
}

func (wc *WALConfig) walOptions() *wal.Options {
	return &wal.Options{
		SegmentCacheSize: wc.segmentCacheSize(),
		NoCopy:           true,
		AllowEmpty:       true,
	}
}

func (wc *WALConfig) createWAL() (*wal.Log, string, error) {
	walPath := filepath.Join(wc.Directory, "prom_remotewrite")
	log, err := wal.Open(walPath, wc.walOptions())
	if err != nil {
		return nil, "", fmt.Errorf("prometheusremotewriteexporter: failed to open WAL: %w", err)
	}
	return log, walPath, nil
}

var (
	errAlreadyClosed = errors.New("already closed")
	errNilWAL        = errors.New("wal is nil")
	errWALTimeout    = errors.New("WAL read timed out waiting for new data")
)

// retrieveWALIndices queries the WriteAheadLog for its current first and last indices.
func (prweWAL *prweWAL) retrieveWALIndices() (err error) {
	prweWAL.mu.Lock()
	defer prweWAL.mu.Unlock()

	err = prweWAL.closeWAL()
	if err != nil {
		return err
	}

	log, walPath, err := prweWAL.walConfig.createWAL()
	if err != nil {
		return err
	}

	prweWAL.wal = log
	prweWAL.walPath = walPath

	rIndex, err := prweWAL.wal.FirstIndex()
	if err != nil {
		return fmt.Errorf("prometheusremotewriteexporter: failed to retrieve the first WAL index: %w", err)
	}
	prweWAL.rWALIndex.Store(rIndex)

	wIndex, err := prweWAL.wal.LastIndex()
	if err != nil {
		return fmt.Errorf("prometheusremotewriteexporter: failed to retrieve the last WAL index: %w", err)
	}
	prweWAL.wWALIndex.Store(wIndex)
	return nil
}

func (prweWAL *prweWAL) stop() error {
	err := errAlreadyClosed
	prweWAL.stopOnce.Do(func() {
		close(prweWAL.stopChan)
		prweWAL.wg.Wait()
		prweWAL.mu.Lock()
		defer prweWAL.mu.Unlock()
		err = prweWAL.closeWAL()
	})
	return err
}

// run begins reading from the WAL until prwe.stopChan is closed.
func (prweWAL *prweWAL) run(ctx context.Context) (err error) {
	var logger *zap.Logger
	logger, err = loggerFromContext(ctx)
	if err != nil {
		return err
	}

	if err = prweWAL.retrieveWALIndices(); err != nil {
		logger.Error("unable to start write-ahead log", zap.Error(err))
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)

	// Start the process of exporting but wait until the exporting has started.
	waitUntilStartedCh := make(chan bool)
	prweWAL.wg.Add(2)

	go func() {
		defer prweWAL.wg.Done()
		defer cancel()
		prweWAL.recordLagLoop(runCtx)
	}()

	go func() {
		defer prweWAL.wg.Done()
		defer cancel()

		signalStart := func() { close(waitUntilStartedCh) }
		for {
			select {
			case <-runCtx.Done():
				return
			case <-prweWAL.stopChan:
				return
			default:
				err := prweWAL.continuallyPopWALThenExport(runCtx, signalStart)
				signalStart = func() {}
				if err != nil {
					// log err
					logger.Error("error processing WAL entries", zap.Error(err))
					// Restart WAL
					if errS := prweWAL.retrieveWALIndices(); errS != nil {
						logger.Error("unable to re-start write-ahead log after error", zap.Error(errS))
						return
					}
				}
			}
		}
	}()
	<-waitUntilStartedCh
	return nil
}

func (prweWAL *prweWAL) recordLagLoop(ctx context.Context) {
	ticker := time.NewTicker(prweWAL.walConfig.lagRecordInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-prweWAL.stopChan:
			return
		case <-ticker.C:
			// In normal state, wIndex and rIndex will differ by one. To avoid having -1 as a final value, we set it to 0 as minimum.
			lag := max(0, int64(prweWAL.wWALIndex.Load()-prweWAL.rWALIndex.Load()))
			prweWAL.telemetry.recordWALLag(ctx, lag)
		}
	}
}

// continuallyPopWALThenExport reads a prompb.WriteRequest proto encoded blob from the WAL, and moves
// the WAL's front index forward until either the read buffer period expires or the maximum
// buffer size is exceeded. When either of the two conditions are matched, it then exports
// the requests to the Remote-Write endpoint, and then truncates the head of the WAL to where
// it last read from.
func (prweWAL *prweWAL) continuallyPopWALThenExport(ctx context.Context, signalStart func()) (err error) {
	var reqL []*prompb.WriteRequest
	prweWAL.expiredBatches.Store(0)
	prweWAL.expiredSamples.Store(0)
	// Expired entries still count toward the truncation threshold.
	buffered := 0
	defer func() {
		// Keeping it within a closure to ensure that the later
		// updated value of reqL is always flushed to disk.
		// Skip the export when the loop returned with an error, as the export of these requests
		// is what failed, or once the context is done, like exportThenFrontTruncateWAL does. The
		// requests were not truncated, so they are read again when the loop restarts.
		if err != nil || ctx.Err() != nil || len(reqL) == 0 {
			return
		}
		if errL := prweWAL.exportSink(ctx, reqL); errL != nil {
			err = multierr.Append(err, errL)
		}
	}()

	freshTimer := func() *time.Timer {
		return time.NewTimer(prweWAL.walConfig.truncateFrequency())
	}

	timer := freshTimer()
	defer func() {
		// Added in a closure to ensure we capture the later
		// updated value of timer when changed in the loop below.
		timer.Stop()
	}()

	signalStart()

	maxCountPerUpload := prweWAL.walConfig.bufferSize()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-prweWAL.stopChan:
			return nil
		default:
		}

		var req *prompb.WriteRequest
		req, err = prweWAL.readPrompbFromWAL(ctx, prweWAL.rWALIndex.Load())
		if errors.Is(err, errWALTimeout) {
			// Read timed out waiting for new data. Flush any buffered entries
			// if the truncation timer has fired.
			err = nil
			if buffered > 0 {
				select {
				case <-timer.C:
					timer = freshTimer()
					if errT := prweWAL.exportThenFrontTruncateWAL(ctx, reqL); errT != nil {
						return errT
					}
					clear(reqL)
					reqL = reqL[:0]
					buffered = 0
				default:
				}
			}
			continue
		}
		if err != nil {
			return err
		}
		buffered++
		var samples requestSamples
		if prweWAL.sampleAgeLimit > 0 {
			samples = samplesV1(req)
		}
		if samples.expired(prweWAL.sampleAgeLimit) {
			prweWAL.addExpired(samples.count)
		} else {
			reqL = append(reqL, req)
		}

		var shouldExport bool
		select {
		case <-timer.C:
			shouldExport = true
		default:
			shouldExport = buffered >= maxCountPerUpload
		}

		if !shouldExport {
			continue
		}

		// Otherwise, it is time to export, flush and then truncate the WAL, but also to kill the timer!
		timer.Stop()
		timer = freshTimer()

		err = prweWAL.exportThenFrontTruncateWAL(ctx, reqL)
		if err != nil {
			return err
		}
		// Reset but reuse the write requests slice.
		clear(reqL)
		reqL = reqL[:0]
		buffered = 0
	}
}

func (prweWAL *prweWAL) closeWAL() error {
	if prweWAL.wal != nil {
		err := prweWAL.wal.Close()
		prweWAL.wal = nil
		return err
	}
	return nil
}

func (prweWAL *prweWAL) syncAndTruncateFront() error {
	prweWAL.mu.Lock()
	defer prweWAL.mu.Unlock()

	if prweWAL.wal == nil {
		return errNilWAL
	}

	// Save all the entries that aren't yet committed, to the tail of the WAL.
	if err := prweWAL.wal.Sync(); err != nil {
		return err
	}
	// Truncate the WAL from the front for the entries that we already
	// read from the WAL and had already exported.
	if err := prweWAL.wal.TruncateFront(prweWAL.rWALIndex.Load()); err != nil && !errors.Is(err, wal.ErrOutOfRange) {
		return err
	}
	return nil
}

// allPayloadRejections reports whether every error in err is a rejection of
// the request's content by the remote endpoint. The export path aggregates one
// error per write request with multierr, so a single other failure anywhere
// means the batch must be kept and retried as a whole.
func allPayloadRejections(err error) bool {
	rejected, _, others := walkRejections(err)
	return rejected > 0 && others == 0
}

// rejectedTotals reports how many write requests in err the endpoint rejected
// and how many samples they carried. Requests the endpoint accepted add no error,
// so they are not counted.
func rejectedTotals(err error) (requests, samples int) {
	requests, samples, _ = walkRejections(err)
	return requests, samples
}

// walkRejections counts the rejections in err, the samples they carried, and
// every other error. It follows the chain one link at a time, so a wrapper such
// as a permanent error cannot hide a multierr that mixes in another failure.
func walkRejections(err error) (rejected, samples, others int) {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if r, ok := e.(*payloadRejectionError); ok { //nolint:errorlint // The chain is walked one link at a time.
			return 1, r.sampleCount, 0
		}
		if joined, ok := e.(interface{ Unwrap() []error }); ok {
			for _, j := range joined.Unwrap() {
				r, s, o := walkRejections(j)
				rejected += r
				samples += s
				others += o
			}
			return rejected, samples, others
		}
	}
	if err == nil {
		return 0, 0, 0
	}
	return 0, 0, 1
}

func (prweWAL *prweWAL) addExpired(samples int) {
	prweWAL.expiredBatches.Add(1)
	prweWAL.expiredSamples.Add(int64(samples))
}

func (prweWAL *prweWAL) exportThenFrontTruncateWAL(ctx context.Context, reqL []*prompb.WriteRequest) error {
	if cErr := ctx.Err(); cErr != nil {
		return nil
	}

	var errL error
	if len(reqL) > 0 {
		errL = prweWAL.exportSink(ctx, reqL)
	}
	if errL != nil {
		if !allPayloadRejections(errL) {
			// Keep the batch so a recovered endpoint can still receive it.
			return errL
		}
		if ctx.Err() != nil {
			// A cancelled export can skip requests without an error, so keep the batch.
			return errL
		}
		// The endpoint will reject this payload again, so truncate past it;
		// otherwise it blocks the head of the WAL and nothing drains behind it.
		requests, samples := rejectedTotals(errL)
		prweWAL.telemetry.recordWALSendFailedBatches(ctx, requests)
		prweWAL.telemetry.recordWALSendFailedSamples(ctx, samples)
		if logger, lErr := loggerFromContext(ctx); lErr == nil {
			logger.Error("dropping write-ahead log batch rejected by the remote endpoint",
				zap.Int("rejected_request_count", requests),
				zap.Int("rejected_sample_count", samples),
				zap.Int("batch_request_count", len(reqL)),
				zap.Error(errL),
			)
		}
	}
	if err := prweWAL.syncAndTruncateFront(); err != nil {
		return err
	}
	if batches := prweWAL.expiredBatches.Swap(0); batches > 0 {
		prweWAL.recordExpired(ctx, batches, prweWAL.expiredSamples.Swap(0))
	}
	// Reset by retrieving the respective read and write WAL indices.
	return prweWAL.retrieveWALIndices()
}

// persistToWAL is the routine that'll be hooked into the exporter's receiving side and it'll
// write them to the Write-Ahead-Log so that shutdowns won't lose data, and that the routine that
// reads from the WAL can then process the previously serialized requests.
func (prweWAL *prweWAL) persistToWAL(ctx context.Context, requests []*prompb.WriteRequest) error {
	prweWAL.mu.Lock()
	defer prweWAL.mu.Unlock()

	// The WAL is nil after stop, or after the reader failed to reopen it.
	if prweWAL.wal == nil {
		return errNilWAL
	}

	// Write all the requests to the WAL in a batch.
	batch := new(wal.Batch)
	for _, req := range requests {
		protoBlob, err := proto.Marshal(req)
		if err != nil {
			return err
		}
		prweWAL.telemetry.recordWALBytesWritten(ctx, len(protoBlob))
		wIndex := prweWAL.wWALIndex.Add(1)
		batch.Write(wIndex, protoBlob)
	}

	if err := prweWAL.wal.WriteBatch(batch); err != nil {
		return err
	}

	// Notify reader go routine that is possibly waiting for writes.
	select {
	case prweWAL.rNotify <- struct{}{}:
	default:
	}

	return nil
}

func (prweWAL *prweWAL) readPrompbFromWAL(ctx context.Context, index uint64) (wreq *prompb.WriteRequest, err error) {
	var protoBlob []byte
	for range 12 {
		// Firstly check if we've been terminated, then exit if so.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-prweWAL.stopChan:
			return nil, errors.New("attempt to read from WAL after stopped")
		default:
		}

		if index <= 0 {
			index = 1
		}
		prweWAL.mu.Lock()
		if prweWAL.wal == nil {
			prweWAL.mu.Unlock()
			return nil, errors.New("attempt to read from closed WAL")
		}
		prweWAL.telemetry.recordWALReads(ctx)
		start := time.Now()
		protoBlob, err = prweWAL.wal.Read(index)
		duration := time.Since(start)
		prweWAL.telemetry.recordWALReadLatency(ctx, duration.Milliseconds())
		prweWAL.telemetry.recordWALBytesRead(ctx, len(protoBlob))
		if err == nil { // The read succeeded.
			req := new(prompb.WriteRequest)
			err = proto.Unmarshal(protoBlob, req)
			if err != nil {
				return nil, err
			}

			// Now increment the WAL's read index.
			prweWAL.rWALIndex.Add(1)

			prweWAL.mu.Unlock()
			return req, nil
		}
		prweWAL.mu.Unlock()
		// If WAL was empty, let's wait for a notification from
		// the writer go routine, but with a timeout so the caller
		// can flush any buffered entries and check the truncation timer.
		if errors.Is(err, wal.ErrNotFound) {
			readWaitTimeout := prweWAL.walConfig.truncateFrequency() / 2
			if readWaitTimeout <= 0 {
				readWaitTimeout = time.Millisecond
			}
			waitTimer := time.NewTimer(readWaitTimeout)
			select {
			case <-prweWAL.rNotify:
				waitTimer.Stop()
			case <-waitTimer.C:
				return nil, errWALTimeout
			case <-ctx.Done():
				waitTimer.Stop()
				return nil, ctx.Err()
			case <-prweWAL.stopChan:
				waitTimer.Stop()
				return nil, errors.New("attempt to read from WAL after stopped")
			}
		}

		if !errors.Is(err, wal.ErrNotFound) {
			// record all failures apart ErrNotFound
			prweWAL.telemetry.recordWALReadsFailures(ctx)
			return nil, err
		}
	}
	return nil, err
}
