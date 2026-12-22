// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !freebsd && !solaris

package datadogextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/datadogextension"

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/confmap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/datadogextension/internal/httpserver"
	datadogconfig "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/config"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/productproxy"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/remoteconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/sdk"
)

var _ component.Config = (*Config)(nil)

// Config contains the information necessary for enabling the Datadog Extension.
type Config struct {
	// RemoteConfig configures SDK Remote Configuration.
	RemoteConfig *remoteconfig.Config `mapstructure:"remote_config"`
	// Products forwards Datadog SDK product payloads (profiles, debugger
	// snapshots, EVP, ...) received on the SDK listener.
	Products *productproxy.Config `mapstructure:"products"`
	// SDKEndpoint overrides the SDK HTTP listener address.
	SDKEndpoint string `mapstructure:"sdk_endpoint"`
	// SDKHTTP configures the SDK-facing HTTP listener.
	SDKHTTP      *confighttp.ServerConfig `mapstructure:"sdk_http"`
	ClientConfig confighttp.ClientConfig  `mapstructure:",squash"`
	// Define the site and API key (and whether to fail on invalid API key) in API.
	API datadogconfig.APIConfig `mapstructure:"api"`
	// If Hostname is empty extension will use available system APIs and cloud provider endpoints.
	Hostname string `mapstructure:"hostname"`
	// HostnameDetection defines the hostname detection configuration.
	HostnameDetection datadogconfig.HostnameDetectionConfig `mapstructure:"hostname_detection"`
	// HTTPConfig is v2 config for the http metadata service.
	HTTPConfig *httpserver.Config `mapstructure:"http"`
	// DeploymentType indicates the type of deployment (gateway, daemonset, or unknown).
	// Defaults to "unknown" if not set.
	DeploymentType string `mapstructure:"deployment_type"`
	// InstallationMethod indicates how the collector was installed.
	// Valid values: "", "kubernetes", "bare-metal", "docker", "ecs-fargate", "eks-fargate".
	// Defaults to "" (unset) if not configured.
	InstallationMethod string `mapstructure:"installation_method"`
	// GatewayService is the k8s Service fronting the gateway collector pods.
	// Set by gateway collectors. Format: "service" or "namespace/service".
	// Together with cluster_name, it forms the join key for fleet topology queries.
	GatewayService string `mapstructure:"gateway_service"`
	// GatewayDestination is the k8s Service that this collector forwards telemetry to.
	// Set by agent/daemonset collectors. Format: "service" or "namespace/service".
	// Must match gateway_service on the receiving gateway collector.
	GatewayDestination string `mapstructure:"gateway_destination"`
}

func (c *Config) Unmarshal(conf *confmap.Conf) error {
	if c.SDKHTTP == nil && conf.IsSet("sdk_http") {
		server := sdk.DefaultConfig().ServerConfig
		c.SDKHTTP = &server
	}
	if c.Products == nil && conf.IsSet("products") {
		c.Products = productproxy.DefaultConfig()
	}
	return conf.Unmarshal(c)
}

// Validate ensures that the configuration is valid.
func (c *Config) Validate() error {
	if c.API.Site == "" {
		return datadogconfig.ErrEmptyEndpoint
	}
	if c.API.Key == "" {
		return datadogconfig.ErrUnsetAPIKey
	}
	if c.HTTPConfig == nil {
		return errors.New("http config is required")
	}
	// Validate deployment_type if set
	if c.DeploymentType != "" && c.DeploymentType != "gateway" && c.DeploymentType != "daemonset" && c.DeploymentType != "unknown" {
		return errors.New("deployment_type must be one of: gateway, daemonset, or unknown")
	}
	// Set default if not provided
	if c.DeploymentType == "" {
		c.DeploymentType = "unknown"
	}
	// Validate installation_method if set
	validInstallationMethods := []string{"", "kubernetes", "bare-metal", "docker", "ecs-fargate", "eks-fargate"}
	if !slices.Contains(validInstallationMethods, c.InstallationMethod) {
		return fmt.Errorf("installation_method must be one of: %s", strings.Join(validInstallationMethods[1:], ", "))
	}
	if c.sdkEnabled() {
		if err := sdk.ValidateConfig(c.sdkConfig()); err != nil {
			return err
		}
		if err := productproxy.ValidateConfig(c.Products, c.API.Site); err != nil {
			return err
		}
		if c.RemoteConfig != nil && c.RemoteConfig.Enabled {
			if c.ClientConfig.TLS.InsecureSkipVerify {
				return errors.New("remote_config requires verified backend TLS; tls.insecure_skip_verify is unsupported by the published Agent RC engine")
			}
			return remoteconfig.ValidateConfig(c.rcConfig())
		}
	}
	return nil
}

func (c *Config) sdkConfig() *sdk.Config {
	config := sdk.DefaultConfig()
	config.API = c.API
	config.Backend = c.ClientConfig
	if c.RemoteConfig != nil {
		config.Version = c.RemoteConfig.AgentVersion
	}
	if c.SDKHTTP != nil {
		config.ServerConfig = *c.SDKHTTP
	} else if c.Products.Enabled() {
		// Profiles and debugger payloads exceed the RC-sized default.
		config.ServerConfig.MaxRequestBodySize = productBodyLimit
	}
	if c.SDKEndpoint != "" {
		config.ServerConfig.NetAddr.Endpoint = c.SDKEndpoint
	}
	return config
}

// productBodyLimit is the default SDK listener body limit with products enabled.
const productBodyLimit = 32 << 20

func (c *Config) sdkEnabled() bool {
	return (c.RemoteConfig != nil && c.RemoteConfig.Enabled) || c.Products.Enabled()
}

// rcIgnoredClientSettings lists configured HTTP client settings that the Agent
// RC engine does not apply to its backend connection. The engine builds its own
// client and inherits only the proxy settings.
func (c *Config) rcIgnoredClientSettings() []string {
	client := c.ClientConfig
	settings := []struct {
		name string
		set  bool
	}{
		{"tls.ca_file", client.TLS.CAFile != ""},
		{"tls.ca_pem", client.TLS.CAPem != ""},
		{"tls.cert_file", client.TLS.CertFile != ""},
		{"tls.cert_pem", client.TLS.CertPem != ""},
		{"tls.key_file", client.TLS.KeyFile != ""},
		{"tls.key_pem", client.TLS.KeyPem != ""},
		{"tls.min_version", client.TLS.MinVersion != ""},
		{"tls.max_version", client.TLS.MaxVersion != ""},
		{"tls.cipher_suites", len(client.TLS.CipherSuites) > 0},
		{"tls.server_name_override", client.TLS.ServerName != ""},
		{"headers", len(client.Headers) > 0},
		{"auth", client.Auth.HasValue()},
		{"timeout", client.Timeout != 0},
	}
	var ignored []string
	for _, setting := range settings {
		if setting.set {
			ignored = append(ignored, setting.name)
		}
	}
	return ignored
}

func (c *Config) rcConfig() *remoteconfig.Config {
	config := *c.RemoteConfig
	config.API = remoteconfig.APIConfig{Key: c.API.Key, Site: c.API.Site}
	config.MaxRequestBodySize = c.sdkConfig().ServerConfig.MaxRequestBodySize
	return &config
}
