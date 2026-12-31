// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/go-version"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

func TestNewMongodbScraper(t *testing.T) {
	f := NewFactory()
	cfg := f.CreateDefaultConfig().(*Config)

	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	require.NotEmpty(t, scraper.config.hostlist())
}

func TestGenerateInstanceID(t *testing.T) {
	t.Run("deterministic", func(t *testing.T) {
		// Same inputs should produce the same UUID
		id1 := generateInstanceID("localhost", 27017)
		id2 := generateInstanceID("localhost", 27017)
		require.Equal(t, id1, id2, "same inputs should produce same UUID")
		require.Equal(t, "fd638985-aee9-53f2-95d3-ce3e8483c243", id1)
	})

	t.Run("unique for different ports", func(t *testing.T) {
		id1 := generateInstanceID("localhost", 27017)
		id2 := generateInstanceID("localhost", 27018)
		require.NotEqual(t, id1, id2, "different ports should produce different UUIDs")
	})

	t.Run("unique for different hosts", func(t *testing.T) {
		id1 := generateInstanceID("host1", 27017)
		id2 := generateInstanceID("host2", 27017)
		require.NotEqual(t, id1, id2, "different hosts should produce different UUIDs")
	})

	t.Run("valid UUID v5 format", func(t *testing.T) {
		id := generateInstanceID("localhost", 27017)
		parsed, err := uuid.Parse(id)
		require.NoError(t, err, "generated ID should be a valid UUID")
		require.Equal(t, uuid.Version(5), parsed.Version(), "should be UUID v5")
	})
}

func TestDeriveOperationState(t *testing.T) {
	testCases := []struct {
		name     string
		op       bson.M
		expected metadata.AttributeMongodbOperationState
		ok       bool
	}{
		{
			name:     "active operation",
			op:       bson.M{"active": true},
			expected: metadata.AttributeMongodbOperationStateActive,
			ok:       true,
		},
		{
			name:     "waiting for lock takes precedence",
			op:       bson.M{"active": true, "waitingForLock": true},
			expected: metadata.AttributeMongodbOperationStateWaiting,
			ok:       true,
		},
		{
			name:     "waiting for flow control",
			op:       bson.M{"active": true, "waitingForFlowControl": true},
			expected: metadata.AttributeMongodbOperationStateWaiting,
			ok:       true,
		},
		{
			name:     "waiting for latch",
			op:       bson.M{"active": true, "waitingForLatch": bson.M{"captureName": "FutureResolution"}},
			expected: metadata.AttributeMongodbOperationStateWaiting,
			ok:       true,
		},
		{
			name:     "null waitingForLatch does not count as waiting",
			op:       bson.M{"active": true, "waitingForLatch": nil},
			expected: metadata.AttributeMongodbOperationStateActive,
			ok:       true,
		},
		{
			name:     "empty waitingForLatch document does not count as waiting",
			op:       bson.M{"active": true, "waitingForLatch": bson.M{}},
			expected: metadata.AttributeMongodbOperationStateActive,
			ok:       true,
		},
		{
			name: "unsupported state",
			op:   bson.M{"active": false},
			ok:   false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			actual, ok := deriveOperationState(
				tc.op,
				getValue[bool](tc.op, waitingForLockKey),
				getValue[bool](tc.op, waitingForFlowControlKey),
				getJSONValue(tc.op, waitingForLatchKey) != "",
			)
			require.Equal(t, tc.ok, ok)
			require.Equal(t, tc.expected, actual)
		})
	}
}

func TestScraperShutdownIsBounded(t *testing.T) {
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), createDefaultConfig().(*Config))
	s.disconnectTimeout = 100 * time.Millisecond
	// Both servers stopped answering: ending their sessions blocks until the context ends.
	hung := func(args mock.Arguments) { <-args.Get(0).(context.Context).Done() }
	seed := &fakeClient{}
	seed.On("Disconnect", mock.Anything).Run(hung).Return(context.DeadlineExceeded)
	memberClient := &fakeClient{}
	memberClient.On("Disconnect", mock.Anything).Run(hung).Return(context.DeadlineExceeded)
	s.client = seed
	s.members = []*member{{host: "mongo2:27017", client: memberClient}}

	began := time.Now()
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- s.shutdown(t.Context()) }() // no deadline
	select {
	case err := <-shutdownErr:
		require.ErrorContains(t, err, context.DeadlineExceeded.Error())
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown waits for servers that do not answer")
	}
	require.Less(t, time.Since(began), 2*time.Second)
	seed.AssertExpectations(t)
	memberClient.AssertExpectations(t)
}

func TestScraperLifecycle(t *testing.T) {
	f := NewFactory()
	cfg := f.CreateDefaultConfig().(*Config)

	/*
		NOTE:
		setting direct connection to true because originally, the scraper tests only ONE mongodb instance.
		added in routing logic to detect multiple mongodb instances which takes longer than 2 milliseconds.
		since this test is testing for lifecycle (start and shutting down ONE instance).
	*/
	cfg.DirectConnection = true

	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))
	require.NoError(t, scraper.shutdown(t.Context()))
}

var (
	errAllPartialMetrics = errors.New(
		strings.Join(
			[]string{
				"failed to collect metric mongodb.cache.operations with attribute(s) miss, hit: could not find key for metric",
				"failed to collect metric mongodb.cursor.count: could not find key for metric",
				"failed to collect metric mongodb.cursor.timeout.count: could not find key for metric",
				"failed to collect metric mongodb.global_lock.time: could not find key for metric",
				"failed to collect metric bytesIn: could not find key for metric",
				"failed to collect metric bytesOut: could not find key for metric",
				"failed to collect metric numRequests: could not find key for metric",
				"failed to collect metric mongodb.operation.count with attribute(s) delete: could not find key for metric",
				"failed to collect metric mongodb.operation.count with attribute(s) getmore: could not find key for metric",
				"failed to collect metric mongodb.operation.count with attribute(s) command: could not find key for metric",
				"failed to collect metric mongodb.operation.count with attribute(s) insert: could not find key for metric",
				"failed to collect metric mongodb.operation.count with attribute(s) query: could not find key for metric",
				"failed to collect metric mongodb.operation.count with attribute(s) update: could not find key for metric",
				"failed to collect metric mongodb.session.count: could not find key for metric",
				"failed to collect metric mongodb.operation.time: could not find key for metric",
				"failed to collect metric mongodb.collection.count with attribute(s) fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.data.size with attribute(s) fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.extent.count with attribute(s) fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.index.size with attribute(s) fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.index.count with attribute(s) fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.object.count with attribute(s) fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.storage.size with attribute(s) fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.connection.count with attribute(s) available, fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.connection.count with attribute(s) current, fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.connection.count with attribute(s) active, fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.document.operation.count with attribute(s) inserted, fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.document.operation.count with attribute(s) updated, fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.document.operation.count with attribute(s) deleted, fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.memory.usage with attribute(s) resident, fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.memory.usage with attribute(s) virtual, fakedatabase: could not find key for metric",
				"failed to collect metric mongodb.index.access.count with attribute(s) fakedatabase, orders: could not find key for index access metric",
				"failed to collect metric mongodb.index.access.count with attribute(s) fakedatabase, products: could not find key for index access metric",
				"failed to collect metric mongodb.operation.latency.time with attribute(s) command: could not find key for metric",
				"failed to collect metric mongodb.operation.latency.time with attribute(s) read: could not find key for metric",
				"failed to collect metric mongodb.operation.latency.time with attribute(s) write: could not find key for metric",
				"failed to collect metric mongodb.operation.repl.count with attribute(s) command: could not find key for metric",
				"failed to collect metric mongodb.operation.repl.count with attribute(s) delete: could not find key for metric",
				"failed to collect metric mongodb.operation.repl.count with attribute(s) getmore: could not find key for metric",
				"failed to collect metric mongodb.operation.repl.count with attribute(s) insert: could not find key for metric",
				"failed to collect metric mongodb.operation.repl.count with attribute(s) query: could not find key for metric",
				"failed to collect metric mongodb.operation.repl.count with attribute(s) update: could not find key for metric",
				"failed to collect metric mongodb.health: could not find key for metric",
				"failed to collect metric mongodb.uptime: could not find key for metric",
			}, "; ",
		),
	)
	errAllClientFailedFetch = errors.New(
		strings.Join(
			[]string{
				"failed to fetch top stats metrics: some top stats error",
				"failed to fetch database stats metrics: some database stats error",
				"failed to fetch server status metrics: some server status error",
				"failed to fetch index stats metrics: some index stats error",
				"failed to fetch index stats metrics: some index stats error",
			}, "; ",
		),
	)

	errCollectionNames = errors.New(
		strings.Join(
			[]string{
				"failed to fetch top stats metrics: some top stats error",
				"failed to fetch database stats metrics: some database stats error",
				"failed to fetch server status metrics: some server status error",
				"failed to fetch collection names: some collection names error",
			}, "; ",
		),
	)
)

