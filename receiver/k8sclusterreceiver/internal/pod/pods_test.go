// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pod

import (
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/experimentalmetricmetadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/gvk"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/testutils"
)

var commonPodMetadata = map[string]string{
	"k8s.pod.label.foo":      "bar",
	"k8s.pod.label.foo1":     "",
	"pod.creation_timestamp": "0001-01-01T00:00:00Z",
}

func TestPodAndContainerMetricsReportCPUMetrics(t *testing.T) {
	pod := testutils.NewPodWithContainer(
		"1",
		testutils.NewPodSpecWithContainer("container-name"),
		testutils.NewPodStatusWithContainer("container-name", containerIDWithPrefix("container-id")),
	)

	ts := pcommon.Timestamp(time.Now().UnixNano())
	mb := metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type))
	RecordMetrics(zap.NewNop(), mb, pod, ts, ContainerMetricsConfig{})
	m := mb.Emit()
	expected, err := golden.ReadMetrics(filepath.Join("testdata", "expected.yaml"))
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expected, m,
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreScopeMetricsOrder(),
	),
	)
}

func TestPodStatusReasonAndContainerMetricsReportCPUMetrics(t *testing.T) {
	pod := testutils.NewPodWithContainer(
		"1",
		testutils.NewPodSpecWithContainer("container-name"),
		testutils.NewEvictedTerminatedPodStatusWithContainer("container-name", containerIDWithPrefix("container-id")),
	)

	mbc := metadata.NewDefaultMetricsBuilderConfig()
	mbc.Metrics.K8sPodStatusReason.Enabled = true
	mbc.ResourceAttributes.K8sPodQosClass.Enabled = true
	mbc.ResourceAttributes.K8sContainerStatusLastTerminatedReason.Enabled = true
	ts := pcommon.Timestamp(time.Now().UnixNano())
	mb := metadata.NewMetricsBuilder(mbc, receivertest.NewNopSettings(metadata.Type))
	RecordMetrics(zap.NewNop(), mb, pod, ts, ContainerMetricsConfig{})
	m := mb.Emit()

	expected, err := golden.ReadMetrics(filepath.Join("testdata", "expected_evicted.yaml"))
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expected, m,
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreScopeMetricsOrder(),
	),
	)
}

var containerIDWithPrefix = func(containerID string) string {
	return "docker://" + containerID
}

func TestPodAndSidecarContainerMetricsReportCPUMetrics(t *testing.T) {
	pod := testutils.NewPodWithContainer(
		"1",
		testutils.NewPodSpecWithSidecarContainer("container-name", "sidecar-name"),
		testutils.NewPodStatusWithSidecarContainer("container-name", containerIDWithPrefix("container-id"), "sidecar-name", containerIDWithPrefix("sidecar-id")),
	)

	ts := pcommon.Timestamp(time.Now().UnixNano())
	mb := metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type))
	cfg := ContainerMetricsConfig{CollectSidecarContainerMetrics: true}
	RecordMetrics(zap.NewNop(), mb, Transform(pod, cfg), ts, cfg)
	m := mb.Emit()
	expected, err := golden.ReadMetrics(filepath.Join("testdata", "expected_sidecar.yaml"))
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expected, m,
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreScopeMetricsOrder(),
	),
	)
}

func TestRecordMetricsIgnoresRegularInitContainer(t *testing.T) {
	pod := testutils.NewPodWithContainer(
		"1",
		testutils.NewPodSpecWithContainer("container-name"),
		testutils.NewPodStatusWithContainer("container-name", containerIDWithPrefix("container-id")),
	)
	pod.Spec.InitContainers = []corev1.Container{
		{
			Name: "regular-init-container",
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceCPU: *resource.NewQuantity(2, resource.DecimalSI),
				},
			},
		},
	}
	pod.Status.InitContainerStatuses = []corev1.ContainerStatus{
		{
			Name:  "regular-init-container",
			Ready: false,
			State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{},
			},
		},
	}

	ts := pcommon.Timestamp(time.Now().UnixNano())
	mb := metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type))
	RecordMetrics(zap.NewNop(), mb, pod, ts, ContainerMetricsConfig{})
	m := mb.Emit()
	expected, err := golden.ReadMetrics(filepath.Join("testdata", "expected.yaml"))
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expected, m,
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreScopeMetricsOrder(),
	),
	)
}

