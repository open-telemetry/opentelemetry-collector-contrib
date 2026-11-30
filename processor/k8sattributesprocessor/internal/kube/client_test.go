// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	api_v1 "k8s.io/api/core/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	clientmeta "k8s.io/client-go/metadata"
	clientmetafake "k8s.io/client-go/metadata/fake"
	"k8s.io/client-go/tools/cache"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	sharedkubelet "github.com/open-telemetry/opentelemetry-collector-contrib/internal/kubelet"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadatatest"
)

func newFakeAPIClientset(_ k8sconfig.APIConfig) (k8sconfig.ClientBundle, error) {
	kc := fake.NewClientset()
	mc := clientmetafake.NewSimpleMetadataClient(runtime.NewScheme())
	return k8sconfig.ClientBundle{K8s: kc, Meta: mc}, nil
}

func newPodIdentifier(from, name, value string) PodIdentifier {
	if from == "connection" {
		name = ""
	}

	return PodIdentifier{
		{
			Source: AssociationSource{
				From: from,
				Name: name,
			},
			Value: value,
		},
	}
}

func podWithContainerID(uid, containerID string, restartCount int32) *api_v1.Pod {
	startTime := meta_v1.NewTime(time.Unix(1, 0))
	return &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name: "pod-a",
			UID:  types.UID(uid),
		},
		Status: api_v1.PodStatus{
			StartTime: &startTime,
			ContainerStatuses: []api_v1.ContainerStatus{{
				Name:         "container",
				ContainerID:  "containerd://" + containerID,
				RestartCount: restartCount,
			}},
		},
	}
}

func podAddAndUpdateTest(t *testing.T, c *WatchClient, handler func(obj any)) {
	assert.Empty(t, c.Pods)

	// pod without IP
	pod := &api_v1.Pod{}
	handler(pod)
	assert.Empty(t, c.Pods)

	pod = &api_v1.Pod{}
	pod.Name = "podA"
	pod.Status.PodIP = "1.1.1.1"
	handler(pod)
	assert.Len(t, c.Pods, 2)
	got := c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")]
	assert.Equal(t, "1.1.1.1", got.Address)
	assert.Equal(t, "podA", got.Name)
	assert.Empty(t, got.PodUID)

	pod = &api_v1.Pod{}
	pod.Name = "podB"
	pod.Status.PodIP = "1.1.1.1"
	handler(pod)
	assert.Len(t, c.Pods, 2)
	got = c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")]
	assert.Equal(t, "1.1.1.1", got.Address)
	assert.Equal(t, "podB", got.Name)
	assert.Empty(t, got.PodUID)

	pod = &api_v1.Pod{}
	pod.Name = "podC"
	pod.Status.PodIP = "2.2.2.2"
	pod.UID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	handler(pod)
	assert.Len(t, c.Pods, 5)
	got = c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "2.2.2.2")]
	assert.Equal(t, "2.2.2.2", got.Address)
	assert.Equal(t, "podC", got.Name)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", got.PodUID)
	got = c.Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")]
	assert.Equal(t, "2.2.2.2", got.Address)
	assert.Equal(t, "podC", got.Name)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", got.PodUID)
}

func namespaceAddAndUpdateTest(t *testing.T, c *WatchClient, handler func(obj any)) {
	assert.Empty(t, c.Namespaces)

	namespace := &meta_v1.PartialObjectMetadata{}
	handler(namespace)
	assert.Empty(t, c.Namespaces)

	namespace = &meta_v1.PartialObjectMetadata{}
	namespace.Name = "namespaceA"
	handler(namespace)
	assert.Len(t, c.Namespaces, 1)
	got := c.Namespaces["namespaceA"]
	assert.Equal(t, "namespaceA", got.Name)
	assert.Empty(t, got.NamespaceUID)

	namespace = &meta_v1.PartialObjectMetadata{}
	namespace.Name = "namespaceB"
	namespace.UID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	handler(namespace)
	assert.Len(t, c.Namespaces, 2)
	got = c.Namespaces["namespaceB"]
	assert.Equal(t, "namespaceB", got.Name)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", got.NamespaceUID)
}

func nodeAddAndUpdateTest(t *testing.T, c *WatchClient, handler func(obj any)) {
	assert.Empty(t, c.Nodes)

	node := &meta_v1.PartialObjectMetadata{}
	handler(node)
	assert.Empty(t, c.Nodes)

	node = &meta_v1.PartialObjectMetadata{}
	node.Name = "nodeA"
	handler(node)
	assert.Len(t, c.Nodes, 1)
	got, ok := c.GetNode("nodeA")
	assert.True(t, ok)
	assert.Equal(t, "nodeA", got.Name)
	assert.Empty(t, got.NodeUID)

	node = &meta_v1.PartialObjectMetadata{}
	node.Name = "nodeB"
	node.UID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	handler(node)
	assert.Len(t, c.Nodes, 2)
	got, ok = c.GetNode("nodeB")
	assert.True(t, ok)
	assert.Equal(t, "nodeB", got.Name)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", got.NodeUID)
}

func TestDefaultClientset(t *testing.T) {
	c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{}, ExtractionRules{}, Filters{}, []Association{}, Excludes{}, nil, InformersFactoryList{}, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{})
	require.EqualError(t, err, "invalid authType for kubernetes: ")
	assert.Nil(t, c)

	c, err = New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{}, ExtractionRules{}, Filters{}, []Association{}, Excludes{}, newFakeAPIClientset, InformersFactoryList{}, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{})
	assert.NoError(t, err)
	assert.NotNil(t, c)
}

func TestBadFilters(t *testing.T) {
	factory := InformersFactoryList{
		newInformer:           NewFakeInformer,
		newNamespaceInformer:  NewFakeNamespaceInformer,
		newReplicaSetInformer: NewFakeReplicaSetInformer,
	}
	c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{}, ExtractionRules{}, Filters{Fields: []FieldFilter{{Op: selection.Exists}}}, []Association{}, Excludes{}, newFakeAPIClientset, factory, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{})
	assert.Error(t, err)
	assert.Nil(t, c)
}

func TestClientStartStop(t *testing.T) {
	c, _ := newTestClient(t)
	ctr := c.informer.GetController()
	require.IsType(t, &FakeController{}, ctr)
	fctr := ctr.(*FakeController)
	require.NotNil(t, fctr)

	done := make(chan struct{})
	assert.False(t, fctr.HasStopped())
	go func() {
		assert.NoError(t, c.Start())
		close(done)
	}()
	c.Stop()
	<-done
	time.Sleep(time.Second)
	assert.True(t, fctr.HasStopped())
}

func TestConstructorErrors(t *testing.T) {
	er := ExtractionRules{}
	ff := Filters{}
	t.Run("client-provider-call", func(t *testing.T) {
		var gotAPIConfig k8sconfig.APIConfig
		apiCfg := k8sconfig.APIConfig{
			AuthType: "test-auth-type",
		}
		clientProvider := func(c k8sconfig.APIConfig) (k8sconfig.ClientBundle, error) {
			gotAPIConfig = c
			return k8sconfig.ClientBundle{}, errors.New("error creating k8s client")
		}
		factory := InformersFactoryList{
			newInformer:          NewFakeInformer,
			newNamespaceInformer: NewFakeNamespaceInformer,
		}
		c, err := New(componenttest.NewNopTelemetrySettings(), apiCfg, er, ff, []Association{}, Excludes{}, clientProvider, factory, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{})
		assert.Nil(t, c)
		require.EqualError(t, err, "error creating k8s client")
		assert.Equal(t, apiCfg, gotAPIConfig)
	})
	t.Run("kubelet-without-node-or-endpoint", func(t *testing.T) {
		c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{}, er, ff, []Association{}, Excludes{}, newFakeAPIClientset, InformersFactoryList{}, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{Enabled: true})
		assert.Nil(t, c)
		require.EqualError(t, err, "kubelet requires filter.node or kubelet.endpoint")
	})
	t.Run("kubelet-lister-error", func(t *testing.T) {
		c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, er, Filters{Node: "node-a"}, []Association{}, Excludes{}, newFakeAPIClientset, InformersFactoryList{}, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{Enabled: true, Endpoint: "http://node-a:10250"})
		assert.Nil(t, c)
		require.ErrorContains(t, err, "kubelet.endpoint must use https unless allow_insecure_http is enabled")
	})
}

func TestKubeletPodOnlySkipsKubernetesAPIClient(t *testing.T) {
	clientProvider := func(k8sconfig.APIConfig) (k8sconfig.ClientBundle, error) {
		return k8sconfig.ClientBundle{}, errors.New("should not create kubernetes API client")
	}
	c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, ExtractionRules{}, Filters{Node: "node-a"}, []Association{}, Excludes{}, clientProvider, InformersFactoryList{}, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{
		Enabled:           true,
		Endpoint:          "http://node-a:10250",
		AllowInsecureHTTP: true,
	})
	require.NoError(t, err)
	assert.NotNil(t, c)
}

func TestKubeletWithHPALabelsAnnotationsCreatesKubernetesAPIClient(t *testing.T) {
	clientCreated := false
	clientProvider := func(k8sconfig.APIConfig) (k8sconfig.ClientBundle, error) {
		clientCreated = true
		return newFakeAPIClientset(k8sconfig.APIConfig{})
	}
	rules := ExtractionRules{
		Labels: []FieldExtractionRule{
			{Name: "hpa_label", Key: "label1", From: MetadataFromHPA},
		},
		Annotations: []FieldExtractionRule{
			{Name: "hpa_annotation", Key: "annotation1", From: MetadataFromHPA},
		},
	}
	c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, rules, Filters{Node: "node-a"}, []Association{}, Excludes{}, clientProvider, InformersFactoryList{}, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{
		Enabled:           true,
		Endpoint:          "http://node-a:10250",
		AllowInsecureHTTP: true,
	})
	require.NoError(t, err)
	require.True(t, clientCreated)
	wc := c.(*WatchClient)
	assert.NotNil(t, wc.mc)
	assert.NotNil(t, wc.hpaInformer)
}

func TestPodAdd(t *testing.T) {
	c, _ := newTestClient(t)
	podAddAndUpdateTest(t, c, c.handlePodAdd)
}

func TestNamespaceAdd(t *testing.T) {
	c, _ := newTestClient(t)
	namespaceAddAndUpdateTest(t, c, c.handleNamespaceAdd)
}

func TestNodeAdd(t *testing.T) {
	c, _ := newTestClient(t)
	nodeAddAndUpdateTest(t, c, c.handleNodeAdd)
}

func TestReplicaSetHandler(t *testing.T) {
	c, _ := newTestClient(t)
	assert.Empty(t, c.ReplicaSets)

	replicaset := &meta_v1.PartialObjectMetadata{}
	c.handleReplicaSetAdd(replicaset)
	assert.Empty(t, c.ReplicaSets)

	// test add replicaset
	replicaset = &meta_v1.PartialObjectMetadata{}
	replicaset.Name = "deployment-aaa"
	replicaset.Namespace = "namespaceA"
	replicaset.UID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	replicaset.ResourceVersion = "333333"
	isController := true
	isNotController := false
	replicaset.OwnerReferences = []meta_v1.OwnerReference{
		{
			Kind:       "Deployment",
			Name:       "deployment",
			UID:        "ffffffff-gggg-hhhh-iiii-jjjjjjjjjjj",
			Controller: &isController,
		},
		{
			Kind:       "Deployment",
			Name:       "deploymentNotController",
			UID:        "kkkkkkkk-gggg-hhhh-iiii-jjjjjjjjjjj",
			Controller: &isNotController,
		},
	}
	c.handleReplicaSetAdd(replicaset)
	assert.Len(t, c.ReplicaSets, 1)
	got := c.ReplicaSets[string(replicaset.UID)]
	assert.Equal(t, "deployment-aaa", got.Name)
	assert.Equal(t, "namespaceA", got.Namespace)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", got.UID)
	assert.Equal(t, Deployment{
		Name: "deployment",
		UID:  "ffffffff-gggg-hhhh-iiii-jjjjjjjjjjj",
	}, got.Deployment)

	// test update replicaset
	updatedReplicaset := replicaset
	updatedReplicaset.ResourceVersion = "444444"
	c.handleReplicaSetUpdate(replicaset, updatedReplicaset)
	assert.Len(t, c.ReplicaSets, 1)
	got = c.ReplicaSets[string(replicaset.UID)]
	assert.Equal(t, "deployment-aaa", got.Name)
	assert.Equal(t, "namespaceA", got.Namespace)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", got.UID)
	assert.Equal(t, Deployment{
		Name: "deployment",
		UID:  "ffffffff-gggg-hhhh-iiii-jjjjjjjjjjj",
	}, got.Deployment)

	// test delete replicaset
	c.handleReplicaSetDelete(updatedReplicaset)
	assert.Empty(t, c.ReplicaSets)
	// test delete replicaset when DeletedFinalStateUnknown
	c.handleReplicaSetAdd(replicaset)
	require.Len(t, c.ReplicaSets, 1)
	c.handleReplicaSetDelete(cache.DeletedFinalStateUnknown{
		Obj: replicaset,
	})
	assert.Empty(t, c.ReplicaSets)
}

func TestPodHostNetwork(t *testing.T) {
	c, _ := newTestClient(t)
	assert.Empty(t, c.Pods)

	// pod will not be added if no rule matches
	pod := &api_v1.Pod{}
	pod.Name = "podA"
	pod.Status.PodIP = "1.1.1.1"
	pod.Spec.HostNetwork = true
	c.handlePodAdd(pod)
	assert.Empty(t, c.Pods)

	// pod will be added if rule matches
	pod.Name = "podB"
	pod.Status.PodIP = "2.2.2.2"
	pod.UID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	pod.Spec.HostNetwork = true
	c.handlePodAdd(pod)
	assert.Len(t, c.Pods, 1)
	got := c.Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")]
	assert.Equal(t, "2.2.2.2", got.Address)
	assert.Equal(t, "podB", got.Name)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", got.PodUID)
	assert.False(t, got.Ignore)
}

// TestPodCreate tests that a new pod, created after otel-collector starts, has its attributes set
// correctly
func TestPodCreate(t *testing.T) {
	c, _ := newTestClient(t)
	assert.Empty(t, c.Pods)

	// pod is created in Pending phase. At this point it has a UID but no start time or pod IP address
	pod := &api_v1.Pod{}
	pod.Name = "podD"
	pod.UID = "11111111-2222-3333-4444-555555555555"
	c.handlePodAdd(pod)
	assert.Len(t, c.Pods, 1)
	got := c.Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "11111111-2222-3333-4444-555555555555")]
	assert.Empty(t, got.Address)
	assert.Equal(t, "podD", got.Name)
	assert.Equal(t, "11111111-2222-3333-4444-555555555555", got.PodUID)

	// pod is scheduled onto to a node (no changes relevant to this test happen in that event)
	// pod is started, and given a startTime but not an IP address - it's still Pending at this point
	startTime := meta_v1.NewTime(time.Now())
	pod.Status.StartTime = &startTime
	c.handlePodUpdate(&api_v1.Pod{}, pod)
	assert.Len(t, c.Pods, 1)
	got = c.Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "11111111-2222-3333-4444-555555555555")]
	assert.Empty(t, got.Address)
	assert.Equal(t, "podD", got.Name)
	assert.Equal(t, "11111111-2222-3333-4444-555555555555", got.PodUID)

	// pod is Running and has an IP address
	pod.Status.PodIP = "3.3.3.3"
	c.handlePodUpdate(&api_v1.Pod{}, pod)
	assert.Len(t, c.Pods, 3)
	got = c.Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "11111111-2222-3333-4444-555555555555")]
	assert.Equal(t, "3.3.3.3", got.Address)
	assert.Equal(t, "podD", got.Name)
	assert.Equal(t, "11111111-2222-3333-4444-555555555555", got.PodUID)
	got = c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "3.3.3.3")]
	assert.Equal(t, "3.3.3.3", got.Address)
	assert.Equal(t, "podD", got.Name)
	assert.Equal(t, "11111111-2222-3333-4444-555555555555", got.PodUID)

	got = c.Pods[newPodIdentifier("resource_attribute", "k8s.pod.ip", "3.3.3.3")]
	assert.Equal(t, "3.3.3.3", got.Address)
	assert.Equal(t, "podD", got.Name)
	assert.Equal(t, "11111111-2222-3333-4444-555555555555", got.PodUID)
}

func TestPodAddOutOfSync(t *testing.T) {
	c, _ := newTestClient(t)
	c.Associations = append(c.Associations, Association{
		Sources: []AssociationSource{
			{
				From: ResourceSource,
				Name: "k8s.pod.name",
			},
		},
	})
	assert.Empty(t, c.Pods)

	pod := &api_v1.Pod{}
	pod.Name = "podA"
	pod.Status.PodIP = "1.1.1.1"
	startTime := meta_v1.NewTime(time.Now())
	pod.Status.StartTime = &startTime
	c.handlePodAdd(pod)
	assert.Len(t, c.Pods, 3)
	got := c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")]
	assert.Equal(t, "1.1.1.1", got.Address)
	assert.Equal(t, "podA", got.Name)
	got = c.Pods[newPodIdentifier(ResourceSource, "k8s.pod.name", "podA")]
	assert.Equal(t, "1.1.1.1", got.Address)
	assert.Equal(t, "podA", got.Name)

	pod2 := &api_v1.Pod{}
	pod2.Name = "podB"
	pod2.Status.PodIP = "1.1.1.1"
	startTime2 := meta_v1.NewTime(time.Now().Add(-time.Second * 10))
	pod2.Status.StartTime = &startTime2
	c.handlePodAdd(pod2)
	assert.Len(t, c.Pods, 4)
	got = c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")]
	assert.Equal(t, "1.1.1.1", got.Address)
	assert.Equal(t, "podA", got.Name)
	got = c.Pods[newPodIdentifier(ResourceSource, "k8s.pod.name", "podB")]
	assert.Equal(t, "1.1.1.1", got.Address)
	assert.Equal(t, "podB", got.Name)
}

func TestPodUpdate(t *testing.T) {
	c, _ := newTestClient(t)
	podAddAndUpdateTest(t, c, func(obj any) {
		// first argument (old pod) is not used right now
		c.handlePodUpdate(&api_v1.Pod{}, obj)
	})
}

func TestPodUpdateQueuesStaleContainerIDAssociation(t *testing.T) {
	c, _ := newTestClient(t)
	c.Rules = ExtractionRules{ContainerID: true}
	c.Associations = []Association{{
		Sources: []AssociationSource{{
			From: ResourceSource,
			Name: "container.id",
		}},
	}}

	oldID := newPodIdentifier(ResourceSource, "container.id", "old-container-id")
	newID := newPodIdentifier(ResourceSource, "container.id", "new-container-id")
	pod := podWithContainerID("pod-uid", "old-container-id", 0)

	c.handlePodAdd(pod)
	require.Contains(t, c.Pods, oldID)
	require.Contains(t, c.Pods, newPodIdentifier(ResourceSource, "k8s.pod.uid", "pod-uid"))

	updatedPod := podWithContainerID("pod-uid", "new-container-id", 1)
	c.handlePodUpdate(pod, updatedPod)

	require.Contains(t, c.Pods, oldID)
	require.Contains(t, c.Pods, newID)
	require.Len(t, c.deleteQueue, 1)
	assert.Equal(t, oldID, c.deleteQueue[0].id)
	assert.Equal(t, "pod-uid", c.deleteQueue[0].pod.PodUID)

	c.deleteLoopProcessing(time.Hour)
	assert.Contains(t, c.Pods, oldID)
	assert.Contains(t, c.Pods, newID)

	c.deleteLoopProcessing(0)
	assert.NotContains(t, c.Pods, oldID)
	assert.Contains(t, c.Pods, newID)
}

// podWithLabel builds a minimal pod with a single label, used for association tests.
func podWithLabel(uid, labelKey, labelValue string) *api_v1.Pod {
	startTime := meta_v1.NewTime(time.Unix(1, 0))
	return &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:   "pod-a",
			UID:    types.UID(uid),
			Labels: map[string]string{labelKey: labelValue},
		},
		Status: api_v1.PodStatus{
			StartTime: &startTime,
		},
	}
}

// podWithoutLabel builds the same pod but without the label.
func podWithoutLabel(uid string) *api_v1.Pod {
	startTime := meta_v1.NewTime(time.Unix(1, 0))
	return &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name: "pod-a",
			UID:  types.UID(uid),
		},
		Status: api_v1.PodStatus{
			StartTime: &startTime,
		},
	}
}

