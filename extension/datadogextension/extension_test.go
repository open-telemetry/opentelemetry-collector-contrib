// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !freebsd && !solaris

package datadogextension

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	defaultforwarderimpl "github.com/DataDog/datadog-agent/comp/forwarder/defaultforwarder/impl"
	pkgconfigmodel "github.com/DataDog/datadog-agent/pkg/config/model"
	"github.com/DataDog/datadog-agent/pkg/metrics"
	"github.com/DataDog/datadog-agent/pkg/metrics/event"
	"github.com/DataDog/datadog-agent/pkg/metrics/servicecheck"
	"github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes/source"
	"github.com/DataDog/datadog-agent/pkg/serializer/marshaler"
	"github.com/DataDog/datadog-agent/pkg/serializer/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensioncapabilities"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/service"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/datadogextension/internal/httpserver"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/agentcomponents"
	datadogconfig "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/config"
)

// mockHost implements component.Host and hostcapabilities.ModuleInfo for testing
type mockHost struct {
	component.Host
	modules service.ModuleInfos
}

func (m *mockHost) GetModuleInfos() service.ModuleInfos {
	return m.modules
}

func TestNewExtension(t *testing.T) {
	cfg := &Config{API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"}}
	set := extension.Settings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}

	t.Run("success", func(t *testing.T) {
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		require.NotNil(t, ext)
		assert.Equal(t, "test-host", ext.info.host.SourceIdentifier.Primary)
		assert.Equal(t, "test-uuid", ext.info.uuid)
		assert.NotNil(t, ext.GetSerializer(), "serializer should be initialized")
	})

	t.Run("host provider error", func(t *testing.T) {
		hostProvider := &mockSourceProvider{err: errors.New("host error")}
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		_, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.Error(t, err)
		assert.Equal(t, "host error", err.Error())
	})

	t.Run("config hostname skips source provider", func(t *testing.T) {
		cfgWithHostname := &Config{
			API:      datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			Hostname: "my-configured-host",
		}
		// Provider returns an error; if it were called the test would fail.
		hostProvider := &mockSourceProvider{err: errors.New("provider should not be called")}
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		ext, err := newExtension(t.Context(), cfgWithHostname, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		assert.False(t, hostProvider.called, "source provider must not be called when hostname is set in config")
		assert.Equal(t, "my-configured-host", ext.info.host.SourceIdentifier.Primary)
		assert.Equal(t, "config", ext.info.hostnameSource)
	})

	t.Run("config hostname skips source provider when config detector is first", func(t *testing.T) {
		cfgWithHostname := &Config{
			API:               datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			Hostname:          "my-configured-host",
			HostnameDetection: datadogconfig.HostnameDetectionConfig{Detectors: []string{"config", "system"}},
		}
		hostProvider := &mockSourceProvider{err: errors.New("provider should not be called")}
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		ext, err := newExtension(t.Context(), cfgWithHostname, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		assert.False(t, hostProvider.called, "source provider must not be called when config detector is first")
		assert.Equal(t, "config", ext.info.hostnameSource)
	})

	t.Run("config hostname uses source provider when config detector is not first", func(t *testing.T) {
		cfgWithHostname := &Config{
			API:               datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			Hostname:          "my-configured-host",
			HostnameDetection: datadogconfig.HostnameDetectionConfig{Detectors: []string{"ec2", "config"}},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "ec2-host", SourceIdentifier: source.SourceIdentifier{Primary: "ec2-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		ext, err := newExtension(t.Context(), cfgWithHostname, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		assert.True(t, hostProvider.called)
		assert.Equal(t, "ec2-host", ext.info.host.SourceIdentifier.Primary)
		assert.Equal(t, "inferred", ext.info.hostnameSource)
	})

	t.Run("hostname source is config when config detector is not first but wins", func(t *testing.T) {
		cfgWithHostname := &Config{
			API:               datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			Hostname:          "my-configured-host",
			HostnameDetection: datadogconfig.HostnameDetectionConfig{Detectors: []string{"ec2", "config"}},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "my-configured-host", SourceIdentifier: source.SourceIdentifier{Primary: "my-configured-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		ext, err := newExtension(t.Context(), cfgWithHostname, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		assert.True(t, hostProvider.called)
		assert.Equal(t, "my-configured-host", ext.info.host.SourceIdentifier.Primary)
		assert.Equal(t, "config", ext.info.hostnameSource)
	})
}

func TestExtensionLifecycle(t *testing.T) {
	t.Run("start/shutdown with serializer and http server", func(t *testing.T) {
		set := extension.Settings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)

		mockSerializer := &mockSerializer{}
		ext.serializer = mockSerializer

		host := &mockHost{
			Host: componenttest.NewNopHost(),
			modules: service.ModuleInfos{Receiver: map[component.Type]service.ModuleInfo{
				component.MustNewType("mockreceiver"): {BuilderRef: "gomod.example/receiver v1.0.0"},
			}},
		}
		err = ext.Start(t.Context(), host)
		require.NoError(t, err)
		assert.True(t, mockSerializer.startCalled, "serializer.Start should be called")
		assert.NotEmpty(t, ext.info.modules.Receiver, "module infos should be populated")

		// NotifyConfigSnapshot will create and start the http server
		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(confmap.New(), nil))
		require.NoError(t, err)
		require.NotNil(t, ext.httpServer, "httpServer should be created")

		// Shutdown
		err = ext.Shutdown(t.Context())
		require.NoError(t, err)
		assert.True(t, mockSerializer.stopCalled, "serializer.Stop should be called")
	})

	t.Run("start/shutdown without serializer", func(t *testing.T) {
		set := extension.Settings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		cfg := &Config{API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"}}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		ext.serializer = nil // Test with no serializer

		err = ext.Start(t.Context(), componenttest.NewNopHost())
		require.NoError(t, err)
		err = ext.Shutdown(t.Context())
		require.NoError(t, err)
	})

	t.Run("start without ModuleInfo host capability", func(t *testing.T) {
		set := extension.Settings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		cfg := &Config{API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"}}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)

		// NopHost does not implement hostcapabilities.ModuleInfo
		err = ext.Start(t.Context(), componenttest.NewNopHost())
		require.NoError(t, err)
		assert.Empty(t, ext.info.modules, "module infos should be empty")
	})
}

func TestNotifyConfig(t *testing.T) {
	t.Run("success with http server", func(t *testing.T) {
		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "1.2.3"},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		ext.serializer = &mockSerializer{}
		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

		conf := confmap.NewFromStringMap(map[string]any{
			"receivers": map[string]any{"otlp": nil},
			"service":   map[string]any{"pipelines": map[string]any{"traces": map[string]any{"receivers": []any{"otlp"}}}},
		})
		ext.info.modules = service.ModuleInfos{Receiver: map[component.Type]service.ModuleInfo{
			component.MustNewType("otlp"): {BuilderRef: "gomod.example/otlp v1.0.0"},
		}}

		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(conf, nil))
		require.NoError(t, err)
		assert.NotNil(t, ext.configs.collector)
		assert.NotNil(t, ext.otelCollectorMetadata)
		assert.Equal(t, "1.2.3", ext.otelCollectorMetadata.CollectorVersion)
		assert.NotEmpty(t, ext.otelCollectorMetadata.FullComponents)
		assert.NotEmpty(t, ext.otelCollectorMetadata.ActiveComponents)
		assert.NotNil(t, ext.httpServer, "http server should be created and started")

		// Ensure shutdown works cleanly
		assert.NoError(t, ext.Shutdown(t.Context()))
	})
}

func TestCollectorResourceAttributesArePopulated(t *testing.T) {
	// Prepare TelemetrySettings with Resource attributes
	tel := componenttest.NewNopTelemetrySettings()
	res := pcommon.NewResource()
	res.Attributes().PutStr("b_key", "2")
	res.Attributes().PutStr("a_key", "1")
	tel.Resource = res

	set := extension.Settings{
		TelemetrySettings: tel,
		BuildInfo:         component.BuildInfo{Version: "1.2.3"},
	}
	hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
	uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: confignet.TransportTypeTCP,
		Endpoint:  "localhost:0",
	}
	cfg := &Config{
		API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
		HTTPConfig: &httpserver.Config{
			ServerConfig: serverConfig,
			Path:         "/test-path",
		},
	}

	ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
	require.NoError(t, err)
	ext.serializer = &mockSerializer{}
	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

	// Minimal config to trigger NotifyConfigSnapshot
	err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(nil, nil))
	require.NoError(t, err)

	// Expect map with keys and values (os.type is always injected as a fallback)
	require.NotNil(t, ext.otelCollectorMetadata)
	expected := map[string]string{"a_key": "1", "b_key": "2", "os.type": runtime.GOOS}
	assert.Equal(t, expected, ext.otelCollectorMetadata.CollectorResourceAttributes)

	// Cleanup
	assert.NoError(t, ext.Shutdown(t.Context()))
}

func TestCollectorResourceAttributesWithMultipleKeys(t *testing.T) {
	// Prepare TelemetrySettings with multiple Resource attributes
	tel := componenttest.NewNopTelemetrySettings()
	res := pcommon.NewResource()
	res.Attributes().PutStr("deployment.environment.name", "prod")
	res.Attributes().PutStr("team.name", "backend")
	res.Attributes().PutStr("cloud.region", "us-east")
	tel.Resource = res

	set := extension.Settings{
		TelemetrySettings: tel,
		BuildInfo:         component.BuildInfo{Version: "1.2.3"},
	}
	hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
	uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Transport: confignet.TransportTypeTCP,
		Endpoint:  "localhost:0",
	}
	cfg := &Config{
		API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
		HTTPConfig: &httpserver.Config{
			ServerConfig: serverConfig,
			Path:         "/test-path",
		},
	}

	ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
	require.NoError(t, err)
	ext.serializer = &mockSerializer{}
	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

	// Minimal config to trigger NotifyConfigSnapshot
	err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(nil, nil))
	require.NoError(t, err)

	// Verify all resource attributes are collected (os.type is always injected as a fallback)
	require.NotNil(t, ext.otelCollectorMetadata)
	expected := map[string]string{
		"deployment.environment.name": "prod",
		"cloud.region":                "us-east",
		"team.name":                   "backend",
		"os.type":                     runtime.GOOS,
	}
	assert.Equal(t, expected, ext.otelCollectorMetadata.CollectorResourceAttributes)

	// Cleanup
	assert.NoError(t, ext.Shutdown(t.Context()))
}

