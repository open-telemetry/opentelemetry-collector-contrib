// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver"

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.uber.org/multierr"

	"github.com/open-telemetry/opentelemetry-collector-contrib/config/configdbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver/internal/metadata"
)

// Errors for missing required config parameters.
const (
	ErrNoUsername          = "invalid config: missing username"
	ErrNoPassword          = "invalid config: missing password" // #nosec G101 - not hardcoded credentials
	ErrNotSupported        = "invalid config: field '%s' not supported"
	ErrTransportsSupported = "invalid config: 'transport' must be 'tcp' or 'unix'"
	ErrHostPort            = "invalid config: 'endpoint' must be in the form <host>:<port> no matter what 'transport' is configured"
	// #nosec G101 - not hardcoded credentials
	ErrPasswordAndDBAuth    = "invalid config: set either 'password' or 'db_auth', not both"
	ErrEmptyConnectDatabase = "invalid config: 'connect_database' cannot be empty"
	// #nosec G101 - not hardcoded credentials
	ErrDBAuthRequiresTLS = "invalid config: 'db_auth' requires TLS; set 'tls.insecure' to false"
)

// db.server.query_plan is collected as part of top query collection, so on its own it reports nothing.
var errQueryPlanWithoutTopQuery = errors.New("`db.server.query_plan` requires `db.server.top_query` to be enabled")

var explainFunctionNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

type TopQueryCollection struct {
	MaxRowsPerQuery        int64         `mapstructure:"max_rows_per_query"`
	TopNQuery              int64         `mapstructure:"top_n_query"`
	MaxExplainEachInterval int64         `mapstructure:"max_explain_each_interval"`
	QueryPlanCacheSize     int           `mapstructure:"query_plan_cache_size"`
	QueryPlanCacheTTL      time.Duration `mapstructure:"query_plan_cache_ttl"`
	CollectionInterval     time.Duration `mapstructure:"collection_interval"`
	// ExplainFunctionName names a DBA-provisioned SECURITY DEFINER function. Empty disables it.
	ExplainFunctionName string `mapstructure:"explain_function_name"`
	// ExplainFunctionCacheTTL controls how often the function is probed per database.
	ExplainFunctionCacheTTL time.Duration `mapstructure:"explain_function_cache_ttl"`
	// prevent unkeyed literal initialization
	_ struct{}
}

type QuerySampleCollection struct {
	MaxRowsPerQuery int64 `mapstructure:"max_rows_per_query"`
	// prevent unkeyed literal initialization
	_ struct{}
}

type Config struct {
	ControllerConfig scraperhelper.ControllerConfig `mapstructure:",squash"`
	Username         string                         `mapstructure:"username"`
	Password         configopaque.String            `mapstructure:"password"`
	// Databases scopes metrics, query samples and top queries; empty means all
	// non-template databases.
	// Entries may use the wildcards `*` (any run of characters) and `?` (one character).
	Databases []string `mapstructure:"databases"`
	// ExcludeDatabases lists databases left out of metrics, query samples and top queries.
	// Entries may use the wildcards `*` (any run of characters) and `?` (one character).
	ExcludeDatabases []string `mapstructure:"exclude_databases"`
	ExcludeUsers     []string `mapstructure:"exclude_users"`
	// ConnectDatabase is the connection target for cluster-wide queries.
	// Defaults to "postgres" (see createDefaultConfig). Independent of
	// Databases (the reporting scope).
	ConnectDatabase       string                        `mapstructure:"connect_database"`
	AddrConfig            confignet.AddrConfig          `mapstructure:",squash"`       // provides Endpoint and Transport
	ClientConfig          configtls.ClientConfig        `mapstructure:"tls,omitempty"` // provides SSL details
	ConnectionPool        ConnectionPool                `mapstructure:"connection_pool,omitempty"`
	MetricsBuilderConfig  metadata.MetricsBuilderConfig `mapstructure:",squash"`
	LogsBuilderConfig     metadata.LogsBuilderConfig    `mapstructure:",squash"`
	QuerySampleCollection QuerySampleCollection         `mapstructure:"query_sample_collection,omitempty"`
	TopQueryCollection    TopQueryCollection            `mapstructure:"top_query_collection,omitempty"`
	// DBAuth optionally sources the connection credential from a db_auth provider
	// extension (e.g. AWS IAM) instead of a static password. When set, the provider
	// supplies the password at connection-open time. Mutually exclusive with the
	// top-level password field.
	DBAuth configdbauth.ID `mapstructure:"db_auth,omitempty"`
}

type ConnectionPool struct {
	MaxIdleTime *time.Duration `mapstructure:"max_idle_time,omitempty"`
	MaxLifetime *time.Duration `mapstructure:"max_lifetime,omitempty"`
	MaxIdle     *int           `mapstructure:"max_idle,omitempty"`
	MaxOpen     *int           `mapstructure:"max_open,omitempty"`
}

