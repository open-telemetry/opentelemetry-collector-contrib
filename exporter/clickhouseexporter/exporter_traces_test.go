// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouseexporter

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/clickhouseexporter/internal"
)

func TestRenderCreateTracesTableSQL(t *testing.T) {
	cfg := withDefaultConfig(func(c *Config) {
		c.Endpoint = defaultEndpoint
		c.Database = "test_db"
		c.TracesTableName = "otel_traces"
		c.TTL = 72 * time.Hour
	})

	t.Run("bloom filter indexes for CH < 26.2", func(t *testing.T) {
		sql, err := renderCreateTracesTableSQL(cfg, proto.Version{Major: 25, Minor: 8})
		require.NoError(t, err)

		require.Contains(t, sql, "TYPE bloom_filter")
		require.NotContains(t, sql, "TYPE text(")
		require.NotContains(t, sql, "text_index_dictionary_block_size")

		require.Contains(t, sql, "`test_db`.`otel_traces`")
		require.Contains(t, sql, "PRIMARY KEY (ServiceName, SpanName, toDateTime(Timestamp))")
		require.Contains(t, sql, "ORDER BY (ServiceName, SpanName, toDateTime(Timestamp), Timestamp)")
		require.Contains(t, sql, "Duration UInt64 CODEC(T64, ZSTD(3))")
		require.Contains(t, sql, "ScopeAttributes Map(LowCardinality(String), String) CODEC(ZSTD(3)),")
		require.Contains(t, sql, "ResourceAttributeItems Array(String) ALIAS")
		require.Contains(t, sql, "SpanAttributeItems Array(String) ALIAS")
		require.Contains(t, sql, "TYPE minmax")
		require.Contains(t, sql, "TTL toDateTime(Timestamp) + toIntervalDay(3)")

		require.Contains(t, sql, "INDEX idx_res_attr_value mapValues(ResourceAttributes) TYPE bloom_filter")
		require.Contains(t, sql, "INDEX idx_span_attr_value mapValues(SpanAttributes) TYPE bloom_filter")
		require.Contains(t, sql, "INDEX idx_lower_span_name lower(SpanName) TYPE tokenbf_v1(32768, 3, 0) GRANULARITY 8")

		require.NotContains(t, sql, "__otel_materialized")
	})

	t.Run("full text search indexes for CH >= 26.2", func(t *testing.T) {
		sql, err := renderCreateTracesTableSQL(cfg, proto.Version{Major: 26, Minor: 2})
		require.NoError(t, err)

		require.Contains(t, sql, "TYPE text(tokenizer = 'array')")
		require.NotContains(t, sql, "TYPE bloom_filter")
		require.NotContains(t, sql, "text_index_dictionary_block_size")
		require.Contains(t, sql, "ScopeAttributes Map(LowCardinality(String), String) CODEC(ZSTD(3)),")

		require.Contains(t, sql, "INDEX idx_trace_id TraceId TYPE text(tokenizer = 'array')")
		require.Contains(t, sql, "INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE text(tokenizer = 'array')")
		require.Contains(t, sql, "INDEX idx_span_attr_key mapKeys(SpanAttributes) TYPE text(tokenizer = 'array')")
		require.Contains(t, sql, "INDEX idx_res_attr_items ResourceAttributeItems TYPE text(tokenizer = 'array')")
		require.Contains(t, sql, "INDEX idx_span_attr_items SpanAttributeItems TYPE text(tokenizer = 'array')")
		require.Contains(t, sql, "`test_db`.`otel_traces`")
		require.Contains(t, sql, "TYPE minmax")
		require.Contains(t, sql, "INDEX idx_lower_span_name lower(SpanName) TYPE tokenbf_v1(32768, 3, 0) GRANULARITY 8")

		require.NotContains(t, sql, "mapValues")
		require.NotContains(t, sql, "idx_res_attr_value")
		require.NotContains(t, sql, "idx_span_attr_value")

		require.NotContains(t, sql, "__otel_materialized")
	})

	t.Run("text index dictionary block size for CH >= 26.6", func(t *testing.T) {
		sql, err := renderCreateTracesTableSQL(cfg, proto.Version{Major: 26, Minor: 6})
		require.NoError(t, err)

		require.Contains(t, sql, "TYPE text(tokenizer = 'array')")
		require.Contains(t, sql, "SETTINGS index_granularity = 8192, ttl_only_drop_parts = 1, text_index_dictionary_block_size = 8192\n")
	})

	t.Run("bloom filter indexes for unknown server version", func(t *testing.T) {
		sql, err := renderCreateTracesTableSQL(cfg, proto.Version{})
		require.NoError(t, err)

		require.Contains(t, sql, "TYPE bloom_filter")
		require.NotContains(t, sql, "text_index_dictionary_block_size")
	})

	t.Run("no TTL when zero", func(t *testing.T) {
		noTTLCfg := withDefaultConfig(func(c *Config) {
			c.Endpoint = defaultEndpoint
			c.Database = "test_db"
			c.TTL = 0
		})

		sql, err := renderCreateTracesTableSQL(noTTLCfg, proto.Version{})
		require.NoError(t, err)
		require.NotContains(t, sql, "TTL ")
	})
}

