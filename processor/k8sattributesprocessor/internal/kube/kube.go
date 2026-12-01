// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kube // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"

import (
	"regexp"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/otel/attribute"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/selection"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
)

const (
	podNodeField            = "spec.nodeName"
	ignoreAnnotation string = "opentelemetry.io/k8s-processor/ignore"
	// MetadataFromPod is used to specify to extract metadata/labels/annotations from pod
	MetadataFromPod = "pod"
	// MetadataFromNamespace is used to specify to extract metadata/labels/annotations from namespace
	MetadataFromNamespace = "namespace"
	// MetadataFromNode is used to specify to extract metadata/labels/annotations from node
	MetadataFromNode = "node"
	// MetadataFromDeployment is used to specify to extract metadata/labels/annotations from deployment
	MetadataFromDeployment = "deployment"
	// MetadataFromReplicaSet is used to specify to extract metadata/labels/annotations from replicaset
	MetadataFromReplicaSet = "replicaset"
	// MetadataFromStatefulSet is used to specify to extract metadata/labels/annotations from statefulset
	MetadataFromStatefulSet = "statefulset"
	// MetadataFromDaemonSet  is used to specify to extract metadata/labels/annotations from daemonset
	MetadataFromDaemonSet = "daemonset"
	// MetadataFromJob  is used to specify to extract metadata/labels/annotations from job
	MetadataFromJob = "job"
	// MetadataFromCronJob is used to specify to extract metadata/labels/annotations from cronjob
	MetadataFromCronJob = "cronjob"
	// MetadataFromHPA is used to specify to extract metadata/labels/annotations from horizontalpodautoscaler
	MetadataFromHPA        = "horizontalpodautoscaler"
	PodIdentifierMaxLength = 4

	ResourceSource   = "resource_attribute"
	ConnectionSource = "connection"
)

// PodIdentifierAttribute represents AssociationSource with matching value for pod
type PodIdentifierAttribute struct {
	Source AssociationSource
	Value  string
}

// PodIdentifier is a custom type to represent Pod identification
type PodIdentifier [PodIdentifierMaxLength]PodIdentifierAttribute

// IsNotEmpty checks if PodIdentifier is empty or not
func (p *PodIdentifier) IsNotEmpty() bool {
	return p[0].Source.From != ""
}

// PodIdentifierAttributeFromSource builds PodIdentifierAttribute using AssociationSource and value
func PodIdentifierAttributeFromSource(source AssociationSource, value string) PodIdentifierAttribute {
	return PodIdentifierAttribute{
		Source: source,
		Value:  value,
	}
}

// PodIdentifierAttributeFromSource builds PodIdentifierAttribute for connection with given value
func PodIdentifierAttributeFromConnection(value string) PodIdentifierAttribute {
	return PodIdentifierAttributeFromSource(
		AssociationSource{
			From: ConnectionSource,
			Name: "",
		},
		value,
	)
}

// PodIdentifierAttributeFromSource builds PodIdentifierAttribute for given resource_attribute name and value
func PodIdentifierAttributeFromResourceAttribute(key, value string) PodIdentifierAttribute {
	return PodIdentifierAttributeFromSource(
		AssociationSource{
			From: ResourceSource,
			Name: key,
		},
		value,
	)
}

// Client defines the main interface that allows querying pods by metadata.
type Client interface {
	GetPod(PodIdentifier) (*Pod, bool)
	GetNamespace(string) (*Namespace, bool)
	GetNode(string) (*Node, bool)
	GetDeployment(string) (*Deployment, bool)
	GetReplicaSet(string) (*ReplicaSet, bool)
	GetStatefulSet(string) (*StatefulSet, bool)
	GetDaemonSet(string) (*DaemonSet, bool)
	GetJob(string) (*Job, bool)
	GetCronJob(string) (*CronJob, bool)
	GetHPA(string) (*HPA, bool)
	Start() error
	Stop()
}

// ChangeNotifier is implemented by clients that can signal cache changes per key.
// The returned channel is closed when an add or update may have made a lookup of the
// key succeed. It may also be closed by an unrelated key, so callers repeat the lookup.
type ChangeNotifier interface {
	PodChanged(PodIdentifier) <-chan struct{}
	NamespaceChanged(string) <-chan struct{}
}

