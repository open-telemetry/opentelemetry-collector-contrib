// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package yaml

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

func BenchmarkYAMLSourceLookup(b *testing.B) {
	sizes := []int{10, 100, 1000}
	batches := []int{1, 10, 100, 1000}

	for _, size := range sizes {
		source := createBenchmarkSource(b, size)
		for _, batch := range batches {
			b.Run(fmt.Sprintf("entries_%d/batch_%d", size, batch), func(b *testing.B) {
				keys := generateKeys(size, batch)

				b.ReportAllocs()
				b.ResetTimer()

				for b.Loop() {
					for _, key := range keys {
						_, _, _ = source.Lookup(b.Context(), key)
					}
				}
				// ns/op covers the whole batch, so also report the cost of one lookup.
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*batch), "ns/lookup")
			})
		}
	}
}

func BenchmarkYAMLSourceLookupParallel(b *testing.B) {
	source := createBenchmarkSource(b, 1000)
	keys := generateKeys(1000, 100)

	b.ReportAllocs()
	b.ResetTimer()
	b.SetParallelism(4)
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_, _, _ = source.Lookup(b.Context(), keys[i%len(keys)])
			i++
		}
	})
}

func createBenchmarkSource(b *testing.B, numEntries int) lookupsource.Source {
	b.Helper()

	tmpDir := b.TempDir()
	yamlPath := filepath.Join(tmpDir, "mappings.yaml")

	var content strings.Builder
	for i := range numEntries {
		fmt.Fprintf(&content, "key%d: value%d\n", i, i)
	}
	err := os.WriteFile(yamlPath, []byte(content.String()), 0o600)
	require.NoError(b, err)

	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: yamlPath}}

	source, err := factory.CreateSource(b.Context(), lookupsource.CreateSettings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}, cfg)
	require.NoError(b, err)

	err = source.Start(b.Context(), componenttest.NewNopHost())
	require.NoError(b, err)

	b.Cleanup(func() {
		_ = source.Shutdown(b.Context())
	})

	return source
}

func generateKeys(mapSize, numKeys int) []string {
	keys := make([]string, numKeys)
	for i := range numKeys {
		keys[i] = fmt.Sprintf("key%d", i%mapSize)
	}
	return keys
}

// BenchmarkYAMLSourceLoad measures parsing a 100k-entry table shaped like a
// typical host-to-datacenter lookup file.
func BenchmarkYAMLSourceLoad(b *testing.B) {
	var content strings.Builder
	for i := range 100_000 {
		fmt.Fprintf(&content, "\"host-%07d.internal.example.com\": dc-%d\n", i, i%5)
	}
	data := []byte(content.String())

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		_, err := parse(data)
		require.NoError(b, err)
	}
}
