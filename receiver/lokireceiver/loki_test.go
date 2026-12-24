// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lokireceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/lokireceiver"

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gogo/protobuf/proto"
	"github.com/golang/snappy"
	"github.com/grafana/loki/pkg/push"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configgrpc"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/lokireceiver/internal/metadata"
)

func sendToCollector(endpoint, contentType, contentEncoding string, body []byte) error {
	var buf bytes.Buffer

	switch contentEncoding {
	case "":
		buf = *bytes.NewBuffer(body)
	case "snappy":
		if contentType == jsonContentType {
			buf = *bytes.NewBuffer(body)
		} else {
			data := snappy.Encode(nil, body)
			buf = *bytes.NewBuffer(data)
		}
	case "gzip":
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write(body); err != nil {
			return err
		}
		if err := zw.Close(); err != nil {
			return err
		}
	case "deflate":
		fw := zlib.NewWriter(&buf)
		if _, err := fw.Write(body); err != nil {
			return nil
		}
		if err := fw.Close(); err != nil {
			return err
		}
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, &buf)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Content-Encoding", contentEncoding)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}

	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("failed to upload logs; HTTP status code: %d", resp.StatusCode)
	}
	return nil
}

func startGRPCServer(t *testing.T) (*grpc.ClientConn, *consumertest.LogsSink) {
	config := &Config{
		Protocols: Protocols{
			GRPC: &configgrpc.ServerConfig{
				NetAddr: confignet.AddrConfig{
					Endpoint:  "localhost:0",
					Transport: confignet.TransportTypeTCP,
				},
			},
		},
		KeepTimestamp: true,
	}
	sink := new(consumertest.LogsSink)

	set := receivertest.NewNopSettings(metadata.Type)
	lr, err := newLokiReceiver(config, sink, set)
	require.NoError(t, err)

	ctx := t.Context()

	require.NoError(t, lr.Start(ctx, componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, lr.Shutdown(context.WithoutCancel(ctx)))
	})

	conn, err := grpc.NewClient(lr.grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	return conn, sink
}

func startHTTPServer(t *testing.T) (string, *consumertest.LogsSink) {
	httpServerConfig := confighttp.NewDefaultServerConfig()
	httpServerConfig.NetAddr = confignet.AddrConfig{
		Transport: confignet.TransportTypeTCP,
		Endpoint:  "localhost:0",
	}
	config := &Config{
		Protocols: Protocols{
			HTTP: &httpServerConfig,
		},
		KeepTimestamp: true,
	}
	sink := new(consumertest.LogsSink)

	set := receivertest.NewNopSettings(metadata.Type)
	lr, err := newLokiReceiver(config, sink, set)
	require.NoError(t, err)

	ctx := t.Context()

	require.NoError(t, lr.Start(ctx, componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, lr.Shutdown(context.WithoutCancel(ctx)))
	})

	return lr.httpAddr, sink
}

func TestSendingProtobufPushRequestToHTTPEndpoint(t *testing.T) {
	tests := []struct {
		name            string
		contentEncoding string
		contentType     string
		body            *push.PushRequest
		expected        plog.Logs
		err             error
	}{
		{
			name:            "Sending contentEncoding=\"snappy\" contentType=application/x-protobuf to http endpoint",
			contentEncoding: "snappy",
			contentType:     pbContentType,
			body: &push.PushRequest{
				Streams: []push.Stream{
					{
						Labels: "{foo=\"bar\"}",
						Entries: []push.Entry{
							{
								Timestamp: time.Unix(0, 1676888496000000000),
								Line:      "logline 1",
							},
						},
					},
				},
			},
			expected: generateLogs([]logRecord{
				{
					Timestamp: 1676888496000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 1"),
				},
			}),
			err: nil,
		},
	}

	// Start http server
	addr, sink := startHTTPServer(t)

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Send push request to the Loki receiver.
			_, port, _ := net.SplitHostPort(addr)
			collectorAddr := fmt.Sprintf("http://localhost:%s/loki/api/v1/push", port)

			buf, err := proto.Marshal(tt.body)
			require.NoError(t, err)

			require.NoError(t, sendToCollector(collectorAddr, tt.contentType, tt.contentEncoding, buf))
			gotLogs := sink.AllLogs()
			require.NoError(t, plogtest.CompareLogs(tt.expected, gotLogs[i], plogtest.IgnoreObservedTimestamp()))
		})
	}
}

