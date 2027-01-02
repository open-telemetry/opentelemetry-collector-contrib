// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobserver

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"k8s.io/client-go/tools/cache"
	framework "k8s.io/client-go/tools/cache/testing"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer/k8sobserver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
)

const (
	serviceHostEnv = "KUBERNETES_SERVICE_HOST"
	servicePortEnv = "KUBERNETES_SERVICE_PORT"
)

func mockServiceHost(tb testing.TB, c *Config) {
	c.APIConfig.AuthType = k8sconfig.AuthTypeNone
	tb.Setenv(serviceHostEnv, "mock")
	tb.Setenv(servicePortEnv, "12345")
}

func TestNewExtension(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	mockServiceHost(t, config)

	ext, err := newObserver(config, extensiontest.NewNopSettings(factory.Type()))
	require.NoError(t, err)
	require.NotNil(t, ext)
}

func TestExtensionObserveServices(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	config.ObserveServices = true
	config.ObservePods = false // avoid causing data race when multiple test cases running in the same process using podListerWatcher
	mockServiceHost(t, config)

	set := extensiontest.NewNopSettings(factory.Type())
	set.ID = component.NewID(metadata.Type)
	ext, err := newObserver(config, set)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obs := ext.(*k8sObserver)
	serviceListerWatcher := framework.NewFakeControllerSource()
	obs.serviceListerWatchers = []cache.ListerWatcher{serviceListerWatcher}

	serviceListerWatcher.Add(serviceWithClusterIP)

	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

	sink := &endpointSink{}
	obs.ListAndWatch(sink)

	requireSink(t, sink, func() bool {
		return len(sink.added) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/service-1-UID",
		Target: "service-1.default.svc.cluster.local",
		Details: &observer.K8sService{
			Name:      "service-1",
			Namespace: "default",
			UID:       "service-1-UID",
			Labels: map[string]string{
				"env": "prod",
			},
			ClusterIP:   "1.2.3.4",
			ServiceType: "ClusterIP",
		},
	}, sink.added[0])

	serviceListerWatcher.Modify(serviceWithClusterIPV2)

	requireSink(t, sink, func() bool {
		return len(sink.changed) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/service-1-UID",
		Target: "service-1.default.svc.cluster.local",
		Details: &observer.K8sService{
			Name:      "service-1",
			Namespace: "default",
			UID:       "service-1-UID",
			Labels: map[string]string{
				"env":             "prod",
				"service-version": "2",
			},
			ClusterIP:   "1.2.3.4",
			ServiceType: "ClusterIP",
		},
	}, sink.changed[0])

	serviceListerWatcher.Delete(serviceWithClusterIPV2)

	requireSink(t, sink, func() bool {
		return len(sink.removed) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/service-1-UID",
		Target: "service-1.default.svc.cluster.local",
		Details: &observer.K8sService{
			Name:      "service-1",
			Namespace: "default",
			UID:       "service-1-UID",
			Labels: map[string]string{
				"env":             "prod",
				"service-version": "2",
			},
			ClusterIP:   "1.2.3.4",
			ServiceType: "ClusterIP",
		},
	}, sink.removed[0])

	require.NoError(t, ext.Shutdown(t.Context()))
}

func TestExtensionObservePods(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	mockServiceHost(t, config)

	set := extensiontest.NewNopSettings(factory.Type())
	set.ID = component.NewID(metadata.Type)
	ext, err := newObserver(config, set)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obs := ext.(*k8sObserver)
	podListerWatcher := framework.NewFakeControllerSource()
	obs.podListerWatchers = []cache.ListerWatcher{podListerWatcher}

	podListerWatcher.Add(pod1V1)

	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

	sink := &endpointSink{}
	obs.ListAndWatch(sink)

	requireSink(t, sink, func() bool {
		return len(sink.added) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/pod1-UID",
		Target: "1.2.3.4",
		Details: &observer.Pod{
			Name:      "pod1",
			Namespace: "default",
			UID:       "pod1-UID",
			Labels: map[string]string{
				"env": "prod",
			},
		},
	}, sink.added[0])

	podListerWatcher.Modify(pod1V2)

	requireSink(t, sink, func() bool {
		return len(sink.changed) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/pod1-UID",
		Target: "1.2.3.4",
		Details: &observer.Pod{
			Name:      "pod1",
			Namespace: "default",
			UID:       "pod1-UID",
			Labels: map[string]string{
				"env":         "prod",
				"pod-version": "2",
			},
		},
	}, sink.changed[0])

	podListerWatcher.Delete(pod1V2)

	requireSink(t, sink, func() bool {
		return len(sink.removed) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/pod1-UID",
		Target: "1.2.3.4",
		Details: &observer.Pod{
			Name:      "pod1",
			Namespace: "default",
			UID:       "pod1-UID",
			Labels: map[string]string{
				"env":         "prod",
				"pod-version": "2",
			},
		},
	}, sink.removed[0])

	require.NoError(t, ext.Shutdown(t.Context()))
}

