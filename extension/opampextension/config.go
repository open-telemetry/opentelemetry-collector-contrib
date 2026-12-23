// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opampextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/opampextension"

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"time"

	"github.com/open-telemetry/opamp-go/client"
	"github.com/open-telemetry/opamp-go/protobufs"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/opampextension/internal/metadata"
)

// Default value for HTTP client's polling interval, set to 30 seconds in
// accordance with the OpAMP spec.
const httpPollingIntervalDefault = 30 * time.Second

// Config contains the configuration for the opamp extension. Trying to mirror
// the OpAMP supervisor config for some consistency.
type Config struct {
	Server *OpAMPServer `mapstructure:"server"`

	// InstanceUID is a UUID formatted as a 36 character string in canonical
	// representation. Auto-generated on start if missing.
	InstanceUID string `mapstructure:"instance_uid"`

	// Capabilities contains options to enable a particular OpAMP capability
	Capabilities Capabilities `mapstructure:"capabilities"`

	// ReportsRawConfig additionally reports the raw, unexpanded Collector
	// configuration (before environment variable and other provider references
	// are expanded) alongside the effective configuration. (default: false)
	//
	// The raw configuration is reported under the "raw" key of the OpAMP
	// effective config map; the fully expanded effective configuration is left
	// unchanged under the "" (empty) key. Requires the
	// reports_effective_config capability.
	//
	// WARNING: the raw configuration can expose secrets that are written
	// directly in the configuration files. Values sourced from provider
	// references (for example ${env:TOKEN}) retain their unexpanded form in
	// the raw configuration, so they are not exposed. Configuration fields
	// using types meant for opaque information (such as configopaque.String,
	// commonly used for password fields) are redacted; consult your
	// components' documentation or source to verify which fields are
	// automatically redacted. Only enable this if you trust the OpAMP server
	// with the full contents of your configuration files. It is disabled by
	// default for this reason.
	ReportsRawConfig bool `mapstructure:"reports_raw_config"`

	// Agent descriptions contains options to modify the AgentDescription message
	AgentDescription AgentDescription `mapstructure:"agent_description"`

	// PPID is the process ID of the parent for the collector. If the PPID is specified,
	// the extension will continuously poll for the status of the parent process, and emit a fatal error
	// when the parent process is no longer running.
	// If unspecified, the orphan detection logic does not run.
	PPID int32 `mapstructure:"ppid"`

	// PPIDPollInterval is the time between polling for whether PPID is running.
	PPIDPollInterval time.Duration `mapstructure:"ppid_poll_interval"`
}

type AgentDescription struct {
	// NonIdentifyingAttributes are a map of key-value pairs that may be specified to provide
	// extra information about the agent to the OpAMP server.
	NonIdentifyingAttributes map[string]string `mapstructure:"non_identifying_attributes"`
	// IncludeResourceAttributes determines whether the agent should copy its resource attributes
	// to the non identifying attributes. (default: false)
	IncludeResourceAttributes bool `mapstructure:"include_resource_attributes"`
}

type Capabilities struct {
	// ReportsEffectiveConfig enables the OpAMP ReportsEffectiveConfig Capability. (default: true)
	ReportsEffectiveConfig bool `mapstructure:"reports_effective_config"`
	// ReportsHealth enables the OpAMP ReportsHealth Capability. (default: true)
	ReportsHealth bool `mapstructure:"reports_health"`
	// ReportsAvailableComponents enables the OpAMP ReportsAvailableComponents Capability (default: true)
	ReportsAvailableComponents bool `mapstructure:"reports_available_components"`
	// AcceptsRestartCommand enables the OpAMP AcceptsRestartCommand Capability (default: false)
	AcceptsRestartCommand bool `mapstructure:"accepts_restart_command"`
	// ReportsHeartbeat enables the OpAMP ReportsHeartbeat Capability, allowing the server to
	// adjust the agent's heartbeat interval via ConnectionSettingsOffers. (default: true)
	ReportsHeartbeat bool `mapstructure:"reports_heartbeat"`
}

