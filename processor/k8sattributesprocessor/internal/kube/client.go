// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kube // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/distribution/reference"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/otel/attribute"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"
	api_v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	clientmeta "k8s.io/client-go/metadata"
	"k8s.io/client-go/tools/cache"

	dcommon "github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/docker"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadata"
)

// WatchClient is the main interface provided by this package to a kubernetes cluster.
type WatchClient struct {
	m       sync.RWMutex
	changes changeSet

	nodeIPMu               sync.Mutex
	nodeIPRefs             map[string]int      // node IP -> number of cached pods on that node
	podHostIPs             map[string][]string // pod UID -> the node IPs it was counted under
	deleteMut              sync.Mutex
	logger                 *zap.Logger
	kc                     kubernetes.Interface
	mc                     clientmeta.Interface
	informer               cache.SharedInformer
	namespaceInformer      cache.SharedInformer
	nodeInformer           cache.SharedInformer
	deploymentInformer     cache.SharedInformer
	statefulsetInformer    cache.SharedInformer
	daemonsetInformer      cache.SharedInformer
	jobInformer            cache.SharedInformer
	cronJobInformer        cache.SharedInformer
	hpaInformer            cache.SharedInformer
	replicasetInformer     cache.SharedInformer
	cronJobRegex           *regexp.Regexp
	deleteQueue            []deleteRequest
	stopCh                 chan struct{}
	waitForMetadata        bool
	waitForMetadataTimeout time.Duration
	watchSyncPeriod        time.Duration
	podDeleteGracePeriod   time.Duration
	kubelet                KubeletConfig
	kubeletPods            map[string]*api_v1.Pod
	kubeletPodLister       podLister
	podLabelSelector       labels.Selector
	podFieldSelector       fields.Selector

	// A map containing Pod related data, used to associate them with resources.
	// Key can be either an IP address or Pod UID
	Pods         map[PodIdentifier]*Pod
	Rules        ExtractionRules
	Filters      Filters
	Associations []Association
	Exclude      Excludes

	// A map containing Namespace related data, used to associate them with resources.
	// Key is namespace name
	Namespaces map[string]*Namespace

	// A map containing Node related data, used to associate them with resources.
	// Key is node name
	Nodes map[string]*Node

	// A map containing Deployment related data, used to associate them with resources.
	// Key is deployment uid
	Deployments map[string]*Deployment

	// A map containing StatefulSet related data, used to associate them with resources.
	// Key is statefulset uid
	StatefulSets map[string]*StatefulSet

	// A map containing DaemonSet related data, used to associate them with resources.
	// Key is daemonset uid
	DaemonSets map[string]*DaemonSet

	// A map containing job related data, used to associate them with resources.
	// Key is job uid
	Jobs map[string]*Job

	// A map containing CronJob related data, used to associate them with resources.
	// Key is cronjob uid
	CronJobs map[string]*CronJob

	// A map containing ReplicaSets related data, used to associate them with resources.
	// Key is replicaset uid
	ReplicaSets map[string]*ReplicaSet

	// A map containing HorizontalPodAutoscaler related data, used to associate them with resources.
	// Key is horizontalpodautoscaler uid
	HPAs map[string]*HPA

	telemetryBuilder *metadata.TelemetryBuilder
}

// Extract CronJob name from the Job name. Job name is created using
// format: [cronjob-name]-[time-hash-int]
// time-hash-int is the unix timestamp in minutes of the job creation time
// 8 digits will last until 2160, we are safe for a while
var cronJobRegex = regexp.MustCompile(`^(.*)-(\d{8})$`)

// cronJobSuffixTimeSkewMinutes is the maximum allowed difference
// in minutes between pod creation time and the timestamp suffix
// in the job name (created by cronjob)
// If the suffix falls outside of the range, it is assumed that it's not a cronjob
// (i.e. the suffix is human generated, like a date 20260407)
const cronJobSuffixTimeSkewMinutes int64 = 60 * 24 // 1 day

// podTemplateHashLabel contains the label that K8s Deployment
// controller adds to ReplicaSets to ensure that child ReplicaSets
// do not overlap. ReplicaSet name is constructed as [deployment-name]-[podTemplateHash]
// K8s doc ref: https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#pod-template-hash-label
// K8s code ref: https://github.com/kubernetes/kubernetes/blob/b31119d205a839aab40b2d819a58d4fabacd9b47/pkg/controller/deployment/sync.go#L207
const podTemplateHashLabel = "pod-template-hash"

var errCannotRetrieveImage = errors.New("cannot retrieve image name")

type InformersFactoryList struct {
	newInformer           InformerProvider
	newNamespaceInformer  InformerProviderNamespace
	newReplicaSetInformer InformerProviderWorkload
}

// New initializes a new k8s Client.
func New(
	set component.TelemetrySettings,
	apiCfg k8sconfig.APIConfig,
	rules ExtractionRules,
	filters Filters,
	associations []Association,
	exclude Excludes,
	newClientSet APIClientsetProvider,
	informersFactory InformersFactoryList,
	waitForMetadata bool,
	waitForMetadataTimeout time.Duration,
	watchSyncPeriod time.Duration,
	podDeleteGracePeriod time.Duration,
	kubelet KubeletConfig,
) (Client, error) {
	telemetryBuilder, err := metadata.NewTelemetryBuilder(set)
	if err != nil {
		return nil, err
	}

	c := &WatchClient{
		logger:                 set.Logger,
		Rules:                  rules,
		Filters:                filters,
		Associations:           associations,
		Exclude:                exclude,
		cronJobRegex:           cronJobRegex,
		stopCh:                 make(chan struct{}),
		telemetryBuilder:       telemetryBuilder,
		waitForMetadata:        waitForMetadata,
		waitForMetadataTimeout: waitForMetadataTimeout,
		watchSyncPeriod:        watchSyncPeriod,
		podDeleteGracePeriod:   podDeleteGracePeriod,
		kubelet:                kubelet,
	}

	c.Pods = map[PodIdentifier]*Pod{}
	c.Namespaces = map[string]*Namespace{}
	c.Nodes = map[string]*Node{}
	c.ReplicaSets = map[string]*ReplicaSet{}
	c.Deployments = map[string]*Deployment{}
	c.StatefulSets = map[string]*StatefulSet{}
	c.DaemonSets = map[string]*DaemonSet{}
	c.Jobs = map[string]*Job{}
	c.CronJobs = map[string]*CronJob{}
	c.HPAs = map[string]*HPA{}

	labelSelector, fieldSelector, err := selectorsFromFilters(c.Filters)
	if err != nil {
		return nil, err
	}
	c.podLabelSelector = labelSelector
	c.podFieldSelector = fieldSelector
	set.Logger.Info(
		"k8s filtering",
		zap.String("labelSelector", labelSelector.String()),
		zap.String("fieldSelector", fieldSelector.String()),
	)
	if kubelet.Enabled {
		if kubelet.Endpoint == "" && c.Filters.Node == "" {
			return nil, errors.New("kubelet requires filter.node or kubelet.endpoint")
		}
		c.kubeletPods = map[string]*api_v1.Pod{}
		c.kubeletPodLister, err = newKubeletPodLister(apiCfg, kubelet, c.Filters.Node, c.logger)
		if err != nil {
			return nil, err
		}
	} else if informersFactory.newInformer == nil {
		informersFactory.newInformer = func(client kubernetes.Interface, ns string, ls labels.Selector, fs fields.Selector) cache.SharedInformer {
			return newSharedInformer(client, ns, ls, fs, watchSyncPeriod)
		}
	}

	if informersFactory.newNamespaceInformer == nil {
		switch {
		case c.extractNamespaceLabelsAnnotations():
			// if rules to extract metadata from namespace is configured use namespace shared informer containing
			// all namespaces including kube-system which contains cluster uid information (kube-system-uid)
			informersFactory.newNamespaceInformer = func(client clientmeta.Interface) cache.SharedInformer {
				return newNamespaceSharedInformer(client, watchSyncPeriod)
			}
		case rules.ClusterUID:
			// use kube-system shared informer to only watch kube-system namespace
			// reducing overhead of watching all the namespaces
			informersFactory.newNamespaceInformer = func(client clientmeta.Interface) cache.SharedInformer {
				return newKubeSystemSharedInformer(client, watchSyncPeriod)
			}
		default:
			informersFactory.newNamespaceInformer = NewNoOpInformer
		}
	}

	// Enable the ReplicaSet informer when any of the following applies:
	//   1) DeploymentUID is enabled
	//   2) Deployment labels or annotations are configured for extraction — those fields live on the Deployment
	//      resource, so we must associate Pods with Deployments through ReplicaSets first.
	// For DeploymentName only, deployment names are always derived from the ReplicaSet name heuristic,
	// so no informer is needed.
	needReplicaSetInformer := c.Rules.DeploymentUID ||
		c.extractDeploymentLabelsAnnotations() ||
		c.extractReplicaSetLabelsAnnotations()
	needNamespaceInformer := c.extractNamespaceLabelsAnnotations() || rules.ClusterUID
	needNodeInformer := c.extractNodeLabelsAnnotations() || c.extractNodeUID()
	needDeploymentInformer := c.extractDeploymentLabelsAnnotations()
	needStatefulSetInformer := c.extractStatefulSetLabelsAnnotations()
	needDaemonSetInformer := c.extractDaemonSetLabelsAnnotations()
	needJobInformer := c.extractJobLabelsAnnotations() || rules.CronJobUID || c.extractCronJobLabelsAnnotations()
	needCronJobInformer := c.extractCronJobLabelsAnnotations()
	needHPAInformer := c.extractHPALabelsAnnotations()
	needAPIClient := !kubelet.Enabled ||
		needNamespaceInformer ||
		needReplicaSetInformer ||
		needNodeInformer ||
		needDeploymentInformer ||
		needStatefulSetInformer ||
		needDaemonSetInformer ||
		needJobInformer ||
		needCronJobInformer ||
		needHPAInformer

	if needAPIClient {
		if newClientSet == nil {
			newClientSet = k8sconfig.MakeClientBundle
		}
		var bundle k8sconfig.ClientBundle
		bundle, err = newClientSet(apiCfg)
		if err != nil {
			return nil, err
		}
		c.kc = bundle.K8s
		c.mc = bundle.Meta
	}

	if !kubelet.Enabled {
		c.informer = informersFactory.newInformer(c.kc, c.Filters.Namespace, labelSelector, fieldSelector)
		err = c.informer.SetTransform(
			func(object any) (any, error) {
				originalPod, success := object.(*api_v1.Pod)
				if !success { // means this is a cache.DeletedFinalStateUnknown, in which case we do nothing
					return object, nil
				}

				return removeUnnecessaryPodData(originalPod, c.Rules), nil
			},
		)
		if err != nil {
			return nil, err
		}
	}

	c.namespaceInformer = informersFactory.newNamespaceInformer(c.mc)

	if needReplicaSetInformer {
		if informersFactory.newReplicaSetInformer == nil {
			informersFactory.newReplicaSetInformer = func(client clientmeta.Interface, namespace string) cache.SharedInformer {
				return newReplicaSetSharedInformer(client, namespace, watchSyncPeriod)
			}
		}

		c.replicasetInformer = informersFactory.newReplicaSetInformer(c.mc, c.Filters.Namespace)
		if c.replicasetInformer == nil {
			return nil, errors.New("failed to create ReplicaSet informer")
		}
	}

	if needNodeInformer {
		c.nodeInformer = newNodeSharedInformer(c.mc, c.Filters.Node, watchSyncPeriod)
	}

	if needDeploymentInformer {
		c.deploymentInformer = newDeploymentSharedInformer(c.mc, c.Filters.Namespace, watchSyncPeriod)
	}

	if needStatefulSetInformer {
		c.statefulsetInformer = newStatefulSetSharedInformer(c.mc, c.Filters.Namespace, watchSyncPeriod)
	}

	if needDaemonSetInformer {
		c.daemonsetInformer = newDaemonSetSharedInformer(c.mc, c.Filters.Namespace, watchSyncPeriod)
	}

	// The Job informer is also required to resolve CronJob label/annotation extraction, since a
	// Pod's CronJob UID is only available via the owning Job's owner references.
	if needJobInformer {
		c.jobInformer = newJobSharedInformer(c.mc, c.Filters.Namespace, watchSyncPeriod)
	}

	if needCronJobInformer {
		c.cronJobInformer = newCronJobSharedInformer(c.mc, c.Filters.Namespace, watchSyncPeriod)
	}

	if needHPAInformer {
		c.hpaInformer = newHPASharedInformer(c.mc, c.Filters.Namespace, watchSyncPeriod)
	}
	return c, err
}

