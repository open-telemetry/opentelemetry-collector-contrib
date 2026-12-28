// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oidcauthextension

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"go.uber.org/zap"
)

func newTestExtension(t *testing.T, cfg *Config) extension.Extension {
	t.Helper()
	return newExtension(cfg, zap.NewNop())
}

func createJWKSFile(t *testing.T, pubKeys []any) string {
	t.Helper()

	keys := []jose.JSONWebKey{}
	for _, pk := range pubKeys {
		keys = append(keys, jose.JSONWebKey{Key: pk})
	}

	jwks := jose.JSONWebKeySet{Keys: keys}
	data, err := json.Marshal(jwks)
	require.NoError(t, err)

	tmpFile, err := os.CreateTemp(t.TempDir(), "jwks-*.json")
	require.NoError(t, err)

	_, err = tmpFile.Write(data)
	require.NoError(t, err)
	tmpFile.Close()

	return tmpFile.Name()
}

func updateJWKSFile(t *testing.T, path string, pubKey crypto.PublicKey) {
	t.Helper()

	jwks := jose.JSONWebKeySet{
		Keys: []jose.JSONWebKey{
			{
				Key: pubKey,
			},
		},
	}
	data, err := json.Marshal(jwks)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func TestOIDCAuthenticationSucceeded(t *testing.T) {
	// prepare
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	config := &Config{
		IssuerURL:   oidcServer.URL,
		Audience:    "unit-test",
		GroupsClaim: "memberships",
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	payload, _ := json.Marshal(map[string]any{
		"sub":         "jdoe@example.com",
		"name":        "jdoe",
		"iss":         oidcServer.URL,
		"aud":         "unit-test",
		"exp":         time.Now().Add(time.Minute).Unix(),
		"memberships": []string{"department-1", "department-2"},
	})
	token, err := oidcServer.token(payload)
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	// test
	ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.NoError(t, err)
	assert.NotNil(t, ctx)

	// test, upper-case header
	ctx, err = srvAuth.Authenticate(t.Context(), map[string][]string{"Authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.NoError(t, err)
	assert.NotNil(t, ctx)

	// TODO(jpkroehling): assert that the authentication routine set the subject/membership to the resource
}

func TestOIDCAuthenticationSucceededMultipleProviders(t *testing.T) {
	// prepare
	oidcServer1, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer1.Start()
	defer oidcServer1.Close()

	oidcServer2, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer2.Start()
	defer oidcServer2.Close()

	config := &Config{
		IssuerURL:   oidcServer1.URL,
		Audience:    "unit-test-1",
		GroupsClaim: "memberships",
		Providers: []ProviderCfg{
			{
				IssuerURL:   oidcServer2.URL,
				Audience:    "unit-test-2",
				GroupsClaim: "groups",
			},
		},
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	payload1, _ := json.Marshal(map[string]any{
		"sub":         "jdoe@example.com",
		"name":        "jdoe",
		"iss":         oidcServer1.URL,
		"aud":         "unit-test-1",
		"exp":         time.Now().Add(time.Minute).Unix(),
		"memberships": []string{"department-1", "department-2"},
	})
	token1, err := oidcServer1.token(payload1)
	require.NoError(t, err)

	payload2, _ := json.Marshal(map[string]any{
		"sub":    "jdough@example.com",
		"name":   "jdough",
		"iss":    oidcServer2.URL,
		"aud":    "unit-test-2",
		"exp":    time.Now().Add(time.Minute).Unix(),
		"groups": []string{"department-1", "department-2"},
	})
	token2, err := oidcServer2.token(payload2)
	require.NoError(t, err)

	for _, token := range []string{token1, token2} {
		// test
		ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

		// verify
		assert.NoError(t, err)
		assert.NotNil(t, ctx)

		// test, upper-case header
		ctx, err = srvAuth.Authenticate(t.Context(), map[string][]string{"Authorization": {fmt.Sprintf("Bearer %s", token)}})

		// verify
		assert.NoError(t, err)
		assert.NotNil(t, ctx)
	}
}

func TestOIDCAuthenticationFailedAudienceMismatchMultipleProviders(t *testing.T) {
	// prepare
	oidcServer1, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer1.Start()
	defer oidcServer1.Close()

	oidcServer2, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer2.Start()
	defer oidcServer2.Close()

	config := &Config{
		Providers: []ProviderCfg{
			{
				IssuerURL: oidcServer1.URL,
				Audience:  "unit-test-1",
			},
			{
				IssuerURL: oidcServer2.URL,
				Audience:  "unit-test-2",
			},
		},
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	payload1, _ := json.Marshal(map[string]any{
		"sub":         "jdoe@example.com",
		"name":        "jdoe",
		"iss":         oidcServer1.URL,
		"aud":         "unit-test-2", // this is the mismatch
		"exp":         time.Now().Add(time.Minute).Unix(),
		"memberships": []string{"department-1", "department-2"},
	})
	token, err := oidcServer1.token(payload1)
	require.NoError(t, err)

	// test
	_, err = srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.Error(t, err)
}

func TestOIDCAuthenticationFailedNoMatchingIssuers(t *testing.T) {
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	config := &Config{
		Providers: []ProviderCfg{
			{
				IssuerURL: oidcServer.URL,
				Audience:  "unit-test-1",
			},
		},
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	payload, _ := json.Marshal(map[string]any{
		"sub":         "jdoe@example.com",
		"name":        "jdoe",
		"iss":         "https://someotherissuer.com",
		"aud":         "unit-test-1",
		"exp":         time.Now().Add(time.Minute).Unix(),
		"memberships": []string{"department-1", "department-2"},
	})
	token, err := oidcServer.token(payload)
	require.NoError(t, err)

	// test
	ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.Error(t, err)
	assert.NotNil(t, ctx)
}

// When only one provider is configured, we should verify against that regardless
// of the issuer in the token. In that case, the issuer provided in the extension
// config doesn't necessarily have to match the issuer in the token since it's
// only used for discovery.
// This code path doesn't actually work (for now) since Start() will fail when the issuer
// in the config doesn't match the issuer returned by the discovery server, but this test
// remains out of an abundance of caution.
func TestOIDCAuthenticationSucceededSingleIssuerMismatch(t *testing.T) {
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	reverseProxy := newReverseProxy(t, oidcServer.URL)
	defer reverseProxy.Close()

	assert.NotEqual(t, oidcServer.URL, reverseProxy.URL)

	config := &Config{
		Providers: []ProviderCfg{
			{
				IssuerURL: reverseProxy.URL,
				Audience:  "unit-test-1",
			},
		},
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.ErrorContains(t, err, "did not match")

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	payload, _ := json.Marshal(map[string]any{
		"sub":         "jdoe@example.com",
		"name":        "jdoe",
		"iss":         oidcServer.URL,
		"aud":         "unit-test-1",
		"exp":         time.Now().Add(time.Minute).Unix(),
		"memberships": []string{"department-1", "department-2"},
	})
	token, err := oidcServer.token(payload)
	require.NoError(t, err)

	ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.Error(t, err)
	assert.NotNil(t, ctx)
}

func TestOIDCAuthenticationSucceededIgnoreIssuerMismatch(t *testing.T) {
	// prepare
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	config := &Config{
		Providers: []ProviderCfg{
			{
				IssuerURL:    oidcServer.URL,
				Audience:     "unit-test-1",
				IgnoreIssuer: true,
			},
		},
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	payload, _ := json.Marshal(map[string]any{
		"iss": "http://different-issuer.com",
		"aud": "unit-test-1",
		"exp": time.Now().Add(time.Minute).Unix(),
	})
	token, err := oidcServer.token(payload)
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	// test
	ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.NoError(t, err)
	assert.NotNil(t, ctx)
}

func TestOIDCAuthenticationSucceededIgnoreAudienceMismatch(t *testing.T) {
	// prepare
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	config := &Config{
		IssuerURL:      oidcServer.URL,
		Audience:       "unit-test",
		IgnoreAudience: true,
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	payload, _ := json.Marshal(map[string]any{
		"iss": oidcServer.URL,
		"aud": "not-unit-test",
		"exp": time.Now().Add(time.Minute).Unix(),
	})
	token, err := oidcServer.token(payload)
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	// test
	ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.NoError(t, err)
	assert.NotNil(t, ctx)
}

func TestOIDCAuthenticationFailAudienceMismatch(t *testing.T) {
	// prepare
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	config := &Config{
		IssuerURL: oidcServer.URL,
		Audience:  "unit-test",
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	payload, _ := json.Marshal(map[string]any{
		"iss": oidcServer.URL,
		"aud": "not-unit-test",
		"exp": time.Now().Add(time.Minute).Unix(),
	})
	token, err := oidcServer.token(payload)
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	// test
	_, err = srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.Error(t, err)
}

func TestOIDCProviderForConfigWithTLS(t *testing.T) {
	// prepare the CA cert for the TLS handler
	cert := x509.Certificate{
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(10 * time.Second),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		SerialNumber: big.NewInt(9447457), // some number
	}
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	x509Cert, err := x509.CreateCertificate(rand.Reader, &cert, &cert, &priv.PublicKey, priv)
	require.NoError(t, err)

	caFile, err := os.CreateTemp(os.TempDir(), "cert")
	require.NoError(t, err)
	defer os.Remove(caFile.Name())

	err = pem.Encode(caFile, &pem.Block{
		Type:  "CERTIFICATE",
		Bytes: x509Cert,
	})
	require.NoError(t, err)

	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	defer oidcServer.Close()

	tlsCert := tls.Certificate{
		Certificate: [][]byte{x509Cert},
		PrivateKey:  priv,
	}
	oidcServer.TLS = &tls.Config{Certificates: []tls.Certificate{tlsCert}}
	oidcServer.StartTLS()

	// prepare the processor configuration
	config := &Config{
		IssuerURL:    oidcServer.URL,
		IssuerCAPath: caFile.Name(),
		Audience:     "unit-test",
	}

	// test
	e := &oidcExtension{
		providerContainers: make(map[string]*providerContainer),
	}
	err = e.processProviderConfig(t.Context(), config.getProviderConfigs()[0])

	// verify
	assert.NoError(t, err)
	assert.NotNil(t, e.providerContainers)
	assert.NotNil(t, e.providerContainers[oidcServer.URL].provider)
	assert.NotNil(t, e.providerContainers[oidcServer.URL].client)
	assert.NotNil(t, e.providerContainers[oidcServer.URL].transport)
}

func TestOIDCProviderTrustsEveryCertificateInIssuerCAFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		signer       int
		wantStartErr bool
	}{
		{name: "signer is the first of three", signer: 0},
		{name: "signer is the second of three", signer: 1},
		{name: "signer is the last of three", signer: 2},
		{name: "signer is not in the file", signer: signerNotInBundle, wantStartErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			caPath, serverCert := newCABundle(t, 3, tc.signer)
			oidcServer, err := newOIDCServer()
			require.NoError(t, err)
			oidcServer.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}}
			oidcServer.StartTLS()
			t.Cleanup(oidcServer.Close)

			ext := newTestExtension(t, &Config{Providers: []ProviderCfg{{
				IssuerURL:    oidcServer.URL,
				IssuerCAPath: caPath,
				Audience:     "unit-test",
			}}})
			t.Cleanup(func() { require.NoError(t, ext.Shutdown(context.WithoutCancel(t.Context()))) })
			err = ext.Start(t.Context(), componenttest.NewNopHost())
			if tc.wantStartErr {
				require.ErrorContains(t, err, "certificate signed by unknown authority")
				return
			}
			require.NoError(t, err)

			payload, err := json.Marshal(map[string]any{
				"sub": "jdoe@example.com",
				"iss": oidcServer.URL,
				"aud": "unit-test",
				"exp": time.Now().Add(time.Minute).Unix(),
			})
			require.NoError(t, err)
			token, err := oidcServer.token(payload)
			require.NoError(t, err)
			_, err = ext.(extensionauth.Server).Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + token}})
			require.NoError(t, err)
		})
	}
}

func TestOIDCLoadIssuerCAFromPath(t *testing.T) {
	t.Parallel()
	// prepare: a file with two CA certificates
	var rawCA []byte
	expected := x509.NewCertPool()
	for _, name := range []string{"CA A", "CA B"} {
		cert, _ := newTestCA(t, name)
		rawCA = append(rawCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})...)
		expected.AddCert(cert)
	}
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caPath, rawCA, 0o600))

	// test
	loaded, err := getIssuerCAPoolFromPath(caPath)

	// verify
	require.NoError(t, err)
	assert.True(t, expected.Equal(loaded), "the pool must hold every certificate of the file")
}

