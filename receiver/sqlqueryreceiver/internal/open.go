// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver/internal"

import (
	"database/sql"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
)

// Open is [sql.Open] for the driver names accepted by the receiver configuration.
func Open(driver, dsn string) (*sql.DB, error) {
	if driver == sqlquery.DriverDB2 {
		return openDB2(dsn)
	}
	return sql.Open(driver, dsn)
}
