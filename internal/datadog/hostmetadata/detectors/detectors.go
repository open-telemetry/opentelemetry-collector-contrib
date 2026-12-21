// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package detectors defines the names of the hostname detectors used by the Datadog components.
// It has no dependencies besides the standard library, so that configuration packages can use it.
package detectors // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/detectors"

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Hostname detector names.
const (
	// Config uses the `hostname` setting.
	Config = "config"
	// Azure uses the Azure instance metadata service.
	Azure = "azure"
	// ECS uses the ECS task metadata endpoint.
	ECS = "ecs"
	// EC2 uses the EC2 instance metadata service.
	EC2 = "ec2"
	// GCP uses the GCP metadata server.
	GCP = "gcp"
	// Kubernetes uses the Kubernetes node name and, when available, the cluster name.
	Kubernetes = "kubernetes"
	// System uses the system hostname.
	System = "system"
)

// Default returns all hostname detectors, in the default priority order.
func Default() []string {
	return []string{Config, Azure, ECS, EC2, GCP, Kubernetes, System}
}

// ClusterName returns the detectors that can also provide a Kubernetes cluster name.
func ClusterName() []string {
	return []string{Azure, EC2, GCP}
}

// ErrEmpty is returned by Validate when the list of detectors is empty.
var ErrEmpty = errors.New("at least one hostname detector is required")

// Validate checks that the list is not empty and only contains known, unique detectors.
func Validate(list []string) error {
	if len(list) == 0 {
		return ErrEmpty
	}
	valid := Default()
	for i, d := range list {
		if !slices.Contains(valid, d) {
			return fmt.Errorf("invalid hostname detector %q, valid values are: %s", d, strings.Join(valid, ", "))
		}
		if slices.Contains(list[:i], d) {
			return fmt.Errorf("duplicate hostname detector %q", d)
		}
	}
	return nil
}
