// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"archive/zip"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/open-telemetry/opamp-go/client/types"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/open-telemetry/opamp-go/signing"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/telemetry"
)

// newTestCA returns a root CA for payload signing, its key and its PEM.
func newTestCA(t *testing.T) (*x509.Certificate, crypto.Signer, []byte) {
	t.Helper()
	ca, caKey, err := signing.GenerateCA(signing.AlgorithmECDSAP256SHA256, signing.CertOptions{})
	require.NoError(t, err)
	return ca, caKey, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
}

func newTestCAPEM(t *testing.T) []byte {
	t.Helper()
	_, _, caPEM := newTestCA(t)
	return caPEM
}

// testServerHost is the OpAMP server host that newTestSigningChain issues the
// signing leaf for.
const testServerHost = "opamp.example.com"

// newTestSigningChain returns the chain that a server signs with under ca: the
// signing leaf for testServerHost, without the root.
func newTestSigningChain(t *testing.T, ca *x509.Certificate, caKey crypto.Signer) [][]byte {
	t.Helper()
	leaf, _, err := signing.GenerateLeaf(signing.AlgorithmECDSAP256SHA256, ca, caKey, signing.CertOptions{DNSNames: []string{testServerHost}})
	require.NoError(t, err)
	return [][]byte{leaf.Raw}
}

// newServerAuthCAPEM returns a self-signed CA that also lists id-kp-serverAuth,
// which opamp-go rejects as a payload trust anchor.
func newServerAuthCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "tls ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func writeTestFile(t *testing.T, path string, content []byte) string {
	t.Helper()
	require.NoError(t, os.WriteFile(path, content, 0o600))
	return path
}

func trustAnchorFileConfig(t *testing.T, path string) config.Supervisor {
	t.Helper()
	cfg := config.DefaultSupervisor()
	cfg.Storage = config.Storage{Directory: t.TempDir()}
	cfg.Server.MessageAttestation = configoptional.Some(config.MessageAttestation{TrustAnchorFile: path})
	return cfg
}

func tofuConfig(t *testing.T, anchorFile string) config.Supervisor {
	t.Helper()
	cfg := config.DefaultSupervisor()
	cfg.Storage = config.Storage{Directory: t.TempDir()}
	cfg.Server.MessageAttestation = configoptional.Some(config.MessageAttestation{
		TOFU: configoptional.Some(config.TOFU{AnchorFile: anchorFile}),
	})
	return cfg
}

func TestNewPayloadTrustProvider_Unset(t *testing.T) {
	provider, err := newPayloadTrustProvider(config.DefaultSupervisor())
	require.NoError(t, err)
	require.Nil(t, provider)
}

func TestNewPayloadTrustProvider_TrustAnchorFile(t *testing.T) {
	dir := t.TempDir()

	provider, err := newPayloadTrustProvider(trustAnchorFileConfig(t, writeTestFile(t, filepath.Join(dir, "ca.pem"), newTestCAPEM(t))))
	require.NoError(t, err)
	verifier, err := provider.Verifier()
	require.NoError(t, err)
	require.NotNil(t, verifier)

	cases := []struct {
		name        string
		path        string
		expectedErr error
	}{
		{name: "missing file", path: filepath.Join(dir, "missing.pem"), expectedErr: signing.ErrLoadCAFile},
		{name: "not PEM", path: writeTestFile(t, filepath.Join(dir, "garbage.pem"), []byte("not a certificate")), expectedErr: signing.ErrLoadCAFile},
		{name: "directory", path: dir, expectedErr: signing.ErrLoadCAFile},
		{name: "serverAuth CA", path: writeTestFile(t, filepath.Join(dir, "tls-ca.pem"), newServerAuthCAPEM(t)), expectedErr: signing.ErrTrustAnchorServerAuth},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, err := newPayloadTrustProvider(trustAnchorFileConfig(t, tc.path))
			require.ErrorIs(t, err, tc.expectedErr)
			require.ErrorContains(t, err, "server::message_attestation::trust_anchor_file")
			require.Nil(t, provider)
		})
	}
}

