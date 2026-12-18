// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package credentialsfile // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/internal/credentialsfile"

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"go.uber.org/zap"
)

// defaultRecheckInterval is how often the watcher checks whether the path
// still resolves to the file it last read. File system events do not report
// every way a file can be replaced, for example a symlink in the path being
// pointed at another file.
const defaultRecheckInterval = 5 * time.Second

// fileWatcher implements ValueResolver by watching a file for changes
// and caching its contents atomically.
type fileWatcher struct {
	path         string
	value        atomic.Pointer[string]
	logger       *zap.Logger
	onChange     func(string)
	retryCfg     RetryOnFailureConfig
	clearOnEmpty bool
	recheck      time.Duration
	// loaded is the file that path resolved to when it was last read
	// successfully. It is only accessed by the goroutine that runs reload.
	loaded     os.FileInfo
	shutdownCH chan struct{}
	// wg tracks the goroutines started by start. Shutdown waits for them.
	wg sync.WaitGroup
}

func newFileWatcher(
	path string,
	logger *zap.Logger,
	onChange func(string),
	retryCfg RetryOnFailureConfig,
	clearOnEmpty bool,
) *fileWatcher {
	return &fileWatcher{
		path:         path,
		logger:       logger,
		onChange:     onChange,
		retryCfg:     retryCfg,
		clearOnEmpty: clearOnEmpty,
		recheck:      defaultRecheckInterval,
	}
}

func (w *fileWatcher) Value() string {
	if v := w.value.Load(); v != nil {
		return *v
	}
	return ""
}

func (w *fileWatcher) Start(ctx context.Context) error {
	if !w.retryCfg.Enabled {
		return w.start(ctx)
	}

	// Try reading the file immediately, then retry waiting Interval between
	// each attempt, up to MaxRetries times before giving up. The Interval is
	// only applied after a failed attempt, so an already-present file is read
	// without any delay.
	timer := time.NewTimer(0)
	defer timer.Stop()
	counter := 0
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("failed to read credentials file %q after %d retry", w.path, counter)
		case <-timer.C:
			if _, err := os.Stat(w.path); err == nil {
				return w.start(ctx)
			}
			counter++
			if w.retryCfg.MaxRetries != 0 && counter > w.retryCfg.MaxRetries {
				return fmt.Errorf("failed to read credentials file %q after reaching out max number of retries", w.path)
			}
			if w.retryCfg.MaxRetries != 0 {
				w.logger.Warn("retrying to read credentials file",
					zap.String("file", w.path),
					zap.String("attempt", fmt.Sprintf("%d/%d", counter, w.retryCfg.MaxRetries)),
					zap.Duration("next_attempt_in", w.retryCfg.Interval))
			} else {
				w.logger.Warn("retrying to read credentials file",
					zap.String("file", w.path),
					zap.Int("attempt", counter),
					zap.Duration("next_attempt_in", w.retryCfg.Interval))
			}
			timer.Reset(w.retryCfg.Interval)
		}
	}
}

func (w *fileWatcher) start(ctx context.Context) error {
	if w.shutdownCH != nil {
		return errors.New("file watcher already started")
	}

	if err := w.reload(false); err != nil {
		return fmt.Errorf("failed to read credentials file %q: %w", w.path, err)
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}

	w.shutdownCH = make(chan struct{})
	w.wg.Add(2)
	go func() {
		defer w.wg.Done()
		w.watch(ctx, watcher)
		// Closing the watcher also closes watcher.Errors, which ends logErrors.
		_ = watcher.Close()
	}()
	go func() {
		defer w.wg.Done()
		w.logErrors(watcher)
	}()

	// Watch the file itself. For symlinked files (e.g. Kubernetes projected volumes),
	// fsnotify follows the symlink and watches the underlying inode. On Remove, Chmod
	// and Rename events the watch is re-added to follow the path. Changes that no
	// event on that inode reports are found by the periodic recheck in watch.
	return watcher.Add(w.path)
}

func (w *fileWatcher) Shutdown() error {
	if w.shutdownCH != nil {
		close(w.shutdownCH)
		w.wg.Wait()
		w.shutdownCH = nil
	}
	return nil
}