func TestSendingPushRequestToHTTPEndpoint(t *testing.T) {
	tests := []struct {
		name            string
		contentEncoding string
		contentType     string
		body            []byte
		expected        plog.Logs
		err             error
	}{
		{
			name:            "Sending contentEncoding=\"\" contentType=application/json to http endpoint",
			contentEncoding: "",
			contentType:     jsonContentType,
			body:            []byte(`{"streams": [{"stream": {"foo": "bar"},"values": [[ "1676888496000000000", "logline 1" ], [ "1676888497000000000", "logline 2" ]]}]}`),
			expected: generateLogs([]logRecord{
				{
					Timestamp: 1676888496000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 1"),
				},
				{
					Timestamp: 1676888497000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 2"),
				},
			}),
			err: nil,
		},
		{
			name:            "Sending contentEncoding=\"snappy\" contentType=application/json to http endpoint",
			contentEncoding: "snappy",
			contentType:     jsonContentType,
			body:            []byte(`{"streams": [{"stream": {"foo": "bar"},"values": [[ "1676888496000000000", "logline 1" ], [ "1676888497000000000", "logline 2" ]]}]}`),
			expected: generateLogs([]logRecord{
				{
					Timestamp: 1676888496000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 1"),
				},
				{
					Timestamp: 1676888497000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 2"),
				},
			}),
			err: nil,
		},
		{
			name:            "Sending contentEncoding=\"gzip\" contentType=application/json to http endpoint",
			contentEncoding: "gzip",
			contentType:     jsonContentType,
			body:            []byte(`{"streams": [{"stream": {"foo": "bar"},"values": [[ "1676888496000000000", "logline 1" ], [ "1676888497000000000", "logline 2" ]]}]}`),
			expected: generateLogs([]logRecord{
				{
					Timestamp: 1676888496000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 1"),
				},
				{
					Timestamp: 1676888497000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 2"),
				},
			}),
			err: nil,
		},
		{
			name:            "Sending contentEncoding=\"deflate\" contentType=application/json to http endpoint",
			contentEncoding: "deflate",
			contentType:     jsonContentType,
			body:            []byte(`{"streams": [{"stream": {"foo": "bar"},"values": [[ "1676888496000000000", "logline 1" ], [ "1676888497000000000", "logline 2" ]]}]}`),
			expected: generateLogs([]logRecord{
				{
					Timestamp: 1676888496000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 1"),
				},
				{
					Timestamp: 1676888497000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 2"),
				},
			}),
			err: nil,
		},
	}

	// Start http server
	addr, sink := startHTTPServer(t)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Send push request to the Loki receiver.
			_, port, _ := net.SplitHostPort(addr)
			collectorAddr := fmt.Sprintf("http://localhost:%s/loki/api/v1/push", port)

			require.NoError(t, sendToCollector(collectorAddr, tt.contentType, tt.contentEncoding, tt.body), "sending logs to http endpoint shouldn't have been failed")
			gotLogs := sink.AllLogs()
			require.NoError(t, plogtest.CompareLogs(tt.expected, gotLogs[0], plogtest.IgnoreObservedTimestamp()))
			sink.Reset()
		})
	}
}

func TestSendingPushRequestToGRPCEndpoint(t *testing.T) {
	// Start grpc server
	conn, sink := startGRPCServer(t)
	defer conn.Close()
	client := push.NewPusherClient(conn)

	tests := []struct {
		name     string
		body     *push.PushRequest
		expected plog.Logs
		err      error
	}{
		{
			name: "Sending logs to grpc endpoint",
			body: &push.PushRequest{
				Streams: []push.Stream{
					{
						Labels: "{foo=\"bar\"}",
						Entries: []push.Entry{
							{
								Timestamp: time.Unix(0, 1676888496000000000),
								Line:      "logline 1",
							},
						},
					},
				},
			},
			expected: generateLogs([]logRecord{
				{
					Timestamp: 1676888496000000000,
					Attributes: map[string]any{
						"foo": "bar",
					},
					Body: pcommon.NewValueStr("logline 1"),
				},
			}),
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := client.Push(t.Context(), tt.body)
			assert.NoError(t, err, "should not have failed to post logs")
			assert.NotNil(t, resp, "response should not have been nil")

			gotLogs := sink.AllLogs()
			require.NoError(t, plogtest.CompareLogs(tt.expected, gotLogs[i], plogtest.IgnoreObservedTimestamp()))
		})
	}
}

