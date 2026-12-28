// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package hostmetadata // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata"

import (
	"fmt"
	"slices"
	"time"

	"github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes/source"
	"go.opentelemetry.io/collector/component"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/detectors"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/azure"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/ec2"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/ecs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/gcp"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/k8s"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/internal/system"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata/provider"
)

// GetSourceProvider builds the hostname resolution chain using all default detectors.
func GetSourceProvider(set component.TelemetrySettings, configHostname string, timeout time.Duration) (source.Provider, error) {
	return GetSourceProviderWithDetectors(set, configHostname, timeout, nil)
}

// GetSourceProviderWithDetectors builds the hostname resolution chain using only the given detectors,
// in the given priority order. If names is nil, detectors.Default is used. An empty (non-nil) list is an error.
// Detectors not in the list are never invoked, including for Kubernetes cluster name lookup.
func GetSourceProviderWithDetectors(set component.TelemetrySettings, configHostname string, timeout time.Duration, names []string) (source.Provider, error) {
	if names == nil {
		names = detectors.Default()
	}
	if err := detectors.Validate(names); err != nil {
		return nil, err
	}

	providers, aliased, err := buildProviders(set, configHostname, names)
	if err != nil {
		return nil, err
	}

	chain, err := provider.Chain(set.Logger, providers, names, aliased, timeout)
	if err != nil {
		return nil, err
	}

	return provider.Once(chain), nil
}

// clusterNamePriority returns the detectors that are used for Kubernetes cluster name lookup,
// in the order they appear in names.
func clusterNamePriority(names []string) []string {
	var out []string
	for _, d := range names {
		if slices.Contains(detectors.ClusterName(), d) {
			out = append(out, d)
		}
	}
	return out
}

// buildProviders builds the providers for the given detectors, which must be valid.
// It returns the providers by name and the list of aliased providers.
func buildProviders(set component.TelemetrySettings, configHostname string, names []string) (map[string]source.Provider, []string, error) {
	var (
		azureProvider *azure.Provider
		ec2Provider   *ec2.Provider
		gcpProvider   *gcp.Provider
		err           error
	)
	if slices.Contains(names, detectors.Azure) {
		azureProvider = azure.NewProvider()
	}
	if slices.Contains(names, detectors.EC2) {
		ec2Provider, err = ec2.NewProvider(set.Logger)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to build EC2 provider: %w", err)
		}
	}
	if slices.Contains(names, detectors.GCP) {
		gcpProvider = gcp.NewProvider()
	}

	providers := make(map[string]source.Provider, len(names))
	var aliased []string
	for _, name := range names {
		switch name {
		case detectors.Config:
			providers[name] = provider.Config(configHostname)
		case detectors.Azure:
			providers[name] = azureProvider
		case detectors.ECS:
			ecsProvider, err := ecs.NewProvider(set)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to build ECS Fargate provider: %w", err)
			}
			providers[name] = ecsProvider
		case detectors.EC2:
			providers[name] = ec2Provider
		case detectors.GCP:
			providers[name] = gcpProvider
		case detectors.Kubernetes:
			clusterPriority := clusterNamePriority(names)
			clusterProviders := make(map[string]provider.ClusterNameProvider, len(clusterPriority))
			for _, d := range clusterPriority {
				switch d {
				case detectors.Azure:
					clusterProviders[d] = azureProvider
				case detectors.EC2:
					clusterProviders[d] = ec2Provider
				case detectors.GCP:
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
		case detectors.System:
			providers[name] = system.NewProvider(set.Logger)
		}
	}

	return providers, aliased, nil
}
