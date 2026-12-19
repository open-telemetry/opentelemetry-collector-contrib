// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/exporter/xexporter"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/elasticsearch"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/esrequest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadatatest"
)

// setExactBatchSizingFeatureGate sets the feature gate for the duration of
// the test, including its subtests.
func setExactBatchSizingFeatureGate(tb testing.TB, enabled bool) {
	tb.Helper()

	gate := metadata.ExporterElasticsearchExactBatchSizingFeatureGate
	previous := gate.IsEnabled()
	require.NoError(tb, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
	tb.Cleanup(func() {
		require.NoError(tb, featuregate.GlobalRegistry().Set(gate.ID(), previous))
	})
}

// forEachGateState runs the test with the feature gate disabled, and then
// with the feature gate enabled.
func forEachGateState(t *testing.T, test func(t *testing.T)) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("ExactBatchSizing=%t", enabled), func(t *testing.T) {
			setExactBatchSizingFeatureGate(t, enabled)
			test(t)
		})
	}
}

var allMappingModes = []MappingMode{MappingNone, MappingECS, MappingOTel, MappingRaw, MappingBodyMap}

// mappingModeContext returns a context that requests the given mapping mode.
func mappingModeContext(ctx context.Context, mode MappingMode) context.Context {
	return client.NewContext(ctx, client.Info{
		Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {mode.String()}}),
	})
}

var requestTestTimestamp = pcommon.NewTimestampFromTime(time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC))

// requestTestLogs returns logs that exercise everything that affects the bulk
// action or the document of a log record: routing, the mapping mode of the
// scope, the document ID, the ingest pipeline and the mapping hints.
func requestTestLogs() plog.Logs {
	logs := plog.NewLogs()
	for r := range 2 {
		resourceLogs := logs.ResourceLogs().AppendEmpty()
		resourceLogs.Resource().Attributes().PutStr("service.name", fmt.Sprintf("service-%d", r))
		resourceLogs.Resource().Attributes().PutStr("data_stream.namespace", fmt.Sprintf("namespace%d", r))
		for s := range 3 {
			scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
			scopeLogs.Scope().SetName(fmt.Sprintf("scope-%d", s))
			if s == 1 {
				// Overrides the mapping mode of the request.
				scopeLogs.Scope().Attributes().PutStr("elastic.mapping.mode", "ecs")
			}

			newRecord := func(name string) plog.LogRecord {
				record := scopeLogs.LogRecords().AppendEmpty()
				record.SetTimestamp(requestTestTimestamp)
				record.SetObservedTimestamp(requestTestTimestamp)
				record.SetSeverityText("INFO")
				record.Attributes().PutStr("name", fmt.Sprintf("%s-%d-%d", name, r, s))
				return record
			}

			newRecord("string_body").Body().SetStr("hello, world")

			body := newRecord("map_body").Body().SetEmptyMap()
			body.PutStr("message", "hello, world")
			body.PutInt("count", 42)

			record := newRecord("document_id_and_pipeline")
			record.Body().SetEmptyMap().PutStr("message", "has an ID")
			record.Attributes().PutStr(elasticsearch.DocumentIDAttributeName, fmt.Sprintf("id-%d-%d", r, s))
			record.Attributes().PutStr(elasticsearch.DocumentPipelineAttributeName, "my-pipeline")

			record = newRecord("dataset")
			record.Body().SetEmptyMap().PutStr("message", "routed elsewhere")
			record.Attributes().PutStr("data_stream.dataset", "custom")

			record = newRecord("noindex")
			record.Body().SetEmptyMap().PutStr("message", "not indexed")
			record.Attributes().PutEmptySlice(elasticsearch.MappingHintsAttrKey).AppendEmpty().SetStr(string(elasticsearch.HintNoIndex))
		}
	}
	return logs
}