func TestOIDCLoadIssuerCAFromPathBlockFormats(t *testing.T) {
	t.Parallel()
	caA, key := newTestCA(t, "CA A")
	caB, _ := newTestCA(t, "CA B")
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	_, keyParseErr := x509.ParseCertificate(keyDER)
	require.Error(t, keyParseErr)
	// OpenSSL appends its trust settings after the certificate in a TRUSTED CERTIFICATE block.
	caBWithTrust := append(append([]byte{}, caB.Raw...), 0x30, 0x00)

	for _, tc := range []struct {
		name      string
		blocks    []*pem.Block
		want      []*x509.Certificate // nil: an error is expected
		wantCause error
	}{
		{
			name:   "legacy X509 CERTIFICATE label",
			blocks: []*pem.Block{{Type: "X509 CERTIFICATE", Bytes: caA.Raw}},
			want:   []*x509.Certificate{caA},
		},
		{
			name:   "CERTIFICATE block with headers",
			blocks: []*pem.Block{{Type: "CERTIFICATE", Headers: map[string]string{"Comment": "test"}, Bytes: caA.Raw}},
			want:   []*x509.Certificate{caA},
		},
		{
			name:   "TRUSTED CERTIFICATE without trust settings",
			blocks: []*pem.Block{{Type: "TRUSTED CERTIFICATE", Bytes: caA.Raw}},
			want:   []*x509.Certificate{caA},
		},
		{
			name:   "legacy label followed by a CERTIFICATE block",
			blocks: []*pem.Block{{Type: "X509 CERTIFICATE", Bytes: caA.Raw}, {Type: "CERTIFICATE", Bytes: caB.Raw}},
			want:   []*x509.Certificate{caA, caB},
		},
		{
			name:   "CERTIFICATE followed by a private key",
			blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: caA.Raw}, {Type: "PRIVATE KEY", Bytes: keyDER}},
			want:   []*x509.Certificate{caA},
		},
		{
			name:   "private key followed by a CERTIFICATE",
			blocks: []*pem.Block{{Type: "PRIVATE KEY", Bytes: keyDER}, {Type: "CERTIFICATE", Bytes: caA.Raw}},
			want:   []*x509.Certificate{caA},
		},
		{
			name:   "TRUSTED CERTIFICATE with trust settings is not trusted",
			blocks: []*pem.Block{{Type: "CERTIFICATE", Bytes: caA.Raw}, {Type: "TRUSTED CERTIFICATE", Bytes: caBWithTrust}},
			want:   []*x509.Certificate{caA},
		},
		{
			name:      "private key only",
			blocks:    []*pem.Block{{Type: "PRIVATE KEY", Bytes: keyDER}},
			wantCause: keyParseErr,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var rawCA []byte
			for _, block := range tc.blocks {
				rawCA = append(rawCA, pem.EncodeToMemory(block)...)
			}
			caPath := filepath.Join(t.TempDir(), "ca.pem")
			require.NoError(t, os.WriteFile(caPath, rawCA, 0o600))

			loaded, err := getIssuerCAPoolFromPath(caPath)

			if tc.want == nil {
				require.ErrorContains(t, err, fmt.Sprintf("%q", caPath), "the error must name the file")
				require.ErrorContains(t, err, tc.wantCause.Error(), "the error must keep why the block is not a certificate")
				assert.Nil(t, loaded)
				return
			}
			require.NoError(t, err)
			expected := x509.NewCertPool()
			for _, cert := range tc.want {
				expected.AddCert(cert)
			}
			assert.True(t, expected.Equal(loaded), "the pool must hold exactly the certificates of the file")
		})
	}
}

