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

// listSlices runs the join over one slice store and one service store. A nil svc
// means the Service is absent from the cache.
func listSlices(t *testing.T, idNamespace, node string, svc *v1.Service, slices ...*discoveryv1.EndpointSlice) []observer.Endpoint {
	t.Helper()
	sliceStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	for _, slice := range slices {
		require.NoError(t, sliceStore.Add(slice))
	}
	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	if svc != nil {
		require.NoError(t, svcStore.Add(svc))
	}
	return listEndpointSliceEndpoints(idNamespace, node, []cache.Store{sliceStore}, []cache.Store{svcStore}, zap.NewNop())
}

func TestEndpointSliceObjectToEndpoint(t *testing.T) {
	svc := serviceWithClusterIP.DeepCopy()
	svc.Annotations = map[string]string{"annotation_1": "value_1"}

	expectedEndpoints := []observer.Endpoint{
		{
			ID:     "namespace/default/service-1/10.0.0.1:8080/TCP/http",
			Target: "10.0.0.1:8080",
			Details: &observer.K8sEndpointSlice{
				Namespace: "default",
				Service: observer.K8sService{
					Name:        "service-1",
					Namespace:   "default",
					UID:         "service-1-UID",
					Labels:      map[string]string{"env": "prod"},
					Annotations: map[string]string{"annotation_1": "value_1"},
					ServiceType: "ClusterIP",
					ClusterIP:   "1.2.3.4",
				},
				PodName:      "pod-1",
				PodUID:       "pod-1-UID",
				PodNamespace: "default",
				NodeName:     "node-1",
				PortName:     "http",
				Port:         8080,
				Protocol:     "TCP",
			},
		},
	}

	endpoints := listSlices(t, "namespace", "", svc, endpointSlice1)
	require.Equal(t, expectedEndpoints, endpoints)

	env, err := endpoints[0].Env()
	require.NoError(t, err)
	assert.Equal(t, uint16(8080), env["port"])
	assert.Equal(t, "10.0.0.1", env["host"])

	slice := endpointSlice1.DeepCopy()
	slice.Endpoints[0].Conditions = discoveryv1.EndpointConditions{}
	endpoints = listSlices(t, "namespace", "", svc, slice)
	require.Len(t, endpoints, 1)
	implicitEnv, err := endpoints[0].Env()
	require.NoError(t, err)
	assert.Equal(t, env, implicitEnv)
}

func TestEndpointSliceMixedPorts(t *testing.T) {
	slice := endpointSlice1.DeepCopy()
	slice.Ports = []discoveryv1.EndpointPort{
		{Port: nil}, {Port: new(int32(-1))}, {Port: new(int32(0))}, {Port: new(int32(65536))},
		{Port: new(int32(1))}, {Port: new(int32(65535)), Protocol: new(v1.ProtocolSCTP)},
	}
	endpoints := listSlices(t, "obs", "", serviceWithClusterIP, slice)
	require.Len(t, endpoints, 2)
	for i, want := range []struct {
		target   string
		port     uint16
		protocol string
	}{
		{"10.0.0.1:1", 1, "TCP"}, {"10.0.0.1:65535", 65535, "SCTP"},
	} {
		assert.Equal(t, want.target, endpoints[i].Target)
		env, err := endpoints[i].Env()
		require.NoError(t, err)
		assert.Equal(t, want.port, env["port"])
		assert.Equal(t, want.protocol, env["protocol"])
	}
}

