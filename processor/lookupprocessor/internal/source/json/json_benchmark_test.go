// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package json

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

// Each iteration performs one lookup, so ns/op is the cost of a single lookup.
func BenchmarkJSONSourceLookup(b *testing.B) {
	sizes := []int{10, 100, 1000, 10000}

	for _, size := range sizes {
		b.Run(fmt.Sprintf("entries_%d", size), func(b *testing.B) {
			source := createBenchmarkSource(b, size)
			keys := generateKeys(size, 100)

			b.ReportAllocs()
			b.ResetTimer()

			i := 0
			for b.Loop() {
				_, _, _ = source.Lookup(b.Context(), keys[i%len(keys)])
				i++
			}
		})
	}
}

func BenchmarkJSONSourceLookupParallel(b *testing.B) {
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

// BenchmarkJSONSourceLoad measures parsing a 100k-entry table shaped like a
// typical host-to-datacenter lookup file, as a 1:1 scalar table and as a 1:N
// table of objects.
func BenchmarkJSONSourceLoad(b *testing.B) {
	datacenters := []string{"dc-use1", "dc-usw1", "dc-euw1", "dc-euc1", "dc-apse1"}
	tables := map[string]string{
		"scalar": "%q: %q",
		"object": `%q: {"datacenter": %q}`,
	}

	for name, entryFormat := range tables {
		b.Run(name, func(b *testing.B) {
			entries := make([]string, 100_000)
			for i := range entries {
				host := fmt.Sprintf("filler-%07d.internal.example.com", i)
				entries[i] = fmt.Sprintf(entryFormat, host, datacenters[i%len(datacenters)])
			}
			data := []byte("{" + strings.Join(entries, ",\n") + "}")

			b.ReportAllocs()
			b.ResetTimer()

			for b.Loop() {
				_, err := parse(data)
				require.NoError(b, err)
			}
		})
	}
}

func createBenchmarkSource(b *testing.B, numEntries int) lookupsource.Source {
	b.Helper()

	jsonPath := filepath.Join(b.TempDir(), "mappings.json")

	entries := make([]string, numEntries)
	for i := range numEntries {
		entries[i] = fmt.Sprintf("%q: %q", fmt.Sprintf("key%d", i), fmt.Sprintf("value%d", i))
	}
	content := "{" + strings.Join(entries, ",\n") + "}"
	require.NoError(b, os.WriteFile(jsonPath, []byte(content), 0o600))

	factory := NewFactory()
	cfg := &Config{FileSourceConfig: lookupsource.FileSourceConfig{Path: jsonPath}}

	source, err := factory.CreateSource(b.Context(), lookupsource.CreateSettings{
		TelemetrySettings: componenttest.NewNopTelemetrySettings(),
	}, cfg)
	require.NoError(b, err)

	require.NoError(b, source.Start(b.Context(), componenttest.NewNopHost()))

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
