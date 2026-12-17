// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobjectsreceiver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/strmatch"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiWatch "k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
	k8s_testing "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/storagetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory/checkpoint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sleaderelectortest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sobjectsreceiver/internal/metadata"
)

func TestErrorModes(t *testing.T) {
	t.Parallel()

	pods := []*metav1.APIResourceList{{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods"}}}}
	groupErr := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("unavailable")}}

	tests := []struct {
		desc          string
		errorMode     ErrorMode
		objectName    string
		discovery     discovery.ServerResourcesInterface
		expectError   bool
		expectedError string
	}{
		{
			desc:          "group discovery failure without result reports the object as not found",
			errorMode:     PropagateError,
			objectName:    "pods",
			discovery:     &failingDiscovery{err: groupErr},
			expectError:   true,
			expectedError: "resource not found: pods",
		},
		{
			desc:        "partial group discovery failure keeps the resources that were found",
			errorMode:   PropagateError,
			objectName:  "pods",
			discovery:   &failingDiscovery{resources: pods, err: groupErr},
			expectError: false,
		},
		{
			desc:          "propagate error mode returns error for invalid resource",
			errorMode:     PropagateError,
			objectName:    "nonexistent-resource",
			expectError:   true,
			expectedError: "resource not found: nonexistent-resource",
		},
		{
			desc:        "ignore error mode continues for invalid resource with valid fallback",
			errorMode:   IgnoreError,
			objectName:  "pods",
			expectError: false,
		},
		{
			desc:        "silent error mode continues for invalid resource with valid fallback",
			errorMode:   SilentError,
			objectName:  "pods",
			expectError: false,
		},
		{
			desc:          "ignore error mode returns the discovery error when the API server is unreachable",
			errorMode:     IgnoreError,
			objectName:    "pods",
			discovery:     &failingDiscovery{err: errors.New("connection refused")},
			expectError:   true,
			expectedError: "connection refused",
		},
		{
			desc:          "ignore error mode fails when no valid objects found",
			errorMode:     IgnoreError,
			objectName:    "nonexistent-resource",
			expectError:   true,
			expectedError: "no valid Kubernetes objects found to watch",
		},
		{
			desc:          "silent error mode fails when no valid objects found",
			errorMode:     SilentError,
			objectName:    "nonexistent-resource",
			expectError:   true,
			expectedError: "no valid Kubernetes objects found to watch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			mockClient := newMockDynamicClient()
			rCfg := createDefaultConfig().(*Config)
			rCfg.makeDynamicClient = mockClient.getMockDynamicClient
			rCfg.makeDiscoveryClient = getMockDiscoveryClient
			if tt.discovery != nil {
				rCfg.makeDiscoveryClient = func() (discovery.ServerResourcesInterface, error) { return tt.discovery, nil }
			}
			rCfg.ErrorMode = tt.errorMode
			// include_initial_state defaults to false, no override needed
			rCfg.Objects = []*K8sObjectsConfig{
				{
					Name:     tt.objectName,
					Mode:     k8sinventory.PullMode,
					Interval: 30 * time.Second,
				},
			}
			r, err := newReceiver(
				receivertest.NewNopSettings(metadata.Type),
				rCfg,
				consumertest.NewNop(),
			)
			require.NoError(t, err)
			require.NotNil(t, r)
			err = r.Start(t.Context(), componenttest.NewNopHost())
			if tt.expectError {
				assert.Error(t, err)
				if tt.expectedError != "" {
					assert.Contains(t, err.Error(), tt.expectedError)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestNewReceiver(t *testing.T) {
	t.Parallel()

	mockClient := newMockDynamicClient()
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
	)

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name:     "pods",
			Mode:     k8sinventory.PullMode,
			Interval: 30 * time.Second,
		},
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
}

func TestPullObject(t *testing.T) {
	forEachObserver(t, testPullObject)
}

func testPullObject(t *testing.T) {
	mockClient := newMockDynamicClient()
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
		generatePod("pod2", "default", map[string]any{
			"environment": "test",
		}, "2"),
		generatePod("pod3", "default_ignore", map[string]any{
			"environment": "production",
		}, "3"),
	)

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name:          "pods",
			Mode:          k8sinventory.PullMode,
			Interval:      time.Second * 30,
			LabelSelector: "environment=production",
		},
	}

	consumer := newMockLogConsumer()
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumer,
	)
	require.NoError(t, err)
	require.NotNil(t, r)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	time.Sleep(time.Second)
	assert.Len(t, consumer.Logs(), 1)
	assert.Equal(t, 2, consumer.Count())
	assert.NoError(t, r.Shutdown(t.Context()))
}

func TestPullObjectInitialDelay(t *testing.T) {
	t.Parallel()

	mockClient := newMockDynamicClient()
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
	)

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name:         "pods",
			Mode:         k8sinventory.PullMode,
			Interval:     time.Second,
			InitialDelay: 200 * time.Millisecond,
		},
	}

	consumer := newMockLogConsumer()
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumer,
	)
	require.NoError(t, err)
	require.NotNil(t, r)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 0, consumer.Count())

	require.Eventually(t, func() bool {
		return consumer.Count() == 1
	}, time.Second, 10*time.Millisecond)

	assert.NoError(t, r.Shutdown(t.Context()))
}

func TestPullObjectShutdownDuringInitialDelay(t *testing.T) {
	t.Parallel()

	mockClient := newMockDynamicClient()
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
	)

	var (
		listCalls int
		mu        sync.Mutex
	)
	mockClient.client.(*fake.FakeDynamicClient).PrependReactor("list", "pods", func(_ k8s_testing.Action) (bool, runtime.Object, error) {
		mu.Lock()
		listCalls++
		mu.Unlock()
		return false, nil, nil
	})

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name:         "pods",
			Mode:         k8sinventory.PullMode,
			Interval:     time.Second,
			InitialDelay: 200 * time.Millisecond,
		},
	}

	consumer := newMockLogConsumer()
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumer,
	)
	require.NoError(t, err)
	require.NotNil(t, r)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

	assert.NoError(t, r.Shutdown(t.Context()))
	time.Sleep(300 * time.Millisecond)

	assert.Equal(t, 0, consumer.Count())
	mu.Lock()
	assert.Equal(t, 0, listCalls)
	mu.Unlock()
}

