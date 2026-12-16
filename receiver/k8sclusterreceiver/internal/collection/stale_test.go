// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package collection

import (
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	corev1 "k8s.io/api/core/v1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/gvk"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/pod"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/testutils"
)

// seriesPoint is a data point of a collection, reduced to what the tests compare.
type seriesPoint struct {
	resource string
	metric   string
	stale    bool
}

// points returns the data points of md, with the name and node of the pod or container that the
// resource belongs to.
func points(md pmetric.Metrics) []seriesPoint {
	var out []seriesPoint
	rms := md.ResourceMetrics()
	for i := range rms.Len() {
		rm := rms.At(i)
		res := resourceKey(rm.Resource())
		sms := rm.ScopeMetrics()
		for j := range sms.Len() {
			ms := sms.At(j).Metrics()
			for k := range ms.Len() {
				m := ms.At(k)
				forEachDataPointFlags(m, func(flags pmetric.DataPointFlags) {
					out = append(out, seriesPoint{resource: res, metric: m.Name(), stale: flags.NoRecordedValue()})
				})
			}
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].resource != out[b].resource {
			return out[a].resource < out[b].resource
		}
		if out[a].metric != out[b].metric {
			return out[a].metric < out[b].metric
		}
		return !out[a].stale && out[b].stale
	})
	return out
}

func forEachDataPointFlags(m pmetric.Metric, f func(pmetric.DataPointFlags)) {
	switch m.Type() {
	case pmetric.MetricTypeGauge:
		dps := m.Gauge().DataPoints()
		for i := range dps.Len() {
			f(dps.At(i).Flags())
		}
	case pmetric.MetricTypeSum:
		dps := m.Sum().DataPoints()
		for i := range dps.Len() {
			f(dps.At(i).Flags())
		}
	case pmetric.MetricTypeEmpty, pmetric.MetricTypeHistogram, pmetric.MetricTypeExponentialHistogram, pmetric.MetricTypeSummary:
	}
}

func resourceKey(r pcommon.Resource) string {
	node, _ := r.Attributes().Get("k8s.node.name")
	container, _ := r.Attributes().Get("container.id")
	pod, _ := r.Attributes().Get("k8s.pod.name")
	return "pod=" + pod.Str() + " node=" + node.Str() + " container=" + container.Str()
}

func count(pts []seriesPoint, stale bool) int {
	n := 0
	for _, p := range pts {
		if p.stale == stale {
			n++
		}
	}
	return n
}

// newPodCollector returns a collector over a store with the single pod in cache.
func newPodCollector(t *testing.T, cache map[string]any, stale bool) *DataCollector {
	t.Helper()
	ms := metadata.NewStore()
	ms.Setup(gvk.Pod, metadata.ClusterWideInformerKey, &testutils.MockStore{Cache: cache})
	dc := NewDataCollector(receivertest.NewNopSettings(metadata.Type), ms, metadata.NewDefaultMetricsBuilderConfig(), nil, nil, pod.ContainerMetricsConfig{})
	if stale {
		dc.EmitStaleMarkers()
	}
	return dc
}

func testPod(nodeName string) *corev1.Pod {
	p := testutils.NewPodWithContainer("1", testutils.NewPodSpecWithContainer("container-name"), testutils.NewPodStatusWithContainer("container-name", "container-id"))
	p.Spec.NodeName = nodeName
	return p
}

func TestStaleMarkersAreOffByDefault(t *testing.T) {
	cache := map[string]any{"pod": testPod("")}
	dc := newPodCollector(t, cache, false)
	now := time.Now()

	dc.CollectMetricData(now)
	cache["pod"] = testPod("node-1")
	got := points(dc.CollectMetricData(now.Add(time.Second)))

	assert.Zero(t, count(got, true), "no data point should be marked stale when the setting is off")
}

func TestStaleMarkersFirstCollectionHasNone(t *testing.T) {
	dc := newPodCollector(t, map[string]any{"pod": testPod("node-1")}, true)

	got := points(dc.CollectMetricData(time.Now()))

	assert.Positive(t, count(got, false))
	assert.Zero(t, count(got, true), "there is nothing to be stale in the first collection")
}

func TestStaleMarkersUnchangedObjectsAreNeverStale(t *testing.T) {
	dc := newPodCollector(t, map[string]any{"pod": testPod("node-1")}, true)
	now := time.Now()

	first := points(dc.CollectMetricData(now))
	for i := 1; i <= 5; i++ {
		got := points(dc.CollectMetricData(now.Add(time.Duration(i) * time.Second)))
		require.Zero(t, count(got, true), "collection %d marked a live series stale", i)
		require.Equal(t, first, got, "collection %d changed what is emitted", i)
	}
}