func TestNewPayloadTrustProvider_TOFU(t *testing.T) {
	t.Run("default anchor file, nothing stored", func(t *testing.T) {
		cfg := tofuConfig(t, "")
		provider, err := newPayloadTrustProvider(cfg)
		require.NoError(t, err)
		tofu, ok := provider.(*tofuTrustProvider)
		require.True(t, ok)
		require.Equal(t, filepath.Join(cfg.Storage.Directory, tofuAnchorFileName), tofu.anchorFile)
		require.False(t, tofu.hasStoredAnchor())
	})

	t.Run("stored anchor is kept in memory", func(t *testing.T) {
		anchorFile := writeTestFile(t, filepath.Join(t.TempDir(), "anchor.pem"), newTestCAPEM(t))
		provider, err := newPayloadTrustProvider(tofuConfig(t, anchorFile))
		require.NoError(t, err)
		require.True(t, provider.(*tofuTrustProvider).hasStoredAnchor())

		require.NoError(t, os.Remove(anchorFile))
		verifier, err := provider.Verifier()
		require.NoError(t, err)
		require.NotNil(t, verifier, "a removed anchor file must not reopen enrollment")
	})

	dir := t.TempDir()
	notADir := writeTestFile(t, filepath.Join(dir, "file"), []byte("x"))
	cases := []struct {
		name        string
		anchorFile  string
		expectedErr error
		expectedMsg string
	}{
		{name: "missing directory", anchorFile: filepath.Join(dir, "missing", "anchor.pem"), expectedErr: os.ErrNotExist},
		{name: "parent is a file", anchorFile: filepath.Join(notADir, "anchor.pem"), expectedMsg: "is not a directory"},
		{name: "empty anchor file", anchorFile: writeTestFile(t, filepath.Join(dir, "empty.pem"), nil), expectedErr: signing.ErrTOFUAnchorFileEmpty},
		{name: "damaged anchor file", anchorFile: writeTestFile(t, filepath.Join(dir, "damaged.pem"), []byte("not a certificate")), expectedErr: signing.ErrInvalidTOFUAnchor},
		{name: "anchor file is a directory", anchorFile: dir, expectedMsg: "load TOFU trust anchor"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, err := newPayloadTrustProvider(tofuConfig(t, tc.anchorFile))
			require.Error(t, err)
			require.ErrorContains(t, err, "server::message_attestation::tofu::anchor_file")
			if tc.expectedErr != nil {
				require.ErrorIs(t, err, tc.expectedErr)
			}
			if tc.expectedMsg != "" {
				require.ErrorContains(t, err, tc.expectedMsg)
			}
			require.Nil(t, provider)
		})
	}
}

func TestTOFUTrustProvider_Enroll(t *testing.T) {
	anchorFile := filepath.Join(t.TempDir(), "anchor.pem")
	provider, err := newPayloadTrustProvider(tofuConfig(t, anchorFile))
	require.NoError(t, err)
	tofu := provider.(*tofuTrustProvider)
	core, logs := observer.New(zap.InfoLevel)
	tofu.logger = zap.New(core)

	anchorPEM := newTestCAPEM(t)
	verifier, err := tofu.Enroll(anchorPEM)
	require.NoError(t, err)
	require.NotNil(t, verifier)
	require.True(t, tofu.hasStoredAnchor())
	require.FileExists(t, anchorFile)

	block, _ := pem.Decode(anchorPEM)
	sum := sha256.Sum256(block.Bytes)
	entries := logs.FilterMessageSnippet("Stored the OpAMP payload trust anchor").All()
	require.Len(t, entries, 1)
	require.Equal(t, hex.EncodeToString(sum[:]), entries[0].ContextMap()["anchor_sha256"])
	require.Equal(t, anchorFile, entries[0].ContextMap()["anchor_file"])
}

// TestTOFUTrustProvider_EnrollKeepsAnchorStoredByAnotherWriter checks Enroll
// when another process stores an anchor after startup: opamp-go keeps that
// anchor, so the verifier must trust it and not the one the server offered,
// and the log must name it.
func TestTOFUTrustProvider_EnrollKeepsAnchorStoredByAnotherWriter(t *testing.T) {
	anchorFile := filepath.Join(t.TempDir(), "anchor.pem")
	provider, err := newPayloadTrustProvider(tofuConfig(t, anchorFile))
	require.NoError(t, err)
	tofu := provider.(*tofuTrustProvider)
	core, logs := observer.New(zap.InfoLevel)
	tofu.logger = zap.New(core)

	storedCA, storedCAKey, storedPEM := newTestCA(t)
	writeTestFile(t, anchorFile, storedPEM)
	offeredCA, offeredCAKey, offeredPEM := newTestCA(t)
	verifier, err := tofu.Enroll(offeredPEM)
	require.NoError(t, err)

	anchorFileContent, err := os.ReadFile(anchorFile)
	require.NoError(t, err)
	require.Equal(t, storedPEM, anchorFileContent, "the offered anchor replaced the stored one")
	_, err = verifier.ValidateChain(t.Context(), newTestSigningChain(t, storedCA, storedCAKey), time.Now(), testServerHost)
	require.NoError(t, err, "the verifier does not trust the stored anchor")
	_, err = verifier.ValidateChain(t.Context(), newTestSigningChain(t, offeredCA, offeredCAKey), time.Now(), testServerHost)
	require.ErrorIs(t, err, signing.ErrChainValidation, "the verifier trusts the anchor that the server offered")

	require.Zero(t, logs.FilterMessageSnippet("Stored the OpAMP payload trust anchor").Len(), "the offered anchor was logged as stored")
	entries := logs.FilterMessageSnippet("Kept the OpAMP payload trust anchor").All()
	require.Len(t, entries, 1)
	require.Equal(t, zap.WarnLevel, entries[0].Level)
	require.Equal(t, anchorFingerprint(storedPEM), entries[0].ContextMap()["anchor_sha256"])
	require.Equal(t, anchorFingerprint(offeredPEM), entries[0].ContextMap()["offered_anchor_sha256"])
	require.Equal(t, anchorFile, entries[0].ContextMap()["anchor_file"])
}

