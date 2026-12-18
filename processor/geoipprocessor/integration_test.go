// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package geoipprocessor

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/otel/attribute"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider"
	maxmind "github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/geoipprocessor/internal/provider/maxmindprovider/testdata"
)

func TestProcessorWithMaxMind(t *testing.T) {
	tmpDBfiles := testdata.GenerateLocalDB(t, "./internal/provider/maxmindprovider/testdata/")
	defer os.RemoveAll(tmpDBfiles)
	dbPath := tmpDBfiles + "/" + "GeoLite2-City-Test.mmdb"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, dbPath)
	}))
	defer srv.Close()

	downloadConfig := (&maxmind.Factory{}).CreateDefaultConfig()
	require.NoError(t, confmap.NewFromStringMap(map[string]any{
		"download": map[string]any{
			"url":              srv.URL,
			"dir":              t.TempDir(),
			"on_startup_error": "fail",
		},
	}).Unmarshal(downloadConfig))

	providerTestCases := []struct {
		name   string
		config provider.Config
	}{
		{name: "maxmind", config: &maxmind.Config{DatabasePath: dbPath}},
		{name: "maxmind_download", config: downloadConfig},
	}

	for _, pc := range providerTestCases {
		for _, tt := range testCases {
			t.Run(pc.name+"_"+tt.name, func(t *testing.T) {
				cfg := &Config{
					Context:           tt.context,
					Providers:         map[string]provider.Config{"maxmind": pc.config},
					Attributes:        []attribute.Key{"source.address", "client.address", "custom.address"},
					providerFactories: defaultProviderFactories,
				}

				compareAllSignals(cfg, tt.goldenDir)(t)
			})
		}
	}
}
