// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package splunkhecreceiver

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configauth"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/splunkhecexporter"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/splunk"
	translator "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/splunk"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/splunkhecreceiver/internal/metadata"
)

func assertHecSuccessResponse(t *testing.T, resp *http.Response, body any) {
	status := resp.StatusCode
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "application/json", resp.Header.Get(httpContentTypeHeader))
	assert.Equal(t, map[string]any{"code": float64(0), "text": "Success"}, body)
}

func assertHecSuccessResponseWithAckID(t *testing.T, resp *http.Response, body any, ackID uint64) {
	status := resp.StatusCode
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "application/json", resp.Header.Get(httpContentTypeHeader))
	assert.Equal(t, map[string]any{"code": float64(0), "text": "Success", "ackId": float64(ackID)}, body)
}

func Test_splunkhecreceiver_NewReceiver(t *testing.T) {
	defaultConfig := createDefaultConfig().(*Config)
	emptyEndpointConfig := createDefaultConfig().(*Config)
	emptyEndpointConfig.ServerConfig.NetAddr.Endpoint = ""
	type args struct {
		config       Config
		logsConsumer consumer.Logs
	}
	happyPathServerConfig := confighttp.NewDefaultServerConfig()
	happyPathServerConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "localhost:1234",
	}

	tests := []struct {
		name    string
		args    args
		wantErr error
	}{
		{
			name: "empty_endpoint",
			args: args{
				config:       *emptyEndpointConfig,
				logsConsumer: new(consumertest.LogsSink),
			},
			wantErr: errEmptyEndpoint,
		},
		{
			name: "default_endpoint",
			args: args{
				config:       *defaultConfig,
				logsConsumer: consumertest.NewNop(),
			},
		},
		{
			name: "happy_path",
			args: args{
				config: Config{
					ServerConfig: happyPathServerConfig,
				},
				logsConsumer: consumertest.NewNop(),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newReceiver(receivertest.NewNopSettings(metadata.Type), tt.args.config)
			assert.Equal(t, tt.wantErr, err)
			if err == nil {
				assert.NotNil(t, got)
			} else {
				assert.Nil(t, got)
			}
		})
	}
}

func Test_splunkhecReceiver_handleReq(t *testing.T) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint

	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMsg(currentTime, 3)

	tests := []struct {
		name              string
		req               *http.Request
		assertResponse    func(t *testing.T, resp *http.Response, body any)
		assertSink        func(t *testing.T, sink *consumertest.LogsSink)
		assertMetricsSink func(t *testing.T, sink *consumertest.MetricsSink)
	}{
		{
			name: "incorrect_method",
			req:  httptest.NewRequest(http.MethodPut, "http://localhost/foo", http.NoBody),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": `Only "POST" method is supported`, "code": float64(6)}, body)
			},
		},
		{
			name: "incorrect_content_type",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
				assert.Equal(t, map[string]any{
					"text": "Success",
					"code": float64(0),
				}, body)
			},
		},
		{
			name: "multiple events",
			req: func() *http.Request {
				splunkMsg2 := buildSplunkHecMsg(currentTime, 1)
				splunkMsg3 := buildSplunkHecMsg(currentTime, 2)
				splunkMetricMsg := buildSplunkHecMetricsMsg("metric", currentTime, 10, 2)
				splunkMetricMsg2 := buildSplunkHecMetricsMsg("metric", currentTime, 13, 2)

				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)

				msgBytes2, err := json.Marshal(splunkMsg2)
				require.NoError(t, err)

				msgBytes3, err := json.Marshal(splunkMsg3)
				require.NoError(t, err)

				metricMsgBytes, err := json.Marshal(splunkMetricMsg)
				require.NoError(t, err)

				metricMsgBytes2, err := json.Marshal(splunkMetricMsg2)
				require.NoError(t, err)

				combined := strings.Join(
					[]string{
						string(msgBytes),
						string(msgBytes2),
						string(msgBytes3),
						string(metricMsgBytes),
						string(metricMsgBytes2),
					},
					"",
				)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader([]byte(combined)))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
				assert.Equal(t, map[string]any{
					"text": "Success",
					"code": float64(0),
				}, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Len(t, sink.AllLogs(), 1)
				assert.Equal(t, 3, sink.LogRecordCount())
			},
			assertMetricsSink: func(t *testing.T, sink *consumertest.MetricsSink) {
				assert.Len(t, sink.AllMetrics(), 1)
				assert.Equal(t, 2, sink.DataPointCount())
			},
		},
		{
			name: "empty JSON array",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader([]byte("[]")))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{
					"text": "No data",
					"code": float64(5),
				}, body)
			},
		},
		{
			name: "one object in JSON array",
			req: func() *http.Request {
				messages := []*translator.Event{splunkMsg}

				msgBytes, err := json.Marshal(messages)
				require.NoError(t, err)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
				assert.Equal(t, map[string]any{
					"text": "Success",
					"code": float64(0),
				}, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Len(t, sink.AllLogs(), 1)
				assert.Equal(t, 1, sink.LogRecordCount())
			},
		},
		{
			name: "multiple objects in JSON array",
			req: func() *http.Request {
				splunkMsg2 := buildSplunkHecMsg(currentTime, 1)
				splunkMsg3 := buildSplunkHecMsg(currentTime, 2)
				splunkMetricMsg := buildSplunkHecMetricsMsg("metric", currentTime, 10, 2)
				splunkMetricMsg2 := buildSplunkHecMetricsMsg("metric", currentTime, 13, 2)

				messages := []*translator.Event{splunkMsg, splunkMsg2, splunkMsg3, splunkMetricMsg, splunkMetricMsg2}

				msgBytes, err := json.Marshal(messages)
				require.NoError(t, err)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
				assert.Equal(t, map[string]any{
					"text": "Success",
					"code": float64(0),
				}, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Len(t, sink.AllLogs(), 1)
				assert.Equal(t, 3, sink.LogRecordCount())
			},
			assertMetricsSink: func(t *testing.T, sink *consumertest.MetricsSink) {
				assert.Len(t, sink.AllMetrics(), 1)
				assert.Equal(t, 2, sink.DataPointCount())
			},
		},
		{
			name: "multiple JSON array",
			req: func() *http.Request {
				splunkMsg2 := buildSplunkHecMsg(currentTime, 1)
				splunkMsg3 := buildSplunkHecMsg(currentTime, 2)

				messages1 := []*translator.Event{splunkMsg, splunkMsg2}
				messages2 := []*translator.Event{splunkMsg3}

				msgBytes, err := json.Marshal(messages1)
				require.NoError(t, err)

				msgBytes2, err := json.Marshal(messages2)
				require.NoError(t, err)

				combined := string(msgBytes) + string(msgBytes2)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader([]byte(combined)))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(6), "text": "Invalid data format"}, body)
			},
		},
		{
			name: "JSON array first with objects",
			req: func() *http.Request {
				splunkMsg2 := buildSplunkHecMsg(currentTime, 1)
				splunkMsg3 := buildSplunkHecMsg(currentTime, 2)

				messages := []*translator.Event{splunkMsg, splunkMsg2}

				msgBytes, err := json.Marshal(messages)
				require.NoError(t, err)

				msgBytes2, err := json.Marshal(splunkMsg3)
				require.NoError(t, err)

				combined := string(msgBytes) + string(msgBytes2)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader([]byte(combined)))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(6), "text": "Invalid data format"}, body)
			},
		},
		{
			name: "objects first with JSON array",
			req: func() *http.Request {
				splunkMsg2 := buildSplunkHecMsg(currentTime, 1)
				splunkMsg3 := buildSplunkHecMsg(currentTime, 2)

				messages := []*translator.Event{splunkMsg, splunkMsg2}

				msgBytes, err := json.Marshal(messages)
				require.NoError(t, err)

				msgBytes2, err := json.Marshal(splunkMsg3)
				require.NoError(t, err)

				combined := string(msgBytes2) + string(msgBytes)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader([]byte(combined)))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(6), "text": "Invalid data format"}, body)
			},
		},
		{
			name: "incorrect_content_encoding",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", http.NoBody)
				req.Header.Set("Content-Encoding", "superzipper")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusUnsupportedMediaType, status)
				assert.Equal(t, map[string]any{"text": `"Content-Encoding" must be "gzip" or empty`, "code": float64(6)}, body)
			},
		},
		{
			name: "bad_data_in_body",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader([]byte{1, 2, 3, 4}))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(6), "text": "Invalid data format"}, body)
			},
		},
		{
			name: "empty_body",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(nil))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(5), "text": "No data"}, body)
			},
		},
		{
			name: "invalid_data_format",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(`{"foo":"bar"}`)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(6), "text": "Invalid data format"}, body)
			},
		},
		{
			name: "event_required_error",
			req: func() *http.Request {
				nilEventMsg := buildSplunkHecMsg(currentTime, 3)
				nilEventMsg.Event = nil
				msgBytes, err := json.Marshal(nilEventMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(12), "text": "Event field is required"}, body)
			},
		},
		{
			name: "event_cannot_be_blank_error",
			req: func() *http.Request {
				blankEventMsg := buildSplunkHecMsg(currentTime, 3)
				blankEventMsg.Event = ""
				msgBytes, err := json.Marshal(blankEventMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(13), "text": "Event field cannot be blank"}, body)
			},
		},
		{
			name: "msg_accepted",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponse(t, resp, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Len(t, sink.AllLogs(), 1)
			},
			assertMetricsSink: func(t *testing.T, sink *consumertest.MetricsSink) {
				assert.Empty(t, sink.AllMetrics())
			},
		},
		{
			name: "metric_msg_accepted",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(buildSplunkHecMetricsMsg("metric", 3, 4, 3))
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponse(t, resp, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Empty(t, sink.AllLogs())
			},
			assertMetricsSink: func(t *testing.T, sink *consumertest.MetricsSink) {
				assert.Len(t, sink.AllMetrics(), 1)
			},
		},
		{
			name: "metric_msg_with_dashes",
			req: func() *http.Request {
				e := buildSplunkHecMetricsMsg("metric", 3, 4, 3)
				delete(e.Fields, "metric_name:foo")
				e.Fields["metric_name:name-with-dashes"] = 42
				msgBytes, err := json.Marshal(e)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponse(t, resp, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Empty(t, sink.AllLogs())
			},
			assertMetricsSink: func(t *testing.T, sink *consumertest.MetricsSink) {
				assert.Len(t, sink.AllMetrics(), 1)
				assert.Equal(t, 1, sink.AllMetrics()[0].MetricCount())
				m := sink.AllMetrics()[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
				assert.Equal(t, "name-with-dashes", m.Name())
			},
		},
		{
			name: "msg_accepted_gzipped",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)

				var buf bytes.Buffer
				gzipWriter := gzip.NewWriter(&buf)
				_, err = gzipWriter.Write(msgBytes)
				require.NoError(t, err)
				require.NoError(t, gzipWriter.Close())

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", &buf)
				req.Header.Set("Content-Encoding", "gzip")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponse(t, resp, body)
			},
		},
		{
			name: "bad_gzipped_msg",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("Content-Encoding", "gzip")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": `Error on gzip body`, "code": float64(6)}, body)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.LogsSink)
			metricsSink := new(consumertest.MetricsSink)
			f := NewFactory()

			_, err := f.CreateLogs(t.Context(), receivertest.NewNopSettings(metadata.Type), config, sink)
			assert.NoError(t, err)
			rcv, err := f.CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), config, metricsSink)
			assert.NoError(t, err)

			r := rcv.(*sharedcomponent.SharedComponent).Component.(*splunkReceiver)
			w := httptest.NewRecorder()
			r.handleReq(w, tt.req)

			resp := w.Result()
			defer resp.Body.Close()
			respBytes, err := io.ReadAll(resp.Body)
			assert.NoError(t, err)

			var body any
			fmt.Println(string(respBytes))
			assert.NoError(t, json.Unmarshal(respBytes, &body))

			tt.assertResponse(t, resp, body)
			if tt.assertSink != nil {
				tt.assertSink(t, sink)
			}
			if tt.assertMetricsSink != nil {
				tt.assertMetricsSink(t, metricsSink)
			}
		})
	}
}

