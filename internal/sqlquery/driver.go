// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlquery // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"

const (
	DriverClickHouse = "clickhouse"
	DriverDB2        = "db2"
	DriverHDB        = "hdb"
	DriverMySQL      = "mysql"
	DriverOracle     = "oracle"
	DriverPostgres   = "postgres"
	DriverSnowflake  = "snowflake"
	DriverSQLServer  = "sqlserver"
	DriverAzureSQL   = "azuresql"
	DriverTDS        = "tds"
)

// IsValidDriver checks if the given driver name is supported
func IsValidDriver(driver string) bool {
	switch driver {
	case DriverClickHouse, DriverDB2, DriverHDB, DriverMySQL, DriverOracle, DriverPostgres, DriverSnowflake, DriverSQLServer, DriverAzureSQL, DriverTDS:
		return true
	default:
		return false
	}
}