func TestWatchObject(t *testing.T) {
	forEachObserver(t, testWatchObject)
}

func testWatchObject(t *testing.T) {
	mockClient := newMockDynamicClient()
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
	)

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name:       "pods",
			Mode:       k8sinventory.WatchMode,
			Namespaces: []string{"default"},
		},
	}

	consumer := newMockLogConsumer()
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumer,
	)

	ctx := t.Context()
	require.NoError(t, err)
	require.NotNil(t, r)
	require.NoError(t, r.Start(ctx, componenttest.NewNopHost()))

	time.Sleep(time.Millisecond * 100)
	assert.Empty(t, consumer.Logs())
	assert.Equal(t, 0, consumer.Count())

	mockClient.createPods(
		generatePod("pod2", "default", map[string]any{
			"environment": "test",
		}, "2"),
		generatePod("pod3", "default_ignore", map[string]any{
			"environment": "production",
		}, "3"),
		generatePod("pod4", "default", map[string]any{
			"environment": "production",
		}, "4"),
	)
	time.Sleep(time.Millisecond * 100)
	assert.Len(t, consumer.Logs(), 2)
	assert.Equal(t, 2, consumer.Count())

	mockClient.deletePods(
		generatePod("pod2", "default", map[string]any{
			"environment": "test",
		}, "2"),
	)
	time.Sleep(time.Millisecond * 100)
	assert.Len(t, consumer.Logs(), 3)
	assert.Equal(t, 3, consumer.Count())

	assert.NoError(t, r.Shutdown(ctx))
}

func TestIncludeInitialState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		desc                string
		includeInitialState *bool
		expectedInitialLogs int
		expectedWatchLogs   int
	}{
		{
			desc:                "include_initial_state true sends initial state",
			includeInitialState: func() *bool { b := true; return &b }(),
			expectedInitialLogs: 2, // 2 pods created initially
			expectedWatchLogs:   1, // 1 new pod created during watch
		},
		{
			desc:                "include_initial_state false skips initial state",
			includeInitialState: func() *bool { b := false; return &b }(),
			expectedInitialLogs: 0, // no initial state
			expectedWatchLogs:   1, // 1 new pod created during watch
		},
		{
			desc:                "include_initial_state nil defaults to false",
			includeInitialState: nil,
			expectedInitialLogs: 0, // default is false now
			expectedWatchLogs:   1, // 1 new pod created during watch
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			mockClient := newMockDynamicClient()
			// Create initial pods
			mockClient.createPods(
				generatePod("pod1", "default", map[string]any{
					"environment": "production",
				}, "1"),
				generatePod("pod2", "default", map[string]any{
					"environment": "test",
				}, "2"),
			)

			rCfg := createDefaultConfig().(*Config)
			rCfg.makeDynamicClient = mockClient.getMockDynamicClient
			rCfg.makeDiscoveryClient = getMockDiscoveryClient
			rCfg.ErrorMode = PropagateError
			if tt.includeInitialState != nil {
				rCfg.IncludeInitialState = *tt.includeInitialState
			}

			rCfg.Objects = []*K8sObjectsConfig{
				{
					Name:       "pods",
					Mode:       k8sinventory.WatchMode,
					Namespaces: []string{"default"},
				},
			}

			consumer := newMockLogConsumer()
			r, err := newReceiver(
				receivertest.NewNopSettings(metadata.Type),
				rCfg,
				consumer,
			)

			ctx := t.Context()
			require.NoError(t, err)
			require.NotNil(t, r)
			require.NoError(t, r.Start(ctx, componenttest.NewNopHost()))

			time.Sleep(time.Millisecond * 100)
			assert.Equal(t, tt.expectedInitialLogs, consumer.Count())

			mockClient.createPods(
				generatePod("pod3", "default", map[string]any{
					"environment": "production",
				}, "3"),
			)

			time.Sleep(time.Millisecond * 100)
			assert.Equal(t, tt.expectedInitialLogs+tt.expectedWatchLogs, consumer.Count())

			logs := consumer.Logs()
			assert.NotEmpty(t, logs)

			for _, log := range logs {
				for i := 0; i < log.ResourceLogs().Len(); i++ {
					rl := log.ResourceLogs().At(i)
					for j := 0; j < rl.ScopeLogs().Len(); j++ {
						sl := rl.ScopeLogs().At(j)
						for k := 0; k < sl.LogRecords().Len(); k++ {
							record := sl.LogRecords().At(k)
							body := record.Body()
							assert.Equal(t, pcommon.ValueTypeMap, body.Type())

							bodyMap := body.Map()
							// Verify consistent structure: should have "type" and "object" fields
							_, hasType := bodyMap.Get("type")
							_, hasObject := bodyMap.Get("object")
							assert.True(t, hasType)
							assert.True(t, hasObject)

							// Verify event attributes are present
							attrs := record.Attributes()
							_, hasEventDomain := attrs.Get("event.domain")
							_, hasEventName := attrs.Get("event.name")
							assert.True(t, hasEventDomain)
							assert.True(t, hasEventName)
						}
					}
				}
			}

			assert.NoError(t, r.Shutdown(ctx))
		})
	}
}

func TestIncludeInitialStateWithPullMode(t *testing.T) {
	t.Parallel()

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = newMockDynamicClient().getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.IncludeInitialState = true
	rCfg.ErrorMode = PropagateError

	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name:     "pods",
			Mode:     k8sinventory.PullMode,
			Interval: 30 * time.Second,
		},
	}

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	err = r.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	_ = r.Shutdown(t.Context())
}

