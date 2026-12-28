// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8seventsreceiver

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	apiWatch "k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/storagetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sleaderelectortest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8seventsreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8seventsreceiver/internal/metadatatest"
)

func TestNewReceiver(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeClient = func(k8sconfig.APIConfig) (k8s.Interface, error) {
		return fake.NewClientset(), nil
	}
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)

	require.NoError(t, err)
	require.NotNil(t, r)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	assert.NoError(t, r.Shutdown(t.Context()))

	rCfg.Namespaces = []string{"test", "another_test"}
	r1, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)

	require.NoError(t, err)
	require.NotNil(t, r1)
	require.NoError(t, r1.Start(t.Context(), componenttest.NewNopHost()))
	assert.NoError(t, r1.Shutdown(t.Context()))
}

func TestHandleEvent(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)
	sink := new(consumertest.LogsSink)
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		sink,
	)
	require.NoError(t, err)
	require.NotNil(t, r)
	recv := r.(*k8seventsReceiver)
	recv.ctx = t.Context()
	k8sEvent := getEvent("Normal")
	recv.handleEvent(k8sEvent, apiWatch.Added)

	assert.Equal(t, 1, sink.LogRecordCount())
}

func TestDropEventsOlderThanStartupTime(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)
	sink := new(consumertest.LogsSink)
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		sink,
	)
	require.NoError(t, err)
	require.NotNil(t, r)
	recv := r.(*k8seventsReceiver)
	recv.ctx = t.Context()
	k8sEvent := getEvent("Normal")
	k8sEvent.FirstTimestamp = v1.Time{Time: time.Now().Add(-time.Hour)}
	recv.handleEvent(k8sEvent, apiWatch.Added)

	assert.Equal(t, 0, sink.LogRecordCount())
}

func TestKeepEventsOlderThanStartupTimeWithStorage(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	rCfg := createDefaultConfig().(*Config)
	rCfg.Storage = new(storagetest.NewStorageID("file_storage"))
	rCfg.makeClient = func(k8sconfig.APIConfig) (k8s.Interface, error) {
		return fake.NewClientset(), nil
	}
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}
	sink := new(consumertest.LogsSink)
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		sink,
	)
	require.NoError(t, err)
	host := storagetest.NewStorageHost().WithInMemoryStorageExtension("file_storage")
	require.NoError(t, r.Start(t.Context(), host))
	defer func() { require.NoError(t, r.Shutdown(t.Context())) }()

	recv := r.(*k8seventsReceiver)
	k8sEvent := getEvent("Normal")
	k8sEvent.FirstTimestamp = v1.Time{Time: time.Now().Add(-time.Hour)}
	recv.handleEvent(k8sEvent, apiWatch.Added)

	assert.Equal(t, 1, sink.LogRecordCount())
}

func TestAllowEvent(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)
	require.NotNil(t, r)
	recv := r.(*k8seventsReceiver)
	k8sEvent := getEvent("Normal")

	shouldAllowEvent := recv.allowEvent(k8sEvent)
	assert.True(t, shouldAllowEvent)

	k8sEvent.FirstTimestamp = v1.Time{Time: time.Now().Add(-time.Hour)}
	shouldAllowEvent = recv.allowEvent(k8sEvent)
	assert.False(t, shouldAllowEvent)

	k8sEvent.FirstTimestamp = v1.Time{}
	shouldAllowEvent = recv.allowEvent(k8sEvent)
	assert.False(t, shouldAllowEvent)
}

func TestReceiverWithLeaderElection(t *testing.T) {
	le := &k8sleaderelectortest.FakeLeaderElection{}
	host := &k8sleaderelectortest.FakeHost{FakeLeaderElection: le}
	leaderID := component.MustNewID("k8s_leader_elector")

	cfg := createDefaultConfig().(*Config)
	cfg.K8sLeaderElector = &leaderID
	cfg.makeClient = func(_ k8sconfig.APIConfig) (k8s.Interface, error) {
		return fake.NewClientset(), nil
	}
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	cfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}

	sink := new(consumertest.LogsSink)
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		cfg,
		sink,
	)
	require.NoError(t, err)
	recv := r.(*k8seventsReceiver)

	require.NoError(t, r.Start(t.Context(), host))

	// Become leader: start processing events
	le.InvokeOnLeading()
	recv.handleEvent(getEvent("Normal"), apiWatch.Added)

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() == 1
	}, 5*time.Second, 100*time.Millisecond, "logs not collected while leader")

	// lose leadership - this will trigger stopWatches()
	le.InvokeOnStopping()

	// Verify count remains at 1 after losing leadership
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, 1, sink.LogRecordCount(), "count should remain at 1 after losing leadership")

	// regain leadership
	le.InvokeOnLeading()
	recv.handleEvent(getEvent("Normal"), apiWatch.Added)

	require.Eventually(t, func() bool {
		return sink.LogRecordCount() == 2
	}, 5*time.Second, 100*time.Millisecond, "logs not collected after regaining leadership")

	// Final cleanup
	require.NoError(t, r.Shutdown(t.Context()))
}

