// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package googleclientauthextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/googleclientauthextension"

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap/confmaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/googleclientauthextension/internal/clientauth"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/googleclientauthextension/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	assert.Equal(t, cfg.(*Config), factory.CreateDefaultConfig().(*Config))

	sub, err = cm.Sub(component.NewIDWithName(metadata.Type, "customname").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))

	assert.Equal(t, &Config{
		Config: clientauth.Config{
			Project:        "my-project",
			Scopes:         []string{"https://www.something.com/hello", "https://www.something.com/world"},
			QuotaProject:   "other-project",
			TokenType:      "access_token",
			Audience:       "my-audience",
			TokenHeader:    "authorization",
			UniverseDomain: "example.com",
		},
	}, cfg)

	cfg = factory.CreateDefaultConfig()
	sub, err = cm.Sub(component.NewIDWithName(metadata.Type, "kafka").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))
	require.NoError(t, cfg.(*Config).Validate())

	expected := factory.CreateDefaultConfig().(*Config)
	expected.Config.TokenType = "google_managed_kafka"
	expected.Config.Principal = "kafka-client@my-project.iam.gserviceaccount.com"
	assert.Equal(t, expected, cfg)
}

func TestValidate(t *testing.T) {
	assert.NoError(t, NewFactory().CreateDefaultConfig().(*Config).Validate())
}