func TestScraperScrape(t *testing.T) {
	testCases := []struct {
		desc              string
		partialErr        bool
		setupMockClient   func(t *testing.T) *fakeClient
		expectedMetricGen func(t *testing.T) pmetric.Metrics
		expectedErr       error
	}{
		{
			desc:       "Nil client",
			partialErr: false,
			setupMockClient: func(*testing.T) *fakeClient {
				return nil
			},
			expectedMetricGen: func(*testing.T) pmetric.Metrics {
				return pmetric.NewMetrics()
			},
			expectedErr: errors.New("no client was initialized before calling scrape"),
		},
		{
			desc:       "Failed to fetch database names",
			partialErr: true,
			setupMockClient: func(t *testing.T) *fakeClient {
				fc := &fakeClient{}
				mongo40, err := version.NewVersion("4.0")
				require.NoError(t, err)
				adminStatus, err := loadAdminStatusAsMap()
				require.NoError(t, err)
				fc.On("GetVersion", mock.Anything).Return(mongo40, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(adminStatus, nil)
				fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{}, errors.New("some database names error"))
				return fc
			},
			expectedMetricGen: func(*testing.T) pmetric.Metrics {
				return pmetric.NewMetrics()
			},
			expectedErr: errors.New("failed to fetch database names: some database names error"),
		},
		{
			desc:       "Failed to fetch collection names",
			partialErr: true,
			setupMockClient: func(t *testing.T) *fakeClient {
				fc := &fakeClient{}
				mongo40, err := version.NewVersion("4.0")
				require.NoError(t, err)
				adminStatus, err := loadAdminStatusAsMap()
				require.NoError(t, err)
				fakeDatabaseName := "fakedatabase"
				fc.On("GetVersion", mock.Anything).Return(mongo40, nil)
				fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{fakeDatabaseName}, nil)
				fc.On("ServerStatus", mock.Anything, fakeDatabaseName).Return(bson.M{}, errors.New("some server status error"))
				fc.On("ServerStatus", mock.Anything, "admin").Return(adminStatus, nil)
				fc.On("DBStats", mock.Anything, fakeDatabaseName).Return(bson.M{}, errors.New("some database stats error"))
				fc.On("TopStats", mock.Anything).Return(bson.M{}, errors.New("some top stats error"))
				fc.On("ListCollectionNames", mock.Anything, fakeDatabaseName).Return([]string{}, errors.New("some collection names error"))
				return fc
			},
			expectedMetricGen: func(t *testing.T) pmetric.Metrics {
				goldenPath := filepath.Join("testdata", "scraper", "partial_scrape.yaml")
				expectedMetrics, err := golden.ReadMetrics(goldenPath)
				require.NoError(t, err)
				return expectedMetrics
			},
			expectedErr: errCollectionNames,
		},
		{
			desc:       "Failed to scrape client stats",
			partialErr: true,
			setupMockClient: func(t *testing.T) *fakeClient {
				fc := &fakeClient{}
				mongo40, err := version.NewVersion("4.0")
				require.NoError(t, err)
				adminStatus, err := loadAdminStatusAsMap()
				require.NoError(t, err)
				fakeDatabaseName := "fakedatabase"
				fc.On("GetVersion", mock.Anything).Return(mongo40, nil)
				fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{fakeDatabaseName}, nil)
				fc.On("ServerStatus", mock.Anything, fakeDatabaseName).Return(bson.M{}, errors.New("some server status error"))
				fc.On("ServerStatus", mock.Anything, "admin").Return(adminStatus, nil)
				fc.On("DBStats", mock.Anything, fakeDatabaseName).Return(bson.M{}, errors.New("some database stats error"))
				fc.On("TopStats", mock.Anything).Return(bson.M{}, errors.New("some top stats error"))
				fc.On("ListCollectionNames", mock.Anything, fakeDatabaseName).Return([]string{"products", "orders"}, nil)
				fc.On("IndexStats", mock.Anything, fakeDatabaseName, "products").Return([]bson.M{}, errors.New("some index stats error"))
				fc.On("IndexStats", mock.Anything, fakeDatabaseName, "orders").Return([]bson.M{}, errors.New("some index stats error"))
				return fc
			},
			expectedMetricGen: func(t *testing.T) pmetric.Metrics {
				goldenPath := filepath.Join("testdata", "scraper", "partial_scrape.yaml")
				expectedMetrics, err := golden.ReadMetrics(goldenPath)
				require.NoError(t, err)
				return expectedMetrics
			},
			expectedErr: errAllClientFailedFetch,
		},
		{
			desc:       "Failed to scrape with partial errors on metrics",
			partialErr: true,
			setupMockClient: func(t *testing.T) *fakeClient {
				fc := &fakeClient{}
				mongo40, err := version.NewVersion("4.0")
				require.NoError(t, err)
				wiredTigerStorage, err := loadOnlyStorageEngineAsMap()
				require.NoError(t, err)
				fakeDatabaseName := "fakedatabase"
				indexStats, err := loadIndexStatsAsMap("error")
				require.NoError(t, err)
				fc.On("GetVersion", mock.Anything).Return(mongo40, nil)
				fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{fakeDatabaseName}, nil)
				fc.On("ServerStatus", mock.Anything, fakeDatabaseName).Return(bson.M{}, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(wiredTigerStorage, nil)
				fc.On("DBStats", mock.Anything, fakeDatabaseName).Return(bson.M{}, nil)
				fc.On("TopStats", mock.Anything).Return(bson.M{}, nil)
				fc.On("ListCollectionNames", mock.Anything, fakeDatabaseName).Return([]string{"products", "orders"}, nil)
				fc.On("IndexStats", mock.Anything, fakeDatabaseName, "products").Return(indexStats, nil)
				fc.On("IndexStats", mock.Anything, fakeDatabaseName, "orders").Return(indexStats, nil)
				return fc
			},
			expectedMetricGen: func(t *testing.T) pmetric.Metrics {
				goldenPath := filepath.Join("testdata", "scraper", "db_count_only.yaml")
				expectedMetrics, err := golden.ReadMetrics(goldenPath)
				require.NoError(t, err)
				return expectedMetrics
			},
			expectedErr: errAllPartialMetrics,
		},
		{
			desc:       "Successful scrape",
			partialErr: false,
			setupMockClient: func(t *testing.T) *fakeClient {
				fc := &fakeClient{}
				adminStatus, err := loadAdminStatusAsMap()
				require.NoError(t, err)
				ss, err := loadServerStatusAsMap()
				require.NoError(t, err)
				dbStats, err := loadDBStatsAsMap()
				require.NoError(t, err)
				topStats, err := loadTopAsMap()
				require.NoError(t, err)
				productsIndexStats, err := loadIndexStatsAsMap("products")
				require.NoError(t, err)
				ordersIndexStats, err := loadIndexStatsAsMap("orders")
				require.NoError(t, err)
				mongo40, err := version.NewVersion("4.0")
				require.NoError(t, err)
				fakeDatabaseName := "fakedatabase"
				fc.On("GetVersion", mock.Anything).Return(mongo40, nil)
				fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{fakeDatabaseName}, nil)
				fc.On("ServerStatus", mock.Anything, fakeDatabaseName).Return(ss, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(adminStatus, nil)
				fc.On("DBStats", mock.Anything, fakeDatabaseName).Return(dbStats, nil)
				fc.On("TopStats", mock.Anything).Return(topStats, nil)
				fc.On("ListCollectionNames", mock.Anything, fakeDatabaseName).Return([]string{"products", "orders"}, nil)
				fc.On("IndexStats", mock.Anything, fakeDatabaseName, "products").Return(productsIndexStats, nil)
				fc.On("IndexStats", mock.Anything, fakeDatabaseName, "orders").Return(ordersIndexStats, nil)
				return fc
			},
			expectedMetricGen: func(t *testing.T) pmetric.Metrics {
				goldenPath := filepath.Join("testdata", "scraper", "expected.yaml")
				expectedMetrics, err := golden.ReadMetrics(goldenPath)
				require.NoError(t, err)
				return expectedMetrics
			},
			expectedErr: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			scraperCfg := createDefaultConfig().(*Config)
			// Enable any metrics set to `false` by default
			scraperCfg.MetricsBuilderConfig.Metrics.MongodbOperationLatencyTime.Enabled = true
			scraperCfg.MetricsBuilderConfig.Metrics.MongodbOperationReplCount.Enabled = true
			scraperCfg.MetricsBuilderConfig.Metrics.MongodbUptime.Enabled = true
			scraperCfg.MetricsBuilderConfig.Metrics.MongodbHealth.Enabled = true

			scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)

			mc := tc.setupMockClient(t)
			if mc != nil {
				scraper.client = mc
			}

			actualMetrics, err := scraper.scrape(t.Context())
			if tc.expectedErr == nil {
				require.NoError(t, err)
			} else {
				if strings.Contains(err.Error(), ";") {
					// metrics with attributes use a map and errors can be returned in random order so sorting is required.
					// The first error message would not have a leading whitespace and hence split on "; "
					actualErrs := strings.Split(err.Error(), "; ")
					sort.Strings(actualErrs)
					// The first error message would not have a leading whitespace and hence split on "; "
					expectedErrs := strings.Split(tc.expectedErr.Error(), "; ")
					sort.Strings(expectedErrs)
					require.Equal(t, expectedErrs, actualErrs)
				} else {
					require.EqualError(t, err, tc.expectedErr.Error())
				}
			}

			if mc != nil {
				mc.AssertExpectations(t)
			}

			if tc.partialErr {
				require.True(t, scrapererror.IsPartialScrapeError(err))
			} else {
				require.False(t, scrapererror.IsPartialScrapeError(err))
			}
			expectedMetrics := tc.expectedMetricGen(t)

			require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics,
				pmetrictest.IgnoreResourceMetricsOrder(),
				pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
		})
	}
}

func TestTopMetricsAggregation(t *testing.T) {
	mt := drivertest.NewMockDeployment()
	opts := options.Client()
	//nolint:staticcheck // Using deprecated Deployment field for testing purposes
	opts.Deployment = mt
	c, err := mongo.Connect(opts)
	require.NoError(t, err)

	loadedTop, err := loadTop()
	require.NoError(t, err)

	mt.AddResponses(loadedTop)
	client := mongodbClient{
		Client: c,
		logger: zap.NewNop(),
	}
	var doc bson.M
	doc, err = client.TopStats(t.Context())
	require.NoError(t, err)

	collectionPathNames, err := digForCollectionPathNames(doc)
	require.NoError(t, err)
	require.ElementsMatch(t, collectionPathNames,
		[]string{
			"config.transactions",
			"test.admin",
			"test.orders",
			"admin.system.roles",
			"local.system.replset",
			"test.products",
			"admin.system.users",
			"admin.system.version",
			"config.system.sessions",
			"local.oplog.rs",
			"local.startup_log",
		})

	actualOperationTimeValues, err := aggregateOperationTimeValues(doc, collectionPathNames, operationsMap)
	require.NoError(t, err)

	// values are taken from testdata/top.json
	expectedInsertValues := 0 + 0 + 0 + 0 + 0 + 11302 + 0 + 1163 + 0 + 0 + 0
	expectedQueryValues := 0 + 0 + 6072 + 0 + 0 + 0 + 44 + 0 + 0 + 0 + 2791
	expectedUpdateValues := 0 + 0 + 0 + 0 + 0 + 0 + 0 + 0 + 155 + 9962 + 0
	expectedRemoveValues := 0 + 0 + 0 + 0 + 0 + 0 + 0 + 0 + 0 + 3750 + 0
	expectedGetmoreValues := 0 + 0 + 0 + 0 + 0 + 0 + 0 + 0 + 0 + 0 + 0
	expectedCommandValues := 540 + 397 + 4009 + 0 + 0 + 23285 + 0 + 10993 + 0 + 10116 + 0
	require.EqualValues(t, expectedInsertValues, actualOperationTimeValues["insert"])
	require.EqualValues(t, expectedQueryValues, actualOperationTimeValues["queries"])
	require.EqualValues(t, expectedUpdateValues, actualOperationTimeValues["update"])
	require.EqualValues(t, expectedRemoveValues, actualOperationTimeValues["remove"])
	require.EqualValues(t, expectedGetmoreValues, actualOperationTimeValues["getmore"])
	require.EqualValues(t, expectedCommandValues, actualOperationTimeValues["commands"])
}

