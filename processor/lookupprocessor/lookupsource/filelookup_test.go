// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupsource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
)

// contentParser is a stand-in ParseFunc for these engine tests, in place of the
// real csv/yaml parsers. It stores the whole file under the key "val" (trimmed of
// surrounding whitespace), so Lookup("val") returns the current file contents.
func contentParser(content []byte) (map[string]any, error) {
	return map[string]any{"val": strings.TrimSpace(string(content))}, nil
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestFileLookupLoadAndLookup(t *testing.T) {
	fl := NewFileLookup(FileLookupSettings{Path: writeFile(t, "hello"), Parse: contentParser})
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	val, found, err := fl.Lookup(t.Context(), "val")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "hello", val)

	_, found, err = fl.Lookup(t.Context(), "missing")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestFileLookupNoReloadWhenIntervalZero(t *testing.T) {
	path := writeFile(t, "v1")
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: contentParser})
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	require.NoError(t, os.WriteFile(path, []byte("v2"), 0o600))

	// With reloading disabled the value must stay at the initial load.
	require.Never(t, func() bool {
		v, _, _ := fl.Lookup(t.Context(), "val")
		return v == "v2"
	}, 200*time.Millisecond, 20*time.Millisecond)
}

func TestFileLookupReloadAndCallback(t *testing.T) {
	path := writeFile(t, "v1")
	var successes, failures atomic.Int64
	fl := NewFileLookup(FileLookupSettings{
		Path:           path,
		ReloadInterval: 20 * time.Millisecond,
		Parse:          contentParser,
		OnReload: func(_ context.Context, success bool) {
			if success {
				successes.Add(1)
			} else {
				failures.Add(1)
			}
		},
	})
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	require.NoError(t, os.WriteFile(path, []byte("v2"), 0o600))
	require.Eventually(t, func() bool {
		v, _, _ := fl.Lookup(t.Context(), "val")
		return v == "v2"
	}, 2*time.Second, 10*time.Millisecond)

	// load() updates the data before invoking OnReload, so seeing "v2" above does
	// not guarantee the success callback has run yet; poll until the counter catches up.
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		require.Positive(collect, successes.Load())
		require.Zero(collect, failures.Load())
	}, 2*time.Second, 10*time.Millisecond)
}

func TestFileLookupKeepsLastGoodOnParseError(t *testing.T) {
	parse := func(content []byte) (map[string]any, error) {
		if strings.TrimSpace(string(content)) == "BAD" {
			return nil, errors.New("parse failed")
		}
		return contentParser(content)
	}
	path := writeFile(t, "good")
	var failures atomic.Int64
	fl := NewFileLookup(FileLookupSettings{
		Path:           path,
		ReloadInterval: 20 * time.Millisecond,
		Parse:          parse,
		// Logger left nil to exercise the no-op default on the reload error path.
		OnReload: func(_ context.Context, success bool) {
			if !success {
				failures.Add(1)
			}
		},
	})
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	require.NoError(t, os.WriteFile(path, []byte("BAD"), 0o600))
	require.Eventually(t, func() bool { return failures.Load() > 0 }, 2*time.Second, 10*time.Millisecond)

	// The previous good data is retained after the failed reload.
	val, found, err := fl.Lookup(t.Context(), "val")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "good", val)
}

func TestFileLookupInitialLoadError(t *testing.T) {
	fl := NewFileLookup(FileLookupSettings{Path: "/nonexistent/path/data", Parse: contentParser})
	err := fl.Start(t.Context(), componenttest.NewNopHost())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read file")
}

