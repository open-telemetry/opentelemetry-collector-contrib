// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package saphanareceiver

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	sapdriver "github.com/SAP/go-hdb/driver"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/saphanareceiver/internal/metadata"
)

type testResultWrapper struct {
	contents [][]sql.NullString
	current  int
}

func (m *testResultWrapper) Next() bool {
	return m.current < len(m.contents)
}

func (m *testResultWrapper) Scan(dest ...any) error {
	for i, output := range dest {
		d, _ := output.(*sql.NullString)
		*d = m.contents[m.current][i]
	}

	m.current++
	return nil
}

func (*testResultWrapper) Close() error {
	return nil
}

type testDBWrapper struct{ mock.Mock }

func (m *testDBWrapper) PingContext(_ context.Context) error {
	args := m.Called()
	return args.Error(0)
}

func (m *testDBWrapper) Close() error {
	args := m.Called()
	return args.Error(0)
}

func (m *testDBWrapper) QueryContext(_ context.Context, query string) (resultWrapper, error) {
	args := m.Called(query)
	result := args.Get(0).(*testResultWrapper)
	err := args.Error(1)
	return result, err
}

func (m *testDBWrapper) mockQueryResult(query string, results [][]*string, err error) {
	var nullableResult [][]sql.NullString
	for _, row := range results {
		var nullableRow []sql.NullString
		for _, field := range row {
			if field == nil {
				nullableRow = append(nullableRow, sql.NullString{Valid: false})
			} else {
				nullableRow = append(nullableRow, sql.NullString{Valid: true, String: *field})
			}
		}

		nullableResult = append(nullableResult, nullableRow)
	}
	resultWrapper := &testResultWrapper{
		contents: nullableResult,
		current:  0,
	}

	m.On("QueryContext", query).Return(resultWrapper, err)
}

type testConnectionFactory struct {
	dbWrapper *testDBWrapper
}

func (m *testConnectionFactory) getConnection(_ driver.Connector) dbWrapper {
	return m.dbWrapper
}

func TestBasicConnectAndClose(t *testing.T) {
	dbWrapper := &testDBWrapper{}
	dbWrapper.On("PingContext").Return(nil)
	dbWrapper.On("Close").Return(nil)

	factory := &testConnectionFactory{dbWrapper}
	client := newSapHanaClient(createDefaultConfig().(*Config), factory)

	require.NoError(t, client.Connect(t.Context()))
	require.NoError(t, client.Close())
}

func TestFailedPing(t *testing.T) {
	dbWrapper := &testDBWrapper{}
	dbWrapper.On("PingContext").Return(errors.New("Could not ping host"))
	dbWrapper.On("Close").Return(nil)

	factory := &testConnectionFactory{dbWrapper}
	client := newSapHanaClient(createDefaultConfig().(*Config), factory)

	require.Error(t, client.Connect(t.Context()))
	require.NoError(t, client.Close())
}

// Records the connector that Connect hands to the connection factory.
type recordingConnectionFactory struct {
	testConnectionFactory
	connector driver.Connector
}

func (m *recordingConnectionFactory) getConnection(c driver.Connector) dbWrapper {
	m.connector = c
	return m.dbWrapper
}

func TestConnectUsesCredentialsVerbatim(t *testing.T) {
	testCases := []struct {
		name     string
		username string
		password string
	}{
		{name: "plain", username: "otel_monitoring_user", password: "Tr0ub4dor3horse"},
		{name: "path delimiter", username: "otel_monitoring_user", password: "Tr0ub4dor/3horse"},
		{name: "query delimiter", username: "otel_monitoring_user", password: "Tr0ub4dor?3horse"},
		{name: "fragment delimiter", username: "otel_monitoring_user", password: "Tr0ub4dor#3horse"},
		{name: "userinfo delimiters", username: "otel:monitoring@user", password: "Tr0ub4dor:3@horse"},
		{name: "percent sequences", username: "otel%41user", password: "Tr0ub4dor%41%zzhorse"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dbWrapper := &testDBWrapper{}
			dbWrapper.On("PingContext").Return(nil)
			dbWrapper.On("Close").Return(nil)

			cfg := createDefaultConfig().(*Config)
			cfg.Username = tc.username
			cfg.Password = configopaque.String(tc.password)

			factory := &recordingConnectionFactory{testConnectionFactory: testConnectionFactory{dbWrapper}}
			client := newSapHanaClient(cfg, factory)

			require.NoError(t, client.Connect(t.Context()))
			require.NoError(t, client.Close())

			connector, ok := factory.connector.(*sapdriver.Connector)
			require.True(t, ok)
			connectorConfig := connector.Config()
			require.Equal(t, cfg.TCPAddrConfig.Endpoint, connectorConfig.Host)
			require.Equal(t, tc.username, connectorConfig.Username)
			require.Equal(t, tc.password, connectorConfig.Password)
		})
	}
}

