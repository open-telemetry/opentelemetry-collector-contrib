// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package windows // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/input/windows"

import (
	"context"
	"errors"
	"math"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/sys/windows"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

func newTestInput() *Input {
	return newInput(component.TelemetrySettings{
		Logger: zap.NewNop(),
	})
}

type mockStatusHost struct {
	component.Host
	mu     sync.Mutex
	events []*componentstatus.Event
}

func (h *mockStatusHost) Report(ev *componentstatus.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, ev)
}

// TestInputCreate_Stop ensures the input correctly shuts down even if it was never started.
func TestInputCreate_Stop(t *testing.T) {
	input := newTestInput()
	assert.NoError(t, input.Stop())
}

// TestInputStart_LocalSubscriptionError ensures the input correctly handles local subscription errors.
func TestInputStart_LocalSubscriptionError(t *testing.T) {
	persister := testutil.NewMockPersister("")

	input := newTestInput()
	input.channel = "test-channel"
	input.startAt = "beginning"
	input.pollInterval = 1 * time.Second

	err := input.Start(persister)
	assert.ErrorContains(t, err, "The specified channel could not be found")
}

// TestInputStart_NoErrorIfIgnoreChannelErrorsEnabled ensures no error is thrown when ignore_channel_errors flag is enabled
// Other existing tests ensures the default behavior of error out when any error occurs while subscribing to the channel
func TestInputStart_NoErrorIfIgnoreChannelErrorEnabled(t *testing.T) {
	persister := testutil.NewMockPersister("")

	input := newTestInput()
	input.channel = "test-channel"
	input.startAt = "beginning"
	input.ignoreChannelErrors = true
	input.pollInterval = 1 * time.Second

	err := input.Start(persister)
	assert.NoError(t, err, "Expected no error when ignoreMissingChannel is true")
}

// TestInputStart_QueryWithMissingChannel ensures a missing channel in a multi-channel query fails the subscription
// by default, and is skipped with a warning in favor of the existing channels when ignore_channel_errors is enabled.
func TestInputStart_QueryWithMissingChannel(t *testing.T) {
	query := `<QueryList><Query Id="0"><Select Path="Application">*</Select><Select Path="no-such-channel">*</Select></Query></QueryList>`
	core, logs := observer.New(zap.WarnLevel)
	newQueryInput := func() *Input {
		input := newInput(component.TelemetrySettings{Logger: zap.New(core)})
		input.query = &query
		input.startAt = "beginning"
		input.pollInterval = time.Hour // the test reads the subscription itself
		return input
	}

	input := newQueryInput()
	require.ErrorIs(t, input.Start(testutil.NewMockPersister("")), windows.ERROR_EVT_CHANNEL_NOT_FOUND)
	require.NoError(t, input.Stop())

	input = newQueryInput()
	input.ignoreChannelErrors = true
	require.NoError(t, input.Start(testutil.NewMockPersister("")))
	defer func() { require.NoError(t, input.Stop()) }()
	skipped := logs.FilterMessageSnippet("Skipping a channel").All()
	require.Len(t, skipped, 1)
	assert.Equal(t, "no-such-channel", skipped[0].ContextMap()["channel"])

	require.Eventually(t, func() bool {
		events, err := input.subscription.Read(1)
		for _, event := range events {
			event.Close()
		}
		return err == nil && len(events) > 0
	}, 5*time.Second, 50*time.Millisecond, "expected events from the existing channel")
}

// TestInputStart_QueryWithOnlyMissingChannels ensures a query none of whose channels exist is not reported as a
// subscription when ignore_channel_errors is enabled, the same as a missing single channel.
func TestInputStart_QueryWithOnlyMissingChannels(t *testing.T) {
	query := `<QueryList><Query Id="0"><Select Path="no-such-channel">*</Select><Select Path="no-such-channel-either">*</Select></Query></QueryList>`
	core, logs := observer.New(zap.WarnLevel)
	input := newInput(component.TelemetrySettings{Logger: zap.New(core)})
	input.query = &query
	input.ignoreChannelErrors = true
	input.pollInterval = time.Hour

	require.NoError(t, input.Start(testutil.NewMockPersister("")))
	defer func() { require.NoError(t, input.Stop()) }()

	assert.Zero(t, logs.FilterMessageSnippet("Skipping a channel").Len())
	failed := logs.FilterMessage("failed to open local subscription").All()
	require.Len(t, failed, 1)
	var openErr error
	for _, field := range failed[0].Context {
		if field.Key == "error" {
			openErr, _ = field.Interface.(error)
		}
	}
	assert.ErrorIs(t, openErr, windows.ERROR_EVT_CHANNEL_NOT_FOUND)
}

