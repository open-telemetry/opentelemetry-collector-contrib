// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeDB2 plays the IBM driver. Its connections have a direct query path that must not be used.
type fakeDB2 struct {
	connects, closedConns, closedStmts int
	connectErr, queryErr, nextErr      error
	panicOnNext                        bool
	hangConnect, hangQuery             chan struct{}
	closed                             chan struct{}
}

func (f *fakeDB2) Driver() driver.Driver { return nil }

func (f *fakeDB2) Connect(context.Context) (driver.Conn, error) {
	f.connects++
	if f.hangConnect != nil {
		<-f.hangConnect
	}
	if f.connectErr != nil {
		return nil, f.connectErr
	}
	return &fakeDB2Conn{f}, nil
}

type fakeDB2Conn struct{ f *fakeDB2 }

func (c *fakeDB2Conn) Prepare(string) (driver.Stmt, error) { return &fakeDB2Stmt{c.f}, nil }
func (c *fakeDB2Conn) Close() error {
	c.f.closedConns++
	if c.f.closed != nil {
		close(c.f.closed)
	}
	return nil
}
func (*fakeDB2Conn) Begin() (driver.Tx, error) { return nil, errors.New("unused") }
func (*fakeDB2Conn) Query(string, []driver.Value) (driver.Rows, error) {
	panic("the direct path leaks cursors")
}

type fakeDB2Stmt struct{ f *fakeDB2 }

func (s *fakeDB2Stmt) Close() error                             { s.f.closedStmts++; return nil }
func (*fakeDB2Stmt) NumInput() int                              { return 0 }
func (*fakeDB2Stmt) Exec([]driver.Value) (driver.Result, error) { return nil, errors.New("unused") }
func (s *fakeDB2Stmt) Query([]driver.Value) (driver.Rows, error) {
	if s.f.hangQuery != nil {
		<-s.f.hangQuery
	}
	if s.f.queryErr != nil {
		return nil, s.f.queryErr
	}
	return &fakeDB2Rows{f: s.f}, nil
}

type fakeDB2Rows struct {
	f    *fakeDB2
	done bool
}

func (*fakeDB2Rows) Columns() []string { return []string{"N"} }
func (*fakeDB2Rows) Close() error      { return nil }
func (r *fakeDB2Rows) Next(dest []driver.Value) error {
	if r.f.panicOnNext {
		panic("slice bounds out of range")
	}
	if r.done {
		if r.f.nextErr != nil {
			return r.f.nextErr
		}
		return io.EOF
	}
	r.done = true
	dest[0] = int64(1)
	return nil
}

func query(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT 1 AS N FROM SYSIBM.SYSDUMMY1")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v any
		if err := rows.Scan(&v); err != nil {
			return err
		}
	}
	return rows.Err()
}

