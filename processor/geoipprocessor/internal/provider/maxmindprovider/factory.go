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

// downloadProviders the download provider should be shared for all processor instances in a collector.
// This will avoid downloading a database multiple times.
// The key is the *DownloadConfig.
var downloadProviders = sharedcomponent.NewSharedComponents()

// refCountedDownloadProvider counts the sharedDownloadProviders that use a
// maxMindDownloadProvider.
// This avoids race conditions during shutdown when the provider is closed
// while another pipeline is still using it.
type refCountedDownloadProvider struct {
	*maxMindDownloadProvider
	refs atomic.Int32
}

// sharedDownloadProvider is a provider.GeoIPProvider for a shared
// maxMindDownloadProvider. Start runs only once.
// Close shuts down the shared provider only when the last pipeline closes it.
type sharedDownloadProvider struct {
	*sharedcomponent.SharedComponent
	provider *refCountedDownloadProvider
	closed   atomic.Bool
}

// Location implements provider.GeoIPProvider. It delegates to the shared maxMindDownloadProvider.
func (s *sharedDownloadProvider) Location(ctx context.Context, addr netip.Addr) (attribute.Set, error) {
	return s.provider.Location(ctx, addr)
}

// Close implements provider.GeoIPProvider.
// It decrements the reference count and shuts down the shared provider
// only when the last pipeline closes it.
func (s *sharedDownloadProvider) Close(ctx context.Context) error {
	// Only the first Close of this pipeline releases its reference.
	if s.closed.Swap(true) || s.provider.refs.Add(-1) > 0 {
		return nil
	}
	return s.Shutdown(ctx)
}
