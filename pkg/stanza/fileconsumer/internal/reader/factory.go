// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package reader // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/reader"

import (
	"bufio"
	"errors"
	"fmt"
	"maps"
	"os"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/unicode"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/attrs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/emit"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/compression"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/fingerprint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/header"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/flush"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/stanzatime"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/tokenlen"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/trim"
)

const (
	DefaultMaxLogSize   = 1024 * 1024
	DefaultFlushPeriod  = 500 * time.Millisecond
	DefaultMaxBatchSize = 100
)

type Factory struct {
	component.TelemetrySettings
	HeaderConfig            *header.Config
	FromBeginning           bool
	FingerprintSize         int
	BufPool                 sync.Pool
	InitialBufferSize       int
	MaxLogSize              int
	TruncateOnMaxLogSize    bool
	Encoding                encoding.Encoding
	SplitFunc               bufio.SplitFunc
	TrimFunc                trim.Func
	FlushTimeout            time.Duration
	EmitFunc                emit.Callback
	Attributes              attrs.Resolver
	DeleteAtEOF             bool
	IncludeFileRecordNumber bool
	IncludeFileRecordOffset bool
	Compression             string
	AcquireFSLock           bool
	FileCacheAdvise         bool
}

func (f *Factory) NewFingerprint(file *os.File) (*fingerprint.Fingerprint, error) {
	return fingerprint.NewFromFile(file, f.FingerprintSize, f.Compression != "", f.Logger)
}

func (f *Factory) NewReader(file *os.File, fp *fingerprint.Fingerprint) (*Reader, error) {
	attributes, err := f.Attributes.Resolve(file)
	if err != nil {
		return nil, err
	}
	var filetype string

	if f.Compression != "" && compression.IsGzipFile(file, f.Logger) {
		filetype = gzipExtension
	}

	m := &Metadata{
		Fingerprint:    fp,
		FileAttributes: attributes,
		TokenLenState:  tokenlen.State{},
		FlushState: flush.State{
			LastDataChange: time.Now(),
		},
		FileType: filetype,
	}
	return f.NewReaderFromMetadata(file, m)
}

