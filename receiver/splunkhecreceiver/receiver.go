// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package splunkhecreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/splunkhecreceiver"

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/google/uuid"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/ackextension"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/splunk"
	translator "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/splunk"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/splunkhecreceiver/internal/metadata"
)

// Splunk HEC response bodies; "code" is a Splunk HEC status code.
// https://docs.splunk.com/Documentation/Splunk/latest/Data/TroubleshootHTTPEventCollector
const (
	ackResponse                       = `{"acks": %s}`
	responseOK                        = `{"text": "Success", "code": 0}`
	responseOKWithAckID               = `{"text": "Success", "code": 0, "ackId": %d}`
	responseHecHealthy                = `{"text": "HEC is healthy", "code": 17}`
	responseInvalidMethodPostOnly     = `{"text":"Only \"POST\" method is supported","code":6}`
	responseInvalidEncoding           = `{"text":"\"Content-Encoding\" must be \"gzip\" or empty","code":6}`
	responseInvalidDataFormat         = `{"text":"Invalid data format","code":6}`
	responseErrEventRequired          = `{"text":"Event field is required","code":12}`
	responseErrEventBlank             = `{"text":"Event field cannot be blank","code":13}`
	responseErrGzipReader             = `{"text":"Error on gzip body","code":6}`
	responseErrRawLineTooLarge        = `{"text":"Raw line is too large","code":6}`
	responseErrUnmarshalBody          = `{"text":"Failed to unmarshal message body","code":6}`
	responseErrInternalServerError    = `{"text":"Internal server error","code":8}`
	responseErrUnsupportedMetricEvent = `{"text":"Unsupported metric event","code":6}`
	responseErrUnsupportedLogEvent    = `{"text":"Unsupported log event","code":6}`
	responseErrHandlingIndexedFields  = `{"text":"Error in handling indexed fields","code":15,"invalid-event-number":%d}`
	responseErrDataChannelMissing     = `{"text": "Data channel is missing","code":10}`
	responseErrInvalidDataChannel     = `{"text": "Invalid data channel", "code": 11}`
	responseErrMissingAuth            = `{"text":"Token is required","code":2}`
	responseErrInvalidAuth            = `{"text":"Invalid authorization","code":3}`
	responseErrRejectedAuth           = `{"text":"Invalid token","code":4}`
	responseNoData                    = `{"text":"No data","code":5}`
	// Centralizing some HTTP and related string constants.
	gzipEncoding              = "gzip"
	httpContentEncodingHeader = "Content-Encoding"
	httpContentTypeHeader     = "Content-Type"
	httpJSONTypeHeader        = "application/json"
)

var (
	errEmptyEndpoint    = errors.New("empty endpoint")
	errInvalidMethod    = errors.New("invalid http method")
	errInvalidEncoding  = errors.New("invalid encoding")
	errExtensionMissing = errors.New("ack extension not found")

	okRespBody                    = []byte(responseOK)
	eventRequiredRespBody         = []byte(responseErrEventRequired)
	eventBlankRespBody            = []byte(responseErrEventBlank)
	requiredDataChannelHeader     = []byte(responseErrDataChannelMissing)
	invalidEncodingRespBody       = []byte(responseInvalidEncoding)
	invalidFormatRespBody         = []byte(responseInvalidDataFormat)
	invalidMethodRespBodyPostOnly = []byte(responseInvalidMethodPostOnly)
	errGzipReaderRespBody         = []byte(responseErrGzipReader)
	errRawLineTooLargeRespBody    = []byte(responseErrRawLineTooLarge)
	errUnmarshalBodyRespBody      = []byte(responseErrUnmarshalBody)
	errInternalServerError        = []byte(responseErrInternalServerError)
	errUnsupportedMetricEvent     = []byte(responseErrUnsupportedMetricEvent)
	errUnsupportedLogEvent        = []byte(responseErrUnsupportedLogEvent)
	errMissingAuthRespBody        = []byte(responseErrMissingAuth)
	errInvalidAuthRespBody        = []byte(responseErrInvalidAuth)
	errRejectedAuthRespBody       = []byte(responseErrRejectedAuth)
	noDataRespBody                = []byte(responseNoData)
)

