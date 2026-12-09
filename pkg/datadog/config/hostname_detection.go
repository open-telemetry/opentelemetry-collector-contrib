// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package config // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/config"

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Hostname detector names.
const (
	// HostnameDetectorConfig uses the `hostname` setting.
	HostnameDetectorConfig = "config"
	// HostnameDetectorAzure uses the Azure instance metadata service.
	HostnameDetectorAzure = "azure"
	// HostnameDetectorECS uses the ECS task metadata endpoint.
	HostnameDetectorECS = "ecs"
	// HostnameDetectorEC2 uses the EC2 instance metadata service.
	HostnameDetectorEC2 = "ec2"
	// HostnameDetectorGCP uses the GCP metadata server.
	HostnameDetectorGCP = "gcp"
	// HostnameDetectorKubernetes uses the Kubernetes node name and cluster name.
	HostnameDetectorKubernetes = "kubernetes"
	// HostnameDetectorSystem uses the system hostname.
	HostnameDetectorSystem = "system"
)

// DefaultHostnameDetectors returns all hostname detectors, in the default priority order.
func DefaultHostnameDetectors() []string {
	return []string{
		HostnameDetectorConfig,
		HostnameDetectorAzure,
		HostnameDetectorECS,
		HostnameDetectorEC2,
		HostnameDetectorGCP,
		HostnameDetectorKubernetes,
		HostnameDetectorSystem,
	}
}

// HostnameDetectionConfig defines the hostname detection configuration.
type HostnameDetectionConfig struct {
	// Detectors is the ordered list of detectors used to determine the fallback hostname.
	// Detectors are tried in priority order and the first one that succeeds is used.
	// Detectors that are not listed are never invoked. The cloud provider detectors
	// (azure, ec2, gcp) are also used, in the same order, to determine the Kubernetes
	// cluster name for the kubernetes detector.
	//
	// Valid values are 'config', 'azure', 'ecs', 'ec2', 'gcp', 'kubernetes' and 'system'.
	// Default is all detectors in the order listed above. It cannot be set to an empty list.
	Detectors []string `mapstructure:"detectors"`
	// prevent unkeyed literal initialization
	_ struct{}
}

// Validate the hostname detection configuration.
// A nil list (for example, in a configuration built in code) means the default detectors.
func (c *HostnameDetectionConfig) Validate() error {
	if c.Detectors != nil && len(c.Detectors) == 0 {
		return errors.New("hostname_detection::detectors must contain at least one detector")
	}
	valid := DefaultHostnameDetectors()
	seen := make(map[string]struct{}, len(c.Detectors))
	for _, d := range c.Detectors {
		if !slices.Contains(valid, d) {
			return fmt.Errorf("hostname_detection::detectors contains invalid detector %q, valid values are: %s", d, strings.Join(valid, ", "))
		}
		if _, ok := seen[d]; ok {
			return fmt.Errorf("hostname_detection::detectors contains duplicate detector %q", d)
		}
		seen[d] = struct{}{}
	}
	return nil
}