// TestInputStart_RemoteSubscriptionError ensures the input correctly handles remote subscription errors asynchronously.
func TestInputStart_RemoteSubscriptionError(t *testing.T) {
	persister := testutil.NewMockPersister("")

	host := &mockStatusHost{Host: componenttest.NewNopHost()}
	input := newTestInput()
	input.SetHost(host)
	input.startRemoteSession = func() error { return nil }
	input.channel = "test-channel"
	input.startAt = "beginning"
	input.pollInterval = 1 * time.Second
	input.remote = RemoteConfig{
		Server: "remote-server",
	}

	require.NoError(t, input.Start(persister))
	require.NoError(t, input.Stop())

	require.Len(t, host.events, 1)
	assert.Equal(t, componentstatus.StatusFatalError, host.events[0].Status())
	assert.ErrorContains(t, host.events[0].Err(), "failed to open subscription for remote server: remote-server")
	assert.ErrorContains(t, host.events[0].Err(), "The specified channel could not be found")
}

// TestInputStart_RemoteSubscriptionErrorIgnoredWhenIgnoreChannelErrorsEnabled ensures non-transient
// remote subscription errors log a warning and do not report a fatal error when ignore_channel_errors is true.
func TestInputStart_RemoteSubscriptionErrorIgnoredWhenIgnoreChannelErrorsEnabled(t *testing.T) {
	persister := testutil.NewMockPersister("")

	t.Cleanup(mockWithDeferredRestore(&evtSubscribe, func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
		return 0, windows.ERROR_EVT_CHANNEL_NOT_FOUND
	}))

	core, logs := observer.New(zap.WarnLevel)
	host := &mockStatusHost{Host: componenttest.NewNopHost()}
	input := newInput(component.TelemetrySettings{
		Logger: zap.New(core),
	})
	input.SetHost(host)
	input.startRemoteSession = func() error { return nil }
	input.ignoreChannelErrors = true
	input.channel = "test-channel"
	input.startAt = "beginning"
	input.pollInterval = 1 * time.Second
	input.remote = RemoteConfig{
		Server: "remote-server",
	}

	require.NoError(t, input.Start(persister))
	require.NoError(t, input.Stop())

	require.Equal(t, 1, logs.Len())
	assert.Equal(t, zap.WarnLevel, logs.All()[0].Level)
	assert.Contains(t, logs.All()[0].Message, "failed to open subscription for remote server: remote-server")
	assert.Contains(t, logs.All()[0].ContextMap()["error"], "The specified channel could not be found")
	assert.Empty(t, host.events)
}

// TestInputStart_RemoteSessionError ensures remote session errors are returned
// regardless of ignore_channel_errors.
func TestInputStart_RemoteSessionError(t *testing.T) {
	for _, ignoreChannelErrors := range []bool{false, true} {
		name := "fail_on_error"
		if ignoreChannelErrors {
			name = "ignore_channel_errors"
		}
		t.Run(name, func(t *testing.T) {
			persister := testutil.NewMockPersister("")

			input := newTestInput()
			input.startRemoteSession = func() error {
				return errors.New("remote session error")
			}
			input.ignoreChannelErrors = ignoreChannelErrors
			input.channel = "test-channel"
			input.startAt = "beginning"
			input.pollInterval = 1 * time.Second
			input.remote = RemoteConfig{
				Server: "remote-server",
			}

			err := input.Start(persister)
			assert.ErrorContains(t, err, "failed to start remote session for server remote-server: remote session error")
		})
	}
}