func TestNewSupervisor_MessageAttestation(t *testing.T) {
	t.Run("bad trust anchor file fails startup", func(t *testing.T) {
		cfg := newTestSupervisorConfig(t)
		cfg.Server.MessageAttestation = configoptional.Some(config.MessageAttestation{TrustAnchorFile: filepath.Join(t.TempDir(), "missing.pem")})
		s, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
		require.ErrorIs(t, err, signing.ErrLoadCAFile)
		require.Nil(t, s)
	})

	t.Run("tofu without a stored anchor warns", func(t *testing.T) {
		cfg := newTestSupervisorConfig(t)
		cfg.Server.MessageAttestation = configoptional.Some(config.MessageAttestation{TOFU: configoptional.Some(config.TOFU{})})
		core, logs := observer.New(zap.InfoLevel)
		s, err := NewSupervisor(t.Context(), zap.New(core), cfg)
		require.NoError(t, err)
		require.NotNil(t, s.payloadTrustProvider)
		require.Len(t, logs.FilterMessageSnippet("OpAMP message attestation uses TOFU and no trust anchor is stored yet").All(), 1)
	})

	t.Run("trust anchor file is logged", func(t *testing.T) {
		cfg := newTestSupervisorConfig(t)
		caFile := writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), newTestCAPEM(t))
		cfg.Server.MessageAttestation = configoptional.Some(config.MessageAttestation{TrustAnchorFile: caFile})
		core, logs := observer.New(zap.InfoLevel)
		s, err := NewSupervisor(t.Context(), zap.New(core), cfg)
		require.NoError(t, err)
		require.NotNil(t, s.payloadTrustProvider)
		entries := logs.FilterMessage("OpAMP message attestation enabled").All()
		require.Len(t, entries, 1)
		require.Equal(t, caFile, entries[0].ContextMap()["trust_anchor_file"])
	})
}

// TestNewSupervisor_TOFUWarningNamesUnauthenticatedConnection checks that the
// startup warning for TOFU without a stored anchor says when the connection to
// server::endpoint does not authenticate the server, so that anyone on the
// network path can answer first.
func TestNewSupervisor_TOFUWarningNamesUnauthenticatedConnection(t *testing.T) {
	caFile := writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), newTestCAPEM(t))
	const skipVerifyReason = "server::tls::insecure_skip_verify is set, so the server certificate is not verified"
	cases := []struct {
		name     string
		endpoint string
		tls      configtls.ClientConfig
		// expectedReason is empty when the connection authenticates the server.
		expectedReason string
	}{
		{name: "ws", endpoint: "ws://localhost:1234", expectedReason: "server::endpoint uses ws, which has no TLS"},
		{name: "http", endpoint: "http://localhost:1234", expectedReason: "server::endpoint uses http, which has no TLS"},
		{name: "wss", endpoint: "wss://localhost:1234"},
		{name: "https", endpoint: "https://localhost:1234"},
		{name: "wss with insecure_skip_verify", endpoint: "wss://localhost:1234", tls: configtls.ClientConfig{InsecureSkipVerify: true}, expectedReason: skipVerifyReason},
		{name: "https with insecure_skip_verify", endpoint: "https://localhost:1234", tls: configtls.ClientConfig{InsecureSkipVerify: true}, expectedReason: skipVerifyReason},
		// configtls ignores the other TLS settings when insecure is set without
		// a CA, and opamp-go then verifies the server with the system roots.
		{name: "wss with insecure and insecure_skip_verify", endpoint: "wss://localhost:1234", tls: configtls.ClientConfig{Insecure: true, InsecureSkipVerify: true}},
		{
			name:           "wss with insecure, insecure_skip_verify and a CA",
			endpoint:       "wss://localhost:1234",
			tls:            configtls.ClientConfig{Config: configtls.Config{CAFile: caFile}, Insecure: true, InsecureSkipVerify: true},
			expectedReason: skipVerifyReason,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if strings.HasPrefix(tc.endpoint, "wss://") || strings.HasPrefix(tc.endpoint, "https://") {
				// startOpAMPClient loads this TLS config for wss and https.
				tlsConfig, err := tc.tls.LoadTLSConfig(t.Context())
				require.NoError(t, err)
				serverVerified := tlsConfig == nil || !tlsConfig.InsecureSkipVerify
				require.Equal(t, serverVerified, tc.expectedReason == "", "the case disagrees with the TLS config that the OpAMP client loads")
			}

			cfg := newTestSupervisorConfig(t)
			cfg.Server.Endpoint = tc.endpoint
			cfg.Server.TLS = tc.tls
			cfg.Server.MessageAttestation = configoptional.Some(config.MessageAttestation{TOFU: configoptional.Some(config.TOFU{})})
			core, logs := observer.New(zap.InfoLevel)
			_, err := NewSupervisor(t.Context(), zap.New(core), cfg)
			require.NoError(t, err)

			entries := logs.FilterMessageSnippet("OpAMP message attestation uses TOFU and no trust anchor is stored yet").All()
			require.Len(t, entries, 1)
			require.Equal(t, zap.WarnLevel, entries[0].Level)
			reason, hasReason := entries[0].ContextMap()["reason"]
			if tc.expectedReason == "" {
				require.False(t, hasReason, "the warning names a reason for a connection that authenticates the server")
				require.NotContains(t, entries[0].Message, "does not authenticate the server")
				return
			}
			require.Equal(t, tc.expectedReason, reason)
			require.Contains(t, entries[0].Message, "does not authenticate the server")
		})
	}
}