// requestTestTraces returns traces that exercise everything that affects the
// bulk action or the document of a span or of a span event.
func requestTestTraces() ptrace.Traces {
	traces := ptrace.NewTraces()
	for r := range 2 {
		resourceSpans := traces.ResourceSpans().AppendEmpty()
		resourceSpans.Resource().Attributes().PutStr("service.name", fmt.Sprintf("service-%d", r))
		resourceSpans.Resource().Attributes().PutStr("data_stream.namespace", fmt.Sprintf("namespace%d", r))
		for s := range 3 {
			scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()
			scopeSpans.Scope().SetName(fmt.Sprintf("scope-%d", s))
			if s == 1 {
				// Overrides the mapping mode of the request.
				scopeSpans.Scope().Attributes().PutStr("elastic.mapping.mode", "ecs")
			}

			newSpan := func(name string) ptrace.Span {
				span := scopeSpans.Spans().AppendEmpty()
				span.SetName(fmt.Sprintf("%s-%d-%d", name, r, s))
				span.SetTraceID(pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, byte(16 + r)})
				span.SetSpanID(pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, byte(8 + s)})
				span.SetStartTimestamp(requestTestTimestamp)
				span.SetEndTimestamp(requestTestTimestamp + pcommon.Timestamp(time.Second))
				span.Attributes().PutStr("http.request.method", "GET")
				return span
			}

			newSpan("plain")

			span := newSpan("document_id")
			span.Attributes().PutStr(elasticsearch.DocumentIDAttributeName, fmt.Sprintf("id-%d-%d", r, s))

			span = newSpan("with_events")
			for e := range 2 {
				event := span.Events().AppendEmpty()
				event.SetName(fmt.Sprintf("event-%d", e))
				event.SetTimestamp(requestTestTimestamp)
				event.Attributes().PutStr("event.attr", "value")
			}

			span = newSpan("noindex")
			span.Attributes().PutEmptySlice(elasticsearch.MappingHintsAttrKey).AppendEmpty().SetStr(string(elasticsearch.HintNoIndex))
		}
	}
	return traces
}

func requestTestConfig(cfg *Config) {
	cfg.LogsDynamicID.Enabled = true
	cfg.LogsDynamicPipeline.Enabled = true
	cfg.TracesDynamicID.Enabled = true
}

// TestRequestEquivalence asserts that the same bulk actions and documents are
// sent to Elasticsearch whether the feature gate is enabled or not.
func TestRequestEquivalence(t *testing.T) {
	// waitForResult makes Consume* return only after the documents are sent.
	waitForResult := func(cfg *Config) {
		requestTestConfig(cfg)
		cfg.QueueBatchConfig.Get().WaitForResult = true
	}

	signals := []struct {
		name string
		send func(t *testing.T, ctx context.Context, url string)
	}{{
		name: "logs",
		send: func(t *testing.T, ctx context.Context, url string) {
			// The error is not asserted: items that cannot be encoded fail
			// the request without the feature gate, and are only logged
			// with it.
			_ = newTestLogsExporter(t, url, waitForResult).ConsumeLogs(ctx, requestTestLogs())
		},
	}, {
		name: "traces",
		send: func(t *testing.T, ctx context.Context, url string) {
			_ = newTestTracesExporter(t, url, waitForResult).ConsumeTraces(ctx, requestTestTraces())
		},
	}}

	for _, signal := range signals {
		for _, mode := range allMappingModes {
			t.Run(signal.name+"/"+mode.String(), func(t *testing.T) {
				var sent [2][]itemRequest
				for i, enabled := range []bool{false, true} {
					t.Run(fmt.Sprintf("ExactBatchSizing=%t", enabled), func(t *testing.T) {
						setExactBatchSizingFeatureGate(t, enabled)

						recorder := newBulkRecorder()
						server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
							recorder.Record(docs)
							return itemsAllOK(docs)
						})
						signal.send(t, mappingModeContext(t.Context(), mode), server.URL)
						sent[i] = recorder.Items()
					})
				}

				require.NotEmpty(t, sent[0])
				// Documents of different mapping modes are sent concurrently,
				// so their order is not defined.
				assertItemRequests(t, sent[0], sent[1], false)
			})
		}
	}
}

// rawBulk is a bulk request as it was received by Elasticsearch.
type rawBulk struct {
	// body is the uncompressed body of the bulk request.
	body  []byte
	items []itemRequest
}

type rawBulkRecorder struct {
	mu    sync.Mutex
	bulks []rawBulk
}

func (r *rawBulkRecorder) Bulks() []rawBulk {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rawBulk(nil), r.bulks...)
}

func (r *rawBulkRecorder) NumItems() int {
	var n int
	for _, bulk := range r.Bulks() {
		n += len(bulk.items)
	}
	return n
}

// newRawBulkServer starts a fake Elasticsearch that records the uncompressed
// body of the bulk requests that it receives, and indexes all the documents
// successfully.
func newRawBulkServer(t *testing.T) (*httptest.Server, *rawBulkRecorder) {
	recorder := &rawBulkRecorder{}
	server := newESTestServerBulkHandlerFunc(t, currentESVersion, handleErr(func(w http.ResponseWriter, req *http.Request) error {
		var reader io.Reader = req.Body
		if req.Header.Get("Content-Encoding") == "gzip" {
			gzipReader, err := gzip.NewReader(req.Body)
			if err != nil {
				return &httpTestError{status: http.StatusBadRequest, cause: err}
			}
			reader = gzipReader
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			return &httpTestError{status: http.StatusBadRequest, cause: err}
		}

		lines := bytes.Split(bytes.TrimSuffix(body, []byte("\n")), []byte("\n"))
		if len(lines)%2 != 0 {
			return &httpTestError{status: http.StatusBadRequest, message: "action without document"}
		}
		bulk := rawBulk{body: body}
		for i := 0; i < len(lines); i += 2 {
			bulk.items = append(bulk.items, itemRequest{Action: lines[i], Document: lines[i+1]})
		}

		recorder.mu.Lock()
		recorder.bulks = append(recorder.bulks, bulk)
		recorder.mu.Unlock()

		responses, err := itemsAllOK(bulk.items)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(bulkResult{Items: responses})
	}))
	return server, recorder
}