func TestOIDCFailedToLoadIssuerCAFromPathEmptyCert(t *testing.T) {
	// prepare
	file, err := os.CreateTemp(os.TempDir(), "cert")
	require.NoError(t, err)
	defer os.Remove(file.Name())

	// test
	loaded, err := getIssuerCAPoolFromPath(file.Name()) // the file exists, but the contents isn't a cert

	// verify
	assert.Error(t, err)
	assert.Nil(t, loaded)
}

func TestOIDCFailedToLoadIssuerCAFromPathMissingFile(t *testing.T) {
	// test
	loaded, err := getIssuerCAPoolFromPath("some-non-existing-file")

	// verify
	assert.Error(t, err)
	assert.Nil(t, loaded)
}

func TestOIDCFailedToLoadIssuerCAFromPathInvalidContent(t *testing.T) {
	// prepare
	file, err := os.CreateTemp(os.TempDir(), "cert")
	require.NoError(t, err)
	defer os.Remove(file.Name())
	_, err = file.WriteString("foobar")
	require.NoError(t, err)

	config := &Config{
		IssuerCAPath: file.Name(),
	}

	// test
	e := &oidcExtension{
		providerContainers: make(map[string]*providerContainer),
	}
	err = e.processProviderConfig(t.Context(), *config.getLegacyProviderConfig())

	// verify
	require.ErrorContains(t, err, fmt.Sprintf("%q", file.Name()), "the error must name the file")
	assert.NotContains(t, err.Error(), "%!", "the error text must not contain a misused format verb")
	assert.Empty(t, e.providerContainers)
}

