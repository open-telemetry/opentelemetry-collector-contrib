// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0
package prometheusremotewritereceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusremotewritereceiver"

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gogo/protobuf/proto"
	"github.com/golang/snappy"
	lru "github.com/hashicorp/golang-lru/v2"
	remoteapi "github.com/prometheus/client_golang/exp/api/remote"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"github.com/prometheus/prometheus/schema"
	promremote "github.com/prometheus/prometheus/storage/remote"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	otelattr "go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/exp/metrics/identity"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusremotewritereceiver/internal/metadata"
)

const (
	writePath = "/api/v1/write"
	// defaultMaxRequestBodySize matches confighttp's unexported default (20MiB) so the custom
	// snappy block decoder applies the same bound before confighttp populates ServerConfig.
	defaultMaxRequestBodySize = 20 * 1024 * 1024

	appProtoContentType = "application/x-protobuf"
	writeV2ContentType  = appProtoContentType + ";proto=" + string(remoteapi.WriteV2MessageType)
	// acceptedContentTypes is the RFC 7694 Accept header value advertised on 415 responses
	// for unsupported Content-Type, proto, or mode parameters.
	acceptedContentTypes = writeV2ContentType + ", " +
		writeV2ContentType + ";mode=none, " +
		writeV2ContentType + ";mode=stateless, " +
		writeV2ContentType + ";mode=stateless-st"
)

// snappyFramingHeader is the 10-byte stream identifier chunk at the start of a Snappy framed stream.
// See https://github.com/google/snappy/blob/main/framing_format.txt.
var snappyFramingHeader = []byte{
	0xff, 0x06, 0x00, 0x00,
	0x73, 0x4e, 0x61, 0x50, 0x70, 0x59, // "sNaPpY"
}

// Precomputed attribute sets of the dropped series counter, one per value of the metric_type enum
// declared in metadata.yaml.
var (
	droppedClassicHistogramAttrs = otelmetric.WithAttributeSet(otelattr.NewSet(otelattr.String("metric_type", "classic_histogram")))
	droppedFloatHistogramAttrs   = otelmetric.WithAttributeSet(otelattr.NewSet(otelattr.String("metric_type", "float_histogram")))
	droppedGaugeHistogramAttrs   = otelmetric.WithAttributeSet(otelattr.NewSet(otelattr.String("metric_type", "gauge_histogram")))
	droppedSummaryAttrs          = otelmetric.WithAttributeSet(otelattr.NewSet(otelattr.String("metric_type", "summary")))
)

// droppedSeriesCounts tallies series dropped by design within a single request so each counter
// attribute set is updated with a single Add call per request.
type droppedSeriesCounts struct {
	classicHistogram int64
	floatHistogram   int64
	gaugeHistogram   int64
	summary          int64
}

func newRemoteWriteReceiver(settings receiver.Settings, cfg *Config, nextConsumer consumer.Metrics) (receiver.Metrics, error) {
	telemetryBuilder, err := metadata.NewTelemetryBuilder(settings.TelemetrySettings)
	if err != nil {
		return nil, fmt.Errorf("failed to create telemetry builder: %w", err)
	}
	cache, err := lru.NewWithEvict(cfg.ResourceCacheSize, func(uint64, pmetric.ResourceMetrics) {
		// The cache does not carry a request context, and evictions are counted
		// regardless of which request triggered them.
		telemetryBuilder.ReceiverPrometheusremotewriteResourceCacheEvictions.Add(context.Background(), 1)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create LRU cache: %w", err)
	}
	return &prometheusRemoteWriteReceiver{
		settings:         settings,
		nextConsumer:     nextConsumer,
		config:           cfg,
		rmCache:          cache,
		telemetryBuilder: telemetryBuilder,
		bodyBufferPool: &sync.Pool{
			New: func() any {
				// Pre-allocate 4KiB
				return bytes.NewBuffer(make([]byte, 0, 4*1024))
			},
		},
	}, nil
}

type prometheusRemoteWriteReceiver struct {
	settings     receiver.Settings
	nextConsumer consumer.Metrics

	config *Config
	server *http.Server
	wg     sync.WaitGroup

	rmCache          *lru.Cache[uint64, pmetric.ResourceMetrics]
	obsrecv          *receiverhelper.ObsReport
	telemetryBuilder *metadata.TelemetryBuilder

	bodyBufferPool *sync.Pool
}

// scopeInfo holds instrumentation scope fields extracted from otel_scope_* labels.
type scopeInfo struct {
	Name       string
	Version    string
	SchemaURL  string
	scopeAttrs []attribute // scope attributes with the "otel_scope_" prefix stripped
}

// attribute is a simple key-value pair for scope attributes.
type attribute struct {
	Key   string
	Value string
}

// scopeCacheKey uniquely identifies an instrumentation scope within a request.
type scopeCacheKey struct {
	Scope     identity.Scope
	SchemaURL string
}

// metricIdentity contains all the components that uniquely identify a metric.
// Ref: https://opentelemetry.io/docs/specs/otel/metrics/data-model/#opentelemetry-protocol-data-model
type metricIdentity struct {
	Scope      identity.Scope
	SchemaURL  string // not covered by identity.Scope
	MetricName string
	Unit       string
	Type       writev2.Metadata_MetricType
}

// createMetricIdentity creates a metricIdentity struct from the required components
func createMetricIdentity(res identity.Resource, metricName, unit string, si scopeInfo, metricType writev2.Metadata_MetricType) metricIdentity {
	is := pcommon.NewInstrumentationScope()
	is.SetName(si.Name)
	is.SetVersion(si.Version)
	for _, kv := range si.scopeAttrs {
		is.Attributes().PutStr(kv.Key, kv.Value)
	}
	return metricIdentity{
		Scope:      identity.OfScope(res, is),
		SchemaURL:  si.SchemaURL,
		MetricName: metricName,
		Unit:       unit,
		Type:       metricType,
	}
}

// sep is a byte that is not valid UTF-8, used as a field separator to prevent
// hash collisions between different field boundary combinations (e.g. "ab"+"c" vs "a"+"bc").
var sep = []byte{0xff}

// Hash generates a unique hash for the metric identity using the identity library's hasher
// as a foundation, extended with scope and metric fields.
func (mi metricIdentity) Hash() uint64 {
	h := mi.Scope.Hash()
	h.Write([]byte(mi.SchemaURL))
	h.Write(sep)
	h.Write([]byte(mi.MetricName))
	h.Write(sep)
	h.Write([]byte(mi.Unit))
	h.Write(sep)
	h.Write([]byte(mi.Type.String()))
	return h.Sum64()
}

func (prw *prometheusRemoteWriteReceiver) Start(ctx context.Context, host component.Host) error {
	var err error
	prw.obsrecv, err = receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             prw.settings.ID,
		ReceiverCreateSettings: prw.settings,
		Transport:              "http",
	})
	if err != nil {
		return fmt.Errorf("failed to create obsreport: %w", err)
	}

	prw.server, err = prw.buildHTTPServer(ctx, host.GetExtensions())
	if err != nil {
		return fmt.Errorf("failed to create server definition: %w", err)
	}
	listener, err := prw.config.ServerConfig.ToListener(ctx)
	if err != nil {
		return fmt.Errorf("failed to create prometheus remote-write listener: %w", err)
	}

	prw.wg.Go(func() {
		if err := prw.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			componentstatus.ReportStatus(host, componentstatus.NewFatalErrorEvent(fmt.Errorf("error starting prometheus remote-write receiver: %w", err)))
		}
	})
	return nil
}

type multipleContentEncodingKey struct{}

// writeRouteHandler wraps the POST /api/v1/write handler in a concrete comparable pointer type
// so makeHTTPErrorHandler can safely test mux.Handler(r) != writeHandler without panicking on
// non-comparable http.HandlerFunc values (such as ServeMux's 404/405 handlers).
type writeRouteHandler struct {
	fn http.HandlerFunc
}

func (h *writeRouteHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.fn(w, r)
}

// tagMultipleContentEncoding records when a request arrives with multiple Content-Encoding
// header lines before confighttp's decompressor reads only the first value and strips all of them.
// It never mutates r.Header or short-circuits so CORS, otelhttp, response_headers, and auth run first.
func tagMultipleContentEncoding(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if values := r.Header.Values("Content-Encoding"); len(values) > 1 {
			r = r.WithContext(context.WithValue(r.Context(), multipleContentEncodingKey{}, strings.Join(values, ", ")))
		}
		next.ServeHTTP(w, r)
	})
}

func (prw *prometheusRemoteWriteReceiver) buildHTTPServer(ctx context.Context, extensions map[component.ID]component.Component) (*http.Server, error) {
	serverCfg := prw.config.ServerConfig
	if serverCfg.CompressionAlgorithms == nil {
		serverCfg.CompressionAlgorithms = []string{"snappy"}
	} else if len(serverCfg.CompressionAlgorithms) > 0 {
		normalized := make([]string, len(serverCfg.CompressionAlgorithms))
		for i, alg := range serverCfg.CompressionAlgorithms {
			normalized[i] = strings.ToLower(alg)
		}
		serverCfg.CompressionAlgorithms = normalized
	}
	maxRequestBodySize := serverCfg.MaxRequestBodySize
	if maxRequestBodySize <= 0 {
		maxRequestBodySize = defaultMaxRequestBodySize
	}

	allowedEncodings, acceptEncoding := compressionSettings(serverCfg.CompressionAlgorithms)

	writeHandler := &writeRouteHandler{fn: func(w http.ResponseWriter, r *http.Request) {
		if enc, ok := r.Context().Value(multipleContentEncodingKey{}).(string); ok {
			if acceptEncoding != "" {
				w.Header().Set("Accept-Encoding", acceptEncoding)
			}
			prw.settings.Logger.Warn("Unsupported multiple Content-Encoding headers", zap.String("content_encoding", enc))
			http.Error(w, fmt.Sprintf("unsupported Content-Encoding: %s", enc), http.StatusUnsupportedMediaType)
			return
		}
		prw.handlePRW(w, r)
	}}
	mux := http.NewServeMux()
	mux.Handle("POST "+writePath, writeHandler)

	serverOpts := []confighttp.ToServerOption{
		confighttp.WithErrorHandler(prw.makeHTTPErrorHandler(mux, writeHandler, allowedEncodings, acceptEncoding)),
	}
	if _, ok := allowedEncodings["snappy"]; ok {
		serverOpts = append(serverOpts, confighttp.WithDecoder("snappy", newSnappyBlockDecoder(maxRequestBodySize)))
	}

	srv, err := serverCfg.ToServer(ctx, extensions, prw.settings.TelemetrySettings, mux, serverOpts...)
	if err != nil {
		return nil, err
	}
	if len(allowedEncodings) > 0 {
		srv.Handler = tagMultipleContentEncoding(srv.Handler)
	}
	return srv, nil
}