// splunkReceiver implements the receiver.Metrics for Splunk HEC metric protocol.
type splunkReceiver struct {
	settings        receiver.Settings
	config          *Config
	logsConsumer    consumer.Logs
	metricsConsumer consumer.Metrics
	server          *http.Server
	shutdownWG      sync.WaitGroup
	obsrecv         *receiverhelper.ObsReport
	gzipReaderPool  *sync.Pool
	ackExt          ackextension.AckExtension
}

var (
	_ receiver.Metrics = (*splunkReceiver)(nil)
	_ receiver.Logs    = (*splunkReceiver)(nil)
)

// newReceiver creates the Splunk HEC receiver with the given configuration.
func newReceiver(settings receiver.Settings, config Config) (*splunkReceiver, error) {
	if config.ServerConfig.NetAddr.Endpoint == "" {
		return nil, errEmptyEndpoint
	}

	transport := "http"
	if config.ServerConfig.TLS.HasValue() {
		transport = "https"
	}

	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             settings.ID,
		Transport:              transport,
		ReceiverCreateSettings: settings,
	})
	if err != nil {
		return nil, err
	}
	r := &splunkReceiver{
		settings:       settings,
		config:         &config,
		obsrecv:        obsrecv,
		gzipReaderPool: &sync.Pool{New: func() any { return new(gzip.Reader) }},
	}

	return r, nil
}

// Start tells the receiver to start its processing.
// By convention the consumer of the received data is set when the receiver
// instance is created.
func (r *splunkReceiver) Start(ctx context.Context, host component.Host) error {
	// server.Handler will be nil on initial call, otherwise noop.
	if r.server != nil && r.server.Handler != nil {
		return nil
	}

	mx := http.NewServeMux()
	// set up the ack API handler if the ack extension is present
	if r.config.Ack.Extension != nil {
		ext, found := host.GetExtensions()[*r.config.Ack.Extension]
		if !found {
			return fmt.Errorf("specified ack extension with id %q could not be found", *r.config.Ack.Extension)
		}
		r.ackExt = ext.(ackextension.AckExtension)
		mx.HandleFunc(r.config.Ack.Path, r.handleAck)
	}

	mx.HandleFunc(r.config.HealthPath, r.handleHealthReq)
	mx.HandleFunc(http.MethodGet+" "+r.config.HealthPath+"/1.0", r.handleHealthReq)
	if r.logsConsumer != nil {
		mx.HandleFunc(r.config.RawPath, r.handleRawReq)
	}
	mx.HandleFunc("/", r.handleReq)
	// set up the listener
	ln, err := r.config.ServerConfig.ToListener(ctx)
	if err != nil {
		return fmt.Errorf("failed to bind to address %s: %w", r.config.ServerConfig.NetAddr.Endpoint, err)
	}

	r.server, err = r.config.ServerConfig.ToServer(
		ctx,
		host.GetExtensions(),
		r.settings.TelemetrySettings,
		mx,
		confighttp.WithErrorHandler(r.handleServerError),
	)
	if err != nil {
		return err
	}

	r.shutdownWG.Go(func() {
		if errHTTP := r.server.Serve(ln); !errors.Is(errHTTP, http.ErrServerClosed) && errHTTP != nil {
			componentstatus.ReportStatus(host, componentstatus.NewFatalErrorEvent(errHTTP))
		}
	})

	return err
}

// Shutdown tells the receiver that should stop reception,
// giving it a chance to perform any necessary clean-up.
func (r *splunkReceiver) Shutdown(context.Context) error {
	if r.server == nil {
		return nil
	}
	err := r.server.Close()
	r.shutdownWG.Wait()
	return err
}

func (r *splunkReceiver) processSuccessResponseWithAck(resp http.ResponseWriter, channelID string) error {
	if r.ackExt == nil {
		panic("writing response with ack when ack extension is not configured")
	}

	ackID := r.ackExt.ProcessEvent(channelID)
	r.ackExt.Ack(channelID, ackID)
	return r.processSuccessResponse(resp, fmt.Appendf(nil, responseOKWithAckID, ackID))
}

func (*splunkReceiver) processSuccessResponse(resp http.ResponseWriter, bodyContent []byte) error {
	resp.Header().Set(httpContentTypeHeader, httpJSONTypeHeader)
	resp.WriteHeader(http.StatusOK)
	_, err := resp.Write(bodyContent)
	return err
}