func TestOIDCInvalidAuthHeader(t *testing.T) {
	// prepare
	p, ok := newTestExtension(t, &Config{
		Audience:  "some-audience",
		IssuerURL: "http://example.com",
	}).(extensionauth.Server)
	require.True(t, ok)

	// test
	ctx, err := p.Authenticate(t.Context(), map[string][]string{"authorization": {"some-value"}})

	// verify
	assert.Equal(t, errInvalidAuthenticationHeaderFormat, err)
	assert.NotNil(t, ctx)
}

func TestOIDCNotAuthenticated(t *testing.T) {
	// prepare
	p, ok := newTestExtension(t, &Config{
		Audience:  "some-audience",
		IssuerURL: "http://example.com",
	}).(extensionauth.Server)
	require.True(t, ok)

	// test
	ctx, err := p.Authenticate(t.Context(), make(map[string][]string))

	// verify
	assert.Equal(t, errNotAuthenticated, err)
	assert.NotNil(t, ctx)
}

func TestProviderNotReachable(t *testing.T) {
	// prepare
	p := newTestExtension(t, &Config{
		Audience:  "some-audience",
		IssuerURL: "http://example.com",
	})

	// test
	err := p.Start(t.Context(), componenttest.NewNopHost())

	// verify
	assert.Error(t, err)

	err = p.Shutdown(t.Context())
	assert.NoError(t, err)
}