func (caps Capabilities) toAgentCapabilities() protobufs.AgentCapabilities {
	// All Agents MUST report status.
	agentCapabilities := protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus

	if caps.ReportsEffectiveConfig {
		agentCapabilities |= protobufs.AgentCapabilities_AgentCapabilities_ReportsEffectiveConfig
	}
	if caps.ReportsHealth {
		agentCapabilities |= protobufs.AgentCapabilities_AgentCapabilities_ReportsHealth
	}
	if caps.ReportsAvailableComponents {
		agentCapabilities |= protobufs.AgentCapabilities_AgentCapabilities_ReportsAvailableComponents
	}
	if caps.AcceptsRestartCommand {
		agentCapabilities |= protobufs.AgentCapabilities_AgentCapabilities_AcceptsRestartCommand
	}
	if caps.ReportsHeartbeat {
		agentCapabilities |= protobufs.AgentCapabilities_AgentCapabilities_ReportsHeartbeat
	}

	return agentCapabilities
}

type commonFields struct {
	Endpoint string                         `mapstructure:"endpoint"`
	TLS      configtls.ClientConfig         `mapstructure:"tls,omitempty"`
	Headers  map[string]configopaque.String `mapstructure:"headers,omitempty"`
	Auth     component.ID                   `mapstructure:"auth,omitempty"`
	// Socket, when set, makes the client dial the OpAMP server over a local IPC
	// socket instead of TCP: a Unix domain socket (transport "unix") or a
	// Windows named pipe (transport "npipe"). The Endpoint above then only
	// supplies the URL scheme, request path, and Host header, and its host:port
	// is otherwise ignored.
	Socket *confignet.AddrConfig `mapstructure:"socket,omitempty"`
}

func (c *commonFields) Scheme() string {
	uri, err := url.ParseRequestURI(c.Endpoint)
	if err != nil {
		return ""
	}
	return uri.Scheme
}

func (c *commonFields) Validate() error {
	if c.Endpoint == "" {
		return errors.New("opamp server endpoint must be provided")
	}
	if c.Socket != nil {
		switch c.Socket.Transport {
		case confignet.TransportTypeUnix, confignet.TransportTypeNpipe:
		default:
			return fmt.Errorf("socket::transport must be %q or %q", confignet.TransportTypeUnix, confignet.TransportTypeNpipe)
		}
		if c.Socket.Endpoint == "" {
			return errors.New("socket::endpoint must be provided")
		}
	}
	return nil
}

type httpFields struct {
	commonFields `mapstructure:",squash"`

	PollingInterval time.Duration `mapstructure:"polling_interval"`
}

func (h *httpFields) Validate() error {
	if err := h.commonFields.Validate(); err != nil {
		return err
	}

	if h.PollingInterval < 0 {
		return errors.New("polling interval must be 0 or greater")
	}

	return nil
}

// OpAMPServer contains the OpAMP transport configuration.
type OpAMPServer struct {
	WS   *commonFields `mapstructure:"ws,omitempty"`
	HTTP *httpFields   `mapstructure:"http,omitempty"`
	// MessageAttestation, when set, makes the extension accept only messages
	// from the OpAMP server that are signed by a trusted key.
	MessageAttestation configoptional.Optional[MessageAttestation] `mapstructure:"message_attestation,omitempty"`
}

var _ confmap.Unmarshaler = (*OpAMPServer)(nil)

// Unmarshal rejects an empty message_attestation block. configoptional reads
// it as unset, which would leave server messages unverified without an error.
func (s *OpAMPServer) Unmarshal(conf *confmap.Conf) error {
	if conf.IsSet("message_attestation") && conf.Get("message_attestation") == nil {
		return errors.New("server::message_attestation is empty: set trust_anchor_file or tofu")
	}
	return conf.Unmarshal(s)
}

// MessageAttestation configures how the extension verifies that messages from
// the OpAMP server are signed. Exactly one of TrustAnchorFile and TOFU is set.
type MessageAttestation struct {
	// TrustAnchorFile is a PEM file with the CA certificates that signing
	// certificates must chain to.
	TrustAnchorFile string `mapstructure:"trust_anchor_file"`
	// TOFU trusts the root CA offered by the server on the first connection and
	// stores it for later connections.
	TOFU configoptional.Optional[TOFU] `mapstructure:"tofu"`
	// prevent unkeyed literal initialization
	_ struct{}
}

func (m MessageAttestation) Validate() error {
	hasTrustAnchorFile := m.TrustAnchorFile != ""
	hasTOFU := m.TOFU.HasValue()
	if hasTrustAnchorFile && hasTOFU {
		return errors.New("trust_anchor_file and tofu are mutually exclusive")
	}
	if !hasTrustAnchorFile && !hasTOFU {
		return errors.New("one of trust_anchor_file or tofu must be set")
	}
	return nil
}

