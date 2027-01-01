// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package translator // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awsxrayreceiver/internal/translator"

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"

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
		if !metadata.ReceiverAwsxrayDontEmitV0DatabaseConventionsFeatureGate.IsEnabled() {
			attrs.PutStr("db.connection_string", dbURL)
			attrs.PutStr("db.name", dbName)
		}
		if metadata.ReceiverAwsxrayEmitV1DatabaseConventionsFeatureGate.IsEnabled() {
			attrs.PutStr(string(conventions.DBNamespaceKey), dbName)
			// db.connection_string is replaced by server.address and server.port.
			if host, port, ok := splitHostPort(dbURL); ok {
				attrs.PutStr(string(conventions.ServerAddressKey), host)
				if port > 0 {
					attrs.PutInt(string(conventions.ServerPortKey), int64(port))
				}
			}
		}
	}
	// not handling sql.ConnectionString for now because the X-Ray exporter
	// does not support it
	if !metadata.ReceiverAwsxrayDontEmitV0DatabaseConventionsFeatureGate.IsEnabled() {
		addString(sql.DatabaseType, "db.system", attrs)
		addString(sql.SanitizedQuery, "db.statement", attrs)
		addString(sql.User, "db.user", attrs)
	}
	if metadata.ReceiverAwsxrayEmitV1DatabaseConventionsFeatureGate.IsEnabled() {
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

// splitHostPort extracts the host and port from a "protocol://host:port" database URL.
func splitHostPort(dbURL string) (string, int, bool) {
	_, authority, found := strings.Cut(dbURL, "://")
	// A multi-host list has no single server.address.
	if !found || strings.Contains(authority, ",") {
		return "", 0, false
	}
	u, err := url.Parse("//" + authority)
	if err != nil || u.Hostname() == "" {
		return "", 0, false
	}
	portString := u.Port()
	if portString == "" {
		return u.Hostname(), 0, true
	}
	port, err := strconv.Atoi(portString)
	if err != nil {
		return "", 0, false
	}
	return u.Hostname(), port, true
}