// NamespaceWatcher is implemented by clients that know whether their namespace cache is
// populated. When it is not (namespace labels and annotations are not extracted), a lookup
// of a namespace can never succeed and must not be waited for.
type NamespaceWatcher interface {
	WatchesNamespaces() bool
}

// IgnoredPodChecker is implemented by clients that can tell a pod that is cached but ignored
// (it matches `exclude`) from one that is not cached. An ignored pod is never returned, so
// waiting for it is pointless.
type IgnoredPodChecker interface {
	IsIgnoredPod(PodIdentifier) bool
}

// NodeIPChecker is implemented by clients that know the IPs of the nodes that have a cached pod.
// An IP that belongs to a node (shared by every hostNetwork pod on it, and by processes on the
// node itself) identifies no single pod, so a lookup for it can never succeed.
type NodeIPChecker interface {
	IsNodeIP(ip string) bool
}

// PodPeeker is implemented by clients that can look up a pod without counting
// a lookup miss, for repeating a lookup that was already counted.
type PodPeeker interface {
	PeekPod(PodIdentifier) (*Pod, bool)
}

// ClientProvider defines a func type that returns a new Client.
type ClientProvider func(component.TelemetrySettings, k8sconfig.APIConfig, ExtractionRules, Filters, []Association, Excludes, APIClientsetProvider, InformersFactoryList, bool, time.Duration, time.Duration, time.Duration, KubeletConfig) (Client, error)

// KubeletConfig configures direct kubelet /pods polling.
type KubeletConfig struct {
	Enabled            bool
	PollInterval       time.Duration
	RequestTimeout     time.Duration
	Endpoint           string
	InsecureSkipVerify bool
	AllowInsecureHTTP  bool
}

// APIClientsetProvider defines a func type that initializes and return a new kubernetes
// Clientset object.
type APIClientsetProvider func(config k8sconfig.APIConfig) (k8sconfig.ClientBundle, error)

// Pod represents a kubernetes pod.
type Pod struct {
	Name           string
	Address        string
	PodUID         string
	Attributes     map[string]string
	StartTime      *metav1.Time
	Ignore         bool
	Namespace      string
	NodeName       string
	DeploymentUID  string
	ReplicaSetUID  string
	StatefulSetUID string
	DaemonSetUID   string
	JobUID         string
	CronJobUID     string
	HostNetwork    bool
	HostIPs        []string // the IPs of the node the pod runs on

	// Containers specifies all containers in this pod.
	Containers PodContainers

	DeletedAt time.Time
}

// PodContainers specifies a list of pod containers. It is not safe for concurrent use.
type PodContainers struct {
	// ByID specifies all containers in a pod by container ID.
	ByID map[string]*Container
	// ByName specifies all containers in a pod by container name (k8s.container.name).
	ByName map[string]*Container
}

// Container stores resource attributes for a specific container defined by k8s pod spec.
type Container struct {
	Name              string
	ImageName         string
	ImageTag          string   // Legacy: single tag (stable uses ImageTags)
	ImageTags         []string // Stable: array of tags
	ServiceInstanceID string
	ServiceVersion    string

	// Statuses is a map of container k8s.container.restart_count attribute to ContainerStatus struct.
	Statuses map[int]ContainerStatus
}

// ContainerStatus stores resource attributes for a particular container run defined by k8s pod status.
type ContainerStatus struct {
	ContainerID     string
	ImageRepoDigest string
}

// Namespace represents a kubernetes namespace.
type Namespace struct {
	Name         string
	NamespaceUID string
	Attributes   map[string]string
	StartTime    metav1.Time
	DeletedAt    time.Time
}

// Node represents a kubernetes node.
type Node struct {
	Name       string
	NodeUID    string
	Attributes map[string]string
}

type deleteRequest struct {
	// id is identifier (IP address or Pod UID) of pod to remove from pods map
	id PodIdentifier
	// pod is the exact *Pod pointer registered for this identifier at queue time.
	// The delete loop skips the request if c.Pods[id] no longer points to this
	// object, which covers both cross-pod replacement and active->stale->active
	// re-activation without any additional locking.
	pod *Pod
	ts  time.Time
}

// Filters is used to instruct the client on how to filter out k8s pods.
// Right now only filters supported are the ones supported by k8s API itself
// for performance reasons. We can support adding additional custom filters
// in future if there is a real need.
type Filters struct {
	Node      string
	Namespace string
	Fields    []FieldFilter
	Labels    []LabelFilter
}

