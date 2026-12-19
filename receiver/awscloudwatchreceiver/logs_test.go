// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awscloudwatchreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awscloudwatchreceiver"

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
)

func TestStart(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Groups.AutodiscoverConfig = nil

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)

	err := logsRcvr.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	err = logsRcvr.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestInitialLookback(t *testing.T) {
	fixedNow := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	originalNow := nowFunc
	nowFunc = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowFunc = originalNow })

	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			"my-log-group": {},
		},
	}
	cfg.Logs.InitialLookback = time.Hour

	mc := &mockClient{}
	expectedStart := fixedNow.Add(-time.Hour).UnixMilli()
	expectedEnd := fixedNow.UnixMilli()
	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return input.StartTime != nil && *input.StartTime == expectedStart &&
			input.EndTime != nil && *input.EndTime == expectedEnd
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{}, nil)

	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, &consumertest.LogsSink{})
	logsRcvr.client = mc

	require.Equal(t, fixedNow.Add(-time.Hour), logsRcvr.initialStartTime)
	require.NoError(t, logsRcvr.poll(t.Context()))
	mc.AssertExpectations(t)
}

func TestInitialLookbackOverriddenByCheckpoint(t *testing.T) {
	fixedNow := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	originalNow := nowFunc
	nowFunc = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowFunc = originalNow })

	const groupName = "my-log-group"
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			groupName: {},
		},
	}
	cfg.Logs.InitialLookback = time.Hour

	checkpointTime := fixedNow.Add(-30 * time.Minute)

	mc := &mockClient{}
	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return input.StartTime != nil && *input.StartTime == checkpointTime.UnixMilli() &&
			input.EndTime != nil && *input.EndTime == fixedNow.UnixMilli()
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{}, nil)

	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, &consumertest.LogsSink{})
	logsRcvr.client = mc

	mockStorage := newMockStorageClient()
	logsRcvr.cloudwatchCheckpointPersister = newCloudwatchCheckpointPersister(mockStorage, zap.NewNop())
	require.NoError(t, logsRcvr.cloudwatchCheckpointPersister.SetCheckpoint(t.Context(), groupName, checkpointTime.Format(time.RFC3339)))

	require.NoError(t, logsRcvr.poll(t.Context()))
	mc.AssertExpectations(t)
}

func TestInitialLookbackSlidesAcrossPolls(t *testing.T) {
	t1 := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Minute)
	current := t1
	originalNow := nowFunc
	nowFunc = func() time.Time { return current }
	t.Cleanup(func() { nowFunc = originalNow })

	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			"my-log-group": {},
		},
	}
	cfg.Logs.InitialLookback = time.Hour

	mc := &mockClient{}
	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return input.StartTime != nil && *input.StartTime == t1.Add(-time.Hour).UnixMilli() &&
			input.EndTime != nil && *input.EndTime == t1.UnixMilli()
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{}, nil).Once()
	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return input.StartTime != nil && *input.StartTime == t1.UnixMilli() &&
			input.EndTime != nil && *input.EndTime == t2.UnixMilli()
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{}, nil).Once()

	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, &consumertest.LogsSink{})
	logsRcvr.client = mc

	require.NoError(t, logsRcvr.poll(t.Context()))
	current = t2
	require.NoError(t, logsRcvr.poll(t.Context()))
	mc.AssertExpectations(t)
}

func TestPrefixedConfig(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			testLogGroupName: {
				Names: []*string{&testLogStreamName},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	alertRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	alertRcvr.client = defaultMockClient()

	err := alertRcvr.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 2*time.Second, 10*time.Millisecond)

	err = alertRcvr.Shutdown(t.Context())
	require.NoError(t, err)

	logs := sink.AllLogs()[0]
	expected, err := golden.ReadLogs(filepath.Join("testdata", "processed", "prefixed.yaml"))
	require.NoError(t, err)
	require.NoError(t, plogtest.CompareLogs(expected, logs, plogtest.IgnoreObservedTimestamp()))
}

func TestWithAccountId(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			testLogGroupName: {
				Names: []*string{&testLogStreamName},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	alertRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	alertRcvr.client = defaultMockClient()
	alertRcvr.accountID = "111111111111"

	err := alertRcvr.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 2*time.Second, 10*time.Millisecond)

	err = alertRcvr.Shutdown(t.Context())
	require.NoError(t, err)

	logs := sink.AllLogs()[0]
	expected, err := golden.ReadLogs(filepath.Join("testdata", "processed", "prefixed-with-accountid.yaml"))
	require.NoError(t, err)
	require.NoError(t, plogtest.CompareLogs(expected, logs, plogtest.IgnoreObservedTimestamp()))
}