func TestComponentStatusChanged(t *testing.T) {
	ext := &datadogExtension{}

	assert.NotPanics(t, func() {
		ext.Changed(nil, nil)
	})

	instanceID := &componentstatus.InstanceID{}
	event := &componentstatus.Event{}
	assert.NotPanics(t, func() {
		ext.Changed(instanceID, event)
	})
}

func TestNotifyConfigErrorPaths(t *testing.T) {
	t.Run("http server SendPayload error", func(t *testing.T) {
		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "1.2.3"},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)

		// Create a mock serializer that will cause SendPayload to fail
		mockSerializer := &mockFailingSerializer{}
		ext.serializer = mockSerializer

		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

		conf := confmap.NewFromStringMap(map[string]any{
			"receivers": map[string]any{"otlp": nil},
			"service":   map[string]any{"pipelines": map[string]any{"traces": map[string]any{"receivers": []any{"otlp"}}}},
		})

		// This should trigger the error path when SendPayload fails
		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(conf, nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "payload send failed")

		// Cleanup
		assert.NoError(t, ext.Shutdown(t.Context()))
	})

	t.Run("PopulateFullComponentsJSON error", func(t *testing.T) {
		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "1.2.3"},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		ext.serializer = &mockSerializer{}

		// Set moduleInfos to empty to trigger error path in PopulateFullComponentsJSON
		ext.info.modules = service.ModuleInfos{}

		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

		conf := confmap.NewFromStringMap(map[string]any{
			"receivers": map[string]any{"otlp": nil},
		})

		// This should trigger warning but not fail
		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(conf, nil))
		require.NoError(t, err) // Should not fail, just log warning

		// Cleanup
		assert.NoError(t, ext.Shutdown(t.Context()))
	})

	t.Run("PopulateActiveComponents error", func(t *testing.T) {
		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "1.2.3"},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		ext.serializer = &mockSerializer{}

		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

		// Create an invalid configuration that will cause PopulateActiveComponents to fail
		conf := confmap.NewFromStringMap(map[string]any{
			"service": map[string]any{
				"pipelines": map[string]any{
					"traces": map[string]any{
						"receivers": "invalid-not-a-list", // This should cause an error
					},
				},
			},
		})
		ext.info.modules = service.ModuleInfos{
			Receiver: map[component.Type]service.ModuleInfo{
				component.MustNewType("otlp"): {BuilderRef: "gomod.example/otlp v1.0.0"},
			},
		}

		// This should trigger warning but not fail
		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(conf, nil))
		require.NoError(t, err) // Should not fail, just log warning

		// Cleanup
		assert.NoError(t, ext.Shutdown(t.Context()))
	})
}

