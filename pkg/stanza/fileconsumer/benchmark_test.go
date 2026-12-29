// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileconsumer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/fileset"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/fingerprint"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/reader"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

type fileInputBenchmark struct {
	name   string
	paths  []string
	config func() *Config
}

func BenchmarkFileInput(b *testing.B) {
	cases := []fileInputBenchmark{
		{
			name: "Single",
			paths: []string{
				"file0.log",
			},
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{
					"file0.log",
				}
				return cfg
			},
		},
		{
			name: "Glob",
			paths: []string{
				"file0.log",
				"file1.log",
				"file2.log",
				"file3.log",
			},
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{"file*.log"}
				return cfg
			},
		},
		{
			name: "MultiGlob",
			paths: []string{
				"file0.log",
				"file1.log",
				"log0.log",
				"log1.log",
			},
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{
					"file*.log",
					"log*.log",
				}
				return cfg
			},
		},
		{
			name: "MaxConcurrent",
			paths: []string{
				"file0.log",
				"file1.log",
				"file2.log",
				"file3.log",
			},
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{
					"file*.log",
				}
				cfg.MaxConcurrentFiles = 2
				return cfg
			},
		},
		{
			name: "FngrPrntLarge",
			paths: []string{
				"file0.log",
			},
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{
					"file*.log",
				}
				cfg.FingerprintSize = 10 * fingerprint.DefaultSize
				return cfg
			},
		},
		{
			name: "FngrPrntSmall",
			paths: []string{
				"file0.log",
			},
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{
					"file*.log",
				}
				cfg.FingerprintSize = fingerprint.DefaultSize / 10
				return cfg
			},
		},
		{
			name: "NoFlush",
			paths: []string{
				"file0.log",
			},
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{
					"file*.log",
				}
				cfg.FlushPeriod = 0
				return cfg
			},
		},
		{
			name: "Many",
			paths: func() []string {
				paths := make([]string, 100)
				for i := range paths {
					paths[i] = fmt.Sprintf("file%d.log", i)
				}
				return paths
			}(),
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{"file*.log"}
				cfg.MaxConcurrentFiles = 100
				return cfg
			},
		},
	}

	// Pregenerate some lines which we can write to the files
	// to avoid measuring the time it takes to generate them
	// and to reduce the amount of syscalls in the benchmark.
	uniqueLines := 10
	var severalLinesBuilder strings.Builder
	for range uniqueLines {
		severalLinesBuilder.WriteString(string(filetest.TokenWithLength(999)) + "\n")
	}
	severalLines := severalLinesBuilder.String()

	for _, bench := range cases {
		b.Run(bench.name, func(b *testing.B) {
			b.ReportAllocs()
			rootDir := b.TempDir()

			var files []*os.File
			for _, path := range bench.paths {
				f := filetest.OpenFile(b, filepath.Join(rootDir, path))
				// Initialize the file to ensure a unique fingerprint
				_, err := f.WriteString(f.Name() + "\n")
				require.NoError(b, err)
				// Write half the content before starting the benchmark
				for i := 0; i < b.N/2; i++ {
					_, err := f.WriteString(severalLines)
					require.NoError(b, err)
				}
				require.NoError(b, f.Sync())
				files = append(files, f)
			}

			cfg := bench.config()
			for i, inc := range cfg.Include {
				cfg.Include[i] = filepath.Join(rootDir, inc)
			}
			cfg.StartAt = "beginning"
			// Use aggressive poll interval so we're not measuring excess sleep time
			cfg.PollInterval = time.Microsecond

			doneChan := make(chan bool, len(files))
			callback := func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
				if len(tokens) > 0 && len(tokens[len(tokens)-1]) == 0 {
					doneChan <- true
				}
				return nil
			}
			set := componenttest.NewNopTelemetrySettings()
			op, err := cfg.Build(set, callback)
			require.NoError(b, err)

			b.ResetTimer()
			require.NoError(b, op.Start(testutil.NewUnscopedMockPersister()))
			defer func() {
				require.NoError(b, op.Stop())
			}()

			var wg sync.WaitGroup
			for _, file := range files {
				wg.Add(1)
				go func(f *os.File) {
					defer wg.Done()
					// Write the other half of the content while running
					for i := 0; i < b.N/2; i++ {
						_, err := f.WriteString(severalLines)
						assert.NoError(b, err)
					}
					// Signal end of file
					_, err := f.WriteString("\n")
					assert.NoError(b, err)
					assert.NoError(b, f.Sync())
				}(file)
			}

			// Timer continues to run until all files have been read
			for dones := 0; dones < len(files); dones++ {
				<-doneChan
			}
			wg.Wait()
		})
	}
}

