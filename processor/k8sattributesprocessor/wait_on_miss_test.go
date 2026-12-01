// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadata"
)

// notifyingClient is a fake whose cache can be filled after the processor started waiting.
type notifyingClient struct {
	fakeClient
	mu           sync.Mutex
	ch           chan struct{}
	getCalls     int // GetPod calls that missed: what the real client counts as lookup misses
	nsCalls      int // GetNamespace calls
	changedCalls int // PodChanged and NamespaceChanged calls
	peekCalls    int
	nodeIPs      map[string]bool
}

func (n *notifyingClient) PodChanged(kube.PodIdentifier) <-chan struct{} { return n.changed() }

func (n *notifyingClient) NamespaceChanged(string) <-chan struct{} { return n.changed() }

func (n *notifyingClient) changed() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.changedCalls++
	if n.ch == nil {
		n.ch = make(chan struct{})
	}
	return n.ch
}

func (n *notifyingClient) GetPod(id kube.PodIdentifier) (*kube.Pod, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p, ok := n.Pods[id]
	if !ok {
		n.getCalls++
	}
	return p, ok
}

func (n *notifyingClient) IsNodeIP(ip string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.nodeIPs[ip]
}

func (n *notifyingClient) PeekPod(id kube.PodIdentifier) (*kube.Pod, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.peekCalls++
	p, ok := n.Pods[id]
	return p, ok
}

func (n *notifyingClient) GetNamespace(ns string) (*kube.Namespace, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.nsCalls++
	v, ok := n.Namespaces[ns]
	return v, ok
}

func (n *notifyingClient) add(f func()) {
	n.mu.Lock()
	f()
	if n.ch != nil {
		close(n.ch)
		n.ch = nil
	}
	n.mu.Unlock()
}

func newWaitTestProcessor(t *testing.T, timeout time.Duration) (*kubernetesprocessor, *notifyingClient) {
	t.Helper()
	return newWaitTestProcessorWithTelemetry(t, timeout, componenttest.NewNopTelemetrySettings())
}

func newWaitTestProcessorWithTelemetry(t *testing.T, timeout time.Duration, set component.TelemetrySettings) (*kubernetesprocessor, *notifyingClient) {
	t.Helper()
	nc := &notifyingClient{fakeClient: fakeClient{
		Pods:       map[kube.PodIdentifier]*kube.Pod{},
		Namespaces: map[string]*kube.Namespace{},
	}}
	kp := &kubernetesprocessor{
		logger:     processortest.NewNopSettings(processortest.NopType).Logger,
		kc:         nc,
		waitOnMiss: newWaitOnMiss(timeout),
		podAssociations: []kube.Association{{Sources: []kube.AssociationSource{
			{From: "resource_attribute", Name: "k8s.pod.name"},
		}}},
	}
	telemetry, err := metadata.NewTelemetryBuilder(set)
	require.NoError(t, err)
	kp.telemetry = telemetry
	kp.waitOnMiss.telemetry = telemetry
	return kp, nc
}

func podLog() plog.Logs {
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("k8s.pod.name", "p1")
	rl.Resource().Attributes().PutStr("k8s.namespace.name", "ns1")
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	return ld
}

