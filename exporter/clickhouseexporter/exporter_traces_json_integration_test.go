// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package clickhouseexporter

import (
	"fmt"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.uber.org/zap/zaptest"
)

func testTracesJSONExporter(t *testing.T, endpoint string) {
	overrideJSONStringSetting := func(config *Config) {
		config.ConnectionParams["output_format_native_write_json_as_string"] = "1"
	}
	overrideTracesTableName := func(config *Config) {
		config.TracesTableName = "otel_traces_json"
	}
	exporter := newTestTracesJSONExporter(t, endpoint, false, overrideJSONStringSetting, overrideTracesTableName)
	verifyExportTracesJSON(t, exporter, false)
}

func testTracesJSONExporterSchemaFeatures(t *testing.T, endpoint string) {
	overrideJSONStringSetting := func(config *Config) {
		config.ConnectionParams["output_format_native_write_json_as_string"] = "1"
	}
	overrideTracesTableName := func(config *Config) {
		config.TracesTableName = "otel_traces_json_schema_features"
	}
	exporter := newTestTracesJSONExporter(t, endpoint, true, overrideJSONStringSetting, overrideTracesTableName)
	verifyExportTracesJSON(t, exporter, true)
}

func newTestTracesJSONExporter(t *testing.T, dsn string, testSchemaFeatures bool, fns ...func(*Config)) *tracesJSONExporter {
	exporter := newTracesJSONExporter(zaptest.NewLogger(t), withTestExporterConfig(fns...)(dsn))

	require.NoError(t, exporter.start(t.Context(), nil))

	// Tests the schema feature flags by disabling newer columns. The insert logic should adapt.
	if testSchemaFeatures {
		exporter.schemaFeatures.AttributeKeys = false
		exporter.renderInsertTracesJSONSQL()
	}

	t.Cleanup(func() { _ = exporter.shutdown(t.Context()) })
	return exporter
}

