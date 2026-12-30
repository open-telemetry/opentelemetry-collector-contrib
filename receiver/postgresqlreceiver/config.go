// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package postgresqlreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/postgresqlreceiver"

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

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
)

// db.server.query_plan is collected as part of top query collection, so on its own it reports nothing.
var errQueryPlanWithoutTopQuery = errors.New("`db.server.query_plan` requires `db.server.top_query` to be enabled")

// db.server.procedure_definition describes the routines db.server.top_procedure reports, so on its own
// it reports nothing.
var errProcedureDefinitionWithoutTopProcedure = errors.New("`db.server.procedure_definition` requires `db.server.top_procedure` to be enabled")

const (
	maxProcedureSampleCount = 10000
	// maxDefinitionLength bounds definition_max_length, which is converted to int when a body is truncated.
	maxDefinitionLength = 100000
)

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

// TopProcedureCollection configures function and procedure collection.
type TopProcedureCollection struct {
	// MaxProcedureSampleCount is the number of routines read from each database, in order of their
	// total elapsed time since the statistics were last reset.
	MaxProcedureSampleCount uint64 `mapstructure:"max_procedure_sample_count"`
	// TopProcedureCount is the number of routines reported across all databases, ranked by their
	// elapsed time since the previous collection.
	TopProcedureCount uint64 `mapstructure:"top_procedure_count"`
	// CollectionInterval is how often routines are collected.
	CollectionInterval time.Duration `mapstructure:"collection_interval"`
	// DefinitionMaxLength caps the characters of the obfuscated body reported on
	// db.server.procedure_definition.
	DefinitionMaxLength uint64 `mapstructure:"definition_max_length"`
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
	Databases        []string                       `mapstructure:"databases"`
	ExcludeDatabases []string                       `mapstructure:"exclude_databases"`
	ExcludeUsers     []string                       `mapstructure:"exclude_users"`
	// ConnectDatabase is the connection target for cluster-wide queries.
	// Defaults to "postgres" (see createDefaultConfig). Independent of
	// Databases (the reporting scope).
	ConnectDatabase        string                        `mapstructure:"connect_database"`
	AddrConfig             confignet.AddrConfig          `mapstructure:",squash"`       // provides Endpoint and Transport
	ClientConfig           configtls.ClientConfig        `mapstructure:"tls,omitempty"` // provides SSL details
	ConnectionPool         ConnectionPool                `mapstructure:"connection_pool,omitempty"`
	MetricsBuilderConfig   metadata.MetricsBuilderConfig `mapstructure:",squash"`
	LogsBuilderConfig      metadata.LogsBuilderConfig    `mapstructure:",squash"`
	QuerySampleCollection  QuerySampleCollection         `mapstructure:"query_sample_collection,omitempty"`
	TopQueryCollection     TopQueryCollection            `mapstructure:"top_query_collection,omitempty"`
	TopProcedureCollection TopProcedureCollection        `mapstructure:"top_procedure_collection,omitempty"`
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

	// Credential source precedence (R12): a static password and a db_auth block
	// are mutually exclusive. A username alongside a db_auth block is expected —
	// the provider may use it as a mint input. When a db_auth block is configured,
	// the password is supplied by the provider, so the top-level password is not
	// required.
	dbAuthConfigured := !cfg.DBAuth.IsEmpty()
	switch {
	case dbAuthConfigured && cfg.Password != "":
		err = multierr.Append(err, errors.New(ErrPasswordAndDBAuth))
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

	err = multierr.Append(err, cfg.validateTopProcedureCollection())

	return err
}

func (cfg *Config) validateTopProcedureCollection() error {
	var err error
	events := cfg.LogsBuilderConfig.Events
	procedures := cfg.TopProcedureCollection
	if procedures.MaxProcedureSampleCount > maxProcedureSampleCount {
		err = multierr.Append(err, fmt.Errorf("invalid config: 'top_procedure_collection.max_procedure_sample_count' must be between 1 and %d", maxProcedureSampleCount))
	}
	if procedures.TopProcedureCount > procedures.MaxProcedureSampleCount {
		err = multierr.Append(err, errors.New("invalid config: 'top_procedure_collection.top_procedure_count' must be less than or equal to 'max_procedure_sample_count'"))
	}
	if procedures.CollectionInterval < 0 {
		err = multierr.Append(err, errors.New("invalid config: 'top_procedure_collection.collection_interval' must not be negative"))
	}
	if procedures.DefinitionMaxLength > maxDefinitionLength {
		err = multierr.Append(err, fmt.Errorf("invalid config: 'top_procedure_collection.definition_max_length' must be at most %d", maxDefinitionLength))
	}
	// Zero counts would leave the event silently reporting nothing, so they are only rejected when the
	// event that reads them is enabled.
	if events.DbServerTopProcedure.Enabled && (procedures.MaxProcedureSampleCount < 1 || procedures.TopProcedureCount < 1) {
		err = multierr.Append(err, errors.New("invalid config: 'top_procedure_collection' counts must be greater than 0 when 'db.server.top_procedure' is enabled"))
	}
	if events.DbServerProcedureDefinition.Enabled {
		if !events.DbServerTopProcedure.Enabled {
			err = multierr.Append(err, errProcedureDefinitionWithoutTopProcedure)
		}
		if procedures.DefinitionMaxLength < 1 {
			err = multierr.Append(err, errors.New("invalid config: 'top_procedure_collection.definition_max_length' must be greater than 0 when 'db.server.procedure_definition' is enabled"))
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
