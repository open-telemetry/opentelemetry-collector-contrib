// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package reader

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/unicode"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/attrs"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/emittest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/fingerprint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/scanner"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/split"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/trim"
)

const (
	defaultMaxLogSize  = 1024 * 1024
	defaultFlushPeriod = 500 * time.Millisecond
)

func testFactory(t *testing.T, opts ...testFactoryOpt) (*Factory, *emittest.Sink) {
	cfg := &testFactoryCfg{
		fromBeginning:     true,
		fingerprintSize:   fingerprint.DefaultSize,
		initialBufferSize: scanner.DefaultBufferSize,
		maxLogSize:        defaultMaxLogSize,
		encoding:          unicode.UTF8,
		trimFunc:          trim.Whitespace,
		flushPeriod:       defaultFlushPeriod,
		sinkChanSize:      100,
		attributes: attrs.Resolver{
			IncludeFileName: true,
		},
	}
	for _, opt := range opts {
		opt(cfg)
	}

	splitFunc, err := cfg.splitCfg.Func(cfg.encoding, false, cfg.maxLogSize)
	require.NoError(t, err)

	sink := emittest.NewSink(emittest.WithCallBuffer(cfg.sinkChanSize))
	return &Factory{
		TelemetrySettings:    componenttest.NewNopTelemetrySettings(),
		FromBeginning:        cfg.fromBeginning,
		FingerprintSize:      cfg.fingerprintSize,
		InitialBufferSize:    cfg.initialBufferSize,
		MaxLogSize:           cfg.maxLogSize,
		TruncateOnMaxLogSize: cfg.truncateOnMaxLogSize,
		Encoding:             cfg.encoding,
		SplitFunc:            splitFunc,
		TrimFunc:             cfg.trimFunc,
		FlushTimeout:         cfg.flushPeriod,
		EmitFunc:             sink.Callback,
		Attributes:           cfg.attributes,
		Compression:          cfg.compression,
	}, sink
}

type testFactoryOpt func(*testFactoryCfg)

type testFactoryCfg struct {
	fromBeginning        bool
	fingerprintSize      int
	initialBufferSize    int
	maxLogSize           int
	truncateOnMaxLogSize bool
	encoding             encoding.Encoding
	splitCfg             split.Config
	trimFunc             trim.Func
	flushPeriod          time.Duration
	sinkChanSize         int
	attributes           attrs.Resolver
	compression          string
}

func withFingerprintSize(size int) testFactoryOpt {
	return func(c *testFactoryCfg) {
		c.fingerprintSize = size
	}
}

func withSplitConfig(cfg split.Config) testFactoryOpt {
	return func(c *testFactoryCfg) {
		c.splitCfg = cfg
	}
}

func withInitialBufferSize(size int) testFactoryOpt {
	return func(c *testFactoryCfg) {
		c.initialBufferSize = size
	}
}

func withMaxLogSize(size int) testFactoryOpt {
	return func(c *testFactoryCfg) {
		c.maxLogSize = size
	}
}

func withTruncateOnMaxLogSize(truncate bool) testFactoryOpt {
	return func(c *testFactoryCfg) {
		c.truncateOnMaxLogSize = truncate
	}
}

func withFlushPeriod(flushPeriod time.Duration) testFactoryOpt {
	return func(c *testFactoryCfg) {
		c.flushPeriod = flushPeriod
	}
}

func withSinkChanSize(n int) testFactoryOpt {
	return func(c *testFactoryCfg) {
		c.sinkChanSize = n
	}
}

func fromEnd() testFactoryOpt {
	return func(c *testFactoryCfg) {
		c.fromBeginning = false
	}
}

func withCompression(c string) testFactoryOpt {
	return func(cfg *testFactoryCfg) {
		cfg.compression = c
	}
}

func TestStartAt(t *testing.T) {
	tempDir := t.TempDir()
	temp := filetest.OpenTemp(t, tempDir)
	content := "some text\n"
	_, err := temp.WriteString(content)
	require.NoError(t, err)

	f, _ := testFactory(t, withFingerprintSize(len(content)*2))
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err := f.NewReader(temp, fp)
	require.NoError(t, err)
	assert.Equal(t, int64(0), r.Offset)

	f, _ = testFactory(t, withFingerprintSize(len(content)/2), fromEnd())
	fp, err = f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err = f.NewReader(temp, fp)
	require.NoError(t, err)
	assert.Equal(t, int64(len(content)), r.Offset)

	f, _ = testFactory(t, withFingerprintSize(len(content)/2))
	fp, err = f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err = f.NewReader(temp, fp)
	require.NoError(t, err)
	assert.Equal(t, int64(0), r.Offset)

	f, _ = testFactory(t, withFingerprintSize(len(content)/2), fromEnd())
	fp, err = f.NewFingerprint(temp)
	require.NoError(t, err)
	r, err = f.NewReader(temp, fp)
	require.NoError(t, err)
	assert.Equal(t, int64(len(content)), r.Offset)
}

