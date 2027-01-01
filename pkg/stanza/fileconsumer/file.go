// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileconsumer // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer"

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/checkpoint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/fingerprint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/reader"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/tracker"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/matcher"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
)

const (
	// maxUnreadableEntries limits the number of paths tracked in the unreadable map
	// to prevent memory issues when many files have permission errors.
	maxUnreadableEntries = 10000
)

type Manager struct {
	set    component.TelemetrySettings
	wg     sync.WaitGroup
	cancel context.CancelFunc

	readerFactory *reader.Factory
	fileMatcher   *matcher.Matcher
	tracker       tracker.Tracker
	noTracking    bool

	// keepFilesOpen controls whether file handles are retained between poll cycles.
	// It is resolved once at build time (see keepFilesOpenBetweenPolls) and passed to
	// the tracker, so runtime behavior never depends on the global feature-gate registry.
	keepFilesOpen bool

	pollInterval      time.Duration
	persister         operator.Persister
	maxBatches        int
	maxRecordsPerPoll int
	maxBatchFiles     int
	pollsToArchive    int
	onTruncate        string

	// skipUnmodifiedFiles, when set via the skip_unmodified_files config
	// option, skips files whose path+mtime are unchanged since the previous
	// poll: no open, no fingerprint, no read.
	skipUnmodifiedFiles bool

	telemetryBuilder *metadata.TelemetryBuilder

	unreadable map[string]struct{}

	pollOffsetsMu sync.Mutex
	pollOffsets   map[*reader.Metadata]int64
	pollPaths     map[string]struct{}
}

func (m *Manager) Start(persister operator.Persister) error {
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel

	// initialize runtime-only tracking of unreadable paths
	m.unreadable = make(map[string]struct{})

	// instantiate the tracker
	m.instantiateTracker(ctx, persister)

	if persister != nil {
		m.persister = persister
		offsets, err := checkpoint.Load(ctx, m.persister, m.set.Logger)
		if err != nil {
			return fmt.Errorf("read known files from database: %w", err)
		}
		if len(offsets) > 0 {
			m.set.Logger.Info("Resuming from previously known offset(s). 'start_at' setting is not applicable.")
			m.readerFactory.FromBeginning = true
			m.tracker.LoadMetadata(offsets)
		}
	} else if m.pollsToArchive > 0 {
		m.set.Logger.Error("archiving is not supported in memory, please use a storage extension")
	}

	// Start polling goroutine
	m.startPoller(ctx)

	return nil
}

func (m *Manager) instantiateTracker(ctx context.Context, persister operator.Persister) {
	var t tracker.Tracker
	if m.noTracking {
		t = tracker.NewNoStateTracker(m.set, m.maxBatchFiles)
	} else {
		t = tracker.NewFileTracker(ctx, m.set, m.maxBatchFiles, m.pollsToArchive, persister, m.keepFilesOpen)
	}
	m.tracker = t
}

// keepFilesOpenBetweenPolls reports whether the tracker should retain file handles
// between poll cycles. On non-Windows platforms this is always the case. On Windows it
// is opt-in via the filelog.windows.keepFilesOpen feature gate; when the gate is
// disabled (the default) files are closed immediately after each poll, preserving the
// legacy Windows behavior so users are unaffected until they choose to enable it.
func keepFilesOpenBetweenPolls() bool {
	return runtime.GOOS != "windows" || metadata.FilelogWindowsKeepFilesOpenFeatureGate.IsEnabled()
}

// heldFromPreviousPoll reports whether, on Windows, a handle to path was retained from the previous poll.
func (m *Manager) heldFromPreviousPoll(path string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	for _, r := range m.tracker.PreviousPollFiles() {
		if r.GetFileName() == path {
			return true
		}
	}
	return false
}

// Stop will stop the file monitoring process
func (m *Manager) Stop() error {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.wg.Wait()
	if m.tracker != nil {
		m.telemetryBuilder.FileconsumerOpenFiles.Add(context.TODO(), int64(0-m.tracker.ClosePreviousFiles()))
	}
	if m.persister != nil {
		if err := checkpoint.Save(context.Background(), m.persister, m.tracker.GetMetadata()); err != nil {
			m.set.Logger.Error("save offsets", zap.Error(err))
		}
	}
	return nil
}

// startPoller kicks off a goroutine that will poll the filesystem periodically,
// checking if there are new files or new logs in the watched files
func (m *Manager) startPoller(ctx context.Context) {
	m.wg.Go(func() {
		globTicker := time.NewTicker(m.pollInterval)
		defer globTicker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-globTicker.C:
			}

			m.poll(ctx)
		}
	})
}

