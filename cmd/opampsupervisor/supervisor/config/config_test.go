// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtelemetry"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.uber.org/zap/zapcore"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/extensions"
)

func simpleError(err string) func() string {
	return func() string {
		return err
	}
}

func TestValidate(t *testing.T) {
	tlsConfig := configtls.NewDefaultClientConfig()
	tlsConfig.InsecureSkipVerify = true

	// Cases that exercise a non-HealthCheck failure path still need a
	// HealthCheck with a valid transport so confmap.Validate doesn't trip on
	// the empty default before reaching the field under test.
	defaultHealthCheckServerConfig := confighttp.NewDefaultServerConfig()
	defaultHealthCheckServerConfig.NetAddr = confignet.AddrConfig{Transport: confignet.TransportTypeTCP}
	defaultHealthCheck := HealthCheck{
		ServerConfig: defaultHealthCheckServerConfig,
	}

	invalidPortServerConfig := confighttp.NewDefaultServerConfig()
	invalidPortServerConfig.NetAddr = confignet.AddrConfig{
		Transport: "tcp",
		Endpoint:  "localhost:-1",
	}

	testCases := []struct {
		name              string
		config            Supervisor
		expectedErrorFunc func() string
	}{
		{
			name: "Valid filled out config",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:                  "${file_path}",
					OrphanDetectionInterval:     5 * time.Second,
					ConfigApplyTimeout:          2 * time.Second,
					BootstrapTimeout:            5 * time.Second,
					StopGracePeriod:             10 * time.Second,
					CollectorCrashLogSnippetKiB: 0,
					UseHUPConfigReload:          false,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
		},
		{
			name: "Endpoint unspecified",
			config: Supervisor{
				Server: OpAMPServer{
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					ConfigApplyTimeout:      2 * time.Second,
					OrphanDetectionInterval: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("server::endpoint must be specified"),
		},
		{
			name: "Invalid URL",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "\000",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					ConfigApplyTimeout:      2 * time.Second,
					OrphanDetectionInterval: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("invalid URL for server::endpoint:"),
		},
		{
			name: "Invalid endpoint scheme",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "tcp://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					ConfigApplyTimeout:      2 * time.Second,
					OrphanDetectionInterval: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError(`invalid scheme "tcp" for server::endpoint, must be one of "http", "https", "ws", or "wss"`),
		},
		{
			name: "Invalid tls settings",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: configtls.ClientConfig{
						Insecure: true,
						Config: configtls.Config{
							MaxVersion: "1.2",
							MinVersion: "1.3",
						},
					},
				},
				Agent: Agent{
					Executable:              "${file_path}",
					ConfigApplyTimeout:      2 * time.Second,
					OrphanDetectionInterval: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("invalid server::tls settings:"),
		},
		{
			name: "Empty agent executable path",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::executable must be specified"),
		},
		{
			name: "agent executable does not exist",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "./path/does/not/exist",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("could not stat agent::executable path:"),
		},
		{
			name: "Invalid orphan detection interval",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					ConfigApplyTimeout:      2 * time.Second,
					OrphanDetectionInterval: -1,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::orphan_detection_interval must be positive"),
		},
		{
			name: "Invalid collector crash log snippet KiB",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:                  "${file_path}",
					OrphanDetectionInterval:     5 * time.Second,
					ConfigApplyTimeout:          2 * time.Second,
					BootstrapTimeout:            5 * time.Second,
					StopGracePeriod:             10 * time.Second,
					CollectorCrashLogSnippetKiB: -1,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::collector_crash_log_snippet_kib must be non-negative"),
		},
		{
			name: "collector crash log snippet KiB too large",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:                  "${file_path}",
					OrphanDetectionInterval:     5 * time.Second,
					ConfigApplyTimeout:          2 * time.Second,
					BootstrapTimeout:            5 * time.Second,
					StopGracePeriod:             10 * time.Second,
					CollectorCrashLogSnippetKiB: 1025,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::collector_crash_log_snippet_kib must be less than or equal to 1024"),
		},
		{
			name: "Zero value health check port number",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
		},
		{
			name: "Normal health check port number",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
		},
		{
			name: "config with invalid agent bootstrap timeout",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        -5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::bootstrap_timeout must be positive"),
		},
		{
			name: "Invalid opamp server port number",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					OpAMPServerPort:         65536,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::opamp_server_port must be a valid port number"),
		},
		{
			name: "Unix socket and TCP port both set",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerPort:         8090,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeUnix,
						Endpoint:  "/tmp/opamp.sock",
					},
					BootstrapTimeout: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			expectedErrorFunc: simpleError("agent::opamp_server_socket and agent::opamp_server_port are mutually exclusive"),
		},
		{
			name: "Unix socket configured",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeUnix,
						Endpoint:  "/tmp/opamp.sock",
					},
					BootstrapTimeout: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			// Valid on Linux and macOS; rejected on Windows.
			expectedErrorFunc: func() string {
				if runtime.GOOS == "windows" {
					return `agent::opamp_server_socket transport "unix" is not supported on windows`
				}
				return ""
			},
		},
		{
			name: "Unix socket relative path",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeUnix,
						Endpoint:  "relative/opamp.sock",
					},
					BootstrapTimeout: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			// On Windows the platform check fires first.
			expectedErrorFunc: func() string {
				if runtime.GOOS == "windows" {
					return `agent::opamp_server_socket transport "unix" is not supported on windows`
				}
				return "agent::opamp_server_socket::endpoint must be an absolute path"
			},
		},
		{
			name: "Unix socket path too long",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeUnix,
						Endpoint:  "/tmp/" + strings.Repeat("a", 150) + ".sock",
					},
					BootstrapTimeout: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			expectedErrorFunc: func() string {
				switch runtime.GOOS {
				case "windows":
					return `agent::opamp_server_socket transport "unix" is not supported on windows`
				case "darwin":
					return "agent::opamp_server_socket::endpoint path exceeds the platform limit of 103 bytes"
				default:
					return "agent::opamp_server_socket::endpoint path exceeds the platform limit of 107 bytes"
				}
			},
		},
		{
			name: "Unix socket mode configured",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeUnix,
						Endpoint:  "/tmp/opamp.sock",
					},
					OpAMPServerSocketMode: "0660",
					BootstrapTimeout:      5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			expectedErrorFunc: func() string {
				if runtime.GOOS == "windows" {
					return `agent::opamp_server_socket transport "unix" is not supported on windows`
				}
				return ""
			},
		},
		{
			name: "Unix socket mode invalid",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeUnix,
						Endpoint:  "/tmp/opamp.sock",
					},
					OpAMPServerSocketMode: "rw-rw----",
					BootstrapTimeout:      5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			expectedErrorFunc: func() string {
				if runtime.GOOS == "windows" {
					return `agent::opamp_server_socket transport "unix" is not supported on windows`
				}
				return `agent::opamp_server_socket_mode must be an octal permission mode between "0" and "0777"`
			},
		},
		{
			name: "Unix socket mode without socket",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocketMode:   "0660",
					BootstrapTimeout:        5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			expectedErrorFunc: simpleError(`agent::opamp_server_socket_mode requires agent::opamp_server_socket with transport "unix"`),
		},
		{
			name: "Named pipe configured",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeNpipe,
						Endpoint:  `\\.\pipe\opamp-supervisor`,
					},
					BootstrapTimeout: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			// Valid on Windows; rejected elsewhere.
			expectedErrorFunc: func() string {
				if runtime.GOOS != "windows" {
					return `agent::opamp_server_socket transport "npipe" is only supported on windows`
				}
				return ""
			},
		},
		{
			name: "Socket with unsupported transport",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeTCP,
						Endpoint:  "localhost:4320",
					},
					BootstrapTimeout: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			expectedErrorFunc: simpleError(`agent::opamp_server_socket::transport must be "unix" or "npipe"`),
		},
		{
			name: "Socket without endpoint",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeUnix,
					},
					BootstrapTimeout: 5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			expectedErrorFunc: simpleError("agent::opamp_server_socket::endpoint must be provided"),
		},
		{
			name: "Socket mode with named pipe",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					StopGracePeriod:         10 * time.Second,
					OpAMPServerSocket: &confignet.AddrConfig{
						Transport: confignet.TransportTypeNpipe,
						Endpoint:  `\\.\pipe\opamp-supervisor`,
					},
					OpAMPServerSocketMode: "0660",
					BootstrapTimeout:      5 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			// On non-Windows the npipe platform check fires first.
			expectedErrorFunc: func() string {
				if runtime.GOOS != "windows" {
					return `agent::opamp_server_socket transport "npipe" is only supported on windows`
				}
				return `agent::opamp_server_socket_mode requires agent::opamp_server_socket with transport "unix"`
			},
		},
		{
			name: "Zero value opamp server port number",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					OpAMPServerPort:         0,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
		},
		{
			name: "Invalid config apply timeout",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					OpAMPServerPort:         8080,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::config_apply_timeout must be valid duration"),
		},
		{
			name: "Negative stop grace period",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					OpAMPServerPort:         8080,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         -1 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::stop_grace_period must be positive"),
		},
		{
			name: "Zero stop grace period",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					OpAMPServerPort:         8080,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         0,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::stop_grace_period must be positive"),
		},
		{
			name: "HUP config reload not supported on Windows",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
					UseHUPConfigReload:      true,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
			expectedErrorFunc: func() string {
				if runtime.GOOS != "windows" {
					return ""
				}
				return "agent::use_hup_config_reload is not supported on Windows"
			},
		},
		{
			name: "Valid instance_id (UUID)",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					InstanceID:              "018feed6-905b-7aa6-ba37-b0eec565de03",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: defaultHealthCheck,
			},
		},
		{
			name: "Invalid instance_id",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					InstanceID:              "not-a-valid-uuid",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::instance_id must be a valid UUID string when set:"),
		},
		{
			name: "Invalid special config file",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
					ConfigFiles: []string{
						"$DOESNTEXIST",
					},
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
			},
			expectedErrorFunc: simpleError("agent::config_files contains invalid special file: \"$DOESNTEXIST\". Must be one of [$OWN_TELEMETRY_CONFIG $OPAMP_EXTENSION_CONFIG $REMOTE_CONFIG]"),
		},
		{
			name: "Invalid HealthCheck port",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					Headers: http.Header{
						"Header1": []string{"HeaderValue"},
					},
					TLS: tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
					UseHUPConfigReload:      false,
				},
				Capabilities: Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: Storage{
					Directory: "/etc/opamp-supervisor/storage",
				},
				HealthCheck: HealthCheck{
					ServerConfig: invalidPortServerConfig,
				},
			},
			expectedErrorFunc: simpleError("healthcheck::endpoint must contain a valid port number, got -1"),
		},
		{
			name: "Package with unsupported verifier type",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					TLS:      tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
					Package: AgentPackage{
						Verifier: Verifier{Type: "gpg"},
					},
				},
				Capabilities: Capabilities{AcceptsRemoteConfig: true},
				Storage:      Storage{Directory: "/etc/opamp-supervisor/storage"},
				HealthCheck:  defaultHealthCheck,
			},
			expectedErrorFunc: simpleError("unsupported verifier type"),
		},
		{
			name: "Package with cosign identity specifying both subject and subject_regex",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					TLS:      tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
					Package: AgentPackage{
						Verifier: Verifier{
							Type: VerifierTypeCosign,
							Cosign: CosignSignatureVerifier{
								Identities: []AgentSignatureIdentity{{
									Issuer:        "https://token.actions.githubusercontent.com",
									Subject:       "https://github.com/example/repo/.github/workflows/release.yaml@refs/tags/v1.0.0",
									SubjectRegExp: "^https://github.com/example/.*$",
								}},
							},
						},
					},
				},
				Capabilities: Capabilities{AcceptsRemoteConfig: true},
				Storage:      Storage{Directory: "/etc/opamp-supervisor/storage"},
				HealthCheck:  defaultHealthCheck,
			},
			expectedErrorFunc: simpleError("agent::package::verifier::cosign::identities::0: cannot specify both subject and subject_regex"),
		},
		{
			name: "Package with cosign verifier and no identities",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					TLS:      tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
					Package: AgentPackage{
						Verifier: Verifier{Type: VerifierTypeCosign},
					},
				},
				Capabilities: Capabilities{AcceptsRemoteConfig: true},
				Storage:      Storage{Directory: "/etc/opamp-supervisor/storage"},
				HealthCheck:  defaultHealthCheck,
			},
			expectedErrorFunc: simpleError("agent::package::verifier: cosign::identities must not be empty"),
		},
		{
			name: "Package with valid cosign verifier is not yet supported",
			config: Supervisor{
				Server: OpAMPServer{
					Endpoint: "wss://localhost:9090/opamp",
					TLS:      tlsConfig,
				},
				Agent: Agent{
					Executable:              "${file_path}",
					OrphanDetectionInterval: 5 * time.Second,
					ConfigApplyTimeout:      2 * time.Second,
					BootstrapTimeout:        5 * time.Second,
					StopGracePeriod:         10 * time.Second,
					Package: AgentPackage{
						Verifier: Verifier{
							Type: VerifierTypeCosign,
							Cosign: CosignSignatureVerifier{
								Identities: []AgentSignatureIdentity{{
									Issuer:  "https://token.actions.githubusercontent.com",
									Subject: "https://github.com/example/repo/.github/workflows/release.yaml@refs/tags/v1.0.0",
								}},
							},
						},
					},
				},
				Capabilities: Capabilities{AcceptsRemoteConfig: true},
				Storage:      Storage{Directory: "/etc/opamp-supervisor/storage"},
				HealthCheck:  defaultHealthCheck,
			},
			expectedErrorFunc: simpleError("agent::package::verifier is not yet supported"),
		},
	}

	// create some fake files for validating agent config
	tmpDir := t.TempDir()

	filePath := filepath.Join(tmpDir, "file")
	require.NoError(t, os.WriteFile(filePath, []byte{}, 0o600))

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Fill in path to agent executable
			tc.config.Agent.Executable = os.Expand(tc.config.Agent.Executable,
				func(s string) string {
					if s == "file_path" {
						return filePath
					}
					return ""
				})

			err := confmap.Validate(tc.config)

			if tc.expectedErrorFunc != nil && tc.expectedErrorFunc() != "" {
				require.ErrorContains(t, err, tc.expectedErrorFunc())
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestSupervisor_UnmarshalExtensions(t *testing.T) {
	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"nop":          map[string]any{},
			"nop/instance": map[string]any{},
		},
	})

	cfg := DefaultSupervisor()
	require.NoError(t, conf.Unmarshal(&cfg))

	defaultCfg := extensiontest.NewNopFactory().CreateDefaultConfig()
	require.Equal(t, defaultCfg, cfg.Extensions[component.NewID(extensiontest.NopType)])
	require.Equal(t, defaultCfg, cfg.Extensions[component.MustNewIDWithName(extensiontest.NopType.String(), "instance")])
	require.Len(t, cfg.Extensions, 2)
}