// newOpAMPClientTestSupervisor returns a Supervisor that startOpAMPClient can
// run on, built without NewSupervisor as many existing tests do.
func newOpAMPClientTestSupervisor(t *testing.T, cfg config.Supervisor, provider signing.PayloadTrustProvider) *Supervisor {
	t.Helper()
	agentDescription := &atomic.Value{}
	agentDescription.Store(&protobufs.AgentDescription{
		IdentifyingAttributes: []*protobufs.KeyValue{{
			Key:   "service.name",
			Value: &protobufs.AnyValue{Value: &protobufs.AnyValue_StringValue{StringValue: "test-collector"}},
		}},
	})
	meterProvider := metric.NewMeterProvider()
	t.Cleanup(func() { _ = meterProvider.Shutdown(context.WithoutCancel(t.Context())) })
	metrics, err := telemetry.NewMetrics(meterProvider)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return &Supervisor{
		metrics:              metrics,
		runCtx:               ctx,
		runCtxCancel:         cancel,
		config:               cfg,
		payloadTrustProvider: provider,
		telemetrySettings:    newNopTelemetrySettings(),
		persistentState:      &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
		agentDescription:     agentDescription,
		availableComponents:  &atomic.Value{},
	}
}

func TestStartOpAMPClient_MessageAttestationConsistency(t *testing.T) {
	caFile := writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), newTestCAPEM(t))
	attested := config.DefaultSupervisor()
	attested.Server = config.OpAMPServer{
		Endpoint:           "ws://127.0.0.1:1/v1/opamp",
		MessageAttestation: configoptional.Some(config.MessageAttestation{TrustAnchorFile: caFile}),
	}
	plain := config.DefaultSupervisor()
	plain.Server = config.OpAMPServer{Endpoint: "ws://127.0.0.1:1/v1/opamp"}
	provider, err := newPayloadTrustProvider(attested)
	require.NoError(t, err)

	t.Run("attestation configured without a provider", func(t *testing.T) {
		s := newOpAMPClientTestSupervisor(t, attested, nil)
		require.ErrorContains(t, s.startOpAMPClient(), "PayloadTrustProvider must be set")
	})

	t.Run("provider without attestation configured", func(t *testing.T) {
		s := newOpAMPClientTestSupervisor(t, plain, provider)
		require.ErrorContains(t, s.startOpAMPClient(), "RequiresPayloadTrustVerification capability is not enabled")
	})

	t.Run("attestation configured with a provider", func(t *testing.T) {
		s := newOpAMPClientTestSupervisor(t, attested, provider)
		require.NoError(t, s.startOpAMPClient())
		require.NoError(t, s.stopOpAMPClient())
	})
}

// newAttestedFallbackTestSupervisor returns a Supervisor that requires signed
// server messages and runs the startup fallback config, as after a start while
// the OpAMP server was unreachable. The reader reads its metrics.
func newAttestedFallbackTestSupervisor(t *testing.T) (*Supervisor, *metric.ManualReader) {
	t.Helper()
	reader := metric.NewManualReader()
	meterProvider := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = meterProvider.Shutdown(context.WithoutCancel(t.Context())) })
	metrics, err := telemetry.NewMetrics(meterProvider)
	require.NoError(t, err)

	s := newTestSupervisorWithStartupFallbackConfig(t, metrics)
	caFile := writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), newTestCAPEM(t))
	s.payloadTrustProvider, err = newPayloadTrustProvider(trustAnchorFileConfig(t, caFile))
	require.NoError(t, err)
	require.NoError(t, s.loadAndWriteInitialMergedConfig())
	requireFallbackMetricValue(t, reader, 1)
	return s, reader
}

func TestOnConnect_MessageAttestationKeepsStartupFallback(t *testing.T) {
	s, reader := newAttestedFallbackTestSupervisor(t)

	s.onConnect(t.Context())

	requireFallbackMetricValue(t, reader, 1)
	require.False(t, s.initialOpampConnSuccess.Load())
	require.Empty(t, s.hasNewConfig, "the agent was signaled to leave the startup fallback config")
}

func TestOnMessage_MessageAttestationStartupFallback(t *testing.T) {
	t.Run("heartbeat keeps it", func(t *testing.T) {
		s, reader := newAttestedFallbackTestSupervisor(t)

		s.onMessage(t.Context(), &types.MessageData{})

		requireFallbackMetricValue(t, reader, 1)
		require.False(t, s.initialOpampConnSuccess.Load())
		require.Empty(t, s.hasNewConfig, "the agent was signaled to leave the startup fallback config")
	})

	t.Run("verified message leaves it", func(t *testing.T) {
		s, reader := newAttestedFallbackTestSupervisor(t)

		s.onMessage(t.Context(), &types.MessageData{Flags: protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState})

		requireFallbackMetricValue(t, reader, 0)
		require.True(t, s.initialOpampConnSuccess.Load())
		require.Len(t, s.hasNewConfig, 1, "the agent was not signaled to leave the startup fallback config")
	})
}