func TestSimpleInterfaceMethods(t *testing.T) {
	ext := &datadogExtension{}
	assert.NoError(t, ext.Ready())
	assert.NoError(t, ext.NotReady())
	assert.NotPanics(t, func() { ext.Changed(nil, nil) })
}

func TestExtension_DeploymentTypeInPayload(t *testing.T) {
	tests := []struct {
		name           string
		deploymentType string
		expected       string
	}{
		{
			name:           "gateway deployment type",
			deploymentType: "gateway",
			expected:       "gateway",
		},
		{
			name:           "daemonset deployment type",
			deploymentType: "daemonset",
			expected:       "daemonset",
		},
		{
			name:           "unknown deployment type",
			deploymentType: "unknown",
			expected:       "unknown",
		},
		{
			name:           "empty defaults to unknown",
			deploymentType: "",
			expected:       "unknown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set := extension.Settings{
				TelemetrySettings: componenttest.NewNopTelemetrySettings(),
				BuildInfo:         component.BuildInfo{Version: "1.2.3"},
			}
			hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
			uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
			serverConfig := confighttp.NewDefaultServerConfig()
			serverConfig.NetAddr = confignet.AddrConfig{
				Transport: confignet.TransportTypeTCP,
				Endpoint:  "localhost:0",
			}
			cfg := &Config{
				API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
				HTTPConfig: &httpserver.Config{
					ServerConfig: serverConfig,
					Path:         "/test-path",
				},
				DeploymentType: tt.deploymentType,
			}

			// Validate will set the default if empty
			err := cfg.Validate()
			require.NoError(t, err)

			ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
			require.NoError(t, err)
			ext.serializer = &mockSerializer{}
			require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

			// Minimal config to trigger NotifyConfigSnapshot
			err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(nil, nil))
			require.NoError(t, err)

			// Verify the deployment type is set correctly in the payload
			require.NotNil(t, ext.otelCollectorMetadata)
			assert.Equal(t, tt.expected, ext.otelCollectorMetadata.CollectorDeploymentType, "CollectorDeploymentType should be set correctly")

			// Cleanup
			assert.NoError(t, ext.Shutdown(t.Context()))
		})
	}
}

