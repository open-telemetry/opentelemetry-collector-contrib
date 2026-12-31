// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/elastic/go-docappender/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configauth"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/exporter/xexporter"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/datapoints"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/elasticsearch"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/metadatatest"
)

func TestExporterLogs(t *testing.T) {
	t.Run("publish with success", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL)
		mustSendLogRecords(t, exporter, plog.NewLogRecord())
		mustSendLogRecords(t, exporter, plog.NewLogRecord())

		rec.WaitItems(2)
	})

	t.Run("publish with ecs encoding", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)

			expected := `{"@timestamp":"1970-01-01T00:00:00.000000000Z","application":"myapp","attrKey1":"abc","attrKey2":"def","data_stream":{"dataset":"generic","namespace":"default","type":"logs"},"error":{"stacktrace":"no no no no"},"message":"hello world","service":{"name":"myservice"}}`
			actual := string(docs[0].Document)
			assert.JSONEq(t, expected, actual)

			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL)
		logs := newLogsWithAttributes(
			// record attrs
			map[string]any{
				"application":          "myapp",
				"service.name":         "myservice",
				"exception.stacktrace": "no no no no",
			},
			nil,
			// resource attrs
			map[string]any{
				"attrKey1": "abc",
				"attrKey2": "def",
			},
		)
		logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetStr("hello world")
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendLogsWithCtx(ctx, t, exporter, logs)
		rec.WaitItems(1)
	})

	t.Run("publish with bodymap encoding", func(t *testing.T) {
		tableTests := []struct {
			name     string
			body     func() pcommon.Value
			expected string
		}{
			{
				name: "flat",
				body: func() pcommon.Value {
					body := pcommon.NewValueMap()
					m := body.Map()
					m.PutStr("@timestamp", "2024-03-12T20:00:41.123456789Z")
					m.PutInt("id", 1)
					m.PutStr("key", "value")
					return body
				},
				expected: `{"@timestamp":"2024-03-12T20:00:41.123456789Z","id":1,"key":"value"}`,
			},
			{
				name: "dotted key",
				body: func() pcommon.Value {
					body := pcommon.NewValueMap()
					m := body.Map()
					m.PutInt("a", 1)
					m.PutInt("a.b", 2)
					m.PutInt("a.b.c", 3)
					return body
				},
				expected: `{"a":1,"a.b":2,"a.b.c":3}`,
			},
			{
				name: "slice",
				body: func() pcommon.Value {
					body := pcommon.NewValueMap()
					m := body.Map()
					s := m.PutEmptySlice("a")
					for i := range 2 {
						s.AppendEmpty().SetInt(int64(i))
					}
					return body
				},
				expected: `{"a":[0,1]}`,
			},
			{
				name: "inner map",
				body: func() pcommon.Value {
					body := pcommon.NewValueMap()
					m := body.Map()
					m1 := m.PutEmptyMap("a")
					m1.PutInt("b", 1)
					m1.PutInt("c", 2)
					return body
				},
				expected: `{"a":{"b":1,"c":2}}`,
			},
			{
				name: "nested map",
				body: func() pcommon.Value {
					body := pcommon.NewValueMap()
					m := body.Map()
					m1 := m.PutEmptyMap("a")
					m2 := m1.PutEmptyMap("b")
					m2.PutInt("c", 1)
					m2.PutInt("d", 2)
					return body
				},
				expected: `{"a":{"b":{"c":1,"d":2}}}`,
			},
		}

		for _, tt := range tableTests {
			t.Run(tt.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					assert.JSONEq(t, tt.expected, string(docs[0].Document))
					return itemsAllOK(docs)
				})

				exporter := newTestLogsExporter(t, server.URL)
				logs := plog.NewLogs()
				resourceLogs := logs.ResourceLogs().AppendEmpty()
				scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
				logRecords := scopeLogs.LogRecords()
				logRecord := logRecords.AppendEmpty()
				tt.body().CopyTo(logRecord.Body())

				ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"bodymap"}})})
				mustSendLogsWithCtx(ctx, t, exporter, logs)
				rec.WaitItems(1)
			})
		}
	})

	t.Run("drops log records for bodymap mode if body is not a map", func(t *testing.T) {
		logs := plog.NewLogs()
		resourceLogs := logs.ResourceLogs().AppendEmpty()
		scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
		logRecords := scopeLogs.LogRecords()

		// Invalid body type should be dropped.
		logRecords.AppendEmpty().Body().SetEmptySlice()

		// We should still process the valid records in the batch.
		bodyMap := logRecords.AppendEmpty().Body().SetEmptyMap()
		bodyMap.PutInt("a", 42)

		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			defer rec.Record(docs)
			assert.Len(t, docs, 1)
			assert.JSONEq(t, `{"a":42}`, string(docs[0].Document))
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL)
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"bodymap"}})})
		err := exporter.ConsumeLogs(ctx, logs)
		assert.NoError(t, err)
		rec.WaitItems(1)
	})

	t.Run("publish with dedot", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			assert.JSONEq(t,
				`{"attr":{"key":"value"},"@timestamp":"1970-01-01T00:00:00.000000000Z"}`,
				string(docs[0].Document),
			)
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.LogsIndex = "index"
			// deduplication is always performed except in otel mapping mode -
			// there is no other configuration that controls it
		})
		logs := newLogsWithAttributes(
			map[string]any{"attr.key": "value"},
			nil,
			nil,
		)
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendLogsWithCtx(ctx, t, exporter, logs)
		rec.WaitItems(1)
	})

	t.Run("publish with dedup", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			assert.JSONEq(t, `{"@timestamp":"1970-01-01T00:00:00.000000000Z","Scope.name":"","Scope.value":"value","Scope.version":"","SeverityNumber":0,"TraceFlags":0}`, string(docs[0].Document))
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.LogsIndex = "index"
			// deduplication is always performed - there is no configuration that controls it
		})
		logs := newLogsWithAttributes(
			// Scope collides with the top-level "Scope" field,
			// so will be removed during deduplication.
			map[string]any{"Scope": "value"},
			nil,
			nil,
		)
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"raw"}})})
		mustSendLogsWithCtx(ctx, t, exporter, logs)
		rec.WaitItems(1)
	})

	t.Run("publish with headers", func(t *testing.T) {
		done := make(chan struct{}, 1)
		server := newESTestServerBulkHandlerFunc(t, "", func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t,
				fmt.Sprintf("OpenTelemetry Collector/latest (%s/%s)", runtime.GOOS, runtime.GOARCH),
				r.UserAgent(),
			)
			assert.Equal(t, "bah", r.Header.Get("Foo"))

			w.WriteHeader(http.StatusTeapot)
			select {
			case done <- struct{}{}:
			default:
			}
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.ClientConfig.Headers = configopaque.MapList{
				{Name: "foo", Value: "bah"},
			}
		})
		mustSendLogRecords(t, exporter, plog.NewLogRecord())
		<-done
	})

	t.Run("publish with configured user-agent header", func(t *testing.T) {
		done := make(chan struct{}, 1)
		server := newESTestServerBulkHandlerFunc(t, "", func(w http.ResponseWriter, r *http.Request) {
			// User the configured User-Agent header, rather than
			// the default one derived from BuildInfo.
			assert.Equal(t, "overridden", r.UserAgent())

			w.WriteHeader(http.StatusTeapot)
			select {
			case done <- struct{}{}:
			default:
			}
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.ClientConfig.Headers = configopaque.MapList{
				{Name: "User-Agent", Value: "overridden"},
			}
		})
		mustSendLogRecords(t, exporter, plog.NewLogRecord())
		<-done
	})

	t.Run("publish with ecs mapping mode sets require_data_stream", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL)
		logs := plog.NewLogs()
		logRecord := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		logRecord.Body().SetStr("hello world")
		ctx := client.NewContext(
			t.Context(),
			client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})},
		)
		mustSendLogsWithCtx(ctx, t, exporter, logs)

		docs := rec.WaitItems(1)
		assert.JSONEq(t, `{"create":{"_index":"logs-generic-default","require_data_stream":true}}`, string(docs[0].Action))
	})

	t.Run("publish with elasticsearch.index", func(t *testing.T) {
		rec := newBulkRecorder()
		index := "someindex"

		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL)
		logs := newLogsWithAttributes(
			map[string]any{
				"elasticsearch.index": index,
			},
			map[string]any{
				"elasticsearch.index": "ignored",
			},
			map[string]any{
				"elasticsearch.index": "ignored",
			},
		)
		logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetStr("hello world")
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		mustSendLogsWithCtx(ctx, t, exporter, logs)

		docs := rec.WaitItems(1)
		doc := docs[0]
		assert.Equal(t, index, actionJSONToIndex(t, doc.Action))
		assert.JSONEq(t, `{}`, gjson.GetBytes(doc.Document, `attributes`).Raw)
	})

	t.Run("publish with dynamic index, data_stream", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)

			expected := "logs-record.dataset.____________-resource.namespace.-____________"
			assert.Equal(t, expected, actionJSONToIndex(t, docs[0].Action))

			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL)
		logs := newLogsWithAttributes(
			map[string]any{
				elasticsearch.DataStreamDataset: "record.dataset.\\/*?\"<>| ,#:",
			},
			nil,
			map[string]any{
				elasticsearch.DataStreamDataset:   "resource.dataset",
				elasticsearch.DataStreamNamespace: "resource.namespace.-\\/*?\"<>| ,#:",
			},
		)
		logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetStr("hello world")
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"none"}})})
		mustSendLogsWithCtx(ctx, t, exporter, logs)

		rec.WaitItems(1)
	})

	t.Run("publish with logstash index format enabled", func(t *testing.T) {
		index := "someindex"
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)

			assert.Contains(t, actionJSONToIndex(t, docs[0].Action), index)

			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.LogstashFormat.Enabled = true
		})
		mustSendLogs(t, exporter, newLogsWithAttributes(
			map[string]any{
				"elasticsearch.index": index,
			},
			nil,
			nil,
		))
		rec.WaitItems(1)
	})

	t.Run("publish otel mapping mode", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			body         pcommon.Value
			isEvent      bool
			wantDocument []byte
		}{
			{
				name: "basic",
				body: func() pcommon.Value {
					return pcommon.NewValueStr("foo")
				}(),
				wantDocument: []byte(`{"@timestamp":"0.0","attributes":{"attr.foo":"attr.foo.value"},"data_stream":{"dataset":"attr.dataset.otel","namespace":"resource.attribute.namespace","type":"logs"},"observed_timestamp":"0.0","resource":{"attributes":{"resource.attr.foo":"resource.attr.foo.value"}},"scope":{},"body":{"text":"foo"}}`),
			},
			{
				name: "map body",
				body: func() pcommon.Value {
					vm := pcommon.NewValueMap()
					m := vm.SetEmptyMap()
					m.PutBool("true", true)
					m.PutBool("false", false)
					m.PutEmptyMap("inner").PutStr("foo", "bar")
					return vm
				}(),
				wantDocument: []byte(`{"@timestamp":"0.0","attributes":{"attr.foo":"attr.foo.value"},"data_stream":{"dataset":"attr.dataset.otel","namespace":"resource.attribute.namespace","type":"logs"},"observed_timestamp":"0.0","resource":{"attributes":{"resource.attr.foo":"resource.attr.foo.value"}},"scope":{},"body":{"structured":{"true":true,"false":false,"inner":{"foo":"bar"}}}}`),
			},
			{
				name: "map body event",
				body: func() pcommon.Value {
					vm := pcommon.NewValueMap()
					m := vm.SetEmptyMap()
					m.PutBool("true", true)
					m.PutBool("false", false)
					m.PutEmptyMap("inner").PutStr("foo", "bar")
					return vm
				}(),
				isEvent:      true,
				wantDocument: []byte(`{"@timestamp":"0.0","attributes":{"attr.foo":"attr.foo.value","event.name":"foo"},"event_name":"foo","data_stream":{"dataset":"attr.dataset.otel","namespace":"resource.attribute.namespace","type":"logs"},"observed_timestamp":"0.0","resource":{"attributes":{"resource.attr.foo":"resource.attr.foo.value"}},"scope":{},"body":{"structured":{"true":true,"false":false,"inner":{"foo":"bar"}}}}`),
			},
			{
				name: "heterogeneous slice body",
				body: func() pcommon.Value {
					vs := pcommon.NewValueSlice()
					s := vs.Slice()
					s.AppendEmpty().SetStr("foo")
					s.AppendEmpty().SetBool(false)
					s.AppendEmpty().SetEmptyMap().PutStr("foo", "bar")
					return vs
				}(),
				wantDocument: []byte(`{"@timestamp":"0.0","attributes":{"attr.foo":"attr.foo.value"},"data_stream":{"dataset":"attr.dataset.otel","namespace":"resource.attribute.namespace","type":"logs"},"observed_timestamp":"0.0","resource":{"attributes":{"resource.attr.foo":"resource.attr.foo.value"}},"scope":{},"body":{"structured":{"value":["foo",false,{"foo":"bar"}]}}}`),
			},
			{
				name: "heterogeneous slice body event",
				body: func() pcommon.Value {
					vs := pcommon.NewValueSlice()
					s := vs.Slice()
					s.AppendEmpty().SetStr("foo")
					s.AppendEmpty().SetBool(false)
					s.AppendEmpty().SetEmptyMap().PutStr("foo", "bar")
					return vs
				}(),
				isEvent:      true,
				wantDocument: []byte(`{"@timestamp":"0.0","attributes":{"attr.foo":"attr.foo.value","event.name":"foo"},"event_name":"foo","data_stream":{"dataset":"attr.dataset.otel","namespace":"resource.attribute.namespace","type":"logs"},"observed_timestamp":"0.0","resource":{"attributes":{"resource.attr.foo":"resource.attr.foo.value"}},"scope":{},"body":{"structured":{"value":["foo",false,{"foo":"bar"}]}}}`),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				exporter := newTestLogsExporter(t, server.URL)
				recordAttrs := map[string]any{
					"data_stream.dataset": "attr.dataset",
					"attr.foo":            "attr.foo.value",
				}
				if tc.isEvent {
					recordAttrs["event.name"] = "foo"
				}
				logs := newLogsWithAttributes(
					recordAttrs,
					nil,
					map[string]any{
						"data_stream.dataset":   "resource.attribute.dataset",
						"data_stream.namespace": "resource.attribute.namespace",
						"resource.attr.foo":     "resource.attr.foo.value",
					},
				)
				tc.body.CopyTo(logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body())
				ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
				mustSendLogsWithCtx(ctx, t, exporter, logs)

				expected := []itemRequest{
					{
						Action:   []byte(`{"create":{"_index":"logs-attr.dataset.otel-resource.attribute.namespace","require_data_stream":true}}`),
						Document: tc.wantDocument,
					},
				}

				assertRecordedItems(t, expected, rec, false)
			})
		}
	})

	t.Run("otel mode attribute", func(t *testing.T) {
		for _, tc := range []struct {
			name string

			recordAttrs   map[string]any
			scopeAttrs    map[string]any
			resourceAttrs map[string]any

			wantRecordAttrs   string
			wantScopeAttrs    string
			wantResourceAttrs string
		}{
			{
				name: "slice value",
				recordAttrs: map[string]any{
					"some.record.attribute": []string{"foo", "bar"},
				},
				scopeAttrs: map[string]any{
					"some.scope.attribute": []string{"foo", "bar"},
				},
				resourceAttrs: map[string]any{
					"some.resource.attribute": []string{"foo", "bar"},
				},
				wantRecordAttrs:   `{"some.record.attribute":["foo","bar"]}`,
				wantScopeAttrs:    `{"some.scope.attribute":["foo","bar"]}`,
				wantResourceAttrs: `{"some.resource.attribute":["foo","bar"]}`,
			},
			{
				// only valid for log attributes https://opentelemetry.io/docs/specs/otel/logs/data-model/#field-attributes
				// but testing for all attributes anyway
				name: "map value",
				recordAttrs: map[string]any{
					"a.b": map[string]any{
						"c": "a.b.c",
						"c.d": map[string]any{
							"e": "a.b.c.d.e",
						},
					},
				},
				scopeAttrs: map[string]any{
					"a.b": map[string]any{
						"c": "a.b.c",
						"c.d": map[string]any{
							"e": "a.b.c.d.e",
						},
					},
				},
				resourceAttrs: map[string]any{
					"a.b": map[string]any{
						"c": "a.b.c",
						"c.d": map[string]any{
							"e": "a.b.c.d.e",
						},
					},
				},
				wantRecordAttrs:   `{"a.b":{"c":"a.b.c","c.d":{"e":"a.b.c.d.e"}}}`,
				wantScopeAttrs:    `{"a.b":{"c":"a.b.c","c.d":{"e":"a.b.c.d.e"}}}`,
				wantResourceAttrs: `{"a.b":{"c":"a.b.c","c.d":{"e":"a.b.c.d.e"}}}`,
			},
			{
				name: "key prefix conflict",
				recordAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				scopeAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				resourceAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				wantRecordAttrs:   `{"a":"a","a.b":"a.b"}`,
				wantScopeAttrs:    `{"a":"a","a.b":"a.b"}`,
				wantResourceAttrs: `{"a":"a","a.b":"a.b"}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				exporter := newTestLogsExporter(t, server.URL)

				ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
				mustSendLogsWithCtx(ctx, t, exporter, newLogsWithAttributes(tc.recordAttrs, tc.scopeAttrs, tc.resourceAttrs))

				rec.WaitItems(1)

				assert.Len(t, rec.Items(), 1)
				doc := rec.Items()[0].Document
				assert.JSONEq(t, tc.wantRecordAttrs, gjson.GetBytes(doc, `attributes`).Raw)
				assert.JSONEq(t, tc.wantScopeAttrs, gjson.GetBytes(doc, `scope.attributes`).Raw)
				assert.JSONEq(t, tc.wantResourceAttrs, gjson.GetBytes(doc, `resource.attributes`).Raw)
			})
		}
	})

	t.Run("retry http request batcher", func(t *testing.T) {
		for _, maxRetries := range []int{0, 1, 11} {
			t.Run(fmt.Sprintf("max retries %d", maxRetries), func(t *testing.T) {
				t.Parallel()
				expectedRetries := maxRetries
				if maxRetries == 0 {
					expectedRetries = defaultMaxRetries
				}

				var attempts atomic.Int64
				rec := newBulkRecorder()
				server := newESTestServer(t, func(_ []itemRequest) ([]itemResponse, error) {
					// always return error, and assert that the number of attempts is expected, not more, not less.
					attempts.Add(1)
					return nil, &httpTestError{status: http.StatusServiceUnavailable, message: "oops"}
				})

				exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
					cfg.Retry.Enabled = true
					cfg.Retry.RetryOnStatus = []int{http.StatusServiceUnavailable}
					cfg.Retry.MaxRetries = maxRetries
					cfg.Retry.InitialInterval = 1 * time.Millisecond
					cfg.Retry.MaxInterval = 5 * time.Millisecond

					// use sync flushing
					cfg.QueueBatchConfig.Get().WaitForResult = true
				})

				logs := plog.NewLogs()
				resourceLogs := logs.ResourceLogs().AppendEmpty()
				scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
				scopeLogs.LogRecords().AppendEmpty()
				logs.MarkReadOnly()
				err := exporter.ConsumeLogs(t.Context(), logs) // as sync bulk indexer is used, retries are finished on return
				var errFlushFailed docappender.ErrorFlushFailed
				require.ErrorAs(t, err, &errFlushFailed)

				assert.Equal(t, 0, rec.countItems())
				assert.Equal(t, int64(expectedRetries+1), attempts.Load()) // initial request + retries
			})
		}
	})

	t.Run("retry http request", func(t *testing.T) {
		for _, maxRetries := range []int{0, 1, 11} {
			t.Run(fmt.Sprintf("max retries %d", maxRetries), func(t *testing.T) {
				t.Parallel()
				expectedRetries := maxRetries
				if maxRetries == 0 {
					expectedRetries = defaultMaxRetries
				}

				var attempts atomic.Int64
				rec := newBulkRecorder()
				server := newESTestServer(t, func(_ []itemRequest) ([]itemResponse, error) {
					// always return error, and assert that the number of attempts is expected, not more, not less.
					attempts.Add(1)
					return nil, &httpTestError{status: http.StatusServiceUnavailable, message: "oops"}
				})

				exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
					cfg.Retry.Enabled = true
					cfg.Retry.RetryOnStatus = []int{http.StatusServiceUnavailable}
					cfg.Retry.MaxRetries = maxRetries
					cfg.Retry.InitialInterval = 1 * time.Millisecond
					cfg.Retry.MaxInterval = 5 * time.Millisecond

					// use async indexer
					cfg.QueueBatchConfig.Get().WaitForResult = false
					cfg.QueueBatchConfig.Get().BlockOnOverflow = false
				})
				mustSendLogRecords(t, exporter, plog.NewLogRecord()) // as sync bulk indexer is used, retries are not guaranteed to finish

				assert.Eventually(t, func() bool {
					return int64(expectedRetries+1) == attempts.Load()
				}, time.Second, 5*time.Millisecond)

				// assert that it does not retry in async more than expected
				time.Sleep(20 * time.Millisecond)
				assert.Equal(t, int64(expectedRetries+1), attempts.Load())
				assert.Equal(t, 0, rec.countItems())
			})
		}
	})

	t.Run("no retry", func(t *testing.T) {
		configurations := map[string]func(*Config){
			"retry.enabled is false": func(cfg *Config) {
				cfg.Retry.Enabled = false
				cfg.Retry.RetryOnStatus = []int{429}
				cfg.Retry.MaxRetries = 10
				cfg.Retry.InitialInterval = 1 * time.Millisecond
				cfg.Retry.MaxInterval = 10 * time.Millisecond
			},
		}

		handlers := map[string]func(*atomic.Int64) bulkHandler{
			"fail http request": func(attempts *atomic.Int64) bulkHandler {
				return func([]itemRequest) ([]itemResponse, error) {
					attempts.Add(1)
					return nil, &httpTestError{message: "oops", status: 429}
				}
			},
			"fail item": func(attempts *atomic.Int64) bulkHandler {
				return func(docs []itemRequest) ([]itemResponse, error) {
					attempts.Add(1)
					return itemsReportStatus(docs, http.StatusTooManyRequests)
				}
			},
		}

		for name, handler := range handlers {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				for name, configurer := range configurations {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						attempts := &atomic.Int64{}
						server := newESTestServer(t, handler(attempts))

						exporter := newTestLogsExporter(t, server.URL, configurer)
						mustSendLogRecords(t, exporter, plog.NewLogRecord())

						assert.Eventually(t, func() bool {
							return attempts.Load() == 1
						}, 5*time.Second, 20*time.Millisecond)
					})
				}
			})
		}
	})

	t.Run("retry invalid request", func(t *testing.T) {
		var attempts atomic.Int64
		server := newESTestServer(t, func(_ []itemRequest) ([]itemResponse, error) {
			attempts.Add(1)
			return nil, &httpTestError{message: "oops", status: http.StatusBadRequest}
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.Retry.InitialInterval = time.Millisecond
			cfg.Retry.MaxInterval = 5 * time.Millisecond
			cfg.QueueBatchConfig.Get().WaitForResult = true
		})
		logs := plog.NewLogs()
		resourceLogs := logs.ResourceLogs().AppendEmpty()
		scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
		scopeLogs.LogRecords().AppendEmpty()
		logs.MarkReadOnly()
		err := exporter.ConsumeLogs(t.Context(), logs)
		require.Error(t, err)
		assert.Equal(t, int64(defaultMaxRetries+1), attempts.Load())
	})

	t.Run("retry single item", func(t *testing.T) {
		var attempts int
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			attempts++

			if attempts == 1 {
				return itemsReportStatus(docs, http.StatusTooManyRequests)
			}

			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL)
		mustSendLogRecords(t, exporter, plog.NewLogRecord())

		rec.WaitItems(1)
	})

	t.Run("do not retry bad item", func(t *testing.T) {
		attempts := &atomic.Int64{}
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			attempts.Add(1)
			return itemsReportStatus(docs, http.StatusBadRequest)
		})

		exporter := newTestLogsExporter(t, server.URL)
		mustSendLogRecords(t, exporter, plog.NewLogRecord())

		time.Sleep(200 * time.Millisecond)
		assert.Equal(t, int64(1), attempts.Load())
	})

	// testdata sets retry_on_document_status: []. An empty list disables
	// document retries, so an HTTP 200 item 429 is not retried.
	t.Run("empty retry_on_document_status does not retry item 429", func(t *testing.T) {
		cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
		require.NoError(t, err)
		sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "retry_on_document_status_empty").String())
		require.NoError(t, err)

		parsed := createDefaultConfig().(*Config)
		require.NoError(t, sub.Unmarshal(parsed))
		assert.Equal(t, []int{}, parsed.Retry.RetryOnDocumentStatus)
		assert.NotEqual(t, createDefaultConfig().(*Config).Retry.RetryOnDocumentStatus, parsed.Retry.RetryOnDocumentStatus)
		assert.True(t, parsed.Retry.Enabled)

		var attempts atomic.Int64
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			attempts.Add(1)
			return itemsReportStatus(docs, http.StatusTooManyRequests)
		})

		parsed.ClientConfig.Endpoint = server.URL
		parsed.Retry.InitialInterval = time.Millisecond
		parsed.Retry.MaxInterval = 5 * time.Millisecond
		parsed.QueueBatchConfig.Get().NumConsumers = 1
		parsed.QueueBatchConfig.Get().Batch.Get().FlushTimeout = 10 * time.Millisecond
		parsed.QueueBatchConfig.Get().WaitForResult = true
		require.NoError(t, confmap.Validate(parsed))

		exp, err := NewFactory().CreateLogs(t.Context(), exportertest.NewNopSettings(metadata.Type), parsed)
		require.NoError(t, err)
		require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
		t.Cleanup(func() {
			require.NoError(t, exp.Shutdown(context.Background())) //nolint:usetesting
		})

		mustSendLogRecords(t, exp, plog.NewLogRecord())
		assert.Equal(t, int64(1), attempts.Load())
	})

	t.Run("only retry failed items", func(t *testing.T) {
		var attempts [3]atomic.Int64
		var wg sync.WaitGroup
		wg.Add(1)

		const retryIdx = 1

		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			resp := make([]itemResponse, len(docs))
			for i, doc := range docs {
				resp[i].Status = http.StatusOK

				var idxInfo struct {
					Attributes struct {
						Idx int
					}
				}
				if err := json.Unmarshal(doc.Document, &idxInfo); err != nil {
					panic(err)
				}

				newAttemptCount := attempts[idxInfo.Attributes.Idx].Add(1)
				if idxInfo.Attributes.Idx == retryIdx {
					if newAttemptCount == 1 {
						resp[i].Status = http.StatusTooManyRequests
					} else {
						defer wg.Done()
					}
				}
			}
			return resp, nil
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.Retry.InitialInterval = 1 * time.Millisecond
			cfg.Retry.MaxInterval = 10 * time.Millisecond
		})
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		for i := range 3 {
			// build logs from record and send with mapping mode in client metadata
			logs := plog.NewLogs()
			rl := logs.ResourceLogs().AppendEmpty()
			sl := rl.ScopeLogs().AppendEmpty()
			logRecord := sl.LogRecords().AppendEmpty()
			logRecord.Attributes().PutInt("idx", int64(i))
			mustSendLogsWithCtx(ctx, t, exporter, logs)
		}

		wg.Wait() // <- this blocks forever if the event is not retried

		expected := [3]int64{1, 2, 1}
		for i := range attempts {
			assert.Equal(t, expected[i], attempts[i].Load(), "attempt count mismatch for index %d", i)
		}
	})

	t.Run("publish logs with dynamic id", func(t *testing.T) {
		t.Parallel()
		exampleDocID := "example-doc-id-123"
		tableTests := []struct {
			name          string
			expectedDocID string // "" means the document ID will not be set
			recordAttrs   map[string]any
		}{
			{
				name:          "missing document id attribute should not set _id",
				expectedDocID: "",
			},
			{
				name:          "empty document id attribute should not set _id",
				expectedDocID: "",
				recordAttrs: map[string]any{
					elasticsearch.DocumentIDAttributeName: "",
				},
			},
			{
				name:          "valid document id attribute should set _id",
				expectedDocID: exampleDocID,
				recordAttrs: map[string]any{
					elasticsearch.DocumentIDAttributeName: exampleDocID,
				},
			},
		}

		mappingModes := []string{"scope_attribute", "client_metadata"}

		for _, tt := range tableTests {
			for _, modeName := range mappingModes {
				t.Run(tt.name+"/"+modeName, func(t *testing.T) {
					t.Parallel()
					rec := newBulkRecorder()
					server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
						rec.Record(docs)

						if tt.expectedDocID == "" {
							assert.NotContains(t, string(docs[0].Action), "_id", "expected _id to not be set")
						} else {
							assert.Equal(t, tt.expectedDocID, actionJSONToID(t, docs[0].Action), "expected _id to be set")
						}

						// Ensure the document id attribute is removed from the final document.
						assert.NotContains(t, string(docs[0].Document), elasticsearch.DocumentIDAttributeName, "expected document id attribute to be removed")
						return itemsAllOK(docs)
					})

					exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
						cfg.LogsDynamicID.Enabled = true
					})
					logs := newLogsWithAttributes(
						tt.recordAttrs,
						nil,
						nil,
					)
					logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetStr("hello world")

					var ctx context.Context
					switch modeName {
					case "scope_attribute":
						logs.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Attributes().PutStr("elastic.mapping.mode", "otel")
						ctx = t.Context()
					case "client_metadata":
						ctx = client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
					}
					mustSendLogsWithCtx(ctx, t, exporter, logs)

					rec.WaitItems(1)
				})
			}
		}
	})

	t.Run("dynamic id disabled ignores document_id attribute", func(t *testing.T) {
		t.Parallel()
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			assert.NotContains(t, string(docs[0].Action), "_id", "_id must not be set when LogsDynamicID is disabled")
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.LogsDynamicID.Enabled = false
		})
		logs := newLogsWithAttributes(
			map[string]any{elasticsearch.DocumentIDAttributeName: "should-be-ignored"},
			nil, nil,
		)
		logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetStr("body")
		mustSendLogs(t, exporter, logs)
		rec.WaitItems(1)
	})

	t.Run("dynamic pipeline disabled ignores ingest_pipeline attribute", func(t *testing.T) {
		t.Parallel()
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			assert.NotContains(t, string(docs[0].Action), "pipeline", "pipeline must not be set when LogsDynamicPipeline is disabled")
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
			cfg.LogsDynamicPipeline.Enabled = false
		})
		logs := newLogsWithAttributes(
			map[string]any{elasticsearch.DocumentPipelineAttributeName: "should-be-ignored"},
			nil, nil,
		)
		logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetStr("body")
		mustSendLogs(t, exporter, logs)
		rec.WaitItems(1)
	})

	t.Run("publish with dynamic pipeline", func(t *testing.T) {
		t.Parallel()
		examplePipeline := "abc123"
		tableTests := []struct {
			name             string
			expectedPipeline string // "" means the pipeline will not be set
			recordAttrs      map[string]any
		}{
			{
				name:             "missing document pipeline attribute should not set pipeline",
				expectedPipeline: "",
			},
			{
				name:             "empty document pipeline attribute should not set pipeline",
				expectedPipeline: "",
				recordAttrs: map[string]any{
					elasticsearch.DocumentPipelineAttributeName: "",
				},
			},
			{
				name:             "record attributes",
				expectedPipeline: examplePipeline,
				recordAttrs: map[string]any{
					elasticsearch.DocumentPipelineAttributeName: examplePipeline,
				},
			},
		}

		cfgs := map[string]func(*Config){
			"async": func(cfg *Config) {
				cfg.QueueBatchConfig.Get().WaitForResult = false
				cfg.QueueBatchConfig.Get().BlockOnOverflow = false
			},
			"sync": func(cfg *Config) {
				cfg.QueueBatchConfig.Get().WaitForResult = true
				cfg.QueueBatchConfig.Get().BlockOnOverflow = false
			},
		}
		for _, tt := range tableTests {
			for cfgName, cfgFn := range cfgs {
				t.Run(tt.name+"/"+cfgName, func(t *testing.T) {
					t.Parallel()
					rec := newBulkRecorder()
					server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
						rec.Record(docs)

						if tt.expectedPipeline == "" {
							assert.NotContainsf(t, string(docs[0].Action), "pipeline", "%s: expected pipeline to not be set", tt.name)
						} else {
							assert.Equalf(t, tt.expectedPipeline, actionJSONToPipeline(t, docs[0].Action), "%s: expected pipeline to be set in action: %s", tt.name, docs[0].Action)
						}

						// Ensure the document id attribute is removed from the final document.
						assert.NotContainsf(t, string(docs[0].Document), elasticsearch.DocumentPipelineAttributeName, "%s: expected document pipeline attribute to be removed", tt.name)
						return itemsAllOK(docs)
					})

					exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
						cfg.LogsDynamicPipeline.Enabled = true
						cfgFn(cfg)
					})
					logs := newLogsWithAttributes(
						tt.recordAttrs,
						map[string]any{},
						map[string]any{},
					)
					logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetStr("hello world")
					ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
					mustSendLogsWithCtx(ctx, t, exporter, logs)

					rec.WaitItems(1)
				})
			}
		}
	})

	t.Run("drops log records with _noindex mapping hint", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestLogsExporter(t, server.URL)

		logs := plog.NewLogs()
		scope := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty()
		noindex := scope.LogRecords().AppendEmpty()
		noindex.Body().SetStr("dropped")
		noindex.Attributes().PutEmptySlice(elasticsearch.MappingHintsAttrKey).AppendEmpty().SetStr(string(elasticsearch.HintNoIndex))
		kept := scope.LogRecords().AppendEmpty()
		kept.Body().SetStr("kept")

		mustSendLogs(t, exporter, logs)
		rec.WaitItems(1)
		// Drain the pipeline so the recorder reflects the final state.
		require.NoError(t, exporter.Shutdown(t.Context()))

		items := rec.Items()
		require.Len(t, items, 1, "only the non-noindex log record should reach the bulk indexer")
		assert.Equal(t, "kept", gjson.GetBytes(items[0].Document, "body.text").Str)
	})
}

func TestExporterLogsWaitForResultMixedBulkFailures(t *testing.T) {
	for _, tc := range []struct {
		name           string
		recoverOnRetry bool
		maxBatchItems  int64
	}{
		{name: "exhausted item retry overrides permanent bulk failure"},
		{name: "successful item retry leaves permanent failures", recoverOnRetry: true},
		{name: "exhausted item retry after queue split", maxBatchItems: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rejectedBulks, mixedBulks atomic.Int32
			server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
				if len(docs) == 1 && gjson.GetBytes(docs[0].Action, "create._index").Str == "rejected-bulk" {
					rejectedBulks.Add(1)
					return nil, &httpTestError{status: http.StatusRequestEntityTooLarge}
				}

				attempt := mixedBulks.Add(1)
				statuses := make([]itemResponse, len(docs))
				var bodies []string
				for i, doc := range docs {
					body := gjson.GetBytes(doc.Document, "body.text").Str
					bodies = append(bodies, body)
					switch body {
					case "rejected item":
						statuses[i].Status = http.StatusBadRequest
					case "throttled item":
						statuses[i].Status = http.StatusTooManyRequests
						if tc.recoverOnRetry && attempt == 3 {
							statuses[i].Status = http.StatusCreated
						}
					default:
						statuses[i].Status = http.StatusCreated
					}
				}
				if attempt <= 2 {
					assert.Equal(t, []string{"stored item", "rejected item", "throttled item"}, bodies)
				} else {
					assert.Equal(t, []string{"throttled item"}, bodies)
				}
				if attempt == 1 {
					return nil, &httpTestError{status: http.StatusServiceUnavailable}
				}
				return statuses, nil
			})

			logs := plog.NewLogs()
			scopes := logs.ResourceLogs().AppendEmpty().ScopeLogs()
			mixedBulk := scopes.AppendEmpty()
			mixedBulk.Scope().Attributes().PutStr(elasticsearch.MappingModeAttributeName, "otel")
			for _, body := range []string{"stored item", "rejected item", "throttled item"} {
				mixedBulk.LogRecords().AppendEmpty().Body().SetStr(body)
			}
			rejectedBulk := scopes.AppendEmpty()
			rejectedBulk.Scope().Attributes().PutStr(elasticsearch.MappingModeAttributeName, "ecs")
			rejectedBulk.LogRecords().AppendEmpty().Attributes().PutStr("elasticsearch.index", "rejected-bulk")

			exp := newTestLogsExporter(t, server.URL, func(cfg *Config) {
				queue := cfg.QueueBatchConfig.Get()
				queue.WaitForResult = true
				batch := queue.Batch.Get()
				batch.MinSize = 0
				if tc.maxBatchItems > 0 {
					batch.Sizer = exporterhelper.RequestSizerTypeItems
					batch.MaxSize = tc.maxBatchItems
				}
				cfg.Retry.MaxRetries = 1
				cfg.Retry.InitialInterval = time.Millisecond
				cfg.Retry.MaxInterval = time.Millisecond
			})
			err := exp.ConsumeLogs(t.Context(), logs)
			require.Error(t, err)
			assert.EqualValues(t, 1, rejectedBulks.Load())
			assert.EqualValues(t, 3, mixedBulks.Load())
			assert.Equal(t, tc.recoverOnRetry, consumererror.IsPermanent(err), "%v", err)
		})
	}
}

func TestExporterLogsWaitForResultDocumentFailures(t *testing.T) {
	for _, tc := range []struct {
		name         string
		itemStatus   int
		wantErr      bool
		wantAttempts int32
	}{
		{name: "exhausted retryable item is returned as retryable", itemStatus: http.StatusTooManyRequests, wantErr: true, wantAttempts: 3},
		{name: "permanent item rejection is not returned", itemStatus: http.StatusBadRequest, wantAttempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
				attempt := attempts.Add(1)
				statuses := make([]itemResponse, len(docs))
				var bodies []string
				for i, doc := range docs {
					body := gjson.GetBytes(doc.Document, "body.text").Str
					bodies = append(bodies, body)
					statuses[i].Status = http.StatusCreated
					if body == "failing item" {
						statuses[i].Status = tc.itemStatus
					}
				}
				if attempt == 1 {
					assert.Equal(t, []string{"stored item", "failing item"}, bodies)
				} else {
					assert.Equal(t, []string{"failing item"}, bodies, "attempt %d must not resend stored or permanent items", attempt)
				}
				return statuses, nil
			})

			logs := plog.NewLogs()
			scope := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty()
			scope.Scope().Attributes().PutStr(elasticsearch.MappingModeAttributeName, "otel")
			scope.LogRecords().AppendEmpty().Body().SetStr("stored item")
			scope.LogRecords().AppendEmpty().Body().SetStr("failing item")

			exp := newTestLogsExporter(t, server.URL, func(cfg *Config) {
				queue := cfg.QueueBatchConfig.Get()
				queue.WaitForResult = true
				queue.Batch.Get().MinSize = 0
				cfg.Retry.MaxRetries = 2
				cfg.Retry.InitialInterval = time.Millisecond
				cfg.Retry.MaxInterval = time.Millisecond
			})
			err := exp.ConsumeLogs(t.Context(), logs)
			if tc.wantErr {
				require.Error(t, err)
				assert.False(t, consumererror.IsPermanent(err), "%v", err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantAttempts, attempts.Load())
		})
	}
}

// A bulk that times out on every attempt is retryable. A permanent failure from
// an independent bulk in the same export must not hide it.
func TestExporterLogsWaitForResultTimeoutAndPermanentBulk(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
		if gjson.GetBytes(docs[0].Action, "create._index").Str == "rejected-bulk" {
			return nil, &httpTestError{status: http.StatusRequestEntityTooLarge}
		}
		<-done
		return nil, &httpTestError{status: http.StatusTeapot}
	})

	logs := plog.NewLogs()
	scopes := logs.ResourceLogs().AppendEmpty().ScopeLogs()
	timedOut := scopes.AppendEmpty()
	timedOut.Scope().Attributes().PutStr(elasticsearch.MappingModeAttributeName, "otel")
	timedOut.LogRecords().AppendEmpty()
	rejected := scopes.AppendEmpty()
	rejected.Scope().Attributes().PutStr(elasticsearch.MappingModeAttributeName, "ecs")
	rejected.LogRecords().AppendEmpty().Attributes().PutStr("elasticsearch.index", "rejected-bulk")

	exp := newTestLogsExporter(t, server.URL, func(cfg *Config) {
		cfg.ClientConfig.Timeout = 50 * time.Millisecond
		cfg.Retry.MaxRetries = 1
		cfg.Retry.InitialInterval = time.Millisecond
		cfg.Retry.MaxInterval = time.Millisecond
		queue := cfg.QueueBatchConfig.Get()
		queue.WaitForResult = true
		queue.Batch.Get().MinSize = 0
	})
	err := exp.ConsumeLogs(t.Context(), logs)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.False(t, consumererror.IsPermanent(err), "%v", err)
}

// Add flushes the bulk once it reaches the batch max size. A document that runs
// out of retries in that flush must make the export fail with a retryable
// error, whatever the result of a later flush in the same export.
func TestExporterLogsWaitForResultFlushInAdd(t *testing.T) {
	for _, tc := range []struct {
		name          string
		laterFlushErr error
	}{
		{name: "later flush succeeds"},
		{name: "later flush fails permanently", laterFlushErr: &httpTestError{status: http.StatusRequestEntityTooLarge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var bulks [][]string
			server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
				statuses := make([]itemResponse, len(docs))
				var bodies []string
				for i, doc := range docs {
					body := gjson.GetBytes(doc.Document, "body.text").Str
					bodies = append(bodies, body)
					statuses[i].Status = http.StatusCreated
					if body == "throttled item" {
						statuses[i].Status = http.StatusTooManyRequests
					}
				}
				mu.Lock()
				bulks = append(bulks, bodies)
				mu.Unlock()
				if tc.laterFlushErr != nil && slices.Contains(bodies, "stored item") {
					return nil, tc.laterFlushErr
				}
				return statuses, nil
			})

			logs := plog.NewLogs()
			records := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
			throttled := records.AppendEmpty()
			throttled.Body().SetStr("throttled item")
			throttled.Attributes().PutStr("padding", strings.Repeat("x", 1000))
			records.AppendEmpty().Body().SetStr("stored item")

			exp := newTestLogsExporter(t, server.URL, func(cfg *Config) {
				queue := cfg.QueueBatchConfig.Get()
				queue.WaitForResult = true
				batch := queue.Batch.Get()
				batch.MinSize = 0
				// The logs are about 1.1 KB as pdata, so the queue does not split them.
				// The first document alone is about 1.3 KB as ndjson, so Add flushes it.
				batch.MaxSize = 1200
				cfg.Retry.MaxRetries = 1
				cfg.Retry.InitialInterval = time.Millisecond
				cfg.Retry.MaxInterval = time.Millisecond
			})
			err := exp.ConsumeLogs(t.Context(), logs)
			require.EqualError(t, err, "failed to index documents with retryable status: 1")
			assert.False(t, consumererror.IsPermanent(err))
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, [][]string{
				{"throttled item"}, // flush in Add
				{"throttled item"}, // its only document retry
				{"stored item"},    // later flush
			}, bulks)
		})
	}
}

// suppress_conflict_errors only hides the logs for version conflicts. A 409 in
// retry_on_document_status is still retried and still fails the export with a
// retryable error.
func TestExporterLogsSuppressConflictErrorsKeepsDocumentRetry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		suppress bool
		wantLogs int
	}{
		{name: "conflicts logged", wantLogs: 1},
		{name: "conflicts suppressed", suppress: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			server := newESTestServerBulkHandlerFunc(t, "", func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"items":[{"create":{"status":409,"error":{"type":"version_conflict_engine_exception"}}}]}`))
			})

			cfg := withDefaultConfig(func(cfg *Config) {
				cfg.Endpoints = []string{server.URL}
				cfg.SuppressConflictErrors = tc.suppress
				cfg.Retry.RetryOnDocumentStatus = []int{http.StatusConflict}
				cfg.Retry.MaxRetries = 1
				cfg.Retry.InitialInterval = time.Millisecond
				cfg.Retry.MaxInterval = time.Millisecond
				queue := cfg.QueueBatchConfig.Get()
				queue.WaitForResult = true
				queue.Batch.Get().MinSize = 0
			})
			core, observed := observer.New(zapcore.InfoLevel)
			set := exportertest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)
			exp, err := NewFactory().CreateLogs(t.Context(), set, cfg)
			require.NoError(t, err)
			require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
			t.Cleanup(func() {
				require.NoError(t, exp.Shutdown(context.Background())) //nolint:usetesting
			})

			logs := plog.NewLogs()
			logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
			err = exp.ConsumeLogs(t.Context(), logs)
			require.EqualError(t, err, "failed to index documents with retryable status: 1")
			assert.False(t, consumererror.IsPermanent(err))
			assert.Equal(t, int32(2), attempts.Load(), "first request and one document retry")
			assert.Equal(t, tc.wantLogs, observed.FilterMessage("failed to index document").Len())
		})
	}
}

