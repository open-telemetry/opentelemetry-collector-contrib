// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opensearchexporter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"github.com/opensearch-project/opensearch-go/v4/opensearchutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/opensearchexporter/internal/metadata"
)

func bulkTestConfig(endpoint string, retry bool) *Config {
	cfg := withDefaultConfig()
	cfg.ClientConfig.Endpoint = endpoint
	cfg.QueueConfig = configoptional.None[exporterhelper.QueueBatchConfig]()
	cfg.BackOffConfig.Enabled = retry
	cfg.BackOffConfig.InitialInterval = time.Millisecond
	cfg.BackOffConfig.MaxElapsedTime = 5 * time.Second
	return cfg
}

func consumeMetricPair(t *testing.T, cfg *Config, padding string) error {
	t.Helper()
	ctx := t.Context()
	exp, err := NewFactory().CreateMetrics(ctx, exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	require.NoError(t, exp.Start(ctx, componenttest.NewNopHost()))
	md := pmetric.NewMetrics()
	metric := md.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("gauge")
	points := metric.SetEmptyGauge().DataPoints()
	first := points.AppendEmpty()
	first.SetIntValue(1)
	first.Attributes().PutStr("id", "first")
	first.Attributes().PutStr("padding", padding)
	second := points.AppendEmpty()
	second.SetIntValue(2)
	second.Attributes().PutStr("id", "second")
	err = exp.ConsumeMetrics(ctx, md)
	require.NoError(t, exp.Shutdown(ctx))
	return err
}

func consumeBulkPair(t *testing.T, cfg *Config, signal string) error {
	t.Helper()
	ctx := t.Context()
	set := exportertest.NewNopSettings(metadata.Type)
	switch signal {
	case "logs":
		exp, err := NewFactory().CreateLogs(ctx, set, cfg)
		require.NoError(t, err)
		require.NoError(t, exp.Start(ctx, componenttest.NewNopHost()))
		logs := plog.NewLogs()
		records := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
		records.AppendEmpty().Body().SetStr("first")
		records.AppendEmpty().Body().SetStr("second")
		err = exp.ConsumeLogs(ctx, logs)
		require.NoError(t, exp.Shutdown(ctx))
		return err
	case "metrics":
		return consumeMetricPair(t, cfg, "")
	default:
		cfg.MappingsSettings.Mode = strings.TrimPrefix(signal, "traces-")
		exp, err := NewFactory().CreateTraces(ctx, set, cfg)
		require.NoError(t, err)
		require.NoError(t, exp.Start(ctx, componenttest.NewNopHost()))
		traces := ptrace.NewTraces()
		spans := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
		spans.AppendEmpty().SetName("first")
		spans.AppendEmpty().SetName("second")
		err = exp.ConsumeTraces(ctx, traces)
		require.NoError(t, exp.Shutdown(ctx))
		return err
	}
}

func truncateBulkResponse(w http.ResponseWriter, status int, chunked bool) {
	if !chunked {
		w.Header().Set("Content-Length", "999")
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"errors":false,"items":[`)
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

// Serve the fault once, then acknowledge both documents on a retry.
func sendBulkPair(t *testing.T, signal string, retry bool, firstResponse func(http.ResponseWriter)) (int32, error) {
	t.Helper()
	success, err := os.ReadFile("testdata/opensearch-response-no-error.json")
	require.NoError(t, err)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		assert.NoError(t, readErr)
		// Each attempt must contain both action/source pairs.
		lines := bytes.Split(body, []byte("\n"))
		if assert.Len(t, lines, 5) {
			assert.Contains(t, string(lines[1]), `"first"`)
			assert.Contains(t, string(lines[3]), `"second"`)
		}
		if attempts.Add(1) == 1 {
			firstResponse(w)
			return
		}
		_, writeErr := w.Write(success)
		assert.NoError(t, writeErr)
	}))
	defer server.Close()
	err = consumeBulkPair(t, bulkTestConfig(server.URL, retry), signal)
	return attempts.Load(), err
}

func TestOpenSearchRetryBulkTransportFailure(t *testing.T) {
	for _, signal := range []string{"logs", "traces-ss4o", "traces-otel-v1", "metrics"} {
		for _, failure := range []string{"before headers", "content length", "chunked"} {
			for _, retry := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/retry=%t", signal, failure, retry), func(t *testing.T) {
					attempts, err := sendBulkPair(t, signal, retry, func(w http.ResponseWriter) {
						if failure == "before headers" {
							panic(http.ErrAbortHandler)
						}
						truncateBulkResponse(w, http.StatusOK, failure == "chunked")
					})
					if retry {
						assert.NoError(t, err)
						assert.Equal(t, int32(2), attempts)
						return
					}
					assert.Equal(t, int32(1), attempts)
					assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
					if failure != "before headers" {
						assert.ErrorIs(t, err, opensearch.ErrReadBody)
						assert.ErrorContains(t, err, "200")
					}
					assert.False(t, consumererror.IsPermanent(err))
					assert.NotErrorAs(t, err, &consumererror.Logs{})
					assert.NotErrorAs(t, err, &consumererror.Traces{})
					assert.NotErrorAs(t, err, &consumererror.Metrics{})
				})
			}
		}
	}
}

func TestBulkPermanentResponse(t *testing.T) {
	for _, signal := range []string{"logs", "traces-ss4o", "traces-otel-v1", "metrics"} {
		for _, tc := range []struct {
			name      string
			status    int
			truncated bool
		}{
			{"truncated content length", http.StatusBadRequest, true},
			{"truncated chunked", http.StatusBadRequest, true},
			{"invalid request", http.StatusBadRequest, false},
			{"unauthorized", http.StatusUnauthorized, false},
			{"forbidden", http.StatusForbidden, false},
			{"malformed JSON", http.StatusOK, false},
		} {
			t.Run(signal+"/"+tc.name, func(t *testing.T) {
				attempts, err := sendBulkPair(t, signal, true, func(w http.ResponseWriter) {
					if tc.truncated {
						truncateBulkResponse(w, tc.status, tc.name == "truncated chunked")
					}
					w.WriteHeader(tc.status)
					if tc.status == http.StatusOK {
						_, _ = io.WriteString(w, `{"errors":false,"items":[`)
					} else {
						_, _ = fmt.Fprintf(w, `{"error":"rejected","status":%d}`, tc.status)
					}
				})
				assert.True(t, consumererror.IsPermanent(err))
				assert.Equal(t, int32(1), attempts)
				switch {
				case tc.truncated:
					assert.ErrorIs(t, err, opensearch.ErrReadBody)
					assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
					assert.ErrorContains(t, err, "400")
				case tc.status == http.StatusOK:
					assert.ErrorIs(t, err, opensearch.ErrJSONUnmarshalBody)
					assert.NotErrorIs(t, err, opensearch.ErrReadBody)
				default:
					var rejection *opensearch.StringError
					require.ErrorAs(t, err, &rejection)
					assert.Equal(t, tc.status, rejection.Status)
				}
			})
		}
	}
}

func TestBulkMetricMixedFlushes(t *testing.T) {
	// Force the first point over opensearchutil's default 5 MB flush threshold.
	padding := strings.Repeat("x", 5_000_000)
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusBadRequest} {
		for _, drop := range []int32{1, 2} {
			t.Run(fmt.Sprintf("item=%d/drop=%d", status, drop), func(t *testing.T) {
				var attempts atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					n := attempts.Add(1)
					// The first and second point must both return, in order.
					assert.Equal(t, 2, bytes.Count(body, []byte("\n")))
					assert.Equal(t, n%2 == 1, bytes.Contains(body, []byte(`"first"`)), "POST %d", n)
					assert.Equal(t, n%2 == 0, bytes.Contains(body, []byte(`"second"`)), "POST %d", n)
					switch {
					case n == drop:
						panic(http.ErrAbortHandler)
					case n <= 2:
						_, _ = fmt.Fprintf(w, `{"errors":true,"items":[{"create":{"status":%d,"error":{"type":"rejected"}}}]}`, status)
					default:
						_, _ = io.WriteString(w, `{"errors":false,"items":[{"create":{"status":201}}]}`)
					}
				}))
				defer server.Close()

				err := consumeMetricPair(t, bulkTestConfig(server.URL, true), padding)
				assert.NoError(t, err)
				assert.Equal(t, int32(4), attempts.Load())
			})
		}
	}
}

func TestBulkTransportErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cause     error
		permanent bool
	}{
		{"dial", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, false},
		{"dns", &net.DNSError{Name: "opensearch", Err: "no such host"}, false},
		{"deadline", context.DeadlineExceeded, false},
		{"canceled", context.Canceled, false},
		{"closed", net.ErrClosed, false},
		{"eof", io.EOF, false},
		{"truncated response", io.ErrUnexpectedEOF, false},
		{"encoding", errors.New("json: unsupported value"), true},
		{"rejected request", &opensearch.StringError{Status: http.StatusBadRequest, Err: "invalid request"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := fmt.Errorf("flush: %w", tc.cause)
			// A failed flush is reported for each item and again for the indexer.
			logs := &logBulkIndexer{}
			logs.processItemFailure(opensearchapi.BulkRespItem{}, err, plog.NewLogs())
			logs.onIndexerError(t.Context(), err)
			got := logs.joinedError()
			assert.ErrorIs(t, got, tc.cause)
			assert.Equal(t, tc.permanent, consumererror.IsPermanent(got))
			assert.NotErrorAs(t, got, &consumererror.Logs{})

			traces := &traceBulkIndexer{}
			traces.processItemFailure(opensearchapi.BulkRespItem{}, err, ptrace.NewTraces())
			traces.onIndexerError(t.Context(), err)
			got = traces.joinedError()
			assert.ErrorIs(t, got, tc.cause)
			assert.Equal(t, tc.permanent, consumererror.IsPermanent(got))
			assert.NotErrorAs(t, got, &consumererror.Traces{})

			metrics := &metricBulkIndexer{}
			metrics.processItemFailure(opensearchapi.BulkRespItem{}, err, pmetric.NewMetrics())
			metrics.onIndexerError(t.Context(), err)
			got = metrics.joinedError()
			assert.ErrorIs(t, got, tc.cause)
			assert.Equal(t, tc.permanent, consumererror.IsPermanent(got))
			assert.NotErrorAs(t, got, &consumererror.Metrics{})
		})
	}
}

type interruptedBulkIndexer struct {
	opensearchutil.BulkIndexer
}

func (interruptedBulkIndexer) Add(ctx context.Context, _ opensearchutil.BulkIndexerItem) error {
	return ctx.Err()
}

func (interruptedBulkIndexer) Close(ctx context.Context) error {
	return ctx.Err()
}

func TestBulkAddFailure(t *testing.T) {
	// Add can fail while the worker is flushing an earlier part of the batch.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	resource, scope := pcommon.NewResource(), pcommon.NewInstrumentationScope()
	logs := newLogBulkIndexer("create", &encodeModel{sso: true}, "")
	logs.bulkIndexer = interruptedBulkIndexer{}
	traces := newTraceBulkIndexer("create", &encodeModel{}, "")
	traces.bulkIndexer = interruptedBulkIndexer{}
	metrics := newMetricBulkIndexer("create", &encodeModel{sso: true}, "")
	metrics.bulkIndexer = interruptedBulkIndexer{}
	metric := pmetric.NewMetric()
	point := metric.SetEmptyGauge().DataPoints().AppendEmpty()
	point.SetIntValue(1)
	for range 2 {
		logs.processItem(ctx, "index", resource, "", scope, "", plog.NewLogRecord())
		traces.processItem(ctx, "index", resource, "", scope, "", ptrace.NewSpan())
		metrics.processItem(ctx, "index", resource, "", scope, "", metric, point)
	}
	assert.ErrorIs(t, logs.joinedError(), context.Canceled)
	assert.NotErrorAs(t, logs.joinedError(), &consumererror.Logs{})
	assert.ErrorIs(t, traces.joinedError(), context.Canceled)
	assert.NotErrorAs(t, traces.joinedError(), &consumererror.Traces{})
	assert.ErrorIs(t, metrics.joinedError(), context.Canceled)
	assert.NotErrorAs(t, metrics.joinedError(), &consumererror.Metrics{})
}

func TestBulkMetricCloseFailure(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()
	metrics := &metricBulkIndexer{}
	metrics.bulkIndexer = interruptedBulkIndexer{}
	metrics.processItemFailure(opensearchapi.BulkRespItem{Status: http.StatusTooManyRequests}, nil, pmetric.NewMetrics())
	metrics.close(ctx)
	err := metrics.joinedError()
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotErrorAs(t, err, &consumererror.Metrics{})
	assert.False(t, consumererror.IsPermanent(err))
}

func TestBulkConcurrentErrors(t *testing.T) {
	for _, workers := range []int{1, 4} {
		for _, drop := range []bool{false, true} {
			t.Run(fmt.Sprintf("workers=%d/drop=%t", workers, drop), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					if drop {
						panic(http.ErrAbortHandler)
					}
					_, _ = io.WriteString(w, `{"errors":true,"items":[{"create":{"status":429,"error":{"type":"rejected"}}}]}`)
				}))
				defer server.Close()
				client, err := newOpenSearchClient(server.URL, server.Client(), zap.NewNop())
				require.NoError(t, err)
				newIndexer := func(onError func(context.Context, error)) opensearchutil.BulkIndexer {
					indexer, err := opensearchutil.NewBulkIndexer(opensearchutil.BulkIndexerConfig{
						Client:     client,
						NumWorkers: workers,
						FlushBytes: 1,
						OnError:    onError,
					})
					require.NoError(t, err)
					return indexer
				}
				model := &encodeModel{sso: true}
				logs := newLogBulkIndexer("create", model, "")
				traces := newTraceBulkIndexer("create", model, "")
				metrics := newMetricBulkIndexer("create", model, "")
				logs.bulkIndexer = newIndexer(logs.onIndexerError)
				traces.bulkIndexer = newIndexer(traces.onIndexerError)
				metrics.bulkIndexer = newIndexer(metrics.onIndexerError)

				// Every valid document triggers a flush on a worker. The next
				// fails to encode on the submitting goroutine.
				const pairs = 16
				ctx := t.Context()
				resource, scope := pcommon.NewResource(), pcommon.NewInstrumentationScope()
				for i := range 2 * pairs {
					log := plog.NewLogRecord()
					span := ptrace.NewSpan()
					metric := pmetric.NewMetric()
					point := metric.SetEmptyGauge().DataPoints().AppendEmpty()
					point.SetIntValue(1)
					if i%2 == 1 {
						log.Attributes().PutDouble("invalid", math.NaN())
						span.Attributes().PutDouble("invalid", math.NaN())
						point.Attributes().PutDouble("invalid", math.NaN())
					}
					logs.processItem(ctx, "index", resource, "", scope, "", log)
					traces.processItem(ctx, "index", resource, "", scope, "", span)
					metrics.processItem(ctx, "index", resource, "", scope, "", metric, point)
					if i%2 == 1 {
						// Take snapshots while other callbacks can still be running.
						assert.Error(t, logs.joinedError())
						assert.Error(t, traces.joinedError())
						assert.Error(t, metrics.joinedError())
					}
				}
				logs.close(ctx)
				traces.close(ctx)
				metrics.close(ctx)
				// Close has waited for every worker. A dropped connection generates
				// both the per-item callback and the indexer's OnError callback.
				for _, result := range []struct {
					name  string
					err   error
					count int
				}{
					{"logs", logs.joinedError(), len(logs.errs)},
					{"traces", traces.joinedError(), len(traces.errs)},
					{"metrics", metrics.joinedError(), len(metrics.errs)},
				} {
					if drop {
						assert.Equal(t, 3*pairs, result.count, result.name)
						assert.ErrorIs(t, result.err, io.ErrUnexpectedEOF, result.name)
						assert.False(t, consumererror.IsPermanent(result.err), result.name)
						continue
					}
					var joined interface{ Unwrap() []error }
					require.ErrorAs(t, result.err, &joined, result.name)
					require.Len(t, joined.Unwrap(), 2*pairs, result.name)
					var encoding int
					for _, cause := range joined.Unwrap() {
						if consumererror.IsPermanent(cause) {
							var invalid *json.UnsupportedValueError
							require.ErrorAs(t, cause, &invalid, result.name)
							encoding++
						}
					}
					assert.Equal(t, pairs, encoding, result.name)
				}
			})
		}
	}
}