func openFake(t *testing.T, f *fakeDB2, logins *db2Logins) *sql.DB {
	db := sql.OpenDB(&db2Connector{Connector: f, logins: logins, key: "dsn", connectLimit: 100 * time.Millisecond, queryLimit: 100 * time.Millisecond})
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func TestDB2PanicBecomesError(t *testing.T) {
	f := &fakeDB2{panicOnNext: true}
	db := openFake(t, f, newDB2Logins())
	require.ErrorContains(t, query(t.Context(), db), "slice bounds out of range")
	require.Equal(t, 1, f.closedConns, "the connection must not be reused")

	f.panicOnNext = false
	require.NoError(t, query(t.Context(), db))
}

func TestDB2TimeoutDiscardsConnection(t *testing.T) {
	timeout := errors.New("SQL0952N  Processing was cancelled due to an interrupt.")
	f := &fakeDB2{nextErr: timeout}
	db := openFake(t, f, newDB2Logins())
	require.ErrorIs(t, query(t.Context(), db), timeout)
	require.Equal(t, 1, f.closedConns)

	f.nextErr, f.queryErr = nil, timeout
	require.ErrorIs(t, query(t.Context(), db), timeout)
	require.Equal(t, 2, f.closedConns)
}

func TestDB2ClientErrorsDiscardConnection(t *testing.T) {
	for _, msg := range []string{
		"unsupported column type -100",
		"SQLBindCol: {HY090} [IBM][CLI Driver] CLI0131E  Invalid string or buffer length.",
	} {
		f := &fakeDB2{queryErr: errors.New(msg)}
		db := openFake(t, f, newDB2Logins())
		require.ErrorContains(t, query(t.Context(), db), msg)
		require.Equal(t, 1, f.closedConns)
		require.Equal(t, 1, f.closedStmts)
	}
}

func TestDB2OtherErrorsKeepConnection(t *testing.T) {
	f := &fakeDB2{queryErr: errors.New("SQLExecute: {42S02} [IBM][CLI Driver][DB2/LINUXX8664] SQL0204N  undefined name")}
	db := openFake(t, f, newDB2Logins())
	for range 3 {
		require.ErrorContains(t, query(t.Context(), db), "SQL0204N")
	}
	require.Equal(t, 1, f.connects)
	require.Equal(t, 3, f.closedStmts, "every statement must be released")
}

func TestDB2RejectedLoginBacksOff(t *testing.T) {
	now := time.Now()
	logins := newDB2Logins()
	logins.now = func() time.Time { return now }
	f := &fakeDB2{connectErr: errors.New("SQL30082N  USERNAME AND/OR PASSWORD INVALID")}
	// Two pools with the same connection string, as with two receivers.
	a, b := openFake(t, f, logins), openFake(t, f, logins)

	for range 5 {
		require.ErrorContains(t, query(t.Context(), a), "SQL30082N")
		require.ErrorContains(t, query(t.Context(), b), "SQL30082N")
	}
	require.Equal(t, 1, f.connects)

	now = now.Add(db2LoginBackoffMin)
	require.Error(t, query(t.Context(), a))
	require.Equal(t, 2, f.connects)
	now = now.Add(db2LoginBackoffMin)
	require.Error(t, query(t.Context(), a))
	require.Equal(t, 2, f.connects, "the wait must double")

	now = now.Add(db2LoginBackoffMax)
	f.connectErr = nil
	require.NoError(t, query(t.Context(), a))
	require.NoError(t, query(t.Context(), b))
}

func TestDB2OtherConnectErrorsDoNotBackOff(t *testing.T) {
	f := &fakeDB2{connectErr: errors.New("SQL30081N  communication error")}
	db := openFake(t, f, newDB2Logins())
	require.Error(t, query(t.Context(), db))
	require.Error(t, query(t.Context(), db))
	require.Equal(t, 2, f.connects)
}

func TestDB2FrozenQueryIsAbandoned(t *testing.T) {
	f := &fakeDB2{hangQuery: make(chan struct{}), closed: make(chan struct{})}
	db := sql.OpenDB(&db2Connector{Connector: f, logins: newDB2Logins(), key: "dsn", connectLimit: time.Second, queryLimit: 50 * time.Millisecond})
	require.ErrorContains(t, query(t.Context(), db), "no answer from the Db2 server")
	require.NoError(t, db.Close(), "shutdown must not wait for the server")
	select {
	case <-f.closed:
		t.Fatal("the connection was closed while the driver was still using it")
	case <-time.After(50 * time.Millisecond):
	}

	close(f.hangQuery)
	select {
	case <-f.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection must be closed once the abandoned call ends")
	}
}

func TestDB2FrozenLoginIsNotRepeated(t *testing.T) {
	f := &fakeDB2{hangConnect: make(chan struct{}), closed: make(chan struct{})}
	db := openFake(t, f, newDB2Logins())
	require.ErrorContains(t, query(t.Context(), db), "no answer from the Db2 server")
	for range 3 {
		require.ErrorContains(t, query(t.Context(), db), "still waiting")
	}

	close(f.hangConnect)
	select {
	case <-f.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the late connection must be closed")
	}
	require.Equal(t, 1, f.connects)
	f.closed = nil
	require.Eventually(t, func() bool { return query(t.Context(), db) == nil }, 5*time.Second, 10*time.Millisecond)
}