// TestStaleMarkersPodScheduled is the case of the issue: the node name of a pod is a resource
// attribute, so once the pod is scheduled the series that had no node is replaced by a new one.
func TestStaleMarkersPodScheduled(t *testing.T) {
	cache := map[string]any{"pod": testPod("")}
	dc := newPodCollector(t, cache, true)
	now := time.Now()

	before := points(dc.CollectMetricData(now))
	require.Positive(t, count(before, false))

	cache["pod"] = testPod("node-1")
	got := points(dc.CollectMetricData(now.Add(time.Second)))

	// Every series that the pod had before it was scheduled ends, and the same number begin.
	assert.Equal(t, len(before), count(got, true), "each series without a node should be marked stale")
	assert.Equal(t, len(before), count(got, false), "the pod should still be emitted, with its node")
	for _, p := range got {
		if p.stale {
			assert.Contains(t, p.resource, "node= ", "only the series without a node should be marked stale")
		}
	}
}

func TestStaleMarkersAreSentOnce(t *testing.T) {
	cache := map[string]any{"pod": testPod("")}
	dc := newPodCollector(t, cache, true)
	now := time.Now()

	dc.CollectMetricData(now)
	cache["pod"] = testPod("node-1")
	require.Positive(t, count(points(dc.CollectMetricData(now.Add(time.Second))), true))

	for i := 2; i <= 4; i++ {
		got := points(dc.CollectMetricData(now.Add(time.Duration(i) * time.Second)))
		require.Zero(t, count(got, true), "collection %d sent the stale markers again", i)
	}
}

func TestStaleMarkersObjectDeleted(t *testing.T) {
	cache := map[string]any{"pod": testPod("node-1")}
	dc := newPodCollector(t, cache, true)
	now := time.Now()

	before := points(dc.CollectMetricData(now))
	delete(cache, "pod")
	got := points(dc.CollectMetricData(now.Add(time.Second)))

	assert.Equal(t, len(before), count(got, true), "every series of the deleted pod should be marked stale")
	assert.Zero(t, count(got, false))

	// And then nothing is left to say.
	assert.Empty(t, points(dc.CollectMetricData(now.Add(2*time.Second))))
}

// TestStaleMarkersReappearingSeries checks that a series that comes back after it was marked stale is
// emitted normally, and is marked stale again if it goes away again.
func TestStaleMarkersReappearingSeries(t *testing.T) {
	cache := map[string]any{"pod": testPod("node-1")}
	dc := newPodCollector(t, cache, true)
	now := time.Now()

	dc.CollectMetricData(now)
	delete(cache, "pod")
	require.Positive(t, count(points(dc.CollectMetricData(now.Add(time.Second))), true))

	cache["pod"] = testPod("node-1")
	back := points(dc.CollectMetricData(now.Add(2 * time.Second)))
	assert.Positive(t, count(back, false))
	assert.Zero(t, count(back, true), "a series that is back is not stale")

	delete(cache, "pod")
	assert.Positive(t, count(points(dc.CollectMetricData(now.Add(3*time.Second))), true), "it ends again")
}

