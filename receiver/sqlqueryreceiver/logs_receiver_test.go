// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlqueryreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver"

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/storagetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sqlquery"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlqueryreceiver/internal/metadata"
)

func TestLogsQueryReceiver_Collect(t *testing.T) {
	now := time.Now()

	fakeClient := &sqlquery.FakeDBClient{
		StringMaps: [][]sqlquery.StringMap{
			{{"col1": "42"}, {"col1": "63"}},
		},
	}
	queryReceiver := logsQueryReceiver{
		client: fakeClient,
		query: sqlquery.Query{
			Logs: []sqlquery.LogsCfg{
				{
					BodyColumn: "col1",
				},
			},
		},
	}
	logs, err := queryReceiver.collect(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, logs)
	assert.Equal(t, 2, logs.LogRecordCount())

	logRecord := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	assert.Equal(t, "42", logRecord.Body().Str())
	assert.GreaterOrEqual(t, logRecord.ObservedTimestamp(), pcommon.NewTimestampFromTime(now))

	logRecord = logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(1)
	assert.Equal(t, "63", logRecord.Body().Str())
	assert.GreaterOrEqual(t, logRecord.ObservedTimestamp(), pcommon.NewTimestampFromTime(now))

	assert.Equal(t,
		logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).ObservedTimestamp(),
		logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(1).ObservedTimestamp(),
		"Observed timestamps of all log records collected in a single scrape should be equal",
	)
}

func TestLogsQueryReceiver_MissingColumnInResultSet(t *testing.T) {
	fakeClient := &sqlquery.FakeDBClient{
		StringMaps: [][]sqlquery.StringMap{
			{{"col1": "42"}},
		},
	}
	queryReceiver := logsQueryReceiver{
		client: fakeClient,
		query: sqlquery.Query{
			Logs: []sqlquery.LogsCfg{
				{
					BodyColumn:       "expected_body_column",
					AttributeColumns: []string{"expected_column", "expected_column_2"},
				},
			},
		},
	}
	_, err := queryReceiver.collect(t.Context())
	assert.ErrorContains(t, err, "rowToLog: attribute_column 'expected_column' not found in result set")
	assert.ErrorContains(t, err, "rowToLog: attribute_column 'expected_column_2' not found in result set")
	assert.ErrorContains(t, err, "rowToLog: body_column 'expected_body_column' not found in result set")
}

func TestLogsQueryReceiver_BothDatasourceFields(t *testing.T) {
	createReceiver := createLogsReceiverFunc(fakeDBConnect, mkFakeClient)
	ctx := t.Context()
	receiver, err := createReceiver(
		ctx,
		receivertest.NewNopSettings(metadata.Type),
		&Config{
			Config: sqlquery.Config{
				ControllerConfig: scraperhelper.ControllerConfig{
					CollectionInterval: 10 * time.Second,
					InitialDelay:       time.Second,
				},
				Driver:     "mysql",
				DataSource: "my-datasource", // This should be used
				Host:       "localhost",
				Port:       3306,
				Database:   "ignored-database",
				Username:   "ignored-user",
				Password:   "ignored-pass",

				Queries: []sqlquery.Query{{
					SQL: "select * from foo",
					Logs: []sqlquery.LogsCfg{
						{
							BodyColumn: "col1",
						},
					},
				}},
			},
		},
		consumertest.NewNop(),
	)
	require.NoError(t, err)
	err = receiver.Start(ctx, componenttest.NewNopHost())
	require.NoError(t, err)
	require.NoError(t, receiver.Shutdown(ctx))
}