func (f *Factory) NewReaderFromMetadata(file *os.File, m *Metadata) (r *Reader, err error) {
	r = &Reader{
		Metadata:          m,
		set:               f.TelemetrySettings,
		file:              file,
		fileName:          file.Name(),
		fingerprintSize:   f.FingerprintSize,
		bufPool:           &f.BufPool,
		initialBufferSize: f.InitialBufferSize,
		maxLogSize:        f.MaxLogSize,
		encoding:          f.Encoding,
		deleteAtEOF:       f.DeleteAtEOF,
		compression:       f.Compression,
		acquireFSLock:     f.AcquireFSLock,
		fileCacheAdvise:   f.FileCacheAdvise,
		maxBatchSize:      DefaultMaxBatchSize,
		emitFunc:          f.EmitFunc,
	}
	r.set.Logger = r.set.Logger.With(zap.String("path", r.fileName))

	// Re-detect file type when compression is enabled.
	// This handles the case where a file was compressed (e.g. test.log → test.log.gz):
	// fingerprint matching succeeds because the decompressed content of the .gz matches the original
	// plaintext fingerprint, but the file format has changed. Reusing the old FileType and old
	// plaintext Offset with a gzip-compressed file causes ReadToEnd to seek to the wrong position
	// and read raw compressed bytes as plaintext, producing corrupted log entries.
	if f.Compression != "" {
		var newFileType string
		if compression.IsGzipFile(file, f.Logger) {
			newFileType = gzipExtension
		}
		if newFileType != m.FileType {
			r.set.Logger.Debug("File format changed",
				zap.String("old_file_type", m.FileType),
				zap.String("new_file_type", newFileType),
				zap.Int64("old_offset", m.Offset),
			)
			// Plaintext → gzip compression: the old offset represents the number of
			// decompressed bytes already consumed. Decompress the .gz
			// from byte 0 and skip that many decompressed bytes so we only emit
			// new lines.
			if m.FileType == "" && newFileType == gzipExtension {
				r.decompressedBytesToSkip = m.Offset
			}
			// Zero the persisted offset so that if ReadToEnd is skipped (e.g. due to
			// context cancellation) and Close() is called immediately, the saved
			// metadata carries Offset=0 rather than the stale plaintext value.
			m.Offset = 0
			m.FileType = newFileType
		}
	}

	if r.Fingerprint.Len() > r.fingerprintSize {
		// User has reconfigured fingerprint_size
		shorter, rereadErr := fingerprint.NewFromFile(file, r.fingerprintSize, r.compression != "", r.set.Logger)
		if rereadErr != nil {
			return nil, fmt.Errorf("reread fingerprint: %w", rereadErr)
		}
		if !r.Fingerprint.StartsWith(shorter) {
			return nil, errors.New("file truncated")
		}
		m.Fingerprint = shorter
	}

	if !f.FromBeginning {
		var info os.FileInfo
		if info, err = r.file.Stat(); err != nil {
			return nil, fmt.Errorf("stat: %w", err)
		}
		r.Offset = info.Size()
	}

	// Keep the configured max_log_size threshold (raising 1 to 2 so a single
	// UTF-16 code unit fits) so odd limits do not trigger early cuts, while
	// wholeUTF16Units aligns all emitted and consumed counts to code units.
	utf16 := f.Encoding == unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM) ||
		f.Encoding == unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM)
	if utf16 {
		if r.maxLogSize == 1 {
			r.maxLogSize = 2
		}
		// Start-at-end and old checkpoints may end partway through a unit.
		// Compressed offsets address gzip bytes, not encoded text.
		if r.FileType != gzipExtension {
			r.Offset &^= 1
		}
		r.decompressedBytesToSkip &^= 1
	}

	tokenLenFunc := m.TokenLenState.Func(f.SplitFunc)
	var lengthLimitedFunc bufio.SplitFunc
	switch {
	case utf16:
		lengthLimitedFunc = wholeUTF16Units(tokenLenFunc, &m.FlushState, f.FlushTimeout, r.maxLogSize, f.TruncateOnMaxLogSize, &m.TruncateSkipping, &r.scannerBufCap)
	case f.TruncateOnMaxLogSize:
		flushFunc := m.FlushState.Func(tokenLenFunc, f.FlushTimeout)
		lengthLimitedFunc = trim.ToLengthWithTruncate(flushFunc, r.maxLogSize, &m.TruncateSkipping)
	default:
		flushFunc := m.FlushState.Func(tokenLenFunc, f.FlushTimeout)
		lengthLimitedFunc = trim.ToLength(flushFunc, r.maxLogSize)
	}

	r.contentSplitFunc = trim.WithFunc(lengthLimitedFunc, f.TrimFunc)

	if f.HeaderConfig != nil && !m.HeaderFinalized {
		r.headerSplitFunc = f.HeaderConfig.SplitFunc
		r.headerReader, err = header.NewReader(f.TelemetrySettings, *f.HeaderConfig)
		if err != nil {
			return nil, err
		}
	}

	attributes, err := f.Attributes.Resolve(file)
	if err != nil {
		return nil, err
	}
	// Merge header attributes with file attributes by creating a new map
	// to avoid data race when the original map is accessed concurrently
	mergedAttributes := make(map[string]any, len(r.FileAttributes)+len(attributes))
	maps.Copy(mergedAttributes, r.FileAttributes)
	maps.Copy(mergedAttributes, attributes)
	r.FileAttributes = mergedAttributes

	return r, nil
}