func TestAccountIDLookupDuringSessionInitialization(t *testing.T) {
	for _, tt := range []struct {
		name      string
		status    int
		body      string
		accountID string
	}{
		{
			name:   "STS failure",
			status: http.StatusForbidden,
			body:   `<ErrorResponse><Error><Code>AccessDenied</Code><Message>Access denied</Message></Error></ErrorResponse>`,
		},
		{
			name:      "success",
			status:    http.StatusOK,
			body:      `<GetCallerIdentityResponse><GetCallerIdentityResult><Account>111111111111</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`,
			accountID: "111111111111",
		},
		{
			name:   "missing account",
			status: http.StatusOK,
			body:   `<GetCallerIdentityResponse><GetCallerIdentityResult/></GetCallerIdentityResponse>`,
		},
		{
			name:   "empty account",
			status: http.StatusOK,
			body:   `<GetCallerIdentityResponse><GetCallerIdentityResult><Account/></GetCallerIdentityResult></GetCallerIdentityResponse>`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/xml")
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprint(w, tt.body)
			}))
			t.Cleanup(server.Close)
			t.Setenv("AWS_ENDPOINT_URL_STS", server.URL)
			t.Setenv("AWS_ACCESS_KEY_ID", "test")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret-at-least-14-bytes")
			t.Setenv("AWS_SESSION_TOKEN", "")
			t.Setenv("AWS_PROFILE", "")
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "config"))
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "credentials"))
			t.Setenv("AWS_EC2_METADATA_DISABLED", "true")

			cfg := createDefaultConfig().(*Config)
			cfg.Region = "us-west-1"
			cfg.Logs.Groups = GroupConfig{
				NamedConfigs: map[string]StreamConfig{testLogGroupName: {}},
			}
			sink := &consumertest.LogsSink{}
			logsRcvr := newLogsReceiver(cfg, receiver.Settings{
				TelemetrySettings: component.TelemetrySettings{Logger: zap.NewNop()},
			}, sink)

			require.NoError(t, logsRcvr.ensureSession())
			require.NotNil(t, logsRcvr.client)
			require.Equal(t, int32(1), calls.Load())
			require.Equal(t, tt.accountID, logsRcvr.accountID)
			logsRcvr.client = defaultMockClient()

			for range 2 {
				sink.Reset()
				require.NoError(t, logsRcvr.poll(t.Context()))
				require.Equal(t, 4, sink.LogRecordCount())
				require.Equal(t, int32(1), calls.Load())
				for _, logs := range sink.AllLogs() {
					for i := range logs.ResourceLogs().Len() {
						id, ok := logs.ResourceLogs().At(i).Resource().Attributes().Get("cloud.account.id")
						require.Equal(t, tt.accountID != "", ok)
						require.Equal(t, tt.accountID, id.Str())
					}
				}
			}
		})
	}
}

func TestPrefixedNamedStreamsConfig(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			testLogGroupName: {
				Prefixes: []*string{&testLogStreamPrefix},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	alertRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	alertRcvr.client = defaultMockClient()

	err := alertRcvr.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 2*time.Second, 10*time.Millisecond)

	groupRequests := alertRcvr.groupRequests
	require.Len(t, groupRequests, 1)
	require.Equal(t, "test-log-group-name", groupRequests[0].groupName())

	err = alertRcvr.Shutdown(t.Context())
	require.NoError(t, err)

	logs := sink.AllLogs()[0]
	expected, err := golden.ReadLogs(filepath.Join("testdata", "processed", "prefixed.yaml"))
	require.NoError(t, err)
	require.NoError(t, plogtest.CompareLogs(expected, logs, plogtest.IgnoreObservedTimestamp()))
}

func TestNamedConfigNoStreamFilter(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			testLogGroupName: {},
		},
	}

	sink := &consumertest.LogsSink{}
	alertRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	alertRcvr.client = defaultMockClient()

	err := alertRcvr.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 2*time.Second, 10*time.Millisecond)

	groupRequests := alertRcvr.groupRequests
	require.Len(t, groupRequests, 1)
	require.Equal(t, "test-log-group-name", groupRequests[0].groupName())

	err = alertRcvr.Shutdown(t.Context())
	require.NoError(t, err)

	logs := sink.AllLogs()[0]
	expected, err := golden.ReadLogs(filepath.Join("testdata", "processed", "prefixed.yaml"))
	require.NoError(t, err)
	require.NoError(t, plogtest.CompareLogs(expected, logs, plogtest.IgnoreObservedTimestamp()))
}