func TestLogsQueryReceiver_UnreferencedNullColumnWarning(t *testing.T) {
	// An unreferenced NULL column should only produce a warning when
	// IgnoreNullValues is false (or unset). When true, no warning is logged.
	// In all cases the log record itself is collected successfully.
	tests := []struct {
		name             string
		ignoreNullValues bool
		expectWarning    bool
	}{
		{name: "default", ignoreNullValues: false, expectWarning: true},
		{name: "explicit_false", ignoreNullValues: false, expectWarning: true},
		{name: "true", ignoreNullValues: true, expectWarning: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			col1 := "col1"
			col1Value := "42"
			fakeClient := &sqlquery.FakeDBClient{
				StringMaps: [][]sqlquery.StringMap{
					{{col1: col1Value}},
				},
				// fakeClient.QueryRows will return ErrNullValueWarning on top of the StringMaps
				ErrNullValueWarning: true,
			}

			core, recorded := observer.New(zap.WarnLevel)
			logger := zap.New(core)

			queryReceiver := logsQueryReceiver{
				client: fakeClient,
				query: sqlquery.Query{
					IgnoreNullValues: tt.ignoreNullValues,
					Logs: []sqlquery.LogsCfg{
						{
							BodyColumn:       col1,
							AttributeColumns: []string{col1},
						},
					},
				},
				logger: logger,
			}
			logs, err := queryReceiver.collect(t.Context())
			assert.NoError(t, err)
			assert.Equal(t, 1, logs.LogRecordCount())
			assert.Equal(t, col1Value, logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Str())

			if tt.expectWarning {
				all := recorded.All()
				require.Len(t, all, 1)
				assert.Equal(t, "problems encountered getting log rows", all[0].Message)
				assert.Equal(t, sqlquery.ErrNullValueWarning.Error(), all[0].ContextMap()["error"])
			} else {
				assert.Empty(t, recorded.All(), "expected no warnings when IgnoreNullValues is true")
			}
		})
	}
}

func TestLogsQueryReceiver_NullValue_ReferencedNullColumnStillErrors(t *testing.T) {
	// An error must be returned when a referenced column (BodyColumn) is NULL,
	// regardless of the IgnoreNullValues setting.
	tests := []struct {
		name             string
		ignoreNullValues bool
	}{
		{name: "default", ignoreNullValues: false},
		{name: "explicit_false", ignoreNullValues: false},
		{name: "true", ignoreNullValues: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeClient := &sqlquery.FakeDBClient{
				StringMaps: [][]sqlquery.StringMap{
					{{"other_col": "val"}}, // BodyColumn "missing_col" is absent
				},
				ErrNullValueWarning: true,
			}

			queryReceiver := logsQueryReceiver{
				client: fakeClient,
				query: sqlquery.Query{
					IgnoreNullValues: tt.ignoreNullValues,
					Logs: []sqlquery.LogsCfg{
						{
							BodyColumn: "missing_col",
						},
					},
				},
				logger: zap.NewNop(),
			}
			_, err := queryReceiver.collect(t.Context())
			require.Error(t, err)
			assert.ErrorContains(t, err, "body_column 'missing_col' not found in result set")
		})
	}
}

func TestLogsReceiver_InitialDelay(t *testing.T) {
	fakeClient := &sqlquery.FakeDBClient{
		StringMaps: [][]sqlquery.StringMap{
			{{"col1": "42"}},
			{{"col1": "63"}},
		},
	}

	createReceiver := createLogsReceiverFunc(fakeDBConnect, func(sqlquery.Db, string, *zap.Logger, sqlquery.TelemetryConfig) sqlquery.DbClient {
		return fakeClient
	})

	ctx := t.Context()
	initialDelay := 50 * time.Millisecond
	collectionInterval := 100 * time.Millisecond

	receiver, err := createReceiver(
		ctx,
		receivertest.NewNopSettings(metadata.Type),
		&Config{
			Config: sqlquery.Config{
				ControllerConfig: scraperhelper.ControllerConfig{
					CollectionInterval: collectionInterval,
					InitialDelay:       initialDelay,
				},
				Driver:     "postgres",
				DataSource: "my-datasource",
				Queries: []sqlquery.Query{{
					SQL: "select * from foo",
					Logs: []sqlquery.LogsCfg{{
						BodyColumn: "col1",
					}},
				}},
			},
		},
		&consumertest.LogsSink{},
	)
	require.NoError(t, err)

	require.NoError(t, receiver.Start(ctx, componenttest.NewNopHost()))
	defer func() {
		_ = receiver.Shutdown(ctx)
	}()

	time.Sleep(initialDelay / 2)
	sink := receiver.(*logsReceiver).nextConsumer.(*consumertest.LogsSink)
	assert.Equal(t, 0, sink.LogRecordCount(), "should not collect before initial delay")

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() >= 1
	}, initialDelay+50*time.Millisecond, 5*time.Millisecond)
}