func TestSupervisor_UnmarshalExtensionsUnknownType(t *testing.T) {
	conf := confmap.NewFromStringMap(map[string]any{
		"extensions": map[string]any{
			"doesnotexist": map[string]any{},
		},
	})

	cfg := DefaultSupervisor()
	err := conf.Unmarshal(&cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown extension type")
}

func TestSupervisor_Validate(t *testing.T) {
	bearerID := component.MustNewID("bearertokenauth")
	namedBearerID := component.MustNewIDWithName("bearertokenauth", "primary")
	nopFactory := extensiontest.NewNopFactory()

	testCases := []struct {
		name        string
		auth        component.ID
		extensions  extensions.Config
		errContains string
	}{
		{
			name: "auth unset",
		},
		{
			name: "auth references existing extension",
			auth: bearerID,
			extensions: extensions.Config{
				bearerID: nopFactory.CreateDefaultConfig(),
			},
		},
		{
			name: "auth references named extension",
			auth: namedBearerID,
			extensions: extensions.Config{
				namedBearerID: nopFactory.CreateDefaultConfig(),
			},
		},
		{
			name:        "auth references missing extension",
			auth:        bearerID,
			errContains: `server.auth references "bearertokenauth" which is not configured under extensions`,
		},
		{
			name: "auth references missing extension when others configured",
			auth: namedBearerID,
			extensions: extensions.Config{
				bearerID: nopFactory.CreateDefaultConfig(),
			},
			errContains: `server.auth references "bearertokenauth/primary" which is not configured under extensions`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Supervisor{
				Server:     OpAMPServer{Auth: tc.auth},
				Extensions: tc.extensions,
			}
			err := cfg.Validate()
			if tc.errContains != "" {
				require.ErrorContains(t, err, tc.errContains)
				return
			}
			require.NoError(t, err)
		})
	}
}