func TestRealUUIDProvider(t *testing.T) {
	p := &realUUIDProvider{}
	uuid := p.NewString()
	assert.NotEmpty(t, uuid)
	assert.Regexp(t, `^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`, uuid, "should be a valid UUID")
}

func TestPeriodicPayloadSending(t *testing.T) {
	t.Run("periodic sending starts and stops properly", func(t *testing.T) {
		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "1.2.3"},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)

		mockSerializer := &mockSerializer{}
		ext.serializer = mockSerializer

		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

		conf := confmap.NewFromStringMap(map[string]any{
			"receivers": map[string]any{"otlp": nil},
			"service":   map[string]any{"pipelines": map[string]any{"traces": map[string]any{"receivers": []any{"otlp"}}}},
		})
		ext.info.modules = service.ModuleInfos{Receiver: map[component.Type]service.ModuleInfo{
			component.MustNewType("otlp"): {BuilderRef: "gomod.example/otlp v1.0.0"},
		}}

		// NotifyConfigSnapshot should start the periodic payload sending
		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(conf, nil))
		require.NoError(t, err)

		// Verify periodic sending components are initialized
		assert.NotNil(t, ext.payloadSender.ticker, "payload ticker should be initialized")
		assert.NotNil(t, ext.payloadSender.ctx, "payload context should be initialized")
		assert.NotNil(t, ext.payloadSender.cancel, "payload cancel function should be initialized")
		assert.NotNil(t, ext.payloadSender.channel, "payload send channel should be initialized")

		// Shutdown should stop periodic sending
		err = ext.Shutdown(t.Context())
		require.NoError(t, err)

		// Verify context is cancelled
		select {
		case <-ext.payloadSender.ctx.Done():
			// Context should be cancelled
		default:
			t.Fatal("payload context should be cancelled after shutdown")
		}
	})

	t.Run("manual payload trigger works", func(t *testing.T) {
		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "1.2.3"},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)

		// Use a counting mock serializer to track payload sends
		mockSerializer := &countingMockSerializer{}
		ext.serializer = mockSerializer

		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

		conf := confmap.NewFromStringMap(map[string]any{
			"receivers": map[string]any{"otlp": nil},
			"service":   map[string]any{"pipelines": map[string]any{"traces": map[string]any{"receivers": []any{"otlp"}}}},
		})
		ext.info.modules = service.ModuleInfos{Receiver: map[component.Type]service.ModuleInfo{
			component.MustNewType("otlp"): {BuilderRef: "gomod.example/otlp v1.0.0"},
		}}

		// NotifyConfigSnapshot will send the initial payload
		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(conf, nil))
		require.NoError(t, err)

		initialCount := mockSerializer.GetSendCount()

		// Trigger manual payload send
		select {
		case ext.payloadSender.channel <- struct{}{}:
			// Successfully sent trigger
		default:
			t.Fatal("unable to send manual trigger")
		}

		// Give some time for the goroutine to process
		require.Eventually(t, func() bool {
			return mockSerializer.GetSendCount() > initialCount
		}, time.Second, 10*time.Millisecond, "manual payload should be sent")

		// Cleanup
		err = ext.Shutdown(t.Context())
		require.NoError(t, err)
	})

	t.Run("periodic sending handles errors gracefully", func(t *testing.T) {
		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "1.2.3"},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)

		// Mock serializer that fails after the first call
		mockSerializer := &failAfterFirstCallSerializer{}
		ext.serializer = mockSerializer

		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

		conf := confmap.NewFromStringMap(map[string]any{
			"receivers": map[string]any{"otlp": nil},
			"service":   map[string]any{"pipelines": map[string]any{"traces": map[string]any{"receivers": []any{"otlp"}}}},
		})
		ext.info.modules = service.ModuleInfos{Receiver: map[component.Type]service.ModuleInfo{
			component.MustNewType("otlp"): {BuilderRef: "gomod.example/otlp v1.0.0"},
		}}

		// NotifyConfigSnapshot will succeed with the first payload
		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(conf, nil))
		require.NoError(t, err)

		// Trigger manual payload send which should fail but not crash
		select {
		case ext.payloadSender.channel <- struct{}{}:
			// Successfully sent trigger
		default:
			t.Fatal("unable to send manual trigger")
		}

		// Give some time for the error to be logged, but the extension should remain stable
		time.Sleep(100 * time.Millisecond)

		// Verify the extension is still functional by shutting down cleanly
		err = ext.Shutdown(t.Context())
		require.NoError(t, err)
	})

	t.Run("shutdown handles nil fields gracefully", func(t *testing.T) {
		ext := &datadogExtension{}

		// Should not panic even with nil fields
		assert.NotPanics(t, func() {
			ext.stopPeriodicPayloadSending()
		})
	})
}

