// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package reader // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/reader"

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/unicode"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/textutils"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/emit"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/fingerprint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/header"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/scanner"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/flush"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/tokenlen"
)

const gzipExtension = ".gz"

type Metadata struct {
	Fingerprint      *fingerprint.Fingerprint
	Offset           int64
	RecordNum        int64
	FileAttributes   map[string]any
	HeaderFinalized  bool
	FlushState       flush.State
	TokenLenState    tokenlen.State
	FileType         string
	TruncateSkipping bool

	// LastObservedPath and LastObservedMtime are used by the
	// skip_unmodified_files config option to skip re-opening and
	// re-fingerprinting a file whose path+mtime is unchanged since the last
	// observation. They are populated on a best-effort basis by the manager
	// when the option is enabled and are safe to leave at their zero values
	// (the option-off code path does not read them).
	LastObservedPath  string
	LastObservedMtime time.Time
}

// Reader manages a single file
type Reader struct {
	*Metadata
	set                    component.TelemetrySettings
	fileName               string
	file                   *os.File
	reader                 io.Reader
	fingerprintSize        int
	bufPool                *sync.Pool
	initialBufferSize      int
	maxLogSize             int
	headerSplitFunc        bufio.SplitFunc
	contentSplitFunc       bufio.SplitFunc
	encoding               encoding.Encoding
	decoder                *encoding.Decoder
	headerReader           *header.Reader
	emitFunc               emit.Callback
	deleteAtEOF            bool
	needsUpdateFingerprint bool
	compression            string
	acquireFSLock          bool
	fileCacheAdvise        bool
	maxBatchSize           int
	// decompressedBytesToSkip tracks the number of bytes in a decompressed stream
	// that have already been consumed. When a plaintext file is compressed,
	// the gzip file must be decompressed from byte 0, and this value is used to skip
	// past previously processed content so only new lines are emitted.
	decompressedBytesToSkip int64
}

// ReadToEnd will read until the end of the file
func (r *Reader) ReadToEnd(ctx context.Context) {
	r.ReadWithLimit(ctx, 0)
}

// ReadWithLimit reads at most maxRecords content records, or to EOF when the
// limit is zero. It reports whether another read is needed, including when a
// partial record is waiting for its terminator or force-flush timeout.
// Compressed files must be read without a limit because their checkpoints use
// compressed offsets rather than record boundaries.
func (r *Reader) ReadWithLimit(ctx context.Context, maxRecords int) bool {
	if r.acquireFSLock {
		if !r.tryLockFile() {
			return true
		}
		defer r.unlockFile()
	}

	// completed is false when reading was interrupted by a canceled context before the end of the file.
	completed := true
	if r.compression == "gzip" || (r.compression == "auto" && r.FileType == gzipExtension) {
		// createGzipReader resets decompressedBytesToSkip, so capture the state before calling it.
		startOffset, startRecordNum, startSkip := r.Offset, r.RecordNum, r.decompressedBytesToSkip
		currentEOF, err := r.createGzipReader()
		if err != nil {
			return true
		}
		// Offset tracking in an uncompressed file is based on the length of emitted tokens, but in this case
		// we need to set the offset to the end of the file. A gzip stream cannot be resumed mid-stream, so
		// if reading was interrupted by shutdown, roll back to re-read the whole chunk instead of skipping it.
		defer func() {
			if !completed {
				r.Offset, r.RecordNum, r.decompressedBytesToSkip = startOffset, startRecordNum, startSkip
				return
			}
			r.Offset = currentEOF
		}()
	} else {
		r.reader = r.file
	}

	if r.fileCacheAdvise && r.FileType != gzipExtension {
		r.fadviseFile()
	}

	if _, err := r.file.Seek(r.Offset, 0); err != nil {
		r.set.Logger.Error("failed to seek", zap.Error(err))
		return true
	}

	defer func() {
		if r.needsUpdateFingerprint {
			r.updateFingerprint()
		}
	}()

	if r.headerReader != nil {
		if r.readHeader(ctx) {
			completed = ctx.Err() == nil
			return !completed
		}
	}

	var pending bool
	completed, pending = r.readContents(ctx, maxRecords)
	return pending
}