// deadlineRecorder records SetWriteDeadline calls so tests can assert the deadline is extended.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)
	return nil
}

func Test_handleReq_extendsWriteDeadlineOnProgress(t *testing.T) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0"
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	require.NoError(t, err)
	rcv.logsConsumer = new(consumertest.LogsSink)

	splunkMsg := buildSplunkHecMsg(float64(time.Now().UnixNano())/1e6, 5)
	msgBytes, err := json.Marshal(splunkMsg)
	require.NoError(t, err)

	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))
	rcv.handleReq(rec, req)

	require.Equal(t, http.StatusOK, rec.Result().StatusCode)
	require.NotEmpty(t, rec.deadlines, "expected the write deadline to be extended while the request body is read")
	for _, d := range rec.deadlines {
		assert.True(t, d.After(time.Now()), "extended write deadline should be in the future")
	}
}

func Test_handleRawReq_extendsWriteDeadlineOnProgress(t *testing.T) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0"
	config.RawPath = "/foo"
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	require.NoError(t, err)
	rcv.logsConsumer = new(consumertest.LogsSink)

	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", strings.NewReader("foo\nbar\nbaz"))
	rcv.handleRawReq(rec, req)

	require.Equal(t, http.StatusOK, rec.Result().StatusCode)
	require.NotEmpty(t, rec.deadlines, "expected the write deadline to be extended while the raw request body is read")
	for _, d := range rec.deadlines {
		assert.True(t, d.After(time.Now()), "extended write deadline should be in the future")
	}
}

func Test_handleReq_writeDeadlineDisabledWhenWriteTimeoutZero(t *testing.T) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0"
	config.ServerConfig.WriteTimeout = 0
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	require.NoError(t, err)
	rcv.logsConsumer = new(consumertest.LogsSink)

	splunkMsg := buildSplunkHecMsg(float64(time.Now().UnixNano())/1e6, 5)
	msgBytes, err := json.Marshal(splunkMsg)
	require.NoError(t, err)

	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))
	rcv.handleReq(rec, req)

	require.Equal(t, http.StatusOK, rec.Result().StatusCode)
	require.Empty(t, rec.deadlines, "write deadline must not be manipulated when WriteTimeout is disabled")
}

func Test_handleReq_logsWriteDeadlineError(t *testing.T) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0"
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	require.NoError(t, err)
	rcv.logsConsumer = new(consumertest.LogsSink)

	core, observed := observer.New(zap.DebugLevel)
	rcv.settings.Logger = zap.New(core)

	splunkMsg := buildSplunkHecMsg(float64(time.Now().UnixNano())/1e6, 5)
	msgBytes, err := json.Marshal(splunkMsg)
	require.NoError(t, err)

	// A plain ResponseRecorder has no SetWriteDeadline, so the Unwrap chain fails and every call errors.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))
	rcv.handleReq(rec, req)

	require.Equal(t, http.StatusOK, rec.Result().StatusCode)
	require.NotEmpty(t, observed.FilterMessageSnippet("write deadline").All(),
		"expected a debug log when SetWriteDeadline fails so a broken Unwrap chain is diagnosable")
}

// recordingConn records SetWriteDeadline calls to prove the deadline reaches the real
// connection through the confighttp/otelhttp Unwrap chain.
type recordingConn struct {
	net.Conn
	writeDeadlines *atomic.Int64
}

func (c *recordingConn) SetWriteDeadline(t time.Time) error {
	c.writeDeadlines.Add(1)
	return c.Conn.SetWriteDeadline(t)
}

type recordingListener struct {
	net.Listener
	writeDeadlines *atomic.Int64
}

func (l *recordingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return conn, err
	}
	return &recordingConn{Conn: conn, writeDeadlines: l.writeDeadlines}, nil
}