func TestReceiverMetricsDisabled(t *testing.T) {
	scraperCfg := createDefaultConfig().(*Config)

	// disable all metrics
	v := reflect.ValueOf(&scraperCfg.MetricsBuilderConfig.Metrics).Elem()
	for _, field := range v.Fields() {
		field.FieldByName("Enabled").SetBool(false)
	}

	fc := &fakeClient{}
	adminStatus, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	ss, err := loadServerStatusAsMap()
	require.NoError(t, err)
	dbStats, err := loadDBStatsAsMap()
	require.NoError(t, err)
	topStats, err := loadTopAsMap()
	require.NoError(t, err)
	productsIndexStats, err := loadIndexStatsAsMap("products")
	require.NoError(t, err)
	ordersIndexStats, err := loadIndexStatsAsMap("orders")
	require.NoError(t, err)
	mongo40, err := version.NewVersion("4.0")
	require.NoError(t, err)
	fakeDatabaseName := "fakedatabase"
	fc.On("GetVersion", mock.Anything).Return(mongo40, nil)
	fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{fakeDatabaseName}, nil)
	fc.On("ServerStatus", mock.Anything, fakeDatabaseName).Return(ss, nil)
	fc.On("ServerStatus", mock.Anything, "admin").Return(adminStatus, nil)
	fc.On("DBStats", mock.Anything, fakeDatabaseName).Return(dbStats, nil)
	fc.On("TopStats", mock.Anything).Return(topStats, nil)
	fc.On("ListCollectionNames", mock.Anything, fakeDatabaseName).Return([]string{"products", "orders"}, nil)
	fc.On("IndexStats", mock.Anything, fakeDatabaseName, "products").Return(productsIndexStats, nil)
	fc.On("IndexStats", mock.Anything, fakeDatabaseName, "orders").Return(ordersIndexStats, nil)

	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)
	scraper.client = fc

	scrapedMetrics, err := scraper.scrape(t.Context())
	if err != nil {
		require.NoError(t, err, "error scraping while no metrics are enabled")
	}

	require.Equal(t, 0, scrapedMetrics.MetricCount(), "no data should be scraped when all metrics are disabled")
}

func TestScrapeLogs(t *testing.T) {
	testCases := []struct {
		desc            string
		setupMockClient func(t *testing.T) *fakeClient
		expectedErr     string
		validateLogs    func(t *testing.T, logs plog.Logs)
	}{
		{
			desc: "CurrentOp returns error",
			setupMockClient: func(_ *testing.T) *fakeClient {
				fc := &fakeClient{}
				fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"host": "mongohost:27017"}, nil)
				fc.On("CurrentOp", mock.Anything).Return([]bson.M{}, errors.New("currentOp failed"))
				return fc
			},
			validateLogs: func(t *testing.T, logs plog.Logs) {
				require.Equal(t, 0, logs.LogRecordCount())
			},
		},
		{
			desc: "ServerStatus returns error",
			setupMockClient: func(_ *testing.T) *fakeClient {
				fc := &fakeClient{}
				fc.On("CurrentOp", mock.Anything).Return([]bson.M{
					{
						"ns":      "mydb.mycol",
						"op":      "query",
						"command": bson.D{{Key: "find", Value: "mycol"}},
						"active":  true,
					},
				}, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{}, errors.New("server status failed"))
				return fc
			},
			validateLogs: func(t *testing.T, logs plog.Logs) {
				require.Equal(t, 0, logs.LogRecordCount())
			},
		},
		{
			desc: "Missing host in ServerStatus",
			setupMockClient: func(_ *testing.T) *fakeClient {
				fc := &fakeClient{}
				fc.On("CurrentOp", mock.Anything).Return([]bson.M{
					{
						"ns":      "mydb.mycol",
						"op":      "query",
						"command": bson.D{{Key: "find", Value: "mycol"}},
						"active":  true,
					},
				}, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"version": "4.4"}, nil)
				return fc
			},
			validateLogs: func(t *testing.T, logs plog.Logs) {
				require.Equal(t, 0, logs.LogRecordCount())
			},
		},
		{
			desc: "Successful scrape with operations",
			setupMockClient: func(_ *testing.T) *fakeClient {
				fc := &fakeClient{}
				sessionID := uuid.MustParse("4d63009a-8d0f-11ee-aad7-4c796ed8e320")
				fc.On("CurrentOp", mock.Anything).Return([]bson.M{
					{
						"ns":                "mydb.mycol",
						"op":                "query",
						"command":           bson.D{{Key: "find", Value: "mycol"}, {Key: "filter", Value: bson.D{{Key: "x", Value: 1}}}, {Key: "$truncated", Value: "find(...)"}},
						"active":            true,
						"microsecs_running": int64(5000),
						"client":            "192.168.1.1:12345",
						"appName":           "testApp",
						"opid":              int32(123),
						"planSummary":       "IXSCAN { x: 1 }",
						"queryFramework":    "classic",
						"lsid":              bson.M{"id": bson.Binary{Subtype: 0x04, Data: sessionID[:]}},
						"effectiveUsers":    bson.A{bson.M{"user": "admin"}},
					},
				}, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"host": "mongohost:27017"}, nil)
				return fc
			},
			validateLogs: func(t *testing.T, logs plog.Logs) {
				require.Equal(t, 1, logs.LogRecordCount())
				rl := logs.ResourceLogs().At(0)
				attrs := rl.Resource().Attributes()
				addr, ok := attrs.Get("server.address")
				require.True(t, ok)
				require.Equal(t, "mongohost", addr.Str())
				instanceID, ok := attrs.Get("service.instance.id")
				require.True(t, ok)
				require.NotEmpty(t, instanceID.Str())
				lr := rl.ScopeLogs().At(0).LogRecords().At(0)
				logAttrs := lr.Attributes()
				dbNamespace, ok := logAttrs.Get("db.namespace")
				require.True(t, ok)
				require.Equal(t, "mydb", dbNamespace.Str())
				collectionName, ok := logAttrs.Get("db.collection.name")
				require.True(t, ok)
				require.Equal(t, "mycol", collectionName.Str())
				operationName, ok := logAttrs.Get("db.operation.name")
				require.True(t, ok)
				require.Equal(t, "find", operationName.Str())
				operationType, ok := logAttrs.Get("mongodb.operation.type")
				require.True(t, ok)
				require.Equal(t, "query", operationType.Str())
				queryTruncated, ok := logAttrs.Get("mongodb.query.truncated")
				require.True(t, ok)
				require.True(t, queryTruncated.Bool())
				lsid, ok := logAttrs.Get("mongodb.lsid.id")
				require.True(t, ok)
				require.Equal(t, "4d63009a-8d0f-11ee-aad7-4c796ed8e320", lsid.Str())
				planSummary, ok := logAttrs.Get("mongodb.operation.plan.summary")
				require.True(t, ok)
				require.Equal(t, "IXSCAN { x: 1 }", planSummary.Str())
				queryFramework, ok := logAttrs.Get("mongodb.query.framework")
				require.True(t, ok)
				require.Equal(t, "classic", queryFramework.Str())
				cursorAwaitData, ok := logAttrs.Get("mongodb.cursor.await_data")
				require.True(t, ok)
				require.False(t, cursorAwaitData.Bool())
				cursorReturnedBatches, ok := logAttrs.Get("mongodb.cursor.returned_batches")
				require.True(t, ok)
				require.Zero(t, cursorReturnedBatches.Int())
				cursorReturnedDocuments, ok := logAttrs.Get("mongodb.cursor.returned_documents")
				require.True(t, ok)
				require.Zero(t, cursorReturnedDocuments.Int())
				cursorID, ok := logAttrs.Get("mongodb.cursor.id")
				require.True(t, ok)
				require.Empty(t, cursorID.Str())
				cursorNoTimeout, ok := logAttrs.Get("mongodb.cursor.no_timeout")
				require.True(t, ok)
				require.False(t, cursorNoTimeout.Bool())
				cursorOriginatingCommand, ok := logAttrs.Get("mongodb.cursor.originating_command")
				require.True(t, ok)
				require.Empty(t, cursorOriginatingCommand.Str())
				cursorTailable, ok := logAttrs.Get("mongodb.cursor.tailable")
				require.True(t, ok)
				require.False(t, cursorTailable.Bool())
			},
		},
		{
			desc: "Successful scrape with IPv6 client address",
			setupMockClient: func(_ *testing.T) *fakeClient {
				fc := &fakeClient{}
				fc.On("CurrentOp", mock.Anything).Return([]bson.M{
					{
						"ns":                "mydb.mycol",
						"op":                "query",
						"command":           bson.D{{Key: "find", Value: "mycol"}},
						"active":            true,
						"microsecs_running": int64(5000),
						"client":            "[2001:db8::1]:12345",
					},
				}, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"host": "mongohost:27017"}, nil)
				return fc
			},
			validateLogs: func(t *testing.T, logs plog.Logs) {
				require.Equal(t, 1, logs.LogRecordCount())
				logAttrs := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

				clientAddress, ok := logAttrs.Get("client.address")
				require.True(t, ok)
				require.Equal(t, "2001:db8::1", clientAddress.Str())

				clientPort, ok := logAttrs.Get("client.port")
				require.True(t, ok)
				require.Equal(t, int64(12345), clientPort.Int())
			},
		},
		{
			desc: "Successful scrape with cursor details",
			setupMockClient: func(_ *testing.T) *fakeClient {
				fc := &fakeClient{}
				fc.On("CurrentOp", mock.Anything).Return([]bson.M{
					{
						"ns":                "mydb.mycol",
						"op":                "getmore",
						"command":           bson.D{{Key: "getMore", Value: int64(99)}, {Key: "collection", Value: "mycol"}},
						"active":            true,
						"microsecs_running": int64(5000),
						"client":            "192.168.1.1:12345",
						"appName":           "testApp",
						"cursor": bson.D{
							{Key: "awaitData", Value: true},
							{Key: "cursorId", Value: int64(99)},
							{Key: "nBatchesReturned", Value: int64(2)},
							{Key: "nDocsReturned", Value: int64(10)},
							{Key: "noCursorTimeout", Value: true},
							{Key: "originatingCommand", Value: bson.D{
								{Key: "aggregate", Value: "mycol"},
								{Key: "pipeline", Value: bson.A{
									bson.D{{Key: "$match", Value: bson.D{{Key: "secret", Value: "sensitive-value"}}}},
								}},
								{Key: "comment", Value: "cursor comment"},
							}},
							{Key: "tailable", Value: true},
						},
						"effectiveUsers": bson.A{bson.M{"user": "admin"}},
					},
				}, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"host": "mongohost:27017"}, nil)
				return fc
			},
			validateLogs: func(t *testing.T, logs plog.Logs) {
				require.Equal(t, 1, logs.LogRecordCount())
				logAttrs := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes()

				awaitData, ok := logAttrs.Get("mongodb.cursor.await_data")
				require.True(t, ok)
				require.True(t, awaitData.Bool())

				returnedBatches, ok := logAttrs.Get("mongodb.cursor.returned_batches")
				require.True(t, ok)
				require.Equal(t, int64(2), returnedBatches.Int())

				returnedDocuments, ok := logAttrs.Get("mongodb.cursor.returned_documents")
				require.True(t, ok)
				require.Equal(t, int64(10), returnedDocuments.Int())

				cursorID, ok := logAttrs.Get("mongodb.cursor.id")
				require.True(t, ok)
				require.Equal(t, "99", cursorID.Str())

				statement, ok := logAttrs.Get("db.query.text")
				require.True(t, ok)
				require.Contains(t, statement.Str(), `"getMore":"?"`)
				require.NotContains(t, statement.Str(), "$numberLong")

				noTimeout, ok := logAttrs.Get("mongodb.cursor.no_timeout")
				require.True(t, ok)
				require.True(t, noTimeout.Bool())

				originatingCommand, ok := logAttrs.Get("mongodb.cursor.originating_command")
				require.True(t, ok)
				require.Contains(t, originatingCommand.Str(), "aggregate")
				// "mycol" is the value of the "aggregate" key, which is in KeepValues — preserved intentionally.
				require.Contains(t, originatingCommand.Str(), "mycol")
				require.NotContains(t, originatingCommand.Str(), "sensitive-value")
				require.NotContains(t, originatingCommand.Str(), "cursor comment")

				tailable, ok := logAttrs.Get("mongodb.cursor.tailable")
				require.True(t, ok)
				require.True(t, tailable.Bool())
			},
		},
		{
			// The $currentOp pipeline now drops internal databases and
			// handshake commands server-side, so the fake client only sees
			// records that survived that filter. The remaining residual guard
			// in scraper.go is for an empty `command` document, exercised here.
			desc: "Successful scrape skips operation with empty command",
			setupMockClient: func(_ *testing.T) *fakeClient {
				fc := &fakeClient{}
				fc.On("CurrentOp", mock.Anything).Return([]bson.M{
					{"ns": "mydb.mycol", "op": "query", "command": bson.D{}, "active": true},
				}, nil)
				fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"host": "mongohost:27017"}, nil)
				return fc
			},
			validateLogs: func(t *testing.T, logs plog.Logs) {
				require.Equal(t, 0, logs.LogRecordCount())
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			scraperCfg := createDefaultConfig().(*Config)
			scraperCfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
			scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)
			scraper.client = tc.setupMockClient(t)

			logs, err := scraper.scrapeLogs(t.Context())
			if tc.expectedErr != "" {
				require.ErrorContains(t, err, tc.expectedErr)
			} else {
				require.NoError(t, err)
			}
			tc.validateLogs(t, logs)
		})
	}
}