// TestSupervisor_TopLevelValidate confirms that confmap.Validate produces
// path-prefixed errors when called at the supervisor-config root, which is
// what NewSupervisor relies on for actionable validation messages.
func TestSupervisor_TopLevelValidate(t *testing.T) {
	cfg := DefaultSupervisor()
	// HealthCheck endpoint with an invalid port produces a Validate() error
	// from the HealthCheck substruct via reflection.
	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{Endpoint: "localhost:99999"}
	cfg.HealthCheck = HealthCheck{
		ServerConfig: serverConfig,
	}

	err := confmap.Validate(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "healthcheck")
}

func TestSupervisor_LoadServerAuth(t *testing.T) {
	tmpDir := t.TempDir()
	executablePath := filepath.Join(tmpDir, "binary")
	require.NoError(t, os.WriteFile(executablePath, []byte{}, 0o600))

	cases := []struct {
		name     string
		yaml     string
		expected component.ID
	}{
		{
			name: "type only",
			yaml: `
server:
  endpoint: ws://localhost/v1/opamp
  auth: bearerauth
agent:
  executable: %s
`,
			expected: component.MustNewID("bearerauth"),
		},
		{
			name: "type and name",
			yaml: `
server:
  endpoint: ws://localhost/v1/opamp
  auth: bearerauth/primary
agent:
  executable: %s
`,
			expected: component.MustNewIDWithName("bearerauth", "primary"),
		},
		{
			name: "unset",
			yaml: `
server:
  endpoint: ws://localhost/v1/opamp
agent:
  executable: %s
`,
			expected: component.ID{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath := setupSupervisorConfigFile(t, tmpDir, fmt.Sprintf(tc.yaml, executablePath))
			cfg, err := Load(cfgPath)
			require.NoError(t, err)
			require.Equal(t, tc.expected, cfg.Server.Auth)
		})
	}
}

