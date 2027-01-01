// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clientauth // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/googleclientauthextension/internal/clientauth"

import (
	"errors"
	"fmt"
	"strings"

	"go.opentelemetry.io/collector/component"
)

const (
	// accessToken indicates OAuth 2.0 access token (https://cloud.google.com/docs/authentication/token-types#access)
	accessToken = "access_token"

	// idToken indicates Google-signed ID-token (https://cloud.google.com/docs/authentication/token-types#id)
	idToken = "id_token"

	// googleManagedKafka indicates an OAuth 2.0 access token wrapped in the format expected by
	// Google Cloud Managed Service for Apache Kafka for SASL/OAUTHBEARER.
	googleManagedKafka = "google_managed_kafka"

	authorizationHeader      = "authorization"
	proxyAuthorizationHeader = "proxy-authorization"

	defaultUniverseDomain = "googleapis.com"
)

var tokenTypes = map[string]struct{}{
	accessToken:        {},
	idToken:            {},
	googleManagedKafka: {},
}

var tokenHeaders = map[string]struct{}{
	authorizationHeader:      {},
	proxyAuthorizationHeader: {},
}

// Config stores the configuration for GCP Client Credentials.
type Config struct {
	// Project is the project telemetry is sent to if the gcp.project.id
	// resource attribute is not set. If unspecified, this is determined using
	// application default credentials.
	Project string `mapstructure:"project"`

	// QuotaProject specifies a project for quota and billing purposes. The
	// caller must have serviceusage.services.use permission on the project.
	//
	// For more information please read:
	// https://cloud.google.com/apis/docs/system-parameters
	QuotaProject string `mapstructure:"quota_project"`

	// TokenType specifies which type of token will be generated.
	// default: access_token
	TokenType string `mapstructure:"token_type,omitempty"`

	// Audience specifies the audience claim used for generating ID token.
	Audience string `mapstructure:"audience,omitempty"`

	// Principal specifies the email of the principal the google_managed_kafka token is issued for.
	// If unspecified, it is the client_email of the service account key, or the email of the
	// default service account reported by the metadata server.
	Principal string `mapstructure:"principal,omitempty"`

	// TokenHeader controls which HTTP header carries the token.
	// "authorization" (default) or "proxy-authorization" (for IAP-protected endpoints).
	TokenHeader string `mapstructure:"token_header,omitempty"`

	// Scope specifies optional requested permissions.
	// See https://datatracker.ietf.org/doc/html/rfc6749#section-3.3
	Scopes []string `mapstructure:"scopes,omitempty"`

	// UniverseDomain specifies the default service domain for a given Cloud universe.
	// If unspecified, this is determined from the GOOGLE_CLOUD_UNIVERSE_DOMAIN
	// environment variable, defaulting to "googleapis.com".
	UniverseDomain string `mapstructure:"universe_domain,omitempty"`

	// TODO: Support impersonation, similar to what exists in the googlecloud collector exporter.
}

var _ component.Config = (*Config)(nil)

// Validate checks if the extension configuration is valid.
func (cfg *Config) Validate() error {
	if _, ok := tokenTypes[cfg.TokenType]; !ok {
		return errors.New("invalid token_type")
	}

	if cfg.TokenType == idToken && cfg.Audience == "" {
		return errors.New("audience must be specified when using the id_token token_type")
	}

	if cfg.TokenType != googleManagedKafka && cfg.Principal != "" {
		return errors.New("principal can only be specified when using the google_managed_kafka token_type")
	}

	if _, ok := tokenHeaders[cfg.TokenHeader]; !ok {
		return errors.New("invalid token_header, must be \"authorization\" or \"proxy-authorization\"")
	}

	if err := validateUniverseDomain(cfg.UniverseDomain); err != nil {
		return err
	}

	return nil
}

func validateUniverseDomain(domain string) error {
	if domain == "" {
		return nil
	}
	if !isValidDNSName(domain) {
		return fmt.Errorf("invalid universe_domain %q: must be a valid DNS domain name without scheme, path, port, or whitespace", domain)
	}
	return nil
}

func isValidDNSName(domain string) bool {
	if domain == "" || len(domain) > 253 {
		return false
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return false
		}
		for i := range len(label) {
			c := label[i]
			isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
			if !isAlphaNum && (c != '-' || i == 0 || i == len(label)-1) {
				return false
			}
		}
	}
	// Reject all-numeric TLDs (RFC 3696 Section 2), including IPv4 addresses.
	tld := labels[len(labels)-1]
	for i := range len(tld) {
		c := tld[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return false
}

func CreateDefaultConfig() component.Config {
	return &Config{
		Scopes: []string{
			"https://www.googleapis.com/auth/cloud-platform",
			"https://www.googleapis.com/auth/logging.write",
			"https://www.googleapis.com/auth/monitoring.write",
			"https://www.googleapis.com/auth/trace.append",
		},
		TokenType:   accessToken,
		TokenHeader: authorizationHeader,
	}
}