func TestPodAndEphemeralContainerMetricsReportCPUMetrics(t *testing.T) {
	pod := testutils.NewPodWithContainer(
		"1",
		testutils.NewPodSpecWithContainer("container-name"),
		testutils.NewPodStatusWithContainer("container-name", containerIDWithPrefix("container-id")),
	)
	pod.Spec.EphemeralContainers = []corev1.EphemeralContainer{
		{
			EphemeralContainerCommon: corev1.EphemeralContainerCommon{
				Name:  "debugger",
				Image: "busybox:latest",
			},
		},
	}
	pod.Status.EphemeralContainerStatuses = []corev1.ContainerStatus{
		{
			Name:  "debugger",
			Ready: false,
			Image: "busybox:latest",
			State: corev1.ContainerState{
				Running: &corev1.ContainerStateRunning{
					StartedAt: v1.Time{Time: time.Date(1, time.January, 1, 1, 1, 1, 1, time.UTC)},
				},
			},
		},
	}

	ts := pcommon.Timestamp(time.Now().UnixNano())
	mb := metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type))
	cfg := ContainerMetricsConfig{CollectEphemeralContainerMetrics: true}
	RecordMetrics(zap.NewNop(), mb, Transform(pod, cfg), ts, cfg)
	m := mb.Emit()
	expected, err := golden.ReadMetrics(filepath.Join("testdata", "expected_ephemeral.yaml"))
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expected, m,
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreScopeMetricsOrder(),
	),
	)
}

// containerNamesFromMetrics returns the k8s.container.name of every container resource emitted.
func containerNamesFromMetrics(m pmetric.Metrics) []string {
	var names []string
	rms := m.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		if v, ok := rms.At(i).Resource().Attributes().Get("k8s.container.name"); ok {
			names = append(names, v.Str())
		}
	}
	return names
}

func TestRecordMetricsContainerCollectionConfig(t *testing.T) {
	alwaysRestart := corev1.ContainerRestartPolicyAlways
	newPod := func() *corev1.Pod {
		pod := testutils.NewPodWithContainer(
			"1",
			testutils.NewPodSpecWithContainer("app"),
			testutils.NewPodStatusWithContainer("app", containerIDWithPrefix("app-id")),
		)
		pod.Spec.InitContainers = []corev1.Container{
			{Name: "regular-init"},
			{Name: "my-sidecar", RestartPolicy: &alwaysRestart},
		}
		pod.Status.InitContainerStatuses = []corev1.ContainerStatus{
			{Name: "regular-init", ContainerID: containerIDWithPrefix("regular-init-id"), State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			{Name: "my-sidecar", ContainerID: containerIDWithPrefix("sidecar-id"), Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
		}
		pod.Spec.EphemeralContainers = []corev1.EphemeralContainer{
			{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debugger"}},
		}
		pod.Status.EphemeralContainerStatuses = []corev1.ContainerStatus{
			{Name: "debugger", ContainerID: containerIDWithPrefix("debugger-id"), State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
		}
		return pod
	}

	tests := []struct {
		name           string
		cfg            ContainerMetricsConfig
		wantContainers []string
	}{
		{
			name:           "default collects only regular containers",
			cfg:            ContainerMetricsConfig{},
			wantContainers: []string{"app"},
		},
		{
			name:           "sidecar containers",
			cfg:            ContainerMetricsConfig{CollectSidecarContainerMetrics: true},
			wantContainers: []string{"app", "my-sidecar"},
		},
		{
			name:           "all init containers",
			cfg:            ContainerMetricsConfig{CollectAllInitContainerMetrics: true},
			wantContainers: []string{"app", "my-sidecar", "regular-init"},
		},
		{
			name:           "ephemeral containers",
			cfg:            ContainerMetricsConfig{CollectEphemeralContainerMetrics: true},
			wantContainers: []string{"app", "debugger"},
		},
		{
			name:           "sidecar and ephemeral containers",
			cfg:            ContainerMetricsConfig{CollectSidecarContainerMetrics: true, CollectEphemeralContainerMetrics: true},
			wantContainers: []string{"app", "my-sidecar", "debugger"},
		},
		{
			name:           "all init and ephemeral containers",
			cfg:            ContainerMetricsConfig{CollectAllInitContainerMetrics: true, CollectEphemeralContainerMetrics: true},
			wantContainers: []string{"app", "my-sidecar", "regular-init", "debugger"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := pcommon.Timestamp(time.Now().UnixNano())
			mb := metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type))
			RecordMetrics(zap.NewNop(), mb, newPod(), ts, tt.cfg)
			assert.ElementsMatch(t, tt.wantContainers, containerNamesFromMetrics(mb.Emit()))
		})
	}
}

func TestReasonToInt(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		want   int32
	}{
		{name: "Evicted", reason: "Evicted", want: 1},
		{name: "NodeAffinity", reason: "NodeAffinity", want: 2},
		{name: "NodeLost", reason: "NodeLost", want: 3},
		{name: "Shutdown", reason: "Shutdown", want: 4},
		{name: "UnexpectedAdmissionError", reason: "UnexpectedAdmissionError", want: 5},
		{name: "OutOfcpu", reason: "OutOfcpu", want: 7},
		{name: "OutOfmemory", reason: "OutOfmemory", want: 8},
		{name: "empty reason is unknown", reason: "", want: 6},
		{name: "unrecognized reason is unknown", reason: "SomethingElse", want: 6},
		{name: "matching is case sensitive", reason: "OutOfCPU", want: 6},
		{name: "other insufficient resource is unknown", reason: "OutOfephemeral-storage", want: 6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, reasonToInt(tt.reason))
		})
	}
}