func TestEndpointSliceEndpoints(t *testing.T) {
	tcp := v1.ProtocolTCP
	udp := v1.ProtocolUDP
	dnsTCPName := "dns-tcp"
	dnsUDPName := "dns-udp"
	httpName := "http"
	metricsName := "metrics"
	webName := "web"
	port53 := int32(53)
	port80 := int32(80)
	port8080 := int32(8080)
	node1 := "node-1"
	node2 := "node-2"

	svcV6 := newService("service-v6")
	svcV6.Spec.ClusterIP = "fd00::100"
	svcV6.Spec.IPFamilies = []v1.IPFamily{v1.IPv6Protocol}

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

	recreatedOld := newService("recreated-svc")
	recreatedOld.UID = types.UID("old-svc-uid")
	recreatedNew := newService("recreated-svc")
	recreatedNew.UID = types.UID("new-svc-uid")
	recreatedNew.Annotations = map[string]string{"example.com/probe": "true"}

	sliceStaleOwner := newEndpointSlice("recreated-svc-old", "recreated-svc")
	sliceStaleOwner.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: "v1", Kind: "Service", Name: "recreated-svc",
		UID: recreatedOld.UID, Controller: new(true),
	}}
	sliceStaleOwner.Endpoints[0].Addresses = []string{"10.0.0.99"}

	sliceNewOwner := newEndpointSlice("recreated-svc-new", "recreated-svc")
	sliceNewOwner.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: "v1", Kind: "Service", Name: "recreated-svc",
		UID: recreatedNew.UID, Controller: new(true),
	}}
	sliceNewOwner.Endpoints[0].Addresses = []string{"10.0.0.2"}

	tests := map[string]struct {
		node            string
		svc             func() *v1.Service
		slices          func() []*discoveryv1.EndpointSlice
		wantIDs         []observer.EndpointID
		wantTargets     []string
		wantServiceUID  string
		wantServiceAnno map[string]string
	}{
		"multi address x ports, nil protocol defaults to TCP": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				slice := newEndpointSlice("svc-multi", "service-1")
				slice.Endpoints = []discoveryv1.Endpoint{{
					Addresses:  []string{"10.0.0.1", "10.0.0.2"},
					Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
				}}
				slice.Ports = []discoveryv1.EndpointPort{
					{Name: &dnsTCPName, Port: &port53, Protocol: &tcp},
					{Name: &dnsUDPName, Port: &port53, Protocol: &udp},
					{Name: &httpName, Port: &port80, Protocol: nil},
				}
				return []*discoveryv1.EndpointSlice{slice}
			},
			wantIDs: []observer.EndpointID{
				"obs/default/service-1/10.0.0.1:53/TCP/dns-tcp",
				"obs/default/service-1/10.0.0.1:53/UDP/dns-udp",
				"obs/default/service-1/10.0.0.1:80/TCP/http",
				"obs/default/service-1/10.0.0.2:53/TCP/dns-tcp",
				"obs/default/service-1/10.0.0.2:53/UDP/dns-udp",
				"obs/default/service-1/10.0.0.2:80/TCP/http",
			},
		},
		"portless slice skipped": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("svc-portless", "service-1")
				s.Ports = nil
				return []*discoveryv1.EndpointSlice{s}
			},
		},
		"empty address skipped": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("svc-empty-addr", "service-1")
				s.Endpoints[0].Addresses = []string{"", "10.0.0.1"}
				return []*discoveryv1.EndpointSlice{s}
			},
			wantTargets: []string{"10.0.0.1:8080"},
		},
		"unlabeled slice without service-name label skipped": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("svc-unlabeled", "service-1")
				s.Labels = nil
				return []*discoveryv1.EndpointSlice{s}
			},
		},
		"IPv6 primary family, non-canonical input canonicalized": {
			svc: func() *v1.Service { return svcV6 },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("service-v6-a", "service-v6")
				s.AddressType = discoveryv1.AddressTypeIPv6
				s.Endpoints[0].Addresses = []string{"fd00:0:0:0:0:0:0:1"}
				return []*discoveryv1.EndpointSlice{s}
			},
			wantIDs: []observer.EndpointID{"obs/default/service-v6/[fd00::1]:8080/TCP/http"},
		},
		"FQDN slice skipped": {
			svc: func() *v1.Service { return headlessNoFamily },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("headless-fqdn-aaa", "headless-fqdn")
				s.AddressType = discoveryv1.AddressTypeFQDN
				s.Endpoints[0].Addresses = []string{"backend.example.com"}
				return []*discoveryv1.EndpointSlice{s}
			},
		},
		"dual-stack [IPv4,IPv6]: IPv6 slice skipped": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				v6 := newEndpointSlice("service-1-v6", "service-1")
				v6.AddressType = discoveryv1.AddressTypeIPv6
				v6.Endpoints[0].Addresses = []string{"fd00::1"}
				return []*discoveryv1.EndpointSlice{newEndpointSlice("service-1-v4", "service-1"), v6}
			},
			wantTargets: []string{"10.0.0.1:8080"},
		},
		"no IPFamilies: IPv6 slice skipped (IPv4 default)": {
			svc: func() *v1.Service { return headlessNoFamily },
			slices: func() []*discoveryv1.EndpointSlice {
				v6 := newEndpointSlice("headless-fqdn-zzz", "headless-fqdn")
				v6.AddressType = discoveryv1.AddressTypeIPv6
				v6.Endpoints[0].Addresses = []string{"fd00::1"}
				return []*discoveryv1.EndpointSlice{v6}
			},
		},
		"stale slice from recreated same-name service skipped": {
			svc:    func() *v1.Service { return recreatedNew },
			slices: func() []*discoveryv1.EndpointSlice { return []*discoveryv1.EndpointSlice{sliceStaleOwner} },
		},
		"stale+new slice: only new emitted, joined to new svc annotations": {
			svc: func() *v1.Service { return recreatedNew },
			slices: func() []*discoveryv1.EndpointSlice {
				return []*discoveryv1.EndpointSlice{sliceStaleOwner, sliceNewOwner}
			},
			wantTargets:     []string{"10.0.0.2:8080"},
			wantServiceUID:  "new-svc-uid",
			wantServiceAnno: map[string]string{"example.com/probe": "true"},
		},
		"ownerless manually managed slice joins by label": {
			svc: func() *v1.Service {
				s := newService("manual-svc")
				s.UID = types.UID("manual-svc-uid")
				return s
			},
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("manual-svc-1", "manual-svc")
				s.OwnerReferences = nil
				return []*discoveryv1.EndpointSlice{s}
			},
			wantServiceUID: "manual-svc-uid",
			wantTargets:    []string{"10.0.0.1:8080"},
		},
		"slice with non-core CRD Service ownerReference joins by label": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("crd-svc-1", "service-1")
				s.OwnerReferences = []metav1.OwnerReference{{
					APIVersion: "serving.knative.dev/v1", Kind: "Service",
					Name: "service-1", UID: types.UID("crd-uid"),
				}}
				return []*discoveryv1.EndpointSlice{s}
			},
			wantServiceUID: "service-1-UID",
			wantTargets:    []string{"10.0.0.1:8080"},
		},
		"ready/terminating conditions: ready!=false and terminating!=true eligible": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("svc-conds", "service-1")
				s.Endpoints = []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: new(true), Terminating: new(false)}},
					{Addresses: []string{"10.0.0.2"}, Conditions: discoveryv1.EndpointConditions{}},
					{Addresses: []string{"10.0.0.3"}, Conditions: discoveryv1.EndpointConditions{Ready: new(false)}},
					{Addresses: []string{"10.0.0.4"}, Conditions: discoveryv1.EndpointConditions{Ready: new(true), Terminating: new(true)}},
					{Addresses: []string{"10.0.0.5"}, Conditions: discoveryv1.EndpointConditions{Ready: nil, Terminating: new(true)}},
				}
				return []*discoveryv1.EndpointSlice{s}
			},
			wantTargets: []string{"10.0.0.1:8080", "10.0.0.2:8080"},
		},
		"no node filter emits all endpoints including nil nodeName": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("svc-nodes", "service-1")
				s.Endpoints = []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}, NodeName: &node1, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
					{Addresses: []string{"10.0.0.2"}, NodeName: &node2, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
					{Addresses: []string{"10.0.0.3"}, NodeName: nil, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
				}
				return []*discoveryv1.EndpointSlice{s}
			},
			wantTargets: []string{"10.0.0.1:8080", "10.0.0.2:8080", "10.0.0.3:8080"},
		},
		"node filter keeps matching node, drops others and nil": {
			node: "node-1",
			svc:  func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("svc-nodes", "service-1")
				s.Endpoints = []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}, NodeName: &node1, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
					{Addresses: []string{"10.0.0.2"}, NodeName: &node2, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
					{Addresses: []string{"10.0.0.3"}, NodeName: nil, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}},
				}
				return []*discoveryv1.EndpointSlice{s}
			},
			wantTargets: []string{"10.0.0.1:8080"},
		},
		"multiple ports on one endpoint emit one endpoint per port": {
			svc: func() *v1.Service { return serviceWithClusterIP },
			slices: func() []*discoveryv1.EndpointSlice {
				s := newEndpointSlice("svc-two-ports", "service-1")
				s.Ports = []discoveryv1.EndpointPort{
					{Name: &webName, Port: &port8080, Protocol: &tcp},
					{Name: &metricsName, Port: &port8080, Protocol: &tcp},
				}
				return []*discoveryv1.EndpointSlice{s}
			},
			wantIDs: []observer.EndpointID{
				"obs/default/service-1/10.0.0.1:8080/TCP/metrics",
				"obs/default/service-1/10.0.0.1:8080/TCP/web",
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			endpoints := listSlices(t, "obs", tt.node, tt.svc(), tt.slices()...)
			if tt.wantIDs == nil && tt.wantTargets == nil {
				assert.Empty(t, endpoints)
				return
			}
			if tt.wantServiceUID != "" {
				require.NotEmpty(t, endpoints)
				details := endpoints[0].Details.(*observer.K8sEndpointSlice)
				assert.Equal(t, tt.wantServiceUID, details.Service.UID)
				if tt.wantServiceAnno != nil {
					assert.Equal(t, tt.wantServiceAnno, details.Service.Annotations)
				}
				return
			}
			if tt.wantIDs != nil {
				ids := make([]observer.EndpointID, len(endpoints))
				for i, ep := range endpoints {
					ids[i] = ep.ID
				}
				assert.Equal(t, tt.wantIDs, ids)
			}
			if tt.wantTargets != nil {
				targets := make([]string, len(endpoints))
				for i, ep := range endpoints {
					targets[i] = ep.Target
				}
				assert.Equal(t, tt.wantTargets, targets)
			}
			if tt.wantServiceUID != "" {
				details := endpoints[0].Details.(*observer.K8sEndpointSlice)
				assert.Equal(t, tt.wantServiceUID, details.Service.UID)
				if tt.wantServiceAnno != nil {
					assert.Equal(t, tt.wantServiceAnno, details.Service.Annotations)
				}
			}
		})
	}
}

