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

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/fileconsumer/internal/emittest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/filetest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

func TestMaxRecordsPerPollDiscoversNewFileWhileBacklogged(t *testing.T) {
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

func TestMaxRecordsPerPollRestart(t *testing.T) {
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

func TestMaxRecordsPerPollAcrossBatches(t *testing.T) {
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
			for _, name := range []string{"a", "b", "c"} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name+".log"),
					fmt.Appendf(nil, "%s-first\n%s-second\n%s-third\n", name, name, name), 0o600))
			}
			m, sink := testManager(t, cfg)
			for _, suffix := range []string{"first", "second", "third"} {
				m.poll(t.Context())
				sink.ExpectTokens(t, []byte("a-"+suffix), []byte("b-"+suffix), []byte("c-"+suffix))
				sink.ExpectNoCalls(t)
			}
			m.poll(t.Context())
			sink.ExpectNoCalls(t)
		})
	}
}

func TestMaxRecordsPerPollRetainsUnlinkedTail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows readers do not keep handles open between polls")
	}
	t.Parallel()
	dir := t.TempDir()
	temp := filetest.OpenTemp(t, dir)
	filetest.WriteString(t, temp, "first\nsecond\nthird\nfourth\n")
	cfg := NewConfig()
	cfg.Include = []string{filepath.Join(dir, "*")}
	cfg.StartAt = "beginning"
	cfg.MaxRecordsPerPoll = 1
	m, sink := testManager(t, cfg)
	m.poll(t.Context())
	sink.ExpectToken(t, []byte("first"))
	require.NoError(t, os.Remove(temp.Name()))
	for _, want := range []string{"second", "third", "fourth"} {
		m.poll(t.Context())
		sink.ExpectToken(t, []byte(want))
		sink.ExpectNoCalls(t)
	}
	m.poll(t.Context())
	sink.ExpectNoCalls(t)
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
