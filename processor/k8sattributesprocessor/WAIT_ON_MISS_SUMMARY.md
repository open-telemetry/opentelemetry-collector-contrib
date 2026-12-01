# k8sattributes: waiting on a cache miss (withdrawn)

This summarises an attempt at issue #53701 in `processor/k8sattributesprocessor` and why the draft PR is withdrawn. Claims are marked **tested** (unit test on the branch), **measured** (observed in a run) or **inference** (reasoned, not tested).

## Original goal

The processor enriches telemetry from informer caches of pods and namespaces. A record that arrives before its pod, pod IP or namespace is cached is passed on unenriched and never revisited. `wait_for_metadata` only covers start-up.

The goal was a small opt-in change: `wait_on_miss_timeout` (default off). On a miss, wait for the cache to change and retry, bounded by one deadline per batch.

**Measured** on a kind cluster with a proxy delaying watch events: misses occurred for OTLP records matched by pod name and namespace, by the connection IP of an in-pod workload (the pod IP reaches the cache on a later update than the pod), and for `filelog` matched by pod UID. Without waiting, most or all records in those cases were missed; with a 5 second wait, all were enriched. Single runs.

## What was built

- Per-key wake-ups through a fixed array of hash buckets, so memory does not grow with waiters. A shared bucket costs a recheck, never a missed wake-up.
- A negative cache of keys whose wait timed out (`wait_on_miss_negative_ttl`, default 10s) and a cap on concurrent waiters (`wait_on_miss_max_waiters`, default 100).
- A circuit breaker across keys: after 3 consecutive timeouts, stop waiting for a cooldown starting at 10s and doubling to 5 minutes; then one probe wait; any wait that finds its entry closes it. Constants are fixed.
- `PeekPod`, so retries are not counted as lookup misses.
- The wait applies only to the key the record is matched on: a pod that exists but has no IP yet is found immediately by pod UID or by name and namespace, and only an IP-based match waits for the update that adds the IP.
- No wait where the key can never appear: a namespace when the namespace informer is a no-op (no namespace labels or annotations extracted); a pod that is cached but ignored by `exclude`; an IP that belongs to a node.
- Metrics for wait duration and passthroughs, and README documentation.

All **tested**.

## Problems found

1. **The wait is synchronous by design.** It blocks the goroutine delivering the batch. The Collector does not separate "accepted" from "durable", so returning early would let a sender or receiver treat the batch as delivered and advance bookmarks or drop queued data. An asynchronous design (accept, return, re-queue) was rejected because it widens the existing window in which a crash or restart loses data.

2. **Backlog callers stall.** **Measured** in an earlier version of the backlog unit test, before the breaker existed (the committed test now always enables the breaker): five interleaved deleted pods, a 100ms wait, a 300ms TTL; all 15 batches in a 1.5 second run waited the full timeout. The negative cache is per key, and one pass over many distinct keys outlasts every entry. With the breaker: 5 waits, about half a second of waiting.

3. **Possible feedback loop (inference, not measured).** If `filelog` lag exceeds `pod_delete_grace_period`, records for gone pods miss; each distinct gone pod costs a timeout; throughput falls; lag grows; more records miss. It may not recover without a drop in load. Without waiting, the backlog drains at full speed and only loses enrichment. No recovery test was written.

4. **Grace-period retention is lost on restart.** The cache is rebuilt from live pods only, and a restart is when a backlog is likely to hold records for deleted pods. Nothing the processor has can match them, and raising the grace period does not help.

5. **Waits that could never succeed** (found in review, now **tested**). The namespace informer is a no-op unless namespace labels or annotations are extracted; tests had hidden this by pre-populating the namespace. Pods matching `exclude` are cached but never returned. A lookup with no time left in the batch deadline was counted as a timeout and tripped the breaker.