func TestStatusReportingLogs(t *testing.T) {
	fakeClient := &sqlquery.FakeDBClient{
		StringMaps: [][]sqlquery.StringMap{
			{{"col1": "42"}},
		},
	}
	createReceiver := createLogsReceiverFunc(fakeDBConnect, func(sqlquery.Db, string, *zap.Logger, sqlquery.TelemetryConfig) sqlquery.DbClient {
		return fakeClient
	})

	ctx := t.Context()
	statusEvents := make(chan *componentstatus.Event, 10)
	host := &statusReporterHost{
		Host: componenttest.NewNopHost(),
		report: func(event *componentstatus.Event) {
			statusEvents <- event
		},
	}

	receiver, err := createReceiver(
		ctx,
		receivertest.NewNopSettings(metadata.Type),
		&Config{
			Config: sqlquery.Config{
				ControllerConfig: scraperhelper.ControllerConfig{
					CollectionInterval: 10 * time.Millisecond,
				},
				Driver:     "postgres",
				DataSource: "my-datasource",
				Queries: []sqlquery.Query{{
					SQL: "select * from foo",
					Logs: []sqlquery.LogsCfg{{
						BodyColumn: "col1",
					}},
				}},
			},
		},
		consumertest.NewNop(),
	)
	require.NoError(t, err)
	require.NoError(t, receiver.Start(ctx, host))

	select {
	case event := <-statusEvents:
		require.Equal(t, componentstatus.StatusOK, event.Status())
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for status event")
	}

	require.NoError(t, receiver.Shutdown(ctx))
}

// blockingDBClient blocks in QueryRows until the provided context is done,
// then returns the context error. It is used to verify that the configured
// timeout cancels a long-running query.
type blockingDBClient struct{}

