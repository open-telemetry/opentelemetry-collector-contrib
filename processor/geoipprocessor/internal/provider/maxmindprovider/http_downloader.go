// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider"

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zip"
)

const (
	// defaultClientTimeout bounds one database download.
	defaultClientTimeout = 5 * time.Minute
	// defaultMaxDownloadSize limits the response body size and the database size.
	// 256 MiB is ~2x GeoIP2-City (up to ~127 MB), sized only for the supported City databases.
	defaultMaxDownloadSize = 256 << 20
)

// magic numbers and offsets for gzip, zip and tar, used to detect the archive type.
const (
	// gzipMagic is the gzip ID (1f 8b) and the deflate method (08).
	gzipMagic = "\x1f\x8b\x08"
	// zipMagic is the signature of a zip local file header.
	zipMagic = "PK\x03\x04"
	// emptyZipMagic is the end-of-central-directory signature of an empty zip.
	emptyZipMagic = "PK\x05\x06"
	// tarMagic is the POSIX ustar magic, found at tarMagicOffset.
	tarMagic = "ustar"
	// tarMagicOffset is the offset of the magic field in a tar header.
	tarMagicOffset = 257
)

var (
	errNoMMDBInArchive  = errors.New("no .mmdb file found in archive")
	errDownloadTooLarge = errors.New("database download exceeds size limit")
	errArchiveTooLarge  = errors.New("decompressed archive exceeds size limit")
	errDatabaseTooLarge = errors.New("decompressed database exceeds size limit")
	errEmptyDatabase    = errors.New("database is empty")
	// errNotModified is returned by Download when the database still matches
	// the given dbVersion. Nothing is written to w.
	errNotModified = errors.New("database not modified")
)

// dbVersion holds the raw ETag and Last-Modified headers of a downloaded
// database. Download sends them back unchanged in a conditional GET.
type dbVersion struct {
	etag         string
	lastModified string
}

// httpDownloader downloads the database over HTTP.
type httpDownloader struct {
	client  *http.Client
	maxSize int64
	// dir holds the temporary copy of a zip download.
	dir string
}

// newHTTPDownloader returns a downloader whose requests time out after
// clientTimeout and that rejects downloads larger than maxSize bytes.
// A zip download is copied to a temporary file in dir.
func newHTTPDownloader(clientTimeout time.Duration, maxSize int64, dir string) *httpDownloader {
	return &httpDownloader{
		client:  &http.Client{Timeout: clientTimeout},
		maxSize: maxSize,
		dir:     dir,
	}
}

// Download downloads the database at rawURL and writes the .mmdb bytes to w.
// It returns the version of the written database.
//
// When prev is set, Download sends a conditional GET. A 304, or a 2xx with
// the same ETag, returns errNotModified.
//
// The response may be a tar.gz, tar, gzip, zip, or raw .mmdb stream. Returned
// errors never contain the URL. On error, w may already hold a part of the
// database.
func (d *httpDownloader) Download(ctx context.Context, rawURL string, prev dbVersion, w io.Writer) (dbVersion, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		err = redactURLError(err)
		return dbVersion{}, fmt.Errorf("creating request: %w", err)
	}
	if prev.etag != "" {
		req.Header.Set("If-None-Match", prev.etag)
	}
	if prev.lastModified != "" {
		req.Header.Set("If-Modified-Since", prev.lastModified)
	}

	resp, err := d.client.Do(req)
	if err != nil {
		err = redactURLError(err)
		return dbVersion{}, fmt.Errorf("requesting database: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && prev != (dbVersion{}) {
		return dbVersion{}, errNotModified
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return dbVersion{}, fmt.Errorf("unexpected status code %d", resp.StatusCode)
	}
	// Some servers ignore If-None-Match but send the same ETag. Return before
	// reading the body, so that closing it stops the transfer.
	if prev.etag != "" && resp.Header.Get("ETag") == prev.etag {
		return dbVersion{}, errNotModified
	}
	// Fail before reading the body when the server reports its size. The
	// size is -1 when unknown, and the reads below still enforce the limit.
	if resp.ContentLength > d.maxSize {
		return dbVersion{}, errDownloadTooLarge
	}

	// Allow one byte past maxSize, so that body.N == 0 means the body is too
	// large. A raw database is then not written truncated without an error.
	body := &io.LimitedReader{R: resp.Body, N: d.maxSize + 1}
	err = extractMMDB(body, w, d.maxSize, d.dir)
	if body.N == 0 {
		// extractMMDB may fail first on the cut-off body, for example with
		// io.ErrUnexpectedEOF. Report the cause instead.
		return dbVersion{}, errDownloadTooLarge
	}
	if err != nil {
		err = redactURLError(err)
		return dbVersion{}, err
	}
	return dbVersion{etag: resp.Header.Get("ETag"), lastModified: resp.Header.Get("Last-Modified")}, nil
}

