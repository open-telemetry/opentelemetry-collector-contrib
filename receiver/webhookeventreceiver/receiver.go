// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package webhookeventreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/webhookeventreceiver"

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/julienschmidt/httprouter"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/webhookeventreceiver/internal/metadata"
)

var (
	errNilLogsConsumer          = errors.New("missing a logs consumer")
	errInvalidRequestMethod     = errors.New("invalid method. Valid method is POST")
	errInvalidEncodingType      = errors.New("invalid encoding type")
	errEmptyResponseBody        = errors.New("request body content length is zero")
	errMissingRequiredHeader    = errors.New("request was missing required header or incorrect header value")
	errMissingSignatureHeader   = errors.New("missing HMAC signature header")
	errInvalidSignaturePrefix   = errors.New("HMAC signature header has invalid prefix")
	errInvalidSignatureEncoding = errors.New("HMAC signature hex encoding is invalid")
	errSignatureMismatch        = errors.New("HMAC signature does not match payload")
)

const healthyResponse = `{"text": "Webhookevent receiver is healthy"}`

type eventReceiver struct {
	settings            receiver.Settings
	cfg                 *Config
	logConsumer         consumer.Logs
	server              *http.Server
	shutdownWG          sync.WaitGroup
	obsrecv             *receiverhelper.ObsReport
	gzipPool            *sync.Pool
	includeHeadersRegex *regexp.Regexp
	maxRequestBodySize  int // Computed max token size for scanner (minimum 64KB)
}

func newLogsReceiver(params receiver.Settings, cfg Config, consumer consumer.Logs) (receiver.Logs, error) {
	if consumer == nil {
		return nil, errNilLogsConsumer
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	var includeHeaderRegex *regexp.Regexp
	if cfg.HeaderAttributeRegex != "" {
		var err error
		includeHeaderRegex, err = regexp.Compile(cfg.HeaderAttributeRegex)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errHeaderAttributeRegexCompile, err)
		}
	}

	transport := "http"
	if cfg.ServerConfig.TLS.HasValue() {
		transport = "https"
	}

	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             params.ID,
		Transport:              transport,
		ReceiverCreateSettings: params,
	})
	if err != nil {
		return nil, err
	}

	// create eventReceiver instance
	er := &eventReceiver{
		settings:            params,
		cfg:                 &cfg,
		logConsumer:         consumer,
		obsrecv:             obsrecv,
		gzipPool:            &sync.Pool{New: func() any { return new(gzip.Reader) }},
		includeHeadersRegex: includeHeaderRegex,
		maxRequestBodySize:  int(cfg.ServerConfig.MaxRequestBodySize),
	}

	return er, nil
}

// Start function manages receiver startup tasks. part of the receiver.Logs interface.
func (er *eventReceiver) Start(ctx context.Context, host component.Host) error {
	// noop if not nil. if start has not been called before these values should be nil.
	if er.server != nil && er.server.Handler != nil {
		return nil
	}

	// create listener from config
	ln, err := er.cfg.ServerConfig.ToListener(ctx)
	if err != nil {
		return err
	}

	// set up router.
	router := httprouter.New()

	router.POST(er.cfg.Path, er.handleReq)
	router.GET(er.cfg.HealthPath, er.handleHealthCheck)

	// webhook server standup and configuration
	er.server, err = er.cfg.ServerConfig.ToServer(ctx, host.GetExtensions(), er.settings.TelemetrySettings, router)
	if err != nil {
		return err
	}

	readTimeout, err := time.ParseDuration(er.cfg.ReadTimeout)
	if err != nil {
		return err
	}

	writeTimeout, err := time.ParseDuration(er.cfg.WriteTimeout)
	if err != nil {
		return err
	}

	// set timeouts
	er.server.ReadHeaderTimeout = readTimeout
	er.server.WriteTimeout = writeTimeout

	// shutdown
	er.shutdownWG.Go(func() {
		if errHTTP := er.server.Serve(ln); !errors.Is(errHTTP, http.ErrServerClosed) && errHTTP != nil {
			componentstatus.ReportStatus(host, componentstatus.NewFatalErrorEvent(errHTTP))
		}
	})

	return nil
}

// Shutdown function manages receiver shutdown tasks. part of the receiver.Logs interface.
func (er *eventReceiver) Shutdown(context.Context) error {
	// server must exist to be closed.
	if er.server == nil {
		return nil
	}

	err := er.server.Close()
	er.shutdownWG.Wait()
	return err
}

