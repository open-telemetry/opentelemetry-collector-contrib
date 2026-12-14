// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver/internal"

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"strconv"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

// newSQLServerCredentialConnector returns a connector that logs in to SQL Server
// with an access token requested from the configured provider every time a
// physical connection opens, so expiring tokens are refreshed.
func newSQLServerCredentialConnector(cfg sqlquery.Config, getProvider CredentialProviderFunc) (driver.Connector, error) {
	cfg.Password = ""
	dataSource, err := sqlquery.BuildDataSourceString(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build SQL Server data source: %w", err)
	}
	dsnConfig, err := msdsn.Parse(dataSource)
	if err != nil {
		return nil, fmt.Errorf("failed to parse SQL Server data source: %w", err)
	}

	endpoint := dsnConfig.Host
	if dsnConfig.Port != 0 {
		endpoint = net.JoinHostPort(dsnConfig.Host, strconv.FormatUint(dsnConfig.Port, 10))
	}
	username := cfg.Username
	connector, err := mssql.NewSecurityTokenConnector(dsnConfig, func(ctx context.Context) (string, error) {
		return sqlServerToken(ctx, endpoint, username, getProvider)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create SQL Server connector: %w", err)
	}
	return connector, nil
}

func sqlServerToken(ctx context.Context, endpoint, username string, getProvider CredentialProviderFunc) (string, error) {
	provider := getProvider()
	if provider == nil {
		return "", errors.New("failed to resolve SQL Server credential: db_auth provider is not resolved")
	}
	credential, err := provider.GetCredential(ctx, dbauth.Request{
		Endpoint: endpoint,
		Username: username,
	})
	if err != nil {
		return "", fmt.Errorf("failed to resolve SQL Server credential: %w", err)
	}
	if credential == nil {
		return "", errors.New("failed to resolve SQL Server credential: provider returned a nil credential")
	}
	return credential.Secret, nil
}