func TestOpAMPServer_OpaqueHeaders(t *testing.T) {
	testCases := []struct {
		name     string
		headers  http.Header
		expected map[string][]configopaque.String
	}{
		{
			name: "Single-value header",
			headers: http.Header{
				"key1": []string{"value1"},
				"key2": []string{"value2"},
			},
			expected: map[string][]configopaque.String{
				"key1": {configopaque.String("value1")},
				"key2": {configopaque.String("value2")},
			},
		},
		{
			name: "Multi-value header",
			headers: http.Header{
				"key1": []string{"value1"},
				"key2": []string{"value2a", "value2b"},
			},
			expected: map[string][]configopaque.String{
				"key1": {configopaque.String("value1")},
				"key2": {configopaque.String("value2a"), configopaque.String("value2b")},
			},
		},
		{
			name:     "Empty header",
			headers:  http.Header{},
			expected: map[string][]configopaque.String{},
		},
		{
			name:     "Nil header",
			headers:  nil,
			expected: map[string][]configopaque.String{},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			serverCfg := OpAMPServer{
				Headers: tc.headers,
			}
			actual := serverCfg.OpaqueHeaders()
			require.Equal(t, tc.expected, actual)
		})
	}
}

func TestAgent_validateFallbackConfigsWithColBinUsesAgentArguments(t *testing.T) {
	validateStub := writeFeatureGateValidateStub(t)
	profilesConfigPath := filepath.Join("..", "..", "testdata", "collector", "profiles_pipeline.yaml")
	agent := Agent{
		Executable:             validateStub,
		Arguments:              []string{"--feature-gates=+service.profilesSupport"},
		StartupFallbackConfigs: []string{profilesConfigPath},
	}

	require.NoError(t, agent.validateFallbackConfigsWithColBin())
}

