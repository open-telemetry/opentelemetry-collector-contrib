// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/oschwald/geoip2-golang/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider/testdata"
)

func TestHTTPDownloader(t *testing.T) {
	t.Parallel()

	// generate test databases
	db := readTestDB(t)
	dbEntry := archiveEntry{name: "GeoLite2-City_20260101/GeoLite2-City.mmdb", body: db}
	license := archiveEntry{name: "GeoLite2-City_20260101/LICENSE.txt", body: []byte("license")}

	// macOS tar adds an AppleDouble "._" entry before each file with extended attributes.
	appleDouble := archiveEntry{name: "GeoLite2-City_20260101/._GeoLite2-City.mmdb", body: []byte("metadata")}
	tarGz := gzipBytes(t, tarBytes(t, license, appleDouble, dbEntry))
	badChecksum := bytes.Clone(tarGz)
	badChecksum[len(badChecksum)-8] ^= 0xff // The gzip trailer is CRC-32 then size.
	badTarHeader := tarBytes(t, dbEntry)
	badTarHeader[148] ^= 1 // The tar header checksum field is at offset 148.
	zipDB := zipBytes(t, dbEntry)
	badZipChecksum := bytes.Clone(zipDB)
	centralDir := bytes.LastIndex(badZipChecksum, []byte("PK\x01\x02"))
	require.NotEqual(t, -1, centralDir)
	badZipChecksum[centralDir+16] ^= 0xff // The CRC-32 is at offset 16 in the central directory header.

	padding := make([]archiveEntry, 256)
	for i := range padding {
		padding[i] = archiveEntry{name: "padding"}
	}
	largeZip := zipBytes(t, append([]archiveEntry{dbEntry}, padding...)...)
	wrappedZip := gzipBytes(t, largeZip)
	zipLimit := int64(max(len(db), len(wrappedZip)))
	require.Greater(t, int64(len(largeZip)), zipLimit)

	const (
		etag         = `"799cc79f93ed355009a80109d56f339f"`
		newETag      = `"499f17d1d6f878e00098a5bdcc50843a"`
		lastModified = "Wed, 09 Dec 2026 00:01:15 GMT"
	)

	testCases := []struct {
		name   string
		status int
		// header is set on the response.
		header   map[string]string
		body     []byte
		prev     dbVersion
		userinfo *url.Userinfo
		// rawURL replaces the test server URL.
		rawURL       string
		closedServer bool
		// maxSize replaces defaultMaxDownloadSize when not zero.
		maxSize     int64
		wantVersion dbVersion
		// wantIfNoneMatch and wantIfModifiedSince are the conditional
		// headers of the request.
		wantIfNoneMatch     string
		wantIfModifiedSince string
		wantErr             string
	}{
		{
			name:   "tar.gz skips other entries",
			status: http.StatusOK,
			body:   tarGz,
		},
		{
			name:   "tar",
			status: http.StatusOK,
			body:   tarBytes(t, dbEntry),
		},
		{
			// The .mmdb extension match ignores case.
			name:   "zip skips other entries",
			status: http.StatusOK,
			body:   zipBytes(t, license, appleDouble, archiveEntry{name: "GeoLite2-City.MMDB", body: db}),
		},
		{
			name:    "zip without database",
			status:  http.StatusOK,
			body:    zipBytes(t, license),
			wantErr: errNoMMDBInArchive.Error(),
		},
		{
			name:    "empty zip",
			status:  http.StatusOK,
			body:    zipBytes(t),
			wantErr: errNoMMDBInArchive.Error(),
		},
		{
			name:   "gzip-wrapped zip",
			status: http.StatusOK,
			body:   gzipBytes(t, zipDB),
		},
		{
			name:    "gzip-wrapped zip exceeds staging size limit",
			status:  http.StatusOK,
			body:    wrappedZip,
			maxSize: zipLimit,
			wantErr: errArchiveTooLarge.Error(),
		},
		{
			name:    "zip with bad checksum",
			status:  http.StatusOK,
			body:    badZipChecksum,
			wantErr: "checksum",
		},
		{
			// The index is at the end, so a cut-off zip cannot be read.
			name:    "truncated zip",
			status:  http.StatusOK,
			body:    zipBytes(t, dbEntry)[:100],
			wantErr: "reading zip",
		},
		{
			name:   "gzip",
			status: http.StatusOK,
			body:   gzipBytes(t, db),
		},
		{
			name:   "raw",
			status: http.StatusOK,
			body:   db,
		},
		{
			name:        "returns version",
			status:      http.StatusOK,
			header:      map[string]string{"ETag": etag, "Last-Modified": lastModified},
			body:        tarGz,
			wantVersion: dbVersion{etag: etag, lastModified: lastModified},
		},
		{
			name:                "conditional GET not modified",
			status:              http.StatusNotModified,
			header:              map[string]string{"ETag": etag},
			prev:                dbVersion{etag: etag, lastModified: lastModified},
			wantIfNoneMatch:     etag,
			wantIfModifiedSince: lastModified,
			wantErr:             errNotModified.Error(),
		},
		{
			// Some servers ignore If-None-Match.
			name:            "200 with same ETag is not modified",
			status:          http.StatusOK,
			header:          map[string]string{"ETag": etag},
			body:            tarGz,
			prev:            dbVersion{etag: etag},
			wantIfNoneMatch: etag,
			wantErr:         errNotModified.Error(),
		},
		{
			name:                "conditional GET with new database",
			status:              http.StatusOK,
			header:              map[string]string{"ETag": newETag, "Last-Modified": lastModified},
			body:                tarGz,
			prev:                dbVersion{etag: etag, lastModified: lastModified},
			wantVersion:         dbVersion{etag: newETag, lastModified: lastModified},
			wantIfNoneMatch:     etag,
			wantIfModifiedSince: lastModified,
		},
		{
			name:    "not modified without previous version",
			status:  http.StatusNotModified,
			wantErr: "unexpected status code 304",
		},
		{
			name:    "archive without database",
			status:  http.StatusOK,
			body:    gzipBytes(t, tarBytes(t, license)),
			wantErr: errNoMMDBInArchive.Error(),
		},
		{
			name:    "truncated gzip",
			status:  http.StatusOK,
			body:    tarGz[:len(tarGz)/2],
			wantErr: "unexpected EOF",
		},
		{
			name:    "tar.gz with bad checksum",
			status:  http.StatusOK,
			body:    badChecksum,
			wantErr: "invalid checksum",
		},
		{
			name:    "empty response",
			status:  http.StatusOK,
			wantErr: errEmptyDatabase.Error(),
		},
		{
			name:    "server error",
			status:  http.StatusInternalServerError,
			wantErr: "unexpected status code 500",
		},
		{
			name:         "request error does not leak credentials",
			userinfo:     url.UserPassword("user", "secret"),
			closedServer: true,
			wantErr:      "requesting database",
		},
		{
			name:    "invalid url does not leak credentials",
			rawURL:  "http://user:secret@[::1",
			wantErr: "creating request",
		},
		{
			// The short body proves that the body is not read.
			name:    "Content-Length over size limit",
			status:  http.StatusOK,
			header:  map[string]string{"Content-Length": "101"},
			body:    []byte("short"),
			maxSize: 100,
			wantErr: errDownloadTooLarge.Error(),
		},
		{
			name:    "raw response too large",
			status:  http.StatusOK,
			body:    db,
			maxSize: 100,
			wantErr: errDownloadTooLarge.Error(),
		},
		{
			// The database fits, but the entry before it does not.
			name:    "archive too large",
			status:  http.StatusOK,
			body:    tarBytes(t, archiveEntry{name: "junk", body: make([]byte, len(db))}, dbEntry),
			maxSize: int64(len(db)),
			wantErr: errDownloadTooLarge.Error(),
		},
		{
			name:    "decompressed stream too large",
			status:  http.StatusOK,
			body:    gzipBytes(t, make([]byte, 10_000)),
			maxSize: 1_000,
			wantErr: errArchiveTooLarge.Error(),
		},
		{
			// The download and the database fit, but the decompressed entry
			// before the database does not.
			name:    "tar.gz decompressed archive too large",
			status:  http.StatusOK,
			body:    gzipBytes(t, tarBytes(t, archiveEntry{name: "junk", body: make([]byte, 4*len(db))}, dbEntry)),
			maxSize: int64(2 * len(db)),
			wantErr: errArchiveTooLarge.Error(),
		},
		{
			name:    "zip database too large",
			status:  http.StatusOK,
			body:    zipBytes(t, archiveEntry{name: "db.mmdb", body: make([]byte, 10_000)}),
			maxSize: 1_000,
			wantErr: errDatabaseTooLarge.Error(),
		},
		{
			name:    "invalid gzip header",
			status:  http.StatusOK,
			body:    []byte(gzipMagic + "junk"),
			wantErr: "reading gzip",
		},
		{
			name:    "invalid tar header checksum",
			status:  http.StatusOK,
			body:    badTarHeader,
			wantErr: "reading tar",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Serve tc.body with tc.header and tc.status, and record the
			// request headers.
			reqHeaders := make(chan http.Header, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqHeaders <- r.Header.Clone()
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write(tc.body)
			}))
			t.Cleanup(srv.Close)
			if tc.closedServer {
				srv.Close()
			}

			// Build the download URL with the test case credentials or override.
			u, err := url.Parse(srv.URL)
			require.NoError(t, err)
			u.User = tc.userinfo
			rawURL := u.String()
			if tc.rawURL != "" {
				rawURL = tc.rawURL
			}

			// Use a smaller size limit when the test case sets one.
			dir := t.TempDir()
			d := newHTTPDownloader(defaultClientTimeout, cmp.Or(tc.maxSize, defaultMaxDownloadSize), dir)

			// Errors must match and must not leak the URL credentials.
			var got bytes.Buffer
			gotVersion, err := d.Download(t.Context(), rawURL, tc.prev, &got)

			// No request reaches the server for the request error cases.
			var gotReq http.Header
			select {
			case gotReq = <-reqHeaders:
			default:
			}
			assert.Equal(t, tc.wantIfNoneMatch, gotReq.Get("If-None-Match"))
			assert.Equal(t, tc.wantIfModifiedSince, gotReq.Get("If-Modified-Since"))
			assert.Equal(t, tc.wantVersion, gotVersion)

			// The temporary zip file must be deleted.
			left, dirErr := os.ReadDir(dir)
			require.NoError(t, dirErr)
			assert.Empty(t, left)

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.NotContains(t, err.Error(), "secret")
				if errors.Is(err, errNotModified) {
					assert.Zero(t, got.Len(), "not modified must not write the database")
				}
				return
			}

			// A successful download writes exactly the test database.
			require.NoError(t, err)
			assert.Equal(t, db, got.Bytes())
		})
	}
}

