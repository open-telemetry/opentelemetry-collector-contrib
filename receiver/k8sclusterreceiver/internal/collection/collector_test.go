// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package collection

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	corev1 "k8s.io/api/core/v1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/gvk"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/pod"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/testutils"
)

func TestCollectMetricData(t *testing.T) {
	ms := metadata.NewStore()
	var expectedRMs int

	ms.Setup(gvk.Pod, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"pod1-uid": testutils.NewPodWithContainer(
				"1",
				testutils.NewPodSpecWithContainer("container-name"),
				testutils.NewPodStatusWithContainer("container-name", "container-id"),
			),
		},
	})
	expectedRMs += 2 // 1 for pod, 1 for container

	ms.Setup(gvk.Node, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"node1-uid": testutils.NewNode("1"),
			"node2-uid": testutils.NewNode("2"),
		},
	})
	expectedRMs += 2

	ms.Setup(gvk.Namespace, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"namespace1-uid": testutils.NewNamespace("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.ReplicationController, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"replicationcontroller1-uid": testutils.NewReplicationController("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.ResourceQuota, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"resourcequota1-uid": testutils.NewResourceQuota("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.Deployment, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"deployment1-uid": testutils.NewDeployment("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.ReplicaSet, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"replicaset1-uid": testutils.NewReplicaSet("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.DaemonSet, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"daemonset1-uid": testutils.NewDaemonset("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.StatefulSet, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"statefulset1-uid": testutils.NewStatefulset("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.Job, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"job1-uid": testutils.NewJob("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.CronJob, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"cronjob1-uid": testutils.NewCronJob("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.HorizontalPodAutoscaler, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"horizontalpodautoscaler1-uid": testutils.NewHPA("1"),
		},
	})
	expectedRMs++

	ms.Setup(gvk.Service, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"service1-uid": testutils.NewService("1"),
		},
	})

	ms.Setup(gvk.EndpointSlice, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"endpointslice1-uid": testutils.NewEndpointSlice("1"),
		},
	})

	dc := NewDataCollector(receivertest.NewNopSettings(metadata.Type), ms, metadata.NewDefaultMetricsBuilderConfig(), []string{"Ready"}, nil, pod.ContainerMetricsConfig{})
	m1 := dc.CollectMetricData(time.Now())

	// Verify number of resource metrics only, content is tested in other tests.
	assert.Equal(t, expectedRMs, m1.ResourceMetrics().Len())

	m2 := dc.CollectMetricData(time.Now())

	// Second scrape should be the same as the first one except for the timestamp.
	assert.NoError(t, pmetrictest.CompareMetrics(m1, m2, pmetrictest.IgnoreTimestamp(), pmetrictest.IgnoreResourceMetricsOrder()))
}

func TestCollectServiceMetrics(t *testing.T) {
	ms := metadata.NewStore()

	ms.Setup(gvk.Service, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"service1-uid": testutils.NewService("1"),
		},
	})

	ms.Setup(gvk.EndpointSlice, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"endpointslice1-uid": testutils.NewEndpointSlice("1"),
		},
	})

	mbc := metadata.NewDefaultMetricsBuilderConfig()
	mbc.Metrics.K8sServiceEndpointCount.Enabled = true
	dc := NewDataCollector(receivertest.NewNopSettings(metadata.Type), ms, mbc, nil, nil, pod.ContainerMetricsConfig{})
	m := dc.CollectMetricData(time.Now())

	foundEndpointCount := false
	foundLBIngressCount := false

	rm := m.ResourceMetrics()
	for i := 0; i < rm.Len(); i++ {
		sm := rm.At(i).ScopeMetrics()
		for j := 0; j < sm.Len(); j++ {
			ms := sm.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				metric := ms.At(k)
				if metric.Name() == "k8s.service.endpoint.count" {
					foundEndpointCount = true
					// Verify attributes
					dps := metric.Gauge().DataPoints()
					assert.Positive(t, dps.Len())
					for l := 0; l < dps.Len(); l++ {
						dp := dps.At(l)
						conditionAttr, ok := dp.Attributes().Get("k8s.service.endpoint.condition")
						assert.True(t, ok)
						assert.Contains(t, []string{"ready", "serving", "terminating"}, conditionAttr.Str())

						addressTypeAttr, ok := dp.Attributes().Get("k8s.service.endpoint.address_type")
						assert.True(t, ok)
						assert.Equal(t, "IPv4", addressTypeAttr.Str(), "AddressType should be preserved from EndpointSlice")
					}
				}
				if metric.Name() == "k8s.service.load_balancer.ingress.count" {
					// ClusterIP service shouldn't emit this metric
					foundLBIngressCount = true
				}
			}
		}
	}

	assert.True(t, foundEndpointCount, "Expected k8s.service.endpoint.count metric")
	assert.False(t, foundLBIngressCount, "Did not expect k8s.service.load_balancer.ingress.count metric for ClusterIP service")
}

