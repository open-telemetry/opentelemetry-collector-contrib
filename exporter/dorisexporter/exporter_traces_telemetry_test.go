// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package dorisexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/dorisexporter"

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type telemetrySample struct {
	value  int64
	status string
	stage  string
}

func collectTraceTelemetry(t *testing.T, reader *sdkmetric.ManualReader) map[string][]telemetrySample {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	got := make(map[string][]telemetrySample)
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok, "metric %s must be an int64 sum", m.Name)
			for _, dp := range sum.DataPoints {
				sample := telemetrySample{value: dp.Value}
				if status, ok := dp.Attributes.Value("doris.stream_load.status"); ok {
					sample.status = status.AsString()
				}
				if stage, ok := dp.Attributes.Value("error.type"); ok {
					sample.stage = stage.AsString()
				}
				got[m.Name] = append(got[m.Name], sample)
			}
		}
	}
	return got
}

func newTraceTelemetryExporter(t *testing.T, handler http.HandlerFunc) (*tracesExporter, *sdkmetric.ManualReader) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	cfg := createDefaultConfig().(*Config)
	cfg.ClientConfig.Endpoint = server.URL
	cfg.CreateSchema = false
	require.NoError(t, cfg.Validate())
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(t.Context())) })
	exporter, err := newTracesExporter(zap.NewNop(), cfg, component.TelemetrySettings{MeterProvider: provider})
	require.NoError(t, err)
	client, err := createDorisHTTPClient(t.Context(), cfg, componenttest.NewNopHost(), component.TelemetrySettings{MeterProvider: provider})
	require.NoError(t, err)
	exporter.client = client
	t.Cleanup(func() { require.NoError(t, exporter.shutdown(t.Context())) })
	return exporter, reader
}

func TestTraceStreamLoadResponseTelemetry(t *testing.T) {
	tests := []struct {
		name       string
		httpStatus int
		body       string
		wantErr    bool
		wantStatus string
		wantStage  string
		rows       map[string]int64
	}{
		{
			name:       "full success",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Success","NumberTotalRows":2,"NumberLoadedRows":2,"NumberFilteredRows":0,"NumberUnselectedRows":0}`,
			wantStatus: "success",
			rows: map[string]int64{
				"otelcol.exporter.doris.stream_load.rows.total":      2,
				"otelcol.exporter.doris.stream_load.rows.loaded":     2,
				"otelcol.exporter.doris.stream_load.rows.filtered":   0,
				"otelcol.exporter.doris.stream_load.rows.unselected": 0,
			},
		},
		{
			name:       "partial success",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Success","NumberTotalRows":3,"NumberLoadedRows":1,"NumberFilteredRows":1,"NumberUnselectedRows":1}`,
			wantStatus: "success",
			rows: map[string]int64{
				"otelcol.exporter.doris.stream_load.rows.total":      3,
				"otelcol.exporter.doris.stream_load.rows.loaded":     1,
				"otelcol.exporter.doris.stream_load.rows.filtered":   1,
				"otelcol.exporter.doris.stream_load.rows.unselected": 1,
			},
		},
		{
			name:       "valid zero",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Success","NumberTotalRows":0,"NumberLoadedRows":0,"NumberFilteredRows":0,"NumberUnselectedRows":0}`,
			wantStatus: "success",
			rows: map[string]int64{
				"otelcol.exporter.doris.stream_load.rows.total":      0,
				"otelcol.exporter.doris.stream_load.rows.loaded":     0,
				"otelcol.exporter.doris.stream_load.rows.filtered":   0,
				"otelcol.exporter.doris.stream_load.rows.unselected": 0,
			},
		},
		{
			name:       "missing counts are not zero",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Success"}`,
			wantStatus: "success",
		},
		{
			name:       "null counts are not zero",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Success","NumberTotalRows":null,"NumberLoadedRows":null,"NumberFilteredRows":null,"NumberUnselectedRows":null}`,
			wantStatus: "success",
		},
		{
			name:       "negative counts ignored",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Success","NumberTotalRows":-1,"NumberLoadedRows":-2,"NumberFilteredRows":-3,"NumberUnselectedRows":-4}`,
			wantStatus: "success",
		},
		{
			name:       "publish timeout remains successful but not reported loaded",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Publish Timeout","NumberTotalRows":2,"NumberLoadedRows":2}`,
			wantStatus: "publish_timeout",
		},
		{
			name:       "duplicate label remains successful but not reported loaded",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Label Already Exists","NumberTotalRows":2,"NumberLoadedRows":2}`,
			wantStatus: "label_already_exists",
		},
		{
			name:       "failed status does not report rows",
			httpStatus: http.StatusOK,
			body:       `{"Status":"Fail","NumberTotalRows":2,"NumberLoadedRows":1}`,
			wantErr:    true,
			wantStatus: "failed",
		},
		{
			name:       "unknown status is bounded",
			httpStatus: http.StatusOK,
			body:       `{"Status":"future-status"}`,
			wantErr:    true,
			wantStatus: "unknown",
		},
		{
			name:       "missing status is unknown",
			httpStatus: http.StatusOK,
			body:       `{}`,
			wantErr:    true,
			wantStatus: "unknown",
		},
		{
			name:       "non-2xx JSON success preserves baseline behavior",
			httpStatus: http.StatusInternalServerError,
			body:       `{"Status":"Success","NumberTotalRows":1,"NumberLoadedRows":1}`,
			wantStatus: "success",
			rows: map[string]int64{
				"otelcol.exporter.doris.stream_load.rows.total":  1,
				"otelcol.exporter.doris.stream_load.rows.loaded": 1,
			},
		},
		{
			name:       "invalid JSON",
			httpStatus: http.StatusOK,
			body:       `not-json`,
			wantErr:    true,
			wantStage:  "response_parse",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exporter, reader := newTraceTelemetryExporter(t, func(w http.ResponseWriter, _ *http.Request) {
				if tt.httpStatus != 0 {
					w.WriteHeader(tt.httpStatus)
				}
				_, _ = io.WriteString(w, tt.body)
			})
			err := exporter.pushTraceData(t.Context(), simpleTraces(2))
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			got := collectTraceTelemetry(t, reader)
			if tt.wantStage != "" {
				assert.Equal(t, []telemetrySample{{value: 1, stage: tt.wantStage}}, got["otelcol.exporter.doris.stream_load.errors"])
				assert.NotContains(t, got, "otelcol.exporter.doris.stream_load.responses")
			} else {
				assert.Equal(t, []telemetrySample{{value: 1, status: tt.wantStatus}}, got["otelcol.exporter.doris.stream_load.responses"])
			}
			for _, name := range []string{
				"otelcol.exporter.doris.stream_load.rows.total",
				"otelcol.exporter.doris.stream_load.rows.loaded",
				"otelcol.exporter.doris.stream_load.rows.filtered",
				"otelcol.exporter.doris.stream_load.rows.unselected",
			} {
				if value, ok := tt.rows[name]; ok {
					assert.Equal(t, []telemetrySample{{value: value}}, got[name], name)
				} else {
					assert.NotContains(t, got, name, name)
				}
			}
		})
	}
}

