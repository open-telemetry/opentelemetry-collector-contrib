// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor"

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadata"
)

const (
	defaultNegativeCacheMax = 10000

	// Circuit breaker defaults. After breakerThreshold consecutive waits that time out, waiting stops
	// for a cooldown; a probe wait then tests whether waiting helps again, doubling the cooldown
	// (up to the maximum) each time the probe also times out.
	defaultBreakerThreshold   = 3
	defaultBreakerCooldown    = 10 * time.Second
	defaultBreakerMaxCooldown = 5 * time.Minute
)

// missKey identifies a lookup that timed out: a pod identifier or a namespace name.
type missKey struct {
	pod kube.PodIdentifier
	ns  string
}

// waitOnMiss bounds how long a cache miss waits for the informer caches to catch up.
type waitOnMiss struct {
	timeout     time.Duration
	negativeTTL time.Duration // 0 disables the negative cache
	negativeMax int
	maxWaiters  int // 0 means no cap

	// breaker: see the defaults above. breakerThreshold 0 disables it.
	breakerThreshold   int
	breakerCooldown    time.Duration
	breakerMaxCooldown time.Duration

	telemetry *metadata.TelemetryBuilder // nil records nothing

	waiters atomic.Int64

	mu       sync.Mutex
	negative map[missKey]time.Time // key -> expiry

	bmu         sync.Mutex
	consecutive int       // waits that timed out in a row
	openUntil   time.Time // zero while closed
	cooldown    time.Duration
	probing     bool
}

func newWaitOnMiss(timeout time.Duration) *waitOnMiss {
	return &waitOnMiss{
		timeout:     timeout,
		negativeMax: defaultNegativeCacheMax,
		negative:    map[missKey]time.Time{},
	}
}

// batchDeadline returns the instant at which a batch stops waiting, or the
// zero time when waiting is disabled.
func (w *waitOnMiss) batchDeadline() time.Time {
	if w == nil || w.timeout <= 0 {
		return time.Time{}
	}
	return time.Now().Add(w.timeout)
}

func (k missKey) kind() string {
	if k.ns != "" {
		return "namespace"
	}
	return "pod"
}

// recordPassthrough counts a miss that was passed through without waiting.
func (w *waitOnMiss) recordPassthrough(ctx context.Context, key missKey, reason string) {
	if w.telemetry == nil {
		return
	}
	w.telemetry.K8sWaitPassthroughs.Add(ctx, 1, metric.WithAttributes(
		attribute.String("lookup_kind", key.kind()),
		attribute.String("passthrough_reason", reason),
	))
}

// recordWait times a wait.
func (w *waitOnMiss) recordWait(ctx context.Context, key missKey, outcome string, start time.Time) {
	if w.telemetry == nil {
		return
	}
	// ctx may be cancelled (outcome canceled); recording must not depend on it
	ctx = context.WithoutCancel(ctx)
	kind := attribute.String("lookup_kind", key.kind())
	w.telemetry.K8sWaitDuration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(kind, attribute.String("wait_outcome", outcome)))
}

func (w *waitOnMiss) recentlyTimedOut(key missKey) bool {
	if w.negativeTTL <= 0 {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	exp, ok := w.negative[key]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(w.negative, key)
		return false
	}
	return true
}

func (w *waitOnMiss) recordTimeout(key missKey) {
	if w.negativeTTL <= 0 {
		return
	}
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.negative) >= w.negativeMax {
		for k, exp := range w.negative {
			if now.After(exp) {
				delete(w.negative, k)
			}
		}
		for k := range w.negative { // still full: evict arbitrary entries
			if len(w.negative) < w.negativeMax {
				break
			}
			delete(w.negative, k)
		}
	}
	w.negative[key] = now.Add(w.negativeTTL)
}

func (w *waitOnMiss) negativeLen() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.negative)
}

// breakerAllow reports whether a wait may start. While the breaker is open it says no. When
// the cooldown has passed it lets exactly one wait through as a probe (probe is true).
func (w *waitOnMiss) breakerAllow() (allowed, probe bool) {
	if w.breakerThreshold <= 0 {
		return true, false
	}
	w.bmu.Lock()
	defer w.bmu.Unlock()
	if w.openUntil.IsZero() {
		return true, false
	}
	if time.Now().Before(w.openUntil) || w.probing {
		return false, false
	}
	w.probing = true
	return true, true
}

// breakerOnTimeout records a wait that reached its deadline.
func (w *waitOnMiss) breakerOnTimeout(probe bool) {
	if w.breakerThreshold <= 0 {
		return
	}
	w.bmu.Lock()
	defer w.bmu.Unlock()
	if probe {
		w.probing = false
		w.cooldown = min(2*w.cooldown, w.breakerMaxCooldown)
		w.openUntil = time.Now().Add(w.cooldown)
		return
	}
	w.consecutive++
	if w.consecutive >= w.breakerThreshold && w.openUntil.IsZero() {
		w.cooldown = w.breakerCooldown
		w.openUntil = time.Now().Add(w.cooldown)
	}
}

// breakerOnFound records a wait that ended because the entry appeared: waiting works, so close.
func (w *waitOnMiss) breakerOnFound() {
	if w.breakerThreshold <= 0 {
		return
	}
	w.bmu.Lock()
	defer w.bmu.Unlock()
	w.consecutive = 0
	w.openUntil = time.Time{}
	w.cooldown = 0
	w.probing = false
}

