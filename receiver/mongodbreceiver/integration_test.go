// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package mongodbreceiver

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	mongooptions "go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/scraperinttest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

const mongoPort = "27017"

func TestIntegration(t *testing.T) {
	t.Run("4.4", integrationTest("4_4", []string{"/setup.sh"}, func(*Config) {}))
	t.Run("5.0", integrationTest("5_0", []string{"/setup.sh"}, func(*Config) {}))
	t.Run("6.0", integrationTest("6_0", []string{"/setup.sh"}, func(*Config) {}))
	t.Run("7.0", integrationTest("7_0", []string{"/setup.sh"}, func(*Config) {}))
	t.Run("4.4lpu", integrationTest("4_4lpu", []string{"/lpu.sh"}, func(cfg *Config) {
		cfg.Username = "otelu"
		cfg.Password = "otelp"
	}))
}

func integrationTest(name string, script []string, cfgMod func(*Config)) func(*testing.T) {
	dockerFile := fmt.Sprintf("Dockerfile.mongodb.%s", name)
	expectedFile := fmt.Sprintf("expected.%s.yaml", name)
	return scraperinttest.NewIntegrationTest(
		NewFactory(),
		scraperinttest.WithContainerRequest(
			testcontainers.ContainerRequest{
				FromDockerfile: testcontainers.FromDockerfile{
					Context:    filepath.Join("testdata", "integration"),
					Dockerfile: dockerFile,
				},
				ExposedPorts: []string{mongoPort},
				WaitingFor:   wait.ForListeningPort(mongoPort).WithStartupTimeout(time.Minute),
				LifecycleHooks: []testcontainers.ContainerLifecycleHooks{{
					PostStarts: []testcontainers.ContainerHook{
						scraperinttest.RunScript(script),
					},
				}},
			},
		),
		scraperinttest.WithCustomConfig(
			func(t *testing.T, cfg component.Config, ci *scraperinttest.ContainerInfo) {
				rCfg := cfg.(*Config)
				cfgMod(rCfg)
				rCfg.ControllerConfig.CollectionInterval = 2 * time.Second
				rCfg.MetricsBuilderConfig.Metrics.MongodbLockAcquireTime.Enabled = false
				rCfg.Hosts = []confignet.TCPAddrConfig{
					{
						Endpoint: fmt.Sprintf("%s:%s", ci.Host(t), ci.MappedPort(t, mongoPort)),
					},
				}
				rCfg.ClientConfig.Insecure = true
			},
		),
		scraperinttest.WithExpectedFile(filepath.Join("testdata", "integration", expectedFile)),
		scraperinttest.WithCompareOptions(
			pmetrictest.IgnoreMetricValues(),
			pmetrictest.IgnoreMetricDataPointsOrder(),
			pmetrictest.IgnoreStartTimestamp(),
			pmetrictest.IgnoreTimestamp(),
			pmetrictest.IgnoreResourceAttributeValue("server.address"),
			pmetrictest.IgnoreResourceAttributeValue("service.instance.id"),
		),
	).Run
}

func TestTopQueryFromContainer(t *testing.T) {
	for _, version := range []string{"4.4", "5.0", "6.0", "7.0"} {
		t.Run(version, func(t *testing.T) {
			topQueryIntegrationTest(t, version)
		})
	}
}

