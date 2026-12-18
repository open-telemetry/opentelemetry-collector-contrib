// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package credentialsfile

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestNewValueResolver_Static(t *testing.T) {
	t.Parallel()
	r, err := NewValueResolver("myvalue", "", zap.NewNop())
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	assert.Equal(t, "myvalue", r.Value())
	require.NoError(t, r.Shutdown())
}

func TestNewValueResolver_EmptyBoth(t *testing.T) {
	t.Parallel()
	_, err := NewValueResolver("", "", zap.NewNop())
	require.ErrorIs(t, err, errNoValueProvided)
}

func TestNewValueResolver_FilePreferredOverInline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("fromfile"), 0o600))

	r, err := NewValueResolver("inline", f, zaptest.NewLogger(t))
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	defer func() { require.NoError(t, r.Shutdown()) }()

	assert.Equal(t, "fromfile", r.Value())
}

func TestFileWatcher_StartFailsMissingFile(t *testing.T) {
	t.Parallel()
	r, err := NewValueResolver("", "/nonexistent/path/secret", zaptest.NewLogger(t))
	require.NoError(t, err)
	require.Error(t, r.Start(t.Context()))
}

func TestFileWatcher_StartWithRetryOptionToleratesMissingFile(t *testing.T) {
	t.Parallel()
	r, err := NewValueResolver("", "/nonexistent/path/secret", zaptest.NewLogger(t),
		WithRetry(RetryOnFailureConfig{Enabled: true, MaxRetries: 1, Interval: time.Second}))
	require.NoError(t, err)
	require.Error(t, r.Start(t.Context()))
}

func TestFileWatcher_PicksUpFileAfterItAppears(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	f := filepath.Join(dir, "secret")

	r, err := NewValueResolver("", f, zaptest.NewLogger(t),
		WithRetry(RetryOnFailureConfig{Enabled: true, MaxRetries: 5, Interval: 100 * time.Millisecond}))
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Shutdown()) }()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	errCh := make(chan error, 1)

	go func() {
		errCh <- r.Start(ctx)
	}()

	// Simulate the file appearing later
	time.Sleep(200 * time.Millisecond)
	require.NoError(t, os.WriteFile(f, []byte("secret"), 0o600))

	select {
	case err := <-errCh:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("timeout waiting for Start with retry")
	}
}

func TestFileWatcher_RetryDoesNotWaitWhenFileExists(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("secret"), 0o600))

	// A large Interval must not delay startup when the file already exists:
	// the interval is only applied after a failed read attempt.
	r, err := NewValueResolver("", f, zaptest.NewLogger(t),
		WithRetry(RetryOnFailureConfig{Enabled: true, MaxRetries: 1, Interval: time.Hour}))
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Shutdown()) }()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	require.NoError(t, r.Start(ctx))
	assert.Equal(t, "secret", r.Value())
}

func TestFileWatcher_RetryUnlimitedPicksUpFileAfterManyIntervals(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	f := filepath.Join(dir, "secret")

	// MaxRetries == 0 means retry indefinitely. The file appears only after
	// several intervals have elapsed.
	r, err := NewValueResolver(
		"",
		f, zaptest.NewLogger(t),
		WithRetry(
			RetryOnFailureConfig{
				Enabled:    true,
				MaxRetries: 0,
				Interval:   20 * time.Millisecond,
			},
		),
	)
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Shutdown()) }()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- r.Start(ctx)
	}()

	// Delay well beyond several retry intervals before the file appears.
	time.Sleep(300 * time.Millisecond)
	require.NoError(t, os.WriteFile(f, []byte("secret"), 0o600))

	select {
	case err := <-errCh:
		require.NoError(t, err)
		assert.Equal(t, "secret", r.Value())
	case <-ctx.Done():
		t.Fatal("timeout waiting for Start with unlimited retry")
	}
}

func TestFileWatcher_RetryUnlimitedStopsOnContextCancel(t *testing.T) {
	t.Parallel()

	// MaxRetries == 0 retries forever, so a permanently-missing file must never
	// return the max-retries error; it only exits once the context is cancelled.
	r, err := NewValueResolver(
		"",
		"/nonexistent/path/secret",
		zaptest.NewLogger(t),
		WithRetry(
			RetryOnFailureConfig{
				Enabled:    true,
				MaxRetries: 0,
				Interval:   20 * time.Millisecond,
			},
		),
	)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- r.Start(ctx)
	}()

	select {
	case err := <-errCh:
		require.Error(t, err)
		// It must fail because the context was cancelled, not because a retry
		// limit was reached.
		assert.ErrorContains(t, err, "retry")
		assert.NotContains(t, err.Error(), "max number of retries")
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after context cancellation")
	}
}

