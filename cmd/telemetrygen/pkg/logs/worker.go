// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package logs

import (
	"context"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/log/logtest"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"golang.org/x/time/rate"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/internal/config"
	types "github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/pkg"
)

type worker struct {
	running        *atomic.Bool          // pointer to shared flag that indicates it's time to stop the test
	numLogs        int                   // how many logs the worker has to generate (only when duration==0)
	body           string                // the body of the log
	severityNumber log.Severity          // the severityNumber of the log
	severityText   string                // the severityText of the log
	totalDuration  types.DurationWithInf // how long to run the test for (overrides `numLogs`)
	limitPerSecond rate.Limit            // how many logs per second to generate
	wg             *sync.WaitGroup       // notify when done
	logger         *zap.Logger           // logger
	index          int                   // worker index
	traceID        string                // traceID string
	spanID         string                // spanID string
	batch          bool                  // whether to batch logs
	batchBuffer    []sdklog.Record       // buffer for batching logs
	bufferMutex    sync.Mutex            // mutex for thread-safe access to buffer
	batchSize      int                   // number of logs to batch before flushing
	batchTimeout   time.Duration         // maximum time a log waits in the buffer before flushing
	flushTimer     *time.Timer           // fires batchTimeout after the last send, guarded by bufferMutex
	flushDeadline  time.Time             // earliest time of the next timeout send, guarded by bufferMutex
	loadSize       int                   // desired minimum size in MB of string data for each generated log
	allowFailures  bool                  // whether to continue on export failures
}

func (w *worker) simulateLogs(res *resource.Resource, exporter sdklog.Exporter, telemetryAttributes []attribute.KeyValue) {
	limiter := rate.NewLimiter(w.limitPerSecond, 1)
	var i int64

	stopFlusher := func() {}
	if w.batch {
		stopFlusher = w.startBatchTimeoutFlusher(exporter)
	}

	for w.running.Load() {
		var tid trace.TraceID
		var sid trace.SpanID

		if w.spanID != "" {
			// we checked this for errors in the Validate function
			b, _ := hex.DecodeString(w.spanID)
			sid = trace.SpanID(b)
		}
		if w.traceID != "" {
			// we checked this for errors in the Validate function
			b, _ := hex.DecodeString(w.traceID)
			tid = trace.TraceID(b)
		}

		attrs := []attribute.KeyValue{attribute.String("app", "server")}
		attrs = append(attrs, telemetryAttributes...)

		// Add load size attributes if specified
		if w.loadSize > 0 {
			for j := 0; j < w.loadSize; j++ {
				attrs = append(attrs, attribute.String(fmt.Sprintf("load-%v", j), string(make([]byte, config.CharactersPerMB))))
			}
		}

		rf := logtest.RecordFactory{
			Timestamp:    time.Now(),
			Severity:     w.severityNumber,
			SeverityText: w.severityText,
			Body:         attribute.StringValue(w.body),
			Attributes:   attrs,
			TraceID:      tid,
			SpanID:       sid,
			Resource:     res,
		}

		logs := []sdklog.Record{rf.NewRecord()}

		if err := limiter.Wait(context.Background()); err != nil {
			w.logger.Fatal("limiter wait failed, retry", zap.Error(err))
		}

		if w.batch {
			w.addToBuffer(logs[0], exporter)
		} else {
			if err := exporter.Export(context.Background(), logs); err != nil {
				if w.allowFailures {
					w.logger.Error("exporter failed, continuing due to --allow-export-failures", zap.Error(err))
				} else {
					w.logger.Fatal("exporter failed", zap.Error(err))
				}
			}
		}

		i++
		if w.numLogs != 0 && i >= int64(w.numLogs) {
			break
		}
	}

	// Stop the timer before the final flush so the two can't run at the same time.
	stopFlusher()

	// Flush any remaining logs in the buffer
	if w.batch {
		w.bufferMutex.Lock()
		w.flushBuffer(exporter)
		w.bufferMutex.Unlock()
	}

	w.logger.Info("logs generated", zap.Int64("logs", i))
	w.wg.Done()
}

func (w *worker) addToBuffer(log sdklog.Record, exporter sdklog.Exporter) {
	w.bufferMutex.Lock()
	defer w.bufferMutex.Unlock()

	w.batchBuffer = append(w.batchBuffer, log)

	// Check if we should flush based on batch size
	if len(w.batchBuffer) >= w.batchSize {
		w.flushBuffer(exporter)
	}
}

// startBatchTimeoutFlusher sends the buffer once batchTimeout has passed since
// the last send, so logs are sent even when the batch never fills up.
// The returned function stops it.
func (w *worker) startBatchTimeoutFlusher(exporter sdklog.Exporter) (stop func()) {
	if w.batchTimeout <= 0 {
		return func() {}
	}
	w.bufferMutex.Lock()
	w.flushTimer = time.NewTimer(w.batchTimeout)
	w.flushDeadline = time.Now().Add(w.batchTimeout)
	w.bufferMutex.Unlock()
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-w.flushTimer.C:
				w.bufferMutex.Lock()
				w.flushOnTimeout(exporter)
				w.bufferMutex.Unlock()
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
		w.bufferMutex.Lock()
		w.flushTimer.Stop()
		w.flushTimer = nil
		w.bufferMutex.Unlock()
	}
}

// flushOnTimeout runs when the flush timer fires. The caller must hold bufferMutex.
func (w *worker) flushOnTimeout(exporter sdklog.Exporter) {
	// A size-triggered send can happen after the timer fired but before this
	// call got bufferMutex. Resetting the timer in that send can't take back a
	// tick that was already received, so check the deadline instead of sending
	// the next, nearly empty batch right away.
	if wait := time.Until(w.flushDeadline); wait > 0 {
		w.flushTimer.Reset(wait)
		return
	}
	if len(w.batchBuffer) == 0 {
		w.restartFlushTimer()
		return
	}
	w.flushBuffer(exporter)
}

// restartFlushTimer schedules the next timeout send batchTimeout from now.
// The caller must hold bufferMutex.
func (w *worker) restartFlushTimer() {
	if w.flushTimer == nil {
		return
	}
	w.flushDeadline = time.Now().Add(w.batchTimeout)
	w.flushTimer.Reset(w.batchTimeout)
}

// flushBuffer exports the buffered logs. The caller must hold bufferMutex.
func (w *worker) flushBuffer(exporter sdklog.Exporter) {
	if len(w.batchBuffer) == 0 {
		return
	}

	if err := exporter.Export(context.Background(), w.batchBuffer); err != nil {
		if w.allowFailures {
			w.logger.Error("exporter failed, continuing due to --allow-export-failures", zap.Error(err))
		} else {
			w.logger.Fatal("failed to export batched logs", zap.Error(err))
		}
	} else {
		w.logger.Debug("exported batched logs", zap.Int("count", len(w.batchBuffer)))
	}

	// Clear buffer
	w.batchBuffer = w.batchBuffer[:0]
	w.restartFlushTimer()
}
