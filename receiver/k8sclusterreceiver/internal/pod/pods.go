// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pod // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/pod"

import (
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/maps"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/experimentalmetricmetadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/constants"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/container"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/gvk"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/service"
)

const (
	// Keys for pod metadata and entity attributes. These are NOT used by resource attributes.
	podCreationTime = "pod.creation_timestamp"
	podPhase        = "k8s.pod.phase"
	podStatusReason = "k8s.pod.status_reason"
)

// ContainerMetricsConfig controls which non-primary pod containers are included when collecting
// k8s.container metrics and entities. All are opt-in to preserve the receiver's default output.
type ContainerMetricsConfig struct {
	// CollectSidecarContainerMetrics includes sidecar containers (init containers with
	// restartPolicy: Always) when true.
	CollectSidecarContainerMetrics bool `mapstructure:"collect_sidecar_container_metrics"`
	// CollectAllInitContainerMetrics includes all init containers (regular and sidecar) when true.
	CollectAllInitContainerMetrics bool `mapstructure:"collect_all_init_container_metrics"`
	// CollectEphemeralContainerMetrics includes ephemeral (debug) containers when true.
	CollectEphemeralContainerMetrics bool `mapstructure:"collect_ephemeral_container_metrics"`
}

// collectInitContainers reports whether any init containers (sidecar or regular) are collected.
func (cfg ContainerMetricsConfig) collectInitContainers() bool {
	return cfg.CollectSidecarContainerMetrics || cfg.CollectAllInitContainerMetrics
}

// Transform transforms the pod to remove the fields that we don't use to reduce RAM utilization.
// IMPORTANT: Make sure to update this function before using new pod fields.
func Transform(pod *corev1.Pod, cfg ContainerMetricsConfig) *corev1.Pod {
	newPod := &corev1.Pod{
		ObjectMeta: metadata.TransformObjectMeta(pod.ObjectMeta),
		Spec: corev1.PodSpec{
			NodeName: pod.Spec.NodeName,
		},
		Status: corev1.PodStatus{
			Phase:    pod.Status.Phase,
			QOSClass: pod.Status.QOSClass,
			Reason:   pod.Status.Reason,
		},
	}
	for i := range pod.Status.ContainerStatuses {
		cs := &pod.Status.ContainerStatuses[i]
		newPod.Status.ContainerStatuses = append(newPod.Status.ContainerStatuses, corev1.ContainerStatus{
			Name:                 cs.Name,
			Image:                cs.Image,
			ContainerID:          cs.ContainerID,
			RestartCount:         cs.RestartCount,
			Ready:                cs.Ready,
			State:                cs.State,
			LastTerminationState: cs.LastTerminationState,
		})
	}
	for i := range pod.Spec.Containers {
		c := &pod.Spec.Containers[i]
		newPod.Spec.Containers = append(newPod.Spec.Containers, corev1.Container{
			Name:  c.Name,
			Image: c.Image,
			Resources: corev1.ResourceRequirements{
				Requests: c.Resources.Requests,
				Limits:   c.Resources.Limits,
			},
		})
	}

	// Init containers to collect: sidecars (init containers with restartPolicy: Always) when
	// CollectSidecarContainerMetrics is set, and every init container when CollectAllInitContainerMetrics is
	// set. All are opt-in, so the default output is unchanged.
	if cfg.collectInitContainers() {
		initNames := make(map[string]struct{})
		for _, c := range collectedInitContainers(pod, cfg) {
			initNames[c.Name] = struct{}{}
			newPod.Spec.InitContainers = append(newPod.Spec.InitContainers, corev1.Container{
				Name:          c.Name,
				Image:         c.Image,
				RestartPolicy: c.RestartPolicy,
				Resources: corev1.ResourceRequirements{
					Requests: c.Resources.Requests,
					Limits:   c.Resources.Limits,
				},
			})
		}
		for i := range pod.Status.InitContainerStatuses {
			cs := &pod.Status.InitContainerStatuses[i]
			if _, ok := initNames[cs.Name]; !ok {
				continue
			}
			newPod.Status.InitContainerStatuses = append(newPod.Status.InitContainerStatuses, corev1.ContainerStatus{
				Name:                 cs.Name,
				Image:                cs.Image,
				ContainerID:          cs.ContainerID,
				RestartCount:         cs.RestartCount,
				Ready:                cs.Ready,
				State:                cs.State,
				LastTerminationState: cs.LastTerminationState,
			})
		}
	}

	// Ephemeral (debug) containers are kept only when explicitly enabled.
	if cfg.CollectEphemeralContainerMetrics {
		for i := range pod.Spec.EphemeralContainers {
			c := &pod.Spec.EphemeralContainers[i]
			newPod.Spec.EphemeralContainers = append(newPod.Spec.EphemeralContainers, corev1.EphemeralContainer{
				EphemeralContainerCommon: corev1.EphemeralContainerCommon{
					Name:  c.Name,
					Image: c.Image,
					Resources: corev1.ResourceRequirements{
						Requests: c.Resources.Requests,
						Limits:   c.Resources.Limits,
					},
				},
			})
		}
		for i := range pod.Status.EphemeralContainerStatuses {
			cs := &pod.Status.EphemeralContainerStatuses[i]
			newPod.Status.EphemeralContainerStatuses = append(newPod.Status.EphemeralContainerStatuses, corev1.ContainerStatus{
				Name:                 cs.Name,
				Image:                cs.Image,
				ContainerID:          cs.ContainerID,
				RestartCount:         cs.RestartCount,
				Ready:                cs.Ready,
				State:                cs.State,
				LastTerminationState: cs.LastTerminationState,
			})
		}
	}

	return newPod
}