// TestSecondaryDiscoverySkipReason covers when replica set secondary discovery is skipped. The
// mongodb+srv case matters because the driver enables TLS implicitly for the configured host from
// the URI, while secondary connections are built from a host list and would not inherit it.
func TestSecondaryDiscoverySkipReason(t *testing.T) {
	tests := []struct {
		name       string
		configure  func(*Config)
		wantSkip   bool
		wantReason string
	}{
		{
			name:      "default replica set config discovers secondaries",
			configure: func(*Config) {},
			wantSkip:  false,
		},
		{
			name:       "direct connection pins the client to one member",
			configure:  func(c *Config) { c.DirectConnection = true },
			wantSkip:   true,
			wantReason: "direct_connection is enabled",
		},
		{
			name:      "mongodb+srv discovers secondaries, which get the same TLS",
			configure: func(c *Config) { c.Scheme = "mongodb+srv" },
			wantSkip:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			tt.configure(cfg)

			reason := cfg.secondaryDiscoverySkipReason()
			if !tt.wantSkip {
				require.Empty(t, reason)
				return
			}
			require.Equal(t, tt.wantReason, reason)
		})
	}
}

func querySampleClient(host, collection string, opErr error) *fakeClient {
	fc := &fakeClient{}
	fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"host": host}, nil)
	if opErr != nil {
		fc.On("CurrentOp", mock.Anything).Return([]bson.M(nil), opErr)
		return fc
	}
	fc.On("CurrentOp", mock.Anything).Return([]bson.M{
		{"ns": "mydb." + collection, "op": "query", "command": bson.D{{Key: "find", Value: collection}}, "active": true, "microsecs_running": int64(1000)},
	}, nil)
	return fc
}

func TestScrapeLogsWithMembers(t *testing.T) {
	testCases := []struct {
		desc              string
		members           []*fakeClient
		expectedHosts     []string
		expectMainScraped bool
	}{
		{
			desc: "every member reports, the main client is not used",
			members: []*fakeClient{
				querySampleClient("a:27017", "orders", nil),
				querySampleClient("b:27017", "products", nil),
				querySampleClient("c:27017", "users", nil),
			},
			expectedHosts: []string{"a", "b", "c"},
		},
		{
			desc: "a failing member does not block the others",
			members: []*fakeClient{
				querySampleClient("a:27017", "orders", nil),
				querySampleClient("b:27017", "products", errors.New("member unreachable")),
				querySampleClient("c:27017", "users", nil),
			},
			expectedHosts: []string{"a", "c"},
		},
		{
			desc:              "no members discovered, the main client reports",
			expectedHosts:     []string{"main"},
			expectMainScraped: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
			scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			main := querySampleClient("main:27017", "main", nil)
			scraper.client = main
			for i, fc := range tc.members {
				scraper.members = append(scraper.members, &member{host: fmt.Sprintf("m%d:27017", i), client: fc})
			}

			logs, err := scraper.scrapeLogs(t.Context())
			require.NoError(t, err)

			var hosts []string
			for i := 0; i < logs.ResourceLogs().Len(); i++ {
				addr, ok := logs.ResourceLogs().At(i).Resource().Attributes().Get("server.address")
				require.True(t, ok)
				hosts = append(hosts, addr.Str())
			}
			require.Equal(t, tc.expectedHosts, hosts)
			require.Equal(t, len(tc.expectedHosts), logs.LogRecordCount())
			if !tc.expectMainScraped {
				main.AssertNotCalled(t, "CurrentOp", mock.Anything)
				main.AssertNotCalled(t, "ServerStatus", mock.Anything, mock.Anything)
			}
		})
	}
}

// TestScrapeLogsUnaffectedByElection covers an election between discovery and collection: the main
// client, which follows the primary, now reaches b. Member clients stay on their own nodes, so every
// node is still reported exactly once.
func TestScrapeLogsUnaffectedByElection(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	scraper.client = querySampleClient("b:27017", "orders", nil)
	for _, h := range []string{"a", "b", "c"} {
		scraper.members = append(scraper.members, &member{host: h + ":27017", client: querySampleClient(h+":27017", "orders", nil)})
	}

	for range 2 {
		logs, err := scraper.scrapeLogs(t.Context())
		require.NoError(t, err)
		seen := map[string]int{}
		for i := 0; i < logs.ResourceLogs().Len(); i++ {
			addr, _ := logs.ResourceLogs().At(i).Resource().Attributes().Get("server.address")
			seen[addr.Str()]++
		}
		require.Equal(t, map[string]int{"a": 1, "b": 1, "c": 1}, seen)
	}
}

// memberQuerySampleClient returns a client for member me of replica set rs0 that reports host as its
// own location, with one operation in progress.
func memberQuerySampleClient(me, host string) *fakeClient {
	fc := &fakeClient{}
	fc.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"host": host, "repl": bson.M{"setName": "rs0", "me": me}}, nil)
	fc.On("CurrentOp", mock.Anything).Return([]bson.M{
		{"ns": "mydb.orders", "op": "query", "command": bson.D{{Key: "find", Value: "orders"}}, "active": true, "microsecs_running": int64(1000)},
	}, nil)
	return fc
}

// TestQuerySamplesRecordNothingFromAnotherMember covers a member whose client reaches another member
// after start, for example once its name or address is given to that member: that server's current
// operations are not read, so they are not reported twice, and the member's failure is logged.
func TestQuerySamplesRecordNothingFromAnotherMember(t *testing.T) {
	core, observed := observer.New(zap.WarnLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	s := newMongodbScraper(settings, cfg)
	s.client = &fakeClient{}
	moved := memberQuerySampleClient("c:27017", "c:27017")
	s.members = []*member{
		{host: "a:27017", set: "rs0", client: memberQuerySampleClient("a:27017", "a:27017")},
		{host: "b:27017", set: "rs0", client: moved},
	}

	logs, err := s.scrapeLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]int{"a": 1}, logRecordsByServerAddress(t, logs))
	moved.AssertNotCalled(t, "CurrentOp", mock.Anything)

	warnings := observed.FilterMessage("failed to collect from replica set member, its data is missing until it recovers").All()
	require.Len(t, warnings, 1)
	require.Equal(t, "b:27017", warnings[0].ContextMap()["host"])
	require.Contains(t, warnings[0].ContextMap()["error"], `now reaches member "c:27017" of replica set "rs0"`)
}