func BenchmarkConsumeFiles(b *testing.B) {
	cases := []fileInputBenchmark{
		{
			name: "Single",
			paths: []string{
				"file0.log",
			},
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{
					"file0.log",
				}
				cfg.MaxLogSize = 1 * 1024 * 1024
				cfg.InitialBufferSize = 1 * 1024 * 1024
				cfg.FingerprintSize = fingerprint.DefaultSize / 10
				return cfg
			},
		},
		{
			name: "Multiple",
			paths: func() []string {
				paths := make([]string, 100)
				for i := range paths {
					paths[i] = fmt.Sprintf("file%d.log", i)
				}
				return paths
			}(),
			config: func() *Config {
				cfg := NewConfig()
				cfg.Include = []string{"file*.log"}
				cfg.Encoding = ""
				cfg.FingerprintSize = fingerprint.DefaultSize / 10
				cfg.MaxLogSize = 1 * 1024 * 1024
				cfg.InitialBufferSize = 1 * 1024 * 1024
				cfg.MaxConcurrentFiles = 10
				return cfg
			},
		},
	}

	// Pregenerate some lines which we can write to the files
	// to avoid measuring the time it takes to generate them
	// and to reduce the amount of syscalls in the benchmark.
	uniqueLines := 10
	var severalLines strings.Builder
	for range uniqueLines {
		severalLines.WriteString(string(filetest.TokenWithLength(999)) + "\n")
	}

	for _, bench := range cases {
		b.Run(bench.name, func(b *testing.B) {
			rootDir := b.TempDir()

			var consumePaths []string
			var files []*os.File
			for _, path := range bench.paths {
				consumePath := filepath.Join(rootDir, path)
				consumePaths = append(consumePaths, consumePath)
				f := filetest.OpenFile(b, consumePath)
				files = append(files, f)
				// Initialize the file to ensure a unique fingerprint
				_, err := f.WriteString(f.Name() + "\n")
				require.NoError(b, err)
				for i := 0; i < b.N; i++ {
					_, err := f.WriteString(severalLines.String())
					require.NoError(b, err)
				}
				require.NoError(b, f.Sync())
			}

			cfg := bench.config()
			for i, inc := range cfg.Include {
				cfg.Include[i] = filepath.Join(rootDir, inc)
			}
			cfg.StartAt = "beginning"
			// Use a long poll so that we don't trigger it.
			cfg.PollInterval = 1 * time.Hour

			doneChan := make(chan bool, len(files))
			numTokens := &atomic.Int64{}
			callback := func(_ context.Context, tokens [][]byte, _ map[string]any, _ int64, _ []int64) error {
				if numTokens.Add(int64(len(tokens))) == int64(len(files)*(b.N*uniqueLines+1)) {
					close(doneChan)
				}
				return nil
			}
			set := componenttest.NewNopTelemetrySettings()
			op, err := cfg.Build(set, callback)
			require.NoError(b, err)

			require.NoError(b, op.Start(testutil.NewUnscopedMockPersister()))
			defer func() {
				require.NoError(b, op.Stop())
			}()

			b.ReportAllocs()
			b.ResetTimer()
			for len(consumePaths) > op.maxBatchFiles {
				op.consume(b.Context(), consumePaths[:op.maxBatchFiles])
				consumePaths = consumePaths[op.maxBatchFiles:]
			}
			op.consume(b.Context(), consumePaths)
			<-doneChan
		})
	}
}