func TestRenderCreateTraceIDTsTableSQL(t *testing.T) {
	cfg := withDefaultConfig(func(c *Config) {
		c.Endpoint = defaultEndpoint
		c.Database = "test_db"
		c.TracesTableName = "otel_traces"
		c.TTL = 72 * time.Hour
	})

	t.Run("aggregating engine collapses by TraceId", func(t *testing.T) {
		sql, err := renderCreateTraceIDTsTableSQL(cfg)
		require.NoError(t, err)

		require.Contains(t, sql, "`test_db`.`otel_traces_trace_id_ts`")
		require.Contains(t, sql, "ENGINE = AggregatingMergeTree()")
		require.Contains(t, sql, "Start SimpleAggregateFunction(min, DateTime)")
		require.Contains(t, sql, "End SimpleAggregateFunction(max, DateTime)")
		require.Contains(t, sql, "PARTITION BY toStartOfWeek(Start)")
		require.Contains(t, sql, "ORDER BY (TraceId)\n")
		require.NotContains(t, sql, "ORDER BY (TraceId, Start)")
		require.NotContains(t, sql, "bloom_filter")
		require.Contains(t, sql, "TTL toDateTime(Start) + toIntervalDay(3)")
	})

	t.Run("non-aggregating engine keeps Start in the sorting key", func(t *testing.T) {
		replacingCfg := withDefaultConfig(func(c *Config) {
			c.Endpoint = defaultEndpoint
			c.Database = "test_db"
			c.TracesTableName = "otel_traces"
			c.TableEngine = TableEngine{Name: "ReplacingMergeTree"}
		})

		sql, err := renderCreateTraceIDTsTableSQL(replacingCfg)
		require.NoError(t, err)

		require.Contains(t, sql, "ENGINE = ReplacingMergeTree()")
		require.Contains(t, sql, "ORDER BY (TraceId, Start)")
		require.Contains(t, sql, "Start DateTime CODEC(ZSTD(3))")
		require.Contains(t, sql, "End DateTime CODEC(ZSTD(3))")
		require.NotContains(t, sql, "SimpleAggregateFunction")
	})
}

func TestRenderTraceIDTsMaterializedViewSQL(t *testing.T) {
	cfg := withDefaultConfig(func(c *Config) {
		c.Endpoint = defaultEndpoint
		c.Database = "test_db"
		c.TracesTableName = "otel_traces"
	})

	sql, err := renderTraceIDTsMaterializedViewSQL(cfg)
	require.NoError(t, err)

	require.Contains(t, sql, "`test_db`.`otel_traces_trace_id_ts_mv`")
	require.Contains(t, sql, "TO `test_db`.`otel_traces_trace_id_ts`")
	require.Contains(t, sql, "FROM `test_db`.`otel_traces`")
	require.Contains(t, sql, "GROUP BY TraceId")
}

func TestTraceIDTsTableEngine(t *testing.T) {
	tests := []struct {
		name        string
		engine      TableEngine
		expected    string
		aggregating bool
	}{
		{name: "default", engine: TableEngine{}, expected: "AggregatingMergeTree()", aggregating: true},
		{name: "explicit MergeTree", engine: TableEngine{Name: "MergeTree"}, expected: "AggregatingMergeTree()", aggregating: true},
		{
			name:        "ReplicatedMergeTree",
			engine:      TableEngine{Name: "ReplicatedMergeTree", Params: "'/clickhouse/tables/{shard}/table_name', '{replica}'"},
			expected:    "ReplicatedAggregatingMergeTree('/clickhouse/tables/{shard}/table_name', '{replica}')",
			aggregating: true,
		},
		{
			name:        "ReplacingMergeTree unchanged, not aggregating",
			engine:      TableEngine{Name: "ReplacingMergeTree"},
			expected:    "ReplacingMergeTree()",
			aggregating: false,
		},
		{
			name:        "custom engine unchanged",
			engine:      TableEngine{Name: "SharedMergeTree", Params: "'a', 'b'"},
			expected:    "SharedMergeTree('a', 'b')",
			aggregating: false,
		},
		{
			name:        "user-specified aggregating engine",
			engine:      TableEngine{Name: "SharedAggregatingMergeTree", Params: "'a', 'b'"},
			expected:    "SharedAggregatingMergeTree('a', 'b')",
			aggregating: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := withDefaultConfig(func(c *Config) {
				c.TableEngine = tt.engine
			})

			engine, aggregating := cfg.traceIDTsTableEngine()
			require.Equal(t, tt.expected, engine)
			require.Equal(t, tt.aggregating, aggregating)
		})
	}
}

