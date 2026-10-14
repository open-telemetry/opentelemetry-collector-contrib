// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clientauth // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/googleclientauthextension/internal/clientauth"

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials/idtoken"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension"
)

type mockTokenProvider struct {
	token string
}

func (tp *mockTokenProvider) Token(context.Context) (*auth.Token, error) {
	return &auth.Token{
		Value: tp.token,
	}, nil
}

func TestCreateDefaultConfig(t *testing.T) {
	cfg := CreateDefaultConfig()
	assert.NotNil(t, cfg, "failed to create default config")
	assert.NoError(t, componenttest.CheckConfigStruct(cfg))
}

func TestCreateExtension(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "testdata/fake_creds.json")
	ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	assert.NotNil(t, ext)
	assert.NoError(t, err)
}

func TestStart(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "testdata/fake_creds.json")
	ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	assert.NotNil(t, ext)
	assert.NoError(t, err)
	err = ext.Start(t.Context(), nil)
	assert.NoError(t, err)
}

func TestStart_WithError(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "testdata/foo.json")
	ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	assert.NotNil(t, ext)
	assert.NoError(t, err)
	err = ext.Start(t.Context(), nil)
	assert.Error(t, err)
}

func TestStart_WithNoProjectError(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "testdata/fake_creds_no_project.json")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	assert.NotNil(t, ext)
	assert.NoError(t, err)
	err = ext.Start(t.Context(), nil)
	assert.Error(t, err)
}

func TestStart_WithProjectFromEnvVar(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "testdata/fake_creds_no_project.json")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "my-project")
	ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	assert.NotNil(t, ext)
	assert.NoError(t, err)
	err = ext.Start(t.Context(), nil)
	assert.NoError(t, err)
}

func TestStart_WithProjectOverride(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "testdata/fake_creds.json")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "my-overridden-project")
	ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	assert.NotNil(t, ext)
	assert.NoError(t, err)
	err = ext.Start(t.Context(), nil)
	assert.NoError(t, err)
	// verify the value of the overridden project id
	ca, ok := ext.(*clientAuthenticator)
	if !ok {
		t.Fatalf("Returned extension is not of type *clientAuthenticator. Got: %T", ext)
	}
	assert.Equal(t, "my-overridden-project", ca.config.Project)
}

func TestStart_idtoken(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "testdata/fake_creds.json")
	ca := &clientAuthenticator{
		config: &Config{
			Project: "my-project",
			Scopes: []string{
				"https://www.googleapis.com/auth/cloud-platform",
				"https://www.googleapis.com/auth/logging.write",
				"https://www.googleapis.com/auth/monitoring.write",
				"https://www.googleapis.com/auth/trace.append",
			},
			TokenType: idToken,
			Audience:  "my-audience",
		},
		newIDTokenCredentials: func(opts *idtoken.Options) (*auth.Credentials, error) {
			assert.NotEmpty(t, opts.CredentialsJSON) //nolint:staticcheck // SA1019: see newTokenSource.
			assert.Equal(t, "my-audience", opts.Audience)

			return auth.NewCredentials(&auth.CredentialsOptions{
				TokenProvider: &mockTokenProvider{token: "dummy token"},
			}), nil
		},
	}
	err := ca.Start(t.Context(), nil)
	assert.NoError(t, err)

	token, err := ca.Token(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, "dummy token", token.AccessToken)
}

// On GCE, ID token creation must not silently switch to the metadata server
// identity when ADC selected the gcloud well-known file; it must use that file
// (and fail for authorized_user credentials, as before).
func TestStart_idtokenWithWellKnownFileADC(t *testing.T) {
	b, err := os.ReadFile("testdata/fake_creds.json")
	require.NoError(t, err)
	home := t.TempDir()
	for _, dir := range []string{
		filepath.Join(home, ".config", "gcloud"), // Linux / macOS
		filepath.Join(home, "gcloud"),            // Windows (APPDATA)
	} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "application_default_credentials.json"), b, 0o600))
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", home)

	cfg := CreateDefaultConfig().(*Config)
	cfg.TokenType = idToken
	cfg.Audience = "my-audience"
	ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
	require.NoError(t, err)
	err = ext.Start(t.Context(), nil)
	assert.ErrorContains(t, err, "unsupported credentials type")
}