func TestIsEmptyMessageData(t *testing.T) {
	require.True(t, isEmptyMessageData(&types.MessageData{}))

	messagesWithOneField := map[string]*types.MessageData{
		"Flags":                          {Flags: protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState},
		"RemoteConfig":                   {RemoteConfig: &protobufs.AgentRemoteConfig{}},
		"OfferedConnectionsSettingsHash": {OfferedConnectionsSettingsHash: []byte{1}},
		"OwnMetricsConnSettings":         {OwnMetricsConnSettings: &protobufs.TelemetryConnectionSettings{}},
		"OwnTracesConnSettings":          {OwnTracesConnSettings: &protobufs.TelemetryConnectionSettings{}},
		"OwnLogsConnSettings":            {OwnLogsConnSettings: &protobufs.TelemetryConnectionSettings{}},
		"OtherConnSettings":              {OtherConnSettings: map[string]*protobufs.OtherConnectionSettings{}},
		"PackagesAvailable":              {PackagesAvailable: &protobufs.PackagesAvailable{}},
		"AgentIdentification":            {AgentIdentification: &protobufs.AgentIdentification{}},
		"CustomCapabilities":             {CustomCapabilities: &protobufs.CustomCapabilities{}},
		"CustomMessage":                  {CustomMessage: &protobufs.CustomMessage{}},
	}
	for field, msg := range messagesWithOneField {
		require.False(t, isEmptyMessageData(msg), "a message that sets only %s was reported empty", field)
	}
}

func noAttestationConfig(t *testing.T) config.Supervisor {
	t.Helper()
	cfg := config.DefaultSupervisor()
	cfg.Storage = config.Storage{Directory: t.TempDir()}
	return cfg
}

// writeSavedServerState fills storageDir as an earlier run of the Supervisor
// would have: the server state files, a remote config status and
// savedVerifiedWith.
func writeSavedServerState(t *testing.T, storageDir, savedVerifiedWith string) *persistentState {
	t.Helper()
	for _, name := range serverStateFileNames {
		writeTestFile(t, filepath.Join(storageDir, name), []byte("saved "+name))
	}
	state, err := loadOrCreatePersistentState(filepath.Join(storageDir, persistentStateFileName), "", zap.NewNop())
	require.NoError(t, err)
	require.NoError(t, state.SetLastRemoteConfigStatus(&protobufs.RemoteConfigStatus{
		Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED,
		LastRemoteConfigHash: []byte("saved config"),
	}))
	require.NoError(t, state.SetServerStateVerifiedWith(savedVerifiedWith))
	return state
}

// tofuVerifiedWith returns the persistentState.ServerStateVerifiedWith of
// state verified with the TOFU anchor anchorPEM: "tofu:" and the hex SHA-256 of
// the anchor certificate.
func tofuVerifiedWith(t *testing.T, anchorPEM []byte) string {
	t.Helper()
	block, _ := pem.Decode(anchorPEM)
	require.NotNil(t, block)
	sum := sha256.Sum256(block.Bytes)
	return "tofu:" + hex.EncodeToString(sum[:])
}

// newServerStateTestSupervisor returns a Supervisor for cfg with state as its
// persistent state, built without NewSupervisor, and the logs it writes.
func newServerStateTestSupervisor(t *testing.T, cfg config.Supervisor, state *persistentState) (*Supervisor, *observer.ObservedLogs) {
	t.Helper()
	provider, err := newPayloadTrustProvider(cfg)
	require.NoError(t, err)
	core, logs := observer.New(zap.InfoLevel)
	settings := newNopTelemetrySettings()
	settings.Logger = zap.New(core)
	return &Supervisor{config: cfg, payloadTrustProvider: provider, persistentState: state, telemetrySettings: settings}, logs
}

// zipFileContents returns the content of each file in the zip archive at path.
func zipFileContents(t *testing.T, path string) map[string]string {
	t.Helper()
	archive, err := zip.OpenReader(path)
	require.NoError(t, err)
	defer archive.Close()
	contents := make(map[string]string, len(archive.File))
	for _, file := range archive.File {
		reader, err := file.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(reader)
		require.NoError(t, reader.Close())
		require.NoError(t, err)
		contents[file.Name] = string(content)
	}
	return contents
}

