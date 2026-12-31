// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package zipkinreceiver

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jaegertracing/jaeger-idl/thrift-gen/zipkincore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"

	zipkin2 "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/zipkin/zipkinthriftconverter"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/zipkinreceiver/internal/metadata"
)

const (
	zipkinV2Single      = "../../pkg/translator/zipkin/zipkinv2/testdata/zipkin_v2_single.json"
	zipkinV2NoTimestamp = "../../pkg/translator/zipkin/zipkinv2/testdata/zipkin_v2_notimestamp.json"
	zipkinV1SingleBatch = "../../pkg/translator/zipkin/zipkinv1/testdata/zipkin_v1_single_batch.json"
)

func TestNew(t *testing.T) {
	type args struct {
		address      string
		nextConsumer consumer.Traces
	}
	tests := []struct {
		name    string
		args    args
		wantErr error
	}{
		{
			name: "happy path",
			args: args{
				nextConsumer: consumertest.NewNop(),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serverConfig := confighttp.NewDefaultServerConfig()
			serverConfig.NetAddr = confignet.AddrConfig{
				Transport: "tcp",
				Endpoint:  tt.args.address,
			}
			cfg := &Config{
				ServerConfig: serverConfig,
			}
			got, err := newReceiver(cfg, tt.args.nextConsumer, receivertest.NewNopSettings(metadata.Type))
			require.Equal(t, tt.wantErr, err)
			if tt.wantErr == nil {
				require.NotNil(t, got)
			} else {
				require.Nil(t, got)
			}
		})
	}
}

func TestZipkinReceiverPortAlreadyInUse(t *testing.T) {
	l, err := net.Listen("tcp", "localhost:")
	require.NoError(t, err, "failed to open a port: %v", err)
	defer l.Close()
	_, portStr, err := net.SplitHostPort(l.Addr().String())
	require.NoError(t, err, "failed to split listener address: %v", err)
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "localhost:" + portStr,
	}
	cfg := &Config{
		ServerConfig: serverConfig,
	}
	traceReceiver, err := newReceiver(cfg, consumertest.NewNop(), receivertest.NewNopSettings(metadata.Type))
	require.NoError(t, err, "Failed to create receiver: %v", err)
	err = traceReceiver.Start(t.Context(), componenttest.NewNopHost())
	require.Error(t, err)
}

func TestConvertSpansToTraceSpans_json(t *testing.T) {
	// Using Adrian Cole's sample at https://gist.github.com/adriancole/e8823c19dfed64e2eb71
	blob, err := os.ReadFile("./testdata/sample1.json")
	require.NoError(t, err, "Failed to read sample JSON file: %v", err)
	zi := newTestZipkinReceiver()
	reqs, err := zi.v2ToTraceSpans(blob, nil)
	require.NoError(t, err, "Failed to parse convert Zipkin spans in JSON to Trace spans: %v", err)

	require.Equal(t, 1, reqs.ResourceSpans().Len(), "Expecting only one request since all spans share same node/localEndpoint: %v", reqs.ResourceSpans().Len())

	req := reqs.ResourceSpans().At(0)
	sn, _ := req.Resource().Attributes().Get("service.name")
	assert.Equal(t, "frontend", sn.Str())

	// Expecting 9 non-nil spans
	require.Equal(t, 9, reqs.SpanCount(), "Incorrect non-nil spans count")
}

func TestStartTraceReception(t *testing.T) {
	tests := []struct {
		name    string
		host    component.Host
		wantErr bool
	}{
		{
			name:    "nil_host",
			wantErr: true,
		},
		{
			name: "valid_host",
			host: componenttest.NewNopHost(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.TracesSink)
			serverConfig := confighttp.NewDefaultServerConfig()
			serverConfig.NetAddr = confignet.AddrConfig{
				Transport: "tcp",
				Endpoint:  "localhost:0",
			}
			cfg := &Config{
				ServerConfig: serverConfig,
			}
			zr, err := newReceiver(cfg, sink, receivertest.NewNopSettings(metadata.Type))
			require.NoError(t, err)
			require.NotNil(t, zr)

			err = zr.Start(t.Context(), tt.host)
			assert.Equal(t, tt.wantErr, err != nil)
			if !tt.wantErr {
				require.NoError(t, zr.Shutdown(t.Context()))
			}
		})
	}
}

