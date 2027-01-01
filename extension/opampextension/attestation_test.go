// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opampextension

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/open-telemetry/opamp-go/signing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/extension/extensiontest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// writeCertPEM writes cert as a PEM file named name in dir and returns its path.
func writeCertPEM(t *testing.T, dir, name string, cert *x509.Certificate) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o600))
	return path
}

// writeTextFile writes text to a file named name in dir and returns its path.
func writeTextFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

// newServerAuthCA returns a self-signed CA that carries id-kp-serverAuth,
// which a trust anchor must not.
func newServerAuthCA(t *testing.T) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "server auth CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return cert
}

func serverWithTrustAnchorFile(path string) *OpAMPServer {
	return &OpAMPServer{
		WS:                 &commonFields{Endpoint: "ws://127.0.0.1:4320/v1/opamp"},
		MessageAttestation: configoptional.Some(MessageAttestation{TrustAnchorFile: path}),
	}
}

func serverWithTOFU(anchorFile string) *OpAMPServer {
	return &OpAMPServer{
		WS: &commonFields{Endpoint: "ws://127.0.0.1:4320/v1/opamp"},
		MessageAttestation: configoptional.Some(MessageAttestation{
			TOFU: configoptional.Some(TOFU{AnchorFile: anchorFile}),
		}),
	}
}

func TestNewPayloadTrustProvider_NotConfigured(t *testing.T) {
	provider, err := newPayloadTrustProvider(&OpAMPServer{WS: &commonFields{Endpoint: "ws://127.0.0.1:4320/v1/opamp"}}, zap.NewNop())
	require.NoError(t, err)
	assert.Nil(t, provider)
}

// TestNewPayloadTrustProvider_InvalidConfig covers callers that skip config
// validation, such as tests and programs that create the extension directly.
func TestNewPayloadTrustProvider_InvalidConfig(t *testing.T) {
	for name, attestation := range map[string]MessageAttestation{
		"neither mode": {},
		"both modes": {
			TrustAnchorFile: "/etc/otelcol/opamp-payload-ca.pem",
			TOFU:            configoptional.Some(TOFU{AnchorFile: "/var/lib/otelcol/opamp-payload-anchor.pem"}),
		},
		"tofu without anchor file": {TOFU: configoptional.Some(TOFU{})},
	} {
		t.Run(name, func(t *testing.T) {
			provider, err := newPayloadTrustProvider(&OpAMPServer{
				WS:                 &commonFields{Endpoint: "ws://127.0.0.1:4320/v1/opamp"},
				MessageAttestation: configoptional.Some(attestation),
			}, zap.NewNop())
			require.ErrorContains(t, err, "server::message_attestation")
			assert.Nil(t, provider)
		})
	}
}

func TestNewPayloadTrustProvider_TrustAnchorFile(t *testing.T) {
	ca, _, err := signing.GenerateCA(signing.AlgorithmECDSAP256SHA256, signing.CertOptions{})
	require.NoError(t, err)
	dir := t.TempDir()

	tests := []struct {
		name        string
		anchorFile  string
		expectedErr error
	}{
		{name: "root CA", anchorFile: writeCertPEM(t, dir, "ca.pem", ca)},
		{name: "missing file", anchorFile: filepath.Join(dir, "missing.pem"), expectedErr: signing.ErrLoadCAFile},
		{name: "no certificate", anchorFile: writeTextFile(t, dir, "not-pem.pem", "not a certificate"), expectedErr: signing.ErrLoadCAFile},
		{name: "CA with serverAuth", anchorFile: writeCertPEM(t, dir, "server-auth-ca.pem", newServerAuthCA(t)), expectedErr: signing.ErrTrustAnchorServerAuth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider, err := newPayloadTrustProvider(serverWithTrustAnchorFile(tt.anchorFile), zap.NewNop())
			if tt.expectedErr != nil {
				require.ErrorIs(t, err, tt.expectedErr)
				assert.ErrorContains(t, err, "server::message_attestation::trust_anchor_file")
				assert.Nil(t, provider)
				return
			}
			require.NoError(t, err)
			verifier, err := provider.Verifier()
			require.NoError(t, err)
			assert.NotNil(t, verifier)
		})
	}
}

