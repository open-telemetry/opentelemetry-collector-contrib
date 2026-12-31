// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package sqlserverreceiver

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

func TestReadTimeoutOr(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	require.Zero(t, cfg.ControllerConfig.Timeout)
	require.Equal(t, time.Minute, readTimeoutOr(cfg, time.Minute), "no scrape timeout: use the fallback")

	cfg.ControllerConfig.Timeout = 5 * time.Second
	require.Equal(t, 5*time.Second, readTimeoutOr(cfg, time.Minute), "an explicit scrape timeout wins")
}

func TestCheckReplica(t *testing.T) {
	for name, tc := range map[string]struct {
		serverName string
		queryErr   error
		wantErr    string
	}{
		"same replica":    {serverName: "sql1"},
		"named instance":  {serverName: `HOST1\INST`},
		"another replica": {serverName: "SQL2", wantErr: `endpoint reaches server "SQL2", not replica "SQL1"`},
		"unreachable":     {queryErr: errors.New("dial tcp: connection refused"), wantErr: "connection refused"},
		"no server name":  {serverName: "", wantErr: `endpoint reaches server "", not replica "SQL1"`},
	} {
		t.Run(name, func(t *testing.T) {
			replicaID := "SQL1"
			if name == "named instance" {
				replicaID = `HOST1\INST`
			}
			db := sql.OpenDB(serverNameConnector{name: tc.serverName, err: tc.queryErr})
			provider := &dbProvider{opened: true, db: db}
			defer func() { require.NoError(t, provider.close()) }()
			err := checkReplica(t.Context(), provider, replicaID)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	t.Run("closed pool", func(t *testing.T) {
		provider := &dbProvider{}
		require.NoError(t, provider.close())
		require.ErrorIs(t, checkReplica(t.Context(), provider, "SQL1"), errDBProviderClosed)
	})
}

// serverNameConnector is a database whose every query returns one row holding
// name, or fails with err.
type serverNameConnector struct {
	name string
	err  error
}

func (c serverNameConnector) Connect(context.Context) (driver.Conn, error) {
	return serverNameConn(c), nil
}
func (serverNameConnector) Driver() driver.Driver { return nil }

type serverNameConn serverNameConnector

func (serverNameConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (serverNameConn) Close() error                        { return nil }
func (serverNameConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }

func (c serverNameConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.err != nil {
		return nil, c.err
	}
	return &serverNameRows{name: c.name}, nil
}

type serverNameRows struct {
	name string
	done bool
}

func (*serverNameRows) Columns() []string { return []string{"server_name"} }
func (*serverNameRows) Close() error      { return nil }

func (r *serverNameRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.name
	return nil
}
