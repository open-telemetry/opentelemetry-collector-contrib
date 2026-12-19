// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver"

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.uber.org/multierr"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

type Config struct {
	ControllerConfig scraperhelper.ControllerConfig `mapstructure:",squash"`
	ClientConfig     configtls.ClientConfig         `mapstructure:"tls,omitempty"`
	// MetricsBuilderConfig defines which metrics/attributes to enable for the scraper
	MetricsBuilderConfig  metadata.MetricsBuilderConfig `mapstructure:",squash"`
	LogsBuilderConfig     metadata.LogsBuilderConfig    `mapstructure:",squash"`
	QuerySampleCollection QuerySampleCollection         `mapstructure:"query_sample_collection"`
	TopQueryCollection    TopQueryCollection            `mapstructure:"top_query_collection,omitempty"`
	// Deprecated - Transport option will be removed in v0.102.0
	Hosts                   []confignet.TCPAddrConfig `mapstructure:"hosts"`
	Scheme                  string                    `mapstructure:"scheme"`
	Username                string                    `mapstructure:"username"`
	Password                configopaque.String       `mapstructure:"password"`
	AuthMechanism           string                    `mapstructure:"auth_mechanism,omitempty"`
	AuthSource              string                    `mapstructure:"auth_source,omitempty"`
	AuthMechanismProperties map[string]string         `mapstructure:"auth_mechanism_properties,omitempty"`
	ReplicaSet              string                    `mapstructure:"replica_set,omitempty"`
	Timeout                 time.Duration             `mapstructure:"timeout"`
	DirectConnection        bool                      `mapstructure:"direct_connection"`
	// ClusterDiscovery, when enabled, discovers the replica set members through the configured
	// hosts and scrapes every member over its own direct connection.
	ClusterDiscovery ClusterDiscovery `mapstructure:"cluster_discovery"`
}

// ClusterDiscovery configures per-member monitoring of a replica set.
type ClusterDiscovery struct {
	Enabled bool `mapstructure:"enabled"`
	// RefreshInterval is how often the member list is read again.
	RefreshInterval time.Duration `mapstructure:"refresh_interval"`
}

