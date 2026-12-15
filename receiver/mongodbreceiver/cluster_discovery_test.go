// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/clusterscraper"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

func newTestClusterDiscovery(t *testing.T, hello bson.M, helloErr error) *clusterDiscovery {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "seed:27017"}}
	cfg.ClusterDiscovery.Enabled = true
	params := receivertest.NewNopSettings(metadata.Type)
	seed := newMongodbScraper(params, cfg)
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(hello, helloErr)
	seed.client = fc
	return &clusterDiscovery{params: params, cfg: cfg, seed: seed}
}

func TestClusterDiscoveryListsReplicaSetMembers(t *testing.T) {
	cd := newTestClusterDiscovery(t, bson.M{
		"setName":  "rs0",
		"me":       "Mongo2:27017",
		"hosts":    bson.A{"mongo1:27017", "Mongo2:27017", "mongo3:27017"},
		"passives": bson.A{"mongo4:27017"},
		"arbiters": bson.A{"arbiter:27017"},
	}, nil)

	members, err := cd.discover(t.Context())
	require.NoError(t, err)
	// The seed itself first, each member once, arbiters left out as they hold no data.
	require.Equal(t, []clusterscraper.Member{
		{ID: "mongo2:27017", Endpoint: "Mongo2:27017"},
		{ID: "mongo1:27017", Endpoint: "mongo1:27017"},
		{ID: "mongo3:27017", Endpoint: "mongo3:27017"},
		{ID: "mongo4:27017", Endpoint: "mongo4:27017"},
	}, members)
	require.Equal(t, "rs0", cd.replicaSetName(), "the members' Ready checks expect the set discovery found")
}

func TestClusterDiscoveryStandaloneIsItsOwnMember(t *testing.T) {
	cd := newTestClusterDiscovery(t, bson.M{"isWritablePrimary": true}, nil)

	members, err := cd.discover(t.Context())
	require.NoError(t, err)
	require.Equal(t, []clusterscraper.Member{{ID: "seed:27017", Endpoint: "seed:27017"}}, members)
	require.Empty(t, cd.replicaSetName())
}

func TestClusterDiscoveryWarnsAboutAMongosSeedOnce(t *testing.T) {
	cd := newTestClusterDiscovery(t, bson.M{"isWritablePrimary": true, "msg": "isdbgrid"}, nil)
	core, logs := observer.New(zapcore.WarnLevel)
	cd.params.Logger = zap.New(core)

	for range 3 {
		members, err := cd.discover(t.Context())
		require.NoError(t, err)
		require.Equal(t, []clusterscraper.Member{{ID: "seed:27017", Endpoint: "seed:27017"}}, members,
			"only the mongos itself is monitored")
	}
	require.Equal(t, 1, logs.FilterMessageSnippet("is a mongos").Len(), "warned about once, not at every refresh")
}

func TestClusterDiscoveryFails(t *testing.T) {
	cd := newTestClusterDiscovery(t, nil, errors.New("server selection timeout"))
	_, err := cd.discover(t.Context())
	require.ErrorContains(t, err, "server selection timeout")

	cd = newTestClusterDiscovery(t, bson.M{"setName": "rs0"}, nil)
	_, err = cd.discover(t.Context())
	require.ErrorIs(t, err, errNoReplicaSetConfig, "a replica set member that reports no hosts")

	cd.seed.client = nil
	_, err = cd.discover(t.Context())
	require.ErrorContains(t, err, "seed client not started")
}

func TestClusterDiscoveryMemberScrapers(t *testing.T) {
	cd := newTestClusterDiscovery(t, nil, nil)
	cd.cfg.ReplicaSet = "rs0"

	ms, err := cd.memberScrapers(t.Context(), clusterscraper.Member{ID: "mongo1:27017", Endpoint: "mongo1:27017"})
	require.NoError(t, err)
	require.Equal(t, metadata.Type, ms.Type)
	require.Len(t, ms.Scrapers, 1)
	require.NotNil(t, ms.Ready)
	require.ErrorContains(t, ms.Ready(t.Context()), "client not started", "not ready before the scraper starts")
	require.NoError(t, ms.Shutdown.Shutdown(t.Context()))

	// The receiver's own config, used by the seed, is left as configured.
	require.Equal(t, "seed:27017", cd.cfg.Hosts[0].Endpoint)
	require.Equal(t, "rs0", cd.cfg.ReplicaSet)
	require.True(t, cd.cfg.ClusterDiscovery.Enabled)
}

func TestCheckMember(t *testing.T) {
	for name, tc := range map[string]struct {
		setName  string // the replica set discovery found
		hello    bson.M
		helloErr error
		wantErr  string
	}{
		"same member":    {setName: "rs0", hello: bson.M{"setName": "rs0", "me": "Mongo1:27017"}},
		"another member": {setName: "rs0", hello: bson.M{"setName": "rs0", "me": "mongo2:27017"}, wantErr: `endpoint reaches member "mongo2:27017", not "mongo1:27017"`},
		"no me":          {setName: "rs0", hello: bson.M{"setName": "rs0"}, wantErr: `endpoint reaches member "", not "mongo1:27017"`},
		"another set":    {setName: "rs0", hello: bson.M{"setName": "rs1", "me": "mongo1:27017"}, wantErr: `endpoint reaches a member of replica set "rs1", not "rs0"`},
		// A member restarted without --replSet on the same port.
		"not in a set":     {setName: "rs0", hello: bson.M{"isWritablePrimary": true}, wantErr: `endpoint reaches a server that is not in replica set "rs0"`},
		"standalone seed":  {hello: bson.M{"isWritablePrimary": true}},
		"seed set started": {hello: bson.M{"setName": "rs0", "me": "mongo1:27017"}},
		"unreachable":      {setName: "rs0", helloErr: errors.New("server selection timeout"), wantErr: "server selection timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), createDefaultConfig().(*Config))
			fc := &fakeClient{}
			fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(tc.hello, tc.helloErr)
			s.client = fc
			err := s.checkMember(t.Context(), "mongo1:27017", tc.setName)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestCreateMetricsWithClusterDiscovery(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "seed:27017"}}
	cfg.ClusterDiscovery.Enabled = true

	r, err := NewFactory().CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.IsType(t, &clusterMetricsReceiver{}, r)
	require.NoError(t, r.Shutdown(t.Context()))
}

func TestValidateClusterDiscovery(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "seed:27017"}}
	cfg.ClusterDiscovery = ClusterDiscovery{Enabled: true}
	require.ErrorContains(t, cfg.Validate(), "cluster_discovery.refresh_interval must be greater than 0")

	cfg.ClusterDiscovery.RefreshInterval = 0
	cfg.ClusterDiscovery.Enabled = false
	require.NoError(t, cfg.Validate(), "refresh_interval is only checked when discovery is enabled")
}
