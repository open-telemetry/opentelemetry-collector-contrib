// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/go-version"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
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
		"setName":           "rs0",
		"isWritablePrimary": true,
		"me":                "Mongo2:27017",
		"hosts":             bson.A{"mongo1:27017", "Mongo2:27017", "mongo3:27017"},
		"passives":          bson.A{"mongo4:27017"},
		"arbiters":          bson.A{"arbiter:27017"},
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
		"setName":  "rs0",
		"ismaster": true,
		"me":       "mongo1:27017",
		"hosts":    bson.A{"mongo1:27017", "mongo2:27017"},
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
	cd := newTestClusterDiscovery(t, bson.M{"setName": "rs0", "isWritablePrimary": true, "me": "mongo1:27017", "hosts": bson.A{"mongo1:27017", "Mongo2:27017"}}, nil)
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
// members that are up are still found and scraped. A secondary's list is incomplete, so the members
// it lists are started and none is stopped (see TestClusterDiscoveryKeepsMembersAStaleSecondaryLeavesOut).
func TestClusterDiscoveryDoesNotNeedAPrimary(t *testing.T) {
	secondary := bson.M{"setName": "rs0", "isWritablePrimary": false, "secondary": true, "me": "mongo3:27017", "hosts": bson.A{"mongo1:27017", "mongo2:27017", "mongo3:27017"}}
	cd := newTestClusterDiscovery(t, secondary, nil)
	members, err := cd.discover(t.Context())
	require.ErrorIs(t, err, clusterscraper.ErrIncompleteDiscovery)
	require.Len(t, members, 3)
	seed := cd.seed.client.(*fakeClient)
	require.Equal(t, readpref.PrimaryPreferredMode.String(), seed.readPreference("hello"))

	isMasterSecondary := bson.M{"setName": "rs0", "ismaster": false, "secondary": true, "me": "mongo3:27017", "hosts": bson.A{"mongo1:27017", "mongo2:27017", "mongo3:27017"}}
	cd = newTestClusterDiscovery(t, nil, helloNotFound)
	seed = cd.seed.client.(*fakeClient)
	seed.On("RunCommand", mock.Anything, adminDatabase, bson.M{"isMaster": 1}).Return(isMasterSecondary, nil)
	members, err = cd.discover(t.Context())
	require.ErrorIs(t, err, clusterscraper.ErrIncompleteDiscovery)
	require.Len(t, members, 3)
	require.Equal(t, readpref.PrimaryPreferredMode.String(), seed.readPreference("isMaster"))
}