// TestInputStart_BookmarkOpenErrorLogsStopRemoteSessionError ensures errors closing the remote
// session during bookmark-open cleanup are logged.
func TestInputStart_BookmarkOpenErrorLogsStopRemoteSessionError(t *testing.T) {
	persister := testutil.NewMockPersister("")
	require.NoError(t, persister.Set(t.Context(), "test-channel", []byte("<BookmarkList/>")))

	t.Cleanup(mockWithDeferredRestore(&evtOpenSession, func(_ uint32, _ *EvtRPCLogin, _, _ uint32) (windows.Handle, error) {
		return 1, nil
	}))
	t.Cleanup(mockWithDeferredRestore(&evtCreateBookmark, func(_ *uint16) (uintptr, error) {
		return 0, errors.New("bookmark error")
	}))
	t.Cleanup(mockWithDeferredRestore(&evtClose, func(_ uintptr) error {
		return errors.New("close session error")
	}))

	core, logs := observer.New(zap.ErrorLevel)
	input := newInput(component.TelemetrySettings{
		Logger: zap.New(core),
	})
	input.channel = "test-channel"
	input.startAt = "beginning"
	input.pollInterval = 1 * time.Second
	input.remote = RemoteConfig{
		Server: "remote-server",
	}

	err := input.Start(persister)
	require.ErrorContains(t, err, "failed to open bookmark")
	require.Equal(t, 1, logs.Len())
	assert.Equal(t, "Failed to close remote session after failure to open bookmark", logs.All()[0].Message)
	assert.Contains(t, logs.All()[0].ContextMap()["error"], "close session error")
}

// TestInputStart_LocalSubscriptionErrorLogsBookmarkCloseError ensures errors closing the bookmark
// during local subscription failure cleanup are logged regardless of ignore_channel_errors.
func TestInputStart_LocalSubscriptionErrorLogsBookmarkCloseError(t *testing.T) {
	for _, ignoreChannelErrors := range []bool{false, true} {
		name := "fail_on_error"
		if ignoreChannelErrors {
			name = "ignore_channel_errors"
		}
		t.Run(name, func(t *testing.T) {
			persister := testutil.NewMockPersister("")
			require.NoError(t, persister.Set(t.Context(), "test-channel", []byte("<BookmarkList/>")))

			t.Cleanup(mockWithDeferredRestore(&evtCreateBookmark, func(_ *uint16) (uintptr, error) {
				return 1, nil
			}))
			t.Cleanup(mockWithDeferredRestore(&evtSubscribe, func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
				return 0, windows.ERROR_EVT_CHANNEL_NOT_FOUND
			}))
			t.Cleanup(mockWithDeferredRestore(&evtClose, func(_ uintptr) error {
				return errors.New("close bookmark error")
			}))

			core, logs := observer.New(zap.ErrorLevel)
			input := newInput(component.TelemetrySettings{
				Logger: zap.New(core),
			})
			input.channel = "test-channel"
			input.startAt = "beginning"
			input.ignoreChannelErrors = ignoreChannelErrors
			input.pollInterval = 1 * time.Second

			err := input.Start(persister)
			if ignoreChannelErrors {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "failed to open local subscription")
			}

			require.Equal(t, 1, logs.Len())
			assert.Equal(t, "Failed to close bookmark after open failure", logs.All()[0].Message)
			assert.Contains(t, logs.All()[0].ContextMap()["error"], "close bookmark error")
		})
	}
}

// TestInputStart_RemoteAccessDeniedError ensures the input correctly handles remote access denied errors asynchronously.
func TestInputStart_RemoteAccessDeniedError(t *testing.T) {
	persister := testutil.NewMockPersister("")

	originalEvtSubscribe := evtSubscribe
	defer func() { evtSubscribe = originalEvtSubscribe }()

	evtSubscribe = func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
		return 0, windows.ERROR_ACCESS_DENIED
	}

	host := &mockStatusHost{Host: componenttest.NewNopHost()}
	input := newTestInput()
	input.SetHost(host)
	input.startRemoteSession = func() error { return nil }
	input.channel = "test-channel"
	input.startAt = "beginning"
	input.pollInterval = 1 * time.Second
	input.remote = RemoteConfig{
		Server: "remote-server",
	}

	require.NoError(t, input.Start(persister))
	require.NoError(t, input.Stop())

	require.Len(t, host.events, 1)
	assert.Equal(t, componentstatus.StatusFatalError, host.events[0].Status())
	assert.ErrorContains(t, host.events[0].Err(), "failed to open subscription for remote server")
	assert.ErrorContains(t, host.events[0].Err(), "Access is denied")
}

