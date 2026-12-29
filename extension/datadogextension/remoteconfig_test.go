// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !freebsd && !solaris

package datadogextension

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestRCIsOptionalAndUsesExtensionCredentials(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			f := NewFactory()
			cfg := f.CreateDefaultConfig().(*Config)
			cfg.API.Key = "0123456789abcdef0123456789abcdef"
			cfg.API.FailOnInvalidKey = false
			cfg.Hostname = "collector-test"
			cfg.RemoteConfig.Enabled = enabled
			cfg.RemoteConfig.AgentVersion = "7.84.0"
			cfg.RemoteConfig.CacheDirectory = t.TempDir()
			require.NoError(t, cfg.Validate())
			ext, err := f.Create(t.Context(), extensiontest.NewNopSettings(component.MustNewType("datadog")), cfg)
			require.NoError(t, err)
			e := ext.(*datadogExtension)
			require.Equal(t, enabled, e.sdkListener != nil)
			require.Equal(t, cfg.API.Key, cfg.rcConfig().API.Key)
			require.Equal(t, cfg.API.Site, cfg.rcConfig().API.Site)
			if enabled {
				require.Equal(t, cfg.RemoteConfig.AgentVersion, cfg.sdkConfig().Version)
				require.Equal(t, cfg.API, cfg.sdkConfig().API)
				require.Equal(t, cfg.ClientConfig, cfg.sdkConfig().Backend)
			}
			require.NoError(t, e.Shutdown(t.Context()))
		})
	}
}

func TestRCListenerSettings(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.RemoteConfig.Enabled = true
	conf := confmap.NewFromStringMap(map[string]any{
		"sdk_http": map[string]any{"endpoint": "127.0.0.1:9234", "max_request_body_size": 2048},
	})
	require.NoError(t, conf.Unmarshal(cfg))
	require.Equal(t, "127.0.0.1:9234", cfg.sdkConfig().ServerConfig.NetAddr.Endpoint)
	require.EqualValues(t, 2048, cfg.rcConfig().MaxRequestBodySize)
	cfg.SDKEndpoint = "127.0.0.1:8234"
	require.Equal(t, cfg.SDKEndpoint, cfg.sdkConfig().ServerConfig.NetAddr.Endpoint)
	conf = confmap.NewFromStringMap(map[string]any{
		"remote_config": map[string]any{"endpoint": "127.0.0.1:9999"},
	})
	require.ErrorContains(t, conf.Unmarshal(cfg), "endpoint")
}

func TestRCHTTPClientValidation(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.API.Key = "collector-secret"
	cfg.RemoteConfig.Enabled = true
	cfg.RemoteConfig.AgentVersion = "7.84.0"
	cfg.RemoteConfig.CacheDirectory = t.TempDir()
	require.NoError(t, confmap.NewFromStringMap(map[string]any{"headers": map[string]any{"X-Test": "value"}}).Unmarshal(&cfg.ClientConfig))
	require.NoError(t, cfg.Validate())
	cfg.ClientConfig.TLS.InsecureSkipVerify = true
	require.ErrorContains(t, cfg.Validate(), "remote_config requires verified backend TLS")
}

func TestExperimentalWarnings(t *testing.T) {
	for name, tc := range map[string]struct {
		config map[string]any
		want   []string
	}{
		"rc":       {config: map[string]any{"remote_config": map[string]any{"enabled": true}}, want: []string{rcExperimentalWarning}},
		"products": {config: map[string]any{"products": map[string]any{"live_debugging": map[string]any{"enabled": true}}}, want: []string{productsExperimentalWarning}},
		"both": {
			config: map[string]any{"remote_config": map[string]any{"enabled": true}, "products": map[string]any{"live_debugging": map[string]any{"enabled": true}}},
			want:   []string{rcExperimentalWarning, productsExperimentalWarning},
		},
		"neither": {config: map[string]any{}},
	} {
		t.Run(name, func(t *testing.T) {
			f := NewFactory()
			cfg := f.CreateDefaultConfig().(*Config)
			cfg.API.Key = "0123456789abcdef0123456789abcdef"
			cfg.API.FailOnInvalidKey = false
			cfg.Hostname = "collector-test"
			cfg.RemoteConfig.CacheDirectory = t.TempDir()
			require.NoError(t, confmap.NewFromStringMap(tc.config).Unmarshal(cfg))
			require.NoError(t, cfg.Validate())
			core, logs := observer.New(zapcore.WarnLevel)
			set := extensiontest.NewNopSettings(component.MustNewType("datadog"))
			set.Logger = zap.New(core)
			ext, err := f.Create(t.Context(), set, cfg)
			require.NoError(t, err)
			var got []string
			for _, entry := range logs.FilterMessageSnippet("experimental").All() {
				got = append(got, entry.Message)
			}
			require.Equal(t, tc.want, got)
			require.NoError(t, ext.Shutdown(t.Context()))
		})
	}
}

func TestRCWarnsAboutIgnoredClientSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		client map[string]any
		want   []any
	}{
		"defaults":   {client: map[string]any{}},
		"proxy only": {client: map[string]any{"proxy_url": "http://proxy.example:3128"}},
		"tls and headers": {
			client: map[string]any{"tls": map[string]any{"ca_file": "/etc/ca.pem", "min_version": "1.3"}, "headers": map[string]any{"X-Test": "value"}},
			want:   []any{"tls.ca_file", "tls.min_version", "headers"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := NewFactory()
			cfg := f.CreateDefaultConfig().(*Config)
			cfg.API.Key = "0123456789abcdef0123456789abcdef"
			cfg.API.FailOnInvalidKey = false
			cfg.Hostname = "collector-test"
			cfg.RemoteConfig.Enabled = true
			cfg.RemoteConfig.CacheDirectory = t.TempDir()
			require.NoError(t, confmap.NewFromStringMap(tc.client).Unmarshal(&cfg.ClientConfig))
			require.NoError(t, cfg.Validate())
			core, logs := observer.New(zapcore.WarnLevel)
			set := extensiontest.NewNopSettings(component.MustNewType("datadog"))
			set.Logger = zap.New(core)
			ext, err := f.Create(t.Context(), set, cfg)
			require.NoError(t, err)
			warnings := logs.FilterMessageSnippet("Remote Configuration does not apply").All()
			if tc.want == nil {
				require.Empty(t, warnings)
			} else {
				require.Len(t, warnings, 1)
				require.Equal(t, tc.want, warnings[0].ContextMap()["settings"])
			}
			require.NoError(t, ext.Shutdown(t.Context()))
		})
	}
}

type lifecycleRC struct {
	started, stopped bool
	startErr         error
}

func (r *lifecycleRC) Start(context.Context, component.Host) error {
	r.started = true
	return r.startErr
}
func (r *lifecycleRC) Shutdown(context.Context) error { r.stopped = true; return nil }

func TestExtensionOwnsRCLifecycle(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "start failure"}[fail], func(t *testing.T) {
			rc := &lifecycleRC{}
			if fail {
				rc.startErr = errors.New("RC listener unavailable")
			}
			e := &datadogExtension{sdkListener: rc, info: &info{}, logger: zap.NewNop()}
			err := e.Start(t.Context(), componenttest.NewNopHost())
			if fail {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.True(t, rc.started)
			require.NoError(t, e.Shutdown(t.Context()))
			require.Equal(t, !fail, rc.stopped)
		})
	}
}