func TestWaitOnMiss(t *testing.T) {
	podID := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: "p1"}}
	pod := &kube.Pod{Name: "p1", Attributes: map[string]string{"pod.attr": "yes"}}
	ns := &kube.Namespace{Name: "ns1", Attributes: map[string]string{"ns.attr": "yes"}}

	t.Run("disabled does not wait", func(t *testing.T) {
		kp, _ := newWaitTestProcessor(t, 0)
		start := time.Now()
		out, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		assert.Less(t, time.Since(start), 500*time.Millisecond)
		_, ok := out.ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
		assert.False(t, ok)
	})

	t.Run("pod and namespace arriving late are enriched", func(t *testing.T) {
		kp, nc := newWaitTestProcessor(t, 5*time.Second)
		go func() {
			time.Sleep(100 * time.Millisecond)
			nc.add(func() { nc.Pods[podID] = pod })
			time.Sleep(100 * time.Millisecond)
			nc.add(func() { nc.Namespaces["ns1"] = ns })
		}()
		out, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		attrs := out.ResourceLogs().At(0).Resource().Attributes()
		v, ok := attrs.Get("pod.attr")
		require.True(t, ok)
		assert.Equal(t, "yes", v.Str())
		v, ok = attrs.Get("ns.attr")
		require.True(t, ok)
		assert.Equal(t, "yes", v.Str())
	})

	t.Run("negative cache skips the wait for a recently timed-out key", func(t *testing.T) {
		kp, nc := newWaitTestProcessor(t, 200*time.Millisecond)
		kp.waitOnMiss.negativeTTL = time.Minute
		nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} }) // only the pod misses
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		start := time.Now()
		_, err = kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		assert.Less(t, time.Since(start), 100*time.Millisecond)
	})

	t.Run("negative entry expires", func(t *testing.T) {
		kp, _ := newWaitTestProcessor(t, 100*time.Millisecond)
		kp.waitOnMiss.negativeTTL = 150 * time.Millisecond
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		time.Sleep(200 * time.Millisecond)
		start := time.Now()
		_, err = kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	})

	t.Run("key that appears after a timeout is enriched despite the negative entry", func(t *testing.T) {
		kp, nc := newWaitTestProcessor(t, 50*time.Millisecond)
		kp.waitOnMiss.negativeTTL = time.Minute
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		nc.add(func() {
			nc.Pods[podID] = pod
			nc.Namespaces["ns1"] = ns
		})
		out, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		_, ok := out.ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
		assert.True(t, ok)
	})

	t.Run("negative cache is bounded", func(t *testing.T) {
		kp, _ := newWaitTestProcessor(t, 10*time.Millisecond)
		kp.waitOnMiss.negativeTTL = time.Minute
		kp.waitOnMiss.negativeMax = 5
		for i := range 50 {
			ld := plog.NewLogs()
			rl := ld.ResourceLogs().AppendEmpty()
			rl.Resource().Attributes().PutStr("k8s.pod.name", "p"+string(rune('a'+i)))
			rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
			_, err := kp.processLogs(t.Context(), ld)
			require.NoError(t, err)
		}
		assert.LessOrEqual(t, kp.waitOnMiss.negativeLen(), 5)
	})

	t.Run("waiter cap passes records through immediately", func(t *testing.T) {
		kp, _ := newWaitTestProcessor(t, 2*time.Second)
		kp.waitOnMiss.maxWaiters = 1
		started := make(chan struct{})
		go func() {
			close(started)
			_, _ = kp.processLogs(t.Context(), podLog()) // holds the only waiter slot
		}()
		<-started
		time.Sleep(100 * time.Millisecond)
		start := time.Now()
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		assert.Less(t, time.Since(start), 500*time.Millisecond)
	})

	t.Run("deadline is per batch not per record", func(t *testing.T) {
		kp, _ := newWaitTestProcessor(t, 300*time.Millisecond)
		ld := plog.NewLogs()
		for range 10 {
			rl := ld.ResourceLogs().AppendEmpty()
			rl.Resource().Attributes().PutStr("k8s.pod.name", "never")
			rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		}
		start := time.Now()
		_, err := kp.processLogs(t.Context(), ld)
		require.NoError(t, err)
		assert.Less(t, time.Since(start), 900*time.Millisecond)
	})
}

func missLog(name string) plog.Logs {
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("k8s.pod.name", name)
	rl.Resource().Attributes().PutStr("k8s.namespace.name", "ns1")
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	return ld
}

func hitSetup(nc *notifyingClient) {
	id := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: "p1"}}
	nc.add(func() {
		nc.Pods[id] = &kube.Pod{Name: "p1", Attributes: map[string]string{"pod.attr": "yes"}}
		nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"}
	})
}

// Batches that are fully served from the cache must not be slowed down by other
// callers' batches that are waiting, including when the waiter cap is saturated
// and while the cache is changing.
func TestWaitOnMissDoesNotDelayBatchesThatHit(t *testing.T) {
	const timeout = time.Second
	for _, tc := range []struct {
		name       string
		maxWaiters int
		churn      bool
	}{
		{name: "waiters under the cap", maxWaiters: 100},
		{name: "waiter cap saturated", maxWaiters: 5},
		{name: "cache changing while waiting", maxWaiters: 100, churn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kp, nc := newWaitTestProcessor(t, timeout)
			kp.waitOnMiss.maxWaiters = tc.maxWaiters
			hitSetup(nc)

			stop := make(chan struct{})
			if tc.churn {
				go func() {
					for {
						select {
						case <-stop:
							return
						case <-time.After(time.Millisecond):
							nc.add(func() {}) // wake all waiters
						}
					}
				}()
			}

			var wg sync.WaitGroup
			var missMu sync.Mutex
			var missLat []time.Duration
			for i := range 50 {
				wg.Go(func() {
					start := time.Now()
					_, _ = kp.processLogs(t.Context(), missLog("never-"+string(rune('a'+i%26))+string(rune('a'+i/26))))
					missMu.Lock()
					missLat = append(missLat, time.Since(start))
					missMu.Unlock()
				})
			}
			time.Sleep(100 * time.Millisecond) // let the missing batches start waiting

			var worstHit time.Duration
			var hitMu sync.Mutex
			var hits sync.WaitGroup
			for range 50 {
				hits.Go(func() {
					start := time.Now()
					out, err := kp.processLogs(t.Context(), podLog())
					d := time.Since(start)
					assert.NoError(t, err)
					_, ok := out.ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
					assert.True(t, ok)
					hitMu.Lock()
					worstHit = max(worstHit, d)
					hitMu.Unlock()
				})
			}
			hits.Wait()
			close(stop)
			wg.Wait()

			assert.Less(t, worstHit, timeout/4, "a batch served from the cache was delayed by waiting batches")
			// precondition: the missing batches really waited
			waited := 0
			for _, d := range missLat {
				if d >= timeout*9/10 {
					waited++
				}
			}
			assert.Positive(t, waited)
		})
	}
}

