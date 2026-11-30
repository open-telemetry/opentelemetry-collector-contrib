// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobserver

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	v1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
)

func newTestHandler() *handler {
	h := &handler{
		idNamespace: "test-1",
		endpoints:   &sync.Map{},
		logger:      zap.NewNop(),
	}
	return h
}

func TestPodEndpointsAdded(t *testing.T) {
	th := newTestHandler()
	th.OnAdd(podWithNamedPorts, true)
	assert.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/pod-2-UID",
			Target: "1.2.3.4",
			Details: &observer.Pod{
				Name:      "pod-2",
				Namespace: "default",
				UID:       "pod-2-UID",
				Labels:    map[string]string{"env": "prod"},
			},
		},
		{
			ID:     "test-1/pod-2-UID/container-2",
			Target: "1.2.3.4",
			Details: &observer.PodContainer{
				Name:        "container-2",
				Image:       "container-image-2",
				ContainerID: "a808232bb4a57d421bb16f20dc9ab2a441343cb0aae8c369dc375838c7a49fd7",
				Pod: observer.Pod{
					Name:      "pod-2",
					Namespace: "default",
					UID:       "pod-2-UID",
					Labels:    map[string]string{"env": "prod"},
				},
			},
		},
		{
			ID:     "test-1/pod-2-UID/https(443)",
			Target: "1.2.3.4:443",
			Details: &observer.Port{
				Name: "https",
				Pod: observer.Pod{
					Namespace: "default",
					UID:       "pod-2-UID",
					Name:      "pod-2",
					Labels:    map[string]string{"env": "prod"},
				},
				Port:           443,
				Transport:      observer.ProtocolTCP,
				ContainerName:  "container-2",
				ContainerID:    "a808232bb4a57d421bb16f20dc9ab2a441343cb0aae8c369dc375838c7a49fd7",
				ContainerImage: "container-image-2",
			},
		},
	}, th.ListEndpoints())
}

func TestPodEndpointsRemoved(t *testing.T) {
	th := newTestHandler()
	th.OnAdd(podWithNamedPorts, true)
	th.OnDelete(podWithNamedPorts)
	assert.Empty(t, th.ListEndpoints())
}

func TestPodEndpointsChanged(t *testing.T) {
	th := newTestHandler()
	// Nothing changed.
	th.OnUpdate(podWithNamedPorts, podWithNamedPorts)
	require.Empty(t, th.ListEndpoints())

	// Labels changed.
	changedLabels := podWithNamedPorts.DeepCopy()
	changedLabels.Labels["new-label"] = "value"
	th.OnUpdate(podWithNamedPorts, changedLabels)

	endpoints := th.ListEndpoints()
	require.ElementsMatch(t,
		[]observer.EndpointID{"test-1/pod-2-UID", "test-1/pod-2-UID/container-2", "test-1/pod-2-UID/https(443)"},
		[]observer.EndpointID{endpoints[0].ID, endpoints[1].ID, endpoints[2].ID},
	)

	// Running state changed, one added and one removed.
	updatedPod := podWithNamedPorts.DeepCopy()
	updatedPod.Labels["updated-label"] = "true"
	th.OnUpdate(podWithNamedPorts, updatedPod)
	require.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/pod-2-UID",
			Target: "1.2.3.4",
			Details: &observer.Pod{
				Name:      "pod-2",
				Namespace: "default",
				UID:       "pod-2-UID",
				Labels:    map[string]string{"env": "prod", "updated-label": "true"},
			},
		},
		{
			ID:     "test-1/pod-2-UID/container-2",
			Target: "1.2.3.4",
			Details: &observer.PodContainer{
				Name:        "container-2",
				Image:       "container-image-2",
				ContainerID: "a808232bb4a57d421bb16f20dc9ab2a441343cb0aae8c369dc375838c7a49fd7",
				Pod: observer.Pod{
					Name:      "pod-2",
					Namespace: "default",
					UID:       "pod-2-UID",
					Labels:    map[string]string{"env": "prod", "updated-label": "true"},
				},
			},
		},
		{
			ID:     "test-1/pod-2-UID/https(443)",
			Target: "1.2.3.4:443",
			Details: &observer.Port{
				Name: "https", Pod: observer.Pod{
					Name:      "pod-2",
					Namespace: "default",
					UID:       "pod-2-UID",
					Labels:    map[string]string{"env": "prod", "updated-label": "true"},
				},
				Port:           443,
				Transport:      observer.ProtocolTCP,
				ContainerName:  "container-2",
				ContainerID:    "a808232bb4a57d421bb16f20dc9ab2a441343cb0aae8c369dc375838c7a49fd7",
				ContainerImage: "container-image-2",
			},
		},
	}, th.ListEndpoints())
}