func TestFileWatcher_StartFailsEmptyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("  \n  "), 0o600))

	r, err := NewValueResolver("", f, zaptest.NewLogger(t))
	require.NoError(t, err)
	require.Error(t, r.Start(t.Context()))
}

func TestFileWatcher_TrimsWhitespace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("  mytoken\n"), 0o600))

	r, err := NewValueResolver("", f, zaptest.NewLogger(t))
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	defer func() { require.NoError(t, r.Shutdown()) }()

	assert.Equal(t, "mytoken", r.Value())
}

func TestFileWatcher_DoubleStartFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("mytoken"), 0o600))

	r, err := NewValueResolver("", f, zaptest.NewLogger(t))
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	defer func() { require.NoError(t, r.Shutdown()) }()

	// Second start should fail
	err = r.Start(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already started")
}

func TestFileWatcher_UpdatesOnWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("original"), 0o600))

	r, err := NewValueResolver("", f, zaptest.NewLogger(t))
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	defer func() { require.NoError(t, r.Shutdown()) }()

	assert.Equal(t, "original", r.Value())

	require.NoError(t, os.WriteFile(f, []byte("updated"), 0o600))
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, "updated", r.Value())
	}, 5*time.Second, 50*time.Millisecond)
}

func TestFileWatcher_UpdatesOnAtomicReplace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("original"), 0o600))

	r, err := NewValueResolver("", f, zaptest.NewLogger(t))
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	defer func() { require.NoError(t, r.Shutdown()) }()

	// Simulate atomic replacement: write to temp file, then rename
	tmp := filepath.Join(dir, "secret.tmp")
	require.NoError(t, os.WriteFile(tmp, []byte("replaced"), 0o600))
	require.NoError(t, os.Rename(tmp, f))

	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, "replaced", r.Value())
	}, 5*time.Second, 50*time.Millisecond)
}

func TestFileWatcher_KeepsLastValueOnDelete(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("keepme"), 0o600))

	r, err := NewValueResolver("", f, zaptest.NewLogger(t))
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	defer func() { require.NoError(t, r.Shutdown()) }()

	require.NoError(t, os.Remove(f))
	// Give the watcher time to process the event
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, "keepme", r.Value())
}

func TestFileWatcher_ClearOnEmptyClearsValueOnEmptyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("revokeme"), 0o600))

	changes := make(chan string, 10)
	r, err := NewValueResolver("", f, zaptest.NewLogger(t),
		WithOnChange(func(v string) { changes <- v }), WithClearOnEmpty())
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	defer func() { require.NoError(t, r.Shutdown()) }()

	assert.Equal(t, "revokeme", r.Value())
	assert.Equal(t, "revokeme", <-changes)

	// Emptying the file withdraws the credential: the last value must not be kept.
	require.NoError(t, os.Truncate(f, 0))
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Empty(c, r.Value())
	}, 5*time.Second, 50*time.Millisecond)
	select {
	case v := <-changes:
		assert.Empty(t, v)
	case <-time.After(5 * time.Second):
		t.Fatal("onChange was not called for the emptied file")
	}
}

// TestFileWatcher_UpdatesOnKubernetesSymlinkSwap verifies that the watcher
// picks up changes when the backing file is rotated using the Kubernetes-style
// atomic symlink swap used for projected volumes (ConfigMaps, Secrets,
// serviceAccountToken).
//
// Layout:
//
//	mountDir/
//	  .data -> .ts_1   (symlink to timestamped dir)
//	  .ts_1/
//	    secret          (actual file)
//	  secret -> .data/secret  (symlink through .data)
//
// On rotation the kubelet creates a new timestamped dir, writes new content,
// atomically swaps .data via rename, then removes the old timestamped dir.
func TestFileWatcher_UpdatesOnKubernetesSymlinkSwap(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Atomic symlink swaps with rename(2) are not supported on Windows")
	}

	mountDir := t.TempDir()

	// Initial timestamped directory with secret file
	ts1Dir := filepath.Join(mountDir, ".ts_1")
	require.NoError(t, os.Mkdir(ts1Dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ts1Dir, "secret"), []byte("original"), 0o600))

	// .data -> .ts_1
	require.NoError(t, os.Symlink(".ts_1", filepath.Join(mountDir, ".data")))
	// secret -> .data/secret
	secretFile := filepath.Join(mountDir, "secret")
	require.NoError(t, os.Symlink(filepath.Join(".data", "secret"), secretFile))

	// Sanity check
	got, err := os.ReadFile(secretFile)
	require.NoError(t, err)
	require.Equal(t, "original", string(got))

	r, err := NewValueResolver("", secretFile, zaptest.NewLogger(t))
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context()))
	defer func() { require.NoError(t, r.Shutdown()) }()

	assert.Equal(t, "original", r.Value())

	// Simulate Kubernetes rotation: new timestamped dir, atomic .data swap, old dir removal
	ts2Dir := filepath.Join(mountDir, ".ts_2")
	require.NoError(t, os.Mkdir(ts2Dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(ts2Dir, "secret"), []byte("rotated"), 0o600))

	tmpLink := filepath.Join(mountDir, ".data_tmp")
	require.NoError(t, os.Symlink(".ts_2", tmpLink))
	require.NoError(t, os.Rename(tmpLink, filepath.Join(mountDir, ".data")))
	require.NoError(t, os.RemoveAll(ts1Dir))

	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, "rotated", r.Value())
	}, 5*time.Second, 50*time.Millisecond, "value was not refreshed after symlink rotation")
}

