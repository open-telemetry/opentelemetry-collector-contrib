// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package influxdbexporter

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/influxdata/influxdb-observability/common"
	"github.com/influxdata/line-protocol/v2/lineprotocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.uber.org/zap/zaptest"
)

func Test_influxHTTPWriterBatch_optimizeTags(t *testing.T) {
	batch := &influxHTTPWriterBatch{
		influxHTTPWriter: &influxHTTPWriter{
			logger: common.NoopLogger{},
		},
	}

	for _, testCase := range []struct {
		name         string
		m            map[string]string
		expectedTags []tag
	}{
		{
			name:         "empty map",
			m:            map[string]string{},
			expectedTags: []tag{},
		},
		{
			name: "one tag",
			m: map[string]string{
				"k": "v",
			},
			expectedTags: []tag{
				{"k", "v"},
			},
		},
		{
			name: "empty tag key",
			m: map[string]string{
				"": "v",
			},
			expectedTags: []tag{},
		},
		{
			name: "empty tag value",
			m: map[string]string{
				"k": "",
			},
			expectedTags: []tag{},
		},
		{
			name: "seventeen tags",
			m: map[string]string{
				"k00": "v00", "k01": "v01", "k02": "v02", "k03": "v03", "k04": "v04", "k05": "v05", "k06": "v06", "k07": "v07", "k08": "v08", "k09": "v09", "k10": "v10", "k11": "v11", "k12": "v12", "k13": "v13", "k14": "v14", "k15": "v15", "k16": "v16",
			},
			expectedTags: []tag{
				{"k00", "v00"}, {"k01", "v01"}, {"k02", "v02"}, {"k03", "v03"}, {"k04", "v04"}, {"k05", "v05"}, {"k06", "v06"}, {"k07", "v07"}, {"k08", "v08"}, {"k09", "v09"}, {"k10", "v10"}, {"k11", "v11"}, {"k12", "v12"}, {"k13", "v13"}, {"k14", "v14"}, {"k15", "v15"}, {"k16", "v16"},
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			gotTags := batch.optimizeTags(testCase.m)
			assert.Equal(t, testCase.expectedTags, gotTags)
		})
	}
}

func Test_influxHTTPWriterBatch_maxPayload(t *testing.T) {
	for _, testCase := range []struct {
		name            string
		payloadMaxLines int
		payloadMaxBytes int

		expectMultipleRequests bool
	}{{
		name:            "default",
		payloadMaxLines: 10_000,
		payloadMaxBytes: 10_000_000,

		expectMultipleRequests: false,
	}, {
		name:            "limit-lines",
		payloadMaxLines: 1,
		payloadMaxBytes: 10_000_000,

		expectMultipleRequests: true,
	}, {
		name:            "limit-bytes",
		payloadMaxLines: 10_000,
		payloadMaxBytes: 1,

		expectMultipleRequests: true,
	}} {
		t.Run(testCase.name, func(t *testing.T) {
			var httpRequests []*http.Request

			mockHTTPService := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				httpRequests = append(httpRequests, r)
			}))
			t.Cleanup(mockHTTPService.Close)

			batch := &influxHTTPWriterBatch{
				influxHTTPWriter: &influxHTTPWriter{
					encoderPool: sync.Pool{
						New: func() any {
							e := new(lineprotocol.Encoder)
							e.SetLax(false)
							e.SetPrecision(lineprotocol.Nanosecond)
							return e
						},
					},
					httpClient:      &http.Client{},
					writeURL:        mockHTTPService.URL,
					payloadMaxLines: testCase.payloadMaxLines,
					payloadMaxBytes: testCase.payloadMaxBytes,
					logger:          common.NoopLogger{},
				},
			}

			err := batch.EnqueuePoint(t.Context(), "m", map[string]string{"k": "v"}, map[string]any{"f": int64(1)}, time.Unix(1, 0), 0)
			require.NoError(t, err)
			err = batch.EnqueuePoint(t.Context(), "m", map[string]string{"k": "v"}, map[string]any{"f": int64(2)}, time.Unix(2, 0), 0)
			require.NoError(t, err)
			err = batch.WriteBatch(t.Context())
			require.NoError(t, err)

			if testCase.expectMultipleRequests {
				assert.Len(t, httpRequests, 2)
			} else {
				assert.Len(t, httpRequests, 1)
			}
		})
	}
}

