// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver"

import (
	"context"
	"errors"
	"os"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-version"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
	"go.uber.org/zap"
)

// fakeClient is a mocked client of the scraper
// was not able to optimize scraping multiple databases via goroutines
// while also testing with exclusively mtest.
type fakeClient struct {
	mock.Mock

	// readPreferences records the read preference each command last ran with, by command name.
	readPreferencesMu sync.Mutex
	readPreferences   map[string]string
}

// readPreference returns the read preference command last ran with, "primary" when none was set,
// as for the driver.
func (fc *fakeClient) readPreference(command string) string {
	fc.readPreferencesMu.Lock()
	defer fc.readPreferencesMu.Unlock()
	return fc.readPreferences[command]
}

func (fc *fakeClient) ListDatabaseNames(ctx context.Context, filters any, opts ...options.Lister[options.ListDatabasesOptions]) ([]string, error) {
	args := fc.Called(ctx, filters, opts)
	return args.Get(0).([]string), args.Error(1)
}

func (fc *fakeClient) ListCollectionNames(ctx context.Context, dbName string) ([]string, error) {
	args := fc.Called(ctx, dbName)
	return args.Get(0).([]string), args.Error(1)
}

func (fc *fakeClient) Disconnect(ctx context.Context) error {
	args := fc.Called(ctx)
	return args.Error(0)
}

func (fc *fakeClient) Connect(ctx context.Context) error {
	args := fc.Called(ctx)
	return args.Error(0)
}

func (fc *fakeClient) GetVersion(ctx context.Context) (*version.Version, error) {
	args := fc.Called(ctx)
	return args.Get(0).(*version.Version), args.Error(1)
}

func (fc *fakeClient) ServerStatus(ctx context.Context, dbName string) (bson.M, error) {
	args := fc.Called(ctx, dbName)
	return args.Get(0).(bson.M), args.Error(1)
}

func (fc *fakeClient) DBStats(ctx context.Context, dbName string) (bson.M, error) {
	args := fc.Called(ctx, dbName)
	return args.Get(0).(bson.M), args.Error(1)
}

func (fc *fakeClient) TopStats(ctx context.Context) (bson.M, error) {
	args := fc.Called(ctx)
	return args.Get(0).(bson.M), args.Error(1)
}

func (fc *fakeClient) IndexStats(ctx context.Context, dbName, collectionName string) ([]bson.M, error) {
	args := fc.Called(ctx, dbName, collectionName)
	return args.Get(0).([]bson.M), args.Error(1)
}

func (fc *fakeClient) OplogStats(ctx context.Context) (bson.M, error) {
	args := fc.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(bson.M), args.Error(1)
}

func (fc *fakeClient) OplogBounds(ctx context.Context) (bson.Timestamp, bson.Timestamp, error) {
	args := fc.Called(ctx)
	return args.Get(0).(bson.Timestamp), args.Get(1).(bson.Timestamp), args.Error(2)
}

func (fc *fakeClient) RunCommand(ctx context.Context, db string, command any, opts ...options.Lister[options.RunCmdOptions]) (bson.M, error) {
	var runOpts options.RunCmdOptions
	for _, o := range opts {
		for _, set := range o.List() {
			_ = set(&runOpts)
		}
	}
	mode := readpref.PrimaryMode.String()
	if runOpts.ReadPreference != nil {
		mode = runOpts.ReadPreference.Mode().String()
	}
	var name string
	switch c := command.(type) {
	case bson.M:
		for k := range c {
			name = k
		}
	case bson.D:
		if len(c) > 0 {
			name = c[0].Key
		}
	}
	fc.readPreferencesMu.Lock()
	if fc.readPreferences == nil {
		fc.readPreferences = map[string]string{}
	}
	fc.readPreferences[name] = mode
	fc.readPreferencesMu.Unlock()

	args := fc.Called(ctx, db, command)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	result, ok := args.Get(0).(bson.M)
	if !ok {
		err := errors.New("mock returned invalid type")
		zap.L().Error("type assertion failed",
			zap.String("expected", "bson.M"))
		return nil, err
	}

	return result, args.Error(1)
}

func (fc *fakeClient) CurrentOp(ctx context.Context) ([]bson.M, error) {
	args := fc.Called(ctx)
	return args.Get(0).([]bson.M), args.Error(1)
}