func TestDiscovery(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		AutodiscoverConfig: &AutodiscoverConfig{
			Limit: 1,
			Streams: StreamConfig{
				Prefixes: []*string{&testLogStreamPrefix},
				Names:    []*string{&testLogStreamMessage},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	logsRcvr.client = defaultMockClient()

	require.NoError(t, logsRcvr.Start(t.Context(), componenttest.NewNopHost()))
	require.Eventually(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 2*time.Second, 10*time.Millisecond)
	require.Len(t, logsRcvr.groupRequests, 2)
	require.NoError(t, logsRcvr.Shutdown(t.Context()))
}

// Test to ensure that mid collection while streaming results we will
// return early if Shutdown is called
func TestShutdownWhileCollecting(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			testLogGroupName: {
				Names: []*string{&testLogStreamName},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	alertRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	doneChan := make(chan time.Time, 1)
	mc := &mockClient{}
	mc.On("FilterLogEvents", mock.Anything, mock.Anything, mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events:    []types.FilteredLogEvent{},
		NextToken: aws.String("next"),
	}, nil).
		WaitUntil(doneChan)
	alertRcvr.client = mc

	err := alertRcvr.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	require.Never(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 3*time.Second, 10*time.Millisecond)

	close(doneChan)
	require.NoError(t, alertRcvr.Shutdown(t.Context()))
}

func TestAutodiscoverPattern(t *testing.T) {
	mc := &mockClient{}

	mc.On(
		"DescribeLogGroups",
		mock.Anything,
		mock.MatchedBy(func(input *cloudwatchlogs.DescribeLogGroupsInput) bool {
			if input.LogGroupNamePattern != nil && strings.Contains(testLogGroupName, *input.LogGroupNamePattern) {
				return true
			}

			return false
		}),
		mock.Anything,
	).Return(
		&cloudwatchlogs.DescribeLogGroupsOutput{
			LogGroups: []types.LogGroup{
				{
					LogGroupName: &testLogGroupName,
				},
			},
			NextToken: nil,
		}, nil,
	)

	mc.On(
		"DescribeLogGroups",
		mock.Anything,
		mock.MatchedBy(func(input *cloudwatchlogs.DescribeLogGroupsInput) bool {
			fmt.Printf("The log group name pattern %s", *input.LogGroupNamePattern)
			if input.LogGroupNamePattern == nil || !strings.Contains(testLogGroupName, *input.LogGroupNamePattern) {
				return true
			}

			return false
		}),
		mock.Anything,
	).Return(
		&cloudwatchlogs.DescribeLogGroupsOutput{
			LogGroups: []types.LogGroup{},
			NextToken: nil,
		}, nil,
	)

	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Groups = GroupConfig{
		AutodiscoverConfig: &AutodiscoverConfig{
			Limit:   1,
			Pattern: testLogGroupName[2:5],
		},
	}

	sink := &consumertest.LogsSink{}
	alertRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	alertRcvr.client = mc

	grs, err := alertRcvr.discoverGroups(t.Context(), cfg.Logs.Groups.AutodiscoverConfig)
	require.NoError(t, err)
	require.Len(t, grs, 1)

	cfg.Logs.Groups = GroupConfig{
		AutodiscoverConfig: &AutodiscoverConfig{
			Limit:   1,
			Pattern: testLogGroupName[5:] + "-no-matches",
		},
	}

	grs, err = alertRcvr.discoverGroups(t.Context(), cfg.Logs.Groups.AutodiscoverConfig)
	require.NoError(t, err)
	require.Empty(t, grs)
}

func TestAutodiscoverLimit(t *testing.T) {
	mc := &mockClient{}

	logGroups := []types.LogGroup{}
	for i := 0; i <= 100; i++ {
		logGroups = append(logGroups, types.LogGroup{
			LogGroupName: aws.String(fmt.Sprintf("test log group: %d", i)),
		})
	}
	token := "token"
	mc.On("DescribeLogGroups", mock.Anything, mock.Anything, mock.Anything).Return(
		&cloudwatchlogs.DescribeLogGroupsOutput{
			LogGroups: logGroups[:50],
			NextToken: &token,
		}, nil,
	).Once()

	mc.On("DescribeLogGroups", mock.Anything, mock.Anything, mock.Anything).Return(
		&cloudwatchlogs.DescribeLogGroupsOutput{
			LogGroups: logGroups[50:],
			NextToken: nil,
		}, nil,
	)

	numGroups := 100

	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Groups = GroupConfig{
		AutodiscoverConfig: &AutodiscoverConfig{
			Prefix: "/aws/",
			Limit:  numGroups,
		},
	}

	sink := &consumertest.LogsSink{}
	alertRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	alertRcvr.client = mc

	grs, err := alertRcvr.discoverGroups(t.Context(), cfg.Logs.Groups.AutodiscoverConfig)
	require.NoError(t, err)
	require.Len(t, grs, cfg.Logs.Groups.AutodiscoverConfig.Limit)
}

func TestAutodiscoverAccountIdentifiers(t *testing.T) {
	mc := &mockClient{}

	testAccountID := "123456789012"

	mc.On(
		"DescribeLogGroups",
		mock.Anything,
		mock.MatchedBy(func(input *cloudwatchlogs.DescribeLogGroupsInput) bool {
			// Ensure the request includes the expected account ID and that IncludeLinkedAccounts is enabled.
			if input.IncludeLinkedAccounts == nil || !*input.IncludeLinkedAccounts {
				return false
			}
			return slices.Contains(input.AccountIdentifiers, testAccountID)
		}),
		mock.Anything,
	).Return(
		&cloudwatchlogs.DescribeLogGroupsOutput{
			LogGroups: []types.LogGroup{
				{
					LogGroupName: &testLogGroupName,
				},
			},
			NextToken: nil,
		}, nil,
	)

	// Otherwise, return no groups
	mc.On("DescribeLogGroups", mock.Anything, mock.Anything, mock.Anything).Return(
		&cloudwatchlogs.DescribeLogGroupsOutput{
			LogGroups: []types.LogGroup{},
			NextToken: nil,
		}, nil,
	)

	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Groups = GroupConfig{
		AutodiscoverConfig: &AutodiscoverConfig{
			Limit:                 1,
			AccountIdentifiers:    []string{testAccountID},
			IncludeLinkedAccounts: aws.Bool(true),
		},
	}

	sink := &consumertest.LogsSink{}
	alertRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	alertRcvr.client = mc

	grs, err := alertRcvr.discoverGroups(t.Context(), cfg.Logs.Groups.AutodiscoverConfig)
	require.NoError(t, err)
	require.Len(t, grs, 1)
	require.Equal(t, testLogGroupName, grs[0].groupName())
	mc.AssertExpectations(t)

	// Filtering by a different account ID does not return any groups
	cfg.Logs.Groups.AutodiscoverConfig.AccountIdentifiers = []string{"987654321098"}
	grs, err = alertRcvr.discoverGroups(t.Context(), cfg.Logs.Groups.AutodiscoverConfig)
	require.NoError(t, err)
	require.Empty(t, grs)
	mc.AssertExpectations(t)
}

func TestShutdownCheckpointer(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)

	mockStorage := newMockStorageClient()
	logsRcvr.cloudwatchCheckpointPersister = newCloudwatchCheckpointPersister(mockStorage, zap.NewNop())

	err := logsRcvr.Shutdown(t.Context())
	require.NoError(t, err)

	require.Nil(t, mockStorage.cache)
}

func TestShutdownCheckpointerWithError(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)

	// Create a mock storage client that returns an error on Close
	mockStorage := newMockStorageClient()
	mockStorage.forceError = true

	cloudwatchCheckpointPersister := newCloudwatchCheckpointPersister(mockStorage, zap.NewNop())
	logsRcvr.cloudwatchCheckpointPersister = cloudwatchCheckpointPersister

	err := logsRcvr.Shutdown(t.Context())
	require.Error(t, err)
	require.Contains(t, err.Error(), "forced storage error")
}