func BenchmarkPollManyFiles(b *testing.B) {
	fileCounts := []int{100, 500, 1000, 2000, 2500, 3000}
	for _, numFiles := range fileCounts {
		b.Run(fmt.Sprintf("Files_%d", numFiles), func(b *testing.B) {
			rootDir := b.TempDir()

			for i := range numFiles {
				path := filepath.Join(rootDir, fmt.Sprintf("file%04d.log", i))
				f := filetest.OpenFile(b, path)
				_, err := f.WriteString(path + "\n")
				require.NoError(b, err)
				require.NoError(b, f.Close())
			}

			cfg := NewConfig()
			cfg.Include = []string{filepath.Join(rootDir, "*.log")}
			cfg.StartAt = "beginning"
			cfg.MaxConcurrentFiles = numFiles * 2
			cfg.PollInterval = time.Microsecond

			set := componenttest.NewNopTelemetrySettings()
			callback := func(context.Context, [][]byte, map[string]any, int64, []int64) error {
				return nil
			}

			op, err := cfg.Build(set, callback)
			require.NoError(b, err)

			ctx := b.Context()
			persister := testutil.NewUnscopedMockPersister()
			op.instantiateTracker(ctx, persister)
			op.persister = persister

			op.poll(ctx)

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				op.poll(ctx)
			}
		})
	}
}

// BenchmarkFingerprintComparison benchmarks fingerprint comparison operations
// This isolates the cost of fingerprint matching from file I/O
func BenchmarkFingerprintComparison(b *testing.B) {
	sizes := []int{10, 100, 1000, 10000}

	for _, size := range sizes {
		b.Run(fmt.Sprintf("Size_%d", size), func(b *testing.B) {
			b.ReportAllocs()

			// Create fingerprints with unique content
			fps := make([]*fingerprint.Fingerprint, size)
			for i := range size {
				content := []byte(strings.Repeat(fmt.Sprintf("content%d ", i), 100))
				fps[i] = fingerprint.New(content)
			}

			// Target is the last one (worst case for linear search)
			targetContent := []byte(strings.Repeat(fmt.Sprintf("content%d ", size-1), 100))
			targetFp := fingerprint.New(targetContent)

			for b.Loop() {
				// Simulate the linear search that happens in fileset.Match()
				found := false
				for _, fp := range fps {
					if fp.Equal(targetFp) {
						found = true
						break
					}
				}
				if !found {
					b.Fatal("target fingerprint not found")
				}
			}
		})
	}
}

// BenchmarkFilesetMatch benchmarks the fileset.Match operation
// This directly measures the O(N) lookup performance
func BenchmarkFilesetMatch(b *testing.B) {
	sizes := []int{10, 100, 1000, 10000}

	for _, size := range sizes {
		b.Run(fmt.Sprintf("Size_%d", size), func(b *testing.B) {
			b.ReportAllocs()
			rootDir := b.TempDir()

			// Create a fileset with readers
			var metadatas []*reader.Metadata
			for i := range size {
				path := filepath.Join(rootDir, fmt.Sprintf("file%d.log", i))
				content := fmt.Appendf(nil, "unique content for file %d\n", i)
				fp := fingerprint.New(content)

				md := &reader.Metadata{
					Fingerprint:    fp,
					FileAttributes: map[string]any{"path": path},
				}
				metadatas = append(metadatas, md)
			}

			// Target is the last one (worst case)
			targetFp := metadatas[size-1].Fingerprint

			for b.Loop() {
				// Reset the fileset for each iteration
				fs := fileset.New[*reader.Metadata](size)
				fs.Add(metadatas...)

				// Measure the indexed exact-match operation.
				result := fs.MatchEqual(targetFp)
				if result == nil {
					b.Fatal("expected to find match")
				}
			}
		})
	}
}