// handleReq handles incoming request from webhook. On success returns a 200 response code to the webhook
func (er *eventReceiver) handleReq(w http.ResponseWriter, r *http.Request, _ httprouter.Params) {
	ctx := r.Context()
	ctx = er.obsrecv.StartLogsOp(ctx)

	if r.Method != http.MethodPost {
		er.failBadReq(ctx, w, http.StatusBadRequest, errInvalidRequestMethod)
		er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, errInvalidRequestMethod)
		return
	}

	if er.cfg.RequiredHeader.Key != "" {
		requiredHeaderValue := r.Header.Get(er.cfg.RequiredHeader.Key)
		if !er.cfg.RequiredHeader.Value.Equal(requiredHeaderValue) {
			er.failBadReq(ctx, w, http.StatusUnauthorized, errMissingRequiredHeader)
			er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, errMissingRequiredHeader)
			return
		}
	}

	encoding := r.Header.Get("Content-Encoding")
	// only support gzip if encoding header is set.
	if encoding != "" && encoding != "gzip" {
		er.failBadReq(ctx, w, http.StatusUnsupportedMediaType, errInvalidEncodingType)
		er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, errInvalidEncodingType)
		return
	}

	if r.ContentLength == 0 {
		er.failBadReq(ctx, w, http.StatusBadRequest, errEmptyResponseBody)
		er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, errEmptyResponseBody)
		return
	}

	// If HMAC signature verification is configured, read the raw body for verification
	// before any decompression, since webhook providers sign the raw payload.
	if er.cfg.HMACSignature.Secret != "" {
		limitedBody := io.LimitReader(r.Body, int64(er.maxRequestBodySize)+1)
		rawBody, readErr := io.ReadAll(limitedBody)
		er.closeRequestBody(r.Body)
		if readErr != nil {
			er.failBadReq(ctx, w, http.StatusBadRequest, readErr)
			er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, readErr)
			return
		}

		if len(rawBody) > er.maxRequestBodySize {
			tooLargeErr := fmt.Errorf("%w: limit is %d bytes", errRequestBodyTooLarge, er.maxRequestBodySize)
			er.failBadReq(ctx, w, http.StatusBadRequest, tooLargeErr)
			er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, tooLargeErr)
			return
		}

		if verifyErr := er.verifyHMACSignature(rawBody, r.Header.Get(er.cfg.HMACSignature.Header)); verifyErr != nil {
			er.failBadReq(ctx, w, http.StatusUnauthorized, verifyErr)
			er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, verifyErr)
			return
		}

		// Replace the body with a reader over the raw bytes for subsequent processing
		r.Body = io.NopCloser(bytes.NewReader(rawBody))
	}

	bodyReader := r.Body
	// gzip encoded case
	if encoding == "gzip" || encoding == "x-gzip" {
		reader := er.gzipPool.Get().(*gzip.Reader)
		err := reader.Reset(bodyReader)
		if err != nil {
			er.failBadReq(ctx, w, http.StatusBadRequest, err)
			er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, err)
			if _, drainErr := io.Copy(io.Discard, r.Body); drainErr != nil {
				er.settings.Logger.Debug("Failed to drain webhook request body", zap.Error(drainErr))
			}
			er.closeRequestBody(r.Body)
			return
		}
		bodyReader = reader
		defer er.gzipPool.Put(reader)
	}

	// send body into a scanner and then convert the request body into a log
	sc := bufio.NewScanner(bodyReader)
	ld, numLogs, err := er.reqToLog(sc, r.Header, r.URL.Query())

	er.closeRequestBody(bodyReader)

	if err != nil {
		er.failBadReq(ctx, w, http.StatusBadRequest, err)
		er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), numLogs, err)
		return
	}

	consumerErr := er.logConsumer.ConsumeLogs(ctx, ld)
	if consumerErr != nil {
		er.failBadReq(ctx, w, http.StatusInternalServerError, consumerErr)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), numLogs, consumerErr)
}

func (er *eventReceiver) closeRequestBody(body io.Closer) {
	if err := body.Close(); err != nil {
		er.settings.Logger.Debug("Failed to close webhook request body", zap.Error(err))
	}
}

// Simple healthcheck endpoint.
func (er *eventReceiver) handleHealthCheck(w http.ResponseWriter, _ *http.Request, _ httprouter.Params) {
	w.Header().Add("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	if _, err := w.Write([]byte(healthyResponse)); err != nil {
		er.settings.Logger.Debug("Failed to write health check response", zap.Error(err))
	}
}

// verifyHMACSignature verifies the HMAC-SHA256 hex digest signature of the request body.
// The signature header value is expected to be in the format "<prefix><hex-digest>",
// e.g. "sha256=abc123..." (GitHub) or "v1=abc123..." (Fingerprint).
func (er *eventReceiver) verifyHMACSignature(payload []byte, signatureHeader string) error {
	if signatureHeader == "" {
		return errMissingSignatureHeader
	}

	prefix := er.cfg.HMACSignature.Prefix
	if !strings.HasPrefix(signatureHeader, prefix) {
		return fmt.Errorf("%w: expected prefix %q", errInvalidSignaturePrefix, prefix)
	}

	hexDigest := strings.TrimPrefix(signatureHeader, prefix)
	sigBytes, err := hex.DecodeString(hexDigest)
	if err != nil {
		return fmt.Errorf("%w: %w", errInvalidSignatureEncoding, err)
	}

	mac := hmac.New(sha256.New, []byte(er.cfg.HMACSignature.Secret))
	mac.Write(payload)
	expectedMAC := mac.Sum(nil)

	if !hmac.Equal(sigBytes, expectedMAC) {
		return errSignatureMismatch
	}

	return nil
}

// write response on a failed/bad request. Generates a small json body based on the thrown by
// the handle func and the appropriate http status code. many webhooks will either log these responses or
// notify webhook users should a none 2xx code be detected.
func (er *eventReceiver) failBadReq(_ context.Context,
	w http.ResponseWriter,
	httpStatusCode int,
	err error,
) {
	jsonResp, err := json.Marshal(err.Error())
	if err != nil {
		er.settings.Logger.Warn("failed to marshall error to json")
	}

	// write response to webhook
	w.WriteHeader(httpStatusCode)
	if len(jsonResp) > 0 {
		w.Header().Add("Content-Type", "application/json")
		_, err = w.Write(jsonResp)
		if err != nil {
			er.settings.Logger.Warn("failed to write json response", zap.Error(err))
		}
	}

	// log bad webhook request if debug is enabled
	if er.settings.Logger.Core().Enabled(zap.DebugLevel) {
		msg := string(jsonResp)
		er.settings.Logger.Debug(msg, zap.Int("http_status_code", httpStatusCode), zap.Error(err))
	}
}
