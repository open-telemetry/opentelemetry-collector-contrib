// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package loadbalancingexporter

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/exporter/otlphttpexporter"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/loadbalancingexporter/internal/metadata"
)

// signalBackend is an OTLP/HTTP backend that records the request paths and the service names it received.
type signalBackend struct {
	*httptest.Server
	mu       sync.Mutex
	paths    map[string]int
	services map[string]int
}

// newSignalBackend decodes each request body with decode, which returns the service names found in it.
func newSignalBackend(t *testing.T, decode func([]byte) ([]string, error)) *signalBackend {
	t.Helper()
	b := &signalBackend{paths: map[string]int{}, services: map[string]int{}}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			body, _ = io.ReadAll(gz)
			_ = gz.Close()
		}
		svcs, err := decode(body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b.mu.Lock()
		b.paths[r.URL.Path]++
		for _, s := range svcs {
			b.services[s]++
		}
		b.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(b.Close)
	return b
}

func decodeTraces(body []byte) ([]string, error) {
	req := ptraceotlp.NewExportRequest()
	if err := req.UnmarshalProto(body); err != nil {
		return nil, err
	}
	var out []string
	rss := req.Traces().ResourceSpans()
	for i := range rss.Len() {
		svc, _ := rss.At(i).Resource().Attributes().Get("service.name")
		out = append(out, svc.Str())
	}
	return out, nil
}

func decodeMetrics(body []byte) ([]string, error) {
	req := pmetricotlp.NewExportRequest()
	if err := req.UnmarshalProto(body); err != nil {
		return nil, err
	}
	var out []string
	rms := req.Metrics().ResourceMetrics()
	for i := range rms.Len() {
		svc, _ := rms.At(i).Resource().Attributes().Get("service.name")
		out = append(out, svc.Str())
	}
	return out, nil
}

func decodeLogs(body []byte) ([]string, error) {
	req := plogotlp.NewExportRequest()
	if err := req.UnmarshalProto(body); err != nil {
		return nil, err
	}
	var out []string
	rls := req.Logs().ResourceLogs()
	for i := range rls.Len() {
		svc, _ := rls.At(i).Resource().Attributes().Get("service.name")
		out = append(out, svc.Str())
	}
	return out, nil
}

// checkSpread asserts that every service reached exactly one backend, every send arrived, and the data was
// spread over more than one backend. It also asserts the path that the OTLP/HTTP exporter used.
func checkSpread(t *testing.T, backends []*signalBackend, services []string, sends int, path string) {
	t.Helper()
	owner := map[string]int{}
	used := 0
	for i, b := range backends {
		b.mu.Lock()
		if len(b.services) > 0 {
			used++
		}
		for p := range b.paths {
			assert.Equal(t, path, p)
		}
		for svc, n := range b.services {
			_, dup := owner[svc]
			assert.False(t, dup, "%s was sent to more than one backend", svc)
			owner[svc] = i
			assert.Equal(t, sends, n, "every send of %s reaches the same backend", svc)
		}
		b.mu.Unlock()
	}
	assert.Len(t, owner, len(services), "no data lost")
	assert.Greater(t, used, 1, "data is spread over backends")
}

func serviceNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("svc-%d", i)
	}
	return out
}

func hostsOf(backends []*signalBackend) []string {
	hosts := make([]string, len(backends))
	for i, b := range backends {
		hosts[i] = b.Listener.Addr().String()
	}
	return hosts
}

// tracesBatch builds one batch holding one resource span per service.
func tracesBatch(services []string) ptrace.Traces {
	td := ptrace.NewTraces()
	for _, svc := range services {
		rs := td.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("service.name", svc)
		span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		span.SetTraceID(pcommon.TraceID{1})
		span.SetSpanID(pcommon.SpanID{1})
	}
	return td
}

func metricsBatch(services []string) pmetric.Metrics {
	md := pmetric.NewMetrics()
	for _, svc := range services {
		rm := md.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("service.name", svc)
		m := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		m.SetName("metric")
		m.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
	}
	return md
}

func logsBatch(services []string) plog.Logs {
	ld := plog.NewLogs()
	for _, svc := range services {
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("service.name", svc)
		rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("line")
	}
	return ld
}