func TestDiscardServerStateNotVerifiedAsConfigured(t *testing.T) {
	caPEM := newTestCAPEM(t)
	caFile := writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), caPEM)
	caFileSHA256 := sha256.Sum256(caPEM)
	verifiedWithCAFile := "trust_anchor_file:" + hex.EncodeToString(caFileSHA256[:])
	storedTOFUAnchorPEM := newTestCAPEM(t)
	storedTOFUAnchorFile := writeTestFile(t, filepath.Join(t.TempDir(), "anchor.pem"), storedTOFUAnchorPEM)
	verifiedWithStoredTOFUAnchor := tofuVerifiedWith(t, storedTOFUAnchorPEM)
	verifiedWithAnotherTOFUAnchor := tofuVerifiedWith(t, newTestCAPEM(t))
	deletedAt := time.Date(2026, time.December, 22, 10, 15, 30, 0, time.UTC)

	cases := []struct {
		name              string
		cfg               config.Supervisor
		savedVerifiedWith string
		// expectedReasonSubstring is empty when the saved state must be kept.
		expectedReasonSubstring string
		expectedVerifiedWith    string
	}{
		{
			name:                    "trust anchor file over state saved without attestation",
			cfg:                     trustAnchorFileConfig(t, caFile),
			expectedReasonSubstring: "saved without message attestation",
			expectedVerifiedWith:    verifiedWithCAFile,
		},
		{
			name:                 "trust anchor file over state verified with it",
			cfg:                  trustAnchorFileConfig(t, caFile),
			savedVerifiedWith:    verifiedWithCAFile,
			expectedVerifiedWith: verifiedWithCAFile,
		},
		{
			name:                    "trust anchor file over state verified with another one",
			cfg:                     trustAnchorFileConfig(t, caFile),
			savedVerifiedWith:       "trust_anchor_file:" + strings.Repeat("0", 64),
			expectedReasonSubstring: "verified with trust_anchor_file:0000",
			expectedVerifiedWith:    verifiedWithCAFile,
		},
		{
			name:                    "trust anchor file over state verified with tofu",
			cfg:                     trustAnchorFileConfig(t, caFile),
			savedVerifiedWith:       verifiedWithStoredTOFUAnchor,
			expectedReasonSubstring: "verified with " + verifiedWithStoredTOFUAnchor + ", not with trust_anchor_file:",
			expectedVerifiedWith:    verifiedWithCAFile,
		},
		{
			name:                    "tofu over state saved without attestation",
			cfg:                     tofuConfig(t, storedTOFUAnchorFile),
			expectedReasonSubstring: "saved without message attestation",
			expectedVerifiedWith:    verifiedWithStoredTOFUAnchor,
		},
		{
			name:                 "tofu with the anchor still stored",
			cfg:                  tofuConfig(t, storedTOFUAnchorFile),
			savedVerifiedWith:    verifiedWithStoredTOFUAnchor,
			expectedVerifiedWith: verifiedWithStoredTOFUAnchor,
		},
		{
			// The anchor file was replaced, or tofu::anchor_file now names
			// another one.
			name:                    "tofu with another anchor stored",
			cfg:                     tofuConfig(t, storedTOFUAnchorFile),
			savedVerifiedWith:       verifiedWithAnotherTOFUAnchor,
			expectedReasonSubstring: "verified with " + verifiedWithAnotherTOFUAnchor + ", not with " + verifiedWithStoredTOFUAnchor,
			expectedVerifiedWith:    verifiedWithStoredTOFUAnchor,
		},
		{
			// Recording the enrolled anchor failed, so the state was saved
			// under the marker written before enrollment.
			name:                    "tofu with an anchor over state saved before it was recorded",
			cfg:                     tofuConfig(t, storedTOFUAnchorFile),
			savedVerifiedWith:       "tofu",
			expectedReasonSubstring: "verified with tofu, not with " + verifiedWithStoredTOFUAnchor,
			expectedVerifiedWith:    verifiedWithStoredTOFUAnchor,
		},
		{
			name:                    "tofu after the anchor was removed",
			cfg:                     tofuConfig(t, filepath.Join(t.TempDir(), "anchor.pem")),
			savedVerifiedWith:       verifiedWithStoredTOFUAnchor,
			expectedReasonSubstring: "verified with a TOFU trust anchor that is no longer stored",
			expectedVerifiedWith:    "tofu",
		},
		{
			name:                    "tofu without an anchor over state saved before enrollment was recorded",
			cfg:                     tofuConfig(t, filepath.Join(t.TempDir(), "anchor.pem")),
			savedVerifiedWith:       "tofu",
			expectedReasonSubstring: "verified with a TOFU trust anchor that is no longer stored",
			expectedVerifiedWith:    "tofu",
		},
		{
			name:                    "tofu without an anchor over state verified with a trust anchor file",
			cfg:                     tofuConfig(t, filepath.Join(t.TempDir(), "anchor.pem")),
			savedVerifiedWith:       verifiedWithCAFile,
			expectedReasonSubstring: "verified with " + verifiedWithCAFile + ", not with tofu",
			expectedVerifiedWith:    "tofu",
		},
		{
			name: "unset over state saved without attestation",
			cfg:  noAttestationConfig(t),
		},
		{
			name:              "unset over state verified with a trust anchor file",
			cfg:               noAttestationConfig(t),
			savedVerifiedWith: verifiedWithCAFile,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			storageDir := tc.cfg.Storage.Directory
			statePath := filepath.Join(storageDir, persistentStateFileName)
			s, logs := newServerStateTestSupervisor(t, tc.cfg, writeSavedServerState(t, storageDir, tc.savedVerifiedWith))

			require.NoError(t, s.discardServerStateNotVerifiedAsConfigured(deletedAt))

			savedState, err := loadPersistentState(statePath, zap.NewNop())
			require.NoError(t, err)
			require.Equal(t, tc.expectedVerifiedWith, savedState.ServerStateVerifiedWith)
			archivePath := deletedServerStateArchivePath(storageDir, deletedAt)
			discardLogs := logs.FilterMessageSnippet("Archived and deleted the OpAMP server state").All()
			if tc.expectedReasonSubstring == "" {
				for _, name := range serverStateFileNames {
					require.FileExists(t, filepath.Join(storageDir, name))
				}
				require.NotNil(t, savedState.GetLastRemoteConfigStatus())
				require.NoFileExists(t, archivePath)
				require.Empty(t, discardLogs)
				return
			}

			for _, name := range serverStateFileNames {
				require.NoFileExists(t, filepath.Join(storageDir, name))
			}
			require.Nil(t, savedState.GetLastRemoteConfigStatus())
			require.Nil(t, s.persistentState.GetLastRemoteConfigStatus(), "the next connection would report the deleted config")
			archivedContents := zipFileContents(t, archivePath)
			for _, name := range serverStateFileNames {
				require.Equal(t, "saved "+name, archivedContents[name])
			}
			require.Contains(t, archivedContents[persistentStateFileName], hex.EncodeToString([]byte("saved config")))
			require.Contains(t, archivedContents["reason.txt"], tc.expectedReasonSubstring)
			require.Contains(t, archivedContents["reason.txt"], "2026-12-22T10:15:30Z")
			require.Len(t, discardLogs, 1)
			require.Equal(t, zap.WarnLevel, discardLogs[0].Level)
			require.Equal(t, archivePath, discardLogs[0].ContextMap()["archive"])
			require.Contains(t, discardLogs[0].ContextMap()["reason"], tc.expectedReasonSubstring)
		})
	}
}