func TestShutdownWithoutCheckpointer(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)

	// Don't set a checkpointer (should be nil by default)
	require.Nil(t, logsRcvr.cloudwatchCheckpointPersister)

	// Call Shutdown and verify it doesn't error when checkpointer is nil
	err := logsRcvr.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestDeletedLogGroupContinuesPolling(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 100 * time.Millisecond
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			"existing-group": {
				Names: []*string{aws.String("stream1")},
			},
			"deleted-group": {
				Names: []*string{aws.String("stream2")},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	mc := &mockClient{}

	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return *input.LogGroupName == "existing-group"
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events: []types.FilteredLogEvent{
			{
				EventId:       aws.String("event1"),
				LogStreamName: aws.String("stream1"),
				Message:       aws.String("test message"),
				Timestamp:     aws.Int64(time.Now().UnixMilli()),
			},
		},
		NextToken: nil,
	}, nil)

	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return *input.LogGroupName == "deleted-group"
	}), mock.Anything).Return((*cloudwatchlogs.FilterLogEventsOutput)(nil), &types.ResourceNotFoundException{
		Message: aws.String("The specified log group does not exist"),
	})

	logsRcvr.client = mc

	err := logsRcvr.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() > 1
	}, 2*time.Second, 10*time.Millisecond)
	logs := sink.AllLogs()
	require.GreaterOrEqual(t, len(logs), 2)
	require.Equal(t, 1, logs[0].LogRecordCount())

	logRecord := logs[0].ResourceLogs().At(0)
	require.Equal(t, "existing-group", logRecord.Resource().Attributes().AsRaw()["cloudwatch.log.group.name"])

	err = logsRcvr.Shutdown(t.Context())
	require.NoError(t, err)

	// Verify all mock expectations were met
	mc.AssertExpectations(t)
}

func TestDeletedLogGroupDuringAutodiscover(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		AutodiscoverConfig: &AutodiscoverConfig{
			Limit:  3,
			Prefix: "/aws/",
		},
	}

	firstPollDone := make(chan struct{}, 1)

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)

	mc := &mockClient{}

	// First DescribeLogGroups call returns two groups
	mc.On("DescribeLogGroups", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.DescribeLogGroupsInput) bool {
		return input.LogGroupNamePrefix != nil && *input.LogGroupNamePrefix == "/aws/"
	}), mock.Anything).Return(&cloudwatchlogs.DescribeLogGroupsOutput{
		LogGroups: []types.LogGroup{
			{
				LogGroupName: aws.String("/aws/working-group"),
			},
			{
				LogGroupName: aws.String("/aws/delete-group"),
			},
			{
				LogGroupName: aws.String("/aws/third-group"),
			},
		},
		NextToken: nil,
	}, nil).Once()

	// Second DescribeLogGroups call returns working group plus a new group
	mc.On("DescribeLogGroups", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.DescribeLogGroupsInput) bool {
		return input.LogGroupNamePrefix != nil && *input.LogGroupNamePrefix == "/aws/"
	}), mock.Anything).Return(&cloudwatchlogs.DescribeLogGroupsOutput{
		LogGroups: []types.LogGroup{
			{
				LogGroupName: aws.String("/aws/working-group"),
			},
			{
				LogGroupName: aws.String("/aws/third-group"),
			},
		},
		NextToken: nil,
	}, nil).Run(func(_ mock.Arguments) {
		close(firstPollDone)
	})

	// Setup mock for working-group to return normal logs
	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return input.LogGroupName != nil && *input.LogGroupName == "/aws/working-group"
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events: []types.FilteredLogEvent{
			{
				EventId:       aws.String("event1"),
				LogStreamName: aws.String("stream1"),
				Message:       aws.String("test message"),
				Timestamp:     aws.Int64(time.Now().UnixMilli()),
			},
		},
		NextToken: nil,
	}, nil)

	// Setup mock for /aws/delete-group to return ResourceNotFoundException
	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return input.LogGroupName != nil && *input.LogGroupName == "/aws/delete-group"
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events: []types.FilteredLogEvent{
			{
				EventId:       aws.String("event1"),
				LogStreamName: aws.String("stream1"),
				Message:       aws.String("test message"),
				Timestamp:     aws.Int64(time.Now().UnixMilli()),
			},
		},
		NextToken: aws.String("next"),
	}, nil).Once()

	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return input.LogGroupName != nil && *input.LogGroupName == "/aws/delete-group" && input.NextToken != nil && *input.NextToken == "next"
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{}, &types.ResourceNotFoundException{
		Message: aws.String("The specified log group does not exist"),
	}).Once()

	// Setup mock for /aws/working-group or /aws/third-group to return normal logs
	mc.On("FilterLogEvents",
		mock.Anything,
		mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
			return input.LogGroupName != nil && (*input.LogGroupName == "/aws/working-group" || *input.LogGroupName == "/aws/third-group")
		}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events: []types.FilteredLogEvent{
			{
				EventId:       aws.String("event2"),
				LogStreamName: aws.String("stream2"),
				Message:       aws.String("test message from group"),
				Timestamp:     aws.Int64(time.Now().UnixMilli()),
			},
		},
		NextToken: nil,
	}, nil)

	logsRcvr.client = mc

	err := logsRcvr.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	// Wait for first poll to complete
	require.Eventually(t, func() bool {
		select {
		case <-firstPollDone:
			return true
		default:
			return false
		}
	}, 15*time.Second, 10*time.Millisecond)

	err = logsRcvr.Shutdown(t.Context())
	require.NoError(t, err)

	groupNames := make([]string, 0, len(logsRcvr.groupRequests))
	for _, gr := range logsRcvr.groupRequests {
		groupNames = append(groupNames, gr.groupName())
	}
	require.ElementsMatch(t, []string{"/aws/working-group", "/aws/third-group"}, groupNames)
	logs := sink.AllLogs()
	require.GreaterOrEqual(t, len(logs), 3)

	firstWorkingGroupLog := logs[0].ResourceLogs().At(0)
	require.Equal(t, "/aws/working-group", firstWorkingGroupLog.Resource().Attributes().AsRaw()["cloudwatch.log.group.name"])
	require.Equal(t, 1, firstWorkingGroupLog.ScopeLogs().Len())

	secondWorkingGroupLog := logs[1].ResourceLogs().At(0)
	require.Equal(t, "/aws/delete-group", secondWorkingGroupLog.Resource().Attributes().AsRaw()["cloudwatch.log.group.name"])
	require.Equal(t, 1, secondWorkingGroupLog.ScopeLogs().Len())

	thirdWorkingGroupLog := logs[2].ResourceLogs().At(0)
	require.Equal(t, "/aws/third-group", thirdWorkingGroupLog.Resource().Attributes().AsRaw()["cloudwatch.log.group.name"])
	require.Equal(t, 1, thirdWorkingGroupLog.ScopeLogs().Len())

	mc.AssertExpectations(t)
}

