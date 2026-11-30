// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobserver // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer/k8sobserver"

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	v1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
)

func listSingleEndpointSlice(
	t *testing.T,
	idNamespace, node string,
	slice *discoveryv1.EndpointSlice,
	svc *v1.Service,
) []observer.Endpoint {
	t.Helper()
	sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, sliceStore.Add(slice))
	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	if svc != nil {
		require.NoError(t, svcStore.Add(svc))
	}
	return listEndpointSliceEndpoints(idNamespace, node, []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
}

func TestEndpointSliceObjectToEndpoint(t *testing.T) {
	svc := serviceWithClusterIP.DeepCopy()
	svc.Annotations = map[string]string{"prometheus.io/scrape": "true"}

	expectedEndpoints := []observer.Endpoint{
		{
			ID:     "namespace/default/service-1/10.0.0.1:8080/TCP/http",
			Target: "10.0.0.1:8080",
			Details: &observer.K8sEndpointSlice{
				Name:        "service-1-abc",
				UID:         "service-1-abc-UID",
				Namespace:   "default",
				Address:     "10.0.0.1",
				AddressType: "IPv4",
				Service: observer.K8sService{
					Name:        "service-1",
					Namespace:   "default",
					UID:         "service-1-UID",
					Labels:      map[string]string{"env": "prod"},
					Annotations: map[string]string{"prometheus.io/scrape": "true"},
					ServiceType: "ClusterIP",
					ClusterIP:   "1.2.3.4",
				},
				PodName:       "pod-1",
				PodUID:        "pod-1-UID",
				PodNamespace:  "default",
				NodeName:      "node-1",
				Zone:          "us-east-1a",
				TargetRefKind: "Pod",
				TargetRefName: "pod-1",
				PortName:      "http",
				Port:          8080,
				Protocol:      "TCP",
				Ready:         new(true),
				Serving:       new(true),
				Terminating:   new(false),
			},
		},
	}

	endpoints := listSingleEndpointSlice(t, "namespace", "", endpointSlice1, svc)
	require.Equal(t, expectedEndpoints, endpoints)

	// Verify slice Name and UID are excluded from Env so repacks do not cause OnChange restarts.
	env, err := endpoints[0].Env()
	require.NoError(t, err)
	assert.NotContains(t, env, "name")
	assert.NotContains(t, env, "uid")
	assert.Equal(t, uint16(8080), env["port"])
	assert.Equal(t, "10.0.0.1", env["host"])
}

func TestEndpointSliceMultiAddressAndPorts(t *testing.T) {
	tcp := v1.ProtocolTCP
	udp := v1.ProtocolUDP
	dnsTCPName := "dns-tcp"
	dnsUDPName := "dns-udp"
	httpName := "http"
	port53 := int32(53)
	port80 := int32(80)

	slice := newEndpointSlice("svc-multi", "service-1")
	slice.Endpoints = []discoveryv1.Endpoint{
		{
			Addresses: []string{"10.0.0.1", "10.0.0.2"},
			Conditions: discoveryv1.EndpointConditions{
				Ready: new(true),
			},
		},
	}
	slice.Ports = []discoveryv1.EndpointPort{
		{Name: &dnsTCPName, Port: &port53, Protocol: &tcp},
		{Name: &dnsUDPName, Port: &port53, Protocol: &udp},
		// Nil protocol should default to TCP.
		{Name: &httpName, Port: &port80, Protocol: nil},
	}

	endpoints := listSingleEndpointSlice(t, "obs", "", slice, serviceWithClusterIP)
	require.Len(t, endpoints, 6)

	ids := make([]observer.EndpointID, len(endpoints))
	for i, ep := range endpoints {
		ids[i] = ep.ID
	}
	assert.ElementsMatch(t, []observer.EndpointID{
		"obs/default/service-1/10.0.0.1:53/TCP/dns-tcp",
		"obs/default/service-1/10.0.0.1:53/UDP/dns-udp",
		"obs/default/service-1/10.0.0.1:80/TCP/http",
		"obs/default/service-1/10.0.0.2:53/TCP/dns-tcp",
		"obs/default/service-1/10.0.0.2:53/UDP/dns-udp",
		"obs/default/service-1/10.0.0.2:80/TCP/http",
	}, ids)
}