func Test_newTokenSource_idtokenWithoutCredsJSON(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	ca := &clientAuthenticator{
		config: &Config{
			Project: "my-project",
			Scopes: []string{
				"https://www.googleapis.com/auth/cloud-platform",
				"https://www.googleapis.com/auth/logging.write",
				"https://www.googleapis.com/auth/monitoring.write",
				"https://www.googleapis.com/auth/trace.append",
			},
			TokenType: idToken,
			Audience:  "my-audience",
		},
		newIDTokenCredentials: func(opts *idtoken.Options) (*auth.Credentials, error) {
			assert.Empty(t, opts.CredentialsJSON) //nolint:staticcheck // SA1019: see newTokenSource.
			assert.Equal(t, "my-audience", opts.Audience)

			return auth.NewCredentials(&auth.CredentialsOptions{
				TokenProvider: &mockTokenProvider{token: "dummy token"},
			}), nil
		},
	}
	ts, err := ca.newTokenSource(auth.NewCredentials(&auth.CredentialsOptions{
		ProjectIDProvider: auth.CredentialsPropertyFunc(func(context.Context) (string, error) {
			return "my-project", nil
		}),
	}))
	assert.NotNil(t, ts)
	assert.NoError(t, err)

	token, err := ts.Token()
	assert.NoError(t, err)
	assert.Equal(t, "dummy token", token.AccessToken)
}

func TestStart_X509ExternalAccount(t *testing.T) {
	tmpDir := t.TempDir()

	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test-workload"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &privKey.PublicKey, privKey)
	require.NoError(t, err)

	certPath := filepath.Join(tmpDir, "leaf.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	require.NoError(t, os.WriteFile(certPath, certPEM, 0o600))

	keyPath := filepath.Join(tmpDir, "leaf.key")
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(privKey)
	require.NoError(t, err)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes})
	require.NoError(t, os.WriteFile(keyPath, keyPEM, 0o600))

	certConfigPath := filepath.Join(tmpDir, "cert_config.json")
	certConfig, err := json.Marshal(map[string]any{
		"cert_configs": map[string]any{
			"workload": map[string]string{
				"cert_path": certPath,
				"key_path":  keyPath,
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(certConfigPath, certConfig, 0o600))

	credConfigPath := filepath.Join(tmpDir, "cred_config.json")
	credConfig, err := json.Marshal(map[string]any{
		"universe_domain":    "googleapis.com",
		"type":               "external_account",
		"audience":           "//iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/test-pool/providers/test-provider",
		"subject_token_type": "urn:ietf:params:oauth:token-type:mtls",
		"token_url":          "https://sts.mtls.googleapis.com/v1/token",
		"credential_source": map[string]any{
			"certificate": map[string]any{
				"certificate_config_location": certConfigPath,
			},
		},
		"quota_project_id": "my-quota-project",
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(credConfigPath, credConfig, 0o600))

	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credConfigPath)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "my-project")

	ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	require.NoError(t, err)
	require.NoError(t, ext.Start(t.Context(), nil))

	ca, ok := ext.(*clientAuthenticator)
	require.True(t, ok)
	assert.Equal(t, "my-project", ca.config.Project)
	assert.Equal(t, "my-quota-project", ca.config.QuotaProject)
}

func TestStart_WithProjectIDLookupError(t *testing.T) {
	// Metadata server that reports GCE but fails project ID lookups.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())

	ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	require.NoError(t, err)
	err = ext.Start(t.Context(), nil)
	assert.ErrorContains(t, err, "failed to get project from application default credentials")
}

func writeFakeServiceAccountCreds(t *testing.T, universeDomain, projectID string) string {
	t.Helper()
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(privKey)
	require.NoError(t, err)
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}))

	payload := map[string]any{
		"type":           "service_account",
		"project_id":     projectID,
		"private_key_id": "test-key-id",
		"private_key":    keyPEM,
		"client_email":   "test-sa@example-project.iam.gserviceaccount.com",
		"client_id":      "123456789012345678901",
		"token_uri":      "https://oauth2.example.invalid/token",
	}
	if universeDomain != "" {
		payload["universe_domain"] = universeDomain
	}
	b, err := json.Marshal(payload)
	require.NoError(t, err)
	credPath := filepath.Join(t.TempDir(), "sa_creds.json")
	require.NoError(t, os.WriteFile(credPath, b, 0o600))
	return credPath
}