func TestConnectErrorDoesNotContainCredentials(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.TCPAddrConfig.Endpoint = "localhost:not-a-port"
	cfg.Username = "otel_monitoring_user"
	cfg.Password = "Tr0ub4dor/3#horse"

	client := newSapHanaClient(cfg, &testConnectionFactory{&testDBWrapper{}})

	err := client.Connect(t.Context())
	require.ErrorContains(t, err, "error generating DSN for SAP HANA connection")
	require.NotContains(t, err.Error(), "Tr0ub4dor")
	require.NotContains(t, err.Error(), cfg.Username)
}

func TestSimpleQueryOutput(t *testing.T) {
	dbWrapper := &testDBWrapper{}
	dbWrapper.On("PingContext").Return(nil)
	dbWrapper.On("Close").Return(nil)

	dbWrapper.mockQueryResult("SELECT 1=1", [][]*string{
		{new("my_id"), new("dead"), new("1"), new("8.044")},
		{new("your_id"), new("alive"), new("2"), new("600.1")},
	}, nil)

	client := newSapHanaClient(createDefaultConfig().(*Config), &testConnectionFactory{dbWrapper})
	require.NoError(t, client.Connect(t.Context()))

	query := &monitoringQuery{
		query:               "SELECT 1=1",
		orderedMetricLabels: []string{"id", "state"},
		orderedStats: []queryStat{
			{
				key: "value",
				addMetricFunction: func(*metadata.MetricsBuilder, pcommon.Timestamp, string,
					map[string]string,
				) error {
					// Function is a no-op as it's not required for this test
					return nil
				},
			},
			{
				key: "rate",
				addMetricFunction: func(*metadata.MetricsBuilder, pcommon.Timestamp, string,
					map[string]string,
				) error {
					// Function is a no-op as it's not required for this test
					return nil
				},
			},
		},
	}

	results, err := client.collectDataFromQuery(t.Context(), query)
	require.NoError(t, err)
	require.Equal(t, []map[string]string{
		{
			"id":    "my_id",
			"state": "dead",
			"value": "1",
			"rate":  "8.044",
		},
		{
			"id":    "your_id",
			"state": "alive",
			"value": "2",
			"rate":  "600.1",
		},
	}, results)

	require.NoError(t, client.Close())
}

func TestNullOutput(t *testing.T) {
	dbWrapper := &testDBWrapper{}
	dbWrapper.On("PingContext").Return(nil)
	dbWrapper.On("Close").Return(nil)

	dbWrapper.mockQueryResult("SELECT 1=1", [][]*string{
		{new("my_id"), new("dead"), new("1"), nil},
		{nil, new("live"), new("3"), new("123.123")},
	}, nil)

	client := newSapHanaClient(createDefaultConfig().(*Config), &testConnectionFactory{dbWrapper})
	require.NoError(t, client.Connect(t.Context()))

	query := &monitoringQuery{
		query:               "SELECT 1=1",
		orderedMetricLabels: []string{"id", "state"},
		orderedStats: []queryStat{
			{
				key: "value",
				addMetricFunction: func(*metadata.MetricsBuilder, pcommon.Timestamp, string,
					map[string]string,
				) error {
					// Function is a no-op as it's not required for this test
					return nil
				},
			},
			{
				key: "rate",
				addMetricFunction: func(*metadata.MetricsBuilder, pcommon.Timestamp, string,
					map[string]string,
				) error {
					// Function is a no-op as it's not required for this test
					return nil
				},
			},
		},
	}

	results, err := client.collectDataFromQuery(t.Context(), query)
	// Error expected for second row, but data is also returned
	require.ErrorContains(t, err, "database row NULL value for required metric label id")
	require.Equal(t, []map[string]string{
		{
			"id":    "my_id",
			"state": "dead",
			"value": "1",
		},
	}, results)

	require.NoError(t, client.Close())
}