// collectedInitContainers returns the init containers whose metrics should be collected given cfg:
// all init containers when CollectAllInitContainerMetrics is set, otherwise only sidecars (init
// containers with restartPolicy: Always, GA since Kubernetes 1.29) when CollectSidecarContainerMetrics
// is set.
func collectedInitContainers(pod *corev1.Pod, cfg ContainerMetricsConfig) []*corev1.Container {
	var containers []*corev1.Container
	for i := range pod.Spec.InitContainers {
		c := &pod.Spec.InitContainers[i]
		isSidecar := c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
		if cfg.CollectAllInitContainerMetrics || (cfg.CollectSidecarContainerMetrics && isSidecar) {
			containers = append(containers, c)
		}
	}
	return containers
}

func RecordMetrics(logger *zap.Logger, mb *metadata.MetricsBuilder, pod *corev1.Pod, ts pcommon.Timestamp, cfg ContainerMetricsConfig) {
	e := metadata.NewK8sPodEntity(string(pod.UID))
	e.SetK8sPodName(pod.Name)
	e.SetK8sPodQosClass(string(pod.Status.QOSClass))
	e.SetK8sNamespaceName(pod.Namespace)
	e.SetK8sNodeName(pod.Spec.NodeName)
	eb := mb.ForK8sPod(e)
	eb.RecordK8sPodPhaseDataPoint(ts, int64(phaseToInt(pod.Status.Phase)))
	eb.RecordK8sPodStatusReasonDataPoint(ts, int64(reasonToInt(pod.Status.Reason)))
	eb.Emit()

	for i := range pod.Spec.Containers {
		c := pod.Spec.Containers[i]
		container.RecordSpecMetrics(logger, mb, c, pod, ts)
	}
	if cfg.collectInitContainers() {
		for _, c := range collectedInitContainers(pod, cfg) {
			container.RecordSpecMetrics(logger, mb, *c, pod, ts)
		}
	}
	if cfg.CollectEphemeralContainerMetrics {
		for i := range pod.Spec.EphemeralContainers {
			c := corev1.Container(pod.Spec.EphemeralContainers[i].EphemeralContainerCommon)
			container.RecordSpecMetrics(logger, mb, c, pod, ts)
		}
	}
}

func reasonToInt(reason string) int32 {
	switch reason {
	case "Evicted":
		return 1
	case "NodeAffinity":
		return 2
	case "NodeLost":
		return 3
	case "Shutdown":
		return 4
	case "UnexpectedAdmissionError":
		return 5
	// OutOfcpu and OutOfmemory are set by the kubelet when it rejects a pod at admission
	// because the node lacks the requested CPU or memory (see OutOfCPU and OutOfMemory in
	// kubernetes/pkg/kubelet/lifecycle/predicate.go). They are numbered after Unknown (6)
	// so that the existing values keep their meaning.
	case "OutOfcpu":
		return 7
	case "OutOfmemory":
		return 8
	default:
		return 6
	}
}

func phaseToInt(phase corev1.PodPhase) int32 {
	switch phase {
	case corev1.PodPending:
		return 1
	case corev1.PodRunning:
		return 2
	case corev1.PodSucceeded:
		return 3
	case corev1.PodFailed:
		return 4
	case corev1.PodUnknown:
		return 5
	default:
		return 5
	}
}