// newStartedTestExporter returns a started exporter that is not wrapped by
// exporterhelper, in order to call its converters and its pusher directly.
func newStartedTestExporter(t *testing.T, fns ...func(*Config)) *elasticsearchExporter {
	exp, err := newExporter(withDefaultConfig(fns...), exportertest.NewNopSettings(metadata.Type), "")
	require.NoError(t, err)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, exp.Shutdown(context.WithoutCancel(t.Context())))
	})
	return exp
}

// TestRequestSize asserts that the size of a request is the size of the
// uncompressed body of the bulk request that it is sent in.
func TestRequestSize(t *testing.T) {
	signals := []struct {
		name    string
		convert func(*elasticsearchExporter, context.Context) (xexporterhelper.Request, error)
	}{{
		name: "logs",
		convert: func(exp *elasticsearchExporter, ctx context.Context) (xexporterhelper.Request, error) {
			logs := plog.NewLogs()
			scopeLogs := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty()
			for i := range 10 {
				record := scopeLogs.LogRecords().AppendEmpty()
				record.SetTimestamp(requestTestTimestamp)
				record.Body().SetEmptyMap().PutStr("message", fmt.Sprintf("log record %d", i))
			}
			return exp.logsToRequest(ctx, logs)
		},
	}, {
		name: "traces",
		convert: func(exp *elasticsearchExporter, ctx context.Context) (xexporterhelper.Request, error) {
			traces := ptrace.NewTraces()
			scopeSpans := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
			for i := range 10 {
				span := scopeSpans.Spans().AppendEmpty()
				span.SetName(fmt.Sprintf("span %d", i))
				span.SetStartTimestamp(requestTestTimestamp)
			}
			return exp.tracesToRequest(ctx, traces)
		},
	}}

	for _, signal := range signals {
		for _, mode := range allMappingModes {
			if signal.name == "traces" && mode == MappingBodyMap {
				continue // not supported
			}
			t.Run(signal.name+"/"+mode.String(), func(t *testing.T) {
				server, recorder := newRawBulkServer(t)
				exp := newStartedTestExporter(t, func(cfg *Config) {
					cfg.Endpoints = []string{server.URL}
				})

				ctx := mappingModeContext(t.Context(), mode)
				req, err := signal.convert(exp, ctx)
				require.NoError(t, err)
				assert.Equal(t, 10, req.ItemsCount())

				require.NoError(t, exp.pushRequest(ctx, req))
				bulks := recorder.Bulks()
				require.Len(t, bulks, 1)
				assert.Len(t, bulks[0].items, req.ItemsCount())
				assert.Equal(t, len(bulks[0].body), req.BytesSize())
			})
		}
	}
}

// TestExactBatchSizing asserts that with the feature gate enabled, the
// maximum size of a batch in bytes is the maximum size of the uncompressed
// body of a bulk request.
func TestExactBatchSizing(t *testing.T) {
	setExactBatchSizingFeatureGate(t, true)

	const (
		maxSize     = 4096
		numRequests = 20
		numRecords  = 10
	)

	server, recorder := newRawBulkServer(t)
	exp := newTestLogsExporter(t, server.URL, func(cfg *Config) {
		batch := cfg.QueueBatchConfig.Get().Batch.Get()
		batch.Sizer = exporterhelper.RequestSizerTypeBytes
		batch.MinSize = maxSize
		batch.MaxSize = maxSize
		batch.FlushTimeout = 50 * time.Millisecond
	})

	for i := range numRequests {
		logs := plog.NewLogs()
		scopeLogs := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty()
		for j := range numRecords {
			record := scopeLogs.LogRecords().AppendEmpty()
			record.SetTimestamp(requestTestTimestamp)
			record.Body().SetStr(fmt.Sprintf("log record %d of request %d", j, i))
		}
		mustSendLogs(t, exp, logs)
	}

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, numRequests*numRecords, recorder.NumItems())
	}, 10*time.Second, 10*time.Millisecond)

	bulks := recorder.Bulks()
	var fullBulks int
	for _, bulk := range bulks {
		assert.LessOrEqual(t, len(bulk.body), maxSize)
		// A bulk request is full when no other document fits into it.
		documentSize := len(bulk.body) / len(bulk.items)
		if len(bulk.body)+documentSize > maxSize {
			fullBulks++
		}
	}
	// All the documents are far smaller than the maximum size, so they must
	// have been merged into bulk requests that are filled up to it.
	assert.Greater(t, len(bulks), 1)
	assert.GreaterOrEqual(t, fullBulks, len(bulks)-1, "all bulk requests but the last one must be full")
}