func (fc *fakeClient) FindProfileDocs(ctx context.Context, dbName string, sinceTime, upperBound time.Time, topN int64) ([]slowQueryEntry, error) {
	args := fc.Called(ctx, dbName, sinceTime, upperBound, topN)
	return args.Get(0).([]slowQueryEntry), args.Error(1)
}

func (fc *fakeClient) GetLog(ctx context.Context) (bson.A, error) {
	args := fc.Called(ctx)
	return args.Get(0).(bson.A), args.Error(1)
}

func TestListDatabaseNames(t *testing.T) {
	mont := drivertest.NewMockDeployment()
	mont.AddResponses(bson.D{
		bson.E{
			Key:   "ok",
			Value: 1,
		},
		bson.E{
			Key: "databases",
			Value: []struct {
				Name string `bson:"name,omitempty"`
			}{
				{Name: "admin"},
			},
		},
	})
	opts := options.Client()
	//nolint:staticcheck // Using deprecated Deployment field for testing purposes
	opts.Deployment = mont
	c, err := mongo.Connect(opts)
	require.NoError(t, err)

	client := &mongodbClient{
		Client: c,
	}
	dbNames, err := client.ListDatabaseNames(t.Context(), bson.D{})
	require.NoError(t, err)
	require.Equal(t, "admin", dbNames[0])
}

type commandString = string

const (
	dbStatsType      commandString = "dbStats"
	serverStatusType commandString = "serverStatus"
	topType          commandString = "top"
)

func TestRunCommands(t *testing.T) {
	loadedDbStats, err := loadDBStats()
	require.NoError(t, err)
	loadedServerStatus, err := loadServerStatus()
	require.NoError(t, err)
	loadedTop, err := loadTop()
	require.NoError(t, err)

	testCases := []struct {
		desc     string
		cmd      commandString
		response bson.D
		validate func(*testing.T, bson.M)
	}{
		{
			desc:     "dbStats success",
			cmd:      dbStatsType,
			response: loadedDbStats,
			validate: func(t *testing.T, m bson.M) {
				require.Equal(t, float64(16384), m["indexSize"])
			},
		},
		{
			desc:     "serverStatus success",
			cmd:      serverStatusType,
			response: loadedServerStatus,
			validate: func(t *testing.T, m bson.M) {
				mem, err := dig(m, []string{"mem", "mapped"})
				require.NoError(t, err)
				require.Equal(t, int32(0), mem)
			},
		},
		{
			desc:     "top success",
			cmd:      topType,
			response: loadedTop,
			validate: func(t *testing.T, m bson.M) {
				commands, err := dig(m, []string{"totals", "local.oplog.rs", "commands", "time"})
				require.NoError(t, err)
				require.Equal(t, int32(540), commands)
			},
		},
	}

	for _, tc := range testCases {
		mont := drivertest.NewMockDeployment()
		mont.AddResponses(tc.response)
		opts := options.Client()
		//nolint:staticcheck // Using deprecated Deployment field for testing purposes
		opts.Deployment = mont
		c, err := mongo.Connect(opts)
		require.NoError(t, err)

		client := &mongodbClient{
			Client: c,
			logger: zap.NewNop(),
		}

		var result bson.M
		switch tc.cmd {
		case serverStatusType:
			result, err = client.ServerStatus(t.Context(), "test")
		case dbStatsType:
			result, err = client.DBStats(t.Context(), "test")
		case topType:
			result, err = client.TopStats(t.Context())
		}
		require.NoError(t, err)
		if tc.validate != nil {
			tc.validate(t, result)
		}
	}
}

func TestGetVersion(t *testing.T) {
	mont := drivertest.NewMockDeployment()

	buildInfo, err := loadBuildInfo()
	require.NoError(t, err)

	mont.AddResponses(buildInfo)

	opts := options.Client()
	//nolint:staticcheck // Using deprecated Deployment field for testing purposes
	opts.Deployment = mont
	c, err := mongo.Connect(opts)
	require.NoError(t, err)

	client := mongodbClient{
		Client: c,
		logger: zap.NewNop(),
	}

	version, err := client.GetVersion(t.Context())
	require.NoError(t, err)
	require.Equal(t, "4.4.10", version.String())
}