// TestPodUpdateQueuesStaleCustomLabelAssociation verifies that when a pod update removes
// a label used as a custom association source, the stale identifier is queued for deletion
// (fix for the memory leak described in issue #48588).
func TestPodUpdateQueuesStaleCustomLabelAssociation(t *testing.T) {
	c, _ := newTestClient(t)
	c.Rules = ExtractionRules{
		Labels: []FieldExtractionRule{{Name: "my-label", Key: "my-label", From: MetadataFromPod}},
	}
	c.Associations = []Association{{
		Sources: []AssociationSource{{
			From: ResourceSource,
			Name: "my-label",
		}},
	}}

	labelID := newPodIdentifier(ResourceSource, "my-label", "my-value")
	uidID := newPodIdentifier(ResourceSource, "k8s.pod.uid", "pod-uid")
	pod := podWithLabel("pod-uid", "my-label", "my-value")

	c.handlePodAdd(pod)
	require.Contains(t, c.Pods, labelID)
	require.Contains(t, c.Pods, uidID)

	// Update the pod without the label — the stale identifier should be queued for deletion.
	updatedPod := podWithoutLabel("pod-uid")
	c.handlePodUpdate(pod, updatedPod)

	require.Contains(t, c.Pods, labelID, "stale label identifier should still be in cache during grace period")
	// The deleteQueue should contain the stale label identifier.
	require.Len(t, c.deleteQueue, 1)
	assert.Equal(t, labelID, c.deleteQueue[0].id)
	assert.Equal(t, "pod-uid", c.deleteQueue[0].pod.PodUID)
}

// TestPodUpdateCancelsPendingDeleteOnReactivation verifies that when an identifier goes
// through active->stale->active transitions, the re-activated identifier is not incorrectly
// removed after the grace period expires (fix for issue #48588).
// The delete loop skips stale requests via pointer comparison: re-activation writes a new
// *Pod to c.Pods[id], so the queued delete request (which holds the old pointer) is a no-op.
func TestPodUpdateCancelsPendingDeleteOnReactivation(t *testing.T) {
	c, _ := newTestClient(t)
	c.Rules = ExtractionRules{
		Labels: []FieldExtractionRule{{Name: "my-label", Key: "my-label", From: MetadataFromPod}},
	}
	c.Associations = []Association{{
		Sources: []AssociationSource{{
			From: ResourceSource,
			Name: "my-label",
		}},
	}}

	labelID := newPodIdentifier(ResourceSource, "my-label", "my-value")
	pod := podWithLabel("pod-uid", "my-label", "my-value")

	// Step 1: add pod with the label.
	c.handlePodAdd(pod)
	require.Contains(t, c.Pods, labelID)
	require.Empty(t, c.deleteQueue)

	// Step 2: update removes the label — stale delete is queued with the old *Pod pointer.
	podWithoutLbl := podWithoutLabel("pod-uid")
	c.handlePodUpdate(pod, podWithoutLbl)
	require.Len(t, c.deleteQueue, 1)
	assert.Equal(t, labelID, c.deleteQueue[0].id)
	stalePod := c.deleteQueue[0].pod

	// Step 3: update restores the label — a new *Pod is written to c.Pods[labelID].
	c.handlePodUpdate(podWithoutLbl, pod)
	require.Contains(t, c.Pods, labelID)
	// The delete request remains in the queue but holds the old pointer.
	require.Len(t, c.deleteQueue, 1)
	assert.NotSame(t, stalePod, c.Pods[labelID], "re-activation must write a new *Pod so the queued delete is skipped")

	// Step 4: the delete loop sees the pointer mismatch and skips the delete.
	c.deleteLoopProcessing(0)
	assert.Contains(t, c.Pods, labelID, "re-activated identifier must not be deleted")
}

// TestReactivationRaceStress drives handlePodUpdate and deleteLoopProcessing concurrently
// to verify that an active->stale->active identifier is never incorrectly deleted.
// This reproduces the race described in issue #48588.
func TestReactivationRaceStress(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping concurrency stress test in -short mode")
	}

	c, _ := newTestClient(t)
	c.Rules = ExtractionRules{
		Labels: []FieldExtractionRule{{Name: "my-label", Key: "my-label", From: MetadataFromPod}},
	}
	c.Associations = []Association{{
		Sources: []AssociationSource{{
			From: ResourceSource,
			Name: "my-label",
		}},
	}}

	labelID := newPodIdentifier(ResourceSource, "my-label", "my-value")
	withLabel := podWithLabel("pod-uid", "my-label", "my-value")
	noLabel := podWithoutLabel("pod-uid")

	c.handlePodAdd(withLabel)
	require.Contains(t, c.Pods, labelID)

	const iterations = 20000
	var wrongDelete atomic.Bool
	stop := make(chan struct{})

	var deleter sync.WaitGroup
	deleter.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				c.deleteLoopProcessing(0)
			}
		}
	})

	var caughtAt int
	for i := 0; i < iterations && !wrongDelete.Load(); i++ {
		c.handlePodUpdate(withLabel, noLabel)
		c.handlePodUpdate(noLabel, withLabel)

		for range 128 {
			if _, ok := c.GetPod(labelID); !ok {
				wrongDelete.Store(true)
				caughtAt = i
				break
			}
		}
	}

	close(stop)
	deleter.Wait()

	assert.False(t, wrongDelete.Load(),
		"active->stale->active identifier was deleted by the concurrent delete loop "+
			"(caught on iteration %d of %d)", caughtAt, iterations)
}

func TestNamespaceUpdate(t *testing.T) {
	c, _ := newTestClient(t)
	namespaceAddAndUpdateTest(t, c, func(obj any) {
		// first argument (old namespace) is not used right now
		c.handleNamespaceUpdate(&meta_v1.PartialObjectMetadata{}, obj)
	})
}

func TestNodeUpdate(t *testing.T) {
	c, _ := newTestClient(t)
	nodeAddAndUpdateTest(t, c, func(obj any) {
		// first argument (old node) is not used right now
		c.handleNodeUpdate(&meta_v1.PartialObjectMetadata{}, obj)
	})
}

func TestPodDelete(t *testing.T) {
	c, _ := newTestClient(t)
	podAddAndUpdateTest(t, c, c.handlePodAdd)
	assert.Len(t, c.Pods, 5)
	assert.Equal(t, "1.1.1.1", c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")].Address)

	// delete empty IP pod
	c.handlePodDelete(&api_v1.Pod{})

	// delete nonexistent IP
	c.deleteQueue = c.deleteQueue[:0]
	pod := &api_v1.Pod{}
	pod.Status.PodIP = "9.9.9.9"
	c.handlePodDelete(pod)
	assert.Len(t, c.Pods, 5)
	got := c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")]
	assert.Equal(t, "1.1.1.1", got.Address)
	assert.Empty(t, c.deleteQueue)

	// delete matching IP with wrong name/different pod
	c.deleteQueue = c.deleteQueue[:0]
	pod = &api_v1.Pod{}
	pod.Status.PodIP = "1.1.1.1"
	pod.UID = "aaaaaaaa-bbbb-cccc-dddd"
	c.handlePodDelete(pod)
	got = c.Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")]
	assert.Len(t, c.Pods, 5)
	assert.Equal(t, "1.1.1.1", got.Address)
	assert.Empty(t, c.deleteQueue)

	// delete matching IP and name
	c.deleteQueue = c.deleteQueue[:0]
	pod = &api_v1.Pod{}
	pod.Name = "podB"
	pod.Status.PodIP = "1.1.1.1"
	tsBeforeDelete := time.Now()
	c.handlePodDelete(pod)
	assert.Len(t, c.Pods, 5)
	assert.Len(t, c.deleteQueue, 3)
	deleteRequest := c.deleteQueue[0]
	assert.Equal(t, newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1"), deleteRequest.id)
	assert.False(t, deleteRequest.ts.Before(tsBeforeDelete))
	assert.False(t, deleteRequest.ts.After(time.Now()))

	// delete when DeletedFinalStateUnknown
	c.deleteQueue = c.deleteQueue[:0]
	pod = &api_v1.Pod{}
	pod.Name = "podC"
	pod.Status.PodIP = "2.2.2.2"
	pod.UID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	tsBeforeDelete = time.Now()
	c.handlePodDelete(cache.DeletedFinalStateUnknown{Obj: pod})
	assert.Len(t, c.Pods, 5)
	assert.Len(t, c.deleteQueue, 5)
	deleteRequest = c.deleteQueue[0]
	assert.Equal(t, newPodIdentifier("connection", "k8s.pod.ip", "2.2.2.2"), deleteRequest.id)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", deleteRequest.pod.PodUID)
	assert.False(t, deleteRequest.ts.Before(tsBeforeDelete))
	assert.False(t, deleteRequest.ts.After(time.Now()))
	deleteRequest = c.deleteQueue[1]
	assert.Equal(t, newPodIdentifier("resource_attribute", "k8s.pod.uid", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"), deleteRequest.id)
	assert.Equal(t, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", deleteRequest.pod.PodUID)
	assert.False(t, deleteRequest.ts.Before(tsBeforeDelete))
	assert.False(t, deleteRequest.ts.After(time.Now()))
}

func TestNamespaceDelete(t *testing.T) {
	c, _ := newTestClient(t)
	namespaceAddAndUpdateTest(t, c, c.handleNamespaceAdd)
	assert.Len(t, c.Namespaces, 2)
	assert.Equal(t, "namespaceA", c.Namespaces["namespaceA"].Name)

	// delete empty namespace
	c.handleNamespaceDelete(&meta_v1.PartialObjectMetadata{})

	// delete nonexistent namespace
	namespace := &meta_v1.PartialObjectMetadata{}
	namespace.Name = "namespaceC"
	c.handleNamespaceDelete(namespace)
	assert.Len(t, c.Namespaces, 2)
	got := c.Namespaces["namespaceA"]
	assert.Equal(t, "namespaceA", got.Name)
	// delete nonexistent namespace when DeletedFinalStateUnknown
	c.handleNamespaceDelete(cache.DeletedFinalStateUnknown{Obj: namespace})
	assert.Len(t, c.Namespaces, 2)
	got = c.Namespaces["namespaceA"]
	assert.Equal(t, "namespaceA", got.Name)

	// delete namespace A
	namespace.Name = "namespaceA"
	c.handleNamespaceDelete(namespace)
	assert.Len(t, c.Namespaces, 1)
	got = c.Namespaces["namespaceB"]
	assert.Equal(t, "namespaceB", got.Name)

	// delete namespace B when DeletedFinalStateUnknown
	namespace.Name = "namespaceB"
	c.handleNamespaceDelete(cache.DeletedFinalStateUnknown{Obj: namespace})
	assert.Empty(t, c.Namespaces)
}

func TestNodeDelete(t *testing.T) {
	c, _ := newTestClient(t)
	nodeAddAndUpdateTest(t, c, c.handleNodeAdd)
	assert.Len(t, c.Nodes, 2)
	assert.Equal(t, "nodeA", c.Nodes["nodeA"].Name)

	// delete empty node
	c.handleNodeDelete(&meta_v1.PartialObjectMetadata{})

	// delete nonexistent node
	node := &meta_v1.PartialObjectMetadata{}
	node.Name = "nodeC"
	c.handleNodeDelete(node)
	assert.Len(t, c.Nodes, 2)
	got := c.Nodes["nodeA"]
	assert.Equal(t, "nodeA", got.Name)
	// delete nonexistent namespace when DeletedFinalStateUnknown
	c.handleNodeDelete(cache.DeletedFinalStateUnknown{Obj: node})
	assert.Len(t, c.Nodes, 2)
	got = c.Nodes["nodeA"]
	assert.Equal(t, "nodeA", got.Name)

	// delete node A
	node.Name = "nodeA"
	c.handleNodeDelete(node)
	assert.Len(t, c.Nodes, 1)
	got = c.Nodes["nodeB"]
	assert.Equal(t, "nodeB", got.Name)

	// delete node B when DeletedFinalStateUnknown
	node.Name = "nodeB"
	c.handleNodeDelete(cache.DeletedFinalStateUnknown{Obj: node})
	assert.Empty(t, c.Nodes)
}

func TestDeleteLoop(t *testing.T) {
	// go c.deleteLoop(time.Second * 1)
	c, _ := newTestClient(t)

	pod := &api_v1.Pod{}
	pod.Status.PodIP = "1.1.1.1"
	c.handlePodAdd(pod)
	assert.Len(t, c.Pods, 2)
	assert.Empty(t, c.deleteQueue)

	c.handlePodDelete(pod)
	assert.Len(t, c.Pods, 2)
	assert.Len(t, c.deleteQueue, 3)

	gracePeriod := time.Millisecond * 500
	go c.deleteLoop(time.Millisecond, gracePeriod)
	go func() {
		time.Sleep(time.Millisecond * 50)
		c.m.Lock()
		assert.Len(t, c.Pods, 2)
		c.m.Unlock()
		c.deleteMut.Lock()
		assert.Len(t, c.deleteQueue, 3)
		c.deleteMut.Unlock()

		time.Sleep(gracePeriod + (time.Millisecond * 50))
		c.m.Lock()
		assert.Empty(t, c.Pods)
		c.m.Unlock()
		c.deleteMut.Lock()
		assert.Empty(t, c.deleteQueue)
		c.deleteMut.Unlock()
		close(c.stopCh)
	}()
	<-c.stopCh
}

func TestGetIgnoredPod(t *testing.T) {
	c, _ := newTestClient(t)
	pod := &api_v1.Pod{}
	pod.Status.PodIP = "1.1.1.1"
	c.handlePodAdd(pod)
	c.Pods[newPodIdentifier("connection", "k8s.pod.ip", pod.Status.PodIP)].Ignore = true
	got, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", pod.Status.PodIP))
	assert.Nil(t, got)
	assert.False(t, ok)
}

func TestHandlerWrongType(t *testing.T) {
	c, logs := newTestClientWithRulesAndFilters(t, Filters{})
	assert.Equal(t, 0, logs.Len())
	c.handlePodAdd(1)
	c.handlePodDelete(1)
	c.handlePodUpdate(1, 2)
	assert.Equal(t, 3, logs.Len())
	for _, l := range logs.All() {
		assert.Equal(t, "object received was not of type api_v1.Pod", l.Message)
	}
}

func TestExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	// Disable saving ip into k8s.pod.ip
	c.Associations[0].Sources[0].Name = ""

	jobCronSuffixMinutes := int64(27667920)
	pod := &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "auth-service-abc12-xyz3",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			Namespace:         "ns1",
			CreationTimestamp: meta_v1.NewTime(time.Unix(jobCronSuffixMinutes*60, 0)),
			Labels: map[string]string{
				"label1": "lv1",
				"label2": "k1=v1 k5=v5 extra!",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
			OwnerReferences: []meta_v1.OwnerReference{
				{
					APIVersion: "apps/v1",
					Kind:       "ReplicaSet",
					Name:       "auth-service-66f5996c7c",
					UID:        "207ea729-c779-401d-8347-008ecbc137e3",
				},
				{
					APIVersion: "apps/v1",
					Kind:       "DaemonSet",
					Name:       "auth-daemonset",
					UID:        "c94d3814-2253-427a-ab13-2cf609e4dafa",
				},
				{
					APIVersion: "batch/v1",
					Kind:       "Job",
					Name:       "auth-cronjob-27667920",
					UID:        "59f27ac1-5c71-42e5-abe9-2c499d603706",
				},
				{
					APIVersion: "apps/v1",
					Kind:       "StatefulSet",
					Name:       "pi-statefulset",
					UID:        "03755eb1-6175-47d5-afd5-05cfc30244d7",
				},
			},
		},
		Spec: api_v1.PodSpec{
			NodeName: "node1",
			Hostname: "host1",
		},
		Status: api_v1.PodStatus{
			PodIP: "1.1.1.1",
		},
	}

	isController := true
	replicaset := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "auth-service-66f5996c7c",
			Namespace: "ns1",
			UID:       "207ea729-c779-401d-8347-008ecbc137e3",
			OwnerReferences: []meta_v1.OwnerReference{
				{
					Name:       "auth-service",
					Kind:       "Deployment",
					UID:        "ffff-gggg-hhhh-iiii-eeeeeeeeeeee",
					Controller: &isController,
				},
			},
		},
	}

	serviceRules := ExtractionRules{
		ServiceNamespace:  true,
		ServiceName:       true,
		ServiceVersion:    true,
		ServiceInstanceID: true,
		Annotations:       []FieldExtractionRule{OtelAnnotations()},
	}

	testCases := []struct {
		name                   string
		rules                  ExtractionRules
		additionalAnnotations  map[string]string
		additionalLabels       map[string]string
		attributes             map[string]string
		singularFeatureGate    bool
		v0FeatureGate          bool
		bothSchemasFeatureGate bool
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: map[string]string{},
		},
		{
			name: "deployment",
			rules: ExtractionRules{
				DeploymentName: true,
				DeploymentUID:  true,
			},
			attributes: map[string]string{
				"k8s.deployment.name": "auth-service",
				"k8s.deployment.uid":  "ffff-gggg-hhhh-iiii-eeeeeeeeeeee",
			},
		},
		{
			name: "deployment-from-replicaset-name",
			rules: ExtractionRules{
				DeploymentName: true,
			},
			attributes: map[string]string{
				"k8s.deployment.name": "auth-service",
			},
		},
		{
			name: "replicasetId",
			rules: ExtractionRules{
				ReplicaSetID: true,
			},
			attributes: map[string]string{
				"k8s.replicaset.uid": "207ea729-c779-401d-8347-008ecbc137e3",
			},
		},
		{
			name: "replicasetName",
			rules: ExtractionRules{
				ReplicaSetName: true,
			},
			attributes: map[string]string{
				"k8s.replicaset.name": "auth-service-66f5996c7c",
			},
		},
		{
			name: "daemonsetUID",
			rules: ExtractionRules{
				DaemonSetUID: true,
			},
			attributes: map[string]string{
				"k8s.daemonset.uid": "c94d3814-2253-427a-ab13-2cf609e4dafa",
			},
		},
		{
			name: "daemonsetName",
			rules: ExtractionRules{
				DaemonSetName: true,
			},
			attributes: map[string]string{
				"k8s.daemonset.name": "auth-daemonset",
			},
		},
		{
			name: "jobUID",
			rules: ExtractionRules{
				JobUID: true,
			},
			attributes: map[string]string{
				"k8s.job.uid": "59f27ac1-5c71-42e5-abe9-2c499d603706",
			},
		},
		{
			name: "jobName",
			rules: ExtractionRules{
				JobName: true,
			},
			attributes: map[string]string{
				"k8s.job.name": "auth-cronjob-27667920",
			},
		},
		{
			name: "cronJob",
			rules: ExtractionRules{
				CronJobName: true,
			},
			attributes: map[string]string{
				"k8s.cronjob.name": "auth-cronjob",
			},
		},
		{
			name: "statefulsetUID",
			rules: ExtractionRules{
				StatefulSetUID: true,
			},
			attributes: map[string]string{
				"k8s.statefulset.uid": "03755eb1-6175-47d5-afd5-05cfc30244d7",
			},
		},
		{
			name: "jobName",
			rules: ExtractionRules{
				StatefulSetName: true,
			},
			attributes: map[string]string{
				"k8s.statefulset.name": "pi-statefulset",
			},
		},
		{
			name: "metadata",
			rules: ExtractionRules{
				DeploymentName: true,
				DeploymentUID:  true,
				Namespace:      true,
				PodName:        true,
				PodUID:         true,
				PodHostName:    true,
				PodIP:          true,
				Node:           true,
				StartTime:      true,
			},
			attributes: map[string]string{
				"k8s.deployment.name": "auth-service",
				"k8s.deployment.uid":  "ffff-gggg-hhhh-iiii-eeeeeeeeeeee",
				"k8s.namespace.name":  "ns1",
				"k8s.node.name":       "node1",
				"k8s.pod.name":        "auth-service-abc12-xyz3",
				"k8s.pod.hostname":    "host1",
				"k8s.pod.uid":         "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
				"k8s.pod.ip":          "1.1.1.1",
				"k8s.pod.start_time": func() string {
					b, err := pod.GetCreationTimestamp().MarshalText()
					require.NoError(t, err)
					return string(b)
				}(),
			},
		},
		{
			name: "nodeUID",
			rules: ExtractionRules{
				NodeUID: true,
			},
			attributes: map[string]string{},
		},
		{
			name: "labels",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					}, {
						Name:  "l2",
						Key:   "label2",
						Regex: regexp.MustCompile(`k5=(?P<value>\S+)`),
						From:  MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"l2": "v5",
				"a1": "av1",
			},
		},
		{
			// By default if the From field is not set for labels and annotations we want to extract them from pod
			name: "labels-annotations-default-pod",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
					}, {
						Name:  "l2",
						Key:   "label2",
						Regex: regexp.MustCompile(`k5=(?P<value>\S+)`),
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"l2": "v5",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.label.label1": "lv1",
				"k8s.pod.label.label2": "k1=v1 k5=v5 extra!",
			},
		},
		{
			name: "all-labels singular",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.label.label1": "lv1",
				"k8s.pod.label.label2": "k1=v1 k5=v5 extra!",
			},
			singularFeatureGate: true,
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.annotations.annotation1": "av1",
			},
			v0FeatureGate: true,
		},
		{
			name: "all-annotations singular",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.annotation.annotation1": "av1",
			},
			singularFeatureGate: true,
		},
		{
			name: "all-annotations-not-match",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an*)$"),
						From:     MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{},
		},
		{
			name: "captured-groups",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name:                 "$1",
						KeyRegex:             regexp.MustCompile(`^(?:annotation(\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"1": "av1",
			},
		},
		{
			name: "captured-groups-$0",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name:                 "prefix-$0",
						KeyRegex:             regexp.MustCompile(`^(?:annotation(\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"prefix-annotation1": "av1",
			},
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.labels.label1": "lv1",
				"k8s.pod.labels.label2": "k1=v1 k5=v5 extra!",
			},
			v0FeatureGate: true,
		},
		{
			name: "captured-groups-no-tag-name singular",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.label.label1": "lv1",
				"k8s.pod.label.label2": "k1=v1 k5=v5 extra!",
			},
			singularFeatureGate: true,
		},
		{
			name: "all-labels both schemas",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.labels.label1": "lv1",
				"k8s.pod.labels.label2": "k1=v1 k5=v5 extra!",
				"k8s.pod.label.label1":  "lv1",
				"k8s.pod.label.label2":  "k1=v1 k5=v5 extra!",
			},
			bothSchemasFeatureGate: true,
		},
		{
			name: "all-annotations both schemas",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.annotations.annotation1": "av1",
				"k8s.pod.annotation.annotation1":  "av1",
			},
			bothSchemasFeatureGate: true,
		},
		{
			name: "captured-groups-no-tag-name both schemas",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromPod,
					},
				},
			},
			attributes: map[string]string{
				"k8s.pod.labels.label1": "lv1",
				"k8s.pod.labels.label2": "k1=v1 k5=v5 extra!",
				"k8s.pod.label.label1":  "lv1",
				"k8s.pod.label.label2":  "k1=v1 k5=v5 extra!",
			},
			bothSchemasFeatureGate: true,
		},
		{
			name:  "service-name",
			rules: serviceRules,
			attributes: map[string]string{
				"service.name":      "pi-statefulset",
				"service.namespace": "ns1",
			},
		},
		{
			name:  "service-attributes-label-values",
			rules: serviceRules,
			additionalLabels: map[string]string{
				"app.kubernetes.io/name":    "label-service",
				"app.kubernetes.io/version": "label-version",
			},
			attributes: map[string]string{
				"service.name":      "label-service",
				"service.version":   "label-version",
				"service.namespace": "ns1",
			},
		},
		{
			name:  "service-attributes-label-values-instance",
			rules: serviceRules,
			additionalLabels: map[string]string{
				"app.kubernetes.io/instance": "instance-service",
				"app.kubernetes.io/name":     "label-service",
				"app.kubernetes.io/version":  "label-version",
			},
			attributes: map[string]string{
				"service.name":      "instance-service",
				"service.version":   "label-version",
				"service.namespace": "ns1",
			},
		},
		{
			name:  "service-attributes-annotation-override",
			rules: serviceRules,
			additionalAnnotations: map[string]string{
				"resource.opentelemetry.io/service.instance.id": "annotation-id",
				"resource.opentelemetry.io/service.version":     "annotation-version",
				"resource.opentelemetry.io/service.name":        "annotation-service",
				"resource.opentelemetry.io/service.namespace":   "annotation-namespace",
			},
			attributes: map[string]string{
				"service.instance.id": "annotation-id",
				"service.name":        "annotation-service",
				"service.version":     "annotation-version",
				"service.namespace":   "annotation-namespace",
			},
		},
		{
			name:  "service-attributes-annotation-takes-precedence-over-labels",
			rules: serviceRules,
			additionalLabels: map[string]string{
				"app.kubernetes.io/name": "label-service",
			},
			additionalAnnotations: map[string]string{
				"resource.opentelemetry.io/service.name": "annotation-service",
			},
			attributes: map[string]string{
				"service.name":      "annotation-service",
				"service.namespace": "ns1",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.singularFeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}
			if tc.v0FeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), false))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}
			if tc.bothSchemasFeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}

			c.Rules = tc.rules

			// manually call the data removal functions here
			// normally the informer does this, but fully emulating the informer in this test is annoying
			podCopy := pod.DeepCopy()
			maps.Copy(podCopy.Annotations, tc.additionalAnnotations)
			maps.Copy(podCopy.Labels, tc.additionalLabels)
			transformedPod := removeUnnecessaryPodData(podCopy, c.Rules)
			c.handleReplicaSetAdd(replicaset)

			if tc.rules.Node || tc.rules.NodeUID {
				assert.Equal(t, podCopy.Spec.NodeName, transformedPod.Spec.NodeName, "NodeName should be preserved when Node or NodeUID rule is enabled")
			}

			c.handleReplicaSetAdd(replicaset)
			c.handlePodAdd(transformedPod)
			p, ok := c.GetPod(newPodIdentifier("connection", "", podCopy.Status.PodIP))
			require.True(t, ok)

			assert.Len(t, p.Attributes, len(tc.attributes))
			for k, v := range tc.attributes {
				got, ok := p.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestReplicaSetExtractionRules(t *testing.T) {
	isController := true
	isNotController := false
	testCases := []struct {
		name            string
		rules           ExtractionRules
		ownerReferences []meta_v1.OwnerReference
		attributes      map[string]string
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: map[string]string{},
		}, {
			name: "one_deployment_is_controller",
			ownerReferences: []meta_v1.OwnerReference{
				{
					Name:       "auth-service",
					Kind:       "Deployment",
					UID:        "ffff-gggg-hhhh-iiii-eeeeeeeeeeee",
					Controller: &isController,
				},
			},
			rules: ExtractionRules{
				DeploymentName: true,
				DeploymentUID:  true,
				ReplicaSetID:   true,
			},
			attributes: map[string]string{
				"k8s.replicaset.uid":  "207ea729-c779-401d-8347-008ecbc137e3",
				"k8s.deployment.name": "auth-service",
				"k8s.deployment.uid":  "ffff-gggg-hhhh-iiii-eeeeeeeeeeee",
			},
		}, {
			name: "one_deployment_is_controller_another_deployment_is_not_controller",
			ownerReferences: []meta_v1.OwnerReference{
				{
					Name:       "auth-service",
					Kind:       "Deployment",
					UID:        "ffff-gggg-hhhh-iiii-eeeeeeeeeeee",
					Controller: &isController,
				},
				{
					Name:       "auth-service-not-controller",
					Kind:       "Deployment",
					UID:        "kkkk-gggg-hhhh-iiii-eeeeeeeeeeee",
					Controller: &isNotController,
				},
			},
			rules: ExtractionRules{
				ReplicaSetID:   true,
				DeploymentName: true,
				DeploymentUID:  true,
			},
			attributes: map[string]string{
				"k8s.replicaset.uid":  "207ea729-c779-401d-8347-008ecbc137e3",
				"k8s.deployment.name": "auth-service",
				"k8s.deployment.uid":  "ffff-gggg-hhhh-iiii-eeeeeeeeeeee",
			},
		}, {
			name: "one_deployment_is_not_controller",
			ownerReferences: []meta_v1.OwnerReference{
				{
					Name:       "auth-service",
					Kind:       "Deployment",
					UID:        "ffff-gggg-hhhh-iiii-eeeeeeeeeeee",
					Controller: &isNotController,
				},
			},
			rules: ExtractionRules{
				ReplicaSetID:   true,
				DeploymentName: true,
				DeploymentUID:  true,
			},
			attributes: map[string]string{
				"k8s.replicaset.uid": "207ea729-c779-401d-8347-008ecbc137e3",
			},
		}, {
			name:            "no_deployment",
			ownerReferences: []meta_v1.OwnerReference{},
			rules: ExtractionRules{
				ReplicaSetID:   true,
				DeploymentName: true,
				DeploymentUID:  true,
			},
			attributes: map[string]string{
				"k8s.replicaset.uid": "207ea729-c779-401d-8347-008ecbc137e3",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClientWithRulesAndFilters(t, Filters{})
			// Disable saving ip into k8s.pod.ip
			c.Associations[0].Sources[0].Name = ""

			// fresh pod and replicaset per test
			pod := &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Name:              "auth-service-abc12-xyz3",
					UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
					Namespace:         "ns1",
					CreationTimestamp: meta_v1.Now(),
					Labels: map[string]string{
						"label1": "lv1",
						"label2": "k1=v1 k5=v5 extra!",
					},
					Annotations: map[string]string{
						"annotation1": "av1",
					},
					OwnerReferences: []meta_v1.OwnerReference{
						{
							APIVersion: "apps/v1",
							Kind:       "ReplicaSet",
							Name:       "auth-service-66f5996c7c",
							UID:        "207ea729-c779-401d-8347-008ecbc137e3",
						},
					},
				},
				Spec: api_v1.PodSpec{
					NodeName: "node1",
				},
				Status: api_v1.PodStatus{
					PodIP: "1.1.1.1",
				},
			}

			rs := &meta_v1.PartialObjectMetadata{
				ObjectMeta: meta_v1.ObjectMeta{
					Name:      "auth-service-66f5996c7c",
					Namespace: "ns1",
					UID:       "207ea729-c779-401d-8347-008ecbc137e3",
				},
			}

			// apply per-case rules and RS owner refs
			c.Rules = tc.rules
			rs.OwnerReferences = tc.ownerReferences

			// transform and feed events
			transformedPod := removeUnnecessaryPodData(pod, c.Rules)
			c.handleReplicaSetAdd(rs)
			c.handlePodAdd(transformedPod)
			p, ok := c.GetPod(newPodIdentifier("connection", "", pod.Status.PodIP))
			require.True(t, ok)

			assert.Len(t, p.Attributes, len(tc.attributes))
			for k, v := range tc.attributes {
				got, ok := p.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestRemoveUnnecessaryPodData_ClonesLabelsAndAnnotations(t *testing.T) {
	rules := ExtractionRules{
		Labels:      []FieldExtractionRule{{From: MetadataFromPod}},
		Annotations: []FieldExtractionRule{{From: MetadataFromPod}},
	}

	pod := &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Labels: map[string]string{
				"app": "web",
			},
			Annotations: map[string]string{
				"anno": "value",
			},
		},
	}

	transformed := removeUnnecessaryPodData(pod, rules)

	pod.Labels["new"] = "label"
	pod.Annotations["new"] = "annotation"

	_, ok := transformed.Labels["new"]
	assert.False(t, ok)
	_, ok = transformed.Annotations["new"]
	assert.False(t, ok)
	assert.Equal(t, "web", transformed.Labels["app"])
	assert.Equal(t, "value", transformed.Annotations["anno"])
}

func TestRemoveUnnecessaryPodData_PreservesPodTemplateHashForDeploymentHeuristic(t *testing.T) {
	rules := ExtractionRules{DeploymentName: true}
	pod := &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Labels: map[string]string{
				"pod-template-hash": "7b9f4c8d5e",
			},
		},
	}

	transformed := removeUnnecessaryPodData(pod, rules)

	require.NotNil(t, transformed.Labels)
	assert.Equal(t, "7b9f4c8d5e", transformed.Labels["pod-template-hash"])
	assert.Len(t, transformed.Labels, 1)
}

func TestNamespaceExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	namespace := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "auth-service-namespace-abc12-xyz3",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name                   string
		rules                  ExtractionRules
		attributes             map[string]string
		singularFeatureGate    bool
		v0FeatureGate          bool
		bothSchemasFeatureGate bool
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromNamespace,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"k8s.namespace.labels.label1": "lv1",
			},
			v0FeatureGate: true,
		},
		{
			name: "all-labels singular",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"k8s.namespace.label.label1": "lv1",
			},
			singularFeatureGate: true,
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"k8s.namespace.annotations.annotation1": "av1",
			},
			v0FeatureGate: true,
		},
		{
			name: "all-annotations singular",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"k8s.namespace.annotation.annotation1": "av1",
			},
			singularFeatureGate: true,
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"k8s.namespace.labels.label1": "lv1",
			},
			v0FeatureGate: true,
		},
		{
			name: "captured-groups-no-tag-name singular",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"k8s.namespace.label.label1": "lv1",
			},
			singularFeatureGate: true,
		},
		{
			name: "all-labels both schemas",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"k8s.namespace.labels.label1": "lv1",
				"k8s.namespace.label.label1":  "lv1",
			},
			bothSchemasFeatureGate: true,
		},
		{
			name: "all-annotations both schemas",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromNamespace,
					},
				},
			},
			attributes: map[string]string{
				"k8s.namespace.annotations.annotation1": "av1",
				"k8s.namespace.annotation.annotation1":  "av1",
			},
			bothSchemasFeatureGate: true,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.singularFeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}
			if tc.v0FeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), false))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}
			if tc.bothSchemasFeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}

			c.Rules = tc.rules
			c.handleNamespaceAdd(namespace)
			p, ok := c.GetNamespace(namespace.Name)
			require.True(t, ok)

			assert.Len(t, p.Attributes, len(tc.attributes))
			for k, v := range tc.attributes {
				got, ok := p.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestDeleteQueue(t *testing.T) {
	makePodIdentifiers := func(pod *api_v1.Pod) []PodIdentifier {
		return []PodIdentifier{
			newPodIdentifier("resource_attribute", "k8s.pod.uid", string(pod.UID)),
			{
				{
					Source: AssociationSource{
						From: "resource_attribute",
						Name: "k8s.namespace.name",
					},
					Value: "ns",
				},
				{
					Source: AssociationSource{
						From: "resource_attribute",
						Name: "k8s.pod.name",
					},
					Value: "abc-0",
				},
			},
			newPodIdentifier("resource_attribute", "k8s.pod.ip", "10.0.0.1"),
			newPodIdentifier("connection", "", "10.0.0.1"),
		}
	}

	makePod := func(podUid string) *api_v1.Pod {
		pod1 := &api_v1.Pod{
			ObjectMeta: meta_v1.ObjectMeta{
				Name:      "abc-0",
				Namespace: "ns",
				UID:       types.UID(podUid),
			},
			Status: api_v1.PodStatus{
				PodIP: "10.0.0.1",
			},
		}
		return pod1
	}

	c, _ := newTestClient(t)
	doAssertions := func(pod *api_v1.Pod) {
		podIdentifiers := makePodIdentifiers(pod)
		for _, id := range podIdentifiers {
			foundPod, ok := c.Pods[id]
			assert.True(t, ok, "Pod should be present in c.Pods for identifier %v", id)
			assert.Equal(t, pod.UID, types.UID(foundPod.PodUID))
			assert.Equal(t, "ns", foundPod.Namespace)
			assert.Equal(t, "abc-0", foundPod.Name)
			assert.Equal(t, "10.0.0.1", foundPod.Address)
		}
	}

	// Clear the pods map to start fresh...
	c.Pods = make(map[PodIdentifier]*Pod)
	// Set associations to match what we have configured for our OpenTelemetry Collector.
	c.Associations = []Association{
		{
			Sources: []AssociationSource{
				{
					From: "resource_attribute",
					Name: "k8s.pod.uid",
				},
			},
		},
		{
			Sources: []AssociationSource{
				{
					From: "resource_attribute",
					Name: "k8s.namespace.name",
				},
				{
					From: "resource_attribute",
					Name: "k8s.pod.name",
				},
			},
		},
		{
			Sources: []AssociationSource{
				{
					From: "resource_attribute",
					Name: "k8s.pod.ip",
				},
			},
		},
		{
			Sources: []AssociationSource{
				{
					From: "connection",
				},
			},
		},
	}

	// Add a pod and verify that we can find it by all identifiers.
	pod1 := makePod("12345678-1234-1234-1234-123456789abc")
	c.handlePodAdd(pod1)
	doAssertions(pod1)
	assert.Len(t, c.Pods, 4)

	// Delete a pod and verify that we can still found it by all identifiers
	c.handlePodDelete(pod1)
	doAssertions(pod1)
	assert.Len(t, c.Pods, 4)

	// Add a pod with the same values as pod1 except for UID, and verify that we can find it by all identifiers.
	pod2 := makePod("87654321-4321-4321-4321-cba987654321")
	c.handlePodAdd(pod2)
	doAssertions(pod2)
	assert.Len(t, c.Pods, 5) // 4 from pod2 + 1 from pod1 (the pod UID identifier)

	c.deleteLoopProcessing(0 * time.Second)
	assert.Len(t, c.Pods, 4) // Only mappings for pod2 remain
	doAssertions(pod2)

	// Delete pod2 and verify that it gets removed after the next delete loop housekeeping.
	c.handlePodDelete(pod2)
	assert.Len(t, c.Pods, 4) // Only mappings for pod2 remain
	doAssertions(pod2)

	// Delete loop processing should remove mappings for pod2.
	c.deleteLoopProcessing(0 * time.Second)
	assert.Empty(t, c.Pods) // No more mappings
}

func TestNodeExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	node := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "k8s-node-example",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name                   string
		rules                  ExtractionRules
		attributes             map[string]string
		singularFeatureGate    bool
		v0FeatureGate          bool
		bothSchemasFeatureGate bool
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromNode,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"k8s.node.labels.label1": "lv1",
			},
			v0FeatureGate: true,
		},
		{
			name: "all-labels singular",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"k8s.node.label.label1": "lv1",
			},
			singularFeatureGate: true,
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"k8s.node.annotations.annotation1": "av1",
			},
			v0FeatureGate: true,
		},
		{
			name: "all-annotations singular",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"k8s.node.annotation.annotation1": "av1",
			},
			singularFeatureGate: true,
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"k8s.node.labels.label1": "lv1",
			},
			v0FeatureGate: true,
		},
		{
			name: "captured-groups-no-tag-name singular",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"k8s.node.label.label1": "lv1",
			},
			singularFeatureGate: true,
		},
		{
			name: "all-labels both schemas",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"k8s.node.labels.label1": "lv1",
				"k8s.node.label.label1":  "lv1",
			},
			bothSchemasFeatureGate: true,
		},
		{
			name: "all-annotations both schemas",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromNode,
					},
				},
			},
			attributes: map[string]string{
				"k8s.node.annotations.annotation1": "av1",
				"k8s.node.annotation.annotation1":  "av1",
			},
			bothSchemasFeatureGate: true,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.singularFeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}
			if tc.v0FeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), false))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}
			if tc.bothSchemasFeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}

			c.Rules = tc.rules
			c.handleNodeAdd(node)
			n, ok := c.GetNode(node.Name)
			require.True(t, ok)

			assert.Len(t, n.Attributes, len(tc.attributes))
			for k, v := range tc.attributes {
				got, ok := n.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestDeploymentExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	deployment := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "k8s-node-example",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name       string
		rules      ExtractionRules
		attributes map[string]string
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels and annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromDeployment,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromDeployment,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromDeployment,
					},
				},
			},
			attributes: map[string]string{
				"k8s.deployment.label.label1": "lv1",
			},
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromDeployment,
					},
				},
			},
			attributes: map[string]string{
				"k8s.deployment.annotation.annotation1": "av1",
			},
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromDeployment,
					},
				},
			},
			attributes: map[string]string{
				"k8s.deployment.label.label1": "lv1",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			c.handleDeploymentAdd(deployment)
			n, ok := c.GetDeployment(string(deployment.UID))
			require.True(t, ok)

			assert.Len(t, n.Attributes, len(tc.attributes))
			for k, v := range tc.attributes {
				got, ok := n.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestClientDeploymentNameFromReplicaSet(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{
		DeploymentName: true,
	}

	pod := &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "auth-service-abc12-xyz3",
			UID:       "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			Namespace: "ns1",
			Labels: map[string]string{
				"pod-template-hash": "66f5996c7c",
			},
			OwnerReferences: []meta_v1.OwnerReference{
				{
					APIVersion: "apps/v1",
					Kind:       "ReplicaSet",
					Name:       "auth-service-66f5996c7c",
					UID:        "207ea729-c779-401d-8347-008ecbc137e3",
				},
			},
		},
		Status: api_v1.PodStatus{
			PodIP: "1.1.1.1",
		},
	}

	c.handlePodAdd(pod)
	p, ok := c.GetPod(newPodIdentifier("connection", "", pod.Status.PodIP))
	require.True(t, ok)

	attributes := map[string]string{
		"k8s.deployment.name": "auth-service",
	}
	assert.Len(t, p.Attributes, len(attributes))
	for k, v := range attributes {
		got, ok := p.Attributes[k]
		assert.True(t, ok)
		assert.Equal(t, v, got)
	}
}

func TestStatefulSetExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	statefulset := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "k8s-node-example",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name       string
		rules      ExtractionRules
		attributes map[string]string
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels and annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromStatefulSet,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromStatefulSet,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromStatefulSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.statefulset.label.label1": "lv1",
			},
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromStatefulSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.statefulset.annotation.annotation1": "av1",
			},
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromStatefulSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.statefulset.label.label1": "lv1",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			c.handleStatefulSetAdd(statefulset)
			n, ok := c.GetStatefulSet(string(statefulset.UID))
			require.True(t, ok)

			assert.Len(t, tc.attributes, len(n.Attributes))
			for k, v := range tc.attributes {
				got, ok := n.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestDaemonSetExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	daemonset := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "k8s-node-example",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name       string
		rules      ExtractionRules
		attributes map[string]string
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels and annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromDaemonSet,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromDaemonSet,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromDaemonSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.daemonset.label.label1": "lv1",
			},
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromDaemonSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.daemonset.annotation.annotation1": "av1",
			},
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromDaemonSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.daemonset.label.label1": "lv1",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			c.handleDaemonSetAdd(daemonset)
			n, ok := c.GetDaemonSet(string(daemonset.UID))
			require.True(t, ok)

			assert.Len(t, tc.attributes, len(n.Attributes))
			for k, v := range tc.attributes {
				got, ok := n.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestReplicaSetLabelsAnnotationsExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	replicaset := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "k8s-replicaset-example",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name       string
		rules      ExtractionRules
		attributes map[string]string
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels and annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromReplicaSet,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromReplicaSet,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromReplicaSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.replicaset.label.label1": "lv1",
			},
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromReplicaSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.replicaset.annotation.annotation1": "av1",
			},
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromReplicaSet,
					},
				},
			},
			attributes: map[string]string{
				"k8s.replicaset.label.label1": "lv1",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			c.handleReplicaSetAdd(replicaset)
			r, ok := c.GetReplicaSet(string(replicaset.UID))
			require.True(t, ok)

			assert.Len(t, tc.attributes, len(r.Attributes))
			for k, v := range tc.attributes {
				got, ok := r.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestJobExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	job := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "k8s-node-example",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name       string
		rules      ExtractionRules
		attributes map[string]string
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels and annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromJob,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromJob,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromJob,
					},
				},
			},
			attributes: map[string]string{
				"k8s.job.label.label1": "lv1",
			},
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromJob,
					},
				},
			},
			attributes: map[string]string{
				"k8s.job.annotation.annotation1": "av1",
			},
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromJob,
					},
				},
			},
			attributes: map[string]string{
				"k8s.job.label.label1": "lv1",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			c.handleJobAdd(job)
			n, ok := c.GetJob(string(job.UID))
			require.True(t, ok)

			assert.Len(t, tc.attributes, len(n.Attributes))
			for k, v := range tc.attributes {
				got, ok := n.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestCronJobExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	cronJob := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "k8s-cronjob-example",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name       string
		rules      ExtractionRules
		attributes map[string]string
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels and annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromCronJob,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromCronJob,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromCronJob,
					},
				},
			},
			attributes: map[string]string{
				"k8s.cronjob.label.label1": "lv1",
			},
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromCronJob,
					},
				},
			},
			attributes: map[string]string{
				"k8s.cronjob.annotation.annotation1": "av1",
			},
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromCronJob,
					},
				},
			},
			attributes: map[string]string{
				"k8s.cronjob.label.label1": "lv1",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			c.handleCronJobAdd(cronJob)
			n, ok := c.GetCronJob(string(cronJob.UID))
			require.True(t, ok)

			assert.Len(t, tc.attributes, len(n.Attributes))
			for k, v := range tc.attributes {
				got, ok := n.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestHPAExtractionRules(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	hpa := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "k8s-hpa-example",
			UID:               "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			CreationTimestamp: meta_v1.Now(),
			Labels: map[string]string{
				"label1": "lv1",
			},
			Annotations: map[string]string{
				"annotation1": "av1",
			},
		},
	}

	testCases := []struct {
		name       string
		rules      ExtractionRules
		attributes map[string]string
	}{
		{
			name:       "no-rules",
			rules:      ExtractionRules{},
			attributes: nil,
		},
		{
			name: "labels and annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromHPA,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromHPA,
					},
				},
			},
			attributes: map[string]string{
				"l1": "lv1",
				"a1": "av1",
			},
		},
		{
			name: "all-labels",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:la.*)$"),
						From:     MetadataFromHPA,
					},
				},
			},
			attributes: map[string]string{
				"k8s.hpa.label.label1": "lv1",
			},
		},
		{
			name: "all-annotations",
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						KeyRegex: regexp.MustCompile("^(?:an.*)$"),
						From:     MetadataFromHPA,
					},
				},
			},
			attributes: map[string]string{
				"k8s.hpa.annotation.annotation1": "av1",
			},
		},
		{
			name: "captured-groups-no-tag-name",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						KeyRegex:             regexp.MustCompile(`^(?:(label\d+))$`),
						HasKeyRegexReference: true,
						From:                 MetadataFromHPA,
					},
				},
			},
			attributes: map[string]string{
				"k8s.hpa.label.label1": "lv1",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			c.handleHPAAdd(hpa)
			n, ok := c.GetHPA(string(hpa.UID))
			require.True(t, ok)

			assert.Len(t, tc.attributes, len(n.Attributes))
			for k, v := range tc.attributes {
				got, ok := n.Attributes[k]
				assert.True(t, ok)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestFilters(t *testing.T) {
	testCases := []struct {
		name    string
		filters Filters
		labels  string
		fields  string
	}{
		{
			name:    "no-filters",
			filters: Filters{},
		}, {
			name: "namespace",
			filters: Filters{
				Namespace: "default",
			},
		}, {
			name: "node",
			filters: Filters{
				Node: "ec2-test",
			},
			fields: "spec.nodeName=ec2-test",
		}, {
			name: "labels-and-fields",
			filters: Filters{
				Labels: []LabelFilter{
					{
						Key:   "k1",
						Value: "v1",
						Op:    selection.Equals,
					},
					{
						Key:   "k2",
						Value: "v2",
						Op:    selection.NotEquals,
					},
				},
				Fields: []FieldFilter{
					{
						Key:   "k1",
						Value: "v1",
						Op:    selection.Equals,
					},
					{
						Key:   "k2",
						Value: "v2",
						Op:    selection.NotEquals,
					},
				},
			},
			labels: "k1=v1,k2!=v2",
			fields: "k1=v1,k2!=v2",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClientWithRulesAndFilters(t, tc.filters)
			inf := c.informer.(*FakeInformer)
			assert.Equal(t, tc.filters.Namespace, inf.namespace)
			assert.Equal(t, tc.labels, inf.labelSelector.String())
			assert.Equal(t, tc.fields, inf.fieldSelector.String())
		})
	}
}

func TestReconcileKubeletPods(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.kubeletPods = map[string]*api_v1.Pod{}

	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", map[string]string{"app": "ok"})
	c.reconcileKubeletPods([]api_v1.Pod{pod})

	got, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	require.True(t, ok)
	assert.Equal(t, "pod-a", got.Name)
	got, ok = c.GetPod(newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-a"))
	require.True(t, ok)
	assert.Equal(t, "10.0.0.1", got.Address)

	c.reconcileKubeletPods([]api_v1.Pod{kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.2", map[string]string{"app": "ok"})})
	require.NotEmpty(t, c.deleteQueue)
	_, ok = c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	assert.True(t, ok)
	got, ok = c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.2"))
	require.True(t, ok)
	assert.Equal(t, "pod-a", got.Name)
	c.deleteLoopProcessing(0)
	_, ok = c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	assert.False(t, ok)

	c.reconcileKubeletPods(nil)
	c.deleteLoopProcessing(0)
	_, ok = c.GetPod(newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-a"))
	assert.False(t, ok)
}

func TestReconcileKubeletPodsUpdatesUnchangedResourceVersion(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.kubeletPods = map[string]*api_v1.Pod{}

	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	pod.ResourceVersion = "1"
	c.reconcileKubeletPods([]api_v1.Pod{pod})

	unchanged := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.2", nil)
	unchanged.ResourceVersion = "1"
	c.reconcileKubeletPods([]api_v1.Pod{unchanged})

	got, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.2"))
	require.True(t, ok)
	assert.Equal(t, "pod-a", got.Name)
}

func TestReconcileKubeletPodsSkipsUnchangedPods(t *testing.T) {
	defer testutil.SetFeatureGateForTest(t, metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate, true)()
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.Background())) }) //nolint:usetesting
	c := newTestClientWithTelemetry(t, metadatatest.NewSettings(tel).TelemetrySettings)
	c.kubeletPods = map[string]*api_v1.Pod{}

	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	c.reconcileKubeletPods([]api_v1.Pod{pod})
	c.reconcileKubeletPods([]api_v1.Pod{pod})
	c.reconcileKubeletPods([]api_v1.Pod{pod})
	metadatatest.AssertEqualK8sWatcherPodAdded(t, tel, []metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())
	_, err := tel.GetMetric("otelcol.k8s.watcher.pod.updated")
	require.Error(t, err, "unchanged pods must not be counted as updates")

	changed := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.2", nil)
	c.reconcileKubeletPods([]api_v1.Pod{changed})
	c.reconcileKubeletPods([]api_v1.Pod{changed})
	metadatatest.AssertEqualK8sWatcherPodUpdated(t, tel, []metricdata.DataPoint[int64]{{Value: 1}}, metricdatatest.IgnoreTimestamp())
	got, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.2"))
	require.True(t, ok)
	assert.Equal(t, "pod-a", got.Name)
}

func TestInformerPodUpdateKeepsStaleIdentifiers(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	updatedPod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.2", nil)
	c.handlePodAdd(&pod)
	c.handlePodUpdate(nil, &updatedPod)

	_, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	assert.True(t, ok)
	_, ok = c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.2"))
	assert.True(t, ok)
}

func TestReconcileKubeletPodsQueuesStaleCompositeContainerIDAssociation(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{ContainerID: true}
	c.Associations = []Association{{
		Sources: []AssociationSource{
			{From: ConnectionSource},
			{From: ResourceSource, Name: "container.id"},
		},
	}}
	c.kubeletPods = map[string]*api_v1.Pod{}

	oldPod := podWithContainerID("uid-a", "container-a", 0)
	oldPod.Status.PodIP = "10.0.0.1"
	c.reconcileKubeletPods([]api_v1.Pod{*oldPod})

	oldID := PodIdentifier{
		PodIdentifierAttributeFromConnection("10.0.0.1"),
		PodIdentifierAttributeFromResourceAttribute("container.id", "container-a"),
	}
	require.Contains(t, c.Pods, oldID)

	newPod := podWithContainerID("uid-a", "container-a", 0)
	newPod.Status.PodIP = "10.0.0.2"
	c.reconcileKubeletPods([]api_v1.Pod{*newPod})

	require.Contains(t, c.Pods, oldID)
	require.NotEmpty(t, c.deleteQueue)
	c.deleteLoopProcessing(0)
	assert.NotContains(t, c.Pods, oldID)
}

func TestReconcileKubeletPodsCancelsDeleteForReappearingPod(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.kubeletPods = map[string]*api_v1.Pod{}

	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	c.reconcileKubeletPods([]api_v1.Pod{pod})
	c.reconcileKubeletPods(nil)
	require.NotEmpty(t, c.deleteQueue)

	c.reconcileKubeletPods([]api_v1.Pod{pod})
	c.deleteLoopProcessing(0)
	got, ok := c.GetPod(newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-a"))
	require.True(t, ok)
	assert.Equal(t, "pod-a", got.Name)
}

func TestReconcileKubeletPodsFiltersLocally(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{
		Namespace: "ns-a",
		Node:      "node-a",
		Labels:    []LabelFilter{{Key: "app", Value: "ok", Op: selection.Equals}},
		Fields:    []FieldFilter{{Key: "status.phase", Value: "Running", Op: selection.Equals}},
	})
	c.kubeletPods = map[string]*api_v1.Pod{}

	c.reconcileKubeletPods([]api_v1.Pod{
		kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", map[string]string{"app": "ok"}),
		kubeletTestPod("uid-b", "pod-b", "ns-b", "node-a", "10.0.0.2", map[string]string{"app": "ok"}),
		kubeletTestPod("uid-c", "pod-c", "ns-a", "node-b", "10.0.0.3", map[string]string{"app": "ok"}),
		kubeletTestPod("uid-d", "pod-d", "ns-a", "node-a", "10.0.0.4", map[string]string{"app": "skip"}),
	})

	assert.Len(t, c.kubeletPods, 1)
	_, ok := c.GetPod(newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-a"))
	assert.True(t, ok)
	_, ok = c.GetPod(newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-b"))
	assert.False(t, ok)
}

func TestNewKubeletRejectsInvalidFilter(t *testing.T) {
	c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, ExtractionRules{}, Filters{
		Node:   "node-a",
		Labels: []LabelFilter{{Key: "app", Op: selection.In}},
	}, []Association{}, Excludes{}, newFakeAPIClientset, InformersFactoryList{}, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{
		Enabled:           true,
		Endpoint:          "http://node-a:10250",
		AllowInsecureHTTP: true,
	})
	require.ErrorContains(t, err, "label filters don't support operator")
	assert.Nil(t, c)
}

type fakePodLister struct {
	pods *api_v1.PodList
	err  error
	fn   func(context.Context) (*api_v1.PodList, error)
}

func (f fakePodLister) listPods(ctx context.Context) (*api_v1.PodList, error) {
	if f.fn != nil {
		return f.fn(ctx)
	}
	return f.pods, f.err
}

func TestListKubeletPods(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.kubeletPods = map[string]*api_v1.Pod{}
	c.kubeletPodLister = fakePodLister{pods: &api_v1.PodList{Items: []api_v1.Pod{
		kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil),
	}}}

	require.NoError(t, c.listKubeletPods(t.Context()))
	_, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	assert.True(t, ok)
}

func TestListKubeletPodsNilList(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.kubeletPodLister = fakePodLister{}

	require.ErrorContains(t, c.listKubeletPods(t.Context()), "kubelet pod lister returned nil pod list")
}

func TestListKubeletPodsHonorsContextCancel(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.kubeletPodLister = fakePodLister{fn: func(ctx context.Context) (*api_v1.PodList, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}

	require.ErrorIs(t, c.listKubeletPods(ctx), context.Canceled)
}

func TestKubeletPodLister(t *testing.T) {
	lister := kubeletPodLister{client: fakeKubeletClient{body: mustMarshalPodList(t, api_v1.PodList{Items: []api_v1.Pod{
		kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil),
	}})}}
	pods, err := lister.listPods(t.Context())
	require.NoError(t, err)
	require.Len(t, pods.Items, 1)
	assert.Equal(t, "pod-a", pods.Items[0].Name)
}

func TestKubeletPodListerStatusError(t *testing.T) {
	lister := kubeletPodLister{client: fakeKubeletClient{err: errors.New("kubelet request GET /pods failed - \"403 Forbidden\"")}}
	_, err := lister.listPods(t.Context())
	require.ErrorContains(t, err, "403 Forbidden")
}

func TestKubeletPodListerInvalidJSON(t *testing.T) {
	lister := kubeletPodLister{client: fakeKubeletClient{body: []byte("not-json")}}
	_, err := lister.listPods(t.Context())
	require.Error(t, err)
}

func TestKubeletPodListerCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	lister := kubeletPodLister{client: fakeKubeletClient{body: mustMarshalPodList(t, api_v1.PodList{})}}
	_, err := lister.listPods(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

func TestNewKubeletPodListerEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/pods", r.URL.Path)
		assert.NoError(t, json.NewEncoder(w).Encode(api_v1.PodList{}))
	}))
	defer server.Close()

	lister, err := newKubeletPodLister(k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, KubeletConfig{
		Endpoint:          server.URL + "/pods",
		AllowInsecureHTTP: true,
	}, "ignored", zap.NewNop())
	require.NoError(t, err)
	_, err = lister.listPods(t.Context())
	require.NoError(t, err)

	_, err = newKubeletPodLister(k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, KubeletConfig{
		Endpoint: "http://node-a:10250",
	}, "ignored", zap.NewNop())
	require.ErrorContains(t, err, "kubelet.endpoint must use https unless allow_insecure_http is enabled")

	lister, err = newKubeletPodLister(k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, KubeletConfig{
		Endpoint:          "http://node-a:10250",
		AllowInsecureHTTP: true,
	}, "ignored", zap.NewNop())
	require.NoError(t, err)
	require.NotNil(t, lister)

	lister, err = newKubeletPodLister(k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, KubeletConfig{
		AllowInsecureHTTP: true,
	}, "node-a", zap.NewNop())
	require.NoError(t, err)
	require.NotNil(t, lister)

	_, err = newKubeletPodLister(k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, KubeletConfig{
		Endpoint:          "http://[::1",
		AllowInsecureHTTP: true,
	}, "ignored", zap.NewNop())
	require.Error(t, err)

	_, err = newKubeletPodLister(k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeKubeConfig}, KubeletConfig{
		Endpoint: "https://node-a:10250",
	}, "ignored", zap.NewNop())
	require.ErrorContains(t, err, "kubelet.endpoint must be a node name when auth_type is kubeConfig")
}

var _ sharedkubelet.ContextClient = fakeKubeletClient{}

type fakeKubeletClient struct {
	body []byte
	err  error
	seen chan context.Context
}

func (f fakeKubeletClient) Get(string) ([]byte, error) {
	return f.body, f.err
}

func (f fakeKubeletClient) GetWithContext(ctx context.Context, _ string) ([]byte, error) {
	if f.seen != nil {
		f.seen <- ctx
	}
	return f.body, f.err
}

type fakeLegacyKubeletClient struct {
	body []byte
}

func (f fakeLegacyKubeletClient) Get(string) ([]byte, error) {
	return f.body, nil
}

func TestKubeletPodListerAppliesRequestTimeout(t *testing.T) {
	seen := make(chan context.Context, 1)
	lister := kubeletPodLister{
		client:         fakeKubeletClient{body: mustMarshalPodList(t, api_v1.PodList{}), seen: seen},
		requestTimeout: time.Minute,
	}
	_, err := lister.listPods(t.Context())
	require.NoError(t, err)
	ctx := <-seen
	deadline, ok := ctx.Deadline()
	require.True(t, ok, "request context must carry the request timeout deadline")
	assert.WithinDuration(t, time.Now().Add(time.Minute), deadline, 10*time.Second)
}

func TestKubeletPodListerNoTimeoutWithoutConfig(t *testing.T) {
	seen := make(chan context.Context, 1)
	lister := kubeletPodLister{client: fakeKubeletClient{body: mustMarshalPodList(t, api_v1.PodList{}), seen: seen}}
	_, err := lister.listPods(t.Context())
	require.NoError(t, err)
	_, ok := (<-seen).Deadline()
	assert.False(t, ok)
}

func TestKubeletPodListerFallsBackToLegacyClient(t *testing.T) {
	lister := kubeletPodLister{client: fakeLegacyKubeletClient{body: mustMarshalPodList(t, api_v1.PodList{Items: []api_v1.Pod{
		kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil),
	}})}}
	pods, err := lister.listPods(t.Context())
	require.NoError(t, err)
	require.Len(t, pods.Items, 1)
}