func verifyExportTracesJSON(t *testing.T, exporter *tracesJSONExporter, testSchemaFeatures bool) {
	pushConcurrentlyNoError(t, func() error {
		return exporter.pushTraceData(t.Context(), simpleTraces(5000))
	})

	type trace struct {
		Timestamp              time.Time   `ch:"Timestamp"`
		TraceID                string      `ch:"TraceId"`
		SpanID                 string      `ch:"SpanId"`
		ParentSpanID           string      `ch:"ParentSpanId"`
		TraceState             string      `ch:"TraceState"`
		SpanName               string      `ch:"SpanName"`
		SpanKind               string      `ch:"SpanKind"`
		ServiceName            string      `ch:"ServiceName"`
		ResourceAttributes     string      `ch:"ResourceAttributes"`
		ScopeName              string      `ch:"ScopeName"`
		ScopeVersion           string      `ch:"ScopeVersion"`
		SpanAttributes         string      `ch:"SpanAttributes"`
		Duration               uint64      `ch:"Duration"`
		StatusCode             string      `ch:"StatusCode"`
		StatusMessage          string      `ch:"StatusMessage"`
		EventsTimestamp        []time.Time `ch:"Events.Timestamp"`
		EventsName             []string    `ch:"Events.Name"`
		EventsAttributes       []string    `ch:"Events.Attributes"`
		LinksTraceID           []string    `ch:"Links.TraceId"`
		LinksSpanID            []string    `ch:"Links.SpanId"`
		LinksTraceState        []string    `ch:"Links.TraceState"`
		LinksAttributes        []string    `ch:"Links.Attributes"`
		ResourceAttributesKeys []string    `ch:"ResourceAttributesKeys"`
		SpanAttributesKeys     []string    `ch:"SpanAttributesKeys"`
	}

	expectedTrace := trace{
		Timestamp:          telemetryTimestamp,
		TraceID:            "01020300000000000000000000000000",
		SpanID:             "0102030000000000",
		ParentSpanID:       "0102040000000000",
		TraceState:         "trace state",
		SpanName:           "call db",
		SpanKind:           "Internal",
		ServiceName:        "test-service",
		ResourceAttributes: `{"service":{"name":"test-service"}}`,
		ScopeName:          "io.opentelemetry.contrib.clickhouse",
		ScopeVersion:       "1.0.0",
		SpanAttributes:     `{"service":{"name":"v"}}`,
		Duration:           60000000000,
		StatusCode:         "Error",
		StatusMessage:      "error",
		EventsTimestamp: []time.Time{
			telemetryTimestamp,
		},
		EventsName: []string{"event1"},
		EventsAttributes: []string{
			`{"level":"info"}`,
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
		LinksAttributes: []string{
			`{"k":"v"}`,
		},
		ResourceAttributesKeys: []string{"service.name"},
		SpanAttributesKeys:     []string{"service.name"},
	}

	if testSchemaFeatures {
		expectedTrace.ResourceAttributesKeys = []string{}
		expectedTrace.SpanAttributesKeys = []string{}
	}

	row := exporter.db.QueryRow(t.Context(), fmt.Sprintf("SELECT * FROM %q.%q", exporter.cfg.database(), exporter.cfg.TracesTableName))
	require.NoError(t, row.Err())

	var actualTrace trace
	err := row.ScanStruct(&actualTrace)
	require.NoError(t, err)

	require.Equal(t, expectedTrace, actualTrace)
}

// putComplexAttributes puts attribute values that json_complex_attributes_as_strings stores as JSON strings.
// Without the option, "a" and "a.b" both write the path "a.b" and fail the insert.
func putComplexAttributes(m pcommon.Map) {
	args := m.PutEmptyMap("gen_ai.tool.call.arguments")
	args.PutStr("command", "ls")
	args.PutEmptyMap("opts").PutInt("n", 1)
	msg := m.PutEmptySlice("gen_ai.input.messages").AppendEmpty().SetEmptyMap()
	msg.PutStr("role", "user")
	msg.PutEmptySlice("parts").AppendEmpty().SetEmptyMap().PutStr("content", "hi")
	m.PutEmptySlice("gen_ai.response.finish_reasons").AppendEmpty().SetStr("stop")
	m.PutEmptyMap("empty")
	a := m.PutEmptyMap("a")
	a.PutInt("b", 1)
	a.PutStr("c.d", "e")
	a.PutEmpty("z")
	m.PutStr("a.b", "x")
}

// verifyComplexAttributesJSON checks that each attribute set by putComplexAttributes is stored as one path.
// otherKey is the attribute the test data already holds, it is left out of the paths and keys.
func verifyComplexAttributesJSON(t *testing.T, db driver.Conn, table, column, otherKey string) {
	type attributes struct {
		Paths         []string `ch:"Paths"`
		Keys          []string `ch:"Keys"`
		Arguments     string   `ch:"Arguments"`
		Messages      string   `ch:"Messages"`
		FinishReasons []string `ch:"FinishReasons"`
		Empty         string   `ch:"Empty"`
		A             string   `ch:"A"`
		AB            string   `ch:"AB"`
	}

	expected := attributes{
		Paths:         []string{"a", "a.b", "empty", "gen_ai.input.messages", "gen_ai.response.finish_reasons", "gen_ai.tool.call.arguments"},
		Keys:          []string{"a", "a.b", "empty", "gen_ai.input.messages", "gen_ai.response.finish_reasons", "gen_ai.tool.call.arguments"},
		Arguments:     `{"command":"ls","opts":{"n":1}}`,
		Messages:      `[{"parts":[{"content":"hi"}],"role":"user"}]`,
		FinishReasons: []string{"stop"},
		Empty:         `{}`,
		A:             `{"b":1,"c.d":"e","z":null}`,
		AB:            "x",
	}

	query := fmt.Sprintf(`SELECT
		arrayFilter(k -> k != '%[2]s', arraySort(JSONAllPaths(%[1]s))) AS Paths,
		arrayFilter(k -> k != '%[2]s', %[1]sKeys) AS Keys,
		%[1]s.`+"`gen_ai.tool.call.arguments`"+`::String AS Arguments,
		%[1]s.`+"`gen_ai.input.messages`"+`::String AS Messages,
		%[1]s.`+"`gen_ai.response.finish_reasons`"+`::Array(String) AS FinishReasons,
		%[1]s.empty::String AS Empty,
		%[1]s.a::String AS A,
		%[1]s.`+"`a.b`"+`::String AS AB
	FROM %[3]s`, column, otherKey, table)

	row := db.QueryRow(t.Context(), query)
	require.NoError(t, row.Err())

	var actual attributes
	require.NoError(t, row.ScanStruct(&actual))
	require.Equal(t, expected, actual)
}

func testTracesJSONExporterComplexAttributesAsStrings(t *testing.T, endpoint string) {
	exporter := newTestTracesJSONExporter(t, endpoint, false, func(config *Config) {
		config.ConnectionParams["output_format_native_write_json_as_string"] = "1"
		config.TracesTableName = "otel_traces_json_complex_attributes_as_strings"
		config.JSONComplexAttributesAsStrings = true
	})
	tableName := fmt.Sprintf("%q.%q", exporter.cfg.database(), exporter.cfg.TracesTableName)
	require.NoError(t, exporter.db.Exec(t.Context(), "TRUNCATE "+tableName))

	traces := simpleTraces(1)
	rs := traces.ResourceSpans().At(0)
	putComplexAttributes(rs.Resource().Attributes())
	span := rs.ScopeSpans().At(0).Spans().At(0)
	putComplexAttributes(span.Attributes())
	span.Events().At(0).Attributes().PutEmptySlice("messages").AppendEmpty().SetEmptyMap().PutStr("role", "assistant")
	span.Links().At(0).Attributes().PutEmptyMap("m").PutStr("k", "v")
	require.NoError(t, exporter.pushTraceData(t.Context(), traces))

	verifyComplexAttributesJSON(t, exporter.db, tableName, "ResourceAttributes", "service.name")
	verifyComplexAttributesJSON(t, exporter.db, tableName, "SpanAttributes", "service.name")

	row := exporter.db.QueryRow(t.Context(), "SELECT Events.Attributes, Links.Attributes FROM "+tableName)
	require.NoError(t, row.Err())

	var eventsAttributes, linksAttributes []string
	require.NoError(t, row.Scan(&eventsAttributes, &linksAttributes))
	require.Equal(t, []string{`{"level":"info","messages":"[{\"role\":\"assistant\"}]"}`}, eventsAttributes)
	require.Equal(t, []string{`{"k":"v","m":"{\"k\":\"v\"}"}`}, linksAttributes)
}