// TestNewReaderFromMetadataConcurrentAccess tests that FileAttributes map
// is not mutated in place, which would cause data races when the metadata
// is accessed concurrently (e.g., by test assertions or persistence).
func TestNewReaderFromMetadataConcurrentAccess(t *testing.T) {
	tempDir := t.TempDir()
	temp := filetest.OpenTemp(t, tempDir)
	content := "test log line\n"
	_, err := temp.WriteString(content)
	require.NoError(t, err)

	f, _ := testFactory(t)
	fp, err := f.NewFingerprint(temp)
	require.NoError(t, err)

	// Create initial reader
	r1, err := f.NewReader(temp, fp)
	require.NoError(t, err)

	// Get metadata (simulating persistence or reader recycling)
	metadata := r1.Close()

	// Store original map reference to detect if it's mutated
	originalAttrs := metadata.FileAttributes
	originalLen := len(originalAttrs)

	// Create a done channel for synchronization
	done := make(chan bool)

	// Goroutine 1: Continuously read the FileAttributes map
	// (simulating test assertions or persistence reading)
	go func() {
		defer func() { done <- true }()
		for range 100 {
			// This simulates what reflect.DeepEqual does in test assertions
			_ = len(originalAttrs)
			for k, v := range originalAttrs {
				_ = k
				_ = v
			}
			time.Sleep(time.Microsecond)
		}
	}()

	// Goroutine 2: Create new reader from metadata
	// (simulating the polling goroutine calling NewReaderFromMetadata)
	go func() {
		defer func() { done <- true }()
		for range 100 {
			temp2 := filetest.OpenFile(t, temp.Name())
			_, err := f.NewReaderFromMetadata(temp2, metadata)
			if err != nil {
				t.Errorf("NewReaderFromMetadata failed: %v", err)
			}
			time.Sleep(time.Microsecond)
		}
	}()

	// Wait for both goroutines to complete
	<-done
	<-done

	// Verify that the original map was not mutated
	// (it should still have the same length, though a new map may have been created)
	require.Len(t, originalAttrs, originalLen,
		"Original FileAttributes map should not be mutated")
}

// TestNewReaderFromMetadataAfterCompression is a regression test for
// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/46105.
//
// When a plaintext log file is compressed (e.g. test.log → test.log.gz),
// fingerprint matching succeeds because the decompressed content of the .gz begins with
// the same bytes as the original plaintext fingerprint. However, the file format has
// changed. NewReaderFromMetadata must re-detect the file type, store the old plaintext
// offset as decompressedBytesToSkip, and zero the persisted offset. createGzipReader
// then decompresses from byte 0 and discards the already-consumed bytes, so only new
// content is emitted — no corruption and no duplicate log entries.
func TestNewReaderFromMetadataAfterCompression(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	lines := []string{
		"{'message': 'Log line 1'}",
		"{'message': 'Log line 2'}",
		"{'message': 'Log line 3'}",
		"{'message': 'Log line 4'}",
	}

	// Create and fully read the original plaintext file (lines 1-2).
	plaintextFile := filetest.OpenTempWithPattern(t, tempDir, "test*.log")
	filetest.WriteString(t, plaintextFile, lines[0]+"\n"+lines[1]+"\n")

	f, sink := testFactory(t, withCompression("auto"))

	fp, err := f.NewFingerprint(plaintextFile)
	require.NoError(t, err)

	r, err := f.NewReader(plaintextFile, fp)
	require.NoError(t, err)
	assert.Empty(t, r.FileType, "plaintext file should have empty FileType")

	r.ReadToEnd(t.Context())
	sink.ExpectTokens(t, []byte(lines[0]), []byte(lines[1]))

	// Save metadata: Offset > 0, FileType == "" (plaintext).
	oldMeta := r.Close()
	require.Positive(t, oldMeta.Offset, "offset should be > 0 after reading plaintext file")
	require.Empty(t, oldMeta.FileType, "old FileType should be empty (plaintext)")

	// Simulate rotation+compression — write a .gz containing 4 lines.
	gzipPath := filepath.Join(tempDir, "test.log.gz")
	gzipFile, err := os.Create(gzipPath)
	require.NoError(t, err)
	gzWriter := gzip.NewWriter(gzipFile)
	_, err = gzWriter.Write([]byte(strings.Join(lines, "\n") + "\n"))
	require.NoError(t, err)
	require.NoError(t, gzWriter.Close())
	require.NoError(t, gzipFile.Close())

	// Open the .gz file and call NewReaderFromMetadata with the old plaintext metadata,
	// exactly as the rotation-matching logic does.
	gzipFileRead, err := os.Open(gzipPath)
	require.NoError(t, err)
	defer func() { require.NoError(t, gzipFileRead.Close()) }()

	newReader, err := f.NewReaderFromMetadata(gzipFileRead, oldMeta)
	require.NoError(t, err)

	// FileType must be updated and Offset must be zeroed (the stale plaintext
	// value is moved into decompressedBytesToSkip, not kept as Offset).
	assert.Equal(t, ".gz", newReader.FileType, "FileType must be updated to .gz after compression")
	assert.Equal(t, int64(0), newReader.Offset, "Offset must be zeroed when transitioning from plaintext to gzip")

	// ReadToEnd must correctly decode only the new lines without corruption or duplicates.
	// The decompressedBytesToSkip mechanism decompresses from byte 0 and discards the
	// bytes for lines 1-2 that were already consumed from the plaintext file.
	newReader.ReadToEnd(t.Context())
	sink.ExpectTokens(t, []byte(lines[2]), []byte(lines[3]))
}