func TestReceiverContentTypes(t *testing.T) {
	tests := []struct {
		endpoint string
		content  string
		encoding string
		bodyFn   func() ([]byte, error)
	}{
		{
			endpoint: "/api/v1/spans",
			content:  "application/json",
			encoding: "gzip",
			bodyFn: func() ([]byte, error) {
				return os.ReadFile(zipkinV1SingleBatch)
			},
		},

		{
			endpoint: "/api/v1/spans",
			content:  "application/x-thrift",
			encoding: "gzip",
			bodyFn:   thriftExample,
		},

		{
			endpoint: "/api/v2/spans",
			content:  "application/json",
			encoding: "gzip",
			bodyFn: func() ([]byte, error) {
				return os.ReadFile(zipkinV2Single)
			},
		},

		{
			endpoint: "/api/v2/spans",
			content:  "application/json",
			encoding: "zlib",
			bodyFn: func() ([]byte, error) {
				return os.ReadFile(zipkinV2Single)
			},
		},

		{
			endpoint: "/api/v2/spans",
			content:  "application/json",
			encoding: "",
			bodyFn: func() ([]byte, error) {
				return os.ReadFile(zipkinV2Single)
			},
		},
	}

	for _, test := range tests {
		name := fmt.Sprintf("%v %v %v", test.endpoint, test.content, test.encoding)
		t.Run(name, func(t *testing.T) {
			body, err := test.bodyFn()
			require.NoError(t, err, "Failed to generate test body: %v", err)

			var requestBody *bytes.Buffer
			switch test.encoding {
			case "":
				requestBody = bytes.NewBuffer(body)
			case "zlib":
				requestBody, err = compressZlib(body)
			case "gzip":
				requestBody, err = compressGzip(body)
			}
			require.NoError(t, err)

			r := httptest.NewRequest(http.MethodPost, test.endpoint, requestBody)
			r.Header.Add("content-type", test.content)
			r.Header.Add("content-encoding", test.encoding)

			next := new(consumertest.TracesSink)
			serverConfig := confighttp.NewDefaultServerConfig()
			serverConfig.NetAddr = confignet.AddrConfig{
				Transport: "tcp",
				Endpoint:  "",
			}
			cfg := &Config{
				ServerConfig: serverConfig,
			}
			zr, err := newReceiver(cfg, next, receivertest.NewNopSettings(metadata.Type))
			require.NoError(t, err)

			req := httptest.NewRecorder()
			zr.ServeHTTP(req, r)
			require.Equal(t, 202, req.Code)

			assert.Eventually(t, func() bool {
				allTraces := next.AllTraces()
				return len(allTraces) != 0
			}, 2*time.Second, 10*time.Millisecond)
		})
	}
}

func TestReceiverInvalidContentType(t *testing.T) {
	body := `{ invalid json `

	r := httptest.NewRequest(http.MethodPost, "/api/v2/spans",
		bytes.NewBuffer([]byte(body)))
	r.Header.Add("content-type", "application/json")

	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "",
	}
	cfg := &Config{
		ServerConfig: serverConfig,
	}
	zr, err := newReceiver(cfg, consumertest.NewNop(), receivertest.NewNopSettings(metadata.Type))
	require.NoError(t, err)

	req := httptest.NewRecorder()
	zr.ServeHTTP(req, r)

	require.Equal(t, 400, req.Code)
	require.Equal(t, "invalid character 'i' looking for beginning of object key string\n", req.Body.String())
}

func TestReceiverBodyReadError(t *testing.T) {
	body, err := os.ReadFile(zipkinV2Single)
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		err  error
		code int
	}{
		{"read error", io.ErrUnexpectedEOF, http.StatusBadRequest},
		{"body limit exceeded", &http.MaxBytesError{Limit: int64(len(body))}, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &consumertest.TracesSink{}
			zr, err := newReceiver(&Config{}, sink, receivertest.NewNopSettings(metadata.Type))
			require.NoError(t, err)

			r := httptest.NewRequest(http.MethodPost, "/api/v2/spans", io.MultiReader(bytes.NewReader(body), iotest.ErrReader(tc.err)))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			zr.ServeHTTP(w, r)

			assert.Equal(t, tc.code, w.Code)
			assert.Empty(t, sink.AllTraces())
		})
	}

	t.Run("max bytes reader", func(t *testing.T) {
		sink := &consumertest.TracesSink{}
		zr, err := newReceiver(&Config{}, sink, receivertest.NewNopSettings(metadata.Type))
		require.NoError(t, err)

		r := httptest.NewRequest(http.MethodPost, "/api/v2/spans", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.Body = http.MaxBytesReader(w, r.Body, 10)
		zr.ServeHTTP(w, r)

		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Empty(t, sink.AllTraces())
	})
}

