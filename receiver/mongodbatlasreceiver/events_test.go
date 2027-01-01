// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbatlasreceiver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/atlas/mongodbatlas"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbatlasreceiver/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbatlasreceiver/internal/metadata"
)

func TestStartAndShutdown(t *testing.T) {
	cases := []struct {
		desc                string
		getConfig           func() *Config
		expectedStartErr    error
		expectedShutdownErr error
	}{
		{
			desc: "valid config",
			getConfig: func() *Config {
				cfg := createDefaultConfig().(*Config)
				cfg.Events = configoptional.Some(EventsConfig{
					Projects: []*ProjectConfig{
						{
							Name: testProjectName,
						},
					},
					PollInterval: time.Minute,
				})
				return cfg
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			sink := &consumertest.LogsSink{}
			r, e := newEventsReceiver(receivertest.NewNopSettings(metadata.Type), tc.getConfig(), sink)
			require.NoError(t, e)
			err := r.Start(t.Context(), componenttest.NewNopHost(), storage.NewNopClient())
			if tc.expectedStartErr != nil {
				require.ErrorContains(t, err, tc.expectedStartErr.Error())
			} else {
				require.NoError(t, err)
			}
			err = r.Shutdown(t.Context())
			if tc.expectedShutdownErr != nil {
				require.ErrorContains(t, err, tc.expectedShutdownErr.Error())
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestContextDone(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Events = configoptional.Some(EventsConfig{
		Projects: []*ProjectConfig{
			{
				Name: testProjectName,
			},
		},
	})
	sink := &consumertest.LogsSink{}
	r, er := newEventsReceiver(receivertest.NewNopSettings(metadata.Type), cfg, sink)
	if er != nil {
		t.Fatalf("failed to create receiver: %v", er)
	}
	r.pollInterval = 500 * time.Millisecond
	mClient := &mockEventsClient{}
	mClient.setupMock(t)
	r.client = mClient

	ctx, cancel := context.WithCancel(t.Context())
	err := r.Start(ctx, componenttest.NewNopHost(), storage.NewNopClient())
	require.NoError(t, err)
	cancel()

	require.Never(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 2*time.Second, 500*time.Millisecond)

	err = r.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestPoll(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Events = configoptional.Some(EventsConfig{
		Projects: []*ProjectConfig{
			{
				Name: testProjectName,
			},
		},
		Organizations: []*OrgConfig{
			{
				ID: testOrgID,
			},
		},
		PollInterval: time.Second,
	})

	sink := &consumertest.LogsSink{}
	r, e := newEventsReceiver(receivertest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, e)
	mClient := &mockEventsClient{}
	mClient.setupMock(t)
	r.client = mClient

	err := r.Start(t.Context(), componenttest.NewNopHost(), storage.NewNopClient())
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 5*time.Second, 1*time.Second)

	err = r.Shutdown(t.Context())
	require.NoError(t, err)

	expectedProjectLogs, err := golden.ReadLogs(filepath.Join("testdata", "events", "golden", "project-events.yaml"))
	require.NoError(t, err)

	expectedOrgLogs, err := golden.ReadLogs(filepath.Join("testdata", "events", "golden", "org-events.yaml"))
	require.NoError(t, err)

	projectLogs := sink.AllLogs()[0]
	require.NoError(t, plogtest.CompareLogs(expectedProjectLogs, projectLogs, plogtest.IgnoreObservedTimestamp()))

	orgLogs := sink.AllLogs()[1]
	require.NoError(t, plogtest.CompareLogs(expectedOrgLogs, orgLogs, plogtest.IgnoreObservedTimestamp()))
}

func TestProjectGetFailure(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Events = configoptional.Some(EventsConfig{
		Projects: []*ProjectConfig{
			{
				Name: "fake-project",
			},
		},
		Organizations: []*OrgConfig{
			{
				ID: "fake-org",
			},
		},
		PollInterval: time.Second,
	})

	sink := &consumertest.LogsSink{}
	r, e := newEventsReceiver(receivertest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, e)
	mClient := &mockEventsClient{}
	mClient.On("GetProject", mock.Anything, "fake-project").Return(nil, fmt.Errorf("unable to get project: %d", http.StatusUnauthorized))
	mClient.On("GetOrganization", mock.Anything, "fake-org").Return(nil, fmt.Errorf("unable to get org: %d", http.StatusUnauthorized))
	mClient.setupMock(t)
	r.client = mClient

	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost(), storage.NewNopClient()))
	require.Never(t, func() bool {
		return sink.LogRecordCount() > 0
	}, 2*time.Second, 500*time.Millisecond)
	require.NoError(t, r.Shutdown(t.Context()))
}

func newCheckpointTestReceiver(t *testing.T, projectName string, consumerErr error) *eventsReceiver {
	t.Helper()
	cfg := createDefaultConfig().(*Config)
	cfg.Events = configoptional.Some(EventsConfig{
		Projects:      []*ProjectConfig{{Name: projectName}},
		Organizations: []*OrgConfig{{ID: testOrgID}},
		PollInterval:  time.Minute,
	})
	var sink consumer.Logs = &consumertest.LogsSink{}
	if consumerErr != nil {
		sink = consumertest.NewErr(consumerErr)
	}
	r, err := newEventsReceiver(receivertest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)
	return r
}

// Each project and organization has its own checkpoint, which only moves forward when its events were fetched and
// delivered. A failed poll is retried from the same start time without holding back the others.
func TestPollEventsCheckpoint(t *testing.T) {
	retryable := errors.New("temporary failure")
	for name, tc := range map[string]struct {
		projectEventsErr   error
		orgEventsErr       error
		consumerErr        error
		wantProjectAdvance bool
		wantOrgAdvance     bool
		wantErr            bool
	}{
		"success":                   {wantProjectAdvance: true, wantOrgAdvance: true},
		"project events error":      {projectEventsErr: retryable, wantOrgAdvance: true, wantErr: true},
		"organization events error": {orgEventsErr: retryable, wantProjectAdvance: true, wantErr: true},
		"consumer error":            {consumerErr: retryable, wantErr: true},
		"permanent consumer error": {
			consumerErr: consumererror.NewPermanent(retryable), wantProjectAdvance: true, wantOrgAdvance: true, wantErr: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCheckpointTestReceiver(t, testProjectName, tc.consumerErr)
			mClient := &mockEventsClient{}
			mClient.setupGetProject()
			mClient.setupGetOrganization()
			mClient.On("GetProjectEvents", mock.Anything, mock.Anything, mock.Anything).Return(mClient.loadTestEvents(t, "project-events.json"), false, tc.projectEventsErr)
			mClient.On("GetOrganizationEvents", mock.Anything, mock.Anything, mock.Anything).Return(mClient.loadTestEvents(t, "org-events.json"), false, tc.orgEventsErr)
			r.client = mClient

			start := time.Now().Add(-time.Hour)
			r.record = &eventRecord{
				ProjectNextStartTimes: map[string]time.Time{testProjectID: start},
				OrgNextStartTimes:     map[string]time.Time{testOrgID: start},
			}

			err := r.pollEvents(t.Context())
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assertCheckpoint(t, start, r.record.ProjectNextStartTimes[testProjectID], tc.wantProjectAdvance, "project")
			assertCheckpoint(t, start, r.record.OrgNextStartTimes[testOrgID], tc.wantOrgAdvance, "organization")
		})
	}
}

func assertCheckpoint(t *testing.T, start, got time.Time, wantAdvance bool, what string) {
	t.Helper()
	if wantAdvance {
		require.True(t, got.After(start), "the %s checkpoint moves forward", what)
	} else {
		require.Equal(t, start, got, "the next poll of the %s starts from the same time", what)
	}
}

// The organizations are still polled when a project cannot be retrieved.
func TestPollEventsProjectGetFailureDoesNotHoldBackOrganizations(t *testing.T) {
	r := newCheckpointTestReceiver(t, "fake-project", nil)
	mClient := &mockEventsClient{}
	mClient.On("GetProject", mock.Anything, "fake-project").Return(nil, errors.New("unable to get project"))
	mClient.setupGetOrganization()
	mClient.On("GetOrganizationEvents", mock.Anything, mock.Anything, mock.Anything).Return(mClient.loadTestEvents(t, "org-events.json"), false, nil)
	r.client = mClient
	r.record = &eventRecord{}

	require.Error(t, r.pollEvents(t.Context()))
	require.Contains(t, r.record.OrgNextStartTimes, testOrgID)
}

// A checkpoint written by an earlier version, which was shared by all projects and organizations, is used as the start
// time of the projects and organizations that have no checkpoint of their own yet.
func TestPollEventsLegacyCheckpoint(t *testing.T) {
	r := newCheckpointTestReceiver(t, testProjectName, nil)
	legacy := time.Now().Add(-time.Hour)
	fromLegacy := mock.MatchedBy(func(opts *internal.GetEventsOptions) bool { return opts.MinDate.Equal(legacy) })
	mClient := &mockEventsClient{}
	mClient.setupGetProject()
	mClient.setupGetOrganization()
	mClient.On("GetProjectEvents", mock.Anything, testProjectID, fromLegacy).Return(mClient.loadTestEvents(t, "project-events.json"), false, nil)
	mClient.On("GetOrganizationEvents", mock.Anything, testOrgID, fromLegacy).Return(mClient.loadTestEvents(t, "org-events.json"), false, nil)
	r.client = mClient
	r.record = &eventRecord{NextStartTime: &legacy}

	require.NoError(t, r.pollEvents(t.Context()))
	mClient.AssertExpectations(t)
	require.True(t, r.record.ProjectNextStartTimes[testProjectID].After(legacy))
	require.True(t, r.record.OrgNextStartTimes[testOrgID].After(legacy))
	require.Nil(t, r.record.NextStartTime, "the shared checkpoint is dropped once every project and organization has its own")
}

// The shared checkpoint of earlier versions is kept while a project or organization could still need it.
func TestPollEventsLegacyCheckpointKeptOnError(t *testing.T) {
	r := newCheckpointTestReceiver(t, testProjectName, nil)
	legacy := time.Now().Add(-time.Hour)
	mClient := &mockEventsClient{}
	mClient.setupGetProject()
	mClient.setupGetOrganization()
	mClient.On("GetProjectEvents", mock.Anything, mock.Anything, mock.Anything).Return(mClient.loadTestEvents(t, "project-events.json"), false, nil)
	mClient.On("GetOrganizationEvents", mock.Anything, mock.Anything, mock.Anything).Return([]*mongodbatlas.Event{}, false, errors.New("temporary failure"))
	r.client = mClient
	r.record = &eventRecord{NextStartTime: &legacy}

	require.Error(t, r.pollEvents(t.Context()))
	require.NotNil(t, r.record.NextStartTime)
	require.Equal(t, legacy, *r.record.NextStartTime)
	require.NotContains(t, r.record.OrgNextStartTimes, testOrgID)
}

// A page that the consumer rejects permanently is dropped, but the next pages are still polled and delivered.
func TestPollEventsPermanentErrorKeepsPolling(t *testing.T) {
	var calls, delivered int
	sink, err := consumer.NewLogs(func(_ context.Context, logs plog.Logs) error {
		calls++
		if calls == 1 {
			return consumererror.NewPermanent(errors.New("rejected"))
		}
		delivered += logs.LogRecordCount()
		return nil
	})
	require.NoError(t, err)
	cfg := createDefaultConfig().(*Config)
	cfg.Events = configoptional.Some(EventsConfig{
		Projects:      []*ProjectConfig{{Name: testProjectName}},
		Organizations: []*OrgConfig{{ID: testOrgID}},
		PollInterval:  time.Minute,
	})
	r, err := newEventsReceiver(receivertest.NewNopSettings(metadata.Type), cfg, sink)
	require.NoError(t, err)

	page := func(n int) any {
		return mock.MatchedBy(func(opts *internal.GetEventsOptions) bool { return opts.PageNum == n })
	}
	events := (&mockEventsClient{}).loadTestEvents(t, "project-events.json")
	mClient := &mockEventsClient{}
	mClient.setupGetProject()
	mClient.setupGetOrganization()
	mClient.On("GetProjectEvents", mock.Anything, testProjectID, page(1)).Return(events, true, nil)
	mClient.On("GetProjectEvents", mock.Anything, testProjectID, page(2)).Return(events, false, nil)
	mClient.On("GetOrganizationEvents", mock.Anything, testOrgID, mock.Anything).Return([]*mongodbatlas.Event{}, false, nil)
	r.client = mClient
	start := time.Now().Add(-time.Hour)
	r.record = &eventRecord{ProjectNextStartTimes: map[string]time.Time{testProjectID: start}}

	err = r.pollEvents(t.Context())
	require.True(t, consumererror.IsPermanent(err))
	mClient.AssertExpectations(t)
	require.Equal(t, len(events), delivered, "the second page is delivered")
	require.True(t, r.record.ProjectNextStartTimes[testProjectID].After(start))
}

type mockEventsClient struct {
	mock.Mock
}

func (mec *mockEventsClient) setupMock(t *testing.T) {
	mec.setupGetProject()
	mec.setupGetOrganization()
	mec.On("GetProjectEvents", mock.Anything, mock.Anything, mock.Anything).Return(mec.loadTestEvents(t, "project-events.json"), false, nil)
	mec.On("GetOrganizationEvents", mock.Anything, mock.Anything, mock.Anything).Return(mec.loadTestEvents(t, "org-events.json"), false, nil)
}

func (mec *mockEventsClient) setupGetProject() {
	mec.On("GetProject", mock.Anything, mock.Anything).Return(&mongodbatlas.Project{
		ID:    testProjectID,
		OrgID: testOrgID,
		Name:  testProjectName,
		Links: []*mongodbatlas.Link{},
	}, nil)
}

func (mec *mockEventsClient) setupGetOrganization() {
	mec.On("GetOrganization", mock.Anything, mock.Anything).Return(&mongodbatlas.Organization{
		ID:    testOrgID,
		Links: []*mongodbatlas.Link{},
	}, nil)
}

func (*mockEventsClient) loadTestEvents(t *testing.T, filename string) []*mongodbatlas.Event {
	testEvents := filepath.Join("testdata", "events", "sample-payloads", filename)
	eventBytes, err := os.ReadFile(testEvents)
	require.NoError(t, err)

	var events []*mongodbatlas.Event
	err = json.Unmarshal(eventBytes, &events)
	require.NoError(t, err)
	return events
}

func (mec *mockEventsClient) GetProject(ctx context.Context, pID string) (*mongodbatlas.Project, error) {
	args := mec.Called(ctx, pID)
	receivedProject := args.Get(0)
	if receivedProject == nil {
		return nil, args.Error(1)
	}

	return receivedProject.(*mongodbatlas.Project), args.Error(1)
}

func (mec *mockEventsClient) GetProjectEvents(ctx context.Context, pID string, opts *internal.GetEventsOptions) ([]*mongodbatlas.Event, bool, error) {
	args := mec.Called(ctx, pID, opts)
	return args.Get(0).([]*mongodbatlas.Event), args.Bool(1), args.Error(2)
}

func (mec *mockEventsClient) GetOrganization(ctx context.Context, oID string) (*mongodbatlas.Organization, error) {
	args := mec.Called(ctx, oID)
	org, _ := args.Get(0).(*mongodbatlas.Organization)
	return org, args.Error(1)
}

func (mec *mockEventsClient) GetOrganizationEvents(ctx context.Context, oID string, opts *internal.GetEventsOptions) ([]*mongodbatlas.Event, bool, error) {
	args := mec.Called(ctx, oID, opts)
	return args.Get(0).([]*mongodbatlas.Event), args.Bool(1), args.Error(2)
}

func (*mockEventsClient) Shutdown() error {
	return nil
}
