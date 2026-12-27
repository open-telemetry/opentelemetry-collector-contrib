// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package windows

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/sys/windows"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

const (
	resubscribedMsg = "Resubscribed to Windows Event Log"
	readFailedMsg   = "Failed to read events from subscription"
)

// newReconnectTestInput returns an input that logs to an observer, with evtClose mocked.
// Mocks in these tests are registered with t.Cleanup, not defer, so they outlive the Stop that
// startReconnectTestInput registers.
func newReconnectTestInput(t *testing.T, remote, eventDriven bool) (*Input, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.DebugLevel)
	input := newInput(component.TelemetrySettings{Logger: zap.New(core)})
	input.channel = "test-channel"
	input.startAt = "end"
	input.maxReads = 10
	input.currentMaxReads = 10
	input.pollInterval = time.Millisecond
	input.waitTimeout = 10 * time.Millisecond
	input.eventDrivenScraping = eventDriven
	input.buffer = NewBuffer()
	input.processEvent = func(context.Context, Event) error { return nil }
	if remote {
		input.remote = RemoteConfig{Server: "remote-server"}
		input.startRemoteSession = func() error { return nil }
	}

	t.Cleanup(mockWithDeferredRestore(&evtClose, func(uintptr) error { return nil }))
	return input, logs
}

// setResubscribeBackoff shortens the resubscribe backoff. Call it before starting the input.
func setResubscribeBackoff(t *testing.T, minBackoff, maxBackoff time.Duration) {
	t.Cleanup(mockWithDeferredRestore(&resubscribeMinBackoff, minBackoff))
	t.Cleanup(mockWithDeferredRestore(&resubscribeMaxBackoff, maxBackoff))
}

func setNonTransientGracePeriod(t *testing.T, d time.Duration) {
	t.Cleanup(mockWithDeferredRestore(&nonTransientGracePeriod, d))
}

// mockSubscribe makes the n-th evtSubscribe call (from 1) fail with openErr(n), or return a fake
// handle when that is nil. It returns the call counter.
func mockSubscribe(t *testing.T, openErr func(n int32) error) *atomic.Int32 {
	calls := &atomic.Int32{}
	t.Cleanup(mockWithDeferredRestore(&evtSubscribe, func(uintptr, windows.Handle, *uint16, *uint16, uintptr, uintptr, uintptr, uint32) (uintptr, error) {
		if err := openErr(calls.Add(1)); err != nil {
			return 0, err
		}
		return 42, nil
	}))
	return calls
}

func mockNext(t *testing.T, next func(events *uintptr, returned *uint32) error) {
	t.Cleanup(mockWithDeferredRestore(&evtNext, func(_ uintptr, _ uint32, events *uintptr, _, _ uint32, returned *uint32) error {
		return next(events, returned)
	}))
}

// mockOneEvent makes evtNext fail with readErr() while that is not nil, then return a single fake
// event on the first successful read and no events after that. It mocks the bookmark calls made once
// the event is processed.
func mockOneEvent(t *testing.T, readErr func() error) {
	var served atomic.Bool
	mockNext(t, func(events *uintptr, returned *uint32) error {
		if err := readErr(); err != nil {
			return err
		}
		if served.CompareAndSwap(false, true) {
			*events = 7 // fake event handle
			*returned = 1
		}
		return nil
	})
	t.Cleanup(mockWithDeferredRestore(&evtCreateBookmark, func(*uint16) (uintptr, error) { return 1, nil }))
	t.Cleanup(mockWithDeferredRestore(&evtUpdateBookmark, func(uintptr, uintptr) error { return nil }))
	t.Cleanup(mockWithDeferredRestore(&evtRender, func(uintptr, uintptr, uint32, uint32, *byte) (*uint32, error) { return new(uint32), nil }))
}

// countProcessed makes the input count the events it processes.
func countProcessed(input *Input) *atomic.Int32 {
	processed := &atomic.Int32{}
	input.processEvent = func(context.Context, Event) error {
		processed.Add(1)
		return nil
	}
	return processed
}

// startReconnectTestInput starts the input and stops it at cleanup.
func startReconnectTestInput(t *testing.T, input *Input) {
	t.Helper()
	require.NoError(t, input.Start(testutil.NewMockPersister("")))
	t.Cleanup(func() { stopWithin(t, input) })
}

