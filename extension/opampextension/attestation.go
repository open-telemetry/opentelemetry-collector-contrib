// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opampextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/opampextension"

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/open-telemetry/opamp-go/signing"
	"go.uber.org/zap"
)

// newPayloadTrustProvider builds the verifier for OpAMP server messages from
// server::message_attestation, or returns nil when attestation is not
// configured. An unusable anchor file fails here, when the extension starts.
func newPayloadTrustProvider(server *OpAMPServer, logger *zap.Logger) (signing.PayloadTrustProvider, error) {
	attestation := server.MessageAttestation.Get()
	if attestation == nil {
		return nil, nil
	}
	// The Collector validates the config first; a caller that creates the
	// extension directly may not.
	if err := attestation.Validate(); err != nil {
		return nil, fmt.Errorf("server::message_attestation: %w", err)
	}
	if tofu := attestation.TOFU.Get(); tofu != nil {
		if err := tofu.Validate(); err != nil {
			return nil, fmt.Errorf("server::message_attestation: %w", err)
		}
	}

	if attestation.TrustAnchorFile != "" {
		verifier, err := signing.VerifierFromFile(attestation.TrustAnchorFile)
		if err != nil {
			return nil, fmt.Errorf("server::message_attestation::trust_anchor_file %q: %w", attestation.TrustAnchorFile, err)
		}
		logger.Info("OpAMP message attestation enabled",
			zap.String("mode", "trust_anchor_file"), zap.String("trust_anchor_file", attestation.TrustAnchorFile))
		return signing.FixedAnchor(verifier), nil
	}

	anchorFile := attestation.TOFU.Get().AnchorFile
	// opamp-go writes the anchor through a temporary file in the same directory,
	// so a missing directory would only fail at enrollment.
	anchorDir := filepath.Dir(anchorFile)
	if info, err := os.Stat(anchorDir); err != nil {
		return nil, fmt.Errorf("server::message_attestation::tofu::anchor_file %q: directory: %w", anchorFile, err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("server::message_attestation::tofu::anchor_file %q: %q is not a directory", anchorFile, anchorDir)
	}
	store := signing.NewFileTOFUStore(anchorFile)
	opampGoProvider, ok := signing.TOFUAnchor(store).(tofuEnrollingProvider)
	if !ok {
		return nil, errors.New("opamp-go TOFU provider does not support enrollment")
	}
	provider := &tofuTrustProvider{tofuEnrollingProvider: opampGoProvider, store: store, anchorFile: anchorFile, logger: logger}
	// opamp-go also reads the stored anchor when the client starts; reading it
	// here first makes an empty or damaged file fail with the setting's name.
	verifier, err := provider.Verifier()
	if err != nil {
		return nil, fmt.Errorf("server::message_attestation::tofu::anchor_file %q: %w", anchorFile, err)
	}
	switch reason := unauthenticatedServerReason(server); {
	case verifier != nil:
		logger.Info("OpAMP message attestation enabled", zap.String("mode", "tofu"), zap.String("anchor_file", anchorFile))
	case reason != "":
		logger.Warn("OpAMP message attestation uses TOFU and no trust anchor is stored yet, over a connection that does not authenticate the server: anyone on the network path can answer first and be trusted",
			zap.String("anchor_file", anchorFile), zap.String("reason", reason))
	default:
		logger.Warn("OpAMP message attestation uses TOFU and no trust anchor is stored yet: the first server to answer will be trusted",
			zap.String("anchor_file", anchorFile))
	}
	return provider, nil
}

// unauthenticatedServerReason returns why the connection to the OpAMP server
// does not authenticate the server, or "" when it does.
func unauthenticatedServerReason(server *OpAMPServer) string {
	endpoint, err := url.Parse(server.GetEndpoint())
	if err != nil {
		return ""
	}
	if endpoint.Scheme == "ws" || endpoint.Scheme == "http" {
		return "the server endpoint uses " + endpoint.Scheme + ", which has no TLS"
	}
	// GetTLSConfig loads the tls settings for wss and https. LoadTLSConfig
	// returns no config when insecure is set without a CA, and opamp-go then
	// verifies the server with the system roots.
	tlsSettings := server.getTLS()
	hasCA := tlsSettings.CAFile != "" || len(tlsSettings.CAPem) != 0
	if tlsSettings.InsecureSkipVerify && (!tlsSettings.Insecure || hasCA) {
		return "tls::insecure_skip_verify is set, so the server certificate is not verified"
	}
	return ""
}

// tofuEnrollingProvider is what the opamp-go TOFU provider implements: it
// reads the stored anchor and enrolls a new one.
type tofuEnrollingProvider interface {
	signing.PayloadTrustProvider
	signing.TOFUEnroller
}

// tofuTrustProvider wraps the opamp-go TOFU provider to log which anchor an
// enrollment left stored, so an operator can compare it with the expected one.
type tofuTrustProvider struct {
	tofuEnrollingProvider
	store      *signing.FileTOFUStore
	anchorFile string
	logger     *zap.Logger
}

// Enroll stores the anchor the server offered, unless one is already stored,
// and logs the anchor that the returned verifier trusts.
func (p *tofuTrustProvider) Enroll(anchorPEM []byte) (signing.Verifier, error) {
	verifier, err := p.tofuEnrollingProvider.Enroll(anchorPEM)
	if err != nil {
		return nil, err
	}
	// The store is write-once, so the file holds the anchor opamp-go built the
	// verifier from.
	storedPEM, err := p.store.Load()
	if err != nil {
		p.logger.Warn("Could not read the OpAMP payload trust anchor stored by TOFU", zap.String("anchor_file", p.anchorFile), zap.Error(err))
		return verifier, nil
	}
	storedFingerprint := anchorFingerprint(storedPEM)
	if offeredFingerprint := anchorFingerprint(anchorPEM); offeredFingerprint != storedFingerprint {
		p.logger.Warn("Kept the OpAMP payload trust anchor already stored; the server offered a different one (TOFU)",
			zap.String("anchor_file", p.anchorFile),
			zap.String("anchor_sha256", storedFingerprint),
			zap.String("offered_anchor_sha256", offeredFingerprint))
		return verifier, nil
	}
	p.logger.Info("Stored the OpAMP payload trust anchor offered by the server (TOFU)",
		zap.String("anchor_file", p.anchorFile),
		zap.String("anchor_sha256", storedFingerprint))
	return verifier, nil
}

// anchorFingerprint returns the hex SHA-256 of the anchor certificate, so an
// operator can compare the enrolled anchor with the expected one.
func anchorFingerprint(anchorPEM []byte) string {
	block, _ := pem.Decode(anchorPEM)
	if block == nil {
		return ""
	}
	sum := sha256.Sum256(block.Bytes)
	return hex.EncodeToString(sum[:])
}

// advertisedCapabilities returns the capabilities the extension reports to the
// OpAMP server: the configured ones, plus RequiresPayloadTrustVerification when
// server::message_attestation is set. opamp-go fails Start unless that flag and
// StartSettings.PayloadTrustProvider are set together.
func (o *opampAgent) advertisedCapabilities() protobufs.AgentCapabilities {
	capabilities := o.capabilities.toAgentCapabilities()
	if o.cfg.Server.MessageAttestation.HasValue() {
		capabilities |= protobufs.AgentCapabilities_AgentCapabilities_RequiresPayloadTrustVerification
	}
	return capabilities
}