// With empty compression_algorithms, the receiver decompresses bodies itself and must bound them.
func TestServerBoundsDecompressedBodyWithoutConfighttpDecompression(t *testing.T) {
	small, err := os.ReadFile(zipkinV2Single)
	require.NoError(t, err)
	// Valid JSON that is mostly whitespace, so it compresses to a few KiB.
	large := append(append([]byte("["), bytes.Repeat([]byte(" "), 1<<20)...), ']')

	for _, tc := range []struct {
		name     string
		encoding string
		compress func([]byte) (*bytes.Buffer, error)
		body     []byte
		code     int
	}{
		{"gzip within limit", "gzip", compressGzip, small, http.StatusAccepted},
		{"zlib within limit", "zlib", compressZlib, small, http.StatusAccepted},
		{"gzip over limit", "gzip", compressGzip, large, http.StatusRequestEntityTooLarge},
		{"zlib over limit", "zlib", compressZlib, large, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compressed, err := tc.compress(tc.body)
			require.NoError(t, err)

			cfg := &Config{ServerConfig: confighttp.NewDefaultServerConfig()}
			cfg.ServerConfig.CompressionAlgorithms = []string{}
			cfg.ServerConfig.MaxRequestBodySize = 64 * 1024
			require.Less(t, compressed.Len(), int(cfg.ServerConfig.MaxRequestBodySize))

			sink := &consumertest.TracesSink{}
			settings := receivertest.NewNopSettings(metadata.Type)
			zr, err := newReceiver(cfg, sink, settings)
			require.NoError(t, err)
			server, err := cfg.ServerConfig.ToServer(t.Context(), nil, settings.TelemetrySettings, zr)
			require.NoError(t, err)

			r := httptest.NewRequest(http.MethodPost, "/api/v2/spans", compressed)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Content-Encoding", tc.encoding)
			w := httptest.NewRecorder()
			server.Handler.ServeHTTP(w, r)

			assert.Equal(t, tc.code, w.Code)
			if tc.code != http.StatusAccepted {
				assert.Empty(t, sink.AllTraces())
			}
		})
	}
}

func TestServerRejectsGzipChecksumError(t *testing.T) {
	body, err := os.ReadFile(zipkinV2Single)
	require.NoError(t, err)
	compressed, err := compressGzip(body)
	require.NoError(t, err)
	// Corrupt the CRC32 in the gzip trailer while leaving the JSON intact.
	compressed.Bytes()[compressed.Len()-8] ^= 1

	sink := &consumertest.TracesSink{}
	cfg := &Config{ServerConfig: confighttp.NewDefaultServerConfig()}
	settings := receivertest.NewNopSettings(metadata.Type)
	zr, err := newReceiver(cfg, sink, settings)
	require.NoError(t, err)
	server, err := cfg.ServerConfig.ToServer(t.Context(), nil, settings.TelemetrySettings, zr)
	require.NoError(t, err)

	r := httptest.NewRequest(http.MethodPost, "/api/v2/spans", compressed)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Content-Encoding", "gzip")
	w := httptest.NewRecorder()
	server.Handler.ServeHTTP(w, r)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Empty(t, sink.AllTraces())
}

func TestReceiverUnmarshalErrorEndsTracesOp(t *testing.T) {
	for _, tc := range []struct {
		name        string
		path        string
		contentType string
		body        string
	}{
		{
			name:        "v1 invalid json",
			path:        "/api/v1/spans",
			contentType: "application/json",
			body:        "invalid-json",
		},
		{
			name:        "v2 invalid json",
			path:        "/api/v2/spans",
			contentType: "application/json",
			body:        "invalid-json",
		},
		{
			name:        "v2 invalid protobuf",
			path:        "/api/v2/spans",
			contentType: "application/x-protobuf",
			body:        "invalid-protobuf",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt := componenttest.NewTelemetry()
			defer func() {
				require.NoError(t, tt.Shutdown(t.Context()))
			}()

			sink := &consumertest.TracesSink{}
			settings := receiver.Settings{
				ID:                component.NewID(metadata.Type),
				TelemetrySettings: tt.NewTelemetrySettings(),
				BuildInfo:         component.NewDefaultBuildInfo(),
			}
			zr, err := newReceiver(&Config{}, sink, settings)
			require.NoError(t, err)

			r := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			r.Header.Set("Content-Type", tc.contentType)
			w := httptest.NewRecorder()
			zr.ServeHTTP(w, r)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Empty(t, sink.AllTraces())
			ended := tt.SpanRecorder.Ended()
			require.Len(t, ended, 1)
			assert.NotEmpty(t, ended[0].Status().Description)
		})
	}
}