// BenchmarkStartLatency measures the time for Manager.Start() to return.
func BenchmarkStartLatency(b *testing.B) {
	fileCounts := []int{1000, 10000}

	for _, fileCount := range fileCounts {
		b.Run(fmt.Sprintf("Files_%d", fileCount), func(b *testing.B) {
			b.ReportAllocs()
			rootDir := b.TempDir()

			// Create many log files to simulate production environment
			for i := range fileCount {
				path := filepath.Join(rootDir, fmt.Sprintf("app%d.log", i))
				f := filetest.OpenFile(b, path)
				// Write some initial content
				_, err := fmt.Fprintf(f, "Initial log line for file %d\n", i)
				require.NoError(b, err)
				require.NoError(b, f.Close())
			}

			cfg := NewConfig()
			cfg.Include = []string{filepath.Join(rootDir, "*.log")}
			cfg.StartAt = "beginning"
			cfg.PollInterval = 1000 * time.Second

			callback := func(_ context.Context, _ [][]byte, _ map[string]any, _ int64, _ []int64) error {
				return nil
			}

			set := componenttest.NewNopTelemetrySettings()

			for b.Loop() {
				op, err := cfg.Build(set, callback)
				require.NoError(b, err)

				// This is the call under test. Start() initializes the
				// manager and kicks off the poller goroutine. We measure
				// how long it takes to return, which gates readiness.
				require.NoError(b, op.Start(testutil.NewUnscopedMockPersister()))
				require.NoError(b, op.Stop())
			}
		})
	}
}

// BenchmarkRealisticPolling simulates the actual poll cycle with many files being tracked
func BenchmarkRealisticPolling(b *testing.B) {
	fileCounts := []int{100, 500, 1000}

	for _, fileCount := range fileCounts {
		b.Run(fmt.Sprintf("Files_%d", fileCount), func(b *testing.B) {
			b.ReportAllocs()
			rootDir := b.TempDir()

			// Create many log files to simulate production environment
			for i := range fileCount {
				path := filepath.Join(rootDir, fmt.Sprintf("app%d.log", i))
				f := filetest.OpenFile(b, path)
				// Write some initial content
				_, err := fmt.Fprintf(f, "Initial log line for file %d\n", i)
				require.NoError(b, err)
				require.NoError(b, f.Close())
			}

			cfg := NewConfig()
			cfg.Include = []string{filepath.Join(rootDir, "*.log")}
			cfg.StartAt = "beginning"
			// Use long poll interval since we're manually calling poll()
			cfg.PollInterval = 1000 * time.Second

			callback := func(_ context.Context, _ [][]byte, _ map[string]any, _ int64, _ []int64) error {
				return nil
			}

			set := componenttest.NewNopTelemetrySettings()
			op, err := cfg.Build(set, callback)
			require.NoError(b, err)

			require.NoError(b, op.Start(testutil.NewUnscopedMockPersister()))
			defer func() {
				require.NoError(b, op.Stop())
			}()

			// First poll to establish baseline (all files discovered)
			op.poll(b.Context())

			// Now simulate ongoing polling where files are being re-checked
			// This is the hot path that causes linear CPU scaling
			for b.Loop() {
				// Simulate a poll cycle - this is what happens repeatedly in production
				// The manager will:
				// 1. Match files (glob)
				// 2. For each file, read fingerprint
				// 3. Compare against all tracked files (O(N*M))
				op.poll(b.Context())
			}
		})
	}
}