// recordingBatch captures every row passed to Append.
type recordingBatch struct {
	noopBatch
	rows [][]any
}

func (b *recordingBatch) Append(v ...any) error {
	b.rows = append(b.rows, append([]any(nil), v...))
	return nil
}

// recordingConn returns the same recordingBatch for every PrepareBatch call.
type recordingConn struct {
	noopConn
	batch *recordingBatch
}

func (c recordingConn) PrepareBatch(context.Context, string, ...driver.PrepareBatchOption) (driver.Batch, error) {
	return c.batch, nil
}

// insertColumnsAndPositions splits a rendered INSERT statement into its column names and value placeholders.
func insertColumnsAndPositions(t *testing.T, sql string) (columns, positions []string) {
	t.Helper()

	columnsStart := strings.Index(sql, "(")
	valuesIdx := strings.Index(sql, ") VALUES (")
	require.Positive(t, columnsStart)
	require.Greater(t, valuesIdx, columnsStart)

	splitList := func(s string) []string {
		var out []string
		for item := range strings.SplitSeq(s, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out
	}

	columns = splitList(sql[columnsStart+1 : valuesIdx])
	positions = splitList(strings.TrimSuffix(strings.TrimSpace(sql[valuesIdx+len(") VALUES ("):]), ")"))
	return columns, positions
}

func TestRenderInsertTracesSQL(t *testing.T) {
	tests := map[string]struct {
		scopeAttributes bool
	}{
		"without schema features": {scopeAttributes: false},
		"with ScopeAttributes":    {scopeAttributes: true},
	}

	cfg := withDefaultConfig(func(c *Config) {
		c.Endpoint = defaultEndpoint
		c.Database = "test_db"
		c.TracesTableName = "test_traces"
	})

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			exporter := newTracesExporter(zap.NewNop(), cfg)
			exporter.schemaFeatures.ScopeAttributes = test.scopeAttributes
			exporter.renderInsertTracesSQL()

			require.True(t, strings.HasPrefix(exporter.insertSQL, `INSERT INTO "test_db"."test_traces" (`), exporter.insertSQL)

			columns, positions := insertColumnsAndPositions(t, exporter.insertSQL)
			require.Len(t, positions, len(columns), "every column must have a matching placeholder")
			for _, p := range positions {
				require.Equal(t, "?", p)
			}

			if test.scopeAttributes {
				require.Len(t, columns, 23)
				require.Equal(t, tracesColumnScopeAttributes, columns[len(columns)-1])
			} else {
				require.Len(t, columns, 22)
				require.NotContains(t, columns, tracesColumnScopeAttributes)
			}
		})
	}
}

func TestPushTraceDataScopeAttributes(t *testing.T) {
	newTraces := func() (ptrace.Traces, pcommon.Map) {
		traces := ptrace.NewTraces()
		ss := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
		ss.Scope().SetName("io.opentelemetry.contrib.clickhouse")
		ss.Scope().Attributes().PutStr("lib", "clickhouse")
		ss.Scope().Attributes().PutInt("lib.version", 2)
		ss.Spans().AppendEmpty().SetName("span-1")
		ss.Spans().AppendEmpty().SetName("span-2")
		return traces, ss.Scope().Attributes()
	}

	tests := map[string]struct {
		scopeAttributes bool
		wantColumns     int
	}{
		"without schema features": {scopeAttributes: false, wantColumns: 22},
		"with ScopeAttributes":    {scopeAttributes: true, wantColumns: 23},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			batch := &recordingBatch{}
			exporter := newTracesExporter(zap.NewNop(), withDefaultConfig())
			exporter.db = recordingConn{batch: batch}
			exporter.schemaFeatures.ScopeAttributes = test.scopeAttributes
			exporter.renderInsertTracesSQL()

			traces, scopeAttrs := newTraces()
			require.NoError(t, exporter.pushTraceData(t.Context(), traces))
			require.Len(t, batch.rows, 2)

			// Row width must match the rendered INSERT so the driver can bind every value.
			columns, _ := insertColumnsAndPositions(t, exporter.insertSQL)
			for _, row := range batch.rows {
				require.Len(t, row, test.wantColumns)
				require.Len(t, row, len(columns))
				if test.scopeAttributes {
					require.Equal(t, internal.AttributesToMap(scopeAttrs), row[len(row)-1])
				}
			}
		})
	}
}