func TestCollectLoadBalancerServiceMetrics(t *testing.T) {
	ms := metadata.NewStore()

	ms.Setup(gvk.Service, metadata.ClusterWideInformerKey, &testutils.MockStore{
		Cache: map[string]any{
			"lb-service1-uid": testutils.NewLoadBalancerService("1"),
		},
	})

	mbc := metadata.NewDefaultMetricsBuilderConfig()
	mbc.Metrics.K8sServiceLoadBalancerIngressCount.Enabled = true
	dc := NewDataCollector(receivertest.NewNopSettings(metadata.Type), ms, mbc, nil, nil, pod.ContainerMetricsConfig{})
	m := dc.CollectMetricData(time.Now())

	foundLBIngressCount := false

	rm := m.ResourceMetrics()
	for i := 0; i < rm.Len(); i++ {
		sm := rm.At(i).ScopeMetrics()
		for j := 0; j < sm.Len(); j++ {
			ms := sm.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				metric := ms.At(k)
				if metric.Name() == "k8s.service.load_balancer.ingress.count" {
					foundLBIngressCount = true
					assert.Equal(t, int64(1), metric.Gauge().DataPoints().At(0).IntValue())
				}
			}
		}
	}

	assert.True(t, foundLBIngressCount, "Expected k8s.service.load_balancer.ingress.count metric for LoadBalancer service")
}

func TestEmitStaleMarkers(t *testing.T) {
	// stale returns the resource attributes of the stale data points, and how many data points are live.
	count := func(md pmetric.Metrics) (stale []map[string]any, live int) {
		for _, rm := range md.ResourceMetrics().All() {
			for _, sm := range rm.ScopeMetrics().All() {
				for _, m := range sm.Metrics().All() {
					for _, dp := range m.Gauge().DataPoints().All() {
						if dp.Flags().NoRecordedValue() {
							assert.Equal(t, pmetric.NumberDataPointValueTypeEmpty, dp.ValueType())
							stale = append(stale, rm.Resource().Attributes().AsRaw())
						} else {
							live++
						}
					}
				}
			}
		}
		return stale, live
	}
	newPod := func(node string) *corev1.Pod {
		p := testutils.NewPodWithContainer("1", testutils.NewPodSpecWithContainer("c"), testutils.NewPodStatusWithContainer("c", "id"))
		p.Spec.NodeName = node
		return p
	}

	cache := map[string]any{"pod": newPod("")}
	ms := metadata.NewStore()
	ms.Setup(gvk.Pod, metadata.ClusterWideInformerKey, &testutils.MockStore{Cache: cache})
	dc := NewDataCollector(receivertest.NewNopSettings(metadata.Type), ms, metadata.NewDefaultMetricsBuilderConfig(), nil, nil, pod.ContainerMetricsConfig{})
	dc.EmitStaleMarkers()
	now := time.Now()

	// Nothing is stale in the first collection, nor while nothing changes, even if the consumer changes what it got.
	first := dc.CollectMetricData(now)
	stale, liveBefore := count(first)
	require.Empty(t, stale)
	require.Positive(t, liveBefore)
	first.ResourceMetrics().RemoveIf(func(pmetric.ResourceMetrics) bool { return true })
	stale, live := count(dc.CollectMetricData(now.Add(time.Second)))
	assert.Empty(t, stale)
	assert.Equal(t, liveBefore, live)

	// The pod is scheduled: what it sent without a node is marked stale, and what it sends now is not.
	cache["pod"] = newPod("node-1")
	got := dc.CollectMetricData(now.Add(2 * time.Second))
	stale, live = count(got)
	assert.Len(t, stale, liveBefore)
	assert.Equal(t, liveBefore, live)
	for _, attrs := range stale {
		assert.Empty(t, attrs["k8s.node.name"], "only the series without a node should be marked stale")
		assert.Equal(t, "test-pod-1", attrs["k8s.pod.name"])
	}
	for _, rm := range got.ResourceMetrics().All() {
		for _, sm := range rm.ScopeMetrics().All() {
			for _, m := range sm.Metrics().All() {
				for _, dp := range m.Gauge().DataPoints().All() {
					if dp.Flags().NoRecordedValue() {
						assert.Equal(t, pcommon.NewTimestampFromTime(now.Add(2*time.Second)), dp.Timestamp())
					}
				}
			}
		}
	}

	// They are marked once.
	stale, live = count(dc.CollectMetricData(now.Add(3 * time.Second)))
	assert.Empty(t, stale)
	assert.Equal(t, liveBefore, live)

	// The pod is deleted.
	delete(cache, "pod")
	stale, live = count(dc.CollectMetricData(now.Add(4 * time.Second)))
	assert.Len(t, stale, liveBefore)
	assert.Zero(t, live)
}