func Test_writeDeadlineExtendedThroughRealServerChain(t *testing.T) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0"
	config.RawPath = "/foo"
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	require.NoError(t, err)
	rcv.logsConsumer = new(consumertest.LogsSink)

	// Same handler chain Start builds, wrapped with the real confighttp/otelhttp middleware via ToServer.
	mx := http.NewServeMux()
	mx.HandleFunc(config.RawPath, rcv.handleRawReq)
	mx.HandleFunc("/", rcv.handleReq)
	server, err := config.ServerConfig.ToServer(
		t.Context(),
		componenttest.NewNopHost().GetExtensions(),
		rcv.settings.TelemetrySettings,
		mx,
	)
	require.NoError(t, err)

	rawListener, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err)
	writeDeadlines := &atomic.Int64{}
	ln := &recordingListener{Listener: rawListener, writeDeadlines: writeDeadlines}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })

	// A large body forces many progress reads, so a working Unwrap chain drives
	// SetWriteDeadline on the real conn far more than the server's single arming would.
	var body strings.Builder
	for range 20000 {
		body.WriteString("some raw log line to fill the body with progress\n")
	}
	url := "http://" + rawListener.Addr().String() + "/foo"
	resp, err := http.Post(url, "text/plain", strings.NewReader(body.String())) //nolint:gosec // G107: url targets a localhost test server
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	require.Eventually(t, func() bool {
		return writeDeadlines.Load() > 5
	}, 5*time.Second, 10*time.Millisecond,
		"expected the write deadline to be extended on the real connection through ResponseController.Unwrap")
}

func Test_consumer_err_permanent(t *testing.T) {
	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMsg(currentTime, 5)
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	assert.NoError(t, err)
	rcv.logsConsumer = consumertest.NewErr(consumererror.NewPermanent(errors.New("poison batch")))

	w := httptest.NewRecorder()
	msgBytes, err := json.Marshal(splunkMsg)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))
	rcv.handleReq(w, req)

	resp := w.Result()
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)

	var body map[string]any
	assert.NoError(t, json.Unmarshal(respBytes, &body))

	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.Equal(t, map[string]any{"text": "Internal server error", "code": float64(8)}, body)
}

func Test_consumer_err_metrics_permanent(t *testing.T) {
	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMetricsMsg("metric", currentTime, 13, 2)
	assert.True(t, splunkMsg.IsMetric())
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint\
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	assert.NoError(t, err)
	rcv.metricsConsumer = consumertest.NewErr(consumererror.NewPermanent(errors.New("poison batch")))

	w := httptest.NewRecorder()
	msgBytes, err := json.Marshal(splunkMsg)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))
	rcv.handleReq(w, req)

	resp := w.Result()
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)

	var body map[string]any
	assert.NoError(t, json.Unmarshal(respBytes, &body))

	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.Equal(t, map[string]any{"text": "Internal server error", "code": float64(8)}, body)
}

func Test_handleReq_unsupportedMetricEvent(t *testing.T) {
	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMetricsMsg("metric", currentTime, 13, 2)
	assert.True(t, splunkMsg.IsMetric())
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	assert.NoError(t, err)
	// No metrics consumer wired, so a metric event is unsupported.

	w := httptest.NewRecorder()
	msgBytes, err := json.Marshal(splunkMsg)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))
	rcv.handleReq(w, req)

	resp := w.Result()
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)

	var body map[string]any
	assert.NoError(t, json.Unmarshal(respBytes, &body))

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Equal(t, map[string]any{"text": "Unsupported metric event", "code": float64(6)}, body)
}

func Test_handleReq_unsupportedLogEvent(t *testing.T) {
	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMsg(currentTime, 5)
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	assert.NoError(t, err)
	// No logs consumer wired, so a log event is unsupported.

	w := httptest.NewRecorder()
	msgBytes, err := json.Marshal(splunkMsg)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))
	rcv.handleReq(w, req)

	resp := w.Result()
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)

	var body map[string]any
	assert.NoError(t, json.Unmarshal(respBytes, &body))

	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Equal(t, map[string]any{"text": "Unsupported log event", "code": float64(6)}, body)
}

func Test_splunkhecReceiver_TLS(t *testing.T) {
	addr := testutil.GetAvailableLocalAddress(t)
	cfg := createDefaultConfig().(*Config)
	cfg.ServerConfig.NetAddr.Endpoint = addr
	cfg.ServerConfig.TLS = configoptional.Some(configtls.ServerConfig{
		Config: configtls.Config{
			CertFile: "./testdata/server.crt",
			KeyFile:  "./testdata/server.key",
		},
	})
	sink := new(consumertest.LogsSink)
	set := receivertest.NewNopSettings(metadata.Type)
	r, err := newReceiver(set, *cfg)
	require.NoError(t, err)
	r.logsConsumer = sink
	defer func() {
		require.NoError(t, r.Shutdown(t.Context()))
	}()

	require.NoError(t, r.Start(t.Context(), &nopHost{
		reportFunc: func(event *componentstatus.Event) {
			assert.NoError(t, event.Err())
		},
	}), "should not have failed to start log reception")
	require.NoError(t, r.Start(t.Context(), &nopHost{
		reportFunc: func(event *componentstatus.Event) {
			assert.NoError(t, event.Err())
		},
	}), "should not fail to start log on second Start call")
	defer func() {
		require.NoError(t, r.Shutdown(t.Context()))
	}()

	// If there are errors reported through ReportStatus this will retrieve it.
	<-time.After(500 * time.Millisecond)
	t.Log("Event Reception Started")

	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	sl := rl.ScopeLogs().AppendEmpty()
	lr := sl.LogRecords().AppendEmpty()

	now := time.Now()
	msecInt64 := now.UnixNano() / 1e6
	sec := float64(msecInt64) / 1e3
	lr.SetTimestamp(pcommon.Timestamp(int64(sec * 1e9)))

	lr.Body().SetStr("foo")
	rl.Resource().Attributes().PutStr("com.splunk.sourcetype", "custom:sourcetype")
	rl.Resource().Attributes().PutStr("com.splunk.index", "myindex")
	want := logs

	t.Log("Sending Splunk HEC data Request")

	body, err := json.Marshal(buildSplunkHecMsg(sec, 0))
	require.NoErrorf(t, err, "failed to marshal Splunk message: %v", err)

	url := "https://" + addr

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
	require.NoErrorf(t, err, "should have no errors with new request: %v", err)

	tlscs := configtls.ClientConfig{
		Config: configtls.Config{
			CAFile:   "./testdata/ca.crt",
			CertFile: "./testdata/client.crt",
			KeyFile:  "./testdata/client.key",
		},
		ServerName: "localhost",
	}
	tls, errTLS := tlscs.LoadTLSConfig(t.Context())
	assert.NoError(t, errTLS)
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: tls,
		},
	}

	resp, err := client.Do(req)
	require.NoErrorf(t, err, "should not have failed when sending to splunk HEC receiver %v", err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	t.Log("Splunk HEC Request Received")

	got := sink.AllLogs()
	require.Len(t, got, 1)
	clearObservedTimestamps(got[0])
	assert.Equal(t, want, got[0])
}

