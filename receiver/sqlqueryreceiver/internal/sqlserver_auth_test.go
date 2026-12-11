// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

func TestSQLServerTokenUsesProviderCredential(t *testing.T) {
	provider := &staticCredentialProvider{
		credential: &dbauth.Credential{Secret: "short-lived-token"},
	}

	token, err := sqlServerToken(t.Context(), "example.database.windows.net:1433", "collector",
		func() dbauth.Provider { return provider })
	require.NoError(t, err)
	require.Equal(t, "short-lived-token", token)
	require.Equal(t, "example.database.windows.net:1433", provider.request.Endpoint)
	require.Equal(t, "collector", provider.request.Username)
}

func TestSQLServerTokenErrors(t *testing.T) {
	tests := []struct {
		name     string
		provider dbauth.Provider
		wantErr  string
	}{
		{name: "unresolved provider", wantErr: "db_auth provider is not resolved"},
		{
			name:     "provider error",
			provider: &staticCredentialProvider{err: errors.New("token acquisition failed")},
			wantErr:  "token acquisition failed",
		},
		{
			name:     "nil credential",
			provider: &staticCredentialProvider{},
			wantErr:  "provider returned a nil credential",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := sqlServerToken(t.Context(), "localhost:1433", "", func() dbauth.Provider { return tt.provider })
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestNewSQLServerCredentialConnector(t *testing.T) {
	for _, driver := range []string{sqlquery.DriverSQLServer, sqlquery.DriverAzureSQL} {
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

func TestNewCredentialDB(t *testing.T) {
	getProvider := func() dbauth.Provider { return &staticCredentialProvider{} }
	for _, driver := range []string{sqlquery.DriverPostgres, sqlquery.DriverSQLServer, sqlquery.DriverAzureSQL} {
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