// TestInputStart_BadChannelName ensures the input correctly handles bad channel names asynchronously.
func TestInputStart_BadChannelName(t *testing.T) {
	persister := testutil.NewMockPersister("")

	originalEvtSubscribe := evtSubscribe
	defer func() { evtSubscribe = originalEvtSubscribe }()

	evtSubscribe = func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
		return 0, windows.ERROR_EVT_CHANNEL_NOT_FOUND
	}

	host := &mockStatusHost{Host: componenttest.NewNopHost()}
	input := newTestInput()
	input.SetHost(host)
	input.startRemoteSession = func() error { return nil }
	input.channel = "bad-channel"
	input.startAt = "beginning"
	input.pollInterval = 1 * time.Second
	input.remote = RemoteConfig{
		Server: "remote-server",
	}

	require.NoError(t, input.Start(persister))
	require.NoError(t, input.Stop())

	require.Len(t, host.events, 1)
	assert.Equal(t, componentstatus.StatusFatalError, host.events[0].Status())
	assert.ErrorContains(t, host.events[0].Err(), "failed to open subscription for remote server")
	assert.ErrorContains(t, host.events[0].Err(), "The specified channel could not be found")
}

// TestInputStart_RemoteDoesNotBlockOnSubscribe ensures Input.Start() returns without waiting for
// a slow or unreachable remote EvtSubscribe call in both polling and event-driven modes.
func TestInputStart_RemoteDoesNotBlockOnSubscribe(t *testing.T) {
	for _, eventDriven := range []bool{false, true} {
		name := "polling"
		if eventDriven {
			name = "event_driven"
		}
		t.Run(name, func(t *testing.T) {
			persister := testutil.NewMockPersister("")

			subscribeEntered := make(chan struct{})
			unblockSubscribe := make(chan struct{})
			t.Cleanup(mockWithDeferredRestore(&evtSubscribe, func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
				close(subscribeEntered)
				<-unblockSubscribe
				return 0, windows.RPC_S_SERVER_UNAVAILABLE
			}))

			core, logs := observer.New(zap.WarnLevel)
			host := &mockStatusHost{Host: componenttest.NewNopHost()}
			input := newInput(component.TelemetrySettings{
				Logger: zap.New(core),
			})
			input.SetHost(host)
			input.startRemoteSession = func() error { return nil }
			input.channel = "Application"
			input.startAt = "beginning"
			input.pollInterval = 10 * time.Second
			input.waitTimeout = 10 * time.Second
			input.eventDrivenScraping = eventDriven
			input.remote = RemoteConfig{
				Server: "192.0.2.10",
			}

			// Start() must return before unblockSubscribe is closed.
			require.NoError(t, input.Start(persister))

			<-subscribeEntered
			close(unblockSubscribe)

			require.NoError(t, input.Stop())

			require.Equal(t, 1, logs.Len())
			assert.Contains(t, logs.All()[0].Message, "Transient error opening subscription for remote server, continuing")
			assert.Empty(t, host.events)
		})
	}
}

func TestInputStart_RemoteSessionWithDomain(t *testing.T) {
	persister := testutil.NewMockPersister("")

	// Mock EvtOpenSession to capture the login struct and verify Domain handling
	var capturedDomain string
	var domainWasNil bool
	// Registered with t.Cleanup rather than defer so the mocks outlive the Stop call registered below.
	t.Cleanup(mockWithDeferredRestore(&evtOpenSession, func(_ uint32, login *EvtRPCLogin, _, _ uint32) (windows.Handle, error) {
		domainWasNil = login == nil || login.Domain == nil
		if !domainWasNil {
			capturedDomain = windows.UTF16PtrToString(login.Domain)
		}
		return 1, nil
	}))
	// Stop closes the fake session handle; keep that off the real API so the test does not depend on run order.
	t.Cleanup(mockWithDeferredRestore(&evtClose, func(uintptr) error { return nil }))

	input := newTestInput()
	input.ignoreChannelErrors = true
	input.channel = "test-channel"
	input.startAt = "beginning"
	input.pollInterval = 1 * time.Second
	input.remote = RemoteConfig{
		Server:   "remote-server",
		Username: "test-user",
		Password: "test-pass",
		Domain:   "remote-domain",
	}

	err := input.Start(persister)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, input.Stop())
	})

	require.False(t, domainWasNil)
	require.Equal(t, "remote-domain", capturedDomain)
}