func TestNewPayloadTrustProvider_TOFU(t *testing.T) {
	ca, caKey, err := signing.GenerateCA(signing.AlgorithmECDSAP256SHA256, signing.CertOptions{})
	require.NoError(t, err)
	leaf, _, err := signing.GenerateLeaf(signing.AlgorithmECDSAP256SHA256, ca, caKey, signing.CertOptions{DNSNames: []string{"opamp.example.com"}})
	require.NoError(t, err)

	t.Run("no anchor stored yet", func(t *testing.T) {
		anchorFile := filepath.Join(t.TempDir(), "anchor.pem")
		provider, err := newPayloadTrustProvider(serverWithTOFU(anchorFile), zap.NewNop())
		require.NoError(t, err)
		verifier, err := provider.Verifier()
		require.NoError(t, err)
		assert.Nil(t, verifier, "TOFU enrolls on the first signed message")
		_, ok := provider.(signing.TOFUEnroller)
		assert.True(t, ok, "opamp-go enrolls only through a TOFUEnroller")
		assert.NoFileExists(t, anchorFile)
	})
	t.Run("anchor stored", func(t *testing.T) {
		anchorFile := writeCertPEM(t, t.TempDir(), "anchor.pem", ca)
		provider, err := newPayloadTrustProvider(serverWithTOFU(anchorFile), zap.NewNop())
		require.NoError(t, err)
		verifier, err := provider.Verifier()
		require.NoError(t, err)
		assert.NotNil(t, verifier)
	})

	unusable := []struct {
		name string
		// anchorFile returns the configured anchor_file in dir.
		anchorFile  func(t *testing.T, dir string) string
		expectedErr error
		// expectedErrText is checked when expectedErr is nil.
		expectedErrText string
	}{
		{
			name:        "empty anchor file",
			anchorFile:  func(t *testing.T, dir string) string { return writeTextFile(t, dir, "anchor.pem", "") },
			expectedErr: signing.ErrTOFUAnchorFileEmpty,
		},
		{
			name:        "leaf instead of root CA",
			anchorFile:  func(t *testing.T, dir string) string { return writeCertPEM(t, dir, "anchor.pem", leaf) },
			expectedErr: signing.ErrInvalidTOFUAnchor,
		},
		{
			name:        "directory missing",
			anchorFile:  func(_ *testing.T, dir string) string { return filepath.Join(dir, "missing", "anchor.pem") },
			expectedErr: fs.ErrNotExist,
		},
		{
			name: "parent is a file",
			anchorFile: func(t *testing.T, dir string) string {
				return filepath.Join(writeTextFile(t, dir, "file", ""), "anchor.pem")
			},
			expectedErrText: "is not a directory",
		},
	}
	for _, tt := range unusable {
		t.Run(tt.name, func(t *testing.T) {
			anchorFile := tt.anchorFile(t, t.TempDir())
			before, readErr := os.ReadFile(anchorFile)

			provider, err := newPayloadTrustProvider(serverWithTOFU(anchorFile), zap.NewNop())
			require.Error(t, err)
			assert.Nil(t, provider)
			assert.ErrorContains(t, err, "server::message_attestation::tofu::anchor_file")
			if tt.expectedErr != nil {
				assert.ErrorIs(t, err, tt.expectedErr)
			} else {
				assert.ErrorContains(t, err, tt.expectedErrText)
			}

			// A stored anchor is never deleted or replaced.
			after, afterErr := os.ReadFile(anchorFile)
			assert.Equal(t, readErr == nil, afterErr == nil)
			assert.Equal(t, before, after)
		})
	}
}

// TestOpampAgentStartFailsWithUnusableTrustAnchor checks that the extension is
// created without reading the trust anchor file and that Start fails on it,
// so the Collector does not start.
func TestOpampAgentStartFailsWithUnusableTrustAnchor(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Server = serverWithTrustAnchorFile(filepath.Join(t.TempDir(), "missing.pem"))
	o, err := newOpampAgent(cfg, extensiontest.NewNopSettings(extensiontest.NopType))
	require.NoError(t, err)
	defer func() { assert.NoError(t, o.Shutdown(t.Context())) }()

	err = o.Start(t.Context(), componenttest.NewNopHost())
	require.ErrorIs(t, err, signing.ErrLoadCAFile)
}