func Test_splunkhecReceiver_AccessTokenPassthrough(t *testing.T) {
	tests := []struct {
		name          string
		passthrough   bool
		tokenProvided string
		tokenExpected string
		metric        bool
	}{
		{
			name:          "Log, No token provided and passthrough false",
			tokenExpected: "ignored",
			passthrough:   false,
			metric:        false,
		},
		{
			name:          "Log, No token provided and passthrough true",
			tokenExpected: "ignored",
			passthrough:   true,
			metric:        false,
		},
		{
			name:          "Log, token provided and passthrough false",
			tokenProvided: "passthroughToken",
			passthrough:   false,
			tokenExpected: "ignored",
			metric:        false,
		},
		{
			name:          "Log, token provided and passthrough true",
			passthrough:   true,
			tokenProvided: "passthroughToken",
			tokenExpected: "passthroughToken",
			metric:        false,
		},
		{
			name:          "Metric, No token provided and passthrough false",
			tokenExpected: "ignored",
			passthrough:   false,
			metric:        true,
		},
		{
			name:          "Metric, No token provided and passthrough true",
			tokenExpected: "ignored",
			passthrough:   true,
			metric:        true,
		},
		{
			name:          "Metric, token provided and passthrough false",
			tokenProvided: "passthroughToken",
			passthrough:   false,
			tokenExpected: "ignored",
			metric:        true,
		},
		{
			name:          "Metric, token provided and passthrough true",
			passthrough:   true,
			tokenProvided: "passthroughToken",
			tokenExpected: "passthroughToken",
			metric:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := createDefaultConfig().(*Config)
			config.ServerConfig.NetAddr.Endpoint = "localhost:0"
			config.AccessTokenPassthroughConfig.AccessTokenPassthrough = tt.passthrough
			accessTokensChan := make(chan string)

			endServer := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				_, err := io.Copy(io.Discard, req.Body)
				assert.NoError(t, err)
				rw.WriteHeader(http.StatusOK)
				accessTokensChan <- req.Header.Get("Authorization")
			}))
			defer endServer.Close()
			factory := splunkhecexporter.NewFactory()
			exporterConfig := factory.CreateDefaultConfig().(*splunkhecexporter.Config)
			exporterConfig.Token = "ignored"
			exporterConfig.SourceType = "defaultsourcetype"
			exporterConfig.Index = "defaultindex"
			exporterConfig.DisableCompression = true
			exporterConfig.ClientConfig.Endpoint = endServer.URL

			currentTime := float64(time.Now().UnixNano()) / 1e6
			var splunkhecMsg *translator.Event
			if tt.metric {
				splunkhecMsg = buildSplunkHecMetricsMsg("metric", currentTime, 1.0, 3)
			} else {
				splunkhecMsg = buildSplunkHecMsg(currentTime, 3)
			}
			msgBytes, _ := json.Marshal(splunkhecMsg)
			req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))
			if tt.passthrough {
				if tt.tokenProvided != "" {
					req.Header.Set("Authorization", "Splunk "+tt.tokenProvided)
				}
			}

			done := make(chan bool)
			go func() {
				tokenReceived := <-accessTokensChan
				assert.Equal(t, "Splunk "+tt.tokenExpected, tokenReceived)
				done <- true
			}()

			if tt.metric {
				exporter, err := factory.CreateMetrics(t.Context(), exportertest.NewNopSettings(metadata.Type), exporterConfig)
				assert.NoError(t, exporter.Start(t.Context(), componenttest.NewNopHost()))
				defer func() {
					require.NoError(t, exporter.Shutdown(t.Context()))
				}()
				assert.NoError(t, err)
				rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
				assert.NoError(t, err)
				rcv.metricsConsumer = exporter
				w := httptest.NewRecorder()
				rcv.handleReq(w, req)
				resp := w.Result()
				defer resp.Body.Close()
				_, err = io.ReadAll(resp.Body)
				assert.NoError(t, err)
			} else {
				exporter, err := factory.CreateLogs(t.Context(), exportertest.NewNopSettings(metadata.Type), exporterConfig)
				assert.NoError(t, exporter.Start(t.Context(), componenttest.NewNopHost()))
				defer func() {
					require.NoError(t, exporter.Shutdown(t.Context()))
				}()
				assert.NoError(t, err)
				rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
				assert.NoError(t, err)
				rcv.logsConsumer = exporter
				w := httptest.NewRecorder()
				rcv.handleReq(w, req)
				resp := w.Result()
				defer resp.Body.Close()
				_, err = io.ReadAll(resp.Body)
				assert.NoError(t, err)
			}

			select {
			case <-done:
				break
			case <-time.After(5 * time.Second):
				assert.Fail(t, "Timeout")
			}
		})
	}
}

func Test_Logs_splunkhecReceiver_IndexSourceTypePassthrough(t *testing.T) {
	tests := []struct {
		name       string
		index      string
		sourcetype string
	}{
		{
			name: "No index, no source type",
		},
		{
			name:  "Index, no source type",
			index: "myindex",
		},
		{
			name:       "Index and source type",
			index:      "myindex",
			sourcetype: "source:type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.ServerConfig.NetAddr.Endpoint = "localhost:0"

			receivedSplunkLogs := make(chan []byte)
			endServer := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				body, err := io.ReadAll(req.Body)
				assert.NoError(t, err)
				rw.WriteHeader(http.StatusOK)
				receivedSplunkLogs <- body
			}))
			defer endServer.Close()

			factory := splunkhecexporter.NewFactory()
			exporterConfig := factory.CreateDefaultConfig().(*splunkhecexporter.Config)
			exporterConfig.Token = "ignored"
			exporterConfig.SourceType = "defaultsourcetype"
			exporterConfig.Index = "defaultindex"
			exporterConfig.DisableCompression = true
			exporterConfig.ClientConfig.Endpoint = endServer.URL
			exporter, err := factory.CreateLogs(t.Context(), exportertest.NewNopSettings(metadata.Type), exporterConfig)
			assert.NoError(t, exporter.Start(t.Context(), componenttest.NewNopHost()))
			assert.NoError(t, err)
			defer func() {
				require.NoError(t, exporter.Shutdown(t.Context()))
			}()
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *cfg)
			assert.NoError(t, err)
			rcv.logsConsumer = exporter

			currentTime := float64(time.Now().UnixNano()) / 1e6
			splunkhecMsg := buildSplunkHecMsg(currentTime, 3)
			splunkhecMsg.Index = tt.index
			splunkhecMsg.SourceType = tt.sourcetype
			msgBytes, _ := json.Marshal(splunkhecMsg)
			req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))

			done := make(chan bool)
			go func() {
				got := <-receivedSplunkLogs
				var event translator.Event
				e := json.Unmarshal(got, &event)
				assert.NoError(t, e)
				if tt.index == "" {
					assert.Equal(t, "defaultindex", event.Index)
				} else {
					assert.Equal(t, tt.index, event.Index)
				}
				if tt.sourcetype == "" {
					assert.Equal(t, "defaultsourcetype", event.SourceType)
				} else {
					assert.Equal(t, tt.sourcetype, event.SourceType)
				}
				done <- true
			}()

			w := httptest.NewRecorder()
			rcv.handleReq(w, req)
			resp := w.Result()
			respBytes, err := io.ReadAll(resp.Body)
			assert.NoError(t, err)
			defer resp.Body.Close()
			var body any
			assert.NoError(t, json.Unmarshal(respBytes, &body))
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, map[string]any{
				"text": "Success",
				"code": float64(0),
			}, body)
			select {
			case <-done:
				break
			case <-time.After(5 * time.Second):
				assert.Fail(t, "Timeout waiting for logs")
			}
		})
	}
}

func Test_Metrics_splunkhecReceiver_IndexSourceTypePassthrough(t *testing.T) {
	tests := []struct {
		name       string
		index      string
		sourcetype string
		event      string
	}{
		{
			name:  "No index, no source type",
			event: "metric",
		},
		{
			name:  "Index, no source type",
			index: "myindex",
			event: "metric",
		},
		{
			name:       "Index and source type",
			index:      "myindex",
			sourcetype: "source:type",
			event:      "metric",
		},
		{
			name:  "empty event",
			event: "",
		},
		{
			name:  "any value event",
			event: "some event",
		},
		{
			name: "nil event",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.ServerConfig.NetAddr.Endpoint = "localhost:0"

			receivedSplunkMetrics := make(chan []byte)
			endServer := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				body, err := io.ReadAll(req.Body)
				assert.NoError(t, err)
				rw.WriteHeader(http.StatusOK)
				receivedSplunkMetrics <- body
			}))
			defer endServer.Close()

			factory := splunkhecexporter.NewFactory()
			exporterConfig := factory.CreateDefaultConfig().(*splunkhecexporter.Config)
			exporterConfig.Token = "ignored"
			exporterConfig.SourceType = "defaultsourcetype"
			exporterConfig.Index = "defaultindex"
			exporterConfig.DisableCompression = true
			exporterConfig.ClientConfig.Endpoint = endServer.URL

			exporter, err := factory.CreateMetrics(t.Context(), exportertest.NewNopSettings(metadata.Type), exporterConfig)
			assert.NoError(t, exporter.Start(t.Context(), componenttest.NewNopHost()))
			defer func() {
				require.NoError(t, exporter.Shutdown(t.Context()))
			}()
			assert.NoError(t, err)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *cfg)
			assert.NoError(t, err)
			rcv.metricsConsumer = exporter

			currentTime := float64(time.Now().UnixNano()) / 1e6
			splunkhecMsg := buildSplunkHecMetricsMsg(tt.event, currentTime, 42, 3)
			splunkhecMsg.Index = tt.index
			splunkhecMsg.SourceType = tt.sourcetype
			msgBytes, _ := json.Marshal(splunkhecMsg)
			req := httptest.NewRequest(http.MethodPost, "http://localhost", bytes.NewReader(msgBytes))

			done := make(chan bool)
			go func() {
				got := <-receivedSplunkMetrics
				var event translator.Event
				e := json.Unmarshal(got, &event)
				assert.NoError(t, e)
				if tt.index == "" {
					assert.Equal(t, "defaultindex", event.Index)
				} else {
					assert.Equal(t, tt.index, event.Index)
				}
				if tt.sourcetype == "" {
					assert.Equal(t, "defaultsourcetype", event.SourceType)
				} else {
					assert.Equal(t, tt.sourcetype, event.SourceType)
				}
				done <- true
			}()

			w := httptest.NewRecorder()
			rcv.handleReq(w, req)
			resp := w.Result()
			respBytes, err := io.ReadAll(resp.Body)
			defer resp.Body.Close()
			assert.NoError(t, err)
			var body any
			assert.NoError(t, json.Unmarshal(respBytes, &body))
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, map[string]any{
				"text": "Success",
				"code": float64(0),
			}, body)
			select {
			case <-done:
				break
			case <-time.After(5 * time.Second):
				assert.Fail(t, "Timeout waiting for logs")
			}
		})
	}
}