func TestPhaseToInt(t *testing.T) {
	tests := []struct {
		name  string
		phase corev1.PodPhase
		want  int32
	}{
		{
			name:  "Pod phase pending",
			phase: corev1.PodPending,
			want:  1,
		},
		{
			name:  "Pod phase running",
			phase: corev1.PodRunning,
			want:  2,
		},
		{
			name:  "Pod phase succeeded",
			phase: corev1.PodSucceeded,
			want:  3,
		},
		{
			name:  "Pod phase failed",
			phase: corev1.PodFailed,
			want:  4,
		},
		{
			name:  "Pod phase unknown",
			phase: corev1.PodUnknown,
			want:  5,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := phaseToInt(tt.phase); got != tt.want {
				t.Errorf("phaseToInt() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDataCollectorSyncMetadataForPodWorkloads(t *testing.T) {
	tests := []struct {
		name             string
		withParentOR     bool
		emptyCache       bool
		wantNilCache     bool
		wantErrFromCache bool
		logMessage       string
	}{
		{
			name: "Pod metadata with Owner reference",
		},
		{
			name:         "Pod metadata with parent Owner reference",
			withParentOR: true,
		},
		{
			name:         "Owner reference - cache nil",
			wantNilCache: true,
		},
		{
			name:       "Owner reference - does not exist in cache",
			emptyCache: true,
			logMessage: "Resource does not exist in store, properties from it will not be synced.",
		},
		{
			name:             "Owner reference - cache error",
			wantErrFromCache: true,
			logMessage:       "Failed to get resource from store, properties from it will not be synced.",
		},
	}

	for _, kind := range []string{"Job", "ReplicaSet"} {
		for _, tt := range tests {
			testCase := testCaseForPodWorkload(testCaseOptions{
				kind:             kind,
				withParentOR:     tt.withParentOR,
				emptyCache:       tt.emptyCache,
				wantNilCache:     tt.wantNilCache,
				wantErrFromCache: tt.wantErrFromCache,
				logMessage:       tt.logMessage,
			})

			// Ensure required mockups are available.
			require.NotNil(t, testCase.metadataStore)
			require.NotNil(t, testCase.resource)

			observedLogger, logs := observer.New(zapcore.DebugLevel)
			logger := zap.New(observedLogger)

			name := fmt.Sprintf("(%s) - %s", kind, tt.name)
			t.Run(name, func(t *testing.T) {
				actual := GetMetadata(testCase.resource, testCase.metadataStore, logger, ContainerMetricsConfig{})
				require.Len(t, actual, len(testCase.want))

				for key, item := range testCase.want {
					got, exists := actual[key]
					require.True(t, exists)

					maps.Copy(item.Metadata, commonPodMetadata)
					require.Equal(t, *item, *got)

					if testCase.logMessage != "" {
						require.GreaterOrEqual(t, 1, logs.Len())
						require.Equal(t, testCase.logMessage, logs.All()[0].Message)
					}
				}
			})
		}
	}
}

type testCase struct {
	metadataStore *metadata.Store
	resource      *corev1.Pod
	want          map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata
	logMessage    string
}

type testCaseOptions struct {
	kind             string
	withParentOR     bool
	emptyCache       bool
	wantNilCache     bool
	wantErrFromCache bool
	logMessage       string
}

func testCaseForPodWorkload(to testCaseOptions) testCase {
	out := testCase{
		metadataStore: mockMetadataStore(to),
		resource:      podWithOwnerReference(to.kind),
		want:          expectedKubernetesMetadata(to),
		logMessage:    to.logMessage,
	}
	return out
}

func expectedKubernetesMetadata(to testCaseOptions) map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata {
	podUIDLabel := "test-pod-0-uid"
	podNameLabel := "test-pod-0"
	kindLower := strings.ToLower(to.kind)
	kindObjName := fmt.Sprintf("test-%s-0", kindLower)
	namespaceLabel := "test-namespace"
	kindObjUID := fmt.Sprintf("test-%s-0-uid", kindLower)
	kindNameLabel := fmt.Sprintf("k8s.%s.name", kindLower)
	kindUIDLabel := fmt.Sprintf("k8s.%s.uid", kindLower)

	out := map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata{
		experimentalmetricmetadata.ResourceID(podUIDLabel): {
			EntityType:    "k8s.pod",
			ResourceIDKey: "k8s.pod.uid",
			ResourceID:    experimentalmetricmetadata.ResourceID(podUIDLabel),
			Metadata: map[string]string{
				kindNameLabel:        kindObjName,
				kindUIDLabel:         kindObjUID,
				"k8s.node.name":      "test-node",
				"k8s.pod.name":       podNameLabel,
				"k8s.pod.phase":      "Unknown", // Default value when phase is not set.
				"k8s.namespace.name": namespaceLabel,
			},
		},
	}

	withoutInfoFromCache := to.emptyCache || to.wantNilCache || to.wantErrFromCache

	// Add metadata gathered from informer caches to expected metadata.
	if !withoutInfoFromCache {
		out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.workload.kind"] = to.kind
		out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.workload.name"] = kindObjName
	}

	// If the Pod's Owner Kind is not the actual owner (CronJobs -> Jobs and Deployments -> ReplicaSets),
	// add metadata additional metadata to expected values.
	if to.withParentOR {
		switch to.kind {
		case "Job":
			out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.cronjob.uid"] = "test-cronjob-0-uid"
			out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.cronjob.name"] = "test-cronjob-0"
			out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.workload.name"] = "test-cronjob-0"
			out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.workload.kind"] = "CronJob"
		case "ReplicaSet":
			out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.deployment.uid"] = "test-deployment-0-uid"
			out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.deployment.name"] = "test-deployment-0"
			out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.workload.name"] = "test-deployment-0"
			out[experimentalmetricmetadata.ResourceID(podUIDLabel)].Metadata["k8s.workload.kind"] = "Deployment"
		}
	}
	return out
}

func mockMetadataStore(to testCaseOptions) *metadata.Store {
	ms := metadata.NewStore()

	if to.wantNilCache {
		return ms
	}

	store := &testutils.MockStore{
		Cache:   map[string]any{},
		WantErr: to.wantErrFromCache,
	}

	switch to.kind {
	case "Job":
		ms.Setup(gvk.Job, metadata.ClusterWideInformerKey, store)
		if !to.emptyCache {
			if to.withParentOR {
				store.Cache["test-namespace/test-job-0"] = testutils.WithOwnerReferences(
					[]v1.OwnerReference{
						{
							Kind: "CronJob",
							Name: "test-cronjob-0",
							UID:  "test-cronjob-0-uid",
						},
					}, testutils.NewJob("0"),
				)
			} else {
				store.Cache["test-namespace/test-job-0"] = testutils.NewJob("0")
			}
		}
		return ms
	case "ReplicaSet":
		ms.Setup(gvk.ReplicaSet, metadata.ClusterWideInformerKey, store)
		if !to.emptyCache {
			if to.withParentOR {
				store.Cache["test-namespace/test-replicaset-0"] = testutils.WithOwnerReferences(
					[]v1.OwnerReference{
						{
							Kind: "Deployment",
							Name: "test-deployment-0",
							UID:  "test-deployment-0-uid",
						},
					}, testutils.NewReplicaSet("0"),
				)
			} else {
				store.Cache["test-namespace/test-replicaset-0"] = testutils.NewReplicaSet("0")
			}
		}
		return ms
	}

	return ms
}

func podWithOwnerReference(kind string) *corev1.Pod {
	kindLower := strings.ToLower(kind)
	return testutils.WithOwnerReferences(
		[]v1.OwnerReference{
			{
				Kind: kind,
				Name: fmt.Sprintf("test-%s-0", kindLower),
				UID:  types.UID(fmt.Sprintf("test-%s-0-uid", kindLower)),
			},
		}, testutils.NewPodWithContainer("0", &corev1.PodSpec{NodeName: "test-node"}, &corev1.PodStatus{}),
	).(*corev1.Pod)
}

func TestTransform(t *testing.T) {
	waitingContainerState := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}
	runningContainerState := corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: v1.Now()}}
	originalPod := &corev1.Pod{
		ObjectMeta: v1.ObjectMeta{
			Name:      "my-pod",
			Namespace: "default",
			Labels: map[string]string{
				"app":     "my-app",
				"version": "v1",
			},
			Annotations: map[string]string{
				"example.com/annotation": "some-value",
			},
		},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyAlways,
			NodeName:      "node-1",
			HostNetwork:   true,
			HostIPC:       true,
			HostPID:       true,
			DNSPolicy:     corev1.DNSClusterFirst,
			TerminationGracePeriodSeconds: func() *int64 {
				gracePeriodSeconds := int64(30)
				return &gracePeriodSeconds
			}(),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsUser:  func() *int64 { uid := int64(1000); return &uid }(),
				RunAsGroup: func() *int64 { gid := int64(2000); return &gid }(),
				FSGroup:    func() *int64 { gid := int64(3000); return &gid }(),
			},
			Containers: []corev1.Container{
				{
					Name:            "my-failing-container",
					Image:           "redis:latest",
					ImagePullPolicy: corev1.PullAlways,
					Ports: []corev1.ContainerPort{
						{
							Name:          "http",
							ContainerPort: 6379,
							Protocol:      corev1.ProtocolTCP,
						},
					},
					Env: []corev1.EnvVar{
						{
							Name:  "MY_ENV",
							Value: "my-value",
						},
					},
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("500m"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("2Gi"),
						},
					},
				},
				{
					Name:            "my-container",
					Image:           "nginx:latest",
					ImagePullPolicy: corev1.PullAlways,
					Ports: []corev1.ContainerPort{
						{
							Name:          "http",
							ContainerPort: 80,
							Protocol:      corev1.ProtocolTCP,
						},
						{
							Name:          "https",
							ContainerPort: 443,
							Protocol:      corev1.ProtocolTCP,
						},
					},
					Env: []corev1.EnvVar{
						{
							Name:  "MY_ENV",
							Value: "my-value",
						},
					},
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("500m"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("2Gi"),
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase:     corev1.PodRunning,
			Reason:    "Evicted",
			HostIP:    "192.168.1.100",
			PodIP:     "10.244.0.5",
			StartTime: &v1.Time{Time: v1.Now().Add(-5 * time.Minute)},
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "my-failing-container",
					Image:        "redis:latest",
					RestartCount: 1,
					Ready:        false,
					State:        waitingContainerState,
				},
				{
					Name:         "my-container",
					Image:        "nginx:latest",
					ContainerID:  "abc12345",
					RestartCount: 2,
					Ready:        true,
					State:        runningContainerState,
				},
			},
		},
	}
	wantPod := &corev1.Pod{
		ObjectMeta: v1.ObjectMeta{
			Name:      "my-pod",
			Namespace: "default",
			Labels: map[string]string{
				"app":     "my-app",
				"version": "v1",
			},
		},
		Spec: corev1.PodSpec{
			NodeName: "node-1",
			Containers: []corev1.Container{
				{
					Name:  "my-failing-container",
					Image: "redis:latest",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("500m"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("2Gi"),
						},
					},
				},
				{
					Name:  "my-container",
					Image: "nginx:latest",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("500m"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("2Gi"),
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase:  corev1.PodRunning,
			Reason: "Evicted",
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "my-failing-container",
					Image:        "redis:latest",
					ContainerID:  "",
					RestartCount: 1,
					Ready:        false,
					State:        waitingContainerState,
				},
				{
					Name:         "my-container",
					Image:        "nginx:latest",
					ContainerID:  "abc12345",
					RestartCount: 2,
					Ready:        true,
					State:        runningContainerState,
				},
			},
		},
	}
	assert.Equal(t, wantPod, Transform(originalPod, ContainerMetricsConfig{}))
}