func TestNotifyConfigConcurrentAccess(t *testing.T) {
	t.Run("concurrent NotifyConfigSnapshot calls are synchronized", func(t *testing.T) {
		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "1.2.3"},
		}
		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-host", SourceIdentifier: source.SourceIdentifier{Primary: "test-host"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}
		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)

		mockSerializer := &mockSerializer{}
		ext.serializer = mockSerializer

		require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))

		ext.info.modules = service.ModuleInfos{Receiver: map[component.Type]service.ModuleInfo{
			component.MustNewType("otlp"): {BuilderRef: "gomod.example/otlp v1.0.0"},
		}}

		// Create multiple configurations to test concurrent access
		confs := []*confmap.Conf{
			confmap.NewFromStringMap(map[string]any{
				"receivers": map[string]any{"otlp": nil},
				"service":   map[string]any{"pipelines": map[string]any{"traces": map[string]any{"receivers": []any{"otlp"}}}},
			}),
			confmap.NewFromStringMap(map[string]any{
				"receivers": map[string]any{"jaeger": nil},
				"service":   map[string]any{"pipelines": map[string]any{"traces": map[string]any{"receivers": []any{"jaeger"}}}},
			}),
			confmap.NewFromStringMap(map[string]any{
				"receivers": map[string]any{"zipkin": nil},
				"service":   map[string]any{"pipelines": map[string]any{"traces": map[string]any{"receivers": []any{"zipkin"}}}},
			}),
		}

		// Run concurrent NotifyConfigSnapshot calls
		const numGoroutines = 10
		var wg sync.WaitGroup
		errors := make(chan error, numGoroutines)

		for i := range numGoroutines {
			wg.Add(1)
			go func(confIndex int) {
				defer wg.Done()
				conf := confs[confIndex%len(confs)]
				if err := ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(conf, nil)); err != nil {
					// First call might succeed, subsequent calls will fail due to HTTP server already running
					// But they should not race condition or panic
					errors <- err
				}
			}(i)
		}

		wg.Wait()
		close(errors)

		// Verify no race conditions occurred - the test should complete without panic
		// and the collector config should be set to one of the configurations
		ext.configs.mutex.RLock()
		assert.NotNil(t, ext.configs.collector, "collector config should be set")
		ext.configs.mutex.RUnlock()

		// Cleanup
		assert.NoError(t, ext.Shutdown(t.Context()))
	})
}

