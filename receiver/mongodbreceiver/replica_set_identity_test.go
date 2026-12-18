// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/hashicorp/go-version"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
)

var replSetGetConfigCommand = bson.M{"replSetGetConfig": 1}

// replSetConfig is a replSetGetConfig reply for a replica set with the given ID.
func replSetConfig(id bson.ObjectID) bson.M {
	return bson.M{"config": bson.M{"_id": "rs0", "settings": bson.M{"replicaSetId": id}}, "ok": 1.0}
}

func newIdentityTestScraper(t *testing.T) *mongodbScraper {
	t.Helper()
	return newMongodbScraper(receivertest.NewNopSettings(metadata.Type), createDefaultConfig().(*Config))
}

// onlyNetworkRequestCount is a config that collects only mongodb.network.request.count, which the admin
// server status alone provides, plus the given metrics.
func onlyNetworkRequestCount(enable ...func(*metadata.MetricsConfig)) *Config {
	cfg := createDefaultConfig().(*Config)
	v := reflect.ValueOf(&cfg.MetricsBuilderConfig.Metrics).Elem()
	for _, field := range v.Fields() {
		field.FieldByName("Enabled").SetBool(false)
	}
	cfg.MetricsBuilderConfig.Metrics.MongodbNetworkRequestCount.Enabled = true
	for _, e := range enable {
		e(&cfg.MetricsBuilderConfig.Metrics)
	}
	return cfg
}

// enableReplicaSetAttributes enables the replica set resource attributes, which are off by default.
func enableReplicaSetAttributes(cfg *Config) {
	for _, ra := range []*metadata.ResourceAttributesConfig{&cfg.MetricsBuilderConfig.ResourceAttributes, &cfg.LogsBuilderConfig.ResourceAttributes} {
		ra.MongodbReplicaSetName.Enabled = true
		ra.MongodbReplicaSetID.Enabled = true
		ra.MongodbReplicaSetMemberName.Enabled = true
	}
}

// replicaSetMemberStatus is the admin server status of member me of replica set rs0.
func replicaSetMemberStatus(t *testing.T, me string) bson.M {
	t.Helper()
	status, err := loadAdminStatusAsMap()
	require.NoError(t, err)
	status["repl"] = bson.M{"setName": "rs0", "me": me}
	return status
}

func resourceAttributes(t *testing.T, md pmetric.Metrics) map[string]any {
	t.Helper()
	require.Equal(t, 1, md.ResourceMetrics().Len(), "one resource for the scraped server")
	return md.ResourceMetrics().At(0).Resource().Attributes().AsRaw()
}

func TestReplicaSetIdentityFromServerStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		serverStatus bson.M
		want         replicaSetIdentity
	}{
		"replica set member": {
			serverStatus: bson.M{"host": "mongo1", "repl": bson.M{"setName": "rs0", "me": "mongo1:27017"}},
			want:         replicaSetIdentity{name: "rs0", member: "mongo1:27017"},
		},
		"repl decoded as an ordered document": {
			serverStatus: bson.M{"repl": bson.D{{Key: "setName", Value: "rs0"}, {Key: "me", Value: "mongo1:27017"}}},
			want:         replicaSetIdentity{name: "rs0", member: "mongo1:27017"},
		},
		// A standalone mongod and a mongos report no repl section.
		"standalone or mongos": {serverStatus: bson.M{"host": "mongo1", "process": "mongod"}},
		"malformed repl":       {serverStatus: bson.M{"repl": "rs0"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newIdentityTestScraper(t)
			fc := &fakeClient{} // has no expectations: reading the ID would fail the test
			require.Equal(t, tc.want, s.replicaSetIdentity(t.Context(), fc, tc.serverStatus, false))
			fc.AssertNotCalled(t, "RunCommand", mock.Anything, mock.Anything, mock.Anything)
		})
	}
}

