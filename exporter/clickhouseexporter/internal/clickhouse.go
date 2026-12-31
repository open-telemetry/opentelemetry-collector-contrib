// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/clickhouseexporter/internal"

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

const DefaultDatabase = "default"

// DatabaseFromDSN returns the database specified in the DSN. Empty if unset.
func DatabaseFromDSN(dsn string) (string, error) {
	opt, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return "", fmt.Errorf("failed to parse DSN: %w", err)
	}

	return opt.Auth.Database, nil
}

// NewClickhouseClientFromOptions creates a new ClickHouse client from a clickhouse.Options struct.
// When createSchema is true, connects to the default database since the configured database may
// not exist yet (it will be created by the schema DDL). When false, connects directly to the
// configured database.
func NewClickhouseClientFromOptions(opt *clickhouse.Options, createSchema bool) (driver.Conn, error) {
	if createSchema {
		opt.Auth.Database = DefaultDatabase
	}

	conn, err := clickhouse.Open(opt)
	if err != nil {
		return nil, err
	}

	return conn, nil
}

// GenerateTTLExpr generates a TTL expression for a ClickHouse table.
func GenerateTTLExpr(ttl time.Duration, timeField string) string {
	if ttl > 0 {
		switch {
		case ttl%(24*time.Hour) == 0:
			return fmt.Sprintf(`TTL %s + toIntervalDay(%d)`, timeField, ttl/(24*time.Hour))
		case ttl%time.Hour == 0:
			return fmt.Sprintf(`TTL %s + toIntervalHour(%d)`, timeField, ttl/time.Hour)
		case ttl%time.Minute == 0:
			return fmt.Sprintf(`TTL %s + toIntervalMinute(%d)`, timeField, ttl/time.Minute)
		default:
			return fmt.Sprintf(`TTL %s + toIntervalSecond(%d)`, timeField, ttl/time.Second)
		}
	}

	return ""
}

// CreateDatabase runs the DDL for creating a database, with optional cluster and engine strings
func CreateDatabase(ctx context.Context, db driver.Conn, database, clusterStr, engineStr string) error {
	if database == DefaultDatabase {
		return nil
	}

	err := db.Exec(ctx, createDatabaseDDL(database, clusterStr, engineStr))
	if err != nil {
		return fmt.Errorf("create database: %w", err)
	}

	return nil
}

func createDatabaseDDL(database, clusterStr, engineStr string) string {
	return fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %q %s %s", database, clusterStr, engineStr)
}

// GetTableColumns returns the column names on a table for schema detection.
func GetTableColumns(ctx context.Context, db driver.Conn, database, table string) ([]string, error) {
	columns, err := GetTableColumnMetadata(ctx, db, database, table)
	if err != nil {
		return nil, err
	}

	names := make([]string, len(columns))
	for i, column := range columns {
		names[i] = column.Name
	}
	return names, nil
}

// TableColumn holds the fields from DESC TABLE used for schema detection.
type TableColumn struct {
	Name        string
	Type        string
	DefaultType string
}

// GetTableColumnMetadata returns the columns in table order.
func GetTableColumnMetadata(ctx context.Context, db driver.Conn, database, table string) ([]TableColumn, error) {
	descTable := fmt.Sprintf("DESC TABLE %q.%q", database, table)
	rows, err := db.Query(ctx, descTable)
	if err != nil {
		return nil, fmt.Errorf("get table columns: %w", err)
	}

	var columns []TableColumn
	for rows.Next() {
		var column TableColumn
		var skip string
		scanErr := rows.Scan(&column.Name, &column.Type, &column.DefaultType, &skip, &skip, &skip, &skip)
		if scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan table column: %w", scanErr)
		}

		columns = append(columns, column)
	}

	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("get table columns rows close: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get table columns: %w", err)
	}

	return columns, nil
}