// TestInputRead_RPCInvalidBound tests that the Input handles RPC_S_INVALID_BOUND errors properly
func TestInputRead_RPCInvalidBound(t *testing.T) {
	// Save original procs and restore after test
	originalEvtNext := evtNext
	originalEvtClose := evtClose
	originalEvtSubscribe := evtSubscribe

	// Track calls to our mocked functions
	var nextCalls, closeCalls, subscribeCalls int

	// Mock the procs
	evtClose = func(_ uintptr) error {
		closeCalls++
		return nil
	}

	evtSubscribe = func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
		subscribeCalls++
		return 42, nil
	}

	evtNext = func(_ uintptr, _ uint32, _ *uintptr, _, _ uint32, _ *uint32) error {
		nextCalls++
		if nextCalls == 1 {
			return windows.RPC_S_INVALID_BOUND
		}

		return nil
	}

	defer func() {
		evtNext = originalEvtNext
		evtClose = originalEvtClose
		evtSubscribe = originalEvtSubscribe
	}()

	// Create a logger with an observer for testing log output
	core, logs := observer.New(zap.DebugLevel)
	logger := zap.New(core)

	// Create input instance with mocked dependencies
	input := newInput(component.TelemetrySettings{
		Logger: logger,
	})

	// Set up test values
	input.maxReads = 100
	input.currentMaxReads = 100

	// Set up subscription with valid handle
	input.subscription = Subscription{
		handle: 42, // Dummy handle
	}

	// Call the method under test
	input.read(t.Context())

	// Verify the correct number of calls to each mock
	assert.Equal(t, 2, nextCalls, "nextProc should be called twice (initial failure and retry)")
	assert.Equal(t, 1, closeCalls, "closeProc should be called once to close subscription")
	assert.Equal(t, 1, subscribeCalls, "subscribeProc should be called once to reopen subscription")

	// Verify that batch size was reduced
	assert.Equal(t, 50, input.currentMaxReads)

	// Verify that a warning log was generated
	require.Equal(t, 1, logs.Len())
	assert.Contains(t, logs.All()[0].Message, "Encountered RPC_S_INVALID_BOUND")
}

// TestInputReadWithRetry_UsesInputBookmarkForRecovery verifies that on RPC_S_INVALID_BOUND the
// Input's own bookmark handle — not any internal subscription state — is forwarded to
// evtSubscribe when reopening the subscription.
func TestInputReadWithRetry_UsesInputBookmarkForRecovery(t *testing.T) {
	originalEvtNext := evtNext
	originalEvtClose := evtClose
	originalEvtSubscribe := evtSubscribe
	defer func() {
		evtNext = originalEvtNext
		evtClose = originalEvtClose
		evtSubscribe = originalEvtSubscribe
	}()

	const bookmarkHandle uintptr = 99

	var capturedBookmark uintptr
	evtClose = func(_ uintptr) error { return nil }
	evtSubscribe = func(_ uintptr, _ windows.Handle, _, _ *uint16, bookmark, _, _ uintptr, _ uint32) (uintptr, error) {
		capturedBookmark = bookmark
		return 42, nil
	}

	var nextCalls int
	evtNext = func(_ uintptr, _ uint32, _ *uintptr, _, _ uint32, _ *uint32) error {
		nextCalls++
		if nextCalls == 1 {
			return windows.RPC_S_INVALID_BOUND
		}
		return nil
	}

	input := newTestInput()
	input.maxReads = 100
	input.currentMaxReads = 100
	input.bookmark = Bookmark{handle: bookmarkHandle}
	input.subscription = Subscription{handle: 42}
	defer input.subscription.Close()

	_, err := input.readWithRetry(100)
	require.NoError(t, err)

	assert.Equal(t, bookmarkHandle, capturedBookmark, "evtSubscribe should receive the Input's bookmark handle")
	assert.Equal(t, 50, input.currentMaxReads, "batch size should be halved after RPC_S_INVALID_BOUND")
}