func TestExcludeDeletedTrue(t *testing.T) {
	t.Parallel()

	mockClient := newMockDynamicClient()
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
	)

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name:       "pods",
			Mode:       k8sinventory.WatchMode,
			Namespaces: []string{"default"},
			ExcludeWatchType: []apiWatch.EventType{
				apiWatch.Deleted,
			},
		},
	}

	consumer := newMockLogConsumer()
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumer,
	)

	ctx := t.Context()
	require.NoError(t, err)
	require.NotNil(t, r)
	require.NoError(t, r.Start(ctx, componenttest.NewNopHost()))

	time.Sleep(time.Millisecond * 100)
	assert.Empty(t, consumer.Logs())
	assert.Equal(t, 0, consumer.Count())

	mockClient.deletePods(
		generatePod("pod1", "default", map[string]any{
			"environment": "test",
		}, "1"),
	)
	time.Sleep(time.Millisecond * 100)
	assert.Empty(t, consumer.Logs())
	assert.Equal(t, 0, consumer.Count())

	assert.NoError(t, r.Shutdown(ctx))
}

func TestReceiverWithLeaderElection(t *testing.T) {
	forEachObserver(t, testReceiverWithLeaderElection)
}

func testReceiverWithLeaderElection(t *testing.T) {
	fakeLeaderElection := &k8sleaderelectortest.FakeLeaderElection{}
	fakeHost := &k8sleaderelectortest.FakeHost{
		FakeLeaderElection: fakeLeaderElection,
	}
	leaderElectorID := component.MustNewID("k8s_leader_elector")

	mockClient := newMockDynamicClient()
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name:     "pods",
			Mode:     k8sinventory.PullMode,
			Interval: 30 * time.Second,
		},
	}
	rCfg.K8sLeaderElector = &leaderElectorID

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)
	kr := r.(*k8sobjectsreceiver)
	sink := new(consumertest.LogsSink)
	kr.consumer = sink

	// Setup k8s resources.
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
	)

	err = kr.Start(t.Context(), fakeHost)
	require.NoError(t, err)

	// elected leader
	fakeLeaderElection.InvokeOnLeading()

	require.Eventually(t, func() bool {
		// expect get 2 log records
		return sink.LogRecordCount() == 1
	}, 20*time.Second, 100*time.Millisecond,
		"logs not collected")

	// lost election
	fakeLeaderElection.InvokeOnStopping()

	// mock create pod again which not collected
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
	)

	// get back election
	fakeLeaderElection.InvokeOnLeading()

	// mock create pod finally
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{
			"environment": "production",
		}, "1"),
	)

	require.Eventually(t, func() bool {
		// expect get 4 log records
		return sink.LogRecordCount() == 2
	}, 20*time.Second, 100*time.Millisecond,
		"logs not collected")

	assert.NoError(t, r.Shutdown(t.Context()))
}

func TestNamespaceDenyListWatchObject(t *testing.T) {
	t.Parallel()

	mockClient := newMockDynamicClient()
	mockClient.createNamespaces(
		generateNamespace("default", "1"),
		generateNamespace("default_ignore", "2"),
	)

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError

	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name: "pods",
			Mode: k8sinventory.WatchMode,
			ExcludeNamespaces: []strmatch.Config{
				{
					Regex: "default_ignore",
				},
			},
		},
	}

	consumer := newMockLogConsumer()
	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumer,
	)

	ctx := t.Context()
	require.NoError(t, err)
	require.NotNil(t, r)
	require.NoError(t, r.Start(ctx, componenttest.NewNopHost()))

	time.Sleep(time.Millisecond * 100)
	assert.Empty(t, consumer.Logs())
	assert.Equal(t, 0, consumer.Count())

	mockClient.createPods(
		generatePod("pod2", "default", map[string]any{
			"environment": "test",
		}, "2"),
		generatePod("pod3", "default_ignore", map[string]any{
			"environment": "production",
		}, "3"),
		generatePod("pod4", "default", map[string]any{
			"environment": "production",
		}, "4"),
	)
	time.Sleep(time.Millisecond * 100)
	assert.Len(t, consumer.Logs(), 2)
	assert.Equal(t, 2, consumer.Count())

	assert.NoError(t, r.Shutdown(ctx))
}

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
			mockClient := newMockDynamicClient()
			rCfg := createDefaultConfig().(*Config)
			rCfg.makeDynamicClient = mockClient.getMockDynamicClient
			rCfg.makeDiscoveryClient = getMockDiscoveryClient
			rCfg.Storage = tt.storageID
			rCfg.Objects = []*K8sObjectsConfig{
				{
					Name: "pods",
					Mode: k8sinventory.WatchMode,
				},
			}

			r, err := newReceiver(
				receivertest.NewNopSettings(metadata.Type),
				rCfg,
				consumertest.NewNop(),
			)
			require.NoError(t, err)
			require.NotNil(t, r)

			// Create host with storage extension if needed
			host := componenttest.NewNopHost()
			if tt.storageID != nil {
				storageHost := storagetest.NewStorageHost().WithInMemoryStorageExtension("file_storage")
				host = storageHost
			}

			err = r.Start(t.Context(), host)
			require.NoError(t, err)

			kr := r.(*k8sobjectsreceiver)

			if tt.expectStorageClient {
				assert.NotNil(t, kr.storageClient, "storage client should be initialized")
			} else {
				assert.Nil(t, kr.storageClient, "storage client should be nil")
			}

			err = r.Shutdown(t.Context())
			require.NoError(t, err)
		})
	}
}