func stopWithin(t *testing.T, input *Input) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- input.Stop() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Stop did not return")
	}
}

func levels(entries []observer.LoggedEntry) []zapcore.Level {
	out := make([]zapcore.Level, 0, len(entries))
	for i := range entries {
		out = append(out, entries[i].Level)
	}
	return out
}

// TestEventDrivenResubscribesAfterInvalidHandle verifies that when a read fails with
// ERROR_INVALID_HANDLE and reopening fails several times, the event-driven reader keeps
// retrying until the subscription is back and then reads from it.
func TestEventDrivenResubscribesAfterInvalidHandle(t *testing.T) {
	const failures = 3
	setResubscribeBackoff(t, time.Millisecond, 4*time.Millisecond)
	input, logs := newReconnectTestInput(t, true, true)

	// The first open succeeds; the next `failures` reopens fail; the one after succeeds.
	opens := mockSubscribe(t, func(n int32) error {
		if n > 1 && n <= 1+failures {
			return windows.RPC_S_SERVER_UNAVAILABLE
		}
		return nil
	})
	var readsAfterRecovery atomic.Int32
	mockNext(t, func(*uintptr, *uint32) error {
		if opens.Load() == 1 {
			return windows.ERROR_INVALID_HANDLE
		}
		readsAfterRecovery.Add(1)
		return nil
	})

	startReconnectTestInput(t, input)

	// Reads keep happening after recovery, so the reader is alive and subscribed.
	require.Eventually(t, func() bool { return readsAfterRecovery.Load() >= 3 }, 10*time.Second, time.Millisecond)
	assert.Equal(t, int32(1+failures+1), opens.Load(), "the first open, then failures+1 reopen attempts")

	failed := logs.FilterMessage(resubscribeFailedMsg).All()
	assert.Equal(t, []zapcore.Level{zapcore.ErrorLevel, zapcore.DebugLevel, zapcore.DebugLevel}, levels(failed),
		"identical failures after the first are logged at Debug")
	assert.Equal(t, "remote-server", failed[0].ContextMap()["server"])

	resubscribed := logs.FilterMessage(resubscribedMsg).All()
	require.Len(t, resubscribed, 1)
	assert.Equal(t, zapcore.InfoLevel, resubscribed[0].Level)
	assert.Equal(t, int64(failures), resubscribed[0].ContextMap()["failed_attempts"])
	assert.Equal(t, "remote-server", resubscribed[0].ContextMap()["server"])
	assert.Equal(t, "test-channel", resubscribed[0].ContextMap()["channel"])
}

// TestStartRetriesOpenErrors verifies that a failed first open is retried by the event-driven
// reader after the initial backoff, for local and remote inputs, including non-transient errors from
// a remote host when channel errors are ignored, and that events are read once the subscription is open.
func TestStartRetriesOpenErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		remote   bool
		err      error
		ignore   bool
		wantWarn string
	}{
		{
			name:     "remote transient error",
			remote:   true,
			err:      windows.RPC_S_SERVER_UNAVAILABLE,
			wantWarn: "Transient error opening subscription for remote server, continuing",
		},
		{
			name:     "remote access denied with ignore_channel_errors",
			remote:   true,
			err:      windows.ERROR_ACCESS_DENIED,
			ignore:   true,
			wantWarn: "failed to open subscription for remote server: remote-server",
		},
		{
			name:     "remote channel not found with ignore_channel_errors",
			remote:   true,
			err:      windows.ERROR_EVT_CHANNEL_NOT_FOUND,
			ignore:   true,
			wantWarn: "failed to open subscription for remote server: remote-server",
		},
		{
			name:     "local transient error",
			err:      windows.RPC_S_SERVER_UNAVAILABLE,
			wantWarn: "Transient error opening local subscription, continuing",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const initialBackoff = 50 * time.Millisecond
			setResubscribeBackoff(t, initialBackoff, initialBackoff)
			input, logs := newReconnectTestInput(t, tc.remote, true)
			input.ignoreChannelErrors = tc.ignore
			processed := countProcessed(input)

			// The first open and the first retry fail, the second retry succeeds.
			opens := mockSubscribe(t, func(n int32) error {
				if n <= 2 {
					return tc.err
				}
				return nil
			})
			mockOneEvent(t, func() error { return nil })

			beforeStart := time.Now()
			startReconnectTestInput(t, input)

			require.Eventually(t, func() bool { return processed.Load() == 1 }, 10*time.Second, time.Millisecond)
			assert.Equal(t, int32(3), opens.Load())
			assert.Equal(t, 1, logs.FilterMessage(tc.wantWarn).Len())

			failed := logs.FilterMessage(resubscribeFailedMsg).All()
			require.Len(t, failed, 1)
			assert.GreaterOrEqual(t, failed[0].Time.Sub(beforeStart), initialBackoff, "first retry must wait for the initial backoff")
			assert.Equal(t, 1, logs.FilterMessage(resubscribedMsg).Len())
		})
	}
}