// TestQuerySamplesNameMembersThatReportTheSameHost covers members started with the same host name, as
// containers can be, so that they report the same location for themselves. With cluster_discovery,
// each member's query samples are reported under its name in the replica set, apart from the others';
// without it, under the location the member reports, as before.
func TestQuerySamplesNameMembersThatReportTheSameHost(t *testing.T) {
	for _, tc := range []struct {
		desc             string
		clusterDiscovery bool
		want             map[string]int
		wantIDs          int
	}{
		{desc: "with cluster_discovery", clusterDiscovery: true, want: map[string]int{"mongo1": 1, "mongo2": 1}, wantIDs: 2},
		{desc: "without cluster_discovery", want: map[string]int{"mongo": 2}, wantIDs: 1},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
			cfg.ClusterDiscovery.Enabled = tc.clusterDiscovery
			s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			s.client = &fakeClient{}
			for _, name := range []string{"mongo1:27017", "mongo2:27017"} {
				s.members = append(s.members, &member{host: name, set: "rs0", client: memberQuerySampleClient(name, "mongo:27017")})
			}

			logs, err := s.scrapeLogs(t.Context())
			require.NoError(t, err)
			require.Equal(t, tc.want, logRecordsByServerAddress(t, logs))
			require.Len(t, serviceInstanceIDs(t, logs), tc.wantIDs)
		})
	}
}

// TestQuerySamplesFromTheOnlyConfiguredServerUseItsEndpoint covers query samples read over the main
// client from a server that is not in a replica set, such as a mongos router. With cluster_discovery
// and a single configured network endpoint, the client can reach no other server, so its samples are
// reported under that endpoint, as its metrics are. Otherwise they keep the location the server
// reports.
func TestQuerySamplesFromTheOnlyConfiguredServerUseItsEndpoint(t *testing.T) {
	router := bson.M{"host": "shared-host:27017"}
	for _, tc := range []struct {
		desc             string
		clusterDiscovery bool
		scheme           string
		hosts            []string
		status           bson.M
		want             string
	}{
		{desc: "one configured router", clusterDiscovery: true, hosts: []string{"mongos1.example.com:27017"}, status: router, want: "mongos1.example.com"},
		{desc: "several configured routers", clusterDiscovery: true, hosts: []string{"mongos1.example.com:27017", "mongos2.example.com:27017"}, status: router, want: "shared-host"},
		{desc: "a mongodb+srv name", clusterDiscovery: true, scheme: "mongodb+srv", hosts: []string{"cluster0.example.mongodb.net"}, status: router, want: "shared-host"},
		{desc: "a Unix domain socket", clusterDiscovery: true, hosts: []string{"%2Ftmp%2Fmongodb-27017.sock"}, status: router, want: "shared-host"},
		{desc: "a replica set member", clusterDiscovery: true, hosts: []string{"mongo1.example.com:27017"}, status: bson.M{"host": "shared-host:27017", "repl": bson.M{"setName": "rs0", "me": "mongo1.example.com:27017"}}, want: "shared-host"},
		{desc: "without cluster_discovery", hosts: []string{"mongos1.example.com:27017"}, status: router, want: "shared-host"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
			cfg.ClusterDiscovery.Enabled = tc.clusterDiscovery
			cfg.Scheme = tc.scheme
			cfg.Hosts = nil
			for _, h := range tc.hosts {
				cfg.Hosts = append(cfg.Hosts, confignet.TCPAddrConfig{Endpoint: h})
			}
			fc := &fakeClient{}
			fc.On("ServerStatus", mock.Anything, "admin").Return(tc.status, nil)
			fc.On("CurrentOp", mock.Anything).Return([]bson.M{
				{"ns": "mydb.orders", "op": "query", "command": bson.D{{Key: "find", Value: "orders"}}, "active": true, "microsecs_running": int64(1000)},
			}, nil)
			s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			s.client = fc

			logs, err := s.scrapeLogs(t.Context())
			require.NoError(t, err)
			require.Equal(t, map[string]int{tc.want: 1}, logRecordsByServerAddress(t, logs))
		})
	}
}

func TestFindMemberHosts(t *testing.T) {
	testCases := []struct {
		desc          string
		result        bson.M
		resultErr     error
		expectedHosts []string
		expectedErr   error
		expectedMsg   string
	}{
		{
			desc: "horizon names, self included once",
			result: bson.M{
				"setName": "rs0", "me": "pl-0.example.net:1024",
				"hosts": bson.A{"pl-0.example.net:1024", "pl-0.example.net:1025", "pl-0.example.net:1026"},
			},
			expectedHosts: []string{"pl-0.example.net:1024", "pl-0.example.net:1025", "pl-0.example.net:1026"},
		},
		{
			desc: "passives included, arbiters ignored",
			result: bson.M{
				"setName": "rs0", "me": "mongo-0:27017",
				"hosts":    bson.A{"mongo-0:27017", "mongo-1:27017"},
				"passives": bson.A{"mongo-3:27017"},
				"arbiters": bson.A{"mongo-2:27017"},
			},
			expectedHosts: []string{"mongo-0:27017", "mongo-1:27017", "mongo-3:27017"},
		},
		{
			desc:          "standalone has no members",
			result:        bson.M{"isWritablePrimary": true},
			expectedHosts: nil,
		},
		{
			desc:          "mongos has no members",
			result:        bson.M{"isWritablePrimary": true, "msg": "isdbgrid"},
			expectedHosts: nil,
		},
		{
			// The shape MongoDB returns for a node removed from the set or not yet initiated.
			desc:        "set name without a usable configuration",
			result:      bson.M{"setName": "rs0", "isreplicaset": true, "info": "Does not have a valid replica set config"},
			expectedErr: errNoReplicaSetConfig,
		},
		{
			desc:        "set name with an empty host list",
			result:      bson.M{"setName": "rs0", "me": "mongo-0:27017", "hosts": bson.A{}},
			expectedErr: errNoReplicaSetConfig,
		},
		{
			desc:        "command failed",
			resultErr:   errors.New("not authorized"),
			expectedMsg: "failed to run hello",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			fc := &fakeClient{}
			fc.On("RunCommand", mock.Anything, "admin", bson.M{"hello": 1}).Return(tc.result, tc.resultErr)

			scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), createDefaultConfig().(*Config))
			scraper.client = fc

			hosts, err := scraper.findMemberHosts(t.Context())
			switch {
			case tc.expectedErr != nil:
				require.ErrorIs(t, err, tc.expectedErr)
				require.Nil(t, hosts)
			case tc.expectedMsg != "":
				require.ErrorContains(t, err, tc.expectedMsg)
				require.Nil(t, hosts)
			default:
				require.NoError(t, err)
				require.Equal(t, tc.expectedHosts, hosts)
			}
		})
	}
}

// TestFindMemberHostsWithoutHello covers MongoDB 4.4.0 and 4.4.1, which have no hello command:
// members are found with isMaster instead.
func TestFindMemberHostsWithoutHello(t *testing.T) {
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, "admin", bson.M{"hello": 1}).
		Return(nil, mongo.CommandError{Code: 59, Name: "CommandNotFound", Message: "no such command: 'hello'"})
	fc.On("RunCommand", mock.Anything, "admin", bson.M{"isMaster": 1}).
		Return(bson.M{"setName": "rs0", "me": "a:1", "hosts": bson.A{"a:1", "b:1"}}, nil).Once()
	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), createDefaultConfig().(*Config))
	scraper.client = fc

	hosts, err := scraper.findMemberHosts(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"a:1", "b:1"}, hosts)

	fc.On("RunCommand", mock.Anything, "admin", bson.M{"isMaster": 1}).Return(nil, errors.New("connection reset"))
	_, err = scraper.findMemberHosts(t.Context())
	require.ErrorContains(t, err, "failed to run isMaster, as the server has no hello: connection reset")
}

func TestStartDiscoversMembers(t *testing.T) {
	validHello := bson.M{"setName": "rs0", "me": "a:1", "hosts": bson.A{"a:1", "b:1", "c:1"}}
	testCases := []struct {
		desc            string
		discoverMembers bool
		hello           bson.M
		expectedHosts   []string
		expectHello     bool
	}{
		{
			desc:            "query sample scraper connects to every member",
			discoverMembers: true,
			hello:           validHello,
			expectedHosts:   []string{"a:1", "b:1", "c:1"},
			expectHello:     true,
		},
		{
			desc:            "no usable configuration keeps only the configured host",
			discoverMembers: true,
			hello:           bson.M{"setName": "rs0", "isreplicaset": true},
			expectedHosts:   []string{},
			expectHello:     true,
		},
		{
			desc:          "metrics scrapers do not discover",
			hello:         validHello,
			expectedHosts: []string{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			main := &fakeClient{}
			main.On("RunCommand", mock.Anything, "admin", bson.M{"hello": 1}).Return(tc.hello, nil)
			orig := newClient
			t.Cleanup(func() { newClient = orig })
			newClient = func(_ context.Context, _ *Config, _ *zap.Logger, secondary bool) (client, error) {
				if !secondary {
					return main, nil
				}
				return &fakeClient{}, nil
			}

			scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), createDefaultConfig().(*Config))
			scraper.discoverMembers = tc.discoverMembers
			require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))
			require.Equal(t, tc.expectedHosts, memberHosts(scraper))
			for _, m := range scraper.members {
				require.Equal(t, "rs0", m.set, "every collection from a member checks the replica set it was found in")
			}
			if !tc.expectHello {
				main.AssertNotCalled(t, "RunCommand", mock.Anything, mock.Anything, mock.Anything)
			}
		})
	}
}