// compressionSettings builds the set of allowed Content-Encoding header values matching
// confighttp's decompressor (where "" also enables "identity") and formats the RFC 7694
// Accept-Encoding response header value.
func compressionSettings(algorithms []string) (allowed map[string]struct{}, acceptEncoding string) {
	allowed = make(map[string]struct{}, len(algorithms))
	advertised := make([]string, 0, len(algorithms))
	seenAdvertised := make(map[string]struct{}, len(algorithms))
	for _, alg := range algorithms {
		allowed[alg] = struct{}{}
		token := alg
		if alg == "" {
			allowed["identity"] = struct{}{}
			token = "identity"
		}
		if _, ok := seenAdvertised[token]; !ok {
			seenAdvertised[token] = struct{}{}
			advertised = append(advertised, token)
		}
	}
	return allowed, strings.Join(advertised, ", ")
}

func (prw *prometheusRemoteWriteReceiver) makeHTTPErrorHandler(
	mux *http.ServeMux,
	writeHandler *writeRouteHandler,
	allowedEncodings map[string]struct{},
	acceptEncoding string,
) func(w http.ResponseWriter, r *http.Request, errorMsg string, statusCode int) {
	return func(w http.ResponseWriter, r *http.Request, errorMsg string, statusCode int) {
		// Pass through non-400 errors (for example, 401 Unauthorized from auth extensions).
		if statusCode != http.StatusBadRequest {
			http.Error(w, errorMsg, statusCode)
			return
		}
		// Delegate any request that ServeMux would not dispatch to writeHandler (non-POST,
		// unknown paths, non-canonical redirects, CONNECT, OPTIONS *, percent-encoded slashes
		// like /api/v1%2Fwrite) so status codes and headers (405 Allow, 307 Location, 404, 400)
		// match ServeMux identically without ever invoking writeHandler/handlePRW.
		if r.RequestURI == "*" {
			mux.ServeHTTP(w, r)
			return
		}
		if h, _ := mux.Handler(r); h != writeHandler {
			h.ServeHTTP(w, r)
			return
		}
		if encValues := r.Header.Values("Content-Encoding"); len(encValues) > 1 {
			joined := strings.Join(encValues, ", ")
			if acceptEncoding != "" {
				w.Header().Set("Accept-Encoding", acceptEncoding)
			}
			prw.settings.Logger.Warn("Unsupported multiple Content-Encoding headers", zap.String("content_encoding", joined))
			http.Error(w, fmt.Sprintf("unsupported Content-Encoding: %s", joined), http.StatusUnsupportedMediaType)
			return
		}
		encoding := r.Header.Get("Content-Encoding")
		if _, ok := allowedEncodings[encoding]; !ok {
			if acceptEncoding != "" {
				w.Header().Set("Accept-Encoding", acceptEncoding)
			}
			prw.settings.Logger.Warn("Unsupported Content-Encoding", zap.String("content_encoding", encoding))
			if encoding == "" {
				http.Error(w, "Content-Encoding header is required", http.StatusUnsupportedMediaType)
			} else {
				http.Error(w, errorMsg, http.StatusUnsupportedMediaType)
			}
			return
		}
		prw.settings.Logger.Warn("Error decompressing remote write request body", zap.String("error", errorMsg))
		http.Error(w, errorMsg, statusCode)
	}
}

// newSnappyBlockDecoder returns a confighttp decoder for Snappy block format only.
// Unlike confighttp's default snappy handler, it rejects Snappy framed streams as required
// by the Prometheus Remote Write 2.0 specification.
func newSnappyBlockDecoder(maxRequestBodySize int64) func(io.ReadCloser) (io.ReadCloser, error) {
	return func(body io.ReadCloser) (io.ReadCloser, error) {
		defer func() { _ = body.Close() }()

		peekLen := max(len(snappyFramingHeader), binary.MaxVarintLen64)
		// Use a minimal buffer (clamped to 16 bytes by bufio) so peeking avoids a 4KiB
		// read-ahead and rejects framed streams or oversized headers after at most 16 bytes.
		br := bufio.NewReaderSize(body, peekLen)

		peekBytes, err := br.Peek(peekLen)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if bytes.HasPrefix(peekBytes, snappyFramingHeader) {
			return nil, errors.New("snappy: framed format is not supported; use snappy block format")
		}
		if maxRequestBodySize > 0 {
			decodedLen, decErr := snappy.DecodedLen(peekBytes)
			if decErr != nil {
				return nil, decErr
			}
			if int64(decodedLen) > maxRequestBodySize {
				return nil, errors.New("snappy: decoded size exceeds max request body size")
			}
		}

		compressed, err := io.ReadAll(br)
		if err != nil {
			return nil, err
		}
		decoded, err := snappy.Decode(nil, compressed)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(decoded)), nil
	}
}

func (prw *prometheusRemoteWriteReceiver) Shutdown(ctx context.Context) error {
	prw.telemetryBuilder.Shutdown()
	if prw.server == nil {
		return nil
	}
	err := prw.server.Shutdown(ctx)
	if err == nil {
		// Only wait if Shutdown returns successfully,
		// otherwise we may block indefinitely.
		prw.wg.Wait()
	}
	return err
}

func writeUnsupportedMediaType(w http.ResponseWriter, msg string) {
	w.Header().Set("Accept", acceptedContentTypes)
	http.Error(w, msg, http.StatusUnsupportedMediaType)
}

