// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlquery // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"

import (
	"context"
	"database/sql"
)

// These are wrappers and interfaces around SQL.DB so that it can be swapped out for testing.

type Db interface {
	QueryContext(ctx context.Context, query string, args ...any) (rows, error)
}

type rows interface {
	ColumnTypes() ([]colType, error)
	Next() bool
	Scan(dest ...any) error
	Close() error
	Err() error
}

type colType interface {
	Name() string
}

type DbWrapper struct {
	Db *sql.DB
}

func (d DbWrapper) QueryContext(ctx context.Context, query string, args ...any) (rows, error) { //revive:disable-line:unexported-return
	rows, err := d.Db.QueryContext(ctx, query, args...)
	return rowsWrapper{rows}, err
}

// ConnWrapper wraps a dedicated *sql.Conn so a sequence of calls share one connection.
type ConnWrapper struct {
	Conn *sql.Conn
}

func (c ConnWrapper) QueryContext(ctx context.Context, query string, args ...any) (rows, error) { //revive:disable-line:unexported-return
	r, err := c.Conn.QueryContext(ctx, query, args...)
	return rowsWrapper{r}, err
}

type rowsWrapper struct {
	rows *sql.Rows
}

func (r rowsWrapper) ColumnTypes() ([]colType, error) {
	types, err := r.rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	var out []colType
	for _, columnType := range types {
		out = append(out, colWrapper{columnType})
	}
	return out, nil
}

func (r rowsWrapper) Next() bool {
	return r.rows.Next()
}

func (r rowsWrapper) Scan(dest ...any) error {
	return r.rows.Scan(dest...)
}

func (r rowsWrapper) Close() error {
	return r.rows.Close()
}

func (r rowsWrapper) Err() error {
	return r.rows.Err()
}

type colWrapper struct {
	ct *sql.ColumnType
}

func (c colWrapper) Name() string {
	return c.ct.Name()
}