func Test_influxHTTPWriterBatch_EnqueuePoint_emptyTagValue(t *testing.T) {
	var recordedRequest *http.Request
	var recordedRequestBody []byte
	noopHTTPServer := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if assert.Nil(t, recordedRequest) {
			recordedRequest = r
			recordedRequestBody, _ = io.ReadAll(r.Body)
		}
	}))
	t.Cleanup(noopHTTPServer.Close)

	nowTime := time.Unix(1000, 2000)
	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = noopHTTPServer.URL

	influxWriter, err := newInfluxHTTPWriter(
		new(common.NoopLogger),
		&Config{
			ClientConfig: clientConfig,
		},
		componenttest.NewNopTelemetrySettings(),
	)
	require.NoError(t, err)
	influxWriter.httpClient = noopHTTPServer.Client()
	influxWriterBatch := influxWriter.NewBatch()

	err = influxWriterBatch.EnqueuePoint(
		t.Context(),
		"m",
		map[string]string{"k": "v", "empty": ""},
		map[string]any{"f": int64(1)},
		nowTime,
		common.InfluxMetricValueTypeUntyped,
	)
	require.NoError(t, err)
	err = influxWriterBatch.WriteBatch(t.Context())
	require.NoError(t, err)

	if assert.NotNil(t, recordedRequest) {
		assert.Equal(t, "m,k=v f=1i 1000000002000", strings.TrimSpace(string(recordedRequestBody)))
	}
}