func (prw *prometheusRemoteWriteReceiver) handlePRW(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctValues := req.Header.Values("Content-Type")
	if len(ctValues) > 1 {
		prw.settings.Logger.Warn("message received with multiple Content-Type headers, rejecting")
		writeUnsupportedMediaType(w, "multiple Content-Type headers are not allowed")
		return
	}
	contentType := req.Header.Get("Content-Type")
	if contentType == "" {
		prw.settings.Logger.Warn("message received without Content-Type header, rejecting")
		writeUnsupportedMediaType(w, "Content-Type header is required")
		return
	}

	msgType, err := parseProto(contentType)
	if err != nil {
		prw.settings.Logger.Warn("Error decoding remote-write request", zapcore.Field{Key: "error", Type: zapcore.ErrorType, Interface: err})
		writeUnsupportedMediaType(w, err.Error())
		return
	}
	if msgType != remoteapi.WriteV2MessageType {
		prw.settings.Logger.Warn("message received with unsupported proto version, rejecting")
		writeUnsupportedMediaType(w, "Unsupported proto version")
		return
	}

	// Default the required PRW 2.0 Written response headers to 0 so that early errors
	// (body read, protobuf unmarshal, or downstream consumer errors) report nothing written.
	promremote.WriteResponseStats{}.SetHeaders(w)

	// confighttp's server middleware validates Content-Encoding and decompresses the request body
	// before handlePRW runs.
	buf, ok := prw.bodyBufferPool.Get().(*bytes.Buffer)
	if !ok {
		buf = bytes.NewBuffer(make([]byte, 0, 4*1024))
	}
	buf.Reset()
	defer prw.bodyBufferPool.Put(buf)
	_, err = buf.ReadFrom(req.Body)
	if err != nil {
		prw.settings.Logger.Warn("Error reading remote write request body", zapcore.Field{Key: "error", Type: zapcore.ErrorType, Interface: err})
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var prw2Req writev2.Request
	if err = proto.Unmarshal(buf.Bytes(), &prw2Req); err != nil {
		prw.settings.Logger.Warn("Error decoding remote write request", zapcore.Field{Key: "error", Type: zapcore.ErrorType, Interface: err})
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	m, stats, commitRMCache, badRequestErr := prw.translateV2WithStagedCache(req.Context(), &prw2Req)

	dataPointCount := m.DataPointCount()
	if dataPointCount > 0 {
		obsrecvCtx := prw.obsrecv.StartMetricsOp(req.Context())
		err = prw.nextConsumer.ConsumeMetrics(obsrecvCtx, m)
		prw.obsrecv.EndMetricsOp(obsrecvCtx, "prometheusremotewritereceiver", dataPointCount, err)
		if err != nil {
			prw.settings.Logger.Error("Error consuming metrics", zapcore.Field{Key: "error", Type: zapcore.ErrorType, Interface: err})
			if consumererror.IsPermanent(err) {
				http.Error(w, err.Error(), http.StatusBadRequest)
			} else {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
	}

	commitRMCache()
	stats.SetHeaders(w)
	if badRequestErr != nil {
		http.Error(w, badRequestErr.Error(), http.StatusBadRequest) // Following instructions at https://prometheus.io/docs/specs/remote_write_spec_2_0/#invalid-samples
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// parseProto parses an RFC 9110 Content-Type header and returns the remote-write protobuf message
// type. It validates any optional PRW 2.0 "mode" parameter and rejects unknown parameters.
// Senders of remote-write v1 may omit the "proto" parameter, so if absent we return v1.
func parseProto(contentType string) (remoteapi.WriteMessageType, error) {
	if strings.ContainsRune(contentType, '*') {
		return "", fmt.Errorf("invalid content-type %q: extended parameters are not supported", contentType)
	}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", fmt.Errorf("invalid content-type %q: %w", contentType, err)
	}
	if mediaType != appProtoContentType {
		return "", fmt.Errorf("expected %q media type, got %q", appProtoContentType, contentType)
	}

	var (
		msgType = remoteapi.WriteV1MessageType
		rawMode string
		hasMode bool
	)
	for key, val := range params {
		switch key {
		case "proto":
			msgType = remoteapi.WriteMessageType(val)
			if err := msgType.Validate(); err != nil {
				return "", fmt.Errorf("got %q content-type: %w", contentType, err)
			}
		case "mode":
			hasMode = true
			rawMode = val
		default:
			return "", fmt.Errorf("unexpected parameter %q in content-type %q", key, contentType)
		}
	}

	if hasMode {
		switch rawMode {
		case "none", "stateless", "stateless-st":
			if msgType != remoteapi.WriteV2MessageType {
				return "", fmt.Errorf("mode %q is only supported with protobuf message %q, got %q", rawMode, remoteapi.WriteV2MessageType, msgType)
			}
		default:
			return "", fmt.Errorf("unsupported remote-write mode %q in content-type %q", rawMode, contentType)
		}
	}

	return msgType, nil
}

// getOrCreateRM returns or creates the ResourceMetrics for a job/instance pair within an HTTP request.
//
// Two-level cache:
//
//  1. reqRM (per-request): groups samples with the same job/instance into a single ResourceMetrics
//     during current request processing, avoiding duplication in the output.
//
//  2. prw.rmCache (global LRU): stores snapshots of previously seen resource attributes (from target_info),
//     allowing future requests to reuse enriched attributes.
//
// This function always creates new ResourceMetrics per request, only copying attributes
// from the LRU cache when available. Never returns cached objects to avoid shared
// mutation across concurrent requests. Updates to prw.rmCache are deferred to commitRMCache
// so a failed request or failed downstream ConsumeMetrics call leaves the cache untouched.
func (prw *prometheusRemoteWriteReceiver) getOrCreateRM(ls labels.Labels, otelMetrics pmetric.Metrics, reqRM map[uint64]pmetric.ResourceMetrics) (pmetric.ResourceMetrics, uint64) {
	// Hash job+instance directly to avoid allocating a temporary pcommon.Resource
	// on every call (which happens once per time series).
	job := ls.Get("job")
	instance := ls.Get("instance")
	h := identity.Resource{}.Hash()
	h.Write([]byte(job))
	h.Write(sep)
	h.Write([]byte(instance))
	hashedLabels := h.Sum64()

	if rm, ok := reqRM[hashedLabels]; ok {
		return rm, hashedLabels
	}

	rm := otelMetrics.ResourceMetrics().AppendEmpty()
	if existingRM, ok := prw.rmCache.Peek(hashedLabels); ok {
		// When the ResourceMetrics already exists in the global cache, we can reuse the previous snapshots and perpass the already seen attributes to the current request.
		existingRM.Resource().Attributes().CopyTo(rm.Resource().Attributes())
	} else {
		// When the ResourceMetrics does not exist in the global cache, we need to create a new one and add it to the request map.
		parseJobAndInstance(rm.Resource().Attributes(), job, instance)
	}

	reqRM[hashedLabels] = rm
	return rm, hashedLabels
}

// translateV2 translates a v2 remote-write request into OTLP metrics and commits staged resource cache updates.
// translate is not feature complete.
func (prw *prometheusRemoteWriteReceiver) translateV2(ctx context.Context, req *writev2.Request) (pmetric.Metrics, promremote.WriteResponseStats, error) {
	m, stats, commitRMCache, err := prw.translateV2WithStagedCache(ctx, req)
	commitRMCache()
	return m, stats, err
}

func (prw *prometheusRemoteWriteReceiver) translateV2WithStagedCache(ctx context.Context, req *writev2.Request) (pmetric.Metrics, promremote.WriteResponseStats, func(), error) {
	var (
		badRequestErrors error
		// otelMetrics represents the final metrics, after all the processing, that will be returned by the receiver.
		otelMetrics   = pmetric.NewMetrics()
		labelsBuilder = labels.NewScratchBuilder(0)
		// More about stats: https://github.com/prometheus/docs/blob/main/docs/specs/prw/remote_write_spec_2_0.md#required-written-response-headers
		// TODO: add exemplars to the stats.
		stats = promremote.WriteResponseStats{
			Confirmed: true,
		}
		// The key is composed by: resource_hash:scope_name:scope_version:metric_name:unit:type
		metricCache = make(map[uint64]pmetric.Metric)
		scopeCache  = make(map[scopeCacheKey]pmetric.ScopeMetrics)
		// modifiedResourceMetric keeps track, for each request, of which resources (identified by the job/instance hash) were created or modified during translation.
		// Updates to prw.rmCache are deferred to commitRMCache so that a failed request or failed ConsumeMetrics call does not mutate the cache.
		modifiedResourceMetric = make(map[uint64]pmetric.ResourceMetrics)
		targetInfoModified     = make(map[uint64]bool)

		// histogramSeriesAccepted tracks exemplar keys whose fate may depend on histogram drops:
		// true means at least one dropped-by-design entry (classic histogram samples, summary
		// samples, or float/gauge native histograms) accepted the series while leaving its
		// exemplars in exemplarMap (translated samples and integer native histograms consume and
		// delete exemplarMap[key] directly); false means every native histogram seen so far for
		// the series was refused or dropped due to schema/representation/budget limits.
		histogramSeriesAccepted = make(map[exemplarKey]bool)
		// bucketBudget bounds what every Native Histogram in this request may expand into
		// together, since all of it stays in memory until the request has been translated.
		bucketBudget = histogramBucketBudget{remaining: maxExponentialHistogramBucketsPerRequest}

		// Series the receiver drops by design (see "Known Limitations" in the README). They are
		// accepted rather than rejected, so the specification's definition of "written" covers
		// them: their samples and histograms are counted in the response stats like target_info's,
		// otherwise the sender would take the difference for a partial write and report failed data.
		droppedSeries   droppedSeriesCounts
		symbolValidator symbolUTF8Validator
	)

	if len(req.Timeseries) > 0 {
		symbolValidator = newSymbolUTF8Validator(req.Symbols)
	}

	// exemplarMap holds exemplars under the series key collectExemplars builds.
	exemplarMap, exemplarErr := collectExemplars(req, prw.settings, symbolValidator)
	badRequestErrors = errors.Join(badRequestErrors, exemplarErr)

	for i := range req.Timeseries {
		ts := &req.Timeseries[i]
		ls, err := ts.ToLabels(&labelsBuilder, req.Symbols)
		if err != nil {
			badRequestErrors = errors.Join(badRequestErrors, fmt.Errorf("error converting timeseries to labels: %w", err))
			continue
		}
		if err := validateSeriesLabels(ls); err != nil {
			badRequestErrors = errors.Join(badRequestErrors, err)
			continue
		}
		if err := symbolValidator.validateLabelRefs(ts.LabelsRefs); err != nil {
			badRequestErrors = errors.Join(badRequestErrors, err)
			continue
		}
		metadata := schema.NewMetadataFromLabels(ls)
		if metadata.Name == "" {
			badRequestErrors = errors.Join(badRequestErrors, errors.New("missing metric name in labels"))
			continue
		}

		// The target_info branch continues without reading either reference, so these sit above it
		// and a reference past the symbol table or containing invalid UTF-8 is refused under every metric name.
		if err := symbolValidator.validateMetadataRefs(ts.Metadata); err != nil {
			badRequestErrors = errors.Join(badRequestErrors, err)
			continue
		}

		// Per the PRW 2.0 spec, TimeSeries messages must specify at least one sample, histogram,
		// or exemplar; metadata-only TimeSeries are invalid.
		if len(ts.Samples) == 0 && len(ts.Histograms) == 0 && len(ts.Exemplars) == 0 {
			badRequestErrors = errors.Join(badRequestErrors, fmt.Errorf("timeseries for metric %q must contain at least one sample, histogram, or exemplar", metadata.Name))
			continue
		}

		// If the metric name is equal to target_info, we use its labels as attributes of the resource
		// Ref: https://opentelemetry.io/docs/specs/otel/compatibility/prometheus_and_openmetrics/#resource-attributes-1
		if metadata.Name == "target_info" {
			// Skip sample-less (e.g. exemplar-only) target_info series so they cannot mutate
			// rmCache or enrich sibling metrics without a sample (including when their exemplars
			// are rejected on a 400 response with 0/0/0 written). Valid exemplars were already
			// collected into exemplarMap and are still counted at the end. Any ts.Histograms on
			// target_info remain ignored (pre-existing behavior).
			if len(ts.Samples) == 0 {
				continue
			}
			rm, hashed := prw.getOrCreateRM(ls, otelMetrics, modifiedResourceMetric)
			attrs := rm.Resource().Attributes()

			// Add the remaining labels as resource attributes. Labels with an empty value are skipped
			// here for the same reason as in extractAttributes: the data model treats them as absent,
			// so they would only add empty resource attributes. For the same reason an empty value
			// does not clear an attribute an earlier target_info put in the cache.
			ls.Range(func(l labels.Label) {
				if l.Value != "" && l.Name != "job" && l.Name != "instance" && !schema.IsMetadataLabel(l.Name) {
					attrs.PutStr(l.Name, l.Value)
				}
			})

			targetInfoModified[hashed] = true
			// target_info is not stored as a metric but PRW requires the response
			// to report all received samples, including target_info, to avoid a stats mismatch
			stats.Samples += len(ts.Samples)
			continue
		}

		metricName := metadata.Name
		unit := req.Symbols[ts.Metadata.UnitRef]
		description := req.Symbols[ts.Metadata.HelpRef]

		// Handle histograms separately due to their complex mixed-schema processing
		if ts.Metadata.Type == writev2.Metadata_METRIC_TYPE_HISTOGRAM ||
			(ts.Metadata.Type == writev2.Metadata_METRIC_TYPE_UNSPECIFIED && len(ts.Histograms) > 0) {
			if len(ts.Samples) != 0 {
				// A histogram series carrying samples is a classic histogram.
				stats.Samples += len(ts.Samples)
				droppedSeries.classicHistogram++
				prw.logDroppedSeries(ls, "classic_histogram")
				if len(exemplarMap) > 0 {
					key := makeExemplarKey(ls)
					if _, ok := exemplarMap[key]; ok {
						histogramSeriesAccepted[key] = true
					}
				}
			}
			// Skip histogram-less (e.g. classic-only or exemplar-only) histogram series: valid
			// exemplars were already collected into exemplarMap and are attached by sibling
			// histograms or counted at the end.
			if len(ts.Histograms) == 0 {
				continue
			}
			si := prw.extractScopeInfo(ls)
			if err := prw.processHistogramTimeSeries(otelMetrics, ls, ts, si, metricName, unit, description, metricCache, scopeCache, &stats, modifiedResourceMetric, exemplarMap, histogramSeriesAccepted, &bucketBudget, &droppedSeries); err != nil {
				badRequestErrors = errors.Join(badRequestErrors, err)
			}
			continue
		}

		switch ts.Metadata.Type {
		case writev2.Metadata_METRIC_TYPE_GAUGE,
			writev2.Metadata_METRIC_TYPE_UNSPECIFIED,
			writev2.Metadata_METRIC_TYPE_COUNTER,
			writev2.Metadata_METRIC_TYPE_INFO,
			writev2.Metadata_METRIC_TYPE_STATESET,
			writev2.Metadata_METRIC_TYPE_SUMMARY:
		default:
			badRequestErrors = errors.Join(badRequestErrors, fmt.Errorf("unsupported metric type %q for metric %q", ts.Metadata.Type, metricName))
			continue
		}

		// Skip sample-less (e.g. exemplar-only) non-histogram series: valid exemplars were already
		// collected into exemplarMap and are attached by sample-bearing siblings or counted at the end.
		// Proceeding without samples would mutate rmCache, emit empty metrics, overwrite sibling
		// descriptions, or increment dropped_series even when the series's only exemplars were rejected.
		// Any ts.Histograms attached to a typed non-histogram series remain ignored (pre-existing
		// behavior; for SUMMARY with zero samples this also avoids incrementing dropped_series).
		if len(ts.Samples) == 0 {
			continue
		}

		// Handle regular metrics (gauge, counter, summary)
		si := prw.extractScopeInfo(ls)
		rm, _ := prw.getOrCreateRM(ls, otelMetrics, modifiedResourceMetric)

		resourceID := identity.OfResource(rm.Resource())
		metricID := createMetricIdentity(
			resourceID,       // Resource identity
			metricName,       // Metric name
			unit,             // Unit
			si,               // Scope info
			ts.Metadata.Type, // Metric type
		)

		metricKey := metricID.Hash()

		// Find or create scope
		cacheKey := scopeCacheKey{Scope: metricID.Scope, SchemaURL: si.SchemaURL}
		scope, ok := scopeCache[cacheKey]
		if !ok {
			scope = rm.ScopeMetrics().AppendEmpty()
			applyScopeInfo(scope, si)
			scopeCache[cacheKey] = scope
		}

		// Get or create metric
		metric, exists := metricCache[metricKey]
		if !exists {
			switch ts.Metadata.Type {
			case writev2.Metadata_METRIC_TYPE_GAUGE, writev2.Metadata_METRIC_TYPE_UNSPECIFIED:
				metric = setMetric(scope, metricName, unit, description)
				metric.SetEmptyGauge()
				if ts.Metadata.Type == writev2.Metadata_METRIC_TYPE_UNSPECIFIED {
					metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "unknown")
				} else {
					metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "gauge")
				}
			case writev2.Metadata_METRIC_TYPE_COUNTER:
				metric = setMetric(scope, metricName, unit, description)
				sum := metric.SetEmptySum()
				sum.SetIsMonotonic(true)
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "counter")
			case writev2.Metadata_METRIC_TYPE_INFO, writev2.Metadata_METRIC_TYPE_STATESET:
				// Ref: https://opentelemetry.io/docs/specs/otel/compatibility/prometheus_and_openmetrics/#otlp-to-prometheus
				// Info and StateSet metrics MUST be converted to an OTLP Non-Monotonic Sum.
				metric = setMetric(scope, metricName, unit, description)
				sum := metric.SetEmptySum()
				sum.SetIsMonotonic(false)
				sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
				if ts.Metadata.Type == writev2.Metadata_METRIC_TYPE_INFO {
					metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "info")
				} else {
					metric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "stateset")
				}
			case writev2.Metadata_METRIC_TYPE_SUMMARY:
				// Drop summary series as we will not handle them. A summary metric is never cached,
				// so every summary series goes through here.
				stats.Samples += len(ts.Samples)
				droppedSeries.summary++
				prw.logDroppedSeries(ls, "summary")
				if len(exemplarMap) > 0 {
					key := makeExemplarKey(ls)
					if _, ok := exemplarMap[key]; ok {
						histogramSeriesAccepted[key] = true
					}
				}
				continue
			}
			metricCache[metricKey] = metric
		} else if len(metric.Description()) < len(description) {
			// When the new description is longer than the existing one, we should update the metric description.
			// Reference to this behavior: https://opentelemetry.io/docs/specs/otel/metrics/data-model/#opentelemetry-protocol-data-model-producer-recommendations
			metric.SetDescription(description)
		}

		var dataPoints pmetric.NumberDataPointSlice
		switch ts.Metadata.Type {
		case writev2.Metadata_METRIC_TYPE_GAUGE, writev2.Metadata_METRIC_TYPE_UNSPECIFIED:
			dataPoints = metric.Gauge().DataPoints()
		case writev2.Metadata_METRIC_TYPE_COUNTER, writev2.Metadata_METRIC_TYPE_INFO, writev2.Metadata_METRIC_TYPE_STATESET:
			dataPoints = metric.Sum().DataPoints()
		}
		before := dataPoints.Len()
		addNumberDatapoints(dataPoints, ls, ts, &stats)
		// Exemplars belong to a series, not to a metric, so consuming the entry stops a second
		// metric built from the same labels, differing only by type or unit, from publishing a copy.
		if len(exemplarMap) > 0 && dataPoints.Len() > before {
			key := makeExemplarKey(ls)
			if ex, ok := exemplarMap[key]; ok && ex.Len() > 0 {
				ex.CopyTo(dataPoints.At(before).Exemplars())
				stats.Exemplars += ex.Len()
				delete(exemplarMap, key)
			}
		}
	}

	// Exemplars still in exemplarMap had no data point to attach to (for example when a
	// TimeSeries carries exemplars without samples, or its series is a classic histogram,
	// summary, or float/gauge native histogram dropped by design). Count them as written,
	// unless all native histograms for the series were refused or dropped due to limits/unknown
	// schemas, so the sender does not report a partial write on a 2xx response.
	for key, ex := range exemplarMap {
		if accepted, seen := histogramSeriesAccepted[key]; !seen || accepted {
			stats.Exemplars += ex.Len()
		}
	}

	if bucketBudget.exhausted {
		prw.settings.Logger.Warn("Dropped Native Histograms that did not fit the request bucket budget",
			zapcore.Field{Key: "max_buckets", Type: zapcore.Int64Type, Integer: maxExponentialHistogramBucketsPerRequest})
	}

	// One Add per kind and request; the Debug log above names every series.
	if droppedSeries.classicHistogram > 0 {
		prw.telemetryBuilder.ReceiverPrometheusremotewriteDroppedSeries.Add(ctx, droppedSeries.classicHistogram, droppedClassicHistogramAttrs)
	}
	if droppedSeries.floatHistogram > 0 {
		prw.telemetryBuilder.ReceiverPrometheusremotewriteDroppedSeries.Add(ctx, droppedSeries.floatHistogram, droppedFloatHistogramAttrs)
	}
	if droppedSeries.gaugeHistogram > 0 {
		prw.telemetryBuilder.ReceiverPrometheusremotewriteDroppedSeries.Add(ctx, droppedSeries.gaugeHistogram, droppedGaugeHistogramAttrs)
	}
	if droppedSeries.summary > 0 {
		prw.telemetryBuilder.ReceiverPrometheusremotewriteDroppedSeries.Add(ctx, droppedSeries.summary, droppedSummaryAttrs)
	}

	// Snapshot newly created or target_info-modified resource attributes before returning
	// otelMetrics so commitRMCache never reads from otelMetrics after ownership is transferred
	// to nextConsumer.ConsumeMetrics. Cache hits without target_info only need their LRU
	// recency updated via Get on commit.
	type stagedRMEntry struct {
		snapshot           pmetric.ResourceMetrics
		hasSnapshot        bool
		targetInfoModified bool
	}
	stagedRMCache := make(map[uint64]stagedRMEntry, len(modifiedResourceMetric))
	for hashed, rm := range modifiedResourceMetric {
		entry := stagedRMEntry{
			targetInfoModified: targetInfoModified[hashed],
		}
		if entry.targetInfoModified || !prw.rmCache.Contains(hashed) {
			entry.snapshot = pmetric.NewResourceMetrics()
			rm.Resource().Attributes().CopyTo(entry.snapshot.Resource().Attributes())
			entry.hasSnapshot = true
		}
		stagedRMCache[hashed] = entry
	}
	commitRMCache := func() {
		for hashed, entry := range stagedRMCache {
			if entry.targetInfoModified {
				prw.rmCache.Add(hashed, entry.snapshot)
				continue
			}
			// Touch existing entry to update LRU recency, or add the detached snapshot on cache miss.
			if _, ok := prw.rmCache.Get(hashed); !ok && entry.hasSnapshot {
				prw.rmCache.Add(hashed, entry.snapshot)
			}
		}
	}

	return otelMetrics, stats, commitRMCache, badRequestErrors
}