func TestNormalizeExportResult(t *testing.T) {
	retryableErr := errors.New("retryable")
	permErr := consumererror.NewPermanent(errors.New("permanent"))
	permErr2 := consumererror.NewPermanent(errors.New("permanent 2"))
	plainErr := errors.New("plain")

	for _, tc := range []struct {
		name          string
		err           error
		wantPermanent bool
		wantTarget    error
	}{
		{
			name:          "wrapped mixed join drops permanent error",
			err:           fmt.Errorf("queue failed: %w", errors.Join(permErr, retryableErr)),
			wantPermanent: false,
			wantTarget:    retryableErr,
		},
		{
			name:          "nested wrapped mixed join drops permanent errors",
			err:           fmt.Errorf("outer: %w", errors.Join(permErr, fmt.Errorf("inner: %w", errors.Join(permErr2, retryableErr)))),
			wantPermanent: false,
			wantTarget:    retryableErr,
		},
		{
			name:          "permanent wrapper around join stays permanent",
			err:           consumererror.NewPermanent(errors.Join(plainErr, retryableErr)),
			wantPermanent: true,
			wantTarget:    plainErr,
		},
		{
			name:          "wrapped permanent-only join stays permanent",
			err:           fmt.Errorf("queue failed: %w", errors.Join(permErr, permErr2)),
			wantPermanent: true,
			wantTarget:    permErr,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeExportResult(tc.err)
			require.ErrorIs(t, got, tc.wantTarget)
			assert.Equal(t, tc.wantPermanent, consumererror.IsPermanent(got), "%v", got)
		})
	}
}