// FieldFilter represents exactly one filter by field rule.
type FieldFilter struct {
	// Key matches the field name.
	Key string
	// Value matches the field value.
	Value string
	// Op determines the matching operation.
	// Currently only two operations are supported,
	//  - Equals
	//  - NotEquals
	Op selection.Operator
}

// LabelFilter represents exactly one filter by label rule.
type LabelFilter struct {
	// Key matches the label name.
	Key string
	// Value matches the label value.
	Value string
	// Op determines the matching operation.
	// The following operations are supported,
	//	- Exists
	// 	- DoesNotExist
	//	- Equals
	//	- DoubleEquals
	//	- NotEquals
	//	- GreaterThan
	//	- LessThan
	Op selection.Operator
}

// ExtractionRules is used to specify the information that needs to be extracted
// from pods and added to the spans as tags.
type ExtractionRules struct {
	CronJobName               bool
	CronJobUID                bool
	DeploymentName            bool
	DeploymentUID             bool
	DaemonSetUID              bool
	DaemonSetName             bool
	JobUID                    bool
	JobName                   bool
	Namespace                 bool
	PodName                   bool
	PodUID                    bool
	PodHostName               bool
	PodIP                     bool
	ReplicaSetID              bool
	ReplicaSetName            bool
	StatefulSetUID            bool
	StatefulSetName           bool
	Node                      bool
	NodeUID                   bool
	StartTime                 bool
	ContainerName             bool
	ContainerID               bool
	ContainerImageName        bool
	ContainerImageRepoDigests bool
	ContainerImageTag         bool // Legacy
	ContainerImageTags        bool // Stable
	ClusterUID                bool
	ServiceNamespace          bool
	ServiceName               bool
	ServiceVersion            bool
	ServiceInstanceID         bool

	Annotations []FieldExtractionRule
	Labels      []FieldExtractionRule
}

// IncludesOwnerMetadata determines whether the ExtractionRules include metadata about Pod Owners
func (rules *ExtractionRules) IncludesOwnerMetadata() bool {
	rulesNeedingOwnerMetadata := []bool{
		rules.CronJobName,
		rules.CronJobUID,
		rules.DeploymentName,
		rules.DeploymentUID,
		rules.DaemonSetUID,
		rules.DaemonSetName,
		rules.JobName,
		rules.JobUID,
		rules.ReplicaSetID,
		rules.ReplicaSetName,
		rules.StatefulSetUID,
		rules.StatefulSetName,
	}
	for _, ruleEnabled := range rulesNeedingOwnerMetadata {
		if ruleEnabled {
			return true
		}
	}
	return rules.ServiceName
}

// FieldExtractionRule is used to specify which fields to extract from pod fields
// and inject into spans as attributes.
type FieldExtractionRule struct {
	// Name is used to as the Span tag name.
	Name string
	// Key is used to lookup k8s pod fields.
	Key string
	// KeyRegex is a regular expression(full length match) used to extract a Key that matches the regex.
	KeyRegex             *regexp.Regexp
	HasKeyRegexReference bool
	// Regex is a regular expression used to extract a sub-part of a field value.
	// Full value is extracted when no regexp is provided.
	Regex *regexp.Regexp
	// From determines the kubernetes object the field should be retrieved from.
	// Currently only three values are supported,
	//  - pod
	//  - namespace
	//  - node
	//  - deployment
	//  - replicaset
	//  - statefulset
	//  - daemonset
	//  - job
	//  - cronjob
	//  - horizontalpodautoscaler
	From string
}