func Test_influxHTTPWriterBatch_EnqueuePoint_invalidPoint(t *testing.T) {
	validTags := map[string]string{"k": "v"}
	validFields := map[string]any{"f": int64(1)}

	for _, testCase := range []struct {
		name        string
		measurement string
		tags        map[string]string
		fields      map[string]any
		ts          time.Time
	}{
		{
			name:        "measurement ends with backslash",
			measurement: "invalid\\",
			tags:        validTags,
			fields:      validFields,
			ts:          time.Unix(2, 0),
		},
		{
			name:        "tag key ends with backslash",
			measurement: "invalid",
			tags:        map[string]string{"k\\": "v"},
			fields:      validFields,
			ts:          time.Unix(2, 0),
		},
		{
			name:        "tag value ends with backslash",
			measurement: "invalid",
			tags:        map[string]string{"k": "C:\\tmp\\"},
			fields:      validFields,
			ts:          time.Unix(2, 0),
		},
		{
			name:        "tag value contains control character",
			measurement: "invalid",
			tags:        map[string]string{"k": "v\x01"},
			fields:      validFields,
			ts:          time.Unix(2, 0),
		},
		{
			name:        "tag value is not valid UTF-8",
			measurement: "invalid",
			tags:        map[string]string{"k": "v\xff"},
			fields:      validFields,
			ts:          time.Unix(2, 0),
		},
		{
			name:        "field key ends with backslash",
			measurement: "invalid",
			tags:        validTags,
			fields:      map[string]any{"f\\": int64(1)},
			ts:          time.Unix(2, 0),
		},
		{
			name:        "no fields",
			measurement: "invalid",
			tags:        validTags,
			fields:      map[string]any{},
			ts:          time.Unix(2, 0),
		},
		{
			name:        "no valid fields",
			measurement: "invalid",
			tags:        validTags,
			fields:      map[string]any{"f": math.NaN()},
			ts:          time.Unix(2, 0),
		},
		{
			name:        "timestamp out of range",
			measurement: "invalid",
			tags:        validTags,
			fields:      validFields,
			ts:          time.Date(3000, time.January, 1, 0, 0, 0, 0, time.UTC),
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var recordedRequestBodies []string
			noopHTTPServer := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				recordedRequestBodies = append(recordedRequestBodies, string(body))
			}))
			t.Cleanup(noopHTTPServer.Close)

			clientConfig := confighttp.NewDefaultClientConfig()
			clientConfig.Endpoint = noopHTTPServer.URL

			influxWriter, err := newInfluxHTTPWriter(
				newZapInfluxLogger(zaptest.NewLogger(t)),
				&Config{
					ClientConfig:    clientConfig,
					PayloadMaxLines: 10_000,
					PayloadMaxBytes: 10_000_000,
				},
				componenttest.NewNopTelemetrySettings(),
			)
			require.NoError(t, err)
			influxWriter.httpClient = noopHTTPServer.Client()

			// A batch with only an invalid point has nothing to write.
			influxWriterBatch := influxWriter.NewBatch()
			err = influxWriterBatch.EnqueuePoint(t.Context(), testCase.measurement, testCase.tags, testCase.fields, testCase.ts, common.InfluxMetricValueTypeUntyped)
			require.NoError(t, err)
			err = influxWriterBatch.WriteBatch(t.Context())
			require.NoError(t, err)
			assert.Empty(t, recordedRequestBodies)

			// An invalid point must not affect the points enqueued before and after it.
			influxWriterBatch = influxWriter.NewBatch()
			err = influxWriterBatch.EnqueuePoint(t.Context(), "before", validTags, validFields, time.Unix(1, 0), common.InfluxMetricValueTypeUntyped)
			require.NoError(t, err)
			err = influxWriterBatch.EnqueuePoint(t.Context(), testCase.measurement, testCase.tags, testCase.fields, testCase.ts, common.InfluxMetricValueTypeUntyped)
			require.NoError(t, err)
			err = influxWriterBatch.EnqueuePoint(t.Context(), "after", validTags, validFields, time.Unix(3, 0), common.InfluxMetricValueTypeUntyped)
			require.NoError(t, err)
			err = influxWriterBatch.WriteBatch(t.Context())
			require.NoError(t, err)

			if assert.Len(t, recordedRequestBodies, 1) {
				assert.Equal(t, "before,k=v f=1i 1000000000\nafter,k=v f=1i 3000000000\n", recordedRequestBodies[0])
			}
		})
	}
}

func Test_composeWriteURL_doesNotPanic(t *testing.T) {
	assert.NotPanics(t, func() {
		cfg := &Config{}
		_, err := composeWriteURL(cfg)
		assert.NoError(t, err)
	})

	assert.NotPanics(t, func() {
		cfg := &Config{
			V1Compatibility: V1Compatibility{
				Enabled:  true,
				DB:       "my-db",
				Username: "my-username",
				Password: "my-password",
			},
		}
		_, err := composeWriteURL(cfg)
		assert.NoError(t, err)
	})
}

func newTestBatch(t *testing.T, server *httptest.Server) (*influxHTTPWriter, *influxHTTPWriterBatch) {
	t.Helper()
	clientConfig := confighttp.NewDefaultClientConfig()
	clientConfig.Endpoint = server.URL
	influxWriter, err := newInfluxHTTPWriter(new(common.NoopLogger), &Config{ClientConfig: clientConfig}, componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)
	influxWriter.httpClient = server.Client()
	influxWriter.payloadMaxLines, influxWriter.payloadMaxBytes = 1000, 1<<20
	return influxWriter, influxWriter.NewBatch().(*influxHTTPWriterBatch)
}

func Test_influxHTTPWriterBatch_EnqueuePoint_unexpectedPoolEntry(t *testing.T) {
	var recordedRequestBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		recordedRequestBody, _ = io.ReadAll(r.Body)
	}))
	t.Cleanup(server.Close)
	influxWriter, batch := newTestBatch(t, server)
	influxWriter.encoderPool.New = func() any { return "not an encoder" }

	require.NoError(t, batch.EnqueuePoint(t.Context(), "m", map[string]string{"k": "v"}, map[string]any{"f": int64(1)}, time.Unix(1000, 2000), common.InfluxMetricValueTypeUntyped))
	require.NoError(t, batch.WriteBatch(t.Context()))
	assert.Equal(t, "m,k=v f=1i 1000000002000", strings.TrimSpace(string(recordedRequestBody)))
}

