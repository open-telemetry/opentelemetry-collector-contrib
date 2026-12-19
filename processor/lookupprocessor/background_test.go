// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupprocessor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

var errNotReady = errors.New("source not ready")

// flakySource fails Start until ready is set. Lookups read data written by a
// successful Start, so a lookup before Start succeeds would race under -race.
type flakySource struct {
	ready     atomic.Bool
	attempts  atomic.Int64
	shutdowns atomic.Int64
	block     bool // Start blocks until its context is canceled.

	data map[string]any
}

func (s *flakySource) factory() lookupsource.SourceFactory {
	return lookupsource.NewSourceFactory(
		"flaky",
		func() lookupsource.SourceConfig { return &mockSourceConfig{} },
		func(_ context.Context, _ lookupsource.CreateSettings, _ lookupsource.SourceConfig) (lookupsource.Source, error) {
			return lookupsource.NewSource(
				func(_ context.Context, key string) (any, bool, error) {
					val, found := s.data[key]
					return val, found, nil
				},
				func() string { return "flaky" },
				func(ctx context.Context, _ component.Host) error {
					s.attempts.Add(1)
					if s.block {
						<-ctx.Done()
						return ctx.Err()
					}
					if !s.ready.Load() {
						return errNotReady
					}
					s.data = map[string]any{"key1": "val1"}
					return nil
				},
				func(context.Context) error {
					s.shutdowns.Add(1)
					return nil
				},
			), nil
		},
	)
}

func newFlakyLogsProcessor(t *testing.T, src *flakySource, background bool) processor.Logs {
	t.Helper()
	factory := NewFactoryWithOptions(WithSources(src.factory()))
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Source = SourceConfig{Type: "flaky"}
	cfg.BackgroundStart = BackgroundStartConfig{Enabled: background, RetryInterval: time.Millisecond}
	cfg.Lookups = []LookupConfig{{
		Key:        `log.attributes["k"]`,
		Attributes: []AttributeMapping{{Destination: "out", Default: "unknown"}},
	}}
	require.NoError(t, cfg.Validate())

	proc, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	require.NoError(t, err)
	return proc
}

// lookupOut sends one log with k=key1 and returns the "out" attribute the
// processor wrote to it in place, or "" if none was written.
func lookupOut(t *testing.T, proc processor.Logs) string {
	t.Helper()
	logs := plog.NewLogs()
	record := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	record.Attributes().PutStr("k", "key1")
	assert.NoError(t, proc.ConsumeLogs(t.Context(), logs))
	out, ok := record.Attributes().Get("out")
	if !ok {
		return ""
	}
	return out.Str()
}

func TestBackgroundStartDisabledFailsStart(t *testing.T) {
	src := &flakySource{}
	proc := newFlakyLogsProcessor(t, src, false)

	require.ErrorIs(t, proc.Start(t.Context(), componenttest.NewNopHost()), errNotReady)
	require.NoError(t, proc.Shutdown(t.Context()))
}

func TestBackgroundStartRetriesUntilSourceStarts(t *testing.T) {
	src := &flakySource{}
	proc := newFlakyLogsProcessor(t, src, true)

	require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))

	// Look up concurrently with the retries and the successful start, so -race
	// catches any unsynchronized handoff of the source's state.
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
				lookupOut(t, proc)
			}
		}
	})

	// Before the source has started, lookups behave as not found.
	require.Eventually(t, func() bool { return src.attempts.Load() >= 3 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, "unknown", lookupOut(t, proc))

	src.ready.Store(true)
	require.Eventually(t, func() bool { return lookupOut(t, proc) == "val1" }, 5*time.Second, time.Millisecond)

	close(done)
	wg.Wait()
	require.NoError(t, proc.Shutdown(t.Context()))
	assert.Equal(t, int64(1), src.shutdowns.Load())
}

// A file source whose file does not exist yet starts in the background and
// picks the file up once it appears.
func TestBackgroundStartFileSourceMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mappings.yaml")

	factory := NewFactory()
	cfg := factory.CreateDefaultConfig().(*Config)
	cfg.Source = SourceConfig{Type: "yaml", Config: map[string]any{"path": path}}
	cfg.BackgroundStart = BackgroundStartConfig{Enabled: true, RetryInterval: time.Millisecond}
	cfg.Lookups = []LookupConfig{{
		Key:        `log.attributes["k"]`,
		Attributes: []AttributeMapping{{Destination: "out", Default: "unknown"}},
	}}
	require.NoError(t, cfg.Validate())

	proc, err := factory.CreateLogs(t.Context(), processortest.NewNopSettings(metadata.Type), cfg, consumertest.NewNop())
	require.NoError(t, err)
	require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, proc.Shutdown(t.Context())) }()

	assert.Equal(t, "unknown", lookupOut(t, proc))

	// Write the file under another name and rename it into place, so a retry
	// never reads it half-written.
	tmp := path + ".tmp"
	require.NoError(t, os.WriteFile(tmp, []byte("key1: val1\n"), 0o600))
	require.NoError(t, os.Rename(tmp, path))
	require.Eventually(t, func() bool { return lookupOut(t, proc) == "val1" }, 5*time.Second, time.Millisecond)
}

func TestBackgroundStartShutdownCancelsPendingStart(t *testing.T) {
	src := &flakySource{block: true}
	proc := newFlakyLogsProcessor(t, src, true)

	require.NoError(t, proc.Start(t.Context(), componenttest.NewNopHost()))
	require.Eventually(t, func() bool { return src.attempts.Load() == 1 }, 5*time.Second, time.Millisecond)

	// Shutdown returns even though the source's Start is still blocked.
	require.NoError(t, proc.Shutdown(t.Context()))
	assert.Equal(t, int64(1), src.attempts.Load())
	assert.Equal(t, int64(1), src.shutdowns.Load())
}

func TestBackgroundStartConfig(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	assert.False(t, cfg.BackgroundStart.Enabled)
	assert.Equal(t, 30*time.Second, cfg.BackgroundStart.RetryInterval)

	cfg.Lookups = []LookupConfig{{Key: `log.attributes["k"]`, Attributes: []AttributeMapping{{Destination: "out"}}}}
	cfg.BackgroundStart = BackgroundStartConfig{Enabled: true}
	require.ErrorContains(t, cfg.Validate(), "background_start.retry_interval must be positive")

	cfg.BackgroundStart.Enabled = false
	require.NoError(t, cfg.Validate())
}
