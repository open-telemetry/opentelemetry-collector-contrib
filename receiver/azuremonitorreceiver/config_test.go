// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorreceiver

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azuremonitorreceiver/internal/metadata"
)

func TestConfigValidateTimeGrainOverrides(t *testing.T) {
	cfg := Config{
		SubscriptionIDs: []string{"test"},
		Authentication:  &AuthConfig{AuthenticatorID: testAuthID},
		Cloud:           defaultCloud,
		TimeGrainOverrides: MetricTimeGrainOverrides{
			"Microsoft.ElasticSan/elasticSans": map[string]string{
				"ElasticSanProvisionedBase": "pt30m",
			},
		},
	}
	require.NoError(t, cfg.Validate())

	cfg.TimeGrainOverrides["Microsoft.ElasticSan/elasticSans"]["ElasticSanProvisionedBase"] = "PT2M"
	require.ErrorContains(t, cfg.Validate(), "unsupported time grain")
}

func TestRemovedCredentialSettings(t *testing.T) {
	for _, key := range []string{"credentials", "client_id", "client_secret", "federated_token_file"} {
		t.Run(key, func(t *testing.T) {
			cm := confmap.NewFromStringMap(map[string]any{
				"discover_subscriptions": true,
				"auth":                   map[string]any{"authenticator": "azure_auth"},
				key:                      "unused",
			})
			require.ErrorContains(t, cm.Unmarshal(createDefaultConfig()), key)
		})
	}
}

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	withAuth := func() *Config {
		cfg := createDefaultConfig().(*Config)
		cfg.Authentication = &AuthConfig{AuthenticatorID: component.MustNewID("azure_auth")}
		return cfg
	}

	tests := []struct {
		id          component.ID
		expected    component.Config
		expectedErr string
	}{
		{
			id: component.NewIDWithName(metadata.Type, "valid_subscription_ids"),
			expected: func() component.Config {
				cfg := withAuth()
				cfg.SubscriptionIDs = []string{"test"}
				return cfg
			}(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "valid_time_grain_overrides"),
			expected: func() component.Config {
				cfg := withAuth()
				cfg.SubscriptionIDs = []string{"test"}
				cfg.TimeGrainOverrides = MetricTimeGrainOverrides{
					"Microsoft.ElasticSan/elasticSans": map[string]string{
						"ElasticSanProvisionedBase": "PT30M",
					},
				}
				return cfg
			}(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "valid_discover_subscription"),
			expected: func() component.Config {
				cfg := withAuth()
				cfg.DiscoverSubscriptions = true
				return cfg
			}(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "append_tags_all"),
			expected: func() component.Config {
				cfg := withAuth()
				cfg.SubscriptionIDs = []string{"test"}
				cfg.AppendTagsAsAttributes = []string{"*"}
				return cfg
			}(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "append_tags_specific"),
			expected: func() component.Config {
				cfg := withAuth()
				cfg.SubscriptionIDs = []string{"test"}
				cfg.AppendTagsAsAttributes = []string{"service", "environment"}
				return cfg
			}(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "resource_tags"),
			expected: func() component.Config {
				cfg := withAuth()
				cfg.SubscriptionIDs = []string{"test"}

				value := "production"
				cfg.ResourceTags = []ResourceTagFilter{
					{
						Name:  "environment",
						Value: &value,
					},
					{
						Name: "team",
					},
				}
				return cfg
			}(),
		},
		{
			id:          component.NewIDWithName(metadata.Type, "missing_subscriptions"),
			expectedErr: errMissingSubscriptionIDs.Error(),
		},
		{
			id:          component.NewIDWithName(metadata.Type, "invalid_cloud"),
			expectedErr: errInvalidCloud.Error(),
		},
		{
			id:          component.NewIDWithName(metadata.Type, "missing_auth"),
			expectedErr: errMissingAuthenticator.Error(),
		},
		{
			id:          component.NewIDWithName(metadata.Type, "missing_authenticator"),
			expectedErr: errMissingAuthenticator.Error(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "valid_authenticator"),
			expected: func() component.Config {
				cfg := createDefaultConfig().(*Config)
				cfg.DiscoverSubscriptions = true
				cfg.TenantID = "fake-tenant-id"
				cfg.Authentication = &AuthConfig{AuthenticatorID: testAuthID}
				return cfg
			}(),
		},
		{
			id:          component.NewIDWithName(metadata.Type, "max_resources_per_batch_negative_value"),
			expectedErr: errInvalidMaxResPerBatch.Error(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "valid_min_lookback_range"),
			expected: func() component.Config {
				cfg := createDefaultConfig().(*Config)
				cfg.SubscriptionIDs = []string{"test"}
				cfg.Authentication = &AuthConfig{AuthenticatorID: testAuthID}
				cfg.MinLookbackRange = 30 * time.Minute
				return cfg
			}(),
		},
		{
			id:          component.NewIDWithName(metadata.Type, "min_lookback_range_negative_value"),
			expectedErr: errInvalidMinLookbackRange.Error(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.Name(), func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			err = confmap.Validate(cfg)
			if tt.expectedErr != "" {
				assert.ErrorContains(t, err, tt.expectedErr)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected, cfg)
			}
		})
	}
}
