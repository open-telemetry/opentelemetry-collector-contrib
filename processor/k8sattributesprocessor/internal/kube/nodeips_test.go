// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"testing"

	"github.com/stretchr/testify/assert"
	api_v1 "k8s.io/api/core/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func podWithHost(name, uid, podIP, hostIP string, hostNetwork bool) *api_v1.Pod {
	p := &api_v1.Pod{ObjectMeta: meta_v1.ObjectMeta{Name: name, Namespace: "ns", UID: types.UID(uid)}}
	p.Spec.HostNetwork = hostNetwork
	p.Status.PodIP = podIP
	p.Status.HostIP = hostIP
	return p
}

// The client knows the IPs of nodes that have a cached pod. An IP that identifies a node
// identifies no single pod, so it can never be matched.
func TestIsNodeIP(t *testing.T) {
	const node = "192.168.1.10"

	t.Run("a node is known while it has a cached pod, counted per pod", func(t *testing.T) {
		c, _ := newTestClient(t)
		assert.False(t, c.IsNodeIP(node))

		a := podWithHost("a", "uid-a", "10.0.0.1", node, false)
		b := podWithHost("b", "uid-b", "10.0.0.2", node, false)
		c.handlePodAdd(a)
		assert.True(t, c.IsNodeIP(node))
		c.handlePodAdd(b)
		c.handlePodDelete(a)
		assert.True(t, c.IsNodeIP(node), "another pod is still on the node")
		c.handlePodDelete(b)
		assert.False(t, c.IsNodeIP(node), "no pod of the node is left")
	})

	t.Run("a hostNetwork pod's own IP is a node IP", func(t *testing.T) {
		c, _ := newTestClient(t)
		c.handlePodAdd(podWithHost("hn", "uid-hn", node, node, true))
		assert.True(t, c.IsNodeIP(node))
	})

	t.Run("updates do not count a pod twice", func(t *testing.T) {
		c, _ := newTestClient(t)
		p := podWithHost("a", "uid-a", "10.0.0.1", node, false)
		c.handlePodAdd(p)
		c.handlePodUpdate(p, p)
		c.handlePodUpdate(p, p)
		c.handlePodDelete(p)
		assert.False(t, c.IsNodeIP(node))
	})

	t.Run("a pod that moves to a different host IP is re-counted", func(t *testing.T) {
		c, _ := newTestClient(t)
		p := podWithHost("a", "uid-a", "10.0.0.1", "", false) // not scheduled yet
		c.handlePodAdd(p)
		assert.False(t, c.IsNodeIP(node))
		scheduled := p.DeepCopy()
		scheduled.Status.HostIP = node
		c.handlePodUpdate(p, scheduled)
		assert.True(t, c.IsNodeIP(node))
	})

	t.Run("every host IP of a dual-stack node is known", func(t *testing.T) {
		c, _ := newTestClient(t)
		p := podWithHost("a", "uid-a", "10.0.0.1", node, false)
		p.Status.HostIPs = []api_v1.HostIP{{IP: node}, {IP: "fd00::10"}}
		c.handlePodAdd(p)
		assert.True(t, c.IsNodeIP("fd00::10"))
	})

	t.Run("an ordinary pod IP is not a node IP", func(t *testing.T) {
		c, _ := newTestClient(t)
		c.handlePodAdd(podWithHost("a", "uid-a", "10.0.0.1", node, false))
		assert.False(t, c.IsNodeIP("10.0.0.1"))
		assert.False(t, c.IsNodeIP(""))
	})
}

// The informer transform drops pod fields that are not needed; the host IPs are needed.
func TestTransformKeepsHostIPs(t *testing.T) {
	p := podWithHost("a", "uid-a", "10.0.0.1", "192.168.1.10", false)
	p.Status.HostIPs = []api_v1.HostIP{{IP: "192.168.1.10"}, {IP: "fd00::10"}}
	got := removeUnnecessaryPodData(p, ExtractionRules{})
	assert.Equal(t, "192.168.1.10", got.Status.HostIP)
	assert.Equal(t, p.Status.HostIPs, got.Status.HostIPs)
}