// symbolUTF8Validator validates UTF-8 across a request's symbol table once so shared symbols
// are not re-scanned on every series and exemplar. On valid requests (the common case), invalid
// stays nil and lookups allocate nothing. Validation is applied per referenced index rather than
// rejecting the whole request, so valid sibling series are still forwarded when another series
// or exemplar references a non-UTF-8 symbol (and unreferenced invalid symbols do not fail valid
// series).
type symbolUTF8Validator struct {
	symbols []string
	invalid []bool
}

func newSymbolUTF8Validator(symbols []string) symbolUTF8Validator {
	var invalid []bool
	for i, s := range symbols {
		if !utf8.ValidString(s) {
			if invalid == nil {
				invalid = make([]bool, len(symbols))
			}
			invalid[i] = true
		}
	}
	return symbolUTF8Validator{
		symbols: symbols,
		invalid: invalid,
	}
}

func (v symbolUTF8Validator) isInvalid(ref uint32) bool {
	return v.invalid != nil && uint64(ref) < uint64(len(v.invalid)) && v.invalid[ref]
}

// validateLabelRefs reports an error if any symbol referenced by refs is not valid UTF-8.
// Callers invoke this after ToLabels/ToExemplar, which already verified even length and bounds.
func (v symbolUTF8Validator) validateLabelRefs(refs []uint32) error {
	if v.invalid == nil {
		return nil
	}
	for i, ref := range refs {
		if !v.isInvalid(ref) {
			continue
		}
		if i%2 == 0 {
			return fmt.Errorf("invalid UTF-8 in label name %q", v.symbols[ref])
		}
		if nameRef := refs[i-1]; uint64(nameRef) < uint64(len(v.symbols)) {
			return fmt.Errorf("invalid UTF-8 in value for label %q", v.symbols[nameRef])
		}
		return fmt.Errorf("invalid UTF-8 in label value at ref %d", ref)
	}
	return nil
}