// poll checks all the watched paths for new entries
func (m *Manager) poll(ctx context.Context) {
	if m.maxRecordsPerPoll > 0 {
		m.pollOffsets = make(map[*reader.Metadata]int64)
	}
	// Used to keep track of the number of batches processed in this poll cycle
	batchesProcessed := 0

	// Get the list of paths on disk
	matches, err := m.fileMatcher.MatchFiles()
	if err != nil {
		m.set.Logger.Debug("finding files", zap.Error(err))
	}
	m.set.Logger.Debug("matched files", zap.Strings("paths", matches))
	if m.maxRecordsPerPoll > 0 {
		m.pollPaths = make(map[string]struct{}, len(matches))
		for _, path := range matches {
			normalized, _ := normalizePath(path)
			m.pollPaths[normalized] = struct{}{}
		}
	}

	for len(matches) > m.maxBatchFiles {
		m.consume(ctx, matches[:m.maxBatchFiles])

		// If a maxBatches is set, check if we have hit the limit
		if m.maxBatches != 0 {
			batchesProcessed++
			if batchesProcessed >= m.maxBatches {
				return
			}
		}

		matches = matches[m.maxBatchFiles:]
	}
	m.consume(ctx, matches)

	// Any new files that appear should be consumed entirely
	m.readerFactory.FromBeginning = true
	if m.persister != nil {
		metadata := m.tracker.GetMetadata()
		if metadata != nil {
			if err := checkpoint.Save(ctx, m.persister, metadata); err != nil {
				m.set.Logger.Error("save offsets", zap.Error(err))
			}
		}
	}
	// rotate at end of every poll()
	m.tracker.EndPoll(ctx)
}

// Take care of files which disappeared from the pattern since the last poll cycle
// this can mean either files which were removed, or rotated into a name not matching the pattern
// we do this before reading existing files to ensure we emit older log lines before newer ones
func (m *Manager) readLostFiles(ctx context.Context) {
	if m.readerFactory.DeleteAtEOF {
		// Lost files are not expected when delete_at_eof is enabled
		// since we are deleting the files before they can become lost.
		return
	}
	previousPollFiles := m.tracker.PreviousPollFiles()
	lostReaders := make([]*reader.Reader, 0, len(previousPollFiles))
OUTER:
	for _, oldReader := range previousPollFiles {
		if m.maxRecordsPerPoll > 0 {
			if _, matched := m.pollPaths[oldReader.GetFileName()]; matched && oldReader.IsOpenAtPath() {
				// Other batches can reopen this file from its checkpoint.
				continue
			}
		}
		for _, newReader := range m.tracker.CurrentPollFiles() {
			if newReader.Fingerprint.StartsWith(oldReader.Fingerprint) {
				continue OUTER
			}

			if !newReader.NameEquals(oldReader) {
				continue
			}

			// At this point, we know that the file has been rotated out of the matching pattern.
			// However, we do not know if it was moved or truncated.
			// If truncated, then both handles point to the same file, in which case
			// we should only read from it using the new reader. We can use
			// the Validate method to ensure that the file has not been truncated.
			if !oldReader.Validate() {
				m.set.Logger.Debug("File has been rotated(truncated)", zap.String("path", oldReader.GetFileName()))
				continue OUTER
			}
			// oldreader points to the rotated file after the move/rename. We can still read from it.
			m.set.Logger.Debug("File has been rotated(moved)", zap.String("path", oldReader.GetFileName()))
		}
		lostReaders = append(lostReaders, oldReader)
	}

	var lostWG sync.WaitGroup
	pending := make([]bool, len(lostReaders))
	for i, lostReader := range lostReaders {
		lostWG.Add(1)
		m.set.Logger.Debug("Reading lost file", zap.String("path", lostReader.GetFileName()))
		go func(index int, r *reader.Reader) {
			defer lostWG.Done()
			m.telemetryBuilder.FileconsumerReadingFiles.Add(ctx, 1)
			pending[index] = m.readFile(ctx, r)
			m.telemetryBuilder.FileconsumerReadingFiles.Add(ctx, -1)
		}(i, lostReader)
	}
	lostWG.Wait()
	for i, r := range lostReaders {
		if pending[i] {
			// Keep the open handle: an unlinked file cannot be reopened next poll.
			if deferred := m.tracker.GetOpenFile(r.Fingerprint); deferred != nil {
				m.tracker.Add(deferred)
			}
		}
	}
}

