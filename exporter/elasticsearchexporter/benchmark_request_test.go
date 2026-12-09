// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadata"
)

// The benchmarks in this file compare the exporter with and without the
// exporter.elasticsearch.ExactBatchSizing feature gate:
//
//	go test -run='^$' -bench=BenchmarkRequestPath -benchmem -count=10 | tee bench.txt
//	benchstat -col /ExactBatchSizing bench.txt

// BenchmarkRequestPath measures a whole Consume* call, from receiving pdata
// to getting the response of the bulk request, through the sending queue and
// the batcher of the exporter.
//
// Every call sends a single bulk request with all the documents of the call.
func BenchmarkRequestPath(b *testing.B) {
	for _, signal := range []string{"logs", "traces"} {
		for _, mode := range allMappingModes {
			if signal == "traces" && mode == MappingBodyMap {
				continue // not supported
			}
			for _, docs := range []int{100, 1000} {
				for _, enabled := range []bool{false, true} {
					name := fmt.Sprintf("%s/mode=%s/docs=%d/ExactBatchSizing=%t", signal, mode, docs, enabled)
					b.Run(name, func(b *testing.B) {
						benchmarkRequestPath(b, signal, mode, docs, enabled, nil)
					})
				}
			}
		}
	}
}

// BenchmarkRequestPathPartitioned is BenchmarkRequestPath with batches
// partitioned by client metadata.
func BenchmarkRequestPathPartitioned(b *testing.B) {
	for _, signal := range []string{"logs", "traces"} {
		for _, enabled := range []bool{false, true} {
			name := fmt.Sprintf("%s/mode=otel/docs=1000/ExactBatchSizing=%t", signal, enabled)
			b.Run(name, func(b *testing.B) {
				benchmarkRequestPath(b, signal, MappingOTel, 1000, enabled, []string{"x-tenant", "x-elastic-mapping-mode"})
			})
		}
	}
}

func benchmarkRequestPath(b *testing.B, signal string, mode MappingMode, docs int, gateEnabled bool, metadataKeys []string) {
	setExactBatchSizingFeatureGate(b, gateEnabled)

	server := newBenchESServer(b, docs)
	cfg := withDefaultConfig(func(cfg *Config) {
		cfg.Endpoints = []string{server.URL}
		cfg.MetadataKeys = metadataKeys

		// Consume* returns only after the bulk request that holds its
		// documents is done, and that bulk request holds nothing else.
		queue := cfg.QueueBatchConfig.Get()
		queue.WaitForResult = true
		queue.NumConsumers = 1
		batch := queue.Batch.Get()
		batch.Sizer = exporterhelper.RequestSizerTypeItems
		batch.MinSize = int64(docs)
		batch.MaxSize = int64(docs)
	})

	ctx := client.NewContext(b.Context(), client.Info{
		Metadata: client.NewMetadata(map[string][]string{
			"x-elastic-mapping-mode": {mode.String()},
			"x-tenant":               {"tenant"},
		}),
	})
	set := exportertest.NewNopSettings(metadata.Type)
	host := componenttest.NewNopHost()

	var consume func() error
	switch signal {
	case "logs":
		exp, err := NewFactory().CreateLogs(b.Context(), set, cfg)
		require.NoError(b, err)
		require.NoError(b, exp.Start(b.Context(), host))
		b.Cleanup(func() {
			require.NoError(b, exp.Shutdown(context.WithoutCancel(b.Context())))
		})
		logs := benchLogs(docs, mode)
		consume = func() error { return exp.ConsumeLogs(ctx, logs) }
	case "traces":
		exp, err := NewFactory().CreateTraces(b.Context(), set, cfg)
		require.NoError(b, err)
		require.NoError(b, exp.Start(b.Context(), host))
		b.Cleanup(func() {
			require.NoError(b, exp.Shutdown(context.WithoutCancel(b.Context())))
		})
		traces := benchTraces(docs)
		consume = func() error { return exp.ConsumeTraces(ctx, traces) }
	default:
		b.Fatalf("unknown signal %q", signal)
	}

	b.ReportAllocs()
	for b.Loop() {
		if err := consume(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.N)*float64(docs)/b.Elapsed().Seconds(), "docs/s")
}