// TestStartDoesNotRetryNonTransientOpenErrors verifies that a local input still gives up on the
// subscription at Start when channel errors are ignored.
func TestStartDoesNotRetryNonTransientOpenErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "channel not found", err: windows.ERROR_EVT_CHANNEL_NOT_FOUND},
		{name: "access denied", err: windows.ERROR_ACCESS_DENIED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setResubscribeBackoff(t, time.Millisecond, time.Millisecond)
			input, _ := newReconnectTestInput(t, false, true)
			input.ignoreChannelErrors = true
			opens := mockSubscribe(t, func(int32) error { return tc.err })

			startReconnectTestInput(t, input)

			assert.Never(t, func() bool { return opens.Load() != 1 }, 100*time.Millisecond, time.Millisecond,
				"the open must not be retried")
		})
	}
}

// TestNonTransientGracePeriod verifies that the grace period covers consecutive non-transient errors
// only: a transient error starts it again.
func TestNonTransientGracePeriod(t *testing.T) {
	setNonTransientGracePeriod(t, time.Minute)
	var denied, notFound, unavailable error = windows.ERROR_ACCESS_DENIED, windows.ERROR_EVT_CHANNEL_NOT_FOUND, windows.RPC_S_SERVER_UNAVAILABLE
	var r reconnectState
	t0 := time.Now()
	at := t0.Add

	assert.False(t, r.nonTransientExpired(denied, at(0)))
	assert.False(t, r.nonTransientExpired(notFound, at(59*time.Second)))
	assert.True(t, r.nonTransientExpired(denied, at(time.Minute)))

	assert.False(t, r.nonTransientExpired(unavailable, at(2*time.Minute)), "a transient error never expires")
	assert.False(t, r.nonTransientExpired(denied, at(3*time.Minute)), "the grace period starts again after a transient error")
	assert.True(t, r.nonTransientExpired(denied, at(4*time.Minute)))
}