func TestReceiverWithLeaderElectionAndStorage(t *testing.T) {
	le := &k8sleaderelectortest.FakeLeaderElection{}
	leaderID := component.MustNewID("k8s_leader_elector")
	storageID := storagetest.NewStorageID("file_storage")
	host := storagetest.NewStorageHost().
		WithFileBackedStorageExtension("file_storage", t.TempDir()).
		WithExtension(leaderID, le)

	cfg := createDefaultConfig().(*Config)
	cfg.K8sLeaderElector = &leaderID
	cfg.Storage = &storageID
	cfg.makeClient = func(_ k8sconfig.APIConfig) (k8s.Interface, error) {
		return fake.NewClientset(), nil
	}
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	cfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}

	sink := new(consumertest.LogsSink)
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		cfg,
		sink,
	)
	require.NoError(t, err)
	recv := r.(*k8seventsReceiver)

	require.NoError(t, r.Start(t.Context(), host))
	require.Nil(t, recv.storageClient, "storage must not be opened before becoming leader")

	// Step 1: Become leader
	le.InvokeOnLeading()
	recv.handleEvent(getEvent("Normal"), apiWatch.Added)
	require.Eventually(t, func() bool {
		return sink.LogRecordCount() == 1
	}, 5*time.Second, 100*time.Millisecond, "logs not collected while leader")

	firstClient := recv.storageClient
	require.NotNil(t, firstClient, "storage must be opened when becoming leader")
	require.NoError(t, firstClient.Set(t.Context(), "key1", []byte("val1")))

	// Step 2: Lose leadership (calls stopWatches, NOT Shutdown)
	le.InvokeOnStopping()

	// Storage must be closed upon losing leadership so another replica can open it
	assert.Nil(t, recv.storageClient)
	_, err = firstClient.Get(t.Context(), "key1")
	require.ErrorContains(t, err, "closed")

	// Step 3: Regain leadership
	le.InvokeOnLeading()
	recv.handleEvent(getEvent("Normal"), apiWatch.Added)
	require.Eventually(t, func() bool {
		return sink.LogRecordCount() == 2
	}, 5*time.Second, 100*time.Millisecond, "logs not collected after regaining leadership")

	// Storage is reopened and keeps the data written in the previous term
	secondClient := recv.storageClient
	require.NotNil(t, secondClient)
	val, err := secondClient.Get(t.Context(), "key1")
	require.NoError(t, err)
	require.Equal(t, []byte("val1"), val)

	// Step 4: Final Shutdown of receiver component
	require.NoError(t, r.Shutdown(t.Context()))

	// Storage client must now be closed
	assert.Nil(t, recv.storageClient)
	_, err = secondClient.Get(t.Context(), "key1")
	require.ErrorContains(t, err, "closed")

	// Subsequent leadership callback after shutdown must be a no-op
	le.InvokeOnLeading()
	recv.mu.Lock()
	assert.Empty(t, recv.stopperChanList, "watchers should not restart after shutdown")
	assert.Nil(t, recv.storageClient, "storage should not be reopened after shutdown")
	recv.mu.Unlock()
}

// exclusiveStorage hands out one client at a time, as file_storage does when
// replicas share a volume.
type exclusiveStorage struct {
	component.StartFunc
	component.ShutdownFunc
	mu   sync.Mutex
	open bool
}

func (s *exclusiveStorage) GetClient(context.Context, component.Kind, component.ID, string) (storage.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open {
		return nil, errors.New("timeout")
	}
	s.open = true
	return &exclusiveClient{Client: storage.NewNopClient(), storage: s}, nil
}

type exclusiveClient struct {
	storage.Client
	storage *exclusiveStorage
}

func (c *exclusiveClient) Close(ctx context.Context) error {
	c.storage.mu.Lock()
	c.storage.open = false
	c.storage.mu.Unlock()
	return c.Client.Close(ctx)
}

