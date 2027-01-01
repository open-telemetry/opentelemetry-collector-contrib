// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver/internal"

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	db2LoginBackoffMin = 5 * time.Minute
	db2LoginBackoffMax = time.Hour

	db2ConnectLimit = 30 * time.Second
	// db2QueryLimitMargin gives the server time to end the query by itself.
	db2QueryLimitMargin = 30 * time.Second
)

// db2ServerError matches the product name in errors that come from the server. It is
// "DB2/LINUXX8664" and similar on Linux, Unix and Windows, "DB2" on z/OS, "AS" on Db2 for i.
var db2ServerError = regexp.MustCompile(`\[(DB2|AS|DSN)[^\]]*\]`)

// db2Connector wraps the connector of the IBM driver to keep its failures inside the
// query that caused them:
//   - a call that does not return, for example because the server is frozen, is abandoned
//     after a limit, so that it blocks neither the receiver nor its shutdown;
//   - a panic in the driver becomes an error instead of ending the collector;
//   - queries always use a prepared statement, because the direct path of the driver
//     leaks the cursor when it rejects the type of a column;
//   - after a rejected login, new logins wait, so that a wrong password does not lock
//     the database user.
type db2Connector struct {
	driver.Connector
	logins       *db2Logins
	key          string
	connectLimit time.Duration
	queryLimit   time.Duration // 0 means no limit
}

func (c *db2Connector) Connect(ctx context.Context) (driver.Conn, error) {
	login := c.logins.get(c.key)
	// One login at a time per user: when the first one is rejected, the others are not sent.
	login.connecting.Lock()
	defer login.connecting.Unlock()
	if err := login.blocked(c.logins.now()); err != nil {
		return nil, err
	}

	var inner driver.Conn
	// The caller's cancellation must not reach a login that outlives this call.
	connectCtx := context.WithoutCancel(ctx)
	_, err := db2Call(c.connectLimit, func() (err error) {
		inner, err = c.Connector.Connect(connectCtx)
		login.done(err, c.logins.now())
		return err
	}, func(error) {
		// Abandoned earlier and finished now.
		login.setPending(false)
		if inner != nil {
			_ = inner.Close()
		}
	}, func() { login.setPending(true) })
	if err != nil {
		return nil, err
	}
	return &db2Conn{inner: inner, limit: c.queryLimit}, nil
}

// db2Call runs f, which calls the IBM driver, and turns a panic into an error. If f does
// not return within the limit, it is abandoned: onAbandon is called before db2Call
// returns, and onLate when f finally ends. The returned channel is closed at that point.
// The results of f may only be read if db2Call did not abandon it.
func db2Call(limit time.Duration, f func() error, onLate func(error), onAbandon func()) (<-chan struct{}, error) {
	var (
		err      error
		finished = make(chan struct{})
	)
	go func() {
		defer close(finished)
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("the Db2 driver panicked: %v", r)
			}
		}()
		err = f()
	}()

	var expired <-chan time.Time
	if limit > 0 {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case <-finished:
		return nil, err
	case <-expired:
	}

	onAbandon()
	late := make(chan struct{})
	go func() {
		defer close(late)
		defer func() { _ = recover() }() // closing after a failure may panic too
		<-finished
		onLate(err)
	}()
	return late, fmt.Errorf("no answer from the Db2 server after %s", limit)
}

// db2Logins holds the state of logins per connection string. It is shared by all
// receivers, because the database counts the failures of the user and not of a pool.
type db2Logins struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[string]*db2Login
}

type db2Login struct {
	connecting sync.Mutex

	mu      sync.Mutex // guards the fields below
	pending bool       // an abandoned login has not finished yet
	until   time.Time
	backoff time.Duration
	err     error
}

func newDB2Logins() *db2Logins {
	return &db2Logins{now: time.Now, m: map[string]*db2Login{}}
}

func (l *db2Logins) get(key string) *db2Login {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m[key] == nil {
		l.m[key] = &db2Login{}
	}
	return l.m[key]
}

func (l *db2Login) blocked(now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending {
		return errors.New("a previous connection attempt is still waiting for the Db2 server")
	}
	if wait := l.until.Sub(now); wait > 0 {
		return fmt.Errorf("not connecting for another %s to avoid locking the database user: %w",
			wait.Round(time.Second), l.err)
	}
	return nil
}

