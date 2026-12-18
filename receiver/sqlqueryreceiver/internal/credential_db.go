// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver/internal"

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

var (
	errProviderNotAvailable = errors.New("the 'db_auth' extension cannot be used before the receiver has started")
	errNilCredential        = errors.New("the 'db_auth' extension returned no credential")
)

// CredentialProviderFunc returns the provider resolved from the Collector host.
type CredentialProviderFunc func() dbauth.Provider

func requestCredential(ctx context.Context, getProvider CredentialProviderFunc, request dbauth.Request) (*dbauth.Credential, error) {
	provider := getProvider()
	if provider == nil {
		return nil, errProviderNotAvailable
	}
	credential, err := provider.GetCredential(ctx, request)
	if err != nil {
		return nil, err
	}
	if credential == nil {
		return nil, errNilCredential
	}
	return credential, nil
}

// NewCredentialDB creates a SQL pool that requests a credential for every new connection.
func NewCredentialDB(cfg sqlquery.Config, maxOpenConns int, getProvider CredentialProviderFunc) (*sql.DB, error) {
	connector, err := newCredentialConnector(cfg, getProvider)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(maxOpenConns)
	return db, nil
}

func newCredentialConnector(cfg sqlquery.Config, getProvider CredentialProviderFunc) (driver.Connector, error) {
	switch cfg.Driver {
	case sqlquery.DriverAzureSQL, sqlquery.DriverSQLServer:
		return newSQLServerCredentialConnector(cfg, getProvider)
	case sqlquery.DriverPostgres:
		return newPostgreSQLCredentialConnector(cfg, getProvider)
	default:
		return nil, fmt.Errorf("'db_auth' is not supported with the %q driver", cfg.Driver)
	}
}

// NewCredentialPool returns a lazy, shared database pool backed by NewCredentialDB.
func NewCredentialPool(cfg sqlquery.Config, maxOpenConns int, getProvider CredentialProviderFunc) interface {
	DB() (*sql.DB, error)
} {
	return &credentialPool{
		config:       cfg,
		maxOpenConns: maxOpenConns,
		getProvider:  getProvider,
	}
}

type credentialPool struct {
	mu           sync.Mutex
	config       sqlquery.Config
	maxOpenConns int
	getProvider  CredentialProviderFunc
	db           *sql.DB
}

func (p *credentialPool) DB() (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.db == nil {
		db, err := NewCredentialDB(p.config, p.maxOpenConns, p.getProvider)
		if err != nil {
			return nil, err
		}
		p.db = db
	}
	return p.db, nil
}
