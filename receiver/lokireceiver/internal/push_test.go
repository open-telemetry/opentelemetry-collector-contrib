// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/binary"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang/snappy"
	"github.com/grafana/loki/pkg/push"
	"github.com/stretchr/testify/require"
)

func TestParseRequest_Encodings(t *testing.T) {
	tests := []struct {
		name            string
		contentEncoding string
		compressData    bool
		expectError     bool
	}{
		{
			name:            "No encoding",
			contentEncoding: "",
			compressData:    false,
			expectError:     false,
		},
		{
			name:            "Snappy encoding",
			contentEncoding: "snappy",
			compressData:    false,
			expectError:     false,
		},
		{
			name:            "Gzip encoding",
			contentEncoding: "gzip",
			compressData:    true,
			expectError:     false,
		},
		{
			name:            "Deflate encoding",
			contentEncoding: "deflate",
			compressData:    true,
			expectError:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			jsonData := `{"streams":[{"stream":{"foo":"bar"},"values":[["1680000000000000000","log line"]]}]}`
			var body string

			if tc.compressData {
				switch tc.contentEncoding {
				case "gzip":
					body, _ = compressGzip(jsonData)
				case "deflate":
					body, _ = compressDeflate(jsonData)
				default:
					t.Fatalf("unsupported compression for encoding: %q", tc.contentEncoding)
				}
			} else {
				body = jsonData
			}

			req := createTestRequest(body, applicationJSON, tc.contentEncoding)

			parser := newTestRequestParser(t)
			if tc.compressData {
				bad := createTestRequest("not a compressed payload", applicationJSON, tc.contentEncoding)
				_, err := parser.ParseRequest(bad, DefaultMaxRequestBodySize)
				require.Error(t, err)
			}
			pushReq, err := parser.ParseRequest(req, DefaultMaxRequestBodySize)
			if tc.expectError {
				require.Error(t, err)
			}

			require.NoError(t, err)
			require.Len(t, pushReq.Streams, 1)
		})
	}
}

func TestParseRequest_GzipEncodingError(t *testing.T) {
	// Invalid gzip data
	req := createTestRequest("not-gzip-data", applicationJSON, "gzip")
	_, err := newTestRequestParser(t).ParseRequest(req, DefaultMaxRequestBodySize)
	require.Error(t, err, "expected error from invalid gzip data")
}

func TestParseRequest_UnsupportedEncoding(t *testing.T) {
	req := createTestRequest("data", applicationJSON, "unsupported")
	_, err := newTestRequestParser(t).ParseRequest(req, DefaultMaxRequestBodySize)
	require.Error(t, err, "expected error for unsupported encoding")
}

func TestParseRequest_InvalidContentType(t *testing.T) {
	req := createTestRequest("data", "invalid/content-type", "")
	_, err := newTestRequestParser(t).ParseRequest(req, DefaultMaxRequestBodySize)
	require.Error(t, err, "expected error for invalid content type")
}

func TestParseRequest_ProtobufContentType(t *testing.T) {
	// Create a simple protobuf message
	protoData := createTestProtobuf()
	req := createTestRequest(protoData, "application/x-protobuf", "")
	pushReq, err := newTestRequestParser(t).ParseRequest(req, DefaultMaxRequestBodySize)

	require.NoError(t, err, "unexpected error while parsing protobuf request")
	require.NotNil(t, pushReq, "expected non-nil push request")
}