func TestEndpointSliceSamePortNumberDifferentPortNames(t *testing.T) {
	tcp := v1.ProtocolTCP
	webName := "web"
	metricsName := "metrics"
	port8080 := int32(8080)

	portsWebFirst := []discoveryv1.EndpointPort{
		{Name: &webName, Port: &port8080, Protocol: &tcp},
		{Name: &metricsName, Port: &port8080, Protocol: &tcp},
	}
	portsMetricsFirst := []discoveryv1.EndpointPort{
		{Name: &metricsName, Port: &port8080, Protocol: &tcp},
		{Name: &webName, Port: &port8080, Protocol: &tcp},
	}

	sliceA := newEndpointSlice("service-1-slice-a", "service-1")
	sliceA.Ports = portsWebFirst

	sliceB := sliceA.DeepCopy()
	sliceB.Name = "service-1-slice-b"
	sliceB.UID = types.UID("service-1-slice-b-UID")
	sliceB.Ports = portsMetricsFirst

	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, svcStore.Add(serviceWithClusterIP))

	// Input order [web, metrics].
	storeA := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, storeA.Add(sliceA))
	epsA := listEndpointSliceEndpoints("obs", "", []cache.Store{storeA}, []cache.Store{svcStore}, zap.NewNop())
	require.Len(t, epsA, 2)
	assert.Equal(t, observer.EndpointID("obs/default/service-1/10.0.0.1:8080/TCP/metrics"), epsA[0].ID)
	assert.Equal(t, "metrics", epsA[0].Details.(*observer.K8sEndpointSlice).PortName)
	assert.Equal(t, observer.EndpointID("obs/default/service-1/10.0.0.1:8080/TCP/web"), epsA[1].ID)
	assert.Equal(t, "web", epsA[1].Details.(*observer.K8sEndpointSlice).PortName)

	// Reversed input order [metrics, web] emits identical IDs, Targets, and Envs.
	storeB := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, storeB.Add(sliceB))
	epsB := listEndpointSliceEndpoints("obs", "", []cache.Store{storeB}, []cache.Store{svcStore}, zap.NewNop())
	require.Len(t, epsB, 2)
	for i := range epsA {
		assert.Equal(t, epsA[i].ID, epsB[i].ID)
		assert.Equal(t, epsA[i].Target, epsB[i].Target)
		envA, err := epsA[i].Env()
		require.NoError(t, err)
		envB, err := epsB[i].Env()
		require.NoError(t, err)
		assert.Equal(t, envA, envB)
	}

	// Overlap of sliceA ([web, metrics]) and sliceB ([metrics, web]) dedupes per port_name in both store orders.
	for _, stores := range [][]cache.Store{{storeA, storeB}, {storeB, storeA}} {
		epsOverlap := listEndpointSliceEndpoints("obs", "", stores, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, epsOverlap, 2)
		for i := range epsA {
			assert.Equal(t, epsA[i].ID, epsOverlap[i].ID)
			assert.Equal(t, epsA[i].Target, epsOverlap[i].Target)
			envA, err := epsA[i].Env()
			require.NoError(t, err)
			envOverlap, err := epsOverlap[i].Env()
			require.NoError(t, err)
			assert.Equal(t, envA, envOverlap)
		}
	}
}

func TestEndpointSliceNilAndInvalidPortsAndEmptyAddresses(t *testing.T) {
	zero := int32(0)
	negative := int32(-1)
	tooLarge := int32(65536)
	valid := int32(9090)

	t.Run("portless slice skipped", func(t *testing.T) {
		slice := newEndpointSlice("svc-portless", "service-1")
		slice.Ports = nil
		assert.Empty(t, listSingleEndpointSlice(t, "obs", "", slice, serviceWithClusterIP))
	})

	t.Run("nil and out-of-range ports skipped", func(t *testing.T) {
		slice := newEndpointSlice("svc-mixed-ports", "service-1")
		slice.Ports = []discoveryv1.EndpointPort{
			{Port: nil},
			{Port: &zero},
			{Port: &negative},
			{Port: &tooLarge},
			{Port: &valid},
		}
		endpoints := listSingleEndpointSlice(t, "obs", "", slice, serviceWithClusterIP)
		require.Len(t, endpoints, 1)
		assert.Equal(t, observer.EndpointID("obs/default/service-1/10.0.0.1:9090/TCP/"), endpoints[0].ID)
		assert.Equal(t, "10.0.0.1:9090", endpoints[0].Target)
	})

	t.Run("empty address skipped", func(t *testing.T) {
		slice := newEndpointSlice("svc-empty-addr", "service-1")
		slice.Endpoints[0].Addresses = []string{"", "10.0.0.1"}
		endpoints := listSingleEndpointSlice(t, "obs", "", slice, serviceWithClusterIP)
		require.Len(t, endpoints, 1)
		assert.Equal(t, "10.0.0.1:8080", endpoints[0].Target)
	})

	t.Run("unlabeled slice without service-name label skipped", func(t *testing.T) {
		slice := newEndpointSlice("svc-unlabeled", "service-1")
		slice.Labels = nil
		assert.Empty(t, listSingleEndpointSlice(t, "obs", "", slice, serviceWithClusterIP))
	})
}