// One caller handles batches one after another, as a receiver with a single
// stream does. A waiting batch delays what follows it from that caller, but only
// by one timeout in total, and a batch before it is unaffected.
func TestWaitOnMissSequentialCaller(t *testing.T) {
	const timeout = 400 * time.Millisecond
	slack := 200 * time.Millisecond

	run := func(t *testing.T, negativeTTL time.Duration) (before, miss1, miss2, after time.Duration) {
		kp, nc := newWaitTestProcessor(t, timeout)
		kp.waitOnMiss.negativeTTL = negativeTTL
		hitSetup(nc)
		timed := func(ld plog.Logs) time.Duration {
			start := time.Now()
			_, err := kp.processLogs(t.Context(), ld)
			require.NoError(t, err)
			return time.Since(start)
		}
		before = timed(podLog())
		miss1 = timed(missLog("never"))
		miss2 = timed(missLog("never")) // same key again
		after = timed(podLog())
		return before, miss1, miss2, after
	}

	t.Run("with negative cache a repeated miss costs one timeout in total", func(t *testing.T) {
		before, miss1, miss2, after := run(t, time.Minute)
		assert.Less(t, before, slack, "batch before the waiting one")
		assert.GreaterOrEqual(t, miss1, timeout*9/10)
		assert.Less(t, miss1, timeout+slack)
		assert.Less(t, miss2, slack, "repeat of a timed-out key")
		assert.Less(t, after, slack, "batch after the waiting ones")
	})

	t.Run("without negative cache each miss costs a timeout", func(t *testing.T) {
		_, miss1, miss2, after := run(t, 0)
		assert.GreaterOrEqual(t, miss1, timeout*9/10)
		assert.GreaterOrEqual(t, miss2, timeout*9/10)
		assert.Less(t, after, slack, "the batch after is not itself slowed, only queued behind")
	})
}

// A batch mixing resources that hit and miss is held for at most one timeout.
func TestWaitOnMissMixedBatchHeldOnceOnly(t *testing.T) {
	const timeout = 300 * time.Millisecond
	kp, nc := newWaitTestProcessor(t, timeout)
	hitSetup(nc)
	ld := plog.NewLogs()
	for i := range 20 {
		name := "p1"
		if i%2 == 1 {
			name = "never-" + string(rune('a'+i))
		}
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("k8s.pod.name", name)
		rl.Resource().Attributes().PutStr("k8s.namespace.name", "ns1")
		rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	}
	start := time.Now()
	out, err := kp.processLogs(t.Context(), ld)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), timeout+200*time.Millisecond)
	for i := 0; i < out.ResourceLogs().Len(); i += 2 {
		_, ok := out.ResourceLogs().At(i).Resource().Attributes().Get("pod.attr")
		assert.True(t, ok, "resource that hit is still enriched")
	}
}