// TOFU configures trust on first use of the root CA that verifies server
// messages.
type TOFU struct {
	// AnchorFile is where the enrolled root CA is stored. It must be on storage
	// that survives restarts, or every restart enrolls again.
	AnchorFile string `mapstructure:"anchor_file"`
	// prevent unkeyed literal initialization
	_ struct{}
}

func (t TOFU) Validate() error {
	if t.AnchorFile == "" {
		return errors.New("tofu::anchor_file must be set")
	}
	return nil
}

func (s OpAMPServer) GetClient(logger *zap.Logger) client.OpAMPClient {
	if s.WS != nil {
		return client.NewWebSocket(newLoggerFromZap(logger.With(zap.String("client", "ws"))))
	}

	httpClient := client.NewHTTP(newLoggerFromZap(logger.With(zap.String("client", "http"))))
	httpClient.SetPollingInterval(s.GetPollingInterval())
	return httpClient
}

func (s OpAMPServer) GetHeaders() map[string]configopaque.String {
	if s.WS != nil {
		return s.WS.Headers
	} else if s.HTTP != nil {
		return s.HTTP.Headers
	}
	return map[string]configopaque.String{}
}

// GetTLSConfig returns a TLS config if the endpoint is secure (wss or https)
func (s OpAMPServer) GetTLSConfig(ctx context.Context) (*tls.Config, error) {
	parsedURL, err := url.Parse(s.GetEndpoint())
	if err != nil {
		return nil, fmt.Errorf("parse server endpoint: %w", err)
	}

	if parsedURL.Scheme != "wss" && parsedURL.Scheme != "https" {
		return nil, nil
	}

	return s.getTLS().LoadTLSConfig(ctx)
}

func (s OpAMPServer) getTLS() configtls.ClientConfig {
	if s.WS != nil {
		return s.WS.TLS
	} else if s.HTTP != nil {
		return s.HTTP.TLS
	}
	return configtls.ClientConfig{}
}

func (s OpAMPServer) GetEndpoint() string {
	if s.WS != nil {
		return s.WS.Endpoint
	} else if s.HTTP != nil {
		return s.HTTP.Endpoint
	}
	return ""
}

// GetSocket returns the configured local IPC socket address, or nil if not
// configured.
func (s OpAMPServer) GetSocket() *confignet.AddrConfig {
	if s.WS != nil {
		return s.WS.Socket
	} else if s.HTTP != nil {
		return s.HTTP.Socket
	}
	return nil
}

func (s OpAMPServer) GetAuthExtensionID() component.ID {
	if s.WS != nil {
		return s.WS.Auth
	} else if s.HTTP != nil {
		return s.HTTP.Auth
	}

	var emptyComponentID component.ID
	return emptyComponentID
}

func (s OpAMPServer) GetPollingInterval() time.Duration {
	if s.HTTP != nil && s.HTTP.PollingInterval > 0 {
		return s.HTTP.PollingInterval
	}

	return httpPollingIntervalDefault
}

// Validate checks if the extension configuration is valid
func (cfg *Config) Validate() error {
	switch {
	case cfg.Capabilities.AcceptsRestartCommand && !metadata.ExtensionOpampextensionRemoteRestartsFeatureGate.IsEnabled():
		return errors.New("extension.opampextension.RemoteRestarts feature gate must be enabled to use the accepts_restart_command capability")
	case cfg.Capabilities.AcceptsRestartCommand && metadata.ExtensionOpampextensionRemoteRestartsFeatureGate.IsEnabled() && runtime.GOOS == "windows":
		return errors.New("remote restart functionality is not available on the windows operating system")
	case cfg.Server.WS == nil && cfg.Server.HTTP == nil:
		return errors.New("opamp server must have at least ws or http set")
	case cfg.Server.WS != nil && cfg.Server.HTTP != nil:
		return errors.New("opamp server must have only ws or http set")
	case cfg.Server.WS != nil:
		if err := cfg.Server.WS.Validate(); err != nil {
			return err
		}
	case cfg.Server.HTTP != nil:
		if err := cfg.Server.HTTP.Validate(); err != nil {
			return err
		}
	}

	if cfg.ReportsRawConfig && !cfg.Capabilities.ReportsEffectiveConfig {
		return errors.New("reports_raw_config requires reports_effective_config to be enabled")
	}

	if cfg.InstanceUID != "" {
		_, err := parseInstanceIDString(cfg.InstanceUID)
		if err != nil {
			return errors.New("opamp instance_uid is invalid")
		}
	}

	return nil
}
