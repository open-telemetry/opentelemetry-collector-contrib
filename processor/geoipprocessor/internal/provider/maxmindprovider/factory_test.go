// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package maxmind

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider"
)

func TestCreateDefaultConfig(t *testing.T) {
	factory := &Factory{}
	cfg := factory.CreateDefaultConfig()
	assert.IsType(t, &Config{}, cfg)
}

func TestCreateProvider(t *testing.T) {
	factory := &Factory{}
	cfg := &Config{
		DatabasePath: "",
	}

	provider, err := factory.CreateGeoIPProvider(t.Context(), processortest.NewNopSettings(metadata.Type), cfg)

	assert.ErrorContains(t, err, "could not open geoip database")
	assert.Nil(t, provider)
}

func TestCreateProviderDownloadShared(t *testing.T) {
	// Set up a test server that returns a valid database and counts requests.
	var requests atomic.Int32
	db := readTestDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write(db)
	}))
	t.Cleanup(srv.Close)

	// Create the download config
	downloadCfg := createDefaultDownloadConfig()
	downloadCfg.URL = configopaque.String(srv.URL)
	downloadCfg.Dir = t.TempDir()
	cfg := &Config{Download: configoptional.Some(*downloadCfg)}

	// Start multiple providers and assert the database is only downloaded once
	var providers [2]provider.GeoIPProvider
	for i := range providers {
		p, err := (&Factory{}).CreateGeoIPProvider(t.Context(), processortest.NewNopSettings(metadata.Type), cfg)
		require.NoError(t, err)
		require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
		providers[i] = p
	}
	assert.Equal(t, int32(1), requests.Load())

	// The database stays open until the last provider closes.
	// A second Close of the same provider does nothing.
	require.NoError(t, providers[0].Close(t.Context()))
	require.NoError(t, providers[0].Close(t.Context()))
	_, err := providers[1].Location(t.Context(), knownIP)
	require.NoError(t, err)

	// The final processor closes the database and subsequent Location calls fail.
	require.NoError(t, providers[1].Close(t.Context()))
	_, err = providers[1].Location(t.Context(), knownIP)
	require.ErrorIs(t, err, errDatabaseUnavailable)
}