func (r *splunkReceiver) handleAck(resp http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		r.failRequest(resp, http.StatusBadRequest, invalidMethodRespBodyPostOnly, errInvalidMethod)
		return
	}

	// shouldn't run into this case since we only enable this handler IF ackExt exists. But we have this check just in case
	if r.ackExt == nil {
		r.failRequest(resp, http.StatusInternalServerError, errInternalServerError, errExtensionMissing)
		return
	}

	var channelID string
	var extracted bool
	channelID, extracted = r.extractChannel(req)
	if !extracted {
		r.failRequest(resp, http.StatusBadRequest, requiredDataChannelHeader, nil)
		return
	}
	if channelErr := r.validateChannelHeader(channelID); channelErr != nil {
		r.failRequest(resp, http.StatusBadRequest, []byte(channelErr.Error()), channelErr)
		return
	}

	dec := json.NewDecoder(req.Body)
	var ackRequest splunk.AckRequest

	err := dec.Decode(&ackRequest)
	if err != nil {
		r.failRequest(resp, http.StatusBadRequest, invalidFormatRespBody, err)
		return
	}

	if len(ackRequest.Acks) == 0 {
		r.failRequest(resp, http.StatusBadRequest, invalidFormatRespBody, errors.New("request body must include at least one ackID to be queried"))
		return
	}

	queriedAcks := r.ackExt.QueryAcks(channelID, ackRequest.Acks)
	ackString, _ := json.Marshal(queriedAcks)
	if err := r.processSuccessResponse(resp, fmt.Appendf(nil, ackResponse, ackString)); err != nil {
		r.failRequest(resp, http.StatusInternalServerError, errInternalServerError, err)
	}
}

func (r *splunkReceiver) handleRawReq(resp http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	ctx = r.obsrecv.StartLogsOp(ctx)

	if req.Method != http.MethodPost {
		r.failRequest(resp, http.StatusBadRequest, invalidMethodRespBodyPostOnly, errInvalidMethod)
		return
	}

	encoding := req.Header.Get(httpContentEncodingHeader)
	if encoding != "" && encoding != gzipEncoding {
		r.failRequest(resp, http.StatusUnsupportedMediaType, invalidEncodingRespBody, errInvalidEncoding)
		return
	}

	var channelID string
	var extracted bool
	if channelID, extracted = r.extractChannel(req); extracted {
		if channelErr := r.validateChannelHeader(channelID); channelErr != nil {
			r.failRequest(resp, http.StatusBadRequest, []byte(channelErr.Error()), channelErr)
			return
		}
	}

	if req.ContentLength == 0 {
		r.obsrecv.EndLogsOp(ctx, metadata.Type.String(), 0, nil)
		r.failRequest(resp, http.StatusBadRequest, noDataRespBody, nil)
		return
	}

	bodyReader := req.Body
	if encoding == gzipEncoding {
		reader := r.gzipReaderPool.Get().(*gzip.Reader)
		err := reader.Reset(bodyReader)
		if err != nil {
			r.failRequest(resp, http.StatusBadRequest, errGzipReaderRespBody, err)
			_, _ = io.ReadAll(req.Body)
			_ = req.Body.Close()
			return
		}
		bodyReader = reader
		defer r.gzipReaderPool.Put(reader)
	}

	resourceCustomizer := r.createResourceCustomizer(req)
	query := req.URL.Query()
	var timestamp pcommon.Timestamp
	if query.Has(queryTime) {
		t, err := strconv.ParseInt(query.Get(queryTime), 10, 64)
		if t < 0 {
			err = errors.New("time cannot be less than 0")
		}
		if err != nil {
			r.failRequest(resp, http.StatusBadRequest, invalidFormatRespBody, err)
			return
		}
		timestamp = pcommon.NewTimestampFromTime(time.Unix(t, 0))
	}

	ld, slLen, err := splunkHecRawToLogData(r.progressReader(resp, bodyReader), query, resourceCustomizer, r.config, timestamp)
	if errors.Is(err, boundedio.ErrTooLarge) {
		// A retry of the same line can never succeed, so don't return a retryable 5xx.
		r.failRequest(resp, http.StatusRequestEntityTooLarge, errRawLineTooLargeRespBody, err)
		return
	}
	if err != nil {
		r.failRequest(resp, http.StatusInternalServerError, errInternalServerError, err)
		return
	}
	r.extendWriteDeadline(resp)
	consumerErr := r.logsConsumer.ConsumeLogs(ctx, ld)

	_ = bodyReader.Close()

	if consumerErr != nil {
		r.failRequest(resp, http.StatusInternalServerError, errInternalServerError, consumerErr)
	} else {
		var ackErr error
		if channelID != "" && r.ackExt != nil {
			ackErr = r.processSuccessResponseWithAck(resp, channelID)
		} else {
			ackErr = r.processSuccessResponse(resp, okRespBody)
		}
		if ackErr != nil {
			r.failRequest(resp, http.StatusInternalServerError, errInternalServerError, err)
		} else {
			r.obsrecv.EndLogsOp(ctx, metadata.Type.String(), slLen, nil)
		}
	}
}