func TestKubeletPodListerTimeoutInterruptsStalledKubelet(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// Accept the connection and stall until the client gives up.
		<-r.Context().Done()
	}))
	defer server.Close()

	lister, err := newKubeletPodLister(k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, KubeletConfig{
		Endpoint:          server.URL,
		AllowInsecureHTTP: true,
		RequestTimeout:    100 * time.Millisecond,
	}, "ignored", zap.NewNop())
	require.NoError(t, err)

	start := time.Now()
	_, err = lister.listPods(t.Context())
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestKubeletPodListerStopInterruptsStalledKubelet(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	lister, err := newKubeletPodLister(k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone}, KubeletConfig{
		Endpoint:          server.URL,
		AllowInsecureHTTP: true,
		RequestTimeout:    time.Hour,
	}, "ignored", zap.NewNop())
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, listErr := lister.listPods(ctx)
		done <- listErr
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case listErr := <-done:
		require.ErrorIs(t, listErr, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("listPods did not return after context cancellation")
	}
}

func TestPodFieldsSetMatchesAPIServerSelectableFields(t *testing.T) {
	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	pod.Spec.RestartPolicy = api_v1.RestartPolicyNever
	pod.Spec.SchedulerName = "custom-scheduler"
	pod.Spec.ServiceAccountName = "otel-sa"
	pod.Spec.HostNetwork = true
	pod.Status.PodIPs = []api_v1.PodIP{{IP: "10.0.0.1"}, {IP: "fd00::1"}}
	pod.Status.NominatedNodeName = "node-b"

	assert.Equal(t, fields.Set{
		"metadata.name":            "pod-a",
		"metadata.namespace":       "ns-a",
		"spec.nodeName":            "node-a",
		"spec.restartPolicy":       "Never",
		"spec.schedulerName":       "custom-scheduler",
		"spec.serviceAccountName":  "otel-sa",
		"spec.hostNetwork":         "true",
		"status.phase":             "Running",
		"status.podIP":             "10.0.0.1",
		"status.nominatedNodeName": "node-b",
	}, podFieldsSet(&pod))

	legacy := kubeletTestPod("uid-b", "pod-b", "ns-a", "node-a", "10.0.0.2", nil)
	assert.Equal(t, "10.0.0.2", podFieldsSet(&legacy)["status.podIP"])
	assert.Equal(t, "false", podFieldsSet(&legacy)["spec.hostNetwork"])
}

func TestReconcileKubeletPodsFiltersOnExtendedFields(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{
		Fields: []FieldFilter{
			{Key: "spec.serviceAccountName", Value: "otel-sa", Op: selection.Equals},
			{Key: "spec.hostNetwork", Value: "true", Op: selection.NotEquals},
		},
	})
	c.kubeletPods = map[string]*api_v1.Pod{}

	match := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	match.Spec.ServiceAccountName = "otel-sa"
	otherSA := kubeletTestPod("uid-b", "pod-b", "ns-a", "node-a", "10.0.0.2", nil)
	otherSA.Spec.ServiceAccountName = "default"
	hostNet := kubeletTestPod("uid-c", "pod-c", "ns-a", "node-a", "10.0.0.3", nil)
	hostNet.Spec.ServiceAccountName = "otel-sa"
	hostNet.Spec.HostNetwork = true

	c.reconcileKubeletPods([]api_v1.Pod{match, otherSA, hostNet})

	assert.Len(t, c.kubeletPods, 1)
	_, ok := c.GetPod(newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-a"))
	assert.True(t, ok)
}

func TestHandlePodUpdateConcurrentWithDeleteLoop(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.kubeletPods = map[string]*api_v1.Pod{}
	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	c.handlePodAdd(&pod)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 200 {
			c.handlePodUpdate(nil, &pod)
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			c.forgetPod(&pod)
			c.deleteLoopProcessing(0)
			c.handlePodAdd(&pod)
		}
	}()
	wg.Wait()
}

func mustMarshalPodList(t *testing.T, pods api_v1.PodList) []byte {
	t.Helper()
	body, err := json.Marshal(pods)
	require.NoError(t, err)
	return body
}

func TestStartWaitsForKubeletPods(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.kubelet = KubeletConfig{Enabled: true, PollInterval: time.Hour}
	c.waitForMetadata = true
	c.waitForMetadataTimeout = time.Second
	c.kubeletPods = map[string]*api_v1.Pod{}
	c.kubeletPodLister = fakePodLister{pods: &api_v1.PodList{Items: []api_v1.Pod{
		kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil),
	}}}
	defer c.Stop()

	require.NoError(t, c.Start())
	_, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	assert.True(t, ok)
}

func TestStartDoesNotBlockPodsOnHPAInformerSync(t *testing.T) {
	neverSyncedHPAInformer := func() cache.SharedInformer {
		return &neverSyncedFakeClient{NewFakeInformer(fake.NewClientset(), "", nil, nil)}
	}

	t.Run("kubelet polling", func(t *testing.T) {
		c, _ := newTestClientWithRulesAndFilters(t, Filters{})
		c.kubelet = KubeletConfig{Enabled: true, PollInterval: time.Hour}
		c.hpaInformer = neverSyncedHPAInformer()
		c.kubeletPods = map[string]*api_v1.Pod{}
		c.kubeletPodLister = fakePodLister{pods: &api_v1.PodList{Items: []api_v1.Pod{
			kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil),
		}}}
		defer c.Stop()

		require.NoError(t, c.Start())
		assert.Eventually(t, func() bool {
			_, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
			return ok
		}, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("wait_for_metadata waits for HPA informer", func(t *testing.T) {
		c, _ := newTestClientWithRulesAndFilters(t, Filters{})
		c.waitForMetadata = true
		c.waitForMetadataTimeout = 200 * time.Millisecond
		c.hpaInformer = neverSyncedHPAInformer()
		defer c.Stop()

		require.EqualError(t, c.Start(), "failed to wait for caches to sync")
	})
}

func TestKubeletPodStartTimeUsesStatusStartTime(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{
		PodName:   true,
		StartTime: true,
	}
	c.kubeletPods = map[string]*api_v1.Pod{}

	// Static pods listed from kubelet carry no metadata.creationTimestamp.
	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	require.True(t, pod.CreationTimestamp.IsZero())
	c.reconcileKubeletPods([]api_v1.Pod{pod})

	got, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	require.True(t, ok)
	require.NotNil(t, pod.Status.StartTime)
	want, err := pod.Status.StartTime.MarshalText()
	require.NoError(t, err)
	assert.Equal(t, string(want), got.Attributes["k8s.pod.start_time"])
}

func TestKubeletPodStartTimePrefersCreationTimestamp(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{StartTime: true}
	c.kubeletPods = map[string]*api_v1.Pod{}

	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	created := meta_v1.NewTime(time.Unix(100, 0))
	pod.CreationTimestamp = created
	c.reconcileKubeletPods([]api_v1.Pod{pod})

	got, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	require.True(t, ok)
	want, err := created.MarshalText()
	require.NoError(t, err)
	assert.Equal(t, string(want), got.Attributes["k8s.pod.start_time"])
}

func TestInformerPodStartTimeDoesNotFallBackToStatusStartTime(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{StartTime: true}

	// Default (informer) behavior is unchanged: no creationTimestamp means no k8s.pod.start_time.
	pod := kubeletTestPod("uid-a", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	c.handlePodAdd(&pod)

	got, ok := c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	require.True(t, ok)
	_, hasStartTime := got.Attributes["k8s.pod.start_time"]
	assert.False(t, hasStartTime)
}

func kubeletTestPod(uid, name, namespace, node, ip string, labels map[string]string) api_v1.Pod {
	startTime := meta_v1.NewTime(time.Unix(1, 0))
	return api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			UID:       types.UID(uid),
			Labels:    labels,
		},
		Spec: api_v1.PodSpec{NodeName: node},
		Status: api_v1.PodStatus{
			PodIP:     ip,
			Phase:     api_v1.PodRunning,
			StartTime: &startTime,
		},
	}
}

func TestPodIgnorePatterns(t *testing.T) {
	testCases := []struct {
		ignore bool
		pod    *api_v1.Pod
	}{
		{
			ignore: false,
			pod:    &api_v1.Pod{},
		}, {
			ignore: false,
			pod: &api_v1.Pod{
				Spec: api_v1.PodSpec{
					HostNetwork: true,
				},
			},
		}, {
			ignore: true,
			pod: &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Annotations: map[string]string{
						"opentelemetry.io/k8s-processor/ignore": "True ",
					},
				},
			},
		}, {
			ignore: true,
			pod: &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Annotations: map[string]string{
						"opentelemetry.io/k8s-processor/ignore": "true",
					},
				},
			},
		}, {
			ignore: false,
			pod: &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Annotations: map[string]string{
						"opentelemetry.io/k8s-processor/ignore": "false",
					},
				},
			},
		}, {
			ignore: false,
			pod: &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Annotations: map[string]string{
						"opentelemetry.io/k8s-processor/ignore": "",
					},
				},
			},
		}, {
			ignore: true,
			pod: &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Name: "jaeger-agent",
				},
			},
		}, {
			ignore: true,
			pod: &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Name: "jaeger-collector",
				},
			},
		}, {
			ignore: true,
			pod: &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Name: "jaeger-agent-b2zdv",
				},
			},
		}, {
			ignore: false,
			pod: &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Name: "test-pod-name",
				},
			},
		},
	}

	c, _ := newTestClient(t)
	for _, tc := range testCases {
		assert.Equal(t, tc.ignore, c.shouldIgnorePod(tc.pod))
	}
}

func Test_extractPodContainersAttributes(t *testing.T) {
	pod := api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "test-namespace",
		},
		Spec: api_v1.PodSpec{
			Containers: []api_v1.Container{
				{
					Name:  "container1",
					Image: "example.com:5000/test/image1:0.1.0",
				},
				{
					Name:  "container2",
					Image: "example.com:81/image2@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9",
				},
				{
					Name:  "container3",
					Image: "example-website.com/image3:1.0@sha256:4b0b1b6f6cdd3e5b9e55f74a1e8d19ed93a3f5a04c6b6c3c57c4e6d19f6b7c4d",
				},
			},
			InitContainers: []api_v1.Container{
				{
					Name:  "init_container",
					Image: "test/init-image",
				},
			},
		},
		Status: api_v1.PodStatus{
			ContainerStatuses: []api_v1.ContainerStatus{
				{
					Name:         "container1",
					ContainerID:  "docker://container1-id-123",
					ImageID:      "docker.io/otel/collector@sha256:55d008bc28344c3178645d40e7d07df30f9d90abe4b53c3fc4e5e9c0295533da",
					RestartCount: 0,
				},
				{
					Name:         "container2",
					ContainerID:  "docker://container2-id-456",
					ImageID:      "sha256:4b0b1b6f6cdd3e5b9e55f74a1e8d19ed93a3f5a04c6b6c3c57c4e6d19f6b7c4d",
					RestartCount: 2,
				},
				{
					Name:         "container3",
					ContainerID:  "docker://container3-id-abc",
					ImageID:      "docker.io/otel/collector:2.0.0@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9",
					RestartCount: 2,
				},
			},
			InitContainerStatuses: []api_v1.ContainerStatus{
				{
					Name:         "init_container",
					ContainerID:  "containerd://init-container-id-789",
					ImageID:      "ghcr.io/initimage1@sha256:42e8ba40f9f70d604684c3a2a0ed321206b7e2e3509fdb2c8836d34f2edfb57b",
					RestartCount: 0,
				},
			},
		},
	}
	tests := []struct {
		name          string
		rules         ExtractionRules
		pod           *api_v1.Pod
		want          PodContainers
		v0FeatureGate bool
	}{
		{
			name: "no-data",
			rules: ExtractionRules{
				ContainerImageName: true,
				ContainerImageTag:  true,
				ContainerID:        true,
			},
			pod:  &api_v1.Pod{},
			want: PodContainers{ByID: map[string]*Container{}, ByName: map[string]*Container{}},
		},
		{
			name:  "no-rules",
			rules: ExtractionRules{},
			pod:   &pod,
			want:  PodContainers{ByID: map[string]*Container{}, ByName: map[string]*Container{}},
		},
		{
			name: "automatic-container-level-attributes",
			rules: ExtractionRules{
				ServiceNamespace:  true,
				ServiceName:       true,
				ServiceVersion:    true,
				ServiceInstanceID: true,
			},
			pod: &pod,
			want: PodContainers{
				ByID: map[string]*Container{
					"container1-id-123":     {ServiceInstanceID: "test-namespace.test-pod.container1", ServiceVersion: "0.1.0"},
					"container2-id-456":     {ServiceInstanceID: "test-namespace.test-pod.container2", ServiceVersion: "sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9"},
					"container3-id-abc":     {ServiceInstanceID: "test-namespace.test-pod.container3", ServiceVersion: "1.0@sha256:4b0b1b6f6cdd3e5b9e55f74a1e8d19ed93a3f5a04c6b6c3c57c4e6d19f6b7c4d"},
					"init-container-id-789": {ServiceInstanceID: "test-namespace.test-pod.init_container"},
				},
				ByName: map[string]*Container{
					"container1":     {ServiceInstanceID: "test-namespace.test-pod.container1", ServiceVersion: "0.1.0"},
					"container2":     {ServiceInstanceID: "test-namespace.test-pod.container2", ServiceVersion: "sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9"},
					"container3":     {ServiceInstanceID: "test-namespace.test-pod.container3", ServiceVersion: "1.0@sha256:4b0b1b6f6cdd3e5b9e55f74a1e8d19ed93a3f5a04c6b6c3c57c4e6d19f6b7c4d"},
					"init_container": {ServiceInstanceID: "test-namespace.test-pod.init_container"},
				},
			},
		},
		{
			name: "image-name-only",
			rules: ExtractionRules{
				ContainerImageName: true,
			},
			pod: &pod,
			want: PodContainers{
				ByID: map[string]*Container{
					"container1-id-123":     {ImageName: "example.com:5000/test/image1"},
					"container2-id-456":     {ImageName: "example.com:81/image2"},
					"container3-id-abc":     {ImageName: "example-website.com/image3"},
					"init-container-id-789": {ImageName: "test/init-image"},
				},
				ByName: map[string]*Container{
					"container1":     {ImageName: "example.com:5000/test/image1"},
					"container2":     {ImageName: "example.com:81/image2"},
					"container3":     {ImageName: "example-website.com/image3"},
					"init_container": {ImageName: "test/init-image"},
				},
			},
		},
		{
			name: "no-image-tag-available",
			rules: ExtractionRules{
				ContainerImageName: true,
			},
			pod: &api_v1.Pod{
				Spec: api_v1.PodSpec{
					Containers: []api_v1.Container{
						{
							Name:  "test-container",
							Image: "test/image",
						},
					},
				},
			},
			want: PodContainers{
				ByID: map[string]*Container{},
				ByName: map[string]*Container{
					"test-container": {ImageName: "test/image"},
				},
			},
		},
		{
			name: "container-id-only",
			rules: ExtractionRules{
				ContainerID: true,
			},
			pod: &pod,
			want: PodContainers{
				ByID: map[string]*Container{
					"container1-id-123": {
						Statuses: map[int]ContainerStatus{
							0: {ContainerID: "container1-id-123"},
						},
					},
					"container2-id-456": {
						Statuses: map[int]ContainerStatus{
							2: {ContainerID: "container2-id-456"},
						},
					},
					"container3-id-abc": {
						Statuses: map[int]ContainerStatus{
							2: {ContainerID: "container3-id-abc"},
						},
					},
					"init-container-id-789": {
						Statuses: map[int]ContainerStatus{
							0: {ContainerID: "init-container-id-789"},
						},
					},
				},
				ByName: map[string]*Container{
					"container1": {
						Statuses: map[int]ContainerStatus{
							0: {ContainerID: "container1-id-123"},
						},
					},
					"container2": {
						Statuses: map[int]ContainerStatus{
							2: {ContainerID: "container2-id-456"},
						},
					},
					"container3": {
						Statuses: map[int]ContainerStatus{
							2: {ContainerID: "container3-id-abc"},
						},
					},
					"init_container": {
						Statuses: map[int]ContainerStatus{
							0: {ContainerID: "init-container-id-789"},
						},
					},
				},
			},
		},
		{
			name: "container-image-repo-digest-only",
			rules: ExtractionRules{
				ContainerImageRepoDigests: true,
			},
			pod: &pod,
			want: PodContainers{
				ByID: map[string]*Container{
					"container1-id-123": {
						Statuses: map[int]ContainerStatus{
							0: {ImageRepoDigest: "docker.io/otel/collector@sha256:55d008bc28344c3178645d40e7d07df30f9d90abe4b53c3fc4e5e9c0295533da"},
						},
					},
					"container2-id-456": {
						Statuses: map[int]ContainerStatus{
							2: {},
						},
					},
					"container3-id-abc": {
						Statuses: map[int]ContainerStatus{
							2: {ImageRepoDigest: "docker.io/otel/collector:2.0.0@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9"},
						},
					},
					"init-container-id-789": {
						Statuses: map[int]ContainerStatus{
							0: {ImageRepoDigest: "ghcr.io/initimage1@sha256:42e8ba40f9f70d604684c3a2a0ed321206b7e2e3509fdb2c8836d34f2edfb57b"},
						},
					},
				},
				ByName: map[string]*Container{
					"container1": {
						Statuses: map[int]ContainerStatus{
							0: {ImageRepoDigest: "docker.io/otel/collector@sha256:55d008bc28344c3178645d40e7d07df30f9d90abe4b53c3fc4e5e9c0295533da"},
						},
					},
					"container2": {
						Statuses: map[int]ContainerStatus{
							2: {},
						},
					},
					"container3": {
						Statuses: map[int]ContainerStatus{
							2: {ImageRepoDigest: "docker.io/otel/collector:2.0.0@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9"},
						},
					},
					"init_container": {
						Statuses: map[int]ContainerStatus{
							0: {ImageRepoDigest: "ghcr.io/initimage1@sha256:42e8ba40f9f70d604684c3a2a0ed321206b7e2e3509fdb2c8836d34f2edfb57b"},
						},
					},
				},
			},
		},
		{
			name: "all-container-attributes",
			rules: ExtractionRules{
				ContainerImageName:        true,
				ContainerImageTag:         true,
				ContainerID:               true,
				ContainerImageRepoDigests: true,
			},
			pod:           &pod,
			v0FeatureGate: true,
			want: PodContainers{
				ByID: map[string]*Container{
					"container1-id-123": {
						ImageName: "example.com:5000/test/image1",
						ImageTag:  "0.1.0",
						Statuses: map[int]ContainerStatus{
							0: {ContainerID: "container1-id-123", ImageRepoDigest: "docker.io/otel/collector@sha256:55d008bc28344c3178645d40e7d07df30f9d90abe4b53c3fc4e5e9c0295533da"},
						},
					},
					"container2-id-456": {
						ImageName: "example.com:81/image2",
						ImageTag:  "latest",
						Statuses: map[int]ContainerStatus{
							2: {ContainerID: "container2-id-456"},
						},
					},
					"container3-id-abc": {
						ImageName: "example-website.com/image3",
						ImageTag:  "1.0",
						Statuses: map[int]ContainerStatus{
							2: {ContainerID: "container3-id-abc", ImageRepoDigest: "docker.io/otel/collector:2.0.0@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9"},
						},
					},
					"init-container-id-789": {
						ImageName: "test/init-image",
						ImageTag:  "latest",
						Statuses: map[int]ContainerStatus{
							0: {ContainerID: "init-container-id-789", ImageRepoDigest: "ghcr.io/initimage1@sha256:42e8ba40f9f70d604684c3a2a0ed321206b7e2e3509fdb2c8836d34f2edfb57b"},
						},
					},
				},
				ByName: map[string]*Container{
					"container1": {
						ImageName: "example.com:5000/test/image1",
						ImageTag:  "0.1.0",
						Statuses: map[int]ContainerStatus{
							0: {ContainerID: "container1-id-123", ImageRepoDigest: "docker.io/otel/collector@sha256:55d008bc28344c3178645d40e7d07df30f9d90abe4b53c3fc4e5e9c0295533da"},
						},
					},
					"container2": {
						ImageName: "example.com:81/image2",
						ImageTag:  "latest",
						Statuses: map[int]ContainerStatus{
							2: {ContainerID: "container2-id-456"},
						},
					},
					"container3": {
						ImageName: "example-website.com/image3",
						ImageTag:  "1.0",
						Statuses: map[int]ContainerStatus{
							2: {ContainerID: "container3-id-abc", ImageRepoDigest: "docker.io/otel/collector:2.0.0@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9"},
						},
					},
					"init_container": {
						ImageName: "test/init-image",
						ImageTag:  "latest",
						Statuses: map[int]ContainerStatus{
							0: {ContainerID: "init-container-id-789", ImageRepoDigest: "ghcr.io/initimage1@sha256:42e8ba40f9f70d604684c3a2a0ed321206b7e2e3509fdb2c8836d34f2edfb57b"},
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.v0FeatureGate {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), false))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
				defer func() {
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
					require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
				}()
			}
			c := WatchClient{Rules: tt.rules}
			// manually call the data removal function here
			// normally the informer does this, but fully emulating the informer in this test is annoying
			transformedPod := removeUnnecessaryPodData(tt.pod, c.Rules)
			assert.Equal(t, tt.want, c.extractPodContainersAttributes(transformedPod))
		})
	}
}

