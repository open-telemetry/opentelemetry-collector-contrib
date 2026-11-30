// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package translator // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awsxrayreceiver/internal/translator"

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	conventionsv125 "go.opentelemetry.io/otel/semconv/v1.25.0"
	conventionsv128 "go.opentelemetry.io/otel/semconv/v1.28.0"
	conventions "go.opentelemetry.io/otel/semconv/v1.43.0"

	awsxray "github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awsxrayreceiver/internal/metadata"
)

func addSQLToSpan(sql *awsxray.SQLData, attrs pcommon.Map) error {
	if sql == nil {
		return nil
	}

	// https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/c615d2db351929b99e46f7b427f39c12afe15b54/exporter/awsxrayexporter/translator/sql.go#L60
	if sql.URL != nil {
		dbURL, dbName, err := splitSQLURL(*sql.URL)
		if err != nil {
			return err
		}
		if !metadata.ReceiverAwsxrayDontEmitV0DBConventionsFeatureGate.IsEnabled() {
			attrs.PutStr(string(conventionsv125.DBConnectionStringKey), dbURL)
			attrs.PutStr(string(conventionsv125.DBNameKey), dbName)
		}
		if metadata.ReceiverAwsxrayEmitV1DBConventionsFeatureGate.IsEnabled() {
			// db.connection_string is replaced by server.address/server.port.
			if host, port, ok := splitHostPort(dbURL); ok {
				attrs.PutStr(string(conventions.ServerAddressKey), host)
				if port > 0 {
					attrs.PutInt(string(conventions.ServerPortKey), int64(port))
				}
			}
			attrs.PutStr(string(conventions.DBNamespaceKey), dbName)
		}
	}
	// not handling sql.ConnectionString for now because the X-Ray exporter
	// does not support it
	if !metadata.ReceiverAwsxrayDontEmitV0DBConventionsFeatureGate.IsEnabled() {
		addString(sql.DatabaseType, string(conventionsv128.DBSystemKey), attrs)
		addString(sql.SanitizedQuery, string(conventionsv125.DBStatementKey), attrs)
		addString(sql.User, string(conventionsv125.DBUserKey), attrs)
	}
	if metadata.ReceiverAwsxrayEmitV1DBConventionsFeatureGate.IsEnabled() {
		addString(sql.DatabaseType, string(conventions.DBSystemNameKey), attrs)
		addString(sql.SanitizedQuery, string(conventions.DBQueryTextKey), attrs)
		addString(sql.User, string(conventions.UserNameKey), attrs)
	}
	return nil
}

// SQL URL is of the format: protocol+transport://host:port/dbName?queryParam or protocol+transport:dbName?queryParam
var re = regexp.MustCompile(`^([^/]+:(?://[^/]+/)?)([^\?]+)\??.*$`)

const (
	dbURLI  = 1
	dbNameI = 2
)

func splitSQLURL(rawURL string) (string, string, error) {
	m := re.FindStringSubmatch(rawURL)
	if len(m) == 0 {
		return "", "", fmt.Errorf(
			"failed to parse out the database name in the \"sql.url\" field, rawUrl: %s",
			rawURL,
		)
	}
	return strings.TrimRight(m[dbURLI], "/"), m[dbNameI], nil
}

func splitHostPort(dbURL string) (string, int, bool) {
	i := strings.Index(dbURL, "://")
	if i < 0 {
		return "", 0, false
	}
	authority := dbURL[i+3:]
	if authority == "" {
		return "", 0, false
	}
	host, portStr, err := net.SplitHostPort(authority)
	if err != nil {
		return authority, 0, true
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return host, 0, true
	}
	return host, port, true
}