func writeFeatureGateValidateStub(t *testing.T) string {
	t.Helper()

	const (
		featureGateName  = "--feature-gates"
		featureGateValue = "+service.profilesSupport"
		featureGateArg   = featureGateName + "=" + featureGateValue
	)

	tempDir := t.TempDir()
	if runtime.GOOS == "windows" {
		path := filepath.Join(tempDir, "validate-stub.bat")
		script := []string{
			"@echo off",
			"if not \"%1\"==\"validate\" exit /b 11",
			"if not \"%2\"==\"--config\" exit /b 12",
			// cmd.exe uses "=" as a delimiter when assigning batch parameters.
			"if not \"%4\"==\"" + featureGateName + "\" exit /b 13",
			"if not \"%5\"==\"" + featureGateValue + "\" exit /b 14",
			"findstr /C:\"profiles:\" \"%3\" >nul",
			"if errorlevel 1 exit /b 15",
			"findstr /C:\"processors:\" \"%3\" >nul",
			"if not errorlevel 1 exit /b 16",
			"exit /b 0",
		}
		require.NoError(t, os.WriteFile(path, []byte(strings.Join(script, "\r\n")+"\r\n"), 0o600))
		return path
	}

	path := filepath.Join(tempDir, "validate-stub.sh")
	script := []string{
		"#!/bin/sh",
		"[ \"$1\" = 'validate' ] || exit 1",
		"[ \"$2\" = '--config' ] || exit 1",
		"[ \"$4\" = '" + featureGateArg + "' ] || exit 1",
		"grep -q 'profiles:' \"$3\" || exit 1",
		"grep -q 'processors:' \"$3\" && exit 1",
		"exit 0",
	}
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(script, "\n")+"\n"), 0o600))
	require.NoError(t, os.Chmod(path, 0o700))

	return path
}