func TestBuildAgentConfigPropagatesTLSSetting(t *testing.T) {
	t.Run("insecure_skip_verify true propagates to skip_ssl_validation", func(t *testing.T) {
		clientConfig := confighttp.NewDefaultClientConfig()
		clientConfig.ForceAttemptHTTP2 = false
		clientConfig.TLS = configtls.ClientConfig{InsecureSkipVerify: true}
		cfg := &Config{
			API:          datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
			ClientConfig: clientConfig,
		}
		agentCfg := buildAgentConfig(cfg).(pkgconfigmodel.Config)
		assert.True(t, agentCfg.GetBool("skip_ssl_validation"))
	})

	t.Run("insecure_skip_verify false leaves skip_ssl_validation false", func(t *testing.T) {
		cfg := &Config{
			API: datadogconfig.APIConfig{Key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Site: "datadoghq.com"},
		}
		agentCfg := buildAgentConfig(cfg).(pkgconfigmodel.Config)
		assert.False(t, agentCfg.GetBool("skip_ssl_validation"))
	})
}

// Mock providers for testing
var _ source.Provider = (*mockSourceProvider)(nil)

type mockSourceProvider struct {
	source source.Source
	err    error
	called bool
}

func (m *mockSourceProvider) Source(_ context.Context) (source.Source, error) {
	m.called = true
	if m.err != nil {
		return source.Source{}, m.err
	}
	return m.source, nil
}

var _ uuidProvider = (*mockUUIDProvider)(nil)

type mockUUIDProvider struct {
	mockUUID string
}

func (p *mockUUIDProvider) NewString() string {
	return p.mockUUID
}

var _ agentcomponents.SerializerWithForwarder = (*mockSerializer)(nil)

type mockSerializer struct {
	mu          sync.RWMutex
	startCalled bool
	stopCalled  bool
	state       uint32
}

func (m *mockSerializer) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startCalled = true
	m.state = defaultforwarderimpl.Started
	return nil
}

func (m *mockSerializer) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopCalled = true
	m.state = defaultforwarderimpl.Stopped
}

func (*mockSerializer) SendSeriesWithMetadata(_ metrics.Series) error {
	// Mock implementation for tests - just return success
	return nil
}

// trackingMockSerializer is a mock serializer that tracks series sent
type trackingMockSerializer struct {
	mockSerializer
	mu         sync.RWMutex
	seriesSent []metrics.Series
}

func (m *trackingMockSerializer) SendSeriesWithMetadata(series metrics.Series) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seriesSent = append(m.seriesSent, series)
	return nil
}

func (m *trackingMockSerializer) GetSeriesSent() []metrics.Series {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]metrics.Series, len(m.seriesSent))
	copy(result, m.seriesSent)
	return result
}

func (m *trackingMockSerializer) ClearSeriesSent() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seriesSent = nil
}

func (m *mockSerializer) State() uint32 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.state
}