func TestFileLookupNilMapParse(t *testing.T) {
	parse := func([]byte) (map[string]any, error) { return nil, nil }
	fl := NewFileLookup(FileLookupSettings{Path: writeFile(t, "x"), Parse: parse})
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	_, found, err := fl.Lookup(t.Context(), "anything")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestFileLookupShutdownWithoutStart(t *testing.T) {
	fl := NewFileLookup(FileLookupSettings{Path: writeFile(t, "x"), Parse: contentParser})
	require.NoError(t, fl.Shutdown(t.Context()))
}

// countingParser wraps contentParser and counts how many times the file was parsed.
func countingParser(calls *atomic.Int64) ParseFunc {
	return func(content []byte) (map[string]any, error) {
		calls.Add(1)
		return contentParser(content)
	}
}

// bumpModTime moves a file's modification time forward a second so a stamp
// comparison sees a change even when the rewrite lands in the same timestamp tick.
func bumpModTime(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	require.NoError(t, err)
	ts := fi.ModTime().Add(time.Second)
	require.NoError(t, os.Chtimes(path, ts, ts))
}

// waitPastChangeTime waits until the clock has moved past the file's change
// time. Filesystems stamp from a coarse clock (about 15ms on Windows), so a
// rewrite landing in the same tick keeps the change time. In production the
// settle window covers that tick; tests that fake a settled clock must step past
// it themselves.
func waitPastChangeTime(t *testing.T, path string) {
	t.Helper()
	stamp, err := statStamp(path)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return time.Since(stamp.changeTime) > 50*time.Millisecond
	}, 5*time.Second, 5*time.Millisecond)
}

// settledClock reports a time far enough past now that any stamp taken by a load
// is already settled.
func settledClock() time.Time { return time.Now().Add(stampSettleWindow) }

func lookupVal(t *testing.T, fl *FileLookup) any {
	t.Helper()
	v, _, err := fl.Lookup(t.Context(), "val")
	require.NoError(t, err)
	return v
}

func TestFileLookupSkipsUnchangedFile(t *testing.T) {
	var parses atomic.Int64
	fl := NewFileLookup(FileLookupSettings{Path: writeFile(t, "v1"), Parse: countingParser(&parses)})
	fl.now = settledClock

	_, err := fl.load()
	require.NoError(t, err)
	require.Equal(t, int64(1), parses.Load(), "first load must read the file")

	changed, err := fl.load()
	require.NoError(t, err)
	assert.False(t, changed, "an unchanged file must be reported as skipped")
	assert.Equal(t, int64(1), parses.Load(), "an unchanged file must not be re-read")
}

func TestFileLookupSkipsOnlyOnceTheStampHasSettled(t *testing.T) {
	path := writeFile(t, "v1")
	fi, err := os.Stat(path)
	require.NoError(t, err)
	written := fi.ModTime()

	var parses atomic.Int64
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: countingParser(&parses)})

	// Within the settle window another write could share this modification time,
	// so an equal stamp proves nothing and the file is read again.
	fl.now = func() time.Time { return written.Add(stampSettleWindow - time.Millisecond) }
	_, err = fl.load()
	require.NoError(t, err)
	_, err = fl.load()
	require.NoError(t, err)
	require.Equal(t, int64(2), parses.Load(), "an unsettled stamp must not be skipped on")

	// Once the modification time has settled the stamp identifies the content, so
	// the load that settles it still reads and later loads skip.
	fl.now = func() time.Time { return written.Add(stampSettleWindow) }
	_, err = fl.load()
	require.NoError(t, err)
	require.Equal(t, int64(3), parses.Load(), "the load that settles the stamp still reads")
	_, err = fl.load()
	require.NoError(t, err)
	require.Equal(t, int64(3), parses.Load(), "a settled stamp must be skipped on")
}

func TestFileLookupRereadsWhenRewriteSharesTheStampedModTime(t *testing.T) {
	path := writeFile(t, "v1")
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: contentParser})
	_, err := fl.load()
	require.NoError(t, err)

	fi, err := os.Stat(path)
	require.NoError(t, err)
	stamped := fi.ModTime()

	// A same-size rewrite landing in the same timestamp tick leaves mtime and size
	// identical to the stamp, so only the settle window keeps it from being skipped.
	require.NoError(t, os.WriteFile(path, []byte("v2"), 0o600))
	require.NoError(t, os.Chtimes(path, stamped, stamped))

	_, err = fl.load()
	require.NoError(t, err)
	assert.Equal(t, "v2", lookupVal(t, fl), "a rewrite sharing the stamped modtime must not be skipped")
}

func TestFileLookupPicksUpChangedFile(t *testing.T) {
	path := writeFile(t, "v1")
	var parses atomic.Int64
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: countingParser(&parses)})
	fl.now = settledClock
	_, err := fl.load()
	require.NoError(t, err)

	// Same size, different content, so the modtime has to carry the change.
	require.NoError(t, os.WriteFile(path, []byte("v2"), 0o600))
	bumpModTime(t, path)

	changed, err := fl.load()
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, int64(2), parses.Load(), "a changed file must be re-read")
	assert.Equal(t, "v2", lookupVal(t, fl))
}