func TestTransformKeepsSidecarButDropsRegularInitContainers(t *testing.T) {
	alwaysRestart := corev1.ContainerRestartPolicyAlways
	originalPod := &corev1.Pod{
		ObjectMeta: v1.ObjectMeta{Name: "my-pod", Namespace: "default"},
		Spec: corev1.PodSpec{
			NodeName: "node-1",
			InitContainers: []corev1.Container{
				{
					Name:  "regular-init",
					Image: "busybox:latest",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
					},
				},
				{
					Name:          "my-sidecar",
					Image:         "alpine:latest",
					RestartPolicy: &alwaysRestart,
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
					},
				},
			},
			EphemeralContainers: []corev1.EphemeralContainer{
				{
					EphemeralContainerCommon: corev1.EphemeralContainerCommon{
						Name:  "debugger",
						Image: "busybox:latest",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "regular-init", Image: "busybox:latest", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}},
				{Name: "my-sidecar", Image: "alpine:latest", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			},
			EphemeralContainerStatuses: []corev1.ContainerStatus{
				{Name: "debugger", Image: "busybox:latest", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
			},
		},
	}

	got := Transform(originalPod, ContainerMetricsConfig{CollectSidecarContainerMetrics: true, CollectEphemeralContainerMetrics: true})

	require.Len(t, got.Spec.InitContainers, 1)
	assert.Equal(t, "my-sidecar", got.Spec.InitContainers[0].Name)
	assert.Equal(t, "alpine:latest", got.Spec.InitContainers[0].Image)
	require.Len(t, got.Status.InitContainerStatuses, 1)
	assert.Equal(t, "my-sidecar", got.Status.InitContainerStatuses[0].Name)

	require.Len(t, got.Spec.EphemeralContainers, 1)
	assert.Equal(t, "debugger", got.Spec.EphemeralContainers[0].Name)
	assert.Equal(t, "busybox:latest", got.Spec.EphemeralContainers[0].Image)
	require.Len(t, got.Status.EphemeralContainerStatuses, 1)
	assert.Equal(t, "debugger", got.Status.EphemeralContainerStatuses[0].Name)
}