// evictStaleUnreadableLegacy is the pre-optimization implementation of
// evictStaleUnreadable, kept here only so benchmarks can compare the old
// allocation behavior against the current one in the same binary.
func evictStaleUnreadableLegacy(m *Manager, matched []string, matchesComplete bool) {
	if len(m.unreadable) == 0 {
		return
	}
	matchedSet := make(map[string]struct{}, len(matched))
	for _, path := range matched {
		matchedSet[path] = struct{}{}
	}
	for path := range m.unreadable {
		if _, ok := matchedSet[path]; ok {
			continue
		}
		if !matchesComplete {
			if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		delete(m.unreadable, path)
	}
}

// BenchmarkEvictStaleUnreadable measures the per-poll eviction cost for
// varying numbers of matched paths and tracked unreadable entries. All
// unreadable entries are kept matched so the map reaches a steady state and
// no entries are deleted inside the timed loop. The "partial" variants leave
// a subset of unreadable entries unmatched but pointing at real files, so
// the Lstat existence check runs without mutating the map.
func BenchmarkEvictStaleUnreadable(b *testing.B) {
	tempDir := b.TempDir()

	type scenario struct {
		name       string
		matched    int
		unreadable int
		partial    bool
	}
	scenarios := []scenario{
		{name: "100_matches_1_unreadable", matched: 100, unreadable: 1},
		{name: "1000_matches_1_unreadable", matched: 1000, unreadable: 1},
		{name: "10000_matches_1_unreadable", matched: 10000, unreadable: 1},
		{name: "10000_matches_10_unreadable", matched: 10000, unreadable: 10},
		{name: "10000_matches_100_unreadable", matched: 10000, unreadable: 100},
		{name: "10000_matches_1000_unreadable", matched: 10000, unreadable: 1000},
		{name: "10000_matches_0_unreadable", matched: 10000, unreadable: 0},
		{name: "10000_matches_10_unreadable_partial", matched: 10000, unreadable: 10, partial: true},
		{name: "1000_matches_100_unreadable_partial", matched: 1000, unreadable: 100, partial: true},
	}

	for _, sc := range scenarios {
		// matchedPaths: first sc.unreadable entries are the tracked
		// unreadable paths (kept matched); the rest are regular matches.
		matchedPaths := make([]string, sc.matched)
		for i := range matchedPaths {
			matchedPaths[i] = fmt.Sprintf("%s/match-%d.log", tempDir, i)
		}

		unreadable := make(map[string]struct{}, sc.unreadable)
		for i := 0; i < sc.unreadable; i++ {
			if sc.partial && i%2 == 0 {
				// Unmatched but existing on disk: exercises the Lstat
				// existence check without evicting the entry.
				p := filepath.Join(tempDir, fmt.Sprintf("existing-%d.log", i))
				require.NoError(b, os.WriteFile(p, []byte("x"), 0o600))
				unreadable[p] = struct{}{}
			} else {
				p := fmt.Sprintf("%s/unreadable-%d.log", tempDir, i)
				unreadable[p] = struct{}{}
				matchedPaths[i] = p
			}
		}
		// In partial mode the odd unreadable entries stay matched (already
		// placed above); even ones are unmatched-but-existing.

		newManager := func() *Manager {
			m := &Manager{unreadable: make(map[string]struct{}, len(unreadable))}
			for p := range unreadable {
				m.unreadable[p] = struct{}{}
			}
			return m
		}

		for _, impl := range []struct {
			name string
			fn   func(*Manager, []string, bool)
		}{
			{"legacy", evictStaleUnreadableLegacy},
			{"current", func(m *Manager, matched []string, complete bool) {
				m.evictStaleUnreadable(matched, complete)
			}},
		} {
			b.Run(impl.name+"/"+sc.name, func(b *testing.B) {
				b.ReportAllocs()
				m := newManager()
				matchesComplete := !sc.partial
				b.ResetTimer()
				for b.Loop() {
					impl.fn(m, matchedPaths, matchesComplete)
				}
			})
		}
	}
}
