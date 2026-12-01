// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor

import (
	"net"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/plog"
	api_v1 "k8s.io/api/core/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clientmetafake "k8s.io/client-go/metadata/fake"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadata"
)

func init() {
	// client-go's streaming list is not supported by the fake clientset, so a real informer over it
	// never syncs unless the feature is off.
	_ = os.Setenv("KUBE_FEATURE_WatchListClient", "false")
}

// realEnv is a processor on a real WatchClient (real informers) over a fake clientset.
type realEnv struct {
	kp *kubernetesprocessor
	cs *fake.Clientset
}

// newRealEnv creates the pods in the fake apiserver first and then starts the client, so the
// initial list delivers them (a fake clientset can lose a watch event that arrives before the
// informer's watch is established). A sentinel pod is created too and waited for, which shows
// the list has been delivered, including pods that are cached but never returned (ignored).
func newRealEnv(t *testing.T, assoc []kube.Association, rules kube.ExtractionRules, timeout time.Duration, pods ...testPod) *realEnv {
	t.Helper()
	cs := fake.NewClientset()
	pods = append(pods, testPod{name: "sentinel", ns: "ns-sentinel", uid: "u-sentinel", ip: "10.9.9.9"})
	for _, p := range pods {
		pod := &api_v1.Pod{
			ObjectMeta: meta_v1.ObjectMeta{Name: p.name, Namespace: p.ns, UID: types.UID(p.uid), Labels: map[string]string{"app": p.name}},
			Spec:       api_v1.PodSpec{HostNetwork: p.hostNetwork},
			Status:     api_v1.PodStatus{PodIP: p.ip, HostIP: p.hostIP},
		}
		_, err := cs.CoreV1().Pods(p.ns).Create(t.Context(), pod, meta_v1.CreateOptions{})
		require.NoError(t, err)
	}
	provider := func(k8sconfig.APIConfig) (k8sconfig.ClientBundle, error) {
		return k8sconfig.ClientBundle{K8s: cs, Meta: clientmetafake.NewSimpleMetadataClient(runtime.NewScheme())}, nil
	}
	set := componenttest.NewNopTelemetrySettings()
	excludes := kube.Excludes{Pods: []kube.ExcludePods{{Name: regexp.MustCompile(`jaeger-agent`)}}}
	kc, err := kube.New(set, k8sconfig.APIConfig{}, rules, kube.Filters{}, assoc, excludes, provider, kube.InformersFactoryList{}, false, 0, 0, 2*time.Minute, kube.KubeletConfig{})
	require.NoError(t, err)
	require.NoError(t, kc.Start())
	t.Cleanup(kc.Stop)
	telemetry, err := metadata.NewTelemetryBuilder(set)
	require.NoError(t, err)
	kp := &kubernetesprocessor{
		logger:          set.Logger,
		kc:              kc,
		telemetry:       telemetry,
		rules:           rules,
		podAssociations: assoc,
		waitOnMiss:      newWaitOnMiss(timeout),
	}
	kp.waitOnMiss.telemetry = telemetry
	sentinel := kube.PodIdentifier{kube.PodIdentifierAttributeFromResourceAttribute("k8s.pod.uid", "u-sentinel")}
	require.Eventually(t, func() bool { _, ok := kc.GetPod(sentinel); return ok }, 5*time.Second, 10*time.Millisecond, "informer did not sync")
	return &realEnv{kp: kp, cs: cs}
}

type testPod struct {
	name, ns, uid, ip string
	hostIP            string // the node's IP
	hostNetwork       bool
}

func assocBy(sources ...kube.AssociationSource) []kube.Association {
	return []kube.Association{{Sources: sources}}
}

func resSrc(name string) kube.AssociationSource {
	return kube.AssociationSource{From: kube.ResourceSource, Name: name}
}

var connSrc = kube.AssociationSource{From: kube.ConnectionSource}

// podLabelRules extracts each pod's `app` label, which the tests use to tell whether a record was enriched.
var podLabelRules = kube.ExtractionRules{Labels: []kube.FieldExtractionRule{{Name: "app", Key: "app", From: kube.MetadataFromPod}}}

// process sends one record and returns how long it took and whether the pod's `app` label was added.
func (e *realEnv) process(t *testing.T, attrs map[string]string, connIP string) (time.Duration, bool) {
	t.Helper()
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	for k, v := range attrs {
		rl.Resource().Attributes().PutStr(k, v)
	}
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	ctx := t.Context()
	if connIP != "" {
		ctx = client.NewContext(ctx, client.Info{Addr: &net.IPAddr{IP: net.ParseIP(connIP)}})
	}
	start := time.Now()
	out, err := e.kp.processLogs(ctx, ld)
	require.NoError(t, err)
	_, enriched := out.ResourceLogs().At(0).Resource().Attributes().Get("app") // a pod label, added by enrichment
	return time.Since(start), enriched
}