func TestTransformContainerCollectionConfig(t *testing.T) {
	alwaysRestart := corev1.ContainerRestartPolicyAlways
	newPod := func() *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: v1.ObjectMeta{Name: "my-pod", Namespace: "default"},
			Spec: corev1.PodSpec{
				NodeName: "node-1",
				InitContainers: []corev1.Container{
					{Name: "regular-init"},
					{Name: "my-sidecar", RestartPolicy: &alwaysRestart},
				},
				EphemeralContainers: []corev1.EphemeralContainer{
					{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debugger"}},
				},
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{
					{Name: "regular-init"},
					{Name: "my-sidecar"},
				},
				EphemeralContainerStatuses: []corev1.ContainerStatus{
					{Name: "debugger"},
				},
			},
		}
	}

	initNames := func(pod *corev1.Pod) []string {
		var names []string
		for _, c := range pod.Spec.InitContainers {
			names = append(names, c.Name)
		}
		return names
	}

	// Default: no init or ephemeral containers.
	got := Transform(newPod(), ContainerMetricsConfig{})
	assert.Empty(t, initNames(got))
	assert.Empty(t, got.Spec.EphemeralContainers)

	// CollectSidecarContainerMetrics: only sidecars, no ephemeral.
	got = Transform(newPod(), ContainerMetricsConfig{CollectSidecarContainerMetrics: true})
	assert.Equal(t, []string{"my-sidecar"}, initNames(got))
	assert.Empty(t, got.Spec.EphemeralContainers)

	// CollectAllInitContainerMetrics: all init containers kept, still no ephemeral.
	got = Transform(newPod(), ContainerMetricsConfig{CollectAllInitContainerMetrics: true})
	assert.ElementsMatch(t, []string{"regular-init", "my-sidecar"}, initNames(got))
	assert.Empty(t, got.Spec.EphemeralContainers)

	// CollectEphemeralContainerMetrics: ephemeral kept, no init containers.
	got = Transform(newPod(), ContainerMetricsConfig{CollectEphemeralContainerMetrics: true})
	assert.Empty(t, initNames(got))
	require.Len(t, got.Spec.EphemeralContainers, 1)
}