// TestOpampAgent_advertisedCapabilities checks that the extension requires
// signed messages exactly when server::message_attestation is set.
func TestOpampAgent_advertisedCapabilities(t *testing.T) {
	const requiresBit = protobufs.AgentCapabilities_AgentCapabilities_RequiresPayloadTrustVerification
	ca, _, err := signing.GenerateCA(signing.AlgorithmECDSAP256SHA256, signing.CertOptions{})
	require.NoError(t, err)
	caFile := writeCertPEM(t, t.TempDir(), "ca.pem", ca)

	tests := []struct {
		name         string
		server       *OpAMPServer
		wantRequires bool
	}{
		{name: "not configured", server: &OpAMPServer{WS: &commonFields{Endpoint: "ws://127.0.0.1:4320/v1/opamp"}}},
		{name: "trust anchor file", server: serverWithTrustAnchorFile(caFile), wantRequires: true},
		{name: "tofu", server: serverWithTOFU(filepath.Join(t.TempDir(), "anchor.pem")), wantRequires: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Server = tt.server
			o, err := newOpampAgent(cfg, extensiontest.NewNopSettings(extensiontest.NopType))
			require.NoError(t, err)
			defer func() { assert.NoError(t, o.Shutdown(t.Context())) }()

			capabilities := o.advertisedCapabilities()
			assert.Equal(t, tt.wantRequires, capabilities&requiresBit != 0)
			// The other capabilities are the configured ones.
			assert.Equal(t, cfg.Capabilities.toAgentCapabilities(), capabilities&^requiresBit)
		})
	}
}

func anchorPEMOf(cert *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
}

