// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver"

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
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
	return r.Metrics.Start(ctx, host)
}

func (r *clusterMetricsReceiver) Shutdown(ctx context.Context) error {
	return errors.Join(r.Metrics.Shutdown(ctx), r.seed.shutdown(ctx))
}

type clusterDiscovery struct {
	params receiver.Settings
	cfg    *Config
	seed   *mongodbScraper
}

// discover lists the data-bearing members as hello reports them. A server that is not
// part of a replica set is its own single member.
func (cd *clusterDiscovery) discover(ctx context.Context) ([]clusterscraper.Member, error) {
	if cd.seed.client == nil {
		return nil, errors.New("seed client not started")
	}
	hosts, err := cd.seed.findMemberHosts(ctx)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		hosts = cd.cfg.hostlist()[:1]
	}
	members := make([]clusterscraper.Member, 0, len(hosts))
	for _, h := range hosts {
		members = append(members, clusterscraper.Member{ID: strings.ToLower(h), Endpoint: h})
	}
	return members, nil
}

// memberScrapers creates the usual metrics scraper for one member, over a client
// connected directly to it. The scraper's shutdown disconnects that client.
func (cd *clusterDiscovery) memberScrapers(_ context.Context, m clusterscraper.Member) (clusterscraper.MemberScrapers[scraper.Metrics], error) {
	memberCfg := *cd.cfg
	memberCfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: m.Endpoint}}
	memberCfg.ReplicaSet = ""
	memberCfg.ClusterDiscovery = ClusterDiscovery{}

	params := cd.params
	params.Logger = cd.params.Logger.With(zap.String("member", m.ID))
	ms := newMongodbScraper(params, &memberCfg)
	ms.memberConnection = true
	s, err := scraper.NewMetrics(ms.scrape, scraper.WithStart(ms.start), scraper.WithShutdown(ms.shutdown))
	if err != nil {
		return clusterscraper.MemberScrapers[scraper.Metrics]{}, err
	}
	return clusterscraper.MemberScrapers[scraper.Metrics]{
		Type:     metadata.Type,
		Scrapers: []scraper.Metrics{s},
		Ready:    func(ctx context.Context) error { return ms.checkMember(ctx, m.ID) },
	}, nil
}

// checkMember confirms that the scraper's client reaches the member discovery
// named. Connecting a client does not reach the server, so without this an
// unreachable endpoint, or one that reaches another member, would look like a
// member that started.
func (s *mongodbScraper) checkMember(ctx context.Context, memberID string) error {
	if s.client == nil {
		return errors.New("client not started")
	}
	result, err := s.client.RunCommand(ctx, adminDatabase, bson.M{"hello": 1})
	if err != nil {
		return fmt.Errorf("failed to run hello: %w", err)
	}
	if _, ok := result["setName"]; !ok {
		return nil // a server outside a replica set is its own and only member
	}
	if self, _ := result["me"].(string); !strings.EqualFold(self, memberID) {
		return fmt.Errorf("endpoint reaches member %q, not %q", self, memberID)
	}
	return nil
}