// TestExactBatchSizingSplitCompletesRequestsWithTheirDocuments asserts that
// a request that waits in a batch is completed with the result of sending its
// own documents, when merging another request into the batch splits it.
func TestExactBatchSizingSplitCompletesRequestsWithTheirDocuments(t *testing.T) {
	setExactBatchSizingFeatureGate(t, true)

	const maxSize = 4096

	// Elasticsearch rejects the bulk request that holds the small document.
	var rejected atomic.Int64
	server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
		for _, doc := range docs {
			if bytes.Contains(doc.Document, []byte("small document")) {
				rejected.Add(1)
				return nil, &httpTestError{status: http.StatusBadRequest, message: "rejected"}
			}
		}
		return itemsAllOK(docs)
	})
	exp := newTestLogsExporter(t, server.URL, func(cfg *Config) {
		cfg.Retry.Enabled = false
		queue := cfg.QueueBatchConfig.Get()
		queue.WaitForResult = true
		batch := queue.Batch.Get()
		batch.Sizer = exporterhelper.RequestSizerTypeBytes
		batch.MinSize = maxSize
		batch.MaxSize = maxSize
		batch.FlushTimeout = 500 * time.Millisecond
	})

	send := func(body string) <-chan error {
		logs := plog.NewLogs()
		record := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		record.SetTimestamp(requestTestTimestamp)
		record.Body().SetStr(body)
		result := make(chan error, 1)
		go func() { result <- exp.ConsumeLogs(t.Context(), logs) }()
		return result
	}

	// The small document is far below the minimum size of a batch, so its
	// request waits in the batch.
	small := send("small document")
	select {
	case err := <-small:
		require.FailNow(t, "the small document must wait in the batch", "result: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	// The large document does not fit into the batch of the small one, so
	// the batch is split into a bulk request for each of them.
	large := send(strings.Repeat("x", maxSize-200))

	require.Error(t, <-small, "the request of the rejected document must fail")
	assert.EqualValues(t, 1, rejected.Load())

	// The result of the large request is not asserted: exporterhelper also
	// completes it with the result of the first bulk request of the split.
	select {
	case err := <-large:
		t.Logf("result of the large request: %v", err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the large document was not sent")
	}
}

// TestExactBatchSizingMappingModeOfMergedRequests asserts that with the
// feature gate enabled, the mapping mode requested by the client metadata is
// honored when requests are merged into a batch, even though the client
// metadata is not carried over to the batch.
func TestExactBatchSizingMappingModeOfMergedRequests(t *testing.T) {
	setExactBatchSizingFeatureGate(t, true)

	server, recorder := newRawBulkServer(t)
	exp := newTestLogsExporter(t, server.URL, func(cfg *Config) {
		// Both requests are needed to fill a batch.
		batch := cfg.QueueBatchConfig.Get().Batch.Get()
		batch.Sizer = exporterhelper.RequestSizerTypeItems
		batch.MinSize = 2
		batch.MaxSize = 2
		batch.FlushTimeout = time.Hour
	})

	for _, mode := range []MappingMode{MappingECS, MappingOTel} {
		logs := newLogsWithAttributes(nil, nil, map[string]any{"mode": mode.String()})
		mustSendLogsWithCtx(mappingModeContext(t.Context(), mode), t, exp, logs)
	}

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, 2, recorder.NumItems())
	}, 10*time.Second, 10*time.Millisecond)

	var modes []string
	for _, bulk := range recorder.Bulks() {
		for _, item := range bulk.items {
			// The resource attribute is encoded differently by the mapping
			// modes.
			if mode := gjson.GetBytes(item.Document, "resource.attributes.mode"); mode.Exists() {
				assert.Equal(t, "otel", mode.Str)
			} else {
				assert.Equal(t, "ecs", gjson.GetBytes(item.Document, "mode").Str, "document: %s", item.Document)
			}
			modes = append(modes, gjson.GetBytes(item.Document, "resource.attributes.mode").Str+gjson.GetBytes(item.Document, "mode").Str)
		}
	}
	assert.ElementsMatch(t, []string{"ecs", "otel"}, modes)
}