func TestLeaderElectedReplicasShareStorage(t *testing.T) {
	leaderID := component.MustNewID("k8s_leader_elector")
	storageID := storagetest.NewStorageID("file_storage")
	shared := &exclusiveStorage{}

	newReplica := func() (*k8seventsReceiver, *k8sleaderelectortest.FakeLeaderElection, component.Host) {
		le := &k8sleaderelectortest.FakeLeaderElection{}
		host := storagetest.NewStorageHost().
			WithExtension(storageID, shared).
			WithExtension(leaderID, le)

		cfg := createDefaultConfig().(*Config)
		cfg.K8sLeaderElector = &leaderID
		cfg.Storage = &storageID
		scheme := runtime.NewScheme()
		_ = corev1.AddToScheme(scheme)
		cfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
			return dynamicfake.NewSimpleDynamicClient(scheme), nil
		}

		r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
		require.NoError(t, err)
		return r.(*k8seventsReceiver), le, host
	}

	leader, leaderLE, leaderHost := newReplica()
	standby, standbyLE, standbyHost := newReplica()

	require.NoError(t, leader.Start(t.Context(), leaderHost))
	leaderLE.InvokeOnLeading()
	require.NotNil(t, leader.storageClient)

	// The standby starts while the leader holds the storage.
	require.NoError(t, standby.Start(t.Context(), standbyHost))
	assert.Nil(t, standby.storageClient)

	// Leadership moves to the standby, which can now open the storage.
	leaderLE.InvokeOnStopping()
	standbyLE.InvokeOnLeading()
	assert.NotNil(t, standby.storageClient)

	require.NoError(t, leader.Shutdown(t.Context()))
	require.NoError(t, standby.Shutdown(t.Context()))
}

func getEvent(eventType string) *corev1.Event {
	return &corev1.Event{
		InvolvedObject: corev1.ObjectReference{
			APIVersion: "v1",
			Kind:       "Pod",
			Name:       "test-34bcd-rn54",
			Namespace:  "test",
			UID:        types.UID("059f3edc-b5a9"),
		},
		Reason:         "testing_event_1",
		Count:          2,
		FirstTimestamp: v1.Now(),
		Type:           eventType,
		Message:        "testing event message",
		ObjectMeta: v1.ObjectMeta{
			UID:               types.UID("289686f9-a5c0"),
			Name:              "1",
			Namespace:         "test",
			CreationTimestamp: v1.Now(),
		},
		Source: corev1.EventSource{
			Component: "testComponent",
			Host:      "testHost",
		},
		ReportingController: "some-controller",
		ReportingInstance:   "some-instance",
	}
}

// TestConfigGetK8sClient tests the getK8sClient method
func TestConfigGetK8sClient(t *testing.T) {
	cfg := createDefaultConfig().(*Config)

	cfg.makeClient = func(k8sconfig.APIConfig) (k8s.Interface, error) {
		return fake.NewClientset(), nil
	}

	client, err := cfg.getK8sClient()
	assert.NoError(t, err)
	assert.NotNil(t, client)
}

// TestStartWithDynamicClientError tests Start when getDynamicClient fails
func TestStartWithDynamicClientError(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return nil, assert.AnError
	}

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	err = r.Start(t.Context(), componenttest.NewNopHost())
	assert.Error(t, err)
}

// TestStartWithUnknownLeaderElector tests Start when leader elector extension is not found
func TestStartWithUnknownLeaderElector(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	leaderID := component.MustNewID("unknown_elector")

	rCfg := createDefaultConfig().(*Config)
	rCfg.K8sLeaderElector = &leaderID
	rCfg.makeClient = func(k8sconfig.APIConfig) (k8s.Interface, error) {
		return fake.NewClientset(), nil
	}
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	err = r.Start(t.Context(), componenttest.NewNopHost())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unknown k8s leader elector")
}

// TestShutdownWithNilCancel tests Shutdown when cancel is nil
func TestShutdownWithNilCancel(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	recv := r.(*k8seventsReceiver)
	recv.cancel = nil

	err = recv.Shutdown(t.Context())
	assert.NoError(t, err)
}

// TestHandleEventWithConsumerError tests handleEvent when consumer returns an error
func TestHandleEventWithConsumerError(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)

	errConsumer := consumertest.NewErr(assert.AnError)

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		errConsumer,
	)
	require.NoError(t, err)

	recv := r.(*k8seventsReceiver)
	recv.ctx = t.Context()

	k8sEvent := getEvent("Normal")
	recv.handleEvent(k8sEvent, apiWatch.Added)
}