6. **hostNetwork pods.** Such a pod has the node's IP as its pod IP, and the cache deliberately does not index it under the connection IP or the default IP-derived keys (**tested**). Before the node-IP check, each distinct node IP was a permanent miss that waited once per TTL and counted toward the breaker, which could switch waiting off for every other lookup on the instance.
   Already present before this work (**tested**): an explicit `pod_association` on `k8s.pod.ip` or `host.name` indexes hostNetwork pods by the node IP, so those on one node collide on that key. The pod with the latest start time holds it; with equal start times, the last added.
   Association rules do not fall through on a miss (the first rule whose sources resolve is the only lookup), and falling through would defeat a connection-only rule, which exists so sender-supplied attributes cannot override it.

7. **Pod IP reuse can misattribute records** (existing, **tested**). A deleted pod's entries stay for the grace period, so until a new pod's reused IP is cached, a lookup returns the old pod; afterwards, delayed records from the old pod go to the new one. Waiting adds a third race (**inference, not tested**): a late record whose pod has left the cache waits, a new pod gets the IP within the timeout, and the record goes to it instead of passing through unenriched.

8. **Effects on senders.** A sender whose timeout is shorter than the wait gives up and retries. The processor stops waiting but still forwards the unenriched batch, so the records arrive twice, the first copy unenriched (**tested**). Held requests also hold sender consumers, can fill bounded sender queues, delay pull scrapes and count toward `memory_limiter`; a `batch` processor upstream has already accepted the data (inference).

9. **Wake-up cost** (**measured**, benchmark with fake informers and parked waiters, not kept on the branch). Broadcasting every cache change to all waiters: 100 waiters at about 1000 events a second used about 0.56 CPU cores, against about 0.09 with none. Per-key buckets: about 0.12. A reviewer considered the waiter cap mostly redundant with receiver concurrency and `memory_limiter` (untested).

## Mitigations and what each cost

- **Breaker:** fixes the backlog stall, but while open also withholds the wait from records that are only lagging, bringing the original race back for them.
- **Per-instance state:** cap, negative cache and breaker belong to one processor instance, and one ID used in several pipelines is one instance. Unmatchable records in one pipeline can cost the others their wait. Workaround: separate instances per pipeline.
- **Node-IP set:** built from cached pods' host IPs. Incomplete the first time a node IP is seen (that lookup waits once, **tested**), only knows the local node with `filter.node`, and carries a small stale-IP risk where node and pod IPs share an address pool (inference).
- **Size:** roughly six hundred lines of non-test code plus a large amount of test code across the processor and its client, out of proportion to a small opt-in wait.

## Blockers

- Records for deleted pods cannot be matched by anything the processor has, and after a restart there are many.
- Synchronous waiting makes every unmatchable key cost a delay. Each class (unwatched namespaces, ignored pods, deleted pods, hostNetwork IPs, off-node senders) needed its own handling, with the breaker as catch-all.
- Asynchronous waiting is unsafe without a collector-wide split of received-confirmation from durable-confirmation, which does not exist.
- The feature cannot be complete: it narrows a race window, it cannot guarantee enrichment.

## End state

The draft PR is closed without a request to merge. The branch stays on the fork as a reference implementation. Incomplete enrichment is not fixable inside the processor; the robust alternatives sit outside it.

## Ideas not tried

- **Skip the wait for old records:** if a record's timestamp is older than the timeout, the cache has already had the full budget. Avoids the restart-backlog stall without a breaker; needs reliable record timestamps. Untested.
- **Enrich at the emitter** with the downward API and an SDK resource, or a proxy or wrapper. Has trust and spoofing problems. A service mesh helps with trust but provides no workload metadata, and there is no general way to carry pod metadata with kubelet logs.
- **A node informer** for node IPs (needs node permissions).
- **Query-time enrichment:** a metadata store fed by a stream of Kubernetes creations and deletions, keeping time-bounded history, joined at query time. Handles IP and name reuse properly; processor-time enrichment can only be best-effort and lossy.
- **Read pods from the node's kubelet** instead of the apiserver (an existing upstream request).
