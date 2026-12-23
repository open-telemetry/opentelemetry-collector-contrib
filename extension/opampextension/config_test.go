// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opampextension

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
)

func TestUnmarshalDefaultConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	assert.NoError(t, confmap.New().Unmarshal(cfg))
	assert.Equal(t, factory.CreateDefaultConfig(), cfg)
}

func TestUnmarshalConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	assert.NoError(t, cm.Unmarshal(cfg))
	assert.Equal(t,
		&Config{
			Server: &OpAMPServer{
				WS: &commonFields{
					Endpoint: "wss://127.0.0.1:4320/v1/opamp",
				},
			},
			InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			Capabilities: Capabilities{
				ReportsEffectiveConfig:     true,
				ReportsHealth:              true,
				ReportsAvailableComponents: true,
				ReportsHeartbeat:           true,
			},
			PPIDPollInterval: 5 * time.Second,
		}, cfg)
}

func TestUnmarshalHttpConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config_http.yaml"))
	require.NoError(t, err)
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	assert.NoError(t, cm.Unmarshal(cfg))
	assert.Equal(t,
		&Config{
			Server: &OpAMPServer{
				HTTP: &httpFields{
					commonFields: commonFields{
						Endpoint: "https://127.0.0.1:4320/v1/opamp",
					},
					PollingInterval: 1 * time.Minute,
				},
			},
			InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			Capabilities: Capabilities{
				ReportsEffectiveConfig:     true,
				ReportsHealth:              true,
				ReportsAvailableComponents: true,
				ReportsHeartbeat:           true,
			},
			PPIDPollInterval: 5 * time.Second,
		}, cfg)
}

func TestConfig_Getters(t *testing.T) {
	type fields struct {
		Server *OpAMPServer
	}
	type expected struct {
		headers  assert.ValueAssertionFunc
		tls      assert.ValueAssertionFunc
		endpoint assert.ValueAssertionFunc
	}
	tests := []struct {
		name     string
		fields   fields
		expected expected
	}{
		{
			name: "nothing set",
			fields: fields{
				Server: &OpAMPServer{},
			},
			expected: expected{
				headers:  assert.Empty,
				tls:      assert.Empty,
				endpoint: assert.Empty,
			},
		},
		{
			name: "WS valid endpoint, headers, tls",
			fields: fields{
				Server: &OpAMPServer{
					WS: &commonFields{
						Endpoint: "wss://127.0.0.1:4320/v1/opamp",
						Headers: map[string]configopaque.String{
							"test": configopaque.String("test"),
						},
						TLS: configtls.ClientConfig{
							Insecure: true,
						},
					},
				},
			},
			expected: expected{
				headers:  assert.NotEmpty,
				tls:      assert.NotEmpty,
				endpoint: assert.NotEmpty,
			},
		},
		{
			name: "HTTP valid endpoint and valid instance id",
			fields: fields{
				Server: &OpAMPServer{
					HTTP: &httpFields{
						commonFields: commonFields{
							Endpoint: "https://127.0.0.1:4320/v1/opamp",
							Headers: map[string]configopaque.String{
								"test": configopaque.String("test"),
							},
							TLS: configtls.ClientConfig{
								Insecure: true,
							},
						},
					},
				},
			},
			expected: expected{
				headers:  assert.NotEmpty,
				tls:      assert.NotEmpty,
				endpoint: assert.NotEmpty,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.expected.headers(t, tt.fields.Server.GetHeaders())
			tt.expected.tls(t, tt.fields.Server.getTLS())
			tt.expected.endpoint(t, tt.fields.Server.GetEndpoint())
		})
	}
}

func TestOpAMPServer_GetTLSConfig(t *testing.T) {
	tests := []struct {
		name              string
		server            OpAMPServer
		expectedTLSConfig assert.ValueAssertionFunc
	}{
		{
			name: "wss endpoint",
			server: OpAMPServer{
				WS: &commonFields{
					Endpoint: "wss://example.com",
					TLS:      configtls.NewDefaultClientConfig(),
				},
			},
			expectedTLSConfig: assert.NotNil,
		},
		{
			name: "https endpoint",
			server: OpAMPServer{
				HTTP: &httpFields{
					commonFields: commonFields{
						Endpoint: "https://example.com",
						TLS:      configtls.NewDefaultClientConfig(),
					},
				},
			},
			expectedTLSConfig: assert.NotNil,
		},
		{
			name: "ws endpoint",
			server: OpAMPServer{
				WS: &commonFields{
					Endpoint: "ws://example.com",
				},
			},
			expectedTLSConfig: assert.Nil,
		},
		{
			name: "http endpoint",
			server: OpAMPServer{
				HTTP: &httpFields{
					commonFields: commonFields{
						Endpoint: "http://example.com",
					},
				},
			},
			expectedTLSConfig: assert.Nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			tlsConfig, err := tt.server.GetTLSConfig(ctx)
			assert.NoError(t, err)
			tt.expectedTLSConfig(t, tlsConfig)
		})
	}
}

