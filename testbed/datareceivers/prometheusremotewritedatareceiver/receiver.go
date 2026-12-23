// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusremotewritedatareceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/testbed/datareceivers/prometheusremotewritedatareceiver"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang/snappy"
	"github.com/prometheus/prometheus/prompb"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/testbed/testbed"
)

// Stats holds cumulative request and payload counters observed by
// PrometheusRemoteWriteDataReceiver.
type Stats struct {
	Requests                 uint64
	FailedRequests           uint64
	BenchSamples             uint64
	BenchHistograms          uint64
	TargetInfoSamples        uint64
	TargetInfoWithExtraAttrs uint64

	// prevent unkeyed literal initialization
	_ struct{}
}

// PrometheusRemoteWriteDataReceiver implements testbed.DataReceiver as an HTTP
// endpoint accepting Snappy-compressed Prometheus Remote Write 1.0 requests.
type PrometheusRemoteWriteDataReceiver struct {
	testbed.DataReceiverBase

	server *http.Server
	wg     sync.WaitGroup

	mu    sync.Mutex
	stats Stats
}

var _ testbed.DataReceiver = (*PrometheusRemoteWriteDataReceiver)(nil)

func NewPrometheusRemoteWriteDataReceiver(port int) *PrometheusRemoteWriteDataReceiver {
	return &PrometheusRemoteWriteDataReceiver{
		DataReceiverBase: testbed.DataReceiverBase{Port: port},
	}
}

func (dr *PrometheusRemoteWriteDataReceiver) Snapshot() Stats {
	dr.mu.Lock()
	defer dr.mu.Unlock()
	return dr.stats
}

func (dr *PrometheusRemoteWriteDataReceiver) Start(_ consumer.Traces, mc consumer.Metrics, _ consumer.Logs) error {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", dr.Port))
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/write", func(w http.ResponseWriter, r *http.Request) {
		dr.handleWrite(w, r, mc)
	})

	dr.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	dr.wg.Go(func() {
		if serveErr := dr.server.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			dr.mu.Lock()
			dr.stats.FailedRequests++
			dr.mu.Unlock()
		}
	})
	return nil
}

func (dr *PrometheusRemoteWriteDataReceiver) handleWrite(w http.ResponseWriter, r *http.Request, mc consumer.Metrics) {
	defer r.Body.Close()

	if r.Method != http.MethodPost {
		dr.recordFailure()
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	compressed, err := io.ReadAll(r.Body)
	if err != nil {
		dr.recordFailure()
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	uncompressed, err := snappy.Decode(nil, compressed)
	if err != nil {
		dr.recordFailure()
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var req prompb.WriteRequest
	if err := req.Unmarshal(uncompressed); err != nil {
		dr.recordFailure()
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var totalPoints int
	var benchSamples, benchHistograms, targetInfoSamples, targetInfoWithExtraAttrs uint64
	for i := range req.Timeseries {
		ts := &req.Timeseries[i]
		nSamples := len(ts.Samples)
		nHistograms := len(ts.Histograms)
		totalPoints += nSamples + nHistograms

		name := metricName(ts.Labels)
		switch {
		case name == "target_info":
			targetInfoSamples += uint64(nSamples)
			if hasLabel(ts.Labels, "env", "prod") {
				targetInfoWithExtraAttrs += uint64(nSamples)
			}
		case strings.HasPrefix(name, "bench_"):
			benchSamples += uint64(nSamples)
			benchHistograms += uint64(nHistograms)
		}
	}

	if err := reportMetricsCount(r.Context(), mc, totalPoints); err != nil {
		dr.recordFailure()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	dr.mu.Lock()
	dr.stats.Requests++
	dr.stats.BenchSamples += benchSamples
	dr.stats.BenchHistograms += benchHistograms
	dr.stats.TargetInfoSamples += targetInfoSamples
	dr.stats.TargetInfoWithExtraAttrs += targetInfoWithExtraAttrs
	dr.mu.Unlock()

	w.WriteHeader(http.StatusNoContent)
}

func (dr *PrometheusRemoteWriteDataReceiver) recordFailure() {
	dr.mu.Lock()
	dr.stats.FailedRequests++
	dr.mu.Unlock()
}

func metricName(labels []prompb.Label) string {
	for _, lbl := range labels {
		if lbl.Name == "__name__" {
			return lbl.Value
		}
	}
	return ""
}

func hasLabel(labels []prompb.Label, name, value string) bool {
	for _, lbl := range labels {
		if lbl.Name == name && lbl.Value == value {
			return true
		}
	}
	return false
}

type mockMetricCounter interface {
	MockConsumeMetricData(metricsCount int) error
}

func reportMetricsCount(ctx context.Context, mc consumer.Metrics, count int) error {
	if mc == nil || count == 0 {
		return nil
	}
	if mockMC, ok := mc.(mockMetricCounter); ok {
		return mockMC.MockConsumeMetricData(count)
	}
	md := pmetric.NewMetrics()
	dps := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints()
	dps.EnsureCapacity(count)
	for range count {
		dps.AppendEmpty()
	}
	return mc.ConsumeMetrics(ctx, md)
}

func (dr *PrometheusRemoteWriteDataReceiver) Stop() error {
	if dr.server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := dr.server.Shutdown(ctx)
	if err != nil {
		_ = dr.server.Close()
	}
	dr.wg.Wait()
	return err
}

func (dr *PrometheusRemoteWriteDataReceiver) GenConfigYAMLStr() string {
	format := `
  prometheus_remote_write:
    http:
      endpoint: "http://127.0.0.1:%d/api/v1/write"
      tls:
        insecure: true
`
	return fmt.Sprintf(format, dr.Port)
}

func (*PrometheusRemoteWriteDataReceiver) ProtocolName() string {
	return "prometheus_remote_write"
}