// TestInputReadWithRetry_RecursiveBatchReduction verifies that repeated RPC_S_INVALID_BOUND
// errors cause the batch size to keep halving until a read succeeds.
func TestInputReadWithRetry_RecursiveBatchReduction(t *testing.T) {
	originalEvtNext := evtNext
	originalEvtClose := evtClose
	originalEvtSubscribe := evtSubscribe
	defer func() {
		evtNext = originalEvtNext
		evtClose = originalEvtClose
		evtSubscribe = originalEvtSubscribe
	}()

	evtClose = func(_ uintptr) error { return nil }
	evtSubscribe = func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
		return 42, nil
	}

	var nextCalls int
	evtNext = func(_ uintptr, _ uint32, _ *uintptr, _, _ uint32, _ *uint32) error {
		nextCalls++
		if nextCalls < 4 {
			return windows.RPC_S_INVALID_BOUND
		}
		return nil
	}

	input := newTestInput()
	input.maxReads = 100
	input.currentMaxReads = 100
	input.subscription = Subscription{handle: 42}
	defer input.subscription.Close()

	_, err := input.readWithRetry(100)
	require.NoError(t, err)

	// 100 → 50 → 25 → 12
	assert.Equal(t, 12, input.currentMaxReads)
	assert.Equal(t, 4, nextCalls)
}

// TestInputReadWithRetry_PersistentInvalidBoundStopsAtBatchSizeOne verifies that a persistent
// RPC_S_INVALID_BOUND error halves the batch size down to 1 and then returns an error instead of
// recursing forever.
func TestInputReadWithRetry_PersistentInvalidBoundStopsAtBatchSizeOne(t *testing.T) {
	originalEvtNext := evtNext
	originalEvtClose := evtClose
	originalEvtSubscribe := evtSubscribe
	defer func() {
		evtNext = originalEvtNext
		evtClose = originalEvtClose
		evtSubscribe = originalEvtSubscribe
	}()

	var subscribeCalls int
	evtClose = func(_ uintptr) error { return nil }
	evtSubscribe = func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
		subscribeCalls++
		return 42, nil
	}

	// Stop failing after a safety cap so a regression fails the assertions instead of hanging.
	const safetyCap = 50
	var batchSizes []uint32
	evtNext = func(_ uintptr, eventsSize uint32, _ *uintptr, _, _ uint32, _ *uint32) error {
		batchSizes = append(batchSizes, eventsSize)
		if len(batchSizes) >= safetyCap {
			return nil
		}
		return windows.RPC_S_INVALID_BOUND
	}

	input := newTestInput()
	input.maxReads = 100
	input.currentMaxReads = 100
	input.subscription = Subscription{handle: 42}
	defer input.subscription.Close()

	events, err := input.readWithRetry(100)
	require.Error(t, err)
	require.ErrorIs(t, err, windows.RPC_S_INVALID_BOUND)
	assert.Nil(t, events)

	assert.Equal(t, []uint32{100, 50, 25, 12, 6, 3, 1}, batchSizes)
	assert.Equal(t, 6, subscribeCalls, "subscription should be reopened once per halving, not after the final batch size 1 failure")
	assert.Equal(t, 1, input.currentMaxReads)
}

// TestInputReadWithRetry_InvalidBoundAtBatchSizeOne verifies that RPC_S_INVALID_BOUND at batch
// size 1 returns an error immediately without closing or reopening the subscription.
func TestInputReadWithRetry_InvalidBoundAtBatchSizeOne(t *testing.T) {
	originalEvtNext := evtNext
	originalEvtClose := evtClose
	originalEvtSubscribe := evtSubscribe
	defer func() {
		evtNext = originalEvtNext
		evtClose = originalEvtClose
		evtSubscribe = originalEvtSubscribe
	}()

	var closeCalls, subscribeCalls, nextCalls int
	evtClose = func(_ uintptr) error {
		closeCalls++
		return nil
	}
	evtSubscribe = func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
		subscribeCalls++
		return 42, nil
	}
	evtNext = func(_ uintptr, _ uint32, _ *uintptr, _, _ uint32, _ *uint32) error {
		nextCalls++
		if nextCalls > 1 {
			return nil
		}
		return windows.RPC_S_INVALID_BOUND
	}

	input := newTestInput()
	input.maxReads = 1
	input.currentMaxReads = 1
	input.subscription = Subscription{handle: 42}

	_, err := input.readWithRetry(1)
	require.ErrorIs(t, err, windows.RPC_S_INVALID_BOUND)

	assert.Equal(t, 1, nextCalls)
	assert.Zero(t, closeCalls, "subscription should not be closed")
	assert.Zero(t, subscribeCalls, "subscription should not be reopened")
	assert.Equal(t, uintptr(42), input.subscription.handle)
}