func TestCurrentOp(t *testing.T) {
	mont := drivertest.NewMockDeployment()
	mont.AddResponses(bson.D{
		bson.E{Key: "ok", Value: 1},
		bson.E{Key: "cursor", Value: bson.D{
			bson.E{Key: "id", Value: int64(0)},
			bson.E{Key: "ns", Value: "admin.$cmd.aggregate"},
			bson.E{Key: "firstBatch", Value: bson.A{
				bson.D{
					bson.E{Key: "type", Value: "op"},
					bson.E{Key: "ns", Value: "testdb.testcol"},
					bson.E{Key: "op", Value: "query"},
					bson.E{Key: "secs_running", Value: int32(5)},
				},
				bson.D{
					bson.E{Key: "type", Value: "op"},
					bson.E{Key: "ns", Value: "testdb.anothercol"},
					bson.E{Key: "op", Value: "insert"},
					bson.E{Key: "secs_running", Value: int32(1)},
				},
			}},
		}},
	})
	opts := options.Client()
	//nolint:staticcheck // Using deprecated Deployment field for testing purposes
	opts.Deployment = mont
	c, err := mongo.Connect(opts)
	require.NoError(t, err)

	client := &mongodbClient{
		Client: c,
		logger: zap.NewNop(),
	}
	ops, err := client.CurrentOp(t.Context())
	require.NoError(t, err)
	require.Len(t, ops, 2)
	require.Equal(t, "query", ops[0]["op"])
	require.Equal(t, "insert", ops[1]["op"])
}

func TestCurrentOpPipelineStages(t *testing.T) {
	pipeline := currentOpPipeline()
	require.Len(t, pipeline, 2, "pipeline should contain $currentOp and $match stages")

	require.Equal(t, "$currentOp", pipeline[0][0].Key)

	require.Equal(t, "$match", pipeline[1][0].Key)
	match, ok := pipeline[1][0].Value.(bson.M)
	require.True(t, ok, "$match value should be a bson.M")

	nsFilter, ok := match["ns"].(bson.M)
	require.True(t, ok, "$match should constrain ns")
	require.Equal(t, true, nsFilter["$exists"])
	require.Empty(t, nsFilter["$ne"])
	nsNot, ok := nsFilter["$not"].(bson.M)
	require.True(t, ok)
	require.Equal(t, currentOpNamespaceFilterRegex, nsNot["$regex"])

	commandFilter, ok := match["command"].(bson.M)
	require.True(t, ok, "$match should constrain command existence")
	require.Equal(t, true, commandFilter["$exists"])

	for _, key := range []string{"command.hello", "command.ping", "command.isMaster"} {
		filter, ok := match[key].(bson.M)
		require.Truef(t, ok, "$match should constrain %q", key)
		require.Equalf(t, false, filter["$exists"], "%q should require $exists: false", key)
	}
}

func TestCurrentOpNamespaceFilterRegex(t *testing.T) {
	re := regexp.MustCompile(currentOpNamespaceFilterRegex)

	excluded := []string{
		"admin.system.version",
		"admin.$cmd",
		"admin.system.users",
		"admin",
		"local.oplog.rs",
		"local.startup_log",
		"local",
	}
	for _, ns := range excluded {
		require.Truef(t, re.MatchString(ns), "regex should match internal namespace %q", ns)
	}

	preserved := []string{
		"mydb.users",
		"administrative.audit",
		"localized.data",
		"adminuser",
		"localhost.metrics",
	}
	for _, ns := range preserved {
		require.Falsef(t, re.MatchString(ns), "regex should NOT match user namespace %q", ns)
	}
}

func TestGetVersionFailures(t *testing.T) {
	mt := drivertest.NewMockDeployment()

	malformedBuildInfo := bson.D{
		bson.E{Key: "ok", Value: 1},
		bson.E{Key: "version", Value: 1},
	}

	testCases := []struct {
		desc         string
		responses    []bson.D
		partialError string
	}{
		{
			desc: "Unable to run buildInfo",
			responses: []bson.D{{
				bson.E{Key: "ok", Value: 0},
				bson.E{Key: "code", Value: mongo.CommandError{}.Code},
				bson.E{Key: "errmsg", Value: mongo.CommandError{}.Message},
				bson.E{Key: "codeName", Value: mongo.CommandError{}.Name},
			}},
			partialError: "unable to get build info",
		},
		{
			desc:         "unable to parse version",
			responses:    []bson.D{malformedBuildInfo},
			partialError: "unable to parse mongo version from server",
		},
	}

	for _, tc := range testCases {
		mt.AddResponses(tc.responses...)
		opts := options.Client()
		//nolint:staticcheck // Using deprecated Deployment field for testing purposes
		opts.Deployment = mt
		c, err := mongo.Connect(opts)
		require.NoError(t, err)

		client := mongodbClient{
			Client: c,
			logger: zap.NewNop(),
		}

		_, err = client.GetVersion(t.Context())
		require.ErrorContains(t, err, tc.partialError)
	}
}