func TestReceiverMultipleObjectsPersistence(t *testing.T) {
	mockClient := newMockDynamicClient()
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.Storage = new(storagetest.NewStorageID("file_storage"))
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name: "pods",
			Mode: k8sinventory.WatchMode,
		},
		{
			Name: "events",
			Mode: k8sinventory.WatchMode,
		},
		{
			Name: "myresources",
			Mode: k8sinventory.WatchMode,
		},
	}

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	host := storagetest.NewStorageHost().WithInMemoryStorageExtension("file_storage")

	err = r.Start(t.Context(), host)
	require.NoError(t, err)

	kr := r.(*k8sobjectsreceiver)

	// Storage client should be initialized because storage is configured
	assert.NotNil(t, kr.storageClient)

	err = r.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestReceiverStorageClientInitializedWhenConfigured(t *testing.T) {
	mockClient := newMockDynamicClient()
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.Storage = new(storagetest.NewStorageID("file_storage"))
	rCfg.Objects = []*K8sObjectsConfig{
		{
			Name: "pods",
			Mode: k8sinventory.WatchMode,
		},
		{
			Name: "events",
			Mode: k8sinventory.WatchMode,
		},
	}

	r, err := newReceiver(
		receivertest.NewNopSettings(metadata.Type),
		rCfg,
		consumertest.NewNop(),
	)
	require.NoError(t, err)

	host := storagetest.NewStorageHost().WithInMemoryStorageExtension("file_storage")

	err = r.Start(t.Context(), host)
	require.NoError(t, err)

	kr := r.(*k8sobjectsreceiver)

	// Storage client should be initialized whenever storage is configured
	assert.NotNil(t, kr.storageClient)

	err = r.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestLeaderCallbacksAreRaceFree(t *testing.T) {
	enableInformerObserver(t)
	// Race the OnLeading callback against Shutdown. Under `-race`, unsynchronized
	// access to kr.registry / kr.cancel / kr.stopped would trip the detector.
	fakeLeaderElection := &k8sleaderelectortest.FakeLeaderElection{}
	fakeHost := &k8sleaderelectortest.FakeHost{FakeLeaderElection: fakeLeaderElection}
	leaderElectorID := component.MustNewID("k8s_leader_elector")

	mockClient := newMockDynamicClient()
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.PullMode, Interval: 30 * time.Second},
	}
	rCfg.K8sLeaderElector = &leaderElectorID

	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), fakeHost))

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		fakeLeaderElection.InvokeOnLeading()
	}()
	go func() {
		defer wg.Done()
		_ = r.Shutdown(t.Context())
	}()
	wg.Wait()
}

func TestCacheSyncTimeoutFailsStart(t *testing.T) {
	enableInformerObserver(t)

	// Force every List against pods to fail so the informer cache never syncs.
	mockClient := newMockDynamicClient()
	mockClient.client.(*fake.FakeDynamicClient).PrependReactor("list", "pods", func(_ k8s_testing.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("simulated apiserver failure")
	})

	// Tight timeout keeps the test fast.
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.CacheSyncTimeout = 50 * time.Millisecond
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.WatchMode},
	}

	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumertest.NewNop())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Shutdown(t.Context()) })

	// Start must surface the timeout with the failing GVR named.
	err = r.Start(t.Context(), componenttest.NewNopHost())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "informer cache")
	assert.Contains(t, err.Error(), "pods")
}

func TestCacheSyncFailureErrorModes(t *testing.T) {
	enableInformerObserver(t)

	const syncErrMsg = "timed out waiting for informer cache to sync"
	const waitMsg = "informer cache not synced, still waiting"
	tests := []struct {
		errorMode   ErrorMode
		expectError bool
		expectLog   bool
	}{
		{errorMode: PropagateError, expectError: true},
		{errorMode: IgnoreError, expectLog: true},
		{errorMode: SilentError},
	}

	for _, tt := range tests {
		t.Run(string(tt.errorMode), func(t *testing.T) {
			// Pods never sync; events stays healthy so ignore/silent can be shown to keep going.
			mockClient := newMockDynamicClient()
			mockClient.client.(*fake.FakeDynamicClient).PrependReactor("list", "pods", func(_ k8s_testing.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("simulated apiserver failure")
			})

			rCfg := createDefaultConfig().(*Config)
			rCfg.makeDynamicClient = mockClient.getMockDynamicClient
			rCfg.makeDiscoveryClient = getMockDiscoveryClient
			rCfg.ErrorMode = tt.errorMode
			rCfg.CacheSyncTimeout = time.Second
			rCfg.Objects = []*K8sObjectsConfig{
				{Name: "pods", Mode: k8sinventory.WatchMode},
				{Name: "events", Group: "", Mode: k8sinventory.WatchMode},
			}

			core, logs := observer.New(zap.InfoLevel)
			settings := receivertest.NewNopSettings(metadata.Type)
			settings.Logger = zap.New(core)
			consumer := newMockLogConsumer()
			r, err := newReceiver(settings, rCfg, consumer)
			require.NoError(t, err)
			t.Cleanup(func() { _ = r.Shutdown(t.Context()) })

			podStarts := func() int {
				return logs.FilterMessage("starting informer and waiting for cache sync").
					FilterField(zap.String("gvr", schema.GroupVersionResource{Version: "v1", Resource: "pods"}.String())).Len()
			}

			err = r.Start(t.Context(), componenttest.NewNopHost())
			if tt.expectError {
				require.ErrorContains(t, err, syncErrMsg)
				assert.Never(t, func() bool { return podStarts() > 1 }, 200*time.Millisecond, 10*time.Millisecond, "propagate must not retry")
				return
			}
			require.NoError(t, err)
			assert.Zero(t, logs.FilterMessage(waitMsg).Len(), "Start must not wait for the failing object's cache sync")
			// An event created before the events handler syncs would land in the initial list and be suppressed.
			require.Eventually(t, func() bool {
				return logs.FilterMessage("informer cache synced, observer ready").
					FilterField(zap.String("gvr", schema.GroupVersionResource{Version: "v1", Resource: "events"}.String())).Len() > 0
			}, 5*time.Second, 10*time.Millisecond)

			_, err = mockClient.client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "events"}).
				Namespace("default").
				Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "v1",
					"kind":       "Event",
					"metadata":   map[string]any{"name": "event1", "namespace": "default", "resourceVersion": "1"},
				}}, metav1.CreateOptions{})
			require.NoError(t, err)
			assert.Eventually(t, func() bool { return consumer.Count() == 1 }, 5*time.Second, 10*time.Millisecond)

			if tt.expectLog {
				assert.Eventually(t, func() bool { return logs.FilterMessage(waitMsg).Len() > 1 }, 5*time.Second, 10*time.Millisecond)
			} else {
				assert.Never(t, func() bool { return logs.FilterMessage(waitMsg).Len() > 0 }, 1500*time.Millisecond, 50*time.Millisecond)
			}
			assert.Equal(t, 1, podStarts(), "the failing observer must keep waiting instead of restarting")
		})
	}
}