func (*splunkReceiver) extractChannel(req *http.Request) (string, bool) {
	// check header
	for k, v := range req.Header {
		if strings.EqualFold(k, splunk.HTTPSplunkChannelHeader) {
			return strings.ToUpper(v[0]), true
		}
	}
	// check query param
	for k, v := range req.URL.Query() {
		if strings.EqualFold(k, "channel") {
			return strings.ToUpper(v[0]), true
		}
	}

	return "", false
}

func (*splunkReceiver) validateChannelHeader(channelID string) error {
	if channelID == "" {
		return errors.New(responseErrDataChannelMissing)
	}

	// channel id must be a valid uuid
	// https://docs.splunk.com/Documentation/Splunk/9.2.1/Data/AboutHECIDXAck#:~:text=close%20the%20file.-,About%20channels%20and%20sending%20data,-Sending%20events%20to
	_, err := uuid.Parse(channelID)
	if err != nil {
		return errors.New(responseErrInvalidDataChannel)
	}

	return nil
}

// setWriteDeadline pushes the write deadline out by timeout. Failure means the
// ResponseController could not Unwrap to a deadline-capable connection (a middleware
// drops Unwrap); logged at debug rather than swallowed so the broken chain stays diagnosable.
func setWriteDeadline(logger *zap.Logger, rc *http.ResponseController, timeout time.Duration) {
	if err := rc.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		logger.Debug("failed to extend write deadline; a slow or large request may be reset at WriteTimeout despite progress", zap.Error(err))
	}
}

// progressDeadlineReader resets the write deadline on every read so an actively
// transferring body is not cut off by the server's WriteTimeout, which HTTP/2 arms
// once at handler start and never extends. Effectively a body-read idle timeout.
type progressDeadlineReader struct {
	reader  io.Reader
	rc      *http.ResponseController
	logger  *zap.Logger
	timeout time.Duration
}

func (p *progressDeadlineReader) Read(b []byte) (int, error) {
	setWriteDeadline(p.logger, p.rc, p.timeout)
	return p.reader.Read(b)
}

// progressReader wraps body so the write deadline is extended as it is read. Returns
// body unchanged when WriteTimeout is 0. Primes the deadline once so the read starts
// with a full window.
func (r *splunkReceiver) progressReader(resp http.ResponseWriter, body io.Reader) io.Reader {
	timeout := r.config.ServerConfig.WriteTimeout
	if timeout <= 0 {
		return body
	}
	rc := http.NewResponseController(resp)
	setWriteDeadline(r.settings.Logger, rc, timeout)
	return &progressDeadlineReader{reader: body, rc: rc, logger: r.settings.Logger, timeout: timeout}
}

// extendWriteDeadline resets the write deadline to a full window once before handing
// data to the pipeline, so consume starts fresh rather than with whatever the body read
// left. Not extended during consume, so a consumer blocking past WriteTimeout is still reset.
func (r *splunkReceiver) extendWriteDeadline(resp http.ResponseWriter) {
	if timeout := r.config.ServerConfig.WriteTimeout; timeout > 0 {
		setWriteDeadline(r.settings.Logger, http.NewResponseController(resp), timeout)
	}
}