// BenchmarkRequestConverter measures encoding pdata into a request, which is
// what is added to a Consume* call when the feature gate is enabled. Without
// the feature gate, the same documents are encoded when a batch is sent.
func BenchmarkRequestConverter(b *testing.B) {
	const docs = 1000

	exp, err := newExporter(withDefaultConfig(), exportertest.NewNopSettings(metadata.Type), "")
	require.NoError(b, err)

	for _, signal := range []string{"logs", "traces"} {
		for _, mode := range allMappingModes {
			if signal == "traces" && mode == MappingBodyMap {
				continue // not supported
			}
			b.Run(fmt.Sprintf("%s/mode=%s", signal, mode), func(b *testing.B) {
				ctx := mappingModeContext(b.Context(), mode)
				logs := benchLogs(docs, mode)
				traces := benchTraces(docs)

				var size int
				b.ReportAllocs()
				for b.Loop() {
					var req interface {
						ItemsCount() int
						BytesSize() int
					}
					var err error
					if signal == "logs" {
						req, err = exp.logsToRequest(ctx, logs)
					} else {
						req, err = exp.tracesToRequest(ctx, traces)
					}
					if err != nil {
						b.Fatal(err)
					}
					if req.ItemsCount() != docs {
						b.Fatalf("expected %d documents, got %d", docs, req.ItemsCount())
					}
					size = req.BytesSize()
				}
				b.ReportMetric(float64(size)/docs, "B/doc")
			})
		}
	}
}

// newBenchESServer starts a fake Elasticsearch that discards the bulk
// requests that it receives, and reports that it indexed the given number of
// documents.
func newBenchESServer(b *testing.B, docs int) *httptest.Server {
	var response bytes.Buffer
	response.WriteString(`{"took":1,"errors":false,"items":[`)
	for i := range docs {
		if i > 0 {
			response.WriteByte(',')
		}
		response.WriteString(`{"create":{"status":201}}`)
	}
	response.WriteString(`]}`)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		fmt.Fprintf(w, `{"version":{"number":%q}}`, currentESVersion)
	})
	mux.HandleFunc("/_bulk", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response.Bytes())
	})

	server := httptest.NewServer(mux)
	b.Cleanup(server.Close)
	return server
}

func benchResource() pcommon.Resource {
	resource := pcommon.NewResource()
	attrs := resource.Attributes()
	attrs.PutStr("service.name", "api")
	attrs.PutStr("service.version", "1.2.3")
	attrs.PutStr("deployment.environment", "prod")
	attrs.PutStr("host.name", "ip-10-0-0-1.eu-west-1.compute.internal")
	attrs.PutStr("k8s.namespace.name", "default")
	attrs.PutStr("k8s.pod.name", "api-5d4f8b7c9-x2x7q")
	attrs.PutStr("cloud.region", "eu-west-1")
	attrs.PutStr("telemetry.sdk.language", "go")
	return resource
}

// benchLogs returns logs with the given number of log records, which can be
// encoded with the given mapping mode.
func benchLogs(n int, mode MappingMode) plog.Logs {
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	benchResource().CopyTo(resourceLogs.Resource())
	scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
	scopeLogs.Scope().SetName("go.opentelemetry.io/contrib/instrumentation/net/http")
	scopeLogs.Scope().SetVersion("0.49.0")
	for _, record := range benchECSLogRecords(n) {
		if mode == MappingBodyMap {
			// The bodymap mapping mode only encodes the body, which must be
			// a map.
			body := record.Body().SetEmptyMap()
			body.PutStr("message", "request completed")
			record.Attributes().CopyTo(body.PutEmptyMap("attributes"))
		}
		record.CopyTo(scopeLogs.LogRecords().AppendEmpty())
	}
	return logs
}

// benchTraces returns traces with the given number of spans.
func benchTraces(n int) ptrace.Traces {
	traces := ptrace.NewTraces()
	resourceSpans := traces.ResourceSpans().AppendEmpty()
	benchResource().CopyTo(resourceSpans.Resource())
	scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()
	scopeSpans.Scope().SetName("go.opentelemetry.io/contrib/instrumentation/net/http")
	scopeSpans.Scope().SetVersion("0.49.0")
	for _, span := range benchECSSpans(n) {
		span.CopyTo(scopeSpans.Spans().AppendEmpty())
	}
	return traces
}