// Keep a trailing half unit for the next read, even on a flush timeout
// or when the length limiter is skipping the rest of a truncated line.
// Track raw byte length for flush timeouts so an odd-byte partial append
// resets the timer instead of prematurely flushing an incomplete sequence.
func wholeUTF16Units(tokenLenFunc bufio.SplitFunc, flushState *flush.State, flushPeriod time.Duration, limit int, truncate bool, skipping *bool, bufCap *int) bufio.SplitFunc {
	flushEnabled := flushState != nil && flushPeriod > 0
	resetFlush := func() {
		if flushEnabled {
			flushState.LastDataChange = stanzatime.Now()
			flushState.LastDataLength = 0
		}
	}
	flushTimeout := func(data []byte, atEOF, fullBuf bool, n int) (int, []byte, error) {
		if !flushEnabled {
			return 0, nil, nil
		}
		if atEOF && len(data) == 0 {
			flushState.LastDataLength = 0
			return 0, nil, nil
		}
		if len(data) > flushState.LastDataLength {
			flushState.LastDataChange = stanzatime.Now()
			flushState.LastDataLength = len(data)
			return 0, nil, nil
		}
		// Let bufio.Scanner grow a full buffer before deciding data stalled.
		if !atEOF && fullBuf && limit > 0 && len(data) < limit {
			return 0, nil, nil
		}
		if n > 0 && stanzatime.Since(flushState.LastDataChange) > flushPeriod {
			resetFlush()
			return n, data[:n], nil
		}
		return 0, nil, nil
	}
	alignedLimit := limit &^ 1
	if !truncate || limit <= 0 {
		return func(data []byte, atEOF bool) (int, []byte, error) {
			if cap(data) > *bufCap {
				*bufCap = cap(data)
			}
			n := len(data) &^ 1
			truncatedAtEOF := atEOF && n == len(data)
			fullBuf := len(data) == cap(data) && cap(data) == *bufCap
			var advance int
			var token []byte
			var err error
			if n > 0 || len(data) == 0 {
				advance, token, err = tokenLenFunc(data[:n], truncatedAtEOF)
			}
			if err != nil {
				return advance, token, err
			}
			if advance == 0 && token == nil {
				if limit > 0 && len(data) >= limit {
					resetFlush()
					return alignedLimit, data[:alignedLimit], nil
				}
				return flushTimeout(data, atEOF, fullBuf, n)
			}
			resetFlush()
			if limit > 0 && len(token) > limit {
				return utf16SplitAdvance(data[:n], advance, token, alignedLimit), token[:alignedLimit], nil
			}
			return advance, token, nil
		}
	}
	return func(data []byte, atEOF bool) (int, []byte, error) {
		if cap(data) > *bufCap {
			*bufCap = cap(data)
		}
		// A delimiter can straddle the limit. Let the splitter see every
		// complete unit before forcing a cut.
		n := len(data) &^ 1
		truncatedAtEOF := atEOF && n == len(data)
		// Do not reuse trim.ToLengthWithTruncate's lastDataLen heuristic here:
		// an odd-byte partial read trims back to the previous even length and
		// would falsely look stalled. Also compare cap(data) to the scanner's
		// full buffer capacity (*bufCap): bufio.Scanner passes s.buf[s.start:s.end],
		// so len(data) == cap(data) holds when s.start > 0 and s.end == cap(s.buf)
		// even though the scanner can still compact s.buf and read more.
		fullBuf := len(data) == cap(data) && cap(data) == *bufCap
		var advance int
		var token []byte
		var err error
		if n > 0 || len(data) == 0 {
			advance, token, err = tokenLenFunc(data[:n], truncatedAtEOF)
		}
		if err != nil {
			if *skipping {
				*skipping = false
				return advance, nil, err
			}
			return advance, token, err
		}
		if *skipping {
			if advance > 0 || token != nil {
				*skipping = false
				resetFlush()
				return advance, nil, nil
			}
			if len(data) == limit || (len(data) >= limit && fullBuf) {
				resetFlush()
				return n, nil, nil
			}
			if truncatedAtEOF {
				*skipping = false
				resetFlush()
				return n, nil, nil
			}
			adv, tok, _ := flushTimeout(data, atEOF, fullBuf, n)
			if adv > 0 || tok != nil {
				*skipping = false
				return adv, nil, nil
			}
			return 0, nil, nil
		}
		if advance == 0 && token == nil {
			if len(data) >= limit && (len(data) == limit || fullBuf || truncatedAtEOF) {
				*skipping = true
				resetFlush()
				return alignedLimit, data[:alignedLimit], nil
			}
			adv, tok, _ := flushTimeout(data, atEOF, fullBuf, n)
			if len(tok) > limit {
				*skipping = true
				return alignedLimit, tok[:alignedLimit], nil
			}
			return adv, tok, nil
		}
		resetFlush()
		if len(token) > limit {
			return advance, token[:alignedLimit], nil
		}
		return advance, token, nil
	}
}

// utf16SplitAdvance advances past any omitted leading prefix when token aliases
// data, preserving even UTF-16 alignment and any trailing delimiter.
func utf16SplitAdvance(data []byte, advance int, token []byte, alignedLimit int) int {
	if advance <= 0 {
		return alignedLimit
	}
	prefixLen, ok := tokenOffsetInData(data, token)
	if !ok || prefixLen == 0 {
		return alignedLimit
	}
	step := (prefixLen + alignedLimit) &^ 1
	if step > advance {
		if capped := advance &^ 1; capped > 0 {
			return capped
		}
		return alignedLimit
	}
	return step
}

func tokenOffsetInData(data, token []byte) (int, bool) {
	if len(token) == 0 || len(token) > len(data) {
		return 0, false
	}
	// Fast path for standard subslices sharing data's backing array end.
	if off := cap(data) - cap(token); off >= 0 && off <= len(data)-len(token) && &data[off] == &token[0] {
		return off, true
	}
	// Fallback for three-index subslices that trim capacity.
	for i := range len(data) - len(token) + 1 {
		if &data[i] == &token[0] {
			return i, true
		}
	}
	return 0, false
}
