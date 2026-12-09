// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package hostmetadata

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes/source"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
)

func TestHost(t *testing.T) {
	p, err := GetSourceProvider(componenttest.NewNopTelemetrySettings(), "test-host", 31*time.Second)
	require.NoError(t, err)
	src, err := p.Source(t.Context())
	require.NoError(t, err)
	assert.Equal(t, source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}, src) //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
}

func TestDefaultDetectorsMatchesPreviousOrder(t *testing.T) {
	assert.Equal(t, []string{"config", "azure", "ecs", "ec2", "gcp", "kubernetes", "system"}, DefaultDetectors())
	assert.Equal(t, []string{"azure", "ec2", "gcp"}, clusterNamePriority(DefaultDetectors()))
}

func TestClusterNamePriority(t *testing.T) {
	tests := []struct {
		name      string
		detectors []string
		expected  []string
	}{
		{name: "default", detectors: DefaultDetectors(), expected: []string{"azure", "ec2", "gcp"}},
		{name: "custom order", detectors: []string{"kubernetes", "gcp", "system", "ec2"}, expected: []string{"gcp", "ec2"}},
		{name: "gcp excluded", detectors: []string{"config", "azure", "ec2", "kubernetes", "system"}, expected: []string{"azure", "ec2"}},
		{name: "no cloud providers", detectors: []string{"kubernetes", "system"}, expected: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, clusterNamePriority(tt.detectors))
		})
	}
}

func TestBuildProviders(t *testing.T) {
	set := componenttest.NewNopTelemetrySettings()
	tests := []struct {
		name            string
		detectors       []string
		expectedAliased []string
		err             string
	}{
		{name: "default", detectors: DefaultDetectors(), expectedAliased: []string{"kubernetes"}},
		{name: "subset without kubernetes", detectors: []string{"system", "config"}},
		{name: "kubernetes without cloud providers", detectors: []string{"kubernetes", "system"}, expectedAliased: []string{"kubernetes"}},
		{name: "unknown detector", detectors: []string{"config", "alibaba"}, err: `unknown hostname detector "alibaba"`},
		{name: "duplicate detector", detectors: []string{"gcp", "system", "gcp"}, err: `duplicate hostname detector "gcp"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			providers, aliased, err := buildProviders(set, "test-host", tt.detectors)
			if tt.err != "" {
				assert.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.ElementsMatch(t, tt.detectors, slices.Collect(maps.Keys(providers)))
			for _, p := range providers {
				assert.NotNil(t, p)
			}
			assert.Equal(t, tt.expectedAliased, aliased)
		})
	}
}

func TestGetSourceProviderWithDetectors(t *testing.T) {
	set := componenttest.NewNopTelemetrySettings()

	t.Run("nil uses defaults", func(t *testing.T) {
		p, err := GetSourceProviderWithDetectors(set, "test-host", 31*time.Second, nil)
		require.NoError(t, err)
		src, err := p.Source(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "test-host", src.Identifier) //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
	})

	t.Run("config only", func(t *testing.T) {
		p, err := GetSourceProviderWithDetectors(set, "test-host", 31*time.Second, []string{"config"})
		require.NoError(t, err)
		src, err := p.Source(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "test-host", src.Identifier) //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
	})

	t.Run("config excluded", func(t *testing.T) {
		p, err := GetSourceProviderWithDetectors(set, "", 31*time.Second, []string{"config"})
		require.NoError(t, err)
		_, err = p.Source(t.Context())
		assert.Error(t, err)
	})

	t.Run("empty list", func(t *testing.T) {
		_, err := GetSourceProviderWithDetectors(set, "test-host", 31*time.Second, []string{})
		assert.EqualError(t, err, "at least one hostname detector is required")
	})

	t.Run("invalid detector", func(t *testing.T) {
		_, err := GetSourceProviderWithDetectors(set, "test-host", 31*time.Second, []string{"invalid"})
		assert.EqualError(t, err, `unknown hostname detector "invalid"`)
	})
}
