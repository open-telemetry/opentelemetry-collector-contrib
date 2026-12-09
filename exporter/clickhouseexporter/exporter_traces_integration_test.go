// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package clickhouseexporter

import (
	"fmt"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap/zaptest"
)

func testTracesExporter(t *testing.T, endpoint string) {
	exporter := newTestTracesExporter(t, endpoint, false)
	verifyTracesIndexType(t, exporter)
	verifyExportTraces(t, exporter, false)
}

func testTracesExporterSchemaFeatures(t *testing.T, endpoint string) {
	overrideTracesTableName := func(config *Config) {
		config.TracesTableName = "otel_traces_schema_features"
	}
	exporter := newTestTracesExporter(t, endpoint, true, overrideTracesTableName)
	verifyExportTraces(t, exporter, true)
}

// verifyTracesIndexType checks that the version-gated index set was created on the server:
// text indexes on ClickHouse 26.2+, bloom_filter indexes on older versions, and the
// text_index_dictionary_block_size table setting on 26.6+.
func verifyTracesIndexType(t *testing.T, exporter *tracesExporter) {
	sv, err := exporter.db.ServerVersion()
	require.NoError(t, err)

	expectedType := "bloom_filter"
	if proto.CheckMinVersion(versionFullTextSearch, sv.Version) {
		expectedType = "text"
	}

	var actualType string
	row := exporter.db.QueryRow(t.Context(),
		"SELECT type FROM system.data_skipping_indices WHERE database = ? AND table = ? AND name = 'idx_trace_id'",
		exporter.cfg.database(), exporter.cfg.TracesTableName)
	require.NoError(t, row.Scan(&actualType))
	require.Equal(t, expectedType, actualType, "server version %s", sv.Version)

	var createTableQuery string
	row = exporter.db.QueryRow(t.Context(),
		"SELECT create_table_query FROM system.tables WHERE database = ? AND name = ?",
		exporter.cfg.database(), exporter.cfg.TracesTableName)
	require.NoError(t, row.Scan(&createTableQuery))
	if proto.CheckMinVersion(versionTextIndexDictionaryBlockSize, sv.Version) {
		require.Contains(t, createTableQuery, "text_index_dictionary_block_size = 8192", "server version %s", sv.Version)
	} else {
		require.NotContains(t, createTableQuery, "text_index_dictionary_block_size", "server version %s", sv.Version)
	}
}

func newTestTracesExporter(t *testing.T, dsn string, testSchemaFeatures bool, fns ...func(*Config)) *tracesExporter {
	exporter := newTracesExporter(zaptest.NewLogger(t), withTestExporterConfig(fns...)(dsn))

	require.NoError(t, exporter.start(t.Context(), nil))
	require.True(t, exporter.schemaFeatures.ScopeAttributes, "ScopeAttributes column should be detected on a newly created table")

	// Tests the schema feature flags by disabling newer columns. The insert logic should adapt.
	if testSchemaFeatures {
		exporter.schemaFeatures.ScopeAttributes = false
		exporter.renderInsertTracesSQL()
	}

	t.Cleanup(func() { _ = exporter.shutdown(t.Context()) })
	return exporter
}

