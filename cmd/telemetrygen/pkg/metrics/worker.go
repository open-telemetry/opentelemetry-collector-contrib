// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.uber.org/zap"
	"golang.org/x/time/rate"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/internal/config"
	types "github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/pkg"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/expohisto/structure"
)

type worker struct {
	running                *atomic.Bool                 // pointer to shared flag that indicates it's time to stop the test
	metricName             string                       // name of metric to generate
	metricType             MetricType                   // type of metric to generate
	aggregationTemporality AggregationTemporality       // Temporality type to use
	exemplars              []metricdata.Exemplar[int64] // exemplars to attach to the metric
	numMetrics             int                          // how many metrics the worker has to generate (only when duration==0)
	enforceUnique          bool                         // if true, the worker will generate unique timeseries
	totalDuration          types.DurationWithInf        // how long to run the test for (overrides `numMetrics`)
	limitPerSecond         rate.Limit                   // how many metrics per second to generate
	wg                     *sync.WaitGroup              // notify when done
	logger                 *zap.Logger                  // logger
	index                  int                          // worker index
	clock                  Clock                        // clock
	batchSize              int                          // number of metrics to batch before flushing
	batchTimeout           time.Duration                // maximum time a metric waits in the buffer before flushing
	flushTimer             *time.Timer                  // fires batchTimeout after the last send, guarded by bufferMutex
	flushDeadline          time.Time                    // earliest time of the next timeout send, guarded by bufferMutex
	metricBuffer           []metricdata.ResourceMetrics // buffer for batching metrics
	bufferMutex            sync.Mutex                   // mutex for buffer access
	batch                  bool                         // whether to batch metrics
	loadSize               int                          // desired minimum size in MB of string data for each generated metric
	allowFailures          bool                         // whether to continue on export failures
	rand                   *rand.Rand                   // random number generator for exponential histogram generation
}

// We use a 15-element bounds slice for histograms below, so there must be 16 buckets here.
// From metrics.proto:
// The number of elements in bucket_counts array must be by one greater than
// the number of elements in explicit_bounds array.
var histogramBucketSamples = []struct {
	bucketCounts []uint64
	sum          int64
}{
	{
		[]uint64{0, 0, 1, 0, 0, 0, 3, 4, 1, 1, 0, 0, 0, 0, 0, 0},
		3940,
	},
	{
		[]uint64{0, 0, 0, 0, 0, 0, 2, 4, 4, 0, 0, 0, 0, 0, 0, 0},
		4455,
	},
	{
		[]uint64{0, 0, 0, 0, 0, 0, 1, 4, 3, 2, 0, 0, 0, 0, 0, 0},
		5337,
	},
	{
		[]uint64{0, 0, 1, 0, 1, 0, 2, 2, 1, 3, 0, 0, 0, 0, 0, 0},
		4477,
	},
	{
		[]uint64{0, 0, 0, 0, 0, 1, 3, 2, 2, 2, 0, 0, 0, 0, 0, 0},
		4670,
	},
	{
		[]uint64{0, 0, 0, 1, 1, 0, 1, 1, 1, 5, 0, 0, 0, 0, 0, 0},
		5670,
	},
	{
		[]uint64{0, 0, 0, 0, 0, 2, 1, 1, 4, 2, 0, 0, 0, 0, 0, 0},
		5091,
	},
	{
		[]uint64{0, 0, 2, 0, 0, 0, 2, 4, 1, 1, 0, 0, 0, 0, 0, 0},
		3420,
	},
	{
		[]uint64{0, 0, 0, 0, 0, 0, 1, 3, 2, 4, 0, 0, 0, 0, 0, 0},
		5917,
	},
	{
		[]uint64{0, 0, 1, 0, 1, 0, 0, 4, 4, 0, 0, 0, 0, 0, 0, 0},
		3988,
	},
}

