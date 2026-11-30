// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor"

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
)

const (
	defaultNegativeCacheMax = 10000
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

	waiters atomic.Int64

	mu       sync.Mutex
	negative map[missKey]time.Time // key -> expiry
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
func (w *waitOnMiss) wait(ctx context.Context, deadline time.Time, key missKey, changed func() <-chan struct{}, lookup func(retry bool) bool) {
	if w == nil || deadline.IsZero() || changed == nil {
		lookup(false)
		return
	}
	ch := changed() // fetch before lookup so no change is missed
	if lookup(false) {
		return
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		// An earlier miss in this batch used up the deadline. This is not evidence about this key.
		return
	}
	// A wait that starts with less than half the timeout left is cut short by the batch, so
	// its outcome must not feed the negative cache.
	countable := remaining >= w.timeout/2
	if w.recentlyTimedOut(key) {
		return
	}
	if !w.acquire() {
		return
	}
	defer w.release()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for {
		select {
		case <-ch:
		case <-timer.C:
			if lookup(true) {
				return
			}
			if countable {
				w.recordTimeout(key)
			}
			return
		case <-ctx.Done():
			return
		}
		ch = changed()
		if lookup(true) {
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
	w.wait(ctx, deadline, missKey{pod: id}, changed, func(retry bool) bool {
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
	w.wait(ctx, deadline, missKey{ns: namespace}, changed, func(bool) bool {
		_, found := c.GetNamespace(namespace)
		return found
	})
}