func TestPodMetadata(t *testing.T) {
	tests := []struct {
		name             string
		podName          string
		namespace        string
		statusPhase      corev1.PodPhase
		statusReason     string
		expectedMetadata map[string]string
	}{
		{
			name:         "Pod with status reason",
			statusPhase:  corev1.PodFailed,
			statusReason: "Evicted",
			expectedMetadata: map[string]string{
				"k8s.pod.name":          "test-pod-0",
				"k8s.namespace.name":    "test-namespace",
				"k8s.pod.phase":         "Failed",
				"k8s.pod.status_reason": "Evicted",
				"k8s.workload.kind":     "Deployment",
				"k8s.workload.name":     "test-deployment-0",
				"k8s.replicaset.name":   "test-replicaset-0",
				"k8s.replicaset.uid":    "test-replicaset-0-uid",
				"k8s.deployment.name":   "test-deployment-0",
				"k8s.deployment.uid":    "test-deployment-0-uid",
				"k8s.node.name":         "test-node",
			},
		},
		{
			name:         "Pod without status reason",
			statusPhase:  corev1.PodRunning,
			statusReason: "",
			expectedMetadata: map[string]string{
				"k8s.pod.name":        "test-pod-0",
				"k8s.namespace.name":  "test-namespace",
				"k8s.pod.phase":       "Running",
				"k8s.workload.kind":   "Deployment",
				"k8s.workload.name":   "test-deployment-0",
				"k8s.replicaset.name": "test-replicaset-0",
				"k8s.replicaset.uid":  "test-replicaset-0-uid",
				"k8s.deployment.name": "test-deployment-0",
				"k8s.deployment.uid":  "test-deployment-0-uid",
				"k8s.node.name":       "test-node",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := podWithOwnerReference("ReplicaSet")
			pod.Status.Phase = tt.statusPhase
			pod.Status.Reason = tt.statusReason

			metadataStore := mockMetadataStore(testCaseOptions{
				kind:         "ReplicaSet",
				withParentOR: true,
			})
			logger := zap.NewNop()
			meta := GetMetadata(pod, metadataStore, logger, ContainerMetricsConfig{})

			require.NotNil(t, meta)
			require.Contains(t, meta, experimentalmetricmetadata.ResourceID("test-pod-0-uid"))
			podMeta := meta["test-pod-0-uid"].Metadata

			allExpectedMetadata := make(map[string]string)
			maps.Copy(allExpectedMetadata, commonPodMetadata)
			maps.Copy(allExpectedMetadata, tt.expectedMetadata)
			assert.Equal(t, allExpectedMetadata, podMeta)
		})
	}
}