func TestReplicaSetIdentityReadsTheIDOnce(t *testing.T) {
	s := newIdentityTestScraper(t)
	id := bson.NewObjectID()
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(replSetConfig(id), nil).Once()
	status := bson.M{"repl": bson.M{"setName": "rs0", "me": "mongo1:27017"}}

	for range 3 {
		rs := s.replicaSetIdentity(t.Context(), fc, status, true)
		require.Equal(t, replicaSetIdentity{name: "rs0", id: id.Hex(), member: "mongo1:27017"}, rs)
	}
	fc.AssertNumberOfCalls(t, "RunCommand", 1)
}

func TestReplicaSetIdentityReadsTheIDOfANewReplicaSet(t *testing.T) {
	s := newIdentityTestScraper(t)
	first, second := bson.NewObjectID(), bson.NewObjectID()
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(replSetConfig(first), nil).Once()
	fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(replSetConfig(second), nil).Once()

	rs := s.replicaSetIdentity(t.Context(), fc, bson.M{"repl": bson.M{"setName": "rs0"}}, true)
	require.Equal(t, first.Hex(), rs.id)
	// The server now reports another replica set, so the cached ID no longer applies.
	rs = s.replicaSetIdentity(t.Context(), fc, bson.M{"repl": bson.M{"setName": "rs1"}}, true)
	require.Equal(t, second.Hex(), rs.id)
}

func TestReplicaSetIdentityWithoutTheIDIsNotAFailure(t *testing.T) {
	s := newIdentityTestScraper(t)
	core, logs := observer.New(zapcore.DebugLevel)
	s.logger = zap.New(core)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.replicaSetID.now = func() time.Time { return now }
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(nil, errors.New("not authorized on admin")).Times(4)
	id := bson.NewObjectID()
	fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(replSetConfig(id), nil).Once()
	status := bson.M{"repl": bson.M{"setName": "rs0", "me": "mongo1:27017"}}
	scrape := func(after time.Duration) replicaSetIdentity {
		now = now.Add(after)
		return s.replicaSetIdentity(t.Context(), fc, status, true)
	}

	// A first failure is retried at the next scrape, then after 1, 2, 4... minutes, up to 15.
	for _, step := range []struct {
		after time.Duration
		reads int
	}{
		{after: 0, reads: 1},
		{after: 10 * time.Second, reads: 2},
		{after: 10 * time.Second, reads: 2}, // within the 1 minute delay
		{after: 50 * time.Second, reads: 3}, // 1 minute after the second failure
		{after: time.Minute, reads: 3},      // within the 2 minute delay
		{after: time.Minute, reads: 4},      // 2 minutes after the third failure
		{after: 3 * time.Minute, reads: 4},  // within the 4 minute delay
		{after: 15 * time.Minute, reads: 5}, // the read succeeds
		{after: 15 * time.Minute, reads: 5}, // and is not repeated
	} {
		rs := scrape(step.after)
		if step.reads < 5 {
			require.Equal(t, replicaSetIdentity{name: "rs0", member: "mongo1:27017"}, rs,
				"the name and member name are still reported without the ID")
		} else {
			require.Equal(t, id.Hex(), rs.id)
		}
		fc.AssertNumberOfCalls(t, "RunCommand", step.reads)
	}
	msgs := logs.FilterMessageSnippet("Failed to read the replica set ID")
	require.Equal(t, 4, msgs.Len(), "every failed read is logged")
	require.Equal(t, 1, msgs.FilterLevelExact(zapcore.WarnLevel).Len(), "but only the first at warn level")
}