// Start registers pod event handlers and starts watching the kubernetes cluster for pod changes.
func (c *WatchClient) Start() error {
	// Start the delete loop for cleaning up old pods from cache
	go c.deleteLoop(time.Second*30, c.podDeleteGracePeriod)

	synced := make([]cache.InformerSynced, 0)
	// start the replicaSet informer first, as the replica sets need to be
	// present at the time the pods are handled, to correctly establish the connection between pods and deployments
	if c.replicasetInformer != nil {
		reg, err := c.replicasetInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handleReplicaSetAdd,
			UpdateFunc: c.handleReplicaSetUpdate,
			DeleteFunc: c.handleReplicaSetDelete,
		})
		if err != nil {
			return err
		}
		synced = append(synced, reg.HasSynced)
		go c.replicasetInformer.Run(c.stopCh)
	}

	reg, err := c.namespaceInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.handleNamespaceAdd,
		UpdateFunc: c.handleNamespaceUpdate,
		DeleteFunc: c.handleNamespaceDelete,
	})
	if err != nil {
		return err
	}
	synced = append(synced, reg.HasSynced)
	go c.namespaceInformer.Run(c.stopCh)

	if c.nodeInformer != nil {
		reg, err = c.nodeInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handleNodeAdd,
			UpdateFunc: c.handleNodeUpdate,
			DeleteFunc: c.handleNodeDelete,
		})
		if err != nil {
			return err
		}
		synced = append(synced, reg.HasSynced)
		go c.nodeInformer.Run(c.stopCh)
	}

	if c.deploymentInformer != nil {
		reg, err = c.deploymentInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handleDeploymentAdd,
			UpdateFunc: c.handleDeploymentUpdate,
			DeleteFunc: c.handleDeploymentDelete,
		})
		if err != nil {
			return err
		}
		synced = append(synced, reg.HasSynced)
		go c.deploymentInformer.Run(c.stopCh)
	}

	if c.statefulsetInformer != nil {
		reg, err = c.statefulsetInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handleStatefulSetAdd,
			UpdateFunc: c.handleStatefulSetUpdate,
			DeleteFunc: c.handleStatefulSetDelete,
		})
		if err != nil {
			return err
		}
		synced = append(synced, reg.HasSynced)
		go c.statefulsetInformer.Run(c.stopCh)
	}

	if c.daemonsetInformer != nil {
		reg, err = c.daemonsetInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handleDaemonSetAdd,
			UpdateFunc: c.handleDaemonSetUpdate,
			DeleteFunc: c.handleDaemonSetDelete,
		})
		if err != nil {
			return err
		}
		synced = append(synced, reg.HasSynced)
		go c.daemonsetInformer.Run(c.stopCh)
	}

	if c.jobInformer != nil {
		reg, err = c.jobInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handleJobAdd,
			UpdateFunc: c.handleJobUpdate,
			DeleteFunc: c.handleJobDelete,
		})
		if err != nil {
			return err
		}
		synced = append(synced, reg.HasSynced)
		go c.jobInformer.Run(c.stopCh)
	}

	if c.cronJobInformer != nil {
		reg, err = c.cronJobInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handleCronJobAdd,
			UpdateFunc: c.handleCronJobUpdate,
			DeleteFunc: c.handleCronJobDelete,
		})
		if err != nil {
			return err
		}
		synced = append(synced, reg.HasSynced)
		go c.cronJobInformer.Run(c.stopCh)
	}

	var hpaSynced cache.InformerSynced
	if c.hpaInformer != nil {
		reg, err = c.hpaInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handleHPAAdd,
			UpdateFunc: c.handleHPAUpdate,
			DeleteFunc: c.handleHPADelete,
		})
		if err != nil {
			return err
		}
		// HPA metadata is looked up by k8s.hpa.uid at processing time and is not
		// needed to associate pods, so pod handling is not gated on its sync.
		// This prevents a missing HPA list permission from blocking pod metadata.
		// It is still waited on below when wait_for_metadata is enabled.
		hpaSynced = reg.HasSynced
		go c.hpaInformer.Run(c.stopCh)
	}

	var podSynced cache.InformerSynced
	if c.kubelet.Enabled {
		podSynced = c.startKubeletPolling(synced)
	} else {
		reg, err = c.informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.handlePodAdd,
			UpdateFunc: c.handlePodUpdate,
			DeleteFunc: c.handlePodDelete,
		})
		if err != nil {
			return err
		}
		podSynced = reg.HasSynced

		// start the podInformer with the prerequisite of the other informers to be finished first
		go c.runInformerWithDependencies(c.informer, synced)
	}

	if c.waitForMetadata {
		timeoutCh := make(chan struct{})
		t := time.AfterFunc(c.waitForMetadataTimeout, func() {
			close(timeoutCh)
		})
		defer t.Stop()
		// Wait for the Pod informer to be completed.
		// The other informers will already be finished at this point, as the pod informer
		// waits for them be finished before it can run.
		// The HPA informer is not a pod dependency, so wait for it explicitly.
		waitFor := []cache.InformerSynced{podSynced}
		if hpaSynced != nil {
			waitFor = append(waitFor, hpaSynced)
		}
		if !cache.WaitForCacheSync(timeoutCh, waitFor...) {
			return errors.New("failed to wait for caches to sync")
		}
	}
	return nil
}

type podLister interface {
	listPods(context.Context) (*api_v1.PodList, error)
}

func (c *WatchClient) startKubeletPolling(synced []cache.InformerSynced) cache.InformerSynced {
	var once sync.Once
	ready := make(chan struct{})
	markReady := func() { once.Do(func() { close(ready) }) }

	go func() {
		if cache.WaitForCacheSync(c.stopCh, synced...) {
			c.pollKubeletPods(markReady)
		}
	}()

	return func() bool {
		select {
		case <-ready:
			return true
		default:
			return false
		}
	}
}

func (c *WatchClient) pollKubeletPods(markReady func()) {
	ticker := time.NewTicker(c.kubelet.PollInterval)
	defer ticker.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-c.stopCh
		cancel()
	}()

	for {
		if err := c.listKubeletPods(ctx); err != nil {
			c.logger.Warn("failed to list kubelet pods", zap.Error(err))
		} else {
			markReady()
		}

		select {
		case <-ticker.C:
		case <-c.stopCh:
			return
		}
	}
}

func (c *WatchClient) listKubeletPods(ctx context.Context) error {
	podList, err := c.kubeletPodLister.listPods(ctx)
	if err != nil {
		return err
	}
	if podList == nil {
		return errors.New("kubelet pod lister returned nil pod list")
	}
	c.reconcileKubeletPods(podList.Items)
	return nil
}

func (c *WatchClient) reconcileKubeletPods(pods []api_v1.Pod) {
	current := make(map[string]*api_v1.Pod, len(pods))
	for i := range pods {
		if !c.matchesPodFilters(&pods[i]) {
			continue
		}
		// Static pods served by kubelet /pods come from the node's manifest files, not the API
		// server, so they carry no metadata.creationTimestamp. Fall back to status.startTime so
		// k8s.pod.start_time and the creation-time heuristics behave like the informer source.
		if pods[i].CreationTimestamp.IsZero() && pods[i].Status.StartTime != nil {
			pods[i].CreationTimestamp = *pods[i].Status.StartTime
		}
		pod := removeUnnecessaryPodData(&pods[i], c.Rules)
		uid := string(pod.UID)
		if uid == "" {
			continue
		}
		current[uid] = pod
		prev, seen := c.kubeletPods[uid]
		switch {
		case !seen:
			c.handlePodAdd(pod)
		case equality.Semantic.DeepEqual(prev, pod):
			// Kubelet /pods returns the full list on every poll; an unchanged pod is not an update.
		default:
			c.handlePodUpdate(prev, pod)
		}
	}
	for uid, pod := range c.kubeletPods {
		if _, ok := current[uid]; !ok {
			c.handlePodDelete(pod)
		}
	}
	c.kubeletPods = current
}

// matchesPodFilters applies the configured filters to a pod listed from kubelet. The namespace
// filter is checked directly (the informer scopes it via the list namespace); label and field
// filters, including filter.node as spec.nodeName, use the selectors built once in New.
func (c *WatchClient) matchesPodFilters(pod *api_v1.Pod) bool {
	if c.Filters.Namespace != "" && pod.Namespace != c.Filters.Namespace {
		return false
	}
	return c.podLabelSelector.Matches(labels.Set(pod.Labels)) && c.podFieldSelector.Matches(podFieldsSet(pod))
}

func podFieldsSet(pod *api_v1.Pod) fields.Set {
	// Kubelet /pods returns plain pod objects without apiserver field-selector support,
	// so mirror the apiserver's selectable pod fields (pkg/registry/core/pod.ToSelectableFields)
	// to apply the same filters locally.
	podIP := pod.Status.PodIP
	if len(pod.Status.PodIPs) > 0 {
		podIP = pod.Status.PodIPs[0].IP
	}
	return fields.Set{
		"metadata.name":            pod.Name,
		"metadata.namespace":       pod.Namespace,
		podNodeField:               pod.Spec.NodeName,
		"spec.restartPolicy":       string(pod.Spec.RestartPolicy),
		"spec.schedulerName":       pod.Spec.SchedulerName,
		"spec.serviceAccountName":  pod.Spec.ServiceAccountName,
		"spec.hostNetwork":         strconv.FormatBool(pod.Spec.HostNetwork),
		"status.phase":             string(pod.Status.Phase),
		"status.podIP":             podIP,
		"status.nominatedNodeName": pod.Status.NominatedNodeName,
	}
}