// Policy: the processor waits only for the key it was configured to match on.
// A pod that exists but has no IP yet is enriched immediately when matched by a
// key that does not need the IP, and is waited for when matched by IP.
func TestWaitOnMissPodWithoutIP(t *testing.T) {
	const timeout = 3 * time.Second
	uidSrc := kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.uid"}
	ipSrc := kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.ip"}
	byUID := kube.PodIdentifier{kube.PodIdentifierAttributeFromSource(uidSrc, "u1")}
	byIP := kube.PodIdentifier{kube.PodIdentifierAttributeFromSource(ipSrc, "10.0.0.1")}
	pod := &kube.Pod{Name: "p1", Attributes: map[string]string{"pod.attr": "yes"}}

	newCase := func(t *testing.T, src kube.AssociationSource) (*kubernetesprocessor, *notifyingClient) {
		kp, nc := newWaitTestProcessor(t, timeout)
		kp.podAssociations = []kube.Association{{Sources: []kube.AssociationSource{src}}}
		// the pod was created but has no IP: only its UID identifier is cached
		nc.add(func() {
			nc.Pods[byUID] = pod
			nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"}
		})
		return kp, nc
	}
	logFor := func() plog.Logs {
		ld := plog.NewLogs()
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("k8s.pod.uid", "u1")
		rl.Resource().Attributes().PutStr("k8s.pod.ip", "10.0.0.1")
		rl.Resource().Attributes().PutStr("k8s.namespace.name", "ns1")
		rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		return ld
	}
	enriched := func(ld plog.Logs) bool {
		_, ok := ld.ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
		return ok
	}

	t.Run("matched by UID: no wait for the IP", func(t *testing.T) {
		kp, _ := newCase(t, uidSrc)
		start := time.Now()
		out, err := kp.processLogs(t.Context(), logFor())
		require.NoError(t, err)
		assert.Less(t, time.Since(start), 200*time.Millisecond)
		assert.True(t, enriched(out))
	})

	t.Run("matched by IP: waits until the IP arrives", func(t *testing.T) {
		kp, nc := newCase(t, ipSrc)
		go func() {
			time.Sleep(200 * time.Millisecond)
			nc.add(func() { nc.Pods[byIP] = pod }) // the update that carries the IP
		}()
		start := time.Now()
		out, err := kp.processLogs(t.Context(), logFor())
		require.NoError(t, err)
		d := time.Since(start)
		assert.GreaterOrEqual(t, d, 150*time.Millisecond, "should have waited for the IP")
		assert.Less(t, d, timeout/2, "should wake on the update, not at the deadline")
		assert.True(t, enriched(out))
	})

	t.Run("matched by IP and the IP never arrives: bounded by the deadline", func(t *testing.T) {
		kp, _ := newCase(t, ipSrc)
		kp.waitOnMiss.timeout = 300 * time.Millisecond
		start := time.Now()
		out, err := kp.processLogs(t.Context(), func() plog.Logs { return logFor() }())
		require.NoError(t, err)
		d := time.Since(start)
		assert.GreaterOrEqual(t, d, 250*time.Millisecond)
		assert.Less(t, d, 600*time.Millisecond)
		assert.False(t, enriched(out))
	})
}

// Retrying a lookup while waiting must not be counted as extra lookup misses:
// the real client counts a miss on every GetPod miss, so retries have to use PeekPod.
func TestWaitOnMissRetriesAreNotCountedAsLookupMisses(t *testing.T) {
	podID := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: "p1"}}
	kp, nc := newWaitTestProcessor(t, 5*time.Second)
	nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
	go func() {
		for range 10 { // unrelated cache changes wake the waiter
			time.Sleep(10 * time.Millisecond)
			nc.add(func() {})
		}
		nc.add(func() { nc.Pods[podID] = &kube.Pod{Name: "p1", Attributes: map[string]string{"pod.attr": "yes"}} })
	}()
	out, err := kp.processLogs(t.Context(), podLog())
	require.NoError(t, err)
	_, ok := out.ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
	require.True(t, ok)

	nc.mu.Lock()
	defer nc.mu.Unlock()
	assert.Equal(t, 1, nc.getCalls, "only the first lookup counts as a miss")
	assert.GreaterOrEqual(t, nc.peekCalls, 10, "retries happened")
}

func associationCounts(t *testing.T, tel *componenttest.Telemetry) map[string]int64 {
	t.Helper()
	m, err := tel.GetMetric("otelcol.k8s.pod.association")
	require.NoError(t, err)
	sum, ok := m.Data.(metricdata.Sum[int64])
	require.True(t, ok)
	out := map[string]int64{}
	for _, dp := range sum.DataPoints {
		status, _ := dp.Attributes.Value("status")
		out[status.AsString()] += dp.Value
	}
	return out
}

// The association metric reports the outcome of the lookup, once per resource,
// after any waiting: found after a wait is a success, timed out is an error.
func TestWaitOnMissAssociationMetricReportsFinalOutcome(t *testing.T) {
	podID := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: "p1"}}

	t.Run("found after waiting counts one success and no error", func(t *testing.T) {
		tel := componenttest.NewTelemetry()
		t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.Background())) }) //nolint:usetesting
		kp, nc := newWaitTestProcessorWithTelemetry(t, 5*time.Second, tel.NewTelemetrySettings())
		nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
		go func() {
			time.Sleep(100 * time.Millisecond)
			nc.add(func() { nc.Pods[podID] = &kube.Pod{Name: "p1"} })
		}()
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		assert.Equal(t, map[string]int64{"success": 1}, associationCounts(t, tel))
	})

	t.Run("timed out counts one error", func(t *testing.T) {
		tel := componenttest.NewTelemetry()
		t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.Background())) }) //nolint:usetesting
		kp, nc := newWaitTestProcessorWithTelemetry(t, 100*time.Millisecond, tel.NewTelemetrySettings())
		nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
		_, err := kp.processLogs(t.Context(), podLog())
		require.NoError(t, err)
		assert.Equal(t, map[string]int64{"error": 1}, associationCounts(t, tel))
	})
}