func TestServiceEndpointsAdded(t *testing.T) {
	th := newTestHandler()
	th.OnAdd(serviceWithClusterIP, true)
	assert.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/service-1-UID",
			Target: "service-1.default.svc.cluster.local",
			Details: &observer.K8sService{
				Name:        "service-1",
				Namespace:   "default",
				UID:         "service-1-UID",
				Labels:      map[string]string{"env": "prod"},
				ServiceType: "ClusterIP",
				ClusterIP:   "1.2.3.4",
			},
		},
	}, th.ListEndpoints())
}

func TestServiceEndpointsRemoved(t *testing.T) {
	th := newTestHandler()
	th.OnAdd(serviceWithClusterIP, true)
	th.OnDelete(serviceWithClusterIP)
	assert.Empty(t, th.ListEndpoints())
}

func TestServiceEndpointsChanged(t *testing.T) {
	th := newTestHandler()
	// Nothing changed.
	th.OnUpdate(serviceWithClusterIP, serviceWithClusterIP)
	require.Empty(t, th.ListEndpoints())

	// Labels changed.
	changedLabels := serviceWithClusterIP.DeepCopy()
	changedLabels.Labels["new-label"] = "value"
	th.OnUpdate(serviceWithClusterIP, changedLabels)

	endpoints := th.ListEndpoints()
	require.ElementsMatch(t,
		[]observer.EndpointID{"test-1/service-1-UID"},
		[]observer.EndpointID{endpoints[0].ID},
	)

	// Running state changed, one added and one removed.
	updatedService := serviceWithClusterIP.DeepCopy()
	updatedService.Labels["updated-label"] = "true"
	th.OnUpdate(serviceWithClusterIP, updatedService)
	require.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/service-1-UID",
			Target: "service-1.default.svc.cluster.local",
			Details: &observer.K8sService{
				Name:        "service-1",
				Namespace:   "default",
				UID:         "service-1-UID",
				Labels:      map[string]string{"env": "prod", "updated-label": "true"},
				ServiceType: "ClusterIP",
				ClusterIP:   "1.2.3.4",
			},
		},
	}, th.ListEndpoints())
}

func TestIngressEndpointsAdded(t *testing.T) {
	th := newTestHandler()
	th.OnAdd(ingress, true)
	assert.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/ingress-1-UID/host-1/",
			Target: "https://host-1/",
			Details: &observer.K8sIngress{
				Name:      "application-ingress",
				Namespace: "default",
				UID:       "test-1/ingress-1-UID/host-1/",
				Labels:    map[string]string{"env": "prod"},
				Scheme:    "https",
				Host:      "host-1",
				Path:      "/",
			},
		},
	}, th.ListEndpoints())
}

func TestIngressEndpointsRemoved(t *testing.T) {
	th := newTestHandler()
	th.OnAdd(ingress, true)
	th.OnDelete(ingress)
	assert.Empty(t, th.ListEndpoints())
}