// TestClusterDiscoveryOnlyThePrimaryListIsComplete covers which member lists are complete, so that
// a running member they leave out is stopped: the primary's, whether hello or isMaster reports it,
// and the configured hosts of a seed outside a replica set. Any other member can hold an older
// replica set configuration.
func TestClusterDiscoveryOnlyThePrimaryListIsComplete(t *testing.T) {
	hosts := bson.A{"mongo1:27017", "mongo2:27017"}
	for name, tc := range map[string]struct {
		hello    bson.M
		complete bool
	}{
		"primary":                  {hello: bson.M{"setName": "rs0", "isWritablePrimary": true, "me": "mongo1:27017", "hosts": hosts}, complete: true},
		"secondary":                {hello: bson.M{"setName": "rs0", "isWritablePrimary": false, "secondary": true, "me": "mongo2:27017", "hosts": hosts}},
		"isMaster, primary":        {hello: bson.M{"setName": "rs0", "ismaster": true, "me": "mongo1:27017", "hosts": hosts}, complete: true},
		"isMaster, secondary":      {hello: bson.M{"setName": "rs0", "ismaster": false, "secondary": true, "me": "mongo2:27017", "hosts": hosts}},
		"no role reported":         {hello: bson.M{"setName": "rs0", "me": "mongo2:27017", "hosts": hosts}},
		"standalone":               {hello: bson.M{"isWritablePrimary": true}, complete: true},
		"mongos":                   {hello: bson.M{"isWritablePrimary": true, "msg": "isdbgrid"}, complete: true},
		"not in a replica set yet": {hello: bson.M{"isWritablePrimary": false}, complete: true},
	} {
		t.Run(name, func(t *testing.T) {
			members, err := newTestClusterDiscovery(t, tc.hello, nil).discover(t.Context())
			require.NotEmpty(t, members)
			if tc.complete {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, clusterscraper.ErrIncompleteDiscovery)
			require.ErrorContains(t, err, "mongo2:27017", "names the member the list was read from")
		})
	}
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

// TestClusterDiscoveryKeepsMembersAStaleSecondaryLeavesOut covers member lists read from
// secondaries, through the controller that runs discovery. While the replica set has no primary, a
// secondary's list starts the members it lists. A secondary can hold an older replica set
// configuration than the primary, for example while it is cut off from the primary, so a running
// member its list leaves out is kept; it is stopped once the primary's list leaves it out too.
func TestClusterDiscoveryKeepsMembersAStaleSecondaryLeavesOut(t *testing.T) {
	seed := &switchingSeed{fakeClient: &fakeClient{}}
	var mu sync.Mutex
	members := map[string]*trackedMember{}
	setNewClient(t, func(cfg *Config, member bool) (client, error) {
		if !member {
			return seed, nil
		}
		host := strings.ToLower(cfg.hostlist()[0])
		m := &trackedMember{fakeClient: &fakeClient{}}
		m.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(bson.M{"setName": "rs0", "me": host}, nil)
		mu.Lock()
		defer mu.Unlock()
		members[host] = m
		return m, nil
	})
	running := func(hosts ...string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, h := range hosts {
			if m := members[h]; m == nil || m.stopped.Load() {
				return false
			}
		}
		return true
	}
	stopped := func(host string) bool {
		mu.Lock()
		defer mu.Unlock()
		m := members[host]
		return m != nil && m.stopped.Load()
	}
	memberList := func(fromPrimary bool, self string, hosts ...string) bson.M {
		list := bson.A{}
		for _, h := range hosts {
			list = append(list, h)
		}
		return bson.M{"setName": "rs0", "isWritablePrimary": fromPrimary, "secondary": !fromPrimary, "me": self, "hosts": list}
	}

	cfg := createDefaultConfig().(*Config)
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "mongo2:27017"}}
	cfg.ClusterDiscovery.Enabled = true
	cfg.ClusterDiscovery.RefreshInterval = 100 * time.Millisecond
	// Nothing is scraped during the test, which is about the members that run.
	cfg.ControllerConfig.InitialDelay = time.Hour
	cfg.ControllerConfig.CollectionInterval = time.Hour
	r, err := createClusterMetricsReceiver(receivertest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	require.NoError(t, err)

	// The collector starts while the replica set has no primary.
	seed.answer(memberList(false, "mongo2:27017", "mongo1:27017", "mongo2:27017", "mongo3:27017"))
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, r.Shutdown(t.Context())) }()
	require.Eventually(t, func() bool { return running("mongo1:27017", "mongo2:27017", "mongo3:27017") },
		10*time.Second, 10*time.Millisecond, "a secondary's list starts the members it lists")

	// A secondary with an older configuration leaves mongo3 out, over several refreshes.
	seed.answer(memberList(false, "mongo2:27017", "mongo1:27017", "mongo2:27017"))
	refreshes := seed.hellos.Load()
	require.Eventually(t, func() bool { return seed.hellos.Load() >= refreshes+3 }, 10*time.Second, 10*time.Millisecond)
	require.True(t, running("mongo1:27017", "mongo2:27017", "mongo3:27017"), "a secondary's list stops no member")

	// The primary's list is complete: mongo3 has left the replica set.
	seed.answer(memberList(true, "mongo1:27017", "mongo1:27017", "mongo2:27017"))
	require.Eventually(t, func() bool { return stopped("mongo3:27017") }, 10*time.Second, 10*time.Millisecond,
		"a member the primary's list leaves out is stopped")
	require.True(t, running("mongo1:27017", "mongo2:27017"))
}

// switchingSeed is a seed connection whose hello answer a test changes while discovery runs.
type switchingSeed struct {
	*fakeClient
	hello  atomic.Pointer[bson.M]
	hellos atomic.Int64
}

func (s *switchingSeed) answer(hello bson.M) { s.hello.Store(&hello) }

func (s *switchingSeed) RunCommand(context.Context, string, any, ...options.Lister[options.RunCmdOptions]) (bson.M, error) {
	s.hellos.Add(1)
	return *s.hello.Load(), nil
}

func (*switchingSeed) Disconnect(context.Context) error { return nil }

// trackedMember is a member's connection that records whether its scraper was stopped.
type trackedMember struct {
	*fakeClient
	stopped atomic.Bool
}

func (m *trackedMember) Disconnect(context.Context) error {
	m.stopped.Store(true)
	return nil
}

