// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver"

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/clusterscraper"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

// createClusterMetricsReceiver monitors every data-bearing member of the replica set
// that the configured hosts belong to. The seed connection is only used to list the
// members; each member is scraped over its own direct connection, so its metrics
// describe that node whatever its role, and an election changes no connection.
func createClusterMetricsReceiver(params receiver.Settings, cfg *Config, next consumer.Metrics) (receiver.Metrics, error) {
	seed := newMongodbScraper(params, cfg)
	cd := &clusterDiscovery{params: params, cfg: cfg, seed: seed}
	ctl, err := clusterscraper.NewMetricsController(&cfg.ControllerConfig, params, next, clusterscraper.Settings[scraper.Metrics]{
		DiscoverMembers: cd.discover,
		MemberScrapers:  cd.memberScrapers,
		RefreshInterval: cfg.ClusterDiscovery.RefreshInterval,
	})
	if err != nil {
		return nil, err
	}
	return &clusterMetricsReceiver{Metrics: ctl, seed: seed}, nil
}

// clusterMetricsReceiver owns the seed connection, used only for discovery.
type clusterMetricsReceiver struct {
	receiver.Metrics
	seed *mongodbScraper
}

func (r *clusterMetricsReceiver) Start(ctx context.Context, host component.Host) error {
	if err := r.seed.start(ctx, host); err != nil {
		return err
	}
	if err := r.Metrics.Start(ctx, host); err != nil {
		// The seed connection is not left open when the receiver fails to start. Its client is
		// cleared, so a later Shutdown does not disconnect it a second time.
		shutdownErr := r.seed.shutdown(ctx)
		r.seed.client = nil
		return errors.Join(err, shutdownErr)
	}
	return nil
}

func (r *clusterMetricsReceiver) Shutdown(ctx context.Context) error {
	return errors.Join(r.Metrics.Shutdown(ctx), r.seed.shutdown(ctx))
}

type clusterDiscovery struct {
	params receiver.Settings
	cfg    *Config
	seed   *mongodbScraper

	// setName is the replica set the last discovery found, empty when the seed
	// is not in one. Each member's Ready check expects that set.
	mu      sync.Mutex
	setName string
	// warnedMongos records that a mongos seed was warned about.
	warnedMongos atomic.Bool
	// fromNonPrimary records that the last member list was read from a member that is not the
	// primary, so that the change is logged once rather than at every refresh.
	fromNonPrimary atomic.Bool
}

func (cd *clusterDiscovery) replicaSetName() string {
	cd.mu.Lock()
	defer cd.mu.Unlock()
	return cd.setName
}

// discover lists the data-bearing members as hello reports them. When the configured hosts
// are not in a replica set, such as mongos routers, each of them is a member of its own.
//
// Only the primary's list is complete. hello runs on any member that answers while the
// replica set has no primary, or none the seed connection reaches, and a member that is not
// the primary can hold an older replica set configuration, for example while it is cut off
// from the primary. Its list is returned as incomplete: the members it lists are started, and
// a running member it leaves out is kept until the primary's list leaves it out too.
func (cd *clusterDiscovery) discover(ctx context.Context) ([]clusterscraper.Member, error) {
	if cd.seed.client == nil {
		return nil, errors.New("seed client not started")
	}
	rs, err := cd.seed.findReplicaSet(ctx)
	if err != nil {
		return nil, err
	}
	cd.mu.Lock()
	cd.setName = rs.name
	cd.mu.Unlock()
	hosts := rs.hosts
	if len(hosts) == 0 {
		if rs.mongos && !cd.warnedMongos.Swap(true) {
			cd.params.Logger.Warn("The configured host is a mongos: cluster_discovery does not discover the " +
				"shards of a sharded cluster, so only the configured hosts are monitored")
		}
		// The seed connection reaches whichever configured host answers, so each host is
		// scraped over its own connection rather than only the first, which may be down.
		hosts = cd.cfg.hostlist()
	}
	members := make([]clusterscraper.Member, 0, len(hosts))
	seen := make(map[string]struct{}, len(hosts))
	for _, h := range hosts {
		id := strings.ToLower(h)
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		members = append(members, clusterscraper.Member{ID: id, Endpoint: h})
	}
	if rs.name != "" && !rs.primary {
		if !cd.fromNonPrimary.Swap(true) {
			cd.params.Logger.Warn("No primary is reachable, so the replica set member list was read from a member that is "+
				"not the primary, which can hold an older configuration: the members it lists are monitored, and a member "+
				"it leaves out is only dropped once the primary's list leaves it out too", zap.String("read_from", rs.self))
		}
		return members, fmt.Errorf("member list read from %s, which is not the primary: %w", rs.self, clusterscraper.ErrIncompleteDiscovery)
	}
	if cd.fromNonPrimary.Swap(false) {
		cd.params.Logger.Info("The replica set member list is read from the primary again")
	}
	return members, nil
}