func TestDiscardServerStateNotVerifiedAsConfigured_NothingSaved(t *testing.T) {
	cfg := trustAnchorFileConfig(t, writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), newTestCAPEM(t)))
	state, err := loadOrCreatePersistentState(filepath.Join(cfg.Storage.Directory, persistentStateFileName), "", zap.NewNop())
	require.NoError(t, err)
	s, logs := newServerStateTestSupervisor(t, cfg, state)
	now := time.Now()

	require.NoError(t, s.discardServerStateNotVerifiedAsConfigured(now))

	require.NoFileExists(t, deletedServerStateArchivePath(cfg.Storage.Directory, now))
	require.Zero(t, logs.Len())
	require.True(t, strings.HasPrefix(s.persistentState.ServerStateVerifiedWith, "trust_anchor_file:"))
}

// TestDiscardServerStateNotVerifiedAsConfigured_StatusWithoutFiles checks a
// remote config status saved without the server state files, as a failure
// between deleting the files and clearing the status leaves it.
func TestDiscardServerStateNotVerifiedAsConfigured_StatusWithoutFiles(t *testing.T) {
	caFile := writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), newTestCAPEM(t))
	cfg := trustAnchorFileConfig(t, caFile)
	storageDir := cfg.Storage.Directory
	state := writeSavedServerState(t, storageDir, "")
	for _, name := range serverStateFileNames {
		require.NoError(t, os.Remove(filepath.Join(storageDir, name)))
	}
	s, logs := newServerStateTestSupervisor(t, cfg, state)
	deletedAt := time.Now()

	require.NoError(t, s.discardServerStateNotVerifiedAsConfigured(deletedAt))

	savedState, err := loadPersistentState(filepath.Join(storageDir, persistentStateFileName), zap.NewNop())
	require.NoError(t, err)
	require.Nil(t, savedState.GetLastRemoteConfigStatus())
	require.Nil(t, s.persistentState.GetLastRemoteConfigStatus(), "the next connection would report the deleted config")
	archivedContents := zipFileContents(t, deletedServerStateArchivePath(storageDir, deletedAt))
	require.Contains(t, archivedContents[persistentStateFileName], hex.EncodeToString([]byte("saved config")))
	require.Contains(t, archivedContents["reason.txt"], "Deleted files: none")
	require.Contains(t, archivedContents["reason.txt"], persistentStateFileName+" is a copy taken before last_remote_config_status was cleared")
	require.Contains(t, archivedContents["reason.txt"], "Trust anchor file: "+caFile+" (server::message_attestation::trust_anchor_file)")
	require.Len(t, logs.FilterMessageSnippet("Archived and deleted the OpAMP server state").All(), 1)
}

// TestDiscardServerStateNotVerifiedAsConfigured_FilesWithoutStatus checks
// reason.txt for server state files saved without a remote config status: it
// does not mention a status and names the TOFU anchor file.
func TestDiscardServerStateNotVerifiedAsConfigured_FilesWithoutStatus(t *testing.T) {
	tofuAnchorFile := writeTestFile(t, filepath.Join(t.TempDir(), "anchor.pem"), newTestCAPEM(t))
	cfg := tofuConfig(t, tofuAnchorFile)
	storageDir := cfg.Storage.Directory
	state := writeSavedServerState(t, storageDir, "")
	require.NoError(t, state.DiscardLastRemoteConfigStatus())
	s, _ := newServerStateTestSupervisor(t, cfg, state)
	deletedAt := time.Now()

	require.NoError(t, s.discardServerStateNotVerifiedAsConfigured(deletedAt))

	reasonText := zipFileContents(t, deletedServerStateArchivePath(storageDir, deletedAt))["reason.txt"]
	require.Contains(t, reasonText, "Deleted files: "+strings.Join(serverStateFileNames, ", "))
	require.NotContains(t, reasonText, "last_remote_config_status")
	require.Contains(t, reasonText, "Trust anchor file: "+tofuAnchorFile+" (server::message_attestation::tofu)")
}