func Test_extractPodContainersAttributes_WithFeatureGates(t *testing.T) {
	pod := api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "test-namespace",
		},
		Spec: api_v1.PodSpec{
			Containers: []api_v1.Container{
				{
					Name:  "container1",
					Image: "example.com:5000/test/image1:0.1.0",
				},
				{
					Name:  "container2",
					Image: "example.com:81/image2@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9",
				},
				{
					Name:  "container3",
					Image: "example-website.com/image3:1.0@sha256:4b0b1b6f6cdd3e5b9e55f74a1e8d19ed93a3f5a04c6b6c3c57c4e6d19f6b7c4d",
				},
			},
			InitContainers: []api_v1.Container{
				{
					Name:  "init_container",
					Image: "test/init-image",
				},
			},
		},
		Status: api_v1.PodStatus{
			ContainerStatuses: []api_v1.ContainerStatus{
				{
					Name:         "container1",
					ContainerID:  "containerd://container1-id-123",
					ImageID:      "docker.io/otel/collector@sha256:55d008bc28344c3178645d40e7d07df30f9d90abe4b53c3fc4e5e9c0295533da",
					RestartCount: 0,
				},
				{
					Name:         "container2",
					ContainerID:  "containerd://container2-id-456",
					RestartCount: 2,
				},
				{
					Name:         "container3",
					ContainerID:  "containerd://container3-id-abc",
					ImageID:      "docker.io/otel/collector:2.0.0@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9",
					RestartCount: 2,
				},
			},
			InitContainerStatuses: []api_v1.ContainerStatus{
				{
					Name:         "init_container",
					ContainerID:  "containerd://init-container-id-789",
					ImageID:      "ghcr.io/initimage1@sha256:42e8ba40f9f70d604684c3a2a0ed321206b7e2e3509fdb2c8836d34f2edfb57b",
					RestartCount: 0,
				},
			},
		},
	}
	tests := []struct {
		name  string
		rules ExtractionRules
		want  PodContainers
	}{
		{
			name: "container-image-tags-stable-enabled",
			rules: ExtractionRules{
				ContainerImageTags: true,
			},
			want: PodContainers{
				ByID: map[string]*Container{
					"container1-id-123": {
						ImageTags: []string{"0.1.0"},
					},
					"container2-id-456": {
						ImageTags: []string{"latest"},
					},
					"container3-id-abc": {
						ImageTags: []string{"1.0"},
					},
					"init-container-id-789": {
						ImageTags: []string{"latest"},
					},
				},
				ByName: map[string]*Container{
					"container1": {
						ImageTags: []string{"0.1.0"},
					},
					"container2": {
						ImageTags: []string{"latest"},
					},
					"container3": {
						ImageTags: []string{"1.0"},
					},
					"init_container": {
						ImageTags: []string{"latest"},
					},
				},
			},
		},
		{
			name: "container-image-tag-and-tags-both-stable-enabled",
			rules: ExtractionRules{
				ContainerImageTag:  true,
				ContainerImageTags: true,
			},
			want: PodContainers{
				ByID: map[string]*Container{
					"container1-id-123": {
						ImageTag:  "0.1.0",
						ImageTags: []string{"0.1.0"},
					},
					"container2-id-456": {
						ImageTag:  "latest",
						ImageTags: []string{"latest"},
					},
					"container3-id-abc": {
						ImageTag:  "1.0",
						ImageTags: []string{"1.0"},
					},
					"init-container-id-789": {
						ImageTag:  "latest",
						ImageTags: []string{"latest"},
					},
				},
				ByName: map[string]*Container{
					"container1": {
						ImageTag:  "0.1.0",
						ImageTags: []string{"0.1.0"},
					},
					"container2": {
						ImageTag:  "latest",
						ImageTags: []string{"latest"},
					},
					"container3": {
						ImageTag:  "1.0",
						ImageTags: []string{"1.0"},
					},
					"init_container": {
						ImageTag:  "latest",
						ImageTags: []string{"latest"},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
			defer func() {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
			}()

			c := WatchClient{Rules: tt.rules}
			transformedPod := removeUnnecessaryPodData(&pod, c.Rules)
			assert.Equal(t, tt.want, c.extractPodContainersAttributes(transformedPod))
		})
	}
}

func Test_extractPodContainersAttributes_NoTag(t *testing.T) {
	pod := api_v1.Pod{
		Spec: api_v1.PodSpec{
			Containers: []api_v1.Container{
				{
					Name:  "test-container",
					Image: "test/image",
				},
			},
		},
	}
	tests := []struct {
		name  string
		rules ExtractionRules
		want  PodContainers
	}{
		{
			name: "container-image-tags-no-tag",
			rules: ExtractionRules{
				ContainerImageTags: true,
			},
			want: PodContainers{
				ByID: map[string]*Container{},
				ByName: map[string]*Container{
					"test-container": {
						ImageTags: []string{"latest"}, // default tag when none specified
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
			defer func() {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
			}()

			c := WatchClient{Rules: tt.rules}
			transformedPod := removeUnnecessaryPodData(&pod, c.Rules)
			assert.Equal(t, tt.want, c.extractPodContainersAttributes(transformedPod))
		})
	}
}

func Test_extractPodContainersAttributes_FeatureGates(t *testing.T) {
	pod := api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "test-namespace",
		},
		Spec: api_v1.PodSpec{
			Containers: []api_v1.Container{
				{
					Name:  "container1",
					Image: "example.com:5000/test/image1:0.1.0",
				},
				{
					Name:  "container2",
					Image: "example.com:81/image2@sha256:430ac608abaa332de4ce45d68534447c7a206edc5e98aaff9923ecc12f8a80d9",
				},
			},
		},
		Status: api_v1.PodStatus{
			ContainerStatuses: []api_v1.ContainerStatus{
				{
					Name:         "container1",
					ContainerID:  "containerd://container1-id-123",
					RestartCount: 0,
				},
				{
					Name:         "container2",
					ContainerID:  "containerd://container2-id-456",
					RestartCount: 2,
				},
			},
		},
	}

	tests := []struct {
		name               string
		rules              ExtractionRules
		enableStable       bool
		disableLegacy      bool
		wantImageTag       bool
		wantImageTags      bool
		expectedContainer1 *Container
		expectedContainer2 *Container
	}{
		{
			name: "legacy-only",
			rules: ExtractionRules{
				ContainerImageTag:  true,
				ContainerImageTags: true,
			},
			enableStable:  false,
			disableLegacy: false,
			wantImageTag:  true,
			wantImageTags: false,
			expectedContainer1: &Container{
				ImageTag: "0.1.0",
			},
			expectedContainer2: &Container{
				ImageTag: "latest",
			},
		},
		{
			name: "stable-only",
			rules: ExtractionRules{
				ContainerImageTag:  true,
				ContainerImageTags: true,
			},
			enableStable:  true,
			disableLegacy: true,
			wantImageTag:  false,
			wantImageTags: true,
			expectedContainer1: &Container{
				ImageTags: []string{"0.1.0"},
			},
			expectedContainer2: &Container{
				ImageTags: []string{"latest"},
			},
		},
		{
			name: "both-legacy-and-stable",
			rules: ExtractionRules{
				ContainerImageTag:  true,
				ContainerImageTags: true,
			},
			enableStable:  true,
			disableLegacy: false,
			wantImageTag:  true,
			wantImageTags: true,
			expectedContainer1: &Container{
				ImageTag:  "0.1.0",
				ImageTags: []string{"0.1.0"},
			},
			expectedContainer2: &Container{
				ImageTag:  "latest",
				ImageTags: []string{"latest"},
			},
		},
		{
			name: "only-imagetag-rule-stable",
			rules: ExtractionRules{
				ContainerImageTag: true,
			},
			enableStable:       true,
			disableLegacy:      true,
			wantImageTag:       false,
			wantImageTags:      false,
			expectedContainer1: &Container{},
			expectedContainer2: &Container{},
		},
		{
			name: "only-imagetags-rule-legacy",
			rules: ExtractionRules{
				ContainerImageTags: true,
			},
			enableStable:       false,
			disableLegacy:      false,
			wantImageTag:       false,
			wantImageTags:      false,
			expectedContainer1: &Container{},
			expectedContainer2: &Container{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), tt.enableStable))
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), tt.disableLegacy))
			defer func() {
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
				require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
			}()

			c := WatchClient{Rules: tt.rules}
			transformedPod := removeUnnecessaryPodData(&pod, c.Rules)
			got := c.extractPodContainersAttributes(transformedPod)

			// Check container1
			assert.NotNil(t, got.ByName["container1"])
			if tt.wantImageTag {
				assert.Equal(t, tt.expectedContainer1.ImageTag, got.ByName["container1"].ImageTag)
			} else {
				assert.Empty(t, got.ByName["container1"].ImageTag)
			}
			if tt.wantImageTags {
				assert.Equal(t, tt.expectedContainer1.ImageTags, got.ByName["container1"].ImageTags)
			} else {
				assert.Nil(t, got.ByName["container1"].ImageTags)
			}

			// Check container2
			assert.NotNil(t, got.ByName["container2"])
			if tt.wantImageTag {
				assert.Equal(t, tt.expectedContainer2.ImageTag, got.ByName["container2"].ImageTag)
			} else {
				assert.Empty(t, got.ByName["container2"].ImageTag)
			}
			if tt.wantImageTags {
				assert.Equal(t, tt.expectedContainer2.ImageTags, got.ByName["container2"].ImageTags)
			} else {
				assert.Nil(t, got.ByName["container2"].ImageTags)
			}
		})
	}
}

func Test_extractField(t *testing.T) {
	type args struct {
		v string
		r FieldExtractionRule
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			"no-regex",
			args{
				"str",
				FieldExtractionRule{Regex: nil},
			},
			"str",
		},
		{
			"basic",
			args{
				"str",
				FieldExtractionRule{Regex: regexp.MustCompile("field=(?P<value>.+)")},
			},
			"",
		},
		{
			"basic",
			args{
				"field=val1",
				FieldExtractionRule{Regex: regexp.MustCompile("field=(?P<value>.+)")},
			},
			"val1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.args.r.extractField(tt.args.v), "extractField()")
		})
	}
}

func TestErrorSelectorsFromFilters(t *testing.T) {
	tests := []struct {
		name    string
		filters Filters
		wantErr bool
	}{
		{
			name: "label/invalid-op",
			filters: Filters{
				Labels: []LabelFilter{{Op: "invalid-op"}},
			},
			wantErr: true,
		},
		{
			name: "label/equals",
			filters: Filters{
				Labels: []LabelFilter{{Key: "app", Op: selection.Equals, Value: "test"}},
			},
		},
		{
			name: "label/not-equals",
			filters: Filters{
				Labels: []LabelFilter{{Key: "app", Op: selection.NotEquals, Value: "test"}},
			},
		},
		{
			name: "label/exists",
			filters: Filters{
				Labels: []LabelFilter{{Key: "app", Op: selection.Exists}},
			},
		},
		{
			name: "label/does-not-exist",
			filters: Filters{
				Labels: []LabelFilter{{Key: "app", Op: selection.DoesNotExist}},
			},
		},
		{
			name: "label/in",
			filters: Filters{
				Labels: []LabelFilter{{Key: "app", Op: selection.In}},
			},
			wantErr: true,
		},
		{
			name: "label/not-in",
			filters: Filters{
				Labels: []LabelFilter{{Key: "app", Op: selection.NotIn}},
			},
			wantErr: true,
		},
		{
			name: "fields/invalid-op",
			filters: Filters{
				Fields: []FieldFilter{{Op: selection.Exists}},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := selectorsFromFilters(tt.filters)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestExtractNamespaceLabelsAnnotations(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	testCases := []struct {
		name                   string
		shouldExtractNamespace bool
		rules                  ExtractionRules
	}{
		{
			name:                   "empty-rules",
			shouldExtractNamespace: false,
			rules:                  ExtractionRules{},
		}, {
			name:                   "pod-rules",
			shouldExtractNamespace: false,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					},
				},
			},
		}, {
			name:                   "namespace-rules-only-annotations",
			shouldExtractNamespace: true,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromNamespace,
					},
				},
			},
		}, {
			name:                   "namespace-rules-only-labels",
			shouldExtractNamespace: true,
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromNamespace,
					},
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			assert.Equal(t, tc.shouldExtractNamespace, c.extractNamespaceLabelsAnnotations())
		})
	}
}

func TestExtractDeploymentLabelsAnnotations(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	testCases := []struct {
		name                    string
		shouldExtractDeployment bool
		rules                   ExtractionRules
	}{
		{
			name:                    "empty-rules",
			shouldExtractDeployment: false,
			rules:                   ExtractionRules{},
		}, {
			name:                    "pod-rules",
			shouldExtractDeployment: false,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					},
				},
			},
		}, {
			name:                    "deployment-rules-only-annotations",
			shouldExtractDeployment: true,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromDeployment,
					},
				},
			},
		}, {
			name:                    "deployment-rules-only-labels",
			shouldExtractDeployment: true,
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromDeployment,
					},
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			assert.Equal(t, tc.shouldExtractDeployment, c.extractDeploymentLabelsAnnotations())
		})
	}
}

func TestExtractStatefulSetLabelsAnnotations(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	testCases := []struct {
		name                     string
		shouldExtractStatefulSet bool
		rules                    ExtractionRules
	}{
		{
			name:                     "empty-rules",
			shouldExtractStatefulSet: false,
			rules:                    ExtractionRules{},
		}, {
			name:                     "pod-rules",
			shouldExtractStatefulSet: false,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					},
				},
			},
		}, {
			name:                     "statefulset-rules-only-annotations",
			shouldExtractStatefulSet: true,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromStatefulSet,
					},
				},
			},
		}, {
			name:                     "statefulset-rules-only-labels",
			shouldExtractStatefulSet: true,
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromStatefulSet,
					},
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			assert.Equal(t, tc.shouldExtractStatefulSet, c.extractStatefulSetLabelsAnnotations())
		})
	}
}

func TestExtractDaemonSetLabelsAnnotations(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	testCases := []struct {
		name                   string
		shouldExtractDaemonSet bool
		rules                  ExtractionRules
	}{
		{
			name:                   "empty-rules",
			shouldExtractDaemonSet: false,
			rules:                  ExtractionRules{},
		}, {
			name:                   "pod-rules",
			shouldExtractDaemonSet: false,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					},
				},
			},
		}, {
			name:                   "daemonset-rules-only-annotations",
			shouldExtractDaemonSet: true,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromDaemonSet,
					},
				},
			},
		}, {
			name:                   "daemonset-rules-only-labels",
			shouldExtractDaemonSet: true,
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromDaemonSet,
					},
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			assert.Equal(t, tc.shouldExtractDaemonSet, c.extractDaemonSetLabelsAnnotations())
		})
	}
}

func TestExtractReplicaSetLabelsAnnotations(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	testCases := []struct {
		name                    string
		shouldExtractReplicaSet bool
		rules                   ExtractionRules
	}{
		{
			name:                    "empty-rules",
			shouldExtractReplicaSet: false,
			rules:                   ExtractionRules{},
		}, {
			name:                    "pod-rules",
			shouldExtractReplicaSet: false,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					},
				},
			},
		}, {
			name:                    "replicaset-rules-only-annotations",
			shouldExtractReplicaSet: true,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromReplicaSet,
					},
				},
			},
		}, {
			name:                    "replicaset-rules-only-labels",
			shouldExtractReplicaSet: true,
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromReplicaSet,
					},
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			assert.Equal(t, tc.shouldExtractReplicaSet, c.extractReplicaSetLabelsAnnotations())
		})
	}
}

func TestExtractJobLabelsAnnotations(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	testCases := []struct {
		name             string
		shouldExtractJob bool
		rules            ExtractionRules
	}{
		{
			name:             "empty-rules",
			shouldExtractJob: false,
			rules:            ExtractionRules{},
		}, {
			name:             "pod-rules",
			shouldExtractJob: false,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					},
				},
			},
		}, {
			name:             "job-rules-only-annotations",
			shouldExtractJob: true,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromJob,
					},
				},
			},
		}, {
			name:             "job-rules-only-labels",
			shouldExtractJob: true,
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromJob,
					},
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			assert.Equal(t, tc.shouldExtractJob, c.extractJobLabelsAnnotations())
		})
	}
}

func TestExtractCronJobLabelsAnnotations(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	testCases := []struct {
		name                 string
		shouldExtractCronJob bool
		rules                ExtractionRules
	}{
		{
			name:                 "empty-rules",
			shouldExtractCronJob: false,
			rules:                ExtractionRules{},
		}, {
			name:                 "pod-rules",
			shouldExtractCronJob: false,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					},
				},
			},
		}, {
			name:                 "cronjob-rules-only-annotations",
			shouldExtractCronJob: true,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromCronJob,
					},
				},
			},
		}, {
			name:                 "cronjob-rules-only-labels",
			shouldExtractCronJob: true,
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromCronJob,
					},
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			assert.Equal(t, tc.shouldExtractCronJob, c.extractCronJobLabelsAnnotations())
		})
	}
}

func TestExtractHPALabelsAnnotations(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	testCases := []struct {
		name             string
		shouldExtractHPA bool
		rules            ExtractionRules
	}{
		{
			name:             "empty-rules",
			shouldExtractHPA: false,
			rules:            ExtractionRules{},
		}, {
			name:             "pod-rules",
			shouldExtractHPA: false,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromPod,
					},
				},
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromPod,
					},
				},
			},
		}, {
			name:             "hpa-rules-only-annotations",
			shouldExtractHPA: true,
			rules: ExtractionRules{
				Annotations: []FieldExtractionRule{
					{
						Name: "a1",
						Key:  "annotation1",
						From: MetadataFromHPA,
					},
				},
			},
		}, {
			name:             "hpa-rules-only-labels",
			shouldExtractHPA: true,
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{
						Name: "l1",
						Key:  "label1",
						From: MetadataFromHPA,
					},
				},
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules
			assert.Equal(t, tc.shouldExtractHPA, c.extractHPALabelsAnnotations())
		})
	}
}

func newTestClientWithTelemetry(t *testing.T, set component.TelemetrySettings) *WatchClient {
	c, _ := newTestClientWithSettings(t, set, Filters{})
	return c
}

func newTestClientWithRulesAndFilters(t *testing.T, f Filters) (*WatchClient, *observer.ObservedLogs) {
	return newTestClientWithSettings(t, componenttest.NewNopTelemetrySettings(), f)
}

func newTestClientWithSettings(t *testing.T, set component.TelemetrySettings, f Filters) (*WatchClient, *observer.ObservedLogs) {
	observedLogger, logs := observer.New(zapcore.WarnLevel)
	set.Logger = zap.New(observedLogger)
	exclude := Excludes{
		Pods: []ExcludePods{
			{Name: regexp.MustCompile(`jaeger-agent`)},
			{Name: regexp.MustCompile(`jaeger-collector`)},
		},
	}
	associations := []Association{
		{
			Sources: []AssociationSource{
				{
					From: "connection",
				},
			},
		},
		{
			Sources: []AssociationSource{
				{
					From: "resource_attribute",
					Name: "k8s.pod.uid",
				},
			},
		},
	}
	factory := InformersFactoryList{
		newInformer:           NewFakeInformer,
		newNamespaceInformer:  NewFakeNamespaceInformer,
		newReplicaSetInformer: NewFakeReplicaSetInformer,
	}

	c, err := New(set, k8sconfig.APIConfig{}, ExtractionRules{}, f, associations, exclude, newFakeAPIClientset, factory, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{})
	require.NoError(t, err)
	return c.(*WatchClient), logs
}