func (r *splunkReceiver) handleReq(resp http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	if req.Method != http.MethodPost {
		r.failRequest(resp, http.StatusBadRequest, invalidMethodRespBodyPostOnly, errInvalidMethod)
		return
	}

	encoding := req.Header.Get(httpContentEncodingHeader)
	if encoding != "" && encoding != gzipEncoding {
		r.failRequest(resp, http.StatusUnsupportedMediaType, invalidEncodingRespBody, errInvalidEncoding)
		return
	}

	channelID, extracted := r.extractChannel(req)
	if extracted {
		if channelErr := r.validateChannelHeader(channelID); channelErr != nil {
			r.failRequest(resp, http.StatusBadRequest, []byte(channelErr.Error()), channelErr)
			return
		}
	}

	bodyReader := req.Body
	if encoding == gzipEncoding {
		reader := r.gzipReaderPool.Get().(*gzip.Reader)
		err := reader.Reset(bodyReader)
		if err != nil {
			r.failRequest(resp, http.StatusBadRequest, errGzipReaderRespBody, err)
			return
		}
		bodyReader = reader
		defer r.gzipReaderPool.Put(reader)
	}

	if req.ContentLength == 0 {
		r.failRequest(resp, http.StatusBadRequest, noDataRespBody, nil)
		return
	}

	dec := json.NewDecoder(r.progressReader(resp, bodyReader))

	var unfiltered []*translator.Event
	var firstEvent any
	firstErr := dec.Decode(&firstEvent)

	if firstErr != nil {
		r.failRequest(resp, http.StatusBadRequest, invalidFormatRespBody, firstErr)
		return
	}

	switch v := firstEvent.(type) {
	case []any:
		// Array of events
		eventBytes, _ := json.Marshal(v)
		var events []translator.Event
		if err := json.Unmarshal(eventBytes, &events); err != nil {
			r.failRequest(resp, http.StatusBadRequest, invalidFormatRespBody, err)
			return
		}

		if len(events) == 0 {
			r.failRequest(resp, http.StatusBadRequest, noDataRespBody, nil)
			return
		}

		// If event is JSON array, there should be no more tokens after the first one
		if dec.More() {
			r.failRequest(resp, http.StatusBadRequest, invalidFormatRespBody, nil)
			return
		}

		for _, item := range events {
			unfiltered = append(unfiltered, &item)
		}
	default:
		// Single event
		eventBytes, _ := json.Marshal(v)
		var event translator.Event
		if err := json.Unmarshal(eventBytes, &event); err != nil {
			r.failRequest(resp, http.StatusBadRequest, invalidFormatRespBody, err)
			return
		}
		unfiltered = append(unfiltered, &event)
	}

	var events []*translator.Event
	var metricEvents []*translator.Event

	for len(unfiltered) > 0 {
		msg := unfiltered[0]

		for _, v := range msg.Fields {
			if !isFlatJSONField(v) {
				r.failRequest(resp, http.StatusBadRequest, fmt.Appendf(nil, responseErrHandlingIndexedFields, len(events)+len(metricEvents)), nil)
				return
			}
		}

		if msg.IsMetric() {
			if r.metricsConsumer == nil {
				r.failRequest(resp, http.StatusBadRequest, errUnsupportedMetricEvent, nil)
				return
			}
			metricEvents = append(metricEvents, msg)
		} else {
			if msg.Event == nil {
				r.failRequest(resp, http.StatusBadRequest, eventRequiredRespBody, nil)
				return
			}

			if msg.Event == "" {
				r.failRequest(resp, http.StatusBadRequest, eventBlankRespBody, nil)
				return
			}

			if r.logsConsumer == nil {
				r.failRequest(resp, http.StatusBadRequest, errUnsupportedLogEvent, nil)
				return
			}
			events = append(events, msg)
		}

		if dec.More() {
			var msg translator.Event
			err := dec.Decode(&msg)
			if err != nil {
				r.failRequest(resp, http.StatusBadRequest, invalidFormatRespBody, err)
				return
			}
			unfiltered = append(unfiltered, &msg)
		}

		unfiltered = unfiltered[1:]
	}
	resourceCustomizer := r.createResourceCustomizer(req)
	if r.logsConsumer != nil && len(events) > 0 {
		ld, err := splunkHecToLogData(r.settings.Logger, events, resourceCustomizer, r.config)
		if err != nil {
			r.failRequest(resp, http.StatusBadRequest, errUnmarshalBodyRespBody, err)
			return
		}
		r.extendWriteDeadline(resp)
		ctx = r.obsrecv.StartLogsOp(ctx)
		decodeErr := r.logsConsumer.ConsumeLogs(ctx, ld)
		r.obsrecv.EndLogsOp(ctx, metadata.Type.String(), len(events), nil)
		if decodeErr != nil {
			r.failRequest(resp, http.StatusInternalServerError, errInternalServerError, decodeErr)
			return
		}
	}
	if r.metricsConsumer != nil && len(metricEvents) > 0 {
		md, _ := splunkHecToMetricsData(r.settings.Logger, metricEvents, resourceCustomizer, r.config)
		r.extendWriteDeadline(resp)
		ctx = r.obsrecv.StartMetricsOp(ctx)
		decodeErr := r.metricsConsumer.ConsumeMetrics(ctx, md)
		r.obsrecv.EndMetricsOp(ctx, metadata.Type.String(), len(metricEvents), nil)
		if decodeErr != nil {
			r.failRequest(resp, http.StatusInternalServerError, errInternalServerError, decodeErr)
			return
		}
	}

	var ackErr error
	if channelID != "" && r.ackExt != nil {
		ackErr = r.processSuccessResponseWithAck(resp, channelID)
	} else {
		ackErr = r.processSuccessResponse(resp, okRespBody)
	}
	if ackErr != nil {
		r.failRequest(resp, http.StatusInternalServerError, errInternalServerError, ackErr)
	}
}