func TestEndpointSliceIPv6AndCanonicalization(t *testing.T) {
	svc := newService("service-v6")
	svc.Spec.ClusterIP = "fd00::100"
	svc.Spec.IPFamilies = []v1.IPFamily{v1.IPv6Protocol}

	sliceNonCanonical := newEndpointSlice("service-v6-a", "service-v6")
	sliceNonCanonical.AddressType = discoveryv1.AddressTypeIPv6
	sliceNonCanonical.Endpoints[0].Addresses = []string{"fd00:0:0:0:0:0:0:1"}

	sliceCanonical := sliceNonCanonical.DeepCopy()
	sliceCanonical.Name = "service-v6-b"
	sliceCanonical.UID = types.UID("service-v6-b-UID")
	sliceCanonical.Endpoints[0].Addresses = []string{"fd00::1"}

	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, svcStore.Add(svc))

	sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, sliceStore.Add(sliceNonCanonical))

	// Before overlap: noncanonical IPv6 is canonicalized in ID, Target, Details, and Env.
	before := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
	require.Len(t, before, 1)
	assert.Equal(t, observer.EndpointID("obs/default/service-v6/[fd00::1]:8080/TCP/http"), before[0].ID)
	assert.Equal(t, "[fd00::1]:8080", before[0].Target)

	details := before[0].Details.(*observer.K8sEndpointSlice)
	assert.Equal(t, "fd00::1", details.Address)
	assert.Equal(t, "IPv6", details.AddressType)

	envBefore, err := before[0].Env()
	require.NoError(t, err)
	assert.Equal(t, "fd00::1", envBefore["address"])
	assert.Equal(t, "fd00::1", envBefore["host"])

	// During overlap: noncanonical old slice + canonical replacement slice dedupe to a single endpoint.
	require.NoError(t, sliceStore.Add(sliceCanonical))
	during := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
	require.Len(t, during, 1)
	assert.Equal(t, before[0].ID, during[0].ID)
	assert.Equal(t, before[0].Target, during[0].Target)
	envDuring, err := during[0].Env()
	require.NoError(t, err)
	assert.Equal(t, envBefore, envDuring)

	// After removing old slice: canonical replacement slice preserves identical ID, Target, and Env.
	require.NoError(t, sliceStore.Delete(sliceNonCanonical))
	after := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
	require.Len(t, after, 1)
	assert.Equal(t, before[0].ID, after[0].ID)
	assert.Equal(t, before[0].Target, after[0].Target)
	envAfter, err := after[0].Env()
	require.NoError(t, err)
	assert.Equal(t, envBefore, envAfter)
}

func TestEndpointSliceSkipFQDN(t *testing.T) {
	// Use a headless Service with no primary IP family so the explicit FQDN guard is observable.
	headlessNoFamily := &v1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "headless-fqdn",
			UID:       types.UID("headless-fqdn-UID"),
		},
		Spec: v1.ServiceSpec{
			Type:      v1.ServiceTypeClusterIP,
			ClusterIP: v1.ClusterIPNone,
		},
	}

	t.Run("standalone FQDN slice is skipped", func(t *testing.T) {
		slice := newEndpointSlice("headless-fqdn-aaa", "headless-fqdn")
		slice.AddressType = discoveryv1.AddressTypeFQDN
		slice.Endpoints[0].Addresses = []string{"backend.example.com"}

		assert.Empty(t, listSingleEndpointSlice(t, "obs", "", slice, headlessNoFamily))
	})

	t.Run("FQDN slice does not poison family selection for another slice", func(t *testing.T) {
		fqdnSlice := newEndpointSlice("headless-fqdn-aaa", "headless-fqdn")
		fqdnSlice.AddressType = discoveryv1.AddressTypeFQDN
		fqdnSlice.Endpoints[0].Addresses = []string{"backend.example.com"}

		v6Slice := newEndpointSlice("headless-fqdn-zzz", "headless-fqdn")
		v6Slice.AddressType = discoveryv1.AddressTypeIPv6
		v6Slice.Endpoints[0].Addresses = []string{"fd00::1"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(headlessNoFamily))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(fqdnSlice))
		require.NoError(t, sliceStore.Add(v6Slice))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "[fd00::1]:8080", endpoints[0].Target)
	})
}

