// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	api_v1 "k8s.io/api/core/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
)

func newClientWithAssociations(t *testing.T, assoc []Association) *WatchClient {
	t.Helper()
	factory := InformersFactoryList{
		newInformer:           NewFakeInformer,
		newNamespaceInformer:  NewFakeNamespaceInformer,
		newReplicaSetInformer: NewFakeReplicaSetInformer,
	}
	excl := Excludes{Pods: []ExcludePods{{Name: regexp.MustCompile(`jaeger-agent`)}}}
	c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{}, ExtractionRules{}, Filters{}, assoc, excl, newFakeAPIClientset, factory, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{})
	require.NoError(t, err)
	return c.(*WatchClient)
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// otherBucketPodID returns an identifier that hashes to a different bucket than id.
func otherBucketPodID(c *WatchClient, id PodIdentifier) PodIdentifier {
	for i := 0; ; i++ {
		other := newPodIdentifier("connection", "", fmt.Sprintf("192.0.2.%d.%d", i/250, i%250))
		if c.changes.podBucket(other) != c.changes.podBucket(id) {
			return other
		}
	}
}

func TestPodChangeNotifiesOnlyTheKeysItStores(t *testing.T) {
	c, _ := newTestClient(t)
	byIP := newPodIdentifier("connection", "", "1.2.3.4")
	byUID := newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-1")
	unrelated := otherBucketPodID(c, byIP)
	unrelatedUID := otherBucketPodID(c, byUID)

	ipCh, uidCh := c.PodChanged(byIP), c.PodChanged(byUID)
	unrelatedCh, unrelatedUIDCh := c.PodChanged(unrelated), c.PodChanged(unrelatedUID)

	pod := &api_v1.Pod{}
	pod.Name = "p"
	pod.UID = types.UID("uid-1")
	pod.Status.PodIP = "1.2.3.4"
	c.handlePodAdd(pod)

	assert.True(t, closed(ipCh), "key stored by the event is signaled")
	assert.True(t, closed(uidCh), "key stored by the event is signaled")
	assert.False(t, closed(unrelatedCh), "key in another bucket is not woken")
	assert.False(t, closed(unrelatedUIDCh), "key in another bucket is not woken")
}

func TestPodChangeSignalIsFreshAfterEachNotification(t *testing.T) {
	c, _ := newTestClient(t)
	id := newPodIdentifier("connection", "", "1.2.3.4")
	first := c.PodChanged(id)
	assert.Equal(t, first, c.PodChanged(id), "waiters on one key share a channel until it is signaled")

	pod := &api_v1.Pod{}
	pod.UID = types.UID("uid-1")
	pod.Status.PodIP = "1.2.3.4"
	c.handlePodAdd(pod)
	assert.True(t, closed(first))
	assert.False(t, closed(c.PodChanged(id)), "a new wait after the event gets an open channel")
}

// An update that stores nothing (an older pod for a key already held by a newer one) changes nothing, so signals nothing.
func TestPodChangeThatStoresNothingDoesNotSignal(t *testing.T) {
	c, _ := newTestClient(t)
	byIP := newPodIdentifier("connection", "", "1.2.3.4")
	newer := &api_v1.Pod{}
	newer.UID = types.UID("uid-new")
	newer.Status.PodIP = "1.2.3.4"
	newerStart := meta_v1.NewTime(time.Now())
	newer.Status.StartTime = &newerStart
	c.handlePodAdd(newer)

	ch := c.PodChanged(byIP)
	older := &api_v1.Pod{}
	older.UID = types.UID("uid-old")
	older.Status.PodIP = "1.2.3.4"
	olderStart := meta_v1.NewTime(newerStart.Add(-time.Hour))
	older.Status.StartTime = &olderStart
	c.handlePodAdd(older)

	got, ok := c.PeekPod(byIP)
	assert.True(t, ok)
	assert.Equal(t, types.UID("uid-new"), types.UID(got.PodUID), "the newer pod keeps the key")
	assert.False(t, closed(ch), "nothing changed for this key")
}