func TestTraceStreamLoadErrorTelemetry(t *testing.T) {
	tests := []struct {
		name      string
		roundTrip roundTripFunc
		endpoint  string
		wantStage string
	}{
		{
			name:      "request construction",
			endpoint:  "://invalid",
			wantStage: "request",
		},
		{
			name: "transport",
			roundTrip: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("invented transport error")
			},
			wantStage: "transport",
		},
		{
			name: "response read",
			roundTrip: func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(errorReader{}),
				}, nil
			},
			wantStage: "response_read",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exporter, reader := newTraceTelemetryExporter(t, func(http.ResponseWriter, *http.Request) {})
			if tt.endpoint != "" {
				exporter.cfg.ClientConfig.Endpoint = tt.endpoint
			}
			if tt.roundTrip != nil {
				exporter.client = &http.Client{Transport: tt.roundTrip}
			}
			require.Error(t, exporter.pushTraceData(t.Context(), simpleTraces(1)))
			got := collectTraceTelemetry(t, reader)
			assert.Equal(t, []telemetrySample{{value: 1, stage: tt.wantStage}}, got["otelcol.exporter.doris.stream_load.errors"])
			assert.NotContains(t, got, "otelcol.exporter.doris.stream_load.responses")
		})
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestTraceStreamLoadTelemetryCountsAttempts(t *testing.T) {
	exporter, reader := newTraceTelemetryExporter(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Status":"Success","NumberTotalRows":2,"NumberLoadedRows":1,"NumberFilteredRows":1,"NumberUnselectedRows":0}`)
	})
	for range 2 {
		require.NoError(t, exporter.pushTraceData(t.Context(), simpleTraces(2)))
	}
	got := collectTraceTelemetry(t, reader)
	assert.Equal(t, []telemetrySample{{value: 2, status: "success"}}, got["otelcol.exporter.doris.stream_load.responses"])
	assert.Equal(t, []telemetrySample{{value: 4}}, got["otelcol.exporter.doris.stream_load.rows.total"])
	assert.Equal(t, []telemetrySample{{value: 2}}, got["otelcol.exporter.doris.stream_load.rows.loaded"])
	assert.Equal(t, []telemetrySample{{value: 2}}, got["otelcol.exporter.doris.stream_load.rows.filtered"])
	assert.Equal(t, []telemetrySample{{value: 0}}, got["otelcol.exporter.doris.stream_load.rows.unselected"])
}

func TestNormalizedStreamLoadStatus(t *testing.T) {
	for status, want := range map[string]string{
		"Success":              "success",
		"Publish Timeout":      "publish_timeout",
		"Label Already Exists": "label_already_exists",
		"Fail":                 "failed",
		"future-status":        "unknown",
		"":                     "unknown",
	} {
		t.Run(strconv.Quote(status), func(t *testing.T) {
			assert.Equal(t, want, normalizedStreamLoadStatus(status))
		})
	}
}