func TestPollForLogsSetsCheckpointLastMessage(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			testLogGroupName: {
				Names: []*string{&testLogStreamName},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	mc := mockClient{}

	// add 1 millisecond to the returned timestamp
	expectedTimestamp := time.Date(2020, 1, 1, 0, 0, 0, 1000000, time.UTC)

	mc.On("FilterLogEvents", mock.Anything, mock.Anything, mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events: []types.FilteredLogEvent{
			{
				EventId:       aws.String("event1"),
				LogStreamName: aws.String("stream1"),
				Message:       aws.String("test message"),
				Timestamp:     aws.Int64(time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()),
			},
			{
				EventId:       aws.String("event2"),
				LogStreamName: aws.String("stream2"),
				Message:       aws.String("test message 2"),
				Timestamp:     aws.Int64(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()),
			},
		},
		NextToken: nil,
	}, nil)

	logsRcvr.client = &mc
	requiredTime, _ := logsRcvr.pollForLogs(
		t.Context(),
		&streamNames{},
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
	)

	require.Equal(t, expectedTimestamp.UnixMilli(), requiredTime.UnixMilli())
}

func TestPollForLogsSetsCheckpointNoData(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			testLogGroupName: {
				Names: []*string{&testLogStreamName},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	mc := mockClient{}

	// if no logs found, should return passed endTime
	expectedTimestamp := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)

	mc.On("FilterLogEvents", mock.Anything, mock.Anything, mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events:    []types.FilteredLogEvent{},
		NextToken: nil,
	}, nil)

	logsRcvr.client = &mc
	requiredTime, _ := logsRcvr.pollForLogs(
		t.Context(),
		&streamNames{},
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC),
	)

	require.Equal(t, expectedTimestamp.UnixMilli(), requiredTime.UnixMilli())
}

func TestPollForLogsEmptyPaginatedPagePreservesCheckpoint(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			testLogGroupName: {
				Names: []*string{&testLogStreamName},
			},
		},
	}

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)
	mc := mockClient{}

	lastEventTime := time.Date(2020, 1, 1, 0, 0, 30, 0, time.UTC)
	startTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	endTime := time.Date(2020, 1, 1, 0, 1, 0, 0, time.UTC)
	expectedNextStartTime := lastEventTime.Add(1 * time.Millisecond)

	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(
		func(input *cloudwatchlogs.FilterLogEventsInput) bool {
			return input.NextToken == nil
		},
	), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events: []types.FilteredLogEvent{
			{
				EventId:       aws.String("event1"),
				LogStreamName: aws.String("stream1"),
				Message:       aws.String("test message"),
				Timestamp:     aws.Int64(lastEventTime.UnixMilli()),
			},
		},
		NextToken: aws.String("next-page-token"),
	}, nil).Once()

	// Paginated follow-up returns empty events despite the prior NextToken.
	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(
		func(input *cloudwatchlogs.FilterLogEventsInput) bool {
			return input.NextToken != nil && *input.NextToken == "next-page-token"
		},
	), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events:    []types.FilteredLogEvent{},
		NextToken: nil,
	}, nil).Once()

	logsRcvr.client = &mc
	gotNextStartTime, err := logsRcvr.pollForLogs(
		t.Context(),
		&streamNames{group: testLogGroupName, names: []*string{&testLogStreamName}},
		startTime,
		endTime,
	)
	require.NoError(t, err)

	require.Equal(t, expectedNextStartTime.UnixMilli(), gotNextStartTime.UnixMilli(),
		"empty paginated page must not overwrite the last-seen event timestamp")
	mc.AssertExpectations(t)
}

func TestPollSetsGroupNextStartTimes(t *testing.T) {
	logGroup1 := "log-group-1"
	logGroup2 := "log-group-2"

	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.PollInterval = 1 * time.Second
	cfg.Logs.Groups = GroupConfig{
		NamedConfigs: map[string]StreamConfig{
			logGroup1: {},
			logGroup2: {},
		},
	}

	sink := &consumertest.LogsSink{}
	logsRcvr := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zap.NewNop(),
		},
	}, sink)

	// Set up initial start times
	initialTime1 := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	initialTime2 := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	logsRcvr.groupNextStartTimes = map[string]time.Time{
		logGroup1: initialTime1,
		logGroup2: initialTime2,
	}

	mc := mockClient{}

	// Set up expected return values for each log group
	expectedTime1 := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	expectedTime2 := time.Date(2020, 1, 2, 12, 0, 0, 0, time.UTC)

	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return *input.LogGroupName == logGroup1
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events: []types.FilteredLogEvent{
			{
				EventId:       aws.String("event1"),
				LogStreamName: aws.String("stream1"),
				Message:       aws.String("test message"),
				Timestamp:     aws.Int64(expectedTime1.Add(-1 * time.Millisecond).UnixMilli()),
			},
		},
		NextToken: nil,
	}, nil)

	mc.On("FilterLogEvents", mock.Anything, mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return *input.LogGroupName == logGroup2
	}), mock.Anything).Return(&cloudwatchlogs.FilterLogEventsOutput{
		Events: []types.FilteredLogEvent{
			{
				EventId:       aws.String("event2"),
				LogStreamName: aws.String("stream2"),
				Message:       aws.String("test message"),
				Timestamp:     aws.Int64(expectedTime2.Add(-1 * time.Millisecond).UnixMilli()),
			},
		},
		NextToken: nil,
	}, nil)

	logsRcvr.client = &mc

	err := logsRcvr.poll(t.Context())

	// Verify no errors
	require.NoError(t, err)

	require.Equal(t, expectedTime1.UnixMilli(), logsRcvr.groupNextStartTimes[logGroup1].UnixMilli())
	require.Equal(t, expectedTime2.UnixMilli(), logsRcvr.groupNextStartTimes[logGroup2].UnixMilli())

	mc.AssertExpectations(t)
}