// startWatcher starts a file watcher for path that rechecks the path every
// recheck interval.
func startWatcher(t *testing.T, path string, recheck time.Duration) ValueResolver {
	t.Helper()
	r, err := NewValueResolver("", path, zaptest.NewLogger(t))
	require.NoError(t, err)
	r.(*fileWatcher).recheck = recheck
	require.NoError(t, r.Start(t.Context()))
	return r
}

func assertValueEventually(t *testing.T, r ValueResolver, want string) {
	t.Helper()
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, want, r.Value())
	}, 5*time.Second, 20*time.Millisecond, "value was not refreshed to %q", want)
}

// replaceSymlink atomically points link at target, as `ln -s target tmp && mv -T tmp link` does.
func replaceSymlink(t *testing.T, link, target string) {
	t.Helper()
	tmp := link + ".tmp"
	require.NoError(t, os.Symlink(target, tmp))
	require.NoError(t, os.Rename(tmp, link))
}

// TestFileWatcher_UpdatesOnSymlinkRetarget verifies that the watcher follows a
// symlink that is pointed at another file while the previous target is kept,
// which no event on the previous target reports.
func TestFileWatcher_UpdatesOnSymlinkRetarget(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Atomic symlink swaps with rename(2) are not supported on Windows")
	}

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "secret.v1"), []byte("original"), 0o600))
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.Symlink("secret.v1", f))

	r := startWatcher(t, f, 50*time.Millisecond)
	defer func() { require.NoError(t, r.Shutdown()) }()
	assert.Equal(t, "original", r.Value())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "secret.v2"), []byte("rotated"), 0o600))
	replaceSymlink(t, f, "secret.v2")
	assertValueEventually(t, r, "rotated")

	// The watch must have moved to the new target as well.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "secret.v2"), []byte("rewritten"), 0o600))
	assertValueEventually(t, r, "rewritten")
}

// TestFileWatcher_UpdatesOnParentSymlinkRetarget verifies that the watcher
// follows the path when a symlink further up the path is pointed at another
// directory.
//
// Layout:
//
//	baseDir/
//	  current -> releases/1
//	  releases/
//	    1/secret
//	    2/secret
func TestFileWatcher_UpdatesOnParentSymlinkRetarget(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Atomic symlink swaps with rename(2) are not supported on Windows")
	}

	baseDir := t.TempDir()
	for release, content := range map[string]string{"1": "original", "2": "rotated"} {
		releaseDir := filepath.Join(baseDir, "releases", release)
		require.NoError(t, os.MkdirAll(releaseDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(releaseDir, "secret"), []byte(content), 0o600))
	}
	current := filepath.Join(baseDir, "current")
	require.NoError(t, os.Symlink(filepath.Join("releases", "1"), current))

	r := startWatcher(t, filepath.Join(current, "secret"), 50*time.Millisecond)
	defer func() { require.NoError(t, r.Shutdown()) }()
	assert.Equal(t, "original", r.Value())

	replaceSymlink(t, current, filepath.Join("releases", "2"))
	assertValueEventually(t, r, "rotated")

	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "releases", "2", "secret"), []byte("rewritten"), 0o600))
	assertValueEventually(t, r, "rewritten")
}

