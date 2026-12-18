// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"errors"
	"testing"

	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

func TestSQLServerTokenUsesProviderCredential(t *testing.T) {
	tests := []struct {
		name         string
		port         uint64
		wantEndpoint string
	}{
		{name: "with port", port: 1433, wantEndpoint: "example.database.windows.net:1433"},
		{name: "without port", wantEndpoint: "example.database.windows.net"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &staticCredentialProvider{
				credential: &dbauth.Credential{Secret: "short-lived-token"},
			}
			token, err := sqlServerToken(t.Context(),
				msdsn.Config{Host: "example.database.windows.net", Port: tt.port, User: "collector"},
				func() dbauth.Provider { return provider })
			require.NoError(t, err)
			require.Equal(t, "short-lived-token", token)
			require.Equal(t, tt.wantEndpoint, provider.request.Endpoint)
			require.Equal(t, "collector", provider.request.Username)
		})
	}
}

var errTokenAcquisition = errors.New("token acquisition failed")

func TestSQLServerTokenErrors(t *testing.T) {
	tests := []struct {
		name     string
		provider dbauth.Provider
		wantErr  error
	}{
		{name: "provider not available before start", wantErr: errProviderNotAvailable},
		{
			name:     "provider error",
			provider: &staticCredentialProvider{err: errTokenAcquisition},
			wantErr:  errTokenAcquisition,
		},
		{
			name:     "nil credential",
			provider: &staticCredentialProvider{},
			wantErr:  errNilCredential,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := sqlServerToken(t.Context(), msdsn.Config{Host: "localhost", Port: 1433}, func() dbauth.Provider { return tt.provider })
			require.ErrorIs(t, err, tt.wantErr)
			require.ErrorContains(t, err, "failed to resolve SQL Server credential")
		})
	}
}

func TestNewSQLServerCredentialConnector(t *testing.T) {
	for _, driver := range []string{sqlquery.DriverAzureSQL, sqlquery.DriverSQLServer} {
		t.Run(driver, func(t *testing.T) {
			connector, err := newSQLServerCredentialConnector(sqlquery.Config{
				Driver:   driver,
				Host:     `example.database.windows.net\instance`,
				Port:     1433,
				Database: "metrics",
			}, func() dbauth.Provider { return &staticCredentialProvider{} })
			require.NoError(t, err)
			require.NotNil(t, connector)
		})
	}
}

func TestSQLServerUsesFedAuth(t *testing.T) {
	tests := []struct {
		name   string
		params map[string]any
		want   bool
	}{
		{name: "no additional params"},
		{name: "other params", params: map[string]any{"encrypt": "true"}},
		{name: "fedauth", params: map[string]any{"fedauth": "ActiveDirectoryDefault"}, want: true},
		{name: "mixed case", params: map[string]any{"FedAuth": "ActiveDirectoryMSI"}, want: true},
		{name: "empty value", params: map[string]any{"fedauth": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SQLServerUsesFedAuth(sqlquery.Config{
				Driver: sqlquery.DriverSQLServer, Host: "localhost", Port: 1433, Database: "metrics",
				AdditionalParams: tt.params,
			})
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestParseSQLServerDataSourceKeepsUsername(t *testing.T) {
	dsnConfig, err := parseSQLServerDataSource(sqlquery.Config{
		Driver: sqlquery.DriverSQLServer, Host: "localhost", Port: 1433, Database: "metrics", Username: "collector",
	})
	require.NoError(t, err)
	require.Equal(t, "collector", dsnConfig.User)
	require.Equal(t, "localhost", dsnConfig.Host)
	require.Equal(t, uint64(1433), dsnConfig.Port)
}

func TestNewCredentialDB(t *testing.T) {
	getProvider := func() dbauth.Provider { return &staticCredentialProvider{} }
	for _, driver := range []string{sqlquery.DriverAzureSQL, sqlquery.DriverPostgres, sqlquery.DriverSQLServer} {
		t.Run(driver, func(t *testing.T) {
			db, err := NewCredentialDB(sqlquery.Config{
				Driver: driver, Host: "localhost", Port: 1433, Database: "metrics", Username: "collector",
			}, 2, getProvider)
			require.NoError(t, err)
			require.Equal(t, 2, db.Stats().MaxOpenConnections)
			require.NoError(t, db.Close())
		})
	}

	_, err := NewCredentialDB(sqlquery.Config{Driver: sqlquery.DriverMySQL}, 0, getProvider)
	require.ErrorContains(t, err, `'db_auth' is not supported with the "mysql" driver`)
}

func TestCredentialPoolReusesDB(t *testing.T) {
	pool := NewCredentialPool(sqlquery.Config{
		Driver: sqlquery.DriverAzureSQL, Host: "localhost", Port: 1433, Database: "metrics",
	}, 0, func() dbauth.Provider { return &staticCredentialProvider{} })
	first, err := pool.DB()
	require.NoError(t, err)
	second, err := pool.DB()
	require.NoError(t, err)
	require.Same(t, first, second)
	require.NoError(t, first.Close())
}