func (m *Manager) consume(ctx context.Context, paths []string) {
	m.set.Logger.Debug("Consuming files", zap.Strings("paths", paths))
	m.makeReaders(ctx, paths)

	m.readLostFiles(ctx)

	// read new readers to end
	var wg sync.WaitGroup
	for _, r := range m.tracker.CurrentPollFiles() {
		wg.Add(1)
		go func(r *reader.Reader) {
			defer wg.Done()
			m.telemetryBuilder.FileconsumerReadingFiles.Add(ctx, 1)
			m.readFile(ctx, r)
			m.telemetryBuilder.FileconsumerReadingFiles.Add(ctx, -1)
		}(r)
	}
	wg.Wait()

	m.telemetryBuilder.FileconsumerOpenFiles.Add(ctx, int64(0-m.tracker.EndConsume()))
}

// readFile shares a file's allowance across consume batches and lost-file reads.
func (m *Manager) readFile(ctx context.Context, r *reader.Reader) bool {
	if m.maxRecordsPerPoll == 0 {
		r.ReadToEnd(ctx)
		return false
	}
	m.pollOffsetsMu.Lock()
	start, seen := m.pollOffsets[r.Metadata]
	if !seen {
		start = r.RecordNum
		m.pollOffsets[r.Metadata] = start
	}
	m.pollOffsetsMu.Unlock()
	remaining := int64(m.maxRecordsPerPoll) - (r.RecordNum - start)
	if remaining <= 0 {
		r.LastObservedMtime = time.Time{}
		return true
	}
	pending := r.ReadWithLimit(ctx, int(remaining))
	if pending || ctx.Err() != nil {
		// An unchanged mtime does not mean an interrupted file was drained.
		r.LastObservedMtime = time.Time{}
	}
	return pending
}

// makeReader take a file path, then creates reader,
// discarding any that have a duplicate fingerprint to other files that have already
// been read this polling interval
func (m *Manager) makeReaders(ctx context.Context, paths []string) {
	skipByMtime := m.skipUnmodifiedFiles
	for _, path := range paths {
		var statMtime time.Time
		var statInfo os.FileInfo
		haveMtime := false
		if skipByMtime {
			// os.Stat (not Lstat) so symlinks resolve to the same file that
			// the subsequent os.Open would target; otherwise a modification to
			// the symlink target wouldn't invalidate the skip.
			if info, err := os.Stat(path); err == nil {
				statInfo = info
				statMtime = info.ModTime()
				haveMtime = true
				if reused, closedFile := m.tracker.TryReuseByPathMtime(path, statMtime); reused {
					if closedFile {
						m.telemetryBuilder.FileconsumerOpenFiles.Add(ctx, -1)
					}
					// Reader metadata promoted to knownFiles[0]; no open/fingerprint/read this poll.
					continue
				}
			}
			// Stat failure falls through to the regular open path, which will surface the real error.
		}
		fp, file := m.makeFingerprint(path, statInfo)
		if fp == nil {
			continue
		}

		// Exclude duplicate paths with the same content. This can happen when files are
		// being rotated with copy/truncate strategy. (After copy, prior to truncate.)
		if r := m.tracker.GetCurrentFile(fp); r != nil {
			m.set.Logger.Debug("Skipping duplicate file", zap.String("path", file.Name()))
			// re-add the reader as Match() removes duplicates
			m.tracker.Add(r)
			if err := file.Close(); err != nil {
				m.set.Logger.Debug("problem closing file", zap.Error(err))
			}
			continue
		}

		r, err := m.newReader(ctx, file, fp)
		if err != nil {
			m.set.Logger.Error("Failed to create reader", zap.Error(err))
			continue
		}

		if r != nil {
			if skipByMtime {
				stampLastObserved(r.Metadata, path, statMtime, haveMtime, file)
			}
			m.tracker.Add(r)
			continue
		}
		m.tracker.AddUnmatched(file, fp)
	}
	m.handleUnmatchedFiles(ctx)
}