// memberScrapers creates the usual metrics scraper for one member, over a client
// connected directly to it. The scraper's shutdown disconnects that client.
func (cd *clusterDiscovery) memberScrapers(_ context.Context, m clusterscraper.Member) (clusterscraper.MemberScrapers[scraper.Metrics], error) {
	memberCfg := *cd.cfg
	memberCfg.ClusterDiscovery = ClusterDiscovery{}
	// The configured mongodb+srv name stands for the nodes its DNS record lists, not for one
	// node, so a direct connection to it reaches nothing. It is a member only when the seed is
	// not in a replica set, such as mongos routers behind the name: that member is then reached
	// the way the seed is, through the name, as without cluster_discovery.
	direct := !cd.isSRVName(m.Endpoint)
	if direct {
		memberCfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: m.Endpoint}}
		memberCfg.ReplicaSet = ""
	}

	params := cd.params
	params.Logger = cd.params.Logger.With(zap.String("member", m.ID))
	setName := cd.replicaSetName()
	ms := newMongodbScraper(params, &memberCfg)
	ms.memberConnection = direct
	switch {
	case direct && setName != "":
		// The member is reported under its name in the replica set, which every scrape checks it
		// still answers to, so members that report the same host name for themselves are still
		// told apart.
		ms.memberID, ms.memberSet = m.ID, setName
		ms.memberName = m.Endpoint
	case direct && !isUnixSocket(m.Endpoint):
		// A server that is not in a replica set, such as a mongos router, is a member because it
		// is configured, and is reported under its configured endpoint, so routers that report the
		// same host name and port for themselves are still told apart. A Unix domain socket names
		// no network location, so a server reached through one keeps the location it reports, as
		// does a mongodb+srv name, which is not reached directly.
		ms.memberName = m.Endpoint
	}
	s, err := scraper.NewMetrics(ms.scrape, scraper.WithStart(ms.start), scraper.WithShutdown(ms.shutdown))
	if err != nil {
		return clusterscraper.MemberScrapers[scraper.Metrics]{}, err
	}
	return clusterscraper.MemberScrapers[scraper.Metrics]{
		Type:     metadata.Type,
		Scrapers: []scraper.Metrics{s},
		Ready:    func(ctx context.Context) error { return ms.checkMember(ctx, m.ID, setName) },
	}, nil
}

// isSRVName reports whether endpoint is the configured mongodb+srv name.
func (cd *clusterDiscovery) isSRVName(endpoint string) bool {
	return cd.cfg.Scheme == "mongodb+srv" && len(cd.cfg.Hosts) == 1 && strings.EqualFold(endpoint, cd.cfg.Hosts[0].Endpoint)
}

// checkMember confirms that the scraper's client reaches the member discovery
// named, in the replica set setName that discovery found. Connecting a client
// does not reach the server, so without this an unreachable endpoint, or one
// that reaches another member or another server, would look like a member that
// started. An empty setName means discovery found no replica set: the seed is
// its own and only member.
func (s *mongodbScraper) checkMember(ctx context.Context, memberID, setName string) error {
	if s.client == nil {
		return errors.New("client not started")
	}
	result, err := runHello(ctx, s.client)
	if err != nil {
		return err
	}
	if setName == "" {
		return nil
	}
	gotSet, _ := result["setName"].(string)
	if gotSet != setName {
		if gotSet == "" {
			return fmt.Errorf("endpoint reaches a server that is not in replica set %q", setName)
		}
		return fmt.Errorf("endpoint reaches a member of replica set %q, not %q", gotSet, setName)
	}
	if self, _ := result["me"].(string); !strings.EqualFold(self, memberID) {
		return fmt.Errorf("endpoint reaches member %q, not %q", self, memberID)
	}
	return nil
}