// Stop signals the k8s watcher/informer to stop watching for new events.
func (c *WatchClient) Stop() {
	close(c.stopCh)
}

func (c *WatchClient) handlePodAdd(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sPodAdded.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherPodAdded.Add(context.Background(), 1)
	}
	if pod, ok := obj.(*api_v1.Pod); ok {
		c.addOrUpdatePod(pod)
	} else {
		c.logger.Error("object received was not of type api_v1.Pod", zap.Any("received", obj))
	}
	c.m.RLock()
	podTableSize := len(c.Pods)
	c.m.RUnlock()
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sPodTableSize.Record(context.Background(), int64(podTableSize))
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherPodCacheSize.Record(context.Background(), int64(podTableSize))
	}
}

func (c *WatchClient) handlePodUpdate(oldPod, newPod any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sPodUpdated.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherPodUpdated.Add(context.Background(), 1)
	}
	if old, ok := oldPod.(*api_v1.Pod); ok {
		if _, replaced := replacedUID(old, newPod); replaced {
			// Route the old pod through the regular delete path so its entries
			// still honor the delete grace period.
			c.forgetPod(old)
		}
	}
	if pod, ok := newPod.(*api_v1.Pod); ok {
		// TODO: update or remove based on whether container is ready/unready?.
		c.addOrUpdatePod(pod)
	} else {
		c.logger.Error("object received was not of type api_v1.Pod", zap.Any("received", newPod))
	}
	c.m.RLock()
	podTableSize := len(c.Pods)
	c.m.RUnlock()
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sPodTableSize.Record(context.Background(), int64(podTableSize))
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherPodCacheSize.Record(context.Background(), int64(podTableSize))
	}
}

func (c *WatchClient) handlePodDelete(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sPodDeleted.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherPodDeleted.Add(context.Background(), 1)
	}
	if pod, ok := ignoreDeletedFinalStateUnknown(obj).(*api_v1.Pod); ok {
		c.forgetPod(pod)
	} else {
		c.logger.Error("object received was not of type api_v1.Pod", zap.Any("received", obj))
	}
	podTableSize := len(c.Pods)
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sPodTableSize.Record(context.Background(), int64(podTableSize))
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherPodCacheSize.Record(context.Background(), int64(podTableSize))
	}
}

func (c *WatchClient) handleNamespaceAdd(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sNamespaceAdded.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherNamespaceAdded.Add(context.Background(), 1)
	}
	if namespace, ok := obj.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateNamespace(namespace)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Namespace", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleNamespaceUpdate(_, newNamespace any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sNamespaceUpdated.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherNamespaceUpdated.Add(context.Background(), 1)
	}
	if namespace, ok := newNamespace.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateNamespace(namespace)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Namespace", zap.Any("received", newNamespace))
	}
}

func (c *WatchClient) handleNamespaceDelete(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sNamespaceDeleted.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherNamespaceDeleted.Add(context.Background(), 1)
	}
	if namespace, ok := ignoreDeletedFinalStateUnknown(obj).(*meta_v1.PartialObjectMetadata); ok {
		c.m.Lock()
		if ns, ok := c.Namespaces[namespace.Name]; ok {
			// When a namespace is deleted all the pods(and other k8s objects in that namespace) in that namespace are deleted before it.
			// So we wont have any spans that might need namespace annotations and labels.
			// Thats why we dont need an implementation for deleteQueue and gracePeriod for namespaces.
			delete(c.Namespaces, ns.Name)
		}
		c.m.Unlock()
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Namespace", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleNodeAdd(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sNodeAdded.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherNodeAdded.Add(context.Background(), 1)
	}
	if node, ok := obj.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateNode(node)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Node", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleNodeUpdate(_, newNode any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sNodeUpdated.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherNodeUpdated.Add(context.Background(), 1)
	}
	if node, ok := newNode.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateNode(node)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Node", zap.Any("received", newNode))
	}
}

func (c *WatchClient) handleNodeDelete(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sNodeDeleted.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherNodeDeleted.Add(context.Background(), 1)
	}
	if node, ok := ignoreDeletedFinalStateUnknown(obj).(*meta_v1.PartialObjectMetadata); ok {
		c.m.Lock()
		if n, ok := c.Nodes[node.Name]; ok {
			delete(c.Nodes, n.Name)
		}
		c.m.Unlock()
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Node", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleDeploymentAdd(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sDeploymentAdded.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherDeploymentAdded.Add(context.Background(), 1)
	}
	if deployment, ok := obj.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateDeployment(deployment)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Deployment", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleDeploymentUpdate(oldDeployment, newDeployment any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sDeploymentUpdated.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherDeploymentUpdated.Add(context.Background(), 1)
	}
	evictReplacedUID(c, c.Deployments, oldDeployment, newDeployment)
	if deployment, ok := newDeployment.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateDeployment(deployment)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Deployment", zap.Any("received", newDeployment))
	}
}

func (c *WatchClient) handleDeploymentDelete(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sDeploymentDeleted.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherDeploymentDeleted.Add(context.Background(), 1)
	}
	if deployment, ok := ignoreDeletedFinalStateUnknown(obj).(*meta_v1.PartialObjectMetadata); ok {
		c.m.Lock()
		if n, ok := c.Deployments[string(deployment.UID)]; ok {
			delete(c.Deployments, n.UID)
		}
		c.m.Unlock()
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Deployment", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleStatefulSetAdd(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sStatefulsetAdded.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherStatefulsetAdded.Add(context.Background(), 1)
	}
	if statefulset, ok := obj.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateStatefulSet(statefulset)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for StatefulSet", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleStatefulSetUpdate(oldStatefulSet, newStatefulSet any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sStatefulsetUpdated.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherStatefulsetUpdated.Add(context.Background(), 1)
	}
	evictReplacedUID(c, c.StatefulSets, oldStatefulSet, newStatefulSet)
	if statefulset, ok := newStatefulSet.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateStatefulSet(statefulset)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for StatefulSet", zap.Any("received", newStatefulSet))
	}
}

func (c *WatchClient) handleStatefulSetDelete(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sStatefulsetDeleted.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherStatefulsetDeleted.Add(context.Background(), 1)
	}
	if statefulset, ok := ignoreDeletedFinalStateUnknown(obj).(*meta_v1.PartialObjectMetadata); ok {
		c.m.Lock()
		if n, ok := c.StatefulSets[string(statefulset.UID)]; ok {
			delete(c.StatefulSets, n.UID)
		}
		c.m.Unlock()
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for StatefulSet", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleDaemonSetAdd(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sDaemonsetAdded.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherDaemonsetAdded.Add(context.Background(), 1)
	}
	if daemonset, ok := obj.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateDaemonSet(daemonset)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for DaemonSet", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleDaemonSetUpdate(oldDaemonSet, newDaemonSet any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sDaemonsetUpdated.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherDaemonsetUpdated.Add(context.Background(), 1)
	}
	evictReplacedUID(c, c.DaemonSets, oldDaemonSet, newDaemonSet)
	if daemonset, ok := newDaemonSet.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateDaemonSet(daemonset)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for DaemonSet", zap.Any("received", newDaemonSet))
	}
}

func (c *WatchClient) handleDaemonSetDelete(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sDaemonsetDeleted.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherDaemonsetDeleted.Add(context.Background(), 1)
	}
	if daemonset, ok := ignoreDeletedFinalStateUnknown(obj).(*meta_v1.PartialObjectMetadata); ok {
		c.m.Lock()
		if n, ok := c.DaemonSets[string(daemonset.UID)]; ok {
			delete(c.DaemonSets, n.UID)
		}
		c.m.Unlock()
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for DaemonSet", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleJobAdd(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sJobAdded.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherJobAdded.Add(context.Background(), 1)
	}
	if job, ok := obj.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateJob(job)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Job", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleJobUpdate(oldJob, newJob any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sJobUpdated.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherJobUpdated.Add(context.Background(), 1)
	}
	evictReplacedUID(c, c.Jobs, oldJob, newJob)
	if job, ok := newJob.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateJob(job)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Job", zap.Any("received", newJob))
	}
}

func (c *WatchClient) handleJobDelete(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sJobDeleted.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherJobDeleted.Add(context.Background(), 1)
	}
	if job, ok := ignoreDeletedFinalStateUnknown(obj).(*meta_v1.PartialObjectMetadata); ok {
		c.m.Lock()
		if n, ok := c.Jobs[string(job.UID)]; ok {
			delete(c.Jobs, n.UID)
		}
		c.m.Unlock()
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for Job", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleCronJobAdd(obj any) {
	c.telemetryBuilder.K8sWatcherCronjobAdded.Add(context.Background(), 1)
	if cronJob, ok := obj.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateCronJob(cronJob)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for CronJob", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleCronJobUpdate(oldCronJob, newCronJob any) {
	c.telemetryBuilder.K8sWatcherCronjobUpdated.Add(context.Background(), 1)
	evictReplacedUID(c, c.CronJobs, oldCronJob, newCronJob)
	if cronJob, ok := newCronJob.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateCronJob(cronJob)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for CronJob", zap.Any("received", newCronJob))
	}
}

func (c *WatchClient) handleCronJobDelete(obj any) {
	c.telemetryBuilder.K8sWatcherCronjobDeleted.Add(context.Background(), 1)
	if cronJob, ok := ignoreDeletedFinalStateUnknown(obj).(*meta_v1.PartialObjectMetadata); ok {
		c.m.Lock()
		if n, ok := c.CronJobs[string(cronJob.UID)]; ok {
			delete(c.CronJobs, n.UID)
		}
		c.m.Unlock()
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for CronJob", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleHPAAdd(obj any) {
	c.telemetryBuilder.K8sWatcherHpaAdded.Add(context.Background(), 1)
	if hpa, ok := obj.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateHPA(hpa)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for HorizontalPodAutoscaler", zap.Any("received", obj))
	}
}

func (c *WatchClient) handleHPAUpdate(oldHPA, newHPA any) {
	c.telemetryBuilder.K8sWatcherHpaUpdated.Add(context.Background(), 1)
	evictReplacedUID(c, c.HPAs, oldHPA, newHPA)
	if hpa, ok := newHPA.(*meta_v1.PartialObjectMetadata); ok {
		c.addOrUpdateHPA(hpa)
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for HorizontalPodAutoscaler", zap.Any("received", newHPA))
	}
}