// validateMetadataRefs verifies that md.UnitRef and md.HelpRef are within the symbol table
// bounds and reference valid UTF-8 strings.
func (v symbolUTF8Validator) validateMetadataRefs(md writev2.Metadata) error {
	if uint64(md.UnitRef) >= uint64(len(v.symbols)) {
		return fmt.Errorf("unit ref %d is out of bounds of symbolsTable", md.UnitRef)
	}
	if uint64(md.HelpRef) >= uint64(len(v.symbols)) {
		return fmt.Errorf("help ref %d is out of bounds of symbolsTable", md.HelpRef)
	}
	if v.isInvalid(md.UnitRef) {
		return fmt.Errorf("unit ref %d contains invalid UTF-8", md.UnitRef)
	}
	if v.isInvalid(md.HelpRef) {
		return fmt.Errorf("help ref %d contains invalid UTF-8", md.HelpRef)
	}
	return nil
}

// validateSeriesLabels reports what makes a label set unreadable: an empty name, which cannot
// become an OTLP attribute key, and a duplicate name, where the set does not say which value
// applies. UTF-8 validation of symbolized label strings is checked separately via
// symbolUTF8Validator so each symbol table entry is scanned at most once per request.
//
// What the Prometheus data model equates with absence is normalized rather than refused: a label
// with an empty value is dropped where it would have become an attribute, as if it were not there.
// Refusing it would lose the series, since common senders such as Prometheus treat a 400 as
// non-recoverable and do not retry the batch.
//
// An empty name is refused instead of dropped because every attribute it could feed would be
// unnamed, so no part of the label can be kept. An exemplar label is the exception: it annotates a
// data point rather than identifying a series, so an empty name costs only that one attribute and
// the label is dropped (see copyExemplarAttributes). The bare otel_scope_ prefix is the mirror
// image: only the attribute it would produce is unusable, so that one is dropped and the series is
// kept (see extractScopeInfo).
//
// ToLabels returns the labels sorted, so duplicate names are adjacent.
func validateSeriesLabels(ls labels.Labels) error {
	emptyName := false
	ls.Range(func(l labels.Label) {
		if l.Name == "" {
			emptyName = true
		}
	})
	if emptyName {
		return errors.New("empty label name in labels")
	}
	if duplicateLabel, hasDuplicate := ls.HasDuplicateLabelNames(); hasDuplicate {
		return fmt.Errorf("duplicate label %q in labels", duplicateLabel)
	}
	return nil
}

// logDroppedSeries logs a series dropped by design at Debug, since a sender keeps sending these
// series with every request; the dropped series counter is what shows them by default.
// Logger.Check skips building the fields when Debug is off.
func (prw *prometheusRemoteWriteReceiver) logDroppedSeries(ls labels.Labels, metricType string) {
	if ce := prw.settings.Logger.Check(zap.DebugLevel, "Dropped series of a type the receiver does not support; its samples and histograms are counted as written"); ce != nil {
		ce.Write(zap.String("series", ls.String()), zap.String("metric_type", metricType))
	}
}

// processHistogramTimeSeries handles all histogram processing, including validation and mixed schemas.
// Classic histogram samples have already been dropped by the caller, so only ts.Histograms are processed here.
func (prw *prometheusRemoteWriteReceiver) processHistogramTimeSeries(
	otelMetrics pmetric.Metrics,
	ls labels.Labels,
	ts *writev2.TimeSeries,
	si scopeInfo,
	metricName, unit, description string,
	metricCache map[uint64]pmetric.Metric,
	scopeCache map[scopeCacheKey]pmetric.ScopeMetrics,
	stats *promremote.WriteResponseStats,
	modifiedRM map[uint64]pmetric.ResourceMetrics,
	exemplarMap map[exemplarKey]pmetric.ExemplarSlice,
	histogramSeriesAccepted map[exemplarKey]bool,
	bucketBudget *histogramBucketBudget,
	droppedSeries *droppedSeriesCounts,
) error {
	// One TimeSeries is one series, so every histogram below shares the key its exemplars were
	// collected under.
	var (
		exemplars     pmetric.ExemplarSlice
		exemplarsKey  exemplarKey
		haveExemplars bool
	)
	if len(exemplarMap) > 0 {
		exemplarsKey = makeExemplarKey(ls)
		if ex, ok := exemplarMap[exemplarsKey]; ok && ex.Len() > 0 {
			exemplars, haveExemplars = ex, true
		}
	}

	var (
		attrs        pcommon.Map
		hashedLabels uint64
		scopeID      identity.Scope
		scope        pmetric.ScopeMetrics
		rm           pmetric.ResourceMetrics
		invalid      error // refusals Prometheus' own validation makes too, which fail the request
		droppedFloat bool
		droppedGauge bool
	)

	for i := range ts.Histograms {
		histogram := &ts.Histograms[i]

		var histogramType string

		// Determine histogram type based on schema
		// See https://prometheus.io/docs/specs/native_histograms/#schema
		switch histogram.Schema {
		case -53:
			histogramType = "nhcb"
		case -4, -3, -2, -1, 0, 1, 2, 3, 4, 5, 6, 7, 8:
			histogramType = "exponential"
		default:
			// Skip invalid schema - log at debug level for details
			prw.settings.Logger.Debug(
				"Dropping histogram with invalid schema",
				zapcore.Field{Key: "metric_name", Type: zapcore.StringType, String: metricName},
				zapcore.Field{Key: "schema", Type: zapcore.Int32Type, Integer: int64(histogram.Schema)},
				zapcore.Field{Key: "job", Type: zapcore.StringType, String: ls.Get("job")},
				zapcore.Field{Key: "instance", Type: zapcore.StringType, String: ls.Get("instance")},
				zapcore.Field{Key: "timestamp", Type: zapcore.Int64Type, Integer: histogram.Timestamp},
			)
			continue
		}

		// The compatibility specification requires native histograms of the float or gauge flavors
		// to be dropped. Validate non-stale inputs first so malformed payloads still fail with 400;
		// valid and stale payloads are dropped by design and counted as written.
		isGauge := histogram.ResetHint == writev2.Histogram_RESET_HINT_GAUGE
		isFloat := isFloatFlavored(histogram)
		if isGauge || isFloat {
			if !value.IsStaleNaN(histogram.Sum) {
				if err := validatePrometheusHistogram(histogram); err != nil {
					prw.settings.Logger.Error(
						"Dropping Native Histogram that cannot be converted",
						zapcore.Field{Key: "metric_name", Type: zapcore.StringType, String: metricName},
						zapcore.Field{Key: "job", Type: zapcore.StringType, String: ls.Get("job")},
						zapcore.Field{Key: "instance", Type: zapcore.StringType, String: ls.Get("instance")},
						zapcore.Field{Key: "timestamp", Type: zapcore.Int64Type, Integer: histogram.Timestamp},
						zapcore.Field{Key: "error", Type: zapcore.ErrorType, Interface: err},
					)
					invalid = errors.Join(invalid, fmt.Errorf("invalid histogram for metric %q: %w", metricName, err))
					continue
				}
			}
			stats.Histograms++
			if isGauge {
				droppedGauge = true
			} else {
				droppedFloat = true
			}
			continue
		}

		dropped := func(err error) {
			prw.settings.Logger.Error(
				"Dropping Native Histogram that cannot be converted",
				zapcore.Field{Key: "metric_name", Type: zapcore.StringType, String: metricName},
				zapcore.Field{Key: "job", Type: zapcore.StringType, String: ls.Get("job")},
				zapcore.Field{Key: "instance", Type: zapcore.StringType, String: ls.Get("instance")},
				zapcore.Field{Key: "timestamp", Type: zapcore.Int64Type, Integer: histogram.Timestamp},
				zapcore.Field{Key: "error", Type: zapcore.ErrorType, Interface: err},
			)
			// The request fails as well when Prometheus' own validation refuses the histogram.
			ih := histogram.ToIntHistogram()
			if len(ih.CustomValues) == 0 {
				ih.CustomValues = nil
			}
			if err := ih.Validate(); err != nil {
				invalid = errors.Join(invalid, fmt.Errorf("invalid histogram for metric %q: %w", metricName, err))
			}
		}

		// A stale marker still copies its bounds to the data point, so they are checked before it
		// takes the short cut below.
		if histogramType == "nhcb" {
			if err := validateCustomBounds(histogram.CustomValues); err != nil {
				dropped(err)
				continue
			}
		} else if len(histogram.CustomValues) > 0 {
			dropped(fmt.Errorf("schema %d has no custom bounds, %d were sent", histogram.Schema, len(histogram.CustomValues)))
			continue
		}

		// Validate everything that can be checked without allocating, so that a histogram which
		// is going to be dropped never reserves budget or leaves an empty metric behind. A stale
		// marker is exempt because its remaining fields are ignored rather than translated.
		var expLayout exponentialHistogramLayout
		if !value.IsStaleNaN(histogram.Sum) {
			var err error
			if histogramType == "nhcb" {
				err = validateNHCB(histogram)
			} else {
				expLayout, err = validateExponentialHistogram(histogram)
			}
			if err != nil {
				dropped(err)
				continue
			}
			if histogramType == "exponential" && !bucketBudget.reserve(expLayout) {
				// Logged once for the request rather than once per histogram.
				continue
			}
		}

		if hashedLabels == 0 {
			attrs = extractAttributes(ls)
			rm, hashedLabels = prw.getOrCreateRM(ls, otelMetrics, modifiedRM)
			resourceID := identity.OfResource(rm.Resource())
			is := pcommon.NewInstrumentationScope()
			is.SetName(si.Name)
			is.SetVersion(si.Version)
			for _, kv := range si.scopeAttrs {
				is.Attributes().PutStr(kv.Key, kv.Value)
			}
			scopeID = identity.OfScope(resourceID, is)
		}

		// Find or create scope
		histScopeKey := scopeCacheKey{Scope: scopeID, SchemaURL: si.SchemaURL}
		if s, ok := scopeCache[histScopeKey]; ok {
			scope = s
		} else {
			scope = rm.ScopeMetrics().AppendEmpty()
			applyScopeInfo(scope, si)
			scopeCache[histScopeKey] = scope
		}

		h := scopeID.Hash()
		h.Write([]byte(si.SchemaURL))
		h.Write(sep)
		h.Write([]byte(metricName))
		h.Write(sep)
		h.Write([]byte(unit))
		h.Write(sep)
		h.Write([]byte(ts.Metadata.Type.String()))
		h.Write(sep)
		h.Write([]byte(histogramType))
		metricIDHash := h.Sum64()

		histMetric, exists := metricCache[metricIDHash]
		if !exists {
			histMetric = setMetric(scope, metricName, unit, description)
			if histogramType == "nhcb" {
				hist := histMetric.SetEmptyHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			} else {
				hist := histMetric.SetEmptyExponentialHistogram()
				hist.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
			}
			metricCache[metricIDHash] = histMetric
			switch ts.Metadata.Type {
			case writev2.Metadata_METRIC_TYPE_HISTOGRAM:
				histMetric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "histogram")
			case writev2.Metadata_METRIC_TYPE_UNSPECIFIED:
				histMetric.Metadata().PutStr(prometheus.MetricMetadataTypeKey, "unknown")
			default:
				// This default case should not be reached as this function is only called when:
				// 1. ts.Metadata.Type == METRIC_TYPE_HISTOGRAM, or
				// 2. ts.Metadata.Type == METRIC_TYPE_UNSPECIFIED && len(ts.Histograms) > 0
			}
		} else if len(histMetric.Description()) < len(description) {
			// When the new description is longer than the existing one, we should update the metric description.
			// Reference to this behavior: https://opentelemetry.io/docs/specs/otel/metrics/data-model/#opentelemetry-protocol-data-model-producer-recommendations
			histMetric.SetDescription(description)
		}
		// One metric holds the data points of every series with its identity, so only the point
		// the conversion appends below is known to be this histogram's.
		var (
			exemplarSlice pmetric.ExemplarSlice
			appended      bool
		)
		// Process the individual histogram
		if histogramType == "nhcb" {
			dps := histMetric.Histogram().DataPoints()
			before := dps.Len()
			prw.addNHCBDatapoint(dps, histogram, attrs, stats)
			if appended = dps.Len() > before; appended {
				exemplarSlice = dps.At(dps.Len() - 1).Exemplars()
			}
		} else {
			dps := histMetric.ExponentialHistogram().DataPoints()
			before := dps.Len()
			addExponentialHistogramDatapoint(dps, histogram, expLayout, attrs, stats)
			if appended = dps.Len() > before; appended {
				exemplarSlice = dps.At(dps.Len() - 1).Exemplars()
			}
		}

		// A dropped histogram has no data point of its own, so attaching here would land on one
		// built for an earlier series. Its exemplars stay in the map for a later one to claim.
		if !appended || !haveExemplars {
			continue
		}
		exemplars.CopyTo(exemplarSlice)
		stats.Exemplars += exemplars.Len()
		delete(exemplarMap, exemplarsKey)
		haveExemplars = false
	}
	if droppedGauge {
		droppedSeries.gaugeHistogram++
		prw.logDroppedSeries(ls, "gauge_histogram")
	} else if droppedFloat {
		droppedSeries.floatHistogram++
		prw.logDroppedSeries(ls, "float_histogram")
	}
	if len(ts.Histograms) > 0 && haveExemplars {
		if droppedGauge || droppedFloat {
			histogramSeriesAccepted[exemplarsKey] = true
		} else if _, exists := histogramSeriesAccepted[exemplarsKey]; !exists {
			histogramSeriesAccepted[exemplarsKey] = false
		}
	}
	return invalid
}

