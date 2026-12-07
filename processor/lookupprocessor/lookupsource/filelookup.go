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
// reload worked. It does not run for the first load, nor for a tick that finds
// the file unchanged or still being written and skips publishing.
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

	// now is the clock for the stamp settle check, and stat reads a stamp;
	// tests replace both.
	now  func() time.Time
	stat func(path string) (fileStamp, error)
	// retryInterval is how often the first load is retried when the file was
	// still being written at Start.
	retryInterval time.Duration

	// stamp identifies the file version behind data, stampSettled says whether
	// it was taken late enough after the file's last change to be trusted,
	// loaded says whether any data has been published, and unconfirmed says the
	// published data came from the retry read. Only load writes them, and load
	// runs on one goroutine at a time (Start, then the reload loop).
	stamp        fileStamp
	stampSettled bool
	loaded       bool
	unconfirmed  bool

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
		stat:           statStamp,
		retryInterval:  stampSettleWindow,
	}
}

// load reads, parses, and publishes the file. It skips the read when the file's
// stamp is settled and unchanged since the last successful load, and reports
// whether new data was published.
func (f *FileLookup) load() (bool, error) {
	stamp, err := f.statFile()
	if err != nil {
		return false, err
	}
	if f.stampSettled && stamp.matches(f.stamp) {
		return false, nil
	}

	data, err := f.read()
	if err != nil {
		return false, err
	}

	// A rewrite landing mid-read can leave a truncated file that still parses, so
	// only a read bracketed by matching stamps is published. After one mismatch,
	// read once more. If that read is torn too, keep the current table and read
	// again on the next tick.
	after, err := f.statFile()
	if err != nil {
		return false, err
	}
	retried := false
	if !after.matches(stamp) {
		if data, err = f.read(); err != nil {
			return false, err
		}
		final, err := f.statFile()
		if err != nil {
			return false, err
		}
		if !final.matches(after) {
			f.stamp, f.stampSettled = fileStamp{}, false
			return false, nil
		}
		stamp, retried = after, true
	}

	f.mu.Lock()
	f.data = data
	f.mu.Unlock()

	// The file was moving a moment ago, so a retry read is read again next tick.
	f.loaded, f.unconfirmed = true, retried
	f.stamp = stamp
	f.stampSettled = !retried && stamp.settledAt(f.now())
	return true, nil
}

func (f *FileLookup) statFile() (fileStamp, error) {
	stamp, err := f.stat(f.path)
	if err != nil {
		return fileStamp{}, fmt.Errorf("failed to read file %q: %w", f.path, err)
	}
	return stamp, nil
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
// A file still being written at Start does not fail it: the source starts empty
// and retries until a clean read, then reloads on ReloadInterval if set. Without
// a ReloadInterval, a first load that needed the retry read is also read again
// until a clean read confirms it.
func (f *FileLookup) Start(_ context.Context, _ component.Host) error {
	if _, err := f.load(); err != nil {
		return err
	}
	interval := f.reloadInterval
	switch {
	case !f.loaded:
		f.logger.Warn("lookup file changed while it was being read; starting empty and retrying",
			zap.String("path", f.path))
		interval = f.retryInterval
	case f.unconfirmed && f.reloadInterval <= 0:
		interval = f.retryInterval
	}
	if interval <= 0 {
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	f.wg.Add(1)
	go f.reloadLoop(ctx, interval)
	return nil
}

func (f *FileLookup) reloadLoop(ctx context.Context, interval time.Duration) {
	defer f.wg.Done()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			wasLoaded := f.loaded
			changed, err := f.load()
			if err != nil {
				f.logger.Warn("failed to reload lookup file; keeping previously loaded data",
					zap.String("path", f.path), zap.Error(err))
			} else if !changed {
				continue
			}
			if f.reloadInterval <= 0 {
				// Only retrying until a clean first load; there are no reloads.
				if f.loaded && !f.unconfirmed {
					return
				}
				continue
			}
			if !wasLoaded {
				// Completing the first load is not a reload. Once it is done,
				// settle into the configured interval.
				if f.loaded {
					ticker.Reset(f.reloadInterval)
				}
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
