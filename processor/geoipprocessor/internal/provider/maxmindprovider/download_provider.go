// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider"

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/otel/attribute"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider"
)

// errDatabaseUnavailable is returned by Location while no database is loaded.
var errDatabaseUnavailable = errors.New("geoip database is not available")

var _ provider.GeoIPProvider = (*maxMindDownloadProvider)(nil)

// databaseURLResolver is implemented by the extension referenced by
// url_resolver.
type databaseURLResolver interface {
	// ResolveDatabaseURL receives the configured url and returns the URL to
	// download the database from. It is called before every download
	// attempt, so the returned URL may be short-lived. Returned errors must
	// not contain the URL or credentials.
	ResolveDatabaseURL(ctx context.Context, rawURL string) (string, error)
}

// defaultURLResolver is used when url_resolver is not set, for example to
// download directly from MaxMind. It returns the configured url unchanged.
type defaultURLResolver struct{}

func (defaultURLResolver) ResolveDatabaseURL(_ context.Context, rawURL string) (string, error) {
	return rawURL, nil
}

// maxMindDownloadProvider downloads a MaxMind database in Start and uses it
// for lookups.
type maxMindDownloadProvider struct {
	cfg        *DownloadConfig
	logger     *zap.Logger
	downloader *httpDownloader

	// db is set in Start and cleared in Close. The collector finishes Start
	// before data flows and calls Close after it stops. The database never
	// changes in between, so no lock is needed.
	db *database
}

// database is an opened database, the file it was opened from, and the
// version it was downloaded with.
type database struct {
	*maxMindProvider
	path    string
	version dbVersion
}

// close closes the reader and deletes its file.
func (d *database) close(ctx context.Context) error {
	return errors.Join(d.Close(ctx), removeFile(d.path))
}

func newMaxMindDownloadProvider(cfg *DownloadConfig, set processor.Settings) *maxMindDownloadProvider {
	return &maxMindDownloadProvider{cfg: cfg, logger: set.Logger, downloader: newHTTPDownloader(cfg.ClientTimeout, cfg.MaxSize, cfg.Dir)}
}

// Location implements provider.GeoIPProvider. It returns
// errDatabaseUnavailable while no database is loaded.
func (m *maxMindDownloadProvider) Location(ctx context.Context, addr netip.Addr) (attribute.Set, error) {
	if m.db == nil {
		return attribute.Set{}, errDatabaseUnavailable
	}
	return m.db.Location(ctx, addr)
}

// Close implements provider.GeoIPProvider. It closes the database and deletes
// its file. It is safe to call when Start never ran.
func (m *maxMindDownloadProvider) Close(ctx context.Context) error {
	if m.db == nil {
		return nil
	}
	err := m.db.close(ctx)
	m.db = nil
	return err
}

// Shutdown implements component.Component for internal/sharedcomponent.
func (m *maxMindDownloadProvider) Shutdown(ctx context.Context) error {
	return m.Close(ctx)
}

// Start downloads the database and opens it. When that fails,
// on_startup_error decides whether Start returns the error or Location
// returns errDatabaseUnavailable.
func (m *maxMindDownloadProvider) Start(ctx context.Context, host component.Host) error {
	var resolver databaseURLResolver = defaultURLResolver{}
	if id := m.cfg.URLResolver; id != nil {
		ext, ok := host.GetExtensions()[*id]
		if !ok {
			return fmt.Errorf("url_resolver %q: extension not found", id)
		}
		resolver, ok = ext.(databaseURLResolver)
		if !ok {
			return fmt.Errorf("url_resolver %q: extension does not implement ResolveDatabaseURL", id)
		}
	}

	err := m.loadDatabase(ctx, resolver)
	if err == nil {
		md := m.db.geoReader.Metadata()
		m.logger.Info("GeoIP database loaded",
			zap.String("database_type", md.DatabaseType),
			zap.Time("build_time", time.Unix(int64(md.BuildEpoch), 0).UTC()),
		)
		return nil
	}
	if m.cfg.OnStartupError == StartupErrorModeFail {
		return fmt.Errorf("loading geoip database: %w", err)
	}
	m.logger.Warn(
		"GeoIP database is not available at startup. Lookups return an error until a database is loaded;"+
			" error_mode controls how the processor handles it.",
		zap.Error(err),
	)
	return nil
}

// loadDatabase downloads the database into a new file and opens it. The file
// is deleted on error.
func (m *maxMindDownloadProvider) loadDatabase(ctx context.Context, resolver databaseURLResolver) error {
	ctx, cancel := context.WithTimeout(ctx, m.cfg.ClientTimeout)
	defer cancel()

	url, err := resolver.ResolveDatabaseURL(ctx, string(m.cfg.URL))
	if err != nil {
		return fmt.Errorf("resolving database url: %w", err)
	}

	// A random name avoids clashes between processors that use the same dir.
	f, err := os.CreateTemp(m.cfg.Dir, "otelcol-geoip-*.mmdb")
	if err != nil {
		return fmt.Errorf("creating database file: %w", err)
	}

	var prev dbVersion
	if m.db != nil {
		prev = m.db.version
	}
	version, downloadErr := m.downloader.Download(ctx, url, prev, f)
	closeErr := f.Close()
	if err = errors.Join(downloadErr, closeErr); err != nil {
		// ensure the file is deleted on error
		removeErr := removeFile(f.Name())
		return errors.Join(fmt.Errorf("downloading database: %w", err), removeErr)
	}

	// Create the provider with the new database.
	p, err := newMaxMindProvider(&Config{DatabasePath: f.Name()})
	if err != nil {
		// ensure the file is deleted on error
		removeErr := removeFile(f.Name())
		return errors.Join(err, removeErr)
	}
	m.db = &database{maxMindProvider: p, path: f.Name(), version: version}
	return nil
}

// removeFile deletes path. A missing file is not an error.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("deleting database file: %w", err)
	}
	return nil
}
