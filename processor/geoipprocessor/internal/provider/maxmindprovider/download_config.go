// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider"

import (
	"errors"
	"fmt"
	"net/url"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configopaque"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider"
)

// StartupErrorMode controls the behavior when the database can't be loaded at startup.
type StartupErrorMode string

const (
	// StartupErrorModeSkip starts the collector without a database. Lookups
	// then return an error, and the processor error_mode decides what happens
	// to the data.
	StartupErrorModeSkip StartupErrorMode = "skip"
	// StartupErrorModeFail fails the collector startup.
	StartupErrorModeFail StartupErrorMode = "fail"
)

// DownloadConfig defines configuration for the MaxMind download provider.
type DownloadConfig struct {
	// URL is the URL to download the database from. It may contain basic
	// auth credentials in its userinfo.
	URL configopaque.String `mapstructure:"url"`

	// URLResolver is the ID of an optional extension that receives URL and
	// returns the URL to download the database from.
	URLResolver *component.ID `mapstructure:"url_resolver"`

	// OnStartupError controls the behavior when the database can't be loaded
	// at startup. With skip, lookups return an error until a database is
	// loaded, and the processor error_mode handles it.
	OnStartupError StartupErrorMode `mapstructure:"on_startup_error"`

	// Dir is the directory where the downloaded database file is
	// stored. It also holds a temporary copy of a zip download, so it needs
	// space for both. Empty means the OS temp directory (os.TempDir). It must be
	// writable, e.g. an emptyDir volume on Kubernetes when the root
	// filesystem is read-only.
	Dir string `mapstructure:"dir"`

	// ClientTimeout bounds one download, including the url_resolver call.
	ClientTimeout time.Duration `mapstructure:"client_timeout"`

	// MaxSize is the largest accepted download, decompressed archive, and
	// database, in bytes.
	MaxSize int64 `mapstructure:"max_size"`

	// prevent unkeyed literal initialization
	_ struct{}
}

var _ provider.Config = (*DownloadConfig)(nil)

func createDefaultDownloadConfig() *DownloadConfig {
	return &DownloadConfig{
		OnStartupError: StartupErrorModeFail,
		ClientTimeout:  defaultClientTimeout,
		MaxSize:        defaultMaxDownloadSize,
	}
}

// Validate implements provider.Config.
func (c *DownloadConfig) Validate() error {
	var errs []error
	if c.URL == "" {
		errs = append(errs, errors.New("url must be set"))
	} else {
		// The parse error is not returned, because it contains the URL and its credentials.
		u, err := url.Parse(string(c.URL))
		if err != nil || !u.IsAbs() {
			errs = append(errs, errors.New("url must be an absolute URL"))
		}
	}
	if c.ClientTimeout <= 0 {
		errs = append(errs, errors.New("client_timeout must be positive"))
	}
	if c.MaxSize <= 0 {
		errs = append(errs, errors.New("max_size must be positive"))
	}
	switch c.OnStartupError {
	case StartupErrorModeSkip, StartupErrorModeFail:
	default:
		errs = append(errs, fmt.Errorf("on_startup_error must be %q or %q, got %q", StartupErrorModeSkip, StartupErrorModeFail, c.OnStartupError))
	}
	return errors.Join(errs...)
}