func Test_influxHTTPWriterBatch_WriteBatch_responseBodyLimit(t *testing.T) {
	for _, tt := range []struct {
		name      string
		status    int
		size      int
		permanent bool
	}{
		{name: "retryable at limit", status: http.StatusInternalServerError, size: maxResponseBodySize},
		{name: "retryable over limit", status: http.StatusInternalServerError, size: 2 * maxResponseBodySize},
		{name: "permanent over limit", status: http.StatusBadRequest, size: 2 * maxResponseBodySize, permanent: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(strings.Repeat("z", tt.size)))
			}))
			t.Cleanup(server.Close)
			_, batch := newTestBatch(t, server)

			require.NoError(t, batch.EnqueuePoint(t.Context(), "m", nil, map[string]any{"f": int64(1)}, time.Unix(1000, 0), common.InfluxMetricValueTypeUntyped))
			err := batch.WriteBatch(t.Context())
			require.Error(t, err)
			assert.Equal(t, tt.permanent, consumererror.IsPermanent(err))
			assert.Equal(t, min(tt.size, maxResponseBodySize), strings.Count(err.Error(), "z"))
		})
	}
}

func Test_influxHTTPWriterBatch_WriteBatch_statusCodes(t *testing.T) {
	writeErr := func(code int) error {
		return fmt.Errorf("line protocol write returned %q %q", fmt.Sprintf("%d %s", code, http.StatusText(code)), "")
	}
	tests := []struct {
		name       string
		statusCode int
		retryAfter string
		wantErr    error
	}{
		{name: "success", statusCode: http.StatusNoContent},
		{name: "bad request is permanent", statusCode: http.StatusBadRequest, wantErr: consumererror.NewPermanent(writeErr(http.StatusBadRequest))},
		{name: "too many requests is throttled", statusCode: http.StatusTooManyRequests, wantErr: exporterhelper.NewThrottleRetry(writeErr(http.StatusTooManyRequests), 0)},
		{name: "too many requests honors retry-after", statusCode: http.StatusTooManyRequests, retryAfter: "30", wantErr: exporterhelper.NewThrottleRetry(writeErr(http.StatusTooManyRequests), 30*time.Second)},
		{name: "invalid retry-after is ignored", statusCode: http.StatusTooManyRequests, retryAfter: "soon", wantErr: exporterhelper.NewThrottleRetry(writeErr(http.StatusTooManyRequests), 0)},
		{name: "service unavailable honors retry-after", statusCode: http.StatusServiceUnavailable, retryAfter: "10", wantErr: exporterhelper.NewThrottleRetry(writeErr(http.StatusServiceUnavailable), 10*time.Second)},
		{name: "internal server error is retryable", statusCode: http.StatusInternalServerError, wantErr: writeErr(http.StatusInternalServerError)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.WriteHeader(tt.statusCode)
			}))
			t.Cleanup(server.Close)

			clientConfig := confighttp.NewDefaultClientConfig()
			clientConfig.Endpoint = server.URL
			influxWriter, err := newInfluxHTTPWriter(
				new(common.NoopLogger),
				&Config{
					ClientConfig:    clientConfig,
					PayloadMaxLines: 10,
					PayloadMaxBytes: 1000,
				},
				componenttest.NewNopTelemetrySettings(),
			)
			require.NoError(t, err)
			influxWriter.httpClient = server.Client()

			batch := influxWriter.NewBatch()
			require.NoError(t, batch.EnqueuePoint(t.Context(), "m", nil, map[string]any{"f": int64(1)}, time.Unix(1, 0), common.InfluxMetricValueTypeUntyped))
			assert.Equal(t, tt.wantErr, batch.WriteBatch(t.Context()))
		})
	}
}