func TestStartDiscoveryBoundedByTimeout(t *testing.T) {
	for _, tc := range []struct {
		desc         string
		timeout      time.Duration
		wantDeadline bool
	}{
		{desc: "timeout bounds hello", timeout: 3 * time.Second, wantDeadline: true},
		{desc: "no timeout leaves the start context unchanged", timeout: 0, wantDeadline: false},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			var gotDeadline bool
			var remaining time.Duration
			main := &fakeClient{}
			main.On("RunCommand", mock.Anything, "admin", bson.M{"hello": 1}).
				Run(func(args mock.Arguments) {
					var deadline time.Time
					deadline, gotDeadline = args.Get(0).(context.Context).Deadline()
					remaining = time.Until(deadline)
				}).
				Return(bson.M{}, context.DeadlineExceeded)
			orig := newClient
			t.Cleanup(func() { newClient = orig })
			newClient = func(context.Context, *Config, *zap.Logger, bool) (client, error) { return main, nil }

			cfg := createDefaultConfig().(*Config)
			cfg.Timeout = tc.timeout
			scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			scraper.discoverMembers = true
			require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))
			require.Empty(t, scraper.members)

			require.Equal(t, tc.wantDeadline, gotDeadline)
			if tc.wantDeadline {
				require.LessOrEqual(t, remaining, tc.timeout)
			}
		})
	}
}

func TestScrapeLogsReportsPrimaryCurrentOpFailure(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	scraper := newMongodbScraper(settings, cfg)

	primary := &fakeClient{}
	primary.On("ServerStatus", mock.Anything, "admin").Return(bson.M{"host": "primary:27017"}, nil)
	primary.On("CurrentOp", mock.Anything).Return([]bson.M(nil), errors.New("not authorized on admin to execute command"))
	scraper.client = primary

	_, err := scraper.scrapeLogs(t.Context())
	require.NoError(t, err)

	failures := logs.FilterMessage("Failed to get current operations").All()
	require.Len(t, failures, 1)
	require.Equal(t, zap.ErrorLevel, failures[0].Level)
}

func memberHosts(s *mongodbScraper) []string {
	hosts := make([]string, 0, len(s.members))
	for _, m := range s.members {
		hosts = append(hosts, m.host)
	}
	return hosts
}

func TestSecondaryClientOptionsInheritSRVTLS(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Scheme = "mongodb+srv"
	cfg.ClientConfig.Insecure = true
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "member.example.net:27017"}}

	opts := mustClientOptions(t, cfg, true)
	require.NotNil(t, opts.TLSConfig, "secondary of a mongodb+srv deployment must use TLS")

	cfg.Scheme = "mongodb"
	require.Nil(t, mustClientOptions(t, cfg, true).TLSConfig, "plain mongodb with tls.insecure stays plaintext")
}

func TestSecondaryClientOptionsServerSelectionTimeout(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Hosts = []confignet.TCPAddrConfig{{Endpoint: "member.example.net:27017"}}

	cfg.Timeout = 45 * time.Second
	opts := mustClientOptions(t, cfg, true)
	require.NotNil(t, opts.ServerSelectionTimeout)
	require.Equal(t, 45*time.Second, *opts.ServerSelectionTimeout, "server selection follows timeout")

	cfg.Timeout = 0
	require.Nil(t, mustClientOptions(t, cfg, true).ServerSelectionTimeout, "without timeout the driver default applies")
}

func TestShouldIncludeOperation(t *testing.T) {
	// Internal databases, handshake commands, and missing/empty namespace
	// records are pruned server-side by the $currentOp pipeline (see
	// client.go). The Go-side guard only catches the residual case of an
	// empty `command` document, which the pipeline cannot reliably express.
	scraper := &mongodbScraper{logger: zap.NewNop()}

	testCases := []struct {
		name     string
		op       bson.M
		expected bool
	}{
		{
			name:     "no command",
			op:       bson.M{"ns": "mydb.mycol"},
			expected: false,
		},
		{
			name:     "empty command",
			op:       bson.M{"ns": "mydb.mycol", "command": bson.D{}},
			expected: false,
		},
		{
			name:     "valid find command",
			op:       bson.M{"ns": "mydb.mycol", "command": bson.D{{Key: "find", Value: "mycol"}}},
			expected: true,
		},
		{
			name:     "valid insert command",
			op:       bson.M{"ns": "mydb.mycol", "command": bson.D{{Key: "insert", Value: "mycol"}}},
			expected: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, scraper.shouldIncludeOperation(tc.op))
		})
	}
}

func TestGetDBFromNamespace(t *testing.T) {
	tests := []struct {
		namespace string
		expected  string
	}{
		{"mydb.mycol", "mydb"},
		{"admin.system.version", "admin"},
		{"nodot", ""},
		{"", ""},
		{"db.col.subcol", "db"},
	}
	for _, tt := range tests {
		t.Run(tt.namespace, func(t *testing.T) {
			require.Equal(t, tt.expected, getDBFromNamespace(tt.namespace))
		})
	}
}

func TestGetCollectionFromNamespace(t *testing.T) {
	tests := []struct {
		namespace string
		expected  string
	}{
		{"mydb.mycol", "mycol"},
		{"admin.system.version", "system.version"},
		{"nodot", ""},
		{"", ""},
		{"db.col.subcol", "col.subcol"},
	}
	for _, tt := range tests {
		t.Run(tt.namespace, func(t *testing.T) {
			require.Equal(t, tt.expected, getCollectionFromNamespace(tt.namespace))
		})
	}
}

func TestExtractEffectiveUserName(t *testing.T) {
	testCases := []struct {
		name     string
		op       bson.M
		expected string
	}{
		{
			name:     "no effectiveUsers key",
			op:       bson.M{},
			expected: "",
		},
		{
			name:     "empty effectiveUsers",
			op:       bson.M{"effectiveUsers": bson.A{}},
			expected: "",
		},
		{
			name:     "effectiveUsers with bson.M",
			op:       bson.M{"effectiveUsers": bson.A{bson.M{"user": "admin", "db": "test"}}},
			expected: "admin",
		},
		{
			name:     "effectiveUsers with bson.D",
			op:       bson.M{"effectiveUsers": bson.A{bson.D{{Key: "user", Value: "dbowner"}, {Key: "db", Value: "mydb"}}}},
			expected: "dbowner",
		},
		{
			name:     "effectiveUsers with map[string]any",
			op:       bson.M{"effectiveUsers": bson.A{map[string]any{"user": "mapuser"}}},
			expected: "mapuser",
		},
		{
			name:     "effectiveUsers with bson.M missing user key",
			op:       bson.M{"effectiveUsers": bson.A{bson.M{"db": "test"}}},
			expected: "",
		},
		{
			name:     "effectiveUsers with bson.D missing user key",
			op:       bson.M{"effectiveUsers": bson.A{bson.D{{Key: "db", Value: "mydb"}}}},
			expected: "",
		},
		{
			name:     "effectiveUsers with unsupported type",
			op:       bson.M{"effectiveUsers": bson.A{"stringvalue"}},
			expected: "",
		},
		{
			name:     "effectiveUsers wrong type",
			op:       bson.M{"effectiveUsers": "notanarray"},
			expected: "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, extractEffectiveUserName(tc.op))
		})
	}
}

func TestExtractOperationID(t *testing.T) {
	testCases := []struct {
		name     string
		op       bson.M
		expected string
	}{
		{
			name:     "integer opid",
			op:       bson.M{"opid": int32(12345)},
			expected: "12345",
		},
		{
			name:     "string opid",
			op:       bson.M{"opid": "shard1:12345"},
			expected: "shard1:12345",
		},
		{
			name:     "missing opid",
			op:       bson.M{},
			expected: "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, extractOperationID(tc.op))
		})
	}
}

func TestProcessCurrentOp(t *testing.T) {
	scraperCfg := createDefaultConfig().(*Config)
	scraperCfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)

	operations := []bson.M{
		{
			"ns":                "mydb.orders",
			"op":                "query",
			"command":           bson.D{{Key: "find", Value: "orders"}, {Key: "filter", Value: bson.D{{Key: "status", Value: "active"}}}},
			"active":            true,
			"microsecs_running": int64(2500000),
			"client":            "10.0.0.1:54321",
			"appName":           "orderService",
			"opid":              int32(999),
			"effectiveUsers":    bson.A{bson.M{"user": "appuser"}},
		},
		{
			"ns":                "mydb.products",
			"op":                "update",
			"command":           bson.D{{Key: "update", Value: "products"}},
			"active":            true,
			"waitingForLock":    true,
			"microsecs_running": int64(100000),
			"client":            "10.0.0.2:54322",
		},
		// Should be skipped by the residual Go-side guard: empty command
		// document. Internal-database and handshake-command filtering is
		// handled server-side by the $currentOp pipeline.
		{
			"ns":      "mydb.audit",
			"op":      "query",
			"command": bson.D{},
			"active":  true,
		},
		// Should be skipped by deriveOperationState: not waiting and not active.
		{
			"ns":      "mydb.orders",
			"op":      "query",
			"command": bson.D{{Key: "find", Value: "orders"}},
			"active":  false,
		},
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	scraper.processCurrentOp(operations, now)

	logs := scraper.lb.Emit()
	require.Equal(t, 2, logs.LogRecordCount(), "only 2 of 4 operations should produce log records")
}