func TestExtensionObservePodsMissedDelete(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	mockServiceHost(t, config)

	set := extensiontest.NewNopSettings(factory.Type())
	set.ID = component.NewID(metadata.Type)
	ext, err := newObserver(config, set)
	require.NoError(t, err)

	obs := ext.(*k8sObserver)
	podListerWatcher := framework.NewFakeControllerSource()
	obs.podListerWatchers = []cache.ListerWatcher{podListerWatcher}
	podListerWatcher.Add(pod1V1)

	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

	sink := &endpointSink{}
	obs.ListAndWatch(sink)

	requireSink(t, sink, func() bool {
		return len(sink.added) == 1
	})

	// The pod is deleted without a delete event reaching the informer. It finds the pod gone
	// when it lists the pods again after its watch is broken.
	podListerWatcher.DeleteDropWatch(pod1V1)
	podListerWatcher.ResetWatch()

	// The informer lists again only after its watch is broken and it backed off.
	require.Eventually(t, func() bool {
		sink.Lock()
		defer sink.Unlock()
		return len(sink.removed) == 1
	}, 30*time.Second, 10*time.Millisecond, "the endpoint of the pod was not removed")
	sink.Lock()
	assert.Equal(t, observer.EndpointID("k8s_observer/pod1-UID"), sink.removed[0].ID)
	sink.Unlock()

	require.NoError(t, ext.Shutdown(t.Context()))
}

func TestExtensionInitNamespacedListWatchers(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)

	config.Namespaces = []string{"my-namespace", "my-other-namespace"}
	config.ObservePods = true
	config.ObserveIngresses = true
	config.ObserveServices = true
	config.ObserveEndpointSlices = true

	mockServiceHost(t, config)

	set := extensiontest.NewNopSettings(factory.Type())
	set.ID = component.NewID(metadata.Type)
	ext, err := newObserver(config, set)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obs := ext.(*k8sObserver)

	// as the namespace is an internal attribute of the created list watchers, we cannot verify this here, but
	// make sure we have the expected number of watchers
	require.Len(t, obs.podListerWatchers, 2)
	require.Len(t, obs.ingressListerWatchers, 2)
	require.Len(t, obs.serviceListerWatchers, 2)
	require.Len(t, obs.endpointSliceListerWatchers, 2)
}

func TestExtensionEndpointSliceWatchersConfig(t *testing.T) {
	t.Run("disabled flag creates no endpointslice or service watchers", func(t *testing.T) {
		factory := NewFactory()
		config := factory.CreateDefaultConfig().(*Config)
		config.ObservePods = true
		config.ObserveServices = false
		config.ObserveEndpointSlices = false
		mockServiceHost(t, config)

		ext, err := newObserver(config, extensiontest.NewNopSettings(factory.Type()))
		require.NoError(t, err)
		obs := ext.(*k8sObserver)
		assert.Nil(t, obs.endpointSliceListerWatchers)
		assert.Nil(t, obs.serviceListerWatchers)
	})

	t.Run("enabled endpointslice without observe_services still creates service watcher", func(t *testing.T) {
		factory := NewFactory()
		config := factory.CreateDefaultConfig().(*Config)
		config.ObservePods = false
		config.ObserveServices = false
		config.ObserveEndpointSlices = true
		mockServiceHost(t, config)

		ext, err := newObserver(config, extensiontest.NewNopSettings(factory.Type()))
		require.NoError(t, err)
		obs := ext.(*k8sObserver)
		require.Len(t, obs.endpointSliceListerWatchers, 1)
		require.Len(t, obs.serviceListerWatchers, 1)
	})
}