func TestExporterMetrics(t *testing.T) {
	t.Run("publish with success", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		dpSum := pmetric.NewNumberDataPoint()
		dpSum.SetDoubleValue(123.456)
		dpSum.SetTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(-2 * time.Second)))
		mustSendMetricSumDataPointsWithCtx(ctx, t, exporter, dpSum)

		dpGauge := pmetric.NewNumberDataPoint()
		dpGauge.SetDoubleValue(123.456)
		// Keep timestamp different to avoid metric grouping putting them in same doc
		dpGauge.SetTimestamp(pcommon.NewTimestampFromTime(time.Now().Add(-1 * time.Second)))
		mustSendMetricGaugeDataPointsWithCtx(ctx, t, exporter, dpGauge)

		rec.WaitItems(2)
	})

	t.Run("publish with ecs mapping mode sets require_data_stream", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)
		metrics := newMetricsWithAttributes(nil, nil, nil)
		ctx := client.NewContext(
			t.Context(),
			client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})},
		)
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		docs := rec.WaitItems(1)
		assert.Equal(t, "metrics-generic-default", actionJSONToIndex(t, docs[0].Action))
		assert.True(t, gjson.GetBytes(docs[0].Action, "create.require_data_stream").Bool())
	})

	t.Run("publish with elasticsearch.index", func(t *testing.T) {
		index := "someindex"
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)
		metrics := newMetricsWithAttributes(
			map[string]any{
				"elasticsearch.index": index,
			},
			map[string]any{
				"elasticsearch.index": "ignored",
			},
			map[string]any{
				"elasticsearch.index": "ignored",
			},
		)
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		docs := rec.WaitItems(1)
		doc := docs[0]
		assert.Equal(t, index, actionJSONToIndex(t, doc.Action))
		assert.JSONEq(t, `{}`, gjson.GetBytes(doc.Document, `attributes`).Raw)
	})

	t.Run("publish with dynamic index, data_stream", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)

			expected := "metrics-resource.dataset.____________-data.point.namespace.-____________"
			assert.Equal(t, expected, actionJSONToIndex(t, docs[0].Action))

			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)
		metrics := newMetricsWithAttributes(
			map[string]any{
				elasticsearch.DataStreamNamespace: "data.point.namespace.-\\/*?\"<>| ,#:",
			},
			nil,
			map[string]any{
				elasticsearch.DataStreamDataset:   "resource.dataset.\\/*?\"<>| ,#:",
				elasticsearch.DataStreamNamespace: "resource.namespace",
			},
		)
		metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).SetName("my.metric")
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		rec.WaitItems(1)
	})

	t.Run("publish histogram", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeA := resourceMetrics.ScopeMetrics().AppendEmpty()
		// Explicitly set scope mapping mode to ecs for this test.
		scopeA.Scope().Attributes().PutStr(elasticsearch.MappingModeAttributeName, "ecs")
		metricSlice := scopeA.Metrics()
		fooMetric := metricSlice.AppendEmpty()
		fooMetric.SetName("metric.foo")
		fooHistogram := fooMetric.SetEmptyHistogram()
		fooHistogram.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		fooDps := fooHistogram.DataPoints()
		fooDp := fooDps.AppendEmpty()
		fooDp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		fooDp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		fooOtherDp := fooDps.AppendEmpty()
		fooOtherDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		fooOtherDp.ExplicitBounds().FromRaw([]float64{4.0, 5.0, 6.0})
		fooOtherDp.BucketCounts().FromRaw([]uint64{4, 5, 6, 7})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"histogram_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"counts":[1,2,3,4],"values":[0.5,1.5,2.5,3.0]}}}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"histogram_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T01:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"counts":[4,5,6,7],"values":[2.0,4.5,5.5,6.0]}}}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("publish exponential histogram", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeA := resourceMetrics.ScopeMetrics().AppendEmpty()
		metricSlice := scopeA.Metrics()
		fooMetric := metricSlice.AppendEmpty()
		fooMetric.SetName("metric.foo")
		fooHistogram := fooMetric.SetEmptyExponentialHistogram()
		fooHistogram.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		fooDps := fooHistogram.DataPoints()
		fooDp := fooDps.AppendEmpty()
		fooDp.SetZeroCount(2)
		fooDp.Positive().SetOffset(1)
		fooDp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})

		fooDp.Negative().SetOffset(1)
		fooDp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"histogram_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"counts":[1,1,2,1,1],"values":[-24.0,-3.0,0.0,6.0,12.0]}}}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("exponential histogram falls back to t-digest in ECS mode on ES >= 9.4.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.4.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action: []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"histogram_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"counts":[1,1,2,1,1],"values":[
 -24.0,-3.0,0.0,6.0,12.0]}}}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("exponential histogram falls back to t-digest in ECS mode on ES < 9.4.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "7.0.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action: []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"histogram_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"counts":[1,1,2,1,1],"values":[
 -24.0,-3.0,0.0,6.0,12.0]}}}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("exponential histogram falls back to t-digest when mode is otel and ES < 9.4.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "7.0.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"temporality":"delta","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"counts":[1,1,2,1,1],"values":[-24.0,-3.0,0.0,6.0,12.0]}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("publishes exponential histogram when mode is otel and ES >= 9.4.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.4.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"exponential_histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"temporality":"delta","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"scale":0,"zero":{"count":2},"negative":{"indices":[1,4],"counts":[1,1]},"positive":{"indices":[2,3],"counts":[1,1]}}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("publishes cumulative exponential histogram when mode is otel and ES >= 9.5.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.5.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"exponential_histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"temporality":"cumulative","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"scale":0,"zero":{"count":2},"negative":{"indices":[1,4],"counts":[1,1]},"positive":{"indices":[2,3],"counts":[1,1]}}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("publishes cumulative exponential histogram when metric is histogram and mode is otel and ES >= 9.5.0, min/max not injected to histogram buckets", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.5.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := eh.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		dp.SetMin(10)
		dp.SetMax(50)
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"exponential_histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"temporality":"cumulative","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"scale":38,"positive":{"indices":[-274877906945,160793267838,363368827853,435671174782],"counts":[1,2,3,4]},"min":10,"max":50}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("publishes exponential histogram when metric is histogram and mode is otel and ES >= 9.4.0, min/max are injected into histogram buckets", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.4.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		dp.SetMin(10)
		dp.SetMax(50)
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"exponential_histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"temporality":"delta","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"scale":38,"positive":{"indices":[913124641741,160793267838,363368827853,435671174782,1551371376538],"counts":[1,2,3,3,1]},"min":10,"max":50}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("cumulative exponential histogram is dropped when mode is otel and mapping hint uses aggregate_metric_double", func(t *testing.T) {
		server := newESTestServerWithVersion(t, "9.5.0", func(_ []itemRequest) ([]itemResponse, error) {
			require.Fail(t, "unexpected request")
			return nil, nil
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})
		fillAttributeMap(dp.Attributes(), map[string]any{
			"elasticsearch.mapping.hints": []string{"_doc_count", "aggregate_metric_double"},
		})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		err := exporter.ConsumeMetrics(ctx, metrics)
		assert.NoError(t, err)
	})

	t.Run("cumulative exponential histogram is dropped when ES < v9.5.0", func(t *testing.T) {
		server := newESTestServerWithVersion(t, "9.4.0", func(_ []itemRequest) ([]itemResponse, error) {
			require.Fail(t, "unexpected request")
			return nil, nil
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		err := exporter.ConsumeMetrics(ctx, metrics)
		require.NoError(t, err)
	})

	t.Run("cumulative histogram is dropped when ES < v9.5.0", func(t *testing.T) {
		server := newESTestServerWithVersion(t, "9.4.0", func(_ []itemRequest) ([]itemResponse, error) {
			require.Fail(t, "unexpected request")
			return nil, nil
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := eh.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		dp.SetMin(10)
		dp.SetMax(50)
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		err := exporter.ConsumeMetrics(ctx, metrics)
		require.NoError(t, err)
	})

	t.Run("converts OTLP histogram to exponential histogram when mode is otel and ES >= 9.4.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.4.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"exponential_histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"temporality":"delta","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"scale":38,"positive":{"indices":[-274877906945,160793267838,363368827853,435671174782],"counts":[1,2,3,4]}}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("explicit histogram falls back to t-digest in otel mode on ES < 9.4.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.3.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action: []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"temporality":"delta","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"counts":[1,2,3,4]
 ,"values":[0.5,1.5,2.5,3.0]}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("explicit histogram falls back to t-digest in otel mode on ES >= 9.4.0, when version detection is disabled", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.4.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		disabledVersionDetection := func(c *Config) {
			c.VersionDetection.Enabled = false
		}

		exporter := newTestMetricsExporter(t, server.URL, disabledVersionDetection)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"temporality":"delta","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"counts":[1,2,3,4],"values":[0.5,1.5,2.5,3.0]}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("explicit histogram falls back to t-digest in ECS mode on ES >= 9.4.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.4.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})
		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		h := m.SetEmptyHistogram()
		h.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := h.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1, 2, 3})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"histogram_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"counts":[1,2,3,4],"values":[0.5,1.5,2.5,3.0]}}}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("Explicit histogram are dropped when the explicit bounds are not sorted or increasing", func(t *testing.T) {
		server := newESTestServerWithVersion(t, "9.4.0", func(_ []itemRequest) ([]itemResponse, error) {
			require.Fail(t, "unexpected request")
			return nil, nil
		})

		disabledVersionDetection := func(c *Config) {
			c.VersionDetection.Enabled = false
		}

		exporter := newTestMetricsExporter(t, server.URL, disabledVersionDetection)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		// This will create a validation error as the explicit bounds are decreasing
		dp.ExplicitBounds().FromRaw([]float64{3.0, 2.0, 1.0})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		err := exporter.ConsumeMetrics(ctx, metrics)
		require.NoError(t, err)
	})

	t.Run("Explicit histogram are dropped when the explicit bounds are not unique", func(t *testing.T) {
		server := newESTestServerWithVersion(t, "9.4.0", func(_ []itemRequest) ([]itemResponse, error) {
			require.Fail(t, "unexpected request")
			return nil, nil
		})

		disabledVersionDetection := func(c *Config) {
			c.VersionDetection.Enabled = false
		}

		exporter := newTestMetricsExporter(t, server.URL, disabledVersionDetection)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		// This will create a validation error as the explicit bounds are not unique
		dp.ExplicitBounds().FromRaw([]float64{3.0, 3.0, 3.0})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		err := exporter.ConsumeMetrics(ctx, metrics)
		require.NoError(t, err)
	})

	t.Run("cumulative exponential histogram document includes temporality field when mode is otel and ES >= 9.5.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.5.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		items := rec.WaitItems(1)
		require.Len(t, items, 1)

		var doc map[string]any
		require.NoError(t, json.Unmarshal(items[0].Document, &doc))
		assert.Equal(t, "cumulative", doc["temporality"],
			"expected serialized document to carry a temporality dimension field; got: %s", items[0].Document)
	})

	t.Run("cumulative and delta histograms with same identity are kept in separate documents (otel, ES >= 9.5.0)", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.5.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		ts := pcommon.NewTimestampFromTime(time.Unix(3600, 0))

		newExpHist := func(sm pmetric.ScopeMetrics, temporality pmetric.AggregationTemporality) {
			m := sm.Metrics().AppendEmpty()
			m.SetName("metric.foo")
			eh := m.SetEmptyExponentialHistogram()
			eh.SetAggregationTemporality(temporality)
			dp := eh.DataPoints().AppendEmpty()
			dp.SetTimestamp(ts)
			dp.Positive().SetOffset(1)
			dp.Positive().BucketCounts().FromRaw([]uint64{1, 1})
		}

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		newExpHist(sm, pmetric.AggregationTemporalityCumulative)
		newExpHist(sm, pmetric.AggregationTemporalityDelta)

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		require.Eventually(t, func() bool { return rec.NumItems() == 2 }, 5*time.Second, 50*time.Millisecond,
			"expected cumulative and delta to produce two separate documents, got %d", rec.NumItems())

		got := map[string]int{}
		for _, it := range rec.Items() {
			var doc map[string]any
			require.NoError(t, json.Unmarshal(it.Document, &doc))
			if v, ok := doc["temporality"].(string); ok {
				got[v]++
			}
		}
		assert.Equal(t, map[string]int{"cumulative": 1, "delta": 1}, got)
	})

	t.Run("publishes exemplars for exponential histogram when mode is otel and ES >= 9.6.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.6.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		require.NoError(t,
			featuregate.GlobalRegistry().Set("exporter.elasticsearch.Exemplars", true),
			"error setting exemplar feature flag",
		)

		t.Cleanup(func() {
			_ = featuregate.GlobalRegistry().Set(
				"exporter.elasticsearch.Exemplars", false,
			)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		eh := m.SetEmptyExponentialHistogram()
		eh.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := eh.DataPoints().AppendEmpty()
		dp.SetZeroCount(2)
		dp.Positive().SetOffset(1)
		dp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})
		dp.Negative().SetOffset(1)
		dp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		e := dp.Exemplars().AppendEmpty()
		e.SetDoubleValue(10)
		e.SetTraceID(pcommon.TraceID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10})
		e.SetSpanID(pcommon.SpanID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
		e.FilteredAttributes().PutInt("thread.id", 42)

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})

		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"exponential_histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"resource":{},"scope":{},"metrics":{"metric.foo":{"scale":0,"zero":{"count":2},"negative":{"indices":[1,4],"counts":[1,1]},"positive":{"indices":[2,3],"counts":[1,1]}}},"_metric_names_hash":"b23939f78dc5f649","temporality":"delta"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"exemplars-generic.otel-default","require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"data_stream":{"type":"exemplars","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metric_name":"metric.foo","filtered_attributes":{"thread.id":42},"trace_id":"0102030405060708090a0b0c0d0e0f10","span_id":"0102030405060708","value":10.0,"temporality":"delta"}`),
			},
		}

		require.Eventually(t, func() bool { return rec.NumItems() >= 2 }, 15*time.Second, 10*time.Millisecond)
		assertItemRequests(t, expected, rec.Items(), false)
	})

	t.Run("publishes exemplars for histogram when mode is otel and ES >= 9.6.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.6.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		require.NoError(t,
			featuregate.GlobalRegistry().Set("exporter.elasticsearch.Exemplars", true),
			"error setting exemplar feature flag",
		)
		t.Cleanup(func() {
			_ = featuregate.GlobalRegistry().Set(
				"exporter.elasticsearch.Exemplars", false,
			)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		h := m.SetEmptyHistogram()
		h.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := h.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1, 2, 3})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})

		e := dp.Exemplars().AppendEmpty()
		e.SetDoubleValue(10)
		e.SetTraceID(pcommon.TraceID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10})
		e.SetSpanID(pcommon.SpanID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
		e.FilteredAttributes().PutInt("thread.id", 42)

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})

		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"exponential_histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"data_stream":{"type":"metrics","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metrics":{"metric.foo":{"scale":38,"positive":{"indices":[-274877906945,160793267838,363368827853,435671174782],"counts":[1,2,3,4]}}},"_metric_names_hash":"b23939f78dc5f649","temporality":"delta"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"exemplars-generic.otel-default","require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"data_stream":{"type":"exemplars","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metric_name":"metric.foo","filtered_attributes":{"thread.id":42},"trace_id":"0102030405060708090a0b0c0d0e0f10","span_id":"0102030405060708","value":10.0,"temporality":"delta"}`),
			},
		}

		require.Eventually(t, func() bool { return rec.NumItems() >= 2 }, 15*time.Second, 10*time.Millisecond)
		assertItemRequests(t, expected, rec.Items(), false)
	})

	t.Run("publishes exemplars for histogram with cumulative temporality when mode is otel and ES >= 9.6.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.6.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		require.NoError(t,
			featuregate.GlobalRegistry().Set("exporter.elasticsearch.Exemplars", true),
			"error setting exemplar feature flag",
		)
		t.Cleanup(func() {
			_ = featuregate.GlobalRegistry().Set(
				"exporter.elasticsearch.Exemplars", false,
			)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		h := m.SetEmptyHistogram()
		h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := h.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1, 2, 3})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})

		e := dp.Exemplars().AppendEmpty()
		e.SetDoubleValue(10)
		e.SetTraceID(pcommon.TraceID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10})
		e.SetSpanID(pcommon.SpanID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
		e.FilteredAttributes().PutInt("thread.id", 42)

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})

		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"exponential_histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"data_stream":{"type":"metrics","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metrics":{"metric.foo":{"scale":38,"positive":{"indices":[-274877906945,160793267838,363368827853,435671174782],"counts":[1,2,3,4]}}},"_metric_names_hash":"b23939f78dc5f649","temporality":"cumulative"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"exemplars-generic.otel-default","require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"data_stream":{"type":"exemplars","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metric_name":"metric.foo","filtered_attributes":{"thread.id":42},"trace_id":"0102030405060708090a0b0c0d0e0f10","span_id":"0102030405060708","value":10.0,"temporality":"cumulative"}`),
			},
		}

		require.Eventually(t, func() bool { return rec.NumItems() >= 2 }, 15*time.Second, 10*time.Millisecond)
		assertItemRequests(t, expected, rec.Items(), false)
	})

	t.Run("publish metric unit as dynamic template params when ES version >= 9.3.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.3.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		m.SetUnit("1")
		h := m.SetEmptyHistogram()
		h.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := h.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1, 2, 3})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})

		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action: []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"histogram"},"dynamic_template_params":{"metrics.metric.foo":{"unit":"1"}},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"unit":"1","temporality":"delta","data_stream":{"type":"metrics","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metrics":{"metric.foo":{"counts":[1,2,3,4],"values":[0.5,
 1.5,2.5,3.0]}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}

		require.Eventually(t, func() bool { return rec.NumItems() >= 1 }, 15*time.Second, 10*time.Millisecond)
		assertItemRequests(t, expected, rec.Items(), false)
	})

	t.Run("omit dynamic template params when ES version < 9.3.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.2.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		m.SetUnit("1")
		h := m.SetEmptyHistogram()
		h.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := h.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1, 2, 3})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})

		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action: []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"unit":"1","temporality":"delta","data_stream":{"type":"metrics","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metrics":{"metric.foo":{"counts":[1,2,3,4],"values":[0.5,
 1.5,2.5,3.0]}},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
		}

		require.Eventually(t, func() bool { return rec.NumItems() >= 1 }, 15*time.Second, 10*time.Millisecond)
		assertItemRequests(t, expected, rec.Items(), false)
	})

	t.Run("exemplars for histogram are dropped when mode is otel and ES < 9.6.0", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.5.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		sm := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		m := sm.Metrics().AppendEmpty()
		m.SetName("metric.foo")
		h := m.SetEmptyHistogram()
		h.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp := h.DataPoints().AppendEmpty()
		dp.ExplicitBounds().FromRaw([]float64{1, 2, 3})
		dp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})

		e := dp.Exemplars().AppendEmpty()
		e.SetDoubleValue(10)
		e.SetTraceID(pcommon.TraceID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10})
		e.SetSpanID(pcommon.SpanID{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
		e.FilteredAttributes().PutInt("thread.id", 42)

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		rec.WaitItems(1)
		require.NoError(t, exporter.Shutdown(t.Context()))

		items := rec.items()
		require.Len(t, items, 1)
		assert.Contains(t, string(items[0].Action), "metrics-generic.otel-default")
		assert.NotContains(t, string(items[0].Action), "exemplars-")
	})

	t.Run("Valueless Number datapoint is dropped for gauge metric", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.4.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter, ct := newTestMetricsExporterWithTelemetry(t, server.URL)
		metrics := pmetric.NewMetrics()
		resourceMetric := metrics.ResourceMetrics().AppendEmpty()
		scopeMetric := resourceMetric.ScopeMetrics().AppendEmpty()

		gaugeMetric := scopeMetric.Metrics().AppendEmpty()
		gaugeMetric.SetName("valueless gauge")
		gaugeDp := gaugeMetric.SetEmptyGauge().DataPoints().AppendEmpty()
		gaugeDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(0, 0)))

		gm := scopeMetric.Metrics().AppendEmpty()
		gm.SetName("gauge")
		gdp := gm.SetEmptyGauge().DataPoints().AppendEmpty()
		gdp.SetDoubleValue(10)
		gdp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(0, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		err := exporter.ConsumeMetrics(ctx, metrics)
		require.NoError(t, err)

		rec.WaitItems(1)
		metadatatest.AssertEqualElasticsearchDatapointsDropped(t, ct,
			[]metricdata.DataPoint[int64]{
				{
					Value:      1,
					Attributes: attribute.NewSet(attribute.String("error.type", "number_value_missing")),
				},
			}, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
	})

	t.Run("Valueless Number datapoint is dropped for sum metric", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServerWithVersion(t, "9.4.0", func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter, ct := newTestMetricsExporterWithTelemetry(t, server.URL)
		metrics := pmetric.NewMetrics()
		resourceMetric := metrics.ResourceMetrics().AppendEmpty()
		scopeMetric := resourceMetric.ScopeMetrics().AppendEmpty()

		sumMetric := scopeMetric.Metrics().AppendEmpty()
		sumMetric.SetName("valueless sum")
		sumDp := sumMetric.SetEmptySum().DataPoints().AppendEmpty()
		sumDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(0, 0)))

		sm := scopeMetric.Metrics().AppendEmpty()
		sm.SetName("sum")
		smDp := sm.SetEmptySum().DataPoints().AppendEmpty()
		smDp.SetDoubleValue(10)
		smDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(0, 0)))

		ctx := client.NewContext(t.Context(), client.Info{
			Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
		})
		err := exporter.ConsumeMetrics(ctx, metrics)
		require.NoError(t, err)

		rec.WaitItems(1)
		metadatatest.AssertEqualElasticsearchDatapointsDropped(t, ct,
			[]metricdata.DataPoint[int64]{
				{
					Value:      1,
					Attributes: attribute.NewSet(attribute.String("error.type", "number_value_missing")),
				},
			}, metricdatatest.IgnoreTimestamp(), metricdatatest.IgnoreExemplars())
	})

	t.Run("publish histogram cumulative temporality", func(t *testing.T) {
		server := newESTestServer(t, func(_ []itemRequest) ([]itemResponse, error) {
			require.Fail(t, "unexpected request")
			return nil, nil
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeA := resourceMetrics.ScopeMetrics().AppendEmpty()
		metricSlice := scopeA.Metrics()
		fooMetric := metricSlice.AppendEmpty()
		fooMetric.SetName("metric.foo")
		fooHistogram := fooMetric.SetEmptyHistogram()
		fooHistogram.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		fooDps := fooHistogram.DataPoints()
		fooDp := fooDps.AppendEmpty()
		fooDp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		fooDp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		err := exporter.ConsumeMetrics(ctx, metrics)
		assert.NoError(t, err)
	})

	t.Run("publish exponential histogram cumulative temporality", func(t *testing.T) {
		server := newESTestServer(t, func(_ []itemRequest) ([]itemResponse, error) {
			require.Fail(t, "unexpected request")
			return nil, nil
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeA := resourceMetrics.ScopeMetrics().AppendEmpty()
		metricSlice := scopeA.Metrics()
		fooMetric := metricSlice.AppendEmpty()
		fooMetric.SetName("metric.foo")
		fooHistogram := fooMetric.SetEmptyExponentialHistogram()
		fooHistogram.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		fooDps := fooHistogram.DataPoints()
		fooDp := fooDps.AppendEmpty()
		fooDp.SetZeroCount(2)
		fooDp.Positive().SetOffset(1)
		fooDp.Positive().BucketCounts().FromRaw([]uint64{0, 1, 1, 0})

		fooDp.Negative().SetOffset(1)
		fooDp.Negative().BucketCounts().FromRaw([]uint64{1, 0, 0, 1})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		err := exporter.ConsumeMetrics(ctx, metrics)
		assert.NoError(t, err)
	})

	t.Run("publish only valid data points", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeA := resourceMetrics.ScopeMetrics().AppendEmpty()
		metricSlice := scopeA.Metrics()
		fooMetric := metricSlice.AppendEmpty()
		fooMetric.SetName("metric.foo")
		fooHistogram := fooMetric.SetEmptyHistogram()
		fooHistogram.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		fooDps := fooHistogram.DataPoints()
		fooDp := fooDps.AppendEmpty()
		fooDp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		fooDp.BucketCounts().FromRaw([]uint64{})
		fooOtherDp := fooDps.AppendEmpty()
		fooOtherDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		fooOtherDp.ExplicitBounds().FromRaw([]float64{4.0, 5.0, 6.0})
		fooOtherDp.BucketCounts().FromRaw([]uint64{4, 5, 6, 7})
		barMetric := metricSlice.AppendEmpty()
		barMetric.SetName("metric.bar")
		barDps := barMetric.SetEmptySum().DataPoints()
		barDp := barDps.AppendEmpty()
		barDp.SetDoubleValue(math.Inf(1))
		barOtherDp := barDps.AppendEmpty()
		barOtherDp.SetDoubleValue(1.0)

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		err := exporter.ConsumeMetrics(ctx, metrics)
		assert.NoError(t, err)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.bar":"double_metrics","metric.foo":"histogram_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"bar":1.0}}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"histogram_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T01:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"counts":[4,5,6,7],"values":[2.0,4.5,5.5,6.0]}}}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("otel mode", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeA := resourceMetrics.ScopeMetrics().AppendEmpty()
		metricSlice := scopeA.Metrics()
		fooMetric := metricSlice.AppendEmpty()
		fooMetric.SetName("metric.foo")
		fooHistogram := fooMetric.SetEmptyHistogram()
		fooHistogram.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		fooDps := fooHistogram.DataPoints()
		fooDp := fooDps.AppendEmpty()
		fooDp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		fooDp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})
		fooOtherDp := fooDps.AppendEmpty()
		fooOtherDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		fooOtherDp.ExplicitBounds().FromRaw([]float64{4.0, 5.0, 6.0})
		fooOtherDp.BucketCounts().FromRaw([]uint64{4, 5, 6, 7})

		sumMonotonicCumulative := metricSlice.AppendEmpty()
		sumMonotonicCumulative.SetName("metric.sum.monotonic.cumulative")
		sumMonotonicCumulative.SetEmptySum()
		sumMonotonicCumulative.Sum().SetIsMonotonic(true)
		sumMonotonicCumulative.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp := sumMonotonicCumulative.Sum().DataPoints().AppendEmpty()
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Unix(7200, 0)))
		dp.SetDoubleValue(1.5)

		sumMonotonicDelta := metricSlice.AppendEmpty()
		sumMonotonicDelta.SetName("metric.sum.monotonic.delta")
		sumMonotonicDelta.SetEmptySum()
		sumMonotonicDelta.Sum().SetIsMonotonic(true)
		sumMonotonicDelta.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp = sumMonotonicDelta.Sum().DataPoints().AppendEmpty()
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Unix(7200, 0)))
		dp.SetDoubleValue(2.5)

		sumCumulative := metricSlice.AppendEmpty()
		sumCumulative.SetName("metric.sum.nonmonotonic.cumulative")
		sumCumulative.SetEmptySum()
		sumCumulative.Sum().SetIsMonotonic(false)
		sumCumulative.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		dp = sumCumulative.Sum().DataPoints().AppendEmpty()
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Unix(7200, 0)))
		dp.SetDoubleValue(3.5)

		sumDelta := metricSlice.AppendEmpty()
		sumDelta.SetName("metric.sum.nonmonotonic.delta")
		sumDelta.SetEmptySum()
		sumDelta.Sum().SetIsMonotonic(false)
		sumDelta.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		dp = sumDelta.Sum().DataPoints().AppendEmpty()
		dp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		dp.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Unix(7200, 0)))
		dp.SetDoubleValue(4.5)

		summaryMetric := metricSlice.AppendEmpty()
		summaryMetric.SetName("metric.summary")
		summaryDps := summaryMetric.SetEmptySummary().DataPoints()
		summaryDp := summaryDps.AppendEmpty()
		summaryDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3*3600, 0)))
		summaryDp.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Unix(3*3600, 0)))
		summaryDp.SetCount(1)
		summaryDp.SetSum(1.5)

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"temporality":"delta","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"metrics":{"metric.foo":{"counts":[1,2,3,4],"values":[0.5,1.5,2.5,3.0]}},"resource":{},"scope":{},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.foo":"histogram"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"temporality":"delta","data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"metrics":{"metric.foo":{"counts":[4,5,6,7],"values":[2.0,4.5,5.5,6.0]}},"resource":{},"scope":{},"_metric_names_hash":"b23939f78dc5f649"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.sum.nonmonotonic.cumulative":"gauge_double","metrics.metric.sum.monotonic.cumulative":"counter_double"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"start_timestamp":7200000,"temporality":"cumulative","data_stream":{"type":"metrics","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metrics":{"metric.sum.monotonic.cumulative":1.5,"metric.sum.nonmonotonic.cumulative":3.5},"_metric_names_hash":"a757cad313d6acd8"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.sum.monotonic.delta":"counter_double","metrics.metric.sum.nonmonotonic.delta":"gauge_double"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"start_timestamp":7200000,"temporality":"delta","data_stream":{"type":"metrics","dataset":"generic.otel","namespace":"default"},"resource":{},"scope":{},"metrics":{"metric.sum.monotonic.delta":2.5,"metric.sum.nonmonotonic.delta":4.5},"_metric_names_hash":"3204edb887eb7588"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.metric.summary":"summary"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":10800000,"data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"metrics":{"metric.summary":{"sum":1.5,"value_count":1}},"resource":{},"scope":{},"start_timestamp":10800000,"_metric_names_hash":"2f30c89222c9d308"}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("otel mode attribute", func(t *testing.T) {
		for _, tc := range []struct {
			name string

			recordAttrs   map[string]any
			scopeAttrs    map[string]any
			resourceAttrs map[string]any

			wantRecordAttrs   string
			wantScopeAttrs    string
			wantResourceAttrs string
		}{
			{
				name: "slice value",
				recordAttrs: map[string]any{
					"some.record.attribute": []string{"foo", "bar"},
				},
				scopeAttrs: map[string]any{
					"some.scope.attribute": []string{"foo", "bar"},
				},
				resourceAttrs: map[string]any{
					"some.resource.attribute": []string{"foo", "bar"},
				},
				wantRecordAttrs:   `{"some.record.attribute":["foo","bar"]}`,
				wantScopeAttrs:    `{"some.scope.attribute":["foo","bar"]}`,
				wantResourceAttrs: `{"some.resource.attribute":["foo","bar"]}`,
			},
			{
				name: "key prefix conflict",
				recordAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				scopeAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				resourceAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				wantRecordAttrs:   `{"a":"a","a.b":"a.b"}`,
				wantScopeAttrs:    `{"a":"a","a.b":"a.b"}`,
				wantResourceAttrs: `{"a":"a","a.b":"a.b"}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				exporter := newTestMetricsExporter(t, server.URL)
				ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
				mustSendMetricsWithCtx(ctx, t, exporter, newMetricsWithAttributes(tc.recordAttrs, tc.scopeAttrs, tc.resourceAttrs))
				rec.WaitItems(1)

				assert.Len(t, rec.Items(), 1)
				doc := rec.Items()[0].Document
				assert.JSONEq(t, tc.wantRecordAttrs, gjson.GetBytes(doc, `attributes`).Raw)
				assert.JSONEq(t, tc.wantScopeAttrs, gjson.GetBytes(doc, `scope.attributes`).Raw)
				assert.JSONEq(t, tc.wantResourceAttrs, gjson.GetBytes(doc, `resource.attributes`).Raw)
			})
		}
	})

	t.Run("otel mode _doc_count hint", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)
		metrics := pmetric.NewMetrics()
		resourceMetric := metrics.ResourceMetrics().AppendEmpty()
		scopeMetric := resourceMetric.ScopeMetrics().AppendEmpty()

		sumMetric := scopeMetric.Metrics().AppendEmpty()
		sumMetric.SetName("sum")
		sumDP := sumMetric.SetEmptySum().DataPoints().AppendEmpty()
		sumDP.SetIntValue(0)

		summaryMetric := scopeMetric.Metrics().AppendEmpty()
		summaryMetric.SetName("summary")
		summaryDP := summaryMetric.SetEmptySummary().DataPoints().AppendEmpty()
		summaryDP.SetSum(1)
		summaryDP.SetCount(10)
		fillAttributeMap(summaryDP.Attributes(), map[string]any{
			"elasticsearch.mapping.hints": []string{"_doc_count"},
		})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.sum":"gauge_long","metrics.summary":"summary"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"_doc_count":10,"data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"metrics":{"sum":0,"summary":{"sum":1.0,"value_count":10}},"resource":{},"scope":{},"_metric_names_hash":"e446964dc8337bbb"}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("ecs mode _doc_count hint", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)
		metrics := pmetric.NewMetrics()
		resourceMetric := metrics.ResourceMetrics().AppendEmpty()
		scopeMetric := resourceMetric.ScopeMetrics().AppendEmpty()

		gaugeMetric := scopeMetric.Metrics().AppendEmpty()
		gaugeMetric.SetName("ecs.gauge")
		gaugeDp := gaugeMetric.SetEmptyGauge().DataPoints().AppendEmpty()
		gaugeDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(0, 0)))
		gaugeDp.SetDoubleValue(2.5)
		fillAttributeMap(gaugeDp.Attributes(), map[string]any{
			"elasticsearch.mapping.hints": []string{"_doc_count"},
		})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		docs := rec.WaitItems(1)
		require.Len(t, docs, 1)
		doc := docs[0].Document
		docCount := gjson.GetBytes(doc, "_doc_count")
		require.True(t, docCount.Exists(), "ECS mode document should include _doc_count when hint is set")
		assert.Equal(t, uint64(1), docCount.Uint(), "_doc_count value")
	})

	t.Run("otel mode aggregate_metric_double hint", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetric := metrics.ResourceMetrics().AppendEmpty()
		scopeMetric := resourceMetric.ScopeMetrics().AppendEmpty()

		histogramMetric := scopeMetric.Metrics().AppendEmpty()
		histogramMetric.SetName("histogram.summary")
		fooHistogram := histogramMetric.SetEmptyHistogram()
		fooHistogram.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		fooDp := fooHistogram.DataPoints().AppendEmpty()
		fooDp.SetSum(1)
		fooDp.SetCount(10)
		fillAttributeMap(fooDp.Attributes(), map[string]any{
			"elasticsearch.mapping.hints": []string{"_doc_count", "aggregate_metric_double"},
		})

		exphistogramMetric := scopeMetric.Metrics().AppendEmpty()
		exphistogramMetric.SetName("exphistogram.summary")
		fooExpHistogram := exphistogramMetric.SetEmptyExponentialHistogram()
		fooExpHistogram.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		fooExpDp := fooExpHistogram.DataPoints().AppendEmpty()
		fooExpDp.SetTimestamp(pcommon.Timestamp(time.Hour))
		fooExpDp.SetSum(1)
		fooExpDp.SetCount(10)
		fillAttributeMap(fooExpDp.Attributes(), map[string]any{
			"elasticsearch.mapping.hints": []string{"_doc_count", "aggregate_metric_double"},
		})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.histogram.summary":"summary"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"temporality":"delta","_doc_count":10,"data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"attributes":{},"metrics":{"histogram.summary":{"sum":1.0,"value_count":10}},"resource":{},"scope":{},"_metric_names_hash":"fcd1d6737d725996"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.exphistogram.summary":"summary"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":3600000,"temporality":"delta","_doc_count":10,"data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"attributes":{},"metrics":{"exphistogram.summary":{"sum":1.0,"value_count":10}},"resource":{},"scope":{},"_metric_names_hash":"6a10ca190ae63c5"}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("otel mode metric name conflict", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetric := metrics.ResourceMetrics().AppendEmpty()
		scopeMetric := resourceMetric.ScopeMetrics().AppendEmpty()

		fooBarMetric := scopeMetric.Metrics().AppendEmpty()
		fooBarMetric.SetName("foo.bar")
		fooBarMetric.SetEmptySum().DataPoints().AppendEmpty().SetIntValue(0)

		fooMetric := scopeMetric.Metrics().AppendEmpty()
		fooMetric.SetName("foo")
		fooMetric.SetEmptySum().DataPoints().AppendEmpty().SetIntValue(0)

		fooBarBazMetric := scopeMetric.Metrics().AppendEmpty()
		fooBarBazMetric.SetName("foo.bar.baz")
		fooBarBazMetric.SetEmptySum().DataPoints().AppendEmpty().SetIntValue(0)

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic.otel-default","dynamic_templates":{"metrics.foo.bar":"gauge_long","metrics.foo":"gauge_long","metrics.foo.bar.baz":"gauge_long"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":0,"data_stream":{"dataset":"generic.otel","namespace":"default","type":"metrics"},"metrics":{"foo":0,"foo.bar":0,"foo.bar.baz":0},"resource":{},"scope":{},"_metric_names_hash":"9c732a69b35274fe"}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("publish summary", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeA := resourceMetrics.ScopeMetrics().AppendEmpty()
		metricSlice := scopeA.Metrics()
		fooMetric := metricSlice.AppendEmpty()
		fooMetric.SetName("metric.foo")
		fooDps := fooMetric.SetEmptySummary().DataPoints()
		fooDp := fooDps.AppendEmpty()
		fooDp.SetSum(1.5)
		fooDp.SetCount(1)
		fooOtherDp := fooDps.AppendEmpty()
		fooOtherDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		fooOtherDp.SetSum(2)
		fooOtherDp.SetCount(3)

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"summary_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"sum":1.5,"value_count":1}}}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"metric.foo":"summary_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T01:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"metric":{"foo":{"sum":2.0,"value_count":3}}}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("ecs mode document with only invalid data points sends action without dynamic_templates", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		ts := pcommon.NewTimestampFromTime(time.Unix(0, 0))
		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeMetrics := resourceMetrics.ScopeMetrics().AppendEmpty()
		metricSlice := scopeMetrics.Metrics()

		// Gauge with NaN causes Value() to return error; no attribute or dynamic template is added.
		invalidGauge := metricSlice.AppendEmpty()
		invalidGauge.SetName("invalid.gauge")
		invalidDp := invalidGauge.SetEmptyGauge().DataPoints().AppendEmpty()
		invalidDp.SetTimestamp(ts)
		invalidDp.SetDoubleValue(math.NaN())

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		docs := rec.WaitItems(1)
		require.Len(t, docs, 1)
		// Action must not contain dynamic_templates (or have empty map); document has no metric fields.
		var actionMap map[string]any
		require.NoError(t, json.Unmarshal(docs[0].Action, &actionMap))
		create, ok := actionMap["create"].(map[string]any)
		require.True(t, ok)
		_, hasDynamicTemplates := create["dynamic_templates"]
		assert.False(t, hasDynamicTemplates, "action should omit dynamic_templates when no metrics are valid")
		assert.JSONEq(t,
			`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"}}`,
			string(docs[0].Document),
		)
	})

	t.Run("ecs mode histogram summary gauge counter with dynamic_templates", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		ts := pcommon.NewTimestampFromTime(time.Unix(0, 0))
		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		scopeMetrics := resourceMetrics.ScopeMetrics().AppendEmpty()
		metricSlice := scopeMetrics.Metrics()

		gaugeMetric := metricSlice.AppendEmpty()
		gaugeMetric.SetName("ecs.gauge")
		gaugeDp := gaugeMetric.SetEmptyGauge().DataPoints().AppendEmpty()
		gaugeDp.SetTimestamp(ts)
		gaugeDp.SetDoubleValue(1.0)

		counterMetric := metricSlice.AppendEmpty()
		counterMetric.SetName("ecs.counter")
		counterMetric.SetEmptySum().SetIsMonotonic(true)
		counterMetric.Sum().SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		counterDp := counterMetric.Sum().DataPoints().AppendEmpty()
		counterDp.SetTimestamp(ts)
		counterDp.SetDoubleValue(2.0)

		histogramMetric := metricSlice.AppendEmpty()
		histogramMetric.SetName("ecs.histogram")
		histogram := histogramMetric.SetEmptyHistogram()
		histogram.SetAggregationTemporality(pmetric.AggregationTemporalityDelta)
		histogramDp := histogram.DataPoints().AppendEmpty()
		histogramDp.SetTimestamp(ts)
		histogramDp.ExplicitBounds().FromRaw([]float64{1.0, 2.0, 3.0})
		histogramDp.BucketCounts().FromRaw([]uint64{1, 2, 3, 4})

		summaryMetric := metricSlice.AppendEmpty()
		summaryMetric.SetName("ecs.summary")
		summaryDp := summaryMetric.SetEmptySummary().DataPoints().AppendEmpty()
		summaryDp.SetTimestamp(ts)
		summaryDp.SetSum(5.0)
		summaryDp.SetCount(10)

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"ecs.counter":"double_metrics","ecs.gauge":"double_metrics","ecs.histogram":"histogram_metrics","ecs.summary":"summary_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"ecs":{"counter":2.0,"gauge":1.0,"histogram":{"counts":[1,2,3,4],"values":[0.5,1.5,2.5,3.0]},"summary":{"sum":5.0,"value_count":10}}}`),
			},
		}
		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("drops data points with _noindex mapping hint", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		scope := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
		metric := scope.Metrics().AppendEmpty()
		metric.SetName("sum")
		sum := metric.SetEmptySum().DataPoints()

		noindex := sum.AppendEmpty()
		noindex.SetIntValue(1)
		noindex.Attributes().PutStr("series", "dropped")
		noindex.Attributes().PutEmptySlice(elasticsearch.MappingHintsAttrKey).AppendEmpty().SetStr(string(elasticsearch.HintNoIndex))

		kept := sum.AppendEmpty()
		kept.SetIntValue(2)
		kept.Attributes().PutStr("series", "kept")

		mustSendMetrics(t, exporter, metrics)
		rec.WaitItems(1)
		require.NoError(t, exporter.Shutdown(t.Context()))

		items := rec.Items()
		require.Len(t, items, 1, "noindex datapoint should be skipped; only the kept series should index")
		assert.Equal(t, "kept", gjson.GetBytes(items[0].Document, "attributes.series").Str)
	})
}