func (r *splunkReceiver) createResourceCustomizer(req *http.Request) func(resource pcommon.Resource) {
	if r.config.AccessTokenPassthroughConfig.AccessTokenPassthrough {
		accessToken := req.Header.Get("Authorization")
		if strings.HasPrefix(accessToken, splunk.HECTokenHeader+" ") {
			accessTokenValue := accessToken[len(splunk.HECTokenHeader)+1:]
			return func(resource pcommon.Resource) {
				resource.Attributes().PutStr(splunk.HecTokenLabel, accessTokenValue)
			}
		}
	}
	return nil
}

// handleServerError answers requests that confighttp rejects before they reach a handler.
// A failed authentication gets the response Splunk gives for the same Authorization header.
func (r *splunkReceiver) handleServerError(resp http.ResponseWriter, req *http.Request, errorMsg string, statusCode int) {
	if statusCode != http.StatusUnauthorized {
		// Decompression errors come here too. Keep confighttp's default response for them.
		http.Error(resp, errorMsg, statusCode)
		return
	}

	err := errors.New(errorMsg)
	authorization := req.Header.Get("Authorization")
	token, isSplunkScheme := strings.CutPrefix(authorization, splunk.HECTokenHeader+" ")
	switch {
	case authorization == "":
		r.failRequest(resp, http.StatusUnauthorized, errMissingAuthRespBody, err)
	case !isSplunkScheme || strings.TrimSpace(token) == "":
		r.failRequest(resp, http.StatusUnauthorized, errInvalidAuthRespBody, err)
	default:
		r.failRequest(resp, http.StatusForbidden, errRejectedAuthRespBody, err)
	}
}

func (r *splunkReceiver) failRequest(
	resp http.ResponseWriter,
	httpStatusCode int,
	jsonResponse []byte,
	err error,
) {
	if len(jsonResponse) > 0 {
		// Content-Type must be set before WriteHeader; headers added afterward are ignored.
		resp.Header().Add("Content-Type", "application/json")
	}
	resp.WriteHeader(httpStatusCode)
	if len(jsonResponse) > 0 {
		_, writeErr := resp.Write(jsonResponse)
		if writeErr != nil {
			r.settings.Logger.Warn("Error writing HTTP response message", zap.Error(writeErr))
		}
	}

	if r.settings.Logger.Core().Enabled(zap.DebugLevel) {
		msg := string(jsonResponse)
		r.settings.Logger.Debug(
			"Splunk HEC receiver request failed",
			zap.Int("http_status_code", httpStatusCode),
			zap.String("msg", msg),
			zap.Error(err), // It handles nil error
		)
	}
}

func (*splunkReceiver) handleHealthReq(writer http.ResponseWriter, _ *http.Request) {
	writer.Header().Add("Content-Type", "application/json")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write([]byte(responseHecHealthy))
}

func isFlatJSONField(field any) bool {
	switch value := field.(type) {
	case map[string]any:
		return false
	case []any:
		for _, v := range value {
			switch v.(type) {
			case map[string]any, []any:
				return false
			}
		}
	}
	return true
}