func TestEndpointSliceOwnerRefServiceRecreation(t *testing.T) {
	t.Run("stale slice from recreated same-name service is skipped", func(t *testing.T) {
		oldSvc := newService("recreated-svc")
		oldSvc.UID = types.UID("old-svc-uid")

		newSvc := newService("recreated-svc")
		newSvc.UID = types.UID("new-svc-uid")
		newSvc.Annotations = map[string]string{"prometheus.io/probe": "true"}

		staleSlice := newEndpointSlice("recreated-svc-old", "recreated-svc")
		staleSlice.OwnerReferences = []metav1.OwnerReference{
			{
				APIVersion: "v1",
				Kind:       "Service",
				Name:       "recreated-svc",
				UID:        oldSvc.UID,
				Controller: new(true),
			},
		}
		staleSlice.Endpoints[0].Addresses = []string{"10.0.0.99"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(newSvc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(staleSlice))

		// Old slice must NOT inherit replacement Service's annotations.
		assert.Empty(t, listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop()))

		// Once replacement Service's own slice appears, only the new slice is emitted.
		newSlice := newEndpointSlice("recreated-svc-new", "recreated-svc")
		newSlice.OwnerReferences = []metav1.OwnerReference{
			{
				APIVersion: "v1",
				Kind:       "Service",
				Name:       "recreated-svc",
				UID:        newSvc.UID,
				Controller: new(true),
			},
		}
		newSlice.Endpoints[0].Addresses = []string{"10.0.0.2"}
		require.NoError(t, sliceStore.Add(newSlice))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "10.0.0.2:8080", endpoints[0].Target)
		details := endpoints[0].Details.(*observer.K8sEndpointSlice)
		assert.Equal(t, "new-svc-uid", details.Service.UID)
		assert.Equal(t, map[string]string{"prometheus.io/probe": "true"}, details.Service.Annotations)
	})

	t.Run("ownerless manually managed slice still joins by label", func(t *testing.T) {
		svc := newService("manual-svc")
		svc.UID = types.UID("manual-svc-uid")

		manualSlice := newEndpointSlice("manual-svc-1", "manual-svc")
		manualSlice.OwnerReferences = nil

		endpoints := listSingleEndpointSlice(t, "obs", "", manualSlice, svc)
		require.Len(t, endpoints, 1)
		assert.Equal(t, "manual-svc-uid", endpoints[0].Details.(*observer.K8sEndpointSlice).Service.UID)
	})

	t.Run("slice with non-core CRD Service ownerReference still joins by label", func(t *testing.T) {
		svc := newService("crd-svc")
		svc.UID = types.UID("core-svc-uid")

		slice := newEndpointSlice("crd-svc-1", "crd-svc")
		slice.OwnerReferences = []metav1.OwnerReference{
			{
				APIVersion: "serving.knative.dev/v1",
				Kind:       "Service",
				Name:       "crd-svc",
				UID:        types.UID("crd-uid"),
			},
		}

		endpoints := listSingleEndpointSlice(t, "obs", "", slice, svc)
		require.Len(t, endpoints, 1)
		assert.Equal(t, "core-svc-uid", endpoints[0].Details.(*observer.K8sEndpointSlice).Service.UID)
	})
}

func TestEndpointSliceReadyAndTerminatingFilter(t *testing.T) {
	slice := newEndpointSlice("svc-conds", "service-1")
	slice.Endpoints = []discoveryv1.Endpoint{
		{
			Addresses:  []string{"10.0.0.1"},
			Conditions: discoveryv1.EndpointConditions{Ready: new(true), Terminating: new(false)},
		},
		{
			// Nil Ready and nil Terminating are eligible per Kubernetes API.
			Addresses:  []string{"10.0.0.2"},
			Conditions: discoveryv1.EndpointConditions{},
		},
		{
			Addresses:  []string{"10.0.0.3"},
			Conditions: discoveryv1.EndpointConditions{Ready: new(false), Terminating: new(false)},
		},
		{
			Addresses:  []string{"10.0.0.4"},
			Conditions: discoveryv1.EndpointConditions{Ready: new(true), Terminating: new(true)},
		},
		{
			Addresses:  []string{"10.0.0.5"},
			Conditions: discoveryv1.EndpointConditions{Ready: nil, Terminating: new(true)},
		},
	}

	endpoints := listSingleEndpointSlice(t, "obs", "", slice, serviceWithClusterIP)
	require.Len(t, endpoints, 2)
	assert.ElementsMatch(t, []string{"10.0.0.1:8080", "10.0.0.2:8080"}, []string{endpoints[0].Target, endpoints[1].Target})
}