func TestCustomHTTPTimeout(t *testing.T) {
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	config := &Config{
		Providers: []ProviderCfg{
			{
				IssuerURL:   oidcServer.URL,
				Audience:    "unit-test",
				HTTPTimeout: 30 * time.Second,
			},
		},
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	ext := p.(*oidcExtension)
	pc := ext.providerContainers[oidcServer.URL]
	assert.Equal(t, 30*time.Second, pc.client.Timeout)
}

func TestDefaultHTTPTimeout(t *testing.T) {
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	config := &Config{
		IssuerURL: oidcServer.URL,
		Audience:  "unit-test",
	}
	p := newTestExtension(t, config)

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	ext := p.(*oidcExtension)
	pc := ext.providerContainers[oidcServer.URL]
	assert.Equal(t, 5*time.Second, pc.client.Timeout)
}

func TestFailedToVerifyToken(t *testing.T) {
	// prepare
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	p := newTestExtension(t, &Config{
		IssuerURL: oidcServer.URL,
		Audience:  "unit-test",
	})

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	// test
	ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer some-token"}})

	// verify
	assert.Error(t, err)
	assert.NotNil(t, ctx)
}

func TestOIDCAuthenticationSucceededPublicKeysFile(t *testing.T) {
	// prepare
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	jwksFile := createJWKSFile(t, []any{oidcServer.privateKey})
	defer os.Remove(jwksFile)

	p := newTestExtension(t, &Config{
		Providers: []ProviderCfg{
			{
				IssuerURL:      oidcServer.URL,
				Audience:       "unit-test",
				PublicKeysFile: jwksFile,
			},
		},
	})

	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	payload, _ := json.Marshal(map[string]any{
		"sub":         "jdoe@example.com",
		"name":        "jdoe",
		"iss":         oidcServer.URL,
		"aud":         "unit-test",
		"exp":         time.Now().Add(time.Minute).Unix(),
		"memberships": []string{"department-1", "department-2"},
	})
	token, err := oidcServer.token(payload)
	require.NoError(t, err)

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	// test
	ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

	// verify
	assert.NoError(t, err)
	assert.NotNil(t, ctx)
}

func TestOIDCAuthenticationPublicKeysFileHotReload(t *testing.T) {
	testCases := []struct {
		name             string
		addExtraProvider bool
	}{
		{
			name:             "one provider",
			addExtraProvider: false,
		},
		{
			name:             "two providers with same key file",
			addExtraProvider: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// prepare
			oidcServer1, err := newOIDCServer()
			require.NoError(t, err)
			oidcServer1.Start()
			defer oidcServer1.Close()

			oidcServer2, err := newOIDCServer()
			require.NoError(t, err)
			oidcServer2.Start()
			defer oidcServer2.Close()

			// Create a JWKS file with the first server's public key
			jwksFile := createJWKSFile(t, []any{oidcServer1.privateKey.Public()})
			defer os.Remove(jwksFile)

			// Use the second server's issuer URL but first server's keys initially
			cfg := &Config{
				Providers: []ProviderCfg{
					{
						IssuerURL:      oidcServer2.URL,
						Audience:       "unit-test",
						PublicKeysFile: jwksFile,
					},
				},
			}

			if tc.addExtraProvider {
				cfg.Providers = append(cfg.Providers,
					ProviderCfg{
						IssuerURL:      "unimportant-url",
						Audience:       "unit-test",
						PublicKeysFile: jwksFile,
					},
				)
			}
			p := newTestExtension(t, cfg)

			err = p.Start(t.Context(), componenttest.NewNopHost())
			require.NoError(t, err)

			srvAuth, ok := p.(extensionauth.Server)
			require.True(t, ok)

			// Create a token signed by server2
			payload, _ := json.Marshal(map[string]any{
				"sub": "jdoe@example.com",
				"iss": oidcServer2.URL,
				"aud": "unit-test",
				"exp": time.Now().Add(time.Minute).Unix(),
			})
			token, err := oidcServer2.token(payload)
			require.NoError(t, err)

			// Token should fail initially because JWKS was signed by first server's key
			_, err = srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})
			assert.Error(t, err)

			// Update JWKS file with server2's key
			updateJWKSFile(t, jwksFile, oidcServer2.privateKey.Public())

			// Token should now succeed once the file watcher detects the change and
			// reloads the keys. Poll instead of using a fixed sleep, since the watcher
			// is asynchronous and reload timing varies across platforms.
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})
				assert.NoError(c, err)
				assert.NotNil(c, ctx)
			}, 5*time.Second, 10*time.Millisecond)
		})
	}
}