func (c *WatchClient) handleHPADelete(obj any) {
	c.telemetryBuilder.K8sWatcherHpaDeleted.Add(context.Background(), 1)
	if hpa, ok := ignoreDeletedFinalStateUnknown(obj).(*meta_v1.PartialObjectMetadata); ok {
		c.m.Lock()
		if n, ok := c.HPAs[string(hpa.UID)]; ok {
			delete(c.HPAs, n.UID)
		}
		c.m.Unlock()
	} else {
		c.logger.Error("object received was not of type PartialObjectMetadata for HorizontalPodAutoscaler", zap.Any("received", obj))
	}
}

func (c *WatchClient) deleteLoop(interval, gracePeriod time.Duration) {
	// This loop runs after N seconds and deletes pods from cache.
	// It iterates over the delete queue and deletes all that aren't
	// in the grace period anymore.
	for {
		select {
		case <-time.After(interval):
			c.deleteLoopProcessing(gracePeriod)
		case <-c.stopCh:
			return
		}
	}
}

func (c *WatchClient) deleteLoopProcessing(gracePeriod time.Duration) {
	var cutoff int
	now := time.Now()
	c.deleteMut.Lock()
	for i := range c.deleteQueue {
		d := c.deleteQueue[i]
		if d.ts.Add(gracePeriod).After(now) {
			break
		}
		cutoff = i + 1
	}
	toDelete := c.deleteQueue[:cutoff]
	c.deleteQueue = c.deleteQueue[cutoff:]
	c.deleteMut.Unlock()

	c.m.Lock()
	deleted := false
	for i := range toDelete {
		d := toDelete[i]
		if p, ok := c.Pods[d.id]; ok {
			// Use pointer equality: if c.Pods[id] changed since the delete was
			// queued (cross-pod replacement or active->stale->active re-activation),
			// d.pod will differ from the current pointer and we skip the delete.
			if p == d.pod {
				delete(c.Pods, d.id)
				deleted = true
			}
		}
	}

	if deleted {
		c.compactPodMap()
	}

	podTableSize := len(c.Pods)
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sPodTableSize.Record(context.Background(), int64(podTableSize))
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherPodCacheSize.Record(context.Background(), int64(podTableSize))
	}
	c.m.Unlock()
}

func (c *WatchClient) compactPodMap() {
	newMap := make(map[PodIdentifier]*Pod, len(c.Pods))
	maps.Copy(newMap, c.Pods)
	c.Pods = newMap
}

// PodChanged returns a channel that is closed after a pod add or update stores
// an entry that may satisfy a lookup of id. It can also be closed by an event
// for a different key, so the caller must repeat its lookup when woken. Fetch it
// before the lookup it guards, so a change between lookup and wait is not lost.
func (c *WatchClient) PodChanged(id PodIdentifier) <-chan struct{} {
	return c.changes.wait(c.changes.podBucket(id))
}

// NamespaceChanged is PodChanged for a namespace add or update.
func (c *WatchClient) NamespaceChanged(name string) <-chan struct{} {
	return c.changes.wait(c.changes.namespaceBucket(name))
}

// GetPod takes an IP address or Pod UID and returns the pod the identifier is associated with.
// A miss is counted as a lookup miss.
func (c *WatchClient) GetPod(identifier PodIdentifier) (*Pod, bool) {
	pod, ok := c.PeekPod(identifier)
	if !ok && !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sIPLookupMiss.Add(context.Background(), 1)
	}
	return pod, ok
}

// PeekPod is GetPod without the lookup-miss metric, for callers that repeat a
// lookup they have already counted.
func (c *WatchClient) PeekPod(identifier PodIdentifier) (*Pod, bool) {
	c.m.RLock()
	pod, ok := c.Pods[identifier]
	c.m.RUnlock()
	if ok && pod.Ignore {
		return nil, false
	}
	if !ok {
		return nil, false
	}
	return pod, true
}

// podHostIPs returns the distinct IPs of the node the pod runs on.
func podHostIPs(pod *api_v1.Pod) []string {
	var ips []string
	add := func(ip string) {
		if ip != "" && !slices.Contains(ips, ip) {
			ips = append(ips, ip)
		}
	}
	add(pod.Status.HostIP)
	for i := range pod.Status.HostIPs {
		add(pod.Status.HostIPs[i].IP)
	}
	return ips
}

// trackHostIPs counts the pod under the IPs of its node, replacing any earlier count for it.
func (c *WatchClient) trackHostIPs(uid string, ips []string) {
	if uid == "" {
		return
	}
	c.nodeIPMu.Lock()
	defer c.nodeIPMu.Unlock()
	c.untrackHostIPsLocked(uid)
	if len(ips) == 0 {
		return
	}
	if c.nodeIPRefs == nil {
		c.nodeIPRefs = map[string]int{}
		c.podHostIPs = map[string][]string{}
	}
	for _, ip := range ips {
		c.nodeIPRefs[ip]++
	}
	c.podHostIPs[uid] = ips
}

func (c *WatchClient) untrackHostIPs(uid string) {
	c.nodeIPMu.Lock()
	defer c.nodeIPMu.Unlock()
	c.untrackHostIPsLocked(uid)
}

func (c *WatchClient) untrackHostIPsLocked(uid string) {
	for _, ip := range c.podHostIPs[uid] {
		c.nodeIPRefs[ip]--
		if c.nodeIPRefs[ip] <= 0 {
			delete(c.nodeIPRefs, ip)
		}
	}
	delete(c.podHostIPs, uid)
}

// IsNodeIP reports whether ip belongs to a node that has a cached pod.
func (c *WatchClient) IsNodeIP(ip string) bool {
	c.nodeIPMu.Lock()
	defer c.nodeIPMu.Unlock()
	return c.nodeIPRefs[ip] > 0
}

// IsIgnoredPod reports whether the identifier is cached for a pod that is ignored.
func (c *WatchClient) IsIgnoredPod(identifier PodIdentifier) bool {
	c.m.RLock()
	defer c.m.RUnlock()
	pod, ok := c.Pods[identifier]
	return ok && pod.Ignore
}

// WatchesNamespaces reports whether the namespace cache is populated: only when namespace
// labels or annotations are extracted is a full namespace informer running.
func (c *WatchClient) WatchesNamespaces() bool {
	return c.extractNamespaceLabelsAnnotations()
}

// GetNamespace takes a namespace and returns the namespace object the namespace is associated with.
func (c *WatchClient) GetNamespace(namespace string) (*Namespace, bool) {
	c.m.RLock()
	ns, ok := c.Namespaces[namespace]
	c.m.RUnlock()
	if ok {
		return ns, ok
	}
	return nil, false
}

// GetNode takes a node name and returns the node object the node name is associated with.
func (c *WatchClient) GetNode(nodeName string) (*Node, bool) {
	c.m.RLock()
	node, ok := c.Nodes[nodeName]
	c.m.RUnlock()
	if ok {
		return node, ok
	}
	return nil, false
}

func (c *WatchClient) GetDeployment(deploymentUID string) (*Deployment, bool) {
	c.m.RLock()
	deployment, ok := c.Deployments[deploymentUID]
	c.m.RUnlock()
	if ok {
		return deployment, ok
	}
	return nil, false
}

func (c *WatchClient) GetReplicaSet(uid string) (*ReplicaSet, bool) {
	c.m.RLock()
	replicaset, ok := c.ReplicaSets[uid]
	c.m.RUnlock()
	if ok {
		return replicaset, ok
	}
	return nil, false
}

func (c *WatchClient) GetStatefulSet(statefulSetUID string) (*StatefulSet, bool) {
	c.m.RLock()
	statefulSet, ok := c.StatefulSets[statefulSetUID]
	c.m.RUnlock()
	if ok {
		return statefulSet, ok
	}
	return nil, false
}

func (c *WatchClient) GetDaemonSet(daemonSetUID string) (*DaemonSet, bool) {
	c.m.RLock()
	daemonSet, ok := c.DaemonSets[daemonSetUID]
	c.m.RUnlock()
	if ok {
		return daemonSet, ok
	}
	return nil, false
}

func (c *WatchClient) GetJob(jobUID string) (*Job, bool) {
	c.m.RLock()
	job, ok := c.Jobs[jobUID]
	c.m.RUnlock()
	if ok {
		return job, ok
	}
	return nil, false
}

func (c *WatchClient) GetCronJob(cronJobUID string) (*CronJob, bool) {
	c.m.RLock()
	cronJob, ok := c.CronJobs[cronJobUID]
	c.m.RUnlock()
	if ok {
		return cronJob, ok
	}
	return nil, false
}

func (c *WatchClient) GetHPA(hpaUID string) (*HPA, bool) {
	c.m.RLock()
	hpa, ok := c.HPAs[hpaUID]
	c.m.RUnlock()
	if ok {
		return hpa, ok
	}
	return nil, false
}