func (w *worker) simulateMetrics(res *resource.Resource, exporter sdkmetric.Exporter, signalAttrs []attribute.KeyValue, tb *timeBox) {
	limiter := rate.NewLimiter(w.limitPerSecond, 1)

	startTime := w.clock.Now()

	stopFlusher := func() {}
	if w.batch {
		stopFlusher = w.startBatchTimeoutFlusher(exporter)
	}

	var i int64
	for w.running.Load() {
		metricAttrs := signalAttrs
		if w.enforceUnique {
			// Keep the timebox attribute local to this data point so signalAttrs
			// does not grow on every iteration.
			metricAttrs = make([]attribute.KeyValue, len(signalAttrs)+1)
			copy(metricAttrs, signalAttrs)
			metricAttrs[len(signalAttrs)] = tb.getAttribute()
		}

		// Add load size attributes if specified
		loadAttrs := metricAttrs
		if w.loadSize > 0 {
			for j := 0; j < w.loadSize; j++ {
				loadAttrs = append(loadAttrs, config.CreateLoadAttribute(fmt.Sprintf("load-%v", j), 1))
			}
		}
		var metrics []metricdata.Metrics
		now := w.clock.Now()
		if w.aggregationTemporality.AsTemporality() == metricdata.DeltaTemporality {
			startTime = now.Add(-1 * time.Second)
		}

		switch w.metricType {
		case MetricTypeGauge:
			metrics = append(metrics, metricdata.Metrics{
				Name: w.metricName,
				Data: metricdata.Gauge[int64]{
					DataPoints: []metricdata.DataPoint[int64]{
						{
							Time:       now,
							Value:      i,
							Attributes: attribute.NewSet(loadAttrs...),
							Exemplars:  w.exemplars,
						},
					},
				},
			})
		case MetricTypeSum:
			metrics = append(metrics, metricdata.Metrics{
				Name: w.metricName,
				Data: metricdata.Sum[int64]{
					IsMonotonic: true,
					Temporality: w.aggregationTemporality.AsTemporality(),
					DataPoints: []metricdata.DataPoint[int64]{
						{
							StartTime:  startTime,
							Time:       now,
							Value:      i,
							Attributes: attribute.NewSet(loadAttrs...),
							Exemplars:  w.exemplars,
						},
					},
				},
			})
		case MetricTypeHistogram:
			var totalCount uint64
			iteration := uint64(i) % 10
			sum := histogramBucketSamples[iteration].sum
			bucketCounts := histogramBucketSamples[iteration].bucketCounts
			for _, count := range bucketCounts {
				totalCount += count
			}
			metrics = append(metrics, metricdata.Metrics{
				Name: w.metricName,
				Data: metricdata.Histogram[int64]{
					Temporality: w.aggregationTemporality.AsTemporality(),
					DataPoints: []metricdata.HistogramDataPoint[int64]{
						{
							StartTime:  startTime,
							Time:       now,
							Attributes: attribute.NewSet(loadAttrs...),
							Exemplars:  w.exemplars,
							Count:      totalCount,
							Sum:        sum,
							// Bounds from https://github.com/open-telemetry/opentelemetry-specification/blob/main/specification/metrics/sdk.md#explicit-bucket-histogram-aggregation
							Bounds:       []float64{0, 5, 10, 25, 50, 75, 100, 250, 500, 750, 1000, 2500, 5000, 7500, 10000},
							BucketCounts: bucketCounts,
						},
					},
				},
			})
		case MetricTypeExponentialHistogram:
			// Generate realistic exponential histogram data using go-expohisto
			cfg := structure.NewConfig(structure.WithMaxSize(8))
			hist := structure.NewFloat64(cfg)

			// Add random values to the histogram
			count := 10 + w.rand.IntN(20) // Random count between 10-30
			for range count {
				value := float64(w.rand.IntN(1000))
				hist.Update(value)
			}

			// Create the data point and convert using utility function
			dp := &metricdata.ExponentialHistogramDataPoint[int64]{
				StartTime:  startTime,
				Time:       now,
				Attributes: attribute.NewSet(metricAttrs...),
				Exemplars:  w.exemplars,
			}
			expoHistToSDKExponentialDataPoint(hist, dp)

			metrics = append(metrics, metricdata.Metrics{
				Name: w.metricName,
				Data: metricdata.ExponentialHistogram[int64]{
					Temporality: w.aggregationTemporality.AsTemporality(),
					DataPoints:  []metricdata.ExponentialHistogramDataPoint[int64]{*dp},
				},
			})
		default:
			w.logger.Fatal("unknown metric type")
		}

		rm := metricdata.ResourceMetrics{
			Resource:     res,
			ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: metrics}},
		}

		if err := limiter.Wait(context.Background()); err != nil {
			w.logger.Fatal("limiter wait failed, retry", zap.Error(err))
		}

		if w.batch {
			w.addToBuffer(rm, exporter)
		} else {
			if err := exporter.Export(context.Background(), &rm); err != nil {
				if w.allowFailures {
					w.logger.Error("exporter failed, continuing due to --allow-export-failures", zap.Error(err))
				} else {
					w.logger.Fatal("exporter failed", zap.Error(err))
				}
			}
		}

		i++
		if w.numMetrics != 0 && i >= int64(w.numMetrics) {
			break
		}
	}

	// Stop the timer before the final flush so the two can't run at the same time.
	stopFlusher()
	w.bufferMutex.Lock()
	w.flushBuffer(exporter)
	w.bufferMutex.Unlock()

	w.logger.Info("metrics generated", zap.Int64("metrics", i))
	w.wg.Done()
}