// TestClusterDiscoveryWarnsOnceAboutAListFromANonPrimary covers the log of a member list read from
// a member that is not the primary: a warning when that starts, not at every refresh, and an info
// message once the primary's list is read again.
func TestClusterDiscoveryWarnsOnceAboutAListFromANonPrimary(t *testing.T) {
	cd := newTestClusterDiscovery(t, nil, nil)
	seed := &switchingSeed{fakeClient: &fakeClient{}}
	cd.seed.client = seed
	core, logs := observer.New(zapcore.InfoLevel)
	cd.params.Logger = zap.New(core)
	hosts := bson.A{"mongo1:27017", "mongo2:27017"}

	seed.answer(bson.M{"setName": "rs0", "isWritablePrimary": false, "secondary": true, "me": "mongo2:27017", "hosts": hosts})
	for range 3 {
		_, err := cd.discover(t.Context())
		require.ErrorIs(t, err, clusterscraper.ErrIncompleteDiscovery)
	}
	warnings := logs.FilterMessageSnippet("not the primary").All()
	require.Len(t, warnings, 1, "warned about once, not at every refresh")
	require.Equal(t, zapcore.WarnLevel, warnings[0].Level)
	require.Equal(t, "mongo2:27017", warnings[0].ContextMap()["read_from"])

	seed.answer(bson.M{"setName": "rs0", "isWritablePrimary": true, "me": "mongo1:27017", "hosts": hosts})
	for range 2 {
		_, err := cd.discover(t.Context())
		require.NoError(t, err)
	}
	require.Equal(t, 1, logs.FilterMessageSnippet("from the primary again").Len())
	require.Equal(t, 1, logs.FilterMessageSnippet("not the primary").Len())
}

func TestCheckReachesMember(t *testing.T) {
	status := func(set, me string) bson.M {
		if set == "" {
			return bson.M{"host": "standalone:27017"}
		}
		return bson.M{"repl": bson.M{"setName": set, "me": me}}
	}
	s := &mongodbScraper{memberID: "mongo2:27017", memberSet: "rs0"}
	require.NoError(t, s.checkReachesMember(status("rs0", "Mongo2:27017")), "member names compare without case")
	require.ErrorContains(t, s.checkReachesMember(status("rs0", "mongo3:27017")), `now reaches member "mongo3:27017" of replica set "rs0"`)
	require.ErrorContains(t, s.checkReachesMember(status("rs1", "mongo2:27017")), `of replica set "rs1"`)
	require.ErrorContains(t, s.checkReachesMember(status("", "")), "not in a replica set")
	noConfig := bson.M{"repl": bson.M{"isreplicaset": true, "info": "Does not have a valid replica set config"}}
	require.ErrorContains(t, s.checkReachesMember(noConfig), "has no valid replica set configuration",
		"a member that starts, or was removed, is not mistaken for a server outside any replica set")
	require.NoError(t, (&mongodbScraper{}).checkReachesMember(status("rs1", "mongo3:27017")),
		"a scraper not created for one discovered member checks nothing")
}

// TestClusterDiscoveryMemberRecordsNothingFromAnotherMember covers a member whose endpoint reaches
// another member after it started, for example once its name or address is given to that member:
// its scrapes record nothing, so the other member is not reported twice, under its own resource.
func TestClusterDiscoveryMemberRecordsNothingFromAnotherMember(t *testing.T) {
	member := &fakeClient{}
	member.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(bson.M{"setName": "rs0", "me": "mongo2:27017"}, nil)
	member.On("GetVersion", mock.Anything).Return(version.Must(version.NewVersion("7.0")), nil)
	member.On("ServerStatus", mock.Anything, adminDatabase).Return(replicaSetMemberStatus(t, "mongo3:27017"), nil)
	member.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{}, nil)
	member.On("Disconnect", mock.Anything).Return(nil)
	setNewClient(t, func(*Config, bool) (client, error) { return member, nil })
	cd := newTestClusterDiscovery(t, bson.M{"setName": "rs0", "isWritablePrimary": true, "me": "mongo1:27017", "hosts": bson.A{"mongo1:27017", "mongo2:27017", "mongo3:27017"}}, nil)
	// Only metrics that serverStatus alone provides, so that a scrape without the check would
	// record them, rather than stop at a command this test does not answer.
	cd.cfg.MetricsBuilderConfig = onlyNetworkRequestCount().MetricsBuilderConfig
	_, err := cd.discover(t.Context())
	require.NoError(t, err)

	ms, err := cd.memberScrapers(t.Context(), clusterscraper.Member{ID: "mongo2:27017", Endpoint: "mongo2:27017"})
	require.NoError(t, err)
	require.NoError(t, ms.Scrapers[0].Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, ms.Scrapers[0].Shutdown(t.Context())) }()
	require.NoError(t, ms.Ready(t.Context()), "the member's endpoint reached it when it started")

	md, err := ms.Scrapers[0].ScrapeMetrics(t.Context())
	require.ErrorContains(t, err, `endpoint of member "mongo2:27017" of replica set "rs0" now reaches member "mongo3:27017"`)
	require.Zero(t, md.ResourceMetrics().Len(), "nothing is recorded from the other member")
	member.AssertNotCalled(t, "ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything)
}