// GetMetadata returns all metadata associated with the pod.
func GetMetadata(pod *corev1.Pod, mc *metadata.Store, logger *zap.Logger, cfg ContainerMetricsConfig) map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata {
	meta := map[string]string{}
	for k, v := range pod.Labels {
		meta[fmt.Sprintf("k8s.pod.label.%s", k)] = v
	}

	meta[podCreationTime] = pod.CreationTimestamp.Format(time.RFC3339)
	phase := pod.Status.Phase
	if phase == "" {
		phase = corev1.PodUnknown
	}
	meta[podPhase] = string(phase)
	reason := pod.Status.Reason
	if reason != "" {
		meta[podStatusReason] = reason
	}

	meta[string(conventions.K8SNodeNameKey)] = pod.Spec.NodeName

	for _, or := range pod.OwnerReferences {
		kind := strings.ToLower(or.Kind)
		meta[metadata.GetOTelNameFromKind(kind)] = or.Name
		meta[metadata.GetOTelUIDFromKind(kind)] = string(or.UID)

		// defer syncing replicaset and job workload metadata.
		if or.Kind == constants.K8sKindReplicaSet || or.Kind == constants.K8sKindJob {
			continue
		}
		meta[constants.K8sKeyWorkLoadKind] = or.Kind
		meta[constants.K8sKeyWorkLoadName] = or.Name
	}

	if store := mc.Get(gvk.Service); store != nil {
		meta = maps.MergeStringMaps(meta, service.GetPodServiceTags(pod, store))
	}

	if store := mc.Get(gvk.Job); store != nil {
		meta = maps.MergeStringMaps(meta, collectPodJobProperties(pod, store, logger))
	}

	if store := mc.Get(gvk.ReplicaSet); store != nil {
		meta = maps.MergeStringMaps(meta, collectPodReplicaSetProperties(pod, store, logger))
	}

	meta[string(conventions.K8SNamespaceNameKey)] = pod.Namespace
	meta[string(conventions.K8SPodNameKey)] = pod.Name

	podID := experimentalmetricmetadata.ResourceID(pod.UID)
	return metadata.MergeKubernetesMetadataMaps(map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata{
		podID: {
			EntityType:    "k8s.pod",
			ResourceIDKey: string(conventions.K8SPodUIDKey),
			ResourceID:    podID,
			Metadata:      meta,
		},
	}, getPodContainerProperties(pod, logger, cfg))
}

// collectPodJobProperties checks if pod owner of type Job is cached. Check owners reference
// on Job to see if it was created by a CronJob. Sync metadata accordingly.
func collectPodJobProperties(pod *corev1.Pod, jobStores map[string]cache.Store, logger *zap.Logger) map[string]string {
	jobRef := findOwnerWithKind(pod.OwnerReferences, constants.K8sKindJob)
	if jobRef != nil {
		var job any
		var err error

		job, err = getObjectFromStore(pod.Namespace, jobRef.Name, jobStores)
		if err != nil {
			logError(err, jobRef, pod.UID, logger)
			return nil
		} else if job == nil {
			logDebug(jobRef, pod.UID, logger)
			return nil
		}

		jobObj, ok := job.(*batchv1.Job)
		// in practice the conversion should not fail, but checking just to be safe
		if !ok {
			logError(fmt.Errorf("cannot cast %T to *batchv1.Job", job), jobRef, pod.UID, logger)
			return nil
		}
		if cronJobRef := findOwnerWithKind(jobObj.OwnerReferences, constants.K8sKindCronJob); cronJobRef != nil {
			return getWorkloadProperties(cronJobRef, string(conventions.K8SCronJobNameKey))
		}
		return getWorkloadProperties(jobRef, string(conventions.K8SJobNameKey))
	}
	return nil
}

// collectPodReplicaSetProperties checks if pod owner of type ReplicaSet is cached. Check owners reference
// on ReplicaSet to see if it was created by a Deployment. Sync metadata accordingly.
func collectPodReplicaSetProperties(pod *corev1.Pod, replicaSetStores map[string]cache.Store, logger *zap.Logger) map[string]string {
	rsRef := findOwnerWithKind(pod.OwnerReferences, constants.K8sKindReplicaSet)
	if rsRef != nil {
		var replicaSet any
		var err error

		replicaSet, err = getObjectFromStore(pod.Namespace, rsRef.Name, replicaSetStores)
		if err != nil {
			logError(err, rsRef, pod.UID, logger)
			return nil
		} else if replicaSet == nil {
			logDebug(rsRef, pod.UID, logger)
			return nil
		}

		replicaSetObj, ok := replicaSet.(*appsv1.ReplicaSet)
		// in practice the conversion should not fail, but checking just to be safe
		if !ok {
			logError(fmt.Errorf("cannot cast %T to *appsv1.ReplicaSet", replicaSet), rsRef, pod.UID, logger)
			return nil
		}
		if deployRef := findOwnerWithKind(replicaSetObj.OwnerReferences, constants.K8sKindDeployment); deployRef != nil {
			return getWorkloadProperties(deployRef, string(conventions.K8SDeploymentNameKey))
		}
		return getWorkloadProperties(rsRef, string(conventions.K8SReplicaSetNameKey))
	}
	return nil
}

