// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewritedatareceiver

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/golang/snappy"
	"github.com/prometheus/prometheus/prompb"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
)

type countingMockConsumer struct {
	consumertest.Consumer
	count int
}

func (c *countingMockConsumer) MockConsumeMetricData(metricsCount int) error {
	c.count += metricsCount
	return nil
}

func postWriteRequest(t *testing.T, client *http.Client, endpoint string, body []byte) int {
	t.Helper()
	httpReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
	require.NoError(t, err)
	resp, err := client.Do(httpReq)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}

func sampleWriteRequest(t *testing.T) []byte {
	t.Helper()
	req := &prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{
			{
				Labels:  []prompb.Label{{Name: "__name__", Value: "bench_metric_0"}},
				Samples: []prompb.Sample{{Value: 1, Timestamp: 1000}, {Value: 2, Timestamp: 2000}},
			},
			{
				Labels:     []prompb.Label{{Name: "__name__", Value: "bench_native_histogram_0"}},
				Histograms: []prompb.Histogram{{Count: &prompb.Histogram_CountInt{CountInt: 5}, Timestamp: 1000}},
			},
			{
				Labels: []prompb.Label{
					{Name: "__name__", Value: "target_info"},
					{Name: "env", Value: "prod"},
				},
				Samples: []prompb.Sample{{Value: 1, Timestamp: 1000}},
			},
		},
	}
	raw, err := req.Marshal()
	require.NoError(t, err)
	return snappy.Encode(nil, raw)
}

func TestPrometheusRemoteWriteDataReceiver(t *testing.T) {
	port := testutil.GetAvailablePort(t)
	dr := NewPrometheusRemoteWriteDataReceiver(port)
	mc := &countingMockConsumer{}
	require.NoError(t, dr.Start(nil, mc, nil))
	t.Cleanup(func() {
		require.NoError(t, dr.Stop())
	})

	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/v1/write", port)
	client := &http.Client{}
	t.Cleanup(client.CloseIdleConnections)

	require.Equal(t, http.StatusNoContent, postWriteRequest(t, client, endpoint, sampleWriteRequest(t)))

	stats := dr.Snapshot()
	require.Equal(t, uint64(1), stats.Requests)
	require.Equal(t, uint64(0), stats.FailedRequests)
	require.Equal(t, uint64(2), stats.BenchSamples)
	require.Equal(t, uint64(1), stats.BenchHistograms)
	require.Equal(t, uint64(1), stats.TargetInfoSamples)
	require.Equal(t, uint64(1), stats.TargetInfoWithExtraAttrs)
	require.Equal(t, 4, mc.count)

	// Invalid Snappy payload returns 400 and increments FailedRequests.
	require.Equal(t, http.StatusBadRequest, postWriteRequest(t, client, endpoint, []byte("not-snappy")))
	require.Equal(t, uint64(1), dr.Snapshot().FailedRequests)

	// Valid Snappy wrapping malformed protobuf returns 400 and increments FailedRequests.
	badProto := snappy.Encode(nil, []byte{0xff, 0xff, 0xff, 0xff})
	require.Equal(t, http.StatusBadRequest, postWriteRequest(t, client, endpoint, badProto))
	require.Equal(t, uint64(2), dr.Snapshot().FailedRequests)

	// Non-POST returns 405 and increments FailedRequests.
	getReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint, http.NoBody)
	require.NoError(t, err)
	getResp, err := client.Do(getReq)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, getResp.Body)
	require.NoError(t, err)
	require.NoError(t, getResp.Body.Close())
	require.Equal(t, http.StatusMethodNotAllowed, getResp.StatusCode)
	require.Equal(t, uint64(3), dr.Snapshot().FailedRequests)
}

func TestPrometheusRemoteWriteDataReceiverStandardConsumer(t *testing.T) {
	port := testutil.GetAvailablePort(t)
	dr := NewPrometheusRemoteWriteDataReceiver(port)
	sink := &consumertest.MetricsSink{}
	require.NoError(t, dr.Start(nil, sink, nil))
	t.Cleanup(func() {
		require.NoError(t, dr.Stop())
	})

	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/v1/write", port)
	client := &http.Client{}
	t.Cleanup(client.CloseIdleConnections)

	require.Equal(t, http.StatusNoContent, postWriteRequest(t, client, endpoint, sampleWriteRequest(t)))
	require.Equal(t, 4, sink.DataPointCount())
}

func TestPrometheusRemoteWriteDataReceiverConsumerError(t *testing.T) {
	port := testutil.GetAvailablePort(t)
	dr := NewPrometheusRemoteWriteDataReceiver(port)
	require.NoError(t, dr.Start(nil, consumertest.NewErr(errors.New("boom")), nil))
	t.Cleanup(func() {
		require.NoError(t, dr.Stop())
	})

	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/v1/write", port)
	client := &http.Client{}
	t.Cleanup(client.CloseIdleConnections)

	require.Equal(t, http.StatusInternalServerError, postWriteRequest(t, client, endpoint, sampleWriteRequest(t)))

	stats := dr.Snapshot()
	require.Equal(t, uint64(0), stats.Requests)
	require.Equal(t, uint64(1), stats.FailedRequests)
	require.Equal(t, uint64(0), stats.BenchSamples)
	require.Equal(t, uint64(0), stats.BenchHistograms)
}