// setMetric append a new empty metric and assign the name, unit and description to it.
func setMetric(scope pmetric.ScopeMetrics, metricName, unit, description string) pmetric.Metric {
	metric := scope.Metrics().AppendEmpty()
	metric.SetName(metricName)
	metric.SetUnit(prometheus.UnitWordToUCUM(unit))
	metric.SetDescription(description)
	return metric
}

// parseJobAndInstance turns the job and instance labels service resource attributes.
// Following the specification at https://opentelemetry.io/docs/specs/otel/compatibility/prometheus_and_openmetrics/
func parseJobAndInstance(dest pcommon.Map, job, instance string) {
	if instance != "" {
		dest.PutStr("service.instance.id", instance)
	}
	if job != "" {
		if !metadata.ReceiverPrometheusRemoteWriteDisableJobSplitFeatureGate.IsEnabled() {
			parts := strings.Split(job, "/")
			if len(parts) == 2 {
				dest.PutStr("service.namespace", parts[0])
				dest.PutStr("service.name", parts[1])
				return
			}
		}
		dest.PutStr("service.name", job)
	}
}

// addNumberDatapoints adds the labels to the datapoints attributes.
func addNumberDatapoints(datapoints pmetric.NumberDataPointSlice, ls labels.Labels, ts *writev2.TimeSeries, stats *promremote.WriteResponseStats) {
	// Add samples from the timeseries
	attrs := extractAttributes(ls)
	for i := range ts.Samples {
		sample := &ts.Samples[i]
		dp := datapoints.AppendEmpty()
		dp.SetStartTimestamp(pcommon.Timestamp(sample.StartTimestamp * int64(time.Millisecond)))
		// Set timestamp in nanoseconds (Prometheus uses milliseconds)
		dp.SetTimestamp(pcommon.Timestamp(sample.Timestamp * int64(time.Millisecond)))
		dp.SetDoubleValue(sample.Value)

		attributes := dp.Attributes()
		attrs.CopyTo(attributes)
	}
	stats.Samples += len(ts.Samples)
}

// addExponentialHistogramDatapoint converts one exponential Native Histogram to an OTLP data
// point. layout must come from validateExponentialHistogram for the same histogram.
func addExponentialHistogramDatapoint(datapoints pmetric.ExponentialHistogramDataPointSlice, histogram *writev2.Histogram, layout exponentialHistogramLayout, attrs pcommon.Map, stats *promremote.WriteResponseStats) {
	// A stale marker carries no distribution: the specification ignores the remaining fields when
	// the sum is the stale NaN, so none of them are read.
	if value.IsStaleNaN(histogram.Sum) {
		dp := datapoints.AppendEmpty()
		dp.SetStartTimestamp(pcommon.Timestamp(histogram.StartTimestamp * int64(time.Millisecond)))
		dp.SetTimestamp(pcommon.Timestamp(histogram.Timestamp * int64(time.Millisecond)))
		dp.SetScale(histogram.Schema)
		dp.SetZeroThreshold(histogram.ZeroThreshold)
		dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
		attrs.CopyTo(dp.Attributes())
		stats.Histograms++
		return
	}

	dp := datapoints.AppendEmpty()
	dp.SetStartTimestamp(pcommon.Timestamp(histogram.StartTimestamp * int64(time.Millisecond)))
	dp.SetTimestamp(pcommon.Timestamp(histogram.Timestamp * int64(time.Millisecond)))
	dp.SetScale(histogram.Schema)
	dp.SetZeroThreshold(histogram.ZeroThreshold)

	dp.SetZeroCount(histogram.GetZeroCountInt())

	convertDeltaBuckets(histogram.PositiveSpans, histogram.PositiveDeltas, dp.Positive(), layout.positive)
	convertDeltaBuckets(histogram.NegativeSpans, histogram.NegativeDeltas, dp.Negative(), layout.negative)

	dp.SetCount(layout.count)
	// OTLP requires the sum to be zero when the count is.
	if layout.count > 0 {
		dp.SetSum(histogram.Sum)
	} else {
		dp.SetSum(0)
	}

	attrs.CopyTo(dp.Attributes())
	stats.Histograms++
}

// addPopulations sums bucket populations, reporting false if the total cannot be represented.
func addPopulations(values ...uint64) (uint64, bool) {
	var total uint64
	for _, v := range values {
		sum := total + v
		if sum < total {
			return 0, false
		}
		total = sum
	}
	return total, true
}

// sumDeltaPopulations accumulates a run of cumulative bucket deltas, rejecting negative
// populations and uint64 overflow. Float histograms are dropped before they reach this.
func sumDeltaPopulations(deltas []int64) (uint64, error) {
	var (
		bucket int64
		total  uint64
	)
	for _, delta := range deltas {
		bucket += delta
		if bucket < 0 {
			return 0, errors.New("histogram has negative counts")
		}
		sum := total + uint64(bucket)
		if sum < total {
			return 0, errors.New("bucket populations are too large to represent")
		}
		total = sum
	}
	return total, nil
}

// validateIntegerCount checks that an integer native histogram's wire Count is consistent with
// the total population across ZeroCount and all buckets (including ±Inf overflow buckets),
// matching Prometheus Histogram.Validate.
func validateIntegerCount(histogram *writev2.Histogram, total uint64) error {
	count := histogram.GetCountInt()
	if math.IsNaN(histogram.Sum) {
		if total > count {
			return fmt.Errorf("histogram count %d is less than bucket total %d", count, total)
		}
		return nil
	}
	if total != count {
		return fmt.Errorf("histogram count %d does not match bucket total %d", count, total)
	}
	return nil
}

// maxExponentialHistogramBuckets bounds the dense OTLP buckets one data point may expand into,
// across both ranges, since a few bytes of sparse span offsets can describe billions of them.
// A resource bound, not a spec value: 128KiB of bucket counts, still 2^64 of range at schema 8.
const maxExponentialHistogramBuckets = 16 * 1024

// unrepresentableBucketIndex is the first Prometheus bucket index with no OTLP equivalent. Empty
// spans saturate at it, since they carry an offset but no bucket.
const unrepresentableBucketIndex = math.MaxInt32 + 1

// maxExponentialHistogramBucketsPerRequest bounds what one request may expand into in total. The
// per-data-point limit does not bound a request on its own, because every data point stays in
// memory until the consumer takes the batch. 32MiB of bucket counts, 256 times the per-point limit.
const maxExponentialHistogramBucketsPerRequest = 4 * 1024 * 1024

// histogramBucketBudget is the share of maxExponentialHistogramBucketsPerRequest left in a request.
type histogramBucketBudget struct {
	remaining int64
	exhausted bool
}

// reserve claims the buckets one data point needs, reporting whether they were still available.
func (b *histogramBucketBudget) reserve(layout exponentialHistogramLayout) bool {
	needed := layout.positive.numBuckets + layout.negative.numBuckets
	if needed > b.remaining {
		b.exhausted = true
		return false
	}
	b.remaining -= needed
	return true
}