func (l *db2Login) setPending(pending bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pending = pending
}

func (l *db2Login) done(err error, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case err == nil:
		l.backoff = 0
	case strings.Contains(err.Error(), "SQL30082N"): // user or password rejected
		l.backoff = min(max(2*l.backoff, db2LoginBackoffMin), db2LoginBackoffMax)
		l.until = now.Add(l.backoff)
		l.err = err
	}
}

// db2Conn deliberately does not implement [driver.QueryerContext], so that
// database/sql prepares every query. database/sql serializes the calls to a connection.
type db2Conn struct {
	inner driver.Conn
	limit time.Duration
	bad   bool
	// late is set once a call was abandoned, and closed when that call ends. Until then
	// nothing else may use the connection.
	late <-chan struct{}
}

var (
	_ driver.Conn             = (*db2Conn)(nil)
	_ driver.Validator        = (*db2Conn)(nil)
	_ driver.StmtQueryContext = (*db2Stmt)(nil)
)

// IsValid makes the pool discard the connection after a failure that may leave a cursor
// or a unit of work open on the server. Closing the connection releases both.
func (c *db2Conn) IsValid() bool { return !c.bad }

// call runs f within the limit. The connection is kept only after an ordinary SQL error,
// which the server reports with its product name, as in "[DB2/LINUXX8664] SQL0204N".
// Anything else comes from the client side: a lost connection, or a result that the
// driver could not handle after the server had already opened the cursor.
// SQL0952N is a query timeout.
func (c *db2Conn) call(f func() error) error {
	if c.late != nil {
		return errors.New("the connection is still waiting for the Db2 server")
	}
	late, err := db2Call(c.limit, f, func(error) {}, func() {})
	c.late = late
	if err == nil || errors.Is(err, io.EOF) {
		return err
	}
	if msg := err.Error(); !db2ServerError.MatchString(msg) || strings.Contains(msg, "SQL0952N") {
		c.bad = true
	}
	return err
}

func (c *db2Conn) Prepare(query string) (driver.Stmt, error) {
	var inner driver.Stmt
	if err := c.call(func() (err error) {
		inner, err = c.inner.Prepare(query)
		return err
	}); err != nil {
		return nil, err
	}
	return &db2Stmt{inner: inner, conn: c, inputs: inner.NumInput()}, nil
}

func (c *db2Conn) Close() error {
	if c.late != nil {
		// Disconnecting also releases the statements of the abandoned call.
		go func() {
			defer func() { _ = recover() }()
			<-c.late
			_ = c.inner.Close()
		}()
		return nil
	}
	return c.call(c.inner.Close)
}

func (*db2Conn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not supported by the db2 driver of this receiver")
}

type db2Stmt struct {
	inner  driver.Stmt
	conn   *db2Conn
	inputs int
}

func (s *db2Stmt) Close() error { return s.conn.call(s.inner.Close) }

func (s *db2Stmt) NumInput() int { return s.inputs }

func (*db2Stmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("only queries are supported by the db2 driver of this receiver")
}

func (s *db2Stmt) Query(args []driver.Value) (driver.Rows, error) {
	var inner driver.Rows
	if err := s.conn.call(func() (err error) {
		inner, err = s.inner.Query(args) //nolint:staticcheck // the driver ignores the context while the query runs
		return err
	}); err != nil {
		return nil, err
	}
	return &db2Rows{inner: inner, conn: s.conn, columns: inner.Columns()}, nil
}

func (s *db2Stmt) QueryContext(ctx context.Context, named []driver.NamedValue) (driver.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	args := make([]driver.Value, len(named))
	for i, n := range named {
		args[i] = n.Value
	}
	return s.Query(args)
}

type db2Rows struct {
	inner   driver.Rows
	conn    *db2Conn
	columns []string
}

func (r *db2Rows) Columns() []string { return r.columns }

func (r *db2Rows) Close() error { return r.conn.call(r.inner.Close) }

func (r *db2Rows) Next(dest []driver.Value) error {
	// An abandoned call may still write its row, so it must not write to dest.
	row := make([]driver.Value, len(dest))
	if err := r.conn.call(func() error { return r.inner.Next(row) }); err != nil {
		return err
	}
	copy(dest, row)
	return nil
}