// TestGivesUpAfterGracePeriod verifies that the reader stops once non-transient errors have lasted
// for the grace period, after a lost subscription and after a failed first open, and that it logs an
// error and reports a permanent error unless channel errors are ignored, when it logs a warning.
func TestGivesUpAfterGracePeriod(t *testing.T) {
	for _, tc := range []struct {
		name             string
		ignore           bool
		firstOpenFails   bool
		wantStatusEvents int
		wantLevel        zapcore.Level
	}{
		{name: "lost subscription", wantStatusEvents: 1, wantLevel: zapcore.ErrorLevel},
		{name: "lost subscription with ignore_channel_errors", ignore: true, wantLevel: zapcore.WarnLevel},
		{name: "first open with ignore_channel_errors", ignore: true, firstOpenFails: true, wantLevel: zapcore.WarnLevel},
	} {
		for _, eventDriven := range []bool{false, true} {
			name := tc.name + " polling"
			if eventDriven {
				name = tc.name + " event driven"
			}
			t.Run(name, func(t *testing.T) {
				setResubscribeBackoff(t, time.Millisecond, 2*time.Millisecond)
				setNonTransientGracePeriod(t, 50*time.Millisecond)
				input, logs := newReconnectTestInput(t, true, eventDriven)
				input.ignoreChannelErrors = tc.ignore
				host := &mockStatusHost{Host: componenttest.NewNopHost()}
				input.SetHost(host)
				statusEvents := func() int {
					host.mu.Lock()
					defer host.mu.Unlock()
					return len(host.events)
				}

				opens := mockSubscribe(t, func(n int32) error {
					if n == 1 && !tc.firstOpenFails {
						return nil
					}
					return windows.ERROR_ACCESS_DENIED
				})
				mockNext(t, func(*uintptr, *uint32) error { return windows.ERROR_INVALID_HANDLE })

				beforeStart := time.Now()
				startReconnectTestInput(t, input)
				require.Eventually(t, func() bool { return logs.FilterMessage(gaveUpMsg).Len() == 1 }, 10*time.Second, time.Millisecond)
				assert.GreaterOrEqual(t, time.Since(beforeStart), 50*time.Millisecond, "the errors must be retried for the grace period")
				assert.Greater(t, opens.Load(), int32(2), "the errors must be retried during the grace period")

				// The reader has stopped: nothing is retried, logged or reported anymore.
				stopped := opens.Load()
				assert.Never(t, func() bool { return opens.Load() != stopped }, 50*time.Millisecond, time.Millisecond)
				gaveUp := logs.FilterMessage(gaveUpMsg).All()
				require.Len(t, gaveUp, 1)
				assert.Equal(t, tc.wantLevel, gaveUp[0].Level)
				require.Equal(t, tc.wantStatusEvents, statusEvents())
				if tc.wantStatusEvents == 1 {
					assert.Equal(t, componentstatus.StatusPermanentError, host.events[0].Status())
					assert.ErrorIs(t, host.events[0].Err(), windows.ERROR_ACCESS_DENIED)
				}
			})
		}
	}
}

// TestPollingResubscribeBackoff verifies that in polling mode a subscription that is not open is
// retried with backoff rather than on every poll, without trying to read from it.
func TestPollingResubscribeBackoff(t *testing.T) {
	t.Run("remote not retried before the backoff has passed", func(t *testing.T) {
		setResubscribeBackoff(t, time.Hour, time.Hour)
		input, logs := newReconnectTestInput(t, true, false)
		opens := mockSubscribe(t, func(n int32) error {
			if n == 1 {
				return windows.RPC_S_SERVER_UNAVAILABLE
			}
			return nil
		})

		// With a 1ms poll interval this spans many polls.
		startReconnectTestInput(t, input)
		assert.Never(t, func() bool { return opens.Load() > 1 }, 100*time.Millisecond, time.Millisecond,
			"only the first open may happen before the backoff has passed")
		stopWithin(t, input)

		assert.Zero(t, logs.FilterMessage(readFailedMsg).Len(), "a subscription that is not open must not be read")
	})

	t.Run("retried with exponential backoff", func(t *testing.T) {
		setResubscribeBackoff(t, 5*time.Millisecond, 20*time.Millisecond)
		input, logs := newReconnectTestInput(t, false, false)
		opens := mockSubscribe(t, func(int32) error { return windows.RPC_S_SERVER_UNAVAILABLE })

		startReconnectTestInput(t, input)
		require.Eventually(t, func() bool { return opens.Load() >= 5 }, 10*time.Second, time.Millisecond)
		stopWithin(t, input)

		failed := logs.FilterMessage(resubscribeFailedMsg).All()
		require.Len(t, failed, int(opens.Load())-1, "one log line per failed retry")
		wantLevels := make([]zapcore.Level, len(failed))
		for i := range wantLevels {
			wantLevels[i] = zapcore.DebugLevel
			if i == 0 || (i+1)%errorLogEveryFailures == 0 {
				wantLevels[i] = zapcore.ErrorLevel
			}
		}
		assert.Equal(t, wantLevels, levels(failed), "identical failures are logged at Debug between Error lines")
		// The first failure waits 5ms, then the delay doubles up to the 20ms cap.
		for i, want := range []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond} {
			assert.Equal(t, want, failed[i].ContextMap()["retry_in"], "retry %d", i+1)
		}
		assert.Zero(t, logs.FilterMessage(readFailedMsg).Len(), "a subscription that is not open must not be read")
	})
}

