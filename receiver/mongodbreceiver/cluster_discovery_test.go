// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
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

// setNewClient replaces how clients are connected, for the rest of the test.
func setNewClient(t *testing.T, connect func(cfg *Config, secondary bool) (client, error)) {
	t.Helper()
	orig := newClient
	t.Cleanup(func() { newClient = orig })
	newClient = func(_ context.Context, cfg *Config, _ *zap.Logger, secondary bool) (client, error) {
		return connect(cfg, secondary)
	}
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

func TestClusterDiscoveryMonitorsEveryConfiguredMongos(t *testing.T) {
	cd := newTestClusterDiscovery(t, bson.M{"isWritablePrimary": true, "msg": "isdbgrid"}, nil)
	cd.cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "mongos1:27017"}, {Endpoint: "Mongos2:27017"}, {Endpoint: "mongos2:27017"}}

	members, err := cd.discover(t.Context())
	require.NoError(t, err)
	// The seed connection reaches whichever mongos answers, so each one is scraped over its own
	// connection rather than only the first, which may be the one that is down. A host listed
	// twice is scraped once.
	require.Equal(t, []clusterscraper.Member{
		{ID: "mongos1:27017", Endpoint: "mongos1:27017"},
		{ID: "mongos2:27017", Endpoint: "Mongos2:27017"},
	}, members)
}

// helloNotFound is the error of a server too old to have the hello command.
var helloNotFound = mongo.CommandError{Code: 59, Name: "CommandNotFound", Message: "no such command: 'hello'"}

func TestClusterDiscoveryFallsBackToIsMaster(t *testing.T) {
	cd := newTestClusterDiscovery(t, nil, helloNotFound)
	cd.seed.client.(*fakeClient).On("RunCommand", mock.Anything, adminDatabase, bson.M{"isMaster": 1}).Return(bson.M{
		"setName": "rs0",
		"me":      "mongo1:27017",
		"hosts":   bson.A{"mongo1:27017", "mongo2:27017"},
	}, nil)

	members, err := cd.discover(t.Context())
	require.NoError(t, err)
	require.Equal(t, []clusterscraper.Member{
		{ID: "mongo1:27017", Endpoint: "mongo1:27017"},
		{ID: "mongo2:27017", Endpoint: "mongo2:27017"},
	}, members)
	require.Equal(t, "rs0", cd.replicaSetName())
}

func TestCheckMemberFallsBackToIsMaster(t *testing.T) {
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), createDefaultConfig().(*Config))
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(nil, helloNotFound)
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{"isMaster": 1}).Return(bson.M{"setName": "rs0", "me": "mongo1:27017"}, nil)
	s.client = fc
	require.NoError(t, s.checkMember(t.Context(), "mongo1:27017", "rs0"))
}

func TestRunHelloOnlyFallsBackWhenHelloIsMissing(t *testing.T) {
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).
		Return(nil, mongo.CommandError{Code: 13, Name: "Unauthorized", Message: "not authorized"})
	_, err := runHello(t.Context(), fc)
	require.ErrorContains(t, err, "not authorized")
	fc.AssertNotCalled(t, "RunCommand", mock.Anything, adminDatabase, bson.M{"isMaster": 1})
}

// failingStart is a receiver that fails to start.
type failingStart struct{ component.ShutdownFunc }

func (failingStart) Start(context.Context, component.Host) error { return errors.New("start failed") }

func TestClusterMetricsReceiverClosesTheSeedWhenStartFails(t *testing.T) {
	seedClient := &fakeClient{}
	seedClient.On("Disconnect", mock.Anything).Return(nil).Once()
	setNewClient(t, func(*Config, bool) (client, error) { return seedClient, nil })
	cfg := createDefaultConfig().(*Config)
	cfg.ClusterDiscovery.Enabled = true
	r := &clusterMetricsReceiver{Metrics: failingStart{}, seed: newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)}

	require.ErrorContains(t, r.Start(t.Context(), componenttest.NewNopHost()), "start failed")
	seedClient.AssertNumberOfCalls(t, "Disconnect", 1)
	// A Shutdown after the failed start does not disconnect the seed a second time.
	require.NoError(t, r.Shutdown(t.Context()))
	seedClient.AssertNumberOfCalls(t, "Disconnect", 1)
}

