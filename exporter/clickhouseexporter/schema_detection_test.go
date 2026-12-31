// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouseexporter

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
)

// describeConn answers DESC TABLE with err or columns, and records the insert statements.
type describeConn struct {
	noopConn
	columns []string

	mu        sync.Mutex
	err       error
	described int
	inserts   []string
}

func (c *describeConn) Query(context.Context, string, ...any) (driver.Rows, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.described++
	if c.err != nil {
		return nil, c.err
	}
	return &columnRows{columns: c.columns}, nil
}

func (c *describeConn) PrepareBatch(_ context.Context, query string, _ ...driver.PrepareBatchOption) (driver.Batch, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inserts = append(c.inserts, query)
	return noopBatch{}, nil
}

type columnRows struct {
	driver.Rows
	columns []string
	next    int
}

func (*columnRows) ColumnTypes() []driver.ColumnType { return make([]driver.ColumnType, 1) }

func (r *columnRows) Next() bool {
	r.next++
	return r.next <= len(r.columns)
}

func (r *columnRows) Scan(dest ...any) error {
	*dest[0].(*string) = r.columns[r.next-1]
	return nil
}

func (*columnRows) Close() error { return nil }

func TestSchemaDetectionRetry(t *testing.T) {
	// Nothing listens on this port, so the detection fails in start.
	cfg := withDefaultConfig(func(cfg *Config) {
		cfg.Endpoint = "tcp://127.0.0.1:1"
		cfg.CreateSchema = false
	})
	exporters := map[string]struct {
		column string
		// start starts the exporter without ClickHouse, and connects it to conn after that.
		start func(t *testing.T, conn driver.Conn) (push func(context.Context) error)
	}{
		"logs": {logsColumnEventName, func(t *testing.T, conn driver.Conn) func(context.Context) error {
			e := newLogsExporter(zap.NewNop(), cfg)
			require.NoError(t, e.start(t.Context(), nil))
			require.NoError(t, e.db.Close())
			e.db = conn
			return func(ctx context.Context) error { return e.pushLogsData(ctx, plog.NewLogs()) }
		}},
		"logs json": {logsJSONColumnEventName, func(t *testing.T, conn driver.Conn) func(context.Context) error {
			e := newLogsJSONExporter(zap.NewNop(), cfg)
			require.NoError(t, e.start(t.Context(), nil))
			require.NoError(t, e.db.Close())
			e.db = conn
			return func(ctx context.Context) error { return e.pushLogsData(ctx, plog.NewLogs()) }
		}},
		"traces": {tracesColumnScopeAttributes, func(t *testing.T, conn driver.Conn) func(context.Context) error {
			e := newTracesExporter(zap.NewNop(), cfg)
			require.NoError(t, e.start(t.Context(), nil))
			require.NoError(t, e.db.Close())
			e.db = conn
			return func(ctx context.Context) error { return e.pushTraceData(ctx, ptrace.NewTraces()) }
		}},
		"traces json": {tracesJSONColumnSpanAttributesKeys, func(t *testing.T, conn driver.Conn) func(context.Context) error {
			e := newTracesJSONExporter(zap.NewNop(), cfg)
			require.NoError(t, e.start(t.Context(), nil))
			require.NoError(t, e.db.Close())
			e.db = conn
			return func(ctx context.Context) error { return e.pushTraceData(ctx, ptrace.NewTraces()) }
		}},
	}

	for name, test := range exporters {
		columns := []string{"Timestamp", test.column}

		t.Run(name, func(t *testing.T) {
			unreachable := errors.New("dial tcp: connection refused")
			conn := &describeConn{err: unreachable, columns: columns}
			push := test.start(t, conn)

			// Nothing is inserted while the columns are unknown.
			require.ErrorIs(t, push(t.Context()), unreachable)
			require.Empty(t, conn.inserts)

			conn.err = nil
			var wg sync.WaitGroup
			for range 10 {
				wg.Go(func() { assert.NoError(t, push(t.Context())) })
			}
			wg.Wait()

			require.Equal(t, 2, conn.described, "the detection must stop once it succeeded")
			require.Len(t, conn.inserts, 10)
			for _, insert := range conn.inserts {
				require.Contains(t, insert, test.column)
			}
		})

		t.Run(name+" refused", func(t *testing.T) {
			conn := &describeConn{err: &clickhouse.Exception{Code: 497, Message: "Not enough privileges"}}
			push := test.start(t, conn)
			var wg sync.WaitGroup
			for range 10 {
				wg.Go(func() { assert.NoError(t, push(t.Context())) })
			}
			wg.Wait()

			require.Equal(t, 1, conn.described)
			require.Len(t, conn.inserts, 10)
			for _, insert := range conn.inserts {
				require.NotContains(t, insert, test.column)
			}
		})
	}
}

func TestSchemaDetectionRefusedAtStart(t *testing.T) {
	var retry schemaRetry
	retry.failed(fmt.Errorf("get table columns: %w", &clickhouse.Exception{Code: 201}))
	require.NoError(t, retry.run(func() error { return errors.New("must not be called") }))
}
