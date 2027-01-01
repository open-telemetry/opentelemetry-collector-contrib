// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlquery // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// buildDB2DataSourceString builds a Db2 CLI connection string:
// HOSTNAME=host;PORT=50000;DATABASE=db;PROTOCOL=TCPIP;UID=user;PWD=pass;KEY=value;
//
// The format is not a URL, so values are not URL encoded. The Go driver splits the
// string on every ";" and has no escape for it, so a value containing one is
// rejected: it would otherwise be cut short or add an unintended keyword.
func buildDB2DataSourceString(config Config) (string, error) {
	var sb strings.Builder
	add := func(field, key, value string) error {
		if strings.TrimSpace(value) != value {
			// The Go driver trims every value, which would silently change a password.
			return fmt.Errorf("%s must not start or end with a space when the driver is %s", field, DriverDB2)
		}
		if strings.ContainsRune(value, ';') {
			// The value is left out of the error because it may be a password.
			return fmt.Errorf("%s must not contain ';' when the driver is %s", field, DriverDB2)
		}
		sb.WriteString(key + "=" + value + ";")
		return nil
	}

	fields := []struct{ field, key, value string }{
		{"'host'", "HOSTNAME", config.Host},
		{"'port'", "PORT", strconv.Itoa(config.Port)},
		{"'database'", "DATABASE", config.Database},
		{"'protocol'", "PROTOCOL", "TCPIP"},
	}
	if config.Username != "" {
		fields = append(fields,
			struct{ field, key, value string }{"'username'", "UID", config.Username},
			struct{ field, key, value string }{"'password'", "PWD", string(config.Password)},
		)
	}
	for _, f := range fields {
		if err := add(f.field, f.key, f.value); err != nil {
			return "", err
		}
	}

	for _, k := range slices.Sorted(maps.Keys(config.AdditionalParams)) {
		if k == "" || strings.ContainsAny(k, ";=") {
			return "", fmt.Errorf("invalid name in 'additional_params' for the %s driver: %q", DriverDB2, k)
		}
		if err := add(fmt.Sprintf("'additional_params.%s'", k), k, fmt.Sprintf("%v", config.AdditionalParams[k])); err != nil {
			return "", err
		}
	}
	return sb.String(), nil
}

const (
	db2DefaultQueryTimeout = 60 * time.Second
	// db2ReceiveTimeoutMargin keeps the network timeout above the query timeout, so
	// that a slow query is ended by the server and not by dropping the connection.
	db2ReceiveTimeoutMargin = 30 * time.Second
)

// WithDB2Timeouts adds the timeout keywords that are missing from a Db2 connection string.
//
// The Go driver does not observe context cancellation while a query runs. With
// QueryTimeout the server ends the query, also when it is waiting for a lock.
// ConnectTimeout is not added: when it is set, the CLI library ignores ReceiveTimeout.
func WithDB2Timeouts(dsn string, timeout time.Duration) string {
	set := db2Keywords(dsn)
	var sb strings.Builder
	sb.WriteString(dsn)
	if dsn != "" && !strings.HasSuffix(dsn, ";") {
		sb.WriteString(";")
	}
	if _, ok := set["querytimeout"]; ok {
		timeout = DB2QueryTimeout(dsn)
	} else {
		if timeout <= 0 {
			timeout = db2DefaultQueryTimeout
		}
		// Round up: 0 means no timeout.
		timeout = (timeout + time.Second - 1).Truncate(time.Second)
		fmt.Fprintf(&sb, "QueryTimeout=%d;", int64(timeout/time.Second))
	}
	if _, ok := set["receivetimeout"]; !ok && timeout > 0 {
		fmt.Fprintf(&sb, "ReceiveTimeout=%d;", int64((timeout+db2ReceiveTimeoutMargin)/time.Second))
	}
	return sb.String()
}

// DB2QueryTimeout returns the QueryTimeout of a Db2 connection string, or 0 if it has none.
func DB2QueryTimeout(dsn string) time.Duration {
	seconds, err := strconv.Atoi(db2Keywords(dsn)["querytimeout"])
	if err != nil || seconds < 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func db2Keywords(dsn string) map[string]string {
	set := map[string]string{}
	for part := range strings.SplitSeq(dsn, ";") {
		if k, v, ok := strings.Cut(part, "="); ok {
			set[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	return set
}