// extractMMDB writes the database in r to w. r may be a tar.gz, tar, gzip,
// zip, or raw .mmdb stream. maxSize limits the decompressed archive and the
// database written to w.
// Relies on io.Copy to stream the database to w in chunks of up to 32 KiB,
// so memory use does not grow with the download size.
// A zip is first copied to a temporary file in dir, because its index is at the end.
func extractMMDB(r io.Reader, w io.Writer, maxSize int64, dir string) error {
	content := bufio.NewReader(r)

	// extract non gzip content directly
	if !hasPrefix(content, gzipMagic) {
		return extractArchive(content, w, maxSize, dir)
	}

	gz, err := gzip.NewReader(content)
	if err != nil {
		return fmt.Errorf("reading gzip: %w", err)
	}
	defer gz.Close()

	// Limit the decompressed archive.
	// Allow one byte past maxSize, so that archive.N == 0 means it is too large.
	archive := &io.LimitedReader{R: gz, N: maxSize + 1}
	err = extractArchive(bufio.NewReader(archive), w, maxSize, dir)
	if archive.N == 0 {
		// extractArchive may fail first on the cut-off archive, for example
		// with io.ErrUnexpectedEOF. Report the cause instead.
		return errArchiveTooLarge
	}
	return err
}

// extractArchive writes the database in the decompressed stream content to
// w. content may be a tar, zip, or raw .mmdb stream.
func extractArchive(content *bufio.Reader, w io.Writer, maxSize int64, dir string) error {
	var db io.Reader = content
	switch {
	case hasPrefix(content, zipMagic) || hasPrefix(content, emptyZipMagic):
		tmpZipFile, err := os.CreateTemp(dir, "otelcol-geoip-*.zip")
		if err != nil {
			return fmt.Errorf("creating zip file: %w", err)
		}
		// The file is only a copy of the download, so its errors are ignored.
		defer func() {
			_ = tmpZipFile.Close()
			_ = os.Remove(tmpZipFile.Name())
		}()
		entry, err := findZipMMDB(content, tmpZipFile, maxSize)
		if err != nil {
			return err
		}
		defer entry.Close()
		db = entry
	case isTar(content):
		var err error
		db, err = findTarMMDB(content)
		if err != nil {
			return err
		}
	}

	// Copy the database to w (which may be a file or a buffer) and limit the copied size to maxSize.
	// Copy one byte past maxSize to tell a database over the limit from one
	// of exactly maxSize.
	n, err := io.Copy(w, io.LimitReader(db, maxSize+1))
	if err != nil {
		return fmt.Errorf("writing database: %w", err)
	}
	if n > maxSize {
		return errDatabaseTooLarge
	}
	if n == 0 {
		return errEmptyDatabase
	}

	// Read the rest of the stream so that gzip verifies its checksum.
	// A tar database entry ends before the gzip trailer.
	_, err = io.Copy(io.Discard, content)
	if err != nil {
		return fmt.Errorf("reading archive: %w", err)
	}
	return nil
}

// findTarMMDB returns a reader for the first .mmdb entry of the tar stream r.
func findTarMMDB(r io.Reader) (io.Reader, error) {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, errNoMMDBInArchive
		}
		if err != nil {
			return nil, fmt.Errorf("reading tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg && isMMDBName(hdr.Name) {
			return tr, nil
		}
	}
}

// findZipMMDB copies up to maxSize bytes of the zip stream to tmpZipFile and
// returns a reader for the first .mmdb entry, which verifies its CRC-32.
func findZipMMDB(r io.Reader, tmpZipFile *os.File, maxSize int64) (io.ReadCloser, error) {
	n, err := io.Copy(tmpZipFile, io.LimitReader(r, maxSize+1))
	if err != nil {
		return nil, fmt.Errorf("writing zip file: %w", err)
	}
	if n > maxSize {
		return nil, errArchiveTooLarge
	}
	zr, err := zip.NewReader(tmpZipFile, n)
	if err != nil {
		return nil, fmt.Errorf("reading zip: %w", err)
	}
	for _, f := range zr.File {
		if f.Mode().IsRegular() && isMMDBName(f.Name) {
			return f.Open()
		}
	}
	return nil, errNoMMDBInArchive
}

// isMMDBName reports whether name has a .mmdb extension in any case. It
// skips the AppleDouble "._" metadata files that macOS adds.
func isMMDBName(name string) bool {
	base := path.Base(name)
	return strings.EqualFold(path.Ext(base), ".mmdb") && !strings.HasPrefix(base, "._")
}

// hasPrefix reports whether br starts with prefix.
func hasPrefix(br *bufio.Reader, prefix string) bool {
	// A short or failed peek means no match. Read errors are returned by the
	// next read.
	b, _ := br.Peek(len(prefix))
	return string(b) == prefix
}

// isTar reports whether br starts with a POSIX tar header.
func isTar(br *bufio.Reader) bool {
	// A short or failed peek means the stream is not tar. Read errors are
	// returned by the next read.
	b, _ := br.Peek(tarMagicOffset + len(tarMagic))
	return len(b) == tarMagicOffset+len(tarMagic) && string(b[tarMagicOffset:]) == tarMagic
}

// redactURLError returns the cause of a *url.Error, which contains the URL and
// its credentials. Other errors are returned unchanged.
func redactURLError(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err
	}
	return err
}