func TestNamespaceChangeNotifiesOnlyThatNamespace(t *testing.T) {
	c, _ := newTestClient(t)
	other := "other"
	for i := 0; c.changes.namespaceBucket(other) == c.changes.namespaceBucket("ns1"); i++ {
		other = fmt.Sprintf("other-%d", i)
	}
	ch, otherCh := c.NamespaceChanged("ns1"), c.NamespaceChanged(other)
	ns := &meta_v1.PartialObjectMetadata{}
	ns.Name = "ns1"
	c.handleNamespaceAdd(ns)
	assert.True(t, closed(ch))
	assert.False(t, closed(otherCh))

	ch = c.NamespaceChanged("ns1")
	c.handleNamespaceUpdate(ns, ns)
	assert.True(t, closed(ch), "updates signal too")
}

// Current behavior, recorded so a change is deliberate. The cache keeps a deleted
// pod's entries for the delete grace period, so while a new pod that has been given
// the same IP has not yet had its IP cached, a lookup by that IP returns the old pod.
func TestIPReuseReturnsDeletedPodUntilNewPodIPIsCached(t *testing.T) {
	c, _ := newTestClient(t)
	byIP := newPodIdentifier("connection", "", "1.2.3.4")
	t0 := meta_v1.NewTime(time.Now().Add(-time.Hour))
	t1 := meta_v1.NewTime(time.Now())

	old := &api_v1.Pod{}
	old.Name = "old"
	old.UID = types.UID("uid-old")
	old.Status.PodIP = "1.2.3.4"
	old.Status.StartTime = &t0
	c.handlePodAdd(old)
	c.handlePodDelete(old) // kept for the delete grace period

	got, ok := c.PeekPod(byIP)
	require.True(t, ok)
	assert.Equal(t, "old", got.Name, "the deleted pod is still found by its IP during the grace period")

	// a new pod is created and given the same IP, but its IP has not reached the cache yet
	fresh := &api_v1.Pod{}
	fresh.Name = "new"
	fresh.UID = types.UID("uid-new")
	fresh.Status.StartTime = &t1
	c.handlePodAdd(fresh)
	got, ok = c.PeekPod(byIP)
	require.True(t, ok)
	assert.Equal(t, "old", got.Name, "a record from the new pod is attributed to the old pod")

	// once the new pod's IP is cached it takes the key over
	withIP := fresh.DeepCopy()
	withIP.Status.PodIP = "1.2.3.4"
	c.handlePodUpdate(fresh, withIP)
	got, ok = c.PeekPod(byIP)
	require.True(t, ok)
	assert.Equal(t, "new", got.Name, "and from now on a delayed record from the old pod is attributed to the new pod")
}

func TestIsIgnoredPod(t *testing.T) {
	c, _ := newTestClient(t)
	byUID := func(uid string) PodIdentifier { return newPodIdentifier("resource_attribute", "k8s.pod.uid", uid) }
	ignored := &api_v1.Pod{}
	ignored.Name = "jaeger-agent-x" // matches the test client's exclude
	ignored.UID = types.UID("uid-ignored")
	normal := &api_v1.Pod{}
	normal.Name = "app"
	normal.UID = types.UID("uid-normal")
	c.handlePodAdd(ignored)
	c.handlePodAdd(normal)

	_, found := c.PeekPod(byUID("uid-ignored"))
	assert.False(t, found, "an ignored pod is never returned")
	assert.True(t, c.IsIgnoredPod(byUID("uid-ignored")), "but it is known to be cached and ignored")
	assert.False(t, c.IsIgnoredPod(byUID("uid-normal")))
	assert.False(t, c.IsIgnoredPod(byUID("uid-unknown")), "an unknown pod is not ignored, it is not cached")
}

// The namespace cache is only populated when namespace labels or annotations are extracted.
func TestWatchesNamespaces(t *testing.T) {
	c := newClientWithAssociations(t, nil)
	assert.False(t, c.WatchesNamespaces(), "default rules extract nothing from namespaces")
	c.Rules.Labels = []FieldExtractionRule{{Name: "env", Key: "env", From: MetadataFromNamespace}}
	assert.True(t, c.WatchesNamespaces())
}
