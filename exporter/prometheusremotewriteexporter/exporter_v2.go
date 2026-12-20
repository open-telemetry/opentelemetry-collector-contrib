// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewriteexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter"

import (
	"context"
	"net/http"
	"strconv"
	"sync"

	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.uber.org/multierr"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheusremotewrite"
)

func (prwe *prwExporter) pushMetricsV2(ctx context.Context, md pmetric.Metrics) error {
	tsMap, symbolsTable, err := prometheusremotewrite.FromMetricsV2(md, prwe.exporterSettings)

	prwe.telemetry.recordTranslatedTimeSeries(ctx, len(tsMap))

	if err != nil {
		prwe.telemetry.recordTranslationFailure(ctx)
		prwe.settings.Logger.Debug("failed to translate metrics, exporting remaining metrics", zap.Error(err), zap.Int("translated", len(tsMap)))
	}
	// Call export even if a conversion error, since there may be points that were successfully converted.
	return prwe.handleExportV2(ctx, symbolsTable, tsMap)
}

// exportV2 sends a Snappy-compressed writev2.Request containing writev2.TimeSeries to a remote write endpoint.
// input is a channel filled and closed by queueRequests.
func (prwe *prwExporter) exportV2(ctx context.Context, input chan *writev2.Request) error {
	ctx, cancel := prwe.exportContext(ctx)
	defer cancel()

	// queueRequests sizes the channel for the requests.
	total := cap(input)

	var wg sync.WaitGroup

	concurrencyLimit := min(prwe.concurrency, total)
	wg.Add(concurrencyLimit) // used to wait for workers to be finished

	var mu sync.Mutex
	var errs error
	// Run concurrencyLimit of workers until there
	// is no more requests to execute in the input channel.
	for range concurrencyLimit {
		go func() {
			defer wg.Done()
			err := prwe.handleRequestsV2(ctx, input)
			if err != nil {
				mu.Lock()
				errs = multierr.Append(errs, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	return appendUnsentRequestsError(ctx, errs, len(input), total)
}

func (prwe *prwExporter) handleRequestsV2(ctx context.Context, input chan *writev2.Request) error {
	var errs error
	for {
		// Stop as soon as the context is done. The input channel is closed once it was filled, so
		// receiving from it never blocks.
		if ctx.Err() != nil {
			return errs
		}
		request, ok := <-input
		if !ok {
			return errs
		}

		var samples requestSamples
		if prwe.sampleAgeLimit > 0 {
			samples = samplesV2(request)
			if prwe.dropExpired(ctx, samples) {
				continue
			}
		}
		reqBuf, errMarshal := prwe.encodeRequest(ctx, request)
		if errMarshal != nil {
			return multierr.Append(errs, errMarshal)
		}

		if errExecute := prwe.execute(ctx, reqBuf, samples); errExecute != nil {
			errs = multierr.Append(errs, errExecute)
		}
	}
}

func (prwe *prwExporter) handleExportV2(ctx context.Context, symbolsTable writev2.SymbolsTable, tsMap map[string]*writev2.TimeSeries) error {
	// There are no metrics to export, so return.
	if len(tsMap) == 0 {
		return nil
	}

	state := prwe.batchStatePool.Get().(*batchTimeSeriesState)
	defer prwe.batchStatePool.Put(state)
	requests, err := batchTimeSeriesV2(tsMap, symbolsTable, prwe.maxBatchSizeBytes, state)
	if err != nil {
		return err
	}

	// TODO implement WAl support, can be done after #15277 is fixed

	// See export.
	return prwe.exportV2(ctx, queueRequests(requests))
}

func (prwe *prwExporter) handleHeader(ctx context.Context, resp *http.Response, headerName, metricType string, recordFunc func(context.Context, int64)) {
	headerValue := resp.Header.Get(headerName)
	if headerValue == "" {
		prwe.settings.Logger.Warn(
			headerName+" header is missing from the response, suggesting that the endpoint doesn't support RW2 and might be silently dropping data.",
			zap.String("url", resp.Request.URL.String()),
		)
		return
	}

	value, err := strconv.ParseInt(headerValue, 10, 64)
	if err != nil {
		prwe.settings.Logger.Warn(
			"Failed to convert "+headerName+" header to int64, not counting "+metricType+" written",
			zap.String("url", resp.Request.URL.String()),
		)
		return
	}
	recordFunc(ctx, value)
}

func (prwe *prwExporter) handleWrittenHeaders(ctx context.Context, resp *http.Response) {
	prwe.handleHeader(ctx, resp,
		"X-Prometheus-Remote-Write-Samples-Written",
		"samples",
		prwe.telemetry.recordWrittenSamples)

	prwe.handleHeader(ctx, resp,
		"X-Prometheus-Remote-Write-Histograms-Written",
		"histograms",
		prwe.telemetry.recordWrittenHistograms)

	prwe.handleHeader(ctx, resp,
		"X-Prometheus-Remote-Write-Exemplars-Written",
		"exemplars",
		prwe.telemetry.recordWrittenExemplars)
}
