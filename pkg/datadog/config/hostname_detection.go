// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package config // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/config"

import (
	"fmt"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/detectors"
)

// DefaultHostnameDetectors returns all hostname detectors, in the default priority order.
func DefaultHostnameDetectors() []string {
	return detectors.Default()
}

// HostnameDetectionConfig defines the hostname detection configuration.
type HostnameDetectionConfig struct {
	// Detectors is the ordered list of detectors used to determine the fallback hostname.
	// Detectors are tried in priority order and the first one that succeeds is used.
	// Detectors that are not listed are never invoked. The cloud provider detectors
	// (azure, ec2, gcp) are also used, in the same order, to determine the Kubernetes
	// cluster name for the kubernetes detector. If none of them is listed, the kubernetes
	// detector uses the node name without the cluster name.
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
	if c.Detectors == nil {
		return nil
	}
	if err := detectors.Validate(c.Detectors); err != nil {
		return fmt.Errorf("detectors: %w", err)
	}
	return nil
}
