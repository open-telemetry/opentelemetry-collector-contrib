// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sclusterreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver"

import (
	"fmt"
	"time"

	"go.opentelemetry.io/collector/component"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sclusterreceiver/internal/pod"
)

// Config defines configuration for kubernetes cluster receiver.
type Config struct {
	APIConfig k8sconfig.APIConfig `mapstructure:",squash"`

	// Collection interval for metrics.
	CollectionInterval time.Duration `mapstructure:"collection_interval"`

	// Node condition types to report. See all condition types, see
	// here: https://kubernetes.io/docs/concepts/architecture/nodes/#condition.
	NodeConditionTypesToReport []string `mapstructure:"node_conditions_to_report"`
	// Allocate resource types to report. See all resource types, see
	// here: https://kubernetes.io/docs/tasks/administer-cluster/reserve-compute-resources/#node-allocatable
	AllocatableTypesToReport []string `mapstructure:"allocatable_types_to_report"`
	// List of exporters to which metadata from this receiver should be forwarded to.
	MetadataExporters []string `mapstructure:"metadata_exporters"`

	// Whether OpenShift support should be enabled or not.
	Distribution string `mapstructure:"distribution"`

	// Collection interval for metadata.
	// Metadata of the particular entity in the cluster is collected when the entity changes.
	// In addition metadata of all entities is collected periodically even if no changes happen.
	// Setting the duration to 0 will disable periodic collection (however will not impact
	// metadata collection on changes).
	MetadataCollectionInterval time.Duration `mapstructure:"metadata_collection_interval"`

	// MetricsBuilderConfig allows customizing scraped metrics/attributes representation.
	MetricsBuilderConfig metadata.MetricsBuilderConfig `mapstructure:",squash"`

	// Deprecated: This field is no longer supported, use cfg.Namespaces instead.
	Namespace string `mapstructure:"namespace"`

	// Namespaces to fetch resources from. If this is set, certain cluster-wide resources such as Nodes or Namespaces
	// will not be able to be observed. Setting this option is recommended in environments where due to security restrictions
	// the collector cannot be granted cluster-wide permissions.
	Namespaces []string `mapstructure:"namespaces"`

	// K8sLeaderElector defines the reference to the k8s leader elector extension
	// use this when k8s cluster receiver needs to be deployed in HA mode
	K8sLeaderElector *component.ID `mapstructure:"k8s_leader_elector"`

	// ContainerMetricsConfig controls collection of k8s.container metrics for sidecar, init and
	// ephemeral containers.
	pod.ContainerMetricsConfig `mapstructure:",squash"`

	// EmitStaleMarkers makes the receiver send a data point with the NoRecordedValue flag for every series
	// that it sent in the previous collection and does not send any more. Without it the series of a deleted
	// object, or of one whose resource attributes change such as a pod that gets scheduled on a node, stay
	// alive on the backend until its lookback window runs out, and are counted along with the series that
	// replaces them. Not every exporter understands the flag, so it is off by default.
	EmitStaleMarkers bool `mapstructure:"emit_stale_markers"`
}

func (cfg *Config) Validate() error {
	switch cfg.Distribution {
	case distributionOpenShift:
	case distributionKubernetes:
	default:
		return fmt.Errorf("\"%s\" is not a supported distribution. Must be one of: \"openshift\", \"kubernetes\"", cfg.Distribution)
	}

	return nil
}