// TestInputIncludeLogRecordOriginal tests that the log.record.original attribute is added when include_log_record_original is true
func TestInputIncludeLogRecordOriginal(t *testing.T) {
	input := newTestInput()
	input.includeLogRecordOriginal = true
	input.pollInterval = time.Second
	input.buffer = NewBuffer() // Initialize buffer

	// Create a mock event XML
	eventXML := &EventXML{
		Original: "<Event><System><Provider Name='TestProvider'/><EventID>1</EventID></System></Event>",
		TimeCreated: TimeCreated{
			SystemTime: "2024-01-01T00:00:00Z",
		},
	}

	persister := testutil.NewMockPersister("")
	fake := testutil.NewFakeOutput(t)
	input.OutputOperators = []operator.Operator{fake}

	err := input.Start(persister)
	require.NoError(t, err)

	err = input.sendEvent(t.Context(), eventXML)
	require.NoError(t, err)

	expectedEntry := &entry.Entry{
		Timestamp: time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC),
		Body: map[string]any{
			"channel":    "",
			"computer":   "",
			"event_data": map[string]any{},
			"event_id": map[string]any{
				"id":         uint32(0),
				"qualifiers": uint16(0),
			},
			"keywords": []string(nil),
			"level":    "",
			"message":  "",
			"opcode":   "",
			"provider": map[string]any{
				"event_source": "",
				"guid":         "",
				"name":         "",
			},
			"record_id":   uint64(0),
			"system_time": "2024-01-01T00:00:00Z",
			"task":        "",
			"version":     uint8(0),
		},
		Attributes: map[string]any{
			"log.record.original": eventXML.Original,
		},
	}

	select {
	case actualEntry := <-fake.Received:
		actualEntry.ObservedTimestamp = time.Time{}
		assert.Equal(t, expectedEntry, actualEntry)
	case <-time.After(time.Second):
		require.FailNow(t, "Timed out waiting for entry")
	}

	err = input.Stop()
	require.NoError(t, err)
}

// TestInputIncludeLogRecordOriginalFalse tests that the log.record.original attribute is not added when include_log_record_original is false
func TestInputIncludeLogRecordOriginalFalse(t *testing.T) {
	input := newTestInput()
	input.includeLogRecordOriginal = false
	input.pollInterval = time.Second
	input.buffer = NewBuffer() // Initialize buffer

	// Create a mock event XML
	eventXML := &EventXML{
		Original: "<Event><System><Provider Name='TestProvider'/><EventID>1</EventID></System></Event>",
		TimeCreated: TimeCreated{
			SystemTime: "2024-01-01T00:00:00Z",
		},
	}

	persister := testutil.NewMockPersister("")
	fake := testutil.NewFakeOutput(t)
	input.OutputOperators = []operator.Operator{fake}

	err := input.Start(persister)
	require.NoError(t, err)

	err = input.sendEvent(t.Context(), eventXML)
	require.NoError(t, err)

	expectedEntry := &entry.Entry{
		Timestamp: time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC),
		Body: map[string]any{
			"channel":    "",
			"computer":   "",
			"event_data": map[string]any{},
			"event_id": map[string]any{
				"id":         uint32(0),
				"qualifiers": uint16(0),
			},
			"keywords": []string(nil),
			"level":    "",
			"message":  "",
			"opcode":   "",
			"provider": map[string]any{
				"event_source": "",
				"guid":         "",
				"name":         "",
			},
			"record_id":   uint64(0),
			"system_time": "2024-01-01T00:00:00Z",
			"task":        "",
			"version":     uint8(0),
		},
		Attributes: nil,
	}

	// Verify that log.record.original attribute does not exist
	select {
	case actualEntry := <-fake.Received:
		actualEntry.ObservedTimestamp = time.Time{}
		assert.Equal(t, expectedEntry, actualEntry)
	case <-time.After(time.Second):
		require.FailNow(t, "Timed out waiting for entry")
	}

	err = input.Stop()
	require.NoError(t, err)
}