// TestOIDCAuthenticationPublicKeysFileSymlinkRotation reproduces the
// Kubernetes "projected secret" key rotation pattern (advisory
// GHSA-xpvr-wrwx-rm99): the configured PublicKeysFile is a symlink to
// "..data/<file>", and "..data" is itself a symlink that is atomically
// retargeted on rotation. The leaf file path itself is never written or
// renamed, so a watcher that only matches the exact configured path
// will miss the rotation and keep accepting tokens signed by revoked
// keys until the collector restarts.
func TestOIDCAuthenticationPublicKeysFileSymlinkRotation(t *testing.T) {
	if runtime.GOOS == "windows" {
		// This test models the Kubernetes/kubelet projected-secret rotation,
		// which atomically retargets the "..data" directory symlink via
		// rename(2). Windows cannot rename over an existing directory symlink
		// (os.Rename fails with "Access is denied"), so the atomic-rotation
		// scenario this test exercises does not apply on Windows.
		t.Skip("projected-secret symlink rotation is a POSIX-only scenario")
	}

	// prepare two OIDC servers, each with their own signing key
	oidcServer1, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer1.Start()
	defer oidcServer1.Close()

	oidcServer2, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer2.Start()
	defer oidcServer2.Close()

	// Lay out a projected-secret style directory:
	//   <root>/..2026_a/jwks.json   (key A)
	//   <root>/..2026_b/jwks.json   (key B)
	//   <root>/..data -> ..2026_a
	//   <root>/jwks.json -> ..data/jwks.json
	root := t.TempDir()
	writeJWKS := func(dir string, pubKey crypto.PublicKey) {
		require.NoError(t, os.MkdirAll(dir, 0o700))
		jwks := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: pubKey}}}
		data, marshalErr := json.Marshal(jwks)
		require.NoError(t, marshalErr)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "jwks.json"), data, 0o600))
	}
	writeJWKS(filepath.Join(root, "..2026_a"), oidcServer1.privateKey.Public())
	writeJWKS(filepath.Join(root, "..2026_b"), oidcServer2.privateKey.Public())
	require.NoError(t, os.Symlink("..2026_a", filepath.Join(root, "..data")))
	require.NoError(t, os.Symlink("..data/jwks.json", filepath.Join(root, "jwks.json")))

	jwksFile := filepath.Join(root, "jwks.json")

	cfg := &Config{
		Providers: []ProviderCfg{
			{
				IssuerURL:      oidcServer1.URL,
				Audience:       "unit-test",
				PublicKeysFile: jwksFile,
			},
		},
	}
	p := newTestExtension(t, cfg)

	require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))

	srvAuth, ok := p.(extensionauth.Server)
	require.True(t, ok)

	makeToken := func(server *oidcServer) string {
		payload, marshalErr := json.Marshal(map[string]any{
			"sub": "jdoe@example.com",
			"iss": oidcServer1.URL, // single configured issuer
			"aud": "unit-test",
			"exp": time.Now().Add(time.Minute).Unix(),
		})
		require.NoError(t, marshalErr)
		token, tokenErr := server.token(payload)
		require.NoError(t, tokenErr)
		return token
	}

	tokenA := makeToken(oidcServer1)
	tokenB := makeToken(oidcServer2)

	// Before rotation: tokenA (signed by key A) is accepted; tokenB is not.
	_, err = srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + tokenA}})
	require.NoError(t, err)
	_, err = srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + tokenB}})
	require.Error(t, err)

	// Atomically rotate ..data from ..2026_a to ..2026_b, mirroring how
	// the kubelet rotates a projected secret. The leaf file (jwks.json)
	// is never touched.
	tmpLink := filepath.Join(root, "..data_new")
	require.NoError(t, os.Symlink("..2026_b", tmpLink))
	require.NoError(t, os.Rename(tmpLink, filepath.Join(root, "..data")))

	// Wait for the file watcher to detect the change.
	require.Eventually(t, func() bool {
		_, authErr := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + tokenB}})
		return authErr == nil
	}, 2*time.Second, 25*time.Millisecond, "tokenB (new key) should be accepted after symlink rotation")

	// And tokenA (signed by the revoked key) must now be rejected.
	_, err = srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + tokenA}})
	require.Error(t, err, "tokenA (revoked key) must be rejected after symlink rotation")
}

