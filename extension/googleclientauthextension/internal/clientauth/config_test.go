// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clientauth // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/googleclientauthextension/internal/clientauth"

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConfig_Validate_ValidAccessToken(t *testing.T) {
	cfg := &Config{
		TokenType:   accessToken,
		TokenHeader: authorizationHeader,
	}

	err := cfg.Validate()
	assert.NoError(t, err)
}

func TestConfig_Validate_ValidIDToken(t *testing.T) {
	cfg := &Config{
		TokenType:   idToken,
		Audience:    "audience",
		TokenHeader: authorizationHeader,
	}

	err := cfg.Validate()
	assert.NoError(t, err)
}

func TestConfig_Validate_MissingAudience(t *testing.T) {
	cfg := &Config{
		TokenType:   idToken,
		TokenHeader: authorizationHeader,
	}

	err := cfg.Validate()
	assert.Error(t, err)
}

func TestConfig_Validate_Invalid(t *testing.T) {
	cfg := &Config{
		TokenType:   "invalid",
		TokenHeader: authorizationHeader,
	}

	err := cfg.Validate()
	assert.Error(t, err)
}

func TestConfig_Validate_ProxyAuthorizationHeader(t *testing.T) {
	cfg := &Config{
		TokenType:   accessToken,
		TokenHeader: proxyAuthorizationHeader,
	}

	err := cfg.Validate()
	assert.NoError(t, err)
}

func TestConfig_Validate_InvalidTokenHeader(t *testing.T) {
	cfg := &Config{
		TokenType:   accessToken,
		TokenHeader: "invalid",
	}

	err := cfg.Validate()
	assert.Error(t, err)
}

func TestConfig_Validate_EmptyTokenHeader(t *testing.T) {
	cfg := &Config{
		TokenType:   accessToken,
		TokenHeader: "",
	}

	err := cfg.Validate()
	assert.Error(t, err)
}

func TestConfig_DefaultTokenHeader(t *testing.T) {
	cfg := CreateDefaultConfig().(*Config)
	assert.Equal(t, authorizationHeader, cfg.TokenHeader)
}

func TestConfig_Validate_UniverseDomain(t *testing.T) {
	tests := []struct {
		name           string
		universeDomain string
		wantErr        bool
	}{
		{name: "empty default", universeDomain: ""},
		{name: "googleapis.com", universeDomain: "googleapis.com"},
		{name: "custom domain", universeDomain: "example.com"},
		{name: "subdomain", universeDomain: "apis.my-universe.example"},
		{name: "scheme rejected", universeDomain: "https://example.com", wantErr: true},
		{name: "path rejected", universeDomain: "example.com/v1", wantErr: true},
		{name: "port rejected", universeDomain: "example.com:443", wantErr: true},
		{name: "leading whitespace rejected", universeDomain: " example.com", wantErr: true},
		{name: "trailing whitespace rejected", universeDomain: "example.com ", wantErr: true},
		{name: "only whitespace rejected", universeDomain: "   ", wantErr: true},
		{name: "leading dot rejected", universeDomain: ".example.com", wantErr: true},
		{name: "trailing dot rejected", universeDomain: "example.com.", wantErr: true},
		{name: "double dot rejected", universeDomain: "example..com", wantErr: true},
		{name: "userinfo rejected", universeDomain: "user@example.com", wantErr: true},
		{name: "query rejected", universeDomain: "example.com?a=1", wantErr: true},
		{name: "fragment rejected", universeDomain: "example.com#frag", wantErr: true},
		{name: "backslash rejected", universeDomain: `example.com\foo`, wantErr: true},
		{name: "percent encoding rejected", universeDomain: "example.com%2f", wantErr: true},
		{name: "control char rejected", universeDomain: "a\x0bb.com", wantErr: true},
		{name: "leading hyphen label rejected", universeDomain: "-example.com", wantErr: true},
		{name: "trailing hyphen label rejected", universeDomain: "example-.com", wantErr: true},
		{name: "underscore rejected", universeDomain: "bad_host.com", wantErr: true},
		{name: "single label rejected", universeDomain: "localhost", wantErr: true},
		{name: "IPv4 loopback rejected", universeDomain: "127.0.0.1", wantErr: true},
		{name: "IPv4 metadata address rejected", universeDomain: "169.254.169.254", wantErr: true},
		{name: "all-numeric TLD rejected", universeDomain: "example.123", wantErr: true},
		{name: "overlong label rejected", universeDomain: strings.Repeat("a", 64) + ".com", wantErr: true},
		{name: "overlong domain rejected", universeDomain: strings.Repeat("a.", 127) + "com", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				TokenType:      accessToken,
				TokenHeader:    authorizationHeader,
				UniverseDomain: tc.universeDomain,
			}
			err := cfg.Validate()
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestConfig_Validate_ValidGoogleManagedKafka(t *testing.T) {
	cfg := &Config{
		TokenType:   googleManagedKafka,
		Principal:   "kafka-client@my-project.iam.gserviceaccount.com",
		TokenHeader: authorizationHeader,
	}

	err := cfg.Validate()
	assert.NoError(t, err)
}

func TestConfig_Validate_PrincipalWithoutGoogleManagedKafka(t *testing.T) {
	cfg := &Config{
		TokenType:   accessToken,
		Principal:   "kafka-client@my-project.iam.gserviceaccount.com",
		TokenHeader: authorizationHeader,
	}

	err := cfg.Validate()
	assert.ErrorContains(t, err, "principal")
}
