// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider"

import (
	"context"
	"fmt"
	"net/netip"
	"sync/atomic"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/otel/attribute"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider"
)

const (
	// TypeStr the value of "type" key in configuration.
	TypeStr = "maxmind"
)

// Factory is the Factory for the MaxMind GeoIP provider.
type Factory struct{}

var _ provider.GeoIPProviderFactory = (*Factory)(nil)

// CreateDefaultConfig creates the default configuration for the Provider.
func (*Factory) CreateDefaultConfig() provider.Config {
	return &Config{Download: configoptional.Default(*createDefaultDownloadConfig())}
}

// CreateGeoIPProvider creates a provider based on this config.
func (*Factory) CreateGeoIPProvider(_ context.Context, set processor.Settings, cfg provider.Config) (provider.GeoIPProvider, error) {
	maxMindConfig := cfg.(*Config)
	if maxMindConfig.Download.HasValue() {
		downloadCfg := maxMindConfig.Download.Get()
		sc := downloadProviders.GetOrAdd(downloadCfg, func() component.Component {
			return &refCountedDownloadProvider{maxMindDownloadProvider: newMaxMindDownloadProvider(downloadCfg, set)}
		})
		p, ok := sc.Unwrap().(*refCountedDownloadProvider)
		if !ok {
			return nil, fmt.Errorf("unexpected shared provider type %T", sc.Unwrap())
		}
		p.refs.Add(1)
		return &sharedDownloadProvider{SharedComponent: sc, provider: p}, nil
	}
	return newMaxMindProvider(maxMindConfig)
}

// downloadProviders holds one download provider per *DownloadConfig. A
// DownloadConfig belongs to one processor ID, so all pipelines that use that
// processor share one database download.
//
// Two mechanisms share the work, and only one of them decides when to stop:
//   - sharedcomponent creates the provider once and runs Start once.
//   - refCountedDownloadProvider.refs decides when to stop. sharedcomponent
//     stops on the first Shutdown call, so only the last Close calls Shutdown.
var downloadProviders = sharedcomponent.NewSharedComponents()

// refCountedDownloadProvider counts the pipelines that use a shared
// maxMindDownloadProvider. Pipelines do not shut down in a fixed order, so
// one pipeline can still call Location after another pipeline closed its
// sharedDownloadProvider. The database must stay open until refs is 0.
type refCountedDownloadProvider struct {
	*maxMindDownloadProvider
	refs atomic.Int32
}

// sharedDownloadProvider is the provider.GeoIPProvider of one pipeline. It
// holds one reference to a shared maxMindDownloadProvider.
type sharedDownloadProvider struct {
	*sharedcomponent.SharedComponent
	provider *refCountedDownloadProvider
	closed   atomic.Bool
}

// Location implements provider.GeoIPProvider. It delegates to the shared maxMindDownloadProvider.
func (s *sharedDownloadProvider) Location(ctx context.Context, addr netip.Addr) (attribute.Set, error) {
	return s.provider.Location(ctx, addr)
}

// Close implements provider.GeoIPProvider. It releases the reference of this
// pipeline. The last reference calls Shutdown, which closes the database and
// removes the provider from downloadProviders.
func (s *sharedDownloadProvider) Close(ctx context.Context) error {
	// closed stops a second Close of this pipeline from releasing the
	// reference of another pipeline.
	if s.closed.Swap(true) || s.provider.refs.Add(-1) > 0 {
		return nil
	}
	return s.Shutdown(ctx)
}
