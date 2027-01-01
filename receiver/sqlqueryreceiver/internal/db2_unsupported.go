// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !(((linux || darwin) && (amd64 || arm64)) || (windows && amd64))

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver/internal"

import (
	"database/sql"
	"fmt"
	"runtime"
)

func openDB2(string) (*sql.DB, error) {
	return nil, fmt.Errorf("the db2 driver is not available on %s/%s", runtime.GOOS, runtime.GOARCH)
}