func TestOIDCAuthenticationInvalidPublicKeysFile(t *testing.T) {
	testCases := []struct {
		name        string
		expectErr   string
		fileBuilder func(t *testing.T) string
	}{
		{
			name:      "missing",
			expectErr: "could not read file",
			fileBuilder: func(*testing.T) string {
				return "/nonexistent/jwks.json"
			},
		},
		{
			name:      "invalid json",
			expectErr: "failed to parse JWKS",
			fileBuilder: func(t *testing.T) string {
				tmpFile, err := os.CreateTemp(t.TempDir(), "invalid-jwks-*.json")
				require.NoError(t, err)

				_, err = tmpFile.WriteString("not valid json")
				require.NoError(t, err)
				tmpFile.Close()

				return tmpFile.Name()
			},
		},
		{
			name:      "no keys",
			expectErr: errNoSupportedKeys.Error(),
			fileBuilder: func(t *testing.T) string {
				return createJWKSFile(t, []any{})
			},
		},
		{
			name:      "unsupported key type",
			expectErr: errNoSupportedKeys.Error(),
			fileBuilder: func(t *testing.T) string {
				// go-jose interprets []byte as a symmetric key, which is a valid JWK but invalid for our purposes.
				return createJWKSFile(t, []any{[]byte{}})
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestExtension(t, &Config{
				Providers: []ProviderCfg{
					{
						IssuerURL:      "https://example.com",
						Audience:       "unit-test",
						PublicKeysFile: tc.fileBuilder(t),
					},
				},
			})

			err := p.Start(t.Context(), componenttest.NewNopHost())
			require.ErrorContains(t, err, tc.expectErr)
		})
	}
}