// TestAllowEventWithZeroTimestamp tests allowEvent with zero-value timestamp
func TestAllowEventWithZeroTimestamp(t *testing.T) {
	tests := []struct {
		name          string
		storageClient storage.Client
	}{
		{name: "without storage"},
		{name: "with storage", storageClient: storage.NewNopClient()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rCfg := createDefaultConfig().(*Config)
			r, err := newReceiver(
				receivertest.NewNopSettings(metadata.Type),
				rCfg,
				consumertest.NewNop(),
			)
			require.NoError(t, err)

			recv := r.(*k8seventsReceiver)
			recv.storageClient = tt.storageClient

			k8sEvent := getEvent("Normal")
			k8sEvent.EventTime = v1.MicroTime{}
			k8sEvent.LastTimestamp = v1.Time{}
			k8sEvent.FirstTimestamp = v1.Time{}

			assert.False(t, recv.allowEvent(k8sEvent))
		})
	}
}

// TestReceiverStorageInitialization tests that storage client is initialized when storage is configured
func TestReceiverStorageInitialization(t *testing.T) {
	tests := []struct {
		name                string
		storageID           *component.ID
		expectStorageClient bool
	}{
		{
			name:                "storage configured",
			storageID:           new(storagetest.NewStorageID("file_storage")),
			expectStorageClient: true,
		},
		{
			name:                "no storage configured",
			storageID:           nil,
			expectStorageClient: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			_ = corev1.AddToScheme(scheme)

			rCfg := createDefaultConfig().(*Config)
			rCfg.Storage = tt.storageID
			rCfg.makeClient = func(k8sconfig.APIConfig) (k8s.Interface, error) {
				return fake.NewClientset(), nil
			}
			rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
				return dynamicfake.NewSimpleDynamicClient(scheme), nil
			}

			r, err := newReceiver(
				receivertest.NewNopSettings(metadata.Type),
				rCfg,
				consumertest.NewNop(),
			)
			require.NoError(t, err)
			require.NotNil(t, r)

			host := componenttest.NewNopHost()
			if tt.storageID != nil {
				host = storagetest.NewStorageHost().WithInMemoryStorageExtension("file_storage")
			}

			err = r.Start(t.Context(), host)
			require.NoError(t, err)

			recv := r.(*k8seventsReceiver)
			if tt.expectStorageClient {
				assert.NotNil(t, recv.storageClient, "storage client should be initialized")
			} else {
				assert.Nil(t, recv.storageClient, "storage client should be nil when not configured")
			}

			require.NoError(t, r.Shutdown(t.Context()))
		})
	}
}

// TestStartWithStorageExtensionNotFound tests that Start returns an error when the storage extension is not found
func TestStartWithStorageExtensionNotFound(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	storageID := new(storagetest.NewStorageID("file_storage"))

	rCfg := createDefaultConfig().(*Config)
	rCfg.Storage = storageID
	rCfg.makeClient = func(k8sconfig.APIConfig) (k8s.Interface, error) {
		return fake.NewClientset(), nil
	}
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	// Use a host without the storage extension
	err = r.Start(t.Context(), componenttest.NewNopHost())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get storage client")
}

// TestStartWatchersMultipleNamespaces tests watching multiple namespaces
func TestStartWatchersMultipleNamespaces(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	fakeClient := dynamicfake.NewSimpleDynamicClient(scheme)

	rCfg := createDefaultConfig().(*Config)
	rCfg.Namespaces = []string{"default", "kube-system"}
	rCfg.makeClient = func(k8sconfig.APIConfig) (k8s.Interface, error) {
		return fake.NewClientset(), nil
	}
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return fakeClient, nil
	}

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

	recv := r.(*k8seventsReceiver)
	recv.mu.Lock()
	watcherCount := len(recv.stopperChanList)
	recv.mu.Unlock()

	// Should have at least 1 watcher started
	assert.GreaterOrEqual(t, watcherCount, 1)
	require.NoError(t, r.Shutdown(t.Context()))
}

func TestDedupIntervalZeroEmitsAllModified(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)
	rCfg.DedupInterval = 0
	sink := new(consumertest.LogsSink)
	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, sink)
	require.NoError(t, err)
	recv := r.(*k8seventsReceiver)
	recv.ctx = t.Context()

	ev := getEvent("Warning")
	recv.handleEvent(ev, apiWatch.Added)
	recv.handleEvent(ev, apiWatch.Modified)
	recv.handleEvent(ev, apiWatch.Modified)

	assert.Equal(t, 3, sink.LogRecordCount())
}

