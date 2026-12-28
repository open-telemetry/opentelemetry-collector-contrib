// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package tinybirdexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/tinybirdexporter"

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/tinybirdexporter/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
)

const (
	headerRetryAfter  = "Retry-After"
	contentTypeNDJSON = "application/x-ndjson"

	// maxErrorBodySize bounds the error reply kept in the error message; Tinybird sends short JSON objects.
	maxErrorBodySize = 4 << 10
	// maxDrainSize bounds the drain, which lets a connection be reused for any reasonable reply.
	maxDrainSize = 64 << 10
)

type tinybirdExporter struct {
	config             *Config
	client             *http.Client
	logger             *zap.Logger
	settings           component.TelemetrySettings
	userAgent          string
	maxRequestBodySize int
}

func newExporter(cfg component.Config, set exporter.Settings, opts ...option) *tinybirdExporter {
	oCfg := cfg.(*Config)

	userAgent := fmt.Sprintf("%s/%s (%s/%s)",
		set.BuildInfo.Description, set.BuildInfo.Version, runtime.GOOS, runtime.GOARCH)

	exp := &tinybirdExporter{
		config:             oCfg,
		logger:             set.Logger,
		userAgent:          userAgent,
		settings:           set.TelemetrySettings,
		maxRequestBodySize: 10 * 1024 * 1024,
	}

	// Apply options
	for _, opt := range opts {
		if err := opt(exp); err != nil {
			// Log the error but continue with default values
			exp.logger.Error("Failed to apply option", zap.Error(err))
		}
	}

	return exp
}

func (e *tinybirdExporter) start(ctx context.Context, host component.Host) error {
	var err error
	e.client, err = e.config.ClientConfig.ToClient(ctx, host.GetExtensions(), e.settings)
	return err
}

func (e *tinybirdExporter) pushTraces(ctx context.Context, td ptrace.Traces) error {
	encoder := internal.NewChunkedEncoder(e.maxRequestBodySize)
	err := internal.ConvertTraces(td, encoder)
	if err != nil {
		return consumererror.NewPermanent(err)
	}

	return e.exportBuffers(ctx, e.config.Traces.Datasource, encoder.Buffers())
}

func (e *tinybirdExporter) pushMetrics(ctx context.Context, md pmetric.Metrics) error {
	sumEncoder := internal.NewChunkedEncoder(e.maxRequestBodySize)
	gaugeEncoder := internal.NewChunkedEncoder(e.maxRequestBodySize)
	histogramEncoder := internal.NewChunkedEncoder(e.maxRequestBodySize)
	exponentialHistogramEncoder := internal.NewChunkedEncoder(e.maxRequestBodySize)

	if err := internal.ConvertMetrics(md, sumEncoder, gaugeEncoder, histogramEncoder, exponentialHistogramEncoder); err != nil {
		e.logger.Warn("Failed to encode data points, exporting the remaining ones", zap.Error(err))
	}

	var err error
	err = errors.Join(err, e.exportBuffers(ctx, e.config.Metrics.MetricsSum.Datasource, sumEncoder.Buffers()))
	err = errors.Join(err, e.exportBuffers(ctx, e.config.Metrics.MetricsGauge.Datasource, gaugeEncoder.Buffers()))
	err = errors.Join(err, e.exportBuffers(ctx, e.config.Metrics.MetricsHistogram.Datasource, histogramEncoder.Buffers()))
	err = errors.Join(err, e.exportBuffers(ctx, e.config.Metrics.MetricsExponentialHistogram.Datasource, exponentialHistogramEncoder.Buffers()))
	return err
}

func (e *tinybirdExporter) pushLogs(ctx context.Context, ld plog.Logs) error {
	encoder := internal.NewChunkedEncoder(e.maxRequestBodySize)
	err := internal.ConvertLogs(ld, encoder)
	if err != nil {
		return consumererror.NewPermanent(err)
	}

	return e.exportBuffers(ctx, e.config.Logs.Datasource, encoder.Buffers())
}

func (e *tinybirdExporter) exportBuffers(ctx context.Context, dataSource string, buffers []*bytes.Buffer) error {
	var performedSucessfulExport bool
	for _, buffer := range buffers {
		err := e.export(ctx, dataSource, buffer)
		if err != nil {
			if performedSucessfulExport {
				// At-most-once delivery. If we have already performed a successful export,
				// we return a permanent error to indicate that the error is not retryable.
				return consumererror.NewPermanent(err)
			}
			// As we have not performed any successful export, we are free to retry if needed.
			return err
		}
		performedSucessfulExport = true
	}

	return nil
}

func (e *tinybirdExporter) export(ctx context.Context, dataSource string, body io.Reader) error {
	// Create request and add query parameters
	url := e.config.ClientConfig.Endpoint + "/v0/events"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return consumererror.NewPermanent(err)
	}
	q := req.URL.Query()
	q.Set("name", dataSource)
	if e.config.Wait {
		q.Set("wait", "true")
	}
	req.URL.RawQuery = q.Encode()

	// Set headers
	req.Header.Set("Content-Type", contentTypeNDJSON)
	req.Header.Set("Authorization", "Bearer "+string(e.config.Token))
	req.Header.Set("User-Agent", e.userAgent)

	// Send request
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		// Drain the response body so the connection can be reused.
		_, _ = io.CopyN(io.Discard, resp.Body, maxDrainSize) //nolint:errcheck // a failed drain only prevents reuse
		resp.Body.Close()
	}()

	// Check if the request was successful.
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	// Read error response
	respBody, err := boundedio.ReadAll(resp.Body, maxErrorBodySize)
	if err != nil && !errors.Is(err, boundedio.ErrTooLarge) {
		return fmt.Errorf("failed to read response body: %w", err)
	}
	formattedErr := fmt.Errorf("error exporting items, request to %s responded with HTTP Status Code %d, Message=%s",
		url, resp.StatusCode, string(respBody))

	// If the status code is not retryable, return a permanent error.
	if !isRetryableStatusCode(resp.StatusCode) {
		return consumererror.NewPermanent(formattedErr)
	}

	// Check if the server is overwhelmed.
	isThrottleError := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable
	if isThrottleError {
		values := resp.Header.Values(headerRetryAfter)
		if len(values) == 0 {
			return formattedErr
		}
		// The value of Retry-After field can be either an HTTP-date or a number of
		// seconds to delay after the response is received. See https://datatracker.ietf.org/doc/html/rfc7231#section-7.1.3
		//
		// Tinybird Events API returns the delay-seconds in the Retry-After header.
		// https://www.tinybird.co/docs/forward/get-data-in/events-api#rate-limit-headers
		if seconds, err := strconv.Atoi(values[0]); err == nil {
			return exporterhelper.NewThrottleRetry(formattedErr, time.Duration(seconds)*time.Second)
		}
	}

	return formattedErr
}

// Determine if the status code is retryable according to Tinybird Events API.
// See https://www.tinybird.co/docs/api-reference/events-api#return-http-status-codes
func isRetryableStatusCode(code int) bool {
	switch code {
	case http.StatusTooManyRequests:
		return true
	case http.StatusInternalServerError:
		return true
	case http.StatusBadGateway:
		return true
	case http.StatusServiceUnavailable:
		return true
	case http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}