func TestReceiverConsumerError(t *testing.T) {
	body, err := os.ReadFile(zipkinV2Single)
	require.NoError(t, err)

	r := httptest.NewRequest(http.MethodPost, "/api/v2/spans", bytes.NewBuffer(body))
	r.Header.Add("content-type", "application/json")

	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "localhost:9411",
	}
	cfg := &Config{
		ServerConfig: serverConfig,
	}
	zr, err := newReceiver(cfg, consumertest.NewErr(errors.New("consumer error")), receivertest.NewNopSettings(metadata.Type))
	require.NoError(t, err)

	req := httptest.NewRecorder()
	zr.ServeHTTP(req, r)

	require.Equal(t, 500, req.Code)
	require.Equal(t, "\"Internal Server Error\"", req.Body.String())
}

func TestReceiverConsumerPermanentError(t *testing.T) {
	body, err := os.ReadFile(zipkinV2Single)
	require.NoError(t, err)

	r := httptest.NewRequest(http.MethodPost, "/api/v2/spans", bytes.NewBuffer(body))
	r.Header.Add("content-type", "application/json")

	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "localhost:9411",
	}
	cfg := &Config{
		ServerConfig: serverConfig,
	}
	zr, err := newReceiver(cfg, consumertest.NewErr(consumererror.NewPermanent(errors.New("consumer error"))), receivertest.NewNopSettings(metadata.Type))
	require.NoError(t, err)

	req := httptest.NewRecorder()
	zr.ServeHTTP(req, r)

	require.Equal(t, 400, req.Code)
	require.Equal(t, "\"Bad Request\"", req.Body.String())
}

func thriftExample() ([]byte, error) {
	now := time.Now().Unix()
	zSpans := []*zipkincore.Span{
		{
			TraceID: 1,
			Name:    "test",
			ID:      2,
			BinaryAnnotations: []*zipkincore.BinaryAnnotation{
				{
					Key:   "http.path",
					Value: []byte("/"),
				},
			},
			Timestamp: &now,
		},
	}

	return zipkin2.SerializeThrift(context.TODO(), zSpans)
}

func compressGzip(body []byte) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)

	_, err := zw.Write(body)
	if err != nil {
		return nil, err
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}

	return &buf, nil
}

func compressZlib(body []byte) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)

	_, err := zw.Write(body)
	if err != nil {
		return nil, err
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}

	return &buf, nil
}

func TestConvertSpansToTraceSpans_JSONWithoutServiceName(t *testing.T) {
	blob, err := os.ReadFile("./testdata/sample2.json")
	require.NoError(t, err, "Failed to read sample JSON file: %v", err)
	zi := newTestZipkinReceiver()
	reqs, err := zi.v2ToTraceSpans(blob, nil)
	require.NoError(t, err, "Failed to parse convert Zipkin spans in JSON to Trace spans: %v", err)

	require.Equal(t, 1, reqs.ResourceSpans().Len(), "Expecting only one request since all spans share same node/localEndpoint: %v", reqs.ResourceSpans().Len())

	// Expecting 1 non-nil spans
	require.Equal(t, 1, reqs.SpanCount(), "Incorrect non-nil spans count")
}

func TestConvertSpansToTraceSpans_JSONWithSimpleError(t *testing.T) {
	blob, err := os.ReadFile("./testdata/sample3.json")
	require.NoError(t, err, "Failed to read sample JSON file: %v", err)
	zi := newTestZipkinReceiver()
	reqs, err := zi.v2ToTraceSpans(blob, nil)
	require.NoError(t, err, "Failed to parse convert Zipkin spans in JSON to Trace spans: %v", err)

	require.Equal(t, 1, reqs.ResourceSpans().Len(), "Expecting only one request since all spans share same node/localEndpoint: %v", reqs.ResourceSpans().Len())

	// Expecting 1 non-nil spans
	require.Equal(t, 1, reqs.SpanCount(), "Incorrect non-nil spans count")

	require.Equal(t, ptrace.StatusCodeError, reqs.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Status().Code())

	_, exists := reqs.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes().Get("error")
	require.False(t, exists, "Error attribute should be removed when error is simply set to \"true\".")
}