func TestReplicaSetIDRetriesAreBounded(t *testing.T) {
	s := newIdentityTestScraper(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.replicaSetID.now = func() time.Time { return now }
	fc := &fakeClient{}
	fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(nil, errors.New("not allowed"))
	status := bson.M{"repl": bson.M{"setName": "rs0"}}

	// A read that keeps failing is retried every 15 minutes at most, however long it fails.
	for range 12 {
		s.replicaSetIdentity(t.Context(), fc, status, true)
		now = now.Add(time.Minute)
	}
	reads := len(fc.Calls)
	now = now.Add(15 * time.Minute)
	s.replicaSetIdentity(t.Context(), fc, status, true)
	require.Len(t, fc.Calls, reads+1)
	s.replicaSetIdentity(t.Context(), fc, status, true)
	require.Len(t, fc.Calls, reads+1, "not again until 15 minutes later")

	// The server reports another replica set: its ID is read at once.
	s.replicaSetIdentity(t.Context(), fc, bson.M{"repl": bson.M{"setName": "rs1"}}, true)
	require.Len(t, fc.Calls, reads+2)
}

func TestReplicaSetIdentityReadsNoIDOutsideAReplicaSet(t *testing.T) {
	s := newIdentityTestScraper(t)
	fc := &fakeClient{}
	require.Equal(t, replicaSetIdentity{}, s.replicaSetIdentity(t.Context(), fc, bson.M{"host": "mongos1"}, true))
	fc.AssertNotCalled(t, "RunCommand", mock.Anything, mock.Anything, mock.Anything)
}

func TestScrapeReportsReplicaSetResourceAttributes(t *testing.T) {
	cfg := onlyNetworkRequestCount()
	enableReplicaSetAttributes(cfg)
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	id := bson.NewObjectID()
	fc := &fakeClient{}
	fc.On("GetVersion", mock.Anything).Return(version.Must(version.NewVersion("7.0")), nil)
	fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{}, nil)
	fc.On("ServerStatus", mock.Anything, adminDatabase).Return(replicaSetMemberStatus(t, "mongo2:27017"), nil)
	fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(replSetConfig(id), nil).Once()
	s.client = fc

	for range 2 {
		md, err := s.scrape(t.Context())
		require.NoError(t, err)
		attrs := resourceAttributes(t, md)
		require.Equal(t, "rs0", attrs["mongodb.replica_set.name"])
		require.Equal(t, id.Hex(), attrs["mongodb.replica_set.id"])
		require.Equal(t, "mongo2:27017", attrs["mongodb.replica_set.member.name"])
		require.Contains(t, attrs, "service.instance.id", "the member is still identified as before")
	}
	fc.AssertNumberOfCalls(t, "RunCommand", 1)
}

func TestScrapeLeavesReplicaSetResourceAttributesOffByDefault(t *testing.T) {
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), onlyNetworkRequestCount())
	fc := &fakeClient{}
	fc.On("GetVersion", mock.Anything).Return(version.Must(version.NewVersion("7.0")), nil)
	fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{}, nil)
	fc.On("ServerStatus", mock.Anything, adminDatabase).Return(replicaSetMemberStatus(t, "mongo2:27017"), nil)
	s.client = fc

	md, err := s.scrape(t.Context())
	require.NoError(t, err)
	attrs := resourceAttributes(t, md)
	for _, name := range []string{"mongodb.replica_set.name", "mongodb.replica_set.id", "mongodb.replica_set.member.name"} {
		require.NotContains(t, attrs, name)
	}
	fc.AssertNotCalled(t, "RunCommand", mock.Anything, mock.Anything, mock.Anything)
}

// replicaStates returns the states mongodb.replica.status reports as current, and whether the
// metrics include mongodb.database.count.
func replicaStates(t *testing.T, md pmetric.Metrics) (current []string, databaseCount bool) {
	t.Helper()
	metrics := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := 0; i < metrics.Len(); i++ {
		m := metrics.At(i)
		databaseCount = databaseCount || m.Name() == "mongodb.database.count"
		if m.Name() != "mongodb.replica.status" {
			continue
		}
		for j := 0; j < m.Sum().DataPoints().Len(); j++ {
			dp := m.Sum().DataPoints().At(j)
			if state, _ := dp.Attributes().Get("mongodb.replica.state"); dp.IntValue() == 1 {
				current = append(current, state.Str())
			}
		}
	}
	return current, databaseCount
}