func (c *WatchClient) extractPodAttributes(pod *api_v1.Pod) map[string]string {
	tags := map[string]string{}
	if c.Rules.PodName {
		tags[string(conventions.K8SPodNameKey)] = pod.Name
	}
	if c.Rules.ServiceName {
		tags[string(conventions.ServiceNameKey)] = pod.Name
	}

	if c.Rules.PodHostName {
		tags[string(conventions.K8SPodHostnameKey)] = pod.Spec.Hostname
	}

	if c.Rules.PodIP {
		tags[string(conventions.K8SPodIPKey)] = pod.Status.PodIP
	}

	if c.Rules.Namespace {
		tags[string(conventions.K8SNamespaceNameKey)] = pod.GetNamespace()
	}

	if c.Rules.ServiceNamespace {
		tags[string(conventions.ServiceNamespaceKey)] = pod.GetNamespace()
	}

	if c.Rules.StartTime {
		ts := pod.GetCreationTimestamp()
		if !ts.IsZero() {
			if rfc3339ts, err := ts.MarshalText(); err != nil {
				c.logger.Error("failed to unmarshal pod creation timestamp", zap.Error(err))
			} else {
				tags[string(conventions.K8SPodStartTimeKey)] = string(rfc3339ts)
			}
		}
	}

	if c.Rules.PodUID {
		uid := pod.GetUID()
		tags[string(conventions.K8SPodUIDKey)] = string(uid)
	}

	if c.Rules.ReplicaSetID || c.Rules.ReplicaSetName ||
		c.Rules.DaemonSetUID || c.Rules.DaemonSetName ||
		c.Rules.JobUID || c.Rules.JobName ||
		c.Rules.StatefulSetUID || c.Rules.StatefulSetName ||
		c.Rules.DeploymentName || c.Rules.DeploymentUID ||
		c.Rules.CronJobUID || c.Rules.CronJobName ||
		c.Rules.ServiceName {
		for _, ref := range pod.OwnerReferences {
			switch ref.Kind {
			case "ReplicaSet":
				if c.Rules.ReplicaSetID {
					tags[string(conventions.K8SReplicaSetUIDKey)] = string(ref.UID)
				}
				if c.Rules.ReplicaSetName {
					tags[string(conventions.K8SReplicaSetNameKey)] = ref.Name
				}
				if c.Rules.ServiceName {
					tags[string(conventions.ServiceNameKey)] = ref.Name
				}
				if c.Rules.DeploymentName || c.Rules.ServiceName {
					var deploymentName string
					// Attempt to use the ReplicaSet informer when it is running (e.g. DeploymentUID,
					// or from: deployment label/annotation extraction).
					// Otherwise fall back to heuristics using the ReplicaSet name and pod-template-hash label.
					if replicaset, ok := c.GetReplicaSet(string(ref.UID)); ok {
						deploymentName = replicaset.Deployment.Name
						c.logger.Debug("Used ReplicaSet Informer to get deployment name", zap.String("replicaSetName", replicaset.Name), zap.String("deploymentName", replicaset.Deployment.Name))
					} else {
						// Will be blank if not a ReplicaSet managed by a Deployment
						deploymentName = extractDeploymentNameFromReplicaSet(ref.Name, pod.Labels[podTemplateHashLabel])
						c.logger.Debug("used heuristics for deployment name", zap.String("replicaSetName", ref.Name), zap.String("deploymentName", deploymentName))
					}

					if deploymentName != "" {
						if c.Rules.DeploymentName {
							tags[string(conventions.K8SDeploymentNameKey)] = deploymentName
						}
						if c.Rules.ServiceName {
							// deployment name wins over replicaset name
							tags[string(conventions.ServiceNameKey)] = deploymentName
						}
					}
				}
				if c.Rules.DeploymentUID {
					if replicaset, ok := c.GetReplicaSet(string(ref.UID)); ok {
						if replicaset.Deployment.UID != "" {
							tags[string(conventions.K8SDeploymentUIDKey)] = replicaset.Deployment.UID
						}
					}
				}

			case "DaemonSet":
				if c.Rules.DaemonSetUID {
					tags[string(conventions.K8SDaemonSetUIDKey)] = string(ref.UID)
				}
				if c.Rules.DaemonSetName {
					tags[string(conventions.K8SDaemonSetNameKey)] = ref.Name
				}
				if c.Rules.ServiceName {
					tags[string(conventions.ServiceNameKey)] = ref.Name
				}
			case "StatefulSet":
				if c.Rules.StatefulSetUID {
					tags[string(conventions.K8SStatefulSetUIDKey)] = string(ref.UID)
				}
				if c.Rules.StatefulSetName {
					tags[string(conventions.K8SStatefulSetNameKey)] = ref.Name
				}
				if c.Rules.ServiceName {
					tags[string(conventions.ServiceNameKey)] = ref.Name
				}
			case "Job":
				if c.Rules.JobUID {
					tags[string(conventions.K8SJobUIDKey)] = string(ref.UID)
				}
				if c.Rules.JobName {
					tags[string(conventions.K8SJobNameKey)] = ref.Name
				}
				if c.Rules.ServiceName {
					tags[string(conventions.ServiceNameKey)] = ref.Name
				}
				if c.Rules.CronJobName || c.Rules.ServiceName {
					var cronjobName string
					// Attempt to use the Job informer when it is running (e.g. k8s.cronjob.uid or from: job
					// label/annotation extraction). Otherwise fall back to heuristics on the Job name suffix.
					if job, ok := c.GetJob(string(ref.UID)); ok {
						cronjobName = job.CronJob.Name
						c.logger.Debug("used CronJob informer to get CronJob name", zap.String("cronjob", cronjobName))
					} else {
						cronjobName = c.extractCronJobNameFromJobOwner(ref, pod)
						c.logger.Debug("used heuristics for cronjob name", zap.String("cronjob", cronjobName))
					}

					if cronjobName != "" {
						if c.Rules.CronJobName {
							tags[string(conventions.K8SCronJobNameKey)] = cronjobName
						}
						if c.Rules.ServiceName {
							// cronjob name wins over job name
							tags[string(conventions.ServiceNameKey)] = cronjobName
						}
					}
				}
				if c.Rules.CronJobUID {
					if job, ok := c.GetJob(string(ref.UID)); ok {
						if job.CronJob.UID != "" {
							tags[string(conventions.K8SCronJobUIDKey)] = job.CronJob.UID
						}
					}
				}
			}
		}
	}

	if c.Rules.Node {
		tags[string(conventions.K8SNodeNameKey)] = pod.Spec.NodeName
	}

	if c.Rules.ClusterUID {
		if val, ok := c.GetNamespace("kube-system"); ok {
			tags[string(conventions.K8SClusterUIDKey)] = val.NamespaceUID
		} else {
			c.logger.Debug("unable to find kube-system namespace, cluster uid will not be available")
		}
	}

	enableStable := metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.IsEnabled()
	disableLegacy := metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.IsEnabled()

	for _, r := range c.Rules.Labels {
		if !disableLegacy {
			r.extractFromPodMetadata(pod.Labels, tags, K8SPodLabels)
		}
		if enableStable {
			r.extractFromPodMetadata(pod.Labels, tags, conventions.K8SPodLabel)
		}
	}

	if c.Rules.ServiceName {
		copyLabel(pod, tags, "app.kubernetes.io/name", conventions.ServiceNameKey)
		// app.kubernetes.io/instance has a higher precedence than app.kubernetes.io/name
		copyLabel(pod, tags, "app.kubernetes.io/instance", conventions.ServiceNameKey)
	}

	if c.Rules.ServiceVersion {
		copyLabel(pod, tags, "app.kubernetes.io/version", conventions.ServiceVersionKey)
	}

	// Annotations are processed after labels so that OTel annotations
	// (e.g. resource.opentelemetry.io/service.name) take precedence over
	// well-known Kubernetes labels (e.g. app.kubernetes.io/name).
	for _, r := range c.Rules.Annotations {
		if !disableLegacy {
			r.extractFromPodMetadata(pod.Annotations, tags, K8SPodAnnotations)
		}
		if enableStable {
			r.extractFromPodMetadata(pod.Annotations, tags, conventions.K8SPodAnnotation)
		}
	}

	return tags
}

func copyLabel(pod *api_v1.Pod, tags map[string]string, labelKey string, key attribute.Key) {
	if val, ok := pod.Labels[labelKey]; ok {
		tags[string(key)] = val
	}
}

// This function removes all data from the Pod except what is required by extraction rules and pod association
func removeUnnecessaryPodData(pod *api_v1.Pod, rules ExtractionRules) *api_v1.Pod {
	// name, namespace, uid, start time and ip are needed for identifying Pods
	// there's room to optimize this further, it's kept this way for simplicity
	transformedPod := api_v1.Pod{
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      pod.GetName(),
			Namespace: pod.GetNamespace(),
			UID:       pod.GetUID(),
		},
		Status: api_v1.PodStatus{
			PodIP:     pod.Status.PodIP,
			HostIP:    pod.Status.HostIP,
			HostIPs:   pod.Status.HostIPs,
			StartTime: pod.Status.StartTime,
		},
		Spec: api_v1.PodSpec{
			HostNetwork: pod.Spec.HostNetwork,
		},
	}

	// Creation time is required for k8s.pod.start_time and for CronJob name heuristics
	// (Job name suffix vs pod creation) when k8s.pod.start_time is not extracted.
	if rules.StartTime || rules.CronJobName || rules.ServiceName {
		transformedPod.SetCreationTimestamp(pod.GetCreationTimestamp())
	}

	if rules.PodUID {
		transformedPod.SetUID(pod.GetUID())
	}

	if rules.Node || rules.NodeUID {
		transformedPod.Spec.NodeName = pod.Spec.NodeName
	}

	if rules.PodHostName {
		transformedPod.Spec.Hostname = pod.Spec.Hostname
	}

	if needContainerAttributes(rules) {
		removeUnnecessaryContainerStatus := func(c api_v1.ContainerStatus) api_v1.ContainerStatus {
			transformedContainerStatus := api_v1.ContainerStatus{
				Name:         c.Name,
				ContainerID:  c.ContainerID,
				RestartCount: c.RestartCount,
			}
			if rules.ContainerImageRepoDigests {
				transformedContainerStatus.ImageID = c.ImageID
			}
			return transformedContainerStatus
		}

		for i := range pod.Status.ContainerStatuses {
			containerStatus := pod.Status.ContainerStatuses[i]
			transformedPod.Status.ContainerStatuses = append(
				transformedPod.Status.ContainerStatuses, removeUnnecessaryContainerStatus(containerStatus),
			)
		}
		for i := range pod.Status.InitContainerStatuses {
			containerStatus := pod.Status.InitContainerStatuses[i]
			transformedPod.Status.InitContainerStatuses = append(
				transformedPod.Status.InitContainerStatuses, removeUnnecessaryContainerStatus(containerStatus),
			)
		}

		removeUnnecessaryContainerData := func(c api_v1.Container) api_v1.Container {
			transformedContainer := api_v1.Container{}
			transformedContainer.Name = c.Name // we always need the name, it's used for identification
			if rules.ContainerImageName || rules.ContainerImageTag || rules.ContainerImageTags || rules.ServiceVersion {
				transformedContainer.Image = c.Image
			}
			return transformedContainer
		}

		for i := range pod.Spec.Containers {
			container := pod.Spec.Containers[i]
			transformedPod.Spec.Containers = append(
				transformedPod.Spec.Containers, removeUnnecessaryContainerData(container),
			)
		}
		for i := range pod.Spec.InitContainers {
			container := pod.Spec.InitContainers[i]
			transformedPod.Spec.InitContainers = append(
				transformedPod.Spec.InitContainers, removeUnnecessaryContainerData(container),
			)
		}
	}

	if len(rules.Labels) > 0 || rules.ServiceName || rules.ServiceVersion || rules.DeploymentName {
		transformedPod.Labels = maps.Clone(pod.Labels)
	}

	if len(rules.Annotations) > 0 {
		transformedPod.Annotations = maps.Clone(pod.Annotations)
	}

	if rules.IncludesOwnerMetadata() {
		transformedPod.SetOwnerReferences(pod.GetOwnerReferences())
	}

	return &transformedPod
}

// parseServiceVersionFromImage parses the service version for differently-formatted image names
// according to https://github.com/open-telemetry/semantic-conventions/blob/main/docs/non-normative/k8s-attributes.md#how-serviceversion-should-be-calculated
func parseServiceVersionFromImage(image string) (string, error) {
	ref, err := reference.Parse(image)
	if err != nil {
		return "", err
	}

	namedRef, ok := ref.(reference.Named)
	if !ok {
		return "", errCannotRetrieveImage
	}
	var tag, digest string
	if taggedRef, ok := namedRef.(reference.Tagged); ok {
		tag = taggedRef.Tag()
	}
	if digestedRef, ok := namedRef.(reference.Digested); ok {
		digest = digestedRef.Digest().String()
	}
	if digest != "" {
		if tag != "" {
			return fmt.Sprintf("%s@%s", tag, digest), nil
		}
		return digest, nil
	}
	if tag != "" {
		return tag, nil
	}

	return "", errCannotRetrieveImage
}