func (blockingDBClient) QueryRows(ctx context.Context, _ ...any) ([]sqlquery.StringMap, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestLogsReceiver_Timeout(t *testing.T) {
	createReceiver := createLogsReceiverFunc(fakeDBConnect, func(sqlquery.Db, string, *zap.Logger, sqlquery.TelemetryConfig) sqlquery.DbClient {
		return blockingDBClient{}
	})

	ctx := t.Context()
	statusEvents := make(chan *componentstatus.Event, 10)
	host := &statusReporterHost{
		Host: componenttest.NewNopHost(),
		report: func(event *componentstatus.Event) {
			statusEvents <- event
		},
	}

	receiver, err := createReceiver(
		ctx,
		receivertest.NewNopSettings(metadata.Type),
		&Config{
			Config: sqlquery.Config{
				ControllerConfig: scraperhelper.ControllerConfig{
					CollectionInterval: 10 * time.Millisecond,
					Timeout:            20 * time.Millisecond,
				},
				Driver:     "postgres",
				DataSource: "my-datasource",
				Queries: []sqlquery.Query{{
					SQL: "select * from foo",
					Logs: []sqlquery.LogsCfg{{
						BodyColumn: "col1",
					}},
				}},
			},
		},
		consumertest.NewNop(),
	)
	require.NoError(t, err)
	require.NoError(t, receiver.Start(ctx, host))
	defer func() {
		require.NoError(t, receiver.Shutdown(ctx))
	}()

	// The blocking query never returns on its own, so the only way a status
	// event with an error is produced is if the configured timeout cancels it.
	require.Eventually(t, func() bool {
		select {
		case event := <-statusEvents:
			return event.Status() == componentstatus.StatusRecoverableError &&
				assert.ErrorIs(t, event.Err(), context.DeadlineExceeded)
		default:
			return false
		}
	}, time.Second, 5*time.Millisecond, "expected a recoverable error status caused by the query timeout")
}

// See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52520
func TestLogsQueryReceiver_StoreTrackingValue(t *testing.T) {
	tests := []struct {
		name          string
		rows          []sqlquery.StringMap
		expectedValue string
		expectedErr   string
	}{
		{name: "exact match", rows: []sqlquery.StringMap{{"body": "a", "id": "101"}}, expectedValue: "101"},
		{name: "empty string value", rows: []sqlquery.StringMap{{"body": "a", "id": ""}}, expectedValue: ""},
		{
			name:          "column missing",
			rows:          []sqlquery.StringMap{{"body": "a", "other": "101"}},
			expectedValue: "100",
			expectedErr:   "storeTrackingValue: tracking_column 'id' not found in result set or its value is NULL",
		},
		{
			name:          "column returned in different case",
			rows:          []sqlquery.StringMap{{"body": "a", "Id": "101"}},
			expectedValue: "100",
			expectedErr:   `storeTrackingValue: tracking_column 'id' not found in result set or its value is NULL, column names are case-sensitive and the result set contains ["Id"]`,
		},
		{
			// NULL values are left out of the row.
			name:          "NULL value in last row",
			rows:          []sqlquery.StringMap{{"body": "a", "id": "101"}, {"body": "b"}},
			expectedValue: "101",
			expectedErr:   "storeTrackingValue: tracking_column 'id' not found in result set or its value is NULL",
		},
		{
			name:          "NULL value with a column in different case",
			rows:          []sqlquery.StringMap{{"body": "a", "ID": "999"}},
			expectedValue: "100",
			expectedErr:   `the result set contains ["ID"]`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storageClient := storagetest.NewInMemoryClient(component.KindReceiver, component.NewID(metadata.Type), "")
			queryReceiver := newTrackingTestQueryReceiver(&sqlquery.FakeDBClient{StringMaps: [][]sqlquery.StringMap{tt.rows}}, "100", storageClient)
			require.NoError(t, queryReceiver.start(t.Context()))
			require.NoError(t, storageClient.Set(t.Context(), queryReceiver.trackingValueStorageKey, []byte("100")))

			logs, err := queryReceiver.collect(t.Context())
			if tt.expectedErr != "" {
				assert.ErrorContains(t, err, tt.expectedErr)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, len(tt.rows), logs.LogRecordCount())
			assert.Equal(t, tt.expectedValue, queryReceiver.trackingValue)
			stored, err := storageClient.Get(t.Context(), queryReceiver.trackingValueStorageKey)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedValue, string(stored))
		})
	}
}

func TestLogsQueryReceiver_TrackingAcrossPollsAndRestart(t *testing.T) {
	// 100 historical rows, of which only the last 3 come after the start value.
	client := &trackingTestDBClient{column: "id", rowCount: 100}
	storageDir := t.TempDir()
	storageClient := storagetest.NewFileBackedClient(component.KindReceiver, component.NewID(metadata.Type), "", storageDir)
	queryReceiver := newTrackingTestQueryReceiver(client, "97", storageClient)
	require.NoError(t, queryReceiver.start(t.Context()))

	var bodies []string
	collect := func(expectedCount int, expectedStored string) {
		logs, err := queryReceiver.collect(t.Context())
		require.NoError(t, err)
		require.Equal(t, expectedCount, logs.LogRecordCount())
		records := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
		for i := range records.Len() {
			bodies = append(bodies, records.At(i).Body().Str())
		}
		stored, err := storageClient.Get(t.Context(), queryReceiver.trackingValueStorageKey)
		require.NoError(t, err)
		require.Equal(t, expectedStored, string(stored))
	}

	collect(3, "100")
	collect(0, "100")
	client.rowCount += 2
	collect(2, "102")

	// Restart: the tracking value is read from storage instead of tracking_start_value.
	require.NoError(t, queryReceiver.shutdown(t.Context()))
	require.NoError(t, storageClient.Close(t.Context()))
	storageClient = storagetest.NewFileBackedClient(component.KindReceiver, component.NewID(metadata.Type), "", storageDir)
	queryReceiver = newTrackingTestQueryReceiver(client, "97", storageClient)
	require.NoError(t, queryReceiver.start(t.Context()))
	collect(0, "102")
	client.rowCount++
	collect(1, "103")

	assert.Equal(t, [][]any{{"97"}, {"100"}, {"100"}, {"102"}, {"102"}}, client.args)
	assert.Equal(t, []string{"body 98", "body 99", "body 100", "body 101", "body 102", "body 103"}, bodies)
}

