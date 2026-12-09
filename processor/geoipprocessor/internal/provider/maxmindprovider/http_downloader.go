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
	"path"
	"strings"
	"time"

	"github.com/klauspost/compress/gzip"
)

const (
	// defaultClientTimeout bounds one database download.
	defaultClientTimeout = 5 * time.Minute
	// defaultMaxDownloadSize limits the response body size and the database size.
	// 256 MiB is ~2x GeoIP2-City (up to ~127 MB), sized only for the supported City databases.
	defaultMaxDownloadSize = 256 << 20
)

// magic numbers and offsets for gzip and tar, used to detect the archive type.
const (
	// gzipMagic is the gzip ID (1f 8b) and the deflate method (08).
	gzipMagic = "\x1f\x8b\x08"
	// tarMagic is the POSIX ustar magic, found at tarMagicOffset.
	tarMagic = "ustar"
	// tarMagicOffset is the offset of the magic field in a tar header.
	tarMagicOffset = 257
)

var (
	errNoMMDBInArchive  = errors.New("no .mmdb file found in archive")
	errDownloadTooLarge = errors.New("database download exceeds size limit")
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
}

// newHTTPDownloader returns a downloader whose requests time out after
// clientTimeout and that rejects downloads larger than maxSize bytes.
func newHTTPDownloader(clientTimeout time.Duration, maxSize int64) *httpDownloader {
	return &httpDownloader{
		client:  &http.Client{Timeout: clientTimeout},
		maxSize: maxSize,
	}
}

// Download downloads the database at rawURL and writes the .mmdb bytes to w.
// It returns the version of the written database.
//
// When prev is set, Download sends a conditional GET. A 304 returns
// errNotModified.
//
// The response may be a tar.gz, tar, gzip, or raw .mmdb stream. Returned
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
	// Fail before reading the body when the server reports its size. The
	// size is -1 when unknown, and the reads below still enforce the limit.
	if resp.ContentLength > d.maxSize {
		return dbVersion{}, errDownloadTooLarge
	}

	// Allow one byte past maxSize, so that body.N == 0 means the body is too
	// large. A raw database is then not written truncated without an error.
	body := &io.LimitedReader{R: resp.Body, N: d.maxSize + 1}
	err = extractMMDB(body, w, d.maxSize)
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

// extractMMDB writes the database in r to w. r may be a tar.gz, tar, gzip, or
// raw .mmdb stream. maxSize limits the database written to w.
// Relies on io.Copy to stream the database to w in chunks of up to 32 KiB,
// so memory use does not grow with the download size.
func extractMMDB(r io.Reader, w io.Writer, maxSize int64) error {
	content := bufio.NewReader(r)
	if isGzip(content) {
		gz, err := gzip.NewReader(content)
		if err != nil {
			return fmt.Errorf("reading gzip: %w", err)
		}
		defer gz.Close()
		content = bufio.NewReader(gz)
	}

	var db io.Reader = content
	if isTar(content) {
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
		// Skip the AppleDouble "._" metadata files that macOS tar adds.
		name := path.Base(hdr.Name)
		if hdr.Typeflag == tar.TypeReg && strings.HasSuffix(name, ".mmdb") && !strings.HasPrefix(name, "._") {
			return tr, nil
		}
	}
}

// isGzip reports whether br starts with the gzip magic number.
func isGzip(br *bufio.Reader) bool {
	// A short or failed peek means the stream is not gzip. Read errors are
	// returned by the next read.
	b, _ := br.Peek(len(gzipMagic))
	return string(b) == gzipMagic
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