func TestEndpointSliceNodeFilter(t *testing.T) {
	node1 := "node-1"
	node2 := "node-2"

	slice := newEndpointSlice("svc-nodes", "service-1")
	slice.Endpoints = []discoveryv1.Endpoint{
		{
			Addresses:  []string{"10.0.0.1"},
			NodeName:   &node1,
			Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
		},
		{
			Addresses:  []string{"10.0.0.2"},
			NodeName:   &node2,
			Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
		},
		{
			Addresses:  []string{"10.0.0.3"},
			NodeName:   nil,
			Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
		},
	}

	t.Run("no node filter emits all endpoints including nil nodeName", func(t *testing.T) {
		endpoints := listSingleEndpointSlice(t, "obs", "", slice, serviceWithClusterIP)
		require.Len(t, endpoints, 3)
	})

	t.Run("node filter keeps matching node and drops others and nil", func(t *testing.T) {
		endpoints := listSingleEndpointSlice(t, "obs", "node-1", slice, serviceWithClusterIP)
		require.Len(t, endpoints, 1)
		assert.Equal(t, "10.0.0.1:8080", endpoints[0].Target)
	})
}

func TestEndpointSliceNonPodTargetRef(t *testing.T) {
	slice := newEndpointSlice("svc-non-pod", "service-1")
	slice.Endpoints[0].TargetRef = &v1.ObjectReference{
		Kind:      "Node",
		Namespace: "",
		Name:      "worker-1",
		UID:       types.UID("node-uid"),
	}

	endpoints := listSingleEndpointSlice(t, "obs", "", slice, serviceWithClusterIP)
	require.Len(t, endpoints, 1)
	details := endpoints[0].Details.(*observer.K8sEndpointSlice)
	assert.Equal(t, "Node", details.TargetRefKind)
	assert.Equal(t, "worker-1", details.TargetRefName)
	assert.Empty(t, details.PodName)
	assert.Empty(t, details.PodUID)
	assert.Empty(t, details.PodNamespace)
}

func TestEndpointSliceIDAndEnvStabilityOnRepack(t *testing.T) {
	sliceA := newEndpointSlice("service-1-slice-a", "service-1")
	sliceA.ResourceVersion = "10"

	// Simulate EndpointSlice repack: same backend moves to a new slice with different Name/UID/ResourceVersion.
	sliceB := sliceA.DeepCopy()
	sliceB.Name = "service-1-slice-b"
	sliceB.UID = types.UID("service-1-slice-b-UID")
	sliceB.ResourceVersion = "42"

	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, svcStore.Add(serviceWithClusterIP))
	sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)

	// Before overlap: only sliceA present.
	require.NoError(t, sliceStore.Add(sliceA))
	epBefore := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
	require.Len(t, epBefore, 1)
	envBefore, err := epBefore[0].Env()
	require.NoError(t, err)

	// During overlap: both sliceA and sliceB present.
	require.NoError(t, sliceStore.Add(sliceB))
	epDuring := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
	require.Len(t, epDuring, 1)
	assert.Equal(t, epBefore[0].ID, epDuring[0].ID)
	assert.Equal(t, epBefore[0].Target, epDuring[0].Target)
	envDuring, err := epDuring[0].Env()
	require.NoError(t, err)
	assert.Equal(t, envBefore, envDuring)

	// After old slice deletion: only sliceB present.
	require.NoError(t, sliceStore.Delete(sliceA))
	epAfter := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
	require.Len(t, epAfter, 1)
	assert.Equal(t, epBefore[0].ID, epAfter[0].ID)
	assert.Equal(t, epBefore[0].Target, epAfter[0].Target)
	envAfter, err := epAfter[0].Env()
	require.NoError(t, err)
	assert.Equal(t, envBefore, envAfter)
}

