// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	conventions "github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/convention"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider"
)

var knownIP = netip.MustParseAddr("1.2.3.4")

// resolverExtension is a url_resolver extension. It records the url it
// receives.
type resolverExtension struct {
	component.StartFunc
	component.ShutdownFunc
	url       string
	err       error
	gotRawURL string
}

func (r *resolverExtension) ResolveDatabaseURL(_ context.Context, rawURL string) (string, error) {
	r.gotRawURL = rawURL
	return r.url, r.err
}

type hostWithExtensions struct {
	component.Host
	extensions map[component.ID]component.Component
}

func (h hostWithExtensions) GetExtensions() map[component.ID]component.Component {
	return h.extensions
}

const testETag = `"v1"`

// newDBServer serves body with status and testETag.
func newDBServer(t *testing.T, status int, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", testETag)
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newTestProvider returns a provider and the logs it writes. When
// cfg.Dir is empty, it is set to a test directory.
func newTestProvider(t *testing.T, cfg *DownloadConfig) (*maxMindDownloadProvider, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.DebugLevel)
	set := processortest.NewNopSettings(metadata.Type)
	set.Logger = zap.New(core)
	if cfg.Dir == "" {
		cfg.Dir = t.TempDir()
	}
	return newMaxMindDownloadProvider(cfg, set), logs
}

func TestDownloadProviderStart(t *testing.T) {
	t.Parallel()
	db := readTestDB(t)
	resolverID := component.MustNewID("resolver")

	testCases := []struct {
		name           string
		status         int
		body           []byte
		onStartupError StartupErrorMode
		useResolver    bool
		missingDir     bool
		maxSize        int64
		// clientTimeout is set for a server that never responds.
		clientTimeout time.Duration
		extension     component.Component
		wantErr       string
		wantLog       string
		wantLoaded    bool
	}{
		{
			name:       "url loads database",
			status:     http.StatusOK,
			body:       db,
			wantLoaded: true,
		},
		{
			name:        "resolver loads database",
			status:      http.StatusOK,
			body:        db,
			useResolver: true,
			extension:   &resolverExtension{},
			wantLoaded:  true,
		},
		{
			name:           "download fails with skip",
			status:         http.StatusInternalServerError,
			onStartupError: StartupErrorModeSkip,
			wantLog:        "GeoIP database is not available at startup. Lookups return an error until a database is loaded; error_mode controls how the processor handles it.",
		},
		{
			name:           "missing dir with fail",
			status:         http.StatusOK,
			body:           db,
			missingDir:     true,
			onStartupError: StartupErrorModeFail,
			wantErr:        "loading geoip database: creating database file",
		},
		{
			name:           "download fails with fail",
			status:         http.StatusInternalServerError,
			onStartupError: StartupErrorModeFail,
			wantErr:        "loading geoip database: downloading database: unexpected status code 500",
		},
		{
			name:           "max_size exceeded with fail",
			status:         http.StatusOK,
			body:           db,
			maxSize:        100,
			onStartupError: StartupErrorModeFail,
			wantErr:        "loading geoip database: downloading database: database download exceeds size limit",
		},
		{
			name:           "client_timeout exceeded with fail",
			clientTimeout:  50 * time.Millisecond,
			onStartupError: StartupErrorModeFail,
			wantErr:        "loading geoip database: downloading database: requesting database: context deadline exceeded",
		},
		{
			name:           "invalid database with fail",
			status:         http.StatusOK,
			body:           []byte("not a database"),
			onStartupError: StartupErrorModeFail,
			wantErr:        "loading geoip database: could not open geoip database",
		},
		{
			name:           "resolver error with fail",
			useResolver:    true,
			extension:      &resolverExtension{err: errors.New("resolver failed")},
			onStartupError: StartupErrorModeFail,
			wantErr:        "loading geoip database: resolving database url: resolver failed",
		},
		{
			name:        "resolver not found",
			useResolver: true,
			wantErr:     `url_resolver "resolver": extension not found`,
		},
		{
			name:        "resolver of wrong type",
			useResolver: true,
			extension: struct {
				component.StartFunc
				component.ShutdownFunc
			}{},
			wantErr: `url_resolver "resolver": extension does not implement ResolveDatabaseURL`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newDBServer(t, tc.status, tc.body)
			if tc.clientTimeout != 0 {
				srv = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
				t.Cleanup(srv.Close)
			}

			cfg := createDefaultDownloadConfig()
			cfg.URL = configopaque.String(srv.URL)
			cfg.ClientTimeout = cmp.Or(tc.clientTimeout, cfg.ClientTimeout)
			cfg.MaxSize = cmp.Or(tc.maxSize, cfg.MaxSize)
			if tc.onStartupError != "" {
				cfg.OnStartupError = tc.onStartupError
			}
			if tc.missingDir {
				cfg.Dir = filepath.Join(t.TempDir(), "missing")
			}
			host := hostWithExtensions{Host: componenttest.NewNopHost()}
			resolverExt, isResolverExt := tc.extension.(*resolverExtension)
			if tc.useResolver {
				// The configured url fails, so a load proves the resolver's url was downloaded.
				cfg.URL = configopaque.String(newDBServer(t, http.StatusNotFound, nil).URL)
				cfg.URLResolver = &resolverID
				if isResolverExt {
					resolverExt.url = srv.URL
				}
				if tc.extension != nil {
					host.extensions = map[component.ID]component.Component{resolverID: tc.extension}
				}
			}

			p, logs := newTestProvider(t, cfg)
			t.Cleanup(func() { require.NoError(t, p.Close(t.Context())) })

			err := p.Start(t.Context(), host)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			if tc.wantLog != "" {
				assert.Equal(t, 1, logs.FilterMessage(tc.wantLog).Len())
			}
			if isResolverExt {
				assert.Equal(t, string(cfg.URL), resolverExt.gotRawURL)
			}

			_, err = p.Location(t.Context(), knownIP)
			files, readErr := os.ReadDir(cfg.Dir)
			if tc.missingDir {
				require.ErrorIs(t, readErr, fs.ErrNotExist)
			} else {
				require.NoError(t, readErr)
			}
			if tc.wantLoaded {
				require.NoError(t, err)
				assert.Len(t, files, 1)
				assert.Equal(t, testETag, p.db.version.etag, "the download version is kept")
				return
			}
			require.ErrorIs(t, err, errDatabaseUnavailable)
			assert.Empty(t, files, "a failed load must not leave a file")
		})
	}
}