// With namespace labels and annotations not extracted (the default) the namespace informer does
// nothing and the namespace cache stays empty, so a namespace wait can never succeed and must not happen.
func TestWaitOnMissDoesNotWaitForNamespacesThatAreNotWatched(t *testing.T) {
	const timeout = time.Second
	env := newRealEnv(t, assocBy(resSrc("k8s.pod.uid")), podLabelRules, timeout,
		testPod{name: "p1", ns: "ns1", uid: "u1", ip: "10.0.0.1"})

	d, enriched := env.process(t, map[string]string{"k8s.pod.uid": "u1", "k8s.namespace.name": "ns1"}, "")
	assert.True(t, enriched, "the cached pod is found")
	assert.Less(t, d, timeout/3, "no wait for a namespace the processor does not watch")
}

// A pod that is cached but ignored (matches `exclude`) will never be returned, so waiting for it is pointless.
func TestWaitOnMissDoesNotWaitForIgnoredPods(t *testing.T) {
	const timeout = time.Second
	env := newRealEnv(t, assocBy(resSrc("k8s.pod.uid")), podLabelRules, timeout,
		testPod{name: "jaeger-agent-x", ns: "ns1", uid: "u-jaeger", ip: "10.0.0.9"})

	d, enriched := env.process(t, map[string]string{"k8s.pod.uid": "u-jaeger"}, "")
	assert.False(t, enriched, "ignored pods are not enriched")
	assert.Less(t, d, timeout/3, "and not waited for")
}

// How pods on the host network behave with each way of matching, with waiting on.
// A hostNetwork pod shares its node's IP, so the connection IP cannot identify it.
func TestWaitOnMissHostNetworkPods(t *testing.T) {
	const (
		timeout = 500 * time.Millisecond
		nodeIP  = "192.168.1.10"
	)
	hn := testPod{name: "kube-proxy-x", ns: "kube-system", uid: "u-hn", ip: nodeIP, hostIP: nodeIP, hostNetwork: true}
	normal := testPod{name: "app-x", ns: "ns1", uid: "u-app", ip: "10.0.0.7", hostIP: "192.168.1.11"}

	t.Run("connection IP of a hostNetwork pod is a node IP: no match and no wait", func(t *testing.T) {
		env := newRealEnv(t, assocBy(connSrc), podLabelRules, timeout, hn)
		d, enriched := env.process(t, nil, nodeIP)
		assert.False(t, enriched, "a node IP identifies no single pod")
		assert.Less(t, d, timeout/3)
	})

	t.Run("a host process on a node that has a cached pod is not waited for either", func(t *testing.T) {
		env := newRealEnv(t, assocBy(connSrc), podLabelRules, timeout, normal)
		d, enriched := env.process(t, nil, normal.hostIP)
		assert.False(t, enriched)
		assert.Less(t, d, timeout/3)
	})

	t.Run("an IP no cached pod belongs to is still waited for", func(t *testing.T) {
		env := newRealEnv(t, assocBy(connSrc), podLabelRules, timeout, hn)
		d, enriched := env.process(t, nil, "192.168.1.99")
		assert.False(t, enriched)
		assert.GreaterOrEqual(t, d, timeout*9/10)
	})

	t.Run("control: connection IP of a normal pod is found without waiting", func(t *testing.T) {
		env := newRealEnv(t, assocBy(connSrc), podLabelRules, timeout, normal)
		d, enriched := env.process(t, nil, normal.ip)
		assert.True(t, enriched)
		assert.Less(t, d, timeout/3)
	})

	for _, tc := range []struct {
		name  string
		assoc []kube.AssociationSource
		attrs map[string]string
	}{
		{"pod UID", []kube.AssociationSource{resSrc("k8s.pod.uid")}, map[string]string{"k8s.pod.uid": hn.uid}},
		{"pod name and namespace", []kube.AssociationSource{resSrc("k8s.pod.name"), resSrc("k8s.namespace.name")}, map[string]string{"k8s.pod.name": hn.name, "k8s.namespace.name": hn.ns}},
		{"k8s.pod.ip resource attribute (indexed by the node IP)", []kube.AssociationSource{resSrc("k8s.pod.ip")}, map[string]string{"k8s.pod.ip": nodeIP}},
		{"host.name resource attribute (indexed by the node IP)", []kube.AssociationSource{resSrc("host.name")}, map[string]string{"host.name": nodeIP}},
	} {
		t.Run("matched by "+tc.name+": found without waiting", func(t *testing.T) {
			env := newRealEnv(t, assocBy(tc.assoc...), podLabelRules, timeout, hn)
			d, enriched := env.process(t, tc.attrs, "")
			assert.True(t, enriched)
			assert.Less(t, d, timeout/3)
		})
	}
}