func buildSplunkHecMetricsMsg(event any, time float64, value int64, dimensions uint) *translator.Event {
	ev := &translator.Event{
		Time:  time,
		Event: event,
		Fields: map[string]any{
			"metric_name:foo": value,
		},
	}
	for dim := range dimensions {
		ev.Fields[fmt.Sprintf("k%d", dim)] = fmt.Sprintf("v%d", dim)
	}

	return ev
}

func buildSplunkHecMsg(time float64, dimensions uint) *translator.Event {
	ev := &translator.Event{
		Time:       time,
		Event:      "foo",
		Fields:     map[string]any{},
		Index:      "myindex",
		SourceType: "custom:sourcetype",
	}
	for dim := range dimensions {
		ev.Fields[fmt.Sprintf("k%d", dim)] = fmt.Sprintf("v%d", dim)
	}

	return ev
}

func buildSplunkHecAckMsg(acks []uint64) *splunk.AckRequest {
	return &splunk.AckRequest{
		Acks: acks,
	}
}

type badReqBody struct{}

var _ io.ReadCloser = (*badReqBody)(nil)

func (badReqBody) Read([]byte) (n int, err error) {
	return 0, errors.New("badReqBody: can't read it")
}

func (badReqBody) Close() error {
	return nil
}

func Test_splunkhecReceiver_handleRawReq(t *testing.T) {
	t.Parallel()
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint
	config.RawPath = "/foo"

	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMsg(currentTime, 3)

	tests := []struct {
		name           string
		req            *http.Request
		assertResponse func(t *testing.T, resp *http.Response, body any)
	}{
		{
			name: "incorrect_method",
			req:  httptest.NewRequest(http.MethodPut, "http://localhost/foo", http.NoBody),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": `Only "POST" method is supported`, "code": float64(6)}, body)
			},
		},
		{
			name: "incorrect_content_type",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", strings.NewReader("foo\nbar"))
				req.Header.Set("Content-Type", "application/not-json")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, _ any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
			},
		},
		{
			name: "incorrect_content_encoding",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", http.NoBody)
				req.Header.Set("Content-Encoding", "superzipper")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusUnsupportedMediaType, status)
				assert.Equal(t, map[string]any{"text": `"Content-Encoding" must be "gzip" or empty`, "code": float64(6)}, body)
			},
		},
		{
			name: "empty_body",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(nil))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(5), "text": "No data"}, body)
			},
		},

		{
			name: "two_logs",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", strings.NewReader("foo\nbar"))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, _ any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
			},
		},
		{
			name: "msg_accepted",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponse(t, resp, body)
			},
		},
		{
			name: "msg_accepted_gzipped",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)

				var buf bytes.Buffer
				gzipWriter := gzip.NewWriter(&buf)
				_, err = gzipWriter.Write(msgBytes)
				require.NoError(t, err)
				require.NoError(t, gzipWriter.Close())

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", &buf)
				req.Header.Set("Content-Encoding", "gzip")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponse(t, resp, body)
			},
		},
		{
			name: "bad_gzipped_msg",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("Content-Encoding", "gzip")
				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": `Error on gzip body`, "code": float64(6)}, body)
			},
		},
		{
			name: "raw_endpoint_bad_time_negative_number",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/service/collector/raw", bytes.NewReader(msgBytes))

				q := req.URL.Query()
				q.Add(queryTime, "-5")
				req.URL.RawQuery = q.Encode()

				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(6), "text": "Invalid data format"}, body)
			},
		},
		{
			name: "raw_endpoint_bad_time_not_a_number",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)

				req := httptest.NewRequest(http.MethodPost, "http://localhost/service/collector/raw", bytes.NewReader(msgBytes))

				q := req.URL.Query()
				q.Add(queryTime, "notANumber")
				req.URL.RawQuery = q.Encode()

				return req
			}(),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(6), "text": "Invalid data format"}, body)
			},
		},
		{
			name: "oversized_line",
			req:  httptest.NewRequest(http.MethodPost, "http://localhost/foo", strings.NewReader("before\n"+strings.Repeat("x", maxRawLineSize+1)+"\nafter\n")),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
				assert.Equal(t, map[string]any{"text": "Raw line is too large", "code": float64(6)}, body)
			},
		},
		{
			name: "body_read_error",
			req:  httptest.NewRequest(http.MethodPost, "http://localhost/foo", &failingReader{data: []byte("first\n"), err: errors.New("boom")}),
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
				assert.Equal(t, map[string]any{"text": "Internal server error", "code": float64(8)}, body)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.LogsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
			assert.NoError(t, err)
			rcv.logsConsumer = sink

			assert.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
			defer func() {
				assert.NoError(t, rcv.Shutdown(t.Context()))
			}()
			w := httptest.NewRecorder()
			rcv.handleRawReq(w, tt.req)

			resp := w.Result()
			respBytes, err := io.ReadAll(resp.Body)
			assert.NoError(t, err)
			defer resp.Body.Close()

			var body any
			if len(respBytes) > 0 {
				assert.NoError(t, json.Unmarshal(respBytes, &body))
			}

			tt.assertResponse(t, resp, body)
		})
	}
}

func Test_splunkhecReceiver_Start(t *testing.T) {
	tests := []struct {
		name          string
		getConfig     func() *Config
		errorExpected bool
	}{
		{
			name: "no_ack_extension_configured",
			getConfig: func() *Config {
				return createDefaultConfig().(*Config)
			},
			errorExpected: false,
		},
		{
			name: "ack_extension_does_not_exist",
			getConfig: func() *Config {
				config := createDefaultConfig().(*Config)
				config.Ack.Extension = &component.ID{}
				return config
			},
			errorExpected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.LogsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *tt.getConfig())
			assert.NoError(t, err)
			rcv.logsConsumer = sink

			if tt.errorExpected {
				assert.Error(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
			} else {
				assert.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
			}
			assert.NoError(t, rcv.Shutdown(t.Context()))
		})
	}
}

func Test_splunkhecReceiver_ServerTimeoutsFromConfig(t *testing.T) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0"
	config.ServerConfig.WriteTimeout = 60 * time.Second
	config.ServerConfig.ReadHeaderTimeout = 5 * time.Second

	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	require.NoError(t, err)
	rcv.logsConsumer = new(consumertest.LogsSink)

	require.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, rcv.Shutdown(t.Context())) })

	assert.Equal(t, 60*time.Second, rcv.server.WriteTimeout)
	assert.Equal(t, 5*time.Second, rcv.server.ReadHeaderTimeout)
}