// TestStaleMarkerContent checks that a stale data point is in the same resource, scope and metric as
// the series that it ends, with its attributes and the new timestamp, and carries no value.
func TestStaleMarkerContent(t *testing.T) {
	cache := map[string]any{"pod": testPod("node-1")}
	dc := newPodCollector(t, cache, true)
	now := time.Now()

	live := dc.CollectMetricData(now)
	// What the series looked like, before the collector's result is modified by anything else.
	type expected struct {
		resource pcommon.Map
		scope    string
		unit     string
	}
	byName := map[string]expected{}
	rms := live.ResourceMetrics()
	for i := range rms.Len() {
		sms := rms.At(i).ScopeMetrics()
		for j := range sms.Len() {
			ms := sms.At(j).Metrics()
			for k := range ms.Len() {
				attrs := pcommon.NewMap()
				rms.At(i).Resource().Attributes().CopyTo(attrs)
				byName[ms.At(k).Name()+"|"+resourceKey(rms.At(i).Resource())] = expected{resource: attrs, scope: sms.At(j).Scope().Name(), unit: ms.At(k).Unit()}
			}
		}
	}
	require.NotEmpty(t, byName)

	delete(cache, "pod")
	staleTS := now.Add(time.Second)
	got := dc.CollectMetricData(staleTS)

	seen := 0
	grms := got.ResourceMetrics()
	for i := range grms.Len() {
		sms := grms.At(i).ScopeMetrics()
		for j := range sms.Len() {
			ms := sms.At(j).Metrics()
			for k := range ms.Len() {
				m := ms.At(k)
				want, ok := byName[m.Name()+"|"+resourceKey(grms.At(i).Resource())]
				require.True(t, ok, "stale metric %s is not one that was emitted", m.Name())
				seen++

				assert.Equal(t, want.resource.AsRaw(), grms.At(i).Resource().Attributes().AsRaw())
				assert.Equal(t, want.scope, sms.At(j).Scope().Name())
				assert.Equal(t, want.unit, m.Unit())

				var dps interface{ Len() int }
				switch m.Type() {
				case pmetric.MetricTypeGauge:
					g := m.Gauge().DataPoints()
					dps = g
					require.Equal(t, 1, g.Len())
					assert.True(t, g.At(0).Flags().NoRecordedValue())
					assert.Equal(t, pcommon.NewTimestampFromTime(staleTS), g.At(0).Timestamp())
					assert.Equal(t, pmetric.NumberDataPointValueTypeEmpty, g.At(0).ValueType(), "a stale data point has no value")
				case pmetric.MetricTypeSum:
					s := m.Sum().DataPoints()
					dps = s
					require.Equal(t, 1, s.Len())
					assert.True(t, s.At(0).Flags().NoRecordedValue())
					assert.Equal(t, pcommon.NewTimestampFromTime(staleTS), s.At(0).Timestamp())
					assert.Equal(t, pmetric.NumberDataPointValueTypeEmpty, s.At(0).ValueType())
				default:
					t.Fatalf("unexpected metric type %v", m.Type())
				}
				require.NotNil(t, dps)
			}
		}
	}
	assert.Equal(t, len(byName), seen, "every series should end")
}

// TestStaleMarkersDoNotAliasEmittedMetrics checks that what is remembered is not affected by the
// consumer changing the metrics it was given, since the receiver hands them over without a copy. A stale
// data point must still describe the series that was emitted, not what the consumer made of it.
func TestStaleMarkersDoNotAliasEmittedMetrics(t *testing.T) {
	// resources returns the resource attributes of md, one entry per resource.
	resources := func(md pmetric.Metrics) []map[string]any {
		var out []map[string]any
		for i := range md.ResourceMetrics().Len() {
			out = append(out, md.ResourceMetrics().At(i).Resource().Attributes().AsRaw())
		}
		sort.Slice(out, func(a, b int) bool { return resourceKeyOf(out[a]) < resourceKeyOf(out[b]) })
		return out
	}

	for _, tc := range []struct {
		name   string
		modify func(md pmetric.Metrics)
	}{
		{
			name: "data removed",
			modify: func(md pmetric.Metrics) {
				md.ResourceMetrics().RemoveIf(func(pmetric.ResourceMetrics) bool { return true })
			},
		},
		{
			name: "attributes changed in place",
			modify: func(md pmetric.Metrics) {
				for i := range md.ResourceMetrics().Len() {
					attrs := md.ResourceMetrics().At(i).Resource().Attributes()
					attrs.PutStr("k8s.pod.name", "changed-by-consumer")
					attrs.PutStr("k8s.node.name", "changed-by-consumer")
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := map[string]any{"pod": testPod("node-1")}
			dc := newPodCollector(t, cache, true)
			now := time.Now()

			first := dc.CollectMetricData(now)
			want := resources(first)
			require.NotEmpty(t, want)
			wantSeries := len(points(first))

			// A consumer is free to modify the data it receives.
			tc.modify(first)

			delete(cache, "pod")
			got := dc.CollectMetricData(now.Add(time.Second))

			assert.Equal(t, wantSeries, count(points(got), true), "every series should still end")
			assert.Equal(t, want, resources(got), "the stale data points should describe what was emitted")
		})
	}
}

// resourceKeyOf is a stable ordering key for resource attributes.
func resourceKeyOf(attrs map[string]any) string {
	pod, _ := attrs["k8s.pod.name"].(string)
	node, _ := attrs["k8s.node.name"].(string)
	container, _ := attrs["container.id"].(string)
	return pod + "|" + node + "|" + container
}
