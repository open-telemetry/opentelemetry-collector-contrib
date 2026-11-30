// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadata"
)

// A synchronous caller that works through a backlog (as filelog does) for pods or
// namespaces the apiserver has already deleted must not wait the full timeout for
// every batch. The negative cache limits it to roughly one timeout per key per TTL.
func TestWaitOnMissBacklogForDeletedObjects(t *testing.T) {
	const (
		timeout = 100 * time.Millisecond
		ttl     = 300 * time.Millisecond
		runFor  = 1500 * time.Millisecond
	)

	// drain feeds batches back to back from one caller, as a receiver working through a backlog does.
	drain := func(t *testing.T, kp *kubernetesprocessor, next func(i int) plog.Logs) (batches, waited int, waiting time.Duration) {
		start := time.Now()
		for i := 0; time.Since(start) < runFor; i++ {
			t0 := time.Now()
			_, err := kp.processLogs(t.Context(), next(i))
			require.NoError(t, err)
			batches++
			if d := time.Since(t0); d > timeout/2 {
				waited++
				waiting += d
				assert.Less(t, d, timeout+100*time.Millisecond, "a single batch is never held longer than the timeout")
			}
		}
		return batches, waited, waiting
	}
	// at most one timeout per TTL cycle per key, plus the first
	maxWaits := func(keys int) int { return keys * (int(runFor/ttl) + 1) }

	t.Run("one deleted pod", func(t *testing.T) {
		kp, nc := newWaitTestProcessor(t, timeout)
		kp.waitOnMiss.negativeTTL = ttl
		nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
		batches, waited, waiting := drain(t, kp, func(int) plog.Logs { return missLog("deleted") })
		t.Logf("batches=%d waited=%d waiting=%s of %s", batches, waited, waiting.Round(time.Millisecond), runFor)
		assert.LessOrEqual(t, waited, maxWaits(1))
		assert.Greater(t, batches, 100*waited, "almost every batch passes through without waiting")
	})

	t.Run("many pods in a namespace that has been deleted", func(t *testing.T) {
		kp, nc := newWaitTestProcessor(t, timeout)
		kp.waitOnMiss.negativeTTL = ttl
		// pods are cached, their namespace is gone: one namespace key is shared by all of them
		nc.add(func() {
			for i := range 20 {
				id := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: fmt.Sprintf("p%d", i)}}
				nc.Pods[id] = &kube.Pod{Name: fmt.Sprintf("p%d", i), Attributes: map[string]string{"pod.attr": "yes"}}
			}
		})
		batches, waited, waiting := drain(t, kp, func(i int) plog.Logs { return missLog(fmt.Sprintf("p%d", i%20)) })
		t.Logf("batches=%d waited=%d waiting=%s of %s", batches, waited, waiting.Round(time.Millisecond), runFor)
		assert.LessOrEqual(t, waited, maxWaits(1), "the namespace key is shared, so it costs one wait per TTL, not one per pod")
		assert.Greater(t, batches, 100*waited)
	})

	t.Run("a few distinct deleted pods: each pays one wait per TTL", func(t *testing.T) {
		const pods = 2 // one pass over the keys (pods x timeout) is shorter than the TTL
		kp, nc := newWaitTestProcessor(t, timeout)
		kp.waitOnMiss.negativeTTL = ttl
		nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
		batches, waited, waiting := drain(t, kp, func(i int) plog.Logs { return missLog(fmt.Sprintf("gone-%d", i%pods)) })
		t.Logf("batches=%d waited=%d waiting=%s of %s", batches, waited, waiting.Round(time.Millisecond), runFor)
		assert.LessOrEqual(t, waited, maxWaits(pods))
		assert.Greater(t, batches, 100*waited)
	})

	// A backlog for many distinct pods that no longer exist, worked through by one synchronous
	// caller. The negative cache is per key, and one pass over the keys (pods x timeout) takes
	// longer than the TTL, so it cannot help here. Waiting must still stop being paid on every
	// batch: only a few waits, then the caller runs at full speed.
	t.Run("many distinct deleted pods: the caller is not made to wait on every batch", func(t *testing.T) {
		const pods = 5 // 5 x timeout > TTL
		kp, nc := newWaitTestProcessor(t, timeout)
		kp.waitOnMiss.negativeTTL = ttl
		kp.waitOnMiss.breakerThreshold = 3
		kp.waitOnMiss.breakerCooldown = ttl
		kp.waitOnMiss.breakerMaxCooldown = 2 * time.Second
		nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
		batches, waited, waiting := drain(t, kp, func(i int) plog.Logs { return missLog(fmt.Sprintf("gone-%d", i%pods)) })
		t.Logf("batches=%d waited=%d waiting=%s of %s", batches, waited, waiting.Round(time.Millisecond), runFor)
		assert.LessOrEqual(t, waited, 6, "only a few waits are paid")
		assert.Less(t, waiting, runFor/2, "the caller does not spend most of its time waiting")
		assert.Greater(t, batches, 100*waited, "almost every batch passes through without waiting")
	})
}

