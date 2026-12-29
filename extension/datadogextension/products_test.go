// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !freebsd && !solaris

package datadogextension

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/extension/extensiontest"
)

func TestProductsAloneStartSDKListener(t *testing.T) {
	f := NewFactory()
	cfg := f.CreateDefaultConfig().(*Config)
	cfg.API.Key = "0123456789abcdef0123456789abcdef"
	cfg.API.FailOnInvalidKey = false
	cfg.Hostname = "collector-test"
	conf := confmap.NewFromStringMap(map[string]any{
		"products": map[string]any{
			"default_env":          "staging",
			"live_debugging":       map[string]any{"enabled": true},
			"continuous_profiling": map[string]any{"enabled": true},
		},
	})
	require.NoError(t, conf.Unmarshal(cfg))
	require.False(t, cfg.RemoteConfig.Enabled)
	require.True(t, cfg.sdkEnabled())
	require.Equal(t, "30s", cfg.Products.RequestTimeout.String(), "unset fields keep product defaults")
	require.EqualValues(t, productBodyLimit, cfg.sdkConfig().ServerConfig.MaxRequestBodySize)
	require.NoError(t, cfg.Validate())

	ext, err := f.Create(t.Context(), extensiontest.NewNopSettings(component.MustNewType("datadog")), cfg)
	require.NoError(t, err)
	e := ext.(*datadogExtension)
	require.NotNil(t, e.sdkListener)
	require.NoError(t, e.Shutdown(t.Context()))
}

func TestProductsValidation(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.API.Key = "collector-secret"
	require.NoError(t, confmap.NewFromStringMap(map[string]any{
		"products": map[string]any{"data_streams_monitoring": map[string]any{"enabled": true}},
	}).Unmarshal(cfg))
	require.NoError(t, cfg.Validate())
	cfg.API.Site = "https://datadoghq.com"
	require.ErrorContains(t, cfg.Validate(), "api.site must be a DNS suffix")
}

func TestExplicitSDKHTTPKeepsBodyLimit(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	require.NoError(t, confmap.NewFromStringMap(map[string]any{
		"sdk_http": map[string]any{"max_request_body_size": 4096},
		"products": map[string]any{"ci_visibility": map[string]any{"enabled": true}},
	}).Unmarshal(cfg))
	require.EqualValues(t, 4096, cfg.sdkConfig().ServerConfig.MaxRequestBodySize)
}

func TestProductsDisabledByDefault(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	require.Nil(t, cfg.Products)
	require.False(t, cfg.sdkEnabled())
	require.NoError(t, confmap.NewFromStringMap(map[string]any{"products": map[string]any{"default_env": "x"}}).Unmarshal(cfg))
	require.False(t, cfg.sdkEnabled(), "a products block without enabled products starts nothing")
}