// TestScrapeReportsTheStateOfAMemberThatRefusesReads covers a member in RECOVERING state: it refuses
// reads, so its databases cannot be listed, but its replica set state is what matters most while it
// recovers. It is not asked for its databases, which would make the driver stop using the connection
// until it checked the member again, so the scrape would run out of time and report nothing.
func TestScrapeReportsTheStateOfAMemberThatRefusesReads(t *testing.T) {
	cfg := onlyNetworkRequestCount(func(m *metadata.MetricsConfig) {
		m.MongodbReplicaStatus.Enabled = true
		m.MongodbDatabaseCount.Enabled = true
	})
	enableReplicaSetAttributes(cfg)
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	core, logs := observer.New(zapcore.InfoLevel)
	s.logger = zap.New(core)

	recovering := replicaSetMemberStatus(t, "mongo3:27017")
	recovering["repl"] = bson.M{"setName": "rs0", "me": "mongo3:27017", "isWritablePrimary": false, "secondary": false}
	secondary := replicaSetMemberStatus(t, "mongo3:27017")
	secondary["repl"] = bson.M{"setName": "rs0", "me": "mongo3:27017", "isWritablePrimary": false, "secondary": true}
	replSetStatus := func(state int32) bson.M {
		return bson.M{"set": "rs0", "members": bson.A{bson.M{"name": "mongo3:27017", "state": state, "self": true}}}
	}
	fc := &fakeClient{}
	fc.On("GetVersion", mock.Anything).Return(version.Must(version.NewVersion("7.0")), nil)
	fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(replSetConfig(bson.NewObjectID()), nil)
	fc.On("ServerStatus", mock.Anything, adminDatabase).Return(recovering, nil).Twice()
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(replSetStatus(3), nil).Twice()
	s.client = fc

	for range 2 {
		md, err := s.scrape(t.Context())
		require.NoError(t, err, "a member in a state that refuses reads is not a failure")
		require.Equal(t, "mongo3:27017", resourceAttributes(t, md)["mongodb.replica_set.member.name"])
		states, databaseCount := replicaStates(t, md)
		require.Equal(t, []string{"recovering"}, states, "the member reports that it is recovering")
		require.False(t, databaseCount, "no database count without the database list")
	}
	fc.AssertNotCalled(t, "ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything)
	require.Equal(t, 1, logs.FilterMessageSnippet("refuses reads").Len(), "logged when it starts, not at every scrape")

	// Back to secondary: the database list is read again.
	fc.On("ServerStatus", mock.Anything, adminDatabase).Return(secondary, nil)
	fc.On("RunCommand", mock.Anything, adminDatabase, bson.M{replSetGetStatusCommand: 1}).Return(replSetStatus(2), nil)
	fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).Return([]string{}, nil)
	md, err := s.scrape(t.Context())
	require.NoError(t, err)
	states, databaseCount := replicaStates(t, md)
	require.Equal(t, []string{"secondary"}, states)
	require.True(t, databaseCount)
	require.Equal(t, 1, logs.FilterMessageSnippet("serves reads again").Len())
}

func TestScrapeStopsWhenTheDatabaseListFails(t *testing.T) {
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), onlyNetworkRequestCount())
	fc := &fakeClient{}
	fc.On("GetVersion", mock.Anything).Return(version.Must(version.NewVersion("7.0")), nil)
	fc.On("ServerStatus", mock.Anything, adminDatabase).Return(replicaSetMemberStatus(t, "mongo1:27017"), nil)
	fc.On("ListDatabaseNames", mock.Anything, mock.Anything, mock.Anything).
		Return([]string(nil), mongo.CommandError{Code: 13, Name: "Unauthorized", Message: "not authorized on admin"})
	s.client = fc

	md, err := s.scrape(t.Context())
	require.ErrorContains(t, err, "Unauthorized")
	require.True(t, scrapererror.IsPartialScrapeError(err))
	require.Equal(t, 0, md.ResourceMetrics().Len(), "as before, nothing is reported without the database list")
}