// exponentialHistogramLayout is the validated dense layout of both ranges of a histogram.
type exponentialHistogramLayout struct {
	positive bucketSpanLayout
	negative bucketSpanLayout
	count    uint64 // Count rebuilt from what the data point will hold
}

// bucketSpanLayout is the dense OTLP bucket range a validated span list expands into.
type bucketSpanLayout struct {
	hasBuckets bool   // false for an empty span list, and when every bucket overflows
	firstIndex int64  // Prometheus index of the first bucket within the overflow limit
	lastIndex  int64  // Prometheus index of the last bucket within the overflow limit
	numBuckets int64  // bucket_counts length; may exceed a 32-bit int before validation
	retained   uint64 // population of the buckets it keeps, leaving out the overflow bucket
	total      uint64 // population of all buckets in this range, including the overflow bucket
}

// otelOffset returns the OTLP offset of the layout, one below firstIndex: an OTLP offset
// addresses the lower bound of a bucket, a Prometheus index the upper bound.
func (l bucketSpanLayout) otelOffset() int32 {
	return int32(l.firstIndex - 1)
}

// exponentialHistogramFiniteLimit returns the highest Prometheus bucket index that maps to a finite
// OTLP bucket, the one holding MaxFloat64. The bucket above it is the Prometheus overflow bucket.
// See https://prometheus.io/docs/specs/native_histograms/#schema
func exponentialHistogramFiniteLimit(histogramSchema int32) int32 {
	return int32(math.Ldexp(1024, int(histogramSchema)))
}

// isFloatFlavored reports whether any of a histogram's counts arrived on the float side of its
// oneof. A count can be left unset on the wire, so the bucket lists decide it too.
func isFloatFlavored(histogram *writev2.Histogram) bool {
	if histogram.IsFloatHistogram() || len(histogram.PositiveCounts) > 0 || len(histogram.NegativeCounts) > 0 {
		return true
	}
	_, floatZero := histogram.GetZeroCount().(*writev2.Histogram_ZeroCountFloat)
	return floatZero
}

// validatePrometheusHistogram runs Prometheus' own Histogram.Validate / FloatHistogram.Validate
// against a wire histogram with a supported schema (-53 or -4..8).
func validatePrometheusHistogram(h *writev2.Histogram) error {
	if h.IsFloatHistogram() ||
		(h.Count == nil && (len(h.PositiveCounts) > 0 || len(h.NegativeCounts) > 0) && len(h.PositiveDeltas) == 0 && len(h.NegativeDeltas) == 0) {
		if len(h.PositiveDeltas) > 0 || len(h.NegativeDeltas) > 0 {
			return errors.New("histogram mixes integer and float bucket counts")
		}
		if h.Schema == -53 && h.GetZeroCountInt() != 0 {
			return errors.New("custom buckets: must have zero count of 0")
		}
		src := h
		if !h.IsFloatHistogram() {
			// Count oneof was left unset on the wire, but float bucket counts were provided.
			// Copy with a zero CountFloat so ToFloatHistogram reads the float bucket slices and zero count.
			fhCopy := *h
			fhCopy.Count = &writev2.Histogram_CountFloat{}
			src = &fhCopy
		}
		fh := src.ToFloatHistogram()
		if len(fh.CustomValues) == 0 {
			fh.CustomValues = nil
		}
		return fh.Validate()
	}

	if len(h.PositiveCounts) > 0 || len(h.NegativeCounts) > 0 {
		return errors.New("histogram mixes integer and float bucket counts")
	}
	if z, ok := h.GetZeroCount().(*writev2.Histogram_ZeroCountFloat); ok {
		if h.Schema == -53 && z.ZeroCountFloat != 0 {
			return errors.New("custom buckets: must have zero count of 0")
		}
		if z.ZeroCountFloat < 0 {
			return fmt.Errorf("zero bucket has observation count of %v: negative bucket count", z.ZeroCountFloat)
		}
	}
	ih := h.ToIntHistogram()
	if len(ih.CustomValues) == 0 {
		ih.CustomValues = nil
	}
	return ih.Validate()
}

// validateCustomBounds checks the bounds a custom bucket histogram carries. They become OTLP
// ExplicitBounds unchanged, so anything but a finite increasing sequence describes a bucket that
// can hold nothing.
func validateCustomBounds(bounds []float64) error {
	prev := math.Inf(-1)
	for i, bound := range bounds {
		if math.IsNaN(bound) || math.IsInf(bound, 0) {
			return fmt.Errorf("custom bound %d is %v, which is not a finite bound", i, bound)
		}
		if i > 0 && bound <= prev {
			return fmt.Errorf("custom bound %d is %v, which does not follow %v", i, bound, prev)
		}
		prev = bound
	}
	return nil
}

// nhcbBucketCount returns how many buckets a histogram's custom bounds separate: one ending at
// each bound, plus one above the last.
func nhcbBucketCount(histogram *writev2.Histogram) int {
	return len(histogram.CustomValues) + 1
}

// validateNHCB checks that the spans and deltas of a custom bucket histogram describe exactly the
// buckets its bounds separate, with populations a data point can hold, and that the wire Count
// is consistent with those populations (matching Prometheus Histogram.Validate).
func validateNHCB(histogram *writev2.Histogram) error {
	if len(histogram.NegativeSpans) > 0 || len(histogram.NegativeDeltas) > 0 {
		return errors.New("custom buckets have no negative range")
	}
	if histogram.GetZeroCountInt() != 0 || histogram.ZeroThreshold != 0 {
		return errors.New("custom buckets have no zero bucket")
	}
	total, err := sumDeltaPopulations(histogram.PositiveDeltas)
	if err != nil {
		return err
	}

	var described, dense int64
	for i, span := range histogram.PositiveSpans {
		if span.Offset < 0 {
			return fmt.Errorf("span %d has an offset of %d", i, span.Offset)
		}
		described += int64(span.Length)
		dense += int64(span.Offset) + int64(span.Length)
	}
	if values := int64(len(histogram.PositiveDeltas)); described != values {
		return fmt.Errorf("spans describe %d buckets, %d values provided", described, values)
	}
	if buckets := int64(nhcbBucketCount(histogram)); dense > buckets {
		return fmt.Errorf("spans reach past the %d buckets the bounds describe", buckets)
	}
	return validateIntegerCount(histogram, total)
}

// validateExponentialHistogram returns the dense layout the spans of an exponential Native
// Histogram expand into. An error means it cannot be translated. The caller checks the schema.
func validateExponentialHistogram(histogram *writev2.Histogram) (exponentialHistogramLayout, error) {
	finiteLimit := exponentialHistogramFiniteLimit(histogram.Schema)

	// Checked before the budget is reserved, so a histogram that is going to be dropped never
	// takes buckets a later valid one needs.
	positive, err := validateBucketSpanLayout(histogram.PositiveSpans, histogram.PositiveDeltas, finiteLimit)
	if err != nil {
		return exponentialHistogramLayout{}, fmt.Errorf("positive spans: %w", err)
	}
	negative, err := validateBucketSpanLayout(histogram.NegativeSpans, histogram.NegativeDeltas, finiteLimit)
	if err != nil {
		return exponentialHistogramLayout{}, fmt.Errorf("negative spans: %w", err)
	}

	// Both ranges live in one data point, so they share one budget.
	if positive.numBuckets+negative.numBuckets > maxExponentialHistogramBuckets {
		return exponentialHistogramLayout{}, fmt.Errorf(
			"spans expand to %d buckets, more than the maximum of %d",
			positive.numBuckets+negative.numBuckets, maxExponentialHistogramBuckets,
		)
	}

	// Validate wire count consistency against the full bucket population (including ±Inf overflow
	// buckets), matching Prometheus Histogram.Validate.
	wireTotal, ok := addPopulations(histogram.GetZeroCountInt(), positive.total, negative.total)
	if !ok {
		return exponentialHistogramLayout{}, errors.New("bucket populations are too large to represent")
	}
	if err := validateIntegerCount(histogram, wireTotal); err != nil {
		return exponentialHistogramLayout{}, err
	}

	// The compatibility specification derives OTLP Count from what the data point holds, not from
	// the count Prometheus sent. The two differ whenever an observation reaches no kept bucket,
	// which is the case for NaN and for overflow.
	// Safe against overflow: retained <= total for each side, and wireTotal already fit in uint64.
	count := histogram.GetZeroCountInt() + positive.retained + negative.retained

	return exponentialHistogramLayout{positive: positive, negative: negative, count: count}, nil
}