func TestFileLookupRetriesWhenFileChangesMidRead(t *testing.T) {
	path := writeFile(t, "v1")
	var parses atomic.Int64
	// The first parse runs between the read and the re-stat. Rewriting the file
	// there stands in for a writer landing mid-read, the window where a truncated
	// but parseable file would otherwise be published.
	parse := func(content []byte) (map[string]any, error) {
		if parses.Add(1) == 1 {
			require.NoError(t, os.WriteFile(path, []byte("rewritten"), 0o600))
			bumpModTime(t, path)
		}
		return contentParser(content)
	}
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: parse})
	// Far enough ahead that even the bumped modification time counts as settled.
	fl.now = func() time.Time { return time.Now().Add(time.Hour) }

	_, err := fl.load()
	require.NoError(t, err)
	assert.Equal(t, int64(2), parses.Load(), "a mid-read change must trigger exactly one retry")
	assert.Equal(t, "rewritten", lookupVal(t, fl), "the published data must be the post-rewrite content")

	// The retry read was not bracketed by an unchanged stamp from the start, so
	// the next tick reads again instead of trusting it.
	_, err = fl.load()
	require.NoError(t, err)
	assert.Equal(t, int64(3), parses.Load(), "a retried read must leave the stamp unsettled")
}

func TestFileLookupKeepsOldTableWhenFileKeepsChanging(t *testing.T) {
	path := writeFile(t, "v1")
	var parses atomic.Int64
	var rewriting atomic.Bool
	// While rewriting is set, every parse rewrites the file, so neither the first
	// read nor the retry is bracketed by matching stamps. Each write is a new size,
	// longer than the fixtures, since two same-size writes within one filesystem
	// timestamp tick (about 15ms on Windows) leave identical stamps.
	parse := func(content []byte) (map[string]any, error) {
		n := parses.Add(1)
		if rewriting.Load() {
			require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("t", 10+int(n))), 0o600))
			bumpModTime(t, path)
		}
		return contentParser(content)
	}
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: parse})
	fl.now = settledClock
	_, err := fl.load()
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("v2"), 0o600))
	bumpModTime(t, path)
	rewriting.Store(true)
	changed, err := fl.load()
	require.NoError(t, err)
	assert.False(t, changed, "a read torn twice must not be published")
	assert.Equal(t, "v1", lookupVal(t, fl), "the previous table must stay until a clean read")

	rewriting.Store(false)
	changed, err = fl.load()
	require.NoError(t, err)
	assert.True(t, changed, "the next tick must re-read after a torn read")
	assert.NotEqual(t, "v1", lookupVal(t, fl))
}

func TestFileLookupStartsEmptyWhenFileKeepsChanging(t *testing.T) {
	path := writeFile(t, "v1")
	var rewriting atomic.Bool
	rewriting.Store(true)
	var parses atomic.Int64
	parse := func(content []byte) (map[string]any, error) {
		n := parses.Add(1)
		if rewriting.Load() {
			require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("t", 10+int(n))), 0o600))
			bumpModTime(t, path)
		}
		return contentParser(content)
	}
	// No reload interval, so only the startup retry can complete the first load.
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: parse})
	fl.retryInterval = 10 * time.Millisecond
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()), "a torn first read must not fail Start")
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	_, found, err := fl.Lookup(t.Context(), "val")
	require.NoError(t, err)
	assert.False(t, found, "a torn first read must not be published")

	rewriting.Store(false)
	require.Eventually(t, func() bool {
		_, found, _ := fl.Lookup(t.Context(), "val")
		return found
	}, 5*time.Second, 10*time.Millisecond, "the startup retry must load the file once it settles")
}

func TestFileLookupRereadsFileReplacedWithSameStamp(t *testing.T) {
	path := writeFile(t, "v1")
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: contentParser})
	fl.now = settledClock
	_, err := fl.load()
	require.NoError(t, err)
	fi, err := os.Stat(path)
	require.NoError(t, err)

	// mv of a same-size file carrying the old modification time: only the file's
	// identity differs.
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	require.NoError(t, os.WriteFile(replacement, []byte("v2"), 0o600))
	require.NoError(t, os.Chtimes(replacement, fi.ModTime(), fi.ModTime()))
	require.NoError(t, os.Rename(replacement, path))

	_, err = fl.load()
	require.NoError(t, err)
	assert.Equal(t, "v2", lookupVal(t, fl), "a replaced file must be re-read")
}