// TestNewReaderFromMetadataGzipFingerprintCollision is a regression test for
// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50167.
// Two different gzip files can share a fingerprint. One must not reuse the other's offset.
func TestNewReaderFromMetadataGzipFingerprintCollision(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Shared prefix is larger than the fingerprint size, so both files have the same fingerprint.
	var shared []string
	for i := range 20 {
		shared = append(shared, "shared line "+strings.Repeat("x", 40)+" "+string(rune('a'+i)))
	}
	aLines := append(append([]string{}, shared...), "a only line")
	bLines := append([]string{}, shared...)
	for i := range 50 {
		// Distinct content so b.log.gz compresses to more bytes than a.log.gz.
		bLines = append(bLines, "b only line "+strings.Repeat(string(rune('A'+i%26)), i%37+1)+" "+time.Duration(i*7919).String())
	}

	writeGzip := func(name string, lines []string) string {
		path := filepath.Join(tempDir, name)
		file, err := os.Create(path)
		require.NoError(t, err)
		gzWriter := gzip.NewWriter(file)
		_, err = gzWriter.Write([]byte(strings.Join(lines, "\n") + "\n"))
		require.NoError(t, err)
		require.NoError(t, gzWriter.Close())
		require.NoError(t, file.Close())
		return path
	}
	toTokens := func(lines []string) [][]byte {
		out := make([][]byte, 0, len(lines))
		for _, l := range lines {
			out = append(out, []byte(l))
		}
		return out
	}

	aPath := writeGzip("a.log.gz", aLines)
	bPath := writeGzip("b.log.gz", bLines)

	aInfo, err := os.Stat(aPath)
	require.NoError(t, err)
	bInfo, err := os.Stat(bPath)
	require.NoError(t, err)
	require.Greater(t, bInfo.Size(), aInfo.Size(), "b must be larger so a's offset falls inside b")

	f, sink := testFactory(t, withCompression("gzip"), withFingerprintSize(512))

	aFile, err := os.Open(aPath)
	require.NoError(t, err)
	aFP, err := f.NewFingerprint(aFile)
	require.NoError(t, err)
	aReader, err := f.NewReader(aFile, aFP)
	require.NoError(t, err)
	aReader.ReadToEnd(t.Context())
	sink.ExpectTokens(t, toTokens(aLines)...)
	aMeta := aReader.Close()
	require.Equal(t, aInfo.Size(), aMeta.Offset)

	bFile, err := os.Open(bPath)
	require.NoError(t, err)
	defer func() { require.NoError(t, bFile.Close()) }()
	bFP, err := f.NewFingerprint(bFile)
	require.NoError(t, err)
	require.True(t, bFP.StartsWith(aMeta.Fingerprint), "fingerprints must collide for this test to be meaningful")

	// The fingerprint matches, so a's metadata is handed to b exactly as file.go does.
	bReader, err := f.NewReaderFromMetadata(bFile, aMeta)
	require.NoError(t, err)
	assert.Equal(t, int64(0), bReader.Offset, "offset belonging to a different gzip file must not be reused")

	bReader.ReadToEnd(t.Context())
	sink.ExpectTokens(t, toTokens(bLines)...)
}

