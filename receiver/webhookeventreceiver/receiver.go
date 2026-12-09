// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package webhookeventreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/webhookeventreceiver"

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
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
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression"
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
	gzipLeaser          xcompression.ReadLeaser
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
		// Valdiate() call above has already ensured this will compile
		includeHeaderRegex, _ = regexp.Compile(cfg.HeaderAttributeRegex)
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

	gzipLeaser, err := xcompression.NewReaderFactory().NewReadLeaser(configcompression.TypeGzip, configcompression.CompressionParams{})
	if err != nil {
		return nil, err
	}

	// create eventReceiver instance
	er := &eventReceiver{
		settings:            params,
		cfg:                 &cfg,
		logConsumer:         consumer,
		obsrecv:             obsrecv,
		gzipLeaser:          gzipLeaser,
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
		if subtle.ConstantTimeCompare([]byte(requiredHeaderValue), []byte(er.cfg.RequiredHeader.Value)) != 1 {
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
		_ = r.Body.Close()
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

	defer r.Body.Close()
	var ld plog.Logs
	var numLogs int
	var err error
	var resetFailed bool
	if encoding == "gzip" || encoding == "x-gzip" {
		err = er.gzipLeaser.LeaseReader(func(reader xcompression.ResettableReader) error {
			if resetErr := reader.Reset(r.Body); resetErr != nil {
				resetFailed = true
				return resetErr
			}
			defer reader.Close()
			var decodeErr error
			ld, numLogs, decodeErr = er.reqToLog(bufio.NewScanner(reader), r.Header, r.URL.Query())
			return decodeErr
		})
	} else {
		ld, numLogs, err = er.reqToLog(bufio.NewScanner(r.Body), r.Header, r.URL.Query())
	}

	if err != nil {
		er.failBadReq(ctx, w, http.StatusBadRequest, err)
		er.obsrecv.EndLogsOp(ctx, metadata.Type.String(), numLogs, err)
		if resetFailed {
			_, _ = io.ReadAll(r.Body)
		}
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

// Simple healthcheck endpoint.
func (*eventReceiver) handleHealthCheck(w http.ResponseWriter, _ *http.Request, _ httprouter.Params) {
	w.Header().Add("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	_, _ = w.Write([]byte(healthyResponse))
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