// TestPollingRemoteRecoversAfterInvalidHandle verifies the remote polling path end to end: a read
// fails with ERROR_INVALID_HANDLE, the first reopen fails, the next succeeds and events are read.
func TestPollingRemoteRecoversAfterInvalidHandle(t *testing.T) {
	setResubscribeBackoff(t, 10*time.Millisecond, 10*time.Millisecond)
	input, logs := newReconnectTestInput(t, true, false)
	processed := countProcessed(input)
	opens := mockSubscribe(t, func(n int32) error {
		if n == 2 {
			return windows.RPC_S_SERVER_UNAVAILABLE
		}
		return nil
	})
	mockOneEvent(t, func() error {
		if opens.Load() == 1 {
			return windows.ERROR_INVALID_HANDLE
		}
		return nil
	})

	startReconnectTestInput(t, input)
	require.Eventually(t, func() bool { return processed.Load() == 1 }, 10*time.Second, time.Millisecond)

	assert.Equal(t, int32(3), opens.Load())
	assert.Equal(t, 1, logs.FilterMessage(readFailedMsg).Len(), "only the invalid handle read may fail; the closed subscription is not read")
	resubscribed := logs.FilterMessage(resubscribedMsg).All()
	require.Len(t, resubscribed, 1)
	assert.Equal(t, int64(1), resubscribed[0].ContextMap()["failed_attempts"])
}

// TestEventDrivenWaitErrorDoesNotStopReader verifies that a failing Wait neither stops the
// event-driven reader nor makes it spin, and that it recovers.
func TestEventDrivenWaitErrorDoesNotStopReader(t *testing.T) {
	const minBackoff = 20 * time.Millisecond
	setResubscribeBackoff(t, minBackoff, 4*minBackoff)
	input, logs := newReconnectTestInput(t, false, true)
	opens := mockSubscribe(t, func(int32) error { return nil })

	// While failing, every read hits RPC_S_INVALID_BOUND and closing the subscription to recover from
	// it fails. That leaves the subscription with a handle but no signal event, so the next Wait fails.
	var failing atomic.Bool
	failing.Store(true)
	t.Cleanup(mockWithDeferredRestore(&evtClose, func(uintptr) error {
		if failing.Load() {
			return ErrorNotSupported
		}
		return nil
	}))
	var reads atomic.Int32
	mockNext(t, func(*uintptr, *uint32) error {
		if failing.Load() {
			return windows.RPC_S_INVALID_BOUND
		}
		reads.Add(1)
		return nil
	})

	beforeStart := time.Now()
	startReconnectTestInput(t, input)
	waitErrors := func() int { return logs.FilterMessage("Failed to wait for subscription signal").Len() }
	require.Eventually(t, func() bool { return waitErrors() >= 5 }, 10*time.Second, time.Millisecond)

	// Each failed Wait is followed by a pause of at least the minimum backoff, and so is each attempt.
	n, attempts := waitErrors(), int(opens.Load())-1
	bound := int(time.Since(beforeStart)/minBackoff) + 1
	assert.LessOrEqual(t, n, bound, "failed Waits must be paced by the backoff")
	assert.LessOrEqual(t, attempts, bound, "resubscribe attempts must be paced by the backoff")

	failing.Store(false)
	require.Eventually(t, func() bool { return reads.Load() >= 3 }, 10*time.Second, time.Millisecond)
	stopWithin(t, input)
}

// TestReadBatchResubscribeTriggers verifies which read errors make readBatch resubscribe.
func TestReadBatchResubscribeTriggers(t *testing.T) {
	callFailed := windows.RPC_S_CALL_FAILED
	for _, tc := range []struct {
		name      string
		remote    bool
		reads     []error // one per readBatch call; nil is a successful read of no events
		wantOpens int32
	}{
		{name: "remote error", remote: true, reads: []error{callFailed}, wantOpens: 1},
		{name: "remote invalid handle", remote: true, reads: []error{windows.ERROR_INVALID_HANDLE}, wantOpens: 1},
		{name: "remote errors between successful reads", remote: true, reads: []error{callFailed, nil, callFailed, nil, callFailed}, wantOpens: 3},
		// The second and third error fall inside the backoff started by the first resubscribe.
		{name: "remote consecutive errors", remote: true, reads: []error{callFailed, callFailed, callFailed}, wantOpens: 1},
		{name: "local consecutive errors", reads: []error{callFailed, callFailed, callFailed, callFailed, callFailed}},
		{name: "local invalid handle", reads: []error{windows.ERROR_INVALID_HANDLE}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, _ := newReconnectTestInput(t, tc.remote, false)
			opens := mockSubscribe(t, func(int32) error { return nil })
			var n int
			mockNext(t, func(*uintptr, *uint32) error {
				err := tc.reads[n]
				n++
				return err
			})
			input.subscription = Subscription{handle: 42}
			t.Cleanup(func() { _ = input.subscription.Close() }) // closes the signal event a reopen creates

			for range tc.reads {
				input.readBatch(t.Context())
			}
			assert.Equal(t, tc.wantOpens, opens.Load())
		})
	}
}