// createGzipReader creates gzip reader and returns the file offset
func (r *Reader) createGzipReader() (int64, error) {
	// We need to create a gzip reader each time ReadToEnd is called because the underlying
	// SectionReader can only read a fixed window (from previous offset to EOF).
	info, err := r.file.Stat()
	if err != nil {
		r.set.Logger.Error("failed to stat", zap.Error(err))
		return 0, err
	}
	currentEOF := info.Size()

	// Determine starting position of compressed file. When a plaintext file has been
	// compressed, the entire .gz file is a new byte stream and must be
	// decompressed from byte 0. decompressedBytesToSkip holds the number of bytes
	// already-consumed in the uncompressed stream to discard.
	compressedStart := r.Offset
	if r.decompressedBytesToSkip > 0 {
		compressedStart = 0
	}

	// use a gzip Reader with an underlying SectionReader to pick up at the last
	// offset of a gzip compressed file
	gzipReader, err := gzip.NewReader(io.NewSectionReader(r.file, compressedStart, currentEOF-compressedStart))
	if err != nil {
		if !errors.Is(err, io.EOF) {
			r.set.Logger.Error("failed to create gzip reader", zap.Error(err))
		}
		return 0, err
	}

	// Skip past already-consumed decompressed bytes so only new lines are processed.
	if r.decompressedBytesToSkip > 0 {
		if _, err := io.CopyN(io.Discard, gzipReader, r.decompressedBytesToSkip); err != nil {
			r.set.Logger.Error("failed to skip already-consumed decompressed bytes", zap.Error(err))
			return 0, err
		}
		r.decompressedBytesToSkip = 0
	}
	r.reader = gzipReader
	return currentEOF, nil
}

func (r *Reader) readHeader(ctx context.Context) (doneReadingFile bool) {
	bufPtr := r.getBufPtrFromPool()
	defer r.bufPool.Put(bufPtr)
	s := scanner.New(r, r.maxLogSize, *bufPtr, r.Offset, r.headerSplitFunc, r.FileType == gzipExtension)

	// Read the tokens from the file until no more header tokens are found or the end of file is reached.
	for {
		select {
		case <-ctx.Done():
			return true
		default:
		}

		ok := s.Scan()
		if !ok {
			if err := s.Error(); err != nil {
				r.set.Logger.Error("failed during header scan", zap.Error(err))
			} else {
				r.set.Logger.Debug("end of file reached", zap.Bool("delete_at_eof", r.deleteAtEOF))
				if r.deleteAtEOF {
					r.delete()
				}
			}
			// Either end of file was reached, or file cannot be scanned.
			return true
		}

		token, err := textutils.DecodeAsString(r.getDecoder(), s.Bytes())
		if err != nil {
			r.set.Logger.Error("failed to decode header token", zap.Error(err))
			r.Offset = s.Pos() // move past the bad token or we may be stuck
			continue
		}

		err = r.headerReader.Process(ctx, token, r.FileAttributes)
		if err != nil {
			if errors.Is(err, header.ErrEndOfHeader) {
				// End of header reached.
				break
			}
			r.set.Logger.Error("failed to process header token", zap.Error(err))
		}

		r.Offset = s.Pos()
	}

	// Clean up the header machinery
	if err := r.headerReader.Stop(); err != nil {
		r.set.Logger.Error("failed to stop header pipeline during finalization", zap.Error(err))
	}
	r.headerReader = nil
	r.HeaderFinalized = true

	// Reset position in file to r.Offset after the header scanner might have moved it past a content token.
	if _, err := r.file.Seek(r.Offset, 0); err != nil {
		r.set.Logger.Error("failed to seek post-header", zap.Error(err))
		return true
	}

	return false
}

