// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oauth2clientauthextension

import (
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/oauth2clientauthextension/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		id          component.ID
		expected    component.Config
		expectedErr error
	}{
		{
			id: component.NewID(metadata.Type),
			expected: &Config{
				ClientSecret:   "someclientsecret",
				ClientID:       "someclientid",
				EndpointParams: url.Values{"audience": []string{"someaudience"}},
				Scopes:         []string{"api.metrics"},
				TokenURL:       "https://example.com/oauth2/default/v1/token",
				Timeout:        time.Second,
				ExpiryBuffer:   5 * time.Minute,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "jwt-bearer-grant-type"),
			expected: &Config{
				ClientCertificateKey: "secret_key",
				ClientID:             "someclientid",
				GrantType:            "urn:ietf:params:oauth:grant-type:jwt-bearer",
				EndpointParams:       url.Values{"audience": []string{"someaudience"}},
				Scopes:               []string{"api.metrics"},
				TokenURL:             "https://example.com/oauth2/default/v1/token",
				Timeout:              time.Second,
				ExpiryBuffer:         5 * time.Minute,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "withtls"),
			expected: &Config{
				ClientSecret: "someclientsecret2",
				ClientID:     "someclientid2",
				Scopes:       []string{"api.metrics"},
				TokenURL:     "https://example2.com/oauth2/default/v1/token",
				Timeout:      time.Second,
				TLS: configtls.ClientConfig{
					Config: configtls.Config{
						CAFile:   "cafile",
						CertFile: "certfile",
						KeyFile:  "keyfile",
					},
					Insecure:           true,
					InsecureSkipVerify: false,
					ServerName:         "",
				},
				ExpiryBuffer: 15 * time.Second,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "private-key-jwt"),
			expected: &Config{
				ClientID:                 "someclientid",
				TokenEndpointAuthMethod:  "private_key_jwt",
				ClientCertificateKeyFile: "/etc/otelcol/oauth/client.key",
				ClientCertificateKeyID:   "key-1",
				Audience:                 "https://issuer.example.com",
				Scopes:                   []string{"api.metrics"},
				TokenURL:                 "https://example.com/oauth2/default/v1/token",
				Timeout:                  time.Second,
				ExpiryBuffer:             5 * time.Minute,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "client-secret-post"),
			expected: &Config{
				ClientID:                "someclientid",
				ClientSecret:            "someclientsecret",
				TokenEndpointAuthMethod: "client_secret_post",
				TokenURL:                "https://example.com/oauth2/default/v1/token",
				ExpiryBuffer:            5 * time.Minute,
			},
		},
		{
			id:          component.NewIDWithName(metadata.Type, "private-key-jwt-missingkey"),
			expectedErr: errNoClientCertificateProvided,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "private-key-jwt-withsecret"),
			expectedErr: errClientSecretWithPrivateKey,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "private-key-jwt-withjwtbearer"),
			expectedErr: errAuthMethodWithJWTBearer,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "private-key-jwt-missingaudience"),
			expectedErr: errNoAudienceWithPrivateKey,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "private-key-jwt-withiss"),
			expectedErr: errIssWithPrivateKey,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "private-key-jwt-reservedclaim"),
			expectedErr: errReservedClaimWithPrivateKey,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "invalidauthmethod"),
			expectedErr: errInvalidAuthMethod,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "missingurl"),
			expectedErr: errNoTokenURLProvided,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "missingid"),
			expectedErr: errNoClientIDProvided,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "missingsecret"),
			expectedErr: errNoClientSecretProvided,
		},
		{
			id:          component.NewIDWithName(metadata.Type, "missingcertificate"),
			expectedErr: errNoClientCertificateProvided,
		},
	}
	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
			require.NoError(t, err)
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()
			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))
			if tt.expectedErr != nil {
				assert.ErrorIs(t, confmap.Validate(cfg), tt.expectedErr)
				return
			}
			assert.NoError(t, confmap.Validate(cfg))
			assert.Equal(t, tt.expected, cfg)
		})
	}
}

func TestValidatePrivateKeyJWTClaims(t *testing.T) {
	newCfg := func(claims map[string]any) *Config {
		return &Config{
			ClientID:                 "someclientid",
			TokenEndpointAuthMethod:  authMethodPrivateKeyJWT,
			ClientCertificateKeyFile: "testdata/client.key",
			Audience:                 "https://example.com",
			TokenURL:                 "https://example.com/oauth2/token",
			Claims:                   claims,
		}
	}
	for _, name := range privateKeyJWTReservedClaims {
		t.Run(name, func(t *testing.T) {
			err := newCfg(map[string]any{name: "x"}).Validate()
			assert.ErrorIs(t, err, errReservedClaimWithPrivateKey)
			assert.ErrorContains(t, err, name)
		})
	}
	t.Run("other claims allowed", func(t *testing.T) {
		assert.NoError(t, newCfg(map[string]any{"extra": "value", "nbf": 0}).Validate())
	})
	t.Run("jwt-bearer allows overriding claims", func(t *testing.T) {
		cfg := newCfg(map[string]any{"iss": "x", "sub": "y"})
		cfg.TokenEndpointAuthMethod = ""
		cfg.GrantType = grantTypeJWTBearer
		assert.NoError(t, cfg.Validate())
	})
}
