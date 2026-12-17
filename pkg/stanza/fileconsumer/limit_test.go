// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package fileconsumer

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"

	commontestutil "github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/emittest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/stanzatime"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/split"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

func TestMaxRecordsPerPoll(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Cleanup(commontestutil.SetFeatureGateForTest(t, metadata.FilelogWindowsKeepFilesOpenFeatureGate, true))
	}
	t.Run("DiscoversNewFileWhileBacklogged", testMaxRecordsPerPollDiscoversNewFileWhileBacklogged)
	t.Run("Restart", testMaxRecordsPerPollRestart)
	t.Run("AcrossBatches", testMaxRecordsPerPollAcrossBatches)
	t.Run("RetainsUnlinkedTail", testMaxRecordsPerPollRetainsUnlinkedTail)
	t.Run("PendingRecords", testMaxRecordsPerPollPendingRecords)
}

func testMaxRecordsPerPollDiscoversNewFileWhileBacklogged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := NewConfig()
	cfg.Include = []string{filepath.Join(dir, "*.log")}
	cfg.StartAt = "beginning"
	cfg.MaxRecordsPerPoll = 1
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hot.log"), []byte("hot-first\nhot-second\nhot-third\n"), 0o600))
	m, sink := testManager(t, cfg)
	m.poll(t.Context())
	sink.ExpectToken(t, []byte("hot-first"))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "quiet.log"), []byte("quiet-first\n"), 0o600))
	m.poll(t.Context())
	sink.ExpectTokens(t, []byte("hot-second"), []byte("quiet-first"))
	sink.ExpectNoCalls(t)
	m.poll(t.Context())
	sink.ExpectToken(t, []byte("hot-third"))
	sink.ExpectNoCalls(t)
}

func testMaxRecordsPerPollRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := NewConfig()
	cfg.Include = []string{filepath.Join(dir, "*.log")}
	cfg.StartAt = "beginning"
	cfg.MaxRecordsPerPoll = 1
	cfg.SkipUnmodifiedFiles = true
	cfg.PollInterval = time.Hour
	require.NoError(t, os.WriteFile(filepath.Join(dir, "test.log"), []byte("first\nsecond\nthird\n"), 0o600))
	persister := testutil.NewUnscopedMockPersister()
	first, firstSink := testManager(t, cfg)
	first.persister = persister
	first.poll(t.Context())
	firstSink.ExpectToken(t, []byte("first"))
	require.NoError(t, first.Stop())
	second, secondSink := testManager(t, cfg)
	require.NoError(t, second.Start(persister))
	t.Cleanup(func() { require.NoError(t, second.Stop()) })
	for _, want := range []string{"second", "third"} {
		second.poll(t.Context())
		secondSink.ExpectToken(t, []byte(want))
		secondSink.ExpectNoCalls(t)
	}
}

func testMaxRecordsPerPollAcrossBatches(t *testing.T) {
	t.Parallel()
	for _, skipUnmodified := range []bool{false, true} {
		t.Run(fmt.Sprint(skipUnmodified), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			cfg := NewConfig()
			cfg.Include = []string{filepath.Join(dir, "*.log")}
			cfg.StartAt = "beginning"
			cfg.MaxConcurrentFiles = 2
			cfg.MaxRecordsPerPoll = 1
			cfg.SkipUnmodifiedFiles = skipUnmodified
			for i := range 12 {
				name := fmt.Sprintf("file-%02d", i)
				require.NoError(t, os.WriteFile(filepath.Join(dir, name+".log"),
					fmt.Appendf(nil, "%s-first\n%s-second\n%s-third\n", name, name, name), 0o600))
			}
			m, sink := testManager(t, cfg)
			for _, suffix := range []string{"first", "second", "third"} {
				m.poll(t.Context())
				require.LessOrEqual(t, len(m.tracker.PreviousPollFiles()), cfg.MaxConcurrentFiles)
				var want [][]byte
				for i := range 12 {
					want = append(want, fmt.Appendf(nil, "file-%02d-%s", i, suffix))
				}
				sink.ExpectTokens(t, want...)
				sink.ExpectNoCalls(t)
			}
			m.poll(t.Context())
			sink.ExpectNoCalls(t)
		})
	}
}

func testMaxRecordsPerPollRetainsUnlinkedTail(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.log")
	require.NoError(t, os.WriteFile(path, []byte("first\nsecond\nthird\nfourth\n"), 0o600))
	cfg := NewConfig()
	cfg.Include = []string{filepath.Join(dir, "*")}
	cfg.StartAt = "beginning"
	cfg.MaxRecordsPerPoll = 1
	m, sink := testManager(t, cfg)
	m.poll(t.Context())
	sink.ExpectToken(t, []byte("first"))
	require.NoError(t, os.Remove(path))
	for _, want := range []string{"second", "third", "fourth"} {
		m.poll(t.Context())
		sink.ExpectToken(t, []byte(want))
		sink.ExpectNoCalls(t)
	}
	m.poll(t.Context())
	sink.ExpectNoCalls(t)
	require.Empty(t, m.tracker.PreviousPollFiles())
}