// TestInputRead_Batching tests that the Input handles MaxEventsPerPoll and MaxReads correctly
func TestInputRead_Batching(t *testing.T) {
	originalEvtNext := evtNext
	originalEvtRender := evtRender
	originalEvtClose := evtClose
	originalEvtSubscribe := evtSubscribe
	originalEvtCreateBookmark := evtCreateBookmark
	originalEvtUpdateBookmark := evtUpdateBookmark
	defer func() {
		evtNext = originalEvtNext
		evtRender = originalEvtRender
		evtClose = originalEvtClose
		evtSubscribe = originalEvtSubscribe
		evtCreateBookmark = originalEvtCreateBookmark
		evtUpdateBookmark = originalEvtUpdateBookmark
	}()

	evtSubscribe = func(_ uintptr, _ windows.Handle, _, _ *uint16, _, _, _ uintptr, _ uint32) (uintptr, error) {
		return 42, nil
	}

	evtRender = func(_, _ uintptr, _, _ uint32, _ *byte) (*uint32, error) {
		bufferUsed := new(uint32)
		return bufferUsed, nil
	}

	evtClose = func(_ uintptr) error {
		return nil
	}

	evtCreateBookmark = func(_ *uint16) (uintptr, error) {
		return 1, nil
	}

	evtUpdateBookmark = func(_, _ uintptr) error {
		return nil
	}

	var nextCalls, processedEvents, emittedEvents int

	maxEventsToEmit := -1

	mockBatch := make([]uintptr, 99)
	var pinner runtime.Pinner
	pinner.Pin(&mockBatch[0])
	defer pinner.Unpin()

	producedEvents := 0

	for i := range mockBatch {
		mockBatch[i] = uintptr(i)
	}

	evtNext = func(_ uintptr, eventsSize uint32, events *uintptr, _, _ uint32, returned *uint32) error {
		nextCalls++

		wantsToRead := int(eventsSize)
		producedEvents = min(len(mockBatch), wantsToRead)
		if maxEventsToEmit >= 0 {
			producedEvents = min(producedEvents, maxEventsToEmit-emittedEvents)
		}

		*returned = uint32(producedEvents)
		*events = uintptr(unsafe.Pointer(&mockBatch[0]))

		emittedEvents += producedEvents

		return nil
	}

	input := newTestInput()
	// The bookmark is saved after every batch, so the input needs a persister once the mocked
	// EvtCreateBookmark hands back a real handle.
	input.persister = testutil.NewMockPersister("")

	input.processEvent = func(_ context.Context, _ Event) error {
		processedEvents++
		return nil
	}

	input.buffer = NewBuffer()
	input.maxReads = len(mockBatch) - 10
	input.currentMaxReads = input.maxReads
	input.maxEventsPerPollCycle = 999

	input.subscription = Subscription{
		handle: 42,
	}

	input.read(t.Context())

	requiredNextCalls := int(math.Ceil(float64(input.maxEventsPerPollCycle) / float64(input.maxReads)))
	assert.Equal(t, input.maxEventsPerPollCycle, input.eventsReadInPollCycle)
	assert.Equal(t, requiredNextCalls, nextCalls)
	assert.Equal(t, input.maxEventsPerPollCycle, processedEvents)
	assert.Equal(t, input.currentMaxReads, input.maxReads)

	nextCalls = 0
	input.maxEventsPerPollCycle = 0
	input.eventsReadInPollCycle = 0
	emittedEvents = 0
	processedEvents = 0
	maxEventsToEmit = 420
	input.read(t.Context())

	// +1 is the 0 event stop call
	requiredNextCalls = int(math.Ceil(float64(maxEventsToEmit)/float64(input.maxReads))) + 1
	assert.Equal(t, requiredNextCalls, nextCalls)
	assert.Equal(t, maxEventsToEmit, processedEvents)
	assert.Equal(t, input.currentMaxReads, input.maxReads)
}
