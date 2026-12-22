// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/open-telemetry/opamp-go/client/types"
	"github.com/open-telemetry/opamp-go/signing"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
)

// tofuAnchorFileName is the file under storage::directory that holds the TOFU
// trust anchor when server::message_attestation::tofu::anchor_file is empty.
const tofuAnchorFileName = "payload_trust_anchor.pem"

// newPayloadTrustProvider builds the verifier for OpAMP server messages from
// server::message_attestation, or returns nil when attestation is not
// configured. An unusable anchor file fails here, before the Collector runs.
func newPayloadTrustProvider(cfg config.Supervisor) (signing.PayloadTrustProvider, error) {
	attestation := cfg.Server.MessageAttestation.Get()
	if attestation == nil {
		return nil, nil
	}

	if attestation.TrustAnchorFile != "" {
		verifier, err := signing.VerifierFromFile(attestation.TrustAnchorFile)
		if err != nil {
			return nil, fmt.Errorf("server::message_attestation::trust_anchor_file %q: %w", attestation.TrustAnchorFile, err)
		}
		return signing.FixedAnchor(verifier), nil
	}

	anchorFile := attestation.TOFU.Get().AnchorFile
	if anchorFile == "" {
		anchorFile = filepath.Join(cfg.Storage.Directory, tofuAnchorFileName)
	}
	// opamp-go writes the anchor through a temporary file in the same directory,
	// so a missing directory would only fail at enrollment.
	anchorDir := filepath.Dir(anchorFile)
	if info, err := os.Stat(anchorDir); err != nil {
		return nil, fmt.Errorf("server::message_attestation::tofu::anchor_file %q: directory: %w", anchorFile, err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("server::message_attestation::tofu::anchor_file %q: %q is not a directory", anchorFile, anchorDir)
	}

	store := &anchorFileStore{FileTOFUStore: signing.NewFileTOFUStore(anchorFile)}
	anchor, ok := signing.TOFUAnchor(store).(tofuAnchor)
	if !ok {
		return nil, errors.New("opamp-go TOFU provider does not support enrollment")
	}
	provider := &tofuTrustProvider{anchor: anchor, store: store, anchorFile: anchorFile}
	// Read a stored anchor now, so an empty or damaged file fails startup.
	if _, err := provider.Verifier(); err != nil {
		return nil, fmt.Errorf("server::message_attestation::tofu::anchor_file %q: %w", anchorFile, err)
	}
	return provider, nil
}

// tofuAnchor is the opamp-go TOFU provider: it reads the stored anchor and
// enrolls a new one.
type tofuAnchor interface {
	signing.PayloadTrustProvider
	signing.TOFUEnroller
}

// anchorFileStore is the opamp-go store of the TOFU anchor file. It keeps the
// anchor it loaded last: opamp-go enrolls by saving the offered anchor, a no-op
// when an anchor is already stored, and then builds the verifier from the
// anchor it loads back.
type anchorFileStore struct {
	*signing.FileTOFUStore
	// lastLoadedAnchor is guarded by tofuTrustProvider.mu.
	lastLoadedAnchor []byte
}

func (s *anchorFileStore) Load() ([]byte, error) {
	anchorPEM, err := s.FileTOFUStore.Load()
	s.lastLoadedAnchor = anchorPEM
	return anchorPEM, err
}

// tofuTrustProvider wraps the opamp-go TOFU provider. Once an anchor is stored
// it keeps the verifier in memory, so a later OpAMP client start neither
// re-reads the file nor enrolls again if the file was removed, and it logs the
// enrollment.
type tofuTrustProvider struct {
	anchor     tofuAnchor
	store      *anchorFileStore
	anchorFile string
	// logger is set by NewSupervisor before any OpAMP client starts.
	logger *zap.Logger

	// mu serializes the calls into anchor, so store.lastLoadedAnchor belongs
	// to the current call, and guards verifier.
	mu       sync.Mutex
	verifier signing.Verifier
}

var _ tofuAnchor = (*tofuTrustProvider)(nil)

func (p *tofuTrustProvider) Verifier() (signing.Verifier, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.verifier != nil {
		return p.verifier, nil
	}
	verifier, err := p.anchor.Verifier()
	if err != nil {
		return nil, err
	}
	p.verifier = verifier
	return verifier, nil
}

func (p *tofuTrustProvider) Enroll(anchorPEM []byte) (signing.Verifier, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	verifier, err := p.anchor.Enroll(anchorPEM)
	if err != nil {
		return nil, err
	}
	p.verifier = verifier
	p.logEnrollment(anchorPEM, p.store.lastLoadedAnchor)
	return verifier, nil
}

// logEnrollment logs the anchor that the enrolled verifier trusts: the one the
// server offered, or one that another process stored first.
func (p *tofuTrustProvider) logEnrollment(offeredPEM, storedPEM []byte) {
	if p.logger == nil {
		return
	}
	storedFingerprint := anchorFingerprint(storedPEM)
	if offeredFingerprint := anchorFingerprint(offeredPEM); offeredFingerprint != storedFingerprint {
		p.logger.Warn("Kept the OpAMP payload trust anchor already stored; the server offered a different one (TOFU)",
			zap.String("anchor_file", p.anchorFile),
			zap.String("anchor_sha256", storedFingerprint),
			zap.String("offered_anchor_sha256", offeredFingerprint))
		return
	}
	p.logger.Info("Stored the OpAMP payload trust anchor offered by the server (TOFU)",
		zap.String("anchor_file", p.anchorFile),
		zap.String("anchor_sha256", storedFingerprint))
}

// hasStoredAnchor reports whether a trust anchor is already in use.
func (p *tofuTrustProvider) hasStoredAnchor() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.verifier != nil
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

// logMessageAttestation reports at startup how server messages are verified.
func (s *Supervisor) logMessageAttestation() {
	logger := s.telemetrySettings.Logger
	switch provider := s.payloadTrustProvider.(type) {
	case nil:
		return
	case *tofuTrustProvider:
		provider.logger = logger
		if !provider.hasStoredAnchor() {
			logger.Warn("OpAMP message attestation uses TOFU and no trust anchor is stored yet: the first server to answer will be trusted",
				zap.String("anchor_file", provider.anchorFile))
			return
		}
		logger.Info("OpAMP message attestation enabled", zap.String("mode", "tofu"), zap.String("anchor_file", provider.anchorFile))
	default:
		logger.Info("OpAMP message attestation enabled", zap.String("mode", "trust_anchor_file"),
			zap.String("trust_anchor_file", s.config.Server.MessageAttestation.Get().TrustAnchorFile))
	}
}

// isEmptyMessageData reports whether msg sets no field, as for a heartbeat.
// PackageSyncer is not checked: it is set only with PackagesAvailable. A field
// missing here only delays leaving the startup fallback config.
func isEmptyMessageData(msg *types.MessageData) bool {
	return msg.Flags == 0 &&
		msg.RemoteConfig == nil &&
		msg.OfferedConnectionsSettingsHash == nil &&
		msg.OwnMetricsConnSettings == nil &&
		msg.OwnTracesConnSettings == nil &&
		msg.OwnLogsConnSettings == nil &&
		msg.OtherConnSettings == nil &&
		msg.PackagesAvailable == nil &&
		msg.AgentIdentification == nil &&
		msg.CustomCapabilities == nil &&
		msg.CustomMessage == nil
}