func defaultMockClient() client {
	mc := &mockClient{}
	mc.On("DescribeLogGroups", mock.Anything, mock.Anything, mock.Anything).Return(
		&cloudwatchlogs.DescribeLogGroupsOutput{
			LogGroups: []types.LogGroup{
				{
					LogGroupName: &testLogGroupName,
				},
			},
			NextToken: nil,
		}, nil,
	)
	mc.On("FilterLogEvents", mock.Anything, mock.Anything, mock.Anything).Return(
		&cloudwatchlogs.FilterLogEventsOutput{
			Events: []types.FilteredLogEvent{
				{
					EventId:       &testEventIDs[0],
					IngestionTime: aws.Int64(testIngestionTime),
					LogStreamName: aws.String(testLogStreamName),
					Message:       aws.String(testLogStreamMessage),
					Timestamp:     aws.Int64(testTimeStamp),
				},
				{
					EventId:       &testEventIDs[1],
					IngestionTime: aws.Int64(testIngestionTime),
					LogStreamName: aws.String(testLogStreamName),
					Message:       aws.String(testLogStreamMessage),
					Timestamp:     aws.Int64(testTimeStamp),
				},
				{
					EventId:       &testEventIDs[2],
					IngestionTime: aws.Int64(testIngestionTime),
					LogStreamName: aws.String(testLogStreamName2),
					Message:       aws.String(testLogStreamMessage),
					Timestamp:     aws.Int64(testTimeStamp),
				},
				{
					EventId:       &testEventIDs[3],
					IngestionTime: aws.Int64(testIngestionTime),
					LogStreamName: aws.String(testLogStreamName2),
					Message:       aws.String(testLogStreamMessage),
					Timestamp:     aws.Int64(testTimeStamp),
				},
			},
			NextToken: nil,
		}, nil,
	)
	return mc
}

var (
	testLogGroupName    = "test-log-group-name"
	testLogStreamName   = "test-log-stream-name"
	testLogStreamName2  = "test-log-stream-name-2"
	testLogStreamPrefix = "test-log-stream"
	testEventIDs        = []string{
		"37134448277055698880077365577645869800162629528367333379",
		"37134448277055698880077365577645869800162629528367333380",
		"37134448277055698880077365577645869800162629528367333381",
		"37134448277055698880077365577645869800162629528367333382",
	}
	testIngestionTime    = int64(1665166252124)
	testTimeStamp        = int64(1665166251014)
	testLogStreamMessage = `"time=\"2022-10-07T18:10:46Z\" level=info msg=\"access granted\" arn=\"arn:aws:iam::892146088969:role/AWSWesleyClusterManagerLambda-NodeManagerRole-16UPVDKA1KBGI\" client=\"127.0.0.1:50252\" groups=\"[]\" method=POST path=/authenticate uid=\"aws-iam-authenticator:892146088969:AROA47OAM7QE2NWPDFDCW\" username=\"eks:node-manager\""`
)

type mockClient struct {
	mock.Mock
}

func (mc *mockClient) DescribeLogGroups(ctx context.Context, input *cloudwatchlogs.DescribeLogGroupsInput, opts ...func(options *cloudwatchlogs.Options)) (*cloudwatchlogs.DescribeLogGroupsOutput, error) {
	args := mc.Called(ctx, input, opts)
	return args.Get(0).(*cloudwatchlogs.DescribeLogGroupsOutput), args.Error(1)
}

func (mc *mockClient) ListLogGroups(ctx context.Context, input *cloudwatchlogs.ListLogGroupsInput, opts ...func(options *cloudwatchlogs.Options)) (*cloudwatchlogs.ListLogGroupsOutput, error) {
	args := mc.Called(ctx, input, opts)
	return args.Get(0).(*cloudwatchlogs.ListLogGroupsOutput), args.Error(1)
}