func Test_splunkhecReceiver_handleAck(t *testing.T) {
	t.Parallel()
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint
	config.Ack.Path = "/ack"
	id := component.MustNewID("ack_extension")
	config.Ack.Extension = &id

	tests := []struct {
		name                  string
		req                   *http.Request
		setupMockAckExtension func() component.Component
		assertResponse        func(t *testing.T, resp *http.Response, body any)
	}{
		{
			name: "incorrect_method",
			req:  httptest.NewRequest(http.MethodPut, "http://localhost/ack", http.NoBody),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": `Only "POST" method is supported`, "code": float64(6)}, body)
			},
		},
		{
			name: "no_channel_header",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/ack", http.NoBody)
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(10), "text": "Data channel is missing"}, body)
			},
		},
		{
			name: "invalid_channel_header",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/ack", http.NoBody)
				req.Header.Set("X-Splunk-Request-Channel", "invalid-id")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": "Invalid data channel", "code": float64(11)}, body)
			},
		},
		{
			name: "empty_request_body",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/ack", http.NoBody)
				req.Header.Set("X-Splunk-Request-Channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": "Invalid data format", "code": float64(6)}, body)
			},
		},
		{
			name: "empty_ack_in_request_body",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(buildSplunkHecAckMsg([]uint64{}))
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/ack", bytes.NewReader(msgBytes))
				req.Header.Set("X-Splunk-Request-Channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": "Invalid data format", "code": float64(6)}, body)
			},
		},
		{
			name: "invalid_request_body",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/ack", bytes.NewReader([]byte(`hi there`)))
				req.Header.Set("X-Splunk-Request-Channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": "Invalid data format", "code": float64(6)}, body)
			},
		},
		{
			name: "happy_path",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(buildSplunkHecAckMsg([]uint64{1, 2, 3}))
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/ack", bytes.NewReader(msgBytes))
				req.Header.Set("X-Splunk-Request-Channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					queryAcks: func(_ string, _ []uint64) map[uint64]bool {
						return map[uint64]bool{
							1: true,
							2: false,
							3: true,
						}
					},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
				assert.Equal(t, map[string]any{"acks": map[string]any{
					"1": true,
					"2": false,
					"3": true,
				}}, body)
			},
		},
		{
			name: "happy_path_with_case_insensitive_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(buildSplunkHecAckMsg([]uint64{1, 2, 3}))
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/ack", bytes.NewReader(msgBytes))
				req.Header.Set("x-splunk-request-channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					queryAcks: func(_ string, _ []uint64) map[uint64]bool {
						return map[uint64]bool{
							1: true,
							2: false,
							3: true,
						}
					},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
				assert.Equal(t, map[string]any{"acks": map[string]any{
					"1": true,
					"2": false,
					"3": true,
				}}, body)
			},
		},
		{
			name: "happy_path_with_query_param",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(buildSplunkHecAckMsg([]uint64{1, 2, 3}))
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/ack?channel=fbd3036f-0f1c-4e98-b71c-d4cd61213f90", bytes.NewReader(msgBytes))
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					queryAcks: func(_ string, _ []uint64) map[uint64]bool {
						return map[uint64]bool{
							1: true,
							2: false,
							3: true,
						}
					},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusOK, status)
				assert.Equal(t, map[string]any{"acks": map[string]any{
					"1": true,
					"2": false,
					"3": true,
				}}, body)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.LogsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
			assert.NoError(t, err)
			rcv.logsConsumer = sink

			mockHost := mockHost{extensions: map[component.ID]component.Component{
				id: tt.setupMockAckExtension(),
			}}

			assert.NoError(t, rcv.Start(t.Context(), mockHost))
			defer func() {
				assert.NoError(t, rcv.Shutdown(t.Context()))
			}()
			w := httptest.NewRecorder()
			rcv.handleAck(w, tt.req)

			resp := w.Result()
			respBytes, err := io.ReadAll(resp.Body)
			assert.NoError(t, err)
			defer resp.Body.Close()

			var body any
			if len(respBytes) > 0 {
				assert.NoError(t, json.Unmarshal(respBytes, &body))
			}

			tt.assertResponse(t, resp, body)
		})
	}
}

func Test_splunkhecReceiver_handleRawReq_WithAck(t *testing.T) {
	t.Parallel()
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint
	config.RawPath = "/foo"
	id := component.MustNewID("ack_extension")
	config.Ack.Extension = &id
	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMsg(currentTime, 3)
	currAckID := uint64(0)
	tests := []struct {
		name                  string
		req                   *http.Request
		setupMockAckExtension func() component.Component
		assertResponse        func(t *testing.T, resp *http.Response, body any)
	}{
		{
			name: "no_channel_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponse(t, resp, body)
			},
		},
		{
			name: "empty_channel_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("X-Splunk-Request-Channel", "")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(10), "text": "Data channel is missing"}, body)
			},
		},
		{
			name: "invalid_channel_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("X-Splunk-Request-Channel", "invalid-id")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": "Invalid data channel", "code": float64(11)}, body)
			},
		},
		{
			name: "happy_path",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("X-Splunk-Request-Channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					processEvent: func(string) (ackID uint64) {
						currAckID++
						return currAckID
					},
					ack: func(string, uint64) {},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponseWithAckID(t, resp, body, currAckID)
			},
		},
		{
			name: "happy_path_with_case_insensitive_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("x-splunk-request-channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					processEvent: func(string) (ackID uint64) {
						currAckID++
						return currAckID
					},
					ack: func(string, uint64) {},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponseWithAckID(t, resp, body, currAckID)
			},
		},
		{
			name: "happy_path_with_query_param",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo?Channel=fbd3036f-0f1c-4e98-b71c-d4cd61213f90", bytes.NewReader(msgBytes))
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					processEvent: func(string) (ackID uint64) {
						currAckID++
						return currAckID
					},
					ack: func(string, uint64) {},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponseWithAckID(t, resp, body, currAckID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.LogsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
			assert.NoError(t, err)
			rcv.logsConsumer = sink

			mh := mockHost{extensions: map[component.ID]component.Component{
				id: tt.setupMockAckExtension(),
			}}

			assert.NoError(t, rcv.Start(t.Context(), mh))
			defer func() {
				assert.NoError(t, rcv.Shutdown(t.Context()))
			}()
			w := httptest.NewRecorder()
			rcv.handleRawReq(w, tt.req)

			resp := w.Result()
			respBytes, err := io.ReadAll(resp.Body)
			assert.NoError(t, err)
			defer resp.Body.Close()

			var body any
			if len(respBytes) > 0 {
				assert.NoError(t, json.Unmarshal(respBytes, &body))
			}

			tt.assertResponse(t, resp, body)
		})
	}
}