func (c *WatchClient) extractPodContainersAttributes(pod *api_v1.Pod) PodContainers {
	containers := PodContainers{
		ByID:   map[string]*Container{},
		ByName: map[string]*Container{},
	}
	if !needContainerAttributes(c.Rules) {
		return containers
	}

	enableStable := metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.IsEnabled()
	disableLegacy := metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.IsEnabled()

	if c.Rules.ContainerImageName || c.Rules.ContainerImageTag || c.Rules.ContainerImageTags ||
		c.Rules.ServiceVersion || c.Rules.ServiceInstanceID {
		specs := append(pod.Spec.Containers, pod.Spec.InitContainers...) //nolint:gocritic // appendAssign: append result not assigned to the same slice
		for i := range specs {
			spec := &specs[i]
			container := &Container{}
			imageRef, err := dcommon.ParseImageName(spec.Image)
			if err == nil {
				if c.Rules.ContainerImageName {
					container.ImageName = imageRef.Repository
				}
				// Legacy: container.image.tag (singular, string)
				if c.Rules.ContainerImageTag && !disableLegacy {
					container.ImageTag = imageRef.Tag
				}
				// Stable: container.image.tags (plural, array)
				if c.Rules.ContainerImageTags && enableStable {
					container.ImageTags = []string{imageRef.Tag}
				}
				if c.Rules.ServiceVersion {
					serviceVersion, err := parseServiceVersionFromImage(spec.Image)
					if err == nil {
						container.ServiceVersion = serviceVersion
					}
				}
			}
			containers.ByName[spec.Name] = container
		}
	}
	apiStatuses := append(pod.Status.ContainerStatuses, pod.Status.InitContainerStatuses...) //nolint:gocritic // appendAssign: append result not assigned to the same slice
	for i := range apiStatuses {
		apiStatus := &apiStatuses[i]
		containerName := apiStatus.Name
		container, ok := containers.ByName[containerName]
		if !ok {
			container = &Container{}
			containers.ByName[containerName] = container
		}
		if c.Rules.ContainerName {
			container.Name = containerName
		}
		if c.Rules.ServiceInstanceID {
			container.ServiceInstanceID = automaticServiceInstanceID(pod, containerName)
		}
		containerID := apiStatus.ContainerID
		// Remove container runtime prefix
		parts := strings.Split(containerID, "://")
		if len(parts) == 2 {
			containerID = parts[1]
		}
		containers.ByID[containerID] = container
		if c.Rules.ContainerID || c.Rules.ContainerImageRepoDigests {
			if container.Statuses == nil {
				container.Statuses = map[int]ContainerStatus{}
			}
			containerStatus := ContainerStatus{}
			if c.Rules.ContainerID {
				containerStatus.ContainerID = containerID
			}

			if c.Rules.ContainerImageRepoDigests {
				if canonicalRef, err := dcommon.CanonicalImageRef(apiStatus.ImageID); err == nil {
					containerStatus.ImageRepoDigest = canonicalRef
				}
			}

			container.Statuses[int(apiStatus.RestartCount)] = containerStatus
		}
	}
	return containers
}

func (c *WatchClient) extractNamespaceAttributes(namespace *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	enableStable := metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.IsEnabled()
	disableLegacy := metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.IsEnabled()

	for _, r := range c.Rules.Labels {
		if !disableLegacy {
			r.extractFromNamespaceMetadata(namespace.Labels, tags, K8SNamespaceLabels)
		}
		if enableStable {
			r.extractFromNamespaceMetadata(namespace.Labels, tags, conventions.K8SNamespaceLabel)
		}
	}

	for _, r := range c.Rules.Annotations {
		if !disableLegacy {
			r.extractFromNamespaceMetadata(namespace.Annotations, tags, K8SNamespaceAnnotations)
		}
		if enableStable {
			r.extractFromNamespaceMetadata(namespace.Annotations, tags, conventions.K8SNamespaceAnnotation)
		}
	}

	return tags
}

func (c *WatchClient) extractNodeAttributes(node *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	enableStable := metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.IsEnabled()
	disableLegacy := metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.IsEnabled()

	for _, r := range c.Rules.Labels {
		if !disableLegacy {
			r.extractFromNodeMetadata(node.Labels, tags, K8SNodeLabels)
		}
		if enableStable {
			r.extractFromNodeMetadata(node.Labels, tags, conventions.K8SNodeLabel)
		}
	}

	for _, r := range c.Rules.Annotations {
		if !disableLegacy {
			r.extractFromNodeMetadata(node.Annotations, tags, K8SNodeAnnotations)
		}
		if enableStable {
			r.extractFromNodeMetadata(node.Annotations, tags, conventions.K8SNodeAnnotation)
		}
	}
	return tags
}

func (c *WatchClient) extractDeploymentAttributes(d *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	for _, r := range c.Rules.Labels {
		r.extractFromDeploymentMetadata(d.Labels, tags, conventions.K8SDeploymentLabel)
	}

	for _, r := range c.Rules.Annotations {
		r.extractFromDeploymentMetadata(d.Annotations, tags, conventions.K8SDeploymentAnnotation)
	}

	return tags
}

func (c *WatchClient) extractStatefulSetAttributes(d *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	for _, r := range c.Rules.Labels {
		r.extractFromStatefulSetMetadata(d.Labels, tags, conventions.K8SStatefulSetLabel)
	}

	for _, r := range c.Rules.Annotations {
		r.extractFromStatefulSetMetadata(d.Annotations, tags, conventions.K8SStatefulSetAnnotation)
	}

	return tags
}

func (c *WatchClient) extractDaemonSetAttributes(d *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	for _, r := range c.Rules.Labels {
		r.extractFromDaemonSetMetadata(d.Labels, tags, conventions.K8SDaemonSetLabel)
	}

	for _, r := range c.Rules.Annotations {
		r.extractFromDaemonSetMetadata(d.Annotations, tags, conventions.K8SDaemonSetAnnotation)
	}

	return tags
}

func (c *WatchClient) extractReplicaSetAttributes(d *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	for _, r := range c.Rules.Labels {
		r.extractFromReplicaSetMetadata(d.Labels, tags, conventions.K8SReplicaSetLabel)
	}

	for _, r := range c.Rules.Annotations {
		r.extractFromReplicaSetMetadata(d.Annotations, tags, conventions.K8SReplicaSetAnnotation)
	}

	return tags
}

func (c *WatchClient) extractJobAttributes(d *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	for _, r := range c.Rules.Labels {
		r.extractFromJobMetadata(d.Labels, tags, conventions.K8SJobLabel)
	}

	for _, r := range c.Rules.Annotations {
		r.extractFromJobMetadata(d.Annotations, tags, conventions.K8SJobAnnotation)
	}

	return tags
}

func (c *WatchClient) extractCronJobAttributes(d *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	for _, r := range c.Rules.Labels {
		r.extractFromCronJobMetadata(d.Labels, tags, conventions.K8SCronJobLabel)
	}

	for _, r := range c.Rules.Annotations {
		r.extractFromCronJobMetadata(d.Annotations, tags, conventions.K8SCronJobAnnotation)
	}

	return tags
}

func (c *WatchClient) extractHPAAttributes(d *meta_v1.PartialObjectMetadata) map[string]string {
	tags := map[string]string{}

	for _, r := range c.Rules.Labels {
		r.extractFromHPAMetadata(d.Labels, tags, K8SHPALabel)
	}

	for _, r := range c.Rules.Annotations {
		r.extractFromHPAMetadata(d.Annotations, tags, K8SHPAAnnotation)
	}

	return tags
}

func (c *WatchClient) podFromAPI(pod *api_v1.Pod) *Pod {
	newPod := &Pod{
		Name:           pod.Name,
		Namespace:      pod.GetNamespace(),
		NodeName:       pod.Spec.NodeName,
		DeploymentUID:  "",
		StatefulSetUID: "",
		DaemonSetUID:   "",
		JobUID:         "",
		Address:        pod.Status.PodIP,
		HostNetwork:    pod.Spec.HostNetwork,
		HostIPs:        podHostIPs(pod),
		PodUID:         string(pod.UID),
		StartTime:      pod.Status.StartTime,
	}

	newPod.ReplicaSetUID = getPodReplicaSetUID(pod)
	if replicaset, ok := c.GetReplicaSet(newPod.ReplicaSetUID); ok {
		if replicaset.Deployment.UID != "" {
			newPod.DeploymentUID = replicaset.Deployment.UID
		}
	}

	if statefulset, ok := c.GetStatefulSet(getPodStatefulSetUID(pod)); ok {
		newPod.StatefulSetUID = statefulset.UID
	}

	if daemonset, ok := c.GetDaemonSet(getPodDaemonSetUID(pod)); ok {
		newPod.DaemonSetUID = daemonset.UID
	}

	if job, ok := c.GetJob(getPodJobUID(pod)); ok {
		newPod.JobUID = job.UID
		if job.CronJob.UID != "" {
			newPod.CronJobUID = job.CronJob.UID
		}
	}

	if c.shouldIgnorePod(pod) {
		newPod.Ignore = true
	} else {
		newPod.Attributes = c.extractPodAttributes(pod)
		if needContainerAttributes(c.Rules) {
			newPod.Containers = c.extractPodContainersAttributes(pod)
		}
	}

	return newPod
}

func getPodReplicaSetUID(pod *api_v1.Pod) string {
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "ReplicaSet" {
			return string(ref.UID)
		}
	}
	return ""
}

func getPodStatefulSetUID(pod *api_v1.Pod) string {
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "StatefulSet" {
			return string(ref.UID)
		}
	}
	return ""
}

func getPodDaemonSetUID(pod *api_v1.Pod) string {
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "DaemonSet" {
			return string(ref.UID)
		}
	}
	return ""
}

func getPodJobUID(pod *api_v1.Pod) string {
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "Job" {
			return string(ref.UID)
		}
	}
	return ""
}