func TestStart_UniverseDomain_ServiceAccount(t *testing.T) {
	t.Run("matching config universe_domain mints self-signed JWT offline", func(t *testing.T) {
		credPath := writeFakeServiceAccountCreds(t, "example.com", "example-org:my-project")
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")
		t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "")

		cfg := CreateDefaultConfig().(*Config)
		cfg.UniverseDomain = "example.com"
		ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
		require.NoError(t, err)
		require.NoError(t, ext.Start(t.Context(), nil))

		ca := ext.(*clientAuthenticator)
		assert.Equal(t, "example-org:my-project", ca.config.Project)
		assert.Equal(t, "example.com", ca.config.UniverseDomain)

		tok, err := ca.Token(t.Context())
		require.NoError(t, err)
		assert.NotEmpty(t, tok.AccessToken)
		assert.Equal(t, 2, strings.Count(tok.AccessToken, "."), "non-default universe SA must produce a self-signed JWT")
	})

	t.Run("matching GOOGLE_CLOUD_UNIVERSE_DOMAIN env var", func(t *testing.T) {
		credPath := writeFakeServiceAccountCreds(t, "example.com", "example-org:my-project")
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")
		t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "example.com")

		ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
		require.NoError(t, err)
		require.NoError(t, ext.Start(t.Context(), nil))

		ca := ext.(*clientAuthenticator)
		assert.Equal(t, "example.com", ca.config.UniverseDomain)
	})

	t.Run("explicit config universe_domain takes precedence over env var", func(t *testing.T) {
		credPath := writeFakeServiceAccountCreds(t, "example.com", "example-org:my-project")
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")
		t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "other.example")

		cfg := CreateDefaultConfig().(*Config)
		cfg.UniverseDomain = "example.com"
		ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
		require.NoError(t, err)
		require.NoError(t, ext.Start(t.Context(), nil))

		ca := ext.(*clientAuthenticator)
		assert.Equal(t, "example.com", ca.config.UniverseDomain)
	})

	t.Run("non-default creds with unset config defaults to googleapis.com and fails closed", func(t *testing.T) {
		credPath := writeFakeServiceAccountCreds(t, "example.com", "example-org:my-project")
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)
		t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "")

		ext, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
		require.NoError(t, err)
		err = ext.Start(t.Context(), nil)
		assert.ErrorContains(t, err, "does not match the universe domain found in the credentials")
	})

	t.Run("default GDU creds with non-default config fails closed", func(t *testing.T) {
		credPath := writeFakeServiceAccountCreds(t, "", "my-gdu-project")
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)
		t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "")

		cfg := CreateDefaultConfig().(*Config)
		cfg.UniverseDomain = "example.com"
		ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
		require.NoError(t, err)
		err = ext.Start(t.Context(), nil)
		assert.ErrorContains(t, err, "does not match the universe domain found in the credentials")
	})

	t.Run("invalid GOOGLE_CLOUD_UNIVERSE_DOMAIN env var fails closed without mutating config", func(t *testing.T) {
		credPath := writeFakeServiceAccountCreds(t, "example.com", "example-org:my-project")
		for _, badUD := range []string{"https://example.com", "127.0.0.1"} {
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credPath)
			t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", badUD)

			cfg := CreateDefaultConfig().(*Config)
			ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
			require.NoError(t, err)
			err = ext.Start(t.Context(), nil)
			assert.ErrorContains(t, err, "invalid universe_domain")
			assert.Empty(t, cfg.UniverseDomain)
		}
	})
}