func TestConvertSpansToTraceSpans_JSONWithErrorMessage(t *testing.T) {
	blob, err := os.ReadFile("./testdata/sample4.json")
	require.NoError(t, err, "Failed to read sample JSON file: %v", err)
	zi := newTestZipkinReceiver()
	reqs, err := zi.v2ToTraceSpans(blob, nil)
	require.NoError(t, err, "Failed to parse convert Zipkin spans in JSON to Trace spans: %v", err)

	require.Equal(t, 1, reqs.ResourceSpans().Len(), "Expecting only one request since all spans share same node/localEndpoint: %v", reqs.ResourceSpans().Len())

	// Expecting 1 non-nil spans
	require.Equal(t, 1, reqs.SpanCount(), "Incorrect non-nil spans count")

	require.Equal(t, ptrace.StatusCodeError, reqs.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Status().Code(),
		"Error code should be set to the proper error status since the trace had an error tag.")

	errorMessage, exists := reqs.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes().Get("error")
	require.True(t, exists, "Given span should have an error attribute with the received span's error message.")
	require.Equal(t, "Non-basic error message", errorMessage.AsString(), "Error message should be retained in the span.")
}

func TestReceiverConvertsStringsToTypes(t *testing.T) {
	body, err := os.ReadFile(zipkinV2Single)
	require.NoError(t, err, "Failed to read sample JSON file: %v", err)

	r := httptest.NewRequest(http.MethodPost, "/api/v2/spans", bytes.NewBuffer(body))
	r.Header.Add("content-type", "application/json")

	next := new(consumertest.TracesSink)
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "",
	}
	cfg := &Config{
		ServerConfig:    serverConfig,
		ParseStringTags: true,
	}
	zr, err := newReceiver(cfg, next, receivertest.NewNopSettings(metadata.Type))
	require.NoError(t, err)

	req := httptest.NewRecorder()
	zr.ServeHTTP(req, r)
	require.Equal(t, 202, req.Code)

	require.Eventually(t, func() bool {
		allTraces := next.AllTraces()
		return len(allTraces) != 0
	}, 2*time.Second, 10*time.Millisecond)

	td := next.AllTraces()[0]
	span := td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)

	expected := map[string]any{
		"cache_hit":                 true,
		"ping_count":                int64(25),
		"timeout":                   12.3,
		"clnt/finagle.version":      "6.45.0",
		"http.path":                 "/api",
		"http.response.status_code": int64(500),
		"network.local.address":     "7::80:807f",
		"service.peer.name":         "backend",
		"network.peer.address":      "192.168.99.101",
		"net.peer.port":             int64(9000),
	}

	assert.Equal(t, expected, span.Attributes().AsRaw())
}

func TestFromBytesWithNoTimestamp(t *testing.T) {
	noTimestampBytes, err := os.ReadFile(zipkinV2NoTimestamp)
	require.NoError(t, err, "Failed to read sample JSON file: %v", err)

	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "",
	}
	cfg := &Config{
		ServerConfig:    serverConfig,
		ParseStringTags: true,
	}
	zi, err := newReceiver(cfg, consumertest.NewNop(), receivertest.NewNopSettings(metadata.Type))
	require.NoError(t, err)

	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/json")

	// under the hood this calls V2SpansToInternalTraces, the
	// method we want to test, and this is a better end to end
	// representation of what happens for the notimestamp case.
	traces, err := zi.v2ToTraceSpans(noTimestampBytes, hdr)
	if err != nil {
		t.Errorf("Unexpected error: %v", err)
		return
	}

	gs := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0)
	assert.NotNil(t, gs.StartTimestamp)
	assert.NotNil(t, gs.EndTimestamp)

	// missing timestamp and duration in the incoming zipkin v2 json
	// are handled and converted to unix time zero in the internal span
	// format.
	fakeStartTimestamp := gs.StartTimestamp().AsTime().UnixNano()
	assert.Equal(t, int64(0), fakeStartTimestamp)

	fakeEndTimestamp := gs.StartTimestamp().AsTime().UnixNano()
	assert.Equal(t, int64(0), fakeEndTimestamp)

	wasAbsent, mapContainedKey := gs.Attributes().Get("otel.zipkin.absentField.startTime")
	assert.True(t, mapContainedKey)
	assert.True(t, wasAbsent.Bool())
}