// TestNewReaderFromMetadataGzipAppendedMember verifies that a valid gzip offset (the start of a
// newly appended gzip member) is still honored, so only the appended content is emitted.
func TestNewReaderFromMetadataGzipAppendedMember(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "test.log.gz")
	write := func(flag int, content string) {
		file, err := os.OpenFile(path, flag, 0o600)
		require.NoError(t, err)
		gzWriter := gzip.NewWriter(file)
		_, err = gzWriter.Write([]byte(content))
		require.NoError(t, err)
		require.NoError(t, gzWriter.Close())
		require.NoError(t, file.Close())
	}
	write(os.O_CREATE|os.O_WRONLY|os.O_TRUNC, "line1\nline2\n")

	f, sink := testFactory(t, withCompression("gzip"))
	file, err := os.Open(path)
	require.NoError(t, err)
	fp, err := f.NewFingerprint(file)
	require.NoError(t, err)
	r, err := f.NewReader(file, fp)
	require.NoError(t, err)
	r.ReadToEnd(t.Context())
	sink.ExpectTokens(t, []byte("line1"), []byte("line2"))
	meta := r.Close()

	write(os.O_WRONLY|os.O_APPEND, "line3\n")

	appended, err := os.Open(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, appended.Close()) }()
	r2, err := f.NewReaderFromMetadata(appended, meta)
	require.NoError(t, err)
	assert.Positive(t, r2.Offset, "offset at a gzip member boundary must be kept")
	r2.ReadToEnd(t.Context())
	sink.ExpectTokens(t, []byte("line3"))
}

// TestNewReaderFromMetadataGzipFingerprintCollisionSmallerFile covers a colliding
// file that is smaller than the one whose offset it inherits.
func TestNewReaderFromMetadataGzipFingerprintCollisionSmallerFile(t *testing.T) {
	t.Parallel()

	shared := make([]string, 0, 20)
	for i := range 20 {
		shared = append(shared, "shared line "+strings.Repeat("x", 40)+" "+string(rune('a'+i)))
	}
	smallLines := append(append([]string{}, shared...), "small only line")
	bigLines := append([]string{}, shared...)
	for i := range 50 {
		bigLines = append(bigLines, "big only line "+strings.Repeat(string(rune('A'+i%26)), i%37+1)+" "+time.Duration(i*7919).String())
	}

	tempDir := t.TempDir()
	write := func(name string, lines []string) string {
		path := filepath.Join(tempDir, name)
		file, err := os.Create(path)
		require.NoError(t, err)
		gzWriter := gzip.NewWriter(file)
		_, err = gzWriter.Write([]byte(strings.Join(lines, "\n") + "\n"))
		require.NoError(t, err)
		require.NoError(t, gzWriter.Close())
		require.NoError(t, file.Close())
		return path
	}
	tokens := func(lines []string) [][]byte {
		out := make([][]byte, 0, len(lines))
		for _, l := range lines {
			out = append(out, []byte(l))
		}
		return out
	}

	bigPath := write("big.log.gz", bigLines)
	smallPath := write("small.log.gz", smallLines)
	bigInfo, err := os.Stat(bigPath)
	require.NoError(t, err)
	smallInfo, err := os.Stat(smallPath)
	require.NoError(t, err)
	require.Greater(t, bigInfo.Size(), smallInfo.Size())

	f, sink := testFactory(t, withCompression("gzip"), withFingerprintSize(512))

	// bigReader.Close() below closes bigFile.
	bigFile, err := os.Open(bigPath)
	require.NoError(t, err)
	bigFP, err := f.NewFingerprint(bigFile)
	require.NoError(t, err)
	bigReader, err := f.NewReader(bigFile, bigFP)
	require.NoError(t, err)
	bigReader.ReadToEnd(t.Context())
	sink.ExpectTokens(t, tokens(bigLines)...)
	bigMeta := bigReader.Close()

	smallFile, err := os.Open(smallPath)
	require.NoError(t, err)
	defer func() { require.NoError(t, smallFile.Close()) }()
	smallFP, err := f.NewFingerprint(smallFile)
	require.NoError(t, err)
	require.True(t, smallFP.StartsWith(bigMeta.Fingerprint))
	require.Greater(t, bigMeta.Offset, smallInfo.Size())

	smallReader, err := f.NewReaderFromMetadata(smallFile, bigMeta)
	require.NoError(t, err)
	assert.Equal(t, int64(0), smallReader.Offset, "offset past the end of the file must be reset")

	smallReader.ReadToEnd(t.Context())
	sink.ExpectTokens(t, tokens(smallLines)...)
}