// makeFingerprint opens `path` and computes a fingerprint for the file
// and contains logic to only log file permission errors once per file per startup.
// info is the caller's os.Stat result for path, or nil to stat it here.
func (m *Manager) makeFingerprint(path string, info os.FileInfo) (*fingerprint.Fingerprint, *os.File) {
	// Normalize the path to handle Windows UNC paths correctly
	normalizedPath, wasCorrupted := normalizePath(path)
	if wasCorrupted {
		m.set.Logger.Debug("Detected and repaired corrupted UNC path", zap.String("original_path", path), zap.String("normalized_path", normalizedPath))
	}
	// Skip FIFOs, sockets, and devices before opening. Opening a FIFO with no
	// writer blocks the poller. os.Stat follows symlinks, so links to regular
	// files are still read.
	if info == nil {
		info, _ = os.Stat(normalizedPath)
	}
	if info != nil && info.Mode()&(os.ModeNamedPipe|os.ModeSocket|os.ModeDevice) != 0 {
		m.set.Logger.Debug("Skipping special file", zap.String("path", path))
		return nil, nil
	}

	file, err := openFile(normalizedPath)
	if err != nil {
		// If a file is unreadable due to permissions error, store path in map and log error once (unless in debug mode)
		if errors.Is(err, fs.ErrPermission) {
			if m.heldFromPreviousPoll(normalizedPath) {
				// The file is pending deletion and readLostFiles will drain our retained handle.
				m.set.Logger.Debug("Skipping file pending deletion", zap.String("path", normalizedPath))
				return nil, nil
			}
			_, seen := m.unreadable[path]
			if !seen {
				// Limit map size to prevent unbounded growth
				if len(m.unreadable) < maxUnreadableEntries {
					m.unreadable[path] = struct{}{}
				}
				m.set.Logger.Error("Failed to open file - unreadable", zap.Error(err), zap.String("original_path", path), zap.String("normalized_path", normalizedPath))
			}
		} else {
			// For non-permission errors, always log
			m.set.Logger.Error("Failed to open file", zap.Error(err), zap.String("original_path", path), zap.String("normalized_path", normalizedPath))
		}
		return nil, nil
	}

	// Notify if previously unreadable file is now able to be read
	if _, seen := m.unreadable[path]; seen {
		m.set.Logger.Info("Previously unreadable file is now readable", zap.String("path", path))
		delete(m.unreadable, path)
	}

	fp, err := m.readerFactory.NewFingerprint(file)
	if err != nil {
		if err = file.Close(); err != nil {
			m.set.Logger.Debug("problem closing file", zap.Error(err))
		}
		return nil, nil
	}

	if fp.Len() == 0 {
		// Empty file, don't read it until we can compare its fingerprint
		if err = file.Close(); err != nil {
			m.set.Logger.Debug("problem closing file", zap.Error(err))
		}
		return nil, nil
	}
	return fp, file
}

// stampLastObserved populates LastObservedPath and LastObservedMtime on the
// reader metadata so a future poll can skip this file via
// skip_unmodified_files if mtime is unchanged. When haveMtime is
// false the file is stat'd as a fallback; stat errors here are intentionally
// swallowed (missing stamps just fall through to the regular open path on the
// next poll).
func stampLastObserved(md *reader.Metadata, path string, mtime time.Time, haveMtime bool, file *os.File) {
	if md == nil {
		return
	}
	md.LastObservedPath = path
	if haveMtime {
		md.LastObservedMtime = mtime
		return
	}
	if info, err := file.Stat(); err == nil {
		md.LastObservedMtime = info.ModTime()
	}
}

func (m *Manager) newReader(ctx context.Context, file *os.File, fp *fingerprint.Fingerprint) (*reader.Reader, error) {
	// Check previous poll cycle for match
	if oldReader := m.tracker.GetOpenFile(fp); oldReader != nil {
		if oldReader.GetFileName() != file.Name() {
			if !oldReader.Validate() {
				m.set.Logger.Debug(
					"File has been rotated(truncated)",
					zap.String("original_path", oldReader.GetFileName()),
					zap.String("rotated_path", file.Name()),
				)
			} else {
				m.set.Logger.Debug(
					"File has been rotated(moved)",
					zap.String("original_path", oldReader.GetFileName()),
					zap.String("rotated_path", file.Name()),
				)
			}
		}
		// Close old reader and adjust offset if needed.
		md := oldReader.Close()
		if info, err := file.Stat(); err == nil && md.Offset > info.Size() {
			// Stored offset exceeds current file size
			switch m.onTruncate {
			case OnTruncateReadWholeFile:
				m.set.Logger.Debug("Stored offset exceeds current file size. Resetting offset to 0",
					zap.String("path", file.Name()),
					zap.Int64("stored_offset", md.Offset),
					zap.Int64("current_file_size", info.Size()),
				)
				md.Offset = 0
			case OnTruncateReadNew:
				m.set.Logger.Debug("Stored offset exceeds current file size. Storing new offset",
					zap.String("path", file.Name()),
					zap.Int64("stored_offset", md.Offset),
					zap.Int64("current_file_size", info.Size()),
					zap.Int64("new_offset", info.Size()),
				)
				md.Offset = info.Size()
			case OnTruncateIgnore:
				// Keep the old offset - no data will be read until file grows past the original offset
				m.set.Logger.Debug("Stored offset exceeds current file size. Keeping original offset",
					zap.String("path", file.Name()),
					zap.Int64("stored_offset", md.Offset),
					zap.Int64("current_file_size", info.Size()),
				)
			}
		}
		return m.readerFactory.NewReaderFromMetadata(file, md)
	}

	// Check for closed files for match
	if oldMetadata := m.tracker.GetClosedFile(fp); oldMetadata != nil {
		// Check if stored offset exceeds current file size
		if info, statErr := file.Stat(); statErr == nil && oldMetadata.Offset > info.Size() {
			// Stored offset exceeds current file size
			switch m.onTruncate {
			case OnTruncateReadWholeFile:
				m.set.Logger.Debug("Stored offset exceeds current file size. Resetting offset to 0",
					zap.String("path", file.Name()),
					zap.Int64("stored_offset", oldMetadata.Offset),
					zap.Int64("current_file_size", info.Size()),
				)
				oldMetadata.Offset = 0
			case OnTruncateReadNew:
				m.set.Logger.Debug("Stored offset exceeds current file size. Storing new offset",
					zap.String("path", file.Name()),
					zap.Int64("stored_offset", oldMetadata.Offset),
					zap.Int64("current_file_size", info.Size()),
					zap.Int64("new_offset", info.Size()),
				)
				oldMetadata.Offset = info.Size()
			case OnTruncateIgnore:
				// Keep the old offset - no data will be read until file grows past the original offset
				m.set.Logger.Debug("Stored offset exceeds current file size. Keeping original offset",
					zap.String("path", file.Name()),
					zap.Int64("stored_offset", oldMetadata.Offset),
					zap.Int64("current_file_size", info.Size()),
				)
			}
		}
		r, err := m.readerFactory.NewReaderFromMetadata(file, oldMetadata)
		if err != nil {
			return nil, err
		}
		m.telemetryBuilder.FileconsumerOpenFiles.Add(ctx, 1)
		return r, nil
	}

	// If no previously known files are matched, readers will be created after matching against the archive.
	return nil, nil
}