func TestCapabilities_SupportedCapabilities(t *testing.T) {
	testCases := []struct {
		name                      string
		capabilities              Capabilities
		expectedAgentCapabilities protobufs.AgentCapabilities
	}{
		{
			name:         "Default capabilities",
			capabilities: DefaultSupervisor().Capabilities,
			expectedAgentCapabilities: protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsOwnMetrics |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsEffectiveConfig |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsHealth |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsHeartbeat,
		},
		{
			name:                      "Empty capabilities",
			capabilities:              Capabilities{},
			expectedAgentCapabilities: protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus,
		},
		{
			name: "AcceptsPackages enables both package capabilities",
			capabilities: Capabilities{
				AcceptsPackages: true,
			},
			expectedAgentCapabilities: protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus |
				protobufs.AgentCapabilities_AgentCapabilities_AcceptsPackages |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsPackageStatuses,
		},
		{
			name:         "AcceptsRemoteConfig enables ReportsRemoteConfig",
			capabilities: Capabilities{AcceptsRemoteConfig: true},
			expectedAgentCapabilities: protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus |
				protobufs.AgentCapabilities_AgentCapabilities_AcceptsRemoteConfig |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsRemoteConfig,
		},
		{
			name: "Many capabilities",
			capabilities: Capabilities{
				AcceptsRemoteConfig:            true,
				AcceptsRestartCommand:          true,
				AcceptsOpAMPConnectionSettings: true,
				ReportsEffectiveConfig:         true,
				ReportsOwnMetrics:              true,
				ReportsOwnLogs:                 true,
				ReportsOwnTraces:               true,
				ReportsHealth:                  true,
				ReportsAvailableComponents:     true,
				ReportsHeartbeat:               true,
				AcceptsPackages:                true,
			},
			expectedAgentCapabilities: protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsEffectiveConfig |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsHealth |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsOwnMetrics |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsOwnLogs |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsOwnTraces |
				protobufs.AgentCapabilities_AgentCapabilities_AcceptsRemoteConfig |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsRemoteConfig |
				protobufs.AgentCapabilities_AgentCapabilities_AcceptsRestartCommand |
				protobufs.AgentCapabilities_AgentCapabilities_AcceptsOpAMPConnectionSettings |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsAvailableComponents |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsHeartbeat |
				protobufs.AgentCapabilities_AgentCapabilities_AcceptsPackages |
				protobufs.AgentCapabilities_AgentCapabilities_ReportsPackageStatuses,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expectedAgentCapabilities, tc.capabilities.SupportedCapabilities())
		})
	}
}

