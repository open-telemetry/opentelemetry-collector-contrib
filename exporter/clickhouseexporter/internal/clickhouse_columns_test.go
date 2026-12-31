// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/stretchr/testify/require"
)

type describeConn struct {
	driver.Conn
	rows *describeRows
}

func (c describeConn) Query(context.Context, string, ...any) (driver.Rows, error) { return c.rows, nil }

// describeRows is the description of one table column.
type describeRows struct {
	driver.Rows
	types  []reflect.Type
	read   bool
	closed bool
}

type describeType struct {
	driver.ColumnType
	scan reflect.Type
}

func (t describeType) ScanType() reflect.Type { return t.scan }

func (r *describeRows) ColumnTypes() (types []driver.ColumnType) {
	for _, scan := range r.types {
		types = append(types, describeType{scan: scan})
	}
	return types
}

func (r *describeRows) Next() bool {
	first := !r.read
	r.read = true
	return first
}

func (r *describeRows) Scan(dest ...any) error {
	if len(dest) != len(r.types) {
		return fmt.Errorf("expected %d destinations, got %d", len(r.types), len(dest))
	}
	for i, d := range dest {
		if got := reflect.TypeOf(d).Elem(); got != r.types[i] {
			return fmt.Errorf("destination %d is %s, want %s", i, got, r.types[i])
		}
	}
	*dest[0].(*string) = "Timestamp"
	return nil
}

func (r *describeRows) Close() error {
	r.closed = true
	return nil
}

func TestGetTableColumns(t *testing.T) {
	text, number := reflect.TypeFor[string](), reflect.TypeFor[uint8]()
	for name, types := range map[string][]reflect.Type{
		"default":                          {text, text, text, text, text, text, text},
		"describe_compact_output":          {text, text},
		"describe_include_virtual_columns": {text, text, text, text, text, text, text, number},
	} {
		t.Run(name, func(t *testing.T) {
			rows := &describeRows{types: types}
			columns, err := GetTableColumns(t.Context(), describeConn{rows: rows}, "default", "otel_logs")
			require.NoError(t, err)
			require.Equal(t, []string{"Timestamp"}, columns)
			require.True(t, rows.closed)
		})
	}

	t.Run("empty result", func(t *testing.T) {
		rows := &describeRows{}
		_, err := GetTableColumns(t.Context(), describeConn{rows: rows}, "default", "otel_logs")
		require.Error(t, err)
		require.True(t, rows.closed)
	})
}