func Test_splunkhecReceiver_handleReq_WithAck(t *testing.T) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint
	id := component.MustNewID("ack_extension")
	config.Ack.Extension = &id
	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMsg(currentTime, 3)

	tests := []struct {
		name                  string
		req                   *http.Request
		assertResponse        func(t *testing.T, resp *http.Response, body any)
		assertSink            func(t *testing.T, sink *consumertest.LogsSink)
		setupMockAckExtension func() component.Component
	}{
		{
			name: "no_channel_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponse(t, resp, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Len(t, sink.AllLogs(), 1)
			},
		},
		{
			name: "empty_channel_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("X-Splunk-Request-Channel", "")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"code": float64(10), "text": "Data channel is missing"}, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Empty(t, sink.AllLogs())
			},
		},
		{
			name: "invalid_channel_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("X-Splunk-Request-Channel", "invalid-id")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				status := resp.StatusCode
				assert.Equal(t, http.StatusBadRequest, status)
				assert.Equal(t, map[string]any{"text": "Invalid data channel", "code": float64(11)}, body)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Empty(t, sink.AllLogs())
			},
		},
		{
			name: "msg_accepted",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("X-Splunk-Request-Channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					processEvent: func(string) (ackID uint64) {
						return uint64(1)
					},
					ack: func(string, uint64) {
					},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponseWithAckID(t, resp, body, 1)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Len(t, sink.AllLogs(), 1)
			},
		},
		{
			name: "msg_accepted_with_case_insensitive_header",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(msgBytes))
				req.Header.Set("x-splunk-request-channel", "fbd3036f-0f1c-4e98-b71c-d4cd61213f90")
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					processEvent: func(string) (ackID uint64) {
						return uint64(1)
					},
					ack: func(string, uint64) {
					},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponseWithAckID(t, resp, body, 1)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Len(t, sink.AllLogs(), 1)
			},
		},
		{
			name: "msg_accepted_with_query_param",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "http://localhost/foo?channel=fbd3036f-0f1c-4e98-b71c-d4cd61213f90&isCheesy=true", bytes.NewReader(msgBytes))
				return req
			}(),
			setupMockAckExtension: func() component.Component {
				return &mockAckExtension{
					processEvent: func(string) (ackID uint64) {
						return uint64(1)
					},
					ack: func(string, uint64) {
					},
				}
			},
			assertResponse: func(t *testing.T, resp *http.Response, body any) {
				assertHecSuccessResponseWithAckID(t, resp, body, 1)
			},
			assertSink: func(t *testing.T, sink *consumertest.LogsSink) {
				assert.Len(t, sink.AllLogs(), 1)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.LogsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
			assert.NoError(t, err)
			rcv.logsConsumer = sink

			w := httptest.NewRecorder()

			mh := mockHost{extensions: map[component.ID]component.Component{
				id: tt.setupMockAckExtension(),
			}}

			assert.NoError(t, rcv.Start(t.Context(), mh))
			defer func() {
				assert.NoError(t, rcv.Shutdown(t.Context()))
			}()
			rcv.handleReq(w, tt.req)

			resp := w.Result()
			defer resp.Body.Close()
			respBytes, err := io.ReadAll(resp.Body)
			assert.NoError(t, err)

			var body any
			fmt.Println(string(respBytes))
			assert.NoError(t, json.Unmarshal(respBytes, &body))

			tt.assertResponse(t, resp, body)
			if tt.assertSink != nil {
				tt.assertSink(t, sink)
			}
		})
	}
}

func Test_splunkhecreceiver_handleHealthPath(t *testing.T) {
	config := createDefaultConfig().(*Config)
	sink := new(consumertest.LogsSink)
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	assert.NoError(t, err)
	rcv.logsConsumer = sink

	assert.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		assert.NoError(t, rcv.Shutdown(t.Context()))
	}()
	w := httptest.NewRecorder()
	rcv.handleHealthReq(w, httptest.NewRequest(http.MethodGet, "http://localhost/services/collector/health", http.NoBody))

	resp := w.Result()
	respBytes, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	defer resp.Body.Close()
	assert.JSONEq(t, responseHecHealthy, string(respBytes))
	assert.Equal(t, 200, resp.StatusCode)
}

func Test_splunkhecreceiver_handle_nested_fields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		field   any
		success bool
	}{
		{
			name:    "map",
			field:   map[string]any{},
			success: false,
		},
		{
			name:    "flat_array",
			field:   []any{1, 2, 3},
			success: true,
		},
		{
			name:    "nested_array",
			field:   []any{1, []any{1, 2}},
			success: false,
		},
		{
			name: "array_of_map",
			field: []any{
				map[string]any{
					"key": "value",
				},
			},
			success: false,
		},
		{
			name:    "int",
			field:   int(0),
			success: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := createDefaultConfig().(*Config)
			sink := new(consumertest.LogsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
			assert.NoError(t, err)
			rcv.logsConsumer = sink

			assert.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
			defer func() {
				assert.NoError(t, rcv.Shutdown(t.Context()))
			}()
			currentTime := float64(time.Now().UnixNano()) / 1e6
			event := buildSplunkHecMsg(currentTime, 3)
			event.Fields["nested_map"] = tt.field
			msgBytes, err := json.Marshal(event)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "http://localhost/services/collector", bytes.NewReader(msgBytes))

			w := httptest.NewRecorder()
			rcv.handleReq(w, req)

			if tt.success {
				assert.Equal(t, http.StatusOK, w.Code)
				assert.Equal(t, 1, sink.LogRecordCount())
			} else {
				assert.Equal(t, http.StatusBadRequest, w.Code)
				assert.JSONEq(t, fmt.Sprintf(responseErrHandlingIndexedFields, 0), w.Body.String())
			}
		})
	}
}

func Test_splunkhecReceiver_rawReqHasmetadataInResource(t *testing.T) {
	t.Parallel()
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint
	config.RawPath = "/foo"
	config.HecToOtelAttrs = translator.HecToOtelAttrs{
		Source:     "com.source.foo",
		SourceType: "com.sourcetype.foo",
		Index:      "com.index.foo",
		Host:       "com.host.foo",
	}

	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMsg(currentTime, 3)

	assertResponse := func(t *testing.T, status int, body string) {
		assert.Equal(t, http.StatusOK, status)
		assert.JSONEq(t, responseOK, body)
	}

	tests := []struct {
		name           string
		req            *http.Request
		assertResource func(t *testing.T, got []plog.Logs)
	}{
		{
			name: "all_metadata",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost,
					"http://localhost/foo?index=bar&source=bar&sourcetype=bar&host=bar",
					bytes.NewReader(msgBytes))
				return req
			}(),
			assertResource: func(t *testing.T, got []plog.Logs) {
				require.Len(t, got, 1)
				resources := got[0].ResourceLogs()
				assert.Equal(t, 1, resources.Len())
				resource := resources.At(0).Resource().Attributes()
				assert.Equal(t, 4, resource.Len())
				for _, k := range []string{config.HecToOtelAttrs.Index, config.HecToOtelAttrs.SourceType, config.HecToOtelAttrs.Source, config.HecToOtelAttrs.Host} {
					v, ok := resource.Get(k)
					if !ok {
						assert.Fail(t, "does not contain query param: "+k)
					}
					assert.Equal(t, "bar", v.AsString())
				}
			},
		},
		{
			name: "some_metadata",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost,
					"http://localhost/foo?index=bar&source=bar",
					bytes.NewReader(msgBytes))
				return req
			}(),
			assertResource: func(t *testing.T, got []plog.Logs) {
				require.Len(t, got, 1)
				resources := got[0].ResourceLogs()
				assert.Equal(t, 1, resources.Len())
				resource := resources.At(0).Resource().Attributes()
				assert.Equal(t, 2, resource.Len())
				for _, k := range [2]string{config.HecToOtelAttrs.Index, config.HecToOtelAttrs.Source} {
					v, ok := resource.Get(k)
					if !ok {
						assert.Fail(t, "does not contain query param: "+k)
					}
					assert.Equal(t, "bar", v.AsString())
				}
			},
		},
		{
			name: "no_matching_metadata",
			req: func() *http.Request {
				msgBytes, err := json.Marshal(splunkMsg)
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost,
					"http://localhost/foo?foo=bar",
					bytes.NewReader(msgBytes))
				return req
			}(),
			assertResource: func(t *testing.T, got []plog.Logs) {
				require.Len(t, got, 1)
				resources := got[0].ResourceLogs()
				assert.Equal(t, 1, resources.Len())
				resource := resources.At(0).Resource().Attributes()
				assert.Equal(t, 0, resource.Len())
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.LogsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
			assert.NoError(t, err)
			rcv.logsConsumer = sink

			assert.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
			defer func() {
				assert.NoError(t, rcv.Shutdown(t.Context()))
			}()
			w := httptest.NewRecorder()
			rcv.handleRawReq(w, tt.req)

			resp := w.Result()
			assert.NoError(t, err)
			defer resp.Body.Close()

			assertResponse(t, resp.StatusCode, responseOK)
			tt.assertResource(t, sink.AllLogs())
		})
	}
}

func BenchmarkHandleReq(b *testing.B) {
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0"
	sink := new(consumertest.LogsSink)
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	assert.NoError(b, err)
	rcv.logsConsumer = sink

	w := httptest.NewRecorder()
	currentTime := float64(time.Now().UnixNano()) / 1e6
	splunkMsg := buildSplunkHecMsg(currentTime, 2)
	msgBytes, err := json.Marshal(splunkMsg)
	require.NoError(b, err)
	totalMessage := make([]byte, 100*len(msgBytes))
	for i := range 100 {
		offset := len(msgBytes) * i
		for bi, b := range msgBytes {
			totalMessage[offset+bi] = b
		}
	}

	b.ReportAllocs()

	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/foo", bytes.NewReader(totalMessage))
		rcv.handleReq(w, req)

		resp := w.Result()
		_, err = io.ReadAll(resp.Body)
		defer resp.Body.Close()
		assert.NoError(b, err)
	}
}

