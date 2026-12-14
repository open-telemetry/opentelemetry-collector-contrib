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

	"github.com/lib/pq"
	"go.opentelemetry.io/collector/config/configopaque"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

// CredentialProviderFunc returns the provider resolved from the Collector host.
type CredentialProviderFunc func() dbauth.Provider

// newPostgreSQLCredentialConnector returns a connector that logs in to
// PostgreSQL with a password requested from the configured provider every time
// a physical connection opens, so expiring credentials are refreshed.
func newPostgreSQLCredentialConnector(cfg sqlquery.Config, getProvider CredentialProviderFunc) (driver.Connector, error) {
	return &postgresCredentialConnector{config: cfg, getProvider: getProvider}, nil
}

type postgresCredentialConnector struct {
	config      sqlquery.Config
	getProvider CredentialProviderFunc
}

func (c *postgresCredentialConnector) Connect(ctx context.Context) (driver.Conn, error) {
	dataSource, err := postgresDataSource(ctx, c.config, c.getProvider)
	if err != nil {
		return nil, err
	}
	connector, err := pq.NewConnector(dataSource)
	if err != nil {
		return nil, fmt.Errorf("failed to create PostgreSQL connector: %w", err)
	}
	return connector.Connect(ctx)
}

func postgresDataSource(ctx context.Context, config sqlquery.Config, getProvider CredentialProviderFunc) (string, error) {
	provider := getProvider()
	if provider == nil {
		return "", errors.New("failed to resolve PostgreSQL credential: db_auth provider is not resolved")
	}

	endpoint := net.JoinHostPort(config.Host, strconv.Itoa(config.Port))
	credential, err := provider.GetCredential(ctx, dbauth.Request{
		Endpoint: endpoint,
		Username: config.Username,
	})
	if err != nil {
		return "", fmt.Errorf("failed to resolve PostgreSQL credential: %w", err)
	}
	if credential == nil {
		return "", errors.New("failed to resolve PostgreSQL credential: provider returned a nil credential")
	}

	config.Password = configopaque.String(credential.Secret)
	if credential.Username != nil {
		config.Username = *credential.Username
	}
	dataSource, err := sqlquery.BuildDataSourceString(config)
	if err != nil {
		return "", fmt.Errorf("failed to build PostgreSQL data source: %w", err)
	}
	return dataSource, nil
}

func (*postgresCredentialConnector) Driver() driver.Driver {
	return &pq.Driver{}
}
