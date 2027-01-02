// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobserver // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer/k8sobserver"

import (
	"errors"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
)

// Config defines configuration for k8s attributes processor.
type Config struct {
	APIConfig k8sconfig.APIConfig `mapstructure:",squash"`

	// Node is the node name to limit the discovery of pod, port, node, and endpointslice endpoints.
	// Providing no value (the default) results in discovering endpoints for all available nodes.
	// For endpointslice endpoints, filtering is performed client-side against each endpoint's nodeName
	// (endpoints without a nodeName are skipped when Node is set); API watch volume is not reduced.
	// For example, node name can be set using the downward API inside the collector
	// pod spec as follows:
	//
	// env:
	//   - name: K8S_NODE_NAME
	//     valueFrom:
	//       fieldRef:
	//         fieldPath: spec.nodeName
	//
	// Then set this value to ${env:K8S_NODE_NAME} in the configuration.
	Node string `mapstructure:"node"`
	// ObservePods determines whether to report observer pod and port endpoints. If `true` and Node is specified
	// it will only discover pod and port endpoints whose `spec.nodeName` matches the provided node name. If `true` and
	// Node isn't specified, it will discover all available pod and port endpoints. `true` by default.
	ObservePods bool `mapstructure:"observe_pods"`
	// ObserveEphemeralContainers determines whether to also report pod container endpoints for ephemeral
	// containers, such as the ones `kubectl debug` adds. Requires ObservePods. `false` by default.
	ObserveEphemeralContainers bool `mapstructure:"observe_ephemeral_containers"`
	// ObserveNodes determines whether to report observer k8s.node endpoints. If `true` and Node is specified
	// it will only discover node endpoints whose `metadata.name` matches the provided node name. If `true` and
	// Node isn't specified, it will discover all available node endpoints. `false` by default.
	ObserveNodes bool `mapstructure:"observe_nodes"`
	// ObserveServices determines whether to report observer service and port endpoints. `false` by default.
	ObserveServices bool `mapstructure:"observe_services"`
	// ObserveIngresses determines whether to report observer ingress. `false` by default.
	ObserveIngresses bool `mapstructure:"observe_ingresses"`
	// ObserveEndpointSlices determines whether to report observer k8s.endpointslice endpoints.
	// When enabled, the observer also watches Kubernetes Services in scope to join Service metadata
	// onto each backend endpoint, so RBAC read access to both discovery.k8s.io/endpointslices and
	// core/services is required even when observe_services is false. If `true` and Node is specified,
	// only endpoints whose `nodeName` matches the provided node name are reported (endpoints with an
	// unset `nodeName` are skipped). `false` by default.
	ObserveEndpointSlices bool `mapstructure:"observe_endpointslices"`
	// Namespaces limits the namespaces for the observed resources. By default, all namespaces will be observed.
	Namespaces []string `mapstructure:"namespaces"`
}

// Validate checks if the extension configuration is valid
func (cfg *Config) Validate() error {
	if !cfg.ObservePods && !cfg.ObserveNodes && !cfg.ObserveServices && !cfg.ObserveIngresses && !cfg.ObserveEndpointSlices {
		return errors.New("one of observe_pods, observe_nodes, observe_services, observe_ingresses and observe_endpointslices must be true")
	}
	if cfg.ObserveEphemeralContainers && !cfg.ObservePods {
		return errors.New("observe_ephemeral_containers requires observe_pods")
	}
	return nil
}
