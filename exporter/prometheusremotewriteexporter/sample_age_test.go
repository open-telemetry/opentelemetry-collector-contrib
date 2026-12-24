// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewriteexporter

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	remoteapi "github.com/prometheus/client_golang/exp/api/remote"
	"github.com/prometheus/prometheus/prompb"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter/internal/metadatatest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
)

func assertExpired(t *testing.T, tel *componenttest.Telemetry, endpoint string, batches, samples int64) {
	t.Helper()
	attrs := attribute.NewSet(attribute.String("exporter", metadata.Type.String()), attribute.String("endpoint", endpoint))
	metadatatest.AssertEqualExporterPrometheusremotewriteExpiredBatches(t, tel,
		[]metricdata.DataPoint[int64]{{Value: batches, Attributes: attrs}}, metricdatatest.IgnoreTimestamp())
	metadatatest.AssertEqualExporterPrometheusremotewriteExpiredSamples(t, tel,
		[]metricdata.DataPoint[int64]{{Value: samples, Attributes: attrs}}, metricdatatest.IgnoreTimestamp())
}

func TestSampleAgeLimit(t *testing.T) {
	for _, version := range []remoteapi.WriteMessageType{remoteapi.WriteV1MessageType, remoteapi.WriteV2MessageType} {
		t.Run(string(version), func(t *testing.T) {
			v2 := version == remoteapi.WriteV2MessageType
			defer testutil.SetFeatureGateForTest(t, metadata.ExporterPrometheusremotewritexporterEnableSendingRW2FeatureGate, v2)()
			server := newFlakyServer(t, func(int64, http.ResponseWriter, *http.Request) {})
			cfg := retryTestConfig(server.URL, time.Second, time.Second)
			cfg.RemoteWriteProtoMsg = version
			cfg.SampleAgeLimit = time.Hour
			tel := componenttest.NewTelemetry()
			defer func() { assert.NoError(t, tel.Shutdown(t.Context())) }()
			exp, err := newPRWExporter(cfg, metadatatest.NewSettings(tel))
			require.NoError(t, err)
			exp.client = server.Client()
			defer func() { assert.NoError(t, exp.Shutdown(t.Context())) }()

			now := time.Now().UnixMilli()
			old := time.Now().Add(-2 * time.Hour).UnixMilli()
			if v2 {
				requests := []*writev2.Request{
					{Timeseries: []writev2.TimeSeries{{Samples: []writev2.Sample{{Timestamp: old}, {Timestamp: 0}}}}},
					{Timeseries: []writev2.TimeSeries{{Histograms: []writev2.Histogram{{Timestamp: old}}}}},
					{Timeseries: []writev2.TimeSeries{{Samples: []writev2.Sample{{Timestamp: old}}}, {Histograms: []writev2.Histogram{{Timestamp: now}}}}},
					{Timeseries: []writev2.TimeSeries{{Metadata: writev2.Metadata{HelpRef: 1}}}, Symbols: []string{"", "help"}},
				}
				require.NoError(t, exp.exportV2(t.Context(), queueRequests(requests)))
			} else {
				requests := []*prompb.WriteRequest{
					{Timeseries: []prompb.TimeSeries{{Samples: []prompb.Sample{{Timestamp: old}, {Timestamp: 0}}}}},
					{Timeseries: []prompb.TimeSeries{{Histograms: []prompb.Histogram{{Timestamp: old}}}}},
					{Timeseries: []prompb.TimeSeries{{Samples: []prompb.Sample{{Timestamp: now}, {Timestamp: old}}}, {Histograms: []prompb.Histogram{{Timestamp: old}}}}},
					{Metadata: []prompb.MetricMetadata{{Help: "help"}}},
				}
				require.NoError(t, exp.export(t.Context(), requests))
			}
			assert.Equal(t, int64(2), server.attempts.Load())
			assertExpired(t, tel, server.URL, 2, 3)
		})
	}
}

type retryTransport func(*http.Request) (*http.Response, error)

func (f retryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSampleAgeLimitStopsUnboundedRetries(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testRetryExpiration(t, false) })
	t.Run("WAL", func(t *testing.T) { testRetryExpiration(t, true) })
}