// TestReadErrorLogging verifies that a repeating read error is logged at Error once and at Debug
// after that, until the error changes or a read succeeds.
func TestReadErrorLogging(t *testing.T) {
	input, logs := newReconnectTestInput(t, false, false)
	callFailed := windows.RPC_S_CALL_FAILED
	reads := []error{callFailed, callFailed, callFailed, windows.ERROR_INVALID_HANDLE, nil, callFailed}
	var n int
	mockNext(t, func(*uintptr, *uint32) error {
		err := reads[n]
		n++
		return err
	})
	input.subscription = Subscription{handle: 42}
	t.Cleanup(func() { _ = input.subscription.Close() })

	for range reads {
		input.readBatch(t.Context())
	}

	e, d := zapcore.ErrorLevel, zapcore.DebugLevel
	assert.Equal(t, []zapcore.Level{e, d, d, e, e}, levels(logs.FilterMessage(readFailedMsg).All()))
}

// TestReadBatchDoesNotResubscribeDuringShutdown verifies that a read that fails once the context is
// cancelled does not start a resubscribe attempt.
func TestReadBatchDoesNotResubscribeDuringShutdown(t *testing.T) {
	input, _ := newReconnectTestInput(t, true, false)
	opens := mockSubscribe(t, func(int32) error { return nil })
	mockNext(t, func(*uintptr, *uint32) error { return windows.ERROR_INVALID_HANDLE })
	input.subscription = Subscription{handle: 42}
	t.Cleanup(func() { _ = input.subscription.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	input.readBatch(ctx)
	assert.Zero(t, opens.Load())
}

// TestResubscribeBackoffSurvivesSuccessfulOpen verifies that a subscription that opens but cannot
// be read is not resubscribed on every failed read: the backoff keeps growing across successful
// reopens and only a successful read resets it.
func TestResubscribeBackoffSurvivesSuccessfulOpen(t *testing.T) {
	for _, readErr := range []error{windows.ERROR_INVALID_HANDLE, windows.RPC_S_CALL_FAILED} {
		t.Run("attempts spaced by a growing backoff on "+readErr.Error(), func(t *testing.T) {
			setResubscribeBackoff(t, 10*time.Millisecond, 40*time.Millisecond)
			input, _ := newReconnectTestInput(t, true, false)
			var mu sync.Mutex
			var openedAt []time.Time
			t.Cleanup(mockWithDeferredRestore(&evtSubscribe, func(uintptr, windows.Handle, *uint16, *uint16, uintptr, uintptr, uintptr, uint32) (uintptr, error) {
				mu.Lock()
				defer mu.Unlock()
				openedAt = append(openedAt, time.Now())
				return 42, nil
			}))
			mockNext(t, func(*uintptr, *uint32) error { return readErr })

			startReconnectTestInput(t, input)
			require.Eventually(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return len(openedAt) >= 6
			}, 10*time.Second, time.Millisecond)
			stopWithin(t, input)

			// openedAt[0] is the first open and openedAt[1] the first resubscribe; from then on each attempt
			// waits for the previous delay, which doubles from 10ms to the 40ms cap.
			for k, want := range []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 40 * time.Millisecond} {
				gap := openedAt[k+2].Sub(openedAt[k+1])
				assert.GreaterOrEqual(t, gap, want, "gap after resubscribe %d", k+1)
			}
		})
	}

	t.Run("a successful read resets the backoff", func(t *testing.T) {
		setResubscribeBackoff(t, time.Hour, time.Hour)
		input, _ := newReconnectTestInput(t, true, false)
		opens := mockSubscribe(t, func(int32) error { return nil })
		reads := []error{windows.ERROR_INVALID_HANDLE, windows.ERROR_INVALID_HANDLE, nil, windows.ERROR_INVALID_HANDLE}
		var n int
		mockNext(t, func(*uintptr, *uint32) error {
			err := reads[n]
			n++
			return err
		})
		input.subscription = Subscription{handle: 42}
		t.Cleanup(func() { _ = input.subscription.Close() }) // closes the signal event a reopen creates

		input.readBatch(t.Context())
		assert.Equal(t, int32(1), opens.Load(), "the first resubscribe after a healthy period is immediate")
		input.readBatch(t.Context())
		assert.Equal(t, int32(1), opens.Load(), "the reopened subscription has not been read yet, so the backoff applies")
		input.readBatch(t.Context())
		input.readBatch(t.Context())
		assert.Equal(t, int32(2), opens.Load(), "a successful read resets the backoff")
	})
}