func TestDedupIntervalNegativeDropsAllModified(t *testing.T) {
	rCfg := createDefaultConfig().(*Config)
	rCfg.DedupInterval = -1 * time.Second
	sink := new(consumertest.LogsSink)
	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, sink)
	require.NoError(t, err)
	recv := r.(*k8seventsReceiver)
	recv.ctx = t.Context()

	ev := getEvent("Warning")
	recv.handleEvent(ev, apiWatch.Added)
	recv.handleEvent(ev, apiWatch.Modified)
	recv.handleEvent(ev, apiWatch.Modified)

	assert.Equal(t, 1, sink.LogRecordCount(), "only ADDED should be emitted")
}

func TestDedupIntervalPositiveThrottlesModified(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	rCfg := createDefaultConfig().(*Config)
	rCfg.DedupInterval = 100 * time.Millisecond
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}
	sink := new(consumertest.LogsSink)
	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, sink)
	require.NoError(t, err)

	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, r.Shutdown(t.Context())) }()

	recv := r.(*k8seventsReceiver)

	ev := getEvent("Warning")
	recv.handleEvent(ev, apiWatch.Added)
	assert.Equal(t, 1, sink.LogRecordCount(), "ADDED always emitted")

	recv.handleEvent(ev, apiWatch.Modified)
	assert.Equal(t, 2, sink.LogRecordCount(), "first MODIFIED emitted (seeds cache)")

	recv.handleEvent(ev, apiWatch.Modified)
	assert.Equal(t, 2, sink.LogRecordCount(), "next MODIFIED dropped within interval")

	time.Sleep(150 * time.Millisecond)
	recv.handleEvent(ev, apiWatch.Modified)
	assert.Equal(t, 3, sink.LogRecordCount(), "MODIFIED emitted after interval elapsed")

	recv.handleEvent(ev, apiWatch.Modified)
	assert.Equal(t, 3, sink.LogRecordCount(), "next MODIFIED dropped again")
}

// TestDedupCacheRecreatedAfterShutdown covers the leader-election regain path
// (Shutdown nils the cache, the next startWatchers must rebuild it).
func TestDedupCacheRecreatedAfterShutdown(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	rCfg := createDefaultConfig().(*Config)
	rCfg.DedupInterval = 5 * time.Minute
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}

	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

	recv := r.(*k8seventsReceiver)
	require.NotNil(t, recv.dedupCache, "Start should seed the cache when dedup_interval > 0")

	require.NoError(t, r.Shutdown(t.Context()))
	require.Nil(t, recv.dedupCache, "Shutdown should release the cache")

	// The leader-regain callback calls startWatchers, not Start.
	recv.ctx = t.Context()
	recv.startWatchers()
	require.NotNil(t, recv.dedupCache, "startWatchers should rebuild the cache after Shutdown")

	ev := getEvent("Warning")
	assert.True(t, recv.shouldEmitModified(ev), "first MODIFIED on rebuilt cache should emit without panicking")

	require.NoError(t, r.Shutdown(t.Context()))
}

// TestDedupFilteredCounter verifies the otelcol.k8s.events.modified.filtered
// counter is incremented only when MODIFIED events are dropped by dedup_interval.
func TestDedupFilteredCounter(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	rCfg := createDefaultConfig().(*Config)
	rCfg.DedupInterval = 1 * time.Hour
	rCfg.makeDynamicClient = func(k8sconfig.APIConfig) (dynamic.Interface, error) {
		return dynamicfake.NewSimpleDynamicClient(scheme), nil
	}

	tt := componenttest.NewTelemetry()
	defer func() { require.NoError(t, tt.Shutdown(t.Context())) }()

	set := receivertest.NewNopSettings(metadata.Type)
	set.TelemetrySettings = tt.NewTelemetrySettings()

	sink := new(consumertest.LogsSink)
	r, err := newReceiver(set, rCfg, sink)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, r.Shutdown(t.Context())) }()

	recv := r.(*k8seventsReceiver)

	ev := getEvent("Warning")
	recv.handleEvent(ev, apiWatch.Added)
	recv.handleEvent(ev, apiWatch.Modified)
	recv.handleEvent(ev, apiWatch.Modified)
	recv.handleEvent(ev, apiWatch.Modified)

	require.Equal(t, 2, sink.LogRecordCount(), "ADDED + first MODIFIED emit; the next 2 MODIFIED are dropped")
	metadatatest.AssertEqualK8sEventsModifiedFiltered(t, tt,
		[]metricdata.DataPoint[int64]{{Value: 2}},
		metricdatatest.IgnoreTimestamp())
}