func TestLoad(t *testing.T) {
	tmpDir := t.TempDir()

	t.Cleanup(func() {
		require.NoError(t, os.Chmod(tmpDir, 0o700))
		require.NoError(t, os.RemoveAll(tmpDir))
	})

	executablePath := filepath.Join(tmpDir, "binary")
	err := os.WriteFile(executablePath, []byte{}, 0o600)
	require.NoError(t, err)

	testCases := []struct {
		desc     string
		testFunc func(t *testing.T)
	}{
		{
			desc: "Minimal Config Supervisor",
			testFunc: func(t *testing.T) {
				config := `
server:
  endpoint: ws://localhost/v1/opamp

agent:
  executable: %s
`
				config = fmt.Sprintf(config, executablePath)

				expected := Supervisor{
					Server: OpAMPServer{
						Endpoint: "ws://localhost/v1/opamp",
					},
					Capabilities: DefaultSupervisor().Capabilities,
					Storage:      DefaultSupervisor().Storage,
					Agent: Agent{
						Executable:                  executablePath,
						OrphanDetectionInterval:     DefaultSupervisor().Agent.OrphanDetectionInterval,
						ConfigApplyTimeout:          DefaultSupervisor().Agent.ConfigApplyTimeout,
						BootstrapTimeout:            DefaultSupervisor().Agent.BootstrapTimeout,
						StopGracePeriod:             DefaultSupervisor().Agent.StopGracePeriod,
						CollectorCrashLogSnippetKiB: DefaultSupervisor().Agent.CollectorCrashLogSnippetKiB,
						ValidateConfig:              DefaultSupervisor().Agent.ValidateConfig,
						Package:                     DefaultSupervisor().Agent.Package,
					},
					Telemetry:   DefaultSupervisor().Telemetry,
					HealthCheck: DefaultSupervisor().HealthCheck,
				}

				cfgPath := setupSupervisorConfigFile(t, tmpDir, config)
				runSupervisorConfigLoadTest(t, cfgPath, expected, nil)
			},
		},
		{
			desc: "Full Config Supervisor",
			testFunc: func(t *testing.T) {
				config := `
server:
  endpoint: ws://localhost/v1/opamp
  tls:
    insecure: true

capabilities:
  reports_effective_config: false
  reports_own_metrics: false
  reports_health: false
  accepts_remote_config: true
  accepts_restart_command: true
  accepts_opamp_connection_settings: true
  reports_heartbeat: true

storage:
  directory: %s

agent:
  executable: %s
  description:
    include_resource_attributes: true
    include_supervisor_instance_id: true
    identifying_attributes:
      "service.name": "io.opentelemetry.collector"
    non_identifying_attributes:
      "os.type": darwin
  orphan_detection_interval: 10s
  config_apply_timeout: 8s
  bootstrap_timeout: 8s
  stop_grace_period: 20s
  opamp_server_port: 8090
  passthrough_logs: true
  automatic_config_rollback: true
  collector_crash_log_snippet_kib: 100
  package:
    agent_binary: custom-otelcol

telemetry:
  logs:
    level: warn
    error_output_paths: ["stderr"]
    output_paths: ["stdout"]
    encoding: console
`
				config = fmt.Sprintf(config, filepath.Join(tmpDir, "storage"), executablePath)

				expected := Supervisor{
					Server: OpAMPServer{
						Endpoint: "ws://localhost/v1/opamp",
						TLS: configtls.ClientConfig{
							Insecure: true,
						},
					},
					Capabilities: Capabilities{
						ReportsEffectiveConfig:         false,
						ReportsOwnMetrics:              false,
						ReportsOwnLogs:                 false,
						ReportsOwnTraces:               false,
						ReportsHealth:                  false,
						AcceptsRemoteConfig:            true,
						AcceptsRestartCommand:          true,
						AcceptsOpAMPConnectionSettings: true,
						ReportsHeartbeat:               true,
					},
					Storage: Storage{
						Directory: filepath.Join(tmpDir, "storage"),
					},
					Agent: Agent{
						Executable: executablePath,
						Description: AgentDescription{
							IncludeResourceAttributes:   true,
							IncludeSupervisorInstanceID: true,
							IdentifyingAttributes: map[string]string{
								"service.name": "io.opentelemetry.collector",
							},
							NonIdentifyingAttributes: map[string]string{
								"os.type": "darwin",
							},
						},
						OrphanDetectionInterval:     10 * time.Second,
						ConfigApplyTimeout:          8 * time.Second,
						BootstrapTimeout:            8 * time.Second,
						StopGracePeriod:             20 * time.Second,
						OpAMPServerPort:             8090,
						PassthroughLogs:             true,
						CollectorCrashLogSnippetKiB: 100,
						AutomaticConfigRollback:     true,
						ValidateConfig:              DefaultSupervisor().Agent.ValidateConfig,
						Package: AgentPackage{
							AgentBinary: "custom-otelcol",
							Verifier:    DefaultSupervisor().Agent.Package.Verifier,
						},
					},
					Telemetry: Telemetry{
						Logs: Logs{
							Level:            zapcore.WarnLevel,
							OutputPaths:      []string{"stdout"},
							ErrorOutputPaths: []string{"stderr"},
							Encoding:         "console",
						},
					},
					HealthCheck: DefaultSupervisor().HealthCheck,
				}

				cfgPath := setupSupervisorConfigFile(t, tmpDir, config)
				runSupervisorConfigLoadTest(t, cfgPath, expected, nil)
			},
		},
		{
			desc: "Environment Variable Config Supervisor",
			testFunc: func(t *testing.T) {
				config := `
server:
  endpoint: ${TEST_ENDPOINT}

agent:
  executable: ${TEST_EXECUTABLE_PATH}
`
				expected := Supervisor{
					Server: OpAMPServer{
						Endpoint: "ws://localhost/v1/opamp",
					},
					Capabilities: DefaultSupervisor().Capabilities,
					Storage:      DefaultSupervisor().Storage,
					Agent: Agent{
						Executable:                  executablePath,
						OrphanDetectionInterval:     DefaultSupervisor().Agent.OrphanDetectionInterval,
						ConfigApplyTimeout:          DefaultSupervisor().Agent.ConfigApplyTimeout,
						BootstrapTimeout:            DefaultSupervisor().Agent.BootstrapTimeout,
						StopGracePeriod:             DefaultSupervisor().Agent.StopGracePeriod,
						CollectorCrashLogSnippetKiB: DefaultSupervisor().Agent.CollectorCrashLogSnippetKiB,
						ValidateConfig:              DefaultSupervisor().Agent.ValidateConfig,
						Package:                     DefaultSupervisor().Agent.Package,
					},
					Telemetry:   DefaultSupervisor().Telemetry,
					HealthCheck: DefaultSupervisor().HealthCheck,
				}

				t.Setenv("TEST_ENDPOINT", "ws://localhost/v1/opamp")
				t.Setenv("TEST_EXECUTABLE_PATH", executablePath)

				cfgPath := setupSupervisorConfigFile(t, tmpDir, config)
				runSupervisorConfigLoadTest(t, cfgPath, expected, nil)
			},
		},
		{
			desc: "Empty Config Filepath",
			testFunc: func(t *testing.T) {
				runSupervisorConfigLoadTest(t, "", Supervisor{}, errors.New("path to config file cannot be empty"))
			},
		},
		{
			desc: "Removed reports_remote_config Key",
			testFunc: func(t *testing.T) {
				config := `
server:
  endpoint: ws://localhost/v1/opamp

capabilities:
  reports_remote_config: true

agent:
  executable: %s
`
				config = fmt.Sprintf(config, executablePath)

				cfgPath := setupSupervisorConfigFile(t, tmpDir, config)
				runSupervisorConfigLoadTest(t, cfgPath, Supervisor{}, errors.New("has invalid keys: reports_remote_config"))
			},
		},
		{
			desc: "Nonexistent Config File",
			testFunc: func(t *testing.T) {
				config := `
server:
  endpoint: ws://localhost/v1/opamp

agent:
  executable: %s
`
				config = fmt.Sprintf(config, executablePath)

				cfgPath := setupSupervisorConfigFile(t, tmpDir, config)
				require.NoError(t, os.Remove(cfgPath))
				runSupervisorConfigLoadTest(t, cfgPath, Supervisor{}, errors.New("cannot retrieve the configuration: unable to read the file"))
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, tc.testFunc)
	}
}

func setupSupervisorConfigFile(t *testing.T, tmpDir, configString string) string {
	t.Helper()

	cfgPath := filepath.Join(tmpDir, "config.yaml")
	err := os.WriteFile(cfgPath, []byte(configString), 0o600)
	require.NoError(t, err)
	return cfgPath
}

func runSupervisorConfigLoadTest(t *testing.T, cfgPath string, expected Supervisor, expectedErr error) {
	t.Helper()

	cfg, err := Load(cfgPath)
	if expectedErr != nil {
		require.ErrorContains(t, err, expectedErr.Error())
		return
	}
	require.NoError(t, err)
	require.Equal(t, expected, cfg)
}

func TestLoad_TelemetryTraces(t *testing.T) {
	tmpDir := t.TempDir()
	executablePath := filepath.Join(tmpDir, "binary")
	require.NoError(t, os.WriteFile(executablePath, []byte{}, 0o600))

	cfgPath := setupSupervisorConfigFile(t, tmpDir, fmt.Sprintf(`
server:
  endpoint: ws://localhost/v1/opamp

agent:
  executable: %s

telemetry:
  traces:
    level: basic
    propagators:
      - tracecontext
    processors:
      - simple:
          exporter:
            otlp:
              protocol: http/protobuf
              endpoint: http://localhost:4318
`, executablePath))

	cfg, err := Load(cfgPath)
	require.NoError(t, err)

	traces := cfg.Telemetry.Traces
	require.Equal(t, configtelemetry.LevelBasic, traces.Level)
	require.Equal(t, []string{"tracecontext"}, traces.Propagators)
	require.Len(t, traces.Processors, 1)
	require.NotNil(t, traces.Processors[0].Simple)
	require.NotNil(t, traces.Processors[0].Simple.Exporter.OTLP)
	require.Equal(t, "http://localhost:4318", *traces.Processors[0].Simple.Exporter.OTLP.Endpoint)
}
