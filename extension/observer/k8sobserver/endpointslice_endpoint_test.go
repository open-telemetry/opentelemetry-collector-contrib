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

func TestEndpointSliceObjectToEndpoint(t *testing.T) {
	svc := serviceWithClusterIP.DeepCopy()
	svc.Annotations = map[string]string{"prometheus.io/scrape": "true"}

	expectedEndpoints := []observer.Endpoint{
		{
			ID:     "namespace/default/service-1/10.0.0.1:8080/TCP",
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

	endpoints := convertEndpointSliceToEndpoints("namespace", "", endpointSlice1, svc)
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
	dnsName := "dns"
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
		{Name: &dnsName, Port: &port53, Protocol: &tcp},
		{Name: &dnsName, Port: &port53, Protocol: &udp},
		// Nil protocol should default to TCP.
		{Name: &httpName, Port: &port80, Protocol: nil},
	}

	endpoints := convertEndpointSliceToEndpoints("obs", "", slice, serviceWithClusterIP)
	require.Len(t, endpoints, 6)

	ids := make([]observer.EndpointID, len(endpoints))
	for i, ep := range endpoints {
		ids[i] = ep.ID
	}
	assert.ElementsMatch(t, []observer.EndpointID{
		"obs/default/service-1/10.0.0.1:53/TCP",
		"obs/default/service-1/10.0.0.1:53/UDP",
		"obs/default/service-1/10.0.0.1:80/TCP",
		"obs/default/service-1/10.0.0.2:53/TCP",
		"obs/default/service-1/10.0.0.2:53/UDP",
		"obs/default/service-1/10.0.0.2:80/TCP",
	}, ids)
}

func TestEndpointSliceNilAndInvalidPorts(t *testing.T) {
	zero := int32(0)
	negative := int32(-1)
	tooLarge := int32(65536)
	valid := int32(9090)

	t.Run("portless slice skipped", func(t *testing.T) {
		slice := newEndpointSlice("svc-portless", "service-1")
		slice.Ports = nil
		assert.Empty(t, convertEndpointSliceToEndpoints("obs", "", slice, serviceWithClusterIP))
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
		endpoints := convertEndpointSliceToEndpoints("obs", "", slice, serviceWithClusterIP)
		require.Len(t, endpoints, 1)
		assert.Equal(t, observer.EndpointID("obs/default/service-1/10.0.0.1:9090/TCP"), endpoints[0].ID)
		assert.Equal(t, "10.0.0.1:9090", endpoints[0].Target)
	})
}

func TestEndpointSliceIPv6(t *testing.T) {
	svc := newService("service-v6")
	svc.Spec.ClusterIP = "fd00::100"
	svc.Spec.IPFamilies = []v1.IPFamily{v1.IPv6Protocol}

	slice := newEndpointSlice("service-v6-abc", "service-v6")
	slice.AddressType = discoveryv1.AddressTypeIPv6
	slice.Endpoints[0].Addresses = []string{"fd00::1"}

	endpoints := convertEndpointSliceToEndpoints("obs", "", slice, svc)
	require.Len(t, endpoints, 1)
	assert.Equal(t, observer.EndpointID("obs/default/service-v6/[fd00::1]:8080/TCP"), endpoints[0].ID)
	assert.Equal(t, "[fd00::1]:8080", endpoints[0].Target)

	details := endpoints[0].Details.(*observer.K8sEndpointSlice)
	assert.Equal(t, "fd00::1", details.Address)
	assert.Equal(t, "IPv6", details.AddressType)
}

func TestEndpointSliceSkipFQDN(t *testing.T) {
	slice := newEndpointSlice("svc-fqdn", "service-1")
	slice.AddressType = discoveryv1.AddressTypeFQDN
	slice.Endpoints[0].Addresses = []string{"backend.example.com"}

	assert.Empty(t, convertEndpointSliceToEndpoints("obs", "", slice, serviceWithClusterIP))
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

	endpoints := convertEndpointSliceToEndpoints("obs", "", slice, serviceWithClusterIP)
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
		endpoints := convertEndpointSliceToEndpoints("obs", "", slice, serviceWithClusterIP)
		require.Len(t, endpoints, 3)
	})

	t.Run("node filter keeps matching node and drops others and nil", func(t *testing.T) {
		endpoints := convertEndpointSliceToEndpoints("obs", "node-1", slice, serviceWithClusterIP)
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

	endpoints := convertEndpointSliceToEndpoints("obs", "", slice, serviceWithClusterIP)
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

	epA := convertEndpointSliceToEndpoints("obs", "", sliceA, serviceWithClusterIP)
	epB := convertEndpointSliceToEndpoints("obs", "", sliceB, serviceWithClusterIP)
	require.Len(t, epA, 1)
	require.Len(t, epB, 1)

	assert.Equal(t, epA[0].ID, epB[0].ID)
	assert.Equal(t, epA[0].Target, epB[0].Target)

	envA, err := epA[0].Env()
	require.NoError(t, err)
	envB, err := epB[0].Env()
	require.NoError(t, err)
	assert.Equal(t, envA, envB)
}

func TestListEndpointSliceDedupeDeterministic(t *testing.T) {
	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, svcStore.Add(serviceWithClusterIP))

	t.Run("both ready prefers lexicographically smaller slice name", func(t *testing.T) {
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)

		sliceZ := newEndpointSlice("service-1-zzz", "service-1")
		sliceZ.Endpoints[0].Zone = new("zone-z")

		sliceA := newEndpointSlice("service-1-aaa", "service-1")
		sliceA.Endpoints[0].Zone = new("zone-a")

		// Add in reverse order to prove order independence.
		require.NoError(t, sliceStore.Add(sliceZ))
		require.NoError(t, sliceStore.Add(sliceA))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		details := endpoints[0].Details.(*observer.K8sEndpointSlice)
		assert.Equal(t, "service-1-aaa", details.Name)
		assert.Equal(t, "zone-a", details.Zone)
	})

	t.Run("explicitly ready wins over nil ready even with larger slice name", func(t *testing.T) {
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)

		sliceA := newEndpointSlice("service-1-aaa", "service-1")
		sliceA.Endpoints[0].Conditions.Ready = nil
		sliceA.Endpoints[0].Zone = new("zone-nil")

		sliceZ := newEndpointSlice("service-1-zzz", "service-1")
		sliceZ.Endpoints[0].Conditions.Ready = new(true)
		sliceZ.Endpoints[0].Zone = new("zone-ready")

		require.NoError(t, sliceStore.Add(sliceA))
		require.NoError(t, sliceStore.Add(sliceZ))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		details := endpoints[0].Details.(*observer.K8sEndpointSlice)
		assert.Equal(t, "service-1-zzz", details.Name)
		assert.Equal(t, "zone-ready", details.Zone)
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

	t.Run("headless service without IPFamilies picks first valid slice family deterministically", func(t *testing.T) {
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

		sliceA := newEndpointSlice("headless-svc-a", "headless-svc")
		sliceA.AddressType = discoveryv1.AddressTypeIPv4
		sliceA.Endpoints[0].Addresses = []string{"10.0.0.1"}

		sliceB := newEndpointSlice("headless-svc-b", "headless-svc")
		sliceB.AddressType = discoveryv1.AddressTypeIPv6
		sliceB.Endpoints[0].Addresses = []string{"fd00::1"}

		svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStore.Add(svc))
		sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, sliceStore.Add(sliceB))
		require.NoError(t, sliceStore.Add(sliceA))

		endpoints := listEndpointSliceEndpoints("obs", "", []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "10.0.0.1:8080", endpoints[0].Target)
	})
}