// logErrors receives and logs the watcher's errors until the watcher is closed.
//
// It must run on its own goroutine. fsnotify sends each error while holding
// the lock that Add, Remove and Close also take, and waits until the error is
// received. When the watched file is renamed and then deleted, fsnotify reports
// that it could not drop the old watch. If nothing received that error, the
// next Add or Remove in watch, and the Close after it, would wait forever.
func (w *fileWatcher) logErrors(watcher *fsnotify.Watcher) {
	for err := range watcher.Errors {
		w.logger.Warn("credentials file watcher error", zap.String("file", w.path), zap.Error(err))
	}
}

// watch handles file events until Shutdown is called or ctx is done.
func (w *fileWatcher) watch(ctx context.Context, watcher *fsnotify.Watcher) {
	ticker := time.NewTicker(w.recheck)
	defer ticker.Stop()

	for {
		select {
		case <-w.shutdownCH:
			return
		case <-ctx.Done():
			return
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			// NOTE: Kubernetes projected volumes use symlinks. When the backing
			// symlink target is removed, fsnotify may auto-remove the watch.
			// We must re-add it so it follows the new symlink target.
			// See: https://martensson.io/go-fsnotify-and-kubernetes-configmaps/
			// fsnotify also drops the watch when the watched file is renamed,
			// which includes a file that was itself just renamed over the path.
			if event.Op&(fsnotify.Remove|fsnotify.Chmod|fsnotify.Rename) != 0 {
				w.rewatch(watcher, event.Name)
				w.reloadQuietly()
			}
			if event.Op&fsnotify.Write != 0 {
				w.reloadQuietly()
			}
		case <-ticker.C:
			// The watch follows an inode, not the path. Catch replacements
			// that no event on that inode reports, and watches that were lost.
			if w.changed() {
				w.rewatch(watcher, w.path)
				w.reloadQuietly()
			}
		}
	}
}

// rewatch moves the watch from name to the file that the path resolves to now.
func (w *fileWatcher) rewatch(watcher *fsnotify.Watcher, name string) {
	if err := watcher.Remove(name); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
		w.logger.Warn("failed to remove watcher", zap.Error(err))
	}
	if err := watcher.Add(w.path); err != nil {
		w.logger.Error("failed to re-add watcher", zap.Error(err))
	}
}

// changed reports whether the path resolves to a file other than the one last
// read, or to one that was modified since. Inode numbers can be reused, so a
// file that was removed and created again may only differ in its modification
// time or size. A path that cannot be resolved is not a change: the last value
// is kept until a file is there again.
func (w *fileWatcher) changed() bool {
	fi, err := os.Stat(w.path)
	if err != nil {
		return false
	}
	return w.loaded == nil ||
		!os.SameFile(fi, w.loaded) ||
		!fi.ModTime().Equal(w.loaded.ModTime()) ||
		fi.Size() != w.loaded.Size()
}

func (w *fileWatcher) reloadQuietly() {
	if err := w.reload(w.clearOnEmpty); err != nil {
		w.logger.Warn("failed to reload credentials file, keeping last value",
			zap.String("file", w.path), zap.Error(err))
	}
}

func (w *fileWatcher) reload(allowEmpty bool) error {
	// Stat before reading, so that a file that replaces this one in between is
	// read now and then seen as a change again, not missed.
	fi, err := statFile(w.path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(w.path)
	if err != nil {
		return err
	}
	// Only record the file once it was read, so that a file that was
	// unreadable is read again once it can be.
	w.loaded = fi
	val := strings.TrimSpace(string(data))
	if val == "" && !allowEmpty {
		return fmt.Errorf("credentials file %q is empty", w.path)
	}
	w.value.Store(&val)
	if w.onChange != nil {
		w.onChange(val)
	}
	return nil
}

// statFile stats path through an open file. On Windows, os.Stat does not record
// the file ID that os.SameFile compares, so a later comparison would look it up
// from whatever file is at the path by then. File.Stat records it right away.
func statFile(path string) (os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}