func TestStart_UniverseDomain_ComputeMetadata(t *testing.T) {
	newMetadataServer := func(t *testing.T, udStatus int, udBody string) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Metadata-Flavor", "Google")
			switch r.URL.Path {
			case "/computeMetadata/v1/universe/universe-domain":
				w.WriteHeader(udStatus)
				_, _ = w.Write([]byte(udBody))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	tests := []struct {
		name     string
		udStatus int
		udBody   string
		cfgUD    string
		envUD    string
		wantErr  string
	}{
		{
			name:     "matching config universe_domain",
			udStatus: http.StatusOK,
			udBody:   "example.com\n",
			cfgUD:    "example.com",
		},
		{
			name:     "matching env universe_domain",
			udStatus: http.StatusOK,
			udBody:   "example.com",
			envUD:    "example.com",
		},
		{
			name:     "mismatched config universe_domain fails closed",
			udStatus: http.StatusOK,
			udBody:   "example.com",
			cfgUD:    "wrong.example",
			wantErr:  "does not match the universe domain found in the credentials",
		},
		{
			name:     "mismatched env universe_domain fails closed",
			udStatus: http.StatusOK,
			udBody:   "example.com",
			envUD:    "wrong.example",
			wantErr:  "does not match the universe domain found in the credentials",
		},
		{
			name:     "googleapis.com config with non-default metadata fails closed",
			udStatus: http.StatusOK,
			udBody:   "example.com",
			cfgUD:    "googleapis.com",
			wantErr:  "does not match the universe domain found in the credentials",
		},
		{
			name:     "unset config and env allows non-default compute metadata",
			udStatus: http.StatusOK,
			udBody:   "example.com",
		},
		{
			name:     "404 metadata defaults to googleapis.com and matches",
			udStatus: http.StatusNotFound,
			cfgUD:    "googleapis.com",
		},
		{
			name:     "404 metadata defaults to googleapis.com and rejects non-default config",
			udStatus: http.StatusNotFound,
			cfgUD:    "example.com",
			wantErr:  "does not match the universe domain found in the credentials",
		},
		{
			name:     "500 metadata error fails closed when universe_domain is configured",
			udStatus: http.StatusInternalServerError,
			udBody:   "internal error",
			cfgUD:    "example.com",
			wantErr:  "failed to get universe domain from application default credentials",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newMetadataServer(t, tc.udStatus, tc.udBody)
			t.Setenv("GCE_METADATA_HOST", srv.Listener.Addr().String())
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
			t.Setenv("GOOGLE_CLOUD_PROJECT", "")
			t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", tc.envUD)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("APPDATA", home)

			cfg := CreateDefaultConfig().(*Config)
			cfg.Project = "example-org:my-project"
			cfg.UniverseDomain = tc.cfgUD
			ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
			require.NoError(t, err)
			err = ext.Start(t.Context(), nil)
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestStart_UniverseDomain_ComputeMetadataIDToken(t *testing.T) {
	var identityCalled bool
	var gotAudience string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		switch r.URL.Path {
		case "/computeMetadata/v1/universe/universe-domain":
			_, _ = w.Write([]byte("example.com\n"))
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			identityCalled = true
			gotAudience = r.URL.Query().Get("audience")
			_, _ = w.Write([]byte("fake-compute-id-token"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	t.Run("matching universe_domain fetches ID token from compute metadata", func(t *testing.T) {
		identityCalled = false
		gotAudience = ""
		t.Setenv("GCE_METADATA_HOST", srv.Listener.Addr().String())
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
		t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "")
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("APPDATA", home)

		cfg := CreateDefaultConfig().(*Config)
		cfg.Project = "example-org:my-project"
		cfg.TokenType = idToken
		cfg.Audience = "https://telemetry.example.com"
		cfg.UniverseDomain = "example.com"
		ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
		require.NoError(t, err)
		require.NoError(t, ext.Start(t.Context(), nil))

		ca := ext.(*clientAuthenticator)
		tok, err := ca.Token(t.Context())
		require.NoError(t, err)
		assert.True(t, identityCalled)
		assert.Equal(t, "https://telemetry.example.com", gotAudience)
		assert.Equal(t, "fake-compute-id-token", tok.AccessToken)
	})

	t.Run("mismatched universe_domain fails closed before fetching ID token", func(t *testing.T) {
		identityCalled = false
		t.Setenv("GCE_METADATA_HOST", srv.Listener.Addr().String())
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
		t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "")
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("APPDATA", home)

		cfg := CreateDefaultConfig().(*Config)
		cfg.Project = "example-org:my-project"
		cfg.TokenType = idToken
		cfg.Audience = "https://telemetry.example.com"
		cfg.UniverseDomain = "wrong.example"
		ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
		require.NoError(t, err)
		err = ext.Start(t.Context(), nil)
		assert.ErrorContains(t, err, "does not match the universe domain found in the credentials")
		assert.False(t, identityCalled)
	})
}

func TestStart_X509ExternalAccount_UniverseDomain(t *testing.T) {
	tmpDir := t.TempDir()
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test-workload"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &privKey.PublicKey, privKey)
	require.NoError(t, err)

	certPath := filepath.Join(tmpDir, "leaf.pem")
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0o600))

	keyPath := filepath.Join(tmpDir, "leaf.key")
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(privKey)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}), 0o600))

	certConfigPath := filepath.Join(tmpDir, "cert_config.json")
	certConfig, err := json.Marshal(map[string]any{
		"cert_configs": map[string]any{
			"workload": map[string]string{
				"cert_path": certPath,
				"key_path":  keyPath,
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(certConfigPath, certConfig, 0o600))

	credConfigPath := filepath.Join(tmpDir, "cred_config.json")
	credConfig, err := json.Marshal(map[string]any{
		"universe_domain":    "example.com",
		"type":               "external_account",
		"audience":           "//iam.example.com/projects/123456/locations/global/workloadIdentityPools/test-pool/providers/test-provider",
		"subject_token_type": "urn:ietf:params:oauth:token-type:mtls",
		"token_url":          "https://sts.mtls.example.com/v1/token",
		"credential_source": map[string]any{
			"certificate": map[string]any{
				"certificate_config_location": certConfigPath,
			},
		},
		"quota_project_id": "example-org:my-quota-project",
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(credConfigPath, credConfig, 0o600))

	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credConfigPath)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "example-org:my-project")
	t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "")

	// Matching universe_domain succeeds.
	cfg := CreateDefaultConfig().(*Config)
	cfg.UniverseDomain = "example.com"
	ext, err := CreateExtension(t.Context(), extension.Settings{}, cfg)
	require.NoError(t, err)
	require.NoError(t, ext.Start(t.Context(), nil))

	// Default (googleapis.com) rejects non-default external_account credentials even when project is unset.
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	extMismatch, err := CreateExtension(t.Context(), extension.Settings{}, CreateDefaultConfig())
	require.NoError(t, err)
	err = extMismatch.Start(t.Context(), nil)
	assert.ErrorContains(t, err, "does not match the universe domain found in the credentials")
}