// getIdentifiersFromAssoc returns list of PodIdentifiers for given pod
func (c *WatchClient) getIdentifiersFromAssoc(pod *Pod) []PodIdentifier {
	var ids []PodIdentifier
	for _, assoc := range c.Associations {
		retID4containerID := -1
		ret := PodIdentifier{}
		skip := false
		for i, source := range assoc.Sources {
			// If association configured to take IP address from connection
			switch source.From {
			case ConnectionSource:
				if pod.Address == "" {
					skip = true
					break
				}
				// Host network mode is not supported right now with IP based
				// tagging as all pods in host network get same IP addresses.
				// Such pods are very rare and usually are used to monitor or control
				// host traffic (e.g, linkerd, flannel) instead of service business needs.
				if pod.HostNetwork {
					skip = true
					break
				}
				ret[i] = PodIdentifierAttributeFromSource(source, pod.Address)
			case ResourceSource:
				attr := ""
				switch source.Name {
				case string(conventions.K8SNamespaceNameKey):
					attr = pod.Namespace
				case string(conventions.K8SPodNameKey):
					attr = pod.Name
				case string(conventions.K8SPodUIDKey):
					attr = pod.PodUID
				case string(conventions.HostNameKey):
					attr = pod.Address
				// k8s.pod.ip is set by passthrough mode
				case string(conventions.K8SPodIPKey):
					attr = pod.Address
				case string(conventions.ContainerIDKey):
					// At this point just an empty attr is added and we remember the position.
					// Later this position in PodIdentifier will be filled with the actual
					// value for container.ID.
					retID4containerID = i
				default:
					if v, ok := pod.Attributes[source.Name]; ok {
						attr = v
					}
				}
				if attr == "" && retID4containerID == -1 {
					skip = true
					break
				}
				ret[i] = PodIdentifierAttributeFromSource(source, attr)
			}
		}

		if !skip {
			if retID4containerID != -1 {
				// As there can be multiple container.IDs per pod,
				// one PodIdentifier is added per container.ID.
				cIDs := maps.Keys(pod.Containers.ByID)
				for cID := range cIDs {
					retCpy := ret
					retCpy[retID4containerID] = PodIdentifierAttributeFromSource(AssociationSource{
						From: ResourceSource,
						Name: string(conventions.ContainerIDKey),
					}, cID)
					ids = append(ids, retCpy)
				}
			} else {
				ids = append(ids, ret)
			}
		}
	}

	// Ensure backward compatibility
	if pod.PodUID != "" {
		ids = append(ids, PodIdentifier{
			PodIdentifierAttributeFromResourceAttribute(string(conventions.K8SPodUIDKey), pod.PodUID),
		})
	}

	if pod.Address != "" && !pod.HostNetwork {
		ids = append(ids,
			PodIdentifier{
				PodIdentifierAttributeFromConnection(pod.Address),
			},
			// k8s.pod.ip is set by passthrough mode
			PodIdentifier{
				PodIdentifierAttributeFromResourceAttribute(string(conventions.K8SPodIPKey), pod.Address),
			})
	}

	return ids
}

func (c *WatchClient) addOrUpdatePod(pod *api_v1.Pod) {
	newPod := c.podFromAPI(pod)
	c.trackHostIPs(newPod.PodUID, newPod.HostIPs)
	newIdentifiers := c.getIdentifiersFromAssoc(newPod)
	var staleRequests []deleteRequest

	stored := make([]PodIdentifier, 0, len(newIdentifiers))
	c.m.Lock()
	var oldPod *Pod
	if newPod.PodUID != "" {
		if op, ok := c.Pods[podUIDIdentifier(newPod.PodUID)]; ok && op.PodUID == newPod.PodUID {
			oldPod = op
		}
	}
	for i := range newIdentifiers {
		id := newIdentifiers[i]
		// compare initial scheduled timestamp for existing pod and new pod with same identifier
		// and only replace old pod if scheduled time of new pod is newer or equal.
		// This should fix the case where scheduler has assigned the same attributes (like IP address)
		// to a new pod but update event for the old pod came in later.
		if p, ok := c.Pods[id]; ok {
			if pod.Status.StartTime.Before(p.StartTime) {
				continue
			}
		}
		c.Pods[id] = newPod
		stored = append(stored, id)
	}
	if oldPod != nil && c.Pods[podUIDIdentifier(newPod.PodUID)] == newPod {
		// Clean up identifiers that were present in oldPod but are no longer in newPod.
		// This handles memory leaks for all identifier types (container.id, labels, annotations, etc.).
		// Run only when this watch actually replaced the pod under k8s.pod.uid.
		staleRequests = c.staleIdentifierDeleteRequestsLocked(oldPod, newIdentifiers)
	}
	c.m.Unlock()

	c.appendDeleteRequests(staleRequests)
	for i := range stored {
		c.changes.notify(c.changes.podBucket(stored[i]))
	}
}

func (c *WatchClient) forgetPod(pod *api_v1.Pod) {
	c.untrackHostIPs(string(pod.UID))
	// Look up the cached pod using its UID. Unlike dynamic status attributes (such as IP addresses)
	// which may be cleared or missing in the final DELETE event payload, the Pod UID is immutable
	// and guaranteed to be present. Using the cached pod ensures we generate and clean up all keys
	// under which the pod was originally registered.
	uidKey := PodIdentifier{
		PodIdentifierAttributeFromResourceAttribute(string(conventions.K8SPodUIDKey), string(pod.UID)),
	}
	c.m.RLock()
	cachedPod, ok := c.Pods[uidKey]
	c.m.RUnlock()

	var identifiers []PodIdentifier
	if ok {
		identifiers = c.getIdentifiersFromAssoc(cachedPod)
	} else {
		// Fallback: if the pod was never added to the cache (e.g. startup/informer sync edge cases),
		// generate deletion keys from the incoming delete event payload directly.
		podToRemove := c.podFromAPI(pod)
		identifiers = c.getIdentifiersFromAssoc(podToRemove)
	}

	for i := range identifiers {
		id := identifiers[i]
		p, ok := c.GetPod(id)

		if ok && p.PodUID == string(pod.UID) {
			c.appendDeleteQueue(id, p)
		}
	}
}

// staleIdentifierDeleteRequestsLocked returns delete requests for all identifiers
// that were present in oldPod but are no longer present in newPod.
// This covers memory leaks for all identifier types including container.id,
// custom labels, annotations, and any other association source.
// newIdentifiers must be the pre-computed result of getIdentifiersFromAssoc(newPod).
// Must be called with c.m held.
func (c *WatchClient) staleIdentifierDeleteRequestsLocked(oldPod *Pod, newIdentifiers []PodIdentifier) []deleteRequest {
	newIDSet := make(map[PodIdentifier]struct{}, len(newIdentifiers))
	for i := range newIdentifiers {
		newIDSet[newIdentifiers[i]] = struct{}{}
	}

	oldIdentifiers := c.getIdentifiersFromAssoc(oldPod)
	var requests []deleteRequest
	for i := range oldIdentifiers {
		id := oldIdentifiers[i]
		if _, isActive := newIDSet[id]; isActive {
			continue
		}
		if p, ok := c.Pods[id]; ok && p.PodUID == oldPod.PodUID {
			requests = append(requests, deleteRequest{id: id, pod: p})
		}
	}
	return requests
}

func podUIDIdentifier(podUID string) PodIdentifier {
	return PodIdentifier{
		PodIdentifierAttributeFromResourceAttribute(string(conventions.K8SPodUIDKey), podUID),
	}
}

func (c *WatchClient) appendDeleteRequests(requests []deleteRequest) {
	for i := range requests {
		c.appendDeleteQueue(requests[i].id, requests[i].pod)
	}
}

func (c *WatchClient) appendDeleteQueue(podID PodIdentifier, pod *Pod) {
	c.deleteMut.Lock()
	c.deleteQueue = append(c.deleteQueue, deleteRequest{
		id:  podID,
		pod: pod,
		ts:  time.Now(),
	})
	c.deleteMut.Unlock()
}

func (c *WatchClient) shouldIgnorePod(pod *api_v1.Pod) bool {
	// Check if user requested the pod to be ignored through annotations
	if v, ok := pod.Annotations[ignoreAnnotation]; ok {
		if strings.ToLower(strings.TrimSpace(v)) == "true" {
			return true
		}
	}

	// Check if user requested the pod to be ignored through configuration
	for _, excludedPod := range c.Exclude.Pods {
		if excludedPod.Name.MatchString(pod.Name) {
			return true
		}
	}

	return false
}

var singleValueOperators = map[selection.Operator]int{
	selection.Equals:       1,
	selection.DoubleEquals: 1,
	selection.NotEquals:    1,
	selection.GreaterThan:  1,
	selection.LessThan:     1,
}

func selectorsFromFilters(filters Filters) (labels.Selector, fields.Selector, error) {
	labelSelector := labels.Everything()
	for _, f := range filters.Labels {
		if f.Op == selection.In || f.Op == selection.NotIn {
			return nil, nil, fmt.Errorf("label filters don't support operator: '%s'", f.Op)
		}

		var vals []string
		if _, ok := singleValueOperators[f.Op]; ok {
			vals = []string{f.Value}
		}

		r, err := labels.NewRequirement(f.Key, f.Op, vals)
		if err != nil {
			return nil, nil, err
		}
		labelSelector = labelSelector.Add(*r)
	}

	var selectors []fields.Selector
	for _, f := range filters.Fields {
		switch f.Op {
		case selection.Equals:
			selectors = append(selectors, fields.OneTermEqualSelector(f.Key, f.Value))
		case selection.NotEquals:
			selectors = append(selectors, fields.OneTermNotEqualSelector(f.Key, f.Value))
		default:
			return nil, nil, fmt.Errorf("field filters don't support operator: '%s'", f.Op)
		}
	}

	if filters.Node != "" {
		selectors = append(selectors, fields.OneTermEqualSelector(podNodeField, filters.Node))
	}
	return labelSelector, fields.AndSelectors(selectors...), nil
}

func (c *WatchClient) addOrUpdateNamespace(namespace *meta_v1.PartialObjectMetadata) {
	newNamespace := &Namespace{
		Name:         namespace.Name,
		NamespaceUID: string(namespace.UID),
		StartTime:    namespace.GetCreationTimestamp(),
	}
	newNamespace.Attributes = c.extractNamespaceAttributes(namespace)

	c.m.Lock()
	if namespace.Name != "" {
		c.Namespaces[namespace.Name] = newNamespace
	}
	c.m.Unlock()
	if namespace.Name != "" {
		c.changes.notify(c.changes.namespaceBucket(namespace.Name))
	}
}