// TestClusterDiscoveryNamesMembersThatReportTheSameHost covers members started with the same host
// name, as containers can be, so that they report the same location for themselves: each member's
// metrics are reported under its name in the replica set, so the members' resources stay apart.
func TestClusterDiscoveryNamesMembersThatReportTheSameHost(t *testing.T) {
	members := map[string]*fakeClient{}
	for _, name := range []string{"mongo1:27017", "mongo2:27018"} {
		status := replicaSetMemberStatus(t, name)
		status["host"] = "mongo:27017"
		fc := &fakeClient{}
		fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(bson.M{"setName": "rs0", "me": name}, nil)
		fc.On("GetVersion", mock.Anything).Return(version.Must(version.NewVersion("7.0")), nil)
		fc.On("ServerStatus", mock.Anything, adminDatabase).Return(status, nil)
		fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{}, nil)
		fc.On("Disconnect", mock.Anything).Return(nil)
		members[name] = fc
	}
	setNewClient(t, func(cfg *Config, _ bool) (client, error) { return members[cfg.Hosts[0].Endpoint], nil })
	cd := newTestClusterDiscovery(t, bson.M{"setName": "rs0", "isWritablePrimary": true, "me": "mongo1:27017", "hosts": bson.A{"mongo1:27017", "mongo2:27018"}}, nil)
	cd.cfg.MetricsBuilderConfig = onlyNetworkRequestCount().MetricsBuilderConfig
	discovered, err := cd.discover(t.Context())
	require.NoError(t, err)
	require.Len(t, discovered, 2)

	ports := map[string]int64{}
	ids := map[string]struct{}{}
	for _, m := range discovered {
		ms, err := cd.memberScrapers(t.Context(), m)
		require.NoError(t, err)
		require.NoError(t, ms.Scrapers[0].Start(t.Context(), componenttest.NewNopHost()))
		require.NoError(t, ms.Ready(t.Context()))
		md, err := ms.Scrapers[0].ScrapeMetrics(t.Context())
		require.NoError(t, err)
		require.NoError(t, ms.Scrapers[0].Shutdown(t.Context()))
		require.Equal(t, 1, md.ResourceMetrics().Len())
		attrs := md.ResourceMetrics().At(0).Resource().Attributes()
		address, _ := attrs.Get("server.address")
		port, _ := attrs.Get("server.port")
		id, _ := attrs.Get("service.instance.id")
		ports[address.Str()] = port.Int()
		ids[id.Str()] = struct{}{}
	}
	require.Equal(t, map[string]int64{"mongo1": 27017, "mongo2": 27018}, ports, "each member is reported under its name in the replica set")
	require.Len(t, ids, 2, "each member has its own service.instance.id")
}