// TestOTLPHTTPRoutesToOneBackend checks for every signal that series of the
// same service always reach the same backend, that no data is lost, and that
// the configured endpoint path is the one the OTLP/HTTP exporter used.
func TestOTLPHTTPRoutesToOneBackend(t *testing.T) {
	services := serviceNames(30)
	const sends = 3
	ctx := t.Context()
	set := exportertest.NewNopSettings(metadata.Type)
	host := componenttest.NewNopHost()
	shutdownCtx := context.WithoutCancel(ctx)

	tests := []struct {
		name         string
		decode       func([]byte) ([]string, error)
		mutate       func(*otlphttpexporter.Config)
		send         func(t *testing.T, cfg *Config) error
		expectedPath string
	}{
		{
			name:   "traces",
			decode: decodeTraces,
			mutate: func(h *otlphttpexporter.Config) {
				h.TracesEndpoint = "http://placeholder/custom/v1/traces"
			},
			send: func(t *testing.T, cfg *Config) error {
				te, err := createTracesExporter(ctx, set, cfg)
				require.NoError(t, err)
				require.NoError(t, te.Start(ctx, host))
				t.Cleanup(func() { require.NoError(t, te.Shutdown(shutdownCtx)) })
				for range sends {
					require.NoError(t, te.ConsumeTraces(ctx, tracesBatch(services)))
				}
				return nil
			},
			expectedPath: "/custom/v1/traces",
		},
		{
			name:   "metrics",
			decode: decodeMetrics,
			mutate: func(h *otlphttpexporter.Config) {
				h.MetricsEndpoint = "http://placeholder/opentelemetry/v1/metrics"
			},
			send: func(t *testing.T, cfg *Config) error {
				me, err := createMetricsExporter(ctx, set, cfg)
				require.NoError(t, err)
				require.NoError(t, me.Start(ctx, host))
				t.Cleanup(func() { require.NoError(t, me.Shutdown(shutdownCtx)) })
				for range sends {
					require.NoError(t, me.ConsumeMetrics(ctx, metricsBatch(services)))
				}
				return nil
			},
			expectedPath: "/opentelemetry/v1/metrics",
		},
		{
			name:   "logs",
			decode: decodeLogs,
			// Only endpoint is set, so the exporter appends /v1/logs as the OTLP/HTTP exporter does.
			mutate: func(h *otlphttpexporter.Config) {
				h.ClientConfig.Endpoint = "http://placeholder"
			},
			send: func(t *testing.T, cfg *Config) error {
				le, err := createLogsExporter(ctx, set, cfg)
				require.NoError(t, err)
				require.NoError(t, le.Start(ctx, host))
				t.Cleanup(func() { require.NoError(t, le.Shutdown(shutdownCtx)) })
				for range sends {
					require.NoError(t, le.ConsumeLogs(ctx, logsBatch(services)))
				}
				return nil
			},
			expectedPath: "/v1/logs",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backends := []*signalBackend{
				newSignalBackend(t, tt.decode), newSignalBackend(t, tt.decode), newSignalBackend(t, tt.decode),
			}
			cfg := httpTestConfig(t, hostsOf(backends), tt.mutate)
			cfg.RoutingKey = svcRoutingStr
			require.NoError(t, tt.send(t, cfg))
			checkSpread(t, backends, services, sends, tt.expectedPath)
		})
	}
}

func metricsFor(services ...string) pmetric.Metrics {
	return metricsBatch(services)
}

func newHTTPMetricsExporter(t *testing.T, cfg *Config) func(pmetric.Metrics) error {
	t.Helper()
	ctx := t.Context()
	me, err := createMetricsExporter(ctx, exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	require.NoError(t, me.Start(ctx, componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, me.Shutdown(context.WithoutCancel(ctx))) })
	return func(md pmetric.Metrics) error { return me.ConsumeMetrics(ctx, md) }
}

func TestOTLPHTTPRetriesTransientErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	cfg := httpTestConfig(t, []string{u.Host}, func(h *otlphttpexporter.Config) {
		h.ClientConfig.Endpoint = "http://placeholder"
		h.RetryConfig.Enabled = true
		h.RetryConfig.InitialInterval = 5 * time.Millisecond
		h.RetryConfig.MaxInterval = 10 * time.Millisecond
	})
	require.NoError(t, newHTTPMetricsExporter(t, cfg)(metricsFor("svc")))
	assert.EqualValues(t, 3, calls.Load())
}

func TestOTLPHTTPPermanentErrorIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	cfg := httpTestConfig(t, []string{u.Host}, func(h *otlphttpexporter.Config) {
		h.ClientConfig.Endpoint = "http://placeholder"
		h.RetryConfig.Enabled = true
		h.RetryConfig.InitialInterval = 5 * time.Millisecond
	})
	require.Error(t, newHTTPMetricsExporter(t, cfg)(metricsFor("svc")))
	assert.EqualValues(t, 1, calls.Load())
}

func TestOTLPHTTPUnreachableBackendReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.Listener.Addr().String()
	srv.Close()

	cfg := httpTestConfig(t, []string{addr}, func(h *otlphttpexporter.Config) {
		h.ClientConfig.Endpoint = "http://placeholder"
		h.ClientConfig.Timeout = time.Second
	})
	require.Error(t, newHTTPMetricsExporter(t, cfg)(metricsFor("svc")))
}

func TestOTLPHTTPClientTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	cfg := httpTestConfig(t, []string{u.Host}, func(h *otlphttpexporter.Config) {
		h.ClientConfig.Endpoint = "http://placeholder"
		h.ClientConfig.Timeout = 50 * time.Millisecond
	})
	start := time.Now()
	require.Error(t, newHTTPMetricsExporter(t, cfg)(metricsFor("svc")))
	assert.Less(t, time.Since(start), 5*time.Second)
}

// TestOTLPHTTPBackendChanges checks that resolved backends without a port get 4318 and that
// exporters are added and removed when the resolver changes.
func TestOTLPHTTPBackendChanges(t *testing.T) {
	cfg := httpTestConfig(t, []string{"a"}, func(h *otlphttpexporter.Config) { h.ClientConfig.Endpoint = "http://placeholder" })
	var mu sync.Mutex
	var created []string
	factory := func(_ context.Context, endpoint string) (component.Component, error) {
		mu.Lock()
		created = append(created, endpoint)
		mu.Unlock()
		return mockComponent{}, nil
	}
	lb, err := newLoadBalancer(exportertest.NewNopSettings(metadata.Type).Logger, cfg, factory, nil)
	require.NoError(t, err)
	lb.host = componenttest.NewNopHost()

	lb.onBackendChanges([]string{"a", "b:9000"})
	assert.ElementsMatch(t, []string{"a:4318", "b:9000"}, created)
	assert.Equal(t, 2, lb.NumBackends())
	assert.ElementsMatch(t, []string{"a", "b:9000"}, ringEndpoints(lb.ring))

	lb.onBackendChanges([]string{"b:9000", "c"})
	assert.ElementsMatch(t, []string{"a:4318", "b:9000", "c:4318"}, created)
	assert.Equal(t, 2, lb.NumBackends())
	assert.ElementsMatch(t, []string{"b:9000", "c"}, ringEndpoints(lb.ring))
	lb.exportersShutdownWG.Wait()
}

// ringEndpoints returns the distinct endpoints present in the routing ring.
func ringEndpoints(ring *hashRing) []string {
	seen := map[string]struct{}{}
	for _, item := range ring.items {
		seen[item.endpoint] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for e := range seen {
		out = append(out, e)
	}
	return out
}

// TestOTLPHTTPTLSBackend sends over https, which checks that the scheme of the endpoint is kept.
func TestOTLPHTTPTLSBackend(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	cfg := httpTestConfig(t, []string{u.Host}, func(h *otlphttpexporter.Config) {
		h.ClientConfig.Endpoint = "https://placeholder"
		h.ClientConfig.TLS.InsecureSkipVerify = true
	})

	ctx := t.Context()
	me, err := createMetricsExporter(ctx, exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	require.NoError(t, me.Start(ctx, componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, me.Shutdown(t.Context())) })

	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "svc")
	rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetName("metric")
	require.NoError(t, me.ConsumeMetrics(ctx, md))
	assert.EqualValues(t, 1, hits.Load())
}