func (cfg *Config) Validate() error {
	var err error
	if cfg.Username == "" {
		err = multierr.Append(err, errors.New(ErrNoUsername))
	}

	// ConnectDatabase must never resolve to empty: an empty database name key
	// collides in the connection pool with an explicit "postgres" entry, and
	// silently relies on ConnectionString's own empty-database fallback
	// instead of this receiver's documented default.
	if strings.TrimSpace(cfg.ConnectDatabase) == "" {
		err = multierr.Append(err, errors.New(ErrEmptyConnectDatabase))
	}

	// An empty name, such as an unset environment variable, matches no database,
	// so it would silently report nothing for databases.
	if slices.Contains(cfg.Databases, "") {
		err = multierr.Append(err, errors.New("invalid config: 'databases' must not contain an empty name"))
	}
	if slices.Contains(cfg.ExcludeDatabases, "") {
		err = multierr.Append(err, errors.New("invalid config: 'exclude_databases' must not contain an empty name"))
	}

	// Database names become wildcard patterns, which must be valid UTF-8.
	for _, name := range cfg.Databases {
		if !utf8.ValidString(name) {
			err = multierr.Append(err, fmt.Errorf("invalid config: %q in 'databases' is not valid UTF-8", name))
		}
	}
	for _, name := range cfg.ExcludeDatabases {
		if !utf8.ValidString(name) {
			err = multierr.Append(err, fmt.Errorf("invalid config: %q in 'exclude_databases' is not valid UTF-8", name))
		}
	}

	// Credential source precedence (R12): a static password and a db_auth block
	// are mutually exclusive. A username alongside a db_auth block is expected —
	// the provider may use it as a mint input. When a db_auth block is configured,
	// the password is supplied by the provider, so the top-level password is not
	// required. A db_auth credential (for example an AWS IAM token) must not be
	// sent over an unencrypted connection, so db_auth also requires TLS.
	dbAuthConfigured := !cfg.DBAuth.IsEmpty()
	switch {
	case dbAuthConfigured && cfg.Password != "":
		err = multierr.Append(err, errors.New(ErrPasswordAndDBAuth))
	case dbAuthConfigured && cfg.ClientConfig.Insecure:
		err = multierr.Append(err, errors.New(ErrDBAuthRequiresTLS))
	case !dbAuthConfigured && cfg.Password == "":
		err = multierr.Append(err, errors.New(ErrNoPassword))
	}

	// The lib/pq module does not support overriding ServerName or specifying supported TLS versions
	if cfg.ClientConfig.ServerName != "" {
		err = multierr.Append(err, fmt.Errorf(ErrNotSupported, "ServerName"))
	}
	if cfg.ClientConfig.MaxVersion != "" {
		err = multierr.Append(err, fmt.Errorf(ErrNotSupported, "MaxVersion"))
	}
	if cfg.ClientConfig.MinVersion != "" {
		err = multierr.Append(err, fmt.Errorf(ErrNotSupported, "MinVersion"))
	}

	switch cfg.AddrConfig.Transport {
	case confignet.TransportTypeTCP, confignet.TransportTypeUnix:
		_, _, endpointErr := net.SplitHostPort(cfg.AddrConfig.Endpoint)
		if endpointErr != nil {
			err = multierr.Append(err, errors.New(ErrHostPort))
		}
	default:
		err = multierr.Append(err, errors.New(ErrTransportsSupported))
	}

	if cfg.LogsBuilderConfig.Events.DbServerQueryPlan.Enabled && !cfg.LogsBuilderConfig.Events.DbServerTopQuery.Enabled {
		err = multierr.Append(err, errQueryPlanWithoutTopQuery)
	}
	if name := cfg.TopQueryCollection.ExplainFunctionName; name != "" {
		if !explainFunctionNamePattern.MatchString(name) {
			err = multierr.Append(err, errors.New("'top_query_collection.explain_function_name' must be a valid [schema.]function_name identifier"))
		}
		if cfg.TopQueryCollection.ExplainFunctionCacheTTL <= 0 {
			err = multierr.Append(err, errors.New("'top_query_collection.explain_function_cache_ttl' must be positive"))
		}
	}

	return err
}

// resolveCredentialProvider resolves the db_auth credential provider named in the
// db_auth block from the host extension map, or returns (nil, nil) when no db_auth
// block is configured (the receiver then uses its static password). The receiver
// imports no provider packages — the provider is referenced by component ID and
// resolved from the declared extensions. Provider-wide inputs (such as the AWS IAM
// provider's region) live on the extension's own config; the per-connection inputs
// (endpoint and username) travel with each GetCredential call, keeping the receiver
// agnostic to any provider's config.
func (cfg *Config) resolveCredentialProvider(extensions map[component.ID]component.Component) (dbauth.Provider, error) {
	if cfg.DBAuth.IsEmpty() {
		return nil, nil
	}
	return cfg.DBAuth.GetProvider(extensions)
}
