// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package traces // import "github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/internal/traces"

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"golang.org/x/time/rate"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/internal/config"
	types "github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/pkg"
)

type worker struct {
	running               *atomic.Bool          // pointer to shared flag that indicates it's time to stop the test
	numTraces             int                   // how many traces the worker has to generate (only when duration==0)
	numChildSpans         int                   // how many child spans the worker has to generate per trace
	propagateContext      bool                  // whether the worker needs to propagate the trace context via HTTP headers
	statusCode            codes.Code            // the status code set for the child and parent spans
	totalDuration         types.DurationWithInf // how long to run the test for (overrides `numTraces`)
	limitPerSecond        rate.Limit            // how many spans per second to generate
	wg                    *sync.WaitGroup       // notify when done
	loadSize              int                   // desired minimum size in MB of string data for each generated trace
	spanDuration          time.Duration         // duration of generated spans
	numSpanLinks          int                   // number of span links to generate per span
	numChildSpanVariation int                   // maximum variation of the number of child spans per trace
	spanDurationVariation bool                  // whether to randomize the duration of each generated span
	spanNameRandomization bool                  // whether to append a random hex digit (0-f) to each generated span name
	errorSpanPercentage   float32               // percentage of spans to randomly mark as error
	logger                *zap.Logger
	allowFailures         bool                // whether to continue on export failures
	spanContexts          []trace.SpanContext // collection of span contexts for linking
	spanContextsMu        sync.RWMutex        // mutex for spanContexts slice
}

const (
	fakeIP                string = "1.2.3.4"
	maxSpanContextsBuffer int    = 1000 // Maximum number of span contexts to keep for linking
)

// addSpanContext safely adds a span context to the worker's collection
// Maintains a circular buffer to prevent unbounded memory growth
func (w *worker) addSpanContext(spanCtx trace.SpanContext) {
	w.spanContextsMu.Lock()
	defer w.spanContextsMu.Unlock()

	w.spanContexts = append(w.spanContexts, spanCtx)

	// Keep only the most recent span contexts to prevent memory growth
	if len(w.spanContexts) > maxSpanContextsBuffer {
		w.spanContexts = w.spanContexts[1 : maxSpanContextsBuffer+1]
	}
}

// generateSpanLinks creates span links to random existing span contexts
func (w *worker) generateSpanLinks() []trace.Link {
	if w.numSpanLinks <= 0 {
		return nil
	}

	w.spanContextsMu.RLock()
	defer w.spanContextsMu.RUnlock()

	availableContexts := len(w.spanContexts)
	if availableContexts == 0 {
		return nil
	}

	links := make([]trace.Link, 0, w.numSpanLinks)

	// Generate links to random existing span contexts
	for i := 0; i < w.numSpanLinks; i++ {
		randomIndex := rand.IntN(availableContexts)
		spanCtx := w.spanContexts[randomIndex]

		links = append(links, trace.Link{
			SpanContext: spanCtx,
			Attributes: []attribute.KeyValue{
				attribute.String("link.type", "random"),
				attribute.Int("link.index", i),
			},
		})
	}

	return links
}

// numChildSpansForTrace returns the number of child spans to generate for a single
// trace. When span variation is enabled, the number is randomly chosen from the range
// [max(1, numChildSpans-numSpanVariation), numChildSpans+numSpanVariation], so that
// each trace gets at least one child span.
func (w *worker) numChildSpansForTrace() int {
	if w.numChildSpanVariation <= 0 {
		return w.numChildSpans
	}
	return max(1, w.numChildSpans+rand.IntN(2*w.numChildSpanVariation+1)-w.numChildSpanVariation)
}

// nextSpanDuration returns the duration for the next generated span. When duration
// variation is enabled, the duration is randomly chosen from the range
// [0, spanDuration].
func (w *worker) nextSpanDuration() time.Duration {
	if !w.spanDurationVariation || w.spanDuration <= 0 {
		return w.spanDuration
	}
	return time.Duration(rand.Int64N(int64(w.spanDuration) + 1))
}