// TestRequestMixedMappingModes asserts that the documents of a request are
// sent by the bulk indexer of the mapping mode that they were encoded with.
func TestRequestMixedMappingModes(t *testing.T) {
	server, recorder := newRawBulkServer(t)
	exp := newStartedTestExporter(t, func(cfg *Config) {
		cfg.Endpoints = []string{server.URL}
	})

	// The mapping modes of the scopes alternate, so that the documents of a
	// mapping mode are not contiguous in the request.
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	scopeModes := []MappingMode{MappingNone, MappingOTel, MappingNone, MappingOTel, MappingOTel}
	for i, mode := range scopeModes {
		scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
		scopeLogs.Scope().Attributes().PutStr("elastic.mapping.mode", mode.String())
		for j := range 2 {
			record := scopeLogs.LogRecords().AppendEmpty()
			record.SetTimestamp(requestTestTimestamp)
			record.Attributes().PutStr("mode", mode.String())
			record.Body().SetStr(fmt.Sprintf("log record %d of scope %d", j, i))
		}
	}

	req, err := exp.logsToRequest(t.Context(), logs)
	require.NoError(t, err)
	require.Equal(t, 2*len(scopeModes), req.ItemsCount())

	var runModes []MappingMode
	for mode := range req.(*esrequest.Request).Runs() {
		runModes = append(runModes, MappingMode(mode))
	}
	assert.Equal(t, []MappingMode{MappingNone, MappingOTel, MappingNone, MappingOTel}, runModes)

	require.NoError(t, exp.pushRequest(t.Context(), req))

	// One bulk request is sent for every mapping mode.
	bulks := recorder.Bulks()
	require.Len(t, bulks, 2)
	var size int
	documents := make(map[MappingMode]int)
	for _, bulk := range bulks {
		size += len(bulk.body)

		// Only the bulk indexer of the OTel mapping mode requires data
		// streams and reports the documents in the OTel format.
		otel := gjson.GetBytes(bulk.items[0].Action, "create.require_data_stream").Bool()
		for _, item := range bulk.items {
			assert.Equal(t, otel, gjson.GetBytes(item.Action, "create.require_data_stream").Bool())
			if otel {
				assert.Equal(t, "otel", gjson.GetBytes(item.Document, "attributes.mode").Str, "document: %s", item.Document)
				documents[MappingOTel]++
			} else {
				assert.Equal(t, "none", gjson.GetBytes(item.Document, `Attributes\.mode`).Str, "document: %s", item.Document)
				documents[MappingNone]++
			}
		}
	}
	assert.Equal(t, map[MappingMode]int{MappingNone: 4, MappingOTel: 6}, documents)
	assert.Equal(t, req.BytesSize(), size)
}

// TestRequestDocsReceivedMetric asserts that the documents of a request are
// counted as received by the bulk indexer.
func TestRequestDocsReceivedMetric(t *testing.T) {
	setExactBatchSizingFeatureGate(t, true)

	recorder := newBulkRecorder()
	server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
		recorder.Record(docs)
		return itemsAllOK(docs)
	})

	telemetry := componenttest.NewTelemetry()
	t.Cleanup(func() {
		require.NoError(t, telemetry.Shutdown(context.WithoutCancel(t.Context())))
	})
	cfg := withDefaultConfig(func(cfg *Config) {
		cfg.Endpoints = []string{server.URL}
		cfg.QueueBatchConfig.Get().Batch.Get().FlushTimeout = 10 * time.Millisecond
	})
	exp, err := NewFactory().CreateLogs(t.Context(), metadatatest.NewSettings(telemetry), cfg)
	require.NoError(t, err)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, exp.Shutdown(context.WithoutCancel(t.Context())))
	})

	mustSendLogRecords(t, exp, plog.NewLogRecord(), plog.NewLogRecord(), plog.NewLogRecord())
	recorder.WaitItems(3)

	metadatatest.AssertEqualElasticsearchDocsReceived(t, telemetry, []metricdata.DataPoint[int64]{
		{Value: 3},
	}, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
}

