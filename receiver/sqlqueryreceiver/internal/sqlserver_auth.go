// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver/internal"

import (
	"context"
	"database/sql/driver"
	"fmt"
	"net"
	"strconv"
	"strings"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

// sqlServerFedAuthParameter is the connection parameter that selects the
// driver's own federated authentication. msdsn.Parse stores parameter names in
// lower case, so this matches however the user capitalized it.
const sqlServerFedAuthParameter = "fedauth"

// SQLServerUsesFedAuth reports whether the connection settings in cfg ask the
// SQL Server driver for its own federated authentication, as the driver itself
// parses them.
func SQLServerUsesFedAuth(cfg sqlquery.Config) (bool, error) {
	dsnConfig, err := parseSQLServerDataSource(cfg)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(dsnConfig.Parameters[sqlServerFedAuthParameter]) != "", nil
}

// parseSQLServerDataSource builds the data source for cfg and parses it the
// way the SQL Server driver does.
func parseSQLServerDataSource(cfg sqlquery.Config) (msdsn.Config, error) {
	dataSource, err := sqlquery.BuildDataSourceString(cfg)
	if err != nil {
		return msdsn.Config{}, fmt.Errorf("failed to build SQL Server data source: %w", err)
	}
	dsnConfig, err := msdsn.Parse(dataSource)
	if err != nil {
		return msdsn.Config{}, fmt.Errorf("failed to parse SQL Server data source: %w", err)
	}
	return dsnConfig, nil
}

// newSQLServerCredentialConnector returns a connector that logs in to SQL Server
// with an access token requested from the configured provider every time a
// physical connection opens, so expiring tokens are refreshed.
func newSQLServerCredentialConnector(cfg sqlquery.Config, getProvider CredentialProviderFunc) (driver.Connector, error) {
	dsnConfig, err := parseSQLServerDataSource(cfg)
	if err != nil {
		return nil, err
	}

	endpoint := dsnConfig.Host
	if dsnConfig.Port != 0 {
		endpoint = net.JoinHostPort(dsnConfig.Host, strconv.FormatUint(dsnConfig.Port, 10))
	}
	username := dsnConfig.User
	connector, err := mssql.NewSecurityTokenConnector(dsnConfig, func(ctx context.Context) (string, error) {
		return sqlServerToken(ctx, endpoint, username, getProvider)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create SQL Server connector: %w", err)
	}
	return connector, nil
}

func sqlServerToken(ctx context.Context, endpoint, username string, getProvider CredentialProviderFunc) (string, error) {
	credential, err := requestCredential(ctx, getProvider, dbauth.Request{
		Endpoint: endpoint,
		Username: username,
	})
	if err != nil {
		return "", fmt.Errorf("failed to resolve SQL Server credential: %w", err)
	}
	return credential.Secret, nil
}