func TestCacheSyncFailureRecovers(t *testing.T) {
	enableInformerObserver(t)

	tests := []struct {
		name   string
		object K8sObjectsConfig
		// watchNewPod skips the pre-created pod and instead expects the watch event
		// for a pod created after the API recovers (include_initial_state stays false).
		watchNewPod bool
	}{
		{
			name:   "pull",
			object: K8sObjectsConfig{Name: "pods", Mode: k8sinventory.PullMode, Interval: time.Hour},
		},
		{
			name:   "pull/initial_delay",
			object: K8sObjectsConfig{Name: "pods", Mode: k8sinventory.PullMode, Interval: time.Hour, InitialDelay: 50 * time.Millisecond},
		},
		{
			name:        "watch",
			object:      K8sObjectsConfig{Name: "pods", Mode: k8sinventory.WatchMode},
			watchNewPod: true,
		},
	}

	for _, tt := range tests {
		for _, errorMode := range []ErrorMode{IgnoreError, SilentError} {
			t.Run(string(errorMode)+"/"+tt.name, func(t *testing.T) {
				var apiDown atomic.Bool
				var failedLists atomic.Int32
				apiDown.Store(true)
				mockClient := newMockDynamicClient()
				if !tt.watchNewPod {
					mockClient.createPods(generatePod("pod1", "default", nil, "1"))
				}
				mockClient.client.(*fake.FakeDynamicClient).PrependReactor("list", "pods", func(_ k8s_testing.Action) (bool, runtime.Object, error) {
					if apiDown.Load() {
						failedLists.Add(1)
						return true, nil, errors.New("simulated apiserver failure")
					}
					return false, nil, nil
				})

				rCfg := createDefaultConfig().(*Config)
				rCfg.makeDynamicClient = mockClient.getMockDynamicClient
				rCfg.makeDiscoveryClient = getMockDiscoveryClient
				rCfg.ErrorMode = errorMode
				rCfg.CacheSyncTimeout = 200 * time.Millisecond
				object := tt.object
				rCfg.Objects = []*K8sObjectsConfig{&object}

				core, logs := observer.New(zap.InfoLevel)
				settings := receivertest.NewNopSettings(metadata.Type)
				settings.Logger = zap.New(core)
				consumer := newMockLogConsumer()
				r, err := newReceiver(settings, rCfg, consumer)
				require.NoError(t, err)
				t.Cleanup(func() { _ = r.Shutdown(t.Context()) })

				require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
				require.Eventually(t, func() bool { return failedLists.Load() > 0 }, 5*time.Second, 10*time.Millisecond)
				assert.Zero(t, consumer.Count())

				apiDown.Store(false)
				if tt.watchNewPod {
					// A pod created before the handler syncs would land in the initial list and be suppressed.
					require.Eventually(t, func() bool {
						return logs.FilterMessage("informer cache synced, observer ready").Len() > 0
					}, 15*time.Second, 10*time.Millisecond)
					assert.Zero(t, consumer.Count())
					mockClient.createPods(generatePod("pod2", "default", nil, "2"))
				}
				assert.Eventually(t, func() bool { return consumer.Count() == 1 }, 15*time.Second, 50*time.Millisecond)
			})
		}
	}
}

func TestWatchSyncPeriodReemitsUnchangedObjects(t *testing.T) {
	enableInformerObserver(t)

	mockClient := newMockDynamicClient()
	mockClient.createPods(generatePod("pod1", "default", map[string]any{"environment": "production"}, "1"))

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.WatchSyncPeriod = time.Second
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.WatchMode, Namespaces: []string{"default"}},
	}
	require.NoError(t, rCfg.Validate())

	sink := new(consumertest.LogsSink)
	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, sink)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, r.Shutdown(t.Context())) })

	// include_initial_state is false and the pod never changes, so every record is a resync.
	require.Eventually(t, func() bool {
		return sink.LogRecordCount() >= 2
	}, 10*time.Second, 50*time.Millisecond, "expected the unchanged pod to be re-emitted on every resync")

	for _, logs := range sink.AllLogs() {
		records := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
		for i := 0; i < records.Len(); i++ {
			body := records.At(i).Body().Map()
			eventType, ok := body.Get("type")
			require.True(t, ok)
			assert.Equal(t, string(apiWatch.Modified), eventType.Str())
			object, ok := body.Get("object")
			require.True(t, ok)
			metadataVal, ok := object.Map().Get("metadata")
			require.True(t, ok)
			rv, ok := metadataVal.Map().Get("resourceVersion")
			require.True(t, ok)
			assert.Equal(t, "1", rv.Str())
		}
	}
}

func TestCacheSyncRetryStopsOnShutdown(t *testing.T) {
	enableInformerObserver(t)

	mockClient := newMockDynamicClient()
	mockClient.client.(*fake.FakeDynamicClient).PrependReactor("list", "pods", func(_ k8s_testing.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("simulated apiserver failure")
	})

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = IgnoreError
	rCfg.CacheSyncTimeout = 50 * time.Millisecond
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.WatchMode},
	}

	core, logs := observer.New(zap.InfoLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	r, err := newReceiver(settings, rCfg, consumertest.NewNop())
	require.NoError(t, err)

	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	require.Eventually(t, func() bool {
		return logs.FilterMessage("informer cache not synced, still waiting").Len() > 1
	}, 5*time.Second, 10*time.Millisecond)

	// Shutdown waits on the receiver WaitGroup, so returning proves the retry goroutine exited.
	done := make(chan error, 1)
	go func() { done <- r.Shutdown(t.Context()) }()
	select {
	case err = <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return while observer start was being retried")
	}
}