// TestFileWatcher_UpdatesAfterRenameAway verifies that the watcher picks up a
// new file after the previous one was renamed away, as `sed -i.bak` and
// `mv -b` do, including when the new file only appears later.
func TestFileWatcher_UpdatesAfterRenameAway(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("original"), 0o600))

	r := startWatcher(t, f, 50*time.Millisecond)
	defer func() { require.NoError(t, r.Shutdown()) }()

	require.NoError(t, os.Rename(f, f+".bak"))
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, "original", r.Value())

	require.NoError(t, os.WriteFile(f, []byte("rotated"), 0o600))
	assertValueEventually(t, r, "rotated")

	require.NoError(t, os.WriteFile(f, []byte("rewritten"), 0o600))
	assertValueEventually(t, r, "rewritten")
}

// TestFileWatcher_UpdatesAfterDeleteAndRecreate verifies that the watcher
// picks up a file that is deleted and created again some time later.
func TestFileWatcher_UpdatesAfterDeleteAndRecreate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("original"), 0o600))

	r := startWatcher(t, f, 50*time.Millisecond)
	defer func() { require.NoError(t, r.Shutdown()) }()

	require.NoError(t, os.Remove(f))
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, "original", r.Value())

	require.NoError(t, os.WriteFile(f, []byte("recreated"), 0o600))
	assertValueEventually(t, r, "recreated")

	require.NoError(t, os.WriteFile(f, []byte("rewritten"), 0o600))
	assertValueEventually(t, r, "rewritten")
}

// TestFileWatcher_RenameAwayAndDeleteDoesNotBlock verifies that the watcher
// keeps working, and shuts down, when the watched file is renamed away and
// deleted right away.
func TestFileWatcher_RenameAwayAndDeleteDoesNotBlock(t *testing.T) {
	t.Parallel()
	for i := range 10 {
		dir := t.TempDir()
		f := filepath.Join(dir, "secret")
		require.NoError(t, os.WriteFile(f, []byte("original"), 0o600))

		r := startWatcher(t, f, 50*time.Millisecond)

		require.NoError(t, os.Rename(f, f+".bak"))
		require.NoError(t, os.Remove(f+".bak"))
		require.NoError(t, os.WriteFile(f, []byte("rotated"), 0o600))
		assertValueEventually(t, r, "rotated")

		done := make(chan error, 1)
		go func() { done <- r.Shutdown() }()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatalf("Shutdown did not return (run %d)", i)
		}
	}
}

// TestFileWatcher_UpdatesWhenUnreadableTargetBecomesReadable verifies that a
// file that could not be read when the path started resolving to it is read
// once it becomes readable, even though its contents did not change.
func TestFileWatcher_UpdatesWhenUnreadableTargetBecomesReadable(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Atomic symlink swaps with rename(2) are not supported on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("File permissions do not restrict root")
	}

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "secret.v1"), []byte("original"), 0o600))
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.Symlink("secret.v1", f))

	r := startWatcher(t, f, 50*time.Millisecond)
	defer func() { require.NoError(t, r.Shutdown()) }()

	v2 := filepath.Join(dir, "secret.v2")
	require.NoError(t, os.WriteFile(v2, []byte("rotated"), 0o600))
	require.NoError(t, os.Chmod(v2, 0o000))
	replaceSymlink(t, f, "secret.v2")
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, "original", r.Value())

	require.NoError(t, os.Chmod(v2, 0o600))
	assertValueEventually(t, r, "rotated")
}

// TestFileWatcher_FollowsRenameOverBursts verifies that the watcher keeps
// following the file through many replacements by rename in quick succession,
// from file system events alone.
func TestFileWatcher_FollowsRenameOverBursts(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("Exercises the event order of the inotify backend")
	}

	dir := t.TempDir()
	f := filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(f, []byte("v0"), 0o600))

	// Disable the recheck, so that only events can keep the watch in place.
	r := startWatcher(t, f, time.Hour)
	defer func() { require.NoError(t, r.Shutdown()) }()

	// Each cycle replaces the file 3 to 11 times, like a rotation that adds a
	// new value and then removes the old one.
	tmp := f + ".tmp"
	for cycle := range 3000 {
		var want string
		for i := range 3 + cycle%9 {
			want = fmt.Sprintf("c%d-%d", cycle, i)
			require.NoError(t, os.WriteFile(tmp, []byte(want), 0o600))
			require.NoError(t, os.Rename(tmp, f))
		}
		deadline := time.Now().Add(2 * time.Second)
		for r.Value() != want && time.Now().Before(deadline) {
			time.Sleep(100 * time.Microsecond)
		}
		require.Equal(t, want, r.Value(), "value not refreshed in cycle %d", cycle)
	}
}