func (mc *mockClient) FilterLogEvents(ctx context.Context, input *cloudwatchlogs.FilterLogEventsInput, opts ...func(options *cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error) {
	args := mc.Called(ctx, input, opts)
	return args.Get(0).(*cloudwatchlogs.FilterLogEventsOutput), args.Error(1)
}

func newDelayTestReceiver(delay time.Duration, start time.Time, mc *mockClient) (*logsReceiver, *consumertest.LogsSink) {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Delay = delay
	cfg.Logs.Groups = GroupConfig{NamedConfigs: map[string]StreamConfig{"group": {}}}
	sink := &consumertest.LogsSink{}
	r := newLogsReceiver(cfg, receiver.Settings{TelemetrySettings: component.TelemetrySettings{Logger: zap.NewNop()}}, sink)
	r.initialStartTime = start
	r.client = mc
	return r, sink
}

func windowIs(start, end time.Time) any {
	return mock.MatchedBy(func(input *cloudwatchlogs.FilterLogEventsInput) bool {
		return aws.ToInt64(input.StartTime) == start.UnixMilli() && aws.ToInt64(input.EndTime) == end.UnixMilli()
	})
}

func TestLogsDelayReadsLateIngestedEvent(t *testing.T) {
	originalNow := nowFunc
	t.Cleanup(func() { nowFunc = originalNow })

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// The event is timestamped 2s before the first poll but only becomes visible to
	// FilterLogEvents 10s after it, so the first poll cannot return it.
	eventTime := base.Add(58 * time.Second)
	late := &cloudwatchlogs.FilterLogEventsOutput{Events: []types.FilteredLogEvent{{
		EventId:       aws.String("late"),
		LogStreamName: aws.String("stream"),
		Message:       aws.String("late event"),
		Timestamp:     aws.Int64(eventTime.UnixMilli()),
	}}}
	empty := &cloudwatchlogs.FilterLogEventsOutput{}
	first, second := base.Add(time.Minute), base.Add(2*time.Minute)

	t.Run("no delay skips the event", func(t *testing.T) {
		mc := &mockClient{}
		// The second window starts after the event timestamp, so the event is never read.
		mc.On("FilterLogEvents", mock.Anything, windowIs(base, first), mock.Anything).Return(empty, nil).Once()
		mc.On("FilterLogEvents", mock.Anything, windowIs(first, second), mock.Anything).Return(empty, nil).Once()
		r, sink := newDelayTestReceiver(0, base, mc)

		for _, now := range []time.Time{first, second} {
			nowFunc = func() time.Time { return now }
			require.NoError(t, r.poll(t.Context()))
		}
		mc.AssertExpectations(t)
		require.Equal(t, 0, sink.LogRecordCount())
	})

	t.Run("delay reads the event", func(t *testing.T) {
		delay := 30 * time.Second
		mc := &mockClient{}
		// The first window ends before the event; the second covers it after it became visible.
		mc.On("FilterLogEvents", mock.Anything, windowIs(base, first.Add(-delay)), mock.Anything).Return(empty, nil).Once()
		mc.On("FilterLogEvents", mock.Anything, windowIs(first.Add(-delay), second.Add(-delay)), mock.Anything).Return(late, nil).Once()
		r, sink := newDelayTestReceiver(delay, base, mc)

		for _, now := range []time.Time{first, second} {
			nowFunc = func() time.Time { return now }
			require.NoError(t, r.poll(t.Context()))
		}
		mc.AssertExpectations(t)
		require.Equal(t, 1, sink.LogRecordCount())
	})
}

func TestLogsDelayShiftsWindowEnd(t *testing.T) {
	originalNow := nowFunc
	t.Cleanup(func() { nowFunc = originalNow })

	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	start := now.Add(-time.Hour)

	for _, delay := range []time.Duration{0, 90 * time.Second} {
		mc := &mockClient{}
		mc.On("FilterLogEvents", mock.Anything, windowIs(start, now.Add(-delay)), mock.Anything).
			Return(&cloudwatchlogs.FilterLogEventsOutput{}, nil).Once()
		r, _ := newDelayTestReceiver(delay, start, mc)

		require.NoError(t, r.poll(t.Context()))
		mc.AssertExpectations(t)
		// An empty window advances the start to the window end, not to now.
		require.Equal(t, now.Add(-delay), r.groupNextStartTimes["group"])
	}
}

func TestLogsDelaySkipsEmptyWindow(t *testing.T) {
	originalNow := nowFunc
	t.Cleanup(func() { nowFunc = originalNow })

	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	delay := time.Minute

	for name, start := range map[string]time.Time{
		"window end before start": now.Add(-10 * time.Second),
		"window end equals start": now.Add(-delay),
	} {
		t.Run(name, func(t *testing.T) {
			mc := &mockClient{}
			r, _ := newDelayTestReceiver(delay, start, mc)

			require.NoError(t, r.poll(t.Context()))
			mc.AssertNotCalled(t, "FilterLogEvents", mock.Anything, mock.Anything, mock.Anything)
			require.Equal(t, start, r.groupNextStartTimes["group"])
		})
	}
}

func newTagDiscoveryReceiver(mc *mockClient, auto *AutodiscoverConfig) *logsReceiver {
	cfg := createDefaultConfig().(*Config)
	cfg.Region = "us-west-1"
	cfg.Logs.Groups = GroupConfig{AutodiscoverConfig: auto}
	r := newLogsReceiver(cfg, receiver.Settings{
		TelemetrySettings: component.TelemetrySettings{Logger: zap.NewNop()},
	}, &consumertest.LogsSink{})
	r.client = mc
	return r
}

func TestAutodiscoverByTag(t *testing.T) {
	mc := &mockClient{}
	mc.On("ListLogGroups", mock.Anything, mock.MatchedBy(func(in *cloudwatchlogs.ListLogGroupsInput) bool {
		return reflect.DeepEqual(in.LogGroupTags, []types.TagFilter{
			{Key: aws.String("env"), Values: []string{"prod", "staging"}},
			{Key: aws.String("team")},
		}) && in.Limit != nil && *in.Limit == 10 && in.NextToken == nil &&
			in.IncludeLinkedAccounts != nil && *in.IncludeLinkedAccounts &&
			slices.Contains(in.AccountIdentifiers, "123456789012")
	}), mock.Anything).Return(&cloudwatchlogs.ListLogGroupsOutput{
		LogGroups: []types.LogGroupSummary{{LogGroupName: aws.String("/a")}, {LogGroupName: aws.String("/b")}},
	}, nil)

	auto := &AutodiscoverConfig{
		Limit:                 10,
		AccountIdentifiers:    []string{"123456789012"},
		IncludeLinkedAccounts: aws.Bool(true),
		Tags:                  map[string][]string{"team": nil, "env": {"prod", "staging"}},
	}
	r := newTagDiscoveryReceiver(mc, auto)

	grs, err := r.discoverGroupsByTag(t.Context(), auto)
	require.NoError(t, err)
	require.Len(t, grs, 2)
	require.Equal(t, "/a", grs[0].groupName())
	require.Equal(t, "/b", grs[1].groupName())
	mc.AssertExpectations(t)
	mc.AssertNotCalled(t, "DescribeLogGroups", mock.Anything, mock.Anything, mock.Anything)
}

func TestAutodiscoverByTagPaginationAndLimit(t *testing.T) {
	mc := &mockClient{}
	mc.On("ListLogGroups", mock.Anything, mock.MatchedBy(func(in *cloudwatchlogs.ListLogGroupsInput) bool {
		return in.NextToken == nil && *in.Limit == 3
	}), mock.Anything).Return(&cloudwatchlogs.ListLogGroupsOutput{
		LogGroups: []types.LogGroupSummary{{LogGroupName: aws.String("/1")}, {LogGroupName: aws.String("/2")}},
		NextToken: aws.String("t1"),
	}, nil).Once()
	mc.On("ListLogGroups", mock.Anything, mock.MatchedBy(func(in *cloudwatchlogs.ListLogGroupsInput) bool {
		return in.NextToken != nil && *in.NextToken == "t1" && *in.Limit == 1
	}), mock.Anything).Return(&cloudwatchlogs.ListLogGroupsOutput{
		LogGroups: []types.LogGroupSummary{{LogGroupName: aws.String("/3")}, {LogGroupName: aws.String("/4")}},
		NextToken: aws.String("t2"),
	}, nil).Once()

	auto := &AutodiscoverConfig{Limit: 3, Tags: map[string][]string{"env": {"prod"}}}
	r := newTagDiscoveryReceiver(mc, auto)

	grs, err := r.discoverGroupsByTag(t.Context(), auto)
	require.NoError(t, err)
	require.Len(t, grs, 3)
	mc.AssertExpectations(t)
}

func TestAutodiscoverByTagPageSizeCapped(t *testing.T) {
	mc := &mockClient{}
	mc.On("ListLogGroups", mock.Anything, mock.MatchedBy(func(in *cloudwatchlogs.ListLogGroupsInput) bool {
		return *in.Limit == maxListLogGroupsPerPage
	}), mock.Anything).Return(&cloudwatchlogs.ListLogGroupsOutput{}, nil)

	auto := &AutodiscoverConfig{Limit: 5000, Tags: map[string][]string{"env": nil}}
	r := newTagDiscoveryReceiver(mc, auto)
	grs, err := r.discoverGroupsByTag(t.Context(), auto)
	require.NoError(t, err)
	require.Empty(t, grs)
	mc.AssertExpectations(t)
}

func TestAutodiscoverByTagStreams(t *testing.T) {
	mc := &mockClient{}
	mc.On("ListLogGroups", mock.Anything, mock.Anything, mock.Anything).Return(&cloudwatchlogs.ListLogGroupsOutput{
		LogGroups: []types.LogGroupSummary{{LogGroupName: aws.String("/a")}},
	}, nil)

	auto := &AutodiscoverConfig{
		Limit: 5,
		Tags:  map[string][]string{"env": nil},
		Streams: StreamConfig{
			Prefixes: []*string{aws.String("p1"), aws.String("p2")},
			Names:    []*string{aws.String("n1")},
		},
	}
	r := newTagDiscoveryReceiver(mc, auto)
	grs, err := r.discoverGroupsByTag(t.Context(), auto)
	require.NoError(t, err)
	require.Len(t, grs, 3)
	require.IsType(t, &streamPrefix{}, grs[0])
	require.IsType(t, &streamPrefix{}, grs[1])
	require.IsType(t, &streamNames{}, grs[2])
	require.Equal(t, []*string{aws.String("n1")}, grs[2].(*streamNames).names)
}

func TestAutodiscoverByTagError(t *testing.T) {
	mc := &mockClient{}
	mc.On("ListLogGroups", mock.Anything, mock.Anything, mock.Anything).
		Return(&cloudwatchlogs.ListLogGroupsOutput{}, errors.New("boom"))
	auto := &AutodiscoverConfig{Limit: 5, Tags: map[string][]string{"env": nil}}
	r := newTagDiscoveryReceiver(mc, auto)
	_, err := r.discoverGroupsByTag(t.Context(), auto)
	require.ErrorContains(t, err, "boom")
}

func TestStartPollingDispatchesOnTags(t *testing.T) {
	for _, withTags := range []bool{true, false} {
		mc := &mockClient{}
		var called atomic.Bool
		auto := &AutodiscoverConfig{Limit: 5}
		if withTags {
			auto.Tags = map[string][]string{"env": nil}
			mc.On("ListLogGroups", mock.Anything, mock.Anything, mock.Anything).
				Run(func(mock.Arguments) { called.Store(true) }).
				Return(&cloudwatchlogs.ListLogGroupsOutput{}, nil)
		} else {
			mc.On("DescribeLogGroups", mock.Anything, mock.Anything, mock.Anything).
				Run(func(mock.Arguments) { called.Store(true) }).
				Return(&cloudwatchlogs.DescribeLogGroupsOutput{}, nil)
		}
		r := newTagDiscoveryReceiver(mc, auto)
		r.autodiscover = auto
		r.pollInterval = 10 * time.Millisecond
		ctx, cancel := context.WithCancel(t.Context())
		r.wg.Add(1)
		go r.startPolling(ctx)
		require.Eventually(t, called.Load, 2*time.Second, 5*time.Millisecond)
		cancel()
		r.wg.Wait()
		if withTags {
			mc.AssertNotCalled(t, "DescribeLogGroups", mock.Anything, mock.Anything, mock.Anything)
		} else {
			mc.AssertNotCalled(t, "ListLogGroups", mock.Anything, mock.Anything, mock.Anything)
		}
	}
}