func newTestClient(t *testing.T) (*WatchClient, *observer.ObservedLogs) {
	return newTestClientWithRulesAndFilters(t, Filters{})
}

type neverSyncedFakeClient struct {
	cache.SharedInformer
}

type neverSyncedResourceEventHandlerRegistration struct {
	cache.ResourceEventHandlerRegistration
}

func (*neverSyncedResourceEventHandlerRegistration) HasSynced() bool {
	return false
}

func (n *neverSyncedFakeClient) AddEventHandler(handler cache.ResourceEventHandler) (cache.ResourceEventHandlerRegistration, error) {
	delegate, err := n.SharedInformer.AddEventHandler(handler)
	if err != nil {
		return nil, err
	}
	return &neverSyncedResourceEventHandlerRegistration{ResourceEventHandlerRegistration: delegate}, nil
}

func TestWaitForMetadata(t *testing.T) {
	testCases := []struct {
		name             string
		informerProvider InformerProvider
		err              bool
	}{{
		name:             "no wait",
		informerProvider: NewFakeInformer,
		err:              false,
	}, {
		name: "wait but never synced",
		informerProvider: func(client kubernetes.Interface, namespace string, labelSelector labels.Selector, fieldSelector fields.Selector) cache.SharedInformer {
			return &neverSyncedFakeClient{NewFakeInformer(client, namespace, labelSelector, fieldSelector)}
		},
		err: true,
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{}, ExtractionRules{}, Filters{}, []Association{}, Excludes{}, newFakeAPIClientset, InformersFactoryList{newInformer: tc.informerProvider}, true, 1*time.Second, 0, 120*time.Second, KubeletConfig{})
			require.NoError(t, err)

			err = c.Start()
			if tc.err {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func Test_parseServiceVersionFromImage(t *testing.T) {
	tests := []struct {
		name  string
		image string
		want  string
	}{
		{
			name:  "no version",
			image: "img",
		},
		{
			name:  "with tag",
			image: "img:1",
			want:  "1",
		},
		{
			name:  "with tag and digest",
			image: "img:1@sha256:232a180dbcbcfa7250917507f3827d88a9ae89bb1cdd8fe3ac4db7b764ebb25a",
			want:  "1@sha256:232a180dbcbcfa7250917507f3827d88a9ae89bb1cdd8fe3ac4db7b764ebb25a",
		},
		{
			name:  "with digest",
			image: "img@sha256:232a180dbcbcfa7250917507f3827d88a9ae89bb1cdd8fe3ac4db7b764ebb25a",
			want:  "sha256:232a180dbcbcfa7250917507f3827d88a9ae89bb1cdd8fe3ac4db7b764ebb25a",
		},
		{
			name:  "with registry",
			image: "registry.io/img",
		},
		{
			name:  "with port",
			image: "registry.io:8080/img",
		},
		{
			name:  "latest",
			image: "img:latest",
			want:  "latest",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := parseServiceVersionFromImage(tt.image)
			// error is just for debugging
			assert.Equalf(t, tt.want, got, "parseServiceVersionFromImage(%v)", tt.image)
		})
	}
}

func TestGetIdentifiersFromAssoc(t *testing.T) {
	tests := map[string]struct {
		associations []Association
		pod          *Pod
		expected     []PodIdentifier
	}{
		"K8SPodUID": {
			associations: []Association{
				{
					Sources: []AssociationSource{
						{
							From: ResourceSource,
							Name: "k8s.pod.uid",
						},
					},
				},
			},
			pod: &Pod{
				PodUID: "myK8sPodUID",
			},
			expected: []PodIdentifier{
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "k8s.pod.uid"}, Value: "myK8sPodUID"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "k8s.pod.uid"}, Value: "myK8sPodUID"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
			},
		},
		"ContainerID": {
			associations: []Association{
				{
					Sources: []AssociationSource{
						{
							From: ResourceSource,
							Name: "container.id",
						},
					},
				},
			},
			pod: &Pod{
				PodUID: "myK8sPodUID",
				Containers: PodContainers{
					ByID: map[string]*Container{
						"id1": {
							Name: "id1",
						},
						"id2": {
							Name: "id2",
						},
					},
				},
			},
			expected: []PodIdentifier{
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "container.id"}, Value: "id1"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "container.id"}, Value: "id2"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "k8s.pod.uid"}, Value: "myK8sPodUID"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
			},
		},
		"multiple associations": {
			associations: []Association{
				{
					Sources: []AssociationSource{
						{
							From: ResourceSource,
							Name: "container.id",
						},
						{
							From: ConnectionSource,
						},
					},
				},
			},
			pod: &Pod{
				PodUID:  "myK8sPodUID",
				Address: "localhost",
				Containers: PodContainers{
					ByID: map[string]*Container{
						"id1": {
							Name: "id1",
						},
						"id2": {
							Name: "id2",
						},
					},
				},
			},
			expected: []PodIdentifier{
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "container.id"}, Value: "id1"},
					PodIdentifierAttribute{Source: AssociationSource{From: "connection", Name: ""}, Value: "localhost"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "container.id"}, Value: "id2"},
					PodIdentifierAttribute{Source: AssociationSource{From: "connection", Name: ""}, Value: "localhost"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "k8s.pod.uid"}, Value: "myK8sPodUID"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "connection", Name: ""}, Value: "localhost"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
				{
					PodIdentifierAttribute{Source: AssociationSource{From: "resource_attribute", Name: "k8s.pod.ip"}, Value: "localhost"},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
					PodIdentifierAttribute{Source: AssociationSource{From: "", Name: ""}, Value: ""},
				},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			wc, _ := newTestClient(t)
			wc.Associations = tc.associations
			actual := wc.getIdentifiersFromAssoc(tc.pod)
			assert.ElementsMatch(t, tc.expected, actual)
		})
	}
}

func TestCronJobExtractionRules_FromJobOwner(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	// Disable saving ip into k8s.pod.ip so attributes length assertions stay predictable
	c.Associations[0].Sources[0].Name = ""

	// Pod owned by a Job
	pod := &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:              "my-cronjob-27667920-pod",
			UID:               "pod-uid-1",
			Namespace:         "ns1",
			CreationTimestamp: meta_v1.Now(),
			OwnerReferences: []meta_v1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "Job",
					Name:       "my-cronjob-27667920",
					UID:        "job-uid-123",
				},
			},
		},
		Spec: api_v1.PodSpec{
			NodeName: "node1",
		},
		Status: api_v1.PodStatus{
			PodIP: "1.1.1.1",
		},
	}

	// The Job object the pod points to (we'll mutate OwnerReferences per test case)
	job := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "my-cronjob-27667920",
			Namespace: "ns1",
			UID:       "job-uid-123",
		},
	}

	isController := true
	isNotController := false

	testCases := []struct {
		name      string
		rules     ExtractionRules
		jobOwners []meta_v1.OwnerReference
		want      map[string]string
	}{
		{
			name:  "no-rules",
			rules: ExtractionRules{},
			jobOwners: []meta_v1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "my-cronjob",
					UID:        "cron-uid-999",
					Controller: &isController,
				},
			},
			want: map[string]string{},
		},
		{
			name: "cronjob-is-controller_emit_uid_only",
			rules: ExtractionRules{
				CronJobUID: true,
			},
			jobOwners: []meta_v1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "my-cronjob",
					UID:        "cron-uid-999",
					Controller: &isController,
				},
			},
			want: map[string]string{
				"k8s.cronjob.uid": "cron-uid-999",
			},
		},
		{
			name: "cronjob-is-controller_emit_name_and_uid",
			rules: ExtractionRules{
				CronJobName: true,
				CronJobUID:  true,
			},
			jobOwners: []meta_v1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "my-cronjob",
					UID:        "cron-uid-999",
					Controller: &isController,
				},
			},
			want: map[string]string{
				"k8s.cronjob.name": "my-cronjob",
				"k8s.cronjob.uid":  "cron-uid-999",
			},
		},
		{
			name: "cronjob-is-not-controller_do_not_emit",
			rules: ExtractionRules{
				CronJobName: true,
				CronJobUID:  true,
			},
			jobOwners: []meta_v1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "my-cronjob",
					UID:        "cron-uid-999",
					Controller: &isNotController,
				},
			},
			want: map[string]string{},
		},
		{
			name: "multiple_owners_only_controller_counts",
			rules: ExtractionRules{
				CronJobName: true,
				CronJobUID:  true,
			},
			jobOwners: []meta_v1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "cj-not-controller",
					UID:        "cron-uid-111",
					Controller: &isNotController,
				},
				{
					APIVersion: "batch/v1",
					Kind:       "CronJob",
					Name:       "cj-controller",
					UID:        "cron-uid-222",
					Controller: &isController,
				},
			},
			want: map[string]string{
				"k8s.cronjob.name": "cj-controller",
				"k8s.cronjob.uid":  "cron-uid-222",
			},
		},
		{
			name: "no_cronjob_owner",
			rules: ExtractionRules{
				CronJobName: true,
				CronJobUID:  true,
			},
			jobOwners: []meta_v1.OwnerReference{
				{
					APIVersion: "batch/v1",
					Kind:       "SomethingElse",
					Name:       "not-a-cronjob",
					UID:        "whatever",
					Controller: &isController,
				},
			},
			want: map[string]string{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c.Rules = tc.rules

			// Set owners on Job according to case
			job.OwnerReferences = tc.jobOwners

			// Emulate informer transforms (like other tests do)
			transformedPod := removeUnnecessaryPodData(pod, c.Rules)

			// Feed caches
			c.handleJobAdd(job)
			c.handlePodAdd(transformedPod)

			// Fetch enriched pod by connection id
			p, ok := c.GetPod(newPodIdentifier("connection", "", pod.Status.PodIP))
			require.True(t, ok)

			assert.Len(t, p.Attributes, len(tc.want))
			for k, v := range tc.want {
				got, ok := p.Attributes[k]
				assert.True(t, ok, "expected attribute %s", k)
				assert.Equal(t, v, got)
			}
		})
	}
}

func TestExtractCronJobNameFromJobOwner(t *testing.T) {
	c, _ := newTestClient(t)

	const jobName = "ab-12345678"
	const suffixMinutes int64 = 12345678
	ref := meta_v1.OwnerReference{Name: jobName}

	t.Run("match_when_pod_time_aligns_with_suffix", func(t *testing.T) {
		pod := &api_v1.Pod{
			ObjectMeta: meta_v1.ObjectMeta{
				CreationTimestamp: meta_v1.NewTime(time.Unix(suffixMinutes*60, 0)),
			},
		}
		assert.Equal(t, "ab", c.extractCronJobNameFromJobOwner(ref, pod))
	})

	t.Run("match_within_skew_boundary", func(t *testing.T) {
		pod := &api_v1.Pod{
			ObjectMeta: meta_v1.ObjectMeta{
				CreationTimestamp: meta_v1.NewTime(time.Unix((suffixMinutes+cronJobSuffixTimeSkewMinutes)*60, 0)),
			},
		}
		assert.Equal(t, "ab", c.extractCronJobNameFromJobOwner(ref, pod))
	})

	t.Run("no_match_beyond_skew", func(t *testing.T) {
		pod := &api_v1.Pod{
			ObjectMeta: meta_v1.ObjectMeta{
				CreationTimestamp: meta_v1.NewTime(time.Unix((suffixMinutes+cronJobSuffixTimeSkewMinutes+1)*60, 0)),
			},
		}
		assert.Empty(t, c.extractCronJobNameFromJobOwner(ref, pod))
	})

	t.Run("no_match_invalid_job_name_shape", func(t *testing.T) {
		pod := &api_v1.Pod{
			ObjectMeta: meta_v1.ObjectMeta{
				CreationTimestamp: meta_v1.NewTime(time.Unix(suffixMinutes*60, 0)),
			},
		}
		badRef := meta_v1.OwnerReference{Name: "notenoughdigits"}
		assert.Empty(t, c.extractCronJobNameFromJobOwner(badRef, pod))
	})
}

func TestExtractDeploymentNameFromReplicaSet(t *testing.T) {
	tests := []struct {
		name            string
		replicaSetName  string
		expected        string
		podTemplateHash string
	}{
		{
			name:            "valid replicaset name with pod template hash",
			replicaSetName:  "my-deployment-7b9f4c8d5e",
			expected:        "my-deployment",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "complex deployment name with dashes",
			replicaSetName:  "my-complex-deployment-name-7b9f4c8d5e",
			expected:        "my-complex-deployment-name",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "single word deployment",
			replicaSetName:  "nginx-7b9f4c8d5e",
			expected:        "nginx",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "replicaset name without valid pod template hash",
			replicaSetName:  "my-deployment-invalidhash",
			expected:        "",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "replicaset name with short hash",
			replicaSetName:  "my-deployment-7b9f4c",
			expected:        "",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "replicaset name with long hash",
			replicaSetName:  "my-deployment-7b9f4c8d5e123",
			expected:        "",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "replicaset name with uppercase in hash",
			replicaSetName:  "my-deployment-7B9F4C8D5E",
			expected:        "",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "replicaset name with special characters in hash",
			replicaSetName:  "my-deployment-7b9f4c8d5_",
			expected:        "",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "empty replicaset name",
			replicaSetName:  "",
			expected:        "",
			podTemplateHash: "",
		},
		{
			name:            "replicaset name without dashes",
			replicaSetName:  "deployment7b9f4c8d5e",
			expected:        "",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "replicaset name with only hash part",
			replicaSetName:  "7b9f4c8d5e",
			expected:        "",
			podTemplateHash: "7b9f4c8d5e",
		},
		{
			name:            "valid rs name but empty pod template hash",
			replicaSetName:  "my-deployment-7b9f4c8d5e",
			expected:        "",
			podTemplateHash: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractDeploymentNameFromReplicaSet(tt.replicaSetName, tt.podTemplateHash)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// trackableInformer is a mock informer that tracks if Run has been called.
type trackableInformer struct {
	cache.SharedInformer
	runCalled bool
	mutex     sync.Mutex
}

func (i *trackableInformer) Run(stopCh <-chan struct{}) {
	i.mutex.Lock()
	i.runCalled = true
	i.mutex.Unlock()
	i.SharedInformer.Run(stopCh)
}

func (i *trackableInformer) hasRun() bool {
	i.mutex.Lock()
	defer i.mutex.Unlock()
	return i.runCalled
}

func newTrackableInformer(client clientmeta.Interface, namespace string) cache.SharedInformer {
	return &trackableInformer{
		SharedInformer: NewFakeReplicaSetInformer(client, namespace),
	}
}

func TestReplicaSetInformerConditionalStart(t *testing.T) {
	tests := []struct {
		name      string
		rules     ExtractionRules
		expectRun bool
	}{
		{
			name:      "start informer if deployment UID is requested",
			rules:     ExtractionRules{DeploymentUID: true},
			expectRun: true,
		},
		{
			name:      "don't start informer if only deployment name is requested",
			rules:     ExtractionRules{DeploymentName: true},
			expectRun: false,
		},
		{
			name:      "start informer if deployment UID and name are requested",
			rules:     ExtractionRules{DeploymentName: true, DeploymentUID: true},
			expectRun: true,
		},
		{
			name: "start informer if deployment labels are extracted",
			rules: ExtractionRules{
				Labels: []FieldExtractionRule{
					{Name: "l1", Key: "app", From: MetadataFromDeployment},
				},
			},
			expectRun: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			factory := InformersFactoryList{
				newInformer:           NewFakeInformer,
				newNamespaceInformer:  NewFakeNamespaceInformer,
				newReplicaSetInformer: newTrackableInformer,
			}

			c, err := New(componenttest.NewNopTelemetrySettings(), k8sconfig.APIConfig{}, tt.rules, Filters{}, []Association{}, Excludes{}, newFakeAPIClientset, factory, false, 10*time.Second, 0, 120*time.Second, KubeletConfig{})
			require.NoError(t, err)
			wc := c.(*WatchClient)

			err = wc.Start()
			require.NoError(t, err)
			defer wc.Stop()

			// Allow time for the informer goroutine to start
			time.Sleep(100 * time.Millisecond)

			if tt.expectRun {
				require.NotNil(t, wc.replicasetInformer)
				informer := wc.replicasetInformer.(*trackableInformer)
				assert.True(t, informer.hasRun())
			} else {
				assert.Nil(t, wc.replicasetInformer)
			}
		})
	}
}

func TestDeploymentNameFromReplicaSetHeuristic(t *testing.T) {
	// Test deployment name extraction heuristic with extractPodAttributes

	tests := []struct {
		name                   string
		replicaSetInCache      bool
		deploymentInRS         bool
		replicaSetName         string
		expectedDeploymentName string
	}{
		{
			name:                   "replicaset not in cache",
			replicaSetInCache:      false,
			deploymentInRS:         true,
			replicaSetName:         "my-deployment-7b9f4c8d5e",
			expectedDeploymentName: "my-deployment",
		},
		{
			name:                   "replicaset in cache but no deployment",
			replicaSetInCache:      true,
			deploymentInRS:         false,
			replicaSetName:         "my-deployment-7b9f4c8d5e",
			expectedDeploymentName: "",
		},
		{
			name:                   "replicaset in cache with deployment (should prefer informer)",
			replicaSetInCache:      true,
			deploymentInRS:         true,
			replicaSetName:         "my-deployment-7b9f4c8d5e",
			expectedDeploymentName: "real-deployment-name",
		},
		{
			name:                   "invalid replicaset name",
			replicaSetInCache:      false,
			deploymentInRS:         false,
			replicaSetName:         "invalid-name",
			expectedDeploymentName: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClientWithRulesAndFilters(t, Filters{})
			c.Rules.DeploymentName = true

			// Create a replicaset if needed
			if tt.replicaSetInCache {
				replicaset := &meta_v1.PartialObjectMetadata{
					ObjectMeta: meta_v1.ObjectMeta{
						Name:      tt.replicaSetName,
						Namespace: "default",
						UID:       "rs-uid-123",
					},
				}

				if tt.deploymentInRS {
					isController := true
					replicaset.OwnerReferences = []meta_v1.OwnerReference{
						{
							Kind:       "Deployment",
							Name:       "real-deployment-name",
							UID:        "deploy-uid-123",
							Controller: &isController,
						},
					}
				}

				c.handleReplicaSetAdd(replicaset)
			}

			// Create a pod with replicaset owner reference
			pod := &api_v1.Pod{
				ObjectMeta: meta_v1.ObjectMeta{
					Name:      "test-pod",
					Namespace: "default",
					UID:       "pod-uid-123",
					OwnerReferences: []meta_v1.OwnerReference{
						{
							Kind: "ReplicaSet",
							Name: tt.replicaSetName,
							UID:  "rs-uid-123",
						},
					},
				},
				Status: api_v1.PodStatus{
					PodIP: "1.2.3.4",
				},
			}
			if tt.deploymentInRS {
				// Pod template hash only exists if the pod is managed by a deployment
				pod.Labels = map[string]string{
					"pod-template-hash": "7b9f4c8d5e",
				}
			}

			// Extract attributes
			attributes := c.extractPodAttributes(pod)

			// Check the result
			if tt.expectedDeploymentName != "" {
				deploymentName, exists := attributes["k8s.deployment.name"]
				assert.True(t, exists, "Expected deployment name to be extracted")
				assert.Equal(t, tt.expectedDeploymentName, deploymentName)
			} else {
				_, exists := attributes["k8s.deployment.name"]
				assert.False(t, exists, "Expected no deployment name to be extracted, got: %s", attributes["k8s.deployment.name"])
			}
		})
	}
}

func TestHandleDeploymentUpdate(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{
		DeploymentName: true,
	}

	deployment := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-deployment",
			Namespace: "default",
			UID:       "deployment-uid-123",
		},
	}

	// Add initial deployment
	c.handleDeploymentAdd(deployment)
	assert.Len(t, c.Deployments, 1)

	// Update deployment
	updatedDeployment := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-deployment-updated",
			Namespace: "default",
			UID:       "deployment-uid-123",
		},
	}
	c.handleDeploymentUpdate(deployment, updatedDeployment)

	// Verify update
	d, ok := c.GetDeployment(string(updatedDeployment.UID))
	require.True(t, ok)
	assert.Equal(t, "test-deployment-updated", d.Name)
}