func TestListEndpointSliceDedupeDeterministic(t *testing.T) {
	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, svcStore.Add(serviceWithClusterIP))

	t.Run("both ready prefers lexicographically smaller slice name regardless of store order", func(t *testing.T) {
		sliceZ := newEndpointSlice("service-1-zzz", "service-1")
		sliceZ.Endpoints[0].Zone = new("zone-z")

		sliceA := newEndpointSlice("service-1-aaa", "service-1")
		sliceA.Endpoints[0].Zone = new("zone-a")

		storeZ := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, storeZ.Add(sliceZ))
		storeA := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, storeA.Add(sliceA))

		for _, stores := range [][]cache.Store{{storeZ, storeA}, {storeA, storeZ}} {
			endpoints := listEndpointSliceEndpoints("obs", "", stores, []cache.Store{svcStore}, zap.NewNop())
			require.Len(t, endpoints, 1)
			details := endpoints[0].Details.(*observer.K8sEndpointSlice)
			assert.Equal(t, "service-1-aaa", details.Name)
			assert.Equal(t, "zone-a", details.Zone)
		}
	})

	t.Run("explicitly ready wins over nil ready when ready slice has larger name", func(t *testing.T) {
		sliceA := newEndpointSlice("service-1-aaa", "service-1")
		sliceA.Endpoints[0].Conditions.Ready = nil
		sliceA.Endpoints[0].Zone = new("zone-nil")

		sliceZ := newEndpointSlice("service-1-zzz", "service-1")
		sliceZ.Endpoints[0].Conditions.Ready = new(true)
		sliceZ.Endpoints[0].Zone = new("zone-ready")

		storeA := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, storeA.Add(sliceA))
		storeZ := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, storeZ.Add(sliceZ))

		for _, stores := range [][]cache.Store{{storeA, storeZ}, {storeZ, storeA}} {
			endpoints := listEndpointSliceEndpoints("obs", "", stores, []cache.Store{svcStore}, zap.NewNop())
			require.Len(t, endpoints, 1)
			details := endpoints[0].Details.(*observer.K8sEndpointSlice)
			assert.Equal(t, "service-1-zzz", details.Name)
			assert.Equal(t, "zone-ready", details.Zone)
		}
	})

	t.Run("explicitly ready keeps winning over later nil-ready slice", func(t *testing.T) {
		// Sorting visits aaa (ready=true) before zzz (ready=nil), exercising isBetterCandidate(false, true) == false.
		sliceA := newEndpointSlice("service-1-aaa", "service-1")
		sliceA.Endpoints[0].Conditions.Ready = new(true)
		sliceA.Endpoints[0].Zone = new("zone-ready")

		sliceZ := newEndpointSlice("service-1-zzz", "service-1")
		sliceZ.Endpoints[0].Conditions.Ready = nil
		sliceZ.Endpoints[0].Zone = new("zone-nil")

		storeA := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, storeA.Add(sliceA))
		storeZ := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, storeZ.Add(sliceZ))

		for _, stores := range [][]cache.Store{{storeA, storeZ}, {storeZ, storeA}} {
			endpoints := listEndpointSliceEndpoints("obs", "", stores, []cache.Store{svcStore}, zap.NewNop())
			require.Len(t, endpoints, 1)
			details := endpoints[0].Details.(*observer.K8sEndpointSlice)
			assert.Equal(t, "service-1-aaa", details.Name)
			assert.Equal(t, "zone-ready", details.Zone)
		}
	})
}

func TestServicePrimaryAddressType(t *testing.T) {
	t.Run("uses IPFamilies[0] even when ClusterIP is unset", func(t *testing.T) {
		svc := &v1.Service{
			Spec: v1.ServiceSpec{
				ClusterIP:  v1.ClusterIPNone,
				IPFamilies: []v1.IPFamily{v1.IPv6Protocol, v1.IPv4Protocol},
			},
		}
		family, ok := servicePrimaryAddressType(svc)
		assert.True(t, ok)
		assert.Equal(t, discoveryv1.AddressTypeIPv6, family)
	})

	t.Run("falls back to IPv6 ClusterIP when IPFamilies is empty", func(t *testing.T) {
		svc := &v1.Service{
			Spec: v1.ServiceSpec{
				ClusterIP: "fd00::10",
			},
		}
		family, ok := servicePrimaryAddressType(svc)
		assert.True(t, ok)
		assert.Equal(t, discoveryv1.AddressTypeIPv6, family)
	})

	t.Run("falls back to IPv4 ClusterIP when IPFamilies is empty", func(t *testing.T) {
		svc := &v1.Service{
			Spec: v1.ServiceSpec{
				ClusterIP: "10.96.0.1",
			},
		}
		family, ok := servicePrimaryAddressType(svc)
		assert.True(t, ok)
		assert.Equal(t, discoveryv1.AddressTypeIPv4, family)
	})

	t.Run("returns false when neither IPFamilies nor valid ClusterIP is set", func(t *testing.T) {
		svc := &v1.Service{
			Spec: v1.ServiceSpec{
				ClusterIP: v1.ClusterIPNone,
			},
		}
		family, ok := servicePrimaryAddressType(svc)
		assert.False(t, ok)
		assert.Empty(t, family)
	})
}

