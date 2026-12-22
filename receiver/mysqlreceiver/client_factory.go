// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mysqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mysqlreceiver"

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/go-sql-driver/mysql"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
)

type mySQLClientFactory interface {
	connect(ctx context.Context) (client, error)
	setCredentialProvider(provider dbauth.Provider)
	close() error
}

func newClientFactory(cfg *Config, receiverID component.ID) (mySQLClientFactory, error) {
	base, err := buildMySQLConfig(cfg, receiverID)
	if err != nil {
		return nil, err
	}
	return &defaultClientFactory{
		baseConfig:       base,
		stmtEvents:       cfg.StatementEvents,
		explainProcedure: cfg.ExplainProcedure,
	}, nil
}

type defaultClientFactory struct {
	baseConfig       mySQLConfig
	stmtEvents       StatementEventsConfig
	explainProcedure string
}

func (d *defaultClientFactory) setCredentialProvider(provider dbauth.Provider) {
	d.baseConfig.credentialProvider = provider
}

func (d *defaultClientFactory) connect(ctx context.Context) (client, error) {
	db, err := getDB(ctx, d.baseConfig)
	if err != nil {
		return nil, err
	}
	c := newMySQLClientFromDB(db, d.stmtEvents)
	c.database = d.baseConfig.database
	c.explainProcedure = d.explainProcedure
	c.populateDBVersion()
	return c, nil
}

func (*defaultClientFactory) close() error {
	return nil
}

func buildMySQLConfig(cfg *Config, receiverID component.ID) (mySQLConfig, error) {
	mc := mySQLConfig{
		username:             cfg.Username,
		password:             string(cfg.Password),
		database:             cfg.Database,
		allowNativePasswords: cfg.AllowNativePasswords,
		address:              cfg.AddrConfig,
	}
	tlsCfg, err := cfg.TLS.LoadTLSConfig(context.Background())
	if err != nil {
		return mc, err
	}
	if tlsCfg != nil {
		tlsConfigName := mysqlTLSConfigName(receiverID, cfg.AddrConfig.Endpoint)
		if err := registerMySQLTLSConfig(tlsConfigName, tlsCfg); err != nil {
			return mc, err
		}
		mc.tlsConfigName = tlsConfigName
	}
	return mc, nil
}

func mysqlTLSConfigName(receiverID component.ID, endpoint string) string {
	seed := receiverID.String()
	if seed == "" {
		seed = endpoint
	}
	name := "otel_" + strings.NewReplacer(":", "_", "/", "_", " ", "_").Replace(seed)
	if len(name) <= 64 {
		return name
	}
	sum := sha256.Sum256([]byte(seed))
	return "otel_" + hex.EncodeToString(sum[:8])
}

func registerMySQLTLSConfig(name string, tlsCfg *tls.Config) error {
	return mysql.RegisterTLSConfig(name, tlsCfg)
}

// sessionLockWaitTimeoutSeconds caps how long any statement this receiver runs
// waits for a metadata lock (and a row lock, which it never takes). The server
// default is one year, and the receiver's own statements can conflict with an
// application's: EXPLAIN opens the tables it names, so during a metadata-lock
// pile-up -- an ALTER waiting on an open transaction, with statements queued
// behind it -- explaining the idle holder's last statement or a queued
// statement joins that queue and would hang the scrape for as long as the
// block lasts. Applied to every connection through the driver, so it covers
// EXPLAIN, a custom explain_procedure and every other query, the same way the
// Datadog MySQL integration sets LOCK_WAIT_TIMEOUT=5 on each connection.
const sessionLockWaitTimeoutSeconds = "5"

type mySQLConfig struct {
	username             string
	password             string
	database             string
	allowNativePasswords bool
	tlsConfigName        string
	address              confignet.AddrConfig
	credentialProvider   dbauth.Provider
}

func (c mySQLConfig) driverConfig(ctx context.Context) (*mysql.Config, error) {
	username, password := c.username, c.password
	if c.credentialProvider != nil {
		cred, credErr := c.credentialProvider.GetCredential(ctx, dbauth.Request{
			Endpoint: c.address.Endpoint,
			Username: c.username,
		})
		if credErr != nil {
			return nil, errors.New("resolve credential: " + credErr.Error())
		}
		if cred == nil {
			return nil, errors.New("resolve credential: provider returned a nil credential")
		}
		password = cred.Secret
		if cred.Username != nil {
			username = *cred.Username
		}
	}

	return &mysql.Config{
		User:                    username,
		Passwd:                  password,
		Net:                     string(c.address.Transport),
		Addr:                    c.address.Endpoint,
		DBName:                  c.database,
		AllowNativePasswords:    c.allowNativePasswords,
		AllowCleartextPasswords: c.credentialProvider != nil,
		TLSConfig:               c.tlsConfigName,
		// Params the driver does not recognize are sent as SET <name>=<value>
		// on every new connection, so pooled connections all carry the cap.
		Params: map[string]string{"lock_wait_timeout": sessionLockWaitTimeoutSeconds},
	}, nil
}

func (c mySQLConfig) ConnectionString(ctx context.Context) (string, error) {
	driverConf, err := c.driverConfig(ctx)
	if err != nil {
		return "", err
	}
	return driverConf.FormatDSN(), nil
}

func getDB(ctx context.Context, cfg mySQLConfig) (*sql.DB, error) {
	if cfg.credentialProvider != nil {
		return sql.OpenDB(&credentialConnector{cfg: cfg}), nil
	}
	driverConf, err := cfg.driverConfig(ctx)
	if err != nil {
		return nil, err
	}
	connector, err := mysql.NewConnector(driverConf)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}

type credentialConnector struct {
	cfg mySQLConfig
}

func (c *credentialConnector) Connect(ctx context.Context) (driver.Conn, error) {
	driverConf, err := c.cfg.driverConfig(ctx)
	if err != nil {
		return nil, err
	}
	connector, err := mysql.NewConnector(driverConf)
	if err != nil {
		return nil, err
	}
	return connector.Connect(ctx)
}

func (*credentialConnector) Driver() driver.Driver { return &mysql.MySQLDriver{} }