func TestClusterDiscoveryMemberScrapersConnectDirectlyToTheMember(t *testing.T) {
	type connection struct {
		hosts      []string
		replicaSet string
		discovery  bool
		direct     bool
	}
	var connections []connection
	member := &fakeClient{}
	member.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(bson.M{"setName": "rs0", "me": "Mongo2:27017"}, nil)
	member.On("Disconnect", mock.Anything).Return(nil)
	setNewClient(t, func(cfg *Config, secondary bool) (client, error) {
		connections = append(connections, connection{cfg.hostlist(), cfg.ReplicaSet, cfg.ClusterDiscovery.Enabled, secondary})
		return member, nil
	})
	cd := newTestClusterDiscovery(t, bson.M{"setName": "rs0", "me": "mongo1:27017", "hosts": bson.A{"mongo1:27017", "Mongo2:27017"}}, nil)
	cd.cfg.ReplicaSet = "rs0"
	_, err := cd.discover(t.Context())
	require.NoError(t, err)

	ms, err := cd.memberScrapers(t.Context(), clusterscraper.Member{ID: "mongo2:27017", Endpoint: "Mongo2:27017"})
	require.NoError(t, err)
	require.NoError(t, ms.Scrapers[0].Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, ms.Ready(t.Context()), "the member's own hello names it, in the set discovery found")
	require.NoError(t, ms.Scrapers[0].Shutdown(t.Context()))

	// One direct connection to the member's endpoint, outside any replica set topology.
	require.Equal(t, []connection{{hosts: []string{"Mongo2:27017"}, direct: true}}, connections)
}

// TestClusterDiscoveryDoesNotNeedAPrimary covers a collector that starts while the replica set has
// no primary, for example while too few members are up to elect one: hello, and isMaster on a
// server without hello, run on whichever member answers rather than on the primary only, so the
// members that are up are still found and scraped.
func TestClusterDiscoveryDoesNotNeedAPrimary(t *testing.T) {
	secondary := bson.M{"setName": "rs0", "me": "mongo3:27017", "secondary": true, "hosts": bson.A{"mongo1:27017", "mongo2:27017", "mongo3:27017"}}
	cd := newTestClusterDiscovery(t, secondary, nil)
	members, err := cd.discover(t.Context())
	require.NoError(t, err)
	require.Len(t, members, 3)
	seed := cd.seed.client.(*fakeClient)
	require.Equal(t, readpref.PrimaryPreferredMode.String(), seed.readPreference("hello"))

	cd = newTestClusterDiscovery(t, nil, helloNotFound)
	seed = cd.seed.client.(*fakeClient)
	seed.On("RunCommand", mock.Anything, adminDatabase, bson.M{"isMaster": 1}).Return(secondary, nil)
	_, err = cd.discover(t.Context())
	require.NoError(t, err)
	require.Equal(t, readpref.PrimaryPreferredMode.String(), seed.readPreference("isMaster"))
}

// TestClusterDiscoveryReachesMongosBehindSRVThroughTheName covers mongos routers behind a
// mongodb+srv name. The name stands for the routers its DNS record lists, so the member is reached
// through it, as the seed is, rather than by connecting directly to the name as if it were one
// router. A replica set member found through the name is still reached directly.
func TestClusterDiscoveryReachesMongosBehindSRVThroughTheName(t *testing.T) {
	type connection struct {
		scheme string
		hosts  []string
		direct bool
	}
	var connections []connection
	mongos := &fakeClient{}
	mongos.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(bson.M{"isWritablePrimary": true, "msg": "isdbgrid"}, nil)
	mongos.On("Disconnect", mock.Anything).Return(nil)
	setNewClient(t, func(cfg *Config, secondary bool) (client, error) {
		connections = append(connections, connection{cfg.Scheme, cfg.hostlist(), secondary})
		return mongos, nil
	})
	cd := newTestClusterDiscovery(t, bson.M{"isWritablePrimary": true, "msg": "isdbgrid"}, nil)
	cd.cfg.Scheme = "mongodb+srv"
	cd.cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "Cluster0.example.mongodb.net"}}

	members, err := cd.discover(t.Context())
	require.NoError(t, err)
	require.Equal(t, []clusterscraper.Member{{ID: "cluster0.example.mongodb.net", Endpoint: "Cluster0.example.mongodb.net"}}, members)
	ms, err := cd.memberScrapers(t.Context(), members[0])
	require.NoError(t, err)
	require.NoError(t, ms.Scrapers[0].Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, ms.Ready(t.Context()))
	require.NoError(t, ms.Scrapers[0].Shutdown(t.Context()))

	node := clusterscraper.Member{ID: "shard-00-00.example.mongodb.net:27017", Endpoint: "shard-00-00.example.mongodb.net:27017"}
	ms, err = cd.memberScrapers(t.Context(), node)
	require.NoError(t, err)
	require.NoError(t, ms.Scrapers[0].Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, ms.Scrapers[0].Shutdown(t.Context()))

	require.Equal(t, []connection{
		{scheme: "mongodb+srv", hosts: []string{"Cluster0.example.mongodb.net"}},
		{scheme: "mongodb+srv", hosts: []string{"shard-00-00.example.mongodb.net:27017"}, direct: true},
	}, connections)
}