func (*mockSerializer) SendMetadata(marshaler.JSONMarshaler) error            { return nil }
func (*mockSerializer) SendEvents(event.Events) error                         { return nil }
func (*mockSerializer) SendServiceChecks(servicecheck.ServiceChecks) error    { return nil }
func (*mockSerializer) SendIterableSeries(metrics.SerieSource) error          { return nil }
func (*mockSerializer) AreSeriesEnabled() bool                                { return false }
func (*mockSerializer) SendSketch(metrics.SketchesSource) error               { return nil }
func (*mockSerializer) AreSketchesEnabled() bool                              { return false }
func (*mockSerializer) SendHostMetadata(marshaler.JSONMarshaler) error        { return nil }
func (*mockSerializer) SendProcessesMetadata(any) error                       { return nil }
func (*mockSerializer) SendAgentchecksMetadata(marshaler.JSONMarshaler) error { return nil }
func (*mockSerializer) SendOrchestratorMetadata([]types.ProcessMessageBody, string, string, int) error {
	return nil
}

func (*mockSerializer) SendOrchestratorManifests([]types.ProcessMessageBody, string, string) error {
	return nil
}

func (*mockSerializer) SendAgentShutdownEvent(context.Context, *event.Event) error {
	return nil
}

// Mock serializer that fails SendPayload for testing error paths
type mockFailingSerializer struct {
	mockSerializer
}

func (*mockFailingSerializer) SendMetadata(marshaler.JSONMarshaler) error {
	return errors.New("payload send failed")
}

// Mock serializer that counts the number of payload sends for testing periodic functionality
type countingMockSerializer struct {
	mockSerializer
	sendCount int
}

func (m *countingMockSerializer) SendMetadata(marshaler.JSONMarshaler) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sendCount++
	return nil
}

func (m *countingMockSerializer) GetSendCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sendCount
}

// Mock serializer that succeeds on the first call but fails on subsequent calls
type failAfterFirstCallSerializer struct {
	mockSerializer
	callCount int
}

func (m *failAfterFirstCallSerializer) SendMetadata(marshaler.JSONMarshaler) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.callCount++
	if m.callCount > 1 {
		return errors.New("payload send failed after first call")
	}
	return nil
}

func (m *failAfterFirstCallSerializer) GetCallCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.callCount
}