func Test_splunkhecReceiver_healthCheck_success(t *testing.T) {
	t.Parallel()
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0" // Actually not creating the endpoint

	tests := []struct {
		name           string
		req            *http.Request
		assertResponse func(t *testing.T, status int, body string)
	}{
		{
			name: "correct_healthcheck",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "http://localhost:0/services/collector/health", http.NoBody)
				return req
			}(),
			assertResponse: func(t *testing.T, status int, body string) {
				assert.Equal(t, http.StatusOK, status)
				assert.JSONEq(t, responseHecHealthy, body)
			},
		},
		{
			name: "correct_healthcheck_v1",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "http://localhost:0/services/collector/health/1.0", http.NoBody)
				return req
			}(),
			assertResponse: func(t *testing.T, status int, body string) {
				assert.Equal(t, http.StatusOK, status)
				assert.JSONEq(t, responseHecHealthy, body)
			},
		},
		{
			name: "incorrect_healthcheck_methods_v1",
			req: func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "http://localhost:0/services/collector/health/1.0", nil) //nolint:gocritic // use nil body on purpose
				return req
			}(),
			assertResponse: func(t *testing.T, status int, body string) {
				assert.Equal(t, http.StatusBadRequest, status)
				assert.JSONEq(t, responseNoData, body)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := new(consumertest.LogsSink)
			rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
			assert.NoError(t, err)
			rcv.logsConsumer = sink

			assert.NoError(t, rcv.Start(t.Context(), componenttest.NewNopHost()))
			defer func() {
				assert.NoError(t, rcv.Shutdown(t.Context()))
			}()

			w := httptest.NewRecorder()
			rcv.server.Handler.ServeHTTP(w, tt.req)
			resp := w.Result()
			defer resp.Body.Close()
			respBytes, err := io.ReadAll(resp.Body)
			assert.NoError(t, err)
			var bodyStr string
			if err := json.Unmarshal(respBytes, &bodyStr); err != nil {
				bodyStr = string(respBytes)
			}

			tt.assertResponse(t, resp.StatusCode, bodyStr)
		})
	}
}

type mockHost struct {
	component.Host
	extensions map[component.ID]component.Component
}

func (h mockHost) GetExtensions() map[component.ID]component.Component {
	return h.extensions
}

type mockAckExtension struct {
	queryAcks    func(partitionID string, ackIDs []uint64) map[uint64]bool
	ack          func(partitionID string, ackID uint64)
	processEvent func(partitionID string) (ackID uint64)
}

func (*mockAckExtension) Start(context.Context, component.Host) error {
	return nil
}

func (*mockAckExtension) Shutdown(context.Context) error {
	return nil
}

func (ae *mockAckExtension) QueryAcks(partitionID string, ackIDs []uint64) map[uint64]bool {
	return ae.queryAcks(partitionID, ackIDs)
}

func (ae *mockAckExtension) Ack(partitionID string, ackID uint64) {
	ae.ack(partitionID, ackID)
}

func (ae *mockAckExtension) ProcessEvent(partitionID string) (ackID uint64) {
	return ae.processEvent(partitionID)
}

var _ componentstatus.Reporter = (*nopHost)(nil)

type nopHost struct {
	reportFunc func(event *componentstatus.Event)
}

func (*nopHost) GetExtensions() map[component.ID]component.Component {
	return nil
}

func (nh *nopHost) Report(event *componentstatus.Event) {
	nh.reportFunc(event)
}

// tokenAuthExtension accepts a single Authorization header value, like the bearertokenauth extension.
type tokenAuthExtension struct {
	component.StartFunc
	component.ShutdownFunc
	authorization string
}

func (e *tokenAuthExtension) Authenticate(ctx context.Context, sources map[string][]string) (context.Context, error) {
	if values := sources["Authorization"]; len(values) == 0 || values[0] != e.authorization {
		return ctx, errors.New("not authorized")
	}
	return ctx, nil
}

func Test_splunkhecReceiver_authFailureResponse(t *testing.T) {
	const validAuthorization = "Splunk 5f1a3c52-7a0e-4b43-9d0c-2f4f3f5b8a11"

	tests := []struct {
		name            string
		authorization   string
		contentEncoding string
		wantStatus      int
		wantContentType string
		wantBody        string
	}{
		{
			name:            "no_authorization_header",
			wantStatus:      http.StatusUnauthorized,
			wantContentType: "application/json",
			wantBody:        `{"text":"Token is required","code":2}`,
		},
		{
			name:            "splunk_scheme_without_token",
			authorization:   "Splunk",
			wantStatus:      http.StatusUnauthorized,
			wantContentType: "application/json",
			wantBody:        `{"text":"Invalid authorization","code":3}`,
		},
		{
			name:            "splunk_scheme_with_blank_token",
			authorization:   "Splunk  ",
			wantStatus:      http.StatusUnauthorized,
			wantContentType: "application/json",
			wantBody:        `{"text":"Invalid authorization","code":3}`,
		},
		{
			name:            "other_scheme",
			authorization:   "Bearer 5f1a3c52-7a0e-4b43-9d0c-2f4f3f5b8a11",
			wantStatus:      http.StatusUnauthorized,
			wantContentType: "application/json",
			wantBody:        `{"text":"Invalid authorization","code":3}`,
		},
		{
			name:            "wrong_token",
			authorization:   "Splunk 00000000-0000-0000-0000-000000000000",
			wantStatus:      http.StatusForbidden,
			wantContentType: "application/json",
			wantBody:        `{"text":"Invalid token","code":4}`,
		},
		{
			name:            "valid_token",
			authorization:   validAuthorization,
			wantStatus:      http.StatusOK,
			wantContentType: "application/json",
			wantBody:        responseOK,
		},
		{
			// confighttp reports decompression errors through the same error handler.
			name:            "valid_token_unsupported_encoding",
			authorization:   validAuthorization,
			contentEncoding: "unknown",
			wantStatus:      http.StatusBadRequest,
			wantContentType: "text/plain; charset=utf-8",
			wantBody:        "unsupported Content-Encoding: unknown\n",
		},
	}

	authID := component.MustNewID("tokenauth")
	config := createDefaultConfig().(*Config)
	config.ServerConfig.NetAddr.Endpoint = "localhost:0"
	config.ServerConfig.Auth = configoptional.Some(confighttp.AuthConfig{
		Config: configauth.Config{AuthenticatorID: authID},
	})
	rcv, err := newReceiver(receivertest.NewNopSettings(metadata.Type), *config)
	require.NoError(t, err)
	rcv.logsConsumer = new(consumertest.LogsSink)
	host := mockHost{extensions: map[component.ID]component.Component{
		authID: &tokenAuthExtension{authorization: validAuthorization},
	}}
	require.NoError(t, rcv.Start(t.Context(), host))
	defer func() {
		assert.NoError(t, rcv.Shutdown(t.Context()))
	}()

	for _, path := range []string{"/services/collector/event", config.RawPath} {
		for _, tt := range tests {
			t.Run(path+"/"+tt.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader(`{"event":"hello"}`))
				if tt.authorization != "" {
					req.Header.Set("Authorization", tt.authorization)
				}
				if tt.contentEncoding != "" {
					req.Header.Set(httpContentEncodingHeader, tt.contentEncoding)
				}
				w := httptest.NewRecorder()
				rcv.server.Handler.ServeHTTP(w, req)

				assert.Equal(t, tt.wantStatus, w.Code)
				assert.Equal(t, tt.wantContentType, w.Header().Get(httpContentTypeHeader))
				if tt.wantContentType == "application/json" {
					assert.JSONEq(t, tt.wantBody, w.Body.String())
				} else {
					assert.Equal(t, tt.wantBody, w.Body.String())
				}
			})
		}
	}
}
