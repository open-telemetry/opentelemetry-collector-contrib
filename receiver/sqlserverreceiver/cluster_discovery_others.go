// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package sqlserverreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver"

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/clusterscraper"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

// createClusterMetricsReceiver monitors every replica of the availability groups
// the seed (cfg.Server, a listener or any replica) belongs to. Discovery, the
// refresh loop and the per-replica lifecycle come from internal/clusterscraper; this file
// only says how to list the replicas and how to scrape one.
func createClusterMetricsReceiver(params receiver.Settings, cfg *Config, next consumer.Metrics) (receiver.Metrics, error) {
	// The seed's reads are bounded like discovery itself: by the scrape timeout, else the
	// refresh interval.
	seedCfg := *cfg
	seedCfg.readTimeout = readTimeoutOr(cfg, cfg.ClusterDiscovery.RefreshInterval)
	cd := &clusterDiscovery{params: params, cfg: cfg, seed: newDBProvider(&seedCfg, 1)}
	ctl, err := clusterscraper.NewMetricsController(&cfg.ControllerConfig, params, next, clusterscraper.Settings[scraper.Metrics]{
		DiscoverMembers: cd.discover,
		MemberScrapers:  cd.memberScrapers,
		RefreshInterval: cfg.ClusterDiscovery.RefreshInterval,
	})
	if err != nil {
		return nil, errors.Join(err, cd.seed.close())
	}
	return &clusterMetricsReceiver{Metrics: ctl, seed: cd.seed}, nil
}

// clusterMetricsReceiver owns the seed connection, used only for discovery.
type clusterMetricsReceiver struct {
	receiver.Metrics
	seed *dbProvider
}

func (r *clusterMetricsReceiver) Start(ctx context.Context, host component.Host) error {
	if err := r.seed.start(host); err != nil {
		return err
	}
	return r.Metrics.Start(ctx, host)
}

func (r *clusterMetricsReceiver) Shutdown(ctx context.Context) error {
	return errors.Join(r.Metrics.Shutdown(ctx), r.seed.close())
}

type clusterDiscovery struct {
	params receiver.Settings
	cfg    *Config
	seed   *dbProvider
}

// discover lists the replicas of every non-distributed AG the seed is a member of.
// The replica ID is the server-reported replica_server_name.
func (cd *clusterDiscovery) discover(ctx context.Context) ([]clusterscraper.Member, error) {
	db, err := cd.seed.getDB()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, sqlServerClusterMembersQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	port := cd.cfg.ClusterDiscovery.SQLPort
	if port == 0 {
		port = cd.cfg.Port
	}
	if port == 0 {
		port = defaultSQLServerPort
	}

	var members []clusterscraper.Member
	seen := map[string]bool{}
	for rows.Next() {
		var agID, agName, replicaID, serverName, endpointURL string
		if err := rows.Scan(&agID, &agName, &replicaID, &serverName, &endpointURL); err != nil {
			return nil, err
		}
		id := strings.ToUpper(serverName)
		if seen[id] { // the same replica in several AGs
			continue
		}
		seen[id] = true
		endpoint := net.JoinHostPort(serverName, strconv.Itoa(int(port)))
		if o, ok := cd.overrideFor(serverName); ok {
			endpoint = o
			if _, _, splitErr := net.SplitHostPort(o); splitErr != nil {
				endpoint = net.JoinHostPort(o, strconv.Itoa(int(port)))
			}
		}
		members = append(members, clusterscraper.Member{ID: id, Endpoint: endpoint})
	}
	return members, rows.Err()
}

func (cd *clusterDiscovery) overrideFor(serverName string) (string, bool) {
	for k, v := range cd.cfg.ClusterDiscovery.AddressOverrides {
		if strings.EqualFold(k, serverName) {
			return v, true
		}
	}
	return "", false
}

// memberScrapers creates the usual scrapers for one replica, over that replica's
// own connection pool. The pool is closed when the replica is stopped.
func (cd *clusterDiscovery) memberScrapers(_ context.Context, m clusterscraper.Member) (clusterscraper.MemberScrapers[scraper.Metrics], error) {
	host, portStr, err := net.SplitHostPort(m.Endpoint)
	if err != nil {
		return clusterscraper.MemberScrapers[scraper.Metrics]{}, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return clusterscraper.MemberScrapers[scraper.Metrics]{}, err
	}
	memberCfg := *cd.cfg
	memberCfg.ClusterDiscovery = ClusterDiscovery{}
	memberCfg.Server = host
	memberCfg.Port = uint(port)
	// Bound every read on the replica's connections by the scrape timeout, the same bound
	// clusterscraper gives each replica's scrapes.
	memberCfg.readTimeout = readTimeoutOr(cd.cfg, cd.cfg.ControllerConfig.CollectionInterval)

	params := cd.params
	params.Logger = cd.params.Logger.With(zap.String("replica", m.ID))
	scrapers, provider, err := setupMetricsScrapers(params, &memberCfg)
	if err != nil {
		return clusterscraper.MemberScrapers[scraper.Metrics]{}, err
	}
	return clusterscraper.MemberScrapers[scraper.Metrics]{
		Type:     metadata.Type,
		Scrapers: scrapers,
		Ready: func(ctx context.Context) error {
			if len(scrapers) == 0 {
				return nil // nothing to scrape, so nothing to publish
			}
			return checkReplica(ctx, provider, m.ID)
		},
		Shutdown: func(context.Context) error { return provider.close() },
	}, nil
}

// checkReplica confirms, over the replica's own pool, that the server it reaches
// is the replica discovery named. Opening the pool does not connect, so without
// this an unreachable endpoint, or one that reaches another replica (a listener,
// say), would look like a replica that started. The pool's credentials are
// resolved when the scrapers start, which happens before this check.
func checkReplica(ctx context.Context, provider *dbProvider, replicaID string) error {
	db, err := provider.getDB()
	if err != nil {
		return err
	}
	var serverName sql.NullString
	if err := db.QueryRowContext(ctx, sqlServerServerNameQuery).Scan(&serverName); err != nil {
		return err
	}
	if !strings.EqualFold(serverName.String, replicaID) {
		return fmt.Errorf("endpoint reaches server %q, not replica %q", serverName.String, replicaID)
	}
	return nil
}

// sqlServerClusterMembersQuery lists every replica of every non-distributed AG known to
// the seed instance. It is used by cluster discovery, not by a scraper.
const sqlServerClusterMembersQuery = `
SET NOCOUNT ON;
SELECT
	CONVERT(nvarchar(36), ag.[group_id])       AS [availability_group_id]
	,ag.[name]                                 AS [availability_group_name]
	,CONVERT(nvarchar(36), ar.[replica_id])    AS [replica_id]
	,ar.[replica_server_name]                  AS [replica_server_name]
	,ar.[endpoint_url]                         AS [endpoint_url]
FROM sys.availability_groups AS ag WITH (NOLOCK)
INNER JOIN sys.availability_replicas AS ar WITH (NOLOCK)
	ON ar.[group_id] = ag.[group_id]
WHERE ag.[is_distributed] = 0
ORDER BY ag.[name], ar.[replica_server_name];
`

// sqlServerServerNameQuery returns the instance name, in the same form as
// replica_server_name.
const sqlServerServerNameQuery = `SELECT CONVERT(nvarchar(256), SERVERPROPERTY('ServerName'))`

// readTimeoutOr returns the configured scrape timeout, or fallback when none is set.
func readTimeoutOr(cfg *Config, fallback time.Duration) time.Duration {
	if cfg.ControllerConfig.Timeout > 0 {
		return cfg.ControllerConfig.Timeout
	}
	return fallback
}