type archiveEntry struct {
	name string
	body []byte
}

func tarBytes(tb testing.TB, entries ...archiveEntry) []byte {
	tb.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		require.NoError(tb, tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: tar.TypeReg}))
		_, err := tw.Write(e.body)
		require.NoError(tb, err)
	}
	require.NoError(tb, tw.Close())
	return buf.Bytes()
}

func zipBytes(tb testing.TB, entries ...archiveEntry) []byte {
	tb.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		require.NoError(tb, err)
		_, err = w.Write(e.body)
		require.NoError(tb, err)
	}
	require.NoError(tb, zw.Close())
	return buf.Bytes()
}

func gzipBytes(tb testing.TB, b []byte) []byte {
	tb.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, err := gw.Write(b)
	require.NoError(tb, err)
	require.NoError(tb, gw.Close())
	return buf.Bytes()
}

func readTestDB(tb testing.TB) []byte {
	tb.Helper()
	dbDir := testdata.GenerateLocalDB(tb, "./testdata")
	db, err := os.ReadFile(filepath.Join(dbDir, "GeoLite2-City-Test.mmdb"))
	require.NoError(tb, err)
	return db
}

// BenchmarkHTTPDownloader measures one Download. B/op must not grow with the
// body size, because the body is streamed to the writer.
func BenchmarkHTTPDownloader(b *testing.B) {
	db := readTestDB(b)
	benchmarks := []struct {
		name string
		body []byte
	}{
		{name: "tar.gz", body: gzipBytes(b, tarBytes(b, archiveEntry{name: "GeoLite2-City.mmdb", body: db}))},
		{name: "zip", body: zipBytes(b, archiveEntry{name: "GeoLite2-City.mmdb", body: db})},
		{name: "raw", body: db},
		{name: "raw_64MiB", body: make([]byte, 64<<20)},
	}
	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(bm.body)
			}))
			defer srv.Close()

			d := newHTTPDownloader(defaultClientTimeout, defaultMaxDownloadSize, "")
			b.ReportAllocs()
			b.SetBytes(int64(len(bm.body)))
			for b.Loop() {
				if _, err := d.Download(b.Context(), srv.URL, dbVersion{}, io.Discard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestHTTPDownloader_LiveDB downloads the database at GEOIP_LIVE_DATABASE_URL
// and checks that a second download with the returned version is skipped.
//
// The test is for local runs only. It needs network access and the URL may
// hold credentials, so it is skipped when GEOIP_LIVE_DATABASE_URL is not set,
// as in CI. With MaxMind, each run uses 2 downloads of the daily limit.
//
//	GEOIP_LIVE_DATABASE_URL="https://$MAXMIND_ACCOUNT_ID:$MAXMIND_LICENSE_KEY@download.maxmind.com/geoip/databases/GeoLite2-City/download?suffix=tar.gz" \
//	  go test -run TestHTTPDownloader_LiveDB -v ./internal/provider/maxmindprovider/
func TestHTTPDownloader_LiveDB(t *testing.T) {
	rawURL := os.Getenv("GEOIP_LIVE_DATABASE_URL")
	if rawURL == "" {
		t.Skip("GEOIP_LIVE_DATABASE_URL not set")
	}

	// Download the database
	d := newHTTPDownloader(defaultClientTimeout, defaultMaxDownloadSize, "")
	var buf bytes.Buffer
	version, err := d.Download(t.Context(), rawURL, dbVersion{}, &buf)
	require.NoError(t, err)

	// Check that the downloaded database is valid.
	reader, err := geoip2.OpenBytes(buf.Bytes())
	require.NoError(t, err)
	require.NoError(t, reader.Close())

	// Validate download stops early due to 304 Not Modified.
	_, err = d.Download(t.Context(), rawURL, version, io.Discard)
	require.ErrorIs(t, err, errNotModified)
}