func TestDownloadProviderLocation(t *testing.T) {
	t.Parallel()
	srv := newDBServer(t, http.StatusOK, readTestDB(t))

	testCases := []struct {
		name     string
		start    bool
		close    bool
		addr     netip.Addr
		wantCity string
		wantErr  error
	}{
		{
			name:    "before start",
			addr:    knownIP,
			wantErr: errDatabaseUnavailable,
		},
		{
			name:     "known address",
			start:    true,
			addr:     knownIP,
			wantCity: "Boxford",
		},
		{
			name:    "address without metadata",
			start:   true,
			addr:    netip.MustParseAddr("10.0.0.1"),
			wantErr: provider.ErrNoMetadataFound,
		},
		{
			name:    "after close",
			start:   true,
			close:   true,
			addr:    knownIP,
			wantErr: errDatabaseUnavailable,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := createDefaultDownloadConfig()
			cfg.URL = configopaque.String(srv.URL)
			cfg.OnStartupError = StartupErrorModeFail
			p, _ := newTestProvider(t, cfg)
			t.Cleanup(func() { require.NoError(t, p.Close(t.Context())) })
			if tc.start {
				require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
			}
			if tc.close {
				require.NoError(t, p.Close(t.Context()))
			}

			attrs, err := p.Location(t.Context(), tc.addr)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			city, ok := attrs.Value(conventions.AttributeGeoCityName)
			require.True(t, ok)
			assert.Equal(t, tc.wantCity, city.AsString())
		})
	}
}

func TestDownloadProviderClose(t *testing.T) {
	t.Parallel()
	srv := newDBServer(t, http.StatusOK, readTestDB(t))

	testCases := []struct {
		name  string
		start bool
		// closes is the number of Close calls.
		closes int
	}{
		{
			name:   "without start",
			closes: 1,
		},
		{
			name:   "after start deletes the database file",
			start:  true,
			closes: 1,
		},
		{
			name:   "twice",
			start:  true,
			closes: 2,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := createDefaultDownloadConfig()
			cfg.URL = configopaque.String(srv.URL)
			cfg.OnStartupError = StartupErrorModeFail
			p, _ := newTestProvider(t, cfg)
			if tc.start {
				require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
			}

			for range tc.closes {
				require.NoError(t, p.Close(t.Context()))
			}

			files, err := os.ReadDir(p.cfg.Dir)
			require.NoError(t, err)
			assert.Empty(t, files)
			_, err = p.Location(t.Context(), knownIP)
			require.ErrorIs(t, err, errDatabaseUnavailable)
		})
	}
}