func TestExpectedStatus(t *testing.T) {
	testcases := []struct {
		name              string
		err               error
		expectedGrpcError string
		expectedHTTPError string
	}{
		{
			name:              "permanent-error",
			err:               consumererror.NewPermanent(errors.New("permanent")),
			expectedGrpcError: "rpc error: code = Unknown desc = Permanent error: permanent",
			expectedHTTPError: "failed to upload logs; HTTP status code: 400",
		},
		{
			name:              "non-permanent-error",
			err:               errors.New("non-permanent"),
			expectedGrpcError: "rpc error: code = Unavailable desc = non-permanent",
			expectedHTTPError: "failed to upload logs; HTTP status code: 503",
		},
	}
	for _, tt := range testcases {
		t.Run(tt.name, func(t *testing.T) {
			httpServerConfig := confighttp.NewDefaultServerConfig()
			httpServerConfig.NetAddr = confignet.AddrConfig{
				Transport: confignet.TransportTypeTCP,
				Endpoint:  "localhost:0",
			}
			config := &Config{
				Protocols: Protocols{
					GRPC: &configgrpc.ServerConfig{
						NetAddr: confignet.AddrConfig{
							Endpoint:  "localhost:0",
							Transport: confignet.TransportTypeTCP,
						},
					},
					HTTP: &httpServerConfig,
				},
				KeepTimestamp: true,
			}

			consumer := consumertest.NewErr(tt.err)
			lr, err := newLokiReceiver(config, consumer, receivertest.NewNopSettings(metadata.Type))
			require.NoError(t, err)

			ctx := t.Context()

			require.NoError(t, lr.Start(ctx, componenttest.NewNopHost()))
			defer func() {
				require.NoError(t, lr.Shutdown(ctx))
			}()
			conn, err := grpc.NewClient(lr.grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			require.NoError(t, err)
			defer conn.Close()
			grpcClient := push.NewPusherClient(conn)

			body := &push.PushRequest{
				Streams: []push.Stream{
					{
						Labels: "{foo=\"bar\"}",
						Entries: []push.Entry{
							{
								Timestamp: time.Unix(0, 1676888496000000000),
								Line:      "logline 1",
							},
						},
					},
				},
			}

			_, err = grpcClient.Push(t.Context(), body)
			require.EqualError(t, err, tt.expectedGrpcError)

			_, port, _ := net.SplitHostPort(lr.httpAddr)
			collectorAddr := fmt.Sprintf("http://localhost:%s/loki/api/v1/push", port)
			require.EqualError(t, sendToCollector(collectorAddr, "application/json", "", []byte(`{"streams": [{"stream": {"foo": "bar"},"values": [[ "1676888496000000000", "logline 1" ]]}]}`)), tt.expectedHTTPError)
		})
	}
}

func TestNewLokiReceiver_SupportedContentTypeWithCharset(t *testing.T) {
	jsonPayload := `{
		"streams": [
			{
				"stream": {
					"job": "test"
				},
				"values": [
					["1752000000000000000", "This is a log line"]
				]
			}
		]
	}`

	httpServerConfig := confighttp.NewDefaultServerConfig()
	httpServerConfig.NetAddr = confignet.AddrConfig{
		Transport: confignet.TransportTypeTCP,
		Endpoint:  "localhost:0",
	}
	cfg := &Config{
		Protocols: Protocols{
			HTTP: &httpServerConfig,
		},
	}
	consumer := consumertest.NewNop()
	settings := receivertest.NewNopSettings(metadata.Type)
	receiver, err := newLokiReceiver(cfg, consumer, settings)
	require.NoError(t, err)
	require.NotNil(t, receiver)

	req := httptest.NewRequest(http.MethodPost, "/loki/api/v1/push", strings.NewReader(jsonPayload))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()

	receiver.httpMux.ServeHTTP(w, req)

	resp := w.Result()
	defer resp.Body.Close()

	require.Equal(t, 204, resp.StatusCode)
}

func TestHTTPMaxRequestBodySize(t *testing.T) {
	startServer := func(t *testing.T, maxRequestBodySize int64) (string, *consumertest.LogsSink) {
		t.Helper()
		httpServerConfig := confighttp.NewDefaultServerConfig()
		httpServerConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		httpServerConfig.MaxRequestBodySize = maxRequestBodySize
		cfg := &Config{
			Protocols: Protocols{
				HTTP: &httpServerConfig,
			},
			KeepTimestamp: true,
		}
		sink := new(consumertest.LogsSink)
		lr, err := newLokiReceiver(cfg, sink, receivertest.NewNopSettings(metadata.Type))
		require.NoError(t, err)

		ctx := t.Context()
		require.NoError(t, lr.Start(ctx, componenttest.NewNopHost()))
		t.Cleanup(func() {
			require.NoError(t, lr.Shutdown(context.WithoutCancel(ctx)))
		})

		return lr.httpAddr, sink
	}

	t.Run("rejects snappy payload with varint DecodedLen exceeding default limit without large allocation", func(t *testing.T) {
		addr, sink := startServer(t, 0)
		endpoint := fmt.Sprintf("http://%s/loki/api/v1/push", addr)

		payload := make([]byte, binary.MaxVarintLen64)
		n := binary.PutUvarint(payload, math.MaxInt32)
		payload = payload[:n]

		for _, encoding := range []string{"", "snappy"} {
			req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Content-Type", pbContentType)
			if encoding != "" {
				req.Header.Set("Content-Encoding", encoding)
			}

			var resp *http.Response
			var reqErr error
			allocated := measureAllocatedBytes(func() {
				resp, reqErr = http.DefaultClient.Do(req)
			})
			require.NoError(t, reqErr)
			bodyBytes, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			assert.Contains(t, string(bodyBytes), "received message larger than max")
			assert.Less(t, allocated, uint64(16*1024*1024), "must not allocate 2GiB for crafted snappy varint")
			assert.Empty(t, sink.AllLogs())
		}
	})

	t.Run("enforces configured MaxRequestBodySize for snappy amplification and valid payloads", func(t *testing.T) {
		const maxBodySize = 1024
		addr, sink := startServer(t, maxBodySize)
		endpoint := fmt.Sprintf("http://%s/loki/api/v1/push", addr)

		// Valid payload within limit succeeds.
		smallPush := &push.PushRequest{
			Streams: []push.Stream{
				{
					Labels: `{foo="bar"}`,
					Entries: []push.Entry{
						{
							Timestamp: time.Unix(0, 1676888496000000000),
							Line:      "within limit",
						},
					},
				},
			},
		}
		smallProto, err := proto.Marshal(smallPush)
		require.NoError(t, err)
		require.Less(t, len(smallProto), maxBodySize)
		require.NoError(t, sendToCollector(endpoint, pbContentType, "snappy", smallProto))
		require.Len(t, sink.AllLogs(), 1)
		sink.Reset()

		// Compressed payload smaller than limit whose uncompressed size exceeds limit is rejected.
		largePush := &push.PushRequest{
			Streams: []push.Stream{
				{
					Labels: `{foo="bar"}`,
					Entries: []push.Entry{
						{
							Timestamp: time.Unix(0, 1676888496000000000),
							Line:      strings.Repeat("a", 8*1024),
						},
					},
				},
			},
		}
		largeProto, err := proto.Marshal(largePush)
		require.NoError(t, err)
		compressedLarge := snappy.Encode(nil, largeProto)
		require.Less(t, len(compressedLarge), maxBodySize, "compressed payload must be under limit to exercise snappy amplification")
		require.Greater(t, len(largeProto), maxBodySize)

		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(compressedLarge))
		require.NoError(t, err)
		req.Header.Set("Content-Type", pbContentType)
		req.Header.Set("Content-Encoding", "snappy")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		bodyBytes, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Contains(t, string(bodyBytes), "received message larger than max")
		assert.Empty(t, sink.AllLogs())
	})

	t.Run("rejects oversized Content-Length and avoids large allocation for spoofed Content-Length", func(t *testing.T) {
		httpServerConfig := confighttp.NewDefaultServerConfig()
		httpServerConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			Protocols: Protocols{
				HTTP: &httpServerConfig,
			},
		}
		sink := new(consumertest.LogsSink)
		lr, err := newLokiReceiver(cfg, sink, receivertest.NewNopSettings(metadata.Type))
		require.NoError(t, err)

		// Content-Length exceeding default 20 MiB limit is rejected upfront.
		reqOver := httptest.NewRequest(http.MethodPost, "/loki/api/v1/push", bytes.NewReader([]byte("small")))
		reqOver.Header.Set("Content-Type", pbContentType)
		reqOver.ContentLength = math.MaxInt32
		wOver := httptest.NewRecorder()
		allocatedOver := measureAllocatedBytes(func() {
			lr.httpMux.ServeHTTP(wOver, reqOver)
		})
		assert.Equal(t, http.StatusBadRequest, wOver.Code)
		assert.Contains(t, wOver.Body.String(), "received message larger than max")
		assert.Less(t, allocatedOver, uint64(1*1024*1024))
		assert.Empty(t, sink.AllLogs())

		// Large spoofed Content-Length equal to default 20 MiB limit on a tiny body does not preallocate 20 MiB.
		smallPush := &push.PushRequest{
			Streams: []push.Stream{
				{
					Labels: `{foo="bar"}`,
					Entries: []push.Entry{
						{
							Timestamp: time.Unix(0, 1676888496000000000),
							Line:      "hello",
						},
					},
				},
			},
		}
		smallProto, err := proto.Marshal(smallPush)
		require.NoError(t, err)
		reqSpoof := httptest.NewRequest(http.MethodPost, "/loki/api/v1/push", bytes.NewReader(snappy.Encode(nil, smallProto)))
		reqSpoof.Header.Set("Content-Type", pbContentType)
		reqSpoof.ContentLength = 20 * 1024 * 1024
		wSpoof := httptest.NewRecorder()
		allocatedSpoof := measureAllocatedBytes(func() {
			lr.httpMux.ServeHTTP(wSpoof, reqSpoof)
		})
		assert.Equal(t, http.StatusNoContent, wSpoof.Code)
		assert.Less(t, allocatedSpoof, uint64(2*1024*1024), "must not preallocate 20 MiB for spoofed Content-Length")
	})

	t.Run("rejects oversized Content-Length header over HTTP server without reading body", func(t *testing.T) {
		addr, sink := startServer(t, 0)

		var dialer net.Dialer
		conn, err := dialer.DialContext(t.Context(), "tcp", addr)
		require.NoError(t, err)
		defer conn.Close()

		rawReq := fmt.Sprintf(
			"POST /loki/api/v1/push HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n",
			addr,
			pbContentType,
			math.MaxInt32,
		)
		_, err = io.WriteString(conn, rawReq)
		require.NoError(t, err)

		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err)
		bodyBytes, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.Contains(t, string(bodyBytes), "received message larger than max")
		assert.Empty(t, sink.AllLogs())
	})
}

func measureAllocatedBytes(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

type logRecord struct {
	Timestamp  int64
	Body       pcommon.Value
	Attributes map[string]any
}

func generateLogs(logs []logRecord) plog.Logs {
	ld := plog.NewLogs()
	logSlice := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()

	for _, log := range logs {
		lr := logSlice.AppendEmpty()
		_ = lr.Attributes().FromRaw(log.Attributes)
		lr.SetTimestamp(pcommon.Timestamp(log.Timestamp))
		lr.Body().SetStr(log.Body.AsString())
	}
	return ld
}