// TestRequestConverterDropsFailedItems asserts that items that cannot be
// encoded are dropped and reported, and that the other items are still sent.
func TestRequestConverterDropsFailedItems(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	telemetry := componenttest.NewTelemetry()
	t.Cleanup(func() {
		require.NoError(t, telemetry.Shutdown(context.WithoutCancel(t.Context())))
	})
	set := metadatatest.NewSettings(telemetry)
	set.Logger = zap.New(core)

	exp, err := newExporter(withDefaultConfig(), set, "")
	require.NoError(t, err)

	t.Run("logs", func(t *testing.T) {
		ld := plog.NewLogs()
		records := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
		records.AppendEmpty().Body().SetStr("not a map")
		records.AppendEmpty().Body().SetEmptyMap().PutStr("message", "a map")

		req, err := exp.logsToRequest(mappingModeContext(t.Context(), MappingBodyMap), ld)
		require.NoError(t, err)
		assert.Equal(t, 1, req.ItemsCount())

		entries := logs.TakeAll()
		require.Len(t, entries, 1)
		assert.Equal(t, zap.WarnLevel, entries[0].Level)
		assert.Equal(t, "dropping log record", entries[0].Message)
	})

	t.Run("traces", func(t *testing.T) {
		td := ptrace.NewTraces()
		spans := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
		spans.AppendEmpty().SetName("span 1")
		spans.AppendEmpty().SetName("span 2")

		// The bodymap mapping mode cannot encode spans, so none is sent. The
		// request is still returned, for the converter to never fail on
		// items that cannot be encoded.
		req, err := exp.tracesToRequest(mappingModeContext(t.Context(), MappingBodyMap), td)
		require.NoError(t, err)
		require.NotNil(t, req)
		assert.Zero(t, req.ItemsCount())
		assert.Zero(t, req.BytesSize())

		entries := logs.TakeAll()
		require.Len(t, entries, 1)
		assert.Equal(t, zap.ErrorLevel, entries[0].Level)
		assert.Equal(t, "Failed to encode some spans or span events. Dropping them.", entries[0].Message)
		fields := entries[0].ContextMap()
		assert.EqualValues(t, 2, fields["dropped"])
		assert.Contains(t, fields["first_error"], "bodymap mode does not support encoding spans")

		metadatatest.AssertEqualElasticsearchDocsDropped(t, telemetry, []metricdata.DataPoint[int64]{
			{Value: 2},
		}, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
	})

	t.Run("invalid mapping mode", func(t *testing.T) {
		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"invalid"}}),
		})

		// exporterhelper marks the errors of converters as permanent, so the
		// converters must not.
		_, err := exp.logsToRequest(ctx, plog.NewLogs())
		require.ErrorContains(t, err, "invalid context mapping mode")
		assert.False(t, consumererror.IsPermanent(err))

		_, err = exp.tracesToRequest(ctx, ptrace.NewTraces())
		require.ErrorContains(t, err, "invalid context mapping mode")
		assert.False(t, consumererror.IsPermanent(err))
	})
}

// TestRequestConverterReportsOversizedDocuments asserts that documents that
// are larger than the maximum size of a batch in bytes are reported when
// they are received, and are still part of the request.
func TestRequestConverterReportsOversizedDocuments(t *testing.T) {
	const maxSize = 1000

	logsWithBodies := func(bodySizes ...int) plog.Logs {
		ld := plog.NewLogs()
		records := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
		for _, size := range bodySizes {
			records.AppendEmpty().Body().SetStr(strings.Repeat("x", size))
		}
		return ld
	}
	tracesWithNames := func(nameSizes ...int) ptrace.Traces {
		td := ptrace.NewTraces()
		spans := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
		for _, size := range nameSizes {
			spans.AppendEmpty().SetName(strings.Repeat("x", size))
		}
		return td
	}

	for _, tc := range []struct {
		name            string
		sizer           exporterhelper.RequestSizerType
		maxSize         int64
		sizes           []int
		expectedReports int
	}{
		{name: "two_oversized", sizer: exporterhelper.RequestSizerTypeBytes, maxSize: maxSize, sizes: []int{10, 2000, 10, 3000}, expectedReports: 2},
		{name: "none_oversized", sizer: exporterhelper.RequestSizerTypeBytes, maxSize: maxSize, sizes: []int{10, 20, 30}},
		{name: "no_limit", sizer: exporterhelper.RequestSizerTypeBytes, maxSize: 0, sizes: []int{10, 2000}},
		{name: "limit_in_items", sizer: exporterhelper.RequestSizerTypeItems, maxSize: maxSize, sizes: []int{10, 2000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			set := exportertest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)
			exp, err := newExporter(withDefaultConfig(func(cfg *Config) {
				batch := cfg.QueueBatchConfig.Get().Batch.Get()
				batch.Sizer = tc.sizer
				batch.MinSize = 0
				batch.MaxSize = tc.maxSize
			}), set, "")
			require.NoError(t, err)

			for signal, convert := range map[string]func() (xexporterhelper.Request, error){
				"logs": func() (xexporterhelper.Request, error) {
					return exp.logsToRequest(t.Context(), logsWithBodies(tc.sizes...))
				},
				"traces": func() (xexporterhelper.Request, error) {
					return exp.tracesToRequest(t.Context(), tracesWithNames(tc.sizes...))
				},
			} {
				req, err := convert()
				require.NoError(t, err, signal)
				assert.Equal(t, len(tc.sizes), req.ItemsCount(), signal)

				entries := logs.TakeAll()
				if tc.expectedReports == 0 {
					assert.Empty(t, entries, signal)
					continue
				}
				require.Len(t, entries, 1, signal)
				assert.Equal(t, zap.WarnLevel, entries[0].Level, signal)
				assert.Equal(t, "Documents are larger than `sending_queue::batch::max_size`. "+
					"Each of them is sent in a bulk request of its own.", entries[0].Message, signal)
				fields := entries[0].ContextMap()
				assert.EqualValues(t, tc.expectedReports, fields["documents"], signal)
				assert.EqualValues(t, maxSize, fields["max_size_bytes"], signal)

				// The largest document is the largest request that the
				// batcher makes out of this one.
				parts, err := req.MergeSplit(t.Context(), maxSize, exporterhelper.RequestSizerTypeBytes, nil)
				require.NoError(t, err, signal)
				var largest int
				for _, part := range parts {
					largest = max(largest, part.BytesSize())
				}
				assert.Greater(t, largest, maxSize, signal)
				assert.EqualValues(t, largest, fields["largest_document_bytes"], signal)
			}
		})
	}
}