func TestEndpointSliceNonPodTargetRef(t *testing.T) {
	slice := newEndpointSlice("svc-non-pod", "service-1")
	slice.Endpoints[0].TargetRef = &v1.ObjectReference{
		Kind: "Node",
		Name: "worker-1",
		UID:  types.UID("node-uid"),
	}

	endpoints := listSlices(t, "obs", "", serviceWithClusterIP, slice)
	require.Len(t, endpoints, 1)
	details := endpoints[0].Details.(*observer.K8sEndpointSlice)
	assert.Empty(t, details.PodName)
	assert.Empty(t, details.PodUID)
	assert.Empty(t, details.PodNamespace)
}

func TestEndpointSliceIDStability(t *testing.T) {
	tcp := v1.ProtocolTCP
	webName := "web"
	metricsName := "metrics"
	port8080 := int32(8080)

	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, svcStore.Add(serviceWithClusterIP))
	newSvcStore := func() []cache.Store { return []cache.Store{svcStore} }

	t.Run("repack rename keeps ID, Target, and Env", func(t *testing.T) {
		sliceA := newEndpointSlice("service-1-slice-a", "service-1")
		sliceA.ResourceVersion = "10"
		sliceB := sliceA.DeepCopy()
		sliceB.Name = "service-1-slice-b"
		sliceB.UID = types.UID("service-1-slice-b-UID")
		sliceB.ResourceVersion = "42"

		store := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, store.Add(sliceA))
		before := listEndpointSliceEndpoints("obs", "", []cache.Store{store}, newSvcStore(), zap.NewNop())
		require.Len(t, before, 1)
		envBefore, err := before[0].Env()
		require.NoError(t, err)

		require.NoError(t, store.Add(sliceB))
		during := listEndpointSliceEndpoints("obs", "", []cache.Store{store}, newSvcStore(), zap.NewNop())
		require.Len(t, during, 1)
		assert.Equal(t, before[0].ID, during[0].ID)
		assert.Equal(t, before[0].Target, during[0].Target)
		envDuring, err := during[0].Env()
		require.NoError(t, err)
		assert.Equal(t, envBefore, envDuring)

		require.NoError(t, store.Delete(sliceA))
		after := listEndpointSliceEndpoints("obs", "", []cache.Store{store}, newSvcStore(), zap.NewNop())
		require.Len(t, after, 1)
		assert.Equal(t, before[0].ID, after[0].ID)
		assert.Equal(t, before[0].Target, after[0].Target)
		envAfter, err := after[0].Env()
		require.NoError(t, err)
		assert.Equal(t, envBefore, envAfter)
	})

	t.Run("IPv6 non-canonical to canonical replacement", func(t *testing.T) {
		svc := newService("service-v6")
		svc.Spec.ClusterIP = "fd00::100"
		svc.Spec.IPFamilies = []v1.IPFamily{v1.IPv6Protocol}
		svcStoreV6 := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, svcStoreV6.Add(svc))

		sliceNonCanonical := newEndpointSlice("service-v6-a", "service-v6")
		sliceNonCanonical.AddressType = discoveryv1.AddressTypeIPv6
		sliceNonCanonical.Endpoints[0].Addresses = []string{"fd00:0:0:0:0:0:0:1"}
		sliceCanonical := sliceNonCanonical.DeepCopy()
		sliceCanonical.Name = "service-v6-b"
		sliceCanonical.UID = types.UID("service-v6-b-UID")
		sliceCanonical.Endpoints[0].Addresses = []string{"fd00::1"}

		store := cache.NewStore(cache.MetaNamespaceKeyFunc)
		require.NoError(t, store.Add(sliceNonCanonical))
		before := listEndpointSliceEndpoints("obs", "", []cache.Store{store}, []cache.Store{svcStoreV6}, zap.NewNop())
		require.Len(t, before, 1)
		assert.Equal(t, observer.EndpointID("obs/default/service-v6/[fd00::1]:8080/TCP/http"), before[0].ID)
		assert.Equal(t, "[fd00::1]:8080", before[0].Target)
		envBefore, err := before[0].Env()
		require.NoError(t, err)
		assert.Equal(t, "fd00::1", envBefore["host"])

		require.NoError(t, store.Add(sliceCanonical))
		require.NoError(t, store.Delete(sliceNonCanonical))
		after := listEndpointSliceEndpoints("obs", "", []cache.Store{store}, []cache.Store{svcStoreV6}, zap.NewNop())
		require.Len(t, after, 1)
		assert.Equal(t, before[0].ID, after[0].ID)
		assert.Equal(t, before[0].Target, after[0].Target)
		envAfter, err := after[0].Env()
		require.NoError(t, err)
		assert.Equal(t, envBefore, envAfter)
	})

	t.Run("port order flip emits identical endpoints", func(t *testing.T) {
		webFirst := newEndpointSlice("service-1-slice-a", "service-1")
		webFirst.Ports = []discoveryv1.EndpointPort{
			{Name: &webName, Port: &port8080, Protocol: &tcp},
			{Name: &metricsName, Port: &port8080, Protocol: &tcp},
		}
		metricsFirst := webFirst.DeepCopy()
		metricsFirst.Name = "service-1-slice-b"
		metricsFirst.UID = types.UID("service-1-slice-b-UID")
		metricsFirst.Ports = []discoveryv1.EndpointPort{
			{Name: &metricsName, Port: &port8080, Protocol: &tcp},
			{Name: &webName, Port: &port8080, Protocol: &tcp},
		}

		var before []observer.Endpoint
		for _, slice := range []*discoveryv1.EndpointSlice{webFirst, metricsFirst} {
			store := cache.NewStore(cache.MetaNamespaceKeyFunc)
			require.NoError(t, store.Add(slice))
			eps := listEndpointSliceEndpoints("obs", "", []cache.Store{store}, newSvcStore(), zap.NewNop())
			require.Len(t, eps, 2)
			if before == nil {
				before = eps
				continue
			}
			for i := range before {
				assert.Equal(t, before[i].ID, eps[i].ID)
				assert.Equal(t, before[i].Target, eps[i].Target)
				envA, err := before[i].Env()
				require.NoError(t, err)
				envB, err := eps[i].Env()
				require.NoError(t, err)
				assert.Equal(t, envA, envB)
			}
		}
	})
}

func TestEndpointSliceDedupeDeterministic(t *testing.T) {
	svcStore := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, svcStore.Add(serviceWithClusterIP))

	sliceZ := newEndpointSlice("service-1-zzz", "service-1")
	sliceZ.Endpoints[0].TargetRef.Name = "pod-z"
	sliceA := newEndpointSlice("service-1-aaa", "service-1")
	sliceA.Endpoints[0].TargetRef.Name = "pod-a"

	storeZ := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, storeZ.Add(sliceZ))
	storeA := cache.NewStore(cache.MetaNamespaceKeyFunc)
	require.NoError(t, storeA.Add(sliceA))

	for _, stores := range [][]cache.Store{{storeZ, storeA}, {storeA, storeZ}} {
		endpoints := listEndpointSliceEndpoints("obs", "", stores, []cache.Store{svcStore}, zap.NewNop())
		require.Len(t, endpoints, 1)
		assert.Equal(t, "pod-a", endpoints[0].Details.(*observer.K8sEndpointSlice).PodName)
	}
}