func topQueryIntegrationTest(t *testing.T, mongoVersion string) {
	ci, err := testcontainers.GenericContainer(
		t.Context(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				FromDockerfile: testcontainers.FromDockerfile{
					Context:    filepath.Join("testdata", "integration"),
					Dockerfile: "Dockerfile.mongodb.top_query",
					BuildArgs:  map[string]*string{"MONGO_VERSION": &mongoVersion},
				},
				ExposedPorts: []string{mongoPort},
				WaitingFor:   wait.ForListeningPort(mongoPort).WithStartupTimeout(time.Minute),
				LifecycleHooks: []testcontainers.ContainerLifecycleHooks{{
					PostStarts: []testcontainers.ContainerHook{
						scraperinttest.RunScript([]string{"/setup_top_query.sh"}),
					},
				}},
			},
		},
	)
	assert.NoError(t, err)
	assert.NoError(t, ci.Start(t.Context()))
	defer testcontainers.CleanupContainer(t, ci)

	port, err := ci.MappedPort(t.Context(), mongoPort)
	assert.NoError(t, err)
	endpoint := fmt.Sprintf("localhost:%s", port.Port())

	cfg := createDefaultConfig().(*Config)
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: endpoint}}
	cfg.ClientConfig.Insecure = true
	cfg.DirectConnection = true
	lbc := metadata.DefaultLogsBuilderConfig()
	lbc.Events.DbServerTopQuery.Enabled = true
	cfg.LogsBuilderConfig = lbc
	cfg.TopQueryCollection.CollectionInterval = time.Millisecond

	s := newMongodbScraper(receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.Must(zap.NewProduction()),
		},
	}, cfg)
	assert.NoError(t, s.start(t.Context(), nil))
	defer func() { assert.NoError(t, s.shutdown(t.Context())) }()

	queryCtx, cancelQuery := context.WithCancel(t.Context())
	defer cancelQuery()
	var queriesRun atomic.Int32
	go func() {
		mongoClient, clientErr := mongo.Connect(mongooptions.Client().ApplyURI("mongodb://" + endpoint))
		if clientErr != nil {
			return
		}
		defer mongoClient.Disconnect(t.Context()) //nolint:errcheck
		coll := mongoClient.Database("testdb").Collection("orders")
		for {
			select {
			case <-queryCtx.Done():
				return
			default:
				coll.Find(queryCtx, bson.M{"status": "pending"}) //nolint:errcheck
				queriesRun.Add(1)
			}
		}
	}()

	assert.Eventually(t, func() bool {
		return queriesRun.Load() > 0
	}, 10*time.Second, 100*time.Millisecond, "workload did not start in time")

	assert.EventuallyWithT(t, func(tt *assert.CollectT) {
		logs, scrapeErr := s.scrapeTopQueryLogs(t.Context())
		assert.NoError(tt, scrapeErr)

		found := false
		for i := 0; i < logs.ResourceLogs().Len(); i++ {
			scopeLogs := logs.ResourceLogs().At(i).ScopeLogs()
			for j := 0; j < scopeLogs.Len(); j++ {
				records := scopeLogs.At(j).LogRecords()
				for k := 0; k < records.Len(); k++ {
					attrs := records.At(k).Attributes().AsRaw()
					if ns, ok := attrs["db.namespace"]; !ok || ns != "testdb" {
						continue
					}
					if col, ok := attrs["db.collection.name"]; !ok || col != "orders" {
						continue
					}
					assert.NotEmpty(tt, attrs["db.query.text"], "db.query.text should be non-empty")
					assert.NotEmpty(tt, attrs["db.operation.name"], "db.operation.name should be non-empty")
					found = true
				}
			}
		}
		assert.True(tt, found, "expected a top_query event for testdb.orders")
	}, 30*time.Second, 500*time.Millisecond)
}

// TestIntegrationReplicaSetIdentity scrapes a one-member replica set both through
// cluster_discovery and with a receiver set up by hand for the member, and checks that the two
// report the same replica set identity, which is what groups the members of a replica set. The
// member is initiated under localhost and the port the test reaches it on, so the discovery seed,
// which connects to the members by their names in the replica set, reaches it too.
func TestIntegrationReplicaSetIdentity(t *testing.T) {
	port := startReplicaSetMember(t)

	member := "localhost:" + port
	discovered := scrapeReplicaSetIdentity(t, member, func(cfg *Config) {
		cfg.ClusterDiscovery = ClusterDiscovery{Enabled: true, RefreshInterval: time.Second}
	})
	manual := scrapeReplicaSetIdentity(t, member, func(cfg *Config) { cfg.DirectConnection = true })

	for name, attrs := range map[string]map[string]any{"cluster_discovery": discovered, "direct_connection": manual} {
		assert.Equal(t, "rs0", attrs["mongodb.replica_set.name"], name)
		assert.Regexp(t, "^[0-9a-f]{24}$", attrs["mongodb.replica_set.id"], name)
		assert.Equal(t, member, attrs["mongodb.replica_set.member.name"], name)
	}
	assert.Equal(t, discovered["mongodb.replica_set.id"], manual["mongodb.replica_set.id"])

	// cluster_discovery reports the member under its name in the replica set, the address the
	// collector reaches it at: here a loopback name, so the collector host's name. A receiver with
	// direct_connection reports the location the member gives for itself, the container's host
	// name, so the two have different service.instance.id values.
	hostname, err := os.Hostname()
	require.NoError(t, err)
	wantPort, err := strconv.ParseInt(port, 10, 64)
	require.NoError(t, err)
	assert.Equal(t, hostname, discovered["server.address"])
	assert.Equal(t, wantPort, discovered["server.port"])
	assert.Equal(t, generateInstanceID(hostname, wantPort), discovered["service.instance.id"])
	assert.Equal(t, wantPort, manual["server.port"])
	assert.NotEqual(t, discovered["service.instance.id"], manual["service.instance.id"])
}