func TestFileLookupRereadsInPlaceRewriteWithRestoredModTime(t *testing.T) {
	path := writeFile(t, "v1")
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: contentParser})
	fl.now = settledClock
	_, err := fl.load()
	require.NoError(t, err)
	fi, err := os.Stat(path)
	require.NoError(t, err)

	// cp -p over an existing file: same inode, same size, modification time
	// restored. Only the change time moves.
	waitPastChangeTime(t, path)
	require.NoError(t, os.WriteFile(path, []byte("v2"), 0o600))
	require.NoError(t, os.Chtimes(path, fi.ModTime(), fi.ModTime()))

	_, err = fl.load()
	require.NoError(t, err)
	assert.Equal(t, "v2", lookupVal(t, fl), "an in-place rewrite must be re-read")
}

func TestFileLookupSettlesOnChangeTime(t *testing.T) {
	path := writeFile(t, "v1")
	// An old modification time, as cp -p leaves, on a file that just changed.
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(path, old, old))

	var parses atomic.Int64
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: countingParser(&parses)})
	_, err := fl.load()
	require.NoError(t, err)
	_, err = fl.load()
	require.NoError(t, err)
	assert.Equal(t, int64(2), parses.Load(), "a fresh change time must keep the stamp unsettled")
}

func TestFileLookupSurfacesReStatErrors(t *testing.T) {
	path := writeFile(t, "v1")
	var parses atomic.Int64
	// Remove the file after the read but before the re-stat, so the re-stat fails.
	parse := func(content []byte) (map[string]any, error) {
		if parses.Add(1) == 1 {
			require.NoError(t, os.Remove(path))
		}
		return contentParser(content)
	}
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: parse})

	_, err := fl.load()
	require.ErrorContains(t, err, "failed to read file")
	_, found, _ := fl.Lookup(t.Context(), "val")
	assert.False(t, found, "a failed load must not publish data")
}

func TestFileLookupSurfacesRetryReadErrors(t *testing.T) {
	path := writeFile(t, "v1")
	var parses atomic.Int64
	// Rewrite the file mid-read so the re-stat forces a retry, and make that retry fail.
	parse := func(content []byte) (map[string]any, error) {
		if parses.Add(1) == 1 {
			require.NoError(t, os.WriteFile(path, []byte("BAD"), 0o600))
			bumpModTime(t, path)
		}
		if strings.TrimSpace(string(content)) == "BAD" {
			return nil, errors.New("parse failed")
		}
		return contentParser(content)
	}
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: parse})

	_, err := fl.load()
	require.ErrorContains(t, err, "failed to parse file")
	_, found, _ := fl.Lookup(t.Context(), "val")
	assert.False(t, found, "a failed retry must not publish data")
}

func TestFileLookupKeepsLastGoodWhenFileGoesAway(t *testing.T) {
	path := writeFile(t, "v1")
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: contentParser})
	_, err := fl.load()
	require.NoError(t, err)

	require.NoError(t, os.Remove(path))
	_, err = fl.load()
	require.ErrorContains(t, err, "failed to read file")
	assert.Equal(t, "v1", lookupVal(t, fl), "a failed reload must keep the last good data")
}

func TestFileLookupSkippedReloadDoesNotRunCallback(t *testing.T) {
	path := writeFile(t, "v1")
	var successes, failures atomic.Int64
	fl := NewFileLookup(FileLookupSettings{
		Path:           path,
		ReloadInterval: 10 * time.Millisecond,
		Parse:          contentParser,
		OnReload: func(_ context.Context, success bool) {
			if success {
				successes.Add(1)
			} else {
				failures.Add(1)
			}
		},
	})
	fl.now = settledClock
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	// Every tick finds the file unchanged, so none of them counts as a reload.
	require.Never(t, func() bool { return successes.Load()+failures.Load() > 0 },
		200*time.Millisecond, 10*time.Millisecond)

	require.NoError(t, os.WriteFile(path, []byte("v2"), 0o600))
	bumpModTime(t, path)
	require.Eventually(t, func() bool { return successes.Load() > 0 }, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, "v2", lookupVal(t, fl))
	assert.Zero(t, failures.Load())
}

