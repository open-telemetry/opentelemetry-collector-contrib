// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filestorage // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/filestorage"

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.uber.org/zap"
)

type localFileStorage struct {
	cfg    *Config
	logger *zap.Logger

	// fileUsersMu guards fileUsers. The removal of an empty data file holds it, so a file in use is never removed.
	fileUsersMu sync.Mutex
	// fileUsers counts, per data file path, the clients that have the file open and the GetClient calls
	// that are opening it.
	fileUsers map[string]int
}

// Ensure this storage extension implements the appropriate interface
var _ storage.Extension = (*localFileStorage)(nil)

func newLocalFileStorage(logger *zap.Logger, config *Config) (extension.Extension, error) {
	if config.CreateDirectory {
		var dirs []string
		if config.Compaction.OnStart || config.Compaction.OnRebound {
			dirs = []string{config.Directory, config.Compaction.Directory}
		} else {
			dirs = []string{config.Directory}
		}
		for _, dir := range dirs {
			if err := ensureDirectoryExists(dir, os.FileMode(config.directoryPermissionsParsed)); err != nil {
				return nil, err
			}
		}
	}
	return &localFileStorage{
		cfg:       config,
		logger:    logger,
		fileUsers: map[string]int{},
	}, nil
}

// Start runs cleanup if configured
func (lfs *localFileStorage) Start(context.Context, component.Host) error {
	if lfs.cfg.Compaction.CleanupOnStart {
		return lfs.cleanup(lfs.cfg.Compaction.Directory)
	}
	return nil
}

// Shutdown will close any open databases
func (*localFileStorage) Shutdown(context.Context) error {
	// TODO clean up data files that did not have a client
	// and are older than a threshold (possibly configurable)
	return nil
}

// GetClient returns a storage client for an individual component
func (lfs *localFileStorage) GetClient(ctx context.Context, kind component.Kind, ent component.ID, name string) (storage.Client, error) {
	var rawName string
	if name == "" {
		rawName = fmt.Sprintf("%s_%s_%s", kindString(kind), ent.Type(), ent.Name())
	} else {
		rawName = fmt.Sprintf("%s_%s_%s_%s", kindString(kind), ent.Type(), ent.Name(), name)
	}

	rawName = sanitize(rawName)
	absoluteName := filepath.Join(lfs.cfg.Directory, rawName)

	// The file is reserved while GetClient opens it, so that a closing client does not remove it meanwhile.
	release := lfs.reserve(absoluteName)
	defer release()

	// Try to create client, handling panics if recreate is enabled
	client, err := lfs.createClientWithPanicRecovery(absoluteName)

	// If the error is due to filename being too long, truncate and try again
	if errors.Is(err, syscall.ENAMETOOLONG) {
		hashedName := filepath.Join(lfs.cfg.Directory, hash(rawName))
		releaseHashed := lfs.reserve(hashedName)
		defer releaseHashed()
		lfs.logger.Warn("filename too long, using hashed filename instead",
			zap.String("originalFile", absoluteName), zap.String("component", rawName), zap.String("hashedFileName", hashedName))
		client, err = lfs.createClientWithPanicRecovery(hashedName)
		absoluteName = hashedName
	}

	// return error if still not successful
	if err != nil {
		return nil, err
	}

	// Perform on_start compaction if configured
	if lfs.cfg.Compaction.OnStart {
		client, err = lfs.compactOnStart(ctx, client, absoluteName)
		if err != nil {
			lfs.logger.Error("compaction on start failed", zap.Error(err))
			if client == nil {
				return nil, err
			}
		}
	}

	releaseClient := lfs.reserve(absoluteName)
	client.onClose = func(empty bool) {
		lfs.releaseClient(absoluteName, empty, releaseClient)
	}
	return client, nil
}

// reserve records one more user of the data file and returns the function that removes it again.
func (lfs *localFileStorage) reserve(path string) func() {
	lfs.fileUsersMu.Lock()
	lfs.fileUsers[path]++
	lfs.fileUsersMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			lfs.fileUsersMu.Lock()
			defer lfs.fileUsersMu.Unlock()
			lfs.fileUsers[path]--
			if lfs.fileUsers[path] <= 0 {
				delete(lfs.fileUsers, path)
			}
		})
	}
}

// releaseClient releases a closed client of the data file at path. When the database had no keys
// and no one else uses the file, the file is removed, so that the data file of a component whose
// data was deleted does not stay behind. GetClient creates it again when needed.
func (lfs *localFileStorage) releaseClient(path string, empty bool, release func()) {
	release()
	if !empty {
		return
	}
	lfs.fileUsersMu.Lock()
	defer lfs.fileUsersMu.Unlock()
	if lfs.fileUsers[path] > 0 {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		lfs.logger.Warn("failed to remove empty data file", zap.String("file", path), zap.Error(err))
		return
	}
	lfs.logger.Debug("removed empty data file", zap.String("file", path))
}