func TestRequestSizeEstimator(t *testing.T) {
	var sizes requestSizeEstimator
	assert.Zero(t, sizes.estimate(1000), "no request was observed yet")

	// Requests that say nothing about the size of an item are ignored.
	sizes.observe(0, 0)
	sizes.observe(0, 100)
	sizes.observe(10, 0)
	assert.Zero(t, sizes.estimate(1000))

	// 500 bytes per item, with room for somewhat larger ones.
	sizes.observe(100, 50_000)
	assert.Equal(t, 500_000+500_000/8, sizes.estimate(1000))
	assert.Zero(t, sizes.estimate(0))
	assert.Zero(t, sizes.estimate(-1))

	// Only the last request counts, rounded up to whole bytes per item.
	sizes.observe(3, 10)
	assert.Equal(t, 4000+4000/8, sizes.estimate(1000))

	// A request with few large items must not make the next request, with
	// many items, allocate without limit.
	sizes.observe(1, 100<<20)
	assert.Equal(t, maxRequestSizeEstimate, sizes.estimate(1))
	assert.Equal(t, maxRequestSizeEstimate, sizes.estimate(math.MaxInt))
	sizes.observe(1, 1)
	assert.Equal(t, maxRequestSizeEstimate, sizes.estimate(math.MaxInt))
}

// TestRequestConverterSizesBuffer asserts that the converters use the size
// of the previous request to allocate the buffer of a request, instead of
// growing it while the documents are encoded.
func TestRequestConverterSizesBuffer(t *testing.T) {
	logs := plog.NewLogs()
	records := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
	for range 2000 {
		records.AppendEmpty().Body().SetStr(strings.Repeat("x", 500))
	}

	var size int
	// allocated returns the number of bytes that converting the logs
	// allocates.
	allocated := func(exp *elasticsearchExporter) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		req, err := exp.logsToRequest(t.Context(), logs)
		runtime.ReadMemStats(&after)
		require.NoError(t, err)
		size = req.BytesSize()
		return after.TotalAlloc - before.TotalAlloc
	}
	newTestExporter := func() *elasticsearchExporter {
		exp, err := newExporter(withDefaultConfig(), exportertest.NewNopSettings(metadata.Type), "")
		require.NoError(t, err)
		return exp
	}

	const runs = 10
	var first, later uint64
	for range runs {
		exp := newTestExporter()
		first += allocated(exp)
		later += allocated(exp)
	}
	require.Greater(t, size, 2000*500)

	// A buffer that grows is allocated again every time that it fills up,
	// which adds up to more than the size of the request.
	assert.Less(t, later/runs+uint64(size)/2, first/runs,
		"the request after the first one must allocate less: its buffer must not grow")
}

func TestConverterError(t *testing.T) {
	cause := errors.New("cause")
	wrapped := fmt.Errorf("wrapped: %w", consumererror.NewPermanent(cause))

	assert.Equal(t, cause, converterError(cause))
	assert.Equal(t, cause, converterError(consumererror.NewPermanent(cause)))
	// Only an error that is itself permanent is unwrapped.
	assert.Equal(t, wrapped, converterError(wrapped))
}

type unexpectedRequest struct {
	xexporterhelper.Request
}