func TestParseRequest_MaxSize(t *testing.T) {
	t.Run("rejects oversized Content-Length upfront", func(t *testing.T) {
		protoData := createTestProtobuf()
		req := createTestRequest(protoData, "application/x-protobuf", "")
		req.ContentLength = 1025

		_, err := newTestRequestParser(t).ParseRequest(req, 1024)
		require.ErrorContains(t, err, "received message larger than max (1025 vs 1024)")
	})

	t.Run("rejects snappy payload whose decoded length exceeds maxSize", func(t *testing.T) {
		payload := make([]byte, binary.MaxVarintLen64)
		n := binary.PutUvarint(payload, math.MaxInt32)
		req := createTestRequest(string(payload[:n]), "application/x-protobuf", "snappy")

		_, err := newTestRequestParser(t).ParseRequest(req, 1024)
		require.ErrorContains(t, err, "received message larger than max (2147483647 vs 1024)")
	})

	t.Run("accepts valid protobuf within maxSize including unknown Content-Length", func(t *testing.T) {
		protoData := createTestProtobuf()
		req := createTestRequest(protoData, "application/x-protobuf", "")
		req.ContentLength = -1

		pushReq, err := newTestRequestParser(t).ParseRequest(req, 1024)
		require.NoError(t, err)
		require.Len(t, pushReq.Streams, 1)
	})

	t.Run("enforces maxSize on JSON body with unknown Content-Length", func(t *testing.T) {
		validJSON := `{"streams":[{"stream":{"foo":"bar"},"values":[["1680000000000000000","log line"]]}]}`

		reqExact := createTestRequest(validJSON, applicationJSON, "")
		reqExact.ContentLength = -1
		pushReq, err := newTestRequestParser(t).ParseRequest(reqExact, int64(len(validJSON)))
		require.NoError(t, err)
		require.Len(t, pushReq.Streams, 1)

		oversizedJSON := `{"streams":[{"stream":{"foo":"bar"},"values":[["1680000000000000000","` + strings.Repeat("x", 256) + `"]]}]}`
		reqOver := createTestRequest(oversizedJSON, applicationJSON, "")
		reqOver.ContentLength = -1
		_, err = newTestRequestParser(t).ParseRequest(reqOver, 128)
		require.ErrorContains(t, err, "received message larger than max")

		gzipped, err := compressGzip(oversizedJSON)
		require.NoError(t, err)
		require.Less(t, len(gzipped), 128)
		reqGzipOver := createTestRequest(gzipped, applicationJSON, "gzip")
		_, err = newTestRequestParser(t).ParseRequest(reqGzipOver, 128)
		require.ErrorContains(t, err, "received message larger than max")
	})

	t.Run("non-positive maxSize falls back to DefaultMaxRequestBodySize", func(t *testing.T) {
		protoData := createTestProtobuf()
		req := createTestRequest(protoData, "application/x-protobuf", "")

		pushReq, err := newTestRequestParser(t).ParseRequest(req, 0)
		require.NoError(t, err)
		require.Len(t, pushReq.Streams, 1)

		reqTooLarge := createTestRequest(protoData, "application/x-protobuf", "")
		reqTooLarge.ContentLength = DefaultMaxRequestBodySize + 1
		_, err = newTestRequestParser(t).ParseRequest(reqTooLarge, 0)
		require.ErrorContains(t, err, "received message larger than max")
	})
}

// Helper functions
func createTestRequest(body, contentType, contentEncoding string) *http.Request {
	req, _ := http.NewRequest(http.MethodPost, "/test", bytes.NewReader([]byte(body)))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if contentEncoding != "" {
		req.Header.Set("Content-Encoding", contentEncoding)
	}
	req.ContentLength = int64(len(body))
	return req
}

func compressGzip(data string) (string, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)

	if _, err := gw.Write([]byte(data)); err != nil {
		return "", err
	}

	if err := gw.Close(); err != nil {
		return "", err
	}

	return buf.String(), nil
}

func compressDeflate(data string) (string, error) {
	var buf bytes.Buffer
	fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		return "", err
	}

	if _, err := fw.Write([]byte(data)); err != nil {
		return "", err
	}

	if err := fw.Close(); err != nil {
		return "", err
	}

	return buf.String(), nil
}

func createTestProtobuf() string {
	// Create a minimal protobuf message for testing
	// This is a simplified version - in practice you'd use actual protobuf encoding
	req := &push.PushRequest{
		Streams: []push.Stream{
			{
				Labels: "{foo=\"bar\"}",
				Entries: []push.Entry{
					{
						Timestamp: time.Unix(1680000000, 0),
						Line:      "test log",
					},
				},
			},
		},
	}

	// Serialize and compress with Snappy
	data, _ := req.Marshal()
	compressed := snappy.Encode(nil, data)
	return string(compressed)
}

func newTestRequestParser(tb testing.TB) *RequestParser {
	tb.Helper()
	parser, err := NewRequestParser()
	require.NoError(tb, err)
	return parser
}