// TestStopDuringBackoff verifies that Stop returns promptly while the reader waits to retry.
func TestStopDuringBackoff(t *testing.T) {
	for _, tc := range []struct {
		name        string
		eventDriven bool
	}{
		{name: "event driven", eventDriven: true},
		{name: "polling"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setResubscribeBackoff(t, time.Hour, time.Hour)
			input, _ := newReconnectTestInput(t, true, tc.eventDriven)
			// Reads fail with ERROR_INVALID_HANDLE and the reopen fails, so the next attempt is an hour away.
			opens := mockSubscribe(t, func(n int32) error {
				if n > 1 {
					return windows.RPC_S_SERVER_UNAVAILABLE
				}
				return nil
			})
			mockNext(t, func(*uintptr, *uint32) error { return windows.ERROR_INVALID_HANDLE })

			startReconnectTestInput(t, input)
			require.Eventually(t, func() bool { return opens.Load() == 2 }, 10*time.Second, time.Millisecond)
			stopWithin(t, input)
		})
	}
}

// TestStartResetsReconnectState verifies that a restarted input does not inherit the backoff of an
// earlier run: after Start, Stop, Start, the first resubscribe is immediate.
func TestStartResetsReconnectState(t *testing.T) {
	setResubscribeBackoff(t, time.Hour, time.Hour)
	input, _ := newReconnectTestInput(t, true, false)
	opens := mockSubscribe(t, func(n int32) error {
		if n == 1 {
			return windows.RPC_S_SERVER_UNAVAILABLE
		}
		return nil
	})
	mockNext(t, func(*uintptr, *uint32) error { return windows.ERROR_INVALID_HANDLE })

	// The first run fails to open, which schedules the next attempt an hour away.
	require.NoError(t, input.Start(testutil.NewMockPersister("")))
	stopWithin(t, input)
	require.Equal(t, int32(1), opens.Load())

	// The second run opens, its first read fails, and the resubscribe must not wait for that hour.
	startReconnectTestInput(t, input)
	require.Eventually(t, func() bool { return opens.Load() == 3 }, 10*time.Second, time.Millisecond)
}