func TestHandleDeploymentDelete(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	deployment := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-deployment",
			Namespace: "default",
			UID:       "deployment-uid-123",
		},
	}

	// Add deployment
	c.handleDeploymentAdd(deployment)
	assert.Len(t, c.Deployments, 1)

	// Delete deployment
	c.handleDeploymentDelete(deployment)

	// Verify deletion
	_, ok := c.GetDeployment(string(deployment.UID))
	assert.False(t, ok)
	assert.Empty(t, c.Deployments)
}

func TestHandleStatefulSetUpdate(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{
		StatefulSetName: true,
	}

	statefulset := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-statefulset",
			Namespace: "default",
			UID:       "statefulset-uid-123",
		},
	}

	// Add initial statefulset
	c.handleStatefulSetAdd(statefulset)
	assert.Len(t, c.StatefulSets, 1)

	// Update statefulset
	updatedStatefulSet := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-statefulset-updated",
			Namespace: "default",
			UID:       "statefulset-uid-123",
		},
	}
	c.handleStatefulSetUpdate(statefulset, updatedStatefulSet)

	// Verify update
	s, ok := c.GetStatefulSet(string(updatedStatefulSet.UID))
	require.True(t, ok)
	assert.Equal(t, "test-statefulset-updated", s.Name)
}

func TestHandleStatefulSetDelete(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	statefulset := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-statefulset",
			Namespace: "default",
			UID:       "statefulset-uid-123",
		},
	}

	// Add statefulset
	c.handleStatefulSetAdd(statefulset)
	assert.Len(t, c.StatefulSets, 1)

	// Delete statefulset
	c.handleStatefulSetDelete(statefulset)

	// Verify deletion
	_, ok := c.GetStatefulSet(string(statefulset.UID))
	assert.False(t, ok)
	assert.Empty(t, c.StatefulSets)
}

func TestHandleDaemonSetUpdate(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{
		DaemonSetName: true,
	}

	daemonset := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-daemonset",
			Namespace: "default",
			UID:       "daemonset-uid-123",
		},
	}

	// Add initial daemonset
	c.handleDaemonSetAdd(daemonset)
	assert.Len(t, c.DaemonSets, 1)

	// Update daemonset
	updatedDaemonSet := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-daemonset-updated",
			Namespace: "default",
			UID:       "daemonset-uid-123",
		},
	}
	c.handleDaemonSetUpdate(daemonset, updatedDaemonSet)

	// Verify update
	d, ok := c.GetDaemonSet(string(updatedDaemonSet.UID))
	require.True(t, ok)
	assert.Equal(t, "test-daemonset-updated", d.Name)
}

func TestHandleDaemonSetDelete(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	daemonset := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-daemonset",
			Namespace: "default",
			UID:       "daemonset-uid-123",
		},
	} // Add daemonset
	c.handleDaemonSetAdd(daemonset)
	assert.Len(t, c.DaemonSets, 1)

	// Delete daemonset
	c.handleDaemonSetDelete(daemonset)

	// Verify deletion
	_, ok := c.GetDaemonSet(string(daemonset.UID))
	assert.False(t, ok)
	assert.Empty(t, c.DaemonSets)
}

func TestHandleJobUpdate(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{
		JobName: true,
	}

	job := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-job",
			Namespace: "default",
			UID:       "job-uid-123",
		},
	}

	// Add initial job
	c.handleJobAdd(job)
	assert.Len(t, c.Jobs, 1)

	// Update job
	updatedJob := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-job-updated",
			Namespace: "default",
			UID:       "job-uid-123",
		},
	}
	c.handleJobUpdate(job, updatedJob)

	// Verify update
	j, ok := c.GetJob(string(updatedJob.UID))
	require.True(t, ok)
	assert.Equal(t, "test-job-updated", j.Name)
}

func TestHandleJobDelete(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	job := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-job",
			Namespace: "default",
			UID:       "job-uid-123",
		},
	}

	// Add job
	c.handleJobAdd(job)
	assert.Len(t, c.Jobs, 1)

	// Delete job
	c.handleJobDelete(job)

	// Verify deletion
	_, ok := c.GetJob(string(job.UID))
	assert.False(t, ok)
	assert.Empty(t, c.Jobs)
}

func TestHandleCronJobUpdate(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{
		CronJobName: true,
	}

	cronJob := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-cronjob",
			Namespace: "default",
			UID:       "cronjob-uid-123",
		},
	}

	// Add initial cronjob
	c.handleCronJobAdd(cronJob)
	assert.Len(t, c.CronJobs, 1)

	// Update cronjob
	updatedCronJob := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-cronjob-updated",
			Namespace: "default",
			UID:       "cronjob-uid-123",
		},
	}
	c.handleCronJobUpdate(cronJob, updatedCronJob)

	// Verify update
	j, ok := c.GetCronJob(string(updatedCronJob.UID))
	require.True(t, ok)
	assert.Equal(t, "test-cronjob-updated", j.Name)
}

func TestHandleCronJobDelete(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	cronJob := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-cronjob",
			Namespace: "default",
			UID:       "cronjob-uid-123",
		},
	}

	// Add cronjob
	c.handleCronJobAdd(cronJob)
	assert.Len(t, c.CronJobs, 1)

	// Delete cronjob
	c.handleCronJobDelete(cronJob)

	// Verify deletion
	_, ok := c.GetCronJob(string(cronJob.UID))
	assert.False(t, ok)
	assert.Empty(t, c.CronJobs)
}

func TestHandleHPAUpdate(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})
	c.Rules = ExtractionRules{
		Labels: []FieldExtractionRule{
			{Name: "hpa_label", Key: "label1", From: MetadataFromHPA},
		},
		Annotations: []FieldExtractionRule{
			{Name: "hpa_annotation", Key: "annotation1", From: MetadataFromHPA},
		},
	}

	hpa := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:        "test-hpa",
			Namespace:   "default",
			UID:         "hpa-uid-123",
			Labels:      map[string]string{"label1": "lv1"},
			Annotations: map[string]string{"annotation1": "av1"},
		},
	}

	// Add initial hpa
	c.handleHPAAdd(hpa)
	assert.Len(t, c.HPAs, 1)
	h, ok := c.GetHPA(string(hpa.UID))
	require.True(t, ok)
	assert.Equal(t, map[string]string{"hpa_label": "lv1", "hpa_annotation": "av1"}, h.Attributes)

	// Update hpa: change the label value and remove the annotation
	updatedHPA := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-hpa",
			Namespace: "default",
			UID:       "hpa-uid-123",
			Labels:    map[string]string{"label1": "lv2"},
		},
	}
	c.handleHPAUpdate(hpa, updatedHPA)

	// Verify update
	h, ok = c.GetHPA(string(updatedHPA.UID))
	require.True(t, ok)
	assert.Equal(t, "test-hpa", h.Name)
	assert.Equal(t, map[string]string{"hpa_label": "lv2"}, h.Attributes)
}

func TestHandleHPADelete(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	hpa := &meta_v1.PartialObjectMetadata{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "test-hpa",
			Namespace: "default",
			UID:       "hpa-uid-123",
		},
	}

	// Add hpa
	c.handleHPAAdd(hpa)
	assert.Len(t, c.HPAs, 1)

	// Delete hpa
	c.handleHPADelete(hpa)

	// Verify deletion
	_, ok := c.GetHPA(string(hpa.UID))
	assert.False(t, ok)
	assert.Empty(t, c.HPAs)
}

func TestCreateRestConfigFailure(t *testing.T) {
	// Simulate a failure in CreateRestConfig by returning nil for the informer
	factory := InformersFactoryList{
		newReplicaSetInformer: func(_ clientmeta.Interface, _ string) cache.SharedInformer {
			return nil // Simulate failure
		},
	}

	// Set a rule that triggers the ReplicaSet informer (DeploymentUID requires it)
	rules := ExtractionRules{
		DeploymentUID: true,
	}

	c, err := New(
		componenttest.NewNopTelemetrySettings(),
		k8sconfig.APIConfig{}, // Invalid API config
		rules,                 // Pass the rules for deployment monitoring
		Filters{},
		[]Association{},
		Excludes{},
		newFakeAPIClientset,
		factory,
		false,
		10*time.Second,
		0,
		120*time.Second,
		KubeletConfig{},
	)

	// Assert that the client is nil and an error is returned
	assert.Nil(t, c)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create ReplicaSet informer")
}

func TestMetadataNewForConfigFailure(t *testing.T) {
	factory := InformersFactoryList{
		newInformer: NewFakeInformer,
	}
	clientProvider := func(_ k8sconfig.APIConfig) (k8sconfig.ClientBundle, error) {
		return k8sconfig.ClientBundle{}, errors.New("metadata.NewForConfig failed")
	}

	c, err := New(
		componenttest.NewNopTelemetrySettings(),
		k8sconfig.APIConfig{},
		ExtractionRules{},
		Filters{},
		[]Association{},
		Excludes{},
		clientProvider,
		factory,
		false,
		10*time.Second,
		0,
		120*time.Second,
		KubeletConfig{},
	)
	assert.Nil(t, c)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "metadata.NewForConfig failed")
}

func TestCompactPodMap(t *testing.T) {
	podA := PodIdentifier{{Value: "pod-a"}}
	podB := PodIdentifier{{Value: "pod-b"}}
	podC := PodIdentifier{{Value: "pod-c"}}

	c := WatchClient{
		Pods: map[PodIdentifier]*Pod{
			podA: {},
			podB: {},
		},
	}

	c.Pods[podC] = &Pod{}
	delete(c.Pods, podA)

	c.compactPodMap()

	assert.Contains(t, c.Pods, podB)
	assert.Contains(t, c.Pods, podC)
	assert.NotContains(t, c.Pods, podA)
	assert.Len(t, c.Pods, 2)
}

// TestExtractPodAttributesClusterUIDRace is a regression test for issue 47910
// There used to be a data race where extractPodAttributes read c.Namespaces
// without holding the client's read lock while populating the k8s.cluster.uid
// attribute.
// This test must be run with the race detector enabled (go test -race) to catch regressions.
func TestExtractPodAttributesClusterUIDRace(t *testing.T) {
	c, _ := newTestClient(t)
	c.Rules = ExtractionRules{ClusterUID: true}

	pod := &api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      "pod",
			Namespace: "default",
			UID:       "pod-uid",
		},
	}

	kubeSystem := &api_v1.Namespace{
		ObjectMeta: meta_v1.ObjectMeta{
			Name: "kube-system",
			UID:  "kube-system-uid",
		},
	}

	const iterations = 500
	var wg sync.WaitGroup
	wg.Add(2)

	// Writer: continuously add and delete the kube-system namespace, mimicking
	// the namespace informer touching c.Namespaces under c.m.Lock().
	go func() {
		defer wg.Done()
		for range iterations {
			c.handleNamespaceAdd(kubeSystem)
			c.handleNamespaceDelete(kubeSystem)
		}
	}()

	// Reader: concurrently extract pod attributes, which resolves the
	// ClusterUID by reading the kube-system entry from c.Namespaces.
	go func() {
		defer wg.Done()
		for range iterations {
			_ = c.extractPodAttributes(pod)
		}
	}()

	wg.Wait()
}

func TestPodDeleteIPMissingFromDeleteEvent(t *testing.T) {
	c, _ := newTestClient(t)

	pod := &api_v1.Pod{}
	pod.Name = "podLeak"
	pod.Status.PodIP = "4.4.4.4"
	pod.UID = "uid-leak-test"
	c.handlePodAdd(pod)

	// Map should have 3 keys for this pod
	assert.Contains(t, c.Pods, newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-leak-test"))
	assert.Contains(t, c.Pods, newPodIdentifier("connection", "k8s.pod.ip", "4.4.4.4"))
	assert.Contains(t, c.Pods, newPodIdentifier("resource_attribute", "k8s.pod.ip", "4.4.4.4"))

	// Clear the delete queue
	c.deleteQueue = c.deleteQueue[:0]

	// Simulate delete event where PodIP is missing/empty!
	deletePod := &api_v1.Pod{}
	deletePod.Name = "podLeak"
	deletePod.UID = "uid-leak-test"
	deletePod.Status.PodIP = ""

	c.handlePodDelete(deletePod)

	// In the bug state, only the UID-based keys are queued for deletion, leaving the IP-based keys leaked.
	// We expect all unique key patterns (UID, connection IP, and Pod IP) to be queued for deletion.
	var ids []PodIdentifier
	for _, req := range c.deleteQueue {
		assert.Equal(t, "uid-leak-test", req.pod.PodUID)
		ids = append(ids, req.id)
	}

	// Verify that each of the three key patterns was queued at least once
	assert.Contains(t, ids, newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-leak-test"))
	assert.Contains(t, ids, newPodIdentifier("connection", "k8s.pod.ip", "4.4.4.4"))
	assert.Contains(t, ids, newPodIdentifier("resource_attribute", "k8s.pod.ip", "4.4.4.4"))

	// Run the sweep logic to process all queued deletions immediately
	c.deleteLoopProcessing(0)

	// In the fixed state, all keys associated with the pod should be successfully cleaned up from the cache.
	assert.Empty(t, c.Pods)
}

func TestHandleUpdateEvictsReplacedUID(t *testing.T) {
	newObj := func(uid string) *meta_v1.PartialObjectMetadata {
		return &meta_v1.PartialObjectMetadata{
			ObjectMeta: meta_v1.ObjectMeta{Name: "test", Namespace: "default", UID: types.UID(uid)},
		}
	}
	tests := []struct {
		name   string
		add    func(c *WatchClient, obj any)
		update func(c *WatchClient, oldObj, newObj any)
		keys   func(c *WatchClient) []string
	}{
		{
			name:   "deployment",
			add:    (*WatchClient).handleDeploymentAdd,
			update: (*WatchClient).handleDeploymentUpdate,
			keys:   func(c *WatchClient) []string { return slices.Collect(maps.Keys(c.Deployments)) },
		},
		{
			name:   "statefulset",
			add:    (*WatchClient).handleStatefulSetAdd,
			update: (*WatchClient).handleStatefulSetUpdate,
			keys:   func(c *WatchClient) []string { return slices.Collect(maps.Keys(c.StatefulSets)) },
		},
		{
			name:   "daemonset",
			add:    (*WatchClient).handleDaemonSetAdd,
			update: (*WatchClient).handleDaemonSetUpdate,
			keys:   func(c *WatchClient) []string { return slices.Collect(maps.Keys(c.DaemonSets)) },
		},
		{
			name:   "job",
			add:    (*WatchClient).handleJobAdd,
			update: (*WatchClient).handleJobUpdate,
			keys:   func(c *WatchClient) []string { return slices.Collect(maps.Keys(c.Jobs)) },
		},
		{
			name:   "cronjob",
			add:    (*WatchClient).handleCronJobAdd,
			update: (*WatchClient).handleCronJobUpdate,
			keys:   func(c *WatchClient) []string { return slices.Collect(maps.Keys(c.CronJobs)) },
		},
		{
			name:   "replicaset",
			add:    (*WatchClient).handleReplicaSetAdd,
			update: (*WatchClient).handleReplicaSetUpdate,
			keys:   func(c *WatchClient) []string { return slices.Collect(maps.Keys(c.ReplicaSets)) },
		},
		{
			name:   "hpa",
			add:    (*WatchClient).handleHPAAdd,
			update: (*WatchClient).handleHPAUpdate,
			keys:   func(c *WatchClient) []string { return slices.Collect(maps.Keys(c.HPAs)) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClientWithRulesAndFilters(t, Filters{})
			oldObj := newObj("uid-old")
			tt.add(c, oldObj)
			require.Equal(t, []string{"uid-old"}, tt.keys(c))

			// Same UID: regular update keeps the entry.
			tt.update(c, oldObj, newObj("uid-old"))
			assert.Equal(t, []string{"uid-old"}, tt.keys(c))

			// Different UID with the same name: delete + recreate coalesced into one update.
			tt.update(c, oldObj, newObj("uid-new"))
			assert.Equal(t, []string{"uid-new"}, tt.keys(c))
		})
	}
}

func TestPodUpdateForgetsReplacedUID(t *testing.T) {
	c, _ := newTestClientWithRulesAndFilters(t, Filters{})

	oldPod := kubeletTestPod("uid-old", "pod-a", "ns-a", "node-a", "10.0.0.1", nil)
	newPod := kubeletTestPod("uid-new", "pod-a", "ns-a", "node-a", "10.0.0.2", nil)
	c.handlePodAdd(&oldPod)
	c.handlePodUpdate(&oldPod, &newPod)

	oldUID := newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-old")
	newUID := newPodIdentifier("resource_attribute", "k8s.pod.uid", "uid-new")

	// The old pod stays available during the delete grace period.
	_, ok := c.GetPod(oldUID)
	assert.True(t, ok)

	c.deleteLoopProcessing(0)

	_, ok = c.GetPod(oldUID)
	assert.False(t, ok)
	p, ok := c.GetPod(newUID)
	require.True(t, ok)
	assert.Equal(t, "uid-new", p.PodUID)
	_, ok = c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.1"))
	assert.False(t, ok)
	_, ok = c.GetPod(newPodIdentifier("connection", "k8s.pod.ip", "10.0.0.2"))
	assert.True(t, ok)
}

// A pod that has been created but has no IP yet must be findable by keys that
// do not need the IP, must not be findable by IP, and each watch event must
// signal waiters.
func TestPodWithoutIPLookupAndChangeSignal(t *testing.T) {
	c, _ := newTestClient(t)
	const uid = "11111111-2222-3333-4444-555555555555"
	byUID := newPodIdentifier("resource_attribute", "k8s.pod.uid", uid)
	byIP := newPodIdentifier("connection", "", "1.2.3.4")

	changed := c.PodChanged(byUID)
	pod := &api_v1.Pod{}
	pod.Name = "podD"
	pod.UID = uid
	c.handlePodAdd(pod)
	select {
	case <-changed:
	default:
		t.Fatal("pod add did not signal waiters")
	}
	_, found := c.GetPod(byUID)
	assert.True(t, found, "pod without an IP is found by a key that does not need the IP")
	_, found = c.GetPod(byIP)
	assert.False(t, found, "pod without an IP is not found by IP")

	changed = c.PodChanged(byIP)
	updated := pod.DeepCopy()
	updated.Status.PodIP = "1.2.3.4"
	c.handlePodUpdate(pod, updated)
	select {
	case <-changed:
	default:
		t.Fatal("pod update that adds the IP did not signal waiters")
	}
	_, found = c.GetPod(byIP)
	assert.True(t, found, "pod is found by IP once the IP arrives")
}

// GetPod counts a lookup miss each time it misses. PeekPod is the same lookup
// without the metric, for callers that retry the same lookup.
func TestGetPodCountsMissesAndPeekPodDoesNot(t *testing.T) {
	// the lookup-miss counter is a deprecated old-format metric, off by default
	defer testutil.SetFeatureGateForTest(t, metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate, false)()
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.Background())) }) //nolint:usetesting
	c := newTestClientWithTelemetry(t, metadatatest.NewSettings(tel).TelemetrySettings)
	missing := newPodIdentifier("connection", "", "9.9.9.9")

	for range 3 {
		_, found := c.GetPod(missing)
		assert.False(t, found)
	}
	for range 5 {
		_, found := c.PeekPod(missing)
		assert.False(t, found)
	}
	metadatatest.AssertEqualOtelsvcK8sIPLookupMiss(t, tel, []metricdata.DataPoint[int64]{{Value: 3}}, metricdatatest.IgnoreTimestamp())

	pod := &api_v1.Pod{}
	pod.Name = "p"
	pod.UID = "uid-1"
	pod.Status.PodIP = "1.2.3.4"
	c.handlePodAdd(pod)
	hit := newPodIdentifier("connection", "", "1.2.3.4")
	got, found := c.PeekPod(hit)
	require.True(t, found)
	assert.Equal(t, "p", got.Name)
	_, found = c.GetPod(hit)
	assert.True(t, found)
	// hits never count as misses
	metadatatest.AssertEqualOtelsvcK8sIPLookupMiss(t, tel, []metricdata.DataPoint[int64]{{Value: 3}}, metricdatatest.IgnoreTimestamp())
}