func TestPodMetadataSkipsContainersWithoutID(t *testing.T) {
	pod := podWithOwnerReference("ReplicaSet")
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{
		{
			Name:  "running",
			Image: "image:1.0",
			State: corev1.ContainerState{
				Running: &corev1.ContainerStateRunning{},
			},
			ContainerID: containerIDWithPrefix("running-id"),
		},
		{
			Name:  "pulling-1",
			Image: "image:1.0",
			State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"},
			},
		},
		{
			Name:  "pulling-2",
			Image: "image:1.0",
			State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"},
			},
		},
	}

	metadataStore := mockMetadataStore(testCaseOptions{
		kind:         "ReplicaSet",
		withParentOR: true,
	})
	meta := GetMetadata(pod, metadataStore, zap.NewNop(), ContainerMetricsConfig{})

	assert.Len(t, meta, 2)
	assert.Contains(t, meta, experimentalmetricmetadata.ResourceID("test-pod-0-uid"))
	assert.Contains(t, meta, experimentalmetricmetadata.ResourceID("running-id"))
	assert.NotContains(t, meta, experimentalmetricmetadata.ResourceID(""))
}

func TestGetPodContainerProperties(t *testing.T) {
	alwaysRestart := corev1.ContainerRestartPolicyAlways
	pod := &corev1.Pod{
		ObjectMeta: v1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "test-namespace",
			UID:       types.UID("test-pod-uid"),
		},
		Spec: corev1.PodSpec{
			NodeName: "test-node",
			InitContainers: []corev1.Container{
				{Name: "regular-init"},
				{Name: "my-sidecar", RestartPolicy: &alwaysRestart},
			},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "app", ContainerID: "docker://app-id"},
			},
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "regular-init", ContainerID: "docker://regular-init-id"},
				{Name: "my-sidecar", ContainerID: "docker://sidecar-id"},
			},
			EphemeralContainerStatuses: []corev1.ContainerStatus{
				{Name: "debugger", ContainerID: "docker://debugger-id"},
			},
		},
	}

	// Default: only regular containers.
	props := getPodContainerProperties(pod, zap.NewNop(), ContainerMetricsConfig{})
	assert.Contains(t, props, experimentalmetricmetadata.ResourceID("app-id"))
	assert.NotContains(t, props, experimentalmetricmetadata.ResourceID("sidecar-id"))
	assert.NotContains(t, props, experimentalmetricmetadata.ResourceID("debugger-id"))
	assert.NotContains(t, props, experimentalmetricmetadata.ResourceID("regular-init-id"))

	// Enabling sidecars includes only the sidecar, not the regular init container.
	props = getPodContainerProperties(pod, zap.NewNop(), ContainerMetricsConfig{CollectSidecarContainerMetrics: true})
	assert.Contains(t, props, experimentalmetricmetadata.ResourceID("app-id"))
	assert.Contains(t, props, experimentalmetricmetadata.ResourceID("sidecar-id"))
	assert.NotContains(t, props, experimentalmetricmetadata.ResourceID("regular-init-id"))

	// Enabling ephemeral and all init containers includes them.
	props = getPodContainerProperties(pod, zap.NewNop(), ContainerMetricsConfig{CollectAllInitContainerMetrics: true, CollectEphemeralContainerMetrics: true})
	assert.Contains(t, props, experimentalmetricmetadata.ResourceID("app-id"))
	assert.Contains(t, props, experimentalmetricmetadata.ResourceID("sidecar-id"))
	assert.Contains(t, props, experimentalmetricmetadata.ResourceID("debugger-id"))
	assert.Contains(t, props, experimentalmetricmetadata.ResourceID("regular-init-id"))
}

func TestGetPodContainerPropertiesSkipsEmptyContainerID(t *testing.T) {
	alwaysRestart := corev1.ContainerRestartPolicyAlways
	pod := &corev1.Pod{
		ObjectMeta: v1.ObjectMeta{Name: "test-pod", Namespace: "test-namespace", UID: types.UID("test-pod-uid")},
		Spec: corev1.PodSpec{
			NodeName:       "test-node",
			InitContainers: []corev1.Container{{Name: "my-sidecar", RestartPolicy: &alwaysRestart}},
		},
		Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "my-sidecar", ContainerID: ""},
			},
			EphemeralContainerStatuses: []corev1.ContainerStatus{
				{Name: "debugger", ContainerID: ""},
			},
		},
	}

	props := getPodContainerProperties(pod, zap.NewNop(), ContainerMetricsConfig{CollectSidecarContainerMetrics: true, CollectEphemeralContainerMetrics: true})
	assert.NotContains(t, props, experimentalmetricmetadata.ResourceID(""))
}