func sha256Hex(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

func TestTOFUTrustProvider_EnrollLogsStoredAnchor(t *testing.T) {
	offered, _, err := signing.GenerateCA(signing.AlgorithmECDSAP256SHA256, signing.CertOptions{})
	require.NoError(t, err)
	storedFirst, _, err := signing.GenerateCA(signing.AlgorithmECDSAP256SHA256, signing.CertOptions{})
	require.NoError(t, err)

	t.Run("offered anchor stored", func(t *testing.T) {
		anchorFile := filepath.Join(t.TempDir(), "anchor.pem")
		core, logs := observer.New(zap.InfoLevel)
		provider, err := newPayloadTrustProvider(serverWithTOFU(anchorFile), zap.New(core))
		require.NoError(t, err)
		enroller := provider.(signing.TOFUEnroller)

		_, err = enroller.Enroll(anchorPEMOf(offered))
		require.NoError(t, err)
		entries := logs.FilterMessageSnippet("Stored the OpAMP payload trust anchor").All()
		require.Len(t, entries, 1)
		assert.Equal(t, sha256Hex(offered.Raw), entries[0].ContextMap()["anchor_sha256"])
	})
	t.Run("another anchor already stored", func(t *testing.T) {
		anchorFile := filepath.Join(t.TempDir(), "anchor.pem")
		core, logs := observer.New(zap.InfoLevel)
		provider, err := newPayloadTrustProvider(serverWithTOFU(anchorFile), zap.New(core))
		require.NoError(t, err)
		// Another process stores its anchor after the provider was built.
		require.NoError(t, os.WriteFile(anchorFile, anchorPEMOf(storedFirst), 0o600))

		_, err = provider.(signing.TOFUEnroller).Enroll(anchorPEMOf(offered))
		require.NoError(t, err)
		entries := logs.FilterMessageSnippet("Kept the OpAMP payload trust anchor already stored").All()
		require.Len(t, entries, 1)
		assert.Equal(t, sha256Hex(storedFirst.Raw), entries[0].ContextMap()["anchor_sha256"])
		assert.Equal(t, sha256Hex(offered.Raw), entries[0].ContextMap()["offered_anchor_sha256"])
	})
}

func TestNewPayloadTrustProvider_StartupLog(t *testing.T) {
	ca, _, err := signing.GenerateCA(signing.AlgorithmECDSAP256SHA256, signing.CertOptions{})
	require.NoError(t, err)

	tests := []struct {
		name        string
		server      func(t *testing.T) *OpAMPServer
		wantLevel   zapcore.Level
		wantMessage string
		wantMode    string
		wantReason  string
	}{
		{
			name: "trust anchor file",
			server: func(t *testing.T) *OpAMPServer {
				return serverWithTrustAnchorFile(writeCertPEM(t, t.TempDir(), "ca.pem", ca))
			},
			wantLevel:   zapcore.InfoLevel,
			wantMessage: "OpAMP message attestation enabled",
			wantMode:    "trust_anchor_file",
		},
		{
			name:        "tofu with a stored anchor",
			server:      func(t *testing.T) *OpAMPServer { return serverWithTOFU(writeCertPEM(t, t.TempDir(), "anchor.pem", ca)) },
			wantLevel:   zapcore.InfoLevel,
			wantMessage: "OpAMP message attestation enabled",
			wantMode:    "tofu",
		},
		{
			name:        "tofu without an anchor over ws",
			server:      func(t *testing.T) *OpAMPServer { return serverWithTOFU(filepath.Join(t.TempDir(), "anchor.pem")) },
			wantLevel:   zapcore.WarnLevel,
			wantMessage: "over a connection that does not authenticate the server",
			wantReason:  "the server endpoint uses ws, which has no TLS",
		},
		{
			name: "tofu without an anchor over wss",
			server: func(t *testing.T) *OpAMPServer {
				s := serverWithTOFU(filepath.Join(t.TempDir(), "anchor.pem"))
				s.WS.Endpoint = "wss://127.0.0.1:4320/v1/opamp"
				return s
			},
			wantLevel:   zapcore.WarnLevel,
			wantMessage: "the first server to answer will be trusted",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zap.InfoLevel)
			_, err := newPayloadTrustProvider(tt.server(t), zap.New(core))
			require.NoError(t, err)
			entries := logs.FilterMessageSnippet(tt.wantMessage).All()
			require.Len(t, entries, 1)
			assert.Equal(t, tt.wantLevel, entries[0].Level)
			if tt.wantMode != "" {
				assert.Equal(t, tt.wantMode, entries[0].ContextMap()["mode"])
			}
			if tt.wantReason != "" {
				assert.Equal(t, tt.wantReason, entries[0].ContextMap()["reason"])
			}
		})
	}
}

// TestUnauthenticatedServerReason pins the verdict to what GetTLSConfig loads.
func TestUnauthenticatedServerReason(t *testing.T) {
	tests := []struct {
		name       string
		endpoint   string
		tls        configtls.ClientConfig
		wantReason bool
	}{
		{name: "ws", endpoint: "ws://127.0.0.1:4320/v1/opamp", wantReason: true},
		{name: "wss", endpoint: "wss://127.0.0.1:4320/v1/opamp"},
		{name: "wss insecure_skip_verify", endpoint: "wss://127.0.0.1:4320/v1/opamp", tls: configtls.ClientConfig{InsecureSkipVerify: true}, wantReason: true},
		// LoadTLSConfig returns no config for insecure without a CA, and opamp-go
		// then verifies the server with the system roots.
		{name: "wss insecure and insecure_skip_verify without a CA", endpoint: "wss://127.0.0.1:4320/v1/opamp", tls: configtls.ClientConfig{Insecure: true, InsecureSkipVerify: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &OpAMPServer{WS: &commonFields{Endpoint: tt.endpoint, TLS: tt.tls}}
			assert.Equal(t, tt.wantReason, unauthenticatedServerReason(s) != "")
			if strings.HasPrefix(tt.endpoint, "wss") {
				tlsConfig, err := s.GetTLSConfig(t.Context())
				require.NoError(t, err)
				skipsVerification := tlsConfig != nil && tlsConfig.InsecureSkipVerify
				assert.Equal(t, tt.wantReason, skipsVerification)
			}
		})
	}
}