func TestProcessCurrentOpExtractsTraceContextFromComment(t *testing.T) {
	scraperCfg := createDefaultConfig().(*Config)
	scraperCfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)

	operations := []bson.M{
		{
			"ns":     "mydb.orders",
			"op":     "query",
			"active": true,
			"command": bson.D{
				{Key: "find", Value: "orders"},
				{Key: "comment", Value: bson.D{
					{Key: "traceparent", Value: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
					{Key: "tracestate", Value: "congo=t61rcWkgMzE"},
					{Key: "originalComment", Value: "monthly rollup"},
				}},
			},
		},
		{
			"ns":      "mydb.products",
			"op":      "query",
			"active":  true,
			"command": bson.D{{Key: "find", Value: "products"}},
		},
		{
			"ns":     "mydb.invoices",
			"op":     "query",
			"active": true,
			"command": bson.D{
				{Key: "find", Value: "invoices"},
				{Key: "comment", Value: bson.D{
					{Key: "traceparent", Value: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
					{Key: "tracestate", Value: "congo=t61rcWkgMzE"},
					{Key: "originalComment", Value: nil},
				}},
			},
		},
	}

	scraper.processCurrentOp(operations, pcommon.NewTimestampFromTime(time.Now()))
	records := scraper.lb.Emit().ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	require.Equal(t, 3, records.Len())
	require.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", records.At(0).TraceID().String())
	require.Equal(t, "00f067aa0ba902b7", records.At(0).SpanID().String())
	requireSliceAttribute(t, records.At(0).Attributes(), "mongodb.operation.comment", []any{"monthly rollup"})
	require.True(t, records.At(1).TraceID().IsEmpty())
	require.True(t, records.At(1).SpanID().IsEmpty())
	requireSliceAttribute(t, records.At(2).Attributes(), "mongodb.operation.comment", []any{})
	require.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", records.At(2).TraceID().String())
}

func TestProcessCurrentOpCommandComment(t *testing.T) {
	scraperCfg := createDefaultConfig().(*Config)
	scraperCfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)

	operations := []bson.M{
		{
			"ns":      "mydb.orders",
			"op":      "query",
			"command": bson.D{{Key: "find", Value: "orders"}, {Key: "comment", Value: "checkout-flow"}},
			"active":  true,
		},
		{
			"ns":      "mydb.products",
			"op":      "query",
			"command": bson.D{{Key: "find", Value: "products"}, {Key: "comment", Value: bson.A{"batch", "dashboard"}}},
			"active":  true,
		},
		{
			"ns": "mydb.users",
			"op": "query",
			"command": bson.D{
				{Key: "find", Value: "users"},
				{Key: "comment", Value: bson.D{{Key: "trace", Value: "abc"}, {Key: "retry", Value: true}}},
			},
			"active": true,
		},
		{
			"ns": "mydb.audit",
			"op": "query",
			"command": bson.D{
				{Key: "find", Value: "audit"},
				{Key: "comment", Value: "first"},
				{Key: "comment", Value: bson.A{"second", bson.D{{Key: "third", Value: int32(3)}}}},
			},
			"active": true,
		},
	}

	scraper.processCurrentOp(operations, pcommon.NewTimestampFromTime(time.Now()))

	logs := scraper.lb.Emit()
	require.Equal(t, 4, logs.LogRecordCount())
	records := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()

	firstAttrs := records.At(0).Attributes()
	requireSliceAttribute(t, firstAttrs, "mongodb.operation.comment", []any{"checkout-flow"})
	statement, ok := firstAttrs.Get("db.query.text")
	require.True(t, ok)
	require.NotContains(t, statement.Str(), "checkout-flow")

	requireSliceAttribute(t, records.At(1).Attributes(), "mongodb.operation.comment", []any{"batch", "dashboard"})
	requireSliceAttribute(t, records.At(2).Attributes(), "mongodb.operation.comment", []any{`{"trace": "abc","retry": true}`})
	requireSliceAttribute(t, records.At(3).Attributes(), "mongodb.operation.comment", []any{"first", "second", `{"third": {"$numberInt":"3"}}`})
}

func TestExtractCommandMetadata(t *testing.T) {
	tests := []struct {
		name              string
		command           bson.D
		expectedTruncated bool
		expectedComments  []any
	}{
		{
			name:             "missing comment",
			command:          bson.D{{Key: "find", Value: "orders"}},
			expectedComments: []any{},
		},
		{
			name:             "string comment",
			command:          bson.D{{Key: "find", Value: "orders"}, {Key: "comment", Value: "checkout-flow"}},
			expectedComments: []any{"checkout-flow"},
		},
		{
			name:             "array comment",
			command:          bson.D{{Key: "find", Value: "orders"}, {Key: "comment", Value: bson.A{"checkout", "retry"}}},
			expectedComments: []any{"checkout", "retry"},
		},
		{
			name: "document comment",
			command: bson.D{
				{Key: "find", Value: "orders"},
				{Key: "comment", Value: bson.D{{Key: "trace", Value: "abc"}, {Key: "retry", Value: true}}},
			},
			expectedComments: []any{`{"trace": "abc","retry": true}`},
		},
		{
			name: "propagation comment preserves original comment",
			command: bson.D{
				{Key: "find", Value: "orders"},
				{Key: "comment", Value: bson.D{
					{Key: "traceparent", Value: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
					{Key: "tracestate", Value: "congo=t61rcWkgMzE"},
					{Key: "originalComment", Value: bson.D{{Key: "job", Value: "monthly rollup"}}},
				}},
			},
			expectedComments: []any{`{"job": "monthly rollup"}`},
		},
		{
			name: "propagation comment without original comment",
			command: bson.D{
				{Key: "find", Value: "orders"},
				{Key: "comment", Value: bson.D{{Key: "traceparent", Value: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}}},
			},
			expectedComments: []any{},
		},
		{
			name: "propagation comment with null original comment",
			command: bson.D{
				{Key: "find", Value: "orders"},
				{Key: "comment", Value: bson.D{
					{Key: "traceparent", Value: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
					{Key: "originalComment", Value: nil},
				}},
			},
			expectedComments: []any{},
		},
		{
			name: "duplicate comment fields",
			command: bson.D{
				{Key: "find", Value: "orders"},
				{Key: "comment", Value: "first"},
				{Key: "comment", Value: bson.A{"second", bson.D{{Key: "third", Value: int32(3)}}}},
			},
			expectedComments: []any{"first", "second", `{"third": {"$numberInt":"3"}}`},
		},
		{
			name:             "nil comment",
			command:          bson.D{{Key: "find", Value: "orders"}, {Key: "comment", Value: nil}},
			expectedComments: []any{"null"},
		},
		{
			name: "truncated command with comment",
			command: bson.D{
				{Key: "find", Value: "orders"},
				{Key: "$truncated", Value: true},
				{Key: "comment", Value: "checkout-flow"},
			},
			expectedTruncated: true,
			expectedComments:  []any{"checkout-flow"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			truncated, comments, _ := extractCommandMetadata(tt.command, "")
			require.Equal(t, tt.expectedTruncated, truncated)
			require.Equal(t, tt.expectedComments, comments)
		})
	}
}

func TestProcessCurrentOpContentionAttributes(t *testing.T) {
	scraperCfg := createDefaultConfig().(*Config)
	scraperCfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)
	latchTime := time.Date(2020, 3, 19, 23, 25, 58, 412_000_000, time.UTC)

	operations := []bson.M{
		{
			"ns":                   "mydb.orders",
			"op":                   "query",
			"command":              bson.D{{Key: "find", Value: "orders"}},
			"active":               true,
			"prepareReadConflicts": int32(2),
			"writeConflicts":       int64(3),
			"numYields":            4,
			"waitingForLock":       false,
			"locks":                bson.D{{Key: "Global", Value: "r"}, {Key: "Database", Value: "r"}},
			"lockStats": bson.M{
				"Global": bson.M{
					"acquireCount":        bson.M{"r": int32(1)},
					"timeAcquiringMicros": bson.M{"r": int64(20)},
				},
			},
			"waitingForFlowControl": true,
			"flowControlStats": bson.M{
				"acquireCount":        int64(5),
				"acquireWaitCount":    int32(1),
				"timeAcquiringMicros": int64(10),
				"dateTimeValue":       bson.NewDateTimeFromTime(latchTime),
			},
			"waitingForLatch": bson.M{
				"timestamp":   bson.NewDateTimeFromTime(latchTime),
				"captureName": "FutureResolution",
				"backtrace":   bson.A{"frame"},
			},
		},
		{
			"ns":      "mydb.products",
			"op":      "query",
			"command": bson.D{{Key: "find", Value: "products"}},
			"active":  true,
		},
	}

	scraper.processCurrentOp(operations, pcommon.NewTimestampFromTime(time.Now()))

	logs := scraper.lb.Emit()
	require.Equal(t, 2, logs.LogRecordCount())
	records := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()

	attrs := records.At(0).Attributes()
	requireIntAttribute(t, attrs, "mongodb.operation.prepared_read_conflict.count", 2)
	requireIntAttribute(t, attrs, "mongodb.operation.write_conflict.count", 3)
	requireIntAttribute(t, attrs, "mongodb.operation.yield.count", 4)
	requireSliceAttribute(t, attrs, "mongodb.operation.wait.type", []any{"flow_control", "latch"})
	requireStringAttribute(t, attrs, "mongodb.operation.state", metadata.AttributeMongodbOperationStateWaiting.String())

	_, ok := attrs.Get("mongodb.operation.locks")
	require.False(t, ok)
	_, ok = attrs.Get("mongodb.operation.lock_stats")
	require.False(t, ok)
	_, ok = attrs.Get("mongodb.operation.flow_control_stats")
	require.False(t, ok)

	latchDetails, ok := attrs.Get("mongodb.operation.wait.details")
	require.True(t, ok)
	require.JSONEq(t, `{"timestamp":{"$date":"2020-03-19T23:25:58.412Z"},"captureName":"FutureResolution","backtrace":["frame"]}`, latchDetails.Str())

	secondAttrs := records.At(1).Attributes()
	secondWaitType, ok := secondAttrs.Get("mongodb.operation.wait.type")
	require.True(t, ok)
	require.Equal(t, 0, secondWaitType.Slice().Len())
}

func requireIntAttribute(t *testing.T, attrs pcommon.Map, key string, expected int64) {
	attr, ok := attrs.Get(key)
	require.True(t, ok)
	require.Equal(t, expected, attr.Int())
}

func requireStringAttribute(t *testing.T, attrs pcommon.Map, key, expected string) {
	attr, ok := attrs.Get(key)
	require.True(t, ok)
	require.Equal(t, expected, attr.Str())
}

func requireSliceAttribute(t *testing.T, attrs pcommon.Map, key string, expected []any) {
	attr, ok := attrs.Get(key)
	require.True(t, ok)
	require.Equal(t, expected, attr.Slice().AsRaw())
}

func TestProcessCurrentOpMaxRowsPerQueryAppliesAfterSkipping(t *testing.T) {
	scraperCfg := createDefaultConfig().(*Config)
	scraperCfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	scraperCfg.QuerySampleCollection.MaxRowsPerQuery = 2
	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)

	operations := []bson.M{
		// Should be skipped by the residual Go-side guard: empty command
		// document. Internal-database and handshake-command filtering is
		// handled server-side by the $currentOp pipeline.
		{
			"ns":      "mydb.audit",
			"op":      "query",
			"command": bson.D{},
			"active":  true,
		},
		// Should be skipped by deriveOperationState: not waiting and not active.
		{
			"ns":      "mydb.skipped",
			"op":      "query",
			"command": bson.D{{Key: "find", Value: "skipped"}},
			"active":  false,
		},
		{
			"ns":      "mydb.first",
			"op":      "query",
			"command": bson.D{{Key: "find", Value: "first"}},
			"active":  true,
		},
		{
			"ns":             "mydb.second",
			"op":             "update",
			"command":        bson.D{{Key: "update", Value: "second"}},
			"waitingForLock": true,
		},
		{
			"ns":      "mydb.third",
			"op":      "query",
			"command": bson.D{{Key: "find", Value: "third"}},
			"active":  true,
		},
	}

	now := pcommon.NewTimestampFromTime(time.Now())
	scraper.processCurrentOp(operations, now)

	logs := scraper.lb.Emit()
	require.Equal(t, 2, logs.LogRecordCount(), "skipped operations should not consume max_rows_per_query")

	records := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
	namespace, ok := records.At(0).Attributes().Get("db.namespace")
	require.True(t, ok)
	require.Equal(t, "mydb", namespace.Str())
	collection, ok := records.At(0).Attributes().Get("db.collection.name")
	require.True(t, ok)
	require.Equal(t, "first", collection.Str())
	namespace, ok = records.At(1).Attributes().Get("db.namespace")
	require.True(t, ok)
	require.Equal(t, "mydb", namespace.Str())
	collection, ok = records.At(1).Attributes().Get("db.collection.name")
	require.True(t, ok)
	require.Equal(t, "second", collection.Str())
}