func TestExtensionObserveNodes(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	config.ObservePods = false // avoid causing data race when multiple test cases running in the same process using podListerWatcher
	mockServiceHost(t, config)

	set := extensiontest.NewNopSettings(factory.Type())
	set.ID = component.NewID(metadata.Type)
	ext, err := newObserver(config, set)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obs := ext.(*k8sObserver)
	nodeListerWatcher := framework.NewFakeControllerSource()
	obs.nodeListerWatcher = nodeListerWatcher

	nodeListerWatcher.Add(node1V1)

	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

	sink := &endpointSink{}
	obs.ListAndWatch(sink)

	requireSink(t, sink, func() bool {
		return len(sink.added) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/node1-uid",
		Target: "internalIP",
		Details: &observer.K8sNode{
			UID:                 "uid",
			Annotations:         map[string]string{"annotation-key": "annotation-value"},
			Labels:              map[string]string{"label-key": "label-value"},
			Name:                "node1",
			InternalIP:          "internalIP",
			InternalDNS:         "internalDNS",
			Hostname:            "localhost",
			ExternalIP:          "externalIP",
			ExternalDNS:         "externalDNS",
			KubeletEndpointPort: 1234,
		},
	}, sink.added[0])

	nodeListerWatcher.Modify(node1V2)

	requireSink(t, sink, func() bool {
		return len(sink.changed) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/node1-uid",
		Target: "internalIP",
		Details: &observer.K8sNode{
			UID:         "uid",
			Annotations: map[string]string{"annotation-key": "annotation-value"},
			Labels: map[string]string{
				"label-key":    "label-value",
				"node-version": "2",
			},
			Name:                "node1",
			InternalIP:          "internalIP",
			InternalDNS:         "internalDNS",
			Hostname:            "localhost",
			ExternalIP:          "externalIP",
			ExternalDNS:         "externalDNS",
			KubeletEndpointPort: 1234,
		},
	}, sink.changed[0])

	nodeListerWatcher.Delete(node1V2)

	requireSink(t, sink, func() bool {
		return len(sink.removed) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/node1-uid",
		Target: "internalIP",
		Details: &observer.K8sNode{
			UID:         "uid",
			Annotations: map[string]string{"annotation-key": "annotation-value"},
			Labels: map[string]string{
				"label-key":    "label-value",
				"node-version": "2",
			},
			Name:                "node1",
			InternalIP:          "internalIP",
			InternalDNS:         "internalDNS",
			Hostname:            "localhost",
			ExternalIP:          "externalIP",
			ExternalDNS:         "externalDNS",
			KubeletEndpointPort: 1234,
		},
	}, sink.removed[0])

	require.NoError(t, ext.Shutdown(t.Context()))
}

func TestExtensionObserveIngresses(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	config.ObservePods = false // avoid causing data race when multiple test cases running in the same process using podListerWatcher
	config.ObserveIngresses = true
	mockServiceHost(t, config)

	set := extensiontest.NewNopSettings(factory.Type())
	set.ID = component.NewID(metadata.Type)
	ext, err := newObserver(config, set)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obs := ext.(*k8sObserver)
	ingressListerWatcher := framework.NewFakeControllerSource()
	obs.ingressListerWatchers = []cache.ListerWatcher{ingressListerWatcher}

	ingressListerWatcher.Add(ingress)

	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

	sink := &endpointSink{}
	obs.ListAndWatch(sink)

	requireSink(t, sink, func() bool {
		return len(sink.added) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/ingress-1-UID/host-1/",
		Target: "https://host-1/",
		Details: &observer.K8sIngress{
			Name:      "application-ingress",
			UID:       "k8s_observer/ingress-1-UID/host-1/",
			Labels:    map[string]string{"env": "prod"},
			Namespace: "default",
			Scheme:    "https",
			Host:      "host-1",
			Path:      "/",
		},
	}, sink.added[0])

	ingressListerWatcher.Modify(ingressV2)

	requireSink(t, sink, func() bool {
		return len(sink.changed) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/ingress-1-UID/host-1/",
		Target: "https://host-1/",
		Details: &observer.K8sIngress{
			Name:      "application-ingress",
			UID:       "k8s_observer/ingress-1-UID/host-1/",
			Labels:    map[string]string{"env": "hardening"},
			Namespace: "default",
			Scheme:    "https",
			Host:      "host-1",
			Path:      "/",
		},
	}, sink.changed[0])

	ingressListerWatcher.Delete(ingressV2)

	requireSink(t, sink, func() bool {
		return len(sink.removed) == 1
	})

	assert.Equal(t, observer.Endpoint{
		ID:     "k8s_observer/ingress-1-UID/host-1/",
		Target: "https://host-1/",
		Details: &observer.K8sIngress{
			Name:      "application-ingress",
			UID:       "k8s_observer/ingress-1-UID/host-1/",
			Labels:    map[string]string{"env": "hardening"},
			Namespace: "default",
			Scheme:    "https",
			Host:      "host-1",
			Path:      "/",
		},
	}, sink.removed[0])

	require.NoError(t, ext.Shutdown(t.Context()))
}