// spanName returns the name for the next generated span, appending a random
// suffix when span name randomization is enabled. The suffix is a single hex
// digit (0-f), so that the cardinality of span names stays bounded at 16
// variants per base name.
func (w *worker) spanName(base string) string {
	if !w.spanNameRandomization {
		return base
	}
	return base + "-" + strconv.FormatInt(int64(rand.IntN(16)), 16)
}

// statusCodeForSpan returns the status code to set on the next generated span. When
// an error span percentage is configured, that percentage of spans is randomly
// marked as error instead.
func (w *worker) statusCodeForSpan() codes.Code {
	if w.errorSpanPercentage > 0 && rand.Float32()*100.0 < w.errorSpanPercentage {
		return codes.Error
	}
	return w.statusCode
}

func (w *worker) simulateTraces(telemetryAttributes []attribute.KeyValue) {
	tracer := otel.Tracer("telemetrygen")
	limiter := rate.NewLimiter(w.limitPerSecond, 1)
	var i int

	for w.running.Load() {
		spanStart := time.Now()
		spanEnd := spanStart.Add(w.nextSpanDuration())

		if err := limiter.Wait(context.Background()); err != nil {
			w.logger.Fatal("limiter waited failed, retry", zap.Error(err))
		}

		// Generate span links for the parent span
		parentLinks := w.generateSpanLinks()

		ctx, sp := tracer.Start(context.Background(), w.spanName("lets-go"), trace.WithAttributes(
			conventions.NetworkPeerAddress(fakeIP),
			conventions.ServerServiceName("telemetrygen-server"),
		),
			trace.WithSpanKind(trace.SpanKindClient),
			trace.WithTimestamp(spanStart),
			trace.WithLinks(parentLinks...),
		)
		sp.SetAttributes(telemetryAttributes...)
		for j := 0; j < w.loadSize; j++ {
			sp.SetAttributes(config.CreateLoadAttribute(fmt.Sprintf("load-%v", j), 1))
		}

		// Store the parent span context for potential future linking
		w.addSpanContext(sp.SpanContext())

		childCtx := ctx
		if w.propagateContext {
			header := propagation.HeaderCarrier{}
			// simulates going remote
			otel.GetTextMapPropagator().Inject(childCtx, header)

			// simulates getting a request from a client
			childCtx = otel.GetTextMapPropagator().Extract(childCtx, header)
		}
		// the parent span ends when the last child span ends, or at its own
		// end timestamp if the trace has no child spans
		endTimestamp := trace.WithTimestamp(spanEnd)

		numChildSpans := w.numChildSpansForTrace()
		for j := range numChildSpans {
			if err := limiter.Wait(context.Background()); err != nil {
				w.logger.Fatal("limiter waited failed, retry", zap.Error(err))
			}

			// Generate span links for child spans
			childLinks := w.generateSpanLinks()

			_, child := tracer.Start(childCtx, w.spanName("okey-dokey-"+strconv.Itoa(j)), trace.WithAttributes(
				conventions.NetworkPeerAddress(fakeIP),
				conventions.ServerServiceName("telemetrygen-client"),
			),
				trace.WithSpanKind(trace.SpanKindServer),
				trace.WithTimestamp(spanStart),
				trace.WithLinks(childLinks...),
			)
			child.SetAttributes(telemetryAttributes...)

			// Store the child span context for potential future linking
			w.addSpanContext(child.SpanContext())

			endTimestamp = trace.WithTimestamp(spanEnd)
			child.SetStatus(w.statusCodeForSpan(), "")
			child.End(endTimestamp)

			// Reset the start and end for next span
			spanStart = spanEnd
			spanEnd = spanStart.Add(w.nextSpanDuration())
		}
		sp.SetStatus(w.statusCodeForSpan(), "")
		sp.End(endTimestamp)

		i++
		if w.numTraces != 0 {
			if i >= w.numTraces {
				break
			}
		}
	}
	w.logger.Info("traces generated", zap.Int("traces", i))
	w.wg.Done()
}