func (c *WatchClient) extractNamespaceLabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromNamespace {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromNamespace {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractDeploymentLabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromDeployment {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromDeployment {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractStatefulSetLabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromStatefulSet {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromStatefulSet {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractDaemonSetLabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromDaemonSet {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromDaemonSet {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractReplicaSetLabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromReplicaSet {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromReplicaSet {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractJobLabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromJob {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromJob {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractCronJobLabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromCronJob {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromCronJob {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractHPALabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromHPA {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromHPA {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractNodeLabelsAnnotations() bool {
	for _, r := range c.Rules.Labels {
		if r.From == MetadataFromNode {
			return true
		}
	}

	for _, r := range c.Rules.Annotations {
		if r.From == MetadataFromNode {
			return true
		}
	}

	return false
}

func (c *WatchClient) extractNodeUID() bool {
	return c.Rules.NodeUID
}

func (c *WatchClient) addOrUpdateNode(node *meta_v1.PartialObjectMetadata) {
	newNode := &Node{
		Name:    node.Name,
		NodeUID: string(node.UID),
	}
	newNode.Attributes = c.extractNodeAttributes(node)

	c.m.Lock()
	if node.Name != "" {
		c.Nodes[node.Name] = newNode
	}
	c.m.Unlock()
}

func (c *WatchClient) addOrUpdateDeployment(deployment *meta_v1.PartialObjectMetadata) {
	newDeployment := &Deployment{
		Name: deployment.Name,
		UID:  string(deployment.UID),
	}
	newDeployment.Attributes = c.extractDeploymentAttributes(deployment)

	c.m.Lock()
	if deployment.UID != "" {
		c.Deployments[string(deployment.UID)] = newDeployment
	}
	c.m.Unlock()
}

func (c *WatchClient) addOrUpdateStatefulSet(statefulset *meta_v1.PartialObjectMetadata) {
	newStatefulSet := &StatefulSet{
		Name: statefulset.Name,
		UID:  string(statefulset.UID),
	}
	newStatefulSet.Attributes = c.extractStatefulSetAttributes(statefulset)

	c.m.Lock()
	if statefulset.UID != "" {
		c.StatefulSets[string(statefulset.UID)] = newStatefulSet
	}
	c.m.Unlock()
}

func (c *WatchClient) addOrUpdateDaemonSet(daemonset *meta_v1.PartialObjectMetadata) {
	newDaemonSet := &DaemonSet{
		Name: daemonset.Name,
		UID:  string(daemonset.UID),
	}
	newDaemonSet.Attributes = c.extractDaemonSetAttributes(daemonset)

	c.m.Lock()
	if daemonset.UID != "" {
		c.DaemonSets[string(daemonset.UID)] = newDaemonSet
	}
	c.m.Unlock()
}

func (c *WatchClient) addOrUpdateJob(job *meta_v1.PartialObjectMetadata) {
	newJob := &Job{
		Name: job.Name,
		UID:  string(job.UID),
	}
	newJob.Attributes = c.extractJobAttributes(job)

	for _, ownerReference := range job.OwnerReferences {
		if ownerReference.Kind == "CronJob" && ownerReference.Controller != nil && *ownerReference.Controller {
			newJob.CronJob = CronJob{
				Name: ownerReference.Name,
				UID:  string(ownerReference.UID),
			}
			break
		}
	}

	c.m.Lock()
	if job.UID != "" {
		c.Jobs[string(job.UID)] = newJob
	}
	c.m.Unlock()
}

func (c *WatchClient) addOrUpdateCronJob(cronJob *meta_v1.PartialObjectMetadata) {
	newCronJob := &CronJob{
		Name: cronJob.Name,
		UID:  string(cronJob.UID),
	}
	newCronJob.Attributes = c.extractCronJobAttributes(cronJob)

	c.m.Lock()
	if cronJob.UID != "" {
		c.CronJobs[string(cronJob.UID)] = newCronJob
	}
	c.m.Unlock()
}

func (c *WatchClient) addOrUpdateHPA(hpa *meta_v1.PartialObjectMetadata) {
	newHPA := &HPA{
		Name: hpa.Name,
		UID:  string(hpa.UID),
	}
	newHPA.Attributes = c.extractHPAAttributes(hpa)

	c.m.Lock()
	if hpa.UID != "" {
		c.HPAs[string(hpa.UID)] = newHPA
	}
	c.m.Unlock()
}

func needContainerAttributes(rules ExtractionRules) bool {
	return rules.ContainerImageName ||
		rules.ContainerName ||
		rules.ContainerImageTag ||
		rules.ContainerImageTags ||
		rules.ContainerImageRepoDigests ||
		rules.ContainerID ||
		rules.ServiceVersion ||
		rules.ServiceInstanceID
}

func (c *WatchClient) handleReplicaSetAdd(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sReplicasetAdded.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherReplicasetAdded.Add(context.Background(), 1)
	}
	rsMeta, ok := obj.(*meta_v1.PartialObjectMetadata)
	if !ok {
		c.logger.Error("object received was not PartialObjectMetadata for ReplicaSet add", zap.Any("received", obj))
		return
	}
	c.addOrUpdateReplicaSet(rsMeta)
}

func (c *WatchClient) handleReplicaSetUpdate(oldRS, newRS any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sReplicasetUpdated.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherReplicasetUpdated.Add(context.Background(), 1)
	}
	evictReplacedUID(c, c.ReplicaSets, oldRS, newRS)
	rsMeta, ok := newRS.(*meta_v1.PartialObjectMetadata)
	if !ok {
		c.logger.Error("object received was not PartialObjectMetadata for ReplicaSet add", zap.Any("received", newRS))
		return
	}
	c.addOrUpdateReplicaSet(rsMeta)
}

func (c *WatchClient) handleReplicaSetDelete(obj any) {
	if !metadata.ProcessorK8sattributesTelemetryDisableOldFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.OtelsvcK8sReplicasetDeleted.Add(context.Background(), 1)
	}
	if metadata.ProcessorK8sattributesTelemetryEnableNewFormatMetricsFeatureGate.IsEnabled() {
		c.telemetryBuilder.K8sWatcherReplicasetDeleted.Add(context.Background(), 1)
	}

	// Unwrap DeletedFinalStateUnknown if present
	o := ignoreDeletedFinalStateUnknown(obj)
	rsMeta, ok := o.(*meta_v1.PartialObjectMetadata)
	if !ok {
		c.logger.Error("object received was not a ReplicaSet (apps_v1 or PartialObjectMetadata)", zap.Any("received", obj))
	}
	uid := string(rsMeta.GetUID())
	if uid == "" {
		c.logger.Warn("received ReplicaSet delete without UID")
		return
	}

	c.m.Lock()
	delete(c.ReplicaSets, uid)
	c.m.Unlock()
}

func (c *WatchClient) addOrUpdateReplicaSet(replicaSet *meta_v1.PartialObjectMetadata) {
	uid := string(replicaSet.GetUID())
	newReplicaSet := &ReplicaSet{
		Name:      replicaSet.GetName(),
		Namespace: replicaSet.GetNamespace(),
		UID:       uid,
	}

	for _, owner := range replicaSet.GetOwnerReferences() {
		if owner.Kind == "Deployment" && owner.Controller != nil && *owner.Controller {
			newReplicaSet.Deployment = Deployment{
				Name: owner.Name,
				UID:  string(owner.UID),
			}
			break
		}
	}

	if c.extractReplicaSetLabelsAnnotations() {
		newReplicaSet.Attributes = c.extractReplicaSetAttributes(replicaSet)
	}

	c.m.Lock()
	if uid != "" {
		c.ReplicaSets[uid] = newReplicaSet
	}
	c.m.Unlock()
}

// runInformerWithDependencies starts the given informer. The second argument is a list of other informers that should complete
// before the informer is started. This is necessary e.g. for the pod informer which requires the replica set informer
// to be finished to correctly establish the connection to the replicaset/deployment it belongs to.
func (c *WatchClient) runInformerWithDependencies(informer cache.SharedInformer, dependencies []cache.InformerSynced) {
	if len(dependencies) > 0 {
		timeoutCh := make(chan struct{})
		// TODO hard coding the timeout for now, check if we should make this configurable
		t := time.AfterFunc(5*time.Second, func() {
			close(timeoutCh)
		})
		defer t.Stop()
		cache.WaitForCacheSync(timeoutCh, dependencies...)
	}
	informer.Run(c.stopCh)
}

// replacedUID reports whether an informer update event replaced the object
// with a different one of the same name. client-go can deliver a delete
// followed by a same-name recreate as a single update when the intermediate
// delete was missed (e.g. after a watch reconnect or relist), see
// https://github.com/kubernetes/client-go/blob/v0.37.2/tools/cache/shared_informer.go#L126-L134.
// It returns the old object's UID when it differs from the new one.
func replacedUID(oldObj, newObj any) (types.UID, bool) {
	oldMeta, ok := oldObj.(meta_v1.Object)
	if !ok {
		return "", false
	}
	newMeta, ok := newObj.(meta_v1.Object)
	if !ok {
		return "", false
	}
	oldUID := oldMeta.GetUID()
	if oldUID == "" || oldUID == newMeta.GetUID() {
		return "", false
	}
	return oldUID, true
}

// evictReplacedUID removes the old object's entry from a UID-keyed cache when
// the update event replaced it with an object that has a different UID.
// Without this, the old entry would stay in the cache until restart.
func evictReplacedUID[V any](c *WatchClient, cache map[string]V, oldObj, newObj any) {
	oldUID, ok := replacedUID(oldObj, newObj)
	if !ok {
		return
	}
	c.m.Lock()
	delete(cache, string(oldUID))
	c.m.Unlock()
}

// ignoreDeletedFinalStateUnknown returns the object wrapped in
// DeletedFinalStateUnknown. Useful in OnDelete resource event handlers that do
// not need the additional context.
func ignoreDeletedFinalStateUnknown(obj any) any {
	if obj, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		return obj.Obj
	}
	return obj
}

func automaticServiceInstanceID(pod *api_v1.Pod, containerName string) string {
	resNames := []string{pod.Namespace, pod.Name, containerName}
	return strings.Join(resNames, ".")
}

// extractDeploymentNameFromReplicaSet attempts to extract deployment name from replicaset name
func extractDeploymentNameFromReplicaSet(replicasetName, podTemplateHash string) string {
	// TemplateHash Empty means it's not a ReplicaSet managed by a Deployment
	if replicasetName == "" || podTemplateHash == "" || !strings.HasSuffix(replicasetName, "-"+podTemplateHash) {
		return ""
	}
	// Remove the pod template hash suffix and the hyphen
	return replicasetName[:len(replicasetName)-len(podTemplateHash)-1]
}

// extractCronJobNameFromJobOwner returns the CronJob name for a Job owner reference using
// a heuristic that checks if the job name suffix is a valid timestamp closely matching the pod creation time.
// If it matches, then the suffix is assumed to be the job creation time, and the prefix is then the CronJob name.
func (c *WatchClient) extractCronJobNameFromJobOwner(ref meta_v1.OwnerReference, pod *api_v1.Pod) string {
	// Regex checks specifically for 8 digits at the end (Kubernetes CronJob job suffix is a
	// time value in minutes).
	parts := c.cronJobRegex.FindStringSubmatch(ref.Name)
	if len(parts) != 3 {
		return ""
	}
	suffixMinutes, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		c.logger.Debug("failed to parse cronjob timestamp", zap.Error(err))
		// assume not a cronjob
		return ""
	}
	podMinutes := pod.GetCreationTimestamp().Unix() / 60
	diff := podMinutes - suffixMinutes
	if diff < 0 {
		diff = -diff
	}
	if diff > cronJobSuffixTimeSkewMinutes {
		// assume not a cronjob
		return ""
	}

	return parts[1]
}
