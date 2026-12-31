// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sematextexporter

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/influxdata/influxdb-observability/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
)

func TestDefaultResponseBodyLimit(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	require.True(t, cfg.ClientConfig.ResponseBody.HasValue())
	assert.Equal(t, int64(defaultMaxResponseBodySize), cfg.ClientConfig.ResponseBody.Get().MaxSize)
	assert.Equal(t, "truncate", cfg.ClientConfig.ResponseBody.Get().MaxSizeHandler)
}

func TestDefaultResponseBodyLimitApplied(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), 2*defaultMaxResponseBodySize))
	}))
	defer srv.Close()

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	client, err := cfg.ClientConfig.ToClient(t.Context(), nil, componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)

	resp, err := client.Get(srv.URL) //nolint:noctx // test-only request to a local server
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Len(t, body, defaultMaxResponseBodySize)
}

func TestWriteBatchTruncatesErrorResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, strings.Repeat("a", defaultMaxResponseBodySize)+"trailing")
	}))
	defer srv.Close()

	cfg := &Config{MetricsConfig: MetricsConfig{MetricsEndpoint: srv.URL, AppToken: "test-token", PayloadMaxLines: 100, PayloadMaxBytes: 1024}}
	writer, err := newSematextHTTPWriter(new(common.NoopLogger), cfg, componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)
	writer.httpClient = srv.Client()
	batch := newSematextHTTPWriterBatch(writer)
	require.NoError(t, batch.EnqueuePoint(t.Context(), "measurement", nil, map[string]any{"value": int64(1)}, time.Now(), common.InfluxMetricValueTypeUntyped))

	err = batch.WriteBatch(t.Context())
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "line protocol write returned \"500 Internal Server Error\""))
	assert.NotContains(t, err.Error(), "trailing")
}

func TestWriteBatchClosesBodyOnReadFailure(t *testing.T) {
	readErr := errors.New("response body read failed")
	body := &trackedResponseBody{Reader: iotest.ErrReader(readErr)}
	cfg := &Config{MetricsConfig: MetricsConfig{
		MetricsEndpoint: "http://localhost",
		AppToken:        "test-token",
		PayloadMaxLines: 100,
		PayloadMaxBytes: 1024,
	}}
	writer, err := newSematextHTTPWriter(new(common.NoopLogger), cfg, componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)
	writer.httpClient = &http.Client{Transport: responseBodyTransport{body: body}}

	batch := newSematextHTTPWriterBatch(writer)
	require.NoError(t, batch.EnqueuePoint(t.Context(), "measurement", nil, map[string]any{"value": int64(1)}, time.Now(), common.InfluxMetricValueTypeUntyped))

	err = batch.WriteBatch(t.Context())
	assert.ErrorIs(t, err, readErr)
	assert.True(t, body.closed)
}

type trackedResponseBody struct {
	io.Reader
	closed bool
}

func (b *trackedResponseBody) Close() error {
	b.closed = true
	return nil
}

type responseBodyTransport struct {
	body io.ReadCloser
}

func (t responseBodyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: t.body}, nil
}