func TestPushRequestErrors(t *testing.T) {
	newRequest := func(t *testing.T, exp *elasticsearchExporter, records int) xexporterhelper.Request {
		ld := plog.NewLogs()
		scopeLogs := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty()
		for range records {
			scopeLogs.LogRecords().AppendEmpty()
		}
		req, err := exp.logsToRequest(t.Context(), ld)
		require.NoError(t, err)
		require.Equal(t, records, req.ItemsCount())
		return req
	}

	t.Run("unexpected request type", func(t *testing.T) {
		exp, err := newExporter(withDefaultConfig(), exportertest.NewNopSettings(metadata.Type), "")
		require.NoError(t, err)

		err = exp.pushRequest(t.Context(), unexpectedRequest{})
		require.ErrorContains(t, err, "unexpected request type elasticsearchexporter.unexpectedRequest, expected *esrequest.Request")
		assert.True(t, consumererror.IsPermanent(err))
	})

	t.Run("exporter not started", func(t *testing.T) {
		exp, err := newExporter(withDefaultConfig(), exportertest.NewNopSettings(metadata.Type), "")
		require.NoError(t, err)

		err = exp.pushRequest(t.Context(), newRequest(t, exp, 1))
		require.ErrorContains(t, err, `no bulk indexer for mapping mode "otel"`)
		assert.True(t, consumererror.IsPermanent(err))

		// There is nothing to send for a request without documents.
		require.NoError(t, exp.pushRequest(t.Context(), newRequest(t, exp, 0)))
	})

	t.Run("bulk request fails", func(t *testing.T) {
		server := newESTestServerBulkHandlerFunc(t, currentESVersion, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "nope", http.StatusServiceUnavailable)
		})
		exp := newStartedTestExporter(t, func(cfg *Config) {
			cfg.Endpoints = []string{server.URL}
			cfg.Retry.Enabled = false
		})

		err := exp.pushRequest(t.Context(), newRequest(t, exp, 1))
		require.ErrorContains(t, err, "503")
		assert.False(t, consumererror.IsPermanent(err))
	})

	t.Run("context canceled", func(t *testing.T) {
		server, _ := newRawBulkServer(t)
		exp := newStartedTestExporter(t, func(cfg *Config) {
			cfg.Endpoints = []string{server.URL}
		})

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, exp.pushRequest(ctx, newRequest(t, exp, 1)), context.Canceled)
	})
}

// TestExactBatchSizingPersistentQueue asserts that the feature gate rejects
// a persistent sending queue for the signals that it changes, and leaves the
// other signals alone.
func TestExactBatchSizingPersistentQueue(t *testing.T) {
	setExactBatchSizingFeatureGate(t, true)

	factory := NewFactory()
	set := exportertest.NewNopSettings(metadata.Type)
	cfg, host, recorder := newPQDeliveryTest(t)

	_, err := factory.CreateLogs(t.Context(), set, cfg)
	require.ErrorIs(t, err, errPersistentQueueNotSupported)
	require.EqualError(t, err, `the "exporter.elasticsearch.ExactBatchSizing" feature gate does not support `+
		"a persistent sending queue yet: unset `sending_queue::storage` or disable the feature gate")

	_, err = factory.CreateTraces(t.Context(), set, cfg)
	require.ErrorIs(t, err, errPersistentQueueNotSupported)

	metrics, err := factory.CreateMetrics(t.Context(), set, cfg)
	require.NoError(t, err)
	require.NoError(t, metrics.Start(t.Context(), host))
	t.Cleanup(func() {
		require.NoError(t, metrics.Shutdown(context.WithoutCancel(t.Context())))
	})
	require.NoError(t, metrics.ConsumeMetrics(t.Context(),
		groupingGauges("", time.Unix(1719000000, 0).UTC(), []string{"m.a", "m.b"}, []float64{1, 2})))
	recorder.WaitItems(1)

	profiles, err := factory.(xexporter.Factory).CreateProfiles(t.Context(), set, cfg)
	require.NoError(t, err)
	require.NoError(t, profiles.Start(t.Context(), host))
	require.NoError(t, profiles.Shutdown(context.WithoutCancel(t.Context())))
}

// TestExactBatchSizingLifecycle asserts that the exporters of all the signals
// can be created, started, used and shut down with the feature gate enabled.
func TestExactBatchSizingLifecycle(t *testing.T) {
	setExactBatchSizingFeatureGate(t, true)

	recorder := newBulkRecorder()
	server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
		recorder.Record(docs)
		return itemsAllOK(docs)
	})

	logs := newTestLogsExporter(t, server.URL)
	mustSendLogRecords(t, logs, plog.NewLogRecord())
	recorder.WaitItems(1)

	traces := newTestTracesExporter(t, server.URL)
	mustSendSpans(t, traces, ptrace.NewSpan())
	recorder.WaitItems(2)

	metrics := newTestMetricsExporter(t, server.URL)
	dataPoint := pmetric.NewNumberDataPoint()
	dataPoint.SetIntValue(1)
	mustSendMetricSumDataPointsWithCtx(t.Context(), t, metrics, dataPoint)
	recorder.WaitItems(3)

	// Sending profiles needs a lot of setup, and is not affected by the
	// feature gate.
	newTestProfilesExporter(t, server.URL)
}