func verifyExportTraces(t *testing.T, exporter *tracesExporter, testSchemaFeatures bool) {
	pushConcurrentlyNoError(t, func() error {
		return exporter.pushTraceData(t.Context(), simpleTraces(5000))
	})

	type trace struct {
		Timestamp          time.Time           `ch:"Timestamp"`
		TraceID            string              `ch:"TraceId"`
		SpanID             string              `ch:"SpanId"`
		ParentSpanID       string              `ch:"ParentSpanId"`
		TraceState         string              `ch:"TraceState"`
		SpanName           string              `ch:"SpanName"`
		SpanKind           string              `ch:"SpanKind"`
		ServiceName        string              `ch:"ServiceName"`
		ResourceAttributes map[string]string   `ch:"ResourceAttributes"`
		ScopeName          string              `ch:"ScopeName"`
		ScopeVersion       string              `ch:"ScopeVersion"`
		ScopeAttributes    map[string]string   `ch:"ScopeAttributes"`
		SpanAttributes     map[string]string   `ch:"SpanAttributes"`
		Duration           uint64              `ch:"Duration"`
		StatusCode         string              `ch:"StatusCode"`
		StatusMessage      string              `ch:"StatusMessage"`
		EventsTimestamp    []time.Time         `ch:"Events.Timestamp"`
		EventsName         []string            `ch:"Events.Name"`
		EventsAttributes   []map[string]string `ch:"Events.Attributes"`
		LinksTraceID       []string            `ch:"Links.TraceId"`
		LinksSpanID        []string            `ch:"Links.SpanId"`
		LinksTraceState    []string            `ch:"Links.TraceState"`
		LinksAttributes    []map[string]string `ch:"Links.Attributes"`
	}

	expectedTrace := trace{
		Timestamp:    telemetryTimestamp,
		TraceID:      "01020300000000000000000000000000",
		SpanID:       "0102030000000000",
		ParentSpanID: "0102040000000000",
		TraceState:   "trace state",
		SpanName:     "call db",
		SpanKind:     "Internal",
		ServiceName:  "test-service",
		ResourceAttributes: map[string]string{
			"service.name": "test-service",
		},
		ScopeName:    "io.opentelemetry.contrib.clickhouse",
		ScopeVersion: "1.0.0",
		ScopeAttributes: map[string]string{
			"lib": "clickhouse",
		},
		SpanAttributes: map[string]string{
			"service.name": "v",
		},
		Duration:      60000000000,
		StatusCode:    "Error",
		StatusMessage: "error",
		EventsTimestamp: []time.Time{
			telemetryTimestamp,
		},
		EventsName: []string{"event1"},
		EventsAttributes: []map[string]string{
			{
				"level": "info",
			},
		},
		LinksTraceID: []string{
			"01020500000000000000000000000000",
		},
		LinksSpanID: []string{
			"0102050000000000",
		},
		LinksTraceState: []string{
			"error",
		},
		LinksAttributes: []map[string]string{
			{
				"k": "v",
			},
		},
	}

	if testSchemaFeatures {
		expectedTrace.ScopeAttributes = map[string]string{}
	}

	row := exporter.db.QueryRow(t.Context(), fmt.Sprintf("SELECT * FROM %q.%q", exporter.cfg.database(), exporter.cfg.TracesTableName))
	require.NoError(t, row.Err())

	var actualTrace trace
	err := row.ScanStruct(&actualTrace)
	require.NoError(t, err)

	require.Equal(t, expectedTrace, actualTrace)
}

func simpleTraces(count int) ptrace.Traces {
	traces := ptrace.NewTraces()
	rs := traces.ResourceSpans().AppendEmpty()
	rs.SetSchemaUrl("https://opentelemetry.io/schemas/1.4.0")
	rs.Resource().SetDroppedAttributesCount(10)
	rs.Resource().Attributes().PutStr("service.name", "test-service")
	ss := rs.ScopeSpans().AppendEmpty()
	ss.Scope().SetName("io.opentelemetry.contrib.clickhouse")
	ss.Scope().SetVersion("1.0.0")
	ss.SetSchemaUrl("https://opentelemetry.io/schemas/1.7.0")
	ss.Scope().SetDroppedAttributesCount(20)
	ss.Scope().Attributes().PutStr("lib", "clickhouse")
	timestamp := telemetryTimestamp

	for i := range count {
		s := ss.Spans().AppendEmpty()
		s.SetTraceID([16]byte{1, 2, 3, byte(i)})
		s.SetSpanID([8]byte{1, 2, 3, byte(i)})
		s.TraceState().FromRaw("trace state")
		s.SetParentSpanID([8]byte{1, 2, 4, byte(i)})
		s.SetName("call db")
		s.SetKind(ptrace.SpanKindInternal)
		s.SetStartTimestamp(pcommon.NewTimestampFromTime(timestamp))
		s.SetEndTimestamp(pcommon.NewTimestampFromTime(timestamp.Add(time.Minute)))
		s.Attributes().PutStr("service.name", "v")
		s.Status().SetMessage("error")
		s.Status().SetCode(ptrace.StatusCodeError)
		event := s.Events().AppendEmpty()
		event.SetName("event1")
		event.SetTimestamp(pcommon.NewTimestampFromTime(timestamp))
		event.Attributes().PutStr("level", "info")
		link := s.Links().AppendEmpty()
		link.SetTraceID([16]byte{1, 2, 5, byte(i)})
		link.SetSpanID([8]byte{1, 2, 5, byte(i)})
		link.TraceState().FromRaw("error")
		link.Attributes().PutStr("k", "v")
	}

	return traces
}