// TestDiscardServerStateNotVerifiedAsConfigured_KeepsStateWhenArchiveFails
// checks that no server state is deleted unless its archive was written.
func TestDiscardServerStateNotVerifiedAsConfigured_KeepsStateWhenArchiveFails(t *testing.T) {
	cfg := trustAnchorFileConfig(t, writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), newTestCAPEM(t)))
	storageDir := cfg.Storage.Directory
	s, _ := newServerStateTestSupervisor(t, cfg, writeSavedServerState(t, storageDir, ""))
	now := time.Now()
	// A directory where the archive goes makes writing the archive fail.
	require.NoError(t, os.MkdirAll(filepath.Join(deletedServerStateArchivePath(storageDir, now), "blocker"), 0o700))

	err := s.discardServerStateNotVerifiedAsConfigured(now)

	require.ErrorContains(t, err, "archive")
	for _, name := range serverStateFileNames {
		require.FileExists(t, filepath.Join(storageDir, name))
	}
	savedState, err := loadPersistentState(filepath.Join(storageDir, persistentStateFileName), zap.NewNop())
	require.NoError(t, err)
	require.NotNil(t, savedState.GetLastRemoteConfigStatus())
	require.Empty(t, savedState.ServerStateVerifiedWith)
	leftoverTempFiles, err := filepath.Glob(filepath.Join(storageDir, ".deleted_server_state_*"))
	require.NoError(t, err)
	require.Empty(t, leftoverTempFiles)
}

func TestDiscardServerStateNotVerifiedAsConfigured_UnsupportedProvider(t *testing.T) {
	cfg := trustAnchorFileConfig(t, writeTestFile(t, filepath.Join(t.TempDir(), "ca.pem"), newTestCAPEM(t)))
	s, _ := newServerStateTestSupervisor(t, cfg, writeSavedServerState(t, cfg.Storage.Directory, ""))
	verifier, err := signing.VerifierFromPEM(newTestCAPEM(t))
	require.NoError(t, err)
	s.payloadTrustProvider = signing.FixedAnchor(verifier)

	require.ErrorContains(t, s.discardServerStateNotVerifiedAsConfigured(time.Now()), "unsupported payload trust provider")
	for _, name := range serverStateFileNames {
		require.FileExists(t, filepath.Join(cfg.Storage.Directory, name))
	}
}

// TestTOFUTrustProvider_EnrollRecordsAnchorThatVerifiesServerState checks that
// after discardServerStateNotVerifiedAsConfigured, enrolling a TOFU anchor
// saves the marker of the anchor in use, so state saved from then on is kept
// only while that anchor is stored.
func TestTOFUTrustProvider_EnrollRecordsAnchorThatVerifiesServerState(t *testing.T) {
	// startWithoutAnchor returns a Supervisor whose saved state was discarded at
	// startup with no TOFU anchor stored, and its TOFU provider.
	startWithoutAnchor := func(t *testing.T) (*Supervisor, *tofuTrustProvider, string) {
		t.Helper()
		anchorFile := filepath.Join(t.TempDir(), "anchor.pem")
		cfg := tofuConfig(t, anchorFile)
		state, err := loadOrCreatePersistentState(filepath.Join(cfg.Storage.Directory, persistentStateFileName), "", zap.NewNop())
		require.NoError(t, err)
		s, _ := newServerStateTestSupervisor(t, cfg, state)
		require.NoError(t, s.discardServerStateNotVerifiedAsConfigured(time.Now()))
		require.Equal(t, "tofu", s.persistentState.ServerStateVerifiedWith)
		return s, s.payloadTrustProvider.(*tofuTrustProvider), anchorFile
	}
	savedVerifiedWith := func(t *testing.T, s *Supervisor) string {
		t.Helper()
		savedState, err := loadPersistentState(s.persistentStateFilePath(), zap.NewNop())
		require.NoError(t, err)
		return savedState.ServerStateVerifiedWith
	}

	t.Run("offered anchor", func(t *testing.T) {
		s, tofu, _ := startWithoutAnchor(t)
		offeredPEM := newTestCAPEM(t)

		_, err := tofu.Enroll(offeredPEM)
		require.NoError(t, err)

		require.Equal(t, tofuVerifiedWith(t, offeredPEM), savedVerifiedWith(t, s))
		verifiedWith, err := s.configuredVerifiedWith()
		require.NoError(t, err)
		require.Equal(t, tofuVerifiedWith(t, offeredPEM), verifiedWith)
	})

	t.Run("anchor stored by another writer", func(t *testing.T) {
		s, tofu, anchorFile := startWithoutAnchor(t)
		storedPEM := newTestCAPEM(t)
		writeTestFile(t, anchorFile, storedPEM)

		_, err := tofu.Enroll(newTestCAPEM(t))
		require.NoError(t, err)

		require.Equal(t, tofuVerifiedWith(t, storedPEM), savedVerifiedWith(t, s))
	})

	t.Run("saving the marker fails", func(t *testing.T) {
		s, tofu, _ := startWithoutAnchor(t)
		core, logs := observer.New(zap.InfoLevel)
		tofu.logger = zap.New(core)
		statePath := s.persistentStateFilePath()
		// A directory in place of the state file makes writing it fail.
		require.NoError(t, os.Remove(statePath))
		require.NoError(t, os.Mkdir(statePath, 0o700))

		verifier, err := tofu.Enroll(newTestCAPEM(t))

		require.NoError(t, err, "the enrolled anchor was not used")
		require.NotNil(t, verifier)
		entries := logs.FilterMessageSnippet("Could not save which message attestation verifies the OpAMP server state").All()
		require.Len(t, entries, 1)
		require.Equal(t, zap.ErrorLevel, entries[0].Level)
	})
}