func TestFailedToGetGroupsClaimFromToken(t *testing.T) {
	// prepare
	oidcServer, err := newOIDCServer()
	require.NoError(t, err)
	oidcServer.Start()
	defer oidcServer.Close()

	for _, tt := range []struct {
		casename      string
		config        *Config
		expectedError error
	}{
		{
			"groupsClaimNonExisting",
			&Config{
				IssuerURL:   oidcServer.URL,
				Audience:    "unit-test",
				GroupsClaim: "non-existing-claim",
			},
			errGroupsClaimNotFound,
		},
		{
			"usernameClaimNonExisting",
			&Config{
				IssuerURL:     oidcServer.URL,
				Audience:      "unit-test",
				UsernameClaim: "non-existing-claim",
			},
			errClaimNotFound,
		},
		{
			"usernameNotString",
			&Config{
				IssuerURL:     oidcServer.URL,
				Audience:      "unit-test",
				UsernameClaim: "some-non-string-field",
			},
			errUsernameNotString,
		},
	} {
		t.Run(tt.casename, func(t *testing.T) {
			p := newTestExtension(t, tt.config)

			err = p.Start(t.Context(), componenttest.NewNopHost())
			require.NoError(t, err)

			payload, _ := json.Marshal(map[string]any{
				"iss":                   oidcServer.URL,
				"some-non-string-field": 123,
				"aud":                   "unit-test",
				"exp":                   time.Now().Add(time.Minute).Unix(),
			})
			token, err := oidcServer.token(payload)
			require.NoError(t, err)

			srvAuth, ok := p.(extensionauth.Server)
			require.True(t, ok)

			// test
			ctx, err := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {fmt.Sprintf("Bearer %s", token)}})

			// verify
			assert.ErrorIs(t, err, tt.expectedError)
			assert.NotNil(t, ctx)
		})
	}
}

func TestSubjectFromClaims(t *testing.T) {
	// prepare
	claims := map[string]any{
		"username": "jdoe",
	}

	// test
	username, err := getSubjectFromClaims(claims, "username", "")

	// verify
	assert.NoError(t, err)
	assert.Equal(t, "jdoe", username)
}

func TestSubjectFallback(t *testing.T) {
	// prepare
	claims := map[string]any{
		"sub": "jdoe",
	}

	// test
	username, err := getSubjectFromClaims(claims, "", "jdoe")

	// verify
	assert.NoError(t, err)
	assert.Equal(t, "jdoe", username)
}

func TestGroupsFromClaim(t *testing.T) {
	// prepare
	for _, tt := range []struct {
		casename string
		input    any
		expected []string
	}{
		{
			"single-string",
			"department-1",
			[]string{"department-1"},
		},
		{
			"multiple-strings",
			[]string{"department-1", "department-2"},
			[]string{"department-1", "department-2"},
		},
		{
			"multiple-things",
			[]any{"department-1", 123},
			[]string{"department-1", "123"},
		},
	} {
		t.Run(tt.casename, func(t *testing.T) {
			claims := map[string]any{
				"sub":         "jdoe",
				"memberships": tt.input,
			}

			// test
			groups, err := getGroupsFromClaims(claims, "memberships")
			assert.NoError(t, err)
			assert.Equal(t, tt.expected, groups)
		})
	}
}

func TestEmptyGroupsClaim(t *testing.T) {
	// prepare
	claims := map[string]any{
		"sub": "jdoe",
	}

	// test
	groups, err := getGroupsFromClaims(claims, "")
	assert.NoError(t, err)
	assert.Equal(t, []string{}, groups)
}

func TestMissingClient(t *testing.T) {
	// prepare
	config := &Config{
		IssuerURL: "http://example.com/",
	}

	// test
	err := config.Validate()

	// verify
	assert.Equal(t, errNoAudienceProvided, err)
}

func TestIgnoreMissingClient(t *testing.T) {
	// prepare
	config := &Config{
		IssuerURL:      "http://example.com/",
		IgnoreAudience: true,
	}

	// test
	err := config.Validate()

	// verify
	assert.NoError(t, err)
}

func TestMissingIssuerURL(t *testing.T) {
	// prepare
	config := &Config{
		Audience: "some-audience",
	}

	// test
	err := config.Validate()

	// verify
	assert.Equal(t, errNoIssuerURL, err)
}

func TestShutdown(t *testing.T) {
	// prepare
	config := &Config{
		Audience:  "some-audience",
		IssuerURL: "http://example.com/",
	}
	p := newTestExtension(t, config)
	require.NotNil(t, p)

	// test
	err := p.Shutdown(t.Context()) // for now, we never fail

	// verify
	assert.NoError(t, err)
}