func TestGetJSONValue(t *testing.T) {
	tests := []struct {
		name string
		doc  any
		key  string
		want string
	}{
		{
			name: "missing key returns empty string",
			doc:  bson.M{"other": "value"},
			key:  "missing",
			want: "",
		},
		{
			name: "nil value returns empty string",
			doc:  bson.M{"locks": nil},
			key:  "locks",
			want: "",
		},
		{
			name: "empty bson.M returns empty string",
			doc:  bson.M{"locks": bson.M{}},
			key:  "locks",
			want: "",
		},
		{
			name: "empty bson.D returns empty string",
			doc:  bson.M{"locks": bson.D{}},
			key:  "locks",
			want: "",
		},
		{
			name: "empty map[string]any returns empty string",
			doc:  bson.M{"locks": map[string]any{}},
			key:  "locks",
			want: "",
		},
		{
			name: "non-empty bson.M returns canonical extended JSON",
			doc:  bson.M{"locks": bson.M{"Global": "r"}},
			key:  "locks",
			want: `{"Global":"r"}`,
		},
		{
			name: "non-empty bson.D returns canonical extended JSON",
			doc:  bson.M{"locks": bson.D{{Key: "Global", Value: "r"}}},
			key:  "locks",
			want: `{"Global":"r"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, getJSONValue(tt.doc, tt.key))
		})
	}
}

func TestDependentMetricsWhenDisabled(t *testing.T) {
	tests := []struct {
		name              string
		subject           func(*metadata.MetricsConfig)
		dependent         func(*metadata.MetricsConfig)
		expectedMetricGen func(t *testing.T) pmetric.Metrics
	}{
		{
			name: "mongodb.commands.rate metric should work when mongodb.operation.count disabled",
			subject: func(mc *metadata.MetricsConfig) {
				mc.MongodbOperationCount.Enabled = false
			},
			dependent: func(mc *metadata.MetricsConfig) {
				mc.MongodbCommandsRate.Enabled = true
			},
			expectedMetricGen: func(t *testing.T) pmetric.Metrics {
				goldenPath := filepath.Join("testdata", "scraper", "mongodb-commands-rate-count-dependency.yaml")
				expectedMetrics, err := golden.ReadMetrics(goldenPath)
				require.NoError(t, err)
				return expectedMetrics
			},
		},
		{
			name: "mongodb.repl_commands_per_sec metric should work when mongodb.operation.repl.count disabled",
			subject: func(mc *metadata.MetricsConfig) {
				mc.MongodbOperationReplCount.Enabled = false
			},
			dependent: func(mc *metadata.MetricsConfig) {
				mc.MongodbReplCommandsPerSec.Enabled = true
			},
			expectedMetricGen: func(t *testing.T) pmetric.Metrics {
				goldenPath := filepath.Join("testdata", "scraper", "mongodb-repl-commands-per-sec-count-dependency.yaml")
				expectedMetrics, err := golden.ReadMetrics(goldenPath)
				require.NoError(t, err)
				return expectedMetrics
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scraperCfg := createDefaultConfig().(*Config)

			tt.subject(&scraperCfg.MetricsBuilderConfig.Metrics)
			tt.dependent(&scraperCfg.MetricsBuilderConfig.Metrics)

			// successful scrape config
			fc := &fakeClient{}
			adminStatus, err := loadAdminStatusAsMap()
			require.NoError(t, err)
			ss, err := loadServerStatusAsMap()
			require.NoError(t, err)
			dbStats, err := loadDBStatsAsMap()
			require.NoError(t, err)
			topStats, err := loadTopAsMap()
			require.NoError(t, err)
			productsIndexStats, err := loadIndexStatsAsMap("products")
			require.NoError(t, err)
			ordersIndexStats, err := loadIndexStatsAsMap("orders")
			require.NoError(t, err)
			mongo40, err := version.NewVersion("4.0")
			require.NoError(t, err)
			fakeDatabaseName := "fakedatabase"
			fc.On("GetVersion", mock.Anything).Return(mongo40, nil)
			fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{fakeDatabaseName}, nil)
			fc.On("ServerStatus", mock.Anything, fakeDatabaseName).Return(ss, nil)
			fc.On("ServerStatus", mock.Anything, "admin").Return(adminStatus, nil)
			fc.On("DBStats", mock.Anything, fakeDatabaseName).Return(dbStats, nil)
			fc.On("TopStats", mock.Anything).Return(topStats, nil)
			fc.On("ListCollectionNames", mock.Anything, fakeDatabaseName).Return([]string{"products", "orders"}, nil)
			fc.On("IndexStats", mock.Anything, fakeDatabaseName, "products").Return(productsIndexStats, nil)
			fc.On("IndexStats", mock.Anything, fakeDatabaseName, "orders").Return(ordersIndexStats, nil)

			scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), scraperCfg)
			scraper.client = fc

			_, err = scraper.scrape(t.Context())
			if err != nil {
				require.NoError(t, err, "error scraping metrics")
			}

			// wait a few seconds, then scrape again so metrics that rely on previous values can be calculated
			time.Sleep(2 * time.Second)
			scrapedMetrics, err := scraper.scrape(t.Context())
			if err != nil {
				require.NoError(t, err, "error scraping metrics")
			}

			expectedMetrics := tt.expectedMetricGen(t)

			require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, scrapedMetrics,
				pmetrictest.IgnoreResourceMetricsOrder(),
				pmetrictest.IgnoreMetricDataPointsOrder(), pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
		})
	}
}

func TestCollectIndexStatsSkipsViews(t *testing.T) {
	fc := &fakeClient{}
	viewErr := mongo.CommandError{Code: 40602, Message: "$indexStats is only valid as the first stage in a pipeline"}
	fc.On("IndexStats", mock.Anything, "fakedatabase", "someview").Return([]bson.M{}, viewErr)
	scraper := &mongodbScraper{logger: zap.NewNop(), client: fc}

	errs := &scrapererror.ScrapeErrors{}
	scraper.collectIndexStats(t.Context(), pcommon.NewTimestampFromTime(time.Now()), "fakedatabase", "someview", errs)
	require.NoError(t, errs.Combine())
}

func TestResourceAttributeDbSystemVersion(t *testing.T) {
	// Test the setResourceAttributes function directly
	// Test with enabled db.system.version
	cfg := metadata.DefaultResourceAttributesConfig()
	cfg.DbSystemVersion.Enabled = true
	rb := metadata.NewResourceBuilder(cfg)

	mongo50, err := version.NewVersion("5.0.0")
	require.NoError(t, err)

	setResourceAttributes(rb, "localhost", 27017, mongo50, replicaSetIdentity{})
	res := rb.Emit()

	dbSystemVersion, ok := res.Attributes().Get("db.system.version")
	require.True(t, ok, "db.system.version should be present when enabled")
	require.Equal(t, "5.0.0", dbSystemVersion.Str())

	// Test with disabled db.system.version
	cfg2 := metadata.DefaultResourceAttributesConfig()
	cfg2.DbSystemVersion.Enabled = false
	rb2 := metadata.NewResourceBuilder(cfg2)

	setResourceAttributes(rb2, "localhost", 27017, mongo50, replicaSetIdentity{})
	res2 := rb2.Emit()

	_, ok = res2.Attributes().Get("db.system.version")
	require.False(t, ok, "db.system.version should not be present when disabled")

	// Test with unknown version
	cfg3 := metadata.DefaultResourceAttributesConfig()
	cfg3.DbSystemVersion.Enabled = true
	rb3 := metadata.NewResourceBuilder(cfg3)

	setResourceAttributes(rb3, "localhost", 27017, nil, replicaSetIdentity{})
	res3 := rb3.Emit()

	_, ok = res3.Attributes().Get("db.system.version")
	require.False(t, ok, "db.system.version should not be present when version is unknown")
}

func TestCollectTopStatsSkippedWhenMetricsDisabled(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.MongodbOperationTime.Enabled = false

	scraper := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	fc := &fakeClient{}
	scraper.client = fc

	errs := &scrapererror.ScrapeErrors{}

	scraper.collectTopStats(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)

	fc.AssertNotCalled(t, "TopStats", mock.Anything)
	require.NoError(t, errs.Combine())
}

func TestCollectTopStatsBSONObjectTooLarge(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	scraper := newMongodbScraper(settings, cfg)
	fc := &fakeClient{}
	fc.On("TopStats", mock.Anything).Return(bson.M{}, mongo.CommandError{Code: bsonObjectTooLargeCode, Name: "BSONObjectTooLarge"})
	scraper.client = fc
	errs := &scrapererror.ScrapeErrors{}
	scraper.collectTopStats(t.Context(), pcommon.NewTimestampFromTime(time.Now()), errs)
	require.NoError(t, errs.Combine())
	require.Equal(t, 1, logs.FilterMessageSnippet("disable the mongodb.operation.time").Len())
}