func TestIngressEndpointsChanged(t *testing.T) {
	th := newTestHandler()
	// Nothing changed.
	th.OnUpdate(ingress, ingress)
	require.Empty(t, th.ListEndpoints())

	// Labels changed.
	changedLabels := ingress.DeepCopy()
	changedLabels.Labels["new-label"] = "value"
	th.OnUpdate(ingress, changedLabels)

	endpoints := th.ListEndpoints()
	require.ElementsMatch(t,
		[]observer.EndpointID{"test-1/ingress-1-UID/host-1/"},
		[]observer.EndpointID{endpoints[0].ID},
	)

	// Running state changed, one added and one removed.
	updatedIngress := ingress.DeepCopy()
	updatedIngress.Labels["updated-label"] = "true"
	th.OnUpdate(ingress, updatedIngress)
	require.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/ingress-1-UID/host-1/",
			Target: "https://host-1/",
			Details: &observer.K8sIngress{
				Name:      "application-ingress",
				Namespace: "default",
				UID:       "test-1/ingress-1-UID/host-1/",
				Labels:    map[string]string{"env": "prod", "updated-label": "true"},
				Scheme:    "https",
				Host:      "host-1",
				Path:      "/",
			},
		},
	}, th.ListEndpoints())
}

func TestNodeEndpointsAdded(t *testing.T) {
	th := newTestHandler()
	th.OnAdd(node1V1, true)
	assert.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/node1-uid",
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
		},
	}, th.ListEndpoints())
}

func TestNodeEndpointsRemoved(t *testing.T) {
	th := newTestHandler()
	th.OnAdd(node1V1, true)
	th.OnDelete(node1V1)
	assert.Empty(t, th.ListEndpoints())
}

func TestNodeEndpointsChanged(t *testing.T) {
	th := newTestHandler()
	// Nothing changed.
	th.OnUpdate(node1V1, node1V1)
	require.Empty(t, th.ListEndpoints())

	// Labels changed.
	changedLabels := node1V1.DeepCopy()
	changedLabels.Labels["new-label"] = "value"
	th.OnUpdate(node1V1, changedLabels)
	assert.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/node1-uid",
			Target: "internalIP",
			Details: &observer.K8sNode{
				UID:         "uid",
				Annotations: map[string]string{"annotation-key": "annotation-value"},
				Labels: map[string]string{
					"label-key": "label-value",
					"new-label": "value",
				},
				Name:                "node1",
				InternalIP:          "internalIP",
				InternalDNS:         "internalDNS",
				Hostname:            "localhost",
				ExternalIP:          "externalIP",
				ExternalDNS:         "externalDNS",
				KubeletEndpointPort: 1234,
			},
		},
	}, th.ListEndpoints())

	// Running state changed, one added and one removed.
	updatedNode := node1V1.DeepCopy()
	updatedNode.Labels["updated-label"] = "true"
	th.OnUpdate(node1V1, updatedNode)
	assert.ElementsMatch(t, []observer.Endpoint{
		{
			ID:     "test-1/node1-uid",
			Target: "internalIP",
			Details: &observer.K8sNode{
				UID:         "uid",
				Annotations: map[string]string{"annotation-key": "annotation-value"},
				Labels: map[string]string{
					"label-key":     "label-value",
					"updated-label": "true",
				},
				Name:                "node1",
				InternalIP:          "internalIP",
				InternalDNS:         "internalDNS",
				Hostname:            "localhost",
				ExternalIP:          "externalIP",
				ExternalDNS:         "externalDNS",
				KubeletEndpointPort: 1234,
			},
		},
	}, th.ListEndpoints())
}

func TestEndpointSliceListJoinLifecycle(t *testing.T) {
	th := newTestHandler()
	sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	serviceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	th.addEndpointSliceStore(sliceStore)
	th.addServiceStore(serviceStore)

	// Slice present before Service: skip until Service is cached.
	require.NoError(t, sliceStore.Add(endpointSlice1))
	assert.Empty(t, th.ListEndpoints())

	// Add Service: endpoint appears with joined Service metadata.
	svc := serviceWithClusterIP.DeepCopy()
	require.NoError(t, serviceStore.Add(svc))
	endpoints := th.ListEndpoints()
	require.Len(t, endpoints, 1)
	assert.Equal(t, observer.EndpointID("test-1/default/service-1/10.0.0.1:8080/TCP/http"), endpoints[0].ID)
	assert.Equal(t, "10.0.0.1:8080", endpoints[0].Target)

	// Annotate Service after Slice is already cached: next ListEndpoints reflects the annotation.
	annotatedSvc := svc.DeepCopy()
	annotatedSvc.Annotations = map[string]string{"prometheus.io/scrape": "true"}
	require.NoError(t, serviceStore.Update(annotatedSvc))
	endpoints = th.ListEndpoints()
	require.Len(t, endpoints, 1)
	details := endpoints[0].Details.(*observer.K8sEndpointSlice)
	assert.Equal(t, map[string]string{"prometheus.io/scrape": "true"}, details.Service.Annotations)

	// Delete Service: endpoints disappear immediately.
	require.NoError(t, serviceStore.Delete(annotatedSvc))
	assert.Empty(t, th.ListEndpoints())

	// Re-add Service then delete Slice: endpoints disappear.
	require.NoError(t, serviceStore.Add(annotatedSvc))
	require.Len(t, th.ListEndpoints(), 1)
	require.NoError(t, sliceStore.Delete(endpointSlice1))
	assert.Empty(t, th.ListEndpoints())
}

