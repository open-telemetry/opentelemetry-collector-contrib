// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupprocessor

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage/storagetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/metadata"
)

// TestDNSCacheOpensStorageClient verifies that a dns source with cache.storage
// set opens a storage client namespaced to the processor and signal when the
// processor starts.
func TestDNSCacheOpensStorageClient(t *testing.T) {
	factory := NewFactory()
	settings := processortest.NewNopSettings(metadata.Type)
	settings.ID = component.MustNewIDWithName(metadata.Type.String(), "dns")

	create := map[string]func(cfg component.Config) (component.Component, error){
		"logs": func(cfg component.Config) (component.Component, error) {
			return factory.CreateLogs(t.Context(), settings, cfg, consumertest.NewNop())
		},
		"traces": func(cfg component.Config) (component.Component, error) {
			return factory.CreateTraces(t.Context(), settings, cfg, consumertest.NewNop())
		},
		"metrics": func(cfg component.Config) (component.Component, error) {
			return factory.CreateMetrics(t.Context(), settings, cfg, consumertest.NewNop())
		},
	}

	for signal, createFn := range create {
		t.Run(signal, func(t *testing.T) {
			dir := t.TempDir()
			cfg := factory.CreateDefaultConfig().(*Config)
			cfg.Source = SourceConfig{
				Type: "dns",
				Config: map[string]any{
					"cache": map[string]any{
						"enabled": true,
						"size":    10,
						"storage": storagetest.NewStorageID("test").String(),
					},
				},
			}
			cfg.Lookups = []LookupConfig{testLookupConfig(`resource.attributes["ip"]`)}

			proc, err := createFn(cfg)
			require.NoError(t, err)
			host := storagetest.NewStorageHost().WithFileBackedStorageExtension("test", dir)
			require.NoError(t, proc.Start(t.Context(), host))
			require.NoError(t, proc.Shutdown(context.WithoutCancel(t.Context())))

			// The file-backed test client writes its file on Close, named after
			// the kind, component ID and name it was opened with.
			want := fmt.Sprintf("%s_%s_%s_%s", component.KindProcessor, settings.ID.Type(), settings.ID.Name(), signal)
			assert.FileExists(t, filepath.Join(dir, want))
		})
	}
}
