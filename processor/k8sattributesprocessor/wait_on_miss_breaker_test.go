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
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadatatest"
)

// After a run of waits that all time out, waiting stops for a cooldown. A probe wait ends the
// cooldown: if it also times out the cooldown doubles, and if it finds an entry waiting resumes.
func TestWaitOnMissBreaker(t *testing.T) {
	const (
		timeout  = 60 * time.Millisecond
		cooldown = 400 * time.Millisecond
	)
	newBreakerProcessor := func(t *testing.T) (*kubernetesprocessor, *notifyingClient) {
		kp, nc := newWaitTestProcessor(t, timeout)
		kp.waitOnMiss.breakerThreshold = 3
		kp.waitOnMiss.breakerCooldown = cooldown
		kp.waitOnMiss.breakerMaxCooldown = 10 * cooldown
		nc.add(func() { nc.Namespaces["ns1"] = &kube.Namespace{Name: "ns1"} })
		return kp, nc
	}
	// timed processes a batch for a pod that is not in the cache, and returns how long it took
	timed := func(t *testing.T, kp *kubernetesprocessor, name string) time.Duration {
		start := time.Now()
		_, err := kp.processLogs(t.Context(), missLog(name))
		require.NoError(t, err)
		return time.Since(start)
	}
	waits := func(d time.Duration) bool { return d >= timeout*9/10 }

	t.Run("opens after consecutive timeouts across different keys", func(t *testing.T) {
		kp, _ := newBreakerProcessor(t)
		for i := range 3 {
			assert.True(t, waits(timed(t, kp, fmt.Sprintf("gone-%d", i))), "wait %d", i)
		}
		for i := 3; i < 10; i++ {
			assert.Less(t, timed(t, kp, fmt.Sprintf("gone-%d", i)), timeout/2, "open: no wait for a new key")
		}
	})

	t.Run("a probe after the cooldown that times out doubles the cooldown", func(t *testing.T) {
		kp, _ := newBreakerProcessor(t)
		for i := range 3 {
			timed(t, kp, fmt.Sprintf("gone-%d", i))
		}
		time.Sleep(cooldown + 50*time.Millisecond)
		assert.True(t, waits(timed(t, kp, "probe-1")), "the first lookup after the cooldown is the probe")
		assert.Less(t, timed(t, kp, "probe-1-after"), timeout/2, "open again straight after the failed probe")
		time.Sleep(cooldown + 50*time.Millisecond) // one cooldown is no longer enough
		assert.Less(t, timed(t, kp, "too-early"), timeout/2, "the cooldown has doubled")
		time.Sleep(cooldown)
		assert.True(t, waits(timed(t, kp, "probe-2")), "probe after the doubled cooldown")
	})

	t.Run("only one probe at a time", func(t *testing.T) {
		kp, _ := newBreakerProcessor(t)
		for i := range 3 {
			timed(t, kp, fmt.Sprintf("gone-%d", i))
		}
		time.Sleep(cooldown + 50*time.Millisecond)
		results := make(chan time.Duration, 10)
		for i := range 10 {
			go func() { results <- timed(t, kp, fmt.Sprintf("concurrent-%d", i)) }()
		}
		probes := 0
		for range 10 {
			if waits(<-results) {
				probes++
			}
		}
		assert.Equal(t, 1, probes)
	})

	t.Run("a probe that finds the entry closes the breaker", func(t *testing.T) {
		kp, nc := newBreakerProcessor(t)
		kp.waitOnMiss.timeout = 2 * time.Second
		kp.waitOnMiss.breakerThreshold = 3
		for range 3 { // open it
			kp.waitOnMiss.breakerOnTimeout(false)
		}
		time.Sleep(cooldown + 50*time.Millisecond)
		podID := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: "late"}}
		go func() {
			time.Sleep(50 * time.Millisecond)
			nc.add(func() { nc.Pods[podID] = &kube.Pod{Name: "late"} })
		}()
		timed(t, kp, "late") // the probe: found
		kp.waitOnMiss.timeout = timeout
		for i := range 3 {
			assert.True(t, waits(timed(t, kp, fmt.Sprintf("after-%d", i))), "closed again: waits resume (%d)", i)
		}
	})

	t.Run("a cancelled wait is not a timeout and does not hold the probe", func(t *testing.T) {
		kp, _ := newBreakerProcessor(t)
		kp.waitOnMiss.timeout = 5 * time.Second
		for range 2 {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
			_, err := kp.processLogs(ctx, missLog("cancelled"))
			cancel()
			require.NoError(t, err)
		}
		kp.waitOnMiss.timeout = timeout
		for i := range 3 {
			assert.True(t, waits(timed(t, kp, fmt.Sprintf("gone-%d", i))), "cancelled waits did not count toward opening (%d)", i)
		}
	})

	t.Run("threshold 0 disables it", func(t *testing.T) {
		kp, _ := newBreakerProcessor(t)
		kp.waitOnMiss.breakerThreshold = 0
		for i := range 8 {
			assert.True(t, waits(timed(t, kp, fmt.Sprintf("gone-%d", i))), "wait %d", i)
		}
	})

	t.Run("passthroughs are counted with their own reason", func(t *testing.T) {
		kp, _, tel := newMetricsTestProcessor(t, timeout)
		kp.waitOnMiss.breakerThreshold = 2
		kp.waitOnMiss.breakerCooldown = time.Minute
		kp.waitOnMiss.breakerMaxCooldown = time.Minute
		for i := range 5 {
			timed(t, kp, fmt.Sprintf("gone-%d", i))
		}
		metadatatest.AssertEqualK8sWaitPassthroughs(t, tel, []metricdata.DataPoint[int64]{
			sumPoint(3, attribute.String("lookup_kind", "pod"), attribute.String("passthrough_reason", "breaker_open")),
		}, metricdatatest.IgnoreTimestamp())
	})
}