func (w *worker) addToBuffer(rm metricdata.ResourceMetrics, exporter sdkmetric.Exporter) {
	w.bufferMutex.Lock()
	defer w.bufferMutex.Unlock()

	w.metricBuffer = append(w.metricBuffer, rm)

	if len(w.metricBuffer) >= w.batchSize {
		w.flushBuffer(exporter)
	}
}

// startBatchTimeoutFlusher sends the buffer once batchTimeout has passed since
// the last send, so metrics are sent even when the batch never fills up.
// The returned function stops it.
func (w *worker) startBatchTimeoutFlusher(exporter sdkmetric.Exporter) (stop func()) {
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
func (w *worker) flushOnTimeout(exporter sdkmetric.Exporter) {
	// A size-triggered send can happen after the timer fired but before this
	// call got bufferMutex. Resetting the timer in that send can't take back a
	// tick that was already received, so check the deadline instead of sending
	// the next, nearly empty batch right away.
	if wait := time.Until(w.flushDeadline); wait > 0 {
		w.flushTimer.Reset(wait)
		return
	}
	if len(w.metricBuffer) == 0 {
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

// flushBuffer exports the buffered metrics. The caller must hold bufferMutex.
func (w *worker) flushBuffer(exporter sdkmetric.Exporter) {
	if len(w.metricBuffer) == 0 {
		return
	}

	merged := w.metricBuffer[0]
	for i := 1; i < len(w.metricBuffer); i++ {
		for j := 0; j < len(w.metricBuffer[i].ScopeMetrics); j++ {
			merged.ScopeMetrics = append(merged.ScopeMetrics, w.metricBuffer[i].ScopeMetrics[j])
		}
	}

	if err := exporter.Export(context.Background(), &merged); err != nil {
		if w.allowFailures {
			w.logger.Error("exporter failed, continuing due to --allow-export-failures", zap.Error(err), zap.Int("count", len(w.metricBuffer)))
		} else {
			w.logger.Fatal("failed to export batch", zap.Error(err), zap.Int("count", len(w.metricBuffer)))
		}
	} else {
		w.logger.Debug("exported batch", zap.Int("count", len(w.metricBuffer)))
	}

	w.metricBuffer = w.metricBuffer[:0]
	w.restartFlushTimer()
}

// expoHistToSDKExponentialDataPoint copies `pkg/expohisto` structure.Histogram to
// metricdata.ExponentialHistogramDataPoint
func expoHistToSDKExponentialDataPoint(agg *structure.Histogram[float64], dp *metricdata.ExponentialHistogramDataPoint[int64]) {
	dp.Count = agg.Count()
	dp.Sum = int64(agg.Sum())
	dp.ZeroCount = agg.ZeroCount()
	dp.Scale = agg.Scale()
	dp.ZeroThreshold = 0.0 // go-expohisto doesn't expose ZeroThreshold, use default

	// Convert positive buckets
	posBuckets := agg.Positive()
	dp.PositiveBucket.Offset = posBuckets.Offset()
	dp.PositiveBucket.Counts = make([]uint64, posBuckets.Len())
	for i := uint32(0); i < posBuckets.Len(); i++ {
		dp.PositiveBucket.Counts[i] = posBuckets.At(i)
	}

	// Convert negative buckets
	negBuckets := agg.Negative()
	dp.NegativeBucket.Offset = negBuckets.Offset()
	dp.NegativeBucket.Counts = make([]uint64, negBuckets.Len())
	for i := uint32(0); i < negBuckets.Len(); i++ {
		dp.NegativeBucket.Counts[i] = negBuckets.At(i)
	}
}