func TestListEndpointSliceDualStack(t *testing.T) {
	t.Run("emits only primary IPv4 family when IPFamilies is [IPv4, IPv6]", func(t *testing.T) {
		policy := v1.IPFamilyPolicyPreferDualStack
		svc := newService("dual-svc")
		svc.Spec.IPFamilyPolicy = &policy
		svc.Spec.IPFamilies = []v1.IPFamily{v1.IPv4Protocol, v1.IPv6Protocol}

		sliceV4 := newEndpointSlice("dual-svc-v4", "dual-svc")
		sliceV4.AddressType = discoveryv1.AddressTypeIPv4
		sliceV4.Endpoints[0].Addresses = []string{"10.0.0.1"}

		sliceV6 := newEndpointSlice("dual-svc-v6", "dual-svc")
		sliceV6.AddressType = discoveryv1.AddressTypeIPv6
		sliceV6.Endpoints[0].Addresses = []string{"fd00::1"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(sliceV4))
		require.NoError(t, sliceStore.Add(sliceV6))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "10.0.0.1:8080", endpoints[0].Target)
	})

	t.Run("ordinary service does not fall back to secondary family when primary has no eligible endpoints", func(t *testing.T) {
		policy := v1.IPFamilyPolicyPreferDualStack
		svc := newService("dual-ordinary")
		svc.Spec.ClusterIP = "10.96.0.10"
		svc.Spec.IPFamilyPolicy = &policy
		svc.Spec.IPFamilies = []v1.IPFamily{v1.IPv4Protocol, v1.IPv6Protocol}

		sliceV4Unready := newEndpointSlice("dual-ordinary-v4", "dual-ordinary")
		sliceV4Unready.AddressType = discoveryv1.AddressTypeIPv4
		sliceV4Unready.Endpoints[0].Conditions.Ready = new(false)

		sliceV6 := newEndpointSlice("dual-ordinary-v6", "dual-ordinary")
		sliceV6.AddressType = discoveryv1.AddressTypeIPv6
		sliceV6.Endpoints[0].Addresses = []string{"fd00::1"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(sliceV4Unready))
		require.NoError(t, sliceStore.Add(sliceV6))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		assert.Empty(t, endpoints)
	})

	t.Run("emits only primary IPv6 family when IPFamilies is [IPv6, IPv4]", func(t *testing.T) {
		policy := v1.IPFamilyPolicyRequireDualStack
		svc := newService("dual-v6-svc")
		svc.Spec.ClusterIP = "fd00::10"
		svc.Spec.IPFamilyPolicy = &policy
		svc.Spec.IPFamilies = []v1.IPFamily{v1.IPv6Protocol, v1.IPv4Protocol}

		sliceV4 := newEndpointSlice("dual-v6-svc-v4", "dual-v6-svc")
		sliceV4.AddressType = discoveryv1.AddressTypeIPv4
		sliceV4.Endpoints[0].Addresses = []string{"10.0.0.1"}

		sliceV6 := newEndpointSlice("dual-v6-svc-v6", "dual-v6-svc")
		sliceV6.AddressType = discoveryv1.AddressTypeIPv6
		sliceV6.Endpoints[0].Addresses = []string{"fd00::1"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(sliceV4))
		require.NoError(t, sliceStore.Add(sliceV6))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "[fd00::1]:8080", endpoints[0].Target)
	})

	t.Run("emits only IPv6 family via ClusterIP fallback when IPFamilies is empty", func(t *testing.T) {
		svc := newService("v6-clusterip-only")
		svc.Spec.ClusterIP = "fd00::20"
		svc.Spec.IPFamilies = nil

		sliceV4 := newEndpointSlice("v6-clusterip-only-v4", "v6-clusterip-only")
		sliceV4.AddressType = discoveryv1.AddressTypeIPv4
		sliceV4.Endpoints[0].Addresses = []string{"10.0.0.1"}

		sliceV6 := newEndpointSlice("v6-clusterip-only-v6", "v6-clusterip-only")
		sliceV6.AddressType = discoveryv1.AddressTypeIPv6
		sliceV6.Endpoints[0].Addresses = []string{"fd00::2"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(sliceV4))
		require.NoError(t, sliceStore.Add(sliceV6))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "[fd00::2]:8080", endpoints[0].Target)
	})

	t.Run("headless service with IPv4 primary falls back to IPv6-only manual backends", func(t *testing.T) {
		policy := v1.IPFamilyPolicyPreferDualStack
		svc := &v1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "headless-manual-v6",
				UID:       types.UID("headless-manual-v6-UID"),
			},
			Spec: v1.ServiceSpec{
				Type:           v1.ServiceTypeClusterIP,
				ClusterIP:      v1.ClusterIPNone,
				IPFamilyPolicy: &policy,
				IPFamilies:     []v1.IPFamily{v1.IPv4Protocol, v1.IPv6Protocol},
			},
		}

		sliceV6 := newEndpointSlice("headless-manual-v6-slice", "headless-manual-v6")
		sliceV6.AddressType = discoveryv1.AddressTypeIPv6
		sliceV6.Endpoints[0].Addresses = []string{"fd00::42"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(sliceV6))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "[fd00::42]:8080", endpoints[0].Target)
	})

	t.Run("headless service with IPv4 primary keeps primary-only when IPv4 has eligible sockets", func(t *testing.T) {
		policy := v1.IPFamilyPolicyPreferDualStack
		svc := &v1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "headless-dual",
				UID:       types.UID("headless-dual-UID"),
			},
			Spec: v1.ServiceSpec{
				Type:           v1.ServiceTypeClusterIP,
				ClusterIP:      v1.ClusterIPNone,
				IPFamilyPolicy: &policy,
				IPFamilies:     []v1.IPFamily{v1.IPv4Protocol, v1.IPv6Protocol},
			},
		}

		sliceV4 := newEndpointSlice("headless-dual-v4", "headless-dual")
		sliceV4.AddressType = discoveryv1.AddressTypeIPv4
		sliceV4.Endpoints[0].Addresses = []string{"10.0.0.1"}

		sliceV6 := newEndpointSlice("headless-dual-v6", "headless-dual")
		sliceV6.AddressType = discoveryv1.AddressTypeIPv6
		sliceV6.Endpoints[0].Addresses = []string{"fd00::1"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(sliceV4))
		require.NoError(t, sliceStore.Add(sliceV6))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "10.0.0.1:8080", endpoints[0].Target)
	})

	t.Run("headless service without IPFamilies uses fixed IPv4-first order invariant to slice rename", func(t *testing.T) {
		svc := &v1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "headless-svc",
				UID:       types.UID("headless-UID"),
			},
			Spec: v1.ServiceSpec{
				Type:      v1.ServiceTypeClusterIP,
				ClusterIP: v1.ClusterIPNone,
			},
		}

		// IPv6 slice has lexicographically smaller name ("aaa") than IPv4 slice ("zzz").
		sliceV6 := newEndpointSlice("headless-svc-aaa", "headless-svc")
		sliceV6.AddressType = discoveryv1.AddressTypeIPv6
		sliceV6.Endpoints[0].Addresses = []string{"fd00::1"}

		sliceV4 := newEndpointSlice("headless-svc-zzz", "headless-svc")
		sliceV4.AddressType = discoveryv1.AddressTypeIPv4
		sliceV4.Endpoints[0].Addresses = []string{"10.0.0.1"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(sliceV6))
		require.NoError(t, sliceStore.Add(sliceV4))

		beforeRename := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, beforeRename, 1)
		assert.Equal(t, "10.0.0.1:8080", beforeRename[0].Target)

		// Rename the IPv4 slice so it sorts before the IPv6 slice: selected family must remain IPv4.
		require.NoError(t, sliceStore.Delete(sliceV4))
		sliceV4Renamed := sliceV4.DeepCopy()
		sliceV4Renamed.Name = "headless-svc-000"
		require.NoError(t, sliceStore.Add(sliceV4Renamed))

		afterRename := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, afterRename, 1)
		assert.Equal(t, "10.0.0.1:8080", afterRename[0].Target)
	})

	t.Run("headless service without IPFamilies ignores empty or unready IPv4 slice and selects ready IPv6", func(t *testing.T) {
		svc := &v1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "headless-unready-v4",
				UID:       types.UID("headless-unready-v4-UID"),
			},
			Spec: v1.ServiceSpec{
				Type:      v1.ServiceTypeClusterIP,
				ClusterIP: v1.ClusterIPNone,
			},
		}

		emptyV4 := newEndpointSlice("headless-unready-v4-aaa", "headless-unready-v4")
		emptyV4.AddressType = discoveryv1.AddressTypeIPv4
		emptyV4.Endpoints = nil

		unreadyV4 := newEndpointSlice("headless-unready-v4-bbb", "headless-unready-v4")
		unreadyV4.AddressType = discoveryv1.AddressTypeIPv4
		unreadyV4.Endpoints[0].Conditions.Ready = new(false)

		readyV6 := newEndpointSlice("headless-unready-v4-zzz", "headless-unready-v4")
		readyV6.AddressType = discoveryv1.AddressTypeIPv6
		readyV6.Endpoints[0].Addresses = []string{"fd00::9"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(emptyV4))
		require.NoError(t, sliceStore.Add(unreadyV4))
		require.NoError(t, sliceStore.Add(readyV6))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "[fd00::9]:8080", endpoints[0].Target)
	})
}