// TestClusterDiscoveryReportsServersOutsideAReplicaSetUnderTheirEndpoint covers servers that are not
// in a replica set, such as mongos routers, which discovery takes as members of their own. A server
// reached directly at a configured network endpoint is reported under that endpoint, so routers that
// report the same host name and port for themselves, as containers started with the same host name
// do, stay apart. Routers behind a mongodb+srv name, and a server reached through a Unix domain
// socket, keep the location they report.
func TestClusterDiscoveryReportsServersOutsideAReplicaSetUnderTheirEndpoint(t *testing.T) {
	mongos := bson.M{"isWritablePrimary": true, "msg": "isdbgrid"}
	for _, tc := range []struct {
		desc    string
		hello   bson.M
		scheme  string
		hosts   []string
		want    map[string]int64
		wantIDs int
	}{
		{
			desc:    "two routers that report the same host and port",
			hello:   mongos,
			hosts:   []string{"mongos1.example.com:27017", "mongos2.example.com:27018"},
			want:    map[string]int64{"mongos1.example.com": 27017, "mongos2.example.com": 27018},
			wantIDs: 2,
		},
		{
			desc:    "routers behind a mongodb+srv name",
			hello:   mongos,
			scheme:  "mongodb+srv",
			hosts:   []string{"cluster0.example.mongodb.net"},
			want:    map[string]int64{"shared-host": 27017},
			wantIDs: 1,
		},
		{
			desc:    "a standalone server reached through a Unix domain socket",
			hello:   bson.M{"isWritablePrimary": true},
			hosts:   []string{"%2Ftmp%2Fmongodb-27017.sock"},
			want:    map[string]int64{"shared-host": 27017},
			wantIDs: 1,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			status, err := loadAdminStatusAsMap()
			require.NoError(t, err)
			delete(status, "repl")
			status["host"] = "shared-host:27017"
			fc := &fakeClient{}
			fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(tc.hello, nil)
			fc.On("GetVersion", mock.Anything).Return(version.Must(version.NewVersion("7.0")), nil)
			fc.On("ServerStatus", mock.Anything, adminDatabase).Return(status, nil)
			fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{}, nil)
			fc.On("Disconnect", mock.Anything).Return(nil)
			setNewClient(t, func(*Config, bool) (client, error) { return fc, nil })
			cd := newTestClusterDiscovery(t, tc.hello, nil)
			cd.cfg.Scheme = tc.scheme
			cd.cfg.Hosts = nil
			for _, h := range tc.hosts {
				cd.cfg.Hosts = append(cd.cfg.Hosts, confignet.TCPAddrConfig{Endpoint: h})
			}
			cd.cfg.MetricsBuilderConfig = onlyNetworkRequestCount().MetricsBuilderConfig
			members, err := cd.discover(t.Context())
			require.NoError(t, err)
			require.Len(t, members, len(tc.hosts))

			ports := map[string]int64{}
			ids := map[string]struct{}{}
			for _, m := range members {
				ms, err := cd.memberScrapers(t.Context(), m)
				require.NoError(t, err)
				require.NoError(t, ms.Scrapers[0].Start(t.Context(), componenttest.NewNopHost()))
				require.NoError(t, ms.Ready(t.Context()))
				md, err := ms.Scrapers[0].ScrapeMetrics(t.Context())
				require.NoError(t, err)
				require.NoError(t, ms.Scrapers[0].Shutdown(t.Context()))
				require.Equal(t, 1, md.ResourceMetrics().Len())
				attrs := md.ResourceMetrics().At(0).Resource().Attributes()
				address, _ := attrs.Get("server.address")
				port, _ := attrs.Get("server.port")
				id, _ := attrs.Get("service.instance.id")
				ports[address.Str()] = port.Int()
				ids[id.Str()] = struct{}{}
			}
			require.Equal(t, tc.want, ports)
			require.Len(t, ids, tc.wantIDs)
		})
	}
}

// TestClusterDiscoveryReachesAUnixSocketSeed covers a standalone server, or a mongos, configured as
// a Unix domain socket, URL-encoded as a connection string requires. It is its own member, and its
// direct connection reaches the socket the configured host stands for, as the seed's does.
func TestClusterDiscoveryReachesAUnixSocketSeed(t *testing.T) {
	var memberCfg *Config
	member := &fakeClient{}
	member.On("RunCommand", mock.Anything, adminDatabase, bson.M{"hello": 1}).Return(bson.M{"isWritablePrimary": true}, nil)
	member.On("Disconnect", mock.Anything).Return(nil)
	setNewClient(t, func(cfg *Config, direct bool) (client, error) {
		require.True(t, direct)
		memberCfg = cfg
		return member, nil
	})
	cd := newTestClusterDiscovery(t, bson.M{"isWritablePrimary": true}, nil)
	cd.cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "%2Ftmp%2Fmongodb-27017.sock"}}

	members, err := cd.discover(t.Context())
	require.NoError(t, err)
	require.Equal(t, []clusterscraper.Member{{ID: "%2ftmp%2fmongodb-27017.sock", Endpoint: "%2Ftmp%2Fmongodb-27017.sock"}}, members)
	ms, err := cd.memberScrapers(t.Context(), members[0])
	require.NoError(t, err)
	require.NoError(t, ms.Scrapers[0].Start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, ms.Ready(t.Context()))
	require.NoError(t, ms.Scrapers[0].Shutdown(t.Context()))

	opts, err := memberCfg.ClientOptions(true)
	require.NoError(t, err)
	require.Equal(t, []string{"/tmp/mongodb-27017.sock"}, opts.Hosts)
}