func TestLogsQueryReceiver_TrackingColumnInDifferentCase(t *testing.T) {
	client := &trackingTestDBClient{column: "Id", rowCount: 100}
	storageClient := storagetest.NewInMemoryClient(component.KindReceiver, component.NewID(metadata.Type), "")
	queryReceiver := newTrackingTestQueryReceiver(client, "97", storageClient)
	require.NoError(t, queryReceiver.start(t.Context()))

	for range 3 {
		logs, err := queryReceiver.collect(t.Context())
		assert.ErrorContains(t, err, "tracking_column 'id' not found in result set or its value is NULL")
		assert.Equal(t, 3, logs.LogRecordCount())
	}
	// The query keeps using the start value instead of an empty value that would select all historical rows.
	assert.Equal(t, [][]any{{"97"}, {"97"}, {"97"}}, client.args)
	stored, err := storageClient.Get(t.Context(), queryReceiver.trackingValueStorageKey)
	require.NoError(t, err)
	assert.Nil(t, stored)
}

func TestLogsQueryReceiver_TrackingDisabled(t *testing.T) {
	client := &trackingTestDBClient{column: "id", rowCount: 3}
	storageClient := storagetest.NewInMemoryClient(component.KindReceiver, component.NewID(metadata.Type), "")
	queryReceiver := newTrackingTestQueryReceiver(client, "", storageClient)
	queryReceiver.query.TrackingColumn = ""
	require.NoError(t, queryReceiver.start(t.Context()))

	for range 2 {
		logs, err := queryReceiver.collect(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 3, logs.LogRecordCount())
	}
	assert.Equal(t, [][]any{nil, nil}, client.args)
	stored, err := storageClient.Get(t.Context(), queryReceiver.trackingValueStorageKey)
	require.NoError(t, err)
	assert.Nil(t, stored)
}

func newTrackingTestQueryReceiver(client sqlquery.DbClient, trackingStartValue string, storageClient storage.Client) *logsQueryReceiver {
	return newLogsQueryReceiver(
		"test-query",
		sqlquery.Query{
			SQL:                "select * from logs where id > @p1 order by id",
			TrackingColumn:     "id",
			TrackingStartValue: trackingStartValue,
			Logs:               []sqlquery.LogsCfg{{BodyColumn: "body"}},
		},
		func() (*sql.DB, error) { return nil, nil },
		func(sqlquery.Db, string, *zap.Logger, sqlquery.TelemetryConfig) sqlquery.DbClient { return client },
		zap.NewNop(),
		sqlquery.TelemetryConfig{},
		storageClient,
	)
}

// trackingTestDBClient records the query arguments and returns the rows with an id greater than
// the argument. Like SQL Server comparing an integer column, it treats an empty argument as 0.
type trackingTestDBClient struct {
	column   string
	rowCount int
	args     [][]any
}

func (c *trackingTestDBClient) QueryRows(_ context.Context, args ...any) ([]sqlquery.StringMap, error) {
	c.args = append(c.args, args)
	after := 0
	if len(args) > 0 && args[0] != "" {
		var err error
		if after, err = strconv.Atoi(fmt.Sprint(args[0])); err != nil {
			return nil, err
		}
	}
	var rows []sqlquery.StringMap
	for id := after + 1; id <= c.rowCount; id++ {
		rows = append(rows, sqlquery.StringMap{c.column: strconv.Itoa(id), "body": fmt.Sprintf("body %d", id)})
	}
	return rows, nil
}