func TestEndpointSliceListJoinDedupeAndFilters(t *testing.T) {
	t.Run("dedupes same address across two slices deterministically", func(t *testing.T) {
		th := newTestHandler()
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		serviceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		th.addEndpointSliceStore(sliceStore)
		th.addServiceStore(serviceStore)

		require.NoError(t, serviceStore.Add(serviceWithClusterIP))
		sliceB := newEndpointSlice("service-1-b", "service-1")
		sliceA := newEndpointSlice("service-1-a", "service-1")
		require.NoError(t, sliceStore.Add(sliceB))
		require.NoError(t, sliceStore.Add(sliceA))

		endpoints := th.ListEndpoints()
		require.Len(t, endpoints, 1)
		assert.Equal(t, "service-1-a", endpoints[0].Details.(*observer.K8sEndpointSlice).Name)
	})

	t.Run("filters by node and drops nil nodeName", func(t *testing.T) {
		th := newTestHandler()
		th.node = "node-1"
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		serviceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		th.addEndpointSliceStore(sliceStore)
		th.addServiceStore(serviceStore)

		require.NoError(t, serviceStore.Add(serviceWithClusterIP))
		slice := newEndpointSlice("service-1-nodes", "service-1")
		node1 := "node-1"
		node2 := "node-2"
		slice.Endpoints = []discoveryv1.Endpoint{
			{Addresses: []string{"10.0.0.1"}, NodeName: &node1, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
			{Addresses: []string{"10.0.0.2"}, NodeName: &node2, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
			{Addresses: []string{"10.0.0.3"}, NodeName: nil, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
		}
		require.NoError(t, sliceStore.Add(slice))

		endpoints := th.ListEndpoints()
		require.Len(t, endpoints, 1)
		assert.Equal(t, "10.0.0.1:8080", endpoints[0].Target)
	})

	t.Run("dual-stack emits only primary family slice", func(t *testing.T) {
		th := newTestHandler()
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		serviceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		th.addEndpointSliceStore(sliceStore)
		th.addServiceStore(serviceStore)

		policy := v1.IPFamilyPolicyPreferDualStack
		svc := serviceWithClusterIP.DeepCopy()
		svc.Spec.IPFamilyPolicy = &policy
		svc.Spec.IPFamilies = []v1.IPFamily{v1.IPv4Protocol, v1.IPv6Protocol}
		require.NoError(t, serviceStore.Add(svc))

		sliceV4 := newEndpointSlice("service-1-v4", "service-1")
		sliceV4.AddressType = discoveryv1.AddressTypeIPv4
		sliceV6 := newEndpointSlice("service-1-v6", "service-1")
		sliceV6.AddressType = discoveryv1.AddressTypeIPv6
		sliceV6.Endpoints[0].Addresses = []string{"fd00::1"}
		require.NoError(t, sliceStore.Add(sliceV4))
		require.NoError(t, sliceStore.Add(sliceV6))

		endpoints := th.ListEndpoints()
		require.Len(t, endpoints, 1)
		assert.Equal(t, "10.0.0.1:8080", endpoints[0].Target)
	})

	t.Run("multiple namespaced stores isolate joins by namespace", func(t *testing.T) {
		th := newTestHandler()
		sliceStoreNS1 := cache.NewStore(cache.MetaNamespaceKeyFunc)
		sliceStoreNS2 := cache.NewStore(cache.MetaNamespaceKeyFunc)
		svcStoreNS1 := cache.NewStore(cache.MetaNamespaceKeyFunc)
		svcStoreNS2 := cache.NewStore(cache.MetaNamespaceKeyFunc)
		th.addEndpointSliceStore(sliceStoreNS1)
		th.addEndpointSliceStore(sliceStoreNS2)
		th.addServiceStore(svcStoreNS1)
		th.addServiceStore(svcStoreNS2)

		svcNS1 := newService("app")
		svcNS1.Namespace = "ns1"
		svcNS1.Annotations = map[string]string{"ns": "ns1"}
		require.NoError(t, svcStoreNS1.Add(svcNS1))

		svcNS2 := newService("app")
		svcNS2.Namespace = "ns2"
		svcNS2.Annotations = map[string]string{"ns": "ns2"}
		require.NoError(t, svcStoreNS2.Add(svcNS2))

		sliceNS1 := newEndpointSlice("app-1", "app")
		sliceNS1.Namespace = "ns1"
		sliceNS1.Endpoints[0].Addresses = []string{"10.0.0.1"}
		require.NoError(t, sliceStoreNS1.Add(sliceNS1))

		sliceNS2 := newEndpointSlice("app-2", "app")
		sliceNS2.Namespace = "ns2"
		sliceNS2.Endpoints[0].Addresses = []string{"10.0.0.1"}
		require.NoError(t, sliceStoreNS2.Add(sliceNS2))

		// Slice in ns3 has no Service in ns3 even though "app" exists in ns1 and ns2.
		sliceNS3 := newEndpointSlice("app-3", "app")
		sliceNS3.Namespace = "ns3"
		sliceNS3.Endpoints[0].Addresses = []string{"10.0.0.1"}
		require.NoError(t, sliceStoreNS2.Add(sliceNS3))

		endpoints := th.ListEndpoints()
		require.Len(t, endpoints, 2)
		byID := map[observer.EndpointID]observer.Endpoint{}
		for _, ep := range endpoints {
			byID[ep.ID] = ep
		}
		require.Contains(t, byID, observer.EndpointID("test-1/ns1/app/10.0.0.1:8080/TCP/http"))
		require.Contains(t, byID, observer.EndpointID("test-1/ns2/app/10.0.0.1:8080/TCP/http"))
		assert.Equal(t, map[string]string{"ns": "ns1"}, byID["test-1/ns1/app/10.0.0.1:8080/TCP/http"].Details.(*observer.K8sEndpointSlice).Service.Annotations)
		assert.Equal(t, map[string]string{"ns": "ns2"}, byID["test-1/ns2/app/10.0.0.1:8080/TCP/http"].Details.(*observer.K8sEndpointSlice).Service.Annotations)
	})
}

func TestEndpointSliceHandlerCallbacksIgnored(t *testing.T) {
	t.Run("empty handler stays empty after each callback", func(t *testing.T) {
		th := newTestHandler()
		th.OnAdd(endpointSlice1, true)
		assert.Empty(t, th.ListEndpoints())
		th.OnUpdate(endpointSlice1, endpointSlice1V2)
		assert.Empty(t, th.ListEndpoints())
		th.OnDelete(endpointSlice1V2)
		assert.Empty(t, th.ListEndpoints())
	})

	t.Run("callbacks do not alter list-time endpointslice results", func(t *testing.T) {
		th := newTestHandler()
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		serviceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		th.addEndpointSliceStore(sliceStore)
		th.addServiceStore(serviceStore)

		require.NoError(t, serviceStore.Add(serviceWithClusterIP))
		require.NoError(t, sliceStore.Add(endpointSlice1))
		expected := th.ListEndpoints()
		require.Len(t, expected, 1)

		th.OnAdd(endpointSlice1V2, true)
		assert.Equal(t, expected, th.ListEndpoints())
		th.OnUpdate(endpointSlice1, endpointSlice1V2)
		assert.Equal(t, expected, th.ListEndpoints())
		th.OnDelete(endpointSlice1)
		assert.Equal(t, expected, th.ListEndpoints())
	})
}