func snapshotSink(sink *endpointSink) (added, changed, removed []observer.Endpoint) {
	sink.Lock()
	defer sink.Unlock()
	return slices.Clone(sink.added), slices.Clone(sink.changed), slices.Clone(sink.removed)
}

func startObserverWithCleanup(t *testing.T, ext extension.Extension) func() {
	t.Helper()
	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))
	var once sync.Once
	shutdown := func() {
		once.Do(func() {
			assert.NoError(t, ext.Shutdown(context.WithoutCancel(t.Context())))
		})
	}
	t.Cleanup(shutdown)
	return shutdown
}

func TestExtensionObserveEndpointSlices(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	config.ObservePods = false
	config.ObserveServices = false
	config.ObserveEndpointSlices = true
	mockServiceHost(t, config)

	set := extensiontest.NewNopSettings(factory.Type())
	set.ID = component.NewID(metadata.Type)
	ext, err := newObserver(config, set)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obs := ext.(*k8sObserver)
	sliceListerWatcher := framework.NewFakeControllerSource()
	serviceListerWatcher := framework.NewFakeControllerSource()
	obs.endpointSliceListerWatchers = []cache.ListerWatcher{sliceListerWatcher}
	obs.serviceListerWatchers = []cache.ListerWatcher{serviceListerWatcher}

	sliceListerWatcher.Add(endpointSlice1)
	serviceListerWatcher.Add(serviceWithClusterIP)

	shutdown := startObserverWithCleanup(t, ext)

	sink := &endpointSink{}
	obs.ListAndWatch(sink)

	const expectedID = observer.EndpointID("k8s_observer/default/service-1/10.0.0.1:8080/TCP/http")

	requireSink(t, sink, func() bool {
		return len(sink.added) == 1
	})

	added, _, _ := snapshotSink(sink)
	require.Len(t, added, 1)

	assert.Equal(t, expectedID, added[0].ID)
	assert.Equal(t, "10.0.0.1:8080", added[0].Target)
	assert.Equal(t, observer.K8sEndpointSliceType, added[0].Details.Type())

	// Annotating the Service after the EndpointSlice has already appeared must trigger OnChange.
	annotatedService := serviceWithClusterIP.DeepCopy()
	annotatedService.Annotations = map[string]string{"annotation_1": "value_1"}
	serviceListerWatcher.Modify(annotatedService)

	requireSink(t, sink, func() bool {
		return len(sink.changed) == 1
	})

	_, changed, _ := snapshotSink(sink)
	require.Len(t, changed, 1)
	assert.Equal(t, map[string]string{"annotation_1": "value_1"}, changed[0].Details.(*observer.K8sEndpointSlice).Service.Annotations)

	sliceListerWatcher.Delete(endpointSlice1)

	requireSink(t, sink, func() bool {
		return len(sink.removed) == 1
	})

	// Stop the observer before asserting the complete notification history so no late k8s.service
	// emissions can slip past.
	shutdown()

	added, changed, removed := snapshotSink(sink)
	require.Len(t, added, 1)
	require.Len(t, changed, 1)
	require.Len(t, removed, 1)
	for _, ep := range []observer.Endpoint{added[0], changed[0], removed[0]} {
		assert.Equal(t, expectedID, ep.ID)
		assert.Equal(t, observer.K8sEndpointSliceType, ep.Details.Type())
	}
}

func TestExtensionShutdownIdempotent(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	mockServiceHost(t, config)

	ext, err := newObserver(config, extensiontest.NewNopSettings(factory.Type()))
	require.NoError(t, err)
	obs := ext.(*k8sObserver)

	require.NoError(t, ext.Shutdown(t.Context()))
	select {
	case <-obs.stop:
	default:
		t.Fatal("expected stop channel to be closed after Shutdown")
	}
	require.NotPanics(t, func() {
		require.NoError(t, ext.Shutdown(t.Context()))
	})
}
