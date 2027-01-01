// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && amd64)

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver/internal"

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"time"

	_ "github.com/ibmdb/go_ibm_db" // register the "go_ibm_db" driver

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

const db2MaxIdleTime = 4 * time.Minute

var sharedDB2Logins = newDB2Logins()

// db2EnvDefaults are set before the Db2 CLI library is loaded, unless the operator
// already set the variable.
var db2EnvDefaults = map[string]string{
	// The driver downloads the library from the internet by default. A collector must
	// not fetch native code on its own.
	"IBM_DB_AUTO_DOWNLOAD": "0",
	// The library returns text in the code page of the process locale. Without a UTF-8
	// locale (common in containers and systemd units) that is Latin-1, and accented
	// attribute values would be invalid in OTLP. 1208 is UTF-8.
	"DB2CODEPAGE": "1208",
}

// openDB2 does not load the Db2 CLI library: the driver does so on the first
// connection. A missing library is therefore a scrape error, not a startup failure.
func openDB2(dsn string) (*sql.DB, error) {
	for name, value := range db2EnvDefaults {
		if _, ok := os.LookupEnv(name); ok {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return nil, fmt.Errorf("failed to set %s for the Db2 CLI library: %w", name, err)
		}
	}
	// sql.Open only looks up the registered driver here: it does not connect.
	db, err := sql.Open("go_ibm_db", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	inner, err := db.Driver().(driver.DriverContext).OpenConnector(dsn)
	if err != nil {
		return nil, err
	}
	connector := &db2Connector{Connector: inner, logins: sharedDB2Logins, key: dsn, connectLimit: db2ConnectLimit}
	if timeout := sqlquery.DB2QueryTimeout(dsn); timeout > 0 {
		connector.queryLimit = timeout + db2QueryLimitMargin
	}
	pool := sql.OpenDB(connector)
	// With a long collection interval, a firewall may silently drop the idle connection
	// between two collections. It also frees the server thread that it would hold.
	pool.SetConnMaxIdleTime(db2MaxIdleTime)
	return pool, nil
}
