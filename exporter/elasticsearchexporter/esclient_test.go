// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter

import (
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/pdata/testdata"
	"go.uber.org/zap"
)

func TestTimeoutInterceptor(t *testing.T) {
	for _, tc := range []struct {
		name        string
		timeout     time.Duration
		bodyLatency time.Duration
	}{
		{
			name:    "zero",
			timeout: 30 * time.Second,
		},
		{
			name:        "fast",
			timeout:     30 * time.Second,
			bodyLatency: time.Millisecond,
		},
		{
			name:        "slow",
			timeout:     30 * time.Second,
			bodyLatency: time.Second,
		},
		{
			name:    "zero_timeout",
			timeout: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newESTestServerBulkHandlerFunc(t, currentESVersion, func(w http.ResponseWriter, r *http.Request) {
				// One response item per document, to satisfy go-docappender's
				// item-count validation.
				respBody := bulkIndexSuccessResponse(countBulkRequestDocs(t, r), "logs-generic-default")
				w.WriteHeader(http.StatusOK)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				if tc.bodyLatency > 0 {
					time.Sleep(tc.bodyLatency)
				}
				_, _ = w.Write([]byte(respBody))
			})
			exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
				cfg.ClientConfig.Timeout = tc.timeout
				cfg.QueueBatchConfig.Get().WaitForResult = true
			})
			mustSendLogs(t, exporter, testdata.GenerateLogs(10))
		})
	}
}

func TestComponentStatus(t *testing.T) {
	statusChan := make(chan *componentstatus.Event, 1)
	reporter := &testStatusReporter{statusChan}
	esLogger := clientLogger{
		Logger:          zap.New(nil),
		logRequestBody:  false,
		logResponseBody: false,
		componentHost:   reporter,
	}

	// Pass in an error and make sure it's sent to the component status reporter
	_ = esLogger.LogRoundTrip(nil, nil, io.EOF, time.Now(), 0)
	select {
	case event := <-statusChan:
		assert.ErrorIs(t, event.Err(), io.EOF, "LogRoundTrip should report a component status error wrapping its error parameter")
		assert.Equal(t, componentstatus.StatusRecoverableError, event.Status(), "LogRoundTrip on an error parameter should report a recoverable error")
	default:
		require.Fail(t, "LogRoundTrip with an error should report a recoverable error status")
	}

	// Pass in an http error status and make sure it's sent to the component status reporter
	_ = esLogger.LogRoundTrip(
		&http.Request{URL: &url.URL{}},
		&http.Response{StatusCode: http.StatusUnauthorized, Status: "401 Unauthorized"},
		nil, time.Now(), 0,
	)
	select {
	case event := <-statusChan:
		err := event.Err()
		require.Error(t, err, "LogRoundTrip with an http error status should report a component status error")
		assert.Contains(t, err.Error(), "401 Unauthorized", "LogRoundTrip with an http error status should include the status in its error state")
		assert.Equal(t, componentstatus.StatusRecoverableError, event.Status(), "LogRoundTrip with an http error status should report a recoverable error")
	default:
		require.Fail(t, "LogRoundTrip with an http error code should report a recoverable error status")
	}

	// Pass in a 409 (duplicate document) and make sure it doesn't report a new status
	_ = esLogger.LogRoundTrip(
		&http.Request{URL: &url.URL{}},
		&http.Response{StatusCode: http.StatusConflict, Status: "409 duplicate"},
		nil, time.Now(), 0,
	)
	select {
	case <-statusChan:
		assert.Fail(t, "LogRoundTrip with a 409 should not change the component status")
	default:
	}

	// Pass in an http success status and make sure the component status returns to OK
	_ = esLogger.LogRoundTrip(
		&http.Request{URL: &url.URL{}},
		&http.Response{StatusCode: http.StatusOK}, nil, time.Now(), 0,
	)
	select {
	case event := <-statusChan:
		assert.NoError(t, event.Err(), "LogRoundTrip with a success status shouldn't report a component status error")
		assert.Equal(t, componentstatus.StatusOK, event.Status(), "LogRoundTrip with a success status should report component status OK")
	default:
		require.Fail(t, "LogRoundTrip with an http success should report component status OK")
	}
}

type testStatusReporter struct {
	statusChan chan *componentstatus.Event
}

func (tsr *testStatusReporter) Report(event *componentstatus.Event) {
	tsr.statusChan <- event
}

func (*testStatusReporter) GetExtensions() map[component.ID]component.Component {
	return make(map[component.ID]component.Component)
}
