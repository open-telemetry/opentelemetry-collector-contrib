// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/open-telemetry/opamp-go/client/types"
	"github.com/open-telemetry/opamp-go/signing"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
)

// tofuAnchorFileName is the file under storage::directory that holds the TOFU
// trust anchor when server::message_attestation::tofu::anchor_file is empty.
const tofuAnchorFileName = "payload_trust_anchor.pem"

const (
	// tofuVerifiedWithPrefix starts persistentState.ServerStateVerifiedWith of
	// state verified with a TOFU anchor; the anchor fingerprint follows it.
	tofuVerifiedWithPrefix = "tofu:"
	// tofuVerifiedWithoutAnchor is persistentState.ServerStateVerifiedWith
	// while TOFU has no anchor stored yet.
	tofuVerifiedWithoutAnchor = "tofu"
)

// newPayloadTrustProvider builds the verifier for OpAMP server messages from
// server::message_attestation, or returns nil when attestation is not
// configured. An unusable anchor file fails here, before the Collector runs.
func newPayloadTrustProvider(cfg config.Supervisor) (signing.PayloadTrustProvider, error) {
	attestation := cfg.Server.MessageAttestation.Get()
	if attestation == nil {
		return nil, nil
	}

	if attestation.TrustAnchorFile != "" {
		// Build the verifier from the bytes that are hashed, so the hash names
		// the anchors in use.
		anchorPEM, err := os.ReadFile(attestation.TrustAnchorFile)
		if err != nil {
			return nil, fmt.Errorf("server::message_attestation::trust_anchor_file %q: %w: %w", attestation.TrustAnchorFile, signing.ErrLoadCAFile, err)
		}
		verifier, err := signing.VerifierFromPEM(anchorPEM)
		if err != nil {
			return nil, fmt.Errorf("server::message_attestation::trust_anchor_file %q: %w", attestation.TrustAnchorFile, err)
		}
		fileSHA256 := sha256.Sum256(anchorPEM)
		return &trustAnchorFileProvider{
			PayloadTrustProvider: signing.FixedAnchor(verifier),
			fileSHA256:           hex.EncodeToString(fileSHA256[:]),
		}, nil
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

// trustAnchorFileProvider wraps the opamp-go fixed anchor provider for
// server::message_attestation::trust_anchor_file.
type trustAnchorFileProvider struct {
	signing.PayloadTrustProvider
	// fileSHA256 is the hex SHA-256 of the whole file the verifier was built from.
	fileSHA256 string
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
// re-reads the file nor enrolls again if the file was removed. It logs the
// enrollment and records which anchor verifies the server state saved after it.
type tofuTrustProvider struct {
	anchor     tofuAnchor
	store      *anchorFileStore
	anchorFile string
	// logger is set by NewSupervisor before any OpAMP client starts.
	logger *zap.Logger

	// mu serializes the calls into anchor, so store.lastLoadedAnchor belongs
	// to the current call, and guards the fields below.
	mu       sync.Mutex
	verifier signing.Verifier
	// anchorInUse is the anchor that verifier trusts.
	anchorInUse []byte
	// saveVerifiedWith saves the marker of an enrolled anchor as the one that
	// verifies the server state saved from now on. It is set at Supervisor
	// start, before any OpAMP client starts.
	saveVerifiedWith func(verifiedWith string) error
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
	if verifier != nil {
		p.verifier = verifier
		p.anchorInUse = p.store.lastLoadedAnchor
	}
	return verifier, nil
}

// Enroll stores the anchor the server offered, unless one is already stored.
// opamp-go calls it before it passes the message to the Supervisor, so the
// marker is saved before any server state from that message.
func (p *tofuTrustProvider) Enroll(anchorPEM []byte) (signing.Verifier, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	verifier, err := p.anchor.Enroll(anchorPEM)
	if err != nil {
		return nil, err
	}
	p.verifier = verifier
	p.anchorInUse = p.store.lastLoadedAnchor
	p.logEnrollment(anchorPEM, p.anchorInUse)
	if p.saveVerifiedWith == nil {
		return verifier, nil
	}
	// The anchor is already stored, so failing here would not undo it. Unless a
	// later write of the persistent state saves the marker, the next start
	// discards the server state saved under the previous one.
	if err := p.saveVerifiedWith(p.verifiedWithLocked()); err != nil && p.logger != nil {
		p.logger.Error("Could not save which message attestation verifies the OpAMP server state; unless it is saved later, the next start discards the server state saved until then",
			zap.String("anchor_file", p.anchorFile), zap.Error(err))
	}
	return verifier, nil
}

// verifiedWith returns the marker of the anchor in use as
// persistentState.ServerStateVerifiedWith stores it.
func (p *tofuTrustProvider) verifiedWith() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.verifiedWithLocked()
}

func (p *tofuTrustProvider) verifiedWithLocked() string {
	if p.anchorInUse == nil {
		return tofuVerifiedWithoutAnchor
	}
	return tofuVerifiedWithPrefix + anchorFingerprint(p.anchorInUse)
}

// setSaveVerifiedWith sets the function that saves the marker of an anchor
// enrolled from now on.
func (p *tofuTrustProvider) setSaveVerifiedWith(saveVerifiedWith func(verifiedWith string) error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.saveVerifiedWith = saveVerifiedWith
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
			if reason := s.unauthenticatedServerReason(); reason != "" {
				logger.Warn("OpAMP message attestation uses TOFU and no trust anchor is stored yet, over a connection that does not authenticate the server: anyone on the network path can answer first and be trusted",
					zap.String("anchor_file", provider.anchorFile),
					zap.String("reason", reason))
				return
			}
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

// unauthenticatedServerReason returns why the OpAMP client connection to
// server::endpoint does not authenticate the server, or "" when it does.
func (s *Supervisor) unauthenticatedServerReason() string {
	endpoint, err := url.Parse(s.config.Server.Endpoint)
	if err != nil {
		return ""
	}
	if endpoint.Scheme == "ws" || endpoint.Scheme == "http" {
		return "server::endpoint uses " + endpoint.Scheme + ", which has no TLS"
	}
	// startOpAMPClient loads server::tls for wss and https. LoadTLSConfig
	// returns no config when insecure is set without a CA, and opamp-go then
	// verifies the server with the system roots.
	tlsSettings := s.config.Server.TLS
	hasCA := tlsSettings.CAFile != "" || len(tlsSettings.CAPem) != 0
	if tlsSettings.InsecureSkipVerify && (!tlsSettings.Insecure || hasCA) {
		return "server::tls::insecure_skip_verify is set, so the server certificate is not verified"
	}
	return ""
}

// serverStateFileNames are the files under storage::directory that hold what
// the OpAMP server sent. The Supervisor applies them at startup without
// waiting for the server.
var serverStateFileNames = []string{lastRecvRemoteConfigFile, lastWorkingRemoteConfigFile, lastRecvOwnTelemetryConfigFile}

// deletedServerStateArchivePath returns where archiveAndDeleteServerState
// writes the archive of the server state it deletes at deletedAt.
func deletedServerStateArchivePath(storageDir string, deletedAt time.Time) string {
	return filepath.Join(storageDir, "deleted_server_state_"+deletedAt.UTC().Format("20060102T150405.000000000Z")+".zip")
}

// configuredVerifiedWith returns server::message_attestation as
// persistentState.ServerStateVerifiedWith stores it, or "" when it is not set.
func (s *Supervisor) configuredVerifiedWith() (string, error) {
	switch provider := s.payloadTrustProvider.(type) {
	case nil:
		return "", nil
	case *tofuTrustProvider:
		return provider.verifiedWith(), nil
	case *trustAnchorFileProvider:
		return "trust_anchor_file:" + provider.fileSHA256, nil
	default:
		return "", fmt.Errorf("server::message_attestation: unsupported payload trust provider %T", provider)
	}
}

// discardServerStateNotVerifiedAsConfigured archives and deletes the saved
// server state that server::message_attestation did not verify, so the
// Supervisor neither applies nor reports a remote config it cannot trust. It
// then records the configured attestation as the one that verifies the state
// saved from now on, and with TOFU, has a later enrollment record its anchor.
// It must run before the OpAMP client starts.
func (s *Supervisor) discardServerStateNotVerifiedAsConfigured(deletedAt time.Time) error {
	configuredVerifiedWith, err := s.configuredVerifiedWith()
	if err != nil {
		return err
	}
	savedVerifiedWith := s.persistentState.ServerStateVerifiedWith
	tofuProvider, isTOFU := s.payloadTrustProvider.(*tofuTrustProvider)
	savedVerifiedWithTOFU := savedVerifiedWith == tofuVerifiedWithoutAnchor || strings.HasPrefix(savedVerifiedWith, tofuVerifiedWithPrefix)
	var reason string
	switch {
	case configuredVerifiedWith == "":
		// Without message attestation the saved state is used as before.
	case savedVerifiedWith == "":
		reason = "saved without message attestation"
	case isTOFU && !tofuProvider.hasStoredAnchor() && savedVerifiedWithTOFU:
		reason = "verified with a TOFU trust anchor that is no longer stored"
	case savedVerifiedWith != configuredVerifiedWith:
		reason = fmt.Sprintf("verified with %s, not with %s", savedVerifiedWith, configuredVerifiedWith)
	}
	if reason != "" {
		if err := s.archiveAndDeleteServerState(reason, deletedAt); err != nil {
			return err
		}
	}
	if savedVerifiedWith != configuredVerifiedWith {
		if err := s.persistentState.SetServerStateVerifiedWith(configuredVerifiedWith); err != nil {
			return fmt.Errorf("could not save which message attestation verifies the OpAMP server state: %w", err)
		}
	}
	if isTOFU {
		tofuProvider.setSaveVerifiedWith(s.persistentState.SetServerStateVerifiedWith)
	}
	return nil
}

// archiveAndDeleteServerState writes the server state files and a copy of the
// persistent state to an archive in storage::directory, then deletes the files
// and the saved remote config status. Nothing is deleted unless the archive was
// written.
func (s *Supervisor) archiveAndDeleteServerState(reason string, deletedAt time.Time) error {
	storageDir := s.config.Storage.Directory
	var savedFileNames []string
	for _, name := range serverStateFileNames {
		_, err := os.Stat(filepath.Join(storageDir, name))
		switch {
		case err == nil:
			savedFileNames = append(savedFileNames, name)
		case !errors.Is(err, os.ErrNotExist):
			return fmt.Errorf("could not check the OpAMP server state file %q: %w", name, err)
		}
	}
	if len(savedFileNames) == 0 && s.persistentState.LastRemoteConfigStatus == nil {
		return nil
	}

	archivePath := deletedServerStateArchivePath(storageDir, deletedAt)
	if err := s.writeServerStateArchive(archivePath, savedFileNames, reason, deletedAt); err != nil {
		return fmt.Errorf("could not archive the OpAMP server state before deleting it: %w", err)
	}
	for _, name := range savedFileNames {
		if err := os.Remove(filepath.Join(storageDir, name)); err != nil {
			return fmt.Errorf("could not delete the OpAMP server state archived to %q: %w", archivePath, err)
		}
	}
	if err := s.persistentState.DiscardLastRemoteConfigStatus(); err != nil {
		return fmt.Errorf("could not delete the remote config status archived to %q: %w", archivePath, err)
	}
	s.telemetrySettings.Logger.Warn("Archived and deleted the OpAMP server state that the configured message attestation did not verify",
		zap.String("reason", reason),
		zap.String("archive", archivePath),
		zap.Strings("deleted_files", savedFileNames))
	return nil
}

// writeServerStateArchive writes the archive of writeServerStateZip to
// archivePath. It writes a temporary file and renames it, so archivePath holds
// a complete archive or nothing.
func (s *Supervisor) writeServerStateArchive(archivePath string, fileNames []string, reason string, deletedAt time.Time) error {
	tempFile, err := os.CreateTemp(s.config.Storage.Directory, ".deleted_server_state_*.tmp")
	if err != nil {
		return err
	}
	writeErr := s.writeServerStateZip(tempFile, fileNames, reason, deletedAt)
	if writeErr == nil {
		writeErr = tempFile.Sync()
	}
	err = errors.Join(writeErr, tempFile.Close())
	if err == nil {
		err = os.Rename(tempFile.Name(), archivePath)
	}
	if err != nil {
		_ = os.Remove(tempFile.Name())
	}
	return err
}

// writeServerStateZip writes to w a zip archive of the named files in
// storage::directory, the persistent state file and reason.txt.
func (s *Supervisor) writeServerStateZip(w io.Writer, fileNames []string, reason string, deletedAt time.Time) error {
	zipWriter := zip.NewWriter(w)
	for _, name := range fileNames {
		if err := addFileToZip(zipWriter, filepath.Join(s.config.Storage.Directory, name), name); err != nil {
			return err
		}
	}
	if err := addFileToZip(zipWriter, s.persistentStateFilePath(), persistentStateFileName); err != nil {
		return err
	}
	deletedFileList := strings.Join(fileNames, ", ")
	if deletedFileList == "" {
		deletedFileList = "none"
	}
	anchorFile, anchorFileSetting := s.configuredAnchorFile()
	reasonLines := []string{
		"Deleted at: " + deletedAt.UTC().Format(time.RFC3339),
		"Deleted files: " + deletedFileList,
		"Reason: server::message_attestation is set, and the OpAMP server state was " + reason + ".",
		"Trust anchor file: " + anchorFile + " (" + anchorFileSetting + ")",
	}
	if s.persistentState.LastRemoteConfigStatus != nil {
		reasonLines = append(reasonLines, persistentStateFileName+" is a copy taken before last_remote_config_status was cleared.")
	}
	reasonLines = append(reasonLines, "The Supervisor no longer uses the archived state. It reports no remote config on its next connection, so the OpAMP server can send a verified one again.")
	reasonWriter, err := zipWriter.Create("reason.txt")
	if err != nil {
		return err
	}
	if _, err = io.WriteString(reasonWriter, strings.Join(reasonLines, "\n")+"\n"); err != nil {
		return err
	}
	return zipWriter.Close()
}

// configuredAnchorFile returns the trust anchor file that
// server::message_attestation verifies with and the setting it belongs to.
func (s *Supervisor) configuredAnchorFile() (path, setting string) {
	switch provider := s.payloadTrustProvider.(type) {
	case *tofuTrustProvider:
		return provider.anchorFile, "server::message_attestation::tofu"
	case *trustAnchorFileProvider:
		return s.config.Server.MessageAttestation.Get().TrustAnchorFile, "server::message_attestation::trust_anchor_file"
	default:
		return "", ""
	}
}

// addFileToZip adds the file at path to zipWriter as name, with its
// modification time.
func addFileToZip(zipWriter *zip.Writer, path, name string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	entryWriter, err := zipWriter.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: info.ModTime()})
	if err != nil {
		return err
	}
	_, err = io.Copy(entryWriter, file)
	return err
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