// TestFileLookupReloadDoesNotBlockLookups parks a reload after it has read and
// parsed the new content but before it publishes, and asserts that a lookup still
// completes against the previously published data rather than waiting on it.
func TestFileLookupReloadDoesNotBlockLookups(t *testing.T) {
	path := writeFile(t, "v1")
	reloading := make(chan struct{}) // closed once the reload is parked mid-flight
	release := make(chan struct{})   // closed to let the parked reload finish
	var parses atomic.Int64
	parse := func(content []byte) (map[string]any, error) {
		if parses.Add(1) == 2 {
			close(reloading)
			<-release
		}
		return contentParser(content)
	}
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: parse})
	_, err := fl.load()
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("v2"), 0o600))
	bumpModTime(t, path)

	reloadDone := make(chan error, 1)
	go func() {
		_, err := fl.load()
		reloadDone <- err
	}()
	<-reloading

	lookupDone := make(chan any, 1)
	go func() {
		v, _, _ := fl.Lookup(t.Context(), "val")
		lookupDone <- v
	}()
	select {
	case v := <-lookupDone:
		assert.Equal(t, "v1", v, "the lookup must see the old data while the reload is parked")
	case <-time.After(2 * time.Second):
		require.FailNow(t, "a lookup blocked while a reload was in flight")
	}

	close(release)
	require.NoError(t, <-reloadDone)
	assert.Equal(t, "v2", lookupVal(t, fl))
}

func TestFileLookupAlwaysRereadsWithoutChangeTime(t *testing.T) {
	var parses atomic.Int64
	fl := NewFileLookup(FileLookupSettings{Path: writeFile(t, "v1"), Parse: countingParser(&parses)})
	fl.now = settledClock
	// A filesystem with no change time, such as FAT, gives an incomplete stamp.
	fl.stat = func(path string) (fileStamp, error) {
		stamp, err := statStamp(path)
		stamp.changeTime, stamp.complete = time.Time{}, false
		return stamp, err
	}

	_, err := fl.load()
	require.NoError(t, err)
	_, err = fl.load()
	require.NoError(t, err)
	assert.Equal(t, int64(2), parses.Load(), "a stamp without a change time must never skip the read")
}

func TestFileLookupDeferredFirstLoadIsNotAReload(t *testing.T) {
	path := writeFile(t, "v1")
	var rewriting atomic.Bool
	rewriting.Store(true)
	var parses atomic.Int64
	parse := func(content []byte) (map[string]any, error) {
		n := parses.Add(1)
		if rewriting.Load() {
			require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("t", 10+int(n))), 0o600))
			bumpModTime(t, path)
		}
		return contentParser(content)
	}
	var callbacks atomic.Int64
	fl := NewFileLookup(FileLookupSettings{
		Path:           path,
		Parse:          parse,
		ReloadInterval: time.Hour,
		OnReload:       func(context.Context, bool) { callbacks.Add(1) },
	})
	fl.retryInterval = 10 * time.Millisecond
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	// The retry, not the hour-long reload interval, completes the first load.
	rewriting.Store(false)
	require.Eventually(t, func() bool {
		_, found, _ := fl.Lookup(t.Context(), "val")
		return found
	}, 5*time.Second, 10*time.Millisecond)
	assert.Zero(t, callbacks.Load(), "completing the first load must not count as a reload")
}

func TestFileLookupConfirmsRetriedFirstLoadWithoutReloadInterval(t *testing.T) {
	path := writeFile(t, "v1")
	var parses atomic.Int64
	// The first parse rewrites the file once, so Start publishes an unconfirmed
	// retry read. With no reload interval nothing else would ever read the file.
	parse := func(content []byte) (map[string]any, error) {
		if parses.Add(1) == 1 {
			require.NoError(t, os.WriteFile(path, []byte("rewritten"), 0o600))
			bumpModTime(t, path)
		}
		return contentParser(content)
	}
	fl := NewFileLookup(FileLookupSettings{Path: path, Parse: parse})
	fl.retryInterval = 10 * time.Millisecond
	require.NoError(t, fl.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, fl.Shutdown(t.Context())) }()

	require.Eventually(t, func() bool { return parses.Load() == 3 }, 5*time.Second, 10*time.Millisecond,
		"an unconfirmed first load must be read again")
	require.Never(t, func() bool { return parses.Load() > 3 }, 200*time.Millisecond, 10*time.Millisecond,
		"the retry must stop after a clean read")
}
