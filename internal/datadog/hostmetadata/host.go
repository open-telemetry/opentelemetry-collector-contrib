// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package hostmetadata // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata"

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes/source"
	"go.opentelemetry.io/collector/component"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/azure"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/ec2"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/ecs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/gcp"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/k8s"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/system"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/provider"
)

// Hostname detector names.
const (
	DetectorConfig     = "config"
	DetectorAzure      = "azure"
	DetectorECS        = "ecs"
	DetectorEC2        = "ec2"
	DetectorGCP        = "gcp"
	DetectorKubernetes = "kubernetes"
	DetectorSystem     = "system"
)

// DefaultDetectors returns the default hostname detectors, in priority order.
func DefaultDetectors() []string {
	return []string{DetectorConfig, DetectorAzure, DetectorECS, DetectorEC2, DetectorGCP, DetectorKubernetes, DetectorSystem}
}

// clusterNameDetectors are the detectors that can also provide a Kubernetes cluster name.
var clusterNameDetectors = []string{DetectorAzure, DetectorEC2, DetectorGCP}

// GetSourceProvider builds the hostname resolution chain using all default detectors.
func GetSourceProvider(set component.TelemetrySettings, configHostname string, timeout time.Duration) (source.Provider, error) {
	return GetSourceProviderWithDetectors(set, configHostname, timeout, nil)
}

// GetSourceProviderWithDetectors builds the hostname resolution chain using only the given detectors,
// in the given priority order. If detectors is nil, DefaultDetectors is used. An empty (non-nil) list is an error.
// Detectors not in the list are never invoked, including for Kubernetes cluster name lookup.
func GetSourceProviderWithDetectors(set component.TelemetrySettings, configHostname string, timeout time.Duration, detectors []string) (source.Provider, error) {
	if detectors == nil {
		detectors = DefaultDetectors()
	}
	if len(detectors) == 0 {
		return nil, errors.New("at least one hostname detector is required")
	}

	providers, aliased, err := buildProviders(set, configHostname, detectors)
	if err != nil {
		return nil, err
	}

	chain, err := provider.Chain(set.Logger, providers, detectors, aliased, timeout)
	if err != nil {
		return nil, err
	}

	return provider.Once(chain), nil
}

// clusterNamePriority returns the detectors that are used for Kubernetes cluster name lookup,
// in the order they appear in detectors.
func clusterNamePriority(detectors []string) []string {
	var out []string
	for _, d := range detectors {
		if slices.Contains(clusterNameDetectors, d) {
			out = append(out, d)
		}
	}
	return out
}

// buildProviders builds the providers for the given detectors. It returns the providers by name
// and the list of aliased providers.
func buildProviders(set component.TelemetrySettings, configHostname string, detectors []string) (map[string]source.Provider, []string, error) {
	for i, name := range detectors {
		if !slices.Contains(DefaultDetectors(), name) {
			return nil, nil, fmt.Errorf("unknown hostname detector %q", name)
		}
		if slices.Contains(detectors[:i], name) {
			return nil, nil, fmt.Errorf("duplicate hostname detector %q", name)
		}
	}

	var (
		azureProvider *azure.Provider
		ec2Provider   *ec2.Provider
		gcpProvider   *gcp.Provider
		err           error
	)
	if slices.Contains(detectors, DetectorAzure) {
		azureProvider = azure.NewProvider()
	}
	if slices.Contains(detectors, DetectorEC2) {
		ec2Provider, err = ec2.NewProvider(set.Logger)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to build EC2 provider: %w", err)
		}
	}
	if slices.Contains(detectors, DetectorGCP) {
		gcpProvider = gcp.NewProvider()
	}

	providers := make(map[string]source.Provider, len(detectors))
	var aliased []string
	for _, name := range detectors {
		switch name {
		case DetectorConfig:
			providers[name] = provider.Config(configHostname)
		case DetectorAzure:
			providers[name] = azureProvider
		case DetectorECS:
			ecsProvider, err := ecs.NewProvider(set)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to build ECS Fargate provider: %w", err)
			}
			providers[name] = ecsProvider
		case DetectorEC2:
			providers[name] = ec2Provider
		case DetectorGCP:
			providers[name] = gcpProvider
		case DetectorKubernetes:
			clusterPriority := clusterNamePriority(detectors)
			clusterProviders := make(map[string]provider.ClusterNameProvider, len(clusterPriority))
			for _, d := range clusterPriority {
				switch d {
				case DetectorAzure:
					clusterProviders[d] = azureProvider
				case DetectorEC2:
					clusterProviders[d] = ec2Provider
				case DetectorGCP:
					clusterProviders[d] = gcpProvider
				}
			}
			clusterNameProvider, err := provider.ChainCluster(set.Logger, clusterProviders, clusterPriority)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to build Kubernetes cluster name provider: %w", err)
			}
			k8sProvider, err := k8s.NewProvider(set.Logger, clusterNameProvider)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to build Kubernetes hostname provider: %w", err)
			}
			providers[name] = k8sProvider
			aliased = append(aliased, name)
		case DetectorSystem:
			providers[name] = system.NewProvider(set.Logger)
		}
	}

	return providers, aliased, nil
}