// readContents emits through EOF or the record limit. It reports whether reading
// completed without cancellation and whether another read is needed.
func (r *Reader) readContents(ctx context.Context, maxRecords int) (completed, pending bool) {
	checkpointSkipping := r.TruncateSkipping
	defer func() {
		if !completed {
			r.TruncateSkipping = checkpointSkipping
		}
	}()

	var buf []byte
	if r.TokenLenState.MinimumLength <= r.initialBufferSize {
		bufPtr := r.getBufPtrFromPool()
		buf = *bufPtr
		defer r.bufPool.Put(bufPtr)
	} else {
		// If we previously saw a potential token larger than the default buffer,
		// size the buffer to be at least one byte larger so we can see if there's more data.
		// Usually, expect this to be a rare event so that we don't bother pooling this special buffer size.
		buf = make([]byte, 0, r.TokenLenState.MinimumLength+1)
	}
	s := scanner.New(r, r.maxLogSize, buf, r.Offset, r.contentSplitFunc, r.FileType == gzipExtension)

	tokenBodies := make([][]byte, r.maxBatchSize)
	tokenOffsets := make([]int64, r.maxBatchSize+1)

	isNopEncoding := r.encoding == encoding.Nop || r.encoding == textutils.UTF8Raw
	isUTF8Encoding := r.encoding == unicode.UTF8 || r.encoding == nil

	numTokensBatched := 0
	numTokensRead := 0
	tokenOffsets[0] = r.Offset
	// Iterate over the contents of the file.
	for {
		select {
		case <-ctx.Done():
			return false, true
		default:
		}

		ok := s.Scan()
		if !ok {
			scanErr := s.Error()
			if scanErr != nil {
				r.set.Logger.Error("failed during scan", zap.Error(scanErr))
			}

			if numTokensBatched > 0 {
				if !r.emitBatch(ctx, tokenBodies[:numTokensBatched], tokenOffsets) {
					return false, true
				}
				r.RecordNum += int64(numTokensBatched)
			}
			// A scan may advance past discarded oversized content without emitting a token.
			r.Offset = s.Pos()

			if scanErr == nil && r.deleteAtEOF {
				r.delete()
			}

			return true, scanErr != nil || (r.TokenLenState.MinimumLength > 0 && !r.TruncateSkipping)
		}

		raw := s.Bytes()
		var err error
		if isNopEncoding || (isUTF8Encoding && utf8.Valid(raw)) {
			if raw == nil {
				tokenBodies[numTokensBatched] = []byte{}
			} else {
				tokenBodies[numTokensBatched] = bytes.Clone(raw)
			}
		} else {
			tokenBodies[numTokensBatched], err = r.getDecoder().Bytes(raw)
		}
		tokenOffsets[numTokensBatched+1] = s.Pos()
		if err != nil {
			r.set.Logger.Error("failed to decode token", zap.Error(err))
			r.Offset = s.Pos() // move past the bad token or we may be stuck
			checkpointSkipping = r.TruncateSkipping
			continue
		}
		numTokensBatched++
		numTokensRead++

		atLimit := maxRecords > 0 && numTokensRead >= maxRecords
		if atLimit || (r.maxBatchSize > 0 && numTokensBatched >= r.maxBatchSize) {
			if !r.emitBatch(ctx, tokenBodies[:numTokensBatched], tokenOffsets) {
				return false, true
			}
			// We can only advance the offset and record number if the batch was successfully emitted.
			// If the context was cancelled during the emit, the batch may not have been consumed, so we don't want to checkpoint it.
			r.RecordNum += int64(numTokensBatched)
			numTokensBatched = 0
			r.Offset, tokenOffsets[0] = s.Pos(), s.Pos()
			checkpointSkipping = r.TruncateSkipping
			if atLimit {
				return true, true
			}
		}
	}
}

