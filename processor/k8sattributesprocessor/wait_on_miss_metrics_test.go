// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadatatest"
)

func sumPoint(value int64, kv ...attribute.KeyValue) metricdata.DataPoint[int64] {
	return metricdata.DataPoint[int64]{Value: value, Attributes: attribute.NewSet(kv...)}
}

// waitHistogramCounts returns the number of waits recorded, by lookup_kind and wait_outcome.
func waitHistogramCounts(t *testing.T, tel *componenttest.Telemetry) map[[2]string]uint64 {
	t.Helper()
	m, err := tel.GetMetric("otelcol.k8s.wait.duration")
	require.NoError(t, err)
	h, ok := m.Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	out := map[[2]string]uint64{}
	for _, dp := range h.DataPoints {
		kind, _ := dp.Attributes.Value("lookup_kind")
		outcome, _ := dp.Attributes.Value("wait_outcome")
		out[[2]string{kind.AsString(), outcome.AsString()}] += dp.Count
	}
	return out
}

func newMetricsTestProcessor(t *testing.T, timeout time.Duration) (*kubernetesprocessor, *notifyingClient, *componenttest.Telemetry) {
	t.Helper()
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.Background())) }) //nolint:usetesting
	kp, nc := newWaitTestProcessorWithTelemetry(t, timeout, tel.NewTelemetrySettings())
	nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
	return kp, nc, tel
}

func TestWaitOnMissMetrics(t *testing.T) {
	podID := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: "p1"}}
	pod := &kube.Pod{Name: "p1", Attributes: map[string]string{"pod.attr": "yes"}}
	kindPod := attribute.String("lookup_kind", "pod")

	t.Run("a wait that times out is timed with outcome timeout", func(t *testing.T) {
		kp, _, tel := newMetricsTestProcessor(t, 100*time.Millisecond)
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		assert.Equal(t, map[[2]string]uint64{{"pod", "timeout"}: 1}, waitHistogramCounts(t, tel))
	})

	t.Run("a wait that finds the entry is timed with outcome found", func(t *testing.T) {
		kp, nc, tel := newMetricsTestProcessor(t, 5*time.Second)
		go func() {
			time.Sleep(100 * time.Millisecond)
			nc.add(func() { nc.Pods[podID] = pod })
		}()
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		assert.Equal(t, map[[2]string]uint64{{"pod", "found"}: 1}, waitHistogramCounts(t, tel))
	})

	t.Run("a namespace that never appears is timed by kind and the pod is still enriched", func(t *testing.T) {
		kp, nc, tel := newMetricsTestProcessor(t, 100*time.Millisecond)
		nc.add(func() {
			delete(nc.Namespaces, "ns1") // the namespace is gone; the pod is cached
			nc.Pods[podID] = pod
		})
		out, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		_, ok := out.ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
		assert.True(t, ok, "pod attributes are added without the namespace")
		assert.Equal(t, map[[2]string]uint64{{"namespace", "timeout"}: 1}, waitHistogramCounts(t, tel))
	})

	t.Run("a repeat of a timed-out key is counted as a negative-cache passthrough", func(t *testing.T) {
		kp, _, tel := newMetricsTestProcessor(t, 100*time.Millisecond)
		kp.waitOnMiss.negativeTTL = time.Minute
		for range 3 {
			_, err := kp.processLogs(t.Context(), podLog())
			require.NoError(t, err)
		}
		assert.Equal(t, map[[2]string]uint64{{"pod", "timeout"}: 1}, waitHistogramCounts(t, tel), "one real wait; the repeats did not wait")
		metadatatest.AssertEqualK8sWaitPassthroughs(t, tel, []metricdata.DataPoint[int64]{
			sumPoint(2, kindPod, attribute.String("passthrough_reason", "negative_cache")),
		}, metricdatatest.IgnoreTimestamp())
	})

	t.Run("a lookup over the waiter cap is counted as a cap passthrough", func(t *testing.T) {
		kp, _, tel := newMetricsTestProcessor(t, 2*time.Second)
		kp.waitOnMiss.maxWaiters = 1
		started := make(chan struct{})
		go func() {
			close(started)
			_, _ = kp.processLogs(t.Context(), podLog()) // holds the only slot
		}()
		<-started
		time.Sleep(100 * time.Millisecond)
		_, err := kp.processLogs(t.Context(), missLog("other"))
		require.NoError(t, err)
		metadatatest.AssertEqualK8sWaitPassthroughs(t, tel, []metricdata.DataPoint[int64]{
			sumPoint(1, kindPod, attribute.String("passthrough_reason", "waiter_cap")),
		}, metricdatatest.IgnoreTimestamp())
	})

	t.Run("a cancelled wait is timed as canceled", func(t *testing.T) {
		kp, _, tel := newMetricsTestProcessor(t, 5*time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err := kp.processLogs(ctx, podLog())
		require.NoError(t, err)
		assert.Equal(t, map[[2]string]uint64{{"pod", "canceled"}: 1}, waitHistogramCounts(t, tel))
	})

	t.Run("a miss for a node IP is counted as an unindexable passthrough", func(t *testing.T) {
		kp, nc, tel := newMetricsTestProcessor(t, time.Second)
		kp.podAssociations = []kube.Association{{Sources: []kube.AssociationSource{{From: "resource_attribute", Name: "k8s.pod.ip"}}}}
		nc.nodeIPs = map[string]bool{"192.168.1.10": true}
		ld := plog.NewLogs()
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("k8s.pod.ip", "192.168.1.10")
		rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		_, err := kp.processLogs(t.Context(), ld)
		require.NoError(t, err)
		metadatatest.AssertEqualK8sWaitPassthroughs(t, tel, []metricdata.DataPoint[int64]{
			sumPoint(1, kindPod, attribute.String("passthrough_reason", "unindexable")),
		}, metricdatatest.IgnoreTimestamp())
		_, err = tel.GetMetric("otelcol.k8s.wait.duration")
		require.Error(t, err, "nothing waited")
	})

	t.Run("nothing is recorded when waiting is off", func(t *testing.T) {
		kp, _, tel := newMetricsTestProcessor(t, 0)
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		for _, name := range []string{"otelcol.k8s.wait.passthroughs", "otelcol.k8s.wait.duration"} {
			_, err := tel.GetMetric(name)
			require.Error(t, err, name)
		}
	})

	t.Run("a hit on the first lookup records nothing", func(t *testing.T) {
		kp, nc, tel := newMetricsTestProcessor(t, time.Second)
		hitSetup(nc)
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		for _, name := range []string{"otelcol.k8s.wait.passthroughs", "otelcol.k8s.wait.duration"} {
			_, err := tel.GetMetric(name)
			require.Error(t, err, name)
		}
	})
}