func (m *Manager) handleUnmatchedFiles(ctx context.Context) {
	// Notes:
	// 1. fp[i] is the fingerprint of file[i], and matchedMetadata[i] (if present) is the corresponding metadata retrieved from the archive.
	// 2. If matchedMetadata[i] is not nil, a match for file[i] was found in the archive — use this metadata to create the reader.
	//    If matchedMetadata[i] is nil, no match was found — create a new reader from scratch.
	files, fps, matchedMetadata := m.tracker.LookupArchive(ctx)

	for i, md := range matchedMetadata {
		file := files[i]
		fp := fps[i]

		var reader *reader.Reader
		var err error

		if md != nil {
			// Check if stored offset exceeds current file size
			if info, statErr := file.Stat(); statErr == nil && md.Offset > info.Size() {
				// Stored offset exceeds current file size
				switch m.onTruncate {
				case OnTruncateReadWholeFile:
					m.set.Logger.Debug("Stored offset exceeds current file size. Resetting offset to 0",
						zap.String("path", file.Name()),
						zap.Int64("stored_offset", md.Offset),
						zap.Int64("current_file_size", info.Size()),
					)
					md.Offset = 0
				case OnTruncateReadNew:
					m.set.Logger.Debug("Stored offset exceeds current file size. Storing new offset",
						zap.String("path", file.Name()),
						zap.Int64("stored_offset", md.Offset),
						zap.Int64("current_file_size", info.Size()),
						zap.Int64("new_offset", info.Size()),
					)
					md.Offset = info.Size()
				case OnTruncateIgnore:
					// Keep the old offset - no data will be read until file grows past the original offset
					m.set.Logger.Debug("Stored offset exceeds current file size. Keeping original offset",
						zap.String("path", file.Name()),
						zap.Int64("stored_offset", md.Offset),
						zap.Int64("current_file_size", info.Size()),
					)
				}
			}
			reader, err = m.readerFactory.NewReaderFromMetadata(file, md)
			if m.tracker.Name() != tracker.NoStateTracker {
				m.set.Logger.Info("File found in archive. Started watching file again", zap.String("path", file.Name()))
			}
		} else {
			if m.tracker.Name() != tracker.NoStateTracker {
				m.set.Logger.Info("Started watching file", zap.String("path", file.Name()))
			}
			reader, err = m.readerFactory.NewReader(file, fp)
		}

		if err != nil {
			m.set.Logger.Error("Failed to create reader", zap.Error(err))
			continue
		}

		if m.skipUnmodifiedFiles {
			stampLastObserved(reader.Metadata, file.Name(), time.Time{}, false, file)
		}
		m.telemetryBuilder.FileconsumerOpenFiles.Add(ctx, 1)
		m.tracker.Add(reader)
	}
}