func TestCacheSyncShutdownNotLoggedAsRetry(t *testing.T) {
	enableInformerObserver(t)

	mockClient := newMockDynamicClient()
	mockClient.client.(*fake.FakeDynamicClient).PrependReactor("list", "pods", func(_ k8s_testing.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("simulated apiserver failure")
	})

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = IgnoreError
	rCfg.CacheSyncTimeout = time.Minute
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.PullMode, Interval: time.Hour, InitialDelay: 10 * time.Millisecond},
	}

	core, logs := observer.New(zap.InfoLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(core)
	r, err := newReceiver(settings, rCfg, consumertest.NewNop())
	require.NoError(t, err)

	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	require.Eventually(t, func() bool {
		return logs.FilterMessage("starting informer and waiting for cache sync").Len() > 0
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, r.Shutdown(t.Context()))
	assert.Zero(t, logs.FilterMessage("informer cache not synced, still waiting").Len())
}

func TestSharedInformerFactoryDedupesListAndWatch(t *testing.T) {
	enableInformerObserver(t)

	mockClient := newMockDynamicClient()
	mockClient.createPods(
		generatePod("pod1", "default", nil, "1"),
	)

	// Count List and Watch hits against the fake apiserver.
	var (
		listCalls  int
		watchCalls int
		mu         sync.Mutex
	)
	mockClient.client.(*fake.FakeDynamicClient).PrependReactor("list", "pods", func(_ k8s_testing.Action) (bool, runtime.Object, error) {
		mu.Lock()
		listCalls++
		mu.Unlock()
		return false, nil, nil
	})
	mockClient.client.(*fake.FakeDynamicClient).PrependWatchReactor("pods", func(_ k8s_testing.Action) (bool, apiWatch.Interface, error) {
		mu.Lock()
		watchCalls++
		mu.Unlock()
		return false, nil, nil
	})

	// Two objects, same scope (cluster-wide, no selectors), pull + watch.
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.PullMode, Interval: 30 * time.Second},
		{Name: "pods", Mode: k8sinventory.WatchMode},
	}

	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { _ = r.Shutdown(t.Context()) })

	// Wait until both calls have been observed.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return listCalls >= 1 && watchCalls >= 1
	}, time.Second, 10*time.Millisecond, "pull + watch should each fire at least once")

	// Keep watching for a bit to catch a late second List/Watch that would
	// indicate the informer factory wasn't actually shared. Never() fails if
	// the condition becomes true within the window.
	require.Never(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return listCalls > 1 || watchCalls > 1
	}, 300*time.Millisecond, 20*time.Millisecond, "pull + watch on the same scope should share one List and one Watch")
}

func TestStoragePersistenceSuppressesReDelivery(t *testing.T) {
	enableInformerObserver(t)
	// Seed the fake apiserver with two objects at RV 10 and 20.
	mockClient := newMockDynamicClient()
	mockClient.createPods(
		generatePod("pod1", "default", nil, "10"),
		generatePod("pod2", "default", nil, "20"),
	)

	// File-backed storage persists across storage-client instances (unlike the
	// in-memory variant, which resets per client).
	storageID := storagetest.NewStorageID("file_storage")
	host := storagetest.NewStorageHost().WithFileBackedStorageExtension("file_storage", t.TempDir())

	// Pre-populate the checkpoint above the seeded RVs, using the same
	// settings.ID the receiver will use (NewNopSettings randomizes the name).
	settings := receivertest.NewNopSettings(metadata.Type)
	primeStorage(t, host, storageID, settings.ID, "default", "pods", "25")

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.IncludeInitialState = true
	rCfg.Storage = &storageID
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.WatchMode, Namespaces: []string{"default"}},
	}

	consumer := newMockLogConsumer()
	r, err := newReceiver(settings, rCfg, consumer)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), host))
	t.Cleanup(func() { _ = r.Shutdown(t.Context()) })

	// Initial-list events for pod1/pod2 (RV 10, 20) are below the checkpoint (25) → suppressed.
	assert.Equal(t, 0, consumer.Count())

	// A newer object (RV 30) is above the checkpoint → delivered.
	mockClient.createPods(generatePod("pod3", "default", nil, "30"))
	require.Eventually(t, func() bool { return consumer.Count() == 1 }, time.Second, 10*time.Millisecond)
}

// forEachObserver runs fn once with the legacy observers and once with the
// informer observer gate enabled. Callers must not use t.Parallel because the
// gate lives in the global registry.
func forEachObserver(t *testing.T, fn func(t *testing.T)) {
	t.Run("legacy", fn)
	t.Run("informer", func(t *testing.T) {
		enableInformerObserver(t)
		fn(t)
	})
}

// enableInformerObserver flips the receiver.k8sobjects.useInformerObserver gate
// on for the duration of the test.
func enableInformerObserver(t *testing.T) {
	t.Helper()
	id := metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.ID()
	require.NoError(t, featuregate.GlobalRegistry().Set(id, true))
	t.Cleanup(func() { _ = featuregate.GlobalRegistry().Set(id, false) })
}

// primeStorage seeds a resourceVersion checkpoint for (namespace, resource)
// under the storage-client identity the receiver will use at runtime.
func primeStorage(t *testing.T, host component.Host, storageID, receiverID component.ID, namespace, resource, rv string) {
	t.Helper()
	ext, ok := host.GetExtensions()[storageID]
	require.True(t, ok)
	storageExt, ok := ext.(storage.Extension)
	require.True(t, ok)
	// Mirror the normalization getStorageClient applies to the receiver ID.
	normalizedID := component.MustNewIDWithName(strings.ReplaceAll(receiverID.Type().String(), "_", ""), receiverID.Name())
	client, err := storageExt.GetClient(t.Context(), component.KindReceiver, normalizedID, "")
	require.NoError(t, err)
	require.NoError(t, client.Set(t.Context(), checkpoint.CheckpointKey(namespace, resource), []byte(rv)))
	require.NoError(t, client.Close(t.Context()))
}