// breakerOnCancel records a wait that the caller abandoned. That says nothing about whether
// waiting helps, but a probe must not keep the probe slot.
func (w *waitOnMiss) breakerOnCancel(probe bool) {
	if probe && w.breakerThreshold > 0 {
		w.bmu.Lock()
		w.probing = false
		w.bmu.Unlock()
	}
}

func (w *waitOnMiss) acquire() bool {
	if w.maxWaiters > 0 && w.waiters.Add(1) > int64(w.maxWaiters) {
		w.waiters.Add(-1)
		return false
	}
	if w.maxWaiters <= 0 {
		w.waiters.Add(1)
	}
	return true
}

func (w *waitOnMiss) release() { w.waiters.Add(-1) }

// wait retries lookup whenever changed signals, until it succeeds, the deadline
// passes or ctx is done. A key that recently timed out, or any lookup over the
// waiter cap, gets no wait. changed is nil when the client cannot signal. It
// stops when lookup reports the entry resolved.
func (w *waitOnMiss) wait(ctx context.Context, deadline time.Time, key missKey, changed func() <-chan struct{}, unmatchable func() bool, lookup func(retry bool) bool) {
	if w == nil || deadline.IsZero() || changed == nil {
		lookup(false)
		return
	}
	ch := changed() // fetch before lookup so no change is missed
	if lookup(false) {
		return
	}
	if unmatchable != nil && unmatchable() {
		// The key can never be matched (an IP shared by the pods of a node), so waiting is pointless
		// and says nothing about whether waiting helps.
		w.recordPassthrough(ctx, key, "unindexable")
		return
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		// An earlier miss in this batch used up the deadline. This is not evidence about this key.
		w.recordPassthrough(ctx, key, "deadline_exhausted")
		return
	}
	// A wait that starts with less than half the timeout left is cut short by the batch, so
	// its outcome must not feed the negative cache or the breaker.
	countable := remaining >= w.timeout/2
	if w.recentlyTimedOut(key) {
		w.recordPassthrough(ctx, key, "negative_cache")
		return
	}
	if !w.acquire() {
		w.recordPassthrough(ctx, key, "waiter_cap")
		return
	}
	defer w.release()
	allowed, probe := w.breakerAllow()
	if !allowed {
		w.recordPassthrough(ctx, key, "breaker_open")
		return
	}
	start := time.Now()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for {
		select {
		case <-ch:
		case <-timer.C:
			if lookup(true) {
				w.breakerOnFound()
				w.recordWait(ctx, key, "found", start)
				return
			}
			if countable {
				w.recordTimeout(key)
				w.breakerOnTimeout(probe)
			} else {
				w.breakerOnCancel(probe) // frees the probe slot without counting
			}
			w.recordWait(ctx, key, "timeout", start)
			return
		case <-ctx.Done():
			w.breakerOnCancel(probe)
			w.recordWait(ctx, key, "canceled", start)
			return
		}
		ch = changed()
		if lookup(true) {
			w.breakerOnFound()
			w.recordWait(ctx, key, "found", start)
			return
		}
	}
}

func (w *waitOnMiss) getPod(ctx context.Context, c kube.Client, deadline time.Time, id kube.PodIdentifier) (pod *kube.Pod, found bool) {
	if deadline.IsZero() { // waiting is off: no extra work on the hot path
		return c.GetPod(id)
	}
	var changed func() <-chan struct{}
	if n, ok := c.(kube.ChangeNotifier); ok {
		changed = func() <-chan struct{} { return n.PodChanged(id) }
	}
	peeker, canPeek := c.(kube.PodPeeker)
	ignored, _ := c.(kube.IgnoredPodChecker)
	var unmatchable func() bool
	if nodes, ok := c.(kube.NodeIPChecker); ok {
		unmatchable = func() bool { return isNodeIPKey(nodes, id) }
	}
	w.wait(ctx, deadline, missKey{pod: id}, changed, unmatchable, func(retry bool) bool {
		// only the first lookup counts as a lookup miss; retries must not inflate the metric
		if retry && canPeek {
			pod, found = peeker.PeekPod(id)
		} else {
			pod, found = c.GetPod(id)
		}
		// a pod that is cached but ignored will never be returned: stop waiting
		return found || (ignored != nil && ignored.IsIgnoredPod(id))
	})
	return pod, found
}

func (w *waitOnMiss) waitForNamespace(ctx context.Context, c kube.Client, deadline time.Time, namespace string) {
	if deadline.IsZero() { // waiting is off
		return
	}
	if nw, ok := c.(kube.NamespaceWatcher); ok && !nw.WatchesNamespaces() {
		return // the namespace cache is not populated, so waiting could never succeed
	}
	var changed func() <-chan struct{}
	if n, ok := c.(kube.ChangeNotifier); ok {
		changed = func() <-chan struct{} { return n.NamespaceChanged(namespace) }
	}
	w.wait(ctx, deadline, missKey{ns: namespace}, changed, nil, func(bool) bool {
		_, found := c.GetNamespace(namespace)
		return found
	})
}

// isNodeIPKey reports whether the identifier looks the pod up by an IP that belongs to a node: the
// connection IP, or the k8s.pod.ip or host.name resource attributes. Other keys are never checked.
func isNodeIPKey(nodes kube.NodeIPChecker, id kube.PodIdentifier) bool {
	for i := range id {
		src := id[i].Source
		if src.From == "" {
			break
		}
		ipKey := src.From == kube.ConnectionSource ||
			(src.From == kube.ResourceSource && (src.Name == string(conventions.K8SPodIPKey) || src.Name == string(conventions.HostNameKey)))
		if ipKey && nodes.IsNodeIP(id[i].Value) {
			return true
		}
	}
	return false
}