type QuerySampleCollection struct {
	MaxRowsPerQuery uint64 `mapstructure:"max_rows_per_query"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// TopQueryCollection holds configuration for the db.server.top_query log event collection.
type TopQueryCollection struct {
	CollectionInterval     time.Duration `mapstructure:"collection_interval"`
	MaxQuerySampleCount    int64         `mapstructure:"max_query_sample_count"`
	MaxExplainEachInterval int64         `mapstructure:"max_explain_each_interval"`
	TopQueryCount          int64         `mapstructure:"top_query_count"`
	QueryPlanCacheSize     int           `mapstructure:"query_plan_cache_size"`
	QueryPlanCacheTTL      time.Duration `mapstructure:"query_plan_cache_ttl"`
}

func (c *Config) Validate() error {
	if len(c.Hosts) == 0 {
		return errors.New("no hosts were specified in the config")
	}

	var err error
	for _, host := range c.Hosts {
		if host.Endpoint == "" {
			err = multierr.Append(err, errors.New("no endpoint specified for one of the hosts"))
		}
	}

	if c.Scheme != "" && c.Scheme != "mongodb" && c.Scheme != "mongodb+srv" {
		err = multierr.Append(err, fmt.Errorf("invalid scheme %q, must be \"mongodb\" or \"mongodb+srv\"", c.Scheme))
	}

	if c.Scheme == "mongodb+srv" && len(c.Hosts) != 1 {
		err = multierr.Append(err, errors.New("mongodb+srv scheme requires exactly one host"))
	}

	if c.Username != "" && c.Password == "" {
		err = multierr.Append(err, errors.New("username provided without password"))
	} else if c.Username == "" && c.Password != "" {
		err = multierr.Append(err, errors.New("password provided without user"))
	}

	if c.QuerySampleCollection.MaxRowsPerQuery == 0 {
		err = multierr.Append(err, errors.New("query_sample_collection.max_rows_per_query must be greater than 0"))
	}

	if _, tlsErr := c.ClientConfig.LoadTLSConfig(context.Background()); tlsErr != nil {
		err = multierr.Append(err, fmt.Errorf("error loading tls configuration: %w", tlsErr))
	}

	if c.LogsBuilderConfig.Events.DbServerTopQuery.Enabled {
		if c.TopQueryCollection.TopQueryCount <= 0 {
			err = multierr.Append(err, errors.New("top_query_collection.top_query_count must be greater than 0"))
		}
		if c.TopQueryCollection.MaxQuerySampleCount <= 0 {
			err = multierr.Append(err, errors.New("top_query_collection.max_query_sample_count must be greater than 0"))
		}
		if c.TopQueryCollection.MaxExplainEachInterval < 0 {
			err = multierr.Append(err, errors.New("top_query_collection.max_explain_each_interval must not be negative"))
		}
		if c.TopQueryCollection.QueryPlanCacheSize < 0 {
			err = multierr.Append(err, errors.New("top_query_collection.query_plan_cache_size must not be negative"))
		}
		if c.TopQueryCollection.CollectionInterval <= 0 {
			err = multierr.Append(err, errors.New("top_query_collection.collection_interval must be greater than 0"))
		}
		if c.TopQueryCollection.QueryPlanCacheTTL <= 0 {
			err = multierr.Append(err, errors.New("top_query_collection.query_plan_cache_ttl must be greater than 0"))
		}
	}
	if c.ClusterDiscovery.Enabled {
		if c.ClusterDiscovery.RefreshInterval <= 0 {
			err = multierr.Append(err, errors.New("cluster_discovery.refresh_interval must be greater than 0"))
		}
		// direct_connection reaches the configured host only, while discovery
		// scrapes every member it finds: together, each of several receivers set
		// up per member would scrape the whole set.
		if c.DirectConnection {
			err = multierr.Append(err, errors.New("cluster_discovery cannot be combined with direct_connection"))
		}
		// The members' data can only be told apart by these resource attributes.
		// server.address alone is not enough: two members can share a host. An override_value
		// gives every member the same value, so an overridden attribute tells nothing apart.
		ra := c.MetricsBuilderConfig.ResourceAttributes
		instanceID := ra.ServiceInstanceID.Enabled && ra.ServiceInstanceID.OverrideValue == nil
		addressAndPort := ra.ServerAddress.Enabled && ra.ServerAddress.OverrideValue == nil &&
			ra.ServerPort.Enabled && ra.ServerPort.OverrideValue == nil
		if !instanceID && !addressAndPort {
			err = multierr.Append(err, errors.New("cluster_discovery needs the service.instance.id resource attribute, "+
				"or server.address and server.port, enabled without override_value, to tell the members apart"))
		}
	}

	return err
}

// secondaryDiscoverySkipReason reports why replica set secondary discovery should be skipped for
// this configuration, or an empty string when it should proceed.
func (c *Config) secondaryDiscoverySkipReason() string {
	if c.DirectConnection {
		return "direct_connection is enabled"
	}
	return ""
}

// ClientOptions returns the driver options for the configured host, or for one discovered replica
// set member when secondary is true. It returns an error when the TLS configuration cannot be
// loaded, so a connection is never made with TLS settings other than the configured ones.
func (c *Config) ClientOptions(secondary bool) (*options.ClientOptions, error) {
	tlsConfig, err := c.ClientConfig.LoadTLSConfig(context.Background())
	if err != nil {
		return nil, fmt.Errorf("failed to load TLS configuration: %w", err)
	}

	if secondary {
		// For secondary nodes, create a direct connection
		clientOptions := options.Client().
			SetHosts(c.directHostlist()).
			SetDirect(true).
			SetReadPreference(readpref.SecondaryPreferred())

		if c.Timeout > 0 {
			clientOptions.SetConnectTimeout(c.Timeout)
			// A secondary that connects but stops responding would otherwise stall a scrape
			// indefinitely, because the scrape context carries no deadline unless one is
			// configured. The driver honors an operation's own deadline over this value, so
			// a configured scrape timeout still wins.
			clientOptions.SetTimeout(c.Timeout)
			// Waiting for an unreachable member is bounded by the same timeout as its commands.
			// Members are scraped concurrently, so the wait delays only that member's data.
			clientOptions.SetServerSelectionTimeout(c.Timeout)
		}

		// Set up authentication if username/password are provided or if an auth mechanism is specified
		// Some mechanisms (e.g., MONGODB-X509, MONGODB-AWS with IAM) don't require username/password
		if c.Username != "" && c.Password != "" || c.AuthMechanism != "" {
			credential := c.buildCredential()
			clientOptions.SetAuth(credential)
		}

		// Secondaries are members of the same deployment as the primary, so they need the
		// same transport security.
		if tlsConfig != nil {
			clientOptions.SetTLSConfig(tlsConfig)
		} else if c.Scheme == "mongodb+srv" {
			// tls.insecure is set, which leaves tlsConfig nil, but the driver turns TLS on for a
			// mongodb+srv URI anyway. Members are reached by host and port rather than through
			// that URI, so apply the same default here instead of connecting in plaintext.
			clientOptions.SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12})
		}

		return clientOptions, nil
	}
	clientOptions := options.Client()
	scheme := c.Scheme
	if scheme == "" {
		scheme = "mongodb"
	}
	connString := scheme + "://" + strings.Join(c.hostlist(), ",")
	clientOptions.ApplyURI(connString)

	if c.Timeout > 0 {
		clientOptions.SetConnectTimeout(c.Timeout)
	}

	if tlsConfig != nil {
		clientOptions.SetTLSConfig(tlsConfig)
	}

	if c.ReplicaSet != "" {
		clientOptions.SetReplicaSet(c.ReplicaSet)
	}

	if c.DirectConnection {
		clientOptions.SetDirect(c.DirectConnection)
	}

	// Set up authentication if username/password are provided or if an auth mechanism is specified
	// Some mechanisms (e.g., MONGODB-X509, MONGODB-AWS with IAM) don't require username/password
	if c.Username != "" && c.Password != "" || c.AuthMechanism != "" {
		credential := c.buildCredential()
		clientOptions.SetAuth(credential)
	}

	return clientOptions, nil
}

func (c *Config) buildCredential() options.Credential {
	credential := options.Credential{}
	if c.Username != "" {
		credential.Username = c.Username
	}
	if c.Password != "" {
		credential.Password = string(c.Password)
		// PasswordSet is required for GSSAPI (Kerberos) when a password is explicitly provided.
		// For other mechanisms, this field is ignored by the driver.
		credential.PasswordSet = true
	}
	if c.AuthMechanism != "" {
		credential.AuthMechanism = c.AuthMechanism
	}
	if c.AuthSource != "" {
		credential.AuthSource = c.AuthSource
	}
	if len(c.AuthMechanismProperties) > 0 {
		credential.AuthMechanismProperties = c.AuthMechanismProperties
	}
	return credential
}

func (c *Config) hostlist() []string {
	var hosts []string
	for _, ep := range c.Hosts {
		hosts = append(hosts, ep.Endpoint)
	}
	return hosts
}

// directHostlist returns the configured hosts as the driver reads them from a connection string,
// the way the main client gets them. A Unix domain socket is configured URL-encoded, such as
// %2Ftmp%2Fmongodb-27017.sock, as a connection string requires, but a direct connection takes
// hosts as they are, so each host is decoded here as the driver decodes it. A host that does not
// decode is kept as configured.
func (c *Config) directHostlist() []string {
	hosts := c.hostlist()
	for i, host := range hosts {
		if decoded, err := url.QueryUnescape(host); err == nil {
			hosts[i] = decoded
		}
	}
	return hosts
}

// isUnixSocket reports whether a configured host is a Unix domain socket, as the driver decides it
// once the host is decoded (see directHostlist): its address ends in "sock". Such a host names a
// path on the collector's machine rather than a network location.
func isUnixSocket(host string) bool {
	if decoded, err := url.QueryUnescape(host); err == nil {
		host = decoded
	}
	return strings.HasSuffix(host, "sock")
}