func testMaxRecordsPerPollPendingRecords(t *testing.T) {
	for _, multiline := range []bool{false, true} {
		for _, disposition := range []string{"unchanged", "unlinked", "replaced"} {
			for _, skipUnmodified := range []bool{false, true} {
				t.Run(fmt.Sprintf("multiline=%t/%s/skip=%t", multiline, disposition, skipUnmodified), func(t *testing.T) {
					clock := stanzatime.NewAlwaysIncreasingClock()
					oldNow, oldSince := stanzatime.Now, stanzatime.Since
					stanzatime.Now, stanzatime.Since = clock.Now, clock.Since
					t.Cleanup(func() { stanzatime.Now, stanzatime.Since = oldNow, oldSince })

					path := filepath.Join(t.TempDir(), "test.log")
					cfg := NewConfig()
					cfg.Include = []string{path}
					cfg.StartAt = "beginning"
					cfg.MaxRecordsPerPoll = 1
					cfg.SkipUnmodifiedFiles = skipUnmodified
					cfg.FlushPeriod = time.Second
					content, first, last := "first\nsecond", "first", "second"
					if multiline {
						cfg.SplitConfig = split.Config{LineStartPattern: ">"}
						content = ">first\ncontinuation\n>second\ncontinuation\n"
						first, last = ">first\ncontinuation", ">second\ncontinuation"
					}
					require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
					m, sink := testManager(t, cfg)
					m.poll(t.Context())
					sink.ExpectToken(t, []byte(first))
					sink.ExpectNoCalls(t)

					switch disposition {
					case "unlinked":
						require.NoError(t, os.Remove(path))
					case "replaced":
						require.NoError(t, os.Rename(path, path+".old"))
						require.NoError(t, os.WriteFile(path, []byte(">replacement\n"), 0o600))
					}
					clock.Advance(2 * cfg.FlushPeriod)
					m.poll(t.Context())
					if disposition == "replaced" && !multiline {
						sink.ExpectToken(t, []byte(">replacement"))
					}
					sink.ExpectNoCalls(t)

					clock.Advance(2 * cfg.FlushPeriod)
					m.poll(t.Context())
					if disposition == "replaced" && multiline {
						sink.ExpectTokens(t, []byte(last), []byte(">replacement"))
					} else {
						sink.ExpectToken(t, []byte(last))
					}
					sink.ExpectNoCalls(t)
					m.poll(t.Context())
					sink.ExpectNoCalls(t)
					if disposition == "unlinked" {
						require.Empty(t, m.tracker.PreviousPollFiles())
					}
				})
			}
		}
	}
}

func TestMaxRecordsPerPollWindowsValidation(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific reader lifetime")
	}
	gate := metadata.FilelogWindowsKeepFilesOpenFeatureGate
	t.Cleanup(commontestutil.SetFeatureGateForTest(t, gate, false))
	cfg := NewConfig()
	cfg.Include = []string{"*.log"}
	cfg.MaxRecordsPerPoll = 1
	_, err := cfg.Build(componenttest.NewNopTelemetrySettings(), emittest.NewSink().Callback)
	require.EqualError(t, err, "'max_records_per_poll' requires the 'filelog.windows.keepFilesOpen' feature gate on Windows")
	cfg.MaxRecordsPerPoll = 0
	_, err = cfg.Build(componenttest.NewNopTelemetrySettings(), emittest.NewSink().Callback)
	require.NoError(t, err)
	cfg.MaxRecordsPerPoll = 1
	t.Cleanup(commontestutil.SetFeatureGateForTest(t, gate, true))
	m, err := cfg.Build(componenttest.NewNopTelemetrySettings(), emittest.NewSink().Callback)
	require.NoError(t, err)
	require.True(t, m.keepFilesOpen)
}

func TestMaxRecordsPerPollValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		limit           int
		compression     string
		deleteAfterRead bool
		opts            []Option
		err             string
	}{
		{name: "negative", limit: -1, err: "'max_records_per_poll' must not be negative"},
		{name: "gzip", limit: 1, compression: "gzip", err: "'max_records_per_poll' cannot be used with 'compression'"},
		{name: "auto", limit: 1, compression: "auto", err: "'max_records_per_poll' cannot be used with 'compression'"},
		{name: "delete after read", limit: 1, deleteAfterRead: true, err: "'max_records_per_poll' cannot be used with 'delete_after_read'"},
		{name: "no tracking", limit: 1, opts: []Option{WithNoTracking()}, err: "'max_records_per_poll' requires file tracking"},
		{name: "default gzip unchanged", compression: "gzip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := NewConfig()
			cfg.Include = []string{"*.log"}
			cfg.MaxRecordsPerPoll = tc.limit
			cfg.Compression = tc.compression
			cfg.DeleteAfterRead = tc.deleteAfterRead
			_, err := cfg.Build(componenttest.NewNopTelemetrySettings(), emittest.NewSink().Callback, tc.opts...)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
