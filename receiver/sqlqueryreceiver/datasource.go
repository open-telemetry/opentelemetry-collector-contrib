// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlqueryreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver"

import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"

func resolveDataSource(cfg sqlquery.Config) (string, error) {
	dataSource := string(cfg.DataSource)
	if dataSource == "" {
		var err error
		if dataSource, err = sqlquery.BuildDataSourceString(cfg); err != nil {
			return "", err
		}
	}
	if cfg.Driver == sqlquery.DriverDB2 {
		dataSource = sqlquery.WithDB2Timeouts(dataSource, cfg.Timeout)
	}
	return dataSource, nil
}