// emitBatch emits the batched tokens and reports whether the offset and record number may be
// advanced past them. If the context was cancelled during the emit, the batch may not have been
// consumed, so false is returned to keep the batch from being checkpointed.
func (r *Reader) emitBatch(ctx context.Context, tokens [][]byte, offsets []int64) bool {
	if err := r.emitFunc(ctx, tokens, r.FileAttributes, r.RecordNum+int64(len(tokens)), offsets); err != nil {
		r.set.Logger.Error("failed to emit token", zap.Error(err))
	}
	return ctx.Err() == nil
}

// Delete will close and delete the file
func (r *Reader) delete() {
	r.close()
	if err := os.Remove(r.fileName); err != nil {
		r.set.Logger.Error("could not delete", zap.String("filename", r.fileName))
	}
}

// Close will close the file and return the metadata
func (r *Reader) Close() *Metadata {
	r.close()
	m := r.Metadata
	r.Metadata = nil
	return m
}

func (r *Reader) close() {
	if r.file != nil {
		if err := r.file.Close(); err != nil {
			r.set.Logger.Debug("Problem closing reader", zap.Error(err))
		}
		r.file = nil
	}

	if r.headerReader != nil {
		if err := r.headerReader.Stop(); err != nil {
			r.set.Logger.Error("Failed to stop header pipeline", zap.Error(err))
		}
	}
}

// Read from the file and update the fingerprint if necessary
func (r *Reader) Read(dst []byte) (n int, err error) {
	n, err = r.reader.Read(dst)
	if n == 0 || err != nil {
		return n, err
	}

	if !r.needsUpdateFingerprint && r.Fingerprint.Len() < r.fingerprintSize {
		r.needsUpdateFingerprint = true
	}
	return n, err
}

func (r *Reader) NameEquals(other *Reader) bool {
	return r.fileName == other.fileName
}

// Validate returns true if the reader still has a valid file handle, false otherwise.
func (r *Reader) Validate() bool {
	if r.file == nil {
		return false
	}
	refreshedFingerprint, err := fingerprint.NewFromFile(r.file, r.fingerprintSize, r.compression != "", r.set.Logger)
	if err != nil {
		return false
	}
	return refreshedFingerprint.StartsWith(r.Fingerprint)
}

func (r *Reader) GetFileName() string {
	return r.fileName
}

// IsOpenAtPath reports whether the original path still refers to this open file.
func (r *Reader) IsOpenAtPath() bool {
	if r.file == nil {
		return false
	}
	openInfo, err := r.file.Stat()
	if err != nil {
		r.set.Logger.Debug("failed to stat retained file", zap.Error(err))
		return false
	}
	pathInfo, err := os.Stat(r.fileName)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			r.set.Logger.Debug("failed to stat retained file path", zap.Error(err))
		}
		return false
	}
	return os.SameFile(openInfo, pathInfo)
}

func (m Metadata) GetFingerprint() *fingerprint.Fingerprint {
	return m.Fingerprint
}

func (r *Reader) updateFingerprint() {
	r.needsUpdateFingerprint = false
	if r.file == nil {
		return
	}
	refreshedFingerprint, err := fingerprint.NewFromFile(r.file, r.fingerprintSize, r.compression != "", r.set.Logger)
	if err != nil {
		return
	}
	if r.Fingerprint.Len() > 0 && !refreshedFingerprint.StartsWith(r.Fingerprint) {
		return // fingerprint tampered, likely due to truncation
	}
	r.Fingerprint = refreshedFingerprint
}

func (r *Reader) getBufPtrFromPool() *[]byte {
	bufP, ok := r.bufPool.Get().(*[]byte)
	if !ok || bufP == nil {
		buf := make([]byte, 0, r.initialBufferSize)
		return &buf
	}
	return bufP
}

func (r *Reader) getDecoder() *encoding.Decoder {
	if r.decoder == nil {
		if r.encoding == nil {
			r.decoder = unicode.UTF8.NewDecoder()
		} else {
			r.decoder = r.encoding.NewDecoder()
		}
	}
	return r.decoder
}