func TestConfig_Validate(t *testing.T) {
	type fields struct {
		Server           *OpAMPServer
		InstanceUID      string
		Capabilities     Capabilities
		ReportsRawConfig bool
	}
	tests := []struct {
		name    string
		fields  fields
		wantErr assert.ErrorAssertionFunc
	}{
		{
			name: "WS must have endpoint",
			fields: fields{
				Server: &OpAMPServer{
					WS: &commonFields{},
				},
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "opamp server endpoint must be provided", err.Error())
			},
		},
		{
			name: "WS valid endpoint and invalid instance id",
			fields: fields{
				Server: &OpAMPServer{
					WS: &commonFields{
						Endpoint: "wss://127.0.0.1:4320/v1/opamp",
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZFAIL",
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "opamp instance_uid is invalid", err.Error())
			},
		},
		{
			name: "WS valid endpoint and valid instance id",
			fields: fields{
				Server: &OpAMPServer{
					WS: &commonFields{
						Endpoint: "wss://127.0.0.1:4320/v1/opamp",
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: assert.NoError,
		},
		{
			name: "HTTP must have endpoint",
			fields: fields{
				Server: &OpAMPServer{
					HTTP: &httpFields{},
				},
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "opamp server endpoint must be provided", err.Error())
			},
		},
		{
			name: "HTTP valid endpoint and invalid instance id",
			fields: fields{
				Server: &OpAMPServer{
					HTTP: &httpFields{
						commonFields: commonFields{
							Endpoint: "https://127.0.0.1:4320/v1/opamp",
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZFAIL",
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "opamp instance_uid is invalid", err.Error())
			},
		},
		{
			name: "HTTP valid endpoint and valid instance id",
			fields: fields{
				Server: &OpAMPServer{
					HTTP: &httpFields{
						commonFields: commonFields{
							Endpoint: "https://127.0.0.1:4320/v1/opamp",
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: assert.NoError,
		},
		{
			name: "HTTP invalid polling interval",
			fields: fields{
				Server: &OpAMPServer{
					HTTP: &httpFields{
						commonFields: commonFields{
							Endpoint: "https://127.0.0.1:4320/v1/opamp",
						},
						PollingInterval: -1,
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "polling interval must be 0 or greater", err.Error())
			},
		},
		{
			name: "neither config set",
			fields: fields{
				Server: &OpAMPServer{},
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "opamp server must have at least ws or http set", err.Error())
			},
		},
		{
			name: "both config set",
			fields: fields{
				Server: &OpAMPServer{
					WS:   &commonFields{},
					HTTP: &httpFields{},
				},
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "opamp server must have only ws or http set", err.Error())
			},
		},
		{
			name: "WS with unix socket is valid",
			fields: fields{
				Server: &OpAMPServer{
					WS: &commonFields{
						Endpoint: "ws://localhost/v1/opamp",
						Socket: &confignet.AddrConfig{
							Transport: confignet.TransportTypeUnix,
							Endpoint:  "/run/otelcol/opamp.sock",
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: assert.NoError,
		},
		{
			name: "HTTP with unix socket is valid",
			fields: fields{
				Server: &OpAMPServer{
					HTTP: &httpFields{
						commonFields: commonFields{
							Endpoint: "http://localhost/v1/opamp",
							Socket: &confignet.AddrConfig{
								Transport: confignet.TransportTypeUnix,
								Endpoint:  "/run/otelcol/opamp.sock",
							},
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: assert.NoError,
		},
		{
			name: "socket with npipe transport is valid",
			fields: fields{
				Server: &OpAMPServer{
					WS: &commonFields{
						Endpoint: "ws://localhost/v1/opamp",
						Socket: &confignet.AddrConfig{
							Transport: confignet.TransportTypeNpipe,
							Endpoint:  `\\.\pipe\opamp`,
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: assert.NoError,
		},
		{
			name: "socket with tcp transport is rejected",
			fields: fields{
				Server: &OpAMPServer{
					WS: &commonFields{
						Endpoint: "ws://localhost/v1/opamp",
						Socket: &confignet.AddrConfig{
							Transport: confignet.TransportTypeTCP,
							Endpoint:  "localhost:4320",
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, `socket::transport must be "unix" or "npipe"`, err.Error())
			},
		},
		{
			name: "socket without endpoint is rejected",
			fields: fields{
				Server: &OpAMPServer{
					WS: &commonFields{
						Endpoint: "ws://localhost/v1/opamp",
						Socket: &confignet.AddrConfig{
							Transport: confignet.TransportTypeUnix,
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "socket::endpoint must be provided", err.Error())
			},
		},
		{
			name: "accepts_restart_command capability without feature gate",
			fields: fields{
				Capabilities: Capabilities{
					AcceptsRestartCommand: true,
				},
				Server: &OpAMPServer{
					HTTP: &httpFields{
						commonFields: commonFields{
							Endpoint: "https://127.0.0.1:4320/v1/opamp",
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "extension.opampextension.RemoteRestarts feature gate must be enabled to use the accepts_restart_command capability", err.Error())
			},
		},
		{
			name: "reports_raw_config without reports_effective_config",
			fields: fields{
				ReportsRawConfig: true,
				Capabilities: Capabilities{
					ReportsEffectiveConfig: false,
				},
				Server: &OpAMPServer{
					HTTP: &httpFields{
						commonFields: commonFields{
							Endpoint: "https://127.0.0.1:4320/v1/opamp",
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.Equal(t, "reports_raw_config requires reports_effective_config to be enabled", err.Error())
			},
		},
		{
			name: "reports_raw_config with reports_effective_config",
			fields: fields{
				ReportsRawConfig: true,
				Capabilities: Capabilities{
					ReportsEffectiveConfig: true,
				},
				Server: &OpAMPServer{
					HTTP: &httpFields{
						commonFields: commonFields{
							Endpoint: "https://127.0.0.1:4320/v1/opamp",
						},
					},
				},
				InstanceUID: "01BX5ZZKBKACTAV9WEVGEMMVRZ",
			},
			wantErr: assert.NoError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{
				Server:           tt.fields.Server,
				InstanceUID:      tt.fields.InstanceUID,
				Capabilities:     tt.fields.Capabilities,
				ReportsRawConfig: tt.fields.ReportsRawConfig,
			}
			tt.wantErr(t, cfg.Validate())
		})
	}
}

func TestCapabilities_toAgentCapabilities(t *testing.T) {
	type fields struct {
		ReportsEffectiveConfig     bool
		ReportsHealth              bool
		ReportsAvailableComponents bool
		ReportsHeartbeat           bool
	}
	tests := []struct {
		name   string
		fields fields
		want   protobufs.AgentCapabilities
	}{
		{
			name: "default capabilities",
			fields: fields{
				ReportsEffectiveConfig:     false,
				ReportsHealth:              false,
				ReportsAvailableComponents: false,
				ReportsHeartbeat:           false,
			},
			want: protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus,
		},
		{
			name: "all supported capabilities enabled",
			fields: fields{
				ReportsEffectiveConfig:     true,
				ReportsHealth:              true,
				ReportsAvailableComponents: true,
				ReportsHeartbeat:           true,
			},
			want: protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus | protobufs.AgentCapabilities_AgentCapabilities_ReportsEffectiveConfig | protobufs.AgentCapabilities_AgentCapabilities_ReportsHealth | protobufs.AgentCapabilities_AgentCapabilities_ReportsAvailableComponents | protobufs.AgentCapabilities_AgentCapabilities_ReportsHeartbeat,
		},
		{
			name: "only heartbeat enabled",
			fields: fields{
				ReportsEffectiveConfig:     false,
				ReportsHealth:              false,
				ReportsAvailableComponents: false,
				ReportsHeartbeat:           true,
			},
			want: protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus | protobufs.AgentCapabilities_AgentCapabilities_ReportsHeartbeat,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			caps := Capabilities{
				ReportsEffectiveConfig:     tt.fields.ReportsEffectiveConfig,
				ReportsHealth:              tt.fields.ReportsHealth,
				ReportsAvailableComponents: tt.fields.ReportsAvailableComponents,
				ReportsHeartbeat:           tt.fields.ReportsHeartbeat,
			}
			assert.Equalf(t, tt.want, caps.toAgentCapabilities(), "toAgentCapabilities()")
		})
	}
}

func TestUnmarshalMessageAttestationConfig(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config_message_attestation.yaml"))
	require.NoError(t, err)
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	require.NoError(t, cm.Unmarshal(cfg))
	assert.Equal(t,
		configoptional.Some(MessageAttestation{
			TOFU: configoptional.Some(TOFU{AnchorFile: "/var/lib/otelcol/opamp-payload-anchor.pem"}),
		}),
		cfg.Server.MessageAttestation)
	assert.NoError(t, confmap.Validate(cfg))
}

// TestMessageAttestationConfig loads server::message_attestation as the
// Collector does: unmarshal, then validate every nested struct.
func TestMessageAttestationConfig(t *testing.T) {
	tests := []struct {
		name string
		// attestation is appended under server: in the YAML.
		attestation      string
		expectedLoadErr  string
		expectedValidErr string
		// wantEnabled is whether the loaded config verifies server messages.
		wantEnabled bool
	}{
		{name: "not set"},
		{
			name: "trust anchor file",
			attestation: `
  message_attestation:
    trust_anchor_file: /etc/otelcol/opamp-payload-ca.pem`,
			wantEnabled: true,
		},
		{
			name: "tofu",
			attestation: `
  message_attestation:
    tofu:
      anchor_file: /var/lib/otelcol/opamp-payload-anchor.pem`,
			wantEnabled: true,
		},
		{
			// configoptional turns enabled: false into an unset block.
			name: "disabled",
			attestation: `
  message_attestation:
    enabled: false
    trust_anchor_file: /etc/otelcol/opamp-payload-ca.pem`,
		},
		{
			name: "empty block",
			attestation: `
  message_attestation:`,
			expectedLoadErr: "server::message_attestation is empty",
		},
		{
			name: "empty trust anchor file",
			attestation: `
  message_attestation:
    trust_anchor_file: ""`,
			expectedValidErr: "one of trust_anchor_file or tofu must be set",
		},
		{
			name: "empty map",
			attestation: `
  message_attestation: {}`,
			expectedValidErr: "one of trust_anchor_file or tofu must be set",
		},
		{
			name: "both trust anchor file and tofu",
			attestation: `
  message_attestation:
    trust_anchor_file: /etc/otelcol/opamp-payload-ca.pem
    tofu:
      anchor_file: /var/lib/otelcol/opamp-payload-anchor.pem`,
			expectedValidErr: "trust_anchor_file and tofu are mutually exclusive",
		},
		{
			name: "tofu without anchor file",
			attestation: `
  message_attestation:
    tofu: {}`,
			expectedValidErr: "tofu::anchor_file must be set",
		},
		{
			name: "tofu without value",
			attestation: `
  message_attestation:
    tofu:`,
			expectedValidErr: "one of trust_anchor_file or tofu must be set",
		},
	}
	for _, transport := range []string{"ws", "http"} {
		for _, tt := range tests {
			t.Run(transport+"/"+tt.name, func(t *testing.T) {
				yamlPath := filepath.Join(t.TempDir(), "config.yaml")
				yamlText := "server:\n  " + transport + ":\n    endpoint: " + transport + "s://127.0.0.1:4320/v1/opamp" + tt.attestation + "\n"
				require.NoError(t, os.WriteFile(yamlPath, []byte(yamlText), 0o600))
				cm, err := confmaptest.LoadConf(yamlPath)
				require.NoError(t, err)

				cfg := NewFactory().CreateDefaultConfig().(*Config)
				err = cm.Unmarshal(cfg)
				if tt.expectedLoadErr != "" {
					require.ErrorContains(t, err, tt.expectedLoadErr)
					return
				}
				require.NoError(t, err)

				err = confmap.Validate(cfg)
				if tt.expectedValidErr != "" {
					require.ErrorContains(t, err, tt.expectedValidErr)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tt.wantEnabled, cfg.Server.MessageAttestation.HasValue())
			})
		}
	}
}