func (r *FieldExtractionRule) extractFromPodMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	// By default if the From field is not set for labels and annotations we want to extract them from pod
	if r.From == MetadataFromPod || r.From == "" {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromNamespaceMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromNamespace {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromNodeMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromNode {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromDeploymentMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromDeployment {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromReplicaSetMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromReplicaSet {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromStatefulSetMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromStatefulSet {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromDaemonSetMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromDaemonSet {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromJobMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromJob {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromCronJobMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromCronJob {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromHPAMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.From == MetadataFromHPA {
		r.extractFromMetadata(metadata, tags, attrFunc)
	}
}

func (r *FieldExtractionRule) extractFromMetadata(metadata, tags map[string]string, attrFunc AttributesFunction) {
	if r.KeyRegex != nil {
		for k, v := range metadata {
			if r.KeyRegex.MatchString(k) && v != "" {
				var name string
				if r.HasKeyRegexReference && r.Name != "" {
					var result []byte
					name = string(r.KeyRegex.ExpandString(result, r.Name, k, r.KeyRegex.FindStringSubmatchIndex(k)))
					tags[name] = v
				} else {
					kv := attrFunc(k, v)
					tags[string(kv.Key)] = kv.Value.AsString()
				}
			}
		}
	} else if v, ok := metadata[r.Key]; ok {
		// Use attrFunc to determine attribute name if no custom name was specified
		name := r.Name
		if name == "" {
			kv := attrFunc(r.Key, v)
			name = string(kv.Key)
		}
		tags[name] = r.extractField(v)
	}
}

func (r *FieldExtractionRule) extractField(v string) string {
	// Check if a subset of the field should be extracted with a regular expression
	// instead of the whole field.
	if r.Regex == nil {
		return v
	}

	matches := r.Regex.FindStringSubmatch(v)
	if len(matches) == 2 {
		return matches[1]
	}
	return ""
}

// Associations represent a list of rules for Pod metadata associations with resources
type Associations struct {
	Associations []Association
}

// Association represents one association rule
type Association struct {
	Sources []AssociationSource
}

// Excludes represent a list of Pods to ignore
type Excludes struct {
	Pods []ExcludePods
}

// ExcludePods represent a Pod name to ignore
type ExcludePods struct {
	Name *regexp.Regexp
}

type AssociationSource struct {
	From string
	Name string
}

// Deployment represents a kubernetes deployment.
type Deployment struct {
	Name       string
	UID        string
	Attributes map[string]string
}

// ReplicaSet represents a kubernetes replicaset.
type ReplicaSet struct {
	Name       string
	Namespace  string
	UID        string
	Deployment Deployment
	Attributes map[string]string
}

// StatefulSet represents a kubernetes statefulset.
type StatefulSet struct {
	Name       string
	UID        string
	Attributes map[string]string
}

// DaemonSet represents a kubernetes daemonset.
type DaemonSet struct {
	Name       string
	UID        string
	Attributes map[string]string
}

// Job represents a kubernetes job.
type Job struct {
	Name       string
	UID        string
	Attributes map[string]string
	CronJob    CronJob
}

// CronJob represents a kubernetes cronjob.
type CronJob struct {
	Name       string
	UID        string
	Attributes map[string]string
}

// HPA represents a kubernetes horizontalpodautoscaler.
type HPA struct {
	Name       string
	UID        string
	Attributes map[string]string
}

// K8SHPALabel and K8SHPAAnnotation mirror the generated per-resource label/annotation
// functions in go.opentelemetry.io/otel/semconv (e.g. K8SCronJobLabel) for the other
// workload types this processor supports. k8s.hpa.label/k8s.hpa.annotation are not yet
// part of a released semconv Go package, so they're declared locally here.

// K8SHPALabel returns the k8s.hpa.label.<key> attribute.
// TODO: replace with semconv.K8SHPALabel once available in go.opentelemetry.io/otel/semconv.
// See https://github.com/open-telemetry/semantic-conventions/blob/main/docs/registry/attributes/k8s.md#k8s-hpa-label
func K8SHPALabel(key, val string) attribute.KeyValue {
	return attribute.String("k8s.hpa.label."+key, val)
}

// K8SHPAAnnotation returns the k8s.hpa.annotation.<key> attribute.
// TODO: replace with semconv.K8SHPAAnnotation once available in go.opentelemetry.io/otel/semconv.
// See https://github.com/open-telemetry/semantic-conventions/blob/main/docs/registry/attributes/k8s.md#k8s-hpa-annotation
func K8SHPAAnnotation(key, val string) attribute.KeyValue {
	return attribute.String("k8s.hpa.annotation."+key, val)
}

func OtelAnnotations() FieldExtractionRule {
	return FieldExtractionRule{
		Name:                 "$1",
		KeyRegex:             regexp.MustCompile(`^resource\.opentelemetry\.io/(.+)$`),
		HasKeyRegexReference: true,
		From:                 MetadataFromPod,
	}
}
