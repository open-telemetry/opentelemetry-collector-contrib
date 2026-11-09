// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupsource // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"
)

// ParseFunc turns raw file content into a lookup table. A value is either a
// scalar (for 1:1 lookups) or a map[string]any (for 1:N lookups).
type ParseFunc func(content []byte) (map[string]any, error)

// ReloadCallback runs after each periodic reload. success says whether the
// reload worked. It does not run for the first load done by Start, nor for a
// tick that finds the file unchanged and skips the read.
type ReloadCallback func(ctx context.Context, success bool)

// FileLookupSettings configures a FileLookup.
type FileLookupSettings struct {
	Path           string
	ReloadInterval time.Duration
	Parse          ParseFunc
	Logger         *zap.Logger
	OnReload       ReloadCallback
}

// FileLookup is a lookup source backed by a file. With ReloadInterval > 0 it
// checks the file on that interval and re-reads it when it has changed, so
// changes apply without a restart.
type FileLookup struct {
	path           string
	reloadInterval time.Duration
	parse          ParseFunc
	logger         *zap.Logger
	onReload       ReloadCallback

	// now is the clock for the stamp settle check; tests replace it.
	now func() time.Time
	// stamp identifies the file version behind data, and stampSettled says
	// whether it was taken late enough after the file's mtime to be trusted.
	// Only load writes them, and load runs on one goroutine at a time (Start,
	// then the reload loop).
	stamp        fileStamp
	stampSettled bool

	mu   sync.RWMutex
	data map[string]any

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewFileLookup creates a FileLookup. Call Start to load the file and begin reloading.
func NewFileLookup(set FileLookupSettings) *FileLookup {
	logger := set.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	return &FileLookup{
		path:           set.Path,
		reloadInterval: set.ReloadInterval,
		parse:          set.Parse,
		logger:         logger,
		onReload:       set.OnReload,
		data:           map[string]any{},
		now:            time.Now,
	}
}

// stampSettleWindow is how long a file's modification time must already be in
// the past before an equal stamp is trusted to mean the content is unchanged.
// Filesystems take mtime from a coarse clock, so two writes landing in the same
// tick with the same size share a stamp; re-reading while the mtime is this fresh
// closes that gap at the cost of one extra read per write. Two seconds covers
// FAT, the coarsest timestamp granularity still in common use.
const stampSettleWindow = 2 * time.Second

// fileStamp identifies a file version cheaply by modification time and size. A
// rewrite that restores the previous mtime and keeps the same size reads as
// unchanged.
type fileStamp struct {
	modTime time.Time
	size    int64
}

func stampOf(fi os.FileInfo) fileStamp {
	return fileStamp{modTime: fi.ModTime(), size: fi.Size()}
}

// equal uses time.Equal, since == on time.Time also compares the monotonic
// reading and location and would report a difference for the same instant.
func (s fileStamp) equal(o fileStamp) bool {
	return s.size == o.size && s.modTime.Equal(o.modTime)
}

// load reads, parses, and publishes the file. It skips the read when the file's
// stamp is settled and unchanged since the last successful load, and reports
// whether new data was published.
func (f *FileLookup) load() (bool, error) {
	before, err := os.Stat(f.path)
	if err != nil {
		return false, fmt.Errorf("failed to read file %q: %w", f.path, err)
	}
	stamp := stampOf(before)
	if f.stampSettled && stamp.equal(f.stamp) {
		return false, nil
	}

	data, err := f.read()
	if err != nil {
		return false, err
	}

	// A rewrite landing mid-read can leave a truncated file that still parses.
	// Re-stat and read once more if the file moved under us.
	after, err := os.Stat(f.path)
	if err != nil {
		return false, fmt.Errorf("failed to read file %q: %w", f.path, err)
	}
	if retryStamp := stampOf(after); !retryStamp.equal(stamp) {
		stamp = retryStamp
		if data, err = f.read(); err != nil {
			return false, err
		}
	}

	f.mu.Lock()
	f.data = data
	f.mu.Unlock()

	f.stamp = stamp
	f.stampSettled = f.now().Sub(stamp.modTime) >= stampSettleWindow
	return true, nil
}

func (f *FileLookup) read() (map[string]any, error) {
	content, err := os.ReadFile(f.path)
	if err != nil {
		return nil, fmt.Errorf("failed to read file %q: %w", f.path, err)
	}
	data, err := f.parse(content)
	if err != nil {
		return nil, fmt.Errorf("failed to parse file %q: %w", f.path, err)
	}
	if data == nil {
		data = map[string]any{}
	}
	return data, nil
}

// Start loads the file once and, if ReloadInterval > 0, starts the reload loop.
func (f *FileLookup) Start(_ context.Context, _ component.Host) error {
	if _, err := f.load(); err != nil {
		return err
	}
	if f.reloadInterval <= 0 {
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	f.wg.Add(1)
	go f.reloadLoop(ctx)
	return nil
}

func (f *FileLookup) reloadLoop(ctx context.Context) {
	defer f.wg.Done()

	ticker := time.NewTicker(f.reloadInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			changed, err := f.load()
			if err != nil {
				f.logger.Warn("failed to reload lookup file; keeping previously loaded data",
					zap.String("path", f.path), zap.Error(err))
			} else if !changed {
				continue
			}
			if f.onReload != nil {
				f.onReload(ctx, err == nil)
			}
		}
	}
}

// Lookup returns the value stored for key, if present.
func (f *FileLookup) Lookup(_ context.Context, key string) (any, bool, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	val, found := f.data[key]
	return val, found, nil
}

// Shutdown stops the reload loop and waits for it to exit.
func (f *FileLookup) Shutdown(_ context.Context) error {
	if f.cancel != nil {
		f.cancel()
	}
	f.wg.Wait()
	return nil
}