func TestExporterMetrics_Grouping(t *testing.T) {
	{
		addToMetricSlice := func(metricSlice pmetric.MetricSlice) {
			fooMetric := metricSlice.AppendEmpty()
			fooMetric.SetName("metric.foo")
			fooDps := fooMetric.SetEmptyGauge().DataPoints()
			fooDp := fooDps.AppendEmpty()
			fooDp.SetIntValue(1)
			fooOtherDp := fooDps.AppendEmpty()
			fillAttributeMap(fooOtherDp.Attributes(), map[string]any{
				"dp.attribute": "dp.attribute.value",
			})
			fooOtherDp.SetDoubleValue(1.0)

			barMetric := metricSlice.AppendEmpty()
			barMetric.SetName("metric.bar")
			barDps := barMetric.SetEmptyGauge().DataPoints()
			barDp := barDps.AppendEmpty() // dp without attribute
			barDp.SetDoubleValue(1.0)
			barOtherDp := barDps.AppendEmpty()
			fillAttributeMap(barOtherDp.Attributes(), map[string]any{
				"dp.attribute": "dp.attribute.value",
			})
			barOtherDp.SetDoubleValue(1.0)
			barOtherIndexDp := barDps.AppendEmpty()
			fillAttributeMap(barOtherIndexDp.Attributes(), map[string]any{
				"dp.attribute":                    "dp.attribute.value",
				elasticsearch.DataStreamNamespace: "bar",
			})
			barOtherIndexDp.SetDoubleValue(1.0)

			bazMetric := metricSlice.AppendEmpty()
			bazMetric.SetName("metric.baz")
			bazDps := bazMetric.SetEmptyGauge().DataPoints()
			bazDp := bazDps.AppendEmpty()
			bazDp.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0))) // dp with different timestamp
			bazDp.SetDoubleValue(1.0)
		}

		metrics := pmetric.NewMetrics()
		resourceA := metrics.ResourceMetrics().AppendEmpty()
		resourceA.SetSchemaUrl("http://example.com/resource_schema")
		fillAttributeMap(resourceA.Resource().Attributes(), map[string]any{
			elasticsearch.DataStreamNamespace: "resource.namespace",
		})
		scopeAA := resourceA.ScopeMetrics().AppendEmpty()
		addToMetricSlice(scopeAA.Metrics())

		scopeAB := resourceA.ScopeMetrics().AppendEmpty()
		fillAttributeMap(scopeAB.Scope().Attributes(), map[string]any{
			elasticsearch.DataStreamDataset: "scope.ab", // routes to a different index and should not be grouped together
		})
		scopeAB.SetSchemaUrl("http://example.com/scope_schema")
		addToMetricSlice(scopeAB.Metrics())

		scopeAC := resourceA.ScopeMetrics().AppendEmpty()
		fillAttributeMap(scopeAC.Scope().Attributes(), map[string]any{
			// ecs: scope attributes are ignored, and duplicates are dropped silently.
			// otel: scope attributes are dimensions and should result in a separate group.
			"some.scope.attribute": "scope.ac",
		})
		addToMetricSlice(scopeAC.Metrics())

		resourceB := metrics.ResourceMetrics().AppendEmpty()
		fillAttributeMap(resourceB.Resource().Attributes(), map[string]any{
			"my.resource": "resource.b",
		})
		scopeBA := resourceB.ScopeMetrics().AppendEmpty()
		addToMetricSlice(scopeBA.Metrics())

		scopeBB := resourceB.ScopeMetrics().AppendEmpty()
		scopeBB.Scope().SetName("scope.bb")
		addToMetricSlice(scopeBB.Metrics())

		// identical resource
		resourceAnotherB := metrics.ResourceMetrics().AppendEmpty()
		fillAttributeMap(resourceAnotherB.Resource().Attributes(), map[string]any{
			"my.resource": "resource.b",
		})
		addToMetricSlice(resourceAnotherB.ScopeMetrics().AppendEmpty().Metrics())

		assertDocsInIndices := func(t *testing.T, wantDocsPerIndex map[string]int, rec *bulkRecorder) {
			var sum int
			for _, v := range wantDocsPerIndex {
				sum += v
			}
			rec.WaitItems(sum)

			actualDocsPerIndex := make(map[string]int)
			for _, item := range rec.Items() {
				idx := gjson.GetBytes(item.Action, "create._index")
				actualDocsPerIndex[idx.String()]++
			}
			assert.Equal(t, wantDocsPerIndex, actualDocsPerIndex)
		}

		t.Run("ecs", func(t *testing.T) {
			rec := newBulkRecorder()
			server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
				rec.Record(docs)
				return itemsAllOK(docs)
			})

			exporter := newTestMetricsExporter(t, server.URL)
			ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
			mustSendMetricsWithCtx(ctx, t, exporter, metrics)

			assertDocsInIndices(t, map[string]int{
				"metrics-generic-bar":                 2, // AA, BA
				"metrics-generic-resource.namespace":  3,
				"metrics-scope.ab-bar":                1,
				"metrics-scope.ab-resource.namespace": 3,
				"metrics-generic-default":             3,
			}, rec)
		})

		t.Run("otel", func(t *testing.T) {
			rec := newBulkRecorder()
			server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
				rec.Record(docs)
				return itemsAllOK(docs)
			})

			exporter := newTestMetricsExporter(t, server.URL)
			ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
			mustSendMetricsWithCtx(ctx, t, exporter, metrics)

			assertDocsInIndices(t, map[string]int{
				"metrics-generic.otel-bar":                 4, // AA->bar, AC->bar, BA->bar, BB->bar
				"metrics-generic.otel-resource.namespace":  6, // AA, AC
				"metrics-scope.ab.otel-bar":                1, // AB->bar
				"metrics-scope.ab.otel-resource.namespace": 3, // AB
				"metrics-generic.otel-default":             6, // BA, BB
			}, rec)

			type resourceScope struct {
				resource attribute.Distinct
				scope    attribute.Distinct
			}

			resourceScopeGroupings := make(map[resourceScope]int)
			for _, item := range rec.Items() {
				resource := gjson.GetBytes(item.Document, "resource")
				require.True(t, resource.Exists())
				scope := gjson.GetBytes(item.Document, "scope")
				require.True(t, scope.Exists())
				rs := resourceScope{
					resource: mapToDistinct(resource.Value().(map[string]any)),
					scope:    mapToDistinct(scope.Value().(map[string]any)),
				}
				resourceScopeGroupings[rs]++
			}

			assert.Equal(t, map[resourceScope]int{
				{
					// AA
					resource: mapToDistinct(map[string]any{
						"schema_url": "http://example.com/resource_schema",
					}),
					scope: mapToDistinct(nil),
				}: 4,
				{
					// AB
					resource: mapToDistinct(map[string]any{
						"schema_url": "http://example.com/resource_schema",
					}),
					scope: mapToDistinct(map[string]any{
						"schema_url": "http://example.com/scope_schema",
					}),
				}: 4,
				{
					// AC
					resource: mapToDistinct(map[string]any{
						"schema_url": "http://example.com/resource_schema",
					}),
					scope: mapToDistinct(map[string]any{
						"attributes": map[string]any{"some.scope.attribute": "scope.ac"},
					}),
				}: 4,
				{
					// BA
					resource: mapToDistinct(map[string]any{
						"attributes": map[string]any{"my.resource": "resource.b"},
					}),
					scope: mapToDistinct(nil),
				}: 4,
				{
					// BB
					resource: mapToDistinct(map[string]any{
						"attributes": map[string]any{"my.resource": "resource.b"},
					}),
					scope: mapToDistinct(map[string]any{
						"name": "scope.bb",
					}),
				}: 4,
			}, resourceScopeGroupings)
		})
	}

	type kv struct {
		k, v string
	}

	// addMetric adds a new metric with name `name` and data point attributes `dpAttrs` to MetricSlice `slice`.
	addMetric := func(slice pmetric.MetricSlice, name string, dpAttrs []kv) {
		metric := slice.AppendEmpty()
		metric.SetName(name)
		dp := metric.SetEmptySum().DataPoints().AppendEmpty()
		dp.SetDoubleValue(1)
		for _, kv := range dpAttrs {
			dp.Attributes().PutStr(kv.k, kv.v)
		}
	}

	t.Run("ecs dp attribute overwrites resource attribute", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestMetricsExporter(t, server.URL)

		metrics := pmetric.NewMetrics()
		resource := metrics.ResourceMetrics().AppendEmpty()
		resource.Resource().Attributes().PutStr("a", "b")
		scope := resource.ScopeMetrics().AppendEmpty()

		// a=c overwrites a=b in resource attribute
		addMetric(scope.Metrics(), "foo", []kv{{k: "a", v: "c"}})

		// no attribute, should still serialize as a=b
		addMetric(scope.Metrics(), "bar", nil)

		// a=b overwrites a=b in resource attribute
		addMetric(scope.Metrics(), "baz", []kv{{k: "a", v: "b"}})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})})
		mustSendMetricsWithCtx(ctx, t, exporter, metrics)
		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"foo":"double_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"foo":1.0,"a":"c"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"metrics-generic-default","dynamic_templates":{"bar":"double_metrics","baz":"double_metrics"},"require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"1970-01-01T00:00:00.000000000Z","data_stream":{"dataset":"generic","namespace":"default","type":"metrics"},"bar":1.0,"baz":1.0,"a":"b"}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("unordered attributes", func(t *testing.T) {
		// Test equal attributes but in a different order. Metrics should be grouped together.
		for _, mode := range []string{"ecs", "otel"} {
			t.Run(mode, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				exporter := newTestMetricsExporter(t, server.URL)

				metrics := pmetric.NewMetrics()
				resourceA := metrics.ResourceMetrics().AppendEmpty()
				resourceA.Resource().Attributes().PutStr("a", "a")
				resourceA.Resource().Attributes().PutStr("b", "b")
				scopeA := resourceA.ScopeMetrics().AppendEmpty()
				scopeA.Scope().Attributes().PutStr("c", "c")
				scopeA.Scope().Attributes().PutStr("d", "d")

				addMetric(scopeA.Metrics(), "a_foo", []kv{
					{"e", "e"},
					{"f", "f"},
				})

				addMetric(scopeA.Metrics(), "a_bar", []kv{
					{"f", "f"},
					{"e", "e"},
				})

				resourceB := metrics.ResourceMetrics().AppendEmpty()
				resourceB.Resource().Attributes().PutStr("b", "b")
				resourceB.Resource().Attributes().PutStr("a", "a")
				scopeB := resourceB.ScopeMetrics().AppendEmpty()
				scopeB.Scope().Attributes().PutStr("d", "d")
				scopeB.Scope().Attributes().PutStr("c", "c")

				addMetric(scopeB.Metrics(), "b_foo", []kv{
					{"e", "e"},
					{"f", "f"},
				})

				addMetric(scopeB.Metrics(), "b_bar", []kv{
					{"f", "f"},
					{"e", "e"},
				})

				mustSendMetrics(t, exporter, metrics)

				rec.WaitItems(1)
				assert.Len(t, rec.Items(), 1)
				// Sanity check that all metrics are included
				assert.Contains(t, string(rec.Items()[0].Document), "a_foo")
				assert.Contains(t, string(rec.Items()[0].Document), "a_bar")
				assert.Contains(t, string(rec.Items()[0].Document), "b_foo")
				assert.Contains(t, string(rec.Items()[0].Document), "b_bar")
			})
		}
	})

	t.Run("mapping hints excluded from grouping", func(t *testing.T) {
		// Test that data points with different mapping hints are grouped together
		// since elasticsearch.mapping.hints should be excluded from the hash.
		for _, mode := range []string{"ecs", "otel"} {
			t.Run(mode, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				testMetricsExporter := newTestMetricsExporter(t, server.URL)
				ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {mode}})})

				metrics := pmetric.NewMetrics()
				resource := metrics.ResourceMetrics().AppendEmpty()
				scope := resource.ScopeMetrics().AppendEmpty()

				// Metric with mapping hints
				fooMetric := scope.Metrics().AppendEmpty()
				fooMetric.SetName("metric.foo")
				fooDp := fooMetric.SetEmptyGauge().DataPoints().AppendEmpty()
				fooDp.SetDoubleValue(1.0)
				hints := fooDp.Attributes().PutEmptySlice(elasticsearch.MappingHintsAttrKey)
				hints.AppendEmpty().SetStr(string(elasticsearch.HintAggregateMetricDouble))

				// Metric without mapping hints - should be grouped with the above
				barMetric := scope.Metrics().AppendEmpty()
				barMetric.SetName("metric.bar")
				barDp := barMetric.SetEmptyGauge().DataPoints().AppendEmpty()
				barDp.SetDoubleValue(2.0)

				// Metric with different mapping hints - should still be grouped
				bazMetric := scope.Metrics().AppendEmpty()
				bazMetric.SetName("metric.baz")
				bazDp := bazMetric.SetEmptyGauge().DataPoints().AppendEmpty()
				bazDp.SetDoubleValue(3.0)
				bazHints := bazDp.Attributes().PutEmptySlice(elasticsearch.MappingHintsAttrKey)
				bazHints.AppendEmpty().SetStr(string(elasticsearch.HintDocCount))

				mustSendMetricsWithCtx(ctx, t, testMetricsExporter, metrics)

				rec.WaitItems(1)
				assert.Len(t, rec.Items(), 1)
				// Sanity check that all metrics are included in a single document
				// ECS mode uses short names (foo, bar, baz), OTel mode uses full names (metric.foo, etc.)
				doc := string(rec.Items()[0].Document)
				assert.Contains(t, doc, "foo")
				assert.Contains(t, doc, "bar")
				assert.Contains(t, doc, "baz")
			})
		}
	})
}