func logDebug(ref *v1.OwnerReference, podUID types.UID, logger *zap.Logger) {
	logger.Debug(
		"Resource does not exist in store, properties from it will not be synced.",
		zap.String(string(conventions.K8SPodUIDKey), string(podUID)),
		zap.String(string(conventions.K8SJobUIDKey), string(ref.UID)),
	)
}

func logError(err error, ref *v1.OwnerReference, podUID types.UID, logger *zap.Logger) {
	logger.Error(
		"Failed to get resource from store, properties from it will not be synced.",
		zap.String(string(conventions.K8SPodUIDKey), string(podUID)),
		zap.String(string(conventions.K8SJobUIDKey), string(ref.UID)),
		zap.Error(err),
	)
}

// getWorkloadProperties returns workload metadata for provided owner reference.
func getWorkloadProperties(ref *v1.OwnerReference, labelKey string) map[string]string {
	uidKey := metadata.GetOTelUIDFromKind(strings.ToLower(ref.Kind))
	return map[string]string{
		constants.K8sKeyWorkLoadKind: ref.Kind,
		constants.K8sKeyWorkLoadName: ref.Name,
		labelKey:                     ref.Name,
		uidKey:                       string(ref.UID),
	}
}

func getPodContainerProperties(pod *corev1.Pod, logger *zap.Logger, cfg ContainerMetricsConfig) map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata {
	km := map[experimentalmetricmetadata.ResourceID]*metadata.KubernetesMetadata{}
	for i := range pod.Status.ContainerStatuses {
		cs := pod.Status.ContainerStatuses[i]
		// Containers that haven't been created by the runtime yet have no ID to identify them by.
		if cs.ContainerID == "" {
			continue
		}
		md := container.GetMetadata(pod, cs, logger)
		km[md.ResourceID] = md
	}

	if cfg.collectInitContainers() {
		initNames := make(map[string]struct{})
		for _, c := range collectedInitContainers(pod, cfg) {
			initNames[c.Name] = struct{}{}
		}
		for i := range pod.Status.InitContainerStatuses {
			cs := pod.Status.InitContainerStatuses[i]
			if _, ok := initNames[cs.Name]; !ok {
				continue
			}
			// Skip containers without an ID: the container entity is keyed on container.id, so an
			// empty ID has no stable identity and would collide with other not-yet-started containers.
			if cs.ContainerID == "" {
				continue
			}
			md := container.GetMetadata(pod, cs, logger)
			km[md.ResourceID] = md
		}
	}

	if cfg.CollectEphemeralContainerMetrics {
		for i := range pod.Status.EphemeralContainerStatuses {
			cs := pod.Status.EphemeralContainerStatuses[i]
			if cs.ContainerID == "" {
				continue
			}
			md := container.GetMetadata(pod, cs, logger)
			km[md.ResourceID] = md
		}
	}
	return km
}

// getIDForCache returns keys to lookup resources from the cache exposed
// by shared informers.
func getIDForCache(namespace, resourceName string) string {
	return fmt.Sprintf("%s/%s", namespace, resourceName)
}

// getObjectFromStore retrieves the requested object from the given stores.
// first, the object is attempted to be retrieved from the store for all namespaces,
// and if it is not found there, the namespace-specific store is used
func getObjectFromStore(namespace, objName string, stores map[string]cache.Store) (any, error) {
	for _, storeKey := range [2]string{metadata.ClusterWideInformerKey, namespace} {
		if store, ok := stores[storeKey]; ok {
			obj, exists, err := store.GetByKey(getIDForCache(namespace, objName))
			if err != nil {
				return nil, err
			}
			if exists {
				return obj, nil
			}
		}
	}
	return nil, nil
}

// findOwnerWithKind returns the OwnerReference of the matching kind from
// the provided list of owner references.
func findOwnerWithKind(ors []v1.OwnerReference, kind string) *v1.OwnerReference {
	for _, or := range ors {
		if or.Kind == kind {
			return &or
		}
	}
	return nil
}