func (lfs *localFileStorage) compactOnStart(ctx context.Context, client *fileStorageClient, absoluteName string) (recoveredClient *fileStorageClient, err error) {
	recoveredClient = client
	defer func() {
		if r := recover(); r != nil {
			lfs.logger.Warn("panic during on_start compaction, database may be corrupted",
				zap.String("file", absoluteName),
				zap.Any("panic", r))

			if closeErr := recoveredClient.Close(ctx); closeErr != nil {
				lfs.logger.Error("failed to close corrupted database after compaction panic", zap.Error(closeErr))
			}

			if lfs.cfg.Recreate {
				recoveredClient, err = lfs.backupAndRecreateClient(absoluteName)
				return
			}

			recoveredClient = nil
			err = fmt.Errorf("compaction failed due to panic, database may be corrupted: %v", r)
		}
	}()

	err = client.Compact(lfs.cfg.Compaction.Directory, lfs.cfg.Timeout, lfs.cfg.Compaction.MaxTransactionSize)
	return recoveredClient, err
}

// createClientWithPanicRecovery attempts to create a client, and if recreate is enabled
// and a panic occurs (typically due to database corruption), it will rename the file
// and try again with a fresh database
func (lfs *localFileStorage) createClientWithPanicRecovery(absoluteName string) (client *fileStorageClient, err error) {
	// First attempt: try to create client normally
	if !lfs.cfg.Recreate {
		// If recreate is disabled, just try once
		return newClient(lfs.logger, absoluteName, lfs.cfg)
	}

	// If recreate is enabled, handle potential panics during database opening
	defer func() {
		if r := recover(); r != nil {
			lfs.logger.Warn("Database corruption detected, recreating database file",
				zap.String("file", absoluteName),
				zap.Any("panic", r))

			// Use the helper function to backup and recreate
			client, err = lfs.backupAndRecreateClient(absoluteName)
		}
	}()

	// Try to create the client normally first
	client, err = newClient(lfs.logger, absoluteName, lfs.cfg)
	return client, err
}

// backupAndRecreateClient backs up the corrupted database and creates a fresh one
func (lfs *localFileStorage) backupAndRecreateClient(absoluteName string) (*fileStorageClient, error) {
	// Use a filename-safe timestamp so recreate works on Windows too.
	timestamp := time.Now().UTC().Format("20060102T150405.000Z0700")
	backupName := absoluteName + "." + timestamp + ".backup"
	if renameErr := os.Rename(absoluteName, backupName); renameErr != nil {
		return nil, fmt.Errorf("error renaming corrupted database. Please remove %s manually: %w", absoluteName, renameErr)
	}

	lfs.logger.Info("Corrupted database file renamed",
		zap.String("original", absoluteName),
		zap.String("backup", backupName))

	// Try to create client again with fresh database
	return newClient(lfs.logger, absoluteName, lfs.cfg)
}

func kindString(k component.Kind) string {
	switch k {
	case component.KindReceiver:
		return "receiver"
	case component.KindProcessor:
		return "processor"
	case component.KindExporter:
		return "exporter"
	case component.KindExtension:
		return "extension"
	case component.KindConnector:
		return "connector"
	default:
		return "other" // not expected
	}
}

// sanitize replaces characters in name that are not safe in a file path
func sanitize(name string) string {
	// Replace all unsafe characters with a tilde followed by the unsafe character's Unicode hex number.
	// https://en.wikipedia.org/wiki/List_of_Unicode_characters
	// For example, the slash is replaced with "~002F", and the tilde itself is replaced with "~007E".
	// We perform replacement on the tilde even though it is a safe character to make sure that the sanitized component name
	// never overlaps with a component name that does not require sanitization.
	var sanitized strings.Builder
	for _, character := range name {
		if isSafe(character) {
			fmt.Fprint(&sanitized, string(character))
		} else {
			fmt.Fprintf(&sanitized, "~%04X", character)
		}
	}
	return sanitized.String()
}

func isSafe(character rune) bool {
	// Safe characters are the following:
	// - uppercase and lowercase letters A-Z, a-z
	// - digits 0-9
	// - dot `.`
	// - hyphen `-`
	// - underscore `_`
	switch {
	case character >= 'a' && character <= 'z',
		character >= 'A' && character <= 'Z',
		character >= '0' && character <= '9',
		character == '.',
		character == '-',
		character == '_':
		return true
	}
	return false
}

func ensureDirectoryExists(path string, perm os.FileMode) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return os.MkdirAll(path, perm)
	}
	// we already handled other errors in config.Validate(), so it's okay to return nil
	return nil
}

// cleanup left compaction temporary files from previous killed process
func (lfs *localFileStorage) cleanup(compactionDirectory string) error {
	pattern := filepath.Join(compactionDirectory, fmt.Sprintf("%s*", TempDbPrefix))
	contents, err := filepath.Glob(pattern)
	if err != nil {
		lfs.logger.Info("cleanup error listing temporary files",
			zap.Error(err))
		return err
	}

	var errs []error
	for _, item := range contents {
		err = os.Remove(item)
		if err == nil {
			lfs.logger.Debug("cleanup",
				zap.String("deletedFile", item))
		} else {
			errs = append(errs, err)
		}
	}
	if errs != nil {
		lfs.logger.Info("cleanup errors",
			zap.Error(errors.Join(errs...)))
	}
	return nil
}

// hash ensures the filename is within filesystem limits.
// On most systems, the maximum file name length is 255 bytes.
// We use a SHA-256 hash to generate a fixed-length filename (64 characters).
func hash(name string) string {
	hashID := sha256.Sum256([]byte(name))
	return hex.EncodeToString(hashID[:]) // filename safe
}