func TestDropManagedFieldsTransform(t *testing.T) {
	pod := generatePod("pod1", "default", map[string]any{"app": "web"}, "1")
	pod.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl", Operation: metav1.ManagedFieldsOperationApply}})

	got, err := dropManagedFields(pod)
	require.NoError(t, err)
	u, ok := got.(*unstructured.Unstructured)
	require.True(t, ok)
	assert.Nil(t, u.GetManagedFields())
	assert.Equal(t, "pod1", u.GetName())
	assert.Equal(t, map[string]string{"app": "web"}, u.GetLabels())

	_, err = dropManagedFields(u)
	require.NoError(t, err)

	tombstone := cache.DeletedFinalStateUnknown{Key: "default/pod1", Obj: pod}
	got, err = dropManagedFields(tombstone)
	require.NoError(t, err)
	assert.Equal(t, tombstone, got)
}

func TestDropManagedFields(t *testing.T) {
	for _, drop := range []bool{true, false} {
		t.Run(fmt.Sprintf("drop=%t", drop), func(t *testing.T) {
			enableInformerObserver(t)

			podWithManagedFields := func(name, rv string) *unstructured.Unstructured {
				pod := generatePod(name, "default", nil, rv)
				pod.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl", Operation: metav1.ManagedFieldsOperationApply}})
				return pod
			}
			mockClient := newMockDynamicClient()
			mockClient.createPods(podWithManagedFields("pod1", "1"))

			rCfg := createDefaultConfig().(*Config)
			rCfg.makeDynamicClient = mockClient.getMockDynamicClient
			rCfg.makeDiscoveryClient = getMockDiscoveryClient
			rCfg.DropManagedFields = drop
			rCfg.Objects = []*K8sObjectsConfig{
				{Name: "pods", Mode: k8sinventory.PullMode, Interval: 30 * time.Second},
				{Name: "pods", Mode: k8sinventory.WatchMode},
			}

			consumer := newMockLogConsumer()
			r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumer)
			require.NoError(t, err)
			require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
			t.Cleanup(func() { assert.NoError(t, r.Shutdown(t.Context())) })

			mockClient.createPods(podWithManagedFields("pod2", "2"))

			// Collect the metadata of every emitted object, unwrapping watch bodies.
			collect := func() (metadatas []pcommon.Map, watched bool) {
				for _, logs := range consumer.Logs() {
					for _, rl := range logs.ResourceLogs().All() {
						for _, sl := range rl.ScopeLogs().All() {
							for _, lr := range sl.LogRecords().All() {
								body := lr.Body().Map()
								if obj, ok := body.Get("object"); ok {
									body = obj.Map()
									watched = true
								}
								if md, ok := body.Get("metadata"); ok {
									metadatas = append(metadatas, md.Map())
								}
							}
						}
					}
				}
				return metadatas, watched
			}
			require.Eventually(t, func() bool {
				metadatas, watched := collect()
				return watched && len(metadatas) >= 2
			}, 5*time.Second, 10*time.Millisecond)

			metadatas, _ := collect()
			for _, md := range metadatas {
				_, found := md.Get("managedFields")
				assert.Equal(t, !drop, found)
			}
		})
	}
}

// slowListClient delays every List and records how many overlap. The fake client serializes
// its reactors, so the delay has to sit outside it.
type slowListClient struct {
	dynamic.Interface
	delay                 time.Duration
	inFlight, maxInFlight *atomic.Int32
}

// IsWatchListSemanticsUnSupported passes on the fake client's marker, so informers list
// instead of waiting for a streamed initial list the fake never sends.
func (slowListClient) IsWatchListSemanticsUnSupported() bool { return true }

func (c slowListClient) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return slowListResource{NamespaceableResourceInterface: c.Interface.Resource(gvr), c: c}
}

type slowListResource struct {
	dynamic.NamespaceableResourceInterface
	c slowListClient
}

func (r slowListResource) Namespace(ns string) dynamic.ResourceInterface {
	return slowListNamespaced{ResourceInterface: r.NamespaceableResourceInterface.Namespace(ns), c: r.c}
}

type slowListNamespaced struct {
	dynamic.ResourceInterface
	c slowListClient
}

func (r slowListNamespaced) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	n := r.c.inFlight.Add(1)
	defer r.c.inFlight.Add(-1)
	for {
		m := r.c.maxInFlight.Load()
		if n <= m || r.c.maxInFlight.CompareAndSwap(m, n) {
			break
		}
	}
	time.Sleep(r.c.delay)
	return r.ResourceInterface.List(ctx, opts)
}

func TestCacheSyncParallelism(t *testing.T) {
	for _, parallelism := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("parallelism=%d", parallelism), func(t *testing.T) {
			enableInformerObserver(t)

			var inFlight, maxInFlight atomic.Int32
			client := slowListClient{
				Interface:   newMockDynamicClient().client,
				delay:       300 * time.Millisecond,
				inFlight:    &inFlight,
				maxInFlight: &maxInFlight,
			}

			rCfg := createDefaultConfig().(*Config)
			rCfg.makeDynamicClient = func() (dynamic.Interface, error) { return client, nil }
			rCfg.makeDiscoveryClient = getMockDiscoveryClient
			rCfg.CacheSyncParallelism = parallelism
			rCfg.Objects = []*K8sObjectsConfig{
				{Name: "pods", Mode: k8sinventory.WatchMode},
				{Name: "events", Mode: k8sinventory.WatchMode},
				{Name: "events", Group: "events.k8s.io", Mode: k8sinventory.WatchMode},
				{Name: "myresources", Group: "group1", Mode: k8sinventory.PullMode, Interval: time.Hour},
			}

			r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumertest.NewNop())
			require.NoError(t, err)
			t.Cleanup(func() { _ = r.Shutdown(t.Context()) })
			require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

			// Each object's initial list overlaps only with the others started alongside it.
			assert.LessOrEqual(t, maxInFlight.Load(), int32(parallelism))
			if parallelism == 1 {
				assert.Equal(t, int32(1), maxInFlight.Load())
			} else {
				assert.GreaterOrEqual(t, maxInFlight.Load(), int32(2))
			}
		})
	}
}