// startReplicaSetMember starts a one-member replica set rs0 whose member is named localhost and the
// host port it is reached on, and returns that port. The host port must match the member's name,
// so it is picked up front and bound explicitly; it is picked again if another process took it in
// the meantime.
func startReplicaSetMember(t *testing.T) string {
	t.Helper()
	for attempt := 1; ; attempt++ {
		port := freePort(t)
		c, err := testcontainers.GenericContainer(t.Context(), testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        "mongo:7.0@sha256:b6421fd6d1c5ded6377b397d8983e2f82e2100dc5123332dcfda2065a472be5b",
				Cmd:          []string{"--replSet", "rs0", "--bind_ip_all", "--port", port},
				ExposedPorts: []string{port + "/tcp"},
				HostConfigModifier: func(hc *container.HostConfig) {
					hc.PortBindings = network.PortMap{
						network.MustParsePort(port + "/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: port}},
					}
				},
				WaitingFor: wait.ForLog("Waiting for connections").WithStartupTimeout(time.Minute),
				LifecycleHooks: []testcontainers.ContainerLifecycleHooks{{
					// Retried until mongod accepts connections, then waits for the member to be primary.
					PostStarts: []testcontainers.ContainerHook{scraperinttest.RunScript([]string{
						"bash", "-c", fmt.Sprintf(
							`for i in $(seq 60); do mongosh --port %[1]s --quiet --eval '`+
								`rs.initiate({_id: "rs0", members: [{_id: 0, host: "localhost:%[1]s"}]}); `+
								`while (!db.hello().isWritablePrimary) { sleep(200) }' && exit 0; sleep 1; done; exit 1`, port,
						),
					})},
				}},
			},
			Started: true,
		})
		testcontainers.CleanupContainer(t, c)
		if err != nil && attempt < 3 && (strings.Contains(err.Error(), "port is already allocated") ||
			strings.Contains(err.Error(), "address already in use")) {
			continue
		}
		require.NoError(t, err)
		return port
	}
}

// scrapeReplicaSetIdentity runs a metrics receiver against the replica set member at endpoint and
// returns the resource attributes of the first scrape that carries the replica set ID.
func scrapeReplicaSetIdentity(t *testing.T, endpoint string, configure func(*Config)) map[string]any {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: endpoint}}
	cfg.ClientConfig.Insecure = true
	cfg.ControllerConfig.CollectionInterval = time.Second
	cfg.Timeout = 5 * time.Second
	for _, ra := range []*metadata.ResourceAttributesConfig{&cfg.MetricsBuilderConfig.ResourceAttributes, &cfg.LogsBuilderConfig.ResourceAttributes} {
		ra.MongodbReplicaSetName.Enabled = true
		ra.MongodbReplicaSetID.Enabled = true
		ra.MongodbReplicaSetMemberName.Enabled = true
	}
	configure(cfg)
	require.NoError(t, cfg.Validate())

	sink := new(consumertest.MetricsSink)
	r, err := NewFactory().CreateMetrics(t.Context(), receivertest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, r.Shutdown(t.Context())) }()

	var attrs map[string]any
	require.Eventually(t, func() bool {
		for _, md := range sink.AllMetrics() {
			for i := 0; i < md.ResourceMetrics().Len(); i++ {
				a := md.ResourceMetrics().At(i).Resource().Attributes().AsRaw()
				if _, ok := a["mongodb.replica_set.id"]; ok {
					attrs = a
					return true
				}
			}
		}
		return false
	}, time.Minute, 500*time.Millisecond, "no scrape reported the replica set ID")
	return attrs
}

// freePort returns a TCP port that was free when it was picked.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}
