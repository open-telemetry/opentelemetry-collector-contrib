// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kube // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"

import (
	"hash/maphash"
	"sync/atomic"
)

// changeBuckets is the number of notification buckets. Keys are hashed to a
// bucket, so memory is fixed whatever the number of waiters. Two keys in one
// bucket wake each other's waiters, which then re-run their lookup and wait
// again; that costs a recheck, never a missed wake-up.
const changeBuckets = 256

var changeSeed = maphash.MakeSeed()

// changeSet signals waiters when the cache entry for a key may have changed.
// The zero value is ready to use. A bucket's channel is created by the first
// waiter and dropped when it is signaled, so there is no cost without waiters.
type changeSet struct {
	buckets [changeBuckets]atomic.Pointer[chan struct{}]
}

func (*changeSet) podBucket(id PodIdentifier) int {
	return int(maphash.Comparable(changeSeed, id) % changeBuckets)
}

func (*changeSet) namespaceBucket(name string) int {
	return int(maphash.String(changeSeed, name) % changeBuckets)
}

// wait returns a channel closed the next time bucket i is signaled. Fetch it
// before the lookup it guards: an event stores its data before signaling, so
// a lookup after the fetch either sees the data or the channel is closed.
func (cs *changeSet) wait(i int) <-chan struct{} {
	for {
		if p := cs.buckets[i].Load(); p != nil {
			return *p
		}
		ch := make(chan struct{})
		if cs.buckets[i].CompareAndSwap(nil, &ch) {
			return ch
		}
	}
}

func (cs *changeSet) notify(i int) {
	if p := cs.buckets[i].Swap(nil); p != nil {
		close(*p)
	}
}