func TestRefusesReads(t *testing.T) {
	for name, tc := range map[string]struct {
		serverStatus bson.M
		want         bool
	}{
		"primary":              {serverStatus: bson.M{"repl": bson.M{"isWritablePrimary": true, "secondary": false}}},
		"primary on 4.4":       {serverStatus: bson.M{"repl": bson.M{"ismaster": true, "secondary": false}}},
		"secondary":            {serverStatus: bson.M{"repl": bson.M{"isWritablePrimary": false, "secondary": true}}},
		"recovering":           {serverStatus: bson.M{"repl": bson.M{"isWritablePrimary": false, "secondary": false}}, want: true},
		"recovering on 4.4":    {serverStatus: bson.M{"repl": bson.D{{Key: "ismaster", Value: false}, {Key: "secondary", Value: false}}}, want: true},
		"arbiter":              {serverStatus: bson.M{"repl": bson.M{"ismaster": false, "secondary": false, "arbiterOnly": true}}, want: true},
		"standalone or mongos": {serverStatus: bson.M{"host": "mongo1"}},
		// Without its role, a member is not assumed to refuse reads.
		"role not reported": {serverStatus: bson.M{"repl": bson.M{"setName": "rs0"}}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, refusesReads(tc.serverStatus))
		})
	}
}

func TestQuerySamplesReportReplicaSetResourceAttributes(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.LogsBuilderConfig.Events.DbServerQuerySample.Enabled = true
	enableReplicaSetAttributes(cfg)
	s := newMongodbScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	id := bson.NewObjectID()
	memberClient := func(host, me string) *fakeClient {
		fc := &fakeClient{}
		fc.On("ServerStatus", mock.Anything, adminDatabase).Return(bson.M{"host": host, "repl": bson.M{"setName": "rs0", "me": me}}, nil)
		fc.On("CurrentOp", mock.Anything).Return([]bson.M{
			{"ns": "mydb.orders", "op": "query", "command": bson.D{{Key: "find", Value: "orders"}}, "active": true, "microsecs_running": int64(1000)},
		}, nil)
		fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(replSetConfig(id), nil)
		return fc
	}
	s.client = &fakeClient{}
	s.members = []*member{
		{host: "a:27017", client: memberClient("a:27017", "a.example.com:27017")},
		{host: "b:27017", client: memberClient("b:27017", "b.example.com:27017")},
	}

	logs, err := s.scrapeLogs(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, logs.ResourceLogs().Len())
	var members []any
	for i := 0; i < logs.ResourceLogs().Len(); i++ {
		attrs := logs.ResourceLogs().At(i).Resource().Attributes().AsRaw()
		require.Equal(t, "rs0", attrs["mongodb.replica_set.name"])
		require.Equal(t, id.Hex(), attrs["mongodb.replica_set.id"], "logs and metrics of a member share its resource")
		members = append(members, attrs["mongodb.replica_set.member.name"])
	}
	require.ElementsMatch(t, []any{"a.example.com:27017", "b.example.com:27017"}, members)
}

func TestReadReplicaSetID(t *testing.T) {
	for name, tc := range map[string]struct {
		reply   bson.M
		wantErr string
	}{
		"no settings":      {reply: bson.M{"config": bson.M{"_id": "rs0"}}, wantErr: "no settings.replicaSetId"},
		"not an ObjectID":  {reply: bson.M{"config": bson.M{"settings": bson.M{"replicaSetId": "abc"}}}, wantErr: "no settings.replicaSetId"},
		"zero ObjectID":    {reply: replSetConfig(bson.ObjectID{}), wantErr: "no settings.replicaSetId"},
		"ordered document": {reply: bson.M{"config": bson.D{{Key: "settings", Value: bson.D{{Key: "replicaSetId", Value: bson.ObjectID{1}}}}}}},
	} {
		t.Run(name, func(t *testing.T) {
			fc := &fakeClient{}
			fc.On("RunCommand", mock.Anything, adminDatabase, replSetGetConfigCommand).Return(tc.reply, nil)
			id, err := readReplicaSetID(t.Context(), fc)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, bson.ObjectID{1}.Hex(), id)
		})
	}
}