func loadDBStats() (bson.D, error) {
	return loadTestFile("./testdata/dbstats.json")
}

func loadDBStatsAsMap() (bson.M, error) {
	return loadTestFileAsMap("./testdata/dbstats.json")
}

func loadServerStatus() (bson.D, error) {
	return loadTestFile("./testdata/serverStatus.json")
}

func loadServerStatusAsMap() (bson.M, error) {
	return loadTestFileAsMap("./testdata/serverStatus.json")
}

func loadTop() (bson.D, error) {
	return loadTestFile("./testdata/top.json")
}

func loadTopAsMap() (bson.M, error) {
	return loadTestFileAsMap("./testdata/top.json")
}

func loadIndexStatsAsMap(collectionName string) ([]bson.M, error) {
	var indexStats []bson.M
	switch collectionName {
	case "products":
		indexStats0, _ := loadTestFileAsMap("./testdata/productsIndexStats0.json")
		indexStats = append(indexStats, indexStats0)
	case "orders":
		indexStats0, _ := loadTestFileAsMap("./testdata/ordersIndexStats0.json")
		indexStats1, _ := loadTestFileAsMap("./testdata/ordersIndexStats1.json")
		indexStats2, _ := loadTestFileAsMap("./testdata/ordersIndexStats2.json")
		indexStats = append(indexStats, indexStats0, indexStats1, indexStats2)
	case "error":
		indexStatsError, _ := loadTestFileAsMap("./testdata/indexStatsError.json")
		indexStats = append(indexStats, indexStatsError)
	default:
		return nil, errors.New("failed to load index stats from an unknown collection name")
	}
	return indexStats, nil
}

func loadBuildInfo() (bson.D, error) {
	return loadTestFile("./testdata/buildInfo.json")
}

func loadAdminStatusAsMap() (bson.M, error) {
	return loadTestFileAsMap("./testdata/admin.json")
}

func loadOnlyStorageEngineAsMap() (bson.M, error) {
	return loadTestFileAsMap("./testdata/only_storage_engine.json")
}

func loadTestFile(filePath string) (bson.D, error) {
	var doc bson.D
	testFile, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	err = bson.UnmarshalExtJSON(testFile, true, &doc)
	if err != nil {
		return nil, err
	}
	return doc, nil
}

func loadTestFileAsMap(filePath string) (bson.M, error) {
	var doc bson.M
	testFile, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	err = bson.UnmarshalExtJSON(testFile, true, &doc)
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// TestIndexStatsHonorsItsContext covers a member that stops answering during an index scrape: the
// $indexStats aggregation must end with the scrape's context, rather than run on past its deadline
// and hold up the scrape and a shutdown waiting for it. The cursor read takes the same context.
func TestIndexStatsHonorsItsContext(t *testing.T) {
	indexStatsReply := bson.D{
		{Key: "ok", Value: 1},
		{Key: "cursor", Value: bson.D{
			{Key: "id", Value: int64(0)},
			{Key: "ns", Value: "db.orders"},
			{Key: "firstBatch", Value: bson.A{bson.D{{Key: "name", Value: "_id_"}}}},
		}},
	}
	mont := drivertest.NewMockDeployment()
	opts := options.Client()
	//nolint:staticcheck // Using deprecated Deployment field for testing purposes
	opts.Deployment = mont
	driver, err := mongo.Connect(opts)
	require.NoError(t, err)
	c := &mongodbClient{Client: driver, logger: zap.NewNop()}

	mont.AddResponses(indexStatsReply)
	stats, err := c.IndexStats(t.Context(), "db", "orders")
	require.NoError(t, err)
	require.Len(t, stats, 1)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	mont.AddResponses(indexStatsReply)
	_, err = c.IndexStats(ctx, "db", "orders")
	require.ErrorIs(t, err, context.Canceled)
}