func testRetryExpiration(t *testing.T, useWAL bool) {
	synctest.Test(t, func(t *testing.T) {
		cfg := retryTestConfig("http://example.com", time.Second, 0)
		cfg.SampleAgeLimit = 10 * time.Millisecond
		if useWAL {
			cfg.WAL = configoptional.Some(WALConfig{Directory: t.TempDir()})
		}
		tel := componenttest.NewTelemetry()
		defer func() { assert.NoError(t, tel.Shutdown(t.Context())) }()
		exp, err := newPRWExporter(cfg, metadatatest.NewSettings(tel))
		require.NoError(t, err)
		defer func() { assert.NoError(t, exp.Shutdown(t.Context())) }()
		attempts := 0
		exp.client = &http.Client{Transport: retryTransport(func(r *http.Request) (*http.Response, error) {
			attempts++
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Request: r}, nil
		})}
		req := &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{{Samples: []prompb.Sample{{Timestamp: time.Now().UnixMilli()}}}}}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if useWAL {
			wal := exp.wal
			require.NoError(t, wal.retrieveWALIndices())
			require.NoError(t, wal.persistToWAL(ctx, []*prompb.WriteRequest{req}))
			entry, err := wal.readPrompbFromWAL(ctx, wal.rWALIndex.Load())
			require.NoError(t, err)
			require.NoError(t, wal.exportThenFrontTruncateWAL(ctx, []*prompb.WriteRequest{entry}))
			assert.Greater(t, wal.rWALIndex.Load(), wal.wWALIndex.Load())
		} else {
			require.NoError(t, exp.export(ctx, []*prompb.WriteRequest{req}))
		}
		// The first retry is exactly at the age limit and is still allowed.
		assert.Equal(t, 2, attempts)
		assertExpired(t, tel, cfg.HTTP.Endpoint, 1, 1)
	})
}

func TestWALSampleAgeLimit(t *testing.T) {
	for _, tt := range []struct {
		name       string
		bufferSize int
		frequency  time.Duration
		fresh      bool
	}{
		{"expired full batch", 2, time.Hour, false},
		{"expired idle tail", 10, 50 * time.Millisecond, false},
		{"fresh request fails then succeeds", 3, time.Hour, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := newFlakyServer(t, func(attempt int64, w http.ResponseWriter, _ *http.Request) {
				if attempt == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			})
			cfg := retryTestConfig(server.URL, time.Second, time.Second)
			cfg.BackOffConfig.Enabled = false
			cfg.SampleAgeLimit = time.Hour
			cfg.WAL = configoptional.Some(WALConfig{Directory: t.TempDir(), BufferSize: tt.bufferSize, TruncateFrequency: tt.frequency})
			tel := componenttest.NewTelemetry()
			defer func() { assert.NoError(t, tel.Shutdown(t.Context())) }()
			exp, err := newPRWExporter(cfg, metadatatest.NewSettings(tel))
			require.NoError(t, err)
			defer func() { assert.NoError(t, exp.Shutdown(t.Context())) }()
			wal := exp.wal
			require.NoError(t, wal.retrieveWALIndices())
			requests := []*prompb.WriteRequest{
				{Timeseries: []prompb.TimeSeries{{Samples: []prompb.Sample{{Timestamp: 0}, {Timestamp: 1}}}}},
				{Timeseries: []prompb.TimeSeries{{Histograms: []prompb.Histogram{{Timestamp: 2}}}}},
			}
			if tt.fresh {
				requests = append(requests, &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{{Samples: []prompb.Sample{{Timestamp: time.Now().UnixMilli()}}}}})
			}
			require.NoError(t, wal.persistToWAL(t.Context(), requests))
			require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
			require.Eventually(t, func() bool {
				_, err := tel.GetMetric("otelcol_exporter_prometheusremotewrite_expired_samples")
				return err == nil
			}, 5*time.Second, 10*time.Millisecond)
			wal.mu.Lock()
			first, firstErr := wal.wal.FirstIndex()
			last, lastErr := wal.wal.LastIndex()
			wal.mu.Unlock()
			require.NoError(t, firstErr)
			require.NoError(t, lastErr)
			assert.Greater(t, first, last)
			if tt.fresh {
				assert.Equal(t, int64(2), server.attempts.Load())
			} else {
				assert.Zero(t, server.attempts.Load())
			}
			assertExpired(t, tel, server.URL, 2, 3)
			assertNoSendFailed(t, tel)
		})
	}
}
