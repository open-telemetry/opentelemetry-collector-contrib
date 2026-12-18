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

// msdsn.Parse lowercases parameter names.
const sqlServerFedAuthParameter = "fedauth"

// SQLServerUsesFedAuth reports whether cfg enables the driver's own federated authentication.
func SQLServerUsesFedAuth(cfg sqlquery.Config) (bool, error) {
	dsnConfig, err := parseSQLServerDataSource(cfg)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(dsnConfig.Parameters[sqlServerFedAuthParameter]) != "", nil
}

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

func newSQLServerCredentialConnector(cfg sqlquery.Config, getProvider CredentialProviderFunc) (driver.Connector, error) {
	dsnConfig, err := parseSQLServerDataSource(cfg)
	if err != nil {
		return nil, err
	}

	connector, err := mssql.NewSecurityTokenConnector(dsnConfig, func(ctx context.Context) (string, error) {
		return sqlServerToken(ctx, dsnConfig, getProvider)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create SQL Server connector: %w", err)
	}
	return connector, nil
}

func sqlServerToken(ctx context.Context, dsnConfig msdsn.Config, getProvider CredentialProviderFunc) (string, error) {
	endpoint := dsnConfig.Host
	if dsnConfig.Port != 0 {
		endpoint = net.JoinHostPort(dsnConfig.Host, strconv.FormatUint(dsnConfig.Port, 10))
	}
	credential, err := requestCredential(ctx, getProvider, dbauth.Request{
		Endpoint: endpoint,
		Username: dsnConfig.User,
	})
	if err != nil {
		return "", fmt.Errorf("failed to resolve SQL Server credential: %w", err)
	}
	return credential.Secret, nil
}