// Current behavior, recorded so a change is deliberate. A key that timed out is
// not waited for again until its entry expires, even if a different pod has since
// been given that IP and its first record arrives before the IP reaches the cache.
func TestWaitOnMissIPReuseInsideNegativeTTL(t *testing.T) {
	ipSrc := kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.ip"}
	byIP := kube.PodIdentifier{kube.PodIdentifierAttributeFromSource(ipSrc, "10.0.0.1")}
	newPod := &kube.Pod{Name: "new", Attributes: map[string]string{"pod.attr": "yes"}}

	kp, nc := newWaitTestProcessor(t, 100*time.Millisecond)
	kp.podAssociations = []kube.Association{{Sources: []kube.AssociationSource{ipSrc}}}
	kp.waitOnMiss.negativeTTL = time.Minute
	nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
	logForIP := func() plog.Logs {
		ld := podLog()
		ld.ResourceLogs().At(0).Resource().Attributes().PutStr("k8s.pod.ip", "10.0.0.1")
		return ld
	}
	enriched := func(ld plog.Logs) bool {
		_, ok := ld.ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
		return ok
	}

	// 1. a late signal for a pod that no longer exists: the IP key times out
	_, err := kp.processLogs(t.Context(), logForIP())
	require.NoError(t, err)

	// 2. another pod is given the same IP; its record arrives before its IP is cached
	start := time.Now()
	out, err := kp.processLogs(t.Context(), logForIP())
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 50*time.Millisecond, "no wait: the key is in the negative cache")
	assert.False(t, enriched(out), "so this first record of the new pod is not enriched")

	// 3. once the IP is cached the lookup hits, whatever the negative cache says
	nc.add(func() { nc.Pods[byIP] = newPod })
	out, err = kp.processLogs(t.Context(), logForIP())
	require.NoError(t, err)
	assert.True(t, enriched(out))
}

// A sender that gives up before the wait ends: the processor stops waiting, still
// forwards the unenriched batch, and the sender's retry delivers it again. The same
// records arrive twice, the first copy without enrichment.
func TestWaitLongerThanSenderTimeout(t *testing.T) {
	podID := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: "p1"}}
	nc := &notifyingClient{fakeClient: fakeClient{
		Pods:       map[kube.PodIdentifier]*kube.Pod{},
		Namespaces: map[string]*kube.Namespace{"ns1": {Name: "ns1"}},
	}}
	provider := func(component.TelemetrySettings, k8sconfig.APIConfig, kube.ExtractionRules, kube.Filters, []kube.Association, kube.Excludes, kube.APIClientsetProvider, kube.InformersFactoryList, bool, time.Duration, time.Duration, time.Duration, kube.KubeletConfig) (kube.Client, error) {
		return nc, nil
	}
	sink := new(consumertest.LogsSink)
	assocOpt := func(p *kubernetesprocessor) error {
		p.podAssociations = []kube.Association{{Sources: []kube.AssociationSource{{From: "resource_attribute", Name: "k8s.pod.name"}}}}
		return nil
	}
	lp, err := createLogsProcessorWithOptions(t.Context(), processortest.NewNopSettings(metadata.Type), createDefaultConfig(), sink,
		assocOpt, withWaitOnMiss(5*time.Second, 0, 0), withKubeClientProvider(provider))
	require.NoError(t, err)
	require.NoError(t, lp.Start(t.Context(), &nopHost{reportFunc: func(*componentstatus.Event) {}}))
	t.Cleanup(func() { _ = lp.Shutdown(context.Background()) }) //nolint:usetesting

	// the sender's deadline (100ms) is shorter than the wait (5s)
	senderCtx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = lp.ConsumeLogs(senderCtx, podLog())
	require.NoError(t, err, "the processor does not report the cancellation")
	assert.Less(t, time.Since(start), time.Second, "the wait ended when the sender gave up")
	require.Len(t, sink.AllLogs(), 1, "the batch was forwarded although the sender has given up")
	_, enriched := sink.AllLogs()[0].ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
	assert.False(t, enriched, "and forwarded without enrichment")

	// the sender retries; the pod is now cached
	nc.add(func() { nc.Pods[podID] = &kube.Pod{Name: "p1", Attributes: map[string]string{"pod.attr": "yes"}} })
	require.NoError(t, lp.ConsumeLogs(t.Context(), podLog()))
	require.Len(t, sink.AllLogs(), 2, "the retry delivers the same records a second time")
	_, enriched = sink.AllLogs()[1].ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
	assert.True(t, enriched)
}