func TestExtensionLivenessMetric(t *testing.T) {
	t.Run("sends liveness metric with configured hostname", func(t *testing.T) {
		// Create tracking mock serializer
		mockSerializer := &trackingMockSerializer{}
		mockSerializer.state = defaultforwarderimpl.Started

		// Create extension with test config
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{
				Key:  "test-api-key-1234567890123456",
				Site: "datadoghq.com",
			},
			Hostname: "test-hostname-configured",
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}

		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo: component.BuildInfo{
				Version: "test-version",
				Command: "test-collector",
			},
		}

		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-hostname-configured", SourceIdentifier: source.SourceIdentifier{Primary: "test-hostname-configured"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}

		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		require.NotNil(t, ext)

		// Replace serializer with mock
		ext.serializer = mockSerializer

		// Manually send liveness metric
		err = ext.sendLivenessMetric(t.Context())
		require.NoError(t, err)

		// Verify metric was sent to serializer
		allSeries := mockSerializer.GetSeriesSent()
		require.GreaterOrEqual(t, len(allSeries), 1, "expected at least one series to be sent")

		// Find the liveness metric in the sent series
		var livenessMetric *metrics.Serie
		for _, seriesList := range allSeries {
			for _, serie := range seriesList {
				if serie.Name == "otel.datadog_extension.running" {
					livenessMetric = serie
					break
				}
			}
			if livenessMetric != nil {
				break
			}
		}

		require.NotNil(t, livenessMetric, "liveness metric not found in sent series")

		// Verify the metric properties
		assert.Equal(t, "otel.datadog_extension.running", livenessMetric.Name)
		assert.Equal(t, "test-hostname-configured", livenessMetric.Host)
		assert.Len(t, livenessMetric.Points, 1)
		assert.Equal(t, 1.0, livenessMetric.Points[0].Value)

		// Verify tags using CompositeTags.Find method
		assert.True(t, livenessMetric.Tags.Find(func(tag string) bool { return tag == "version:test-version" }), "expected version tag")
		assert.True(t, livenessMetric.Tags.Find(func(tag string) bool { return tag == "command:test-collector" }), "expected command tag")
		assert.True(t, livenessMetric.Tags.Find(func(tag string) bool { return tag == "hostname_source:config" }), "expected hostname_source tag")
	})

	t.Run("sends liveness metric with inferred hostname", func(t *testing.T) {
		// Create tracking mock serializer
		mockSerializer := &trackingMockSerializer{}
		mockSerializer.state = defaultforwarderimpl.Started

		// Create extension without configured hostname
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{
				Key:  "test-api-key-1234567890123456",
				Site: "datadoghq.com",
			},
			// No Hostname set - will be inferred
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}

		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo: component.BuildInfo{
				Version: "test-version",
				Command: "test-collector",
			},
		}

		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "inferred-hostname", SourceIdentifier: source.SourceIdentifier{Primary: "inferred-hostname"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}

		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		require.NotNil(t, ext)

		// Replace serializer with mock
		ext.serializer = mockSerializer

		// Manually send liveness metric
		err = ext.sendLivenessMetric(t.Context())
		require.NoError(t, err)

		// Verify metric was sent to serializer
		allSeries := mockSerializer.GetSeriesSent()
		require.GreaterOrEqual(t, len(allSeries), 1, "expected at least one series to be sent")

		// Find the liveness metric in the sent series
		var livenessMetric *metrics.Serie
		for _, seriesList := range allSeries {
			for _, serie := range seriesList {
				if serie.Name == "otel.datadog_extension.running" {
					livenessMetric = serie
					break
				}
			}
			if livenessMetric != nil {
				break
			}
		}

		require.NotNil(t, livenessMetric, "liveness metric not found in sent series")

		// Verify the metric properties
		assert.Equal(t, "otel.datadog_extension.running", livenessMetric.Name)
		assert.Equal(t, "inferred-hostname", livenessMetric.Host)

		// Verify hostname_source tag is "inferred" using CompositeTags.Find method
		assert.True(t, livenessMetric.Tags.Find(func(tag string) bool { return tag == "hostname_source:inferred" }), "expected hostname_source:inferred tag")
	})

	t.Run("liveness metric sent periodically", func(t *testing.T) {
		// Create tracking mock serializer
		mockSerializer := &trackingMockSerializer{}
		mockSerializer.state = defaultforwarderimpl.Started

		// Create extension
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: confignet.TransportTypeTCP,
			Endpoint:  "localhost:0",
		}
		cfg := &Config{
			API: datadogconfig.APIConfig{
				Key:  "test-api-key-1234567890123456",
				Site: "datadoghq.com",
			},
			Hostname: "test-hostname",
			HTTPConfig: &httpserver.Config{
				ServerConfig: serverConfig,
				Path:         "/test-path",
			},
		}

		set := extension.Settings{
			TelemetrySettings: componenttest.NewNopTelemetrySettings(),
			BuildInfo:         component.BuildInfo{Version: "test-version", Command: "test-collector"},
		}

		hostProvider := &mockSourceProvider{source: source.Source{Kind: source.HostnameKind, Identifier: "test-hostname", SourceIdentifier: source.SourceIdentifier{Primary: "test-hostname"}}} //nolint:staticcheck // SA1019: dual-write during Source.Identifier migration (datadog-agent#51116)
		uuidProvider := &mockUUIDProvider{mockUUID: "test-uuid"}

		ext, err := newExtension(t.Context(), cfg, set, hostProvider, uuidProvider)
		require.NoError(t, err)
		require.NotNil(t, ext)

		// Replace serializer with mock
		ext.serializer = mockSerializer

		// Start the extension
		err = ext.Start(t.Context(), componenttest.NewNopHost())
		require.NoError(t, err)

		// Trigger NotifyConfigSnapshot which starts periodic sending
		err = ext.NotifyConfigSnapshot(t.Context(), extensioncapabilities.NewConfigSnapshot(nil, nil))
		require.NoError(t, err)

		// Wait a bit for the initial liveness metric to be sent
		time.Sleep(200 * time.Millisecond)

		// Verify initial liveness metric was sent on startup
		allSeries := mockSerializer.GetSeriesSent()
		require.GreaterOrEqual(t, len(allSeries), 1, "expected at least one series to be sent on startup")

		// Find the liveness metric
		foundLiveness := false
		for _, seriesList := range allSeries {
			for _, serie := range seriesList {
				if serie.Name == "otel.datadog_extension.running" {
					foundLiveness = true
					assert.Equal(t, "test-hostname", serie.Host)
					break
				}
			}
			if foundLiveness {
				break
			}
		}
		assert.True(t, foundLiveness, "liveness metric should have been sent on startup")

		// Cleanup
		err = ext.Shutdown(t.Context())
		require.NoError(t, err)
	})
}