// TestCacheSyncParallelismSharedState starts every object at once, including several that
// share an informer and several that resolve exclude_namespaces, and checks the receiver
// state they all write to.
func TestCacheSyncParallelismSharedState(t *testing.T) {
	enableInformerObserver(t)

	mockClient := newMockDynamicClient()
	mockClient.createNamespaces(
		generateNamespace("default", "1"),
		generateNamespace("other", "2"),
	)
	mockClient.createPods(
		generatePod("pod1", "default", map[string]any{"app": "a"}, "3"),
		generatePod("pod2", "default", map[string]any{"app": "b"}, "4"),
		generatePod("pod3", "other", map[string]any{"app": "c"}, "5"),
	)

	var inFlight, maxInFlight atomic.Int32
	client := slowListClient{
		Interface:   mockClient.client,
		delay:       100 * time.Millisecond,
		inFlight:    &inFlight,
		maxInFlight: &maxInFlight,
	}

	excludeOther := []strmatch.Config{{Regex: "^other$"}}
	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = func() (dynamic.Interface, error) { return client, nil }
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.IncludeInitialState = true
	rCfg.Objects = []*K8sObjectsConfig{
		// Same GVR and scope: one shared informer, three handlers.
		{Name: "pods", Mode: k8sinventory.WatchMode},
		{Name: "pods", Mode: k8sinventory.WatchMode},
		{Name: "pods", Mode: k8sinventory.WatchMode},
		// Each lists namespaces and rewrites its own Namespaces.
		{Name: "pods", Mode: k8sinventory.WatchMode, ExcludeNamespaces: excludeOther},
		{Name: "pods", Mode: k8sinventory.WatchMode, ExcludeNamespaces: excludeOther},
		{Name: "events", Mode: k8sinventory.WatchMode},
		{Name: "myresources", Group: "group1", Mode: k8sinventory.WatchMode},
	}
	rCfg.CacheSyncParallelism = len(rCfg.Objects)

	consumer := newMockLogConsumer()
	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumer)
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	assert.GreaterOrEqual(t, maxInFlight.Load(), int32(2), "starts did not overlap")

	kr := r.(*k8sobjectsreceiver)
	kr.mu.Lock()
	assert.Len(t, kr.stopperChanList, len(rCfg.Objects))
	kr.mu.Unlock()

	// 3 unfiltered watchers x 3 pods, plus 2 filtered watchers x the 2 pods in "default".
	const want = 3*3 + 2*2
	assert.Eventually(t, func() bool { return consumer.Count() == want },
		5*time.Second, 10*time.Millisecond, "got %d initial records", consumer.Count())

	require.NoError(t, r.Shutdown(t.Context()))

	// Every observer was registered for shutdown, so nothing is emitted afterwards.
	mockClient.createPods(generatePod("pod4", "default", map[string]any{"app": "d"}, "6"))
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, want, consumer.Count())
}

// TestCacheSyncParallelismBackgroundSync pins the documented scope of the limit: with
// error_mode ignore, Start does not wait for cache sync, so syncs are not limited.
func TestCacheSyncParallelismBackgroundSync(t *testing.T) {
	enableInformerObserver(t)

	var inFlight, maxInFlight atomic.Int32
	client := slowListClient{
		Interface:   newMockDynamicClient().client,
		delay:       time.Second,
		inFlight:    &inFlight,
		maxInFlight: &maxInFlight,
	}

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = func() (dynamic.Interface, error) { return client, nil }
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = IgnoreError
	rCfg.CacheSyncParallelism = 1
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.WatchMode},
		{Name: "events", Mode: k8sinventory.WatchMode},
		{Name: "events", Group: "events.k8s.io", Mode: k8sinventory.WatchMode},
	}

	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumertest.NewNop())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Shutdown(t.Context()) })
	started := time.Now()
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))

	// Start returned without waiting for any initial list.
	assert.Less(t, time.Since(started), client.delay/2)
	// And the lists overlap even though the limit is 1.
	assert.Eventually(t, func() bool { return maxInFlight.Load() >= 2 },
		5*time.Second, 10*time.Millisecond)
}

func TestCacheSyncParallelismReportsEveryFailure(t *testing.T) {
	enableInformerObserver(t)

	mockClient := newMockDynamicClient()
	mockClient.client.(*fake.FakeDynamicClient).PrependReactor("list", "*", func(_ k8s_testing.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("simulated apiserver failure")
	})

	rCfg := createDefaultConfig().(*Config)
	rCfg.makeDynamicClient = mockClient.getMockDynamicClient
	rCfg.makeDiscoveryClient = getMockDiscoveryClient
	rCfg.ErrorMode = PropagateError
	rCfg.CacheSyncTimeout = 50 * time.Millisecond
	rCfg.CacheSyncParallelism = 2
	rCfg.Objects = []*K8sObjectsConfig{
		{Name: "pods", Mode: k8sinventory.WatchMode},
		{Name: "events", Group: "events.k8s.io", Mode: k8sinventory.WatchMode},
	}

	r, err := newReceiver(receivertest.NewNopSettings(metadata.Type), rCfg, consumertest.NewNop())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Shutdown(t.Context()) })

	err = r.Start(t.Context(), componenttest.NewNopHost())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pods")
	assert.Contains(t, err.Error(), "events.k8s.io")
}