func mapToDistinct(m map[string]any) attribute.Distinct {
	var kvs []attribute.KeyValue
	for k, v := range m {
		switch v := v.(type) {
		case string:
			kvs = append(kvs, attribute.String(k, v))
		case map[string]any:
			for subk, v := range v {
				kvs = append(kvs, attribute.String(k+"."+subk, v.(string)))
			}
		default:
			panic("aiee!")
		}
	}
	set := attribute.NewSet(kvs...)
	return set.Equivalent()
}

func TestExporterTraces(t *testing.T) {
	t.Run("publish with success", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL)
		mustSendSpans(t, exporter, ptrace.NewSpan())
		mustSendSpans(t, exporter, ptrace.NewSpan())

		rec.WaitItems(2)
	})

	t.Run("publish with ecs mapping mode sets require_data_stream", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL)
		traces := newTracesWithAttributes(nil, nil, nil)
		ctx := client.NewContext(
			t.Context(),
			client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}})},
		)
		mustSendTracesWithCtx(ctx, t, exporter, traces)

		docs := rec.WaitItems(1)
		assert.JSONEq(t, `{"create":{"_index":"traces-generic-default","require_data_stream":true}}`, string(docs[0].Action))
	})

	t.Run("publish with elasticsearch.index", func(t *testing.T) {
		rec := newBulkRecorder()
		index := "someindex"
		eventIndex := "some-event-index"

		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL)

		traces := newTracesWithAttributes(
			map[string]any{
				"elasticsearch.index": index,
			},
			map[string]any{
				"elasticsearch.index": "ignored",
			},
			map[string]any{
				"elasticsearch.index": "ignored",
			},
		)
		event := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().AppendEmpty()
		event.Attributes().PutStr("elasticsearch.index", eventIndex)
		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		mustSendTracesWithCtx(ctx, t, exporter, traces)

		docs := rec.WaitItems(2)
		doc := docs[0]
		assert.Equal(t, index, actionJSONToIndex(t, doc.Action))
		assert.JSONEq(t, `{}`, gjson.GetBytes(doc.Document, `attributes`).Raw)
		eventDoc := docs[1]
		assert.Equal(t, eventIndex, actionJSONToIndex(t, eventDoc.Action))
		assert.JSONEq(t, `{}`, gjson.GetBytes(eventDoc.Document, `attributes`).Raw)
	})

	t.Run("publish with dynamic index, data_stream", func(t *testing.T) {
		rec := newBulkRecorder()

		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)

			expected := "traces-span.dataset.____________-default"
			assert.Equal(t, expected, actionJSONToIndex(t, docs[0].Action))

			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL)

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"none"}})})

		mustSendTracesWithCtx(ctx, t, exporter, newTracesWithAttributes(
			map[string]any{
				elasticsearch.DataStreamDataset: "span.dataset.\\/*?\"<>| ,#:",
			},
			nil,
			map[string]any{
				elasticsearch.DataStreamDataset: "resource.dataset",
			},
		))

		rec.WaitItems(1)
	})

	t.Run("publish with logstash format index, default traces index", func(t *testing.T) {
		var defaultCfg Config

		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)

			assert.Contains(t, actionJSONToIndex(t, docs[0].Action), defaultCfg.TracesIndex)

			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL, func(cfg *Config) {
			cfg.LogstashFormat.Enabled = true
			defaultCfg = *cfg
		})

		mustSendTraces(t, exporter, newTracesWithAttributes(nil, nil, nil))

		rec.WaitItems(1)
	})

	t.Run("publish with logstash format index", func(t *testing.T) {
		index := "someindex"

		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)

			assert.Contains(t, actionJSONToIndex(t, docs[0].Action), index)

			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL, func(cfg *Config) {
			cfg.LogstashFormat.Enabled = true
		})

		mustSendTraces(t, exporter, newTracesWithAttributes(
			map[string]any{
				"elasticsearch.index": index,
			},
			nil,
			nil,
		))
		rec.WaitItems(1)
	})

	t.Run("otel mode", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL)

		traces := ptrace.NewTraces()
		resourceSpans := traces.ResourceSpans()
		rs := resourceSpans.AppendEmpty()

		span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		span.SetName("name")
		span.SetTraceID(pcommon.NewTraceIDEmpty())
		span.SetSpanID(pcommon.NewSpanIDEmpty())
		span.SetFlags(1)
		span.SetDroppedAttributesCount(2)
		span.SetDroppedEventsCount(3)
		span.SetDroppedLinksCount(4)
		span.TraceState().FromRaw("foo")
		span.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Unix(3600, 0)))
		span.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Unix(7200, 0)))

		event := span.Events().AppendEmpty()
		event.SetName("exception")
		event.Attributes().PutStr("event.attr.foo", "event.attr.bar")
		event.SetDroppedAttributesCount(1)

		scopeAttr := span.Attributes()
		fillAttributeMap(scopeAttr, map[string]any{
			"attr.foo": "attr.bar",
		})

		resAttr := rs.Resource().Attributes()
		fillAttributeMap(resAttr, map[string]any{
			"resource.foo": "resource.bar",
		})

		spanLink := span.Links().AppendEmpty()
		spanLink.SetTraceID([16]byte{1})
		spanLink.SetSpanID([8]byte{1})
		spanLink.SetFlags(10)
		spanLink.SetDroppedAttributesCount(11)
		spanLink.TraceState().FromRaw("bar")
		fillAttributeMap(spanLink.Attributes(), map[string]any{
			"link.attr.foo": "link.attr.bar",
		})

		ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
		mustSendTracesWithCtx(ctx, t, exporter, traces)

		expected := []itemRequest{
			{
				Action:   []byte(`{"create":{"_index":"traces-generic.otel-default","require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"3600000.0","attributes":{"attr.foo":"attr.bar"},"data_stream":{"dataset":"generic.otel","namespace":"default","type":"traces"},"dropped_attributes_count":2,"dropped_events_count":3,"dropped_links_count":4,"duration":3600000000000,"kind":"Unspecified","links":[{"attributes":{"link.attr.foo":"link.attr.bar"},"dropped_attributes_count":11,"span_id":"0100000000000000","trace_id":"01000000000000000000000000000000","trace_state":"bar"}],"name":"name","resource":{"attributes":{"resource.foo":"resource.bar"}},"scope":{},"status":{},"trace_state":"foo"}`),
			},
			{
				Action:   []byte(`{"create":{"_index":"logs-generic.otel-default","require_data_stream":true}}`),
				Document: []byte(`{"@timestamp":"0.0","event_name":"exception","attributes":{"event.attr.foo":"event.attr.bar","event.name":"exception"},"event_name":"exception","data_stream":{"dataset":"generic.otel","namespace":"default","type":"logs"},"dropped_attributes_count":1,"resource":{"attributes":{"resource.foo":"resource.bar"}},"scope":{}}`),
			},
		}

		assertRecordedItems(t, expected, rec, false)
	})

	t.Run("otel mode span event routing", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			config         func(cfg *Config)
			spanEventAttrs map[string]any
			wantIndex      string
		}{
			{
				name:      "default",
				wantIndex: "logs-generic.otel-default",
			},
			{
				name: "static index config",
				config: func(cfg *Config) {
					cfg.LogsIndex = "someindex"
					cfg.MetricsIndex = "ignored"
					cfg.TracesIndex = "ignored"
				},
				wantIndex: "someindex",
			},
			{
				name: "dynamic elasticsearch.index",
				spanEventAttrs: map[string]any{
					"elasticsearch.index": "someindex",
				},
				wantIndex: "someindex",
			},
			{
				name: "dynamic data_stream.*",
				spanEventAttrs: map[string]any{
					"data_stream.dataset":   "foo",
					"data_stream.namespace": "bar",
				},
				wantIndex: "logs-foo.otel-bar",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				configs := []func(cfg *Config){}
				if tc.config != nil {
					configs = append(configs, tc.config)
				}

				exporter := newTestTracesExporter(t, server.URL, configs...)

				traces := newTracesWithAttributes(nil, nil, nil)
				spanEvent := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().AppendEmpty()
				spanEvent.SetName("some_event_name")
				fillAttributeMap(spanEvent.Attributes(), tc.spanEventAttrs)
				ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
				mustSendTracesWithCtx(ctx, t, exporter, traces)

				rec.WaitItems(2)
				var spanEventDocs []itemRequest
				for _, doc := range rec.Items() {
					if result := gjson.GetBytes(doc.Document, "event_name"); result.Raw != "" {
						spanEventDocs = append(spanEventDocs, doc)
					}
				}
				require.Len(t, spanEventDocs, 1)
				assert.Equal(t, tc.wantIndex, gjson.GetBytes(spanEventDocs[0].Action, "create._index").Str)
			})
		}
	})

	t.Run("otel mode attribute", func(t *testing.T) {
		for _, tc := range []struct {
			name string

			recordAttrs   map[string]any
			scopeAttrs    map[string]any
			resourceAttrs map[string]any

			wantRecordAttrs   string
			wantScopeAttrs    string
			wantResourceAttrs string
		}{
			{
				name: "slice value",
				recordAttrs: map[string]any{
					"some.record.attribute": []string{"foo", "bar"},
				},
				scopeAttrs: map[string]any{
					"some.scope.attribute": []string{"foo", "bar"},
				},
				resourceAttrs: map[string]any{
					"some.resource.attribute": []string{"foo", "bar"},
				},
				wantRecordAttrs:   `{"some.record.attribute":["foo","bar"]}`,
				wantScopeAttrs:    `{"some.scope.attribute":["foo","bar"]}`,
				wantResourceAttrs: `{"some.resource.attribute":["foo","bar"]}`,
			},
			{
				name: "key prefix conflict",
				recordAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				scopeAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				resourceAttrs: map[string]any{
					"a":   "a",
					"a.b": "a.b",
				},
				wantRecordAttrs:   `{"a":"a","a.b":"a.b"}`,
				wantScopeAttrs:    `{"a":"a","a.b":"a.b"}`,
				wantResourceAttrs: `{"a":"a","a.b":"a.b"}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				exporter := newTestTracesExporter(t, server.URL)

				traces := newTracesWithAttributes(tc.recordAttrs, tc.scopeAttrs, tc.resourceAttrs)
				spanEventAttrs := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().AppendEmpty().Attributes()
				fillAttributeMap(spanEventAttrs, tc.recordAttrs)
				ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}})})
				mustSendTracesWithCtx(ctx, t, exporter, traces)

				rec.WaitItems(2)

				assert.Len(t, rec.Items(), 2)
				for _, item := range rec.Items() {
					doc := item.Document
					assert.JSONEq(t, tc.wantRecordAttrs, gjson.GetBytes(doc, `attributes`).Raw)
					assert.JSONEq(t, tc.wantScopeAttrs, gjson.GetBytes(doc, `scope.attributes`).Raw)
					assert.JSONEq(t, tc.wantResourceAttrs, gjson.GetBytes(doc, `resource.attributes`).Raw)
				}
			})
		}
	})

	t.Run("publish spans with dynamic id", func(t *testing.T) {
		t.Parallel()
		exampleDocID := "example-doc-id-123"
		tableTests := []struct {
			name          string
			expectedDocID string // "" means the document ID will not be set
			spanAttrs     map[string]any
		}{
			{
				name:          "missing document id attribute should not set _id",
				expectedDocID: "",
			},
			{
				name:          "empty document id attribute should not set _id",
				expectedDocID: "",
				spanAttrs: map[string]any{
					elasticsearch.DocumentIDAttributeName: "",
				},
			},
			{
				name:          "valid document id attribute should set _id",
				expectedDocID: exampleDocID,
				spanAttrs: map[string]any{
					elasticsearch.DocumentIDAttributeName: exampleDocID,
				},
			},
		}

		for _, tt := range tableTests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)

					if tt.expectedDocID == "" {
						assert.NotContains(t, string(docs[0].Action), "_id", "expected _id to not be set")
					} else {
						assert.Equal(t, tt.expectedDocID, actionJSONToID(t, docs[0].Action), "expected _id to be set")
					}

					// Ensure the document id attribute is removed from the final document.
					assert.NotContains(t, string(docs[0].Document), elasticsearch.DocumentIDAttributeName, "expected document id attribute to be removed")
					return itemsAllOK(docs)
				})

				exporter := newTestTracesExporter(t, server.URL, func(cfg *Config) {
					cfg.TracesDynamicID.Enabled = true
				})
				traces := newTracesWithAttributes(
					tt.spanAttrs,
					map[string]any{
						"elastic.mapping.mode": "otel",
					},
					map[string]any{},
				)
				mustSendTraces(t, exporter, traces)

				rec.WaitItems(1)
			})
		}
	})

	t.Run("publish span events with dynamic id", func(t *testing.T) {
		t.Parallel()
		exampleDocID := "span-event-doc-id-456"
		tableTests := []struct {
			name          string
			expectedDocID string
			eventAttrs    map[string]any
		}{
			{
				name:          "missing document id attribute should not set _id",
				expectedDocID: "",
			},
			{
				name:          "empty document id attribute should not set _id",
				expectedDocID: "",
				eventAttrs: map[string]any{
					elasticsearch.DocumentIDAttributeName: "",
				},
			},
			{
				name:          "span event attributes",
				expectedDocID: exampleDocID,
				eventAttrs: map[string]any{
					elasticsearch.DocumentIDAttributeName: exampleDocID,
				},
			},
		}

		for _, tt := range tableTests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				exporter := newTestTracesExporter(t, server.URL, func(cfg *Config) {
					cfg.TracesDynamicID.Enabled = true
				})
				traces := newTracesWithAttributes(
					map[string]any{},
					map[string]any{
						"elastic.mapping.mode": "otel",
					},
					map[string]any{},
				)
				spanEvent := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().AppendEmpty()
				spanEvent.SetName("test_event")
				fillAttributeMap(spanEvent.Attributes(), tt.eventAttrs)
				mustSendTraces(t, exporter, traces)

				// Wait for both span and span event
				rec.WaitItems(2)

				// Find the span event document
				var spanEventDoc *itemRequest
				for _, doc := range rec.Items() {
					if result := gjson.GetBytes(doc.Document, "event_name"); result.Raw != "" {
						spanEventDoc = &doc
						break
					}
				}

				require.NotNil(t, spanEventDoc, "span event document should be present")

				if tt.expectedDocID == "" {
					assert.NotContains(t, string(spanEventDoc.Action), "_id", "expected _id to not be set")
				} else {
					assert.Equal(t, tt.expectedDocID, actionJSONToID(t, spanEventDoc.Action), "expected _id to be set")
				}

				// Ensure the document id attribute is removed from the final document.
				assert.NotContains(t, string(spanEventDoc.Document), elasticsearch.DocumentIDAttributeName, "expected document id attribute to be removed")
			})
		}
	})

	t.Run("traces dynamic id disabled ignores document_id attribute on span", func(t *testing.T) {
		t.Parallel()
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			assert.NotContains(t, string(docs[0].Action), "_id", "_id must not be set when TracesDynamicID is disabled")
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL, func(cfg *Config) {
			cfg.TracesDynamicID.Enabled = false
		})
		traces := newTracesWithAttributes(
			map[string]any{elasticsearch.DocumentIDAttributeName: "should-be-ignored"},
			nil, nil,
		)
		mustSendTraces(t, exporter, traces)
		rec.WaitItems(1)
	})

	t.Run("traces dynamic id disabled ignores document_id attribute on span event", func(t *testing.T) {
		t.Parallel()
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			// Two items expected: 1 span + 1 span event. Neither should carry _id.
			for _, doc := range docs {
				assert.NotContains(t, string(doc.Action), "_id", "_id must not be set when TracesDynamicID is disabled")
			}
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL, func(cfg *Config) {
			cfg.TracesDynamicID.Enabled = false
		})
		traces := ptrace.NewTraces()
		span := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		span.SetName("parent")
		event := span.Events().AppendEmpty()
		event.SetName("evt")
		event.Attributes().PutStr(elasticsearch.DocumentIDAttributeName, "should-be-ignored")
		mustSendTraces(t, exporter, traces)
		rec.WaitItems(2)
	})

	t.Run("publish with dynamic id in ecs mode", func(t *testing.T) {
		t.Parallel()
		// Test that spans respect dynamic document IDs in ECS mode.
		// Span events are extracted as separate documents; the DocumentIDAttributeName
		// on the event is ignored (ECS span event IDs are not user-controlled).
		exampleDocID := "ecs-span-doc-id-789"

		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL, func(cfg *Config) {
			cfg.TracesDynamicID.Enabled = true
		})

		traces := newTracesWithAttributes(
			map[string]any{
				elasticsearch.DocumentIDAttributeName: exampleDocID,
			},
			map[string]any{
				"elastic.mapping.mode": "ecs",
			},
			map[string]any{},
		)

		// Add a span event with its own document ID attribute (should be ignored in ECS mode)
		spanEvent := traces.ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Events().AppendEmpty()
		spanEvent.SetName("test_event_ecs")
		spanEvent.Attributes().PutStr(elasticsearch.DocumentIDAttributeName, "should-be-ignored")

		mustSendTraces(t, exporter, traces)

		// In ECS mode, span events are extracted as separate log documents,
		// so we expect 2 documents: the span and the span event.
		rec.WaitItems(2)
		docs := rec.Items()
		require.Len(t, docs, 2, "should have 2 documents: span and span event in ECS mode")

		// Verify the span document has the correct _id
		assert.Equal(t, exampleDocID, actionJSONToID(t, docs[0].Action), "span should have dynamic _id")

		// Verify the document ID attribute is removed from the span
		assert.NotContains(t, string(docs[0].Document), elasticsearch.DocumentIDAttributeName, "document id attribute should be removed")
	})

	t.Run("drops spans with _noindex mapping hint", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL)

		traces := ptrace.NewTraces()
		scope := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
		noindex := scope.Spans().AppendEmpty()
		noindex.SetName("dropped")
		noindex.Attributes().PutEmptySlice(elasticsearch.MappingHintsAttrKey).AppendEmpty().SetStr(string(elasticsearch.HintNoIndex))
		kept := scope.Spans().AppendEmpty()
		kept.SetName("kept")

		mustSendTraces(t, exporter, traces)
		rec.WaitItems(1)
		require.NoError(t, exporter.Shutdown(t.Context()))

		items := rec.Items()
		require.Len(t, items, 1, "only the non-noindex span should reach the bulk indexer")
		assert.Equal(t, "kept", gjson.GetBytes(items[0].Document, "name").Str)
	})

	t.Run("drops span events with _noindex mapping hint", func(t *testing.T) {
		rec := newBulkRecorder()
		server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
			rec.Record(docs)
			return itemsAllOK(docs)
		})

		exporter := newTestTracesExporter(t, server.URL)

		traces := ptrace.NewTraces()
		span := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		span.SetName("parent")
		noindex := span.Events().AppendEmpty()
		noindex.SetName("dropped-event")
		noindex.Attributes().PutEmptySlice(elasticsearch.MappingHintsAttrKey).AppendEmpty().SetStr(string(elasticsearch.HintNoIndex))
		span.Events().AppendEmpty().SetName("kept-event")

		mustSendTraces(t, exporter, traces)
		// One span doc + one (non-noindex) span event doc = 2 items expected.
		rec.WaitItems(2)
		require.NoError(t, exporter.Shutdown(t.Context()))

		items := rec.Items()
		require.Len(t, items, 2, "noindex span event should be skipped; one span + one event expected")
	})
}

func TestExporter_DynamicMappingMode(t *testing.T) {
	otelContext := client.NewContext(t.Context(), client.Info{
		Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel"}}),
	})
	ecsContext := client.NewContext(t.Context(), client.Info{
		Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"ecs"}}),
	})
	noneContext := client.NewContext(t.Context(), client.Info{
		Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"none"}}),
	})
	multipleModesContext := client.NewContext(t.Context(), client.Info{
		Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {"otel", "ecs"}}),
	})

	defaultScope := pcommon.NewInstrumentationScope()
	ecsScope := pcommon.NewInstrumentationScope()
	ecsScope.Attributes().PutStr("elastic.mapping.mode", "ecs")
	bodymapScope := pcommon.NewInstrumentationScope()
	bodymapScope.Attributes().PutStr("elastic.mapping.mode", "bodymap")

	createLogs := func(scopes ...pcommon.InstrumentationScope) plog.Logs {
		logs := plog.NewLogs()
		resourceLog := logs.ResourceLogs().AppendEmpty()
		resourceLog.Resource().Attributes().PutStr("k", "v")
		for _, scope := range scopes {
			scopeLog := resourceLog.ScopeLogs().AppendEmpty()
			scope.CopyTo(scopeLog.Scope())
			scopeLog.LogRecords().AppendEmpty()
		}
		logs.MarkReadOnly()
		return logs
	}

	createMetrics := func(scopes ...pcommon.InstrumentationScope) pmetric.Metrics {
		metrics := pmetric.NewMetrics()
		resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
		resourceMetrics.Resource().Attributes().PutStr("k", "v")
		for _, scope := range scopes {
			scopeMetrics := resourceMetrics.ScopeMetrics().AppendEmpty()
			scope.CopyTo(scopeMetrics.Scope())
			metric := scopeMetrics.Metrics().AppendEmpty()
			metric.SetName("metric.foo")
			metric.SetEmptySum().DataPoints().AppendEmpty().SetIntValue(123)
		}
		metrics.MarkReadOnly()
		return metrics
	}

	createTraces := func(scopes ...pcommon.InstrumentationScope) ptrace.Traces {
		traces := ptrace.NewTraces()
		resourceSpans := traces.ResourceSpans().AppendEmpty()
		resourceSpans.Resource().Attributes().PutStr("k", "v")
		for _, scope := range scopes {
			scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()
			scope.CopyTo(scopeSpans.Scope())
			scopeSpans.Spans().AppendEmpty()
		}
		traces.MarkReadOnly()
		return traces
	}

	// sortItemRequests sorts by _index, so we get consistent ordering for
	// the different scopes below. This is necessary since bulk requests
	// are produced concurrently for each mapping mode.
	sortItemRequests := func(items []itemRequest) {
		sort.Slice(items, func(i, j int) bool {
			return gjson.GetBytes(items[i].Action, "create._index").Str <
				gjson.GetBytes(items[j].Action, "create._index").Str
		})
	}

	setAllowedMappingModes := func(cfg *Config) {
		cfg.Mapping.AllowedModes = []string{"ecs", "otel"}
	}

	type checkFunc func(_ *testing.T, doc []byte, signal string)
	checkOTelResource := func(t *testing.T, doc []byte, _ string) {
		t.Helper()
		assert.JSONEq(t, `{"k":"v"}`, gjson.GetBytes(doc, `resource.attributes`).Raw)
	}
	checkECSResource := func(t *testing.T, doc []byte, _ string) {
		t.Helper()
		assert.Equal(t, "v", gjson.GetBytes(doc, "k").Str)
	}

	testcases := []struct {
		name      string
		ctx       context.Context
		scopes    []pcommon.InstrumentationScope
		checks    []checkFunc
		expectErr string
	}{{
		name:   "otel",
		ctx:    otelContext,
		scopes: []pcommon.InstrumentationScope{defaultScope},
		checks: []checkFunc{checkOTelResource},
	}, {
		name:   "ecs",
		ctx:    ecsContext,
		scopes: []pcommon.InstrumentationScope{defaultScope},
		checks: []checkFunc{checkECSResource},
	}, {
		name:      "none",
		ctx:       noneContext,
		scopes:    []pcommon.InstrumentationScope{defaultScope},
		expectErr: `Permanent error: invalid context mapping mode: unsupported mapping mode "none", expected one of ["ecs" "otel"]`,
	}, {
		name:      "multiple modes",
		ctx:       multipleModesContext,
		scopes:    []pcommon.InstrumentationScope{defaultScope},
		expectErr: `Permanent error: expected one value for client metadata key "x-elastic-mapping-mode", got 2`,
	}, {
		name:   "ecs_scope",
		ctx:    t.Context(),
		scopes: []pcommon.InstrumentationScope{ecsScope},
		checks: []checkFunc{checkECSResource},
	}, {
		name:   "mixed_scopes",
		ctx:    t.Context(),
		scopes: []pcommon.InstrumentationScope{ecsScope, defaultScope},
		checks: []checkFunc{checkECSResource, checkOTelResource},
	}, {
		name:      "bodymap_scope",
		ctx:       otelContext, // scope overrides context
		scopes:    []pcommon.InstrumentationScope{bodymapScope},
		expectErr: `Permanent error: invalid scope mapping mode: unsupported mapping mode "bodymap", expected one of ["ecs" "otel"]`,
	}}

	t.Run("logs", func(t *testing.T) {
		for _, tc := range testcases {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				logs := createLogs(tc.scopes...)
				exporter := newTestLogsExporter(t, server.URL, setAllowedMappingModes, func(cfg *Config) {
					// Set wait_for_result to be true so that errors are reported directly via Consume*
					cfg.QueueBatchConfig.Get().WaitForResult = true
				})
				err := exporter.ConsumeLogs(tc.ctx, logs)
				if tc.expectErr != "" {
					require.EqualError(t, err, tc.expectErr)
					return
				}
				require.NoError(t, err)
				items := rec.WaitItems(len(tc.scopes))
				sortItemRequests(items)
				for i, item := range items {
					tc.checks[i](t, item.Document, "logs")
				}
			})
		}
	})
	t.Run("metrics", func(t *testing.T) {
		for _, tc := range testcases {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				metrics := createMetrics(tc.scopes...)
				exporter := newTestMetricsExporter(t, server.URL, setAllowedMappingModes, func(cfg *Config) {
					// Set wait_for_result to be true so that errors are reported directly via Consume*
					cfg.QueueBatchConfig.Get().WaitForResult = true
				})
				err := exporter.ConsumeMetrics(tc.ctx, metrics)
				if tc.expectErr != "" {
					require.EqualError(t, err, tc.expectErr)
					return
				}
				require.NoError(t, err)
				items := rec.WaitItems(len(tc.scopes))
				sortItemRequests(items)
				for i, item := range items {
					tc.checks[i](t, item.Document, "metrics")
				}
			})
		}
	})
	t.Run("profiles", func(t *testing.T) {
		// Just verify that the metadata is picked up and invalid modes are rejected.
		exporter := newTestProfilesExporter(t, "https://testing.invalid", setAllowedMappingModes, func(cfg *Config) {
			// Set wait_for_result to be true so that errors are reported directly via Consume*
			cfg.QueueBatchConfig.Get().WaitForResult = true
		})
		err := exporter.ConsumeProfiles(noneContext, pprofile.NewProfiles())
		assert.EqualError(t, err,
			`Permanent error: invalid context mapping mode: unsupported mapping mode "none", expected one of ["ecs" "otel"]`,
		)

		err = exporter.ConsumeProfiles(multipleModesContext, pprofile.NewProfiles())
		assert.EqualError(t, err,
			`Permanent error: expected one value for client metadata key "x-elastic-mapping-mode", got 2`,
		)
	})
	t.Run("traces", func(t *testing.T) {
		for _, tc := range testcases {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				traces := createTraces(tc.scopes...)
				exporter := newTestTracesExporter(t, server.URL, setAllowedMappingModes, func(cfg *Config) {
					// Set wait_for_result to be true so that errors are reported directly via Consume*
					cfg.QueueBatchConfig.Get().WaitForResult = true
				})
				err := exporter.ConsumeTraces(tc.ctx, traces)
				if tc.expectErr != "" {
					require.EqualError(t, err, tc.expectErr)
					return
				}
				require.NoError(t, err)
				items := rec.WaitItems(len(tc.scopes))
				sortItemRequests(items)
				for i, item := range items {
					tc.checks[i](t, item.Document, "traces")
				}
			})
		}
	})
	t.Run("default mode from allowed modes", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			allowedModes []string
			check        checkFunc
		}{
			{
				name:         "first allowed mode if otel not included",
				allowedModes: []string{"ecs", "raw"},
				check:        checkECSResource,
			},
			{
				name:         "otel if otel is included",
				allowedModes: []string{"raw", "ecs", "otel"},
				check:        checkOTelResource,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				traces := createTraces(defaultScope)
				exporter := newTestTracesExporter(t, server.URL, func(cfg *Config) {
					cfg.Mapping.AllowedModes = tc.allowedModes
				})
				mustSendTraces(t, exporter, traces)

				docs := rec.WaitItems(1)
				tc.check(t, docs[0].Document, "traces")
			})
		}
	})
}

// TestExporterAuth verifies that the Elasticsearch exporter supports
// confighttp.ClientConfig.Auth.
func TestExporterAuth(t *testing.T) {
	done := make(chan struct{}, 1)
	testauthID := component.NewID(component.MustNewType("authtest"))
	exporter := newUnstartedTestLogsExporter(t, "http://testing.invalid", func(cfg *Config) {
		cfg.ClientConfig.Auth = configoptional.Some(configauth.Config{AuthenticatorID: testauthID})
	})
	err := exporter.Start(t.Context(), &mockHost{
		extensions: map[component.ID]component.Component{
			testauthID: newMockAuthClient(func(*http.Request) (*http.Response, error) {
				select {
				case done <- struct{}{}:
				default:
				}
				return nil, errors.New("nope")
			}),
		},
	})
	require.NoError(t, err)
	defer func() {
		require.NoError(t, exporter.Shutdown(t.Context()))
	}()

	mustSendLogRecords(t, exporter, plog.NewLogRecord())
	<-done
}

func TestExporterBatcher(t *testing.T) {
	var requests []*http.Request
	testauthID := component.NewID(component.MustNewType("authtest"))
	exporter := newUnstartedTestLogsExporter(t, "http://testing.invalid", func(cfg *Config) {
		cfg.QueueBatchConfig.GetOrInsertDefault()
		cfg.QueueBatchConfig.Get().WaitForResult = true
		batch := cfg.QueueBatchConfig.Get().Batch.GetOrInsertDefault()
		batch.FlushTimeout = 200 * time.Millisecond
		batch.Sizer = exporterhelper.RequestSizerTypeItems
		batch.MinSize = 8192
		batch.MaxSize = 10000
		cfg.ClientConfig.Auth = configoptional.Some(configauth.Config{AuthenticatorID: testauthID})
		cfg.Retry.Enabled = false
	})
	err := exporter.Start(t.Context(), &mockHost{
		extensions: map[component.ID]component.Component{
			testauthID: newMockAuthClient(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/" {
					return nil, errors.New("nope")
				}
				requests = append(requests, req)
				return nil, errors.New("nope")
			}),
		},
	})
	require.NoError(t, err)
	defer func() {
		require.NoError(t, exporter.Shutdown(t.Context()))
	}()

	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
	scopeLogs.LogRecords().AppendEmpty().Body().SetStr("log record body")

	type key struct{}
	_ = exporter.ConsumeLogs(context.WithValue(t.Context(), key{}, "value1"), logs)
	_ = exporter.ConsumeLogs(context.WithValue(t.Context(), key{}, "value2"), logs)
	require.Len(t, requests, 2) // flushed immediately by Consume

	assert.Equal(t, "value1", requests[0].Context().Value(key{}))
	assert.Equal(t, "value2", requests[1].Context().Value(key{}))
}

func TestExporterSendingQueueContextPropogation(t *testing.T) {
	testCtxKey := component.NewID(component.MustNewType("testctxkey"))
	metadata := client.NewMetadata(map[string][]string{
		"key_1": {"val_1"},
		"key_2": {"val_2"},
	})
	configSetupFn := func(cfg *Config) {
		cfg.MetadataKeys = slices.Collect(metadata.Keys())
		cfg.ClientConfig.Auth = configoptional.Some(configauth.Config{
			AuthenticatorID: testCtxKey,
		})
		// Configure sending queue with batching enabled. Batching configuration are
		// kept such that test can simulate batching and the batch matures on age.
		cfg.QueueBatchConfig.Get().WaitForResult = false
		cfg.QueueBatchConfig.Get().BlockOnOverflow = true
		cfg.QueueBatchConfig.Get().QueueSize = 100 // big enough to accommodate all requests
		cfg.QueueBatchConfig.Get().NumConsumers = 10
		batchCfg := cfg.QueueBatchConfig.Get().Batch.GetOrInsertDefault()
		batchCfg.FlushTimeout = 100 * time.Millisecond
		batchCfg.Sizer = exporterhelper.RequestSizerTypeItems
		batchCfg.MinSize = 100 // big enough to accommodate all requests
		batchCfg.MaxSize = 1000
	}
	// assertMetadataPropagated asserts that every bulk request was sent with
	// the expected client metadata in its context.
	assertMetadataPropagated := func(t *testing.T, partitions *partitionRecorder, expected client.Metadata) {
		t.Helper()

		bulks := partitions.Bulks()
		require.NotEmpty(t, bulks)
		for _, bulk := range bulks {
			for k := range expected.Keys() {
				assert.Equal(t, expected.Get(k), bulk.metadata.Get(k))
			}
		}
	}

	t.Run("metrics", func(t *testing.T) {
		testHost, partitions, rec := newPartitioningTestHost(t, testCtxKey)
		exporter := newUnstartedTestMetricsExporter(t, "https://ignored", configSetupFn)
		require.NoError(t, exporter.Start(t.Context(), testHost))
		defer func() {
			require.NoError(t, exporter.Shutdown(t.Context()))
		}()

		sendMetrics := func(name string) {
			metrics := pmetric.NewMetrics()
			resourceMetric := metrics.ResourceMetrics().AppendEmpty()
			scopeMetric := resourceMetric.ScopeMetrics().AppendEmpty()
			fooBarMetric := scopeMetric.Metrics().AppendEmpty()
			fooBarMetric.SetName(name)
			fooBarMetric.SetEmptySum().DataPoints().AppendEmpty().SetIntValue(0)

			ctx := client.NewContext(t.Context(), client.Info{Metadata: metadata})
			mustSendMetricsWithCtx(ctx, t, exporter, metrics)
		}

		sendMetrics("foo.bar.1")
		sendMetrics("foo.bar.2")
		rec.WaitItems(1) // both metric should be within a single doc grouped together
		assertMetadataPropagated(t, partitions, metadata)
	})

	t.Run("logs", func(t *testing.T) {
		testHost, partitions, rec := newPartitioningTestHost(t, testCtxKey)
		exporter := newUnstartedTestLogsExporter(t, "https://ignored", configSetupFn)
		require.NoError(t, exporter.Start(t.Context(), testHost))
		defer func() {
			require.NoError(t, exporter.Shutdown(t.Context()))
		}()

		sendLogs := func(log string) {
			logs := plog.NewLogs()
			resourceLog := logs.ResourceLogs().AppendEmpty()
			scopeLog := resourceLog.ScopeLogs().AppendEmpty()
			fooBarLog := scopeLog.LogRecords().AppendEmpty()
			fooBarLog.Body().SetStr(log)

			ctx := client.NewContext(t.Context(), client.Info{Metadata: metadata})
			mustSendLogsWithCtx(ctx, t, exporter, logs)
		}

		sendLogs("log.1")
		sendLogs("log.2")
		rec.WaitItems(2) // 2 log documents are expected
		assertMetadataPropagated(t, partitions, metadata)
	})

	t.Run("traces", func(t *testing.T) {
		testHost, partitions, rec := newPartitioningTestHost(t, testCtxKey)
		exporter := newUnstartedTestTracesExporter(t, "https://ignored", configSetupFn)
		require.NoError(t, exporter.Start(t.Context(), testHost))
		defer func() {
			require.NoError(t, exporter.Shutdown(t.Context()))
		}()

		sendTraces := func(name string) {
			traces := ptrace.NewTraces()
			resourceSpan := traces.ResourceSpans().AppendEmpty()
			scopeSpan := resourceSpan.ScopeSpans().AppendEmpty()
			fooBarSpan := scopeSpan.Spans().AppendEmpty()
			fooBarSpan.SetName(name)

			ctx := client.NewContext(t.Context(), client.Info{Metadata: metadata})
			mustSendTracesWithCtx(ctx, t, exporter, traces)
		}

		sendTraces("span.1")
		sendTraces("span.2")
		rec.WaitItems(2) // 2 span documents are expected
		assertMetadataPropagated(t, partitions, metadata)
	})

	t.Run("profiles/ecs", func(t *testing.T) {
		testHost, partitions, rec := newPartitioningTestHost(t, testCtxKey)
		exporter := newUnstartedTestProfilesExporter(t, "https://ignored", configSetupFn, func(cfg *Config) {
			cfg.MetadataKeys = append(cfg.MetadataKeys, "x-elastic-mapping-mode")
		})
		require.NoError(t, exporter.Start(t.Context(), testHost))
		defer func() {
			require.NoError(t, exporter.Shutdown(t.Context()))
		}()

		ecsMetadata := client.NewMetadata(map[string][]string{
			"key_1":                  {"val_1"},
			"key_2":                  {"val_2"},
			"X-Elastic-Mapping-Mode": {"ecs"},
		})

		sendProfiles := func() {
			ctx := client.NewContext(t.Context(), client.Info{Metadata: ecsMetadata})
			mustSendProfilesWithCtx(ctx, t, exporter, basicProfiles())
		}

		sendProfiles()
		sendProfiles()
		rec.WaitItems(5) // 5 profile documents: StackTrace + Event + UnsymbolizedLeafFrame + UnsymbolizedExecutable (call 1) + Event (call 2)
		assertMetadataPropagated(t, partitions, ecsMetadata)
	})

	t.Run("profiles/otel", func(t *testing.T) {
		testHost, partitions, rec := newPartitioningTestHost(t, testCtxKey)
		exporter := newUnstartedTestProfilesExporter(t, "https://ignored", configSetupFn, func(cfg *Config) {
			cfg.MetadataKeys = append(cfg.MetadataKeys, "x-elastic-mapping-mode")
		})
		require.NoError(t, exporter.Start(t.Context(), testHost))
		defer func() {
			require.NoError(t, exporter.Shutdown(t.Context()))
		}()

		otelMetadata := client.NewMetadata(map[string][]string{
			"key_1":                  {"val_1"},
			"key_2":                  {"val_2"},
			"X-Elastic-Mapping-Mode": {"otel"},
		})

		sendProfiles := func() {
			ctx := client.NewContext(t.Context(), client.Info{Metadata: otelMetadata})
			mustSendProfilesWithCtx(ctx, t, exporter, basicProfiles())
		}

		sendProfiles()
		sendProfiles()
		rec.WaitItems(4) // 4 profile documents: StackTrace + Event + Host (call 1) + Event (call 2); StackTrace and Host deduped by LRU
		assertMetadataPropagated(t, partitions, otelMetadata)
	})
}

// partitionedBulk is a bulk request as seen by the HTTP client transport,
// together with the client metadata of the context it was sent with.
type partitionedBulk struct {
	metadata client.Metadata
	items    []itemRequest
}

// partitionRecorder records every bulk request sent by the exporter together
// with the client metadata found in the request context. It is installed as
// an auth extension, so that it observes the same context as a real
// authenticator would.
type partitionRecorder struct {
	mu    sync.Mutex
	bulks []partitionedBulk
}

// record records a bulk request with the given body. It is called from the
// HTTP client transport, so it returns an error instead of failing the test.
func (r *partitionRecorder) record(req *http.Request, body []byte) error {
	var reader io.Reader = bytes.NewReader(body)
	if req.Header.Get("Content-Encoding") == "gzip" {
		gzipReader, err := gzip.NewReader(reader)
		if err != nil {
			return fmt.Errorf("failed to decompress bulk request: %w", err)
		}
		defer gzipReader.Close()
		reader = gzipReader
	}

	var items []itemRequest
	dec := json.NewDecoder(reader)
	for dec.More() {
		var action, doc json.RawMessage
		if err := dec.Decode(&action); err != nil {
			return fmt.Errorf("failed to decode bulk action: %w", err)
		}
		if err := dec.Decode(&doc); err != nil {
			return fmt.Errorf("failed to decode bulk document: %w", err)
		}
		items = append(items, itemRequest{Action: action, Document: doc})
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.bulks = append(r.bulks, partitionedBulk{
		metadata: client.FromContext(req.Context()).Metadata,
		items:    items,
	})
	return nil
}

func (r *partitionRecorder) Bulks() []partitionedBulk {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.bulks)
}

// newPartitioningTestHost returns a host with an auth extension registered
// under authID. The extension records all bulk requests in the returned
// partitionRecorder and forwards them to a test Elasticsearch server. The
// returned bulkRecorder can be used to wait for documents to be indexed.
func newPartitioningTestHost(t *testing.T, authID component.ID) (component.Host, *partitionRecorder, *bulkRecorder) {
	t.Helper()

	rec := newBulkRecorder()
	server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
		rec.Record(docs)
		return itemsAllOK(docs)
	})
	esURL, err := url.Parse(server.URL)
	require.NoError(t, err)

	partitions := &partitionRecorder{}
	host := &mockHost{
		extensions: map[component.ID]component.Component{
			authID: newMockAuthClient(func(req *http.Request) (*http.Response, error) {
				out := req.Clone(req.Context())
				out.URL.Host = esURL.Host
				out.URL.Scheme = esURL.Scheme
				out.Host = ""
				if req.URL.Path == "/_bulk" {
					body, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					if err := partitions.record(req, body); err != nil {
						return nil, err
					}
					out.Body = io.NopCloser(bytes.NewReader(body))
				}
				return http.DefaultTransport.RoundTrip(out)
			}),
		},
	}
	return host, partitions, rec
}

// TestExporterPartitioning verifies that requests are partitioned by the
// configured metadata keys: documents received with different values of a
// partitioning key must never be sent in the same bulk request, documents
// with the same values are batched together, and each bulk request is sent
// with the client metadata of its partition.
func TestExporterPartitioning(t *testing.T) {
	const (
		docsPerTenant = 4
		tenantA       = "tenant-a"
		tenantB       = "tenant-b"
	)
	tenants := []string{tenantA, tenantB}
	authID := component.NewID(component.MustNewType("partitiontest"))

	// docTenant returns the value of the "tenant" resource attribute of an
	// encoded document, and the mapping mode that the document was encoded with.
	docTenant := func(doc []byte) (tenant, mappingMode string) {
		if v := gjson.GetBytes(doc, "resource.attributes.tenant"); v.Exists() {
			return v.Str, "otel"
		}
		return gjson.GetBytes(doc, "tenant").Str, "ecs"
	}

	type signal struct {
		name string
		// start creates and starts an exporter, and returns a function that
		// sends a single document that belongs to the given tenant.
		start func(t *testing.T, host component.Host, cfgFn func(*Config)) func(ctx context.Context, tenant string)
	}
	signals := []signal{{
		name: "logs",
		start: func(t *testing.T, host component.Host, cfgFn func(*Config)) func(context.Context, string) {
			exporter := newUnstartedTestLogsExporter(t, "https://ignored", cfgFn)
			require.NoError(t, exporter.Start(t.Context(), host))
			t.Cleanup(func() {
				require.NoError(t, exporter.Shutdown(context.WithoutCancel(t.Context())))
			})
			return func(ctx context.Context, tenant string) {
				logs := plog.NewLogs()
				resourceLogs := logs.ResourceLogs().AppendEmpty()
				resourceLogs.Resource().Attributes().PutStr("tenant", tenant)
				resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("log of " + tenant)
				mustSendLogsWithCtx(ctx, t, exporter, logs)
			}
		},
	}, {
		name: "traces",
		start: func(t *testing.T, host component.Host, cfgFn func(*Config)) func(context.Context, string) {
			exporter := newUnstartedTestTracesExporter(t, "https://ignored", cfgFn)
			require.NoError(t, exporter.Start(t.Context(), host))
			t.Cleanup(func() {
				require.NoError(t, exporter.Shutdown(context.WithoutCancel(t.Context())))
			})
			return func(ctx context.Context, tenant string) {
				traces := ptrace.NewTraces()
				resourceSpans := traces.ResourceSpans().AppendEmpty()
				resourceSpans.Resource().Attributes().PutStr("tenant", tenant)
				resourceSpans.ScopeSpans().AppendEmpty().Spans().AppendEmpty().SetName("span of " + tenant)
				mustSendTracesWithCtx(ctx, t, exporter, traces)
			}
		},
	}}

	testcases := []struct {
		name         string
		metadataKeys []string
		// mappingModes holds the value of the X-Elastic-Mapping-Mode client
		// metadata sent by each tenant. No value is sent if empty.
		mappingModes map[string]string
		// minSize is the minimum batch size in documents. A batch is flushed
		// as soon as it has this many documents.
		minSize int64
		// expectedBulksPerTenant is the number of bulk requests that each
		// tenant's documents are expected to be sent in.
		expectedBulksPerTenant int
		// expectedMappingModes holds the mapping mode that each tenant's
		// documents are expected to be encoded with.
		expectedMappingModes map[string]string
	}{{
		// All documents of a tenant are merged into a single bulk request.
		name:                   "batched",
		metadataKeys:           []string{"tenant"},
		minSize:                docsPerTenant,
		expectedBulksPerTenant: 1,
		expectedMappingModes:   map[string]string{tenantA: "otel", tenantB: "otel"},
	}, {
		// Every document is flushed on its own, without any merging.
		name:                   "not_batched",
		metadataKeys:           []string{"tenant"},
		minSize:                1,
		expectedBulksPerTenant: docsPerTenant,
		expectedMappingModes:   map[string]string{tenantA: "otel", tenantB: "otel"},
	}, {
		// The mapping mode is one of the partitioning keys, so it is kept
		// when the contexts of batched requests are merged.
		name:                   "batched_with_mapping_mode_in_metadata_keys",
		metadataKeys:           []string{"tenant", "x-elastic-mapping-mode"},
		mappingModes:           map[string]string{tenantA: "ecs", tenantB: "otel"},
		minSize:                docsPerTenant,
		expectedBulksPerTenant: 1,
		expectedMappingModes:   map[string]string{tenantA: "ecs", tenantB: "otel"},
	}, {
		// The mapping mode is not one of the partitioning keys. The context
		// of a request that is not merged with other requests is not changed,
		// so the mapping mode is still honored. Merged requests are not
		// covered here: only the partitioning keys are guaranteed to be
		// propagated when requests are batched together.
		name:                   "not_batched_with_mapping_mode_not_in_metadata_keys",
		metadataKeys:           []string{"tenant"},
		mappingModes:           map[string]string{tenantA: "ecs", tenantB: "otel"},
		minSize:                1,
		expectedBulksPerTenant: docsPerTenant,
		expectedMappingModes:   map[string]string{tenantA: "ecs", tenantB: "otel"},
	}}

	for _, sig := range signals {
		t.Run(sig.name, func(t *testing.T) {
			for _, tc := range testcases {
				t.Run(tc.name, func(t *testing.T) {
					host, partitions, rec := newPartitioningTestHost(t, authID)
					send := sig.start(t, host, func(cfg *Config) {
						cfg.MetadataKeys = tc.metadataKeys
						cfg.ClientConfig.Auth = configoptional.Some(configauth.Config{AuthenticatorID: authID})
						cfg.Mapping.AllowedModes = []string{"ecs", "otel"}

						cfg.QueueBatchConfig.Get().WaitForResult = false
						cfg.QueueBatchConfig.Get().BlockOnOverflow = true
						cfg.QueueBatchConfig.Get().QueueSize = 100 // big enough to accommodate all requests
						batchCfg := cfg.QueueBatchConfig.Get().Batch.GetOrInsertDefault()
						batchCfg.Sizer = exporterhelper.RequestSizerTypeItems
						batchCfg.MinSize = tc.minSize
						batchCfg.MaxSize = 1000
						// Batches must be flushed only when they reach the minimum
						// size, so that the number of bulk requests is deterministic.
						batchCfg.FlushTimeout = time.Hour
					})

					// Interleave the tenants, so that documents of different tenants
					// would end up in the same batch if they were not partitioned.
					for range docsPerTenant {
						for _, tenant := range tenants {
							md := map[string][]string{"tenant": {tenant}}
							if mode := tc.mappingModes[tenant]; mode != "" {
								md["X-Elastic-Mapping-Mode"] = []string{mode}
							}
							ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(md)})
							send(ctx, tenant)
						}
					}
					rec.WaitItems(docsPerTenant * len(tenants))

					docsByTenant := make(map[string]int)
					bulksByTenant := make(map[string]int)
					for _, bulk := range partitions.Bulks() {
						// The bulk request must be sent with the client metadata of its partition.
						require.Len(t, bulk.metadata.Get("tenant"), 1)
						tenant := bulk.metadata.Get("tenant")[0]
						bulksByTenant[tenant]++

						// The bulk request must only contain documents of its partition.
						require.NotEmpty(t, bulk.items)
						for _, item := range bulk.items {
							itemTenant, mappingMode := docTenant(item.Document)
							assert.Equal(t, tenant, itemTenant, "document of another tenant in bulk request: %s", item.Document)
							assert.Equal(t, tc.expectedMappingModes[tenant], mappingMode, "unexpected mapping mode: %s", item.Document)
							docsByTenant[itemTenant]++
						}
					}

					for _, tenant := range tenants {
						assert.Equal(t, docsPerTenant, docsByTenant[tenant], "documents of %s", tenant)
						assert.Equal(t, tc.expectedBulksPerTenant, bulksByTenant[tenant], "bulk requests of %s", tenant)
					}
					assert.Len(t, docsByTenant, len(tenants))
					assert.Len(t, bulksByTenant, len(tenants))
				})
			}
		})
	}
}

func newTestTracesExporter(t *testing.T, url string, fns ...func(*Config)) exporter.Traces {
	exp := newUnstartedTestTracesExporter(t, url, fns...)
	err := exp.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, exp.Shutdown(context.WithoutCancel(t.Context())))
	})
	return exp
}

func newUnstartedTestTracesExporter(t *testing.T, url string, fns ...func(*Config)) exporter.Traces {
	f := NewFactory()
	cfg := withDefaultConfig(append([]func(*Config){func(cfg *Config) {
		cfg.Endpoints = []string{url}
		cfg.QueueBatchConfig.Get().NumConsumers = 1
		// Batch is configured by default so we can directly edit flush timeout
		cfg.QueueBatchConfig.Get().Batch.Get().FlushTimeout = 10 * time.Millisecond
	}}, fns...)...)
	require.NoError(t, confmap.Validate(cfg))
	exp, err := f.CreateTraces(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	return exp
}

func newTestProfilesExporter(t *testing.T, url string, fns ...func(*Config)) xexporter.Profiles {
	exp := newUnstartedTestProfilesExporter(t, url, fns...)
	err := exp.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, exp.Shutdown(context.Background())) //nolint:usetesting
	})
	return exp
}

func newUnstartedTestProfilesExporter(t *testing.T, url string, fns ...func(*Config)) xexporter.Profiles {
	f := NewFactory().(xexporter.Factory)
	cfg := withDefaultConfig(append([]func(*Config){func(cfg *Config) {
		cfg.Endpoints = []string{url}
		cfg.QueueBatchConfig.Get().NumConsumers = 1
		// Batch is configured by default so we can directly edit flush timeout
		cfg.QueueBatchConfig.Get().Batch.Get().FlushTimeout = 10 * time.Millisecond
	}}, fns...)...)
	require.NoError(t, confmap.Validate(cfg))
	exp, err := f.CreateProfiles(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	return exp
}

func newTestMetricsExporter(t *testing.T, url string, fns ...func(*Config)) exporter.Metrics {
	exp := newUnstartedTestMetricsExporter(t, url, fns...)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, exp.Shutdown(context.Background())) //nolint:usetesting
	})
	return exp
}

func newTestMetricsExporterWithTelemetry(
	t *testing.T, url string, fns ...func(*Config),
) (exporter.Metrics, *componenttest.Telemetry) {
	ct := componenttest.NewTelemetry()

	f := NewFactory()
	cfg := withDefaultConfig(append([]func(*Config){func(cfg *Config) {
		cfg.Endpoints = []string{url}
		cfg.QueueBatchConfig.Get().NumConsumers = 1
		cfg.QueueBatchConfig.Get().Batch.Get().FlushTimeout = 10 * time.Millisecond
	}}, fns...)...)
	require.NoError(t, confmap.Validate(cfg))

	exp, err := f.CreateMetrics(t.Context(), metadatatest.NewSettings(ct), cfg)
	require.NoError(t, err)
	require.NoError(t, exp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() {
		require.NoError(t, exp.Shutdown(context.Background())) //nolint:usetesting
	})
	return exp, ct
}

func newUnstartedTestMetricsExporter(t *testing.T, url string, fns ...func(*Config)) exporter.Metrics {
	f := NewFactory()
	cfg := withDefaultConfig(append([]func(*Config){func(cfg *Config) {
		cfg.Endpoints = []string{url}
		cfg.QueueBatchConfig.Get().NumConsumers = 1
		// Batch is configured by default so we can directly edit flush timeout
		cfg.QueueBatchConfig.Get().Batch.Get().FlushTimeout = 10 * time.Millisecond
	}}, fns...)...)
	require.NoError(t, confmap.Validate(cfg))
	exp, err := f.CreateMetrics(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	return exp
}

func newTestLogsExporter(t *testing.T, url string, fns ...func(*Config)) exporter.Logs {
	exp := newUnstartedTestLogsExporter(t, url, fns...)
	err := exp.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, exp.Shutdown(context.Background())) //nolint:usetesting
	})
	return exp
}

func newUnstartedTestLogsExporter(t *testing.T, url string, fns ...func(*Config)) exporter.Logs {
	f := NewFactory()
	cfg := withDefaultConfig(append([]func(*Config){func(cfg *Config) {
		cfg.Endpoints = []string{url}
		cfg.QueueBatchConfig.Get().NumConsumers = 1
		// Batch is defined as default configuration
		cfg.QueueBatchConfig.Get().Batch.Get().FlushTimeout = 10 * time.Millisecond
	}}, fns...)...)
	require.NoError(t, confmap.Validate(cfg))
	exp, err := f.CreateLogs(t.Context(), exportertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	return exp
}

func mustSendLogRecords(t *testing.T, exporter exporter.Logs, records ...plog.LogRecord) {
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
	for _, record := range records {
		record.CopyTo(scopeLogs.LogRecords().AppendEmpty())
	}
	mustSendLogs(t, exporter, logs)
}

func mustSendLogs(t *testing.T, exporter exporter.Logs, logs plog.Logs) {
	mustSendLogsWithCtx(t.Context(), t, exporter, logs)
}

func mustSendLogsWithCtx(
	ctx context.Context,
	t *testing.T,
	exporter exporter.Logs,
	logs plog.Logs,
) {
	if !exporter.Capabilities().MutatesData {
		logs.MarkReadOnly()
	}
	err := exporter.ConsumeLogs(ctx, logs)
	require.NoError(t, err)
}

func mustSendMetricSumDataPointsWithCtx(ctx context.Context, t *testing.T, exporter exporter.Metrics, dataPoints ...pmetric.NumberDataPoint) {
	metrics := pmetric.NewMetrics()
	scopeMetrics := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
	metric := scopeMetrics.Metrics().AppendEmpty()
	metric.SetEmptySum()
	metric.SetName("sum")
	for _, dataPoint := range dataPoints {
		dataPoint.CopyTo(metric.Sum().DataPoints().AppendEmpty())
	}
	mustSendMetricsWithCtx(ctx, t, exporter, metrics)
}

func mustSendMetricGaugeDataPointsWithCtx(ctx context.Context, t *testing.T, exporter exporter.Metrics, dataPoints ...pmetric.NumberDataPoint) {
	metrics := pmetric.NewMetrics()
	scopeMetrics := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
	metric := scopeMetrics.Metrics().AppendEmpty()
	metric.SetEmptyGauge()
	metric.SetName("gauge")
	for _, dataPoint := range dataPoints {
		dataPoint.CopyTo(metric.Gauge().DataPoints().AppendEmpty())
	}
	mustSendMetricsWithCtx(ctx, t, exporter, metrics)
}

func mustSendMetrics(t *testing.T, exporter exporter.Metrics, metrics pmetric.Metrics) {
	mustSendMetricsWithCtx(t.Context(), t, exporter, metrics)
}

func mustSendMetricsWithCtx(
	ctx context.Context,
	t *testing.T,
	exporter exporter.Metrics,
	metrics pmetric.Metrics,
) {
	if !exporter.Capabilities().MutatesData {
		metrics.MarkReadOnly()
	}
	err := exporter.ConsumeMetrics(ctx, metrics)
	require.NoError(t, err)
}

func mustSendSpans(t *testing.T, exporter exporter.Traces, spans ...ptrace.Span) {
	traces := ptrace.NewTraces()
	resourceSpans := traces.ResourceSpans().AppendEmpty()
	scopeSpans := resourceSpans.ScopeSpans().AppendEmpty()
	for _, span := range spans {
		span.CopyTo(scopeSpans.Spans().AppendEmpty())
	}
	mustSendTraces(t, exporter, traces)
}

func mustSendTraces(t *testing.T, exporter exporter.Traces, traces ptrace.Traces) {
	mustSendTracesWithCtx(t.Context(), t, exporter, traces)
}

func mustSendTracesWithCtx(
	ctx context.Context,
	t *testing.T,
	exporter exporter.Traces,
	traces ptrace.Traces,
) {
	if !exporter.Capabilities().MutatesData {
		traces.MarkReadOnly()
	}
	err := exporter.ConsumeTraces(ctx, traces)
	require.NoError(t, err)
}

func mustSendProfilesWithCtx(
	ctx context.Context,
	t *testing.T,
	exporter xexporter.Profiles,
	profiles pprofile.Profiles,
) {
	if !exporter.Capabilities().MutatesData {
		profiles.MarkReadOnly()
	}
	err := exporter.ConsumeProfiles(ctx, profiles)
	require.NoError(t, err)
}

type mockHost struct {
	extensions map[component.ID]component.Component
}

func (h *mockHost) GetExtensions() map[component.ID]component.Component {
	return h.extensions
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

var (
	_ extension.Extension      = (*mockAuthClient)(nil)
	_ extensionauth.HTTPClient = (*mockAuthClient)(nil)
)

type mockAuthClient struct {
	component.StartFunc
	component.ShutdownFunc
	extensionauth.ClientRoundTripperFunc
}

func newMockAuthClient(f func(*http.Request) (*http.Response, error)) *mockAuthClient {
	return &mockAuthClient{ClientRoundTripperFunc: func(http.RoundTripper) (http.RoundTripper, error) {
		return roundTripperFunc(f), nil
	}}
}

func actionJSONToIndex(t *testing.T, actionJSON json.RawMessage) string {
	t.Helper()
	return actionGetValue(t, actionJSON, "_index")
}

func actionJSONToID(t *testing.T, actionJSON json.RawMessage) string {
	t.Helper()
	return actionGetValue(t, actionJSON, "_id")
}

func actionJSONToPipeline(t *testing.T, actionJSON json.RawMessage) string {
	t.Helper()
	return actionGetValue(t, actionJSON, "pipeline")
}

// actionGetValue assumes the actionJSON is an object that has a key
// of create whose value is another object and target represents one
// of the inner keys.  The value of the inner key must be a string.
func actionGetValue(t *testing.T, actionJSON json.RawMessage, target string) string {
	t.Helper()
	a := map[string]any{}

	err := json.Unmarshal(actionJSON, &a)
	require.NoErrorf(t, err, "error unmarshalling action: %s", err)

	create, prs := a["create"]
	require.Truef(t, prs, "create was not present in action")

	createMap, ok := create.(map[string]any)
	require.True(t, ok, "create was not a map[string]interface{}")

	v, prs := createMap[target]
	require.Truef(t, prs, "%s was not present in action.create", target)

	vString, ok := v.(string)
	require.True(t, ok, "the type of action.create.%s was not string", target)
	return vString
}

func TestExporterTimeout_RetriesDeadlineExceeded(t *testing.T) {
	var count atomic.Int32
	// Block every attempt until the client gives up. Closing done from
	// defer lets the server shut down after ConsumeLogs returns.
	done := make(chan struct{})
	defer close(done)
	server := newESTestServerBulkHandlerFunc(t, "", func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		<-done
		w.WriteHeader(http.StatusTeapot)
	})

	exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
		cfg.ClientConfig.Timeout = 50 * time.Millisecond
		cfg.Retry.Enabled = true
		cfg.Retry.MaxRetries = 1
		cfg.Retry.InitialInterval = 1 * time.Millisecond
		cfg.QueueBatchConfig.Get().Batch.Get().MinSize = 0
		cfg.QueueBatchConfig.Get().WaitForResult = true
	})
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
	scopeLogs.LogRecords().AppendEmpty()
	logs.MarkReadOnly()
	err := exporter.ConsumeLogs(t.Context(), logs)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, int32(2), count.Load())
}

func TestExporterTimeout_Independent(t *testing.T) {
	// Server responds with HTTP 429 for first few attempts.
	// Ensure timeout is not shared across retries by
	// checking the total time elapsed across attempts exceeds configured timeout
	successfulOnAttempt := 3
	var count atomic.Int32
	server := newESTestServerBulkHandlerFunc(t, "", func(w http.ResponseWriter, _ *http.Request) {
		if int(count.Add(1)) < successfulOnAttempt {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	})

	timeout := 50 * time.Millisecond
	exporter := newTestLogsExporter(t, server.URL, func(cfg *Config) {
		cfg.ClientConfig.Timeout = timeout
		cfg.Retry.Enabled = true
		cfg.Retry.MaxRetries = 1000
		// Since backoff uses equal jitter, the actual wait may be the configured interval / 2.
		// Configure to 2 * timeout to offset that effect.
		cfg.Retry.InitialInterval = 2 * timeout
		cfg.Retry.MaxInterval = 2 * timeout

		cfg.QueueBatchConfig.Get().Batch.Get().MinSize = 0
		cfg.QueueBatchConfig.Get().WaitForResult = true
	})
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
	scopeLogs.LogRecords().AppendEmpty()
	logs.MarkReadOnly()

	start := time.Now()
	err := exporter.ConsumeLogs(t.Context(), logs)
	var errFlushFailed docappender.ErrorFlushFailed
	assert.ErrorAs(t, err, &errFlushFailed)
	assert.ErrorContains(t, err, "418")
	assert.Equal(t, int32(successfulOnAttempt), count.Load())
	assert.GreaterOrEqual(t, time.Since(start), timeout)
}

func TestExporterProfiles(t *testing.T) {
	t.Run("downsampled events", func(t *testing.T) {
		const numEvents = 1000

		for _, tc := range []struct {
			mode   string
			suffix string
		}{
			{mode: "ecs", suffix: ""},
			{mode: "otel", suffix: ".otel-default"},
		} {
			t.Run(tc.mode, func(t *testing.T) {
				rec := newBulkRecorder()
				server := newESTestServer(t, func(docs []itemRequest) ([]itemResponse, error) {
					rec.Record(docs)
					return itemsAllOK(docs)
				})

				profiles := basicProfiles()
				profiles.ResourceProfiles().At(0).ScopeProfiles().At(0).Profiles().At(0).Samples().At(0).Values().Append(numEvents)

				exporter := newTestProfilesExporter(t, server.URL, func(cfg *Config) {
					// Set wait_for_result to be true so that all documents are flushed when Consume* returns
					cfg.QueueBatchConfig.Get().WaitForResult = true
				})
				ctx := client.NewContext(t.Context(), client.Info{Metadata: client.NewMetadata(map[string][]string{"X-Elastic-Mapping-Mode": {tc.mode}})})
				mustSendProfilesWithCtx(ctx, t, exporter, profiles)

				docsPerIndex := make(map[string]int)
				for _, item := range rec.Items() {
					docsPerIndex[gjson.GetBytes(item.Action, "create._index").Str]++
				}

				assert.Equal(t, numEvents, docsPerIndex["profiling-events-all"+tc.suffix])
				// Each event has p=0.2 to be copied into the first downsampled index, so with 1000 events
				// the index is populated with overwhelming probability but never holds every event.
				firstDownsampled := docsPerIndex["profiling-events-5pow01"+tc.suffix]
				assert.Positive(t, firstDownsampled)
				assert.Less(t, firstDownsampled, numEvents)
				for index := range docsPerIndex {
					if strings.HasPrefix(index, "profiling-events-5pow") {
						assert.True(t, strings.HasSuffix(index, tc.suffix), "unexpected downsampled index %q", index)
					}
				}
			})
		}
	})
}

func TestResolveDefaultHistogramMapping(t *testing.T) {
	for _, tc := range []struct {
		name              string
		cfg               *Config
		v                 string
		expected          datapoints.HistogramMapping
		expectSemverError bool
	}{
		{
			name: "exponential histogram is returned when version is 9.4.0",
			cfg: &Config{
				VersionDetection: VersionDetectionSettings{
					Enabled: true,
				},
			},
			v:        "9.4.0",
			expected: datapoints.HistogramMappingExponential,
		},
		{
			name: "exponential histogram is returned when version is 9.4.0-SNAPSHOT",
			cfg: &Config{
				VersionDetection: VersionDetectionSettings{
					Enabled: true,
				},
			},
			v:        "9.4.0-SNAPSHOT",
			expected: datapoints.HistogramMappingExponential,
		},
		{
			name: "T-Digest histogram is returned when version detection is off",
			cfg: &Config{
				VersionDetection: VersionDetectionSettings{
					Enabled: false,
				},
			},
			v:        "9.6.0",
			expected: datapoints.HistogramMappingTDigest,
		},
		{
			name: "T-Digest is returned when ES version is less than 9.4.0",
			cfg: &Config{
				VersionDetection: VersionDetectionSettings{
					Enabled: true,
				},
			},
			v:        "1.2.3",
			expected: datapoints.HistogramMappingTDigest,
		},
		{
			name:              "T-Digest is returned when config is nil",
			cfg:               nil,
			v:                 "",
			expectSemverError: true,
			expected:          datapoints.HistogramMappingTDigest,
		},
		{
			name: "T-Digest is returned when version is empty",
			cfg: &Config{
				VersionDetection: VersionDetectionSettings{
					Enabled: true,
				},
			},
			expected:          datapoints.HistogramMappingTDigest,
			expectSemverError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := semver.NewVersion(tc.v)
			if !tc.expectSemverError {
				require.NoError(t, err)
			}

			actual := resolveDefaultHistogramMapping(tc.cfg, v)
			assert.Equal(t, tc.expected, actual)
		})
	}
}
