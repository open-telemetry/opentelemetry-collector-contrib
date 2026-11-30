// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadatatest"
)

// The deadline is per batch. Once the first miss in a batch has used it up, later misses in the
// same batch have no time left: they must pass through, and must not be recorded as timeouts,
// remembered in the negative cache or counted towards the breaker.
func TestWaitOnMissLookupsWithNoTimeLeftAreNotTimeouts(t *testing.T) {
	const timeout = 150 * time.Millisecond
	kp, nc, tel := newMetricsTestProcessor(t, timeout)
	kp.waitOnMiss.negativeTTL = time.Minute
	kp.waitOnMiss.breakerThreshold = 3
	kp.waitOnMiss.breakerCooldown = time.Minute
	kp.waitOnMiss.breakerMaxCooldown = time.Minute

	ld := plog.NewLogs()
	for i := range 4 {
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("k8s.pod.name", fmt.Sprintf("gone-%d", i))
		rl.Resource().Attributes().PutStr("k8s.namespace.name", "ns1")
		rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	}
	start := time.Now()
	_, err := kp.processLogs(t.Context(), ld)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), timeout+100*time.Millisecond)

	assert.Equal(t, 1, kp.waitOnMiss.negativeLen(), "only the lookup that really waited is remembered")
	kp.waitOnMiss.bmu.Lock()
	consecutive, open := kp.waitOnMiss.consecutive, !kp.waitOnMiss.openUntil.IsZero()
	kp.waitOnMiss.bmu.Unlock()
	assert.Equal(t, 1, consecutive, "only the lookup that really waited counts towards the breaker")
	assert.False(t, open)
	metadatatest.AssertEqualK8sWaitPassthroughs(t, tel, []metricdata.DataPoint[int64]{
		sumPoint(3, attribute.String("lookup_kind", "pod"), attribute.String("passthrough_reason", "deadline_exhausted")),
	}, metricdatatest.IgnoreTimestamp())

	// and a pod that appears shortly afterwards is still waited for and enriched
	podID := kube.PodIdentifier{{Source: kube.AssociationSource{From: "resource_attribute", Name: "k8s.pod.name"}, Value: "late"}}
	go func() {
		time.Sleep(30 * time.Millisecond)
		nc.add(func() { nc.Pods[podID] = &kube.Pod{Name: "late", Attributes: map[string]string{"pod.attr": "yes"}} })
	}()
	out, err := kp.processLogs(t.Context(), missLog("late"))
	require.NoError(t, err)
	_, ok := out.ResourceLogs().At(0).Resource().Attributes().Get("pod.attr")
	assert.True(t, ok)
}

// With waiting off the processor must do no more work than before: no change-notifier calls and
// the namespace is looked up once per resource, not twice.
func TestWaitOnMissDisabledDoesNoExtraWork(t *testing.T) {
	kp, nc := newWaitTestProcessor(t, 0)
	hitSetup(nc)
	_, err := kp.processLogs(t.Context(), podLog())
	require.NoError(t, err)
	nc.mu.Lock()
	defer nc.mu.Unlock()
	assert.Equal(t, 0, nc.changedCalls, "the change notifier is not used")
	assert.Equal(t, 1, nc.nsCalls, "one namespace lookup per resource")
	assert.Equal(t, 0, nc.peekCalls)
}
