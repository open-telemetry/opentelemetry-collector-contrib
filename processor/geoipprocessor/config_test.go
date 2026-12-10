// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package geoipprocessor

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/otelcol/otelcoltest"
	"go.opentelemetry.io/otel/attribute"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider"
	maxmind "github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		id                     component.ID
		expected               component.Config
		validateErrorMessage   string
		unmarshalErrorMessages []string
	}{
		{
			id:                   component.NewID(metadata.Type),
			validateErrorMessage: "must specify at least one geo IP data provider when using the geoip processor",
		},
		{
			id: component.NewIDWithName(metadata.Type, "maxmind"),
			expected: &Config{
				Context: resource,
				Providers: map[string]provider.Config{
					"maxmind": newMaxMindConfig(),
				},
				Attributes:        defaultAttributes,
				ErrorMode:         ottl.PropagateError,
				providerFactories: defaultProviderFactories,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "maxmind_record_context"),
			expected: &Config{
				Context: record,
				Providers: map[string]provider.Config{
					"maxmind": newMaxMindConfig(),
				},
				Attributes:        defaultAttributes,
				ErrorMode:         ottl.PropagateError,
				providerFactories: defaultProviderFactories,
			},
		},
		{
			id:                     component.NewIDWithName(metadata.Type, "invalid_providers_config"),
			unmarshalErrorMessages: []string{"unexpected sub-config value kind for key:providers", "kind:string"},
		},
		{
			id:                     component.NewIDWithName(metadata.Type, "invalid_source"),
			unmarshalErrorMessages: []string{"unknown context not.an.otlp.context, available values: resource, record"},
		},
		{
			id:                   component.NewIDWithName(metadata.Type, "invalid_source_attributes"),
			validateErrorMessage: "the attributes array must not be empty",
		},
		{
			id: component.NewIDWithName(metadata.Type, "custom_source_attributes"),
			expected: &Config{
				Context: resource,
				Providers: map[string]provider.Config{
					"maxmind": newMaxMindConfig(),
				},
				Attributes:        []attribute.Key{"client.address", "source.address", "custom.address"},
				ErrorMode:         ottl.PropagateError,
				providerFactories: defaultProviderFactories,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "error_mode_ignore"),
			expected: &Config{
				Context: resource,
				Providers: map[string]provider.Config{
					"maxmind": newMaxMindConfig(),
				},
				Attributes:        defaultAttributes,
				ErrorMode:         ottl.IgnoreError,
				providerFactories: defaultProviderFactories,
			},
		},
		{
			id:                     component.NewIDWithName(metadata.Type, "invalid_error_mode"),
			unmarshalErrorMessages: []string{"unknown error mode not_a_mode"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
			require.NoError(t, err)

			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)

			if len(tt.unmarshalErrorMessages) > 0 {
				err := sub.Unmarshal(cfg)
				for _, message := range tt.unmarshalErrorMessages {
					assert.ErrorContains(t, err, message)
				}
				return
			}
			require.NoError(t, sub.Unmarshal(cfg))

			if tt.validateErrorMessage != "" {
				assert.EqualError(t, confmap.Validate(cfg), tt.validateErrorMessage)
				return
			}

			assert.NoError(t, confmap.Validate(cfg))
			assert.Equal(t, tt.expected, cfg)
		})
	}
}

// newMaxMindConfig returns the default maxmind provider config with database_path /tmp/db.
func newMaxMindConfig() *maxmind.Config {
	cfg := (&maxmind.Factory{}).CreateDefaultConfig().(*maxmind.Config)
	cfg.DatabasePath = "/tmp/db"
	return cfg
}


func TestLoadConfig_InvalidProviderKey(t *testing.T) {
	factories, err := otelcoltest.NopFactories()
	require.NoError(t, err)

	factory := NewFactory()
	factories.Processors[metadata.Type] = factory
	_, err = otelcoltest.LoadConfigAndValidate(filepath.Join("testdata", "config-invalidProviderKey.yaml"), factories)

	require.ErrorContains(t, err, "invalid provider key: invalidProviderKey")
}

func TestLoadConfig_ValidProviderKey(t *testing.T) {
	type dbMockConfig struct {
		Database string `mapstructure:"database"`
		providerConfigMock
	}
	baseMockFactory.CreateDefaultConfigF = func() provider.Config {
		return &dbMockConfig{providerConfigMock: providerConfigMock{func() error { return nil }}}
	}

	factories, err := otelcoltest.NopFactories()
	require.NoError(t, err)

	factories.Processors[metadata.Type] = newFactoryWithMocks(map[string]provider.GeoIPProviderFactory{"mock": &baseMockFactory})
	collectorConfig, err := otelcoltest.LoadConfigAndValidate(filepath.Join("testdata", "config-mockProvider.yaml"), factories)

	require.NoError(t, err)
	actualDbMockConfig := collectorConfig.Processors[component.NewID(metadata.Type)].(*Config).Providers["mock"].(*dbMockConfig)
	require.Equal(t, "/tmp/geodata.csv", actualDbMockConfig.Database)

	// assert provider unmarshall configuration error by removing the database fieldfrom the configuration struct
	baseMockFactory.CreateDefaultConfigF = func() provider.Config {
		return &providerConfigMock{func() error { return nil }}
	}

	factories.Processors[metadata.Type] = newFactoryWithMocks(map[string]provider.GeoIPProviderFactory{"mock": &baseMockFactory})
	_, err = otelcoltest.LoadConfigAndValidate(filepath.Join("testdata", "config-mockProvider.yaml"), factories)

	require.ErrorContains(t, err, "'geoipprocessor.providerConfigMock' has invalid keys: database")
}

func TestLoadConfig_ProviderValidateError(t *testing.T) {
	baseMockFactory.CreateDefaultConfigF = func() provider.Config {
		sampleConfig := struct {
			Database string `mapstructure:"database"`
			providerConfigMock
		}{
			"",
			providerConfigMock{func() error { return errors.New("error validating mocked config") }},
		}
		return &sampleConfig
	}

	factories, err := otelcoltest.NopFactories()
	require.NoError(t, err)

	factories.Processors[metadata.Type] = newFactoryWithMocks(map[string]provider.GeoIPProviderFactory{"mock": &baseMockFactory})
	_, err = otelcoltest.LoadConfigAndValidate(filepath.Join("testdata", "config-mockProvider.yaml"), factories)

	require.ErrorContains(t, err, "error validating provider mock")
}