func TestPodContainerStateMetrics(t *testing.T) {
	pod := testutils.NewPodWithContainer(
		"1",
		testutils.NewPodSpecWithContainer("container-name"),
		testutils.NewPodStatusWithContainer("container-name", containerIDWithPrefix("container-id")),
	)

	mbc := metadata.NewDefaultMetricsBuilderConfig()
	mbc.Metrics.K8sContainerStatusState.Enabled = true
	ts := pcommon.Timestamp(time.Now().UnixNano())
	mb := metadata.NewMetricsBuilder(mbc, receivertest.NewNopSettings(metadata.Type))
	RecordMetrics(zap.NewNop(), mb, pod, ts, ContainerMetricsConfig{})
	m := mb.Emit()

	expected, err := golden.ReadMetrics(filepath.Join("testdata", "expected_container_state.yaml"))
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expected, m,
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreScopeMetricsOrder(),
	),
	)
}

func TestPodContainerReasonMetrics(t *testing.T) {
	pod := testutils.NewPodWithContainer(
		"1",
		testutils.NewPodSpecWithContainer("container-name"),
		&corev1.PodStatus{
			Phase: corev1.PodSucceeded,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:        "container-name",
					Image:       "container-image-name",
					ContainerID: containerIDWithPrefix("container-id"),
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"},
					},
				},
			},
		},
	)

	mbc := metadata.NewDefaultMetricsBuilderConfig()
	mbc.Metrics.K8sContainerStatusReason.Enabled = true
	ts := pcommon.Timestamp(time.Now().UnixNano())
	mb := metadata.NewMetricsBuilder(mbc, receivertest.NewNopSettings(metadata.Type))
	RecordMetrics(zap.NewNop(), mb, pod, ts, ContainerMetricsConfig{})
	m := mb.Emit()

	expected, err := golden.ReadMetrics(filepath.Join("testdata", "expected_container_reason.yaml"))
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(expected, m,
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreResourceMetricsOrder(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreScopeMetricsOrder(),
	),
	)
}

func TestGetIDForCache(t *testing.T) {
	ns := "namespace"
	resName := "resName"

	actual := getIDForCache(ns, resName)

	require.Equal(t, ns+"/"+resName, actual)
}

func TestGetObjectFromStore_ObjectInClusterWideStore(t *testing.T) {
	ms := metadata.NewStore()

	store := &testutils.MockStore{
		Cache: map[string]any{},
	}

	ms.Setup(gvk.Job, metadata.ClusterWideInformerKey, store)
	store.Cache["test-namespace/test-job-0"] = testutils.NewJob("0")

	obj, err := getObjectFromStore("test-namespace", "test-job-0", ms.Get(gvk.Job))

	require.NoError(t, err)
	require.NotNil(t, obj)
}

func TestGetObjectFromStore_ObjectInNamespacedStore(t *testing.T) {
	ms := metadata.NewStore()

	store := &testutils.MockStore{
		Cache: map[string]any{},
	}

	ms.Setup(gvk.Job, "test-namespace", store)
	store.Cache["test-namespace/test-job-0"] = testutils.NewJob("0")

	obj, err := getObjectFromStore("test-namespace", "test-job-0", ms.Get(gvk.Job))

	require.NoError(t, err)
	require.NotNil(t, obj)
}

func TestGetObjectFromStore_ObjectNotFound(t *testing.T) {
	ms := metadata.NewStore()

	store := &testutils.MockStore{
		Cache: map[string]any{},
	}

	ms.Setup(gvk.Job, "other-test-namespace", store)
	store.Cache["test-namespace/test-job-0"] = testutils.NewJob("0")

	obj, err := getObjectFromStore("test-namespace", "test-job-0", ms.Get(gvk.Job))

	require.NoError(t, err)
	require.Nil(t, obj)
}

func TestGetObjectFromStore_ReturnsError(t *testing.T) {
	ms := metadata.NewStore()

	store := &testutils.MockStore{
		Cache: map[string]any{},
	}

	store.WantErr = true

	ms.Setup(gvk.Job, "test-namespace", store)
	store.Cache["test-namespace/test-job-0"] = testutils.NewJob("0")

	obj, err := getObjectFromStore("test-namespace", "test-job-0", ms.Get(gvk.Job))

	require.Error(t, err)
	require.Nil(t, obj)
}