// TestResubscribeDropsHandlesThatFailToClose verifies that resubscribe reaches Open even when
// closing the old subscription or remote session fails, and leaves the subscription not open
// when it fails.
func TestResubscribeDropsHandlesThatFailToClose(t *testing.T) {
	for _, tc := range []struct {
		name       string
		remote     bool
		sessionErr error
		openErr    error
		wantOpens  int32
	}{
		{name: "local", wantOpens: 1},
		{name: "remote", remote: true, wantOpens: 1},
		{name: "remote open fails", remote: true, openErr: windows.RPC_S_SERVER_UNAVAILABLE, wantOpens: 1},
		{name: "remote session fails", remote: true, sessionErr: windows.RPC_S_SERVER_UNAVAILABLE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, logs := newReconnectTestInput(t, tc.remote, false)
			t.Cleanup(mockWithDeferredRestore(&evtClose, func(uintptr) error { return ErrorNotSupported }))
			opens := mockSubscribe(t, func(int32) error { return tc.openErr })
			input.subscription = Subscription{handle: 41}
			t.Cleanup(func() { _ = input.subscription.Close() }) // closes the signal event a reopen creates
			if tc.remote {
				input.remoteSessionHandle = 7
				input.startRemoteSession = func() error {
					if tc.sessionErr != nil {
						return tc.sessionErr
					}
					input.remoteSessionHandle = 8
					return nil
				}
			}

			err := input.resubscribe()

			assert.Equal(t, tc.wantOpens, opens.Load())
			assert.Equal(t, 1, logs.FilterMessage("Failed to close subscription, dropping it").Len())
			if tc.remote {
				assert.Equal(t, 1, logs.FilterMessage("Failed to stop remote session, dropping it").Len())
			}
			if tc.openErr != nil || tc.sessionErr != nil {
				require.Error(t, err)
				assert.Zero(t, input.subscription.handle, "a failed resubscribe must leave the subscription not open")
				assert.Zero(t, input.subscription.signalEvent)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, uintptr(42), input.subscription.handle)
			if tc.remote {
				assert.Equal(t, windows.Handle(8), input.remoteSessionHandle)
			}
		})
	}
}

// TestResubscribeKeepsBookmark verifies that the reopened subscription starts after the existing bookmark.
func TestResubscribeKeepsBookmark(t *testing.T) {
	input, _ := newReconnectTestInput(t, true, false)
	const bookmarkHandle uintptr = 99
	input.bookmark = Bookmark{handle: bookmarkHandle}
	input.subscription = Subscription{handle: 41}
	t.Cleanup(func() { _ = input.subscription.Close() }) // closes the signal event the reopen creates

	var gotBookmark uintptr
	var gotFlags uint32
	t.Cleanup(mockWithDeferredRestore(&evtSubscribe, func(_ uintptr, _ windows.Handle, _, _ *uint16, bookmark, _, _ uintptr, flags uint32) (uintptr, error) {
		gotBookmark, gotFlags = bookmark, flags
		return 42, nil
	}))

	require.NoError(t, input.resubscribe())
	assert.Equal(t, bookmarkHandle, gotBookmark)
	assert.Equal(t, EvtSubscribeStartAfterBookmark, gotFlags)
}

// TestTryResubscribeLogging verifies that a failure is logged at Error the first time in an outage,
// whenever the error changes and every errorLogEveryFailures-th consecutive failure, at Debug
// otherwise, and that success is logged once at Info.
func TestTryResubscribeLogging(t *testing.T) {
	setResubscribeBackoff(t, 0, 0) // every attempt is due immediately
	input, logs := newReconnectTestInput(t, true, false)
	unavailable, denied := windows.RPC_S_SERVER_UNAVAILABLE, windows.ERROR_ACCESS_DENIED
	results := []error{unavailable, unavailable, unavailable, denied, denied, unavailable, nil}
	results = append(results, slices.Repeat([]error{unavailable}, errorLogEveryFailures+1)...)
	mockSubscribe(t, func(n int32) error { return results[n-1] })
	t.Cleanup(func() { _ = input.subscription.Close() })

	for range results {
		input.tryResubscribe()
	}

	e, d := zapcore.ErrorLevel, zapcore.DebugLevel
	// Before the success: first failure, repeats, changed error, changed back.
	want := []zapcore.Level{e, d, d, e, d, e}
	// After the success: first failure, repeats, the 20th consecutive failure, then the 21st.
	want = append(want, e)
	want = append(want, slices.Repeat([]zapcore.Level{d}, errorLogEveryFailures-2)...)
	want = append(want, e, d)
	failed := logs.FilterMessage(resubscribeFailedMsg).All()
	assert.Equal(t, want, levels(failed))
	assert.Equal(t, "remote-server", failed[0].ContextMap()["server"])

	resubscribed := logs.FilterMessage(resubscribedMsg).All()
	require.Len(t, resubscribed, 1)
	assert.Equal(t, int64(6), resubscribed[0].ContextMap()["failed_attempts"])
	assert.Equal(t, "remote-server", resubscribed[0].ContextMap()["server"])
	assert.Contains(t, resubscribed[0].ContextMap(), "downtime")
}
