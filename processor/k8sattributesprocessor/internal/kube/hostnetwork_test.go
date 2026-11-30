// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	api_v1 "k8s.io/api/core/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func podOnNode(name, uid, ip string, hostNetwork bool) *api_v1.Pod {
	p := &api_v1.Pod{ObjectMeta: meta_v1.ObjectMeta{Name: name, Namespace: "kube-system", UID: types.UID(uid)}}
	p.Spec.HostNetwork = hostNetwork
	p.Status.PodIP = ip
	return p
}

// Which lookup keys a pod on the host network is indexed under, for each way of matching. It
// shares its node's IP, so the connection IP is not a usable key for it.
func TestHostNetworkPodIndexing(t *testing.T) {
	const nodeIP = "192.168.1.10"
	resAttr := func(name string) AssociationSource { return AssociationSource{From: ResourceSource, Name: name} }
	byRes := func(name, value string) PodIdentifier {
		return PodIdentifier{PodIdentifierAttributeFromResourceAttribute(name, value)}
	}
	byConn := PodIdentifier{PodIdentifierAttributeFromConnection(nodeIP)}

	for _, tc := range []struct {
		name    string
		assoc   []Association
		key     PodIdentifier
		indexed bool
	}{
		{"configured: connection IP", []Association{{Sources: []AssociationSource{{From: ConnectionSource}}}}, byConn, false},
		{"configured: k8s.pod.ip attribute", []Association{{Sources: []AssociationSource{resAttr("k8s.pod.ip")}}}, byRes("k8s.pod.ip", nodeIP), true},
		{"configured: host.name attribute", []Association{{Sources: []AssociationSource{resAttr("host.name")}}}, byRes("host.name", nodeIP), true},
		{"configured: pod UID", []Association{{Sources: []AssociationSource{resAttr("k8s.pod.uid")}}}, byRes("k8s.pod.uid", "u-hn"), true},
		{"no association configured: pod UID", nil, byRes("k8s.pod.uid", "u-hn"), true},
		{"no association configured: connection IP", nil, byConn, false},
		{"no association configured: k8s.pod.ip attribute", nil, byRes("k8s.pod.ip", nodeIP), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClientWithAssociations(t, tc.assoc)
			c.handlePodAdd(podOnNode("kube-proxy-x", "u-hn", nodeIP, true))
			_, found := c.PeekPod(tc.key)
			assert.Equal(t, tc.indexed, found)
		})
	}

	t.Run("control: a normal pod is indexed by connection IP", func(t *testing.T) {
		c := newClientWithAssociations(t, []Association{{Sources: []AssociationSource{{From: ConnectionSource}}}})
		c.handlePodAdd(podOnNode("app-x", "u-app", "10.0.0.7", false))
		_, found := c.PeekPod(PodIdentifier{PodIdentifierAttributeFromConnection("10.0.0.7")})
		assert.True(t, found)
	})

	// Two pods on the host network of one node share the key. The most recent add holds it, so a
	// record matched by the node IP is attributed to whichever pod was added last.
	t.Run("two hostNetwork pods on a node collide on the node IP", func(t *testing.T) {
		c := newClientWithAssociations(t, []Association{{Sources: []AssociationSource{resAttr("k8s.pod.ip")}}})
		start := meta_v1.NewTime(time.Now())
		a, b := podOnNode("kube-proxy-x", "u-a", nodeIP, true), podOnNode("node-exporter-x", "u-b", nodeIP, true)
		a.Status.StartTime, b.Status.StartTime = &start, &start
		c.handlePodAdd(a)
		c.handlePodAdd(b)
		got, found := c.PeekPod(byRes("k8s.pod.ip", nodeIP))
		require.True(t, found)
		assert.Equal(t, "node-exporter-x", got.Name, "the last pod added holds the shared key")
	})
}