// validateBucketSpanLayout validates one bucket span list and computes the dense OTLP range it
// expands into. Per https://prometheus.io/docs/specs/native_histograms/#buckets only the first span
// may have a negative offset, and the span lengths must sum to the number of bucket values sent.
// A span of length zero produces no bucket but still shifts the spans that follow it.
//
// Offsets are untrusted int32 wire fields, so indexes are computed in int64 and the expansion is
// bounded here, before it can reach an allocation, a loop bound or a slice index.
func validateBucketSpanLayout(spans []writev2.BucketSpan, deltas []int64, finiteLimit int32) (bucketSpanLayout, error) {
	valueCount := len(deltas)

	var (
		layout      bucketSpanLayout
		nextIndex   int64 // index the next span's offset is relative to
		spanBuckets uint64
		valueIdx    int
		bucketCount int64 // deltas are cumulative, so this carries across spans
	)

	for spanIdx, span := range spans {
		if spanIdx > 0 && span.Offset < 0 {
			return bucketSpanLayout{}, fmt.Errorf("span number %d has negative offset %d", spanIdx+1, span.Offset)
		}

		start := nextIndex + int64(span.Offset)

		spanBuckets += uint64(span.Length)
		if spanBuckets > uint64(valueCount) {
			return bucketSpanLayout{}, fmt.Errorf("spans define more buckets than the %d bucket values provided", valueCount)
		}

		nextIndex = start + int64(span.Length)
		if span.Length == 0 {
			// An empty span produces no bucket, so its index need not be representable. Saturating
			// keeps a run of them inside int64; a bucket built on one is rejected below anyway.
			nextIndex = min(nextIndex, unrepresentableBucketIndex)
			continue
		}
		// Only the bucket directly above the finite range is the +Inf overflow bucket, and the
		// specification forbids using anything past it. Rejecting here also keeps every index
		// well inside int64, since offsets after the first span only ever move forwards.
		if nextIndex-1 > int64(finiteLimit)+1 {
			return bucketSpanLayout{}, fmt.Errorf("bucket index %d is past the overflow bucket at %d", nextIndex-1, finiteLimit+1)
		}

		// Reading the deltas on this pass drops a histogram no data point can hold before one is
		// built for it. A bucket is kept when its index is inside the finite range, which is known
		// here because indexes only move forwards.
		for i := uint32(0); i < span.Length; i++ {
			bucketCount += deltas[valueIdx]
			valueIdx++
			if bucketCount < 0 {
				return bucketSpanLayout{}, fmt.Errorf("bucket %d holds a negative population of %d", valueIdx, bucketCount)
			}
			// Written out rather than calling addPopulations, which costs noticeably more in a
			// loop that runs once per bucket.
			total := layout.total + uint64(bucketCount)
			if total < layout.total {
				return bucketSpanLayout{}, errors.New("bucket populations are too large to represent")
			}
			layout.total = total
			if start+int64(i) > int64(finiteLimit) {
				continue
			}
			layout.retained += uint64(bucketCount)
		}

		// The overflow bucket itself is consumed but dropped, so it must not widen the range.
		last := min(nextIndex-1, int64(finiteLimit))
		if start > last {
			continue
		}
		if !layout.hasBuckets {
			if start-1 < math.MinInt32 {
				return bucketSpanLayout{}, fmt.Errorf("bucket index %d cannot be expressed as an OTLP offset", start)
			}
			layout.hasBuckets = true
			layout.firstIndex = start
		}
		layout.lastIndex = last
	}

	if spanBuckets != uint64(valueCount) {
		return bucketSpanLayout{}, fmt.Errorf("spans define %d bucket values, %d provided", spanBuckets, valueCount)
	}
	if !layout.hasBuckets {
		return layout, nil
	}

	// The two ranges share one limit, so it is taken once in validateExponentialHistogram.
	layout.numBuckets = layout.lastIndex - layout.firstIndex + 1

	return layout, nil
}

// convertDeltaBuckets converts Prometheus spans and deltas to OTLP bucket counts. Deltas are
// cumulative: 1,2,-2 means counts of 1,3,1. layout must come from validateBucketSpanLayout for
// the same spans.
func convertDeltaBuckets(spans []writev2.BucketSpan, deltas []int64, dest pmetric.ExponentialHistogramDataPointBuckets, layout bucketSpanLayout) {
	buckets := prepareBuckets(dest, layout)

	var (
		bucketIdx   int
		bucketCount int64
		nextIndex   int64
		nextAppend  = layout.firstIndex // no gap before the first bucket, the OTLP offset places it
	)

	for _, span := range spans {
		start := nextIndex + int64(span.Offset)
		// A zero length span appends nothing but still shifts the spans after it.
		nextIndex = start + int64(span.Length)

		for i := uint32(0); i < span.Length; i++ {
			// Deltas are cumulative, so dropped buckets still have to be accumulated.
			bucketCount += deltas[bucketIdx]
			bucketIdx++

			index := start + int64(i)
			if !layout.hasBuckets || index > layout.lastIndex {
				continue
			}
			nextAppend = appendGap(buckets, nextAppend, index)
			buckets.Append(uint64(bucketCount))
		}
	}
}

// prepareBuckets sets the OTLP offset and reserves exactly what the validated layout needs.
func prepareBuckets(dest pmetric.ExponentialHistogramDataPointBuckets, layout bucketSpanLayout) pcommon.UInt64Slice {
	buckets := dest.BucketCounts()
	if layout.hasBuckets {
		dest.SetOffset(layout.otelOffset())
		buckets.EnsureCapacity(int(layout.numBuckets)) // bounded by validateExponentialHistogram
	}
	return buckets
}

// appendGap fills the empty buckets before index and returns where the next bucket goes. Gaps are
// only filled ahead of a bucket that is actually appended, so a trailing gap costs nothing and the
// iteration count is bounded by the layout, not by the offsets on the wire.
func appendGap(buckets pcommon.UInt64Slice, nextAppend, index int64) int64 {
	for ; nextAppend < index; nextAppend++ {
		buckets.Append(0)
	}
	return index + 1
}

// extractAttributes returns metric data point attributes, excluding job, instance, metric name, all
// otel_scope_* labels, and labels with an empty value, which the Prometheus data model treats as
// absent.
func extractAttributes(ls labels.Labels) pcommon.Map {
	attrs := pcommon.NewMap()
	// An upper bound: job, instance, the metric name and labels with an empty value all drop out.
	attrs.EnsureCapacity(ls.Len() - 3)
	ls.Range(func(l labels.Label) {
		if l.Value == "" {
			// An empty label value is not copied to an attribute: the Prometheus data model treats it
			// as an absent label, and the Prometheus/OTLP compatibility spec excludes such labels
			// from the metric labels that become data point attributes.
			// Ref: https://opentelemetry.io/docs/specs/otel/compatibility/prometheus_and_openmetrics/
			return
		}
		if l.Name != "instance" && l.Name != "job" && // Become resource attributes
			l.Name != model.MetricNameLabel && // Becomes metric name
			!strings.HasPrefix(l.Name, "otel_scope_") { // Become instrumentation scope fields
			attrs.PutStr(l.Name, l.Value)
		}
	})
	return attrs
}

// extractScopeInfo extracts all otel_scope_* labels into a scopeInfo per the Prometheus/OTLP compatibility spec.
// Falls back to receiver build info when otel_scope_name is absent or empty, since an empty label value is
// the same as an absent label in the Prometheus data model.
func (prw *prometheusRemoteWriteReceiver) extractScopeInfo(ls labels.Labels) scopeInfo {
	si := scopeInfo{
		Name:    prw.settings.BuildInfo.Description,
		Version: prw.settings.BuildInfo.Version,
	}

	ls.Range(func(l labels.Label) {
		if l.Value == "" {
			// An empty label value means an absent label, so it sets no scope field: an absent
			// otel_scope_name falls back to the build info above.
			return
		}
		switch l.Name {
		case "otel_scope_name":
			si.Name = l.Value
		case "otel_scope_version":
			si.Version = l.Value
		case "otel_scope_schema_url":
			si.SchemaURL = l.Value
		default:
			// A label named exactly otel_scope_ leaves no key once the prefix is stripped, and an
			// empty attribute key cannot be emitted, so the label is dropped like an empty value.
			if attrKey, ok := strings.CutPrefix(l.Name, "otel_scope_"); ok && attrKey != "" {
				si.scopeAttrs = append(si.scopeAttrs, attribute{Key: attrKey, Value: l.Value})
			}
		}
	})

	return si
}

func applyScopeInfo(sm pmetric.ScopeMetrics, si scopeInfo) {
	sm.Scope().SetName(si.Name)
	sm.Scope().SetVersion(si.Version)
	sm.SetSchemaUrl(si.SchemaURL)
	for _, kv := range si.scopeAttrs {
		sm.Scope().Attributes().PutStr(kv.Key, kv.Value)
	}
}

// addNHCBDatapoint converts a single Native Histogram Custom Buckets (NHCB) to OpenTelemetry histogram datapoints
func (*prometheusRemoteWriteReceiver) addNHCBDatapoint(datapoints pmetric.HistogramDataPointSlice, histogram *writev2.Histogram, attrs pcommon.Map, stats *promremote.WriteResponseStats) {
	// A stale marker records that the series stopped, so it carries no distribution and the
	// spans and deltas that would describe one are left unread.
	if value.IsStaleNaN(histogram.Sum) {
		dp := datapoints.AppendEmpty()
		dp.SetStartTimestamp(pcommon.Timestamp(histogram.StartTimestamp * int64(time.Millisecond)))
		dp.SetTimestamp(pcommon.Timestamp(histogram.Timestamp * int64(time.Millisecond)))
		dp.SetFlags(pmetric.DefaultDataPointFlags.WithNoRecordedValue(true))
		dp.ExplicitBounds().FromRaw(histogram.CustomValues)
		dp.BucketCounts().FromRaw(make([]uint64, nhcbBucketCount(histogram)))
		attrs.CopyTo(dp.Attributes())
		stats.Histograms++
		return
	}

	// validateNHCB has checked that every population is non-negative and that their total fits.
	bucketCounts := convertNHCBBuckets(histogram)
	count, _ := addPopulations(bucketCounts...)

	dp := datapoints.AppendEmpty()
	dp.SetStartTimestamp(pcommon.Timestamp(histogram.StartTimestamp * int64(time.Millisecond)))
	dp.SetTimestamp(pcommon.Timestamp(histogram.Timestamp * int64(time.Millisecond)))

	// The count is the bucket total, not the one that arrived: an observation of NaN raises that
	// one without landing in a bucket.
	dp.SetCount(count)
	// OTLP requires the sum to be zero when the count is.
	if count > 0 {
		dp.SetSum(histogram.Sum)
	} else {
		dp.SetSum(0)
	}

	dp.ExplicitBounds().FromRaw(histogram.CustomValues)
	dp.BucketCounts().FromRaw(bucketCounts)

	attrs.CopyTo(dp.Attributes())
	stats.Histograms++
}

// convertNHCBBuckets converts NHCB bucket data to OpenTelemetry bucket counts. validateNHCB has
// already ruled out the shapes the checks below catch, which stand in case it misses one.
func convertNHCBBuckets(histogram *writev2.Histogram) []uint64 {
	bucketCounts := make([]uint64, nhcbBucketCount(histogram))

	// NHCB uses the positive bucket list and spans for all buckets
	if len(histogram.PositiveSpans) == 0 {
		return bucketCounts
	}

	// Values are deltas between buckets. Float flavored histograms are dropped earlier.
	bucketIdx := 0
	bucketCount := int64(0)
	deltaIdx := 0

	for _, span := range histogram.PositiveSpans {
		// Skip empty buckets based on offset
		bucketIdx += int(span.Offset)

		// Fill buckets for this span
		for i := uint32(0); i < span.Length && bucketIdx < len(bucketCounts) && deltaIdx < len(histogram.PositiveDeltas); i++ {
			bucketCount += histogram.PositiveDeltas[deltaIdx]
			deltaIdx++

			if bucketIdx >= 0 && bucketIdx < len(bucketCounts) {
				bucketCounts[bucketIdx] = uint64(bucketCount)
			}
			bucketIdx++
		}
	}

	return bucketCounts
}
